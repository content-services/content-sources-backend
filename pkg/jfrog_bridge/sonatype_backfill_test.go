package jfrog_bridge

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemediationsFromManifest_PrimaryJAROnly(t *testing.T) {
	manifest := []byte(strings.Join([]string{
		"com/example/lib/1.2.3/lib-1.2.3.jar,abc,10",
		"com/example/lib/1.2.3/lib-1.2.3-sources.jar,abc,11",
		"com/example/lib/1.2.3/lib-1.2.3-javadoc.jar,abc,12",
		"com/example/lib/1.2.3/lib-1.2.3.pom,abc,13",
		"com/example/lib/1.2.3/lib-1.2.3.jar.sha256,abc,14",
		"com/example/lib/1.2.3/lib-1.2.3.bom.json,abc,15",
		"com/example/lib/1.2.3/lib-1.2.3.bom.json.asc,abc,16",
		"./junit/junit/4.12.0.rhlw-00002/junit-4.12.0.rhlw-00002.jar,abc,17",
		"org/example/lib-demo/1.0.0/lib-demo-1.0.0.jar,abc,18",
	}, "\n") + "\n")
	got := remediationsFromManifest(manifest)
	require.Len(t, got, 2)
	assert.Equal(t, Remediation{GroupID: "com.example", ArtifactID: "lib", Version: "1.2.3"}, got[0])
	assert.Equal(t, Remediation{GroupID: "junit", ArtifactID: "junit", Version: "4.12.0.rhlw-00002"}, got[1])
}

func TestListPrimaryJARs_ReadsRegistryManifest(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.URL.Path != "/PULP_MANIFEST" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("com/example/lib/1.0.0/lib-1.0.0.jar,abc,4\n"))
	}))
	t.Cleanup(srv.Close)

	client := &httpRegistryClient{httpClient: srv.Client(), registryURL: srv.URL, maxRetries: 0}
	got, err := client.listPrimaryJARs(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "/PULP_MANIFEST", gotPath)
	require.Len(t, got, 1)
	assert.Equal(t, "lib", got[0].ArtifactID)
}

func TestFetchBOM_DoesNotRequestSignature(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, ".asc") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("bom-bytes"))
	}))
	t.Cleanup(srv.Close)

	client := &httpRegistryClient{httpClient: srv.Client(), registryURL: srv.URL, maxRetries: 0}
	body, err := client.fetchBOM(context.Background(), "com.example", "lib", "1.0.0")
	require.NoError(t, err)
	assert.Equal(t, []byte("bom-bytes"), body)
	require.Len(t, paths, 1)
	assert.Equal(t, "/com/example/lib/1.0.0/lib-1.0.0.bom.json", paths[0])
}

func TestDeliverSonatypeBackfill_ZipEntries(t *testing.T) {
	src := newBackfillSource()
	src.classifiers = map[string][]byte{"sources": []byte("sources-bytes")}
	s3 := newFakeS3Uploader()
	rem := springBackfillRemediation()
	local := &localRelease{sbom: testSBOMBody, vexName: "CVE-2025-41249-2026-07-15T14:02:27Z.bom.json", vex: testVEXBody}

	keys, err := deliverSonatypeBackfill(context.Background(), src, s3, rem, local)
	require.NoError(t, err)
	require.Equal(t, keys, s3.order)
	for _, key := range s3.order {
		assert.NotContains(t, key, ".asc")
	}
	assert.Equal(t, []string{
		"packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.zip",
		"vex/CVE-2025-41249-2026-07-15T14:02:27Z.bom.json",
		"packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.bom.json",
	}, s3.order)
	assert.Equal(t, testSBOMBody, s3.objects[s3.order[2]].data)
	assert.Equal(t, testVEXBody, s3.objects[s3.order[1]].data)
	assert.Equal(t, []string{
		"spring-core-5.3.18.rhlw-00003.jar",
		"spring-core-5.3.18.rhlw-00003.pom",
		"spring-core-5.3.18.rhlw-00003-sources.jar",
	}, zipEntryNames(t, s3.objects[s3.order[0]].data))
	assert.Zero(t, src.bomFetches)
	assert.Zero(t, src.vexFetches)
}

func TestDeliverSonatypeBackfill_LocalReplacesPulp(t *testing.T) {
	src := newBackfillSource()
	src.bom = []byte(`{"components":[{"group":"org.springframework","name":"spring-core","version":"5.3.18.rhlw-00003","purl":"pkg:maven/org.springframework/spring-core@5.3.18.rhlw-00003","pedigree":{"patches":[{"resolves":[{"id":"CVE-2025-41249"}]}]}}]}`)
	s3 := newFakeS3Uploader()
	local := &localRelease{sbom: testSBOMBody, vexName: "local-vex.json", vex: []byte(`{"local":true}`)}

	_, err := deliverSonatypeBackfill(context.Background(), src, s3, springBackfillRemediation(), local)
	require.NoError(t, err)
	assert.Equal(t, testSBOMBody, s3.objects[s3.order[2]].data)
	assert.Equal(t, []byte(`{"local":true}`), s3.objects[s3.order[1]].data)
	assert.Zero(t, src.bomFetches)
	assert.Zero(t, src.vexFetches)
}

func TestDeliverSonatypeBackfill_UsesPulpWhenLocalAbsent(t *testing.T) {
	src := newBackfillSource()
	src.bom = []byte(`{"serialNumber":"urn:uuid:6ba7b810-9dad-11d1-80b4-00c04fd430c8","metadata":{"timestamp":"2026-11-04T17:26:03Z"},"components":[{"group":"org.springframework","name":"spring-core","version":"5.3.18.rhlw-00003","purl":"pkg:maven/org.springframework/spring-core@5.3.18.rhlw-00003","pedigree":{"patches":[{"resolves":[{"id":"CVE-2025-41249"}]}]}}]}`)
	s3 := newFakeS3Uploader()

	_, err := deliverSonatypeBackfill(context.Background(), src, s3, springBackfillRemediation(), nil)
	require.NoError(t, err)
	assert.Equal(t, src.bom, s3.objects[s3.order[2]].data)
	assert.Equal(t, "vex/"+testVEXDeliveredName, s3.order[1])
	assert.Equal(t, 1, src.bomFetches)
	assert.Equal(t, 1, src.vexFetches)
	for _, key := range s3.order {
		assert.NotContains(t, key, ".asc")
	}
}

func TestDeliverSonatypeBackfill_MismatchedSBOMIsNotUploaded(t *testing.T) {
	src := newBackfillSource()
	s3 := newFakeS3Uploader()
	bad := []byte(`{"components":[{"group":"org.springframework","name":"spring-core","version":"9.9.9","purl":"pkg:maven/org.springframework/spring-core@9.9.9"}]}`)
	local := &localRelease{sbom: bad, vexName: "vex.json", vex: []byte(`{}`)}

	_, err := deliverSonatypeBackfill(context.Background(), src, s3, springBackfillRemediation(), local)
	require.Error(t, err)
	assert.Empty(t, s3.order)
	assert.Zero(t, src.jarFetches)
}

func TestRunSonatypeBackfill_DryRunDoesNotOpenS3(t *testing.T) {
	src := newBackfillSource()
	src.listed = []Remediation{springBackfillRemediation()}
	local := map[string]localRelease{
		gavKey(springBackfillRemediation()): {sbom: testSBOMBody, vexName: "vex.json", vex: testVEXBody},
	}
	opened := false
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, local, false, func() (S3Uploader, error) {
		opened = true
		return nil, errors.New("s3 opened")
	})
	require.NoError(t, err)
	assert.False(t, opened)
	assert.Zero(t, src.jarFetches)
}

func TestRunSonatypeBackfill_FailureDoesNotStopTheRest(t *testing.T) {
	src := newBackfillSource()
	src.failArtifact = "missing"
	good := springBackfillRemediation()
	bad := Remediation{GroupID: "com.example", ArtifactID: "missing", Version: "1.0.0"}
	src.listed = []Remediation{bad, good}
	badSBOM := []byte(`{"components":[{"group":"com.example","name":"missing","version":"1.0.0","purl":"pkg:maven/com.example/missing@1.0.0"}]}`)
	local := map[string]localRelease{
		gavKey(bad):  {sbom: badSBOM, vexName: "bad.json", vex: []byte(`{}`)},
		gavKey(good): {sbom: testSBOMBody, vexName: "good.json", vex: testVEXBody},
	}
	s3 := newFakeS3Uploader()
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, local, true, func() (S3Uploader, error) {
		return s3, nil
	})
	require.EqualError(t, err, "1 releases failed")
	require.Len(t, s3.order, 3)
	assert.Contains(t, s3.order[2], "spring-core-5.3.18.rhlw-00003.bom.json")
}

func TestLoadLocalReleases(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "pulp", "vex"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pulp", "one.bom.json"), testSBOMBody, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pulp", "vex", "CVE-1.bom.json"), testVEXBody, 0o644))
	actions := `{
	  "builds": [{
	    "module": "pkg:maven/org.springframework/spring-core@5.3.18.rhlw-00003",
	    "sbom": {"file": "pulp/one.bom.json"},
	    "vex": {"file": "pulp/vex/CVE-1.bom.json"}
	  }]
	}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, backfillActionsFile), []byte(actions), 0o644))

	got, err := loadLocalReleases(dir)
	require.NoError(t, err)
	hit := got["org.springframework:spring-core:5.3.18.rhlw-00003"]
	assert.Equal(t, testSBOMBody, hit.sbom)
	assert.Equal(t, "CVE-1.bom.json", hit.vexName)
	assert.Equal(t, testVEXBody, hit.vex)
}

func TestLoadLocalReleases_RejectsEscape(t *testing.T) {
	dir := t.TempDir()
	actions := `{"builds":[{"module":"pkg:maven/g/a@1","sbom":{"file":"../secret.bom.json"},"vex":{"file":"vex.json"}}]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, backfillActionsFile), []byte(actions), 0o644))
	_, err := loadLocalReleases(dir)
	require.Error(t, err)
}

func TestRefuseBackfillInputs(t *testing.T) {
	safe := sonatypeConfig{registryConfig: registryConfig{
		RegistryURL:    remediatedArtifactBase,
		RegistryVEXURL: remediatedVEXBase,
	}}
	require.NoError(t, refuseBackfillInputs("/drops", safe))

	cases := []string{"predisclosure", "java/predisclosure-demo", "/demo", "demo=true"}
	for _, marker := range cases {
		t.Run(marker, func(t *testing.T) {
			err := refuseBackfillInputs("/drops/"+marker, safe)
			require.Error(t, err)
		})
	}
	require.NoError(t, refuseBackfillInputs("/drops?demo=false", safe))
}

func springBackfillRemediation() Remediation {
	return Remediation{GroupID: "org.springframework", ArtifactID: "spring-core", Version: "5.3.18.rhlw-00003"}
}

type backfillSource struct {
	*fakeRegistry
	bom          []byte
	listed       []Remediation
	bomFetches   int
	vexFetches   int
	jarFetches   int
	failArtifact string
}

func newBackfillSource() *backfillSource {
	return &backfillSource{fakeRegistry: newFakeRegistry()}
}

func (b *backfillSource) FetchJAR(ctx context.Context, groupID, artifactID, version string) ([]byte, string, error) {
	b.jarFetches++
	if artifactID == b.failArtifact {
		return nil, "", errors.New("missing jar")
	}
	return b.fakeRegistry.FetchJAR(ctx, groupID, artifactID, version)
}

func (b *backfillSource) FetchVEX(ctx context.Context, cveIDs []string, groupID, artifactID, version, serialNumber string, sbomTime time.Time) (VEXDocument, error) {
	b.vexFetches++
	return b.fakeRegistry.FetchVEX(ctx, cveIDs, groupID, artifactID, version, serialNumber, sbomTime)
}

func (b *backfillSource) fetchBOM(context.Context, string, string, string) ([]byte, error) {
	b.bomFetches++
	return b.bom, nil
}

func (b *backfillSource) listPrimaryJARs(context.Context) ([]Remediation, error) {
	return b.listed, nil
}

func zipEntryNames(t *testing.T, data []byte) []string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	names := make([]string, 0, len(reader.File))
	for _, file := range reader.File {
		names = append(names, file.Name)
	}
	return names
}

func restoreLog(t *testing.T) {
	t.Helper()
	prev := log.Logger
	log.Logger = zerolog.New(bytes.NewBuffer(nil))
	t.Cleanup(func() { log.Logger = prev })
}
