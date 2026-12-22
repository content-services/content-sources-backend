package backfill

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type services struct {
	deliveryEnabled func(string) error
	applyRegistry   func(partner, artifact, osv, vex string) error
	openHandler     func(string) (jfrog_bridge.PartnerHandler, error)
	openSource      func(catalogRow) (ecosystem, error)
	fetchVersions   func(context.Context, Input, catalogRow, zerolog.Logger) ([]versionRow, error)
	fetchAdvisories func(context.Context, Input, catalogRow, zerolog.Logger) ([]advisoryRow, error)
	loadLocal       func(dir, corrections string) (localIndex, error)
	now             func() time.Time
	credentials     func()
}

func defaultServices(in Input) services {
	return services{
		deliveryEnabled: jfrog_bridge.DeliveryEnabled,
		applyRegistry:   jfrog_bridge.UseCatalogRegistry,
		openHandler: func(name string) (jfrog_bridge.PartnerHandler, error) {
			jfrog_bridge.SetDeliverOut(in.Out)
			return jfrog_bridge.Handler(name)
		},
		openSource:      newEcosystem,
		fetchVersions:   fetchVersions,
		fetchAdvisories: fetchAdvisories,
		loadLocal:       loadLocal,
		now:             time.Now,
		credentials:     logCredentials,
	}
}

// Run selects one partner and one repository, builds the release list, and delivers it.
func Run(ctx context.Context, in Input) error {
	defer jfrog_bridge.SetDeliverOut("")
	return execute(ctx, in, defaultServices(in))
}

func execute(ctx context.Context, in Input, svc services) error {
	if in.APIURL == "" {
		in.APIURL = defaultAPIURL
	}
	if err := refuseOperator("api url", in.APIURL); err != nil {
		return err
	}
	if err := refuseOperator("dir", in.Dir); err != nil {
		return err
	}
	if err := refuseOperator("corrections", in.Corrections); err != nil {
		return err
	}
	if err := refuseOperator("out", in.Out); err != nil {
		return err
	}
	row, err := selectRepository(in.Repository)
	if err != nil {
		return err
	}
	if err := svc.deliveryEnabled(in.Partner); err != nil {
		return err
	}
	rule, ok := channelRules[row.Channel]
	if !ok {
		return fmt.Errorf("%s is not enabled", row.Channel)
	}
	svc.credentials()
	if err := svc.applyRegistry(in.Partner, row.artifactBase(), row.osvBase(), row.vexBase()); err != nil {
		return err
	}

	logger := jfrog_bridge.PartnerLog(in.Partner)
	local, err := svc.loadLocal(in.Dir, in.Corrections)
	if err != nil {
		return err
	}
	versions, err := svc.fetchVersions(ctx, in, row, logger)
	if err != nil {
		return err
	}
	advisories, err := svc.fetchAdvisories(ctx, in, row, logger)
	if err != nil {
		return err
	}
	source, err := svc.openSource(row)
	if err != nil {
		return err
	}
	releases := joinReleases(source, versions, advisories)
	for _, purl := range local.purls() {
		found := false
		for _, rel := range releases {
			if rel.Purl == purl {
				found = true
				break
			}
		}
		if !found {
			logger.Error().Str("purl", purl).Msg(purl)
			return fmt.Errorf("local purl is not on the release list")
		}
	}
	if !in.upload() {
		logCounts(logger, releases)
		problems := 0
		for _, rel := range releases {
			status, errText := documentStatus(ctx, source, rel, rule, local.winning(rel.Purl))
			logRelease(logger, in, rel, status, errText, nil, time.Time{})
			if documentProblem(status, errText) {
				problems++
			}
		}
		if problems > 0 {
			return fmt.Errorf("%d releases have a missing document or a non-public VEX id", problems)
		}
		return nil
	}

	handler, err := svc.openHandler(in.Partner)
	if err != nil {
		return err
	}
	deliverer, ok := handler.(jfrog_bridge.Deliverer)
	if !ok {
		return fmt.Errorf("partner delivery is not enabled")
	}
	calls := 0
	var classes []string
	successSeen := false
	for _, rel := range releases {
		if in.Limit > 0 && calls >= in.Limit {
			break
		}
		docs, status, errText, fatal := prepare(ctx, source, rel, rule, local.winning(rel.Purl))
		if fatal != nil {
			logRelease(logger, in, rel, "failed", fatal.Error(), nil, time.Time{})
			return fatal
		}
		if status != "" {
			logRelease(logger, in, rel, status, errText, nil, time.Time{})
			continue
		}
		drel := jfrog_bridge.DeliveryRelease{
			Purl:        rel.Purl,
			GroupID:     rel.GroupID,
			ArtifactID:  rel.ArtifactID,
			Version:     rel.Version,
			BaseVersion: rel.BaseVersion,
			Ecosystem:   rel.Ecosystem,
			CVEsFixed:   rel.CVEsFixed,
			Checksums:   rel.Checksums,
		}
		keys, derr := deliverer.Deliver(ctx, drel, docs)
		calls++
		if derr != nil {
			logRelease(logger, in, rel, "failed", derr.Error(), nil, time.Time{})
			if !successSeen {
				classes = append(classes, failureClass(derr))
				if class, stop := stopClass(classes); stop {
					return fmt.Errorf("stopped after 20 %s failures", class)
				}
			}
			continue
		}
		successSeen = true
		status = "delivered"
		at := svc.now().UTC()
		if in.Out != "" {
			status = "written"
			at = time.Time{}
		}
		logRelease(logger, in, rel, status, "", keys, at)
	}
	return nil
}

func prepare(ctx context.Context, source ecosystem, rel Release, rule channelRule, local *localDoc) (jfrog_bridge.DeliveryDocs, string, string, error) {
	if status, why := skipKnown(rel, rule, local); status != "" {
		return jfrog_bridge.DeliveryDocs{}, status, why, nil
	}
	sums, err := source.Checksums(ctx, rel)
	if err != nil {
		return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), err
	}
	rel.Checksums = sums
	files, err := source.Artifacts(ctx, rel)
	if err != nil {
		return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
	}
	docs := jfrog_bridge.DeliveryDocs{Files: files}
	if local != nil {
		docs.SBOM = local.sbom
		if rule.RequireVEX {
			docs.VEX = local.vex
			docs.VEXName = local.vexName
		}
	} else {
		sbom, err := source.SBOM(ctx, rel)
		if err != nil {
			return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
		}
		docs.SBOM = sbom
		if rule.RequireSBOM && len(sbom) == 0 {
			return jfrog_bridge.DeliveryDocs{}, "skipped", "missing SBOM", nil
		}
		if rule.ReadVEX {
			vex, err := source.VEX(ctx, rel, sbom)
			if err != nil {
				return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
			}
			docs.VEX = vex.Data
			docs.VEXName = vex.Name
			docs.VEXTimestamp = vex.Timestamp
			docs.VEXCVEID = vex.CVEID
			docs.VEXFromPulp = len(vex.Data) > 0
		}
	}
	if rule.RequireSBOM && len(docs.SBOM) == 0 {
		return jfrog_bridge.DeliveryDocs{}, "skipped", "missing SBOM", nil
	}
	if rule.RequireVEX && len(docs.VEX) == 0 {
		return jfrog_bridge.DeliveryDocs{}, "skipped", "missing VEX", nil
	}
	if len(docs.VEX) > 0 {
		bad, err := nonPublicVEXID(docs.VEX)
		if err != nil {
			return jfrog_bridge.DeliveryDocs{}, "failed", err.Error(), nil
		}
		if bad != "" {
			return jfrog_bridge.DeliveryDocs{}, "failed", fmt.Sprintf("vex id %s is not a public CVE", bad), nil
		}
	}
	return docs, "", "", nil
}

func skipKnown(rel Release, rule channelRule, local *localDoc) (string, string) {
	if rule.RequireVEX && len(rel.CVEsFixed) == 0 && (local == nil || !local.hasVEX) {
		return "skipped", "no public CVE"
	}
	if local == nil {
		return "", ""
	}
	if rule.RequireSBOM && !local.hasSBOM {
		return "skipped", "missing SBOM"
	}
	if rule.RequireVEX && !local.hasVEX {
		return "skipped", "missing VEX"
	}
	return "", ""
}

// documentStatus reads the SBOM and the VEX only. It does not fetch JARs,
// build a zip, or open a partner client. Limit does not apply here.
func documentStatus(ctx context.Context, source ecosystem, rel Release, rule channelRule, local *localDoc) (string, string) {
	if status, why := skipKnown(rel, rule, local); status != "" {
		return status, why
	}
	var sbom, vex []byte
	if local != nil {
		sbom = local.sbom
		if rule.ReadVEX || rule.RequireVEX {
			vex = local.vex
		}
	} else {
		var err error
		sbom, err = source.SBOM(ctx, rel)
		if err != nil {
			return "failed", err.Error()
		}
		if rule.ReadVEX {
			got, err := source.VEX(ctx, rel, sbom)
			if err != nil {
				return "failed", err.Error()
			}
			vex = got.Data
		}
	}
	if rule.RequireSBOM && len(sbom) == 0 {
		return "skipped", "missing SBOM"
	}
	if rule.RequireVEX && len(vex) == 0 {
		return "skipped", "missing VEX"
	}
	if len(vex) > 0 {
		bad, err := nonPublicVEXID(vex)
		if err != nil {
			return "failed", err.Error()
		}
		if bad != "" {
			return "failed", fmt.Sprintf("vex id %s is not a public CVE", bad)
		}
	}
	return "dry-run", ""
}

func documentProblem(status, why string) bool {
	if status == "failed" {
		return true
	}
	return status == "skipped" && (why == "missing SBOM" || why == "missing VEX")
}

func logCounts(logger zerolog.Logger, releases []Release) {
	packages := map[string]struct{}{}
	cves := map[string]struct{}{}
	empty := 0
	for _, rel := range releases {
		packages[rel.PackageName] = struct{}{}
		if len(rel.CVEsFixed) == 0 {
			empty++
		}
		for _, id := range rel.CVEsFixed {
			cves[id] = struct{}{}
		}
	}
	logger.Info().
		Int("release_count", len(releases)).
		Int("package_count", len(packages)).
		Int("cve_count", len(cves)).
		Int("empty_cves_fixed", empty).
		Msg("backfill counts")
}

func logRelease(logger zerolog.Logger, in Input, rel Release, status, errText string, keys []string, at time.Time) {
	event := logger.Info().
		Str("repository", in.Repository).
		Str("purl", rel.Purl).
		Str("gav", rel.GAV).
		Str("status", status)
	if status == "delivered" && !at.IsZero() {
		event = event.Time("delivered_at", at.UTC())
	}
	if status == "failed" || status == "skipped" {
		event = event.Str("error", errText)
	}
	if len(keys) > 0 {
		event = event.Strs("keys", keys)
	}
	event.Msg("release")
}

func nonPublicVEXID(data []byte) (string, error) {
	var doc struct {
		Vulnerabilities []struct {
			ID string `json:"id"`
		} `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("parse VEX: %w", err)
	}
	for _, vuln := range doc.Vulnerabilities {
		if vuln.ID == "" {
			continue
		}
		if !jfrog_bridge.IsPublicCVE(vuln.ID) {
			return vuln.ID, nil
		}
	}
	return "", nil
}

func logCredentials() {
	if !config.LoadedConfig.Loaded {
		logState("clients.lightwell_api.client_id", "")
		logState("clients.lightwell_api.client_secret", "")
		return
	}
	cfg := config.Get()
	logState("clients.lightwell_api.client_id", cfg.Clients.LightwellAPI.ClientID)
	logState("clients.lightwell_api.client_secret", cfg.Clients.LightwellAPI.ClientSecret)
	logState("clients.lightwell.username", cfg.Clients.Lightwell.Username)
	logState("clients.lightwell.password", cfg.Clients.Lightwell.Password)
	logState("sonatype_bridge.s3.url", cfg.SonatypeBridge.S3.URL)
	logState("sonatype_bridge.s3.name", cfg.SonatypeBridge.S3.Name)
	logState("sonatype_bridge.s3.region", cfg.SonatypeBridge.S3.Region)
	logState("sonatype_bridge.s3.access_key", cfg.SonatypeBridge.S3.AccessKey)
	logState("sonatype_bridge.s3.secret_key", cfg.SonatypeBridge.S3.SecretKey)
	logState("jfrog_bridge.catalog_token", cfg.JFrogBridge.CatalogToken)
}

func logState(name, value string) {
	state := "unset"
	if value != "" {
		state = "set"
	}
	log.Info().Str("credential", name).Str("state", state).Msg("credential")
}
