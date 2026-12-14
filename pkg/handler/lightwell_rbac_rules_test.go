package handler

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/terms_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/content-services/content-sources-backend/pkg/tasks/client"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContentSourcesLightwellRouteRules(t *testing.T) {
	group := echo.New().Group(api.FullRootPath())
	daoReg := &dao.DaoRegistry{}
	var fsClient feature_service_client.FeatureServiceClient
	var tsClient terms_service_client.TermsServiceClient
	var taskClient client.TaskClient

	RegisterLightwellPackageRoutes(group, daoReg, nil, nil, &fsClient)
	RegisterLightwellAdvisoryRoutes(group, daoReg, &fsClient)
	RegisterLightwellTermsRoutes(group, &tsClient, &fsClient)
	RegisterLightwellVulnerabilityRoutes(group, daoReg)
	RegisterCoverageReportRoutes(group, daoReg, &taskClient, nil, &fsClient)
	RegisterPackageRoutes(group, daoReg, nil, nil, nil)

	tests := []struct {
		method string
		path   string
		rule   rbac.LightwellRule
	}{
		{http.MethodGet, "/lightwell/packages", rbac.LightwellPackagesAny},
		{http.MethodGet, "/lightwell/package_versions", rbac.LightwellPackagesAny},
		{http.MethodGet, "/lightwell/advisories", rbac.LightwellPackagesAny},
		{http.MethodGet, "/lightwell/terms/required", rbac.LightwellAny},
		{http.MethodGet, "/lightwell/beacon/status/", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/lightwell/beacon/vulnerabilities/customers/", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/lightwell/beacon/vulnerabilities/", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/lightwell/beacon/packages/", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/lightwell/beacon/packages/vulnerabilities/", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/lightwell/beacon/global_statistics/", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/repositories/:uuid/packages", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/java_packages/:group/:name", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/java_packages/:group/:name/:version", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/java_packages/:group/:name/:version/files", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/java_packages/:group/:name/:version/files/:filename", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/python_packages/:name/:version", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/python_packages/:name/:version/files", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/python_packages/:name/:version/files/:filename", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/python_packages/:name", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/javascript_packages/:scope/:name/:version", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/javascript_packages/:scope/:name/:version/files", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/javascript_packages/:scope/:name/:version/files/:filename", rbac.LightwellPackagesAny},
		{http.MethodGet, "/repositories/:uuid/javascript_packages/:scope/:name", rbac.LightwellPackagesAny},
		{http.MethodPost, "/coverage_reports/", rbac.LightwellLens},
		{http.MethodGet, "/coverage_reports/:uuid", rbac.LightwellLens},
		{http.MethodGet, "/coverage_reports/:uuid/packages", rbac.LightwellLens},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rule, ok := rbac.LightwellPermissions.Rule(rbac.NamespaceContentSources, tt.method, tt.path)
			require.True(t, ok, "route has no lightwell rule")
			assert.Equal(t, reflect.ValueOf(tt.rule).Pointer(), reflect.ValueOf(rule).Pointer())
		})
	}

	_, ok := rbac.LightwellPermissions.Rule(rbac.NamespaceContentSources, http.MethodGet, "/repositories/")
	assert.False(t, ok, "the generic repositories endpoint only accepts the legacy permission")
}

func TestBeaconRbacExemptions(t *testing.T) {
	saved := config.Get().Clients.Lightwell.ClearinghouseMapping
	t.Cleanup(func() { config.Get().Clients.Lightwell.ClearinghouseMapping = saved })
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(
		`{"CID-1":["org"]}`,
		`{"CID-1":["stams-user"]}`,
	)

	RegisterLightwellVulnerabilityRoutes(echo.New().Group(api.FullRootPath()), &dao.DaoRegistry{})

	ctxFor := func(username string) context.Context {
		return identity.WithIdentity(context.Background(), identity.XRHID{Identity: identity.Identity{
			OrgID: "other-org", Internal: identity.Internal{OrgID: "other-org"}, User: &identity.User{Username: username},
		}})
	}
	mapped, unmapped := ctxFor("stams-user"), ctxFor("customer")

	for _, path := range []string{
		"/lightwell/beacon/status/",
		"/lightwell/beacon/vulnerabilities/customers/",
		"/lightwell/beacon/vulnerabilities/ltwlsupt-ticket-ids/",
		"/lightwell/beacon/vulnerabilities/",
		"/lightwell/beacon/packages/",
		"/lightwell/beacon/packages/vulnerabilities/",
		"/lightwell/beacon/global_statistics/",
	} {
		assert.True(t, rbac.ServiceExemptions.Exempt(mapped, rbac.NamespaceContentSources, http.MethodGet, path),
			"mapped user needs no permission for %s", path)
		assert.False(t, rbac.ServiceExemptions.Exempt(unmapped, rbac.NamespaceContentSources, http.MethodGet, path),
			"unmapped user still needs submission:read for %s", path)
		assert.False(t, rbac.ServiceExemptions.Exempt(mapped, rbac.NamespaceLightwell, http.MethodGet, path),
			"exemption must not leak into the lightwell namespace for %s", path)
	}
}
