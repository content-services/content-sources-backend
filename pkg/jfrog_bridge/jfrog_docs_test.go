package jfrog_bridge

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testRepositoryBase = "https://packages.redhat.com/lightwell/java/remediated"
	testVEXBase        = "https://packages.redhat.com/lightwell/vex/java/remediated"
)

// testBuildTime is the build time of the LWLP-7291 reference outputs.
var testBuildTime = time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)

// jfrogDocsCase is one LWLP-7291 example: the canonical Pulp SBOM and VEX
// and the files JFrog receives. The VEX is named as Pulp publishes it today
// (datetime name); the expected CSAF links to that name.
type jfrogDocsCase struct {
	dir        string
	vexName    string
	advisoryID string
	csafName   string
}

var (
	jsoupCase = jfrogDocsCase{
		dir:        "jsoup",
		vexName:    "CVE-2022-36033-2026-11-10T22:02:22Z.bom.json",
		advisoryID: "RHLW-2026-96c39dd0741c8cda",
		csafName:   "rhlw-2026-96c39dd0741c8cda.json",
	}
	nettyCase = jfrogDocsCase{
		dir:        "netty-handler",
		vexName:    "2026-11-11T07:14:20Z.bom.json",
		advisoryID: "RHLW-2026-f5559edbddf93cd6",
		csafName:   "rhlw-2026-f5559edbddf93cd6.json",
	}
)

func readJFrogDocsFixture(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(testdataPath("jfrog_docs", dir, name))
	require.NoError(t, err)
	return data
}

func (c jfrogDocsCase) vex(t *testing.T) VEXDocument {
	return VEXDocument{vexCandidate: vexCandidate{Filename: c.vexName}, Data: readJFrogDocsFixture(t, c.dir, "vex.bom.json")}
}

func (c jfrogDocsCase) input(t *testing.T, sbomFile string) jfrogDocumentInput {
	return jfrogDocumentInput{
		SBOM:           readJFrogDocsFixture(t, c.dir, sbomFile),
		VEXRevisions:   []VEXDocument{c.vex(t)},
		AdvisoryID:     c.advisoryID,
		RepositoryBase: testRepositoryBase,
		VEXBase:        testVEXBase,
		Now:            testBuildTime,
	}
}

func TestBuildJFrogDocuments_MatchesReference(t *testing.T) {
	for _, tc := range []jfrogDocsCase{jsoupCase, nettyCase} {
		for _, sbomFile := range []string{"sbom.bom.json", "sbom-metadata-component.bom.json"} {
			t.Run(tc.dir+"/"+sbomFile, func(t *testing.T) {
				docs, err := buildJFrogDocuments(tc.input(t, sbomFile))
				require.NoError(t, err)

				assert.JSONEq(t, string(readJFrogDocsFixture(t, tc.dir, "expected-sbom.bom.json")), string(docs.SBOM))
				assert.JSONEq(t, string(readJFrogDocsFixture(t, tc.dir, "expected-csaf.json")), string(docs.CSAF))
				assert.Equal(t, tc.csafName, docs.CSAFFileName)
			})
		}
	}
}

func TestBuildJFrogDocuments_ByteIdenticalCSAF(t *testing.T) {
	// The reference writes the CSAF with sorted keys and two-space indent,
	// and the purl keeps a literal "&".
	for _, tc := range []jfrogDocsCase{jsoupCase, nettyCase} {
		t.Run(tc.dir, func(t *testing.T) {
			docs, err := buildJFrogDocuments(tc.input(t, "sbom.bom.json"))
			require.NoError(t, err)
			assert.Equal(t, string(readJFrogDocsFixture(t, tc.dir, "expected-csaf.json")), string(docs.CSAF))
			assert.Contains(t, string(docs.SBOM), "/&type=jar")
		})
	}
}

func TestBuildJFrogDocuments_LicenseExpression(t *testing.T) {
	docs, err := buildJFrogDocuments(jsoupCase.input(t, "sbom.bom.json"))
	require.NoError(t, err)
	assert.Equal(t, "MIT", docs.LicenseExpression)

	docs, err = buildJFrogDocuments(nettyCase.input(t, "sbom.bom.json"))
	require.NoError(t, err)
	assert.Equal(t, "Apache-2.0", docs.LicenseExpression)
}

func TestBuildJFrogDocuments_SerialStableAcrossBuilds(t *testing.T) {
	in := jsoupCase.input(t, "sbom.bom.json")
	first, err := buildJFrogDocuments(in)
	require.NoError(t, err)
	in.Now = in.Now.Add(48 * time.Hour)
	second, err := buildJFrogDocuments(in)
	require.NoError(t, err)

	var a, b struct {
		SerialNumber string `json:"serialNumber"`
		Version      int    `json:"version"`
	}
	require.NoError(t, json.Unmarshal(first.SBOM, &a))
	require.NoError(t, json.Unmarshal(second.SBOM, &b))
	assert.Equal(t, a, b)
	assert.Equal(t, 1, a.Version)
}

func TestBuildJFrogDocuments_CSAFRevisions(t *testing.T) {
	in := jsoupCase.input(t, "sbom.bom.json")
	original := in.VEXRevisions[0]
	correctionData := strings.ReplaceAll(string(original.Data), "2026-11-10T22:02:22Z", "2027-01-15T10:00:00Z")
	correctionData = strings.Replace(correctionData, `"detail": "Update to jsoup`, `"detail": "Corrected: update to jsoup`, 1)
	correction := VEXDocument{
		vexCandidate: vexCandidate{Filename: "CVE-2022-36033-2027-01-15T10:00:00Z.bom.json"},
		Data:         []byte(correctionData),
	}
	in.VEXRevisions = []VEXDocument{original, correction}

	docs, err := buildJFrogDocuments(in)
	require.NoError(t, err)

	var csaf struct {
		Document struct {
			Tracking struct {
				Version            string         `json:"version"`
				InitialReleaseDate string         `json:"initial_release_date"`
				CurrentReleaseDate string         `json:"current_release_date"`
				RevisionHistory    []csafRevision `json:"revision_history"`
				Generator          struct {
					Date string `json:"date"`
				} `json:"generator"`
			} `json:"tracking"`
			References []csafReference `json:"references"`
		} `json:"document"`
		Vulnerabilities []struct {
			Notes []csafNote `json:"notes"`
		} `json:"vulnerabilities"`
	}
	require.NoError(t, json.Unmarshal(docs.CSAF, &csaf))
	tracking := csaf.Document.Tracking
	assert.Equal(t, "2", tracking.Version)
	assert.Equal(t, "2026-11-10T22:02:22Z", tracking.InitialReleaseDate)
	assert.Equal(t, "2027-01-15T10:00:00Z", tracking.CurrentReleaseDate)
	assert.Equal(t, "2027-01-15T10:00:00Z", tracking.Generator.Date)
	assert.Equal(t, []csafRevision{
		{Date: "2026-11-10T22:02:22Z", Number: "1", Summary: "Initial version."},
		{Date: "2027-01-15T10:00:00Z", Number: "2", Summary: "Corrected VEX statements."},
	}, tracking.RevisionHistory)
	require.Len(t, csaf.Vulnerabilities, 1)
	assert.True(t, strings.HasPrefix(csaf.Vulnerabilities[0].Notes[0].Text, "Corrected: "), "statements come from the newest VEX")
	assert.Equal(t, testVEXBase+"/CVE-2022-36033-2027-01-15T10:00:00Z.bom.json", csaf.Document.References[1].URL)
	assert.Equal(t, jsoupCase.csafName, docs.CSAFFileName, "a correction keeps the CSAF file name")
}

// mutateJSON decodes a fixture, applies fn to the generic value, and
// re-encodes it.
func mutateJSON(t *testing.T, data []byte, fn func(doc map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal(data, &doc))
	fn(doc)
	out, err := json.Marshal(doc)
	require.NoError(t, err)
	return out
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	require.True(t, ok, "want a JSON object, got %T", v)
	return m
}

func asSlice(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	require.True(t, ok, "want a JSON array, got %T", v)
	return s
}

func jsoupSubject(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	return asMap(t, asSlice(t, doc["components"])[0])
}

func TestBuildJFrogDocuments_MappingErrors(t *testing.T) {
	tests := map[string]struct {
		mutate  func(t *testing.T, in *jfrogDocumentInput)
		message string
	}{
		"VEX of another module": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.VEXRevisions = []VEXDocument{nettyCase.vex(t)}
			},
			message: "differs from the SBOM subject purl",
		},
		"VEX affects another SBOM": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.VEXRevisions[0].Data = []byte(strings.ReplaceAll(string(in.VEXRevisions[0].Data),
					"urn:cdx:94ce0408-d4a4-5686-8f74-b9467a78312d", "urn:cdx:00000000-0000-0000-0000-000000000000"))
			},
			message: "is not the SBOM subject BOM-Link",
		},
		"unknown analysis state": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.VEXRevisions[0].Data = []byte(strings.Replace(string(in.VEXRevisions[0].Data), `"state": "resolved"`, `"state": "bogus"`, 1))
			},
			message: `unknown analysis.state "bogus"`,
		},
		"no SHA-256": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.SBOM = mutateJSON(t, in.SBOM, func(doc map[string]any) {
					jsoupSubject(t, doc)["hashes"] = []any{}
				})
			},
			message: "0 SHA-256 hashes",
		},
		"two ancestors": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.SBOM = mutateJSON(t, in.SBOM, func(doc map[string]any) {
					pedigree := asMap(t, jsoupSubject(t, doc)["pedigree"])
					ancestors := asSlice(t, pedigree["ancestors"])
					pedigree["ancestors"] = append(ancestors, ancestors[0])
				})
			},
			message: "2 ancestors",
		},
		"two components": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.SBOM = mutateJSON(t, in.SBOM, func(doc map[string]any) {
					components := asSlice(t, doc["components"])
					doc["components"] = append(components, components[0])
				})
			},
			message: "exactly one component, has 2",
		},
		"not Maven": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.SBOM = mutateJSON(t, in.SBOM, func(doc map[string]any) {
					jsoupSubject(t, doc)["purl"] = "pkg:pypi/jsoup@1.7.2"
				})
			},
			message: "only Maven jars are supported",
		},
		"repository base with a query": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.RepositoryBase = testRepositoryBase + "?x=1"
			},
			message: "has a query",
		},
		"repository base not http": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.RepositoryBase = "ftp://packages.redhat.com/lightwell/java/remediated"
			},
			message: "scheme is not http(s)",
		},
		"no VEX": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.VEXRevisions = nil
			},
			message: "no VEX document",
		},
		"no advisory ID": {
			mutate: func(t *testing.T, in *jfrogDocumentInput) {
				in.AdvisoryID = ""
			},
			message: "no advisory ID",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			in := jsoupCase.input(t, "sbom.bom.json")
			tc.mutate(t, &in)
			_, err := buildJFrogDocuments(in)
			require.Error(t, err)
			var mappingErr *DocumentMappingError
			assert.True(t, errors.As(err, &mappingErr), "want *DocumentMappingError, got %T", err)
			assert.Contains(t, err.Error(), tc.message)
		})
	}
}

func TestBuildJFrogDocuments_NoAssertionLicenseLeftOut(t *testing.T) {
	in := jsoupCase.input(t, "sbom.bom.json")
	in.SBOM = mutateJSON(t, in.SBOM, func(doc map[string]any) {
		jsoupSubject(t, doc)["licenses"] = []any{map[string]any{"license": map[string]any{"name": "NOASSERTION"}}}
	})
	docs, err := buildJFrogDocuments(in)
	require.NoError(t, err)
	assert.Empty(t, docs.LicenseExpression)
	assert.NotContains(t, string(docs.SBOM), `"licenses"`)
}

func TestLicenseExpression(t *testing.T) {
	type lic = cdxLicense
	id := func(s string) lic {
		l := lic{}
		l.License = &struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}{ID: s}
		return l
	}
	name := func(s string) lic {
		l := lic{}
		l.License = &struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}{Name: s}
		return l
	}
	tests := map[string]struct {
		in   []cdxLicense
		want string
	}{
		"none":                {nil, ""},
		"one id":              {[]cdxLicense{id("MIT")}, "MIT"},
		"expression":          {[]cdxLicense{{Expression: "MIT"}}, "MIT"},
		"compound expression": {[]cdxLicense{{Expression: "MIT OR Apache-2.0"}, id("ISC")}, "(MIT OR Apache-2.0) AND ISC"},
		"name without id":     {[]cdxLicense{name("Revised BSD")}, "LicenseRef-RedHatLightwell-Revised-BSD"},
		"name with symbols":   {[]cdxLicense{name(" GNU GPL (v2) ")}, "LicenseRef-RedHatLightwell-GNU-GPL-v2"},
		"NOASSERTION":         {[]cdxLicense{name("NOASSERTION")}, ""},
		"several":             {[]cdxLicense{name("Revised BSD"), name("BSD"), id("ISC")}, "LicenseRef-RedHatLightwell-Revised-BSD AND LicenseRef-RedHatLightwell-BSD AND ISC"},
		"empty entry skipped": {[]cdxLicense{{}, id("MIT")}, "MIT"},
	}
	for label, tc := range tests {
		t.Run(label, func(t *testing.T) {
			assert.Equal(t, tc.want, licenseExpression(tc.in))
		})
	}
}

func TestCSAFStatement_NotAffected(t *testing.T) {
	var v cdxVulnerability
	require.NoError(t, json.Unmarshal([]byte(`{
		"id": "CVE-2026-1",
		"analysis": {"state": "not_affected", "justification": "code_not_reachable", "detail": "Not reachable."}
	}`), &v))
	stmt, err := csafStatement(v, "g:a:1", "https://repo/g/a/1/")
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"known_not_affected": {"g:a:1"}}, stmt.ProductStatus)
	assert.Equal(t, []csafFlag{{Label: "vulnerable_code_not_in_execute_path", ProductIDs: []string{"g:a:1"}}}, stmt.Flags)
	assert.Equal(t, []csafThreat{{Category: "impact", Details: "Not reachable.", ProductIDs: []string{"g:a:1"}}}, stmt.Threats)
	assert.Empty(t, stmt.Remediations)
}

func TestCSAFStatement_ExploitableWithoutResponse(t *testing.T) {
	var v cdxVulnerability
	require.NoError(t, json.Unmarshal([]byte(`{"id": "CVE-2026-1", "analysis": {"state": "exploitable"}}`), &v))
	stmt, err := csafStatement(v, "g:a:1", "https://repo/g/a/1/")
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"known_affected": {"g:a:1"}}, stmt.ProductStatus)
	assert.Equal(t, []csafRemediation{{Category: "none_available", Details: "No remediation available.", ProductIDs: []string{"g:a:1"}}}, stmt.Remediations)
	assert.Equal(t, "CVE-2026-1: known affected.", stmt.Notes[0].Text)
}

func TestCSAFStatement_NonCVEID(t *testing.T) {
	var v cdxVulnerability
	require.NoError(t, json.Unmarshal([]byte(`{"id": "GHSA-2222-3333-4444", "source": {"name": "GitHub"}, "analysis": {"state": "in_triage"}}`), &v))
	stmt, err := csafStatement(v, "g:a:1", "https://repo/g/a/1/")
	require.NoError(t, err)
	assert.Empty(t, stmt.CVE)
	assert.Equal(t, []csafID{{SystemName: "GitHub", Text: "GHSA-2222-3333-4444"}}, stmt.IDs)
	assert.Equal(t, map[string][]string{"under_investigation": {"g:a:1"}}, stmt.ProductStatus)
}

func TestCSAFFileName(t *testing.T) {
	assert.Equal(t, "rhlw-2026-96c39dd0741c8cda.json", csafFileName("RHLW-2026-96c39dd0741c8cda"))
	assert.Equal(t, "rhsa-2024_1234.json", csafFileName("RHSA-2024:1234"))
}

func TestCheckPlainURL(t *testing.T) {
	require.NoError(t, checkPlainURL(testRepositoryBase))
	for _, bad := range []string{
		"packages.redhat.com/lightwell",
		"https://packages.redhat.com/a#frag",
		"https://user@packages.redhat.com/a",
		"https://packages.redhat.com/a b",
		"https:///nohost",
		"https://packages.redhat.com/" + strings.Repeat("a", 1024),
	} {
		assert.Error(t, checkPlainURL(bad), bad)
	}
}

func TestBOMLink(t *testing.T) {
	assert.Equal(t,
		"urn:cdx:94ce0408-d4a4-5686-8f74-b9467a78312d/1#pkg%3Amaven%2Forg.jsoup%2Fjsoup%401.7.2.rhlw-00003%3Ftype%3Djar",
		bomLink("urn:uuid:94ce0408-d4a4-5686-8f74-b9467a78312d", 1, "pkg:maven/org.jsoup/jsoup@1.7.2.rhlw-00003?type=jar"))
	assert.Equal(t, "urn:cdx:x/2#a%20b%2Bc~", bomLink("x", 2, "a b+c~"))
}
