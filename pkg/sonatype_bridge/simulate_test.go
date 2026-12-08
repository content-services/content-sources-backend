package sonatype_bridge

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

const simulatePublicCVEPayload = `{"specversion":"1.0","type":"com.redhat.console.lightwelll.lightwell-advisory-created","eventtype":"java-remediated","data":[{"metadata":{},"payload":{"package_name":"org.springframework:spring-core","releases":[{"release_names":[{"name":"5.3.18.rhlw-00003"}],"related_cve":[{"cve":"CVE-2025-41249","severity":"important"}]}]}}]}`

func newSimulateContext(body string) (echo.Context, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(http.MethodPost, "/admin/sonatype_bridge/simulate", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	return echo.New().NewContext(req, rec), rec
}

func TestSimulateHandler_BadPayload(t *testing.T) {
	c, _ := newSimulateContext(`{invalid`)
	h := &adminHandler{taskClient: client.NewMockTaskClient(t)}
	require.Error(t, h.simulate(c))
}

func TestSimulateHandler_EnqueuesTaskPerGAV(t *testing.T) {
	taskID := uuid.New()
	tc := client.NewMockTaskClient(t)
	tc.On("Enqueue", mock.MatchedBy(func(task queue.Task) bool {
		p, ok := task.Payload.(SimulatePayload)
		return task.Typename == config.SonatypeBridgeSimulateTask &&
			ok &&
			p.Remediation.GroupID == "org.springframework" &&
			p.Remediation.ArtifactID == "spring-core" &&
			p.Remediation.Version == "5.3.18.rhlw-00003" &&
			assert.ObjectsAreEqual([]string{"CVE-2025-41249"}, p.Remediation.CVEsFixed)
	})).Return(taskID, nil).Once()

	c, rec := newSimulateContext(simulatePublicCVEPayload)
	h := &adminHandler{taskClient: tc}
	require.NoError(t, h.simulate(c))
	assert.Equal(t, http.StatusAccepted, rec.Code)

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

	c, rec := newSimulateContext(simulatePublicCVEPayload)
	h := &adminHandler{taskClient: tc}
	require.NoError(t, h.simulate(c))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Contains(t, rec.Body.String(), "db down")
}

func TestSimulateHandler_EmbargoRejection(t *testing.T) {
	// No Enqueue expectation: a rejected GAV must not be queued.
	h := &adminHandler{taskClient: client.NewMockTaskClient(t)}

	payload := `{"specversion":"1.0","type":"com.redhat.console.lightwelll.lightwell-advisory-created","eventtype":"java-remediated","data":[{"metadata":{},"payload":{"package_name":"org.test:test","releases":[{"release_names":[{"name":"1.0.rhlw-00001"}],"related_cve":[{"cve":"LTWL-0001","severity":"important"}]}]}}]}`
	c, rec := newSimulateContext(payload)
	require.NoError(t, h.simulate(c))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "rejected")
}
