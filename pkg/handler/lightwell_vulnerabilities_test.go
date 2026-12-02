package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/test"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type LightwellVulnerabilitiesSuite struct {
	suite.Suite
	reg *dao.MockDaoRegistry
}

func TestLightwellVulnerabilitiesSuite(t *testing.T) {
	suite.Run(t, new(LightwellVulnerabilitiesSuite))
}

func (suite *LightwellVulnerabilitiesSuite) SetupTest() {
	suite.reg = dao.GetMockDaoRegistry(suite.T())
}

func (suite *LightwellVulnerabilitiesSuite) serveRouter(req *http.Request) (int, []byte, error) {
	return suite.serveMapped(req, []string{"demo-customer-1", "demo-customer-2"})
}

func (suite *LightwellVulnerabilitiesSuite) serveRouterWithAccess(req *http.Request, enabled bool, authorized bool) (int, []byte, error) {
	var cids []string
	if enabled && authorized {
		cids = []string{"demo-customer-1", "demo-customer-2"}
	}
	return suite.serveMapped(req, cids)
}

func (suite *LightwellVulnerabilitiesSuite) serveMapped(req *http.Request, cids []string) (int, []byte, error) {
	router := echo.New()
	router.Use(middleware.WrapMiddlewareWithSkipper(identity.EnforceIdentity, middleware.SkipMiddleware))
	router.HTTPErrorHandler = config.CustomHTTPErrorHandler
	pathPrefix := router.Group(api.FullRootPath())

	saved := config.Get().Clients.Lightwell.ClearinghouseMapping
	defer func() {
		config.Get().Clients.Lightwell.ClearinghouseMapping = saved
	}()

	users := `{}`
	if len(cids) > 0 {
		mapping := make(map[string][]string, len(cids))
		for _, cid := range cids {
			mapping[cid] = []string{"user"}
		}
		encoded, err := json.Marshal(mapping)
		if err != nil {
			return 0, nil, err
		}
		users = string(encoded)
	}
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(`{}`, users)

	RegisterLightwellVulnerabilityRoutes(pathPrefix, suite.reg.ToDaoRegistry())

	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)

	response := rr.Result()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func (suite *LightwellVulnerabilitiesSuite) newGet(path string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(suite.T()))
	return req
}

func (suite *LightwellVulnerabilitiesSuite) TestBeaconStatus() {
	processedAt := time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC)
	suite.reg.LightwellVulnerability.On("LastProcessedAt", test.MockCtx()).Return(&processedAt, nil)

	path := fmt.Sprintf("%s/lightwell/beacon/status/", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellBeaconStatusResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	suite.Require().NotNil(resp.LastProcessedAt)
	assert.True(suite.T(), processedAt.Equal(resp.LastProcessedAt.UTC()))
}

func (suite *LightwellVulnerabilitiesSuite) TestBeaconStatusEmpty() {
	suite.reg.LightwellVulnerability.On("LastProcessedAt", test.MockCtx()).Return((*time.Time)(nil), nil)

	path := fmt.Sprintf("%s/lightwell/beacon/status/", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)
	assert.NotContains(suite.T(), string(body), "last_processed_at")
}

func (suite *LightwellVulnerabilitiesSuite) TestBeaconStatusNotAccessible() {
	path := fmt.Sprintf("%s/lightwell/beacon/status/", api.FullRootPath())
	code, body, err := suite.serveRouterWithAccess(suite.newGet(path), true, false)
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
	assert.Contains(suite.T(), string(body), "Neither the user nor account is allowed")
}

func (suite *LightwellVulnerabilitiesSuite) TestBeaconStatusDaoError() {
	suite.reg.LightwellVulnerability.On("LastProcessedAt", test.MockCtx()).Return((*time.Time)(nil), &ce.DaoError{Message: "db down"})

	path := fmt.Sprintf("%s/lightwell/beacon/status/", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusInternalServerError, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListCustomerIds() {
	expected := []string{"demo-customer-1", "demo-customer-2"}
	suite.reg.LightwellVulnerability.On("ListCustomerIds", test.MockCtx()).Return(expected, nil)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/customers/", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellCustomerIdsResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Equal(suite.T(), expected, resp.Data)
}

func (suite *LightwellVulnerabilitiesSuite) TestListCustomerIdsScopedToMappedCIDs() {
	suite.reg.LightwellVulnerability.On("ListCustomerIds", test.MockCtx()).Return([]string{"demo-customer-1", "demo-customer-2"}, nil)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/customers/", api.FullRootPath())
	code, body, err := suite.serveMapped(suite.newGet(path), []string{"demo-customer-2"})
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellCustomerIdsResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Equal(suite.T(), []string{"demo-customer-2"}, resp.Data)
}

func (suite *LightwellVulnerabilitiesSuite) TestListCustomerIdsNotAccessible() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/customers/", api.FullRootPath())
	code, body, err := suite.serveRouterWithAccess(suite.newGet(path), true, false)
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
	assert.Contains(suite.T(), string(body), "Neither the user nor account is allowed")
}

func (suite *LightwellVulnerabilitiesSuite) TestListLtwlsuptTicketIds() {
	expected := []string{"demo-tk-1", "demo-tk-2"}
	suite.reg.LightwellVulnerability.On("ListLtwlsuptTicketIds", test.MockCtx(), "demo-customer-1").Return(expected, nil)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/?customer_id=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellLtwlsuptTicketIdsResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Equal(suite.T(), expected, resp.Data)
}

func (suite *LightwellVulnerabilitiesSuite) TestListLtwlsuptTicketIdsNotAccessible() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/?customer_id=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouterWithAccess(suite.newGet(path), true, false)
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
	assert.Contains(suite.T(), string(body), "Neither the user nor account is allowed")
}

func (suite *LightwellVulnerabilitiesSuite) TestListLtwlsuptTicketIdsRequiresCustomerID() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListLtwlsuptTicketIdsWhitespaceCustomerID() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/?customer_id=%%20%%20", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListLtwlsuptTicketIdsEmpty() {
	suite.reg.LightwellVulnerability.On("ListLtwlsuptTicketIds", test.MockCtx(), "demo-customer-1").Return([]string{}, nil)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/?customer_id=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellLtwlsuptTicketIdsResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Empty(suite.T(), resp.Data)
}

func (suite *LightwellVulnerabilitiesSuite) TestListRequiresCustomerID() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListNotAccessible() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouterWithAccess(suite.newGet(path), true, false)
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
	assert.Contains(suite.T(), string(body), "Neither the user nor account is allowed")
}

func (suite *LightwellVulnerabilitiesSuite) TestListSearchOneChar() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&search=a", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListWithFiltersAndDuplicateOf() {
	dupOf := "LWL-2026-4027"
	jsEcosystem := "javascript"
	search := "log4j"
	now := time.Date(2026, 8, 18, 0, 0, 0, 0, time.UTC)
	rows := []api.LightwellVulnerabilityResponse{{
		UUID:              "00000000-0000-4000-8000-000000000020",
		VulnerabilityID:   "LWL-2026-4108",
		ComponentName:     "ua-parser-js",
		Package:           "ua-parser-js",
		ComponentVersion:  "0.7.33",
		Severity:          "Moderate",
		Status:            "Validation",
		Ecosystem:         &jsEcosystem,
		Complexity:        "Standard",
		SubmittedDate:     now,
		LastUpdated:       now,
		AgeDays:           19,
		Duplicate:         true,
		DuplicateOf:       &dupOf,
		LtwlsuptTicketIDs: []string{"demo-tk-3"},
		PublishedVersions: []string{"0.7.33.build-00001"},
	}}
	aggregates := dao.LightwellVulnerabilityAggregates{
		TotalCount:    1,
		CriticalCount: 0,
		EmbargoCount:  0,
	}
	stageCounts := []dao.LightwellVulnerabilityStageCount{{Stage: "Validation", Count: 1}}

	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID:        "demo-customer-1",
		Severities:        []string{"Moderate", "Critical"},
		Stages:            []string{"Validation"},
		Complexities:      []string{"Standard"},
		LtwlsuptTicketIDs: []string{"demo-tk-3"},
		Flags:             []string{"duplicate"},
		Search:            &search,
		Limit:             100,
		Offset:            0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(rows, aggregates, stageCounts, int64(1), nil)

	q := url.Values{}
	q.Set("customer_id", "demo-customer-1")
	q.Set("severity", "Moderate,Critical")
	q.Set("status", "Validation")
	q.Set("complexity", "Standard")
	q.Set("ltwlsupt_ticket_id", "demo-tk-3")
	q.Set("flag", "duplicate")
	q.Set("search", "log4j")
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?%s", api.FullRootPath(), q.Encode())

	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellVulnerabilityCollectionResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Len(suite.T(), resp.Data, 1)
	assert.Equal(suite.T(), "LWL-2026-4108", resp.Data[0].VulnerabilityID)
	assert.Equal(suite.T(), "00000000-0000-4000-8000-000000000020", resp.Data[0].UUID)
	assert.Contains(suite.T(), string(body), `"uuid":"00000000-0000-4000-8000-000000000020"`)
	assert.NotContains(suite.T(), string(body), `"id":`)
	assert.Equal(suite.T(), []string{"demo-tk-3"}, resp.Data[0].LtwlsuptTicketIDs)
	assert.Contains(suite.T(), string(body), `"ltwlsupt_ticket_ids":["demo-tk-3"]`)
	assert.Equal(suite.T(), []string{"0.7.33.build-00001"}, resp.Data[0].PublishedVersions)
	assert.Contains(suite.T(), string(body), `"published_versions":["0.7.33.build-00001"]`)
	assert.NotContains(suite.T(), string(body), `"blocked"`)
	assert.NotContains(suite.T(), string(body), `"stage"`)
	assert.Contains(suite.T(), string(body), `"status":"Validation"`)
	assert.NotContains(suite.T(), string(body), `"language"`)
	assert.Contains(suite.T(), string(body), `"ecosystem":"javascript"`)
	require := assert.New(suite.T())
	require.NotNil(resp.Data[0].DuplicateOf)
	assert.Equal(suite.T(), "LWL-2026-4027", *resp.Data[0].DuplicateOf)
	assert.Equal(suite.T(), int64(1), resp.Meta.Count)
	assert.Equal(suite.T(), int64(0), resp.Meta.CriticalCount)
	assert.Equal(suite.T(), int64(1), resp.Meta.StatusCounts["Validation"])
}

func (suite *LightwellVulnerabilitiesSuite) TestListIncludesClosedResolutionReason() {
	reason := "The package's license is not in the list of software licenses Lightwell will ship."
	now := time.Date(2026, 8, 18, 0, 0, 0, 0, time.UTC)
	rows := []api.LightwellVulnerabilityResponse{{
		UUID:              "00000000-0000-4000-8000-000000000021",
		VulnerabilityID:   "LWL-2026-4501",
		ComponentName:     "lodash",
		Package:           "lodash",
		ComponentVersion:  "4.17.20",
		Severity:          "Moderate",
		Status:            "Unremediated",
		ResolutionReason:  &reason,
		Complexity:        "Standard",
		SubmittedDate:     now,
		LastUpdated:       now,
		LtwlsuptTicketIDs: []string{},
		PublishedVersions: []string{},
	}}
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Stages:     []string{"Unremediated"},
		Limit:      100,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		rows,
		dao.LightwellVulnerabilityAggregates{TotalCount: 1},
		[]dao.LightwellVulnerabilityStageCount{{Stage: "Unremediated", Count: 1}},
		int64(1),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&status=Unremediated", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellVulnerabilityCollectionResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	require.Len(suite.T(), resp.Data, 1)
	assert.Equal(suite.T(), "Unremediated", resp.Data[0].Status)
	require.NotNil(suite.T(), resp.Data[0].ResolutionReason)
	assert.Equal(suite.T(), reason, *resp.Data[0].ResolutionReason)
	assert.Contains(suite.T(), string(body), `"resolution_reason":"The package's license is not in the list of software licenses Lightwell will ship."`)
	assert.Equal(suite.T(), int64(1), resp.Meta.StatusCounts["Unremediated"])
}

func (suite *LightwellVulnerabilitiesSuite) TestListIncludesOnHoldReasons() {
	now := time.Date(2026, 8, 18, 0, 0, 0, 0, time.UTC)
	reasons := []string{"Source code unavailable", "Waiting on related engineering work"}
	rows := []api.LightwellVulnerabilityResponse{
		{
			UUID:              "00000000-0000-4000-8000-000000000031",
			VulnerabilityID:   "LWL-2026-4601",
			ComponentName:     "lodash",
			Package:           "lodash",
			ComponentVersion:  "4.17.20",
			Severity:          "Moderate",
			Status:            "On Hold",
			OnHoldReasons:     reasons,
			Complexity:        "Standard",
			SubmittedDate:     now,
			LastUpdated:       now,
			LtwlsuptTicketIDs: []string{},
			PublishedVersions: []string{},
		},
		{
			UUID:              "00000000-0000-4000-8000-000000000032",
			VulnerabilityID:   "LWL-2026-4602",
			ComponentName:     "express",
			Package:           "express",
			ComponentVersion:  "4.18.0",
			Severity:          "Moderate",
			Status:            "On Hold",
			Complexity:        "Standard",
			SubmittedDate:     now,
			LastUpdated:       now,
			LtwlsuptTicketIDs: []string{},
			PublishedVersions: []string{},
		},
	}
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Limit:      100,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		rows,
		dao.LightwellVulnerabilityAggregates{TotalCount: 2},
		[]dao.LightwellVulnerabilityStageCount{{Stage: "On Hold", Count: 2}},
		int64(2),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellVulnerabilityCollectionResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	require.Len(suite.T(), resp.Data, 2)
	assert.Equal(suite.T(), reasons, resp.Data[0].OnHoldReasons)
	assert.Empty(suite.T(), resp.Data[1].OnHoldReasons)
	assert.Contains(suite.T(), string(body), `"on_hold_reasons":["Source code unavailable","Waiting on related engineering work"]`)
	// The field is omitted for a row with no reasons, so it appears exactly once.
	assert.Equal(suite.T(), 1, strings.Count(string(body), `"on_hold_reasons"`))
}

func (suite *LightwellVulnerabilitiesSuite) TestListEmptyPublishedVersionsSerializesAsArray() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{{
			VulnerabilityID:   "LWL-2026-4401",
			PublishedVersions: []string{},
		}},
		dao.LightwellVulnerabilityAggregates{TotalCount: 1},
		[]dao.LightwellVulnerabilityStageCount{{Stage: "Submitted", Count: 1}},
		int64(1),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellVulnerabilityCollectionResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Len(suite.T(), resp.Data, 1)
	assert.Equal(suite.T(), []string{}, resp.Data[0].PublishedVersions)
	assert.Contains(suite.T(), string(body), `"published_versions":[]`)
	assert.NotContains(suite.T(), string(body), `"published_versions":null`)
}

func (suite *LightwellVulnerabilitiesSuite) TestListUnknownFiltersEmpty() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Severities: []string{"NonexistentSeverity"},
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&severity=NonexistentSeverity", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellVulnerabilityCollectionResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Empty(suite.T(), resp.Data)
	assert.Equal(suite.T(), int64(0), resp.Meta.Count)
}

func (suite *LightwellVulnerabilitiesSuite) TestListFlagEmbargo() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Flags:      []string{"embargo"},
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{{VulnerabilityID: "LWL-2026-4401", Embargo: true}},
		dao.LightwellVulnerabilityAggregates{TotalCount: 1, EmbargoCount: 1},
		[]dao.LightwellVulnerabilityStageCount{{Stage: "Submitted", Count: 1}},
		int64(1),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&flag=embargo", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellVulnerabilityCollectionResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Len(suite.T(), resp.Data, 1)
	assert.True(suite.T(), resp.Data[0].Embargo)
	assert.Equal(suite.T(), int64(1), resp.Meta.EmbargoCount)
}

func (suite *LightwellVulnerabilitiesSuite) TestListWhitespaceCustomerID() {
	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=%%20%%20", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListSearchTwoChars() {
	search := "ab"
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Search:     &search,
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&search=ab", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListCSVSpacesAndEmptyValues() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Severities: []string{"Moderate", "Critical"},
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&severity=Moderate,%%20Critical", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListEmptyCSVIgnored() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&severity=,", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListFlagsCSVForwarded() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Flags:      []string{"embargo", "duplicate"},
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&flag=embargo,duplicate", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListInvalidFlagForwardsToDao() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Flags:      []string{"bogus"},
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&flag=bogus", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListPaginationForwarded() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Limit:      200,
		Offset:     10,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		nil,
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&limit=500&offset=10", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListDaoError() {
	opts := dao.ListLightwellVulnerabilitiesOptions{
		CustomerID: "demo-customer-1",
		Limit:      100,
		Offset:     0,
	}
	suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
		[]api.LightwellVulnerabilityResponse{},
		dao.LightwellVulnerabilityAggregates{},
		[]dao.LightwellVulnerabilityStageCount{},
		int64(0),
		&ce.DaoError{Message: "db down"},
	)

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusInternalServerError, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListSortByForwarded() {
	cases := map[string]struct{ field, direction string }{
		"last_updated:desc":     {"last_updated", "desc"},
		"last_updated:asc":      {"last_updated", "asc"},
		"submitted_date:desc":   {"submitted_date", "desc"},
		"submitted_date:asc":    {"submitted_date", "asc"},
		"cvss:desc":             {"cvss", "desc"},
		"cvss:asc":              {"cvss", "asc"},
		"severity:desc":         {"severity", "desc"},
		"severity:asc":          {"severity", "asc"},
		"status:desc":           {"status", "desc"},
		"status:asc":            {"status", "asc"},
		"vulnerability_id:desc": {"vulnerability_id", "desc"},
		"vulnerability_id:asc":  {"vulnerability_id", "asc"},
	}
	for sortBy, want := range cases {
		suite.Run(sortBy, func() {
			suite.reg = dao.GetMockDaoRegistry(suite.T())
			opts := dao.ListLightwellVulnerabilitiesOptions{CustomerID: "demo-customer-1", SortField: want.field, SortDirection: want.direction, Limit: 100}
			suite.reg.LightwellVulnerability.On("List", test.MockCtx(), opts).Return(
				[]api.LightwellVulnerabilityResponse{}, dao.LightwellVulnerabilityAggregates{}, []dao.LightwellVulnerabilityStageCount{}, int64(0), nil,
			)

			path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&sort_by=%s", api.FullRootPath(), sortBy)
			code, _, err := suite.serveRouter(suite.newGet(path))
			assert.NoError(suite.T(), err)
			assert.Equal(suite.T(), http.StatusOK, code)
		})
	}
}

func (suite *LightwellVulnerabilitiesSuite) TestListInvalidSortBy() {
	for _, sortBy := range []string{"title:asc", "severity:high", "stage:asc", "last_updated:sideways", "last_updated", "submitted_date", "cvss:up", "vulnerability:asc"} {
		suite.Run(sortBy, func() {
			path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/?customer_id=demo-customer-1&sort_by=%s", api.FullRootPath(), sortBy)
			code, _, err := suite.serveRouter(suite.newGet(path))
			assert.NoError(suite.T(), err)
			assert.Equal(suite.T(), http.StatusBadRequest, code)
		})
	}
}

func (suite *LightwellVulnerabilitiesSuite) TestListCustomerIdsDaoError() {
	suite.reg.LightwellVulnerability.On("ListCustomerIds", test.MockCtx()).Return(nil, &ce.DaoError{Message: "db down"})

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/customers/", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusInternalServerError, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestListLtwlsuptTicketIdsDaoError() {
	suite.reg.LightwellVulnerability.On("ListLtwlsuptTicketIds", test.MockCtx(), "demo-customer-1").Return(nil, &ce.DaoError{Message: "db down"})

	path := fmt.Sprintf("%s/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/?customer_id=demo-customer-1", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusInternalServerError, code)
}

func (suite *LightwellVulnerabilitiesSuite) TestBeaconPackageRoutesHideOtherCustomers() {
	for _, path := range []string{
		"/lightwell/beacon/packages/?customer_id=unmapped",
		"/lightwell/beacon/packages/vulnerabilities/?customer_id=unmapped&component_name=example&component_version=",
	} {
		status, body, err := suite.serveRouter(suite.newGet(api.FullRootPath() + path))
		suite.Require().NoError(err)
		suite.Require().Equal(http.StatusOK, status)
		var response struct {
			Data []json.RawMessage    `json:"data"`
			Meta api.ResponseMetadata `json:"meta"`
		}
		suite.Require().NoError(json.Unmarshal(body, &response))
		suite.NotNil(response.Data)
		suite.Empty(response.Data)
		suite.Zero(response.Meta.Count)
	}
}

func (suite *LightwellVulnerabilitiesSuite) TestBeaconPackageDetailPaginationPreservesIdentity() {
	query := url.Values{
		"customer_id": {"demo-customer-1"}, "component_name": {"@scope/pkg&name"},
		"component_version": {"1.2+rhlw.1"}, "ecosystem": {"javascript"}, "limit": {"1"}, "status": {"Published"},
	}
	suite.reg.LightwellVulnerability.On("ListBeaconPackageVulnerabilities",
		mock.Anything, mock.MatchedBy(func(opts dao.ListLightwellVulnerabilitiesOptions) bool {
			return opts.CustomerID == "demo-customer-1" && opts.Limit == 1 && len(opts.Stages) == 0
		}), dao.BeaconPackageKey{Ecosystem: "javascript", ComponentName: "@scope/pkg&name", ComponentVersion: "1.2+rhlw.1"},
	).Return(api.LightwellBeaconPackageVulnerabilityCollection{}, int64(2), nil).Once()

	status, body, err := suite.serveRouter(suite.newGet(api.FullRootPath() + "/lightwell/beacon/packages/vulnerabilities/?" + query.Encode()))
	suite.Require().NoError(err)
	suite.Require().Equal(http.StatusOK, status)
	var response api.LightwellBeaconPackageVulnerabilityCollection
	suite.Require().NoError(json.Unmarshal(body, &response))
	next, err := url.Parse(response.Links.Next)
	suite.Require().NoError(err)
	query.Set("offset", "1")
	suite.Equal(query, next.Query())
}

func (suite *LightwellVulnerabilitiesSuite) TestGlobalStatistics() {
	expected := api.LightwellBeaconGlobalStatisticsResponse{
		TotalVulnerabilities: []api.LightwellBeaconTotalVulnerabilityMonth{
			{Month: 11, GlobalCount: 4, CIDCount: 1},
			{Month: 12, GlobalCount: 9, CIDCount: 2},
		},
		SharedVulnerabilities: []api.LightwellBeaconGlobalStatisticsMonth{{Month: 12, CIDCount: 3}},
		SharedPackages:        []api.LightwellBeaconGlobalStatisticsMonth{{Month: 12, CIDCount: 2}},
	}
	suite.reg.LightwellVulnerability.On("GlobalStatistics", test.MockCtx(), "demo-customer-1").Return(expected, nil)

	path := fmt.Sprintf("%s/lightwell/beacon/global_statistics/?cid=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellBeaconGlobalStatisticsResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.Equal(suite.T(), expected, resp)
}

func (suite *LightwellVulnerabilitiesSuite) TestGlobalStatisticsRequiresCID() {
	path := fmt.Sprintf("%s/lightwell/beacon/global_statistics/", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
	assert.Contains(suite.T(), string(body), "cid is required")
}

func (suite *LightwellVulnerabilitiesSuite) TestGlobalStatisticsWhitespaceCID() {
	path := fmt.Sprintf("%s/lightwell/beacon/global_statistics/?cid=%%20%%20", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
	assert.Contains(suite.T(), string(body), "cid is required")
}

func (suite *LightwellVulnerabilitiesSuite) TestGlobalStatisticsHidesUnmappedCID() {
	path := fmt.Sprintf("%s/lightwell/beacon/global_statistics/?cid=CID-99999", api.FullRootPath())
	code, body, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusOK, code)

	var resp api.LightwellBeaconGlobalStatisticsResponse
	assert.NoError(suite.T(), json.Unmarshal(body, &resp))
	assert.NotNil(suite.T(), resp.TotalVulnerabilities)
	assert.Empty(suite.T(), resp.TotalVulnerabilities)
	assert.NotNil(suite.T(), resp.SharedVulnerabilities)
	assert.Empty(suite.T(), resp.SharedVulnerabilities)
	assert.NotNil(suite.T(), resp.SharedPackages)
	assert.Empty(suite.T(), resp.SharedPackages)
}

func (suite *LightwellVulnerabilitiesSuite) TestGlobalStatisticsNotAccessible() {
	path := fmt.Sprintf("%s/lightwell/beacon/global_statistics/?cid=demo-customer-1", api.FullRootPath())
	code, body, err := suite.serveRouterWithAccess(suite.newGet(path), true, false)
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusBadRequest, code)
	assert.Contains(suite.T(), string(body), "Neither the user nor account is allowed")
}

func (suite *LightwellVulnerabilitiesSuite) TestGlobalStatisticsDaoError() {
	suite.reg.LightwellVulnerability.On("GlobalStatistics", test.MockCtx(), "demo-customer-1").Return(api.LightwellBeaconGlobalStatisticsResponse{}, &ce.DaoError{Message: "db down"})

	path := fmt.Sprintf("%s/lightwell/beacon/global_statistics/?cid=demo-customer-1", api.FullRootPath())
	code, _, err := suite.serveRouter(suite.newGet(path))
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), http.StatusInternalServerError, code)
}
