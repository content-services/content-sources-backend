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
	"github.com/stretchr/testify/require"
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

func TestEnforceJSONContentTypeHTTP(t *testing.T) {
	const payload = `{"value":"preserved"}`
	for _, protocol := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(protocol, func(t *testing.T) {
			e := echo.New()
			e.HTTPErrorHandler = config.CustomHTTPErrorHandler
			lengths := make(chan int64, 1)
			e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
				return func(c echo.Context) error {
					lengths <- c.Request().ContentLength
					return next(c)
				}
			}, EnforceJSONContentType)
			e.Any("/probe", func(c echo.Context) error {
				body, err := io.ReadAll(c.Request().Body)
				if err != nil {
					return err
				}
				return c.Blob(http.StatusOK, "text/plain", body)
			})
			server := httptest.NewUnstartedServer(e)
			server.EnableHTTP2 = protocol == "HTTP/2.0"
			if server.EnableHTTP2 {
				server.StartTLS()
			} else {
				server.Start()
			}
			t.Cleanup(server.Close)

			for _, tc := range []struct {
				name, method, contentType string
				body, unknownLength       bool
				status                    int
			}{
				{"empty GET", http.MethodGet, "", false, false, http.StatusOK},
				{"empty HEAD", http.MethodHead, "", false, false, http.StatusOK},
				{"empty POST", http.MethodPost, "", false, false, http.StatusOK},
				{"empty non-JSON", http.MethodPost, "text/plain", false, false, http.StatusOK},
				{"empty malformed type", http.MethodPost, "not a valid content type", false, false, http.StatusUnsupportedMediaType},
				{"GET body missing type", http.MethodGet, "", true, false, http.StatusUnsupportedMediaType},
				{"POST body missing type", http.MethodPost, "", true, false, http.StatusUnsupportedMediaType},
				{"PUT body non-JSON", http.MethodPut, "text/plain", true, false, http.StatusUnsupportedMediaType},
				{"PATCH body malformed type", http.MethodPatch, "not a valid content type", true, false, http.StatusUnsupportedMediaType},
				{"JSON body", http.MethodPost, JSONMimeType, true, false, http.StatusOK},
				{"JSON body with parameter", http.MethodPut, JSONMimeType + "; charset=utf-8", true, false, http.StatusOK},
				{"multipart body", http.MethodPost, FormDataMimeType + "; boundary=test", true, false, http.StatusOK},
				{"URL-encoded body", http.MethodPost, URLEncodedMimeType, true, false, http.StatusOK},
				{"unknown length missing type", http.MethodPost, "", true, true, http.StatusUnsupportedMediaType},
				{"unknown length non-JSON", http.MethodPost, "text/plain", true, true, http.StatusUnsupportedMediaType},
				{"unknown length malformed type", http.MethodPost, "not a valid content type", true, true, http.StatusUnsupportedMediaType},
				{"unknown length JSON", http.MethodPost, JSONMimeType, true, true, http.StatusOK},
				{"unknown length GET missing type", http.MethodGet, "", true, true, http.StatusUnsupportedMediaType},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var body io.Reader
					if tc.body {
						body = strings.NewReader(payload)
						if tc.unknownLength {
							// Hide the reader's length so HTTP/1.1 uses chunked encoding.
							body = io.NopCloser(body)
						}
					}
					req, err := http.NewRequestWithContext(t.Context(), tc.method, server.URL+"/probe", body)
					require.NoError(t, err)
					req.Header.Set("Content-Type", tc.contentType)
					resp, err := server.Client().Do(req)
					require.NoError(t, err)
					defer resp.Body.Close()
					responseBody, err := io.ReadAll(resp.Body)
					require.NoError(t, err)
					assert.Equal(t, protocol, resp.Proto)
					assert.Equal(t, tc.status, resp.StatusCode, string(responseBody))
					var expectedLength int64
					if tc.unknownLength {
						expectedLength = -1
					} else if tc.body {
						expectedLength = int64(len(payload))
					}
					assert.Equal(t, expectedLength, <-lengths)
					if tc.status == http.StatusOK && tc.body {
						assert.Equal(t, payload, string(responseBody), "middleware must preserve the body")
					}
				})
			}
		})
	}
}

func TestFileRoutesValidateRequestContentType(t *testing.T) {
	for _, route := range []struct{ path, target string }{
		{pythonPackageFileDownloadRoute, "/repositories/repo/python_packages/package/version/files/file.whl"},
		{mavenPackageFileDownloadRoute, "/repositories/repo/java_packages/org.example/package/version/files/package.jar"},
		{npmPackageFileListRoute, "/repositories/repo/javascript_packages/@fixture/package/version/files"},
		{npmPackageFileDownloadRoute, "/repositories/repo/javascript_packages/@fixture/package/version/files/package.tgz"},
	} {
		t.Run(route.path, func(t *testing.T) {
			e := echo.New()
			e.HTTPErrorHandler = config.CustomHTTPErrorHandler
			e.Use(EnforceJSONContentType)
			e.GET(api.FullRootPath()+route.path, func(c echo.Context) error {
				t.Error("request with a non-JSON body must not reach the handler")
				return c.NoContent(http.StatusOK)
			})
			req := httptest.NewRequest(http.MethodGet, api.FullRootPath()+route.target, strings.NewReader("body"))
			rr := httptest.NewRecorder()
			e.ServeHTTP(rr, req)
			assert.Equal(t, http.StatusUnsupportedMediaType, rr.Code, rr.Body.String())
		})
	}
}
