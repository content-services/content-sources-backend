package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
)

func TestOrgConsistencyPythonDownloadExemption(t *testing.T) {
	for _, prefix := range []string{"/api/lightwell/v0.1", api.FullRootPath(), api.MajorRootPath()} {
		for _, download := range []bool{false, true} {
			path := "/repositories/:uuid/python_packages/:name/:version/files"
			target := "/repositories/repo/python_packages/package/version/files"
			if download {
				path += "/:filename"
				target += "/file.whl"
			}
			t.Run(prefix+path, func(t *testing.T) {
				e := echo.New()
				e.HTTPErrorHandler = config.CustomHTTPErrorHandler
				e.Use(EnforceConsistentOrgId)
				payload := `{"org_id":"another-private-org"}`
				e.GET(prefix+path, func(c echo.Context) error {
					return c.Blob(http.StatusOK, "application/octet-stream", []byte(payload))
				})
				req := httptest.NewRequest(http.MethodGet, prefix+target, nil)
				req = req.WithContext(identity.WithIdentity(req.Context(), test_handler.MockIdentity))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				if download {
					assert.Equal(t, http.StatusOK, rr.Code)
					assert.Equal(t, payload, rr.Body.String(), "file bytes must not undergo JSON org inspection")
				} else {
					assert.Equal(t, http.StatusInternalServerError, rr.Code, "listing's existing check remains active")
					assert.NotContains(t, rr.Body.String(), "another-private-org")
				}
			})
		}
	}
}

func TestOrgConsistencyMavenDownloadExemption(t *testing.T) {
	for _, prefix := range []string{"/api/lightwell/v0.1", api.FullRootPath(), api.MajorRootPath()} {
		for _, download := range []bool{false, true} {
			path := "/repositories/:uuid/java_packages/:group/:name/:version/files"
			target := "/repositories/repo/java_packages/org.example/package/version/files"
			if download {
				path += "/:filename"
				target += "/package.jar"
			}
			t.Run(prefix+path, func(t *testing.T) {
				e := echo.New()
				e.HTTPErrorHandler = config.CustomHTTPErrorHandler
				e.Use(EnforceConsistentOrgId)
				payload := `{"org_id":"another-private-org"}`
				e.GET(prefix+path, func(c echo.Context) error {
					return c.Blob(http.StatusOK, "application/octet-stream", []byte(payload))
				})
				req := httptest.NewRequest(http.MethodGet, prefix+target, nil)
				req = req.WithContext(identity.WithIdentity(req.Context(), test_handler.MockIdentity))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				if download {
					assert.Equal(t, http.StatusOK, rr.Code)
					assert.Equal(t, payload, rr.Body.String())
				} else {
					assert.Equal(t, http.StatusInternalServerError, rr.Code, "list responses retain org inspection")
					assert.NotContains(t, rr.Body.String(), "another-private-org")
				}
			})
		}
	}
}

func TestExtractOrgIdsVariousFormats(t *testing.T) {
	response1 := map[string]any{
		"org_id": "test-org-123",
		"other":  "data",
	}
	orgIds1 := extractOrgIds(response1)
	assert.Equal(t, []string{"test-org-123"}, orgIds1)

	response2 := map[string]any{
		"data": []interface{}{
			map[string]interface{}{
				"uuid":   "item1",
				"org_id": "test-org-789",
			},
			map[string]interface{}{
				"uuid":   "item2",
				"org_id": "test-org-789",
			},
		},
	}
	orgIds2 := extractOrgIds(response2)
	assert.Equal(t, []string{"test-org-789", "test-org-789"}, orgIds2)

	response3 := map[string]any{
		"data": map[string]interface{}{
			"uuid":   "single-item",
			"org_id": "test-org-single",
		},
	}
	orgIds3 := extractOrgIds(response3)
	assert.Equal(t, []string{"test-org-single"}, orgIds3)

	response4 := map[string]any{
		"other": "data",
	}
	orgIds4 := extractOrgIds(response4)
	assert.Empty(t, orgIds4)

	response5 := map[string]any{
		"data": []interface{}{},
	}
	orgIds5 := extractOrgIds(response5)
	assert.Empty(t, orgIds5)
}

func TestOrgConsistencyNpmDownloadExemption(t *testing.T) {
	for _, prefix := range []string{"/api/lightwell/v0.1", api.FullRootPath(), api.MajorRootPath()} {
		for _, download := range []bool{false, true} {
			path := "/repositories/:uuid/javascript_packages/:scope/:name/:version/files"
			target := "/repositories/repo/javascript_packages/@fixture/package/version/files"
			if download {
				path += "/:filename"
				target += "/package.tgz"
			}
			t.Run(prefix+path, func(t *testing.T) {
				e := echo.New()
				e.HTTPErrorHandler = config.CustomHTTPErrorHandler
				e.Use(EnforceConsistentOrgId)
				payload := `{"org_id":"another-private-org"}`
				e.GET(prefix+path, func(c echo.Context) error {
					return c.Blob(http.StatusOK, "application/octet-stream", []byte(payload))
				})
				req := httptest.NewRequest(http.MethodGet, prefix+target, nil)
				req = req.WithContext(identity.WithIdentity(req.Context(), test_handler.MockIdentity))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				if download {
					assert.Equal(t, http.StatusOK, rr.Code)
					assert.Equal(t, payload, rr.Body.String())
				} else {
					assert.Equal(t, http.StatusInternalServerError, rr.Code, "list responses retain org inspection")
					assert.NotContains(t, rr.Body.String(), "another-private-org")
				}
			})
		}
	}
}
