// Some tests require local testdata fixtures (POM, OSV JSONs) under
// testdata/ that are not committed to git. They skip automatically
// when the files are absent.

package jfrog_bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadJFrogConfig(t *testing.T) {
	config.LoadedConfig.JFrogBridge = config.JFrogBridge{
		Enabled:         true,
		CatalogURL:      "https://test.jfrog.io",
		CatalogRepo:     "test-repo",
		CatalogToken:    "test-token",
		RegistryURL:     "https://test.registry/java",
		RegistryOSVURL:  "https://test.registry/osv",
		RegistryVEXURL:  "https://test.registry/vex",
		ConsumerGroupID: "test-group",
		MaxRetries:      5,
		RequestTimeout:  30,
	}
	config.LoadedConfig.Clients.Lightwell = config.Lightwell{
		Username: "user",
		Password: "pass",
	}
	config.LoadedConfig.Loaded = true

	cfg := loadJFrogConfig()

	assert.True(t, cfg.Enabled)
	assert.Equal(t, "https://test.jfrog.io", cfg.CatalogURL)
	assert.Equal(t, "test-repo", cfg.CatalogRepo)
	assert.Equal(t, "test-token", cfg.CatalogToken)
	assert.Equal(t, "https://test.registry/java", cfg.RegistryURL)
	assert.Equal(t, "https://test.registry/osv", cfg.RegistryOSVURL)
	assert.Equal(t, "https://test.registry/vex", cfg.RegistryVEXURL)
	assert.Equal(t, "test-group", cfg.ConsumerGroupID)
	assert.Equal(t, 5, cfg.MaxRetries)
	assert.Equal(t, 30, cfg.RequestTimeout)
	assert.Equal(t, "user", cfg.RegistryUsername)
	assert.Equal(t, "pass", cfg.RegistryPassword)
}

const (
	jsoupSBOMSerial = "urn:uuid:94ce0408-d4a4-5686-8f74-b9467a78312d"
	jsoupOSVName    = "RHLW-2026-96c39dd0741c8cda.json"
)

func jsoupRemediation() Remediation {
	return Remediation{
		GroupID:     "org.jsoup",
		ArtifactID:  "jsoup",
		Version:     "1.7.2.rhlw-00003",
		BaseVersion: "1.7.2",
		CVEsFixed:   []string{"CVE-2022-36033"},
	}
}

// newJSoupFakeRegistry serves the LWLP-7291 jsoup example: the canonical
// SBOM, its VEX under the datetime name, and the module's OSV record.
func newJSoupFakeRegistry(t *testing.T) *fakeRegistry {
	t.Helper()
	registry := newFakeRegistry()
	registry.sbom = readJFrogDocsFixture(t, "jsoup", "sbom.bom.json")
	registry.vex = jsoupCase.vex(t)
	registry.osv = []OSVRecord{{ID: jsoupCase.advisoryID, CVEID: "CVE-2022-36033"}}
	return registry
}

func TestJFrogHandler_UploadsJFrogSBOMAndCSAF(t *testing.T) {
	registry := newJSoupFakeRegistry(t)
	jfrog := newFakeJFrogClient()
	handler := newJFrogHandler(registry, jfrog, testRepositoryBase, testVEXBase)

	require.NoError(t, handler.Process(context.Background(), jsoupRemediation()))

	base := "org/jsoup/jsoup/1.7.2.rhlw-00003"
	jarPath := base + "/jsoup-1.7.2.rhlw-00003.jar"
	pomPath := base + "/jsoup-1.7.2.rhlw-00003.pom"
	sbomPath := base + "/sbom/jsoup-1.7.2.rhlw-00003.bom.json"
	csafPath := base + "/vex/" + jsoupCase.csafName
	metadataPath := "org/jsoup/jsoup/maven-metadata.xml"

	assert.Equal(t, []string{jarPath, pomPath, sbomPath, csafPath, metadataPath}, jfrog.order,
		"the SBOM signature is not uploaded")

	assert.Equal(t, uploadedObject{registry.jar, "application/java-archive"}, jfrog.objects[jarPath])
	assert.Equal(t, uploadedObject{registry.pom, "application/xml"}, jfrog.objects[pomPath])
	assert.Equal(t, "application/json", jfrog.objects[sbomPath].contentType)
	assert.Equal(t, "application/json", jfrog.objects[csafPath].contentType)
	assert.Equal(t, "application/xml", jfrog.objects[metadataPath].contentType)

	// The SBOM is the JFrog SBOM (its timestamp is the build time); the
	// VEX is the CSAF.
	var sbom map[string]any
	require.NoError(t, json.Unmarshal(jfrog.objects[sbomPath].data, &sbom))
	expected := map[string]any{}
	require.NoError(t, json.Unmarshal(readJFrogDocsFixture(t, "jsoup", "expected-sbom.bom.json"), &expected))
	delete(asMap(t, sbom["metadata"]), "timestamp")
	delete(asMap(t, expected["metadata"]), "timestamp")
	assert.Equal(t, expected, sbom)
	assert.JSONEq(t, string(readJFrogDocsFixture(t, "jsoup", "expected-csaf.json")), string(jfrog.objects[csafPath].data))

	assert.Equal(t, map[string]map[string]string{
		jarPath: {
			"catalog.name":                   "org.jsoup:jsoup",
			"catalog.version":                "1.7.2.rhlw-00003",
			"catalog.compatible_with":        "1.7.2",
			"catalog.vendor_remote_repo_url": testRepositoryBase,
			"license":                        "MIT",
		},
	}, jfrog.properties)
	assert.Equal(t, []string{jarPath}, jfrog.verified)

	assert.Empty(t, registry.classifierCalls, "JFrog does not fetch classifier JARs")
	assert.Equal(t, jsoupSBOMSerial, registry.vexSerial)
	assert.Equal(t, time.Date(2026, 11, 10, 22, 1, 44, 0, time.UTC), registry.vexSBOMTime.UTC())
}

func TestJFrogHandler_NoDeclaredLicenseOmitsProperty(t *testing.T) {
	registry := newJSoupFakeRegistry(t)
	registry.sbom = mutateJSON(t, registry.sbom, func(doc map[string]any) {
		jsoupSubject(t, doc)["licenses"] = []any{map[string]any{"license": map[string]any{"name": "NOASSERTION"}}}
	})
	jfrog := newFakeJFrogClient()
	handler := newJFrogHandler(registry, jfrog, testRepositoryBase, testVEXBase)

	require.NoError(t, handler.Process(context.Background(), jsoupRemediation()))
	props := jfrog.properties["org/jsoup/jsoup/1.7.2.rhlw-00003/jsoup-1.7.2.rhlw-00003.jar"]
	require.NotNil(t, props)
	assert.NotContains(t, props, "license")
}

func TestJFrogHandler_CSAFRevisionPerVEX(t *testing.T) {
	registry := newJSoupFakeRegistry(t)
	correction := registry.vex
	correction.Filename = "CVE-2022-36033-2027-01-15T10:00:00Z.bom.json"
	correction.Data = []byte(strings.ReplaceAll(string(correction.Data), "2026-11-10T22:02:22Z", "2027-01-15T10:00:00Z"))
	registry.vexRevisions = []VEXDocument{registry.vex, correction}
	jfrog := newFakeJFrogClient()
	handler := newJFrogHandler(registry, jfrog, testRepositoryBase, testVEXBase)

	require.NoError(t, handler.Process(context.Background(), jsoupRemediation()))
	var csaf struct {
		Document struct {
			Tracking struct {
				Version string `json:"version"`
			} `json:"tracking"`
		} `json:"document"`
	}
	require.NoError(t, json.Unmarshal(jfrog.objects["org/jsoup/jsoup/1.7.2.rhlw-00003/vex/"+jsoupCase.csafName].data, &csaf))
	assert.Equal(t, "2", csaf.Document.Tracking.Version)
}

func TestJFrogHandler_MappingErrorUploadsNothing(t *testing.T) {
	registry := newJSoupFakeRegistry(t)
	registry.vex = nettyCase.vex(t)
	jfrog := newFakeJFrogClient()
	handler := newJFrogHandler(registry, jfrog, testRepositoryBase, testVEXBase)

	err := handler.Process(context.Background(), jsoupRemediation())
	var mappingErr *DocumentMappingError
	require.True(t, errors.As(err, &mappingErr), "got %v", err)
	assert.Empty(t, jfrog.objects)
	assert.Empty(t, jfrog.properties)
}

func TestJFrogHandler_NoAdvisoryIDUploadsNothing(t *testing.T) {
	registry := newJSoupFakeRegistry(t)
	registry.osv = []OSVRecord{{ID: "RHLW-2026-0000000000000001", CVEID: "CVE-2022-36033"}}
	jfrog := newFakeJFrogClient()
	handler := newJFrogHandler(registry, jfrog, testRepositoryBase, testVEXBase)

	err := handler.Process(context.Background(), jsoupRemediation())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "advisory ID")
	assert.Empty(t, jfrog.objects)
}

func TestJFrogHandler_PassesNotificationCVEsUnchanged(t *testing.T) {
	registry := newJSoupFakeRegistry(t)
	handler := newJFrogHandler(registry, newFakeJFrogClient(), testRepositoryBase, testVEXBase)

	rem := jsoupRemediation()
	rem.CVEsFixed = []string{"CVE-2022-36033", "CVE-2022-36033"}
	require.NoError(t, handler.Process(context.Background(), rem))
	assert.Equal(t, rem.CVEsFixed, registry.vexCVEs)
}

func TestJFrogHandler_EmbargoedOSVNotUploaded(t *testing.T) {
	registry := newFakeRegistry()
	registry.osv = []OSVRecord{{CVEID: "LTWL-0001"}}
	jfrog := newFakeJFrogClient()
	handler := newJFrogHandler(registry, jfrog, "", "")

	err := handler.Process(context.Background(), springRemediation())
	var embargoErr *EmbargoError
	require.True(t, errors.As(err, &embargoErr))
	assert.Empty(t, jfrog.objects)
}

func TestJFrogHandler_ChecksumMismatchNotUploaded(t *testing.T) {
	jfrog := newFakeJFrogClient()
	handler := newJFrogHandler(newFakeRegistry(), jfrog, "", "")

	rem := springRemediation()
	rem.Checksums = map[string]string{"spring-core-5.3.18.rhlw-00003.jar": "deadbeef"}
	err := handler.Process(context.Background(), rem)
	var checksumErr *ChecksumMismatchError
	require.True(t, errors.As(err, &checksumErr))
	assert.Empty(t, jfrog.objects)
}

func TestJFrogHandler_Name(t *testing.T) {
	assert.Equal(t, "jfrog", newJFrogHandler(nil, nil, "", "").Name())
}

func TestJFrogHandler_Status(t *testing.T) {
	config.LoadedConfig.JFrogBridge = config.JFrogBridge{
		Enabled:        true,
		CatalogURL:     "https://test.jfrog.io",
		CatalogRepo:    "test-repo",
		CatalogToken:   "secret-token",
		RegistryURL:    "https://test.registry",
		RegistryOSVURL: "https://test.osv",
	}
	config.LoadedConfig.Loaded = true

	status := newJFrogHandler(nil, nil, "", "").Status()
	assert.Equal(t, true, status["enabled"])
	assert.Equal(t, "https://test.jfrog.io", status["catalog_url"])
	assert.Equal(t, "test-repo", status["catalog_repo"])
	assert.NotContains(t, status, "catalog_token")
}

// jsoupOSVHandler serves the OSV record and the canonical VEX of the
// LWLP-7291 jsoup example from one PULP_MANIFEST, as the OSV and VEX
// repositories do.
func jsoupOSVHandler(t *testing.T) http.Handler {
	osv := readJFrogDocsFixture(t, "jsoup", "osv.json")
	vex := readJFrogDocsFixture(t, "jsoup", "vex.bom.json")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path.Base(r.URL.Path) {
		case "PULP_MANIFEST":
			_, _ = w.Write([]byte(jsoupOSVName + ",abc,10\n" + jsoupCase.vexName + ",def,10\n"))
		case jsoupOSVName:
			_, _ = w.Write(osv)
		case jsoupCase.vexName:
			_, _ = w.Write(vex)
		default:
			http.NotFound(w, r)
		}
	})
}

func TestProcessRemediation_JSoupOverHTTP(t *testing.T) {
	jarData := []byte("jar-bytes")
	pomData := []byte("<project/>")
	registryServer := httptest.NewServer(pipelineRegistryHandler(jarData, pomData, readJFrogDocsFixture(t, "jsoup", "sbom.bom.json"), testASCBody))
	defer registryServer.Close()
	osvServer := httptest.NewServer(jsoupOSVHandler(t))
	defer osvServer.Close()

	var mu sync.Mutex
	jfrogPuts := make(map[string]int)
	capturedBodies := make(map[string][]byte)
	var capturedProperties string

	jfrogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch r.Method {
		case http.MethodPut:
			if strings.Contains(r.URL.RawQuery, "properties=") {
				capturedProperties = r.URL.RawQuery
			} else {
				body, _ := io.ReadAll(r.Body)
				capturedBodies[r.URL.Path] = body
			}
			jfrogPuts[r.URL.Path]++
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer jfrogServer.Close()

	handler := newJFrogPipelineHandler(registryServer, osvServer, jfrogServer)
	handler.registryURL = testRepositoryBase
	handler.vexURL = testVEXBase

	require.NoError(t, handler.Process(context.Background(), jsoupRemediation()))

	mu.Lock()
	defer mu.Unlock()

	base := "/artifactory/test-repo/org/jsoup/jsoup/1.7.2.rhlw-00003"
	jarKey := base + "/jsoup-1.7.2.rhlw-00003.jar"
	sbomKey := base + "/sbom/jsoup-1.7.2.rhlw-00003.bom.json"
	csafKey := base + "/vex/" + jsoupCase.csafName
	assert.Equal(t, 1, jfrogPuts[jarKey], "JAR should be uploaded")
	assert.Equal(t, 1, jfrogPuts[base+"/jsoup-1.7.2.rhlw-00003.pom"], "POM should be uploaded")
	assert.Equal(t, 1, jfrogPuts[sbomKey], "SBOM should be uploaded")
	assert.Zero(t, jfrogPuts[sbomKey+".asc"], "SBOM signature must not be uploaded")
	assert.Equal(t, 1, jfrogPuts[csafKey], "CSAF VEX should be uploaded")
	assert.Equal(t, 1, jfrogPuts["/artifactory/test-repo/org/jsoup/jsoup/maven-metadata.xml"], "maven-metadata.xml should be uploaded")
	assert.True(t, bytes.Equal(jarData, capturedBodies[jarKey]))
	assert.JSONEq(t, string(readJFrogDocsFixture(t, "jsoup", "expected-csaf.json")), string(capturedBodies[csafKey]))
	assert.Contains(t, string(capturedBodies[sbomKey]), `"jfrog:vendor:profile"`)

	assert.Contains(t, capturedProperties, "catalog.name=org.jsoup%3Ajsoup")
	assert.Contains(t, capturedProperties, "catalog.compatible_with=1.7.2")
	assert.Contains(t, capturedProperties, "license=MIT")
}

func TestProcessRemediation_UploadFailure(t *testing.T) {
	registryServer := httptest.NewServer(pipelineRegistryHandler([]byte("jar"), []byte("<project/>"), readJFrogDocsFixture(t, "jsoup", "sbom.bom.json"), testASCBody))
	defer registryServer.Close()
	osvServer := httptest.NewServer(jsoupOSVHandler(t))
	defer osvServer.Close()
	jfrogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer jfrogServer.Close()

	handler := newJFrogPipelineHandler(registryServer, osvServer, jfrogServer)
	handler.registryURL = testRepositoryBase
	handler.vexURL = testVEXBase
	err := handler.Process(context.Background(), jsoupRemediation())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upload")
}

func TestProcessRemediation_SBOMFetchFailure(t *testing.T) {
	skipIfFixturesAbsent(t, fixturePOM, fixtureOSVDir)
	pomData := readSpringPOM(t)

	var puts int
	registryServer := httptest.NewServer(pipelineRegistryHandler(pomData, pomData, nil, testASCBody))
	defer registryServer.Close()
	osvServer := httptest.NewServer(pipelineOSVHandler())
	defer osvServer.Close()
	jfrogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts++
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer jfrogServer.Close()

	handler := newJFrogPipelineHandler(registryServer, osvServer, jfrogServer)
	err := handler.Process(context.Background(), springRemediation())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fetch SBOM")
	assert.Zero(t, puts)
}

func TestProcessRemediation_SBOMSignatureFailure(t *testing.T) {
	skipIfFixturesAbsent(t, fixturePOM, fixtureOSVDir)
	pomData := readSpringPOM(t)

	registryServer := httptest.NewServer(pipelineRegistryHandler(pomData, pomData, testSBOMBody, nil))
	defer registryServer.Close()
	osvServer := httptest.NewServer(pipelineOSVHandler())
	defer osvServer.Close()
	jfrogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer jfrogServer.Close()

	handler := newJFrogPipelineHandler(registryServer, osvServer, jfrogServer)
	err := handler.Process(context.Background(), springRemediation())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "signature")
}

func TestProcessRemediation_VEXFetchFailure(t *testing.T) {
	skipIfFixturesAbsent(t, fixturePOM, fixtureOSVDir)
	pomData := readSpringPOM(t)

	registryServer := httptest.NewServer(pipelineRegistryHandler(pomData, pomData, testSBOMBody, testASCBody))
	defer registryServer.Close()
	osvServer := httptest.NewServer(http.FileServer(http.Dir(testdataPath("osv", "java", "remediated"))))
	defer osvServer.Close()
	vexServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer vexServer.Close()
	jfrogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer jfrogServer.Close()

	handler := newJFrogPipelineHandlerVEX(registryServer, osvServer, vexServer, jfrogServer)
	err := handler.Process(context.Background(), springRemediation())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fetch VEX")
}

func newJFrogPipelineHandler(registryServer, osvServer, jfrogServer *httptest.Server) *jfrogHandler {
	return newJFrogPipelineHandlerVEX(registryServer, osvServer, osvServer, jfrogServer)
}

func newJFrogPipelineHandlerVEX(registryServer, osvServer, vexServer, jfrogServer *httptest.Server) *jfrogHandler {
	registry := &httpRegistryClient{
		httpClient:  registryServer.Client(),
		registryURL: registryServer.URL,
		osvURL:      osvServer.URL,
		vexURL:      vexServer.URL,
		maxRetries:  0,
	}
	jfrog := &httpJFrogClient{
		httpClient:  jfrogServer.Client(),
		catalogURL:  jfrogServer.URL,
		catalogRepo: "test-repo",
		token:       "test-token",
		maxRetries:  0,
	}
	return newJFrogHandler(registry, jfrog, "", "")
}

func TestConsumeClaim_ChecksumMismatchCommitsOffset(t *testing.T) {
	// A message whose checksums map does not match the fetched JAR should
	// increment checksumRejections, increment messagesFailed, and still
	// commit the Kafka offset (non-retryable).
	skipIfFixturesAbsent(t, fixturePOM, fixtureOSVDir)

	pomData := readSpringPOM(t)
	jarData := pomData

	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".jar") {
			_, _ = w.Write(jarData)
		} else if strings.HasSuffix(r.URL.Path, ".pom") {
			_, _ = w.Write(pomData)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer registryServer.Close()

	registry := &httpRegistryClient{
		httpClient:  registryServer.Client(),
		registryURL: registryServer.URL,
		osvURL:      registryServer.URL,
		maxRetries:  0,
	}

	reg := prometheus.NewRegistry()
	handler := newTestBridgeHandler(newJFrogHandler(registry, nil, "", ""), reg)

	// Build a CloudEvents message with a wrong checksum.
	payload := `{"specversion":"1.0","type":"com.redhat.console.lightwelll.lightwell-advisory-created","eventtype":"java-remediated","data":[{"metadata":{},"payload":{"package_name":"org.springframework:spring-core","releases":[{"release_names":[{"name":"5.3.18.rhlw-00003"}],"related_cve":[{"cve":"CVE-2025-41249","severity":"important"}],"artifact_checksums":{"spring-core-5.3.18.rhlw-00003.jar":"0000000000000000000000000000000000000000000000000000000000000000"}}]}}]}`

	session := &mockConsumerGroupSession{ctx: context.Background()}
	require.NoError(t, handler.ConsumeClaim(session, claimWith(payload)))

	// Offset should have been committed (message marked).
	assert.Len(t, session.marked, 1, "offset should be committed for non-retryable checksum error")
	assert.Equal(t, float64(1), counterValue(t, reg, "content_sources_bridge_checksum_rejections_total", jfrogPartnerName),
		"checksumRejections should be incremented")
	assert.Equal(t, float64(1), counterValue(t, reg, "content_sources_bridge_messages_failed_total", jfrogPartnerName),
		"messagesFailed should be incremented")
}

func TestGenerateMavenMetadata_SpecialChars(t *testing.T) {
	data := generateMavenMetadata("<foo>&bar", "test-artifact", "1.0.0")
	require.NotEmpty(t, data)

	xmlStr := string(data)
	assert.Contains(t, xmlStr, "&lt;foo&gt;&amp;bar")
	assert.Contains(t, xmlStr, "<artifactId>test-artifact</artifactId>")
	assert.Contains(t, xmlStr, "<version>1.0.0</version>")

	var meta mavenMetadata
	require.NoError(t, xml.Unmarshal(data, &meta), "output must be well-formed XML")
	assert.Equal(t, "<foo>&bar", meta.GroupID)
}

func newJFrogHealthHandler(jfrogStatus, registryStatus int) (*jfrogHandler, func()) {
	jfrogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(jfrogStatus)
	}))
	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(registryStatus)
	}))
	jfrog := &httpJFrogClient{
		httpClient:  jfrogServer.Client(),
		catalogURL:  jfrogServer.URL,
		catalogRepo: "test-repo",
		token:       "test-token",
	}
	registry := &httpRegistryClient{
		httpClient: registryServer.Client(),
		osvURL:     registryServer.URL,
	}
	return newJFrogHandler(registry, jfrog, "", ""), func() {
		jfrogServer.Close()
		registryServer.Close()
	}
}

func TestJFrogHandler_Health(t *testing.T) {
	tests := map[string]struct {
		jfrogStatus, registryStatus int
		healthy, jfrogUp, regUp     bool
	}{
		"all healthy":   {http.StatusOK, http.StatusOK, true, true, true},
		"jfrog down":    {http.StatusInternalServerError, http.StatusOK, false, false, true},
		"registry down": {http.StatusOK, http.StatusInternalServerError, false, true, false},
		"both down":     {http.StatusInternalServerError, http.StatusInternalServerError, false, false, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			handler, cleanup := newJFrogHealthHandler(tc.jfrogStatus, tc.registryStatus)
			defer cleanup()

			healthy, body := handler.Health(context.Background())
			resp, ok := body.(jfrogHealthResponse)
			require.True(t, ok)
			assert.Equal(t, tc.healthy, healthy)
			assert.Equal(t, tc.healthy, resp.Healthy)
			assert.Equal(t, tc.jfrogUp, resp.JFrog.Reachable)
			assert.Equal(t, tc.jfrogUp, resp.JFrog.Error == "")
			assert.Equal(t, tc.regUp, resp.Registry.Reachable)
			assert.Equal(t, tc.regUp, resp.Registry.Error == "")
		})
	}
}
