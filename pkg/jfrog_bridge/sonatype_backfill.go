package jfrog_bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/content-services/content-sources-backend/pkg/external_repos/vulnerability_parser"
	"github.com/package-url/packageurl-go"
)

const (
	remediatedArtifactBase = "https://packages.redhat.com/lightwell/java/remediated"
	remediatedVEXBase      = "https://packages.redhat.com/lightwell/vex/java/remediated"
	backfillActionsFile    = "backfill-actions.json"
)

// sonatypeSource is the registry surface the backfill uses. SBOM reads return
// the document only. This backfill does not download a signature or an OSV file.
type sonatypeSource interface {
	FetchJAR(ctx context.Context, groupID, artifactID, version string) (body []byte, sha256hex string, err error)
	FetchPOM(ctx context.Context, groupID, artifactID, version string) ([]byte, error)
	FetchClassifier(ctx context.Context, groupID, artifactID, version, classifier string) ([]byte, error)
	FetchVEX(ctx context.Context, cveIDs []string, groupID, artifactID, version, serialNumber string, sbomTime time.Time) (VEXDocument, error)
	fetchBOM(ctx context.Context, groupID, artifactID, version string) ([]byte, error)
	listPrimaryJARs(ctx context.Context) ([]Remediation, error)
}

// localRelease is one SBOM and one VEX file from the local drop.
type localRelease struct {
	sbom    []byte
	vexName string
	vex     []byte
}

type backfillActions struct {
	Builds []struct {
		Module string `json:"module"`
		SBOM   struct {
			File string `json:"file"`
		} `json:"sbom"`
		VEX struct {
			File string `json:"file"`
		} `json:"vex"`
	} `json:"builds"`
}

// RunSonatypeBackfill sends every primary JAR in the remediated repository to
// Sonatype. A local SBOM and VEX from dir replace the Pulp documents when the
// release matches. apply false logs the object keys and does not open S3.
func RunSonatypeBackfill(ctx context.Context, dir string, apply bool) error {
	cfg := loadSonatypeConfig()
	cfg.RegistryURL = remediatedArtifactBase
	cfg.RegistryVEXURL = remediatedVEXBase
	cfg.RegistryOSVURL = ""

	fmtPresence("registry password", cfg.RegistryPassword)
	fmtPresence("s3 secret", cfg.S3SecretKey)

	if err := refuseBackfillInputs(dir, cfg); err != nil {
		return err
	}
	if cfg.RegistryUsername == "" || cfg.RegistryPassword == "" {
		return fmt.Errorf("clients.lightwell username or password is unset")
	}

	local, err := loadLocalReleases(dir)
	if err != nil {
		return err
	}
	client := newRegistryClient(cfg.registryConfig)
	src, ok := client.(sonatypeSource)
	if !ok {
		return fmt.Errorf("registry client cannot list the remediated repository")
	}
	openS3 := func() (S3Uploader, error) { return newS3Uploader(cfg) }
	return runSonatypeBackfill(ctx, src, local, apply, openS3)
}

func fmtPresence(label, value string) {
	state := "unset"
	if value != "" {
		state = "set"
	}
	fmt.Printf("%s: %s\n", label, state)
}

func runSonatypeBackfill(ctx context.Context, src sonatypeSource, local map[string]localRelease, apply bool, openS3 func() (S3Uploader, error)) error {
	releases, err := src.listPrimaryJARs(ctx)
	if err != nil {
		return err
	}
	if len(releases) == 0 {
		return fmt.Errorf("remediated repository has no primary JARs")
	}
	sort.Slice(releases, func(i, j int) bool {
		return gavKey(releases[i]) < gavKey(releases[j])
	})

	var s3 S3Uploader
	if apply {
		s3, err = openS3()
		if err != nil {
			return err
		}
	}

	matched := 0
	for _, rem := range releases {
		if _, ok := local[gavKey(rem)]; ok {
			matched++
		}
	}
	logger := partnerLog(sonatypePartnerName)
	logger.Info().
		Int("releases", len(releases)).
		Int("local", matched).
		Msg("backfill")

	failed := 0
	for _, rem := range releases {
		if err := ctx.Err(); err != nil {
			return err
		}
		var docs *localRelease
		if hit, ok := local[gavKey(rem)]; ok {
			docs = &hit
		}
		keys, err := deliverSonatypeBackfill(ctx, src, s3, rem, docs)
		if err != nil {
			failed++
			logBackfillRelease(gavKey(rem), "failed", "", err.Error(), nil)
			continue
		}
		if apply {
			logBackfillRelease(gavKey(rem), "delivered", time.Now().UTC().Format(time.RFC3339Nano), "", keys)
			continue
		}
		logBackfillRelease(gavKey(rem), "dry-run", "", "", keys)
	}
	if failed > 0 {
		return fmt.Errorf("%d releases failed", failed)
	}
	return nil
}

func logBackfillRelease(gav, status, deliveredAt, errText string, keys []string) {
	logger := partnerLog(sonatypePartnerName)
	ev := logger.Info().
		Str("gav", gav).
		Str("status", status).
		Strs("keys", keys)
	if deliveredAt != "" {
		ev = ev.Str("delivered_at", deliveredAt)
	}
	if errText != "" {
		ev = ev.Str("error", errText)
	}
	ev.Msg("backfill")
}

func deliverSonatypeBackfill(ctx context.Context, src sonatypeSource, s3 S3Uploader, rem Remediation, local *localRelease) ([]string, error) {
	sbom, err := resolveBackfillSBOM(ctx, src, rem, local)
	if err != nil {
		return nil, err
	}
	coords, err := parseBOMCoordinates(sbom, rem)
	if err != nil {
		return nil, err
	}
	if err := validateCoordinates(coords, rem); err != nil {
		return nil, err
	}
	vexName, vexData, err := resolveBackfillVEX(ctx, src, rem, sbom, local)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(strings.ToLower(vexName), ".asc") {
		return nil, fmt.Errorf("refusing signature %s", vexName)
	}
	keys := sonatypeObjectKeys(coords, vexName)
	for _, key := range keys {
		if strings.HasSuffix(strings.ToLower(key), ".asc") || refusedLocation(key) {
			return nil, fmt.Errorf("refusing object key %s", key)
		}
	}
	if s3 == nil {
		return keys, nil
	}

	zipData, err := fetchBackfillZip(ctx, src, rem)
	if err != nil {
		return nil, err
	}
	if err := s3.UploadFile(ctx, keys[0], zipData, "application/zip"); err != nil {
		return nil, fmt.Errorf("upload bundle: %w", err)
	}
	if err := s3.UploadRootFile(ctx, keys[1], vexData, "application/json"); err != nil {
		return nil, fmt.Errorf("upload VEX %s: %w", vexName, err)
	}
	if err := s3.UploadFile(ctx, keys[2], sbom, "application/json"); err != nil {
		return nil, fmt.Errorf("upload SBOM: %w", err)
	}
	return keys, nil
}

func sonatypeObjectKeys(coords bomCoordinates, vexName string) []string {
	keyBase := fmt.Sprintf("%s/%s-%s", bundleBasePath(coords), coords.Name, coords.Version)
	return []string{keyBase + ".zip", vexDir + "/" + vexName, keyBase + ".bom.json"}
}

func resolveBackfillSBOM(ctx context.Context, src sonatypeSource, rem Remediation, local *localRelease) ([]byte, error) {
	if local != nil {
		return local.sbom, nil
	}
	sbom, err := src.fetchBOM(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	if err != nil {
		return nil, err
	}
	return sbom, nil
}

func resolveBackfillVEX(ctx context.Context, src sonatypeSource, rem Remediation, sbom []byte, local *localRelease) (string, []byte, error) {
	if local != nil {
		return local.vexName, local.vex, nil
	}
	cves, err := cvesFromSBOM(sbom, rem)
	if err != nil {
		return "", nil, err
	}
	serial, err := sbomSerialNumber(sbom)
	if err != nil {
		return "", nil, err
	}
	doc, err := src.FetchVEX(ctx, cves, rem.GroupID, rem.ArtifactID, rem.Version, serial, sbomTimestamp(sbom))
	if err != nil {
		return "", nil, err
	}
	name, err := sonatypeVEXName(doc)
	if err != nil {
		return "", nil, err
	}
	return name, doc.Data, nil
}

func fetchBackfillZip(ctx context.Context, src sonatypeSource, rem Remediation) ([]byte, error) {
	jarData, _, err := src.FetchJAR(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	if err != nil {
		return nil, fmt.Errorf("fetch JAR: %w", err)
	}
	pomData, err := src.FetchPOM(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	if err != nil {
		return nil, fmt.Errorf("fetch POM: %w", err)
	}
	files := []bundleFile{
		{Name: fmt.Sprintf("%s-%s.jar", rem.ArtifactID, rem.Version), Data: jarData},
		{Name: fmt.Sprintf("%s-%s.pom", rem.ArtifactID, rem.Version), Data: pomData},
	}
	for _, classifier := range optionalClassifiers {
		data, err := src.FetchClassifier(ctx, rem.GroupID, rem.ArtifactID, rem.Version, classifier)
		if err != nil {
			return nil, fmt.Errorf("fetch %s JAR: %w", classifier, err)
		}
		if data == nil {
			continue
		}
		files = append(files, bundleFile{
			Name: fmt.Sprintf("%s-%s-%s.jar", rem.ArtifactID, rem.Version, classifier),
			Data: data,
		})
	}
	zipData, err := buildBundleZip(files)
	if err != nil {
		return nil, err
	}
	return zipData, nil
}

func (c *httpRegistryClient) fetchBOM(ctx context.Context, groupID, artifactID, version string) ([]byte, error) {
	bomURL := fmt.Sprintf("%s/%s/%s/%s/%s-%s.bom.json",
		c.registryURL, groupPath(groupID), artifactID, version, artifactID, version)
	data, err := c.getWithRetry(ctx, bomURL)
	if err != nil {
		return nil, fmt.Errorf("fetch SBOM: %w", err)
	}
	return data, nil
}

func (c *httpRegistryClient) listPrimaryJARs(ctx context.Context) ([]Remediation, error) {
	data, err := c.getWithRetry(ctx, c.registryURL+"/PULP_MANIFEST")
	if err != nil {
		return nil, fmt.Errorf("fetch remediated PULP_MANIFEST: %w", err)
	}
	return remediationsFromManifest(data), nil
}

func remediationsFromManifest(data []byte) []Remediation {
	seen := make(map[string]struct{})
	var out []Remediation
	for _, entry := range vulnerability_parser.ParseManifest(data) {
		rem, ok := remediationFromJarPath(entry.Filename)
		if !ok {
			continue
		}
		if refusedLocation(entry.Filename) {
			continue
		}
		key := gavKey(rem)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, rem)
	}
	return out
}

// remediationFromJarPath accepts a primary JAR path
// {group}/{artifact}/{version}/{artifact}-{version}.jar.
func remediationFromJarPath(path string) (Remediation, bool) {
	path = strings.TrimPrefix(strings.TrimPrefix(path, "./"), "/")
	parts := strings.Split(path, "/")
	if len(parts) < 4 {
		return Remediation{}, false
	}
	file := parts[len(parts)-1]
	version := parts[len(parts)-2]
	artifact := parts[len(parts)-3]
	if file != artifact+"-"+version+".jar" {
		return Remediation{}, false
	}
	group := strings.Join(parts[:len(parts)-3], ".")
	if group == "" || artifact == "" || version == "" {
		return Remediation{}, false
	}
	return Remediation{GroupID: group, ArtifactID: artifact, Version: version}, true
}

func loadLocalReleases(dir string) (map[string]localRelease, error) {
	raw, err := os.ReadFile(filepath.Join(dir, backfillActionsFile))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", backfillActionsFile, err)
	}
	var actions backfillActions
	if err := json.Unmarshal(raw, &actions); err != nil {
		return nil, fmt.Errorf("parse %s: %w", backfillActionsFile, err)
	}
	out := make(map[string]localRelease, len(actions.Builds))
	for _, build := range actions.Builds {
		rem, err := remediationFromModule(build.Module)
		if err != nil {
			return nil, err
		}
		sbomPath, err := withinDir(dir, build.SBOM.File)
		if err != nil {
			return nil, err
		}
		vexPath, err := withinDir(dir, build.VEX.File)
		if err != nil {
			return nil, err
		}
		sbom, err := os.ReadFile(sbomPath)
		if err != nil {
			return nil, fmt.Errorf("read SBOM %s: %w", build.SBOM.File, err)
		}
		vex, err := os.ReadFile(vexPath)
		if err != nil {
			return nil, fmt.Errorf("read VEX %s: %w", build.VEX.File, err)
		}
		key := gavKey(rem)
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate local release %s", key)
		}
		out[key] = localRelease{sbom: sbom, vexName: filepath.Base(vexPath), vex: vex}
	}
	return out, nil
}

func remediationFromModule(module string) (Remediation, error) {
	parsed, err := packageurl.FromString(module)
	if err != nil || parsed.Type != "maven" || parsed.Namespace == "" || parsed.Name == "" || parsed.Version == "" {
		return Remediation{}, fmt.Errorf("module %q is not a maven purl", module)
	}
	return Remediation{GroupID: parsed.Namespace, ArtifactID: parsed.Name, Version: parsed.Version}, nil
}

func withinDir(dir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", fmt.Errorf("local path %q is not inside the directory", rel)
	}
	if refusedLocation(rel) {
		return "", fmt.Errorf("refusing local path %s", rel)
	}
	full := filepath.Join(dir, rel)
	relTo, err := filepath.Rel(dir, full)
	if err != nil || relTo == ".." || strings.HasPrefix(relTo, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("local path %q escapes the directory", rel)
	}
	return full, nil
}

func refuseBackfillInputs(dir string, cfg sonatypeConfig) error {
	checks := []string{dir, cfg.RegistryURL, cfg.RegistryVEXURL, cfg.S3URL}
	for _, value := range checks {
		if refusedLocation(value) {
			return fmt.Errorf("refusing location %s", value)
		}
	}
	return nil
}

func refusedLocation(value string) bool {
	lower := strings.ToLower(value)
	return strings.Contains(lower, "predisclosure") ||
		strings.Contains(lower, "-demo") ||
		strings.Contains(lower, "/demo") ||
		strings.Contains(lower, "demo=true")
}

type sbomCVEDocument struct {
	Components []struct {
		Group    string `json:"group"`
		Name     string `json:"name"`
		Version  string `json:"version"`
		Pedigree struct {
			Patches []struct {
				Resolves []struct {
					ID string `json:"id"`
				} `json:"resolves"`
			} `json:"patches"`
		} `json:"pedigree"`
	} `json:"components"`
	Vulnerabilities []struct {
		ID string `json:"id"`
	} `json:"vulnerabilities"`
}

func cvesFromSBOM(sbom []byte, rem Remediation) ([]string, error) {
	var doc sbomCVEDocument
	if err := json.Unmarshal(sbom, &doc); err != nil {
		return nil, fmt.Errorf("parse SBOM CVEs: %w", err)
	}
	seen := make(map[string]struct{})
	var cves []string
	for _, comp := range doc.Components {
		if len(doc.Components) > 1 && (comp.Name != rem.ArtifactID || comp.Version != rem.Version || (comp.Group != "" && comp.Group != rem.GroupID)) {
			continue
		}
		for _, patch := range comp.Pedigree.Patches {
			for _, resolved := range patch.Resolves {
				cves = appendCVE(cves, seen, resolved.ID)
			}
		}
	}
	for _, vuln := range doc.Vulnerabilities {
		cves = appendCVE(cves, seen, vuln.ID)
	}
	if len(cves) == 0 {
		return nil, fmt.Errorf("SBOM %s has no CVE ids for VEX lookup", gavKey(rem))
	}
	return cves, nil
}

func appendCVE(cves []string, seen map[string]struct{}, id string) []string {
	if !cvePattern.MatchString(id) {
		return cves
	}
	if _, ok := seen[id]; ok {
		return cves
	}
	seen[id] = struct{}{}
	return append(cves, id)
}
