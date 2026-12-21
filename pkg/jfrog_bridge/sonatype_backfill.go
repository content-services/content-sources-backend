package jfrog_bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/package-url/packageurl-go"
)

const (
	remediatedArtifactBase    = "https://packages.redhat.com/lightwell/java/remediated"
	remediatedVEXBase         = "https://packages.redhat.com/lightwell/vex/java/remediated"
	backfillActionsFile       = "backfill-actions.json"
	backfillRepositoryName    = "java-backport-landing"
	mavenFlatCursorPagination = "cursor"
	correctionsActionsFile    = "vex-sbom-actions.json"
	correctionsGroupAFile     = "LWLP-6380-wrong-base-version/group-a/vex-sbom-actions.json"
	withdrawnLog4jGAV         = "org.apache.logging.log4j:log4j:2.7.0.rhlw-00001"
)

// errBackfillGap means this version has no SBOM or no VEX after the merge.
// The command skips that version.
var errBackfillGap = errors.New("backfill gap")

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

// RunSonatypeBackfill sends the merged Sonatype batch. The batch starts from
// the java-backport-landing flat list. A corrections file wins over a dir file,
// and a dir file wins over Pulp. Each winning file is used whole. A colleague
// version stays in the batch when the flat list does not contain it. A Pulp-only
// version stays only when its own SBOM and a matching VEX both exist. A version
// with no SBOM or no VEX is skipped. limit above zero stops after that many
// versions. out writes each payload and does not open S3. apply false, with no
// out, builds each zip, logs the object keys, and does not open S3.
func RunSonatypeBackfill(ctx context.Context, dir, corrections, out string, apply bool, limit int) error {
	cfg := loadSonatypeConfig()
	cfg.RegistryURL = remediatedArtifactBase
	cfg.RegistryVEXURL = remediatedVEXBase
	cfg.RegistryOSVURL = ""

	fmtPresence("registry password", cfg.RegistryPassword)
	fmtPresence("s3 secret", cfg.S3SecretKey)

	if err := refuseBackfillInputs(dir, corrections, out, cfg); err != nil {
		return err
	}
	if cfg.RegistryUsername == "" || cfg.RegistryPassword == "" {
		return fmt.Errorf("clients.lightwell username or password is unset")
	}

	local, err := loadLocalReleases(dir)
	if err != nil {
		return err
	}
	corrected, err := loadCorrectionReleases(corrections)
	if err != nil {
		return err
	}
	client := newRegistryClient(cfg.registryConfig)
	src, ok := client.(sonatypeSource)
	if !ok {
		return fmt.Errorf("registry client cannot list the remediated repository")
	}
	openS3 := func() (S3Uploader, error) { return newS3Uploader(cfg) }
	return runSonatypeBackfill(ctx, src, local, corrected, out, apply, limit, openS3)
}

func fmtPresence(label, value string) {
	state := "unset"
	if value != "" {
		state = "set"
	}
	fmt.Printf("%s: %s\n", label, state)
}

func runSonatypeBackfill(ctx context.Context, src sonatypeSource, dirDocs, correctionDocs map[string]localRelease, out string, apply bool, limit int, openS3 func() (S3Uploader, error)) error {
	if limit < 0 {
		return fmt.Errorf("limit must be zero or greater")
	}
	listed, err := src.listPrimaryJARs(ctx)
	if err != nil {
		return err
	}
	releases, err := backfillCandidates(listed, dirDocs, correctionDocs)
	if err != nil {
		return err
	}
	if limit > 0 && len(releases) > limit {
		releases = releases[:limit]
	}

	var s3 S3Uploader
	if apply && out == "" {
		s3, err = openS3()
		if err != nil {
			return err
		}
	}

	dirMatched, correctionMatched := 0, 0
	for _, rem := range releases {
		key := gavKey(rem)
		if _, ok := correctionDocs[key]; ok {
			correctionMatched++
			continue
		}
		if _, ok := dirDocs[key]; ok {
			dirMatched++
		}
	}
	logger := partnerLog(sonatypePartnerName)
	logger.Info().
		Int("releases", len(releases)).
		Int("limit", limit).
		Int("local", dirMatched).
		Int("corrections", correctionMatched).
		Msg("backfill")

	failed := 0
	for _, rem := range releases {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := gavKey(rem)
		if backfillWithdrawn(key) {
			logBackfillRelease(key, "skipped", "", "LWLP-6964 withdrawal", nil)
			continue
		}
		docs := backfillDocsFor(correctionDocs, dirDocs, key)
		if docs == nil {
			docs, err = resolvePulpBackfillDocs(ctx, src, rem)
			if errors.Is(err, errBackfillGap) {
				logBackfillRelease(key, "skipped", "", err.Error(), nil)
				continue
			}
			if err != nil {
				failed++
				logBackfillRelease(key, "failed", "", err.Error(), nil)
				continue
			}
		}
		if err := incompleteBackfillDocs(docs); err != nil {
			logBackfillRelease(key, "skipped", "", err.Error(), nil)
			continue
		}
		keys, err := deliverSonatypeBackfill(ctx, src, s3, rem, docs, out)
		if err != nil {
			failed++
			logBackfillRelease(key, "failed", "", err.Error(), keys)
			continue
		}
		switch {
		case out != "":
			logBackfillRelease(key, "written", "", "", keys)
		case apply:
			logBackfillRelease(key, "delivered", time.Now().UTC().Format(time.RFC3339Nano), "", keys)
		default:
			logBackfillRelease(key, "dry-run", "", "", keys)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d releases failed", failed)
	}
	return nil
}

func backfillWithdrawn(key string) bool {
	return key == withdrawnLog4jGAV
}

// backfillDocsFor returns the winning whole document. Corrections win over dir.
// A nil result means the version is not in either colleague list.
func backfillDocsFor(correctionDocs, dirDocs map[string]localRelease, key string) *localRelease {
	if hit, ok := correctionDocs[key]; ok {
		return &hit
	}
	if hit, ok := dirDocs[key]; ok {
		return &hit
	}
	return nil
}

func incompleteBackfillDocs(docs *localRelease) error {
	if docs == nil || len(docs.sbom) == 0 {
		return fmt.Errorf("%w: no SBOM", errBackfillGap)
	}
	if docs.vexName == "" || len(docs.vex) == 0 {
		return fmt.Errorf("%w: no VEX", errBackfillGap)
	}
	return nil
}

func resolvePulpBackfillDocs(ctx context.Context, src sonatypeSource, rem Remediation) (*localRelease, error) {
	sbom, err := src.fetchBOM(ctx, rem.GroupID, rem.ArtifactID, rem.Version)
	if err != nil {
		var statusErr *httpStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: no SBOM", errBackfillGap)
		}
		return nil, err
	}
	if len(sbom) == 0 {
		return nil, fmt.Errorf("%w: no SBOM", errBackfillGap)
	}
	name, vex, err := resolveBackfillVEX(ctx, src, rem, sbom, nil)
	if err != nil {
		if backfillVEXMissing(err) {
			return nil, fmt.Errorf("%w: no VEX", errBackfillGap)
		}
		return nil, err
	}
	return &localRelease{sbom: sbom, vexName: name, vex: vex}, nil
}

func backfillVEXMissing(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "has no CVE ids") ||
		strings.Contains(msg, "no VEX file") ||
		strings.Contains(msg, "no document matches") ||
		strings.Contains(msg, "no CVE IDs")
}

// backfillCandidates is the merged set: every colleague version, plus every
// Pulp version. Pulp-only versions that have no SBOM or no VEX are removed
// later, when the documents are resolved.
func backfillCandidates(listed []Remediation, dirDocs, correctionDocs map[string]localRelease) ([]Remediation, error) {
	byKey := make(map[string]Remediation, len(listed)+len(dirDocs)+len(correctionDocs))
	for _, rem := range listed {
		byKey[gavKey(rem)] = rem
	}
	for _, docs := range []map[string]localRelease{dirDocs, correctionDocs} {
		for key := range docs {
			if _, ok := byKey[key]; ok {
				continue
			}
			rem, err := remediationFromGAVKey(key)
			if err != nil {
				return nil, err
			}
			byKey[key] = rem
		}
	}
	if len(byKey) == 0 {
		return nil, fmt.Errorf("remediated repository has no primary JARs")
	}
	out := make([]Remediation, 0, len(byKey))
	for _, rem := range byKey {
		out = append(out, rem)
	}
	sort.Slice(out, func(i, j int) bool {
		return gavKey(out[i]) < gavKey(out[j])
	})
	return out, nil
}

func remediationFromGAVKey(key string) (Remediation, error) {
	group, rest, ok := strings.Cut(key, ":")
	artifact, version, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 || group == "" || artifact == "" || version == "" {
		return Remediation{}, fmt.Errorf("invalid gav %s", key)
	}
	return Remediation{GroupID: group, ArtifactID: artifact, Version: version}, nil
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

func deliverSonatypeBackfill(ctx context.Context, src sonatypeSource, s3 S3Uploader, rem Remediation, local *localRelease, out string) ([]string, error) {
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
	zipData, err := fetchBackfillZip(ctx, src, rem)
	if err != nil {
		return nil, err
	}
	if out != "" {
		if err := writeBackfillOut(out, rem, keys, zipData, vexData, sbom); err != nil {
			return nil, err
		}
		return keys, nil
	}
	if s3 == nil {
		return keys, nil
	}
	uploaded, missed := uploadBackfillObjects(ctx, s3, keys, zipData, vexData, sbom)
	if len(missed) > 0 {
		return uploaded, fmt.Errorf("not uploaded: %s", strings.Join(missed, ", "))
	}
	return uploaded, nil
}

func uploadBackfillObjects(ctx context.Context, s3 S3Uploader, keys []string, zipData, vexData, sbom []byte) (uploaded, missed []string) {
	items := []struct {
		key  string
		body []byte
		root bool
	}{
		{keys[0], zipData, false},
		{keys[1], vexData, true},
		{keys[2], sbom, false},
	}
	for _, item := range items {
		var err error
		if item.root {
			err = s3.UploadRootFile(ctx, item.key, item.body, "application/json")
		} else if item.key == keys[0] {
			err = s3.UploadFile(ctx, item.key, item.body, "application/zip")
		} else {
			err = s3.UploadFile(ctx, item.key, item.body, "application/json")
		}
		if err != nil {
			missed = append(missed, item.key)
			logger := partnerLog(sonatypePartnerName)
			logger.Info().Str("key", item.key).Str("error", err.Error()).Msg("backfill object not uploaded")
			continue
		}
		uploaded = append(uploaded, item.key)
	}
	return uploaded, missed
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
	data, err := c.getOptionalWithRetry(ctx, bomURL)
	if err != nil {
		return nil, fmt.Errorf("fetch SBOM: %w", err)
	}
	return data, nil
}

func (c *httpRegistryClient) listPrimaryJARs(ctx context.Context) ([]Remediation, error) {
	base, err := url.Parse(c.registryURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("invalid remediated registry url")
	}
	domain := strings.Split(strings.Trim(base.Path, "/"), "/")[0]
	if domain == "" {
		return nil, fmt.Errorf("remediated registry url has no domain")
	}
	repoURL := fmt.Sprintf("%s://%s/api/pulp/%s/api/v3/repositories/maven/maven/?name=%s&limit=20",
		base.Scheme, base.Host, domain, url.QueryEscape(backfillRepositoryName))
	data, err := c.getWithRetry(ctx, repoURL)
	if err != nil {
		return nil, fmt.Errorf("list maven repository %s: %w", backfillRepositoryName, err)
	}
	href, err := mavenRepositoryHref(data, backfillRepositoryName)
	if err != nil {
		return nil, err
	}
	pageURL := fmt.Sprintf("%s://%s%s/packages/flat/?pagination=%s",
		base.Scheme, base.Host, strings.TrimRight(href, "/"), mavenFlatCursorPagination)
	seen := map[string]struct{}{}
	seenPages := map[string]struct{}{}
	var out []Remediation
	for pageURL != "" {
		if _, dup := seenPages[pageURL]; dup {
			return nil, fmt.Errorf("maven flat packages cursor page repeated")
		}
		seenPages[pageURL] = struct{}{}
		data, err = c.getWithRetry(ctx, pageURL)
		if err != nil {
			return nil, fmt.Errorf("list maven flat packages: %w", err)
		}
		page, next, err := remediationsFromFlatPage(data)
		if err != nil {
			return nil, err
		}
		for _, rem := range page {
			key := gavKey(rem)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, rem)
		}
		pageURL, err = flatPageURL(base, next)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func mavenRepositoryHref(data []byte, name string) (string, error) {
	var page struct {
		Results []struct {
			Name string `json:"name"`
			Href string `json:"pulp_href"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return "", fmt.Errorf("parse maven repository list: %w", err)
	}
	var href string
	matches := 0
	for _, row := range page.Results {
		if row.Name != name {
			continue
		}
		matches++
		href = row.Href
	}
	if matches != 1 || !strings.HasPrefix(href, "/") {
		return "", fmt.Errorf("maven repository %s was not found", name)
	}
	return href, nil
}

func remediationsFromFlatPage(data []byte) ([]Remediation, string, error) {
	var page struct {
		Next    *string `json:"next"`
		Results []struct {
			GroupID    string `json:"group_id"`
			ArtifactID string `json:"artifact_id"`
			Version    string `json:"version"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, "", fmt.Errorf("parse maven flat packages: %w", err)
	}
	var out []Remediation
	for _, row := range page.Results {
		if row.GroupID == "" || row.ArtifactID == "" || row.Version == "" {
			continue
		}
		if refusedLocation(row.GroupID) || refusedLocation(row.ArtifactID) || refusedLocation(row.Version) {
			continue
		}
		out = append(out, Remediation{GroupID: row.GroupID, ArtifactID: row.ArtifactID, Version: row.Version})
	}
	next := ""
	if page.Next != nil {
		next = *page.Next
	}
	return out, next, nil
}

func flatPageURL(base *url.URL, next string) (string, error) {
	if next == "" {
		return "", nil
	}
	parsed, err := url.Parse(next)
	if err != nil || (parsed.Path == "" && parsed.RawQuery == "" && parsed.Host == "") {
		return "", fmt.Errorf("invalid maven flat packages page url")
	}
	if parsed.Host == "" {
		parsed.Scheme = base.Scheme
		parsed.Host = base.Host
		return parsed.String(), nil
	}
	if parsed.Scheme != base.Scheme || parsed.Host != base.Host {
		return "", fmt.Errorf("maven flat packages page url leaves the registry host")
	}
	return parsed.String(), nil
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

// writeBackfillOut stores each file at its bucket key. A copy of dir into the
// bucket lands on the same paths --apply uploads.
func writeBackfillOut(dir string, rem Remediation, keys []string, zipData, vexData, sbom []byte) error {
	if len(keys) != 3 {
		return fmt.Errorf("backfill output requires 3 object keys")
	}
	if err := writeOutFile(dir, keys[0], zipData); err != nil {
		return err
	}
	if err := writeOutFile(dir, keys[2], sbom); err != nil {
		return err
	}
	if err := writeOutFile(dir, keys[1], vexData); err != nil {
		return err
	}
	return appendBackfillManifest(dir, gavKey(rem), keys[0], keys[2], keys[1])
}

func writeOutFile(dir, rel string, data []byte) error {
	full, err := withinDir(dir, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return err
	}
	return os.WriteFile(full, data, 0o600)
}

func appendBackfillManifest(dir, gav, zipRel, sbomRel, vexRel string) error {
	full, err := withinDir(dir, "manifest.tsv")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		if _, err := file.WriteString("gav\tzip\tsbom\tvex\n"); err != nil {
			return err
		}
	}
	line := strings.Join([]string{
		gav,
		filepath.ToSlash(zipRel),
		filepath.ToSlash(sbomRel),
		filepath.ToSlash(vexRel),
	}, "\t")
	_, err = fmt.Fprintln(file, line)
	return err
}

type correctionBuild struct {
	Build       string          `json:"build"`
	Module      string          `json:"module"`
	VexAdd      json.RawMessage `json:"vex_add"`
	SBOMReplace json.RawMessage `json:"sbom_replace"`
}

type correctionVEX struct {
	Path   string `json:"path"`
	Module string `json:"module"`
}

type correctionSBOM struct {
	Path string `json:"path"`
}

type correctionPair struct {
	rem      Remediation
	sbomPath string
	vexPath  string
}

// loadCorrectionReleases reads the corrected SBOM and VEX named by the root
// vex-sbom-actions.json and by the LWLP-6380 group A file. It does not read
// original/, osv/, checksum sidecars, or .asc files.
func loadCorrectionReleases(dir string) (map[string]localRelease, error) {
	if dir == "" {
		return nil, nil
	}
	out := map[string]localRelease{}
	root := filepath.Join(dir, correctionsActionsFile)
	if err := loadOneCorrectionFile(root, true, out); err != nil {
		return nil, err
	}
	groupA := filepath.Join(dir, filepath.FromSlash(correctionsGroupAFile))
	if err := loadOneCorrectionFile(groupA, false, out); err != nil {
		return nil, err
	}
	return out, nil
}

func loadOneCorrectionFile(path string, perBuild bool, out map[string]localRelease) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var actions struct {
		Builds []correctionBuild `json:"builds"`
	}
	if err := json.Unmarshal(raw, &actions); err != nil {
		return fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	actionsDir := filepath.Dir(path)
	for _, build := range actions.Builds {
		vexes, err := decodeActionList[correctionVEX](build.VexAdd)
		if err != nil {
			return fmt.Errorf("parse vex_add in %s: %w", filepath.Base(path), err)
		}
		sboms, err := decodeActionList[correctionSBOM](build.SBOMReplace)
		if err != nil {
			return fmt.Errorf("parse sbom_replace in %s: %w", filepath.Base(path), err)
		}
		buildDir, err := correctionBuildDir(actionsDir, build.Build, perBuild)
		if err != nil {
			return err
		}
		pairs, err := correctionPairs(build, vexes, sboms, perBuild)
		if err != nil {
			return err
		}
		for _, pair := range pairs {
			rel, err := readCorrectionPair(buildDir, pair)
			if err != nil {
				return err
			}
			key := gavKey(pair.rem)
			if _, dup := out[key]; dup {
				return fmt.Errorf("duplicate correction %s", key)
			}
			out[key] = rel
		}
	}
	return nil
}

func decodeActionList[T any](raw json.RawMessage) ([]T, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("actions entry is empty")
	}
	if raw[0] == '[' {
		var items []T
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		return items, nil
	}
	var item T
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	return []T{item}, nil
}

func correctionBuildDir(actionsDir, build string, perBuild bool) (string, error) {
	if !perBuild {
		return actionsDir, nil
	}
	if build == "" || strings.Contains(build, "..") || strings.ContainsAny(build, `/\`) {
		return "", fmt.Errorf("correction build %q is not a directory name", build)
	}
	return filepath.Join(actionsDir, build), nil
}

func correctionPairs(build correctionBuild, vexes []correctionVEX, sboms []correctionSBOM, perBuild bool) ([]correctionPair, error) {
	if !perBuild {
		if build.Module == "" {
			return nil, fmt.Errorf("correction build has no module")
		}
		if len(vexes) != 1 || len(sboms) != 1 {
			return nil, fmt.Errorf("correction module %s needs one SBOM and one VEX", build.Module)
		}
		rem, err := remediationFromColonModule(build.Module)
		if err != nil {
			return nil, err
		}
		return []correctionPair{{rem: rem, sbomPath: sboms[0].Path, vexPath: vexes[0].Path}}, nil
	}
	if len(vexes) == 0 || len(vexes) != len(sboms) {
		return nil, fmt.Errorf("correction build %s SBOM and VEX counts differ", build.Build)
	}
	used := make([]bool, len(sboms))
	pairs := make([]correctionPair, 0, len(vexes))
	for _, vex := range vexes {
		module := vex.Module
		if module == "" {
			module = build.Module
		}
		rem, err := remediationFromColonModule(module)
		if err != nil {
			return nil, err
		}
		idx := matchCorrectionSBOM(sboms, used, rem)
		if idx < 0 {
			return nil, fmt.Errorf("correction build %s has no SBOM for %s", build.Build, gavKey(rem))
		}
		used[idx] = true
		pairs = append(pairs, correctionPair{rem: rem, sbomPath: sboms[idx].Path, vexPath: vex.Path})
	}
	return pairs, nil
}

func matchCorrectionSBOM(sboms []correctionSBOM, used []bool, rem Remediation) int {
	suffix := "/" + rem.ArtifactID + "-" + rem.Version + ".bom.json"
	for i, sbom := range sboms {
		if used[i] || ignoredCorrectionPath(sbom.Path) {
			continue
		}
		slash := filepath.ToSlash(sbom.Path)
		if strings.HasSuffix(slash, suffix) {
			return i
		}
	}
	return -1
}

func remediationFromColonModule(module string) (Remediation, error) {
	if strings.HasPrefix(module, "pkg:") {
		return remediationFromModule(module)
	}
	name, version, ok := strings.Cut(module, "@")
	group, artifact, ok2 := strings.Cut(name, ":")
	if !ok || !ok2 || group == "" || artifact == "" || version == "" || strings.Contains(artifact, ":") {
		return Remediation{}, fmt.Errorf("module %q is not a maven coordinate", module)
	}
	return Remediation{GroupID: group, ArtifactID: artifact, Version: version}, nil
}

func readCorrectionPair(buildDir string, pair correctionPair) (localRelease, error) {
	if ignoredCorrectionPath(pair.sbomPath) || ignoredCorrectionPath(pair.vexPath) {
		return localRelease{}, fmt.Errorf("refusing correction path for %s", gavKey(pair.rem))
	}
	_, sbom, err := readCorrectedFile(buildDir, "sbom", pair.sbomPath)
	if err != nil {
		return localRelease{}, err
	}
	vexPath, vex, err := readCorrectedFile(buildDir, "vex", pair.vexPath)
	if err != nil {
		return localRelease{}, err
	}
	return localRelease{sbom: sbom, vexName: filepath.Base(vexPath), vex: vex}, nil
}

func readCorrectedFile(buildDir, kind, pulpPath string) (string, []byte, error) {
	base := filepath.Base(pulpPath)
	if base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return "", nil, fmt.Errorf("correction file %q is not a file name", pulpPath)
	}
	full, err := withinDir(buildDir, filepath.Join("corrected", kind, base))
	if err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", nil, fmt.Errorf("read corrected %s %s: %w", kind, base, err)
	}
	return full, data, nil
}

func ignoredCorrectionPath(rel string) bool {
	slash := strings.ToLower(filepath.ToSlash(rel))
	base := strings.ToLower(filepath.Base(slash))
	if strings.HasSuffix(base, ".asc") {
		return true
	}
	for _, ext := range []string{".md5", ".sha1", ".sha256", ".sha512"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == "original" || seg == "osv" {
			return true
		}
	}
	return false
}

func refuseBackfillInputs(dir, corrections, out string, cfg sonatypeConfig) error {
	checks := []string{dir, corrections, out, cfg.RegistryURL, cfg.RegistryVEXURL, cfg.S3URL}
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
