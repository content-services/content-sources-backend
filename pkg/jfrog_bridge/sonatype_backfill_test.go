package jfrog_bridge

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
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

func TestRemediationsFromFlatPage_SkipsRefusedAndIncomplete(t *testing.T) {
	page := []byte(`{"results":[
		{"group_id":"com.example","artifact_id":"lib","version":"1.2.3"},
		{"group_id":"org.example","artifact_id":"lib-demo","version":"1.0.0"},
		{"group_id":"junit","artifact_id":"junit","version":""},
		{"group_id":"junit","artifact_id":"junit","version":"4.12.0.rhlw-00002"}
	]}`)
	got, next, err := remediationsFromFlatPage(page)
	require.NoError(t, err)
	assert.Empty(t, next)
	require.Len(t, got, 2)
	assert.Equal(t, Remediation{GroupID: "com.example", ArtifactID: "lib", Version: "1.2.3"}, got[0])
	assert.Equal(t, Remediation{GroupID: "junit", ArtifactID: "junit", Version: "4.12.0.rhlw-00002"}, got[1])
}

func TestListPrimaryJARs_ReadsFlatCatalog(t *testing.T) {
	var paths []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		switch {
		case r.URL.Path == "/api/pulp/lightwell/api/v3/repositories/maven/maven/" && r.URL.Query().Get("name") == backfillRepositoryName:
			_, _ = w.Write([]byte(`{"results":[{"name":"java-backport-landing","pulp_href":"/api/pulp/lightwell/api/v3/repositories/maven/maven/abc/"}]}`))
		case r.URL.Path == "/api/pulp/lightwell/api/v3/repositories/maven/maven/abc/packages/flat/" && r.URL.Query().Get("cursor") == "":
			_, _ = fmt.Fprintf(w, `{"next":"%s/api/pulp/lightwell/api/v3/repositories/maven/maven/abc/packages/flat/?pagination=cursor&cursor=2","results":[{"group_id":"com.example","artifact_id":"lib","version":"1.0.0"},{"group_id":"org.example","artifact_id":"lib-demo","version":"1.0.0"}]}`, srv.URL)
		case r.URL.Query().Get("cursor") == "2":
			_, _ = w.Write([]byte(`{"results":[{"group_id":"junit","artifact_id":"junit","version":"4.12.0.rhlw-00002"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	client := &httpRegistryClient{httpClient: srv.Client(), registryURL: srv.URL + "/lightwell/java/remediated", maxRetries: 0}
	got, err := client.listPrimaryJARs(context.Background())
	require.NoError(t, err)
	require.Len(t, paths, 3)
	assert.Contains(t, paths[0], "name=java-backport-landing")
	assert.Contains(t, paths[1], "/packages/flat/")
	require.Len(t, got, 2)
	assert.Equal(t, "lib", got[0].ArtifactID)
	assert.Equal(t, "junit", got[1].ArtifactID)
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

	keys, err := deliverSonatypeBackfill(context.Background(), src, s3, rem, local, "")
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

func TestDeliverSonatypeBackfill_ExistingObjectDoesNotStopTheOthers(t *testing.T) {
	src := newBackfillSource()
	s3 := newFakeS3Uploader()
	rem := springBackfillRemediation()
	zipKey := "packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.zip"
	s3.failKeys = map[string]error{zipKey: &ObjectPresentError{Key: zipKey}}
	local := &localRelease{sbom: testSBOMBody, vexName: "CVE-1.bom.json", vex: testVEXBody}

	keys, err := deliverSonatypeBackfill(context.Background(), src, s3, rem, local, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), zipKey)
	assert.NotContains(t, keys, zipKey)
	assert.Equal(t, []string{
		"vex/CVE-1.bom.json",
		"packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.bom.json",
	}, keys)
	assert.Equal(t, keys, s3.order)
}

func TestDeliverSonatypeBackfill_LocalReplacesPulp(t *testing.T) {
	src := newBackfillSource()
	src.bom = []byte(`{"components":[{"group":"org.springframework","name":"spring-core","version":"5.3.18.rhlw-00003","purl":"pkg:maven/org.springframework/spring-core@5.3.18.rhlw-00003","pedigree":{"patches":[{"resolves":[{"id":"CVE-2025-41249"}]}]}}]}`)
	s3 := newFakeS3Uploader()
	local := &localRelease{sbom: testSBOMBody, vexName: "local-vex.json", vex: []byte(`{"local":true}`)}

	_, err := deliverSonatypeBackfill(context.Background(), src, s3, springBackfillRemediation(), local, "")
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

	_, err := deliverSonatypeBackfill(context.Background(), src, s3, springBackfillRemediation(), nil, "")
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

	_, err := deliverSonatypeBackfill(context.Background(), src, s3, springBackfillRemediation(), local, "")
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

	err := runSonatypeBackfill(context.Background(), src, local, nil, "", false, 0, func() (S3Uploader, error) {
		opened = true
		return nil, errors.New("s3 opened")
	})
	require.NoError(t, err)
	assert.False(t, opened)
	assert.Equal(t, 1, src.jarFetches)
}

func TestRunSonatypeBackfill_Limit(t *testing.T) {
	src := newBackfillSource()
	first := Remediation{GroupID: "com.example", ArtifactID: "aaa", Version: "1.0.0"}
	second := Remediation{GroupID: "com.example", ArtifactID: "zzz", Version: "1.0.0"}
	src.listed = []Remediation{second, first}
	local := map[string]localRelease{
		gavKey(first):  {sbom: flatTestSBOM(first), vexName: "a.json", vex: []byte(`{}`)},
		gavKey(second): {sbom: flatTestSBOM(second), vexName: "b.json", vex: []byte(`{}`)},
	}
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, local, nil, "", false, 1, func() (S3Uploader, error) {
		return nil, errors.New("s3 opened")
	})
	require.NoError(t, err)
	assert.Equal(t, 1, src.jarFetches)
}

func flatTestSBOM(rem Remediation) []byte {
	return []byte(fmt.Sprintf(
		`{"components":[{"group":"%s","name":"%s","version":"%s","purl":"pkg:maven/%s/%s@%s"}]}`,
		rem.GroupID, rem.ArtifactID, rem.Version, rem.GroupID, rem.ArtifactID, rem.Version,
	))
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

	err := runSonatypeBackfill(context.Background(), src, local, nil, "", true, 0, func() (S3Uploader, error) {
		return s3, nil
	})
	require.EqualError(t, err, "1 releases failed")
	require.Len(t, s3.order, 3)
	assert.Contains(t, s3.order[2], "spring-core-5.3.18.rhlw-00003.bom.json")
}

func TestLoadLocalReleases(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "pulp", "vex"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pulp", "one.bom.json"), testSBOMBody, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pulp", "vex", "CVE-1.bom.json"), testVEXBody, 0o600))
	actions := `{
	  "builds": [{
	    "module": "pkg:maven/org.springframework/spring-core@5.3.18.rhlw-00003",
	    "sbom": {"file": "pulp/one.bom.json"},
	    "vex": {"file": "pulp/vex/CVE-1.bom.json"}
	  }]
	}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, backfillActionsFile), []byte(actions), 0o600))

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
	require.NoError(t, os.WriteFile(filepath.Join(dir, backfillActionsFile), []byte(actions), 0o600))
	_, err := loadLocalReleases(dir)
	require.Error(t, err)
}

func TestRefuseBackfillInputs(t *testing.T) {
	safe := sonatypeConfig{registryConfig: registryConfig{
		RegistryURL:    remediatedArtifactBase,
		RegistryVEXURL: remediatedVEXBase,
	}}
	require.NoError(t, refuseBackfillInputs("/drops", "", "", safe))

	cases := []string{"predisclosure", "java/predisclosure-demo", "/demo", "demo=true"}
	for _, marker := range cases {
		t.Run(marker, func(t *testing.T) {
			err := refuseBackfillInputs("/drops/"+marker, "", "", safe)
			require.Error(t, err)
		})
	}
	require.NoError(t, refuseBackfillInputs("/drops?demo=false", "", "", safe))
}

func TestRunSonatypeBackfill_CorrectionsOverrideDirAndPulp(t *testing.T) {
	src := newBackfillSource()
	rem := springBackfillRemediation()
	src.listed = []Remediation{rem}
	src.bom = markedBackfillSBOM(rem, "pulp")
	dirDocs := map[string]localRelease{
		gavKey(rem): {sbom: markedBackfillSBOM(rem, "dir"), vexName: "dir.json", vex: []byte(`{"marker":"dir"}`)},
	}
	correctionDocs := map[string]localRelease{
		gavKey(rem): {sbom: markedBackfillSBOM(rem, "corrections"), vexName: "corrections.json", vex: []byte(`{"marker":"corrections"}`)},
	}
	s3 := newFakeS3Uploader()
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, dirDocs, correctionDocs, "", true, 0, func() (S3Uploader, error) {
		return s3, nil
	})
	require.NoError(t, err)
	require.Len(t, s3.order, 3)
	assert.Equal(t, markedBackfillSBOM(rem, "corrections"), s3.objects[s3.order[2]].data)
	assert.Equal(t, []byte(`{"marker":"corrections"}`), s3.objects[s3.order[1]].data)
	assert.Contains(t, s3.order[1], "corrections.json")
	assert.Zero(t, src.bomFetches)
	assert.Zero(t, src.vexFetches)
}

func TestRunSonatypeBackfill_SkipsSiblingWithoutSBOM(t *testing.T) {
	src := newBackfillSource()
	good := springBackfillRemediation()
	sibling := Remediation{GroupID: good.GroupID, ArtifactID: "spring-jcl", Version: good.Version}
	src.listed = []Remediation{sibling, good}
	src.absentArtifact = sibling.ArtifactID
	dirDocs := map[string]localRelease{
		gavKey(good): {sbom: testSBOMBody, vexName: "good.json", vex: testVEXBody},
	}
	s3 := newFakeS3Uploader()
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, dirDocs, nil, "", true, 0, func() (S3Uploader, error) {
		return s3, nil
	})
	require.NoError(t, err)
	require.Len(t, s3.order, 3)
	assert.Contains(t, s3.order[2], "spring-core-5.3.18.rhlw-00003.bom.json")
	assert.NotContains(t, strings.Join(s3.order, " "), "spring-jcl")
	assert.Equal(t, 1, src.bomFetches)
	assert.Zero(t, src.vexFetches)
	assert.Equal(t, 1, src.jarFetches)
}

func TestRunSonatypeBackfill_DeliversColleagueAbsentFromFlatList(t *testing.T) {
	src := newBackfillSource()
	listed := springBackfillRemediation()
	colleague := Remediation{GroupID: "org.apache.avro", ArtifactID: "avro-compiler", Version: "1.9.2.rhlw-00004"}
	src.listed = []Remediation{listed}
	dirDocs := map[string]localRelease{
		gavKey(listed):    {sbom: testSBOMBody, vexName: "listed.json", vex: testVEXBody},
		gavKey(colleague): {sbom: markedBackfillSBOM(colleague, "colleague"), vexName: "colleague.json", vex: []byte(`{"marker":"colleague"}`)},
	}
	s3 := newFakeS3Uploader()
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, dirDocs, nil, "", true, 0, func() (S3Uploader, error) {
		return s3, nil
	})
	require.NoError(t, err)
	require.Len(t, s3.order, 6)
	assert.Contains(t, strings.Join(s3.order, " "), "avro-compiler-1.9.2.rhlw-00004.bom.json")
	assert.Equal(t, 2, src.jarFetches)
	assert.Zero(t, src.bomFetches)
}

func TestRunSonatypeBackfill_SkipsWithdrawnLog4j(t *testing.T) {
	src := newBackfillSource()
	withdrawn := Remediation{GroupID: "org.apache.logging.log4j", ArtifactID: "log4j", Version: "2.7.0.rhlw-00001"}
	src.listed = []Remediation{withdrawn}
	src.bom = markedBackfillSBOM(withdrawn, "pulp")
	dirDocs := map[string]localRelease{
		gavKey(withdrawn): {sbom: markedBackfillSBOM(withdrawn, "dir"), vexName: "vex.json", vex: []byte(`{"marker":"dir"}`)},
	}
	s3 := newFakeS3Uploader()
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, dirDocs, nil, "", true, 0, func() (S3Uploader, error) {
		return s3, nil
	})
	require.NoError(t, err)
	assert.Empty(t, s3.order)
	assert.Zero(t, src.jarFetches)
	assert.Zero(t, src.bomFetches)
}

func TestRunSonatypeBackfill_OutWritesFilesAndDoesNotOpenS3(t *testing.T) {
	src := newBackfillSource()
	rem := springBackfillRemediation()
	src.listed = []Remediation{rem}
	dirDocs := map[string]localRelease{
		gavKey(rem): {sbom: testSBOMBody, vexName: "CVE-1.bom.json", vex: testVEXBody},
	}
	out := t.TempDir()
	opened := false
	restoreLog(t)

	err := runSonatypeBackfill(context.Background(), src, dirDocs, nil, out, true, 0, func() (S3Uploader, error) {
		opened = true
		return nil, errors.New("s3 opened")
	})
	require.NoError(t, err)
	assert.False(t, opened)

	zipRel := "packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.zip"
	sbomRel := "packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.bom.json"
	vexRel := "vex/CVE-1.bom.json"
	zipPath := filepath.Join(out, filepath.FromSlash(zipRel))
	sbomPath := filepath.Join(out, filepath.FromSlash(sbomRel))
	vexPath := filepath.Join(out, filepath.FromSlash(vexRel))
	zipData, err := os.ReadFile(zipPath)
	require.NoError(t, err)
	sbomData, err := os.ReadFile(sbomPath)
	require.NoError(t, err)
	vexData, err := os.ReadFile(vexPath)
	require.NoError(t, err)
	assert.Equal(t, testSBOMBody, sbomData)
	assert.Equal(t, testVEXBody, vexData)
	assert.Equal(t, []string{
		"spring-core-5.3.18.rhlw-00003.jar",
		"spring-core-5.3.18.rhlw-00003.pom",
	}, zipEntryNames(t, zipData))
	manifest, err := os.ReadFile(filepath.Join(out, "manifest.tsv"))
	require.NoError(t, err)
	assert.Contains(t, string(manifest), "gav\tzip\tsbom\tvex\n")
	assert.Contains(t, string(manifest), gavKey(rem)+"\t"+zipRel+"\t"+sbomRel+"\t"+vexRel)
	assert.NotContains(t, string(manifest), ".asc")
	_, err = os.Stat(filepath.Join(out, "zips"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(out, "sbom"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestLoadCorrectionReleases_ReadsNamedCorrectedFiles(t *testing.T) {
	dir := t.TempDir()
	rootBuild := "sample-1.0.0"
	rootSBOM := []byte(`{"marker":"root-corrected"}`)
	rootVEX := []byte(`{"marker":"root-vex"}`)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, rootBuild, "corrected", "sbom"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, rootBuild, "corrected", "vex"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, rootBuild, "original", "sbom"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, rootBuild, "corrected", "sbom", "widget-1.0.0.bom.json"), rootSBOM, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, rootBuild, "corrected", "vex", "CVE-2024-1-2026-01-01T00:00:00Z.bom.json"), rootVEX, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, rootBuild, "corrected", "sbom", "widget-1.0.0.bom.json.sha256"), []byte("checksum"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, rootBuild, "corrected", "vex", "CVE-2024-1-2026-01-01T00:00:00Z.bom.json.asc"), []byte("sig"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, rootBuild, "original", "sbom", "widget-1.0.0.bom.json"), []byte(`{"marker":"original"}`), 0o600))

	groupDir := filepath.Join(dir, "LWLP-6380-wrong-base-version", "group-a")
	groupSBOM := []byte(`{"marker":"group-corrected"}`)
	groupVEX := []byte(`{"marker":"group-vex"}`)
	require.NoError(t, os.MkdirAll(filepath.Join(groupDir, "corrected", "sbom"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(groupDir, "corrected", "vex"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(groupDir, "original", "sbom"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(groupDir, "osv"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(groupDir, "corrected", "sbom", "other-2.0.0.bom.json"), groupSBOM, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(groupDir, "corrected", "vex", "2026-01-02T00:00:00Z.bom.json"), groupVEX, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(groupDir, "original", "sbom", "other-2.0.0.bom.json"), []byte(`{"marker":"original"}`), 0o600))

	rootActions := `{
	  "builds": [{
	    "build": "sample-1.0.0",
	    "vex_add": [{
	      "path": "vex/java/remediated/CVE-2024-1-2026-01-01T00:00:00Z.bom.json",
	      "module": "com.example:widget@1.0.0"
	    }],
	    "sbom_replace": [{
	      "path": "java/remediated/com/example/widget/1.0.0/widget-1.0.0.bom.json"
	    }]
	  }]
	}`
	groupActions := `{
	  "builds": [{
	    "module": "com.example:other@2.0.0",
	    "sbom_replace": {"path": "java/remediated/com/example/other/2.0.0/other-2.0.0.bom.json"},
	    "vex_add": {"path": "vex/java/remediated/2026-01-02T00:00:00Z.bom.json"}
	  }]
	}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, correctionsActionsFile), []byte(rootActions), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(groupDir, "vex-sbom-actions.json"), []byte(groupActions), 0o600))

	got, err := loadCorrectionReleases(dir)
	require.NoError(t, err)
	require.Len(t, got, 2)
	root := got["com.example:widget:1.0.0"]
	assert.Equal(t, rootSBOM, root.sbom)
	assert.Equal(t, rootVEX, root.vex)
	assert.Equal(t, "CVE-2024-1-2026-01-01T00:00:00Z.bom.json", root.vexName)
	group := got["com.example:other:2.0.0"]
	assert.Equal(t, groupSBOM, group.sbom)
	assert.Equal(t, groupVEX, group.vex)
	assert.Equal(t, "2026-01-02T00:00:00Z.bom.json", group.vexName)
}

func TestLoadOneCorrectionFile_RejectsOriginalPath(t *testing.T) {
	dir := t.TempDir()
	actions := `{
	  "builds": [{
	    "build": "sample-1.0.0",
	    "vex_add": [{"path": "original/vex/a.bom.json", "module": "com.example:widget@1.0.0"}],
	    "sbom_replace": [{"path": "java/remediated/com/example/widget/1.0.0/widget-1.0.0.bom.json"}]
	  }]
	}`
	path := filepath.Join(dir, correctionsActionsFile)
	require.NoError(t, os.WriteFile(path, []byte(actions), 0o600))
	err := loadOneCorrectionFile(path, true, map[string]localRelease{})
	require.Error(t, err)
}

func TestFetchBOM_NotFoundDoesNotRequestCycloneDX(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	client := &httpRegistryClient{httpClient: srv.Client(), registryURL: srv.URL, maxRetries: 0}
	body, err := client.fetchBOM(context.Background(), "com.example", "lib", "1.0.0")
	require.NoError(t, err)
	assert.Nil(t, body)
	require.Len(t, paths, 1)
	assert.Equal(t, "/com/example/lib/1.0.0/lib-1.0.0.bom.json", paths[0])
	assert.NotContains(t, paths[0], "cyclonedx")
}

func markedBackfillSBOM(rem Remediation, marker string) []byte {
	return []byte(fmt.Sprintf(
		`{"marker":"%s","components":[{"group":"%s","name":"%s","version":"%s","purl":"pkg:maven/%s/%s@%s"}]}`,
		marker, rem.GroupID, rem.ArtifactID, rem.Version, rem.GroupID, rem.ArtifactID, rem.Version,
	))
}

func springBackfillRemediation() Remediation {
	return Remediation{GroupID: "org.springframework", ArtifactID: "spring-core", Version: "5.3.18.rhlw-00003"}
}

type backfillSource struct {
	*fakeRegistry
	bom            []byte
	listed         []Remediation
	bomFetches     int
	vexFetches     int
	jarFetches     int
	failArtifact   string
	absentArtifact string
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

func (b *backfillSource) fetchBOM(_ context.Context, _, artifactID, _ string) ([]byte, error) {
	b.bomFetches++
	if b.absentArtifact != "" && artifactID == b.absentArtifact {
		return nil, nil
	}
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
