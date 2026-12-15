package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
)

func serveRouter(method string, contentType string, path string, includeBody bool) (int, []byte, error) {
	router := echo.New()
	router.Use(EnforceJSONContentType)
	router.HTTPErrorHandler = config.CustomHTTPErrorHandler

	router.Add(method, path, func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"Status": "OK"})
	})

	var req *http.Request
	if includeBody {
		req = httptest.NewRequest(method, path, strings.NewReader("body"))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}

	req.Header.Set("Content-Type", contentType)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	response := rr.Result()
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func TestEnforceJSONSkipper(t *testing.T) {
	router := echo.New()
	path := "/"
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("body"))
	ctx := router.NewContext(req, nil)
	assert.False(t, enforceJSONContentTypeSkipper(ctx))

	// Skips check if no body
	noBodyReq := httptest.NewRequest(http.MethodGet, path, nil)
	noBodyCtx := router.NewContext(noBodyReq, nil)
	assert.True(t, enforceJSONContentTypeSkipper(noBodyCtx))
}

func TestPythonDownloadJSONSkipperIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		method, suffix string
		expected       int
	}{
		{http.MethodGet, "/:filename", http.StatusOK},
		{http.MethodGet, "", http.StatusUnsupportedMediaType},
		{http.MethodPost, "/:filename", http.StatusUnsupportedMediaType},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) {
			e := echo.New()
			e.HTTPErrorHandler = config.CustomHTTPErrorHandler
			e.Use(EnforceJSONContentType)
			path := api.FullRootPath() + "/repositories/:uuid/python_packages/:name/:version/files" + tc.suffix
			e.Add(tc.method, path, func(c echo.Context) error { return c.NoContent(http.StatusOK) })
			target := api.FullRootPath() + "/repositories/repo/python_packages/package/version/files"
			if tc.suffix != "" {
				target += "/file.whl"
			}
			req := httptest.NewRequest(tc.method, target, nil)
			// HTTP/2 supplies a reader even for an empty request body.
			req.Body = io.NopCloser(strings.NewReader(""))
			rr := httptest.NewRecorder()
			e.ServeHTTP(rr, req)
			assert.Equal(t, tc.expected, rr.Code)
		})
	}
}

func TestMavenDownloadJSONSkipperIsNarrow(t *testing.T) {
	for _, prefix := range []string{"/api/lightwell/v0.1", api.FullRootPath(), api.MajorRootPath()} {
		for _, tc := range []struct {
			method, suffix string
			expected       int
		}{
			{http.MethodGet, "/:filename", http.StatusOK},
			{http.MethodGet, "", http.StatusUnsupportedMediaType},
			{http.MethodPost, "/:filename", http.StatusUnsupportedMediaType},
		} {
			t.Run(prefix+tc.method+tc.suffix, func(t *testing.T) {
				e := echo.New()
				e.HTTPErrorHandler = config.CustomHTTPErrorHandler
				e.Use(EnforceJSONContentType)
				path := prefix + "/repositories/:uuid/java_packages/:group/:name/:version/files" + tc.suffix
				e.Add(tc.method, path, func(c echo.Context) error { return c.NoContent(http.StatusOK) })
				target := prefix + "/repositories/repo/java_packages/org.example/package/version/files"
				if tc.suffix != "" {
					target += "/package.jar"
				}
				req := httptest.NewRequest(tc.method, target, nil)
				// HTTP/2 supplies a reader even for an empty request body.
				req.Body = io.NopCloser(strings.NewReader(""))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				assert.Equal(t, tc.expected, rr.Code)
			})
		}
	}
}

func TestJSONContentType(t *testing.T) {
	path := "/"
	status, _, err := serveRouter(http.MethodPatch, "application/json", path, true)
	assert.Equal(t, http.StatusOK, status)
	assert.NoError(t, err)

	withParameterStatus, _, withParameterErr := serveRouter(http.MethodPut, "application/json; parameter=value", path, true)
	assert.Equal(t, http.StatusOK, withParameterStatus)
	assert.NoError(t, withParameterErr)
}

func TestInvalidContentType(t *testing.T) {
	testCases := []struct {
		method       string
		contentType  string
		errorMessage string
	}{
		{http.MethodPost, "text/html", "Incorrect content type"},
		{http.MethodPatch, "not a valid content type", "Error parsing content type"},
		{http.MethodPut, "", "Error parsing content type"},
	}

	for _, testCase := range testCases {
		status, body, err := serveRouter(testCase.method, testCase.contentType, "/", true)
		assert.Equal(t, http.StatusUnsupportedMediaType, status)
		assert.NoError(t, err)
		assert.Contains(t, string(body), testCase.errorMessage)
	}
}

func TestSkippedRoutes(t *testing.T) {
	status, _, err := serveRouter(http.MethodPost, "", "/", false)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
}

func TestNpmFileGETJSONSkipperIsNarrow(t *testing.T) {
	for _, prefix := range []string{"/api/lightwell/v0.1", api.FullRootPath(), api.MajorRootPath()} {
		for _, tc := range []struct {
			method, suffix string
			expected       int
		}{
			{http.MethodGet, "/:filename", http.StatusOK},
			{http.MethodGet, "", http.StatusOK},
			{http.MethodPost, "", http.StatusUnsupportedMediaType},
			{http.MethodPost, "/:filename", http.StatusUnsupportedMediaType},
		} {
			t.Run(prefix+tc.method+tc.suffix, func(t *testing.T) {
				e := echo.New()
				e.HTTPErrorHandler = config.CustomHTTPErrorHandler
				e.Use(EnforceJSONContentType)
				path := prefix + "/repositories/:uuid/javascript_packages/:scope/:name/:version/files" + tc.suffix
				e.Add(tc.method, path, func(c echo.Context) error { return c.NoContent(http.StatusOK) })
				target := prefix + "/repositories/repo/javascript_packages/@fixture/package/version/files"
				if tc.suffix != "" {
					target += "/package.tgz"
				}
				req := httptest.NewRequest(tc.method, target, nil)
				// HTTP/2 supplies a reader even for an empty request body.
				req.Body = io.NopCloser(strings.NewReader(""))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				assert.Equal(t, tc.expected, rr.Code)
			})
		}
	}
}
