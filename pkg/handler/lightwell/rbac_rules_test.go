package lightwell

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/terms_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sameRule(a, b rbac.LightwellRule) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

func TestLightwellRouteRules(t *testing.T) {
	e := echo.New()
	group := e.Group(LightwellAPIPath)
	daoReg := &dao.DaoRegistry{}
	var fsClient feature_service_client.FeatureServiceClient
	var tsClient terms_service_client.TermsServiceClient

	RegisterLightwellRepositoryRoutes(group, daoReg)
	RegisterLightwellPackageRoutes(group, daoReg, nil, nil, nil, &fsClient)
	RegisterLightwellAdvisoryRoutes(group, daoReg, &fsClient)
	RegisterLightwellRemediationRoutes(group, daoReg, &fsClient)
	RegisterLightwellTermsRoutes(group, &tsClient, &fsClient)
	RegisterClearinghouseRoutes(group, nil, nil)

	tests := []struct {
		method string
		path   string
		rule   rbac.LightwellRule
	}{
		{http.MethodGet, "/repositories", rbac.LightwellPackagesAny},
		{http.MethodGet, "/packages", rbac.LightwellPackagesAny},
		{http.MethodGet, "/package_versions", rbac.LightwellPackagesAny},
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
		{http.MethodGet, "/repositories/:uuid/javascript_packages/:scope/:name", rbac.LightwellPackagesAny},
		{http.MethodGet, "/advisories", rbac.LightwellPackagesAny},
		{http.MethodGet, "/remediations", rbac.LightwellPackagesAny},
		{http.MethodGet, "/terms/required", rbac.LightwellAny},

		{http.MethodPost, "/clearinghouse/submissions/create", rbac.LightwellSubmissionUpload},
		{http.MethodPost, "/clearinghouse/submissions/create/csv", rbac.LightwellSubmissionUpload},
		{http.MethodPost, "/clearinghouse/submissions/:uuid/files", rbac.LightwellSubmissionUpload},
		{http.MethodDelete, "/clearinghouse/submissions/:uuid/files/:filename", rbac.LightwellSubmissionUpload},
		{http.MethodPost, "/clearinghouse/submissions/:uuid/submit", rbac.LightwellSubmissionUpload},
		{http.MethodDelete, "/clearinghouse/submissions/:uuid", rbac.LightwellSubmissionUpload},

		{http.MethodGet, "/clearinghouse/submissions", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/clearinghouse/submissions/:uuid", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/clearinghouse/submissions/:uuid/packages", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/clearinghouse/submissions/:uuid/submission", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/clearinghouse/submissions/:uuid/archive", rbac.LightwellSubmissionRead},
		{http.MethodGet, "/clearinghouse/submissions/:uuid/files/:filename", rbac.LightwellSubmissionRead},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rule, ok := rbac.LightwellPermissions.Rule(rbac.NamespaceLightwell, tt.method, tt.path)
			require.True(t, ok, "route has no lightwell rule")
			assert.True(t, sameRule(tt.rule, rule))
		})
	}

	// Used by STAMS; which permission it should accept is an open question, so it stays legacy-only.
	_, ok := rbac.LightwellPermissions.Rule(rbac.NamespaceLightwell, http.MethodPost, "/clearinghouse/submissions/:uuid/process")
	assert.False(t, ok, "process route must keep the legacy permission only")

	// Every registered Lightwell route except process must have a rule.
	for _, r := range e.Routes() {
		path := strings.TrimPrefix(r.Path, LightwellAPIPath)
		if strings.HasSuffix(path, "/process") {
			continue
		}
		_, ok := rbac.LightwellPermissions.Rule(rbac.NamespaceLightwell, r.Method, path)
		assert.True(t, ok, "%s %s has no lightwell rule", r.Method, r.Path)
	}
}

func TestClearinghouseRbacExemptions(t *testing.T) {
	saved := config.Get().Clients.Lightwell.ClearinghouseMapping
	t.Cleanup(func() { config.Get().Clients.Lightwell.ClearinghouseMapping = saved })
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(
		`{"CID-1":["org"]}`,
		`{"CID-1":["stams-user"]}`,
	)

	RegisterClearinghouseRoutes(echo.New().Group(LightwellAPIPath), nil, nil)

	ctxFor := func(username string) context.Context {
		return identity.WithIdentity(context.Background(), identity.XRHID{Identity: identity.Identity{
			OrgID: "other-org", Internal: identity.Internal{OrgID: "other-org"}, User: &identity.User{Username: username},
		}})
	}
	mapped, unmapped := ctxFor("stams-user"), ctxFor("customer")
	exempt := func(ctx context.Context, method, path string) bool {
		return rbac.ServiceExemptions.Exempt(ctx, rbac.NamespaceLightwell, method, path)
	}

	process := "/clearinghouse/submissions/:uuid/process"
	assert.True(t, exempt(mapped, http.MethodPost, process))
	assert.True(t, exempt(unmapped, http.MethodPost, process), "process needs no permission; the handler enforces the mapping")

	reads := []string{
		"/clearinghouse/submissions",
		"/clearinghouse/submissions/:uuid",
		"/clearinghouse/submissions/:uuid/packages",
		"/clearinghouse/submissions/:uuid/submission",
		"/clearinghouse/submissions/:uuid/archive",
		"/clearinghouse/submissions/:uuid/files/:filename",
	}
	for _, path := range reads {
		assert.True(t, exempt(mapped, http.MethodGet, path), "mapped user needs no permission for %s", path)
		assert.False(t, exempt(unmapped, http.MethodGet, path), "unmapped user still needs submission:read for %s", path)
	}

	writes := []struct{ method, path string }{
		{http.MethodPost, "/clearinghouse/submissions/create"},
		{http.MethodPost, "/clearinghouse/submissions/create/csv"},
		{http.MethodPost, "/clearinghouse/submissions/:uuid/files"},
		{http.MethodDelete, "/clearinghouse/submissions/:uuid/files/:filename"},
		{http.MethodPost, "/clearinghouse/submissions/:uuid/submit"},
		{http.MethodDelete, "/clearinghouse/submissions/:uuid"},
	}
	for _, w := range writes {
		assert.False(t, exempt(mapped, w.method, w.path), "writes are never exempt: %s %s", w.method, w.path)
	}
}
