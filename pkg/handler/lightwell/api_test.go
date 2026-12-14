package lightwell

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	csdocs "github.com/content-services/content-sources-backend/api"
	lwdocs "github.com/content-services/content-sources-backend/api/lightwell"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTestRouter() *echo.Echo {
	router := echo.New()
	router.HTTPErrorHandler = config.CustomHTTPErrorHandler
	RegisterRoutes(context.Background(), router)
	return router
}

func TestOpenapi(t *testing.T) {
	req, _ := http.NewRequest("GET", LightwellAPIPath+"/openapi.json", nil)

	router := setupTestRouter()
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	code := rr.Code
	body := rr.Body.Bytes()

	assert.Equal(t, http.StatusOK, code)

	js := json.RawMessage{}
	err := json.Unmarshal(body, &js)
	require.NoError(t, err)
}

func TestLightwellAPIPath(t *testing.T) {
	assert.Equal(t, "/api/lightwell/v0.1", LightwellAPIPath)
}

func TestOpenAPIQueryParametersParity(t *testing.T) {
	load := func(read func() ([]byte, error)) *openapi3.T {
		t.Helper()
		raw, err := read()
		require.NoError(t, err)
		spec, err := openapi3.NewLoader().LoadFromData(raw)
		require.NoError(t, err)
		return spec
	}
	cs, lw := load(csdocs.Openapi), load(lwdocs.Openapi)

	compared := 0
	for csPath, csItem := range cs.Paths.Map() {
		// Content Sources exposes some counterparts under /lightwell and others directly.
		path := strings.TrimSuffix(csPath, "/")
		if strings.HasPrefix(path, "/lightwell/") {
			path = strings.TrimPrefix(path, "/lightwell")
		}
		lwItem := lw.Paths.Value(path)
		if lwItem == nil {
			lwItem = lw.Paths.Value(path + "/")
		}
		if lwItem == nil {
			continue
		}
		for method, csOp := range csItem.Operations() {
			if method == http.MethodGet && path == "/repositories" {
				continue // Lightwell fixes the origin and exposes a narrower set of filters.
			}
			lwOp := lwItem.GetOperation(method)
			if lwOp == nil {
				continue
			}
			compared++
			t.Run(method+" "+path, func(t *testing.T) {
				assert.Equal(t, queryNames(csItem, csOp), queryNames(lwItem, lwOp),
					"Content Sources %s and Lightwell %s must document the same query parameters", csPath, path)
			})
		}
	}
	require.NotZero(t, compared, "no shared OpenAPI operations found")
}

func queryNames(item *openapi3.PathItem, op *openapi3.Operation) []string {
	names := map[string]bool{}
	for _, params := range []openapi3.Parameters{item.Parameters, op.Parameters} {
		for _, param := range params {
			if param.Value.In == openapi3.ParameterInQuery {
				names[param.Value.Name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(names))
}
