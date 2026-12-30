package jfrog_bridge

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSonatypeDeliver_ObjectLayout(t *testing.T) {
	s3 := newFakeS3Uploader()
	h := newSonatypeHandler(nil, s3)
	rel := DeliveryRelease{
		GroupID:    "org.springframework",
		ArtifactID: "spring-core",
		Version:    "5.3.18.rhlw-00003",
		Ecosystem:  "maven",
	}
	docs := DeliveryDocs{
		Files: []ArtifactFile{
			{Name: "spring-core-5.3.18.rhlw-00003.jar", Data: []byte("jar-bytes")},
			{Name: "spring-core-5.3.18.rhlw-00003.pom", Data: []byte("<project/>")},
			{Name: "spring-core-5.3.18.rhlw-00003-sources.jar", Data: []byte("src")},
		},
		SBOM:    testSBOMBody,
		VEX:     []byte(`{"vulnerabilities":[{"id":"CVE-2025-41249"}]}`),
		VEXName: "local-vex.bom.json",
	}
	keys, err := h.Deliver(context.Background(), rel, docs)
	require.NoError(t, err)
	require.Equal(t, []string{
		"packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.zip",
		"vex/local-vex.bom.json",
		"packages/maven/org.springframework/spring-core/5.3.18.rhlw-00003/spring-core-5.3.18.rhlw-00003.bom.json",
	}, keys)
	for _, key := range keys {
		assert.False(t, strings.HasSuffix(key, ".asc"))
		assert.NotContains(t, key, "/osv/")
	}
	assert.Equal(t, s3.order, keys)

	zr, err := zip.NewReader(bytes.NewReader(s3.objects[keys[0]].data), int64(len(s3.objects[keys[0]].data)))
	require.NoError(t, err)
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	assert.Equal(t, []string{
		"spring-core-5.3.18.rhlw-00003.jar",
		"spring-core-5.3.18.rhlw-00003.pom",
		"spring-core-5.3.18.rhlw-00003-sources.jar",
	}, names)

	keys, err = h.Deliver(context.Background(), rel, docs)
	require.NoError(t, err)
	assert.Len(t, keys, 3)

	docs.VEX = []byte(`{"vulnerabilities":[{"id":"CVE-2025-99999"}]}`)
	_, err = h.Deliver(context.Background(), rel, docs)
	var conflict *ObjectConflictError
	require.ErrorAs(t, err, &conflict)
}

func TestSonatypeDeliver_PresentZipDoesNotWriteSBOM(t *testing.T) {
	const (
		zipKey  = "packages/maven/org.example/demo/1.0.0/demo-1.0.0.zip"
		vexKey  = "vex/local.vex.json"
		sbomKey = "packages/maven/org.example/demo/1.0.0/demo-1.0.0.bom.json"
	)
	s3 := newFakeS3Uploader()
	s3.present = map[string]error{zipKey: &ObjectPresentError{Key: zipKey}}
	h := newSonatypeHandler(nil, s3)
	keys, err := h.Deliver(context.Background(), DeliveryRelease{
		GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0", Ecosystem: "maven",
	}, DeliveryDocs{
		Files: []ArtifactFile{
			{Name: "demo-1.0.0.jar", Data: []byte("jar")},
			{Name: "demo-1.0.0.pom", Data: []byte("pom")},
		},
		SBOM:    []byte(`{"components":[{"name":"demo","version":"1.0.0","purl":"pkg:maven/org.example/demo@1.0.0","group":"org.example"}]}`),
		VEX:     []byte(`{"vulnerabilities":[{"id":"CVE-2024-11111"}]}`),
		VEXName: "local.vex.json",
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "403")
	assert.Contains(t, err.Error(), zipKey)
	assert.Contains(t, s3.order, vexKey)
	assert.NotContains(t, s3.order, sbomKey)
	assert.Equal(t, []string{vexKey}, keys)
}

func TestSonatypeDeliver_ConflictStopsBeforeSBOM(t *testing.T) {
	const zipKey = "packages/maven/org.example/demo/1.0.0/demo-1.0.0.zip"
	s3 := newFakeS3Uploader()
	s3.present = map[string]error{zipKey: &ObjectConflictError{Key: zipKey}}
	h := newSonatypeHandler(nil, s3)
	_, err := h.Deliver(context.Background(), DeliveryRelease{
		GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0", Ecosystem: "maven",
	}, DeliveryDocs{
		Files: []ArtifactFile{
			{Name: "demo-1.0.0.jar", Data: []byte("jar")},
			{Name: "demo-1.0.0.pom", Data: []byte("pom")},
		},
		SBOM:    []byte(`{"components":[{"name":"demo","version":"1.0.0","purl":"pkg:maven/org.example/demo@1.0.0","group":"org.example"}]}`),
		VEX:     []byte(`{"vulnerabilities":[{"id":"CVE-2024-11111"}]}`),
		VEXName: "local.vex.json",
	})
	var conflict *ObjectConflictError
	require.ErrorAs(t, err, &conflict)
	assert.Empty(t, s3.order)
}

func TestSonatypeDeliver_PutAuthDoesNotWriteSBOM(t *testing.T) {
	s3 := newFakeS3Uploader()
	s3.uploadErr = errors.New("StatusCode: 403")
	h := newSonatypeHandler(nil, s3)
	_, err := h.Deliver(context.Background(), DeliveryRelease{
		GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0", Ecosystem: "maven",
	}, DeliveryDocs{
		Files: []ArtifactFile{
			{Name: "demo-1.0.0.jar", Data: []byte("jar")},
			{Name: "demo-1.0.0.pom", Data: []byte("pom")},
		},
		SBOM:    []byte(`{"components":[{"name":"demo","version":"1.0.0","purl":"pkg:maven/org.example/demo@1.0.0","group":"org.example"}]}`),
		VEX:     []byte(`{"vulnerabilities":[{"id":"CVE-2024-11111"}]}`),
		VEXName: "local.vex.json",
	})
	require.ErrorContains(t, err, "403")
	assert.Empty(t, s3.order)
}

func TestSonatypeDeliver_OmitsEmptyClassifier(t *testing.T) {
	s3 := newFakeS3Uploader()
	h := newSonatypeHandler(nil, s3)
	docs := DeliveryDocs{
		Files: []ArtifactFile{
			{Name: "demo-1.0.0.jar", Data: []byte("jar")},
			{Name: "demo-1.0.0.pom", Data: []byte("pom")},
		},
		SBOM: []byte(`{"components":[{"name":"demo","version":"1.0.0","purl":"pkg:maven/org.example/demo@1.0.0","group":"org.example"}]}`),
	}
	keys, err := h.Deliver(context.Background(), DeliveryRelease{
		GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0", Ecosystem: "maven",
	}, docs)
	require.NoError(t, err)
	require.NotEmpty(t, keys)
	zr, err := zip.NewReader(bytes.NewReader(s3.objects[keys[0]].data), int64(len(s3.objects[keys[0]].data)))
	require.NoError(t, err)
	require.Len(t, zr.File, 2)
	assert.Equal(t, "demo-1.0.0.jar", zr.File[0].Name)
	assert.Equal(t, "demo-1.0.0.pom", zr.File[1].Name)
}

func TestSonatypeDeliver_WritesKeysWithoutPartnerClient(t *testing.T) {
	dir := t.TempDir()
	deliverOutDir = dir
	t.Cleanup(func() { deliverOutDir = "" })

	handler, err := sonatypePartner.newHandler()
	require.NoError(t, err)
	h, ok := handler.(*sonatypeHandler)
	require.True(t, ok)
	require.Nil(t, h.registry)
	_, isDir := h.s3.(*dirUploader)
	require.True(t, isDir)
	deliverer, ok := handler.(Deliverer)
	require.True(t, ok)

	keys, err := deliverer.Deliver(context.Background(), DeliveryRelease{
		GroupID: "org.example", ArtifactID: "demo", Version: "1.0.0", Ecosystem: "maven",
	}, DeliveryDocs{
		Files: []ArtifactFile{
			{Name: "demo-1.0.0.jar", Data: []byte("jar")},
			{Name: "demo-1.0.0.pom", Data: []byte("pom")},
		},
		SBOM:    []byte(`{"components":[{"name":"demo","version":"1.0.0","purl":"pkg:maven/org.example/demo@1.0.0","group":"org.example"}]}`),
		VEX:     []byte(`{"vulnerabilities":[{"id":"CVE-2024-11111"}]}`),
		VEXName: "local.vex.json",
	})
	require.NoError(t, err)
	for _, key := range keys {
		_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key)))
		require.NoError(t, err)
		assert.False(t, strings.HasSuffix(key, ".asc"))
	}
}

func TestHandlerWithoutDeliver(t *testing.T) {
	_, err := Handler("sonarsource")
	require.ErrorContains(t, err, "partner delivery is not enabled")
	err = DeliveryEnabled("sonarsource")
	require.ErrorContains(t, err, "partner delivery is not enabled")
	require.NoError(t, DeliveryEnabled("jfrog"))
}

func TestAssembleJFrog_MavenKeys(t *testing.T) {
	rel, docs := jfrogMavenDelivery()
	files, err := Assemble("jfrog", context.Background(), rel, docs)
	require.NoError(t, err)

	const (
		base    = "org/springframework/spring-core/5.3.18.rhlw-00003"
		jarKey  = base + "/spring-core-5.3.18.rhlw-00003.jar"
		pomKey  = base + "/spring-core-5.3.18.rhlw-00003.pom"
		sbomKey = base + "/sbom/spring-core-5.3.18.rhlw-00003.bom.json"
		vexKey  = base + "/vex/spring-core-5.3.18.rhlw-00003.bom.json"
		metaKey = "org/springframework/spring-core/maven-metadata.xml"
	)
	keys := assembledKeys(files)
	assert.Equal(t, []string{jarKey, pomKey, sbomKey, vexKey, metaKey}, keys)
	for _, key := range keys {
		assert.False(t, strings.HasSuffix(key, ".zip"), key)
		assert.False(t, strings.HasSuffix(key, ".asc"), key)
	}
	byKey := assembledByKey(files)
	assert.Equal(t, []byte("jar-bytes"), byKey[jarKey].Data)
	assert.Equal(t, "application/java-archive", byKey[jarKey].ContentType)
	assert.Equal(t, []byte("<project/>"), byKey[pomKey].Data)
	assert.Equal(t, "application/xml", byKey[pomKey].ContentType)
	assert.Equal(t, docs.SBOM, byKey[sbomKey].Data)
	assert.Equal(t, "application/json", byKey[sbomKey].ContentType)
	assert.Contains(t, sbomKey, "/sbom/")
	assert.Equal(t, docs.VEX, byKey[vexKey].Data)
	assert.Contains(t, vexKey, "/vex/")
	assert.Equal(t, "application/xml", byKey[metaKey].ContentType)
	assert.Contains(t, string(byKey[metaKey].Data), "<artifactId>spring-core</artifactId>")
	assert.NotContains(t, keys, base+"/spring-core-5.3.18.rhlw-00003-sources.jar")
}

func TestAssembleJFrog_IncludesSignatureWhenPresent(t *testing.T) {
	rel, docs := jfrogMavenDelivery()
	docs.Files = append(docs.Files, ArtifactFile{
		Name: "spring-core-5.3.18.rhlw-00003.bom.json.asc",
		Data: []byte("sig-bytes"),
	})
	files, err := Assemble("jfrog", context.Background(), rel, docs)
	require.NoError(t, err)
	const sbomAsc = "org/springframework/spring-core/5.3.18.rhlw-00003/sbom/spring-core-5.3.18.rhlw-00003.bom.json.asc"
	got := assembledByKey(files)[sbomAsc]
	assert.Equal(t, []byte("sig-bytes"), got.Data)
	assert.Equal(t, "application/pgp-signature", got.ContentType)
	for _, f := range files {
		assert.False(t, strings.HasSuffix(f.Key, ".zip"))
	}
}

func TestAssembleDisabledPartner(t *testing.T) {
	_, err := Assemble("sonarsource", context.Background(), DeliveryRelease{}, DeliveryDocs{})
	require.ErrorContains(t, err, "partner delivery is not enabled")
}

func TestJFrogDeliver_UploadsAssembledKeys(t *testing.T) {
	jfrog := newFakeJFrogClient()
	h := newJFrogHandler(nil, jfrog, "https://registry.example/java")
	rel, docs := jfrogMavenDelivery()
	keys, err := h.Deliver(context.Background(), rel, docs)
	require.NoError(t, err)

	const (
		base    = "org/springframework/spring-core/5.3.18.rhlw-00003"
		jarKey  = base + "/spring-core-5.3.18.rhlw-00003.jar"
		pomKey  = base + "/spring-core-5.3.18.rhlw-00003.pom"
		sbomKey = base + "/sbom/spring-core-5.3.18.rhlw-00003.bom.json"
		vexKey  = base + "/vex/spring-core-5.3.18.rhlw-00003.bom.json"
		metaKey = "org/springframework/spring-core/maven-metadata.xml"
	)
	want := []string{jarKey, pomKey, sbomKey, vexKey, metaKey}
	assert.Equal(t, want, keys)
	assert.Equal(t, want, jfrog.order)
	for _, key := range jfrog.order {
		assert.False(t, strings.HasSuffix(key, ".zip"), key)
		assert.NotEqual(t, "application/zip", jfrog.objects[key].contentType)
	}
	assert.Equal(t, []byte("jar-bytes"), jfrog.objects[jarKey].data)
	assert.Equal(t, "application/java-archive", jfrog.objects[jarKey].contentType)
	assert.Equal(t, []byte("<project/>"), jfrog.objects[pomKey].data)
	assert.Equal(t, docs.SBOM, jfrog.objects[sbomKey].data)
	assert.Equal(t, docs.VEX, jfrog.objects[vexKey].data)
	assert.Equal(t, "application/xml", jfrog.objects[metaKey].contentType)
	assert.Equal(t, map[string]map[string]string{
		jarKey: {
			"catalog.name":                   "org.springframework:spring-core",
			"catalog.version":                "5.3.18.rhlw-00003",
			"catalog.compatible_with":        "5.3.18",
			"catalog.vendor_remote_repo_url": "https://registry.example/java",
			"license":                        "Apache-2.0",
		},
	}, jfrog.properties)
	assert.Equal(t, []string{jarKey}, jfrog.verified)
}

func TestJFrogDeliver_ReturnsClientError(t *testing.T) {
	jfrog := newFakeJFrogClient()
	jfrog.uploadErr = errors.New("artifactory unavailable")
	h := newJFrogHandler(nil, jfrog, "https://registry.example/java")
	rel, docs := jfrogMavenDelivery()
	_, err := h.Deliver(context.Background(), rel, docs)
	require.ErrorContains(t, err, "artifactory unavailable")
	assert.Empty(t, jfrog.properties)
	assert.Empty(t, jfrog.verified)
	for _, key := range jfrog.order {
		assert.False(t, strings.HasSuffix(key, ".zip"), key)
	}
}

func jfrogMavenDelivery() (DeliveryRelease, DeliveryDocs) {
	rel := DeliveryRelease{
		GroupID:     "org.springframework",
		ArtifactID:  "spring-core",
		Version:     "5.3.18.rhlw-00003",
		BaseVersion: "5.3.18",
		Ecosystem:   "maven",
	}
	docs := DeliveryDocs{
		Files: []ArtifactFile{
			{Name: "spring-core-5.3.18.rhlw-00003.jar", Data: []byte("jar-bytes")},
			{Name: "spring-core-5.3.18.rhlw-00003.pom", Data: []byte("<project/>")},
			{Name: "spring-core-5.3.18.rhlw-00003-sources.jar", Data: []byte("src")},
		},
		SBOM:    []byte(`{"bomFormat":"CycloneDX"}`),
		VEX:     []byte(`{"vulnerabilities":[{"id":"CVE-2025-41249"}]}`),
		VEXName: "local-vex.bom.json",
	}
	return rel, docs
}

func assembledKeys(files []AssembledFile) []string {
	keys := make([]string, 0, len(files))
	for _, f := range files {
		keys = append(keys, f.Key)
	}
	return keys
}

func assembledByKey(files []AssembledFile) map[string]AssembledFile {
	out := make(map[string]AssembledFile, len(files))
	for _, f := range files {
		out[f.Key] = f
	}
	return out
}

func TestUseCatalogRegistryWritesEmptyBases(t *testing.T) {
	old := config.LoadedConfig
	t.Cleanup(func() { config.LoadedConfig = old })
	config.LoadedConfig = config.Configuration{Loaded: true}
	config.LoadedConfig.SonatypeBridge.RegistryOSVURL = "https://old.example/osv"
	config.LoadedConfig.SonatypeBridge.RegistryVEXURL = "https://old.example/vex"
	err := UseCatalogRegistry("sonatype", "https://packages.redhat.com/lightwell/java/validated", "", "")
	require.NoError(t, err)
	assert.Equal(t, "https://packages.redhat.com/lightwell/java/validated", config.LoadedConfig.SonatypeBridge.RegistryURL)
	assert.Empty(t, config.LoadedConfig.SonatypeBridge.RegistryOSVURL)
	assert.Empty(t, config.LoadedConfig.SonatypeBridge.RegistryVEXURL)
}
