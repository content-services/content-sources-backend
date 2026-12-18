package middleware_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type stubResolver struct {
	access rbac.LightwellAccess
	err    error
	calls  int
}

func (s *stubResolver) ResolveLightwellAccess(_ context.Context) (rbac.LightwellAccess, error) {
	s.calls++
	return s.access, s.err
}

const (
	lwPackagesPath = "/api/lightwell/v0.1/repositories"
	csReposPath    = "/api/content-sources/v1/repositories/"
)

type lightwellRbacEnv struct {
	kessel        bool
	lightwellRbac bool
	resolver      *stubResolver
	kesselClient  *rbac.MockClientWrapper
	rbacClient    *rbac.MockClientWrapper
}

// serveLightwell registers the Lightwell /repositories route with a packages rule and the
// content-sources /repositories/ route without one, then serves the request. The handler
// echoes the security levels stored in the request context, or "no-access".
func serveLightwell(t *testing.T, env lightwellRbacEnv, path string) *httptest.ResponseRecorder {
	features := config.Get().Features
	t.Cleanup(func() { config.Get().Features = features })
	config.Get().Features.Kessel = config.Feature{Enabled: env.kessel}
	config.Get().Features.LightwellRbac = config.Feature{Enabled: env.lightwellRbac}

	pm := rbac.NewPermissionsMap()
	pm.Add(http.MethodGet, "/repositories", rbac.ResourceRepositories, rbac.RbacVerbRead)
	rules := rbac.NewLightwellRules()
	rules.Add(rbac.NamespaceLightwell, http.MethodGet, "/repositories", rbac.LightwellPackagesAny)

	e := echo.New()
	e.Use(middleware.NewRbac(middleware.Rbac{
		PermissionsMap:    pm,
		LightwellRules:    rules,
		RbacClient:        env.rbacClient,
		KesselClient:      env.kesselClient,
		LightwellResolver: env.resolver,
	}))
	h := func(c echo.Context) error {
		access, ok := rbac.LightwellAccessFromContext(c.Request().Context())
		if !ok {
			return c.String(http.StatusOK, "no-access")
		}
		return c.String(http.StatusOK, strings.Join(access.SecurityLevels, ","))
	}
	e.GET(lwPackagesPath, h)
	e.GET(csReposPath, h)

	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(api.IdentityHeader, mockXRhUserIdentity(t, "12345", "user"))
	rw := httptest.NewRecorder()
	e.ServeHTTP(rw, req)
	return rw
}

func newEnv(t *testing.T, access rbac.LightwellAccess, err error) lightwellRbacEnv {
	return lightwellRbacEnv{
		kessel:        true,
		lightwellRbac: true,
		resolver:      &stubResolver{access: access, err: err},
		kesselClient:  rbac.NewMockClientWrapper(t),
		rbacClient:    rbac.NewMockClientWrapper(t),
	}
}

func access(perms ...rbac.LightwellPermission) rbac.LightwellAccess {
	granted := map[rbac.LightwellPermission]bool{}
	for _, p := range perms {
		granted[p] = true
	}
	return rbac.NewLightwellAccess(false, granted)
}

func TestLightwellRbacNewPermissionAllowedAndStoredInContext(t *testing.T) {
	env := newEnv(t, access(rbac.PermLightwellNovelRead), nil)
	rw := serveLightwell(t, env, lwPackagesPath)
	assert.Equal(t, http.StatusOK, rw.Code)
	assert.Equal(t, "predisclosure", rw.Body.String())
	assert.Equal(t, 1, env.resolver.calls)
}

func TestLightwellRbacLegacyAllowed(t *testing.T) {
	env := newEnv(t, rbac.NewLightwellAccess(true, nil), nil)
	rw := serveLightwell(t, env, lwPackagesPath)
	assert.Equal(t, http.StatusOK, rw.Code)
	assert.Equal(t, "validated,remediated,predisclosure", rw.Body.String())
}

func TestLightwellRbacNonMatchingPermissionDenied(t *testing.T) {
	env := newEnv(t, access(rbac.PermLightwellSubmissionRead), nil)
	rw := serveLightwell(t, env, lwPackagesPath)
	assert.Equal(t, http.StatusUnauthorized, rw.Code)
}

func TestLightwellRbacResolverErrorDenied(t *testing.T) {
	env := newEnv(t, rbac.NewLightwellAccess(true, nil), errors.New("kessel down"))
	rw := serveLightwell(t, env, lwPackagesPath)
	assert.Equal(t, http.StatusUnauthorized, rw.Code)
}

func TestLightwellRbacFeatureOffUsesLegacyCheck(t *testing.T) {
	env := newEnv(t, access(rbac.PermLightwellNovelRead), nil)
	env.lightwellRbac = false
	env.kesselClient.On("Allowed", mock.Anything, rbac.ResourceRepositories, rbac.RbacVerbRead).Return(false, nil)

	rw := serveLightwell(t, env, lwPackagesPath)
	assert.Equal(t, http.StatusUnauthorized, rw.Code)
	assert.Equal(t, 0, env.resolver.calls)
}

func TestLightwellRbacRbacV1UsesLegacyCheckOnly(t *testing.T) {
	env := newEnv(t, access(rbac.PermLightwellNovelRead), nil)
	env.kessel = false
	env.rbacClient.On("Allowed", mock.Anything, rbac.ResourceRepositories, rbac.RbacVerbRead).Return(true, nil)

	rw := serveLightwell(t, env, lwPackagesPath)
	require.Equal(t, http.StatusOK, rw.Code)
	assert.Equal(t, "no-access", rw.Body.String(), "RBAC v1 requests must not be filtered")
	assert.Equal(t, 0, env.resolver.calls)
}

func TestLightwellRbacContentSourcesRepositoriesNotAffected(t *testing.T) {
	env := newEnv(t, access(rbac.PermLightwellNovelRead), nil)
	env.kesselClient.On("Allowed", mock.Anything, rbac.ResourceRepositories, rbac.RbacVerbRead).Return(false, nil)

	rw := serveLightwell(t, env, csReposPath)
	assert.Equal(t, http.StatusUnauthorized, rw.Code, "generic /repositories/ only accepts the legacy permission")
	assert.Equal(t, 0, env.resolver.calls)
}

const lwSubmissionsPath = "/api/lightwell/v0.1/clearinghouse/submissions"

// serveExempt registers the Lightwell clearinghouse list route with a submission:read rule and an
// exemption that returns exempt, then serves the request.
func serveExempt(t *testing.T, env lightwellRbacEnv, exempt bool) *httptest.ResponseRecorder {
	features := config.Get().Features
	t.Cleanup(func() { config.Get().Features = features })
	config.Get().Features.Kessel = config.Feature{Enabled: env.kessel}
	config.Get().Features.LightwellRbac = config.Feature{Enabled: env.lightwellRbac}

	pm := rbac.NewPermissionsMap()
	pm.Add(http.MethodGet, "/clearinghouse/submissions", rbac.ResourceRepositories, rbac.RbacVerbRead)
	rules := rbac.NewLightwellRules()
	rules.Add(rbac.NamespaceLightwell, http.MethodGet, "/clearinghouse/submissions", rbac.LightwellSubmissionRead)
	exemptions := rbac.NewRbacExemptions()
	exemptions.Add(rbac.NamespaceLightwell, http.MethodGet, "/clearinghouse/submissions", func(context.Context) bool { return exempt })

	e := echo.New()
	e.Use(middleware.NewRbac(middleware.Rbac{
		PermissionsMap:    pm,
		LightwellRules:    rules,
		Exemptions:        exemptions,
		RbacClient:        env.rbacClient,
		KesselClient:      env.kesselClient,
		LightwellResolver: env.resolver,
	}))
	e.GET(lwSubmissionsPath, func(c echo.Context) error { return c.String(http.StatusOK, "ok") })

	req := httptest.NewRequest(http.MethodGet, lwSubmissionsPath, nil)
	req.Header.Set(api.IdentityHeader, mockXRhUserIdentity(t, "12345", "user"))
	rw := httptest.NewRecorder()
	e.ServeHTTP(rw, req)
	return rw
}

func TestExemptRouteSkipsPermissionChecksOnKessel(t *testing.T) {
	env := newEnv(t, rbac.NewLightwellAccess(false, nil), nil)
	rw := serveExempt(t, env, true)
	assert.Equal(t, http.StatusOK, rw.Code)
	assert.Equal(t, 0, env.resolver.calls, "exempt requests make no permission calls")
}

func TestExemptRouteSkipsPermissionChecksOnRbacV1(t *testing.T) {
	env := newEnv(t, rbac.NewLightwellAccess(false, nil), nil)
	env.kessel = false
	env.lightwellRbac = false
	rw := serveExempt(t, env, true)
	assert.Equal(t, http.StatusOK, rw.Code, "the exemption applies on every backend")
}

func TestNotExemptFallsBackToPermissionChecks(t *testing.T) {
	env := newEnv(t, access(rbac.PermLightwellSubmissionRead), nil)
	rw := serveExempt(t, env, false)
	assert.Equal(t, http.StatusOK, rw.Code)
	assert.Equal(t, 1, env.resolver.calls)

	env = newEnv(t, access(rbac.PermLightwellNovelRead), nil)
	rw = serveExempt(t, env, false)
	assert.Equal(t, http.StatusUnauthorized, rw.Code)

	env = newEnv(t, rbac.NewLightwellAccess(false, nil), nil)
	env.kessel = false
	env.rbacClient.On("Allowed", mock.Anything, rbac.ResourceRepositories, rbac.RbacVerbRead).Return(false, nil)
	rw = serveExempt(t, env, false)
	assert.Equal(t, http.StatusUnauthorized, rw.Code)
}
