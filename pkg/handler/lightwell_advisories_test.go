package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/test"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/labstack/echo/v4"
	echo_middleware "github.com/labstack/echo/v4/middleware"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type LightwellAdvisorySuite struct {
	suite.Suite
	echo   *echo.Echo
	reg    *dao.MockDaoRegistry
	fsMock *feature_service_client.MockFeatureServiceClient
}

func TestLightwellAdvisorySuite(t *testing.T) {
	suite.Run(t, new(LightwellAdvisorySuite))
}

func (s *LightwellAdvisorySuite) SetupTest() {
	s.echo = echo.New()
	s.echo.Use(echo_middleware.RequestIDWithConfig(echo_middleware.RequestIDConfig{
		TargetHeader: "x-rh-insights-request-id",
	}))
	s.echo.Use(middleware.WrapMiddlewareWithSkipper(identity.EnforceIdentity, middleware.SkipMiddleware))
	s.reg = dao.GetMockDaoRegistry(s.T())
	s.fsMock = feature_service_client.NewMockFeatureServiceClient(s.T())
}

func (s *LightwellAdvisorySuite) TearDownTest() {
	require.NoError(s.T(), s.echo.Shutdown(context.Background()))
}

func (s *LightwellAdvisorySuite) serveRouter(req *http.Request) (int, []byte, error) {
	router := echo.New()
	router.HTTPErrorHandler = config.CustomHTTPErrorHandler
	router.Use(middleware.WrapMiddlewareWithSkipper(identity.EnforceIdentity, middleware.SkipMiddleware))
	pathPrefix := router.Group(api.FullRootPath())
	var fsClient feature_service_client.FeatureServiceClient = s.fsMock
	RegisterLightwellAdvisoryRoutes(pathPrefix, s.reg.ToDaoRegistry(), &fsClient)

	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	response := rr.Result()
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func (s *LightwellAdvisorySuite) stubLightwellAccess() {
	s.fsMock.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"lightwell-network"}, nil).Maybe()
}

func (s *LightwellAdvisorySuite) TestListAdvisories() {
	t := s.T()
	s.stubLightwellAccess()

	data := []api.LightwellAdvisoryResponse{
		{
			AdvisoryID:    "CVE-2024-1234",
			Severity:      "critical",
			Details:       "Remote code execution vulnerability",
			ReferenceURLs: []string{"https://access.redhat.com/security/cve/CVE-2024-1234"},
			PackageName:   "spring-core",
			FixedVersions: []string{"5.3.18.rhlw-00003"},
			Repository:    "lightwell/java/remediated",
		},
	}

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return opts.Limit == int32(DefaultLimit) && opts.Offset == 0 &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return(data, int64(1), nil)

	path := fmt.Sprintf("%s/lightwell/advisories", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var resp api.LightwellAdvisoryCollectionResponse
	err = json.Unmarshal(body, &resp)
	require.NoError(t, err)

	assert.Equal(t, int64(1), resp.Meta.Count)
	assert.Len(t, resp.Data, 1)
	assert.Equal(t, "CVE-2024-1234", resp.Data[0].AdvisoryID)
	assert.Equal(t, "critical", resp.Data[0].Severity)
	assert.Equal(t, "spring-core", resp.Data[0].PackageName)
	assert.Equal(t, []string{"5.3.18.rhlw-00003"}, resp.Data[0].FixedVersions)
	assert.Equal(t, "lightwell/java/remediated", resp.Data[0].Repository)
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesWithFilters() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return opts.PackageName != nil && *opts.PackageName == "spring" &&
			opts.SeverityMin == "important" &&
			opts.Limit == 10 && opts.Offset == 5 &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories?package_name=spring&severity_min=important&limit=10&offset=5", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var resp api.LightwellAdvisoryCollectionResponse
	err = json.Unmarshal(body, &resp)
	require.NoError(t, err)

	assert.Equal(t, int64(0), resp.Meta.Count)
	assert.Empty(t, resp.Data)
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesInvalidSeverity() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return opts.SeverityMin == "bogus" &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return(nil, int64(0), fmt.Errorf("invalid severity_min: bogus (must be a label like critical/important/moderate/low or a numeric score)"))

	path := fmt.Sprintf("%s/lightwell/advisories?severity_min=bogus", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, code)
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesFilterByNameAndPackageVersion() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return opts.Name != nil && *opts.Name == "CVE-2015-6748" &&
			opts.PackageVersion != nil && *opts.PackageVersion == "1.7.2" &&
			opts.PackageName != nil && *opts.PackageName == "jsoup" &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories?name=CVE-2015-6748&package_version=1.7.2&package_name=jsoup", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesFilterByRepoName() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return opts.RepoName != nil && *opts.RepoName == "java-remediated" &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories?repository=java-remediated", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesNoFeatureAccess() {
	t := s.T()

	s.fsMock.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"RHEL-OS-x86_64"}, nil)

	path := fmt.Sprintf("%s/lightwell/advisories", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var resp api.LightwellAdvisoryCollectionResponse
	err = json.Unmarshal(body, &resp)
	require.NoError(t, err)

	assert.Equal(t, int64(0), resp.Meta.Count)
	assert.NotNil(t, resp.Data)
	assert.Empty(t, resp.Data)
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesLatestRelease() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return opts.LatestRelease &&
			opts.PackageName != nil && *opts.PackageName == "jsoup" &&
			opts.PackageVersion != nil && *opts.PackageVersion == "1.7.2" &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories?package_name=jsoup&package_version=1.7.2&latest_release=true", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

// TestListAdvisoriesDemoDefaultsToProduction verifies that, without a demo query
// param, the DAO is called with Demo=false (production repos only).
func (s *LightwellAdvisorySuite) TestListAdvisoriesDemoDefaultsToProduction() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return !opts.Demo
	})).Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

// TestListAdvisoriesDemoTrue verifies that demo=true is passed through to the DAO
// so only advisories from demo-org repos are returned.
func (s *LightwellAdvisorySuite) TestListAdvisoriesDemoTrue() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return opts.Demo
	})).Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories?demo=true", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

// TestListAdvisoriesDemoInvalidValue verifies an unparseable demo value falls back
// to production (Demo=false) rather than erroring or exposing demo data.
func (s *LightwellAdvisorySuite) TestListAdvisoriesDemoInvalidValue() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellAdvisoriesOptions) bool {
		return !opts.Demo
	})).Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories?demo=notabool", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesLatestReleaseRequiresPackage() {
	t := s.T()
	s.stubLightwellAccess()

	queries := []string{
		"latest_release=true",
		"latest_release=true&package_name=jsoup",
		"latest_release=true&package_version=1.7.2",
	}
	for _, q := range queries {
		path := fmt.Sprintf("%s/lightwell/advisories?%s", api.FullRootPath(), q)
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

		code, body, err := s.serveRouter(req)
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, code, q)
		assert.Contains(t, string(body), "latest_release requires package_name and package_version", q)
	}
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesEmptyResult() {
	t := s.T()
	s.stubLightwellAccess()

	s.reg.LightwellAdvisory.On("ListAdvisories", test.MockCtx(), mock.Anything).
		Return([]api.LightwellAdvisoryResponse{}, int64(0), nil)

	path := fmt.Sprintf("%s/lightwell/advisories", api.FullRootPath())
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := s.serveRouter(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var resp api.LightwellAdvisoryCollectionResponse
	err = json.Unmarshal(body, &resp)
	require.NoError(t, err)

	assert.Equal(t, int64(0), resp.Meta.Count)
	assert.NotNil(t, resp.Data)
	assert.Empty(t, resp.Data)
}
