package jfrog_bridge

// Builds the two files JFrog receives for one Lightwell Maven jar from its
// canonical Pulp SBOM and CycloneDX VEX (LWLP-4567):
//
//  1. The JFrog SBOM <artifactId>-<version>.bom.json: CycloneDX 1.7 with the
//     JFrog Vendor Artifact Profile 1.0 fields and JFrog's 2026-12
//     source-distribution rule. It carries no VEX statements.
//  2. The CSAF VEX <advisory id, lower case>.json: a CSAF 2.0 csaf_vex with
//     the statements of the canonical CycloneDX VEX.
//
// JFrog links the two files by purl. The reference implementation is
// build_jfrog_files.py in LWLP-7291; the canonical files are not changed.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/package-url/packageurl-go"
)

const (
	jfrogProfileVersion  = "1.0"
	jfrogLicenseRefOwner = "RedHatLightwell"
	upstreamMavenURL     = "https://repo1.maven.org/maven2"
	securityContactURL   = "https://access.redhat.com/security/team/contact/"
	osvRecordURLFormat   = "https://github.com/project-lightwell/lightwell-osv/blob/main/advisories/%s.json"
	csafEngineName       = "Lightwell CycloneDX VEX to CSAF converter"
	csafEngineVersion    = "0.1.0"
	csafLegalDisclaimer  = "This content is licensed under the Creative Commons Attribution 4.0 International License " +
		"(https://creativecommons.org/licenses/by/4.0/). If you distribute this content, or a modified " +
		"version of it, you must provide attribution to Red Hat Inc. and provide a link to the original."
)

var (
	lightwellProducer = json.RawMessage(`{"name":"Red Hat Lightwell","url":["https://www.redhat.com"]}`)
	jfrogBridgeTool   = json.RawMessage(`{"type":"application","name":"content-sources-backend",` +
		`"description":"Lightwell JFrog bridge: builds the JFrog SBOM and CSAF VEX from the canonical SBOM and VEX"}`)

	ghsaPattern        = regexp.MustCompile(`GHSA(?:-[23456789cfghjmpqrvwx]{4}){3}`)
	badURLChars        = regexp.MustCompile(`[\s\\\x00-\x1f\x7f]`)
	licenseRefBadChars = regexp.MustCompile(`[^A-Za-z0-9.-]+`)
	csafFileNameBad    = regexp.MustCompile(`[^a-z0-9+\-]+`)
)

// CycloneDX analysis -> CSAF product_status (CSAF 2.0 3.2.3.9) and flags (3.2.3.5).
var (
	vexStateToCSAFStatus = map[string]string{
		"resolved":               "fixed",
		"resolved_with_pedigree": "fixed",
		"not_affected":           "known_not_affected",
		"false_positive":         "known_not_affected",
		"exploitable":            "known_affected",
		"in_triage":              "under_investigation",
	}
	vexJustificationToCSAFFlag = map[string]string{
		"code_not_present":                "vulnerable_code_not_present",
		"code_not_reachable":              "vulnerable_code_not_in_execute_path",
		"requires_configuration":          "vulnerable_code_cannot_be_controlled_by_adversary",
		"requires_dependency":             "component_not_present",
		"requires_environment":            "vulnerable_code_cannot_be_controlled_by_adversary",
		"protected_by_compiler":           "inline_mitigations_already_exist",
		"protected_at_runtime":            "inline_mitigations_already_exist",
		"protected_at_perimeter":          "inline_mitigations_already_exist",
		"protected_by_mitigating_control": "inline_mitigations_already_exist",
	}
	vexResponseToCSAFRemediation = map[string]string{
		"update":               "vendor_fix",
		"rollback":             "vendor_fix",
		"workaround_available": "workaround",
		"will_not_fix":         "no_fix_planned",
		"can_not_fix":          "none_available",
	}
	cvssMethodToVersion = map[string]string{"CVSSv31": "3.1", "CVSSv3": "3.0"}
)

// csafReferencePatterns label known reference URLs. The canonical VEX titles
// every non-NVD link "Upstream security advisory", including Red Hat's CVE page.
var csafReferencePatterns = []struct {
	pattern *regexp.Regexp
	summary func(m map[string]string) string
}{
	{regexp.MustCompile(`^https://nvd\.nist\.gov/vuln/detail/(?P<id>[^/?#]+)$`),
		func(m map[string]string) string { return "NVD entry for " + m["id"] }},
	{regexp.MustCompile(`^https://access\.redhat\.com/security/cve/(?P<id>[^/?#]+)$`),
		func(m map[string]string) string { return "Red Hat CVE page for " + m["id"] }},
	{regexp.MustCompile(`^https://github\.com/advisories/(?P<id>GHSA-[^/?#]+)$`),
		func(m map[string]string) string { return "GitHub Advisory Database " + m["id"] }},
	{regexp.MustCompile(`^https://github\.com/(?P<repo>[^/]+/[^/]+)/security/advisories/(?P<id>GHSA-[^/?#]+)$`),
		func(m map[string]string) string {
			return "Upstream security advisory " + m["id"] + " (" + m["repo"] + ")"
		}},
}

// DocumentMappingError means the canonical SBOM or VEX can't be turned into
// conforming JFrog documents. The release is reported, not uploaded.
type DocumentMappingError struct {
	msg string
}

func (e *DocumentMappingError) Error() string { return "JFrog documents: " + e.msg }

func mappingErrorf(format string, args ...any) error {
	return &DocumentMappingError{msg: fmt.Sprintf(format, args...)}
}

// --- canonical CycloneDX input

type cdxBOM struct {
	SerialNumber string         `json:"serialNumber"`
	Version      int            `json:"version"`
	Metadata     cdxMetadata    `json:"metadata"`
	Components   []cdxComponent `json:"components"`
}

type cdxMetadata struct {
	Timestamp    string          `json:"timestamp"`
	Supplier     json.RawMessage `json:"supplier"`
	Manufacturer json.RawMessage `json:"manufacturer"`
	Tools        json.RawMessage `json:"tools"`
	Properties   []cdxProperty   `json:"properties"`
	Component    *cdxComponent   `json:"component"`
}

type cdxComponent struct {
	Type     string          `json:"type"`
	BOMRef   string          `json:"bom-ref"`
	Supplier json.RawMessage `json:"supplier"`
	Group    string          `json:"group"`
	Name     string          `json:"name"`
	Version  string          `json:"version"`
	Purl     string          `json:"purl"`
	Hashes   []cdxHash       `json:"hashes"`
	Licenses []cdxLicense    `json:"licenses"`
	Pedigree *cdxPedigree    `json:"pedigree"`
}

type cdxHash struct {
	Alg     string `json:"alg"`
	Content string `json:"content"`
}

type cdxLicense struct {
	Expression string `json:"expression"`
	License    *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"license"`
}

type cdxPedigree struct {
	Ancestors []json.RawMessage `json:"ancestors,omitempty"`
	Variants  json.RawMessage   `json:"variants,omitempty"`
	Commits   json.RawMessage   `json:"commits,omitempty"`
	Patches   json.RawMessage   `json:"patches,omitempty"`
	Notes     json.RawMessage   `json:"notes,omitempty"`
}

type cdxProperty struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}

type cdxExternalReference struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type cdxVEX struct {
	Metadata struct {
		Timestamp string `json:"timestamp"`
		Component *struct {
			BOMRef string `json:"bom-ref"`
			Purl   string `json:"purl"`
		} `json:"component"`
	} `json:"metadata"`
	Vulnerabilities []cdxVulnerability `json:"vulnerabilities"`
}

type cdxVulnerability struct {
	ID      string     `json:"id"`
	Source  *cdxSource `json:"source"`
	Affects []struct {
		Ref string `json:"ref"`
	} `json:"affects"`
	Analysis struct {
		State         string   `json:"state"`
		Justification string   `json:"justification"`
		Response      []string `json:"response"`
		Detail        string   `json:"detail"`
	} `json:"analysis"`
	Ratings []struct {
		Method   string       `json:"method"`
		Score    *json.Number `json:"score"`
		Severity string       `json:"severity"`
		Vector   string       `json:"vector"`
	} `json:"ratings"`
	References []struct {
		Source *cdxSource `json:"source"`
	} `json:"references"`
	Advisories []struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	} `json:"advisories"`
	Recommendation string `json:"recommendation"`
	Published      string `json:"published"`
}

type cdxSource struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// --- JFrog SBOM output

type jfrogSBOM struct {
	Schema       string             `json:"$schema"`
	BOMFormat    string             `json:"bomFormat"`
	SpecVersion  string             `json:"specVersion"`
	SerialNumber string             `json:"serialNumber"`
	Version      int                `json:"version"`
	Metadata     jfrogSBOMMetadata  `json:"metadata"`
	Compositions []jfrogComposition `json:"compositions"`
}

type jfrogSBOMMetadata struct {
	Timestamp    string                     `json:"timestamp"`
	Supplier     json.RawMessage            `json:"supplier"`
	Manufacturer json.RawMessage            `json:"manufacturer"`
	Tools        map[string]json.RawMessage `json:"tools"`
	Properties   []cdxProperty              `json:"properties"`
	Component    jfrogSubject               `json:"component"`
}

type jfrogSubject struct {
	Type               string                 `json:"type"`
	BOMRef             string                 `json:"bom-ref"`
	Supplier           json.RawMessage        `json:"supplier"`
	Group              string                 `json:"group"`
	Name               string                 `json:"name"`
	Version            string                 `json:"version"`
	Hashes             []cdxHash              `json:"hashes"`
	Licenses           []jfrogLicense         `json:"licenses,omitempty"`
	Purl               string                 `json:"purl"`
	ExternalReferences []cdxExternalReference `json:"externalReferences"`
	Properties         []cdxProperty          `json:"properties"`
	Pedigree           jfrogPedigree          `json:"pedigree"`
}

type jfrogLicense struct {
	Expression      string `json:"expression"`
	Acknowledgement string `json:"acknowledgement"`
}

type jfrogPedigree struct {
	Ancestors []map[string]json.RawMessage `json:"ancestors"`
	Variants  json.RawMessage              `json:"variants,omitempty"`
	Commits   json.RawMessage              `json:"commits,omitempty"`
	Patches   json.RawMessage              `json:"patches,omitempty"`
	Notes     json.RawMessage              `json:"notes,omitempty"`
}

type jfrogComposition struct {
	Aggregate       string   `json:"aggregate"`
	Vulnerabilities []string `json:"vulnerabilities"`
}

// jfrogDocuments are the files the bridge uploads to JFrog for one jar.
type jfrogDocuments struct {
	SBOM         []byte
	CSAF         []byte
	CSAFFileName string
	// LicenseExpression is the subject's single SPDX expression, empty
	// when the canonical SBOM declares no license.
	LicenseExpression string
}

// jfrogDocumentInput is what the bridge supplies to build the documents.
type jfrogDocumentInput struct {
	SBOM []byte
	// VEXRevisions are the canonical VEX documents for this SBOM, oldest
	// first. The last one holds the current statements.
	VEXRevisions []VEXDocument
	AdvisoryID   string
	// RepositoryBase serves the jar, e.g.
	// https://packages.redhat.com/lightwell/java/remediated.
	RepositoryBase string
	// VEXBase serves the canonical VEX files.
	VEXBase string
	// Now is the JFrog SBOM metadata.timestamp.
	Now time.Time
}

// buildJFrogDocuments builds the JFrog SBOM and the CSAF VEX.
func buildJFrogDocuments(in jfrogDocumentInput) (jfrogDocuments, error) {
	var sbom cdxBOM
	if err := json.Unmarshal(in.SBOM, &sbom); err != nil {
		return jfrogDocuments{}, mappingErrorf("parse SBOM: %v", err)
	}
	subject, err := sbomSubject(sbom)
	if err != nil {
		return jfrogDocuments{}, err
	}
	if len(in.VEXRevisions) == 0 {
		return jfrogDocuments{}, mappingErrorf("no VEX document")
	}
	revisions := make([]cdxVEX, len(in.VEXRevisions))
	for i, doc := range in.VEXRevisions {
		dec := json.NewDecoder(bytes.NewReader(doc.Data))
		dec.UseNumber()
		if err := dec.Decode(&revisions[i]); err != nil {
			return jfrogDocuments{}, mappingErrorf("parse VEX %s: %v", doc.Filename, err)
		}
		if err := checkVEXMatches(revisions[i], sbom, subject); err != nil {
			return jfrogDocuments{}, mappingErrorf("VEX %s: %v", doc.Filename, err)
		}
	}
	repositoryBase := strings.TrimRight(in.RepositoryBase, "/")
	if err := checkPlainURL(repositoryBase); err != nil {
		return jfrogDocuments{}, mappingErrorf("source-distribution %v", err)
	}

	jsbom, expression, err := buildJFrogSBOM(sbom, subject, repositoryBase, in.Now)
	if err != nil {
		return jfrogDocuments{}, err
	}
	current := in.VEXRevisions[len(in.VEXRevisions)-1]
	vexURL, err := vexFileURL(strings.TrimRight(in.VEXBase, "/"), current.Filename)
	if err != nil {
		return jfrogDocuments{}, mappingErrorf("VEX URL: %v", err)
	}
	csaf, err := buildCSAF(subject, revisions, in.AdvisoryID, repositoryBase, vexURL)
	if err != nil {
		return jfrogDocuments{}, err
	}

	sbomJSON, err := marshalDocument(jsbom)
	if err != nil {
		return jfrogDocuments{}, fmt.Errorf("marshal JFrog SBOM: %w", err)
	}
	csafJSON, err := marshalSortedKeys(csaf)
	if err != nil {
		return jfrogDocuments{}, fmt.Errorf("marshal CSAF: %w", err)
	}
	return jfrogDocuments{
		SBOM:              sbomJSON,
		CSAF:              csafJSON,
		CSAFFileName:      csafFileName(in.AdvisoryID),
		LicenseExpression: expression,
	}, nil
}

// sbomSubject returns metadata.component (LWLP-7805 shape) or, for SBOMs
// released earlier, the only entry of components[].
func sbomSubject(sbom cdxBOM) (cdxComponent, error) {
	var subject cdxComponent
	switch {
	case sbom.Metadata.Component != nil:
		if len(sbom.Components) > 0 {
			return cdxComponent{}, mappingErrorf("SBOM has both metadata.component and components[]")
		}
		subject = *sbom.Metadata.Component
	case len(sbom.Components) == 1:
		subject = sbom.Components[0]
	default:
		return cdxComponent{}, mappingErrorf("SBOM without metadata.component must have exactly one component, has %d", len(sbom.Components))
	}
	if sbom.SerialNumber == "" {
		return cdxComponent{}, mappingErrorf("SBOM serialNumber is empty")
	}
	for label, v := range map[string]string{"bom-ref": subject.BOMRef, "group": subject.Group, "name": subject.Name, "version": subject.Version} {
		if v == "" {
			return cdxComponent{}, mappingErrorf("SBOM subject %s is empty", label)
		}
	}
	purl, err := packageurl.FromString(subject.Purl)
	if err != nil {
		return cdxComponent{}, mappingErrorf("SBOM subject purl %q: %v", subject.Purl, err)
	}
	if purl.Type != packageurl.TypeMaven {
		return cdxComponent{}, mappingErrorf("SBOM subject purl type %q: only Maven jars are supported", purl.Type)
	}
	return subject, nil
}

// bomLink is the BOM-Link to a component: urn:cdx:<serial>/<version>#<bom-ref>.
func bomLink(serial string, version int, bomRef string) string {
	return "urn:cdx:" + strings.TrimPrefix(serial, "urn:uuid:") + "/" + strconv.Itoa(version) + "#" + percentEncodeAll(bomRef)
}

// percentEncodeAll encodes every byte other than A-Z a-z 0-9 - _ . ~
// (Python's quote(s, safe="")).
func percentEncodeAll(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// checkVEXMatches checks that a VEX belongs to the SBOM subject: same purl
// and bom-ref, and every statement affects exactly the subject's BOM-Link.
func checkVEXMatches(vex cdxVEX, sbom cdxBOM, subject cdxComponent) error {
	comp := vex.Metadata.Component
	if comp == nil {
		return fmt.Errorf("no metadata.component")
	}
	if comp.Purl != subject.Purl {
		return fmt.Errorf("metadata.component.purl %q differs from the SBOM subject purl %q", comp.Purl, subject.Purl)
	}
	if comp.BOMRef != subject.BOMRef {
		return fmt.Errorf("metadata.component.bom-ref %q differs from the SBOM subject bom-ref %q", comp.BOMRef, subject.BOMRef)
	}
	if vex.Metadata.Timestamp == "" {
		return fmt.Errorf("no metadata.timestamp")
	}
	version := sbom.Version
	if version == 0 {
		version = 1
	}
	want := bomLink(sbom.SerialNumber, version, subject.BOMRef)
	for _, vuln := range vex.Vulnerabilities {
		if len(vuln.Affects) != 1 || vuln.Affects[0].Ref != want {
			refs := make([]string, len(vuln.Affects))
			for i, a := range vuln.Affects {
				refs[i] = a.Ref
			}
			return fmt.Errorf("%s: affects %v is not the SBOM subject BOM-Link %s", vuln.ID, refs, want)
		}
	}
	return nil
}

// checkPlainURL applies JFrog's rule for source-distribution: a plain
// http(s) URL with a host, at most 1024 characters, with no query, fragment,
// user information, backslash, whitespace or control character.
func checkPlainURL(raw string) error {
	var problems []string
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q: %v", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		problems = append(problems, "scheme is not http(s)")
	}
	if u.Hostname() == "" {
		problems = append(problems, "no host")
	}
	if len(raw) > 1024 {
		problems = append(problems, "longer than 1024 characters")
	}
	if u.RawQuery != "" || strings.Contains(raw, "?") {
		problems = append(problems, "has a query")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		problems = append(problems, "has a fragment")
	}
	if u.User != nil {
		problems = append(problems, "has user information")
	}
	if badURLChars.MatchString(raw) {
		problems = append(problems, "has a backslash, whitespace or control character")
	}
	if len(problems) > 0 {
		return fmt.Errorf("%q: %s", raw, strings.Join(problems, ", "))
	}
	return nil
}

// csafFileName is the CSAF 2.0 section 5.1 file name: lower case, runs of
// characters other than a-z, 0-9, + and - replaced by _.
func csafFileName(trackingID string) string {
	return csafFileNameBad.ReplaceAllString(strings.ToLower(trackingID), "_") + ".json"
}

// mavenFilePath is <group path>/<name>/<version>/<file> for the file a purl
// with these qualifiers names.
func mavenFilePath(group, name, version string, qualifiers map[string]string) string {
	ext := qualifiers["type"]
	if ext == "" {
		ext = "jar"
	}
	file := name + "-" + version
	if classifier := qualifiers["classifier"]; classifier != "" {
		file += "-" + classifier
	}
	return groupPath(group) + "/" + name + "/" + version + "/" + file + "." + ext
}

func purlQualifiers(raw string) (map[string]string, error) {
	p, err := packageurl.FromString(raw)
	if err != nil {
		return nil, err
	}
	return p.Qualifiers.Map(), nil
}

// licenseExpression turns the canonical license list into one SPDX
// expression. A license name without an SPDX id becomes a LicenseRef term;
// NOASSERTION is skipped. It returns "" when no license is declared.
func licenseExpression(licenses []cdxLicense) string {
	var terms []string
	for _, entry := range licenses {
		if entry.Expression != "" {
			if strings.Contains(entry.Expression, " ") {
				terms = append(terms, "("+entry.Expression+")")
			} else {
				terms = append(terms, entry.Expression)
			}
			continue
		}
		if entry.License == nil {
			continue
		}
		switch {
		case entry.License.ID != "":
			terms = append(terms, entry.License.ID)
		case entry.License.Name != "" && entry.License.Name != "NOASSERTION":
			ref := strings.Trim(licenseRefBadChars.ReplaceAllString(entry.License.Name, "-"), "-")
			terms = append(terms, "LicenseRef-"+jfrogLicenseRefOwner+"-"+ref)
		}
	}
	if len(terms) > 1 {
		bridgeLog().Warn().Strs("licenses", terms).Msg("review: several licenses joined with AND")
	}
	return strings.Join(terms, " AND ")
}

func rawOrDefault(values ...json.RawMessage) json.RawMessage {
	for _, v := range values {
		if len(v) > 0 && string(v) != "null" {
			return v
		}
	}
	return nil
}

// buildJFrogSBOM builds the JFrog SBOM; it also returns the subject's
// license expression ("" when none).
func buildJFrogSBOM(sbom cdxBOM, subject cdxComponent, repositoryBase string, now time.Time) (jfrogSBOM, string, error) {
	qualifiers, err := purlQualifiers(subject.Purl)
	if err != nil {
		return jfrogSBOM{}, "", mappingErrorf("SBOM subject purl %q: %v", subject.Purl, err)
	}
	distribution := repositoryBase + "/" + mavenFilePath(subject.Group, subject.Name, subject.Version, qualifiers)

	var sha256 []cdxHash
	for _, h := range subject.Hashes {
		if h.Alg == "SHA-256" {
			sha256 = append(sha256, h)
		}
	}
	if len(sha256) != 1 {
		return jfrogSBOM{}, "", mappingErrorf("SBOM subject has %d SHA-256 hashes, needs exactly one", len(sha256))
	}

	pedigree, err := jfrogSubjectPedigree(subject.Pedigree)
	if err != nil {
		return jfrogSBOM{}, "", err
	}

	expression := licenseExpression(subject.Licenses)
	var licenses []jfrogLicense
	if expression != "" {
		licenses = []jfrogLicense{{Expression: expression, Acknowledgement: "declared"}}
	}

	compType := subject.Type
	if compType == "" {
		compType = "library"
	}

	tools := map[string]json.RawMessage{}
	if len(rawOrDefault(sbom.Metadata.Tools)) > 0 {
		if err := json.Unmarshal(sbom.Metadata.Tools, &tools); err != nil {
			return jfrogSBOM{}, "", mappingErrorf("SBOM metadata.tools: %v", err)
		}
	}
	var toolComponents []json.RawMessage
	if raw, ok := tools["components"]; ok {
		if err := json.Unmarshal(raw, &toolComponents); err != nil {
			return jfrogSBOM{}, "", mappingErrorf("SBOM metadata.tools.components: %v", err)
		}
	}
	toolComponents = append(toolComponents, jfrogBridgeTool)
	componentsJSON, err := json.Marshal(toolComponents)
	if err != nil {
		return jfrogSBOM{}, "", fmt.Errorf("marshal tools: %w", err)
	}
	tools["components"] = componentsJSON

	properties := []cdxProperty{{Name: "jfrog:vendor:profile", Value: jfrogProfileVersion}}
	for _, p := range sbom.Metadata.Properties {
		if !strings.HasPrefix(p.Name, "jfrog:vendor:") {
			properties = append(properties, p)
		}
	}

	return jfrogSBOM{
		Schema:      "http://cyclonedx.org/schema/bom-1.7.schema.json",
		BOMFormat:   "CycloneDX",
		SpecVersion: "1.7",
		// Stable for every revision of this file's SBOM, with no stored state.
		SerialNumber: "urn:uuid:" + uuid.NewSHA1(uuid.NameSpaceURL, []byte(distribution)).String(),
		Version:      1,
		Metadata: jfrogSBOMMetadata{
			Timestamp:    now.UTC().Format(time.RFC3339),
			Supplier:     rawOrDefault(sbom.Metadata.Supplier, lightwellProducer),
			Manufacturer: rawOrDefault(sbom.Metadata.Manufacturer, lightwellProducer),
			Tools:        tools,
			Properties:   properties,
			Component: jfrogSubject{
				Type:     compType,
				BOMRef:   subject.BOMRef,
				Supplier: rawOrDefault(subject.Supplier, sbom.Metadata.Supplier, lightwellProducer),
				Group:    subject.Group,
				Name:     subject.Name,
				Version:  subject.Version,
				Hashes:   []cdxHash{{Alg: "SHA-256", Content: sha256[0].Content}},
				Licenses: licenses,
				Purl:     subject.Purl,
				ExternalReferences: []cdxExternalReference{
					{Type: "distribution", URL: distribution},
					{Type: "source-distribution", URL: repositoryBase},
					{Type: "security-contact", URL: securityContactURL},
				},
				Properties: []cdxProperty{{Name: "jfrog:vendor:build_type", Value: "patch"}},
				Pedigree:   pedigree,
			},
		},
		// Profile 1.0 section 10.6 requires the declaration; the statements are in the CSAF.
		Compositions: []jfrogComposition{{Aggregate: "complete", Vulnerabilities: []string{}}},
	}, expression, nil
}

// jfrogSubjectPedigree keeps the one upstream ancestor, adding its Maven
// Central download URL, plus the canonical variants, commits, patches and notes.
func jfrogSubjectPedigree(pedigree *cdxPedigree) (jfrogPedigree, error) {
	if pedigree == nil || len(pedigree.Ancestors) != 1 {
		n := 0
		if pedigree != nil {
			n = len(pedigree.Ancestors)
		}
		return jfrogPedigree{}, mappingErrorf("SBOM subject has %d ancestors, needs exactly one", n)
	}
	var ancestor map[string]json.RawMessage
	if err := json.Unmarshal(pedigree.Ancestors[0], &ancestor); err != nil {
		return jfrogPedigree{}, mappingErrorf("SBOM subject ancestor: %v", err)
	}
	var coords struct {
		Group   string `json:"group"`
		Name    string `json:"name"`
		Version string `json:"version"`
		Purl    string `json:"purl"`
	}
	if err := json.Unmarshal(pedigree.Ancestors[0], &coords); err != nil {
		return jfrogPedigree{}, mappingErrorf("SBOM subject ancestor: %v", err)
	}
	if coords.Group == "" || coords.Name == "" || coords.Version == "" {
		return jfrogPedigree{}, mappingErrorf("SBOM subject ancestor needs group, name and version")
	}
	qualifiers, err := purlQualifiers(coords.Purl)
	if err != nil {
		return jfrogPedigree{}, mappingErrorf("SBOM subject ancestor purl %q: %v", coords.Purl, err)
	}
	var refs []json.RawMessage
	if raw, ok := ancestor["externalReferences"]; ok {
		if err := json.Unmarshal(raw, &refs); err != nil {
			return jfrogPedigree{}, mappingErrorf("SBOM subject ancestor externalReferences: %v", err)
		}
	}
	ref, err := json.Marshal(cdxExternalReference{
		Type: "distribution",
		URL:  upstreamMavenURL + "/" + mavenFilePath(coords.Group, coords.Name, coords.Version, qualifiers),
	})
	if err != nil {
		return jfrogPedigree{}, fmt.Errorf("marshal ancestor reference: %w", err)
	}
	refsJSON, err := json.Marshal(append(refs, ref))
	if err != nil {
		return jfrogPedigree{}, fmt.Errorf("marshal ancestor references: %w", err)
	}
	ancestor["externalReferences"] = refsJSON
	return jfrogPedigree{
		Ancestors: []map[string]json.RawMessage{ancestor},
		Variants:  pedigree.Variants,
		Commits:   pedigree.Commits,
		Patches:   pedigree.Patches,
		Notes:     pedigree.Notes,
	}, nil
}

// --- CSAF VEX output

type csafDocument struct {
	Document        csafDocumentMeta    `json:"document"`
	ProductTree     csafProductTree     `json:"product_tree"`
	Vulnerabilities []csafVulnerability `json:"vulnerabilities"`
}

type csafDocumentMeta struct {
	Category          string                 `json:"category"`
	CSAFVersion       string                 `json:"csaf_version"`
	Title             string                 `json:"title"`
	Lang              string                 `json:"lang"`
	Publisher         csafPublisher          `json:"publisher"`
	Tracking          csafTracking           `json:"tracking"`
	Distribution      csafDistribution       `json:"distribution"`
	AggregateSeverity *csafAggregateSeverity `json:"aggregate_severity,omitempty"`
	Notes             []csafNote             `json:"notes"`
	References        []csafReference        `json:"references"`
}

type csafPublisher struct {
	Category         string `json:"category"`
	Name             string `json:"name"`
	Namespace        string `json:"namespace"`
	ContactDetails   string `json:"contact_details"`
	IssuingAuthority string `json:"issuing_authority"`
}

type csafTracking struct {
	ID                 string         `json:"id"`
	InitialReleaseDate string         `json:"initial_release_date"`
	CurrentReleaseDate string         `json:"current_release_date"`
	Status             string         `json:"status"`
	Version            string         `json:"version"`
	RevisionHistory    []csafRevision `json:"revision_history"`
	Generator          csafGenerator  `json:"generator"`
}

type csafRevision struct {
	Date    string `json:"date"`
	Number  string `json:"number"`
	Summary string `json:"summary"`
}

type csafGenerator struct {
	Date   string `json:"date"`
	Engine struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"engine"`
}

type csafDistribution struct {
	TLP struct {
		Label string `json:"label"`
		URL   string `json:"url"`
	} `json:"tlp"`
}

type csafAggregateSeverity struct {
	Text string `json:"text"`
}

type csafNote struct {
	Category string `json:"category"`
	Title    string `json:"title"`
	Text     string `json:"text"`
}

type csafReference struct {
	Category string `json:"category"`
	Summary  string `json:"summary"`
	URL      string `json:"url"`
}

type csafProductTree struct {
	Branches []csafBranch `json:"branches"`
}

type csafBranch struct {
	Category string       `json:"category"`
	Name     string       `json:"name"`
	Branches []csafBranch `json:"branches,omitempty"`
	Product  *csafProduct `json:"product,omitempty"`
}

type csafProduct struct {
	Name                        string                 `json:"name"`
	ProductID                   string                 `json:"product_id"`
	ProductIdentificationHelper csafProductIdentHelper `json:"product_identification_helper"`
}

type csafProductIdentHelper struct {
	Purl   string           `json:"purl"`
	Hashes []csafFileHashes `json:"hashes"`
}

type csafFileHashes struct {
	Filename   string         `json:"filename"`
	FileHashes []csafFileHash `json:"file_hashes"`
}

type csafFileHash struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
}

type csafVulnerability struct {
	CVE           string              `json:"cve,omitempty"`
	IDs           []csafID            `json:"ids,omitempty"`
	Notes         []csafNote          `json:"notes"`
	ProductStatus map[string][]string `json:"product_status"`
	ReleaseDate   string              `json:"release_date,omitempty"`
	Flags         []csafFlag          `json:"flags,omitempty"`
	Threats       []csafThreat        `json:"threats,omitempty"`
	Remediations  []csafRemediation   `json:"remediations,omitempty"`
	Scores        []csafScore         `json:"scores,omitempty"`
	References    []csafReference     `json:"references,omitempty"`
}

type csafID struct {
	SystemName string `json:"system_name"`
	Text       string `json:"text"`
}

type csafFlag struct {
	Label      string   `json:"label"`
	ProductIDs []string `json:"product_ids"`
}

type csafThreat struct {
	Category   string   `json:"category"`
	Details    string   `json:"details"`
	ProductIDs []string `json:"product_ids"`
}

type csafRemediation struct {
	Category   string   `json:"category"`
	Details    string   `json:"details"`
	ProductIDs []string `json:"product_ids"`
	Date       string   `json:"date,omitempty"`
	URL        string   `json:"url,omitempty"`
}

type csafScore struct {
	CVSSv3   csafCVSSv3 `json:"cvss_v3"`
	Products []string   `json:"products"`
}

type csafCVSSv3 struct {
	Version      string      `json:"version"`
	VectorString string      `json:"vectorString"`
	BaseScore    json.Number `json:"baseScore"`
	BaseSeverity string      `json:"baseSeverity"`
}

// buildCSAF builds the CSAF VEX. Each canonical VEX revision is one CSAF
// revision; the statements are those of the newest one.
func buildCSAF(subject cdxComponent, revisions []cdxVEX, advisoryID, repositoryBase, vexURL string) (csafDocument, error) {
	if advisoryID == "" {
		return csafDocument{}, mappingErrorf("no advisory ID")
	}
	qualifiers, err := purlQualifiers(subject.Purl)
	if err != nil {
		return csafDocument{}, mappingErrorf("SBOM subject purl %q: %v", subject.Purl, err)
	}
	group, name, version := subject.Group, subject.Name, subject.Version
	filePath := mavenFilePath(group, name, version, qualifiers)
	fileDir, fileName := filePath[:strings.LastIndex(filePath, "/")], filePath[strings.LastIndex(filePath, "/")+1:]
	productID := group + ":" + name + ":" + version
	var sha256 string
	for _, h := range subject.Hashes {
		if h.Alg == "SHA-256" {
			sha256 = h.Content
			break
		}
	}
	ancestorVersion := ""
	if subject.Pedigree != nil && len(subject.Pedigree.Ancestors) > 0 {
		var a struct {
			Version string `json:"version"`
		}
		_ = json.Unmarshal(subject.Pedigree.Ancestors[0], &a)
		ancestorVersion = a.Version
	}

	vex := revisions[len(revisions)-1]
	remediationURL := repositoryBase + "/" + fileDir + "/"
	statements := make([]csafVulnerability, 0, len(vex.Vulnerabilities))
	var ids []string
	var maxScore float64
	maxSeverity := ""
	for _, v := range vex.Vulnerabilities {
		stmt, err := csafStatement(v, productID, remediationURL)
		if err != nil {
			return csafDocument{}, err
		}
		statements = append(statements, stmt)
		ids = append(ids, v.ID)
		for _, r := range v.Ratings {
			if r.Score == nil {
				continue
			}
			score, err := r.Score.Float64()
			if err != nil {
				return csafDocument{}, mappingErrorf("%s: CVSS score %q: %v", v.ID, r.Score.String(), err)
			}
			if maxSeverity == "" || score > maxScore {
				maxScore, maxSeverity = score, r.Severity
			}
		}
	}

	history := make([]csafRevision, len(revisions))
	for i, r := range revisions {
		summary := "Initial version."
		if i > 0 {
			summary = "Corrected VEX statements."
		}
		history[i] = csafRevision{Date: r.Metadata.Timestamp, Number: strconv.Itoa(i + 1), Summary: summary}
	}
	released := vex.Metadata.Timestamp

	doc := csafDocumentMeta{
		Category:    "csaf_vex",
		CSAFVersion: "2.0",
		Title:       fmt.Sprintf("Red Hat Lightwell VEX %s: %s:%s %s", advisoryID, group, name, version),
		Lang:        "en",
		Publisher: csafPublisher{
			Category:         "vendor",
			Name:             "Red Hat Lightwell",
			Namespace:        "https://www.redhat.com",
			ContactDetails:   securityContactURL,
			IssuingAuthority: "Red Hat Lightwell provides backported security fixes for open source libraries.",
		},
		Tracking: csafTracking{
			ID:                 advisoryID,
			InitialReleaseDate: revisions[0].Metadata.Timestamp,
			CurrentReleaseDate: released,
			Status:             "final",
			Version:            strconv.Itoa(len(revisions)),
			RevisionHistory:    history,
		},
		Notes: []csafNote{
			{
				Category: "summary",
				Title:    "Advisory summary",
				Text: fmt.Sprintf("%s:%s %s is a Red Hat Lightwell build of %s %s with backported security fixes. It fixes %s.",
					group, name, version, name, ancestorVersion, strings.Join(ids, ", ")),
			},
			{
				Category: "general",
				Title:    "Package availability",
				Text: fmt.Sprintf("Available from %s/ with the Maven coordinates %s. File: %s, SHA-256 %s.",
					repositoryBase, productID, fileName, sha256),
			},
			{Category: "legal_disclaimer", Title: "Terms of Use", Text: csafLegalDisclaimer},
		},
		References: []csafReference{
			{Category: "external", Summary: fmt.Sprintf("CycloneDX SBOM of %s %s", name, version),
				URL: fmt.Sprintf("%s/%s/%s-%s.bom.json", repositoryBase, fileDir, name, version)},
			{Category: "external", Summary: "CycloneDX VEX " + advisoryID, URL: vexURL},
			{Category: "external", Summary: "OSV record " + advisoryID, URL: fmt.Sprintf(osvRecordURLFormat, advisoryID)},
		},
	}
	doc.Tracking.Generator.Date = released
	doc.Tracking.Generator.Engine.Name = csafEngineName
	doc.Tracking.Generator.Engine.Version = csafEngineVersion
	doc.Distribution.TLP.Label = "WHITE"
	doc.Distribution.TLP.URL = "https://www.first.org/tlp/"
	if maxSeverity != "" {
		doc.AggregateSeverity = &csafAggregateSeverity{Text: capitalize(maxSeverity)}
	}

	product := &csafProduct{
		Name:      group + ":" + name + " " + version,
		ProductID: productID,
		ProductIdentificationHelper: csafProductIdentHelper{
			Purl: subject.Purl,
			Hashes: []csafFileHashes{{
				Filename:   fileName,
				FileHashes: []csafFileHash{{Algorithm: "sha256", Value: sha256}},
			}},
		},
	}

	return csafDocument{
		Document: doc,
		ProductTree: csafProductTree{Branches: []csafBranch{{
			Category: "vendor",
			Name:     "Red Hat",
			Branches: []csafBranch{{
				Category: "product_name",
				Name:     group + ":" + name,
				Branches: []csafBranch{{
					Category: "product_version",
					Name:     version,
					Product:  product,
				}},
			}},
		}}},
		Vulnerabilities: statements,
	}, nil
}

// csafStatement maps one CycloneDX statement to a CSAF vulnerability.
func csafStatement(v cdxVulnerability, productID, remediationURL string) (csafVulnerability, error) {
	status, ok := vexStateToCSAFStatus[v.Analysis.State]
	if !ok {
		return csafVulnerability{}, mappingErrorf("%s: unknown analysis.state %q", v.ID, v.Analysis.State)
	}
	if v.ID == "" {
		return csafVulnerability{}, mappingErrorf("VEX statement without id")
	}
	products := []string{productID}
	out := csafVulnerability{ProductStatus: map[string][]string{status: products}}

	ghsas := vexGHSAIDs(v)
	if strings.HasPrefix(v.ID, "CVE-") {
		out.CVE = v.ID
	} else {
		system := "Red Hat Lightwell"
		if v.Source != nil && v.Source.Name != "" {
			system = v.Source.Name
		}
		out.IDs = append(out.IDs, csafID{SystemName: system, Text: v.ID})
	}
	for _, g := range ghsas {
		out.IDs = append(out.IDs, csafID{SystemName: "GitHub Advisory Database", Text: g})
	}

	detail := v.Analysis.Detail
	if detail == "" {
		detail = v.Recommendation
	}
	if detail == "" {
		detail = fmt.Sprintf("%s: %s.", v.ID, strings.ReplaceAll(status, "_", " "))
	}
	out.Notes = []csafNote{{Category: "details", Title: "Red Hat Lightwell analysis", Text: detail}}
	out.ReleaseDate = v.Published

	if status == "known_not_affected" {
		flag, ok := vexJustificationToCSAFFlag[v.Analysis.Justification]
		if !ok {
			flag = "vulnerable_code_not_present"
		}
		threat := v.Analysis.Detail
		if threat == "" {
			threat = strings.ReplaceAll(flag, "_", " ")
		}
		out.Flags = []csafFlag{{Label: flag, ProductIDs: products}}
		out.Threats = []csafThreat{{Category: "impact", Details: threat, ProductIDs: products}}
	}

	for _, response := range v.Analysis.Response {
		category, ok := vexResponseToCSAFRemediation[response]
		if !ok || (status != "fixed" && status != "known_affected") {
			continue
		}
		details := v.Recommendation
		if details == "" {
			details = v.Analysis.Detail
		}
		if details == "" {
			details = response
		}
		rem := csafRemediation{Category: category, Details: details, ProductIDs: products, Date: v.Published}
		if category == "vendor_fix" {
			rem.URL = remediationURL
		}
		out.Remediations = append(out.Remediations, rem)
	}
	if status == "known_affected" && len(out.Remediations) == 0 {
		out.Remediations = []csafRemediation{{Category: "none_available", Details: "No remediation available.", ProductIDs: products}}
	}

	for _, r := range v.Ratings {
		version, ok := cvssMethodToVersion[r.Method]
		if !ok || r.Score == nil || !strings.HasPrefix(r.Vector, "CVSS:"+version+"/") {
			continue
		}
		// CSAF test 6.1.7: one score per CVSS version and product.
		out.Scores = []csafScore{{
			CVSSv3: csafCVSSv3{
				Version:      version,
				VectorString: r.Vector,
				BaseScore:    *r.Score,
				BaseSeverity: strings.ToUpper(r.Severity),
			},
			Products: products,
		}}
		break
	}

	type candidate struct{ url, title string }
	var candidates []candidate
	if v.Source != nil {
		candidates = append(candidates, candidate{v.Source.URL, v.Source.Name})
	}
	for _, a := range v.Advisories {
		candidates = append(candidates, candidate{a.URL, a.Title})
	}
	for _, r := range v.References {
		if r.Source != nil {
			candidates = append(candidates, candidate{r.Source.URL, r.Source.Name})
		}
	}
	for _, g := range ghsas {
		candidates = append(candidates, candidate{"https://github.com/advisories/" + g, "GitHub Advisory Database " + g})
	}
	seen := map[string]struct{}{}
	for _, c := range candidates {
		if c.url == "" {
			continue
		}
		if _, dup := seen[c.url]; dup {
			continue
		}
		seen[c.url] = struct{}{}
		out.References = append(out.References, csafReference{Category: "external", Summary: referenceSummary(c.url, c.title), URL: c.url})
	}
	return out, nil
}

// vexGHSAIDs returns the GHSA IDs in the statement's advisory URLs, sorted,
// without the statement's own ID.
func vexGHSAIDs(v cdxVulnerability) []string {
	set := map[string]struct{}{}
	for _, a := range v.Advisories {
		for _, m := range ghsaPattern.FindAllString(a.URL, -1) {
			if m != v.ID {
				set[m] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

func referenceSummary(rawURL, title string) string {
	for _, p := range csafReferencePatterns {
		m := p.pattern.FindStringSubmatch(rawURL)
		if m == nil {
			continue
		}
		groups := map[string]string{}
		for i, name := range p.pattern.SubexpNames() {
			if name != "" {
				groups[name] = m[i]
			}
		}
		return p.summary(groups)
	}
	if title != "" {
		return title
	}
	return rawURL
}

// capitalize upper-cases the first letter and lower-cases the rest.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	lower := strings.ToLower(s)
	return strings.ToUpper(lower[:1]) + lower[1:]
}

// marshalDocument writes v as indented JSON ending in a newline, without
// HTML escaping, so purls keep a literal "&".
func marshalDocument(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// marshalSortedKeys is marshalDocument with every object's keys sorted
// (CSAF 2.0 optional test 6.2.13).
func marshalSortedKeys(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	return marshalDocument(generic)
}
