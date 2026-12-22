package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/coverage/catalog"
	"github.com/content-services/content-sources-backend/pkg/coverage/cve"
	"github.com/content-services/content-sources-backend/pkg/coverage/matcher"
	"github.com/content-services/content-sources-backend/pkg/coverage/parser"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/content-services/tang/pkg/tangy"
	"github.com/rs/zerolog/log"
)

type CoverageAnalysis struct {
	ctx        context.Context
	payload    *payloads.CoverageAnalysisPayload
	daoReg     *dao.DaoRegistry
	s3Client   s3_client.S3Client
	pulpClient pulp_client.PulpClient
	tang       tangy.Tangy
	task       *models.TaskInfo
}

// CoverageAnalysisHandler processes an uploaded file against the
// Lightwell catalog and persists the resulting coverage analysis.
// For recurring checks it uses the session’s stored packages instead
// of the original file.
func CoverageAnalysisHandler(ctx context.Context, task *models.TaskInfo, _ *queue.Queue) error {
	opts := payloads.CoverageAnalysisPayload{}
	if err := json.Unmarshal(task.Payload, &opts); err != nil {
		return fmt.Errorf("payload incorrect type for %s", config.CoverageAnalysisTask)
	}
	mode := coverageAnalysisMode(&opts)
	switch mode {
	case payloads.CoverageAnalysisModeUploadedFile:
		if opts.CoverageReportUUID == "" || opts.CoverageUploadUUID == "" || opts.SessionUUID != "" {
			return fmt.Errorf("invalid uploaded-file payload for %s", config.CoverageAnalysisTask)
		}
	case payloads.CoverageAnalysisModeStoredPackages:
		if opts.SessionUUID == "" || opts.CoverageReportUUID != "" || opts.CoverageUploadUUID != "" {
			return fmt.Errorf("invalid stored-packages payload for %s", config.CoverageAnalysisTask)
		}
	default:
		return fmt.Errorf("invalid coverage analysis mode %q", mode)
	}

	logger := LogForTask(task.Id.String(), task.Typename, task.RequestID)
	ctxWithLogger := logger.WithContext(ctx)
	log.Ctx(ctxWithLogger).Info().Str("mode", mode).
		Str("session_uuid", opts.SessionUUID).Str("coverage_report_uuid", opts.CoverageReportUUID).
		Msg("starting coverage analysis")

	daoReg := dao.GetDaoRegistry(db.DB)
	var s3Client s3_client.S3Client
	var pulpClient pulp_client.PulpClient
	var tang tangy.Tangy
	opts.CatalogSource = config.ResolveCatalogSource(opts.CatalogSource)
	if mode == payloads.CoverageAnalysisModeUploadedFile {
		var err error
		s3Client, err = s3_client.NewS3Client(config.Get().Clients.Lightwell.S3.CoverageUploads)
		if err != nil {
			return fmt.Errorf("failed to initialize s3 client: %w", err)
		}
	}
	if opts.CatalogSource != config.CatalogSourceDB {
		domainName, err := daoReg.Domain.Fetch(ctxWithLogger, config.LightwellOrg)
		if err != nil {
			return err
		}
		pulpClient = pulp_client.GetPulpClientWithDomain(domainName)
		if config.Tang == nil {
			return fmt.Errorf("no tang configuration present")
		}
		tang = *config.Tang
	}

	ca := CoverageAnalysis{
		ctx:        ctxWithLogger,
		payload:    &opts,
		daoReg:     daoReg,
		s3Client:   s3Client,
		pulpClient: pulpClient,
		tang:       tang,
		task:       task,
	}
	err := ca.Run()
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, dao.ErrAnalysisSuperseded) {
		return nil
	}
	if mode == payloads.CoverageAnalysisModeUploadedFile {
		msg := err.Error()
		updateErr := daoReg.CoverageReport.UpdateCoverageReportStatus(context.Background(), opts.CoverageReportUUID, config.TaskStatusFailed, &msg)
		if updateErr != nil {
			log.Error().Errs("errors", []error{err, updateErr}).Str("coverage_report_uuid", opts.CoverageReportUUID).Msg("failed to update coverage report status")
		}
	}
	return err
}

// coverageInput holds the package identities and report metadata needed by both modes.
type coverageInput struct {
	packages       []matcher.Package
	inputFormat    string
	skippedEntries int
	uploadSHA256   string
	previous       *dao.AnalysisInput // set only for a recurring check
}

func (c *CoverageAnalysis) Run() error {
	c.payload.CatalogSource = config.ResolveCatalogSource(c.payload.CatalogSource)
	var input *coverageInput
	var err error
	switch coverageAnalysisMode(c.payload) {
	case payloads.CoverageAnalysisModeUploadedFile:
		input, err = c.loadUploadedFile()
	case payloads.CoverageAnalysisModeStoredPackages:
		input, err = c.loadStoredPackages()
	default:
		return fmt.Errorf("invalid coverage analysis mode %q", c.payload.Mode)
	}
	if err != nil {
		return err
	}

	lightwellCatalog, snapshotAt, err := catalog.LoadCatalog(c.ctx, c.daoReg, c.pulpClient, c.tang, c.payload.CatalogSource)
	if err != nil {
		return fmt.Errorf("failed to load catalog: %w", err)
	}
	enabledEcosystems, err := catalog.EnabledEcosystems()
	if err != nil {
		return fmt.Errorf("failed to determine enabled catalog ecosystems: %w", err)
	}
	results, summary := matcher.MatchCatalog(lightwellCatalog, input.packages, snapshotAt)
	for i := range summary.EcosystemCoverageSummary {
		ecosystem := &summary.EcosystemCoverageSummary[i]
		ecosystem.Supported = slices.Contains(enabledEcosystems, ecosystem.Ecosystem)
	}

	// CVE enrichment is best-effort: a failure to load advisories should not fail the
	// whole analysis. On error we persist the coverage results without CVE data, leaving
	// the per-package and summary CVE counts at their zero defaults.
	var packageCVEs []cve.PackageCVE
	var cveSummary cve.Count
	advisoryFilter := toRemediatedAdvisoryFilter(cve.ExactMatchKeys(results))
	advisories, err := c.daoReg.LightwellAdvisory.ListRemediatedAdvisories(c.ctx, config.LightwellOrg, advisoryFilter)
	if err != nil {
		log.Ctx(c.ctx).Error().Err(err).Msg("failed to load remediated advisories; continuing without CVE data")
	} else {
		packageCVEs, cveSummary = cve.Enrich(results, toCVEAdvisories(advisories))
	}

	params := dao.SaveCoverageAnalysisParams{
		UploadSHA256:   input.uploadSHA256,
		InputFormat:    input.inputFormat,
		SkippedEntries: input.skippedEntries,
		Results:        results,
		Summary:        summary,
		PackageCVEs:    packageCVEs,
		CveSummary:     cveSummary,
	}
	if input.previous == nil {
		if err := c.daoReg.CoverageReport.SaveCoverageAnalysis(c.ctx, c.payload.CoverageReportUUID, params); err != nil {
			return fmt.Errorf("failed to save coverage analysis: %w", err)
		}
		return nil
	}
	previous := input.previous
	if len(results) != len(previous.Packages) {
		return fmt.Errorf("coverage result count differs from stored package count")
	}
	// A different-major match can become a same-major match while both are partial.
	changed := false
	for i, result := range results {
		prior := previous.Packages[i]
		if result.MatchStatus != prior.MatchStatus || result.MatchSegment != prior.MatchSegment {
			changed = true
			break
		}
	}
	_, err = c.daoReg.CoverageReport.SaveAnalysisResult(c.ctx, c.payload.SessionUUID, previous.Report.UUID, c.task.Id.String(), changed, params)
	return err
}

func coverageAnalysisMode(payload *payloads.CoverageAnalysisPayload) string {
	if payload.Mode == "" {
		return payloads.CoverageAnalysisModeUploadedFile // pre-existing queued tasks have no mode
	}
	return payload.Mode
}

func (c *CoverageAnalysis) loadUploadedFile() (*coverageInput, error) {
	upload, err := c.daoReg.CoverageReport.InternalOnlyFetchCoverageUpload(c.ctx, c.payload.CoverageUploadUUID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch upload: %w", err)
	}

	body, err := c.s3Client.Get(c.ctx, upload.StorageKey)
	if err != nil {
		return nil, fmt.Errorf("failed to download manifest from S3: %w", err)
	}
	defer body.Close()

	// Stream the manifest instead of buffering it in memory.
	// The extra byte lets us detect an S3 object that is larger than the stored upload size.
	limit := upload.SizeBytes + 1
	limited := &io.LimitedReader{
		R: body,
		N: limit,
	}

	// Hash the manifest as the parser consumes it
	hash := sha256.New()
	reader := io.TeeReader(limited, hash)

	parsedPackages, parseErr := parser.Parse(c.payload.Filename, reader)

	// Ensure the entire object was consumed and hashed before checking parse errors
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return nil, fmt.Errorf("failed to finish reading manifest: %w", err)
	}

	sizeBytes := limit - limited.N
	if sizeBytes != upload.SizeBytes {
		return nil, fmt.Errorf("manifest size mismatch: expected %d, got %d", upload.SizeBytes, sizeBytes)
	}

	// Verify the manifest fetched is identical to the original upload
	// before using any results produced by the parser
	if hex.EncodeToString(hash.Sum(nil)) != upload.Sha256 {
		return nil, fmt.Errorf("manifest sha256 mismatch")
	}

	if parseErr != nil {
		return nil, fmt.Errorf("failed to parse manifest: %w", parseErr)
	}

	if len(parsedPackages.Packages) == 0 {
		if parsedPackages.SkippedEntries > 0 {
			//nolint:staticcheck // ST1005: user-facing message persisted verbatim to AnalysisTaskError and rendered in the UI; never wrapped further
			return nil, fmt.Errorf(
				"None of the %d package entries in the uploaded %s manifest could be identified using a Package URL (PURL) or supported package metadata.\n"+
					"Coverage analysis requires identifiable packages — consider regenerating the SBOM with a PURL-aware tool such as Syft.",
				parsedPackages.SkippedEntries, parsedPackages.InputFormat,
			)
		}
		return nil, fmt.Errorf("no packages found in manifest; upload an SPDX or CycloneDX SBOM containing a package inventory, or a supported package manifest")
	}

	err = c.daoReg.CoverageReport.UpdateCoverageReportStatus(c.ctx, c.payload.CoverageReportUUID, config.TaskStatusRunning, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to update coverage report status: %w", err)
	}

	return &coverageInput{
		packages:       toMatcherPackages(parsedPackages.Packages),
		inputFormat:    parsedPackages.InputFormat,
		skippedEntries: parsedPackages.SkippedEntries,
		uploadSHA256:   upload.Sha256,
	}, nil
}

func toMatcherPackages(pkgs []parser.Package) []matcher.Package {
	out := make([]matcher.Package, len(pkgs))
	for i, pkg := range pkgs {
		out[i] = matcher.Package{
			Ecosystem: pkg.Ecosystem,
			Name:      pkg.Name,
			Version:   pkg.Version,
			Namespace: pkg.Namespace,
		}
	}
	return out
}

func (c *CoverageAnalysis) loadStoredPackages() (*coverageInput, error) {
	input, err := c.daoReg.CoverageReport.InternalOnlyFetchAnalysisInput(c.ctx, c.payload.SessionUUID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch session analysis input: %w", err)
	}
	if input.Session.TrackingStatus != api.TrackingActive {
		return nil, dao.ErrAnalysisSuperseded
	}

	packages := make([]matcher.Package, len(input.Packages))
	for i, pkg := range input.Packages {
		packages[i] = matcher.Package{Ecosystem: pkg.Ecosystem, Name: pkg.Name, Version: pkg.Version}
		if pkg.Namespace != nil {
			packages[i].Namespace = *pkg.Namespace
		}
	}
	prepared := &coverageInput{packages: packages, previous: &input}
	if input.Report.InputFormat != nil {
		prepared.inputFormat = *input.Report.InputFormat
	}
	if input.Report.SkippedEntries != nil {
		prepared.skippedEntries = *input.Report.SkippedEntries
	}
	return prepared, nil
}

// toRemediatedAdvisoryFilter maps exact-match package keys (grouped by matcher ecosystem)
// to the DAO filter so only advisories for those packages are fetched from the catalog.
func toRemediatedAdvisoryFilter(keys map[string][]string) dao.RemediatedAdvisoryFilter {
	return dao.RemediatedAdvisoryFilter{
		MavenPackageKeys:  keys[matcher.EcosystemJava],
		PythonPackageKeys: keys[matcher.EcosystemPython],
	}
}

// toCVEAdvisories converts remediated advisories into the enricher's input, mapping the
// repository content type to the matcher ecosystem used for package-name normalization.
func toCVEAdvisories(advisories []dao.RemediatedAdvisory) []cve.Advisory {
	out := make([]cve.Advisory, 0, len(advisories))
	for _, advisory := range advisories {
		ecosystem := ecosystemForContentType(advisory.ContentType)
		if ecosystem == "" {
			continue
		}
		for _, id := range advisory.Upstream {
			if !strings.HasPrefix(id, "CVE-") {
				continue
			}
			out = append(out, cve.Advisory{
				Ecosystem:      ecosystem,
				PackageName:    advisory.PackageName,
				AdvisoryID:     id,
				SeverityScore:  advisory.SeverityScore,
				PackageVersion: advisory.PackageVersion,
			})
		}
	}
	return out
}

func ecosystemForContentType(contentType string) string {
	switch contentType {
	case config.ContentTypeMaven:
		return matcher.EcosystemJava
	case config.ContentTypePython:
		return matcher.EcosystemPython
	default:
		return ""
	}
}
