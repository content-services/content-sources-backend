package backfill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	original := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = original })
	return &buf
}

type recordingPartner struct {
	calls []jfrog_bridge.DeliveryRelease
	docs  []jfrog_bridge.DeliveryDocs
	errs  []error
	keys  []string
}

func (p *recordingPartner) Name() string { return "sonatype" }

func (p *recordingPartner) Process(context.Context, jfrog_bridge.Remediation) error { return nil }

func (p *recordingPartner) Status() map[string]interface{} { return map[string]interface{}{} }

func (p *recordingPartner) Health(context.Context) (bool, interface{}) { return true, nil }

func (p *recordingPartner) Deliver(_ context.Context, rel jfrog_bridge.DeliveryRelease, docs jfrog_bridge.DeliveryDocs) ([]string, error) {
	n := len(p.calls)
	p.calls = append(p.calls, rel)
	p.docs = append(p.docs, docs)
	if n < len(p.errs) && p.errs[n] != nil {
		return nil, p.errs[n]
	}
	if p.keys != nil {
		return p.keys, nil
	}
	return []string{"packages/maven/org.example/demo/1.0.0/demo-1.0.0.zip"}, nil
}

type recordingEco struct {
	mavenSource
	sbom          []byte
	vex           vexFile
	sbomCalls     int
	vexCalls      int
	checksumCalls int
	artifactCalls int
	sumErr        error
	files         []jfrog_bridge.ArtifactFile
}

func (r *recordingEco) Checksums(context.Context, Release) (map[string]string, error) {
	r.checksumCalls++
	if r.sumErr != nil {
		return nil, r.sumErr
	}
	return nil, nil
}

func (r *recordingEco) Artifacts(context.Context, Release) ([]jfrog_bridge.ArtifactFile, error) {
	r.artifactCalls++
	if r.files != nil {
		return r.files, nil
	}
	return []jfrog_bridge.ArtifactFile{
		{Name: "demo-1.0.0.jar", Data: []byte("jar")},
		{Name: "demo-1.0.0.pom", Data: []byte("pom")},
	}, nil
}

func (r *recordingEco) SBOM(context.Context, Release) ([]byte, error) {
	r.sbomCalls++
	return r.sbom, nil
}

func (r *recordingEco) VEX(context.Context, Release, []byte) (vexFile, error) {
	r.vexCalls++
	return r.vex, nil
}

func publicVEX(id string) []byte {
	return []byte(fmt.Sprintf(`{"vulnerabilities":[{"id":%q}]}`, id))
}

func demoSBOM(version string) []byte {
	return []byte(fmt.Sprintf(
		`{"components":[{"name":"demo","version":%q,"purl":"pkg:maven/org.example/demo@%s","group":"org.example"}]}`,
		version, version,
	))
}

func pulpVEX(id string) vexFile {
	return vexFile{
		Name:      "v.json",
		Data:      publicVEX(id),
		CVEID:     id,
		Timestamp: "2026-01-02T03:04:05Z",
	}
}

func version(group, name, version string) versionRow {
	return versionRow{
		Repository: "lightwell/java/remediated",
		Ecosystem:  "maven",
		Group:      group,
		Name:       name,
		Version:    version,
	}
}

func advisory(pkg string, fixed, upstream []string) advisoryRow {
	return advisoryRow{
		Repository:    "lightwell/java/remediated",
		PackageName:   pkg,
		FixedVersions: fixed,
		Upstream:      upstream,
	}
}

func loopServices(versions []versionRow, advisories []advisoryRow, local localIndex, eco ecosystem, partner jfrog_bridge.PartnerHandler) services {
	return services{
		deliveryEnabled: jfrog_bridge.DeliveryEnabled,
		applyRegistry:   func(string, string, string, string) error { return nil },
		openHandler: func(string) (jfrog_bridge.PartnerHandler, error) {
			return partner, nil
		},
		openSource: func(catalogRow) (ecosystem, error) { return eco, nil },
		fetchVersions: func(context.Context, Input, catalogRow, zerolog.Logger) ([]versionRow, error) {
			return versions, nil
		},
		fetchAdvisories: func(context.Context, Input, catalogRow, zerolog.Logger) ([]advisoryRow, error) {
			return advisories, nil
		},
		loadLocal:   func(string, string) (localIndex, error) { return local, nil },
		now:         func() time.Time { return time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC) },
		credentials: func() {},
	}
}

func readyToken() *tokenSource {
	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	return &tokenSource{
		clientID:     "client-id",
		clientSecret: "client-secret",
		access:       "access-1",
		expiry:       now.Add(time.Hour),
		now:          func() time.Time { return now },
	}
}

func remediatedInput() Input {
	return Input{
		Partner:    "sonatype",
		Repository: "lightwell/java/remediated",
		APIURL:     "https://api.test/lightwell/v0.1",
		Apply:      true,
	}
}

func TestJoinMergesCVEsAndDropsUnknownVersions(t *testing.T) {
	id := &mavenSource{}
	versions := []versionRow{
		version("org.example", "demo", "1.2.3.rhlw-00001"),
		version("org.example", "demo", "9.9.9"),
	}
	advisories := []advisoryRow{
		advisory("org.example:demo", []string{"1.2.3.rhlw-00001", "2.0.0"}, []string{"CVE-2024-11111", "GHSA-aaaa-bbbb-cccc"}),
		advisory("org.example:demo", []string{"1.2.3.rhlw-00001"}, []string{"CVE-2023-12345", "LTWL-0001"}),
	}
	releases := joinReleases(id, versions, advisories)
	require.Len(t, releases, 1)
	assert.Equal(t, "pkg:maven/org.example/demo@1.2.3.rhlw-00001", releases[0].Purl)
	assert.Equal(t, "org.example", releases[0].GroupID)
	assert.Equal(t, "demo", releases[0].ArtifactID)
	assert.Equal(t, "org.example:demo:1.2.3.rhlw-00001", releases[0].GAV)
	assert.Equal(t, "1.2.3", releases[0].BaseVersion)
	assert.Equal(t, []string{"CVE-2023-12345", "CVE-2024-11111"}, releases[0].CVEsFixed)
}

func TestStartupRefusals(t *testing.T) {
	cases := []struct {
		name  string
		in    Input
		text  string
		check func(error) bool
	}{
		{
			name: "predisclosure",
			in:   Input{Partner: "sonatype", Repository: "lightwell/java/predisclosure", APIURL: defaultAPIURL},
			text: "predisclosure is not enabled",
		},
		{
			name: "python",
			in:   Input{Partner: "sonatype", Repository: "lightwell/python/remediated", APIURL: defaultAPIURL},
			text: "ecosystem is not enabled",
		},
		{
			name: "npm",
			in:   Input{Partner: "sonatype", Repository: "lightwell/javascript/remediated", APIURL: defaultAPIURL},
			text: "ecosystem is not enabled",
		},
		{
			name: "partner",
			in:   Input{Partner: "sonarsource", Repository: "lightwell/java/remediated", APIURL: defaultAPIURL},
			text: "partner delivery is not enabled",
		},
		{
			name: "demo query",
			in:   Input{Partner: "sonatype", Repository: "lightwell/java/remediated", APIURL: "https://example.test/api?demo=true"},
			text: "demo=true",
		},
		{
			name: "demo path",
			in:   Input{Partner: "sonatype", Repository: "lightwell/java/remediated", APIURL: "https://example.test/demo/api"},
			text: "/demo",
		},
		{
			name: "demo repository",
			in:   Input{Partner: "sonatype", Repository: "lightwell/java/remediated-demo", APIURL: defaultAPIURL},
			text: "-demo",
		},
		{
			name: "remediations",
			in:   Input{Partner: "sonatype", Repository: "lightwell/java/remediated", APIURL: "https://example.test/api/lightwell/v0.1/remediations"},
			text: "/remediations",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := services{
				deliveryEnabled: jfrog_bridge.DeliveryEnabled,
				applyRegistry: func(string, string, string, string) error {
					t.Fatal("registry config written")
					return nil
				},
				openHandler: func(string) (jfrog_bridge.PartnerHandler, error) {
					t.Fatal("handler opened")
					return nil, nil
				},
				openSource: func(catalogRow) (ecosystem, error) {
					t.Fatal("source opened")
					return nil, nil
				},
				fetchVersions: func(context.Context, Input, catalogRow, zerolog.Logger) ([]versionRow, error) {
					t.Fatal("package_versions fetched")
					return nil, nil
				},
				fetchAdvisories: func(context.Context, Input, catalogRow, zerolog.Logger) ([]advisoryRow, error) {
					t.Fatal("advisories fetched")
					return nil, nil
				},
				loadLocal: func(string, string) (localIndex, error) {
					t.Fatal("local files read")
					return localIndex{}, nil
				},
				credentials: func() { t.Fatal("credentials logged") },
				now:         time.Now,
			}
			err := execute(context.Background(), tc.in, svc)
			require.ErrorContains(t, err, tc.text)
		})
	}
}

func TestDemoFalseIsAllowed(t *testing.T) {
	called := false
	svc := services{
		deliveryEnabled: jfrog_bridge.DeliveryEnabled,
		applyRegistry:   func(string, string, string, string) error { return nil },
		credentials:     func() {},
		loadLocal:       func(string, string) (localIndex, error) { return localIndex{}, nil },
		fetchVersions: func(context.Context, Input, catalogRow, zerolog.Logger) ([]versionRow, error) {
			called = true
			return nil, errCredential
		},
		fetchAdvisories: func(context.Context, Input, catalogRow, zerolog.Logger) ([]advisoryRow, error) {
			t.Fatal("advisories fetched")
			return nil, nil
		},
		now: time.Now,
	}
	in := remediatedInput()
	in.APIURL = "https://example.test/api/lightwell/v0.1?demo=false"
	in.Apply = false
	err := execute(context.Background(), in, svc)
	require.ErrorIs(t, err, errCredential)
	assert.True(t, called)
}

func TestForeignRepositoryAbortsBeforeDeliver(t *testing.T) {
	buf := captureLog(t)
	const sentinel = "SENTINEL-BODY-NOT-FOR-LOG"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "false", r.URL.Query().Get("demo"))
		assert.Equal(t, "200", r.URL.Query().Get("limit"))
		assert.NotContains(t, r.URL.Path, "remediations")
		if strings.HasSuffix(r.URL.Path, "/package_versions") {
			fmt.Fprintf(w, `{"data":[{"name":%q,"group":"org.example","version":"1.0.0","repository":"lightwell/java/other","ecosystem":"maven"}],"meta":{"count":1}}`, sentinel)
			return
		}
		t.Fatal("advisories fetched")
	}))
	t.Cleanup(srv.Close)

	in := remediatedInput()
	in.APIURL = srv.URL
	in.tokens = readyToken()
	svc := loopServices(nil, nil, localIndex{}, &recordingEco{}, &recordingPartner{})
	svc.fetchVersions = fetchVersions
	svc.fetchAdvisories = fetchAdvisories
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	svc.openSource = func(catalogRow) (ecosystem, error) {
		t.Fatal("source opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.ErrorIs(t, err, errUnexpectedRepository)
	assert.Contains(t, buf.String(), "lightwell/java/other")
	assert.NotContains(t, buf.String(), sentinel)
}

func TestEmptyFirstPageIsCredentialFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "false", r.URL.Query().Get("demo"))
		if strings.Contains(r.URL.Path, "remediations") {
			t.Fatal(r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"data":[],"meta":{"count":0}}`))
	}))
	t.Cleanup(srv.Close)
	in := remediatedInput()
	in.APIURL = srv.URL
	in.tokens = readyToken()
	svc := loopServices(nil, nil, localIndex{}, &recordingEco{}, &recordingPartner{})
	svc.fetchVersions = fetchVersions
	svc.fetchAdvisories = fetchAdvisories
	svc.openSource = func(catalogRow) (ecosystem, error) {
		t.Fatal("source opened")
		return nil, nil
	}
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.ErrorIs(t, err, errCredential)
}

func TestLocalPurlAbsentAborts(t *testing.T) {
	buf := captureLog(t)
	const body = "LOCAL-BODY-NOT-FOR-LOG"
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sbom.json"), []byte(body), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "vex.json"), publicVEX("CVE-2024-11111"), 0o600))
	actions := `{"builds":[{"module":"pkg:maven/org.example/missing@1.0.0","sbom":"sbom.json","vex":"vex.json"}]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, dirActionsFile), []byte(actions), 0o600))

	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{}
	svc := loopServices(versions, advisories, localIndex{}, &recordingEco{}, partner)
	svc.loadLocal = loadLocal
	svc.openSource = newEcosystem
	in := remediatedInput()
	in.Dir = dir
	err := execute(context.Background(), in, svc)
	require.ErrorContains(t, err, "local purl is not on the release list")
	assert.Empty(t, partner.calls)
	assert.Contains(t, buf.String(), "pkg:maven/org.example/missing@1.0.0")
	assert.NotContains(t, buf.String(), body)
}

func TestDocumentPrecedence(t *testing.T) {
	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	purl := (&mavenSource{}).Purl("org.example", "demo", "1.0.0")

	writeDrop := func(t *testing.T, filename, sbomBody, vexBody string) string {
		t.Helper()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "sbom.json"), []byte(sbomBody), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "vex.json"), []byte(vexBody), 0o600))
		actions := fmt.Sprintf(`{"builds":[{"module":%q,"sbom":"sbom.json","vex":"vex.json"}]}`, purl)
		require.NoError(t, os.WriteFile(filepath.Join(dir, filename), []byte(actions), 0o600))
		return dir
	}

	pulpSBOM := []byte("PULP-SBOM")
	pulpVEX := publicVEX("CVE-2024-11111")
	eco := &recordingEco{sbom: pulpSBOM, vex: vexFile{Name: "pulp.bom.json", Data: pulpVEX, CVEID: "CVE-2024-11111", Timestamp: "2026-01-02T03:04:05Z"}}
	partner := &recordingPartner{}

	t.Run("corrections win", func(t *testing.T) {
		eco.sbomCalls = 0
		eco.vexCalls = 0
		partner.calls = nil
		partner.docs = nil
		dir := writeDrop(t, dirActionsFile, "DIR-SBOM", string(publicVEX("CVE-2024-22222")))
		corrections := writeDrop(t, correctionsActionsFile, "CORRECTIONS-SBOM", string(publicVEX("CVE-2024-11111")))
		in := remediatedInput()
		in.Dir = dir
		in.Corrections = corrections
		svc := loopServices(versions, advisories, localIndex{}, eco, partner)
		svc.loadLocal = loadLocal
		require.NoError(t, execute(context.Background(), in, svc))
		require.Len(t, partner.docs, 1)
		assert.Equal(t, []byte("CORRECTIONS-SBOM"), partner.docs[0].SBOM)
		assert.Equal(t, publicVEX("CVE-2024-11111"), partner.docs[0].VEX)
		assert.Equal(t, 0, eco.sbomCalls)
		assert.Equal(t, 0, eco.vexCalls)
	})

	t.Run("dir wins", func(t *testing.T) {
		eco.sbomCalls = 0
		partner.calls = nil
		partner.docs = nil
		dir := writeDrop(t, dirActionsFile, "DIR-SBOM", string(publicVEX("CVE-2024-11111")))
		in := remediatedInput()
		in.Dir = dir
		svc := loopServices(versions, advisories, localIndex{}, eco, partner)
		svc.loadLocal = loadLocal
		require.NoError(t, execute(context.Background(), in, svc))
		require.Len(t, partner.docs, 1)
		assert.Equal(t, []byte("DIR-SBOM"), partner.docs[0].SBOM)
		assert.Equal(t, publicVEX("CVE-2024-11111"), partner.docs[0].VEX)
		assert.Equal(t, 0, eco.sbomCalls)
	})

	t.Run("pulp", func(t *testing.T) {
		eco.sbomCalls = 0
		eco.vexCalls = 0
		partner.calls = nil
		partner.docs = nil
		in := remediatedInput()
		svc := loopServices(versions, advisories, localIndex{}, eco, partner)
		require.NoError(t, execute(context.Background(), in, svc))
		require.Len(t, partner.docs, 1)
		assert.Equal(t, pulpSBOM, partner.docs[0].SBOM)
		assert.Equal(t, pulpVEX, partner.docs[0].VEX)
		assert.True(t, partner.docs[0].VEXFromPulp)
		assert.Equal(t, 1, eco.sbomCalls)
		assert.Equal(t, 1, eco.vexCalls)
	})
}

func TestRemediatedMissingDocumentSkipsAndContinues(t *testing.T) {
	versions := []versionRow{
		version("org.example", "demo", "1.0.0"),
		version("org.example", "demo", "2.0.0"),
	}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0", "2.0.0"}, []string{"CVE-2024-11111"})}
	first := (&mavenSource{}).Purl("org.example", "demo", "1.0.0")
	second := (&mavenSource{}).Purl("org.example", "demo", "2.0.0")
	local := localIndex{byPurl: map[string]*localDoc{
		first:  {sbom: []byte("only-sbom"), hasSBOM: true},
		second: {sbom: []byte("sbom-2"), hasSBOM: true, vex: publicVEX("CVE-2024-11111"), hasVEX: true, vexName: "vex.json"},
	}}
	partner := &recordingPartner{}
	eco := &recordingEco{}
	buf := captureLog(t)
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, local, eco, partner))
	require.NoError(t, err)
	require.Len(t, partner.calls, 1)
	assert.Equal(t, second, partner.calls[0].Purl)
	assert.Contains(t, buf.String(), `"status":"skipped"`)
	assert.Contains(t, buf.String(), first)
}

func TestNonPublicVEXIDUploadsNothingForThatRelease(t *testing.T) {
	versions := []versionRow{
		version("org.example", "demo", "1.0.0"),
		version("org.example", "demo", "2.0.0"),
	}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0", "2.0.0"}, []string{"CVE-2024-11111"})}
	first := (&mavenSource{}).Purl("org.example", "demo", "1.0.0")
	second := (&mavenSource{}).Purl("org.example", "demo", "2.0.0")
	local := localIndex{byPurl: map[string]*localDoc{
		first:  {sbom: []byte("sbom"), hasSBOM: true, vex: publicVEX("GHSA-aaaa-bbbb-cccc"), hasVEX: true, vexName: "bad.json"},
		second: {sbom: []byte("sbom-2"), hasSBOM: true, vex: publicVEX("CVE-2024-11111"), hasVEX: true, vexName: "ok.json"},
	}}
	partner := &recordingPartner{}
	buf := captureLog(t)
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, local, &recordingEco{}, partner))
	require.NoError(t, err)
	require.Len(t, partner.calls, 1)
	assert.Equal(t, second, partner.calls[0].Purl)
	assert.Contains(t, buf.String(), `"status":"failed"`)
	assert.Contains(t, buf.String(), "GHSA-aaaa-bbbb-cccc")
}

func TestApplyDeliversAndLogs(t *testing.T) {
	buf := captureLog(t)
	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{keys: []string{"packages/maven/org.example/demo/1.0.0/demo-1.0.0.zip", "vex/ok.json"}}
	eco := &recordingEco{sbom: []byte("pulp-sbom"), vex: vexFile{Name: "ok.json", Data: publicVEX("CVE-2024-11111")}}
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, localIndex{}, eco, partner))
	require.NoError(t, err)
	require.Len(t, partner.calls, 1)
	var line map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		if fields["status"] == "delivered" {
			line = fields
		}
	}
	require.NotNil(t, line)
	assert.Equal(t, "sonatype", line["partner"])
	assert.Equal(t, "lightwell/java/remediated", line["repository"])
	assert.Equal(t, partner.calls[0].Purl, line["purl"])
	assert.Equal(t, "org.example:demo:1.0.0", line["gav"])
	assert.Equal(t, "2026-12-21T17:00:00Z", line["delivered_at"])
	keys, ok := line["keys"].([]any)
	require.True(t, ok)
	assert.Len(t, keys, 2)
}

func TestDeliverErrorContinues(t *testing.T) {
	versions := []versionRow{
		version("org.example", "demo", "1.0.0"),
		version("org.example", "demo", "2.0.0"),
	}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0", "2.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{errs: []error{errors.New("upload bundle: dial tcp: connection refused"), nil}}
	eco := &recordingEco{sbom: []byte("sbom"), vex: vexFile{Data: publicVEX("CVE-2024-11111"), Name: "v.json"}}
	buf := captureLog(t)
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, localIndex{}, eco, partner))
	require.NoError(t, err)
	require.Len(t, partner.calls, 2)
	assert.Contains(t, buf.String(), `"status":"failed"`)
	assert.Contains(t, buf.String(), `"status":"delivered"`)
}

func TestTwentyAuthFailuresStop(t *testing.T) {
	var versions []versionRow
	var fixed []string
	for i := 1; i <= 21; i++ {
		ver := fmt.Sprintf("1.0.%d", i)
		versions = append(versions, version("org.example", "demo", ver))
		fixed = append(fixed, ver)
	}
	advisories := []advisoryRow{advisory("org.example:demo", fixed, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{errs: make([]error, 21)}
	for i := range partner.errs {
		partner.errs[i] = errors.New("upload bundle: HTTP 401")
	}
	eco := &recordingEco{sbom: []byte("sbom"), vex: vexFile{Data: publicVEX("CVE-2024-11111"), Name: "v.json"}}
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, localIndex{}, eco, partner))
	require.ErrorContains(t, err, "stopped after 20 auth failures")
	assert.Len(t, partner.calls, 20)
}

func TestTimeoutDoesNotStopTheLoop(t *testing.T) {
	versions := []versionRow{
		version("org.example", "demo", "1.0.0"),
		version("org.example", "demo", "2.0.0"),
	}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0", "2.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{errs: []error{errors.New("dial tcp: i/o timeout"), nil}}
	eco := &recordingEco{sbom: []byte("sbom"), vex: vexFile{Data: publicVEX("CVE-2024-11111"), Name: "v.json"}}
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, localIndex{}, eco, partner))
	require.NoError(t, err)
	assert.Len(t, partner.calls, 2)
}

func TestLimitCapsDeliverCalls(t *testing.T) {
	versions := []versionRow{
		version("org.example", "demo", "1.0.0"),
		version("org.example", "demo", "2.0.0"),
	}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0", "2.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{}
	eco := &recordingEco{sbom: []byte("sbom"), vex: vexFile{Data: publicVEX("CVE-2024-11111"), Name: "v.json"}}
	in := remediatedInput()
	in.Limit = 1
	err := execute(context.Background(), in, loopServices(versions, advisories, localIndex{}, eco, partner))
	require.NoError(t, err)
	assert.Len(t, partner.calls, 1)
}

func TestApplyUnsetDoesNotDeliver(t *testing.T) {
	buf := captureLog(t)
	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	const jarBody = "JAR-BYTES-NOT-FOR-LOG"
	const pomBody = "POM-BYTES-NOT-FOR-LOG"
	partner := &recordingPartner{}
	eco := &recordingEco{
		sbom: demoSBOM("1.0.0"),
		vex:  pulpVEX("CVE-2024-11111"),
		files: []jfrog_bridge.ArtifactFile{
			{Name: "demo-1.0.0.jar", Data: []byte(jarBody)},
			{Name: "demo-1.0.0.pom", Data: []byte(pomBody)},
		},
	}
	in := remediatedInput()
	in.Apply = false
	in.Limit = 1
	svc := loopServices(versions, advisories, localIndex{}, eco, partner)
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.NoError(t, err)
	assert.Empty(t, partner.calls)
	assert.Equal(t, 1, eco.sbomCalls)
	assert.Equal(t, 1, eco.vexCalls)
	assert.Equal(t, 1, eco.artifactCalls)
	assert.Equal(t, 1, eco.checksumCalls)
	assert.Contains(t, buf.String(), `"release_count":1`)
	assert.Contains(t, buf.String(), `"status":"dry-run"`)
	assert.NotContains(t, buf.String(), jarBody)
	assert.NotContains(t, buf.String(), pomBody)
	var line map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		if fields["status"] == "dry-run" {
			line = fields
		}
	}
	require.NotNil(t, line)
	assert.Equal(t, []any{
		"packages/maven/org.example/demo/1.0.0/demo-1.0.0.zip",
		"vex/CVE-2024-11111-2026-01-02T03:04:05Z.bom.json",
		"packages/maven/org.example/demo/1.0.0/demo-1.0.0.bom.json",
	}, line["keys"])
}

func TestJFrogDryRunAssemblesArtifactoryKeys(t *testing.T) {
	buf := captureLog(t)
	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{}
	eco := &recordingEco{
		sbom: demoSBOM("1.0.0"),
		vex:  pulpVEX("CVE-2024-11111"),
		files: []jfrog_bridge.ArtifactFile{
			{Name: "demo-1.0.0.jar", Data: []byte("jar")},
			{Name: "demo-1.0.0.pom", Data: []byte("pom")},
		},
	}
	in := remediatedInput()
	in.Partner = "jfrog"
	in.Apply = false
	in.Limit = 1
	svc := loopServices(versions, advisories, localIndex{}, eco, partner)
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.NoError(t, err)
	assert.Empty(t, partner.calls)
	assert.Equal(t, 1, eco.artifactCalls)
	assert.Equal(t, 1, eco.checksumCalls)
	assert.Contains(t, buf.String(), `"status":"dry-run"`)
	var line map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(raw, &fields))
		if fields["status"] == "dry-run" {
			line = fields
		}
	}
	require.NotNil(t, line)
	assert.Equal(t, []any{
		"org/example/demo/1.0.0/demo-1.0.0.jar",
		"org/example/demo/1.0.0/demo-1.0.0.pom",
		"org/example/demo/1.0.0/sbom/demo-1.0.0.bom.json",
		"org/example/demo/1.0.0/vex/demo-1.0.0.bom.json",
		"org/example/demo/maven-metadata.xml",
	}, line["keys"])
}

func TestValidatedDoesNotReadVEX(t *testing.T) {
	versions := []versionRow{{
		Repository: "lightwell/java/validated",
		Ecosystem:  "maven",
		Group:      "org.example",
		Name:       "demo",
		Version:    "1.0.0",
	}}
	advisories := []advisoryRow{{
		Repository:    "lightwell/java/validated",
		PackageName:   "org.example:demo",
		FixedVersions: []string{"1.0.0"},
		Upstream:      []string{"CVE-2024-11111"},
	}}
	partner := &recordingPartner{}
	eco := &recordingEco{sbom: []byte("validated-sbom"), vex: vexFile{Data: []byte("should-not-be-read")}}
	var artifact, osv, vex string
	svc := loopServices(versions, advisories, localIndex{}, eco, partner)
	svc.applyRegistry = func(_, a, o, v string) error {
		artifact, osv, vex = a, o, v
		return nil
	}
	in := Input{Partner: "sonatype", Repository: "lightwell/java/validated", APIURL: defaultAPIURL, Apply: true}
	require.NoError(t, execute(context.Background(), in, svc))
	assert.Equal(t, 0, eco.vexCalls)
	require.Len(t, partner.docs, 1)
	assert.Empty(t, partner.docs[0].VEX)
	assert.Equal(t, []byte("validated-sbom"), partner.docs[0].SBOM)
	assert.Equal(t, "https://packages.redhat.com/lightwell/java/validated", artifact)
	assert.Empty(t, osv)
	assert.Empty(t, vex)
}

func TestChecksumHTTPErrorStopsBeforeDeliver(t *testing.T) {
	versions := []versionRow{
		version("org.example", "demo", "1.0.0"),
		version("org.example", "demo", "2.0.0"),
	}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0", "2.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{}
	eco := &recordingEco{sumErr: errors.New("HTTP 500 from sidecar")}
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, localIndex{}, eco, partner))
	require.ErrorContains(t, err, "HTTP 500")
	assert.Empty(t, partner.calls)
}

func TestCatalogBasesForRemediated(t *testing.T) {
	var artifact, osv, vex string
	svc := loopServices(nil, nil, localIndex{}, &recordingEco{}, &recordingPartner{})
	svc.applyRegistry = func(_, a, o, v string) error {
		artifact, osv, vex = a, o, v
		return nil
	}
	svc.fetchVersions = func(context.Context, Input, catalogRow, zerolog.Logger) ([]versionRow, error) {
		return nil, errCredential
	}
	in := remediatedInput()
	in.Apply = false
	err := execute(context.Background(), in, svc)
	require.ErrorIs(t, err, errCredential)
	assert.Equal(t, "https://packages.redhat.com/lightwell/java/remediated", artifact)
	assert.Equal(t, "https://packages.redhat.com/lightwell/osv/java/remediated", osv)
	assert.Equal(t, "https://packages.redhat.com/lightwell/vex/java/remediated", vex)
}

func TestParseInputFlags(t *testing.T) {
	t.Setenv("BRIDGE_BACKFILL_PARTNER", "")
	t.Setenv("BRIDGE_BACKFILL_REPOSITORY", "")
	t.Setenv("BRIDGE_BACKFILL_API_URL", "")
	t.Setenv("BRIDGE_BACKFILL_LIMIT", "")
	t.Setenv("BRIDGE_BACKFILL_APPLY", "")
	in, err := ParseInput([]string{
		"--partner", "sonatype",
		"--repository", "lightwell/java/remediated",
		"--api-url", "https://example.test/api/lightwell/v0.1",
		"--dir", "drops",
		"--corrections", "fixes",
		"--limit", "1",
		"--apply",
		"--out", "keys",
	})
	require.NoError(t, err)
	assert.Equal(t, "sonatype", in.Partner)
	assert.Equal(t, "lightwell/java/remediated", in.Repository)
	assert.Equal(t, "https://example.test/api/lightwell/v0.1", in.APIURL)
	assert.Equal(t, "drops", in.Dir)
	assert.Equal(t, "fixes", in.Corrections)
	assert.Equal(t, 1, in.Limit)
	assert.True(t, in.Apply)
	assert.Equal(t, "keys", in.Out)
}

func TestDirFlagsAreNotCloudEnv(t *testing.T) {
	t.Setenv("BRIDGE_BACKFILL_DIR", "from-env")
	t.Setenv("BRIDGE_BACKFILL_CORRECTIONS", "from-env")
	t.Setenv("BRIDGE_BACKFILL_PARTNER", "sonatype")
	t.Setenv("BRIDGE_BACKFILL_REPOSITORY", "lightwell/java/remediated")
	t.Setenv("BRIDGE_BACKFILL_API_URL", "")
	t.Setenv("BRIDGE_BACKFILL_LIMIT", "")
	t.Setenv("BRIDGE_BACKFILL_APPLY", "")
	in, err := ParseInput(nil)
	require.NoError(t, err)
	assert.Empty(t, in.Dir)
	assert.Empty(t, in.Corrections)
}

func TestDryRunLimitCapsAssembledReleases(t *testing.T) {
	versions := []versionRow{
		version("org.example", "demo", "1.0.0"),
		version("org.example", "demo", "2.0.0"),
	}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0", "2.0.0"}, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{}
	eco := &recordingEco{sbom: demoSBOM("1.0.0"), vex: pulpVEX("CVE-2024-11111")}
	in := remediatedInput()
	in.Apply = false
	in.Limit = 1
	svc := loopServices(versions, advisories, localIndex{}, eco, partner)
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.NoError(t, err)
	assert.Equal(t, 1, eco.sbomCalls)
	assert.Equal(t, 1, eco.vexCalls)
	assert.Equal(t, 1, eco.artifactCalls)
	assert.Equal(t, 1, eco.checksumCalls)
	assert.Empty(t, partner.calls)
}

func TestDryRunMissingSBOMSkipsAfterArtifactRead(t *testing.T) {
	buf := captureLog(t)
	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	eco := &recordingEco{vex: pulpVEX("CVE-2024-11111")}
	in := remediatedInput()
	in.Apply = false
	svc := loopServices(versions, advisories, localIndex{}, eco, &recordingPartner{})
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.NoError(t, err)
	assert.Equal(t, 1, eco.artifactCalls)
	assert.Equal(t, 1, eco.checksumCalls)
	assert.Equal(t, 1, eco.sbomCalls)
	assert.Equal(t, 0, eco.vexCalls)
	assert.Contains(t, buf.String(), `"status":"skipped"`)
	assert.Contains(t, buf.String(), "missing SBOM")
	assert.NotContains(t, buf.String(), `"status":"dry-run"`)
}

func TestDocumentCheckLocalMissDoesNotReadPulp(t *testing.T) {
	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	purl := (&mavenSource{}).Purl("org.example", "demo", "1.0.0")
	local := localIndex{byPurl: map[string]*localDoc{
		purl: {sbom: []byte("local-sbom"), hasSBOM: true},
	}}
	eco := &recordingEco{sbom: []byte("pulp-sbom"), vex: vexFile{Data: publicVEX("CVE-2024-11111"), Name: "pulp.json"}}
	in := remediatedInput()
	in.Apply = false
	buf := captureLog(t)
	svc := loopServices(versions, advisories, local, eco, &recordingPartner{})
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.NoError(t, err)
	assert.Equal(t, 0, eco.sbomCalls)
	assert.Equal(t, 0, eco.vexCalls)
	assert.Equal(t, 0, eco.artifactCalls)
	assert.Equal(t, 0, eco.checksumCalls)
	assert.Contains(t, buf.String(), `"status":"skipped"`)
	assert.Contains(t, buf.String(), "missing VEX")
}

func TestDryRunNonPublicVEXFailsAndContinues(t *testing.T) {
	buf := captureLog(t)
	versions := []versionRow{version("org.example", "demo", "1.0.0")}
	advisories := []advisoryRow{advisory("org.example:demo", []string{"1.0.0"}, []string{"CVE-2024-11111"})}
	eco := &recordingEco{sbom: []byte("sbom"), vex: vexFile{Data: publicVEX("LTWL-0001"), Name: "v.json"}}
	in := remediatedInput()
	in.Apply = false
	svc := loopServices(versions, advisories, localIndex{}, eco, &recordingPartner{})
	svc.openHandler = func(string) (jfrog_bridge.PartnerHandler, error) {
		t.Fatal("handler opened")
		return nil, nil
	}
	err := execute(context.Background(), in, svc)
	require.NoError(t, err)
	assert.Equal(t, 1, eco.artifactCalls)
	assert.Equal(t, 1, eco.checksumCalls)
	assert.Contains(t, buf.String(), `"status":"failed"`)
	assert.Contains(t, buf.String(), "LTWL-0001")
	assert.NotContains(t, buf.String(), `"status":"dry-run"`)
	assert.NotContains(t, buf.String(), "parse SBOM")
}

func TestPresentObjectDoesNotStop(t *testing.T) {
	var versions []versionRow
	var fixed []string
	for i := 1; i <= 21; i++ {
		ver := fmt.Sprintf("1.0.%d", i)
		versions = append(versions, version("org.example", "demo", ver))
		fixed = append(fixed, ver)
	}
	advisories := []advisoryRow{advisory("org.example:demo", fixed, []string{"CVE-2024-11111"})}
	partner := &recordingPartner{errs: make([]error, 21)}
	for i := range partner.errs {
		partner.errs[i] = fmt.Errorf("StatusCode: 403: %w", &jfrog_bridge.ObjectPresentError{Key: "packages/maven/a.zip"})
	}
	eco := &recordingEco{sbom: []byte("sbom"), vex: vexFile{Data: publicVEX("CVE-2024-11111"), Name: "v.json"}}
	err := execute(context.Background(), remediatedInput(), loopServices(versions, advisories, localIndex{}, eco, partner))
	require.NoError(t, err)
	assert.Len(t, partner.calls, 21)
}

func TestFailureClassPresentIsNotAuth(t *testing.T) {
	err := fmt.Errorf("StatusCode: 403: %w", &jfrog_bridge.ObjectPresentError{Key: "a"})
	assert.Equal(t, "other", failureClass(err))
	assert.NotContains(t, (&jfrog_bridge.ObjectPresentError{Key: "a"}).Error(), "403")
	assert.Equal(t, "auth", failureClass(errors.New("upload bundle: StatusCode: 403")))
}
