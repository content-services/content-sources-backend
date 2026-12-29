//go:build integration

package jfrog_bridge

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLocalPublish_JSoup runs the full pipeline against the JFrog Catalog
// Artifactory configured in jfrog_bridge (catalog_url, catalog_repo,
// catalog_token), using the LWLP-7291 jsoup example (canonical SBOM, VEX and
// OSV record in testdata/jfrog_docs) plus a local jsoup JAR.
//
// Prerequisites:
//   - jfrog_bridge.catalog_token set in config.yaml (or the
//     JFROG_BRIDGE_CATALOG_TOKEN env var, which overrides it)
//   - testdata/registry/org/jsoup/jsoup/1.7.2.rhlw-00003/jsoup-1.7.2.rhlw-00003.jar
//
// Run:
//
//	go test -tags integration ./pkg/jfrog_bridge/ -run TestLocalPublish_JSoup -v
func TestLocalPublish_JSoup(t *testing.T) {
	cfg := jfrogLiveConfig(t)

	jarPath := testdataPath("registry", "org", "jsoup", "jsoup", "1.7.2.rhlw-00003", "jsoup-1.7.2.rhlw-00003.jar")
	if _, err := os.Stat(jarPath); os.IsNotExist(err) {
		t.Skip("JAR fixture not found; skipping")
	}
	jarData, err := os.ReadFile(jarPath)
	require.NoError(t, err)

	registryServer := httptest.NewServer(pipelineRegistryHandler(jarData, []byte("<project/>"), readJFrogDocsFixture(t, "jsoup", "sbom.bom.json"), testASCBody))
	defer registryServer.Close()

	osvServer := httptest.NewServer(jsoupOSVHandler(t))
	defer osvServer.Close()

	registry := &httpRegistryClient{
		httpClient:  registryServer.Client(),
		registryURL: registryServer.URL,
		osvURL:      osvServer.URL,
		vexURL:      osvServer.URL,
		maxRetries:  0,
	}

	jfrog := newJFrogClient(cfg)
	handler := newJFrogHandler(registry, jfrog, testRepositoryBase, testVEXBase)

	t.Log("pipeline: fetch(local testdata) -> JFrog SBOM + CSAF VEX -> upload(JFrog) -> verify")
	err = handler.Process(context.Background(), jsoupRemediation())
	require.NoError(t, err)

	t.Log("pipeline completed")
	t.Log("verify at: " + jfrogCatalogUIURL(cfg, "org/jsoup/jsoup/1.7.2.rhlw-00003"))
}

// TestLivePublish_SpringCore runs the full end-to-end pipeline: fetches
// JAR, POM, SBOM, OSV records, and VEX from the real
// Lightwell registry on packages.redhat.com, then uploads to the JFrog
// Catalog Artifactory configured in jfrog_bridge.
//
// Prerequisites:
//   - jfrog_bridge.catalog_token set in config.yaml (or the
//     JFROG_BRIDGE_CATALOG_TOKEN env var, which overrides it)
//   - clients.lightwell.username and password set in config.yaml
//   - the remediated Maven repository contains the SBOM and its .asc
//   - the OSV file repository contains the matching multi-CVE VEX
//
// Run:
//
//	go test -tags integration ./pkg/jfrog_bridge/ -run TestLivePublish_SpringCore -v
func TestLivePublish_SpringCore(t *testing.T) {
	cfg := jfrogLiveConfig(t)
	if cfg.RegistryUsername == "" || cfg.RegistryPassword == "" {
		t.Skip("clients.lightwell credentials not set; skipping")
	}

	registry := newRegistryClient(cfg.registryConfig)
	jfrog := newJFrogClient(cfg)
	handler := newJFrogHandler(registry, jfrog, cfg.RegistryURL, cfg.RegistryVEXURL)

	rem := Remediation{
		GroupID:     "org.springframework",
		ArtifactID:  "spring-core",
		Version:     "5.3.18.rhlw-00003",
		BaseVersion: "5.3.18",
		CVEsFixed:   []string{"CVE-2025-41249"},
	}

	t.Log("pipeline: fetch(packages.redhat.com) -> JFrog SBOM + CSAF VEX -> upload(JFrog) -> verify")
	err := handler.Process(context.Background(), rem)
	require.NoError(t, err)

	t.Log("pipeline completed")
	t.Log("verify at: " + jfrogCatalogUIURL(cfg, "org/springframework/spring-core/5.3.18.rhlw-00003"))
}

// jfrogLiveConfig loads the JFrog bridge config (config.yaml plus env
// overrides) and skips the test when the catalog settings are incomplete.
func jfrogLiveConfig(t *testing.T) jfrogConfig {
	t.Helper()
	cfg := loadJFrogConfig()
	if cfg.CatalogToken == "" {
		t.Skip("jfrog_bridge.catalog_token not set; skipping")
	}
	if cfg.CatalogURL == "" || cfg.CatalogRepo == "" {
		t.Skip("jfrog_bridge.catalog_url or catalog_repo not set; skipping")
	}
	return cfg
}

// jfrogCatalogUIURL returns the Artifactory UI link for a path in the
// configured catalog repo.
func jfrogCatalogUIURL(cfg jfrogConfig, repoPath string) string {
	return strings.TrimSuffix(cfg.CatalogURL, "/") + "/ui/repos/tree/General/" + cfg.CatalogRepo + "/" + repoPath
}
