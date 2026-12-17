package lightwell

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/content-services/content-sources-backend/pkg/test"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type LightwellRemediationSuite struct {
	LightwellSuite
}

func TestLightwellRemediationSuite(t *testing.T) {
	suite.Run(t, new(LightwellRemediationSuite))
}

func (s *LightwellRemediationSuite) recordRemediations(query string, authenticated, allowed bool) *httptest.ResponseRecorder {
	t := s.T()
	features := config.Get().Features
	t.Cleanup(func() { config.Get().Features = features })
	config.Get().Features.Kessel = config.Feature{}

	router := echo.New()
	router.HTTPErrorHandler = config.CustomHTTPErrorHandler
	router.Use(middleware.WrapMiddlewareWithSkipper(identity.EnforceIdentity, middleware.SkipMiddleware))
	router.Use(middleware.EnforceOrgId, middleware.EnforceConsistentOrgId)
	rbacClient := rbac.NewMockClientWrapper(t)
	if authenticated {
		rbacClient.On("Allowed", mock.Anything, rbac.ResourceRepositories, rbac.RbacVerbRead).Return(allowed, nil).Once()
	}
	router.Use(middleware.NewRbac(middleware.Rbac{RbacClient: rbacClient, PermissionsMap: rbac.ServicePermissions}))
	var fsClient feature_service_client.FeatureServiceClient = s.fsClient
	RegisterLightwellRemediationRoutes(router.Group(LightwellAPIPath), s.reg.ToDaoRegistry(), &fsClient)
	req := httptest.NewRequest(http.MethodGet, LightwellAPIPath+"/remediations"+query, nil)
	if authenticated {
		req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder
}

func (s *LightwellRemediationSuite) stubRemediationAccess() {
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"unrelated-feature", "lightwell-network"}, nil).Once()
}

func (s *LightwellRemediationSuite) TestListRemediations() {
	t := s.T()
	s.stubRemediationAccess()
	data := []api.LightwellRemediationResponse{
		{
			RepositoryUUID:  "550e8400-e29b-41d4-a716-446655440001",
			Ecosystem:       config.ContentTypePython,
			PackageName:     "example-package",
			UpstreamVersion: "1.0",
			ReleaseVersion:  "1.0+rhlw.1",
		},
		{
			RepositoryUUID:  "550e8400-e29b-41d4-a716-446655440001",
			Ecosystem:       config.ContentTypePython,
			PackageName:     "example-package",
			UpstreamVersion: "1.0",
			ReleaseVersion:  "1.0+rhlw.2",
			Advisories: []api.LightwellRemediationAdvisory{
				{AdvisoryID: "RHLW-1", Upstream: []string{"CVE-2026-1000", "GHSA-abcd-efgh-ijkl"}, Summary: "First fix"},
				{AdvisoryID: "RHLW-2", Summary: "Second fix"},
			},
		},
	}
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellRemediationsOptions) bool {
		return opts.Ecosystem == config.ContentTypePython &&
			opts.Limit == int32(handler.DefaultLimit) && opts.Offset == 0 && !opts.Demo &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return(data, int64(2), nil).Once()

	recorder := s.recordRemediations("", true, true)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response api.LightwellRemediationCollectionResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Data, 2)
	assert.Equal(t, data[0].ReleaseVersion, response.Data[0].ReleaseVersion)
	assert.NotNil(t, response.Data[0].Advisories)
	assert.Empty(t, response.Data[0].Advisories)
	assert.Equal(t, data[1], response.Data[1])
	assert.NotNil(t, response.Data[1].Advisories[1].Upstream)
	assert.Empty(t, response.Data[1].Advisories[1].Upstream)
	assert.Equal(t, int64(2), response.Meta.Count)
	assert.Equal(t, handler.DefaultLimit, response.Meta.Limit)
	assert.Contains(t, recorder.Body.String(), `"advisories":[]`)
	assert.Contains(t, recorder.Body.String(), `"upstream":[]`)
}

func (s *LightwellRemediationSuite) TestListRemediationsForwardsFiltersAndPagination() {
	t := s.T()
	s.stubRemediationAccess()
	repoUUID := "550e8400-e29b-41d4-a716-446655440001"
	query := url.Values{
		"repository_uuid":  {repoUUID},
		"ecosystem":        {"python"},
		"package_name":     {"Example._-PACKAGE"},
		"upstream_version": {"1.0"},
		"release_version":  {"1.0+rhlw.2"},
		"cve_id":           {"CVE-2026-1000"},
		"demo":             {"true"},
		"limit":            {"2"},
		"offset":           {"2"},
	}
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellRemediationsOptions) bool {
		return opts.Ecosystem == config.ContentTypePython &&
			opts.RepositoryUUID != nil && *opts.RepositoryUUID == repoUUID &&
			opts.PackageName != nil && *opts.PackageName == query.Get("package_name") &&
			opts.UpstreamVersion != nil && *opts.UpstreamVersion == "1.0" &&
			opts.ReleaseVersion != nil && *opts.ReleaseVersion == "1.0+rhlw.2" &&
			opts.CveID != nil && *opts.CveID == "CVE-2026-1000" &&
			opts.Demo && opts.Limit == 2 && opts.Offset == 2 &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return([]api.LightwellRemediationResponse{{
		ReleaseVersion: "1.0+rhlw.2",
		Advisories: []api.LightwellRemediationAdvisory{
			{AdvisoryID: "RHLW-1", Upstream: []string{"CVE-2026-1000"}},
			{AdvisoryID: "RHLW-2", Upstream: []string{"CVE-2026-2000"}},
		},
	}}, int64(6), nil).Once()

	recorder := s.recordRemediations("?"+query.Encode(), true, true)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response api.LightwellRemediationCollectionResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, api.ResponseMetadata{Limit: 2, Offset: 2, Count: 6}, response.Meta)
	require.Len(t, response.Data, 1)
	assert.Len(t, response.Data[0].Advisories, 2)
	for _, link := range []string{response.Links.First, response.Links.Next, response.Links.Prev, response.Links.Last} {
		parsed, err := url.Parse(link)
		require.NoError(t, err)
		assert.Equal(t, LightwellAPIPath+"/remediations", parsed.Path)
		assert.Equal(t, "1.0+rhlw.2", parsed.Query().Get("release_version"))
		assert.Equal(t, "CVE-2026-1000", parsed.Query().Get("cve_id"))
	}
	assert.Contains(t, response.Links.Next, "offset=4")
	assert.Contains(t, response.Links.Prev, "offset=0")
}

func (s *LightwellRemediationSuite) TestListMavenRemediationsForwardsFiltersAndPagination() {
	t := s.T()
	s.stubRemediationAccess()
	repoUUID := "550e8400-e29b-41d4-a716-446655440001"
	query := url.Values{
		"repository_uuid":  {repoUUID},
		"ecosystem":        {"maven"},
		"package_name":     {"org.example:Commons-Lib"},
		"upstream_version": {"1.0.0"},
		"release_version":  {"1.0.0.rhlw.00002"},
		"cve_id":           {"CVE-2026-1000"},
		"demo":             {"true"},
		"limit":            {"2"},
		"offset":           {"2"},
	}
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellRemediationsOptions) bool {
		return opts.Ecosystem == config.ContentTypeMaven &&
			opts.RepositoryUUID != nil && *opts.RepositoryUUID == repoUUID &&
			opts.PackageName != nil && *opts.PackageName == query.Get("package_name") &&
			opts.UpstreamVersion != nil && *opts.UpstreamVersion == "1.0.0" &&
			opts.ReleaseVersion != nil && *opts.ReleaseVersion == "1.0.0.rhlw.00002" &&
			opts.CveID != nil && *opts.CveID == "CVE-2026-1000" &&
			opts.Demo && opts.Limit == 2 && opts.Offset == 2 &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return([]api.LightwellRemediationResponse{{
		RepositoryUUID: repoUUID, Ecosystem: config.ContentTypeMaven, PackageName: query.Get("package_name"),
		ReleaseVersion: "1.0.0.rhlw.00002",
		Advisories: []api.LightwellRemediationAdvisory{
			{AdvisoryID: "RHLW-1", Upstream: []string{"CVE-2026-1000"}},
			{AdvisoryID: "RHLW-2", Upstream: []string{"CVE-2026-2000"}},
		},
	}}, int64(6), nil).Once()

	recorder := s.recordRemediations("?"+query.Encode(), true, true)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response api.LightwellRemediationCollectionResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, api.ResponseMetadata{Limit: 2, Offset: 2, Count: 6}, response.Meta)
	require.Len(t, response.Data, 1)
	assert.Len(t, response.Data[0].Advisories, 2)
	assert.Equal(t, config.ContentTypeMaven, response.Data[0].Ecosystem)
	assert.Equal(t, query.Get("package_name"), response.Data[0].PackageName)
	for _, link := range []string{response.Links.First, response.Links.Next, response.Links.Prev, response.Links.Last} {
		parsed, err := url.Parse(link)
		require.NoError(t, err)
		assert.Equal(t, LightwellAPIPath+"/remediations", parsed.Path)
		assert.Equal(t, "1.0.0.rhlw.00002", parsed.Query().Get("release_version"))
		assert.Equal(t, "CVE-2026-1000", parsed.Query().Get("cve_id"))
		assert.Equal(t, "maven", parsed.Query().Get("ecosystem"))
		assert.Equal(t, query.Get("package_name"), parsed.Query().Get("package_name"))
	}
	assert.Contains(t, response.Links.Next, "offset=4")
	assert.Contains(t, response.Links.Prev, "offset=0")
}

func (s *LightwellRemediationSuite) TestListNpmRemediationsForwardsFiltersAndPagination() {
	t := s.T()
	s.stubRemediationAccess()
	repoUUID := "550e8400-e29b-41d4-a716-446655440001"
	query := url.Values{
		"repository_uuid":  {repoUUID},
		"ecosystem":        {"npm"},
		"package_name":     {"@example/demo-lib"},
		"upstream_version": {"1.0.0"},
		"release_version":  {"1.0.0+rhlw.2"},
		"cve_id":           {"CVE-2026-1000"},
		"demo":             {"true"},
		"limit":            {"2"},
		"offset":           {"2"},
	}
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellRemediationsOptions) bool {
		return opts.Ecosystem == config.ContentTypeNpm &&
			opts.RepositoryUUID != nil && *opts.RepositoryUUID == repoUUID &&
			opts.PackageName != nil && *opts.PackageName == query.Get("package_name") &&
			opts.UpstreamVersion != nil && *opts.UpstreamVersion == "1.0.0" &&
			opts.ReleaseVersion != nil && *opts.ReleaseVersion == "1.0.0+rhlw.2" &&
			opts.CveID != nil && *opts.CveID == "CVE-2026-1000" &&
			opts.Demo && opts.Limit == 2 && opts.Offset == 2 &&
			len(opts.EntitledFeatures) == 1 && opts.EntitledFeatures[0] == "lightwell-network"
	})).Return([]api.LightwellRemediationResponse{{
		RepositoryUUID: repoUUID, Ecosystem: config.ContentTypeNpm, PackageName: query.Get("package_name"),
		ReleaseVersion: "1.0.0+rhlw.2",
		Advisories: []api.LightwellRemediationAdvisory{
			{AdvisoryID: "RHLW-1", Upstream: []string{"CVE-2026-1000"}},
			{AdvisoryID: "RHLW-2", Upstream: []string{"CVE-2026-2000"}},
		},
	}}, int64(6), nil).Once()

	recorder := s.recordRemediations("?"+query.Encode(), true, true)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var response api.LightwellRemediationCollectionResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.Equal(t, api.ResponseMetadata{Limit: 2, Offset: 2, Count: 6}, response.Meta)
	require.Len(t, response.Data, 1)
	assert.Len(t, response.Data[0].Advisories, 2)
	assert.Equal(t, config.ContentTypeNpm, response.Data[0].Ecosystem)
	assert.Equal(t, query.Get("package_name"), response.Data[0].PackageName)
	for _, link := range []string{response.Links.First, response.Links.Next, response.Links.Prev, response.Links.Last} {
		parsed, err := url.Parse(link)
		require.NoError(t, err)
		assert.Equal(t, LightwellAPIPath+"/remediations", parsed.Path)
		assert.Equal(t, "1.0.0+rhlw.2", parsed.Query().Get("release_version"))
		assert.Equal(t, "CVE-2026-1000", parsed.Query().Get("cve_id"))
		assert.Equal(t, "npm", parsed.Query().Get("ecosystem"))
		assert.Equal(t, query.Get("package_name"), parsed.Query().Get("package_name"))
	}
	assert.Contains(t, response.Links.Next, "offset=4")
	assert.Contains(t, response.Links.Prev, "offset=0")
}

func (s *LightwellRemediationSuite) TestListRemediationsEmptyResult() {
	t := s.T()
	s.stubRemediationAccess()
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.Anything).
		Return(nil, int64(0), nil).Once()
	recorder := s.recordRemediations("", true, true)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response api.LightwellRemediationCollectionResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.NotNil(t, response.Data)
	assert.Empty(t, response.Data)
	assert.Zero(t, response.Meta.Count)
}

func (s *LightwellRemediationSuite) TestListRemediationsInvalidFilters() {
	for _, query := range []string{
		"?ecosystem=unknown", "?repository_uuid=invalid", "?demo=invalid",
		"?limit=invalid", "?offset=invalid", "?limit=-1", "?offset=-1", "?offset=2147483648", "?offset=4294967296",
	} {
		s.Run(query, func() {
			recorder := s.recordRemediations(query, true, true)
			require.Equal(s.T(), http.StatusBadRequest, recorder.Code, recorder.Body.String())
			s.fsClient.AssertNotCalled(s.T(), "GetEntitledFeatures", mock.Anything, mock.Anything)
			s.reg.LightwellPackage.AssertNotCalled(s.T(), "ListRemediations", mock.Anything, mock.Anything)
		})
	}
}

func (s *LightwellRemediationSuite) TestListRemediationsPaginationBounds() {
	for _, tc := range []struct {
		query  string
		limit  int32
		offset int32
	}{
		{query: "?limit=0&offset=0", limit: int32(handler.DefaultLimit)},
		{query: "?limit=201&offset=2147483647", limit: int32(handler.MaxLimit), offset: 2147483647},
	} {
		s.Run(tc.query, func() {
			t := s.T()
			s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
				Return([]string{"lightwell-network"}, nil).Once()
			s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.MatchedBy(func(opts dao.ListLightwellRemediationsOptions) bool {
				return opts.Limit == tc.limit && opts.Offset == tc.offset
			})).Return(nil, int64(0), nil).Once()
			recorder := s.recordRemediations(tc.query, true, true)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			var response api.LightwellRemediationCollectionResponse
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
			assert.Equal(t, int(tc.limit), response.Meta.Limit)
			assert.Equal(t, int(tc.offset), response.Meta.Offset)
		})
	}
}

func (s *LightwellRemediationSuite) TestListRemediationsNoFeatureAccess() {
	t := s.T()
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"unrelated-feature"}, nil).Once()
	recorder := s.recordRemediations("", true, true)
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"data":[]`)
	s.reg.LightwellPackage.AssertNotCalled(t, "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListRemediationsFeatureServiceError() {
	t := s.T()
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return(nil, errors.New("feature service unavailable")).Once()
	recorder := s.recordRemediations("", true, true)
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"data":[]`)
	s.reg.LightwellPackage.AssertNotCalled(t, "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListRemediationsRequiresIdentity() {
	recorder := s.recordRemediations("", false, true)
	require.Equal(s.T(), http.StatusBadRequest, recorder.Code)
	s.fsClient.AssertNotCalled(s.T(), "GetEntitledFeatures", mock.Anything, mock.Anything)
	s.reg.LightwellPackage.AssertNotCalled(s.T(), "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListRemediationsRequiresReadPermission() {
	recorder := s.recordRemediations("", true, false)
	require.Equal(s.T(), http.StatusUnauthorized, recorder.Code)
	s.fsClient.AssertNotCalled(s.T(), "GetEntitledFeatures", mock.Anything, mock.Anything)
	s.reg.LightwellPackage.AssertNotCalled(s.T(), "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListRemediationsDAOError() {
	t := s.T()
	s.stubRemediationAccess()
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.Anything).
		Return(nil, int64(0), errors.New("query failed")).Once()
	recorder := s.recordRemediations("", true, true)
	require.Equal(t, http.StatusInternalServerError, recorder.Code)
}

func (s *LightwellRemediationSuite) TestListNpmRemediationsEmptyResult() {
	t := s.T()
	s.stubRemediationAccess()
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.Anything).
		Return(nil, int64(0), nil).Once()
	recorder := s.recordRemediations("?ecosystem=npm", true, true)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response api.LightwellRemediationCollectionResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	assert.NotNil(t, response.Data)
	assert.Empty(t, response.Data)
	assert.Zero(t, response.Meta.Count)
}

func (s *LightwellRemediationSuite) TestListNpmRemediationsNoFeatureAccess() {
	t := s.T()
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return([]string{"unrelated-feature"}, nil).Once()
	recorder := s.recordRemediations("?ecosystem=npm", true, true)
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"data":[]`)
	s.reg.LightwellPackage.AssertNotCalled(t, "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListNpmRemediationsFeatureServiceError() {
	t := s.T()
	s.fsClient.On("GetEntitledFeatures", test.MockCtx(), test_handler.MockOrgId).
		Return(nil, errors.New("feature service unavailable")).Once()
	recorder := s.recordRemediations("?ecosystem=npm", true, true)
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"data":[]`)
	s.reg.LightwellPackage.AssertNotCalled(t, "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListNpmRemediationsRequiresIdentity() {
	recorder := s.recordRemediations("?ecosystem=npm", false, true)
	require.Equal(s.T(), http.StatusBadRequest, recorder.Code)
	s.fsClient.AssertNotCalled(s.T(), "GetEntitledFeatures", mock.Anything, mock.Anything)
	s.reg.LightwellPackage.AssertNotCalled(s.T(), "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListNpmRemediationsRequiresReadPermission() {
	recorder := s.recordRemediations("?ecosystem=npm", true, false)
	require.Equal(s.T(), http.StatusUnauthorized, recorder.Code)
	s.fsClient.AssertNotCalled(s.T(), "GetEntitledFeatures", mock.Anything, mock.Anything)
	s.reg.LightwellPackage.AssertNotCalled(s.T(), "ListRemediations", mock.Anything, mock.Anything)
}

func (s *LightwellRemediationSuite) TestListNpmRemediationsDAOError() {
	t := s.T()
	s.stubRemediationAccess()
	s.reg.LightwellPackage.On("ListRemediations", test.MockCtx(), mock.Anything).
		Return(nil, int64(0), errors.New("query failed")).Once()
	recorder := s.recordRemediations("?ecosystem=npm", true, true)
	require.Equal(t, http.StatusInternalServerError, recorder.Code)
}
