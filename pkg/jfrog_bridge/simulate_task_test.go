// Some tests require local testdata fixtures (POM, OSV JSONs) under
// testdata/ that are not committed to git. They skip automatically
// when the files are absent.

package jfrog_bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func simulateTaskInfo(t *testing.T, rem Remediation) *models.TaskInfo {
	payload, err := json.Marshal(SimulatePayload{Remediation: rem})
	require.NoError(t, err)
	return &models.TaskInfo{Id: uuid.New(), Typename: config.JFrogBridgeSimulateTask, Payload: payload}
}

func TestRunSimulateTask_Success(t *testing.T) {
	skipIfFixturesAbsent(t, fixturePOM, fixtureOSVDir)

	pomData, err := os.ReadFile(testdataPath("registry", "org", "springframework",
		"spring-core", "5.3.18.rhlw-00003", "spring-core-5.3.18.rhlw-00003.pom"))
	require.NoError(t, err)

	registryServer := httptest.NewServer(pipelineRegistryHandler(pomData, pomData, testSBOMBody, testASCBody))
	defer registryServer.Close()
	osvServer := httptest.NewServer(pipelineOSVHandler())
	defer osvServer.Close()
	jfrogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			w.WriteHeader(http.StatusCreated)
		case http.MethodGet:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer jfrogServer.Close()

	bh := newPipelineHandler(registryServer, osvServer, jfrogServer)
	task := simulateTaskInfo(t, Remediation{
		GroupID:    "org.springframework",
		ArtifactID: "spring-core",
		Version:    "5.3.18.rhlw-00003",
		CVEsFixed:  []string{"CVE-2025-41249"},
	})
	require.NoError(t, runSimulateTask(context.Background(), bh, task))
}

func TestRunSimulateTask_PipelineFailure(t *testing.T) {
	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer registryServer.Close()

	bh := newPipelineHandler(registryServer, registryServer, registryServer)
	task := simulateTaskInfo(t, Remediation{
		GroupID: "org.test", ArtifactID: "test", Version: "1.0.rhlw-00001",
		CVEsFixed: []string{"CVE-2025-0001"},
	})
	err := runSimulateTask(context.Background(), bh, task)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "org.test:test:1.0.rhlw-00001")
	assert.Contains(t, err.Error(), "fetch JAR")
}

func TestRunSimulateTask_EmbargoedPayload(t *testing.T) {
	// The handler re-checks the embargo, so a bad payload never reaches the registry.
	bh := NewBridgeHandler(nil, nil, newBridgeMetrics(prometheus.NewRegistry()))
	task := simulateTaskInfo(t, Remediation{
		GroupID: "org.test", ArtifactID: "test", Version: "1.0.rhlw-00001",
		CVEsFixed: []string{"LTWL-0001"},
	})
	var embargoErr *EmbargoError
	require.ErrorAs(t, runSimulateTask(context.Background(), bh, task), &embargoErr)
}

func TestRunSimulateTask_BadPayload(t *testing.T) {
	task := &models.TaskInfo{Id: uuid.New(), Typename: config.JFrogBridgeSimulateTask, Payload: []byte(`{bad`)}
	require.Error(t, runSimulateTask(context.Background(), &BridgeHandler{}, task))
}
