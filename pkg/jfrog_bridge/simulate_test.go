package jfrog_bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/tasks/client"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func simulateRequest(t *testing.T, tc client.TaskClient, bh *BridgeHandler, payload string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/admin/bridge/test/simulate", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c := echoContextWithBridge(e.NewContext(req, rec), bh)

	h := &adminHandler{taskClient: tc}
	return rec, h.simulate(c)
}

func TestSimulateHandler_BadPayload(t *testing.T) {
	_, err := simulateRequest(t, client.NewMockTaskClient(t), newTestBridgeHandler(&fakePartner{name: "test"}, nil), `{invalid`)
	require.Error(t, err)
}

func TestSimulateHandler_EnqueuesTaskPerGAV(t *testing.T) {
	taskID := uuid.New()
	tc := client.NewMockTaskClient(t)
	tc.On("Enqueue", mock.MatchedBy(func(task queue.Task) bool {
		p, ok := task.Payload.(SimulatePayload)
		return task.Typename == config.BridgeSimulateTask &&
			ok &&
			p.Partner == "test" &&
			assert.ObjectsAreEqual(Remediation{
				GroupID:     "org.springframework",
				ArtifactID:  "spring-core",
				Version:     "5.3.18.rhlw-00003",
				BaseVersion: "5.3.18",
				CVEsFixed:   []string{"CVE-2025-41249"},
			}, p.Remediation)
	})).Return(taskID, nil).Once()

	fp := &fakePartner{name: "test"}
	rec, err := simulateRequest(t, tc, newTestBridgeHandler(fp, nil), springPayload)
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Empty(t, fp.calls, "the pipeline must run in the task, not the request")

	var results []map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &results))
	require.Len(t, results, 1)
	assert.Equal(t, "org.springframework:spring-core:5.3.18.rhlw-00003", results[0]["gav"])
	assert.Equal(t, "accepted", results[0]["status"])
	assert.Equal(t, taskID.String(), results[0]["task_uuid"])
}

func TestSimulateHandler_EnqueueFailure(t *testing.T) {
	tc := client.NewMockTaskClient(t)
	tc.On("Enqueue", mock.Anything).Return(uuid.Nil, errors.New("db down")).Once()

	rec, err := simulateRequest(t, tc, newTestBridgeHandler(&fakePartner{name: "test"}, nil), springPayload)
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "db down")
}

func TestSimulateHandler_EmbargoRejection(t *testing.T) {
	// No Enqueue expectation: a rejected GAV must not be queued.
	fp := &fakePartner{name: "test"}
	payload := `{"specversion":"1.0","type":"com.redhat.console.lightwelll.lightwell-advisory-created","eventtype":"java-remediated","data":[{"metadata":{},"payload":{"package_name":"org.test:test","releases":[{"release_names":[{"name":"1.0.rhlw-00001"}],"related_cve":[{"cve":"LTWL-0001","severity":"important"}]}]}}]}`
	rec, err := simulateRequest(t, client.NewMockTaskClient(t), newTestBridgeHandler(fp, nil), payload)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "rejected")
	assert.Empty(t, fp.calls)
}
