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
	_, err := Handler("jfrog")
	require.ErrorContains(t, err, "partner delivery is not enabled")
	err = DeliveryEnabled("sonarsource")
	require.ErrorContains(t, err, "partner delivery is not enabled")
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
