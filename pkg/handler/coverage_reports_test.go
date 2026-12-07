package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/seeds"
	"github.com/content-services/content-sources-backend/pkg/tasks/client"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/content-services/content-sources-backend/pkg/test"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type CoverageReportSuite struct {
	suite.Suite
	reg    *dao.MockDaoRegistry
	s3Mock *s3_client.MockS3Client
	tcMock *client.MockTaskClient
	fsMock *feature_service_client.MockFeatureServiceClient
}

func TestCoverageReportSuite(t *testing.T) {
	suite.Run(t, new(CoverageReportSuite))
}

func (suite *CoverageReportSuite) SetupTest() {
	suite.reg = dao.GetMockDaoRegistry(suite.T())
	suite.s3Mock = s3_client.NewMockS3Client(suite.T())
	suite.tcMock = client.NewMockTaskClient(suite.T())
	suite.fsMock = feature_service_client.NewMockFeatureServiceClient(suite.T())
	oldLightwellEntitledFeatures := config.Get().Features.LightwellLensInternalEntitledFeatures
	suite.T().Cleanup(func() {
		config.Get().Features.LightwellLensInternalEntitledFeatures = oldLightwellEntitledFeatures
	})
	config.Get().Features.LightwellLensInternalEntitledFeatures = &[]string{"lightwell-lens"}
	config.Get().Options.SeedLightwellCoverageReports = false
}

func (suite *CoverageReportSuite) serveCoverageReportRouter(req *http.Request, enabled bool, authorized bool) (int, []byte, error) {
	router := echo.New()
	router.HTTPErrorHandler = config.CustomHTTPErrorHandler
	router.Use(middleware.WrapMiddlewareWithSkipper(identity.EnforceIdentity, middleware.SkipMiddleware))
	pathPrefix := router.Group(api.FullRootPath())

	if enabled {
		config.Get().Features.LightwellLens.Enabled = true
	} else {
		config.Get().Features.LightwellLens.Enabled = false
	}

	if authorized {
		config.Get().Features.LightwellLens.Accounts = &[]string{test_handler.MockAccountNumber}
	} else {
		config.Get().Features.LightwellLens.Accounts = &[]string{seeds.RandomAccountId()}
	}

	ch := CoverageReportHandler{
		DaoRegistry:          *suite.reg.ToDaoRegistry(),
		TaskClient:           suite.tcMock,
		S3:                   suite.s3Mock,
		FeatureServiceClient: suite.fsMock,
	}

	RegisterCoverageReportRoutes(pathPrefix, &ch.DaoRegistry, &ch.TaskClient, ch.S3, &ch.FeatureServiceClient)

	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	response := rr.Result()
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func (suite *CoverageReportSuite) TestGetCoverageReport() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"

	expected := api.CoverageReportResponse{
		UUID:   reportUUID,
		Status: "completed",
		Total:  15,
	}

	suite.reg.CoverageReport.On("Fetch", test.MockCtx(), orgID, reportUUID, "user", false).Return(expected, nil)

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/coverage_reports/%s", api.FullRootPath(), reportUUID), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var response api.CoverageReportResponse
	assert.NoError(t, json.Unmarshal(body, &response))
	assert.Equal(t, expected.UUID, response.UUID)
	assert.Equal(t, expected.Status, response.Status)
	assert.Equal(t, expected.Total, response.Total)
}

func (suite *CoverageReportSuite) TestGetCoverageReportNotFound() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "00000000-0000-0000-0000-000000000099"

	suite.reg.CoverageReport.On("Fetch", test.MockCtx(), orgID, reportUUID, "user", false).
		Return(api.CoverageReportResponse{}, &ce.DaoError{Message: "not found", NotFound: true})

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/coverage_reports/%s", api.FullRootPath(), reportUUID), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, code)
}

func (suite *CoverageReportSuite) TestGetCoverageReportNotAccessible() {
	t := suite.T()
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"
	suite.fsMock.On("GetEntitledFeatures", mock.Anything, test_handler.MockOrgId).Return([]string{}, nil).Once()

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/coverage_reports/%s", api.FullRootPath(), reportUUID), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, false)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, string(body), "Neither the user nor account is allowed")
}

func (suite *CoverageReportSuite) TestListCoverageReportPackages() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"

	expectedData := []api.CoverageReportPackageResponse{
		{Name: "spring-core", Version: "6.1.0", Ecosystem: "Java", Covered: true},
		{Name: "unknown-pkg", Version: "1.0.0", Ecosystem: "Java", Covered: false},
	}
	expectedResp := api.CoverageReportPackageCollectionResponse{Data: expectedData}

	suite.reg.CoverageReport.On("ListPackages", test.MockCtx(), orgID, reportUUID, "user", false,
		api.PaginationData{Limit: DefaultLimit, Offset: DefaultOffset, SortBy: DefaultSortBy},
		api.ListCoverageReportPackagesRequest{},
	).Return(expectedResp, int64(2), nil)

	path := fmt.Sprintf("%s/coverage_reports/%s/packages", api.FullRootPath(), reportUUID)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var response api.CoverageReportPackageCollectionResponse
	assert.NoError(t, json.Unmarshal(body, &response))
	assert.Equal(t, 2, len(response.Data))
	assert.Equal(t, int64(2), response.Meta.Count)
}

func (suite *CoverageReportSuite) TestListCoverageReportPackagesLimit() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"

	cases := []struct {
		name          string
		query         string
		expectedLimit int
	}{
		{name: "above global max is honored", query: "?limit=1000", expectedLimit: 1000},
		{name: "above endpoint max is clamped", query: "?limit=5000", expectedLimit: coverageReportPackagesMaxLimit},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suite.reg.CoverageReport.On("ListPackages", test.MockCtx(), orgID, reportUUID, "user", false,
				api.PaginationData{Limit: tc.expectedLimit, Offset: DefaultOffset, SortBy: DefaultSortBy},
				api.ListCoverageReportPackagesRequest{},
			).Return(api.CoverageReportPackageCollectionResponse{}, int64(2500), nil).Once()

			path := fmt.Sprintf("%s/coverage_reports/%s/packages%s", api.FullRootPath(), reportUUID, tc.query)
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

			code, body, err := suite.serveCoverageReportRouter(req, true, true)
			assert.NoError(t, err)
			assert.Equal(t, http.StatusOK, code)

			var response api.CoverageReportPackageCollectionResponse
			assert.NoError(t, json.Unmarshal(body, &response))
			assert.Equal(t, tc.expectedLimit, response.Meta.Limit)
			assert.Contains(t, response.Links.Next, fmt.Sprintf("limit=%d&offset=%d", tc.expectedLimit, tc.expectedLimit))
		})
	}
}

func (suite *CoverageReportSuite) TestListCoverageReportPackagesNotFound() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "00000000-0000-0000-0000-000000000099"

	suite.reg.CoverageReport.On("ListPackages", test.MockCtx(), orgID, reportUUID, "user", false,
		api.PaginationData{Limit: DefaultLimit, Offset: DefaultOffset, SortBy: DefaultSortBy},
		api.ListCoverageReportPackagesRequest{},
	).Return(api.CoverageReportPackageCollectionResponse{}, int64(0), &ce.DaoError{Message: "not found", NotFound: true})

	path := fmt.Sprintf("%s/coverage_reports/%s/packages", api.FullRootPath(), reportUUID)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, code)
}

func (suite *CoverageReportSuite) TestListCoverageReportPackagesNotAccessible() {
	t := suite.T()
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"
	suite.fsMock.On("GetEntitledFeatures", mock.Anything, test_handler.MockOrgId).Return([]string{}, nil).Once()

	path := fmt.Sprintf("%s/coverage_reports/%s/packages", api.FullRootPath(), reportUUID)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, false)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, string(body), "Neither the user nor account is allowed")
}

func (suite *CoverageReportSuite) TestListCoverageReportPackagesWithFilters() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"

	expectedResp := api.CoverageReportPackageCollectionResponse{
		Data: []api.CoverageReportPackageResponse{
			{Name: "spring-core", Version: "6.1.0", Ecosystem: "Java", Covered: true},
		},
	}

	suite.reg.CoverageReport.On("ListPackages", test.MockCtx(), orgID, reportUUID, "user", false,
		api.PaginationData{Limit: DefaultLimit, Offset: DefaultOffset, SortBy: DefaultSortBy},
		api.ListCoverageReportPackagesRequest{Ecosystem: "Java", Search: "spring", CveSeverities: "critical"},
	).Return(expectedResp, int64(1), nil)

	path := fmt.Sprintf("%s/coverage_reports/%s/packages?covered=true&ecosystem=Java&search=spring&cve_severities=critical", api.FullRootPath(), reportUUID)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var response api.CoverageReportPackageCollectionResponse
	assert.NoError(t, json.Unmarshal(body, &response))
	assert.Equal(t, 1, len(response.Data))
	assert.True(t, response.Data[0].Covered)
}

func (suite *CoverageReportSuite) TestCreateCoverageReport() {
	t := suite.T()
	config.Get().Features.LightwellStoreUploads = config.Feature{Enabled: true}
	reqBody := &bytes.Buffer{}
	writer := multipart.NewWriter(reqBody)
	part, err := writer.CreateFormFile("file", "sbom.json")
	require.NoError(t, err)
	_, err = part.Write([]byte(`{"bomFormat":"CycloneDX"}`))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	expectedReport := api.CoverageReportResponse{
		UUID:      uuid.NewString(),
		Status:    config.TaskStatusPending,
		CreatedAt: time.Now(),
	}
	suite.reg.CoverageReport.On("Create", mock.Anything, mock.Anything, mock.Anything).
		Return(expectedReport, nil)
	suite.s3Mock.On("Put", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	suite.tcMock.On("Enqueue", mock.MatchedBy(func(task queue.Task) bool {
		payload, ok := task.Payload.(payloads.CoverageAnalysisPayload)
		return ok && payload.CatalogSource == config.CatalogSourceDB
	})).Return(uuid.New(), nil)
	suite.reg.CoverageReport.On("SetAnalysisTaskUUID", mock.Anything, expectedReport.UUID, mock.Anything).
		Return(nil)

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), reqBody)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)

	var response api.CoverageReportResponse
	assert.NoError(t, json.Unmarshal(body, &response))

	assert.Equal(t, http.StatusCreated, code)
	assert.Equal(t, expectedReport.Status, response.Status)
	assert.Equal(t, expectedReport.UUID, response.UUID)
}

func (suite *CoverageReportSuite) TestCreateCoverageReportCatalogSourceDB() {
	t := suite.T()
	config.Get().Features.LightwellStoreUploads = config.Feature{Enabled: true}
	reqBody := &bytes.Buffer{}
	writer := multipart.NewWriter(reqBody)
	part, err := writer.CreateFormFile("file", "sbom.json")
	require.NoError(t, err)
	_, err = part.Write([]byte(`{"bomFormat":"CycloneDX"}`))
	require.NoError(t, err)
	require.NoError(t, writer.WriteField("catalog_source", "db"))
	require.NoError(t, writer.Close())

	expectedReport := api.CoverageReportResponse{
		UUID:      uuid.NewString(),
		Status:    config.TaskStatusPending,
		CreatedAt: time.Now(),
	}
	suite.reg.CoverageReport.On("Create", mock.Anything, mock.Anything, mock.Anything).
		Return(expectedReport, nil)
	suite.s3Mock.On("Put", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	suite.tcMock.On("Enqueue", mock.MatchedBy(func(task queue.Task) bool {
		payload, ok := task.Payload.(payloads.CoverageAnalysisPayload)
		return ok && payload.CatalogSource == config.CatalogSourceDB
	})).Return(uuid.New(), nil).Once()
	suite.reg.CoverageReport.On("SetAnalysisTaskUUID", mock.Anything, expectedReport.UUID, mock.Anything).
		Return(nil)

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), reqBody)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusCreated, code)
}

func (suite *CoverageReportSuite) TestCreateCoverageReportInvalidCatalogSource() {
	t := suite.T()
	config.Get().Features.LightwellStoreUploads = config.Feature{Enabled: true}
	reqBody := &bytes.Buffer{}
	writer := multipart.NewWriter(reqBody)
	part, err := writer.CreateFormFile("file", "sbom.json")
	require.NoError(t, err)
	_, err = part.Write([]byte(`{"bomFormat":"CycloneDX"}`))
	require.NoError(t, err)
	require.NoError(t, writer.WriteField("catalog_source", "tang"))
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), reqBody)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
}

func (suite *CoverageReportSuite) TestCreateCoverageReportWithInternalEntitlement() {
	t := suite.T()
	oldLensFeature := config.Get().Features.LightwellLens
	oldStoreUploadsFeature := config.Get().Features.LightwellStoreUploads
	oldLightwellEntitledFeatures := config.Get().Features.LightwellLensInternalEntitledFeatures
	defer func() {
		config.Get().Features.LightwellLens = oldLensFeature
		config.Get().Features.LightwellStoreUploads = oldStoreUploadsFeature
		config.Get().Features.LightwellLensInternalEntitledFeatures = oldLightwellEntitledFeatures
	}()

	entitledFeature := "lightwell-lens"
	config.Get().Features.LightwellLens = config.Feature{
		Enabled: true,
	}
	config.Get().Features.LightwellStoreUploads = config.Feature{
		Enabled:  true,
		Accounts: &[]string{},
	}
	config.Get().Features.LightwellLensInternalEntitledFeatures = &[]string{entitledFeature}

	suite.fsMock.On("GetEntitledFeatures", mock.Anything, "entitlement-org").Return([]string{entitledFeature}, nil).Twice()

	reqBody := &bytes.Buffer{}
	writer := multipart.NewWriter(reqBody)
	part, err := writer.CreateFormFile("file", "sbom.json")
	require.NoError(t, err)
	_, err = part.Write([]byte(`{"bomFormat":"CycloneDX"}`))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	expectedReport := api.CoverageReportResponse{
		UUID:      uuid.NewString(),
		Status:    config.TaskStatusPending,
		CreatedAt: time.Now(),
	}
	suite.reg.CoverageReport.On("Create", mock.Anything, mock.Anything, mock.Anything).
		Return(expectedReport, nil)
	suite.s3Mock.On("Put", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	suite.tcMock.On("Enqueue", mock.Anything).Return(uuid.New(), nil)
	suite.reg.CoverageReport.On("SetAnalysisTaskUUID", mock.Anything, expectedReport.UUID, mock.Anything).
		Return(nil)

	identityHeader := test_handler.EncodedCustomIdentity(t, identity.XRHID{
		Identity: identity.Identity{
			AccountNumber: test_handler.MockAccountNumber,
			OrgID:         "entitlement-org",
			Internal:      identity.Internal{OrgID: "target-org"},
			User:          &identity.User{Username: "employee", Internal: true},
			Type:          "User",
		},
	})
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), reqBody)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(api.IdentityHeader, identityHeader)

	code, body, err := suite.serveCoverageReportRouter(req, true, false)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusCreated, code)

	var response api.CoverageReportResponse
	assert.NoError(t, json.Unmarshal(body, &response))
	assert.Equal(t, expectedReport.UUID, response.UUID)
}

func (suite *CoverageReportSuite) TestCreateCoverageReportWithoutStoreUploads() {
	t := suite.T()
	oldStoreUploadsFeature := config.Get().Features.LightwellStoreUploads
	defer func() {
		config.Get().Features.LightwellStoreUploads = oldStoreUploadsFeature
	}()

	config.Get().Features.LightwellStoreUploads = config.Feature{}

	reqBody := &bytes.Buffer{}
	writer := multipart.NewWriter(reqBody)
	part, err := writer.CreateFormFile("file", "sbom.json")
	require.NoError(t, err)
	_, err = part.Write([]byte(`{"bomFormat":"CycloneDX"}`))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), reqBody)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, string(body), "Coverage uploads are disabled")
}

func (suite *CoverageReportSuite) TestCreateCoverageReportNotAccessible() {
	t := suite.T()
	suite.fsMock.On("GetEntitledFeatures", mock.Anything, test_handler.MockOrgId).Return([]string{}, nil).Once()

	reqBody := &bytes.Buffer{}
	writer := multipart.NewWriter(reqBody)
	part, err := writer.CreateFormFile("file", "sbom.json")
	require.NoError(t, err)
	_, err = part.Write([]byte(`{"bomFormat":"CycloneDX"}`))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), reqBody)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, false)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, string(body), "Neither the user nor account is allowed")
}

func (suite *CoverageReportSuite) TestCreateMissingFile() {
	t := suite.T()
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), nil)
	require.NoError(t, err)

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
}

func (suite *CoverageReportSuite) TestCreateCoverageReportEmptyBody() {
	t := suite.T()
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), io.NopCloser(bytes.NewReader(nil)))
	require.NoError(t, err)

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
}

func (suite *CoverageReportSuite) TestListCoverageReports() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	createdBy := "user"
	expected := api.CoverageReportCollectionResponse{
		Data: []api.CoverageReportResponse{{UUID: "550e8400-e29b-41d4-a716-446655440000", Status: "completed"}},
	}
	suite.reg.CoverageReport.On("List", test.MockCtx(), orgID, createdBy, false,
		api.PaginationData{Limit: DefaultLimit, Offset: DefaultOffset, SortBy: DefaultSortBy}).
		Return(expected, int64(1), nil).Once()

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)

	var resp api.CoverageReportCollectionResponse
	assert.NoError(t, json.Unmarshal(body, &resp))
	assert.Equal(t, 1, len(resp.Data))
	assert.Equal(t, int64(1), resp.Meta.Count)
}

func (suite *CoverageReportSuite) TestListCoverageReportsNotAccessible() {
	t := suite.T()
	suite.fsMock.On("GetEntitledFeatures", mock.Anything, test_handler.MockOrgId).Return([]string{}, nil).Once()

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("%s/coverage_reports/", api.FullRootPath()), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, false)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, string(body), "Neither the user nor account is allowed")
}

func (suite *CoverageReportSuite) TestDeleteCoverageReport() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"

	suite.reg.CoverageReport.On("Delete", test.MockCtx(), orgID, "user", false, reportUUID).Return(nil).Once()

	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("%s/coverage_reports/%s", api.FullRootPath(), reportUUID), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, code)
}

func (suite *CoverageReportSuite) TestDeleteCoverageReportNotFound() {
	t := suite.T()
	orgID := test_handler.MockOrgId
	reportUUID := "00000000-0000-0000-0000-000000000099"

	suite.reg.CoverageReport.On("Delete", test.MockCtx(), orgID, "user", false, reportUUID).
		Return(&ce.DaoError{NotFound: true, Message: "not found"}).Once()

	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("%s/coverage_reports/%s", api.FullRootPath(), reportUUID), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, _, err := suite.serveCoverageReportRouter(req, true, true)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, code)
}

func (suite *CoverageReportSuite) TestDeleteCoverageReportNotAccessible() {
	t := suite.T()
	reportUUID := "550e8400-e29b-41d4-a716-446655440000"
	suite.fsMock.On("GetEntitledFeatures", mock.Anything, test_handler.MockOrgId).Return([]string{}, nil).Once()

	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("%s/coverage_reports/%s", api.FullRootPath(), reportUUID), nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))

	code, body, err := suite.serveCoverageReportRouter(req, true, false)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, string(body), "Neither the user nor account is allowed")
}
