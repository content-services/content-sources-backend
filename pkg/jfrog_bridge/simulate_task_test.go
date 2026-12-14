// Some tests require local testdata fixtures (POM, OSV JSONs) under
// testdata/ that are not committed to git. They skip automatically
// when the files are absent.

package jfrog_bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func simulateTaskInfo(t *testing.T, partnerName string, rem Remediation) (*models.TaskInfo, SimulatePayload) {
	t.Helper()
	p := SimulatePayload{Partner: partnerName, Remediation: rem}
	data, err := json.Marshal(p)
	require.NoError(t, err)
	task := &models.TaskInfo{Id: uuid.New(), Typename: config.BridgeSimulateTask, Payload: data}
	parsed, err := parseSimulatePayload(task)
	require.NoError(t, err)
	return task, parsed
}

func TestRunSimulateTask_Success(t *testing.T) {
	fp := &fakePartner{name: "test"}
	task, payload := simulateTaskInfo(t, "test", springRemediation())
	require.NoError(t, runSimulateTask(context.Background(), newTestBridgeHandler(fp, nil), task, payload))
	require.Len(t, fp.calls, 1)
	assert.Equal(t, springRemediation(), fp.calls[0])
}

func TestRunSimulateTask_PartnerFailure(t *testing.T) {
	fp := &fakePartner{name: "test", err: errors.New("upload failed")}
	task, payload := simulateTaskInfo(t, "test", springRemediation())
	err := runSimulateTask(context.Background(), newTestBridgeHandler(fp, nil), task, payload)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "org.springframework:spring-core:5.3.18.rhlw-00003")
	assert.Contains(t, err.Error(), "upload failed")
}

func TestRunSimulateTask_EmbargoedPayload(t *testing.T) {
	// The handler re-checks the embargo, so a bad payload never reaches the partner.
	fp := &fakePartner{name: "test"}
	task, payload := simulateTaskInfo(t, "test", Remediation{
		GroupID: "org.test", ArtifactID: "test", Version: "1.0.rhlw-00001",
		CVEsFixed: []string{"LTWL-0001"},
	})
	var embargoErr *EmbargoError
	require.ErrorAs(t, runSimulateTask(context.Background(), newTestBridgeHandler(fp, nil), task, payload), &embargoErr)
	assert.Empty(t, fp.calls)
}

func TestSimulateTaskHandler_BadPayload(t *testing.T) {
	task := &models.TaskInfo{Id: uuid.New(), Typename: config.BridgeSimulateTask, Payload: []byte(`{bad`)}
	require.Error(t, SimulateTaskHandler(context.Background(), task, nil))
}

func TestSimulateTaskHandler_UnknownPartner(t *testing.T) {
	task, _ := simulateTaskInfo(t, "nope", springRemediation())
	err := SimulateTaskHandler(context.Background(), task, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown bridge partner "nope"`)
}

func TestRunSimulateTask_JFrogPipeline(t *testing.T) {
	skipIfFixturesAbsent(t, fixturePOM, fixtureOSVDir)
	pomData := readSpringPOM(t)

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

	bh := newTestBridgeHandler(newJFrogPipelineHandler(registryServer, osvServer, jfrogServer), nil)
	task, payload := simulateTaskInfo(t, "jfrog", springRemediation())
	require.NoError(t, runSimulateTask(context.Background(), bh, task, payload))
}

func TestRunSimulateTask_SonatypePipeline(t *testing.T) {
	skipIfFixturesAbsent(t, fixturePOM, fixtureOSVDir)
	pomData := readSpringPOM(t)

	registryServer := httptest.NewServer(pipelineRegistryHandler(pomData, pomData, testSBOMBody, testASCBody))
	defer registryServer.Close()
	osvServer := httptest.NewServer(pipelineOSVHandler())
	defer osvServer.Close()
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer s3Server.Close()

	bh := newTestBridgeHandler(newSonatypePipelineHandler(registryServer, osvServer, s3Server), nil)
	task, payload := simulateTaskInfo(t, "sonatype", springRemediation())
	require.NoError(t, runSimulateTask(context.Background(), bh, task, payload))
}
