package middleware

import (
	"strings"

	"github.com/content-services/content-sources-backend/pkg/config"
	path_util "github.com/content-services/content-sources-backend/pkg/handler/utils"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/labstack/echo/v4"
	echo_middleware "github.com/labstack/echo/v4/middleware"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/rs/zerolog"
)

// This middleware will add rbac feature to the service

// https://echo.labstack.com/cookbook/middleware/
// https://github.com/labstack/echo/tree/master/middleware

const (
	xrhidHeader = "X-Rh-Identity"
)

type Rbac struct {
	BaseUrl        string
	Skipper        echo_middleware.Skipper
	RbacClient     rbac.ClientWrapper
	KesselClient   rbac.ClientWrapper
	PermissionsMap *rbac.PermissionsMap
	// LightwellRules and LightwellResolver let Lightwell routes accept lightwell:* permissions.
	// They are only used on the Kessel path when the lightwell_rbac feature is accessible.
	LightwellRules    *rbac.LightwellRules
	LightwellResolver rbac.LightwellAccessResolver
	// Exemptions lets routes skip permission checks when access is controlled elsewhere.
	// They apply on every backend.
	Exemptions *rbac.RbacExemptions
}

func NewRbac(rbacConfig Rbac) echo.MiddlewareFunc {
	if rbacConfig.PermissionsMap == nil {
		panic("PermissionsMap cannot be nil")
	}
	if rbacConfig.RbacClient == nil {
		panic("client cannot be nil")
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			var err error
			logger := zerolog.Ctx(c.Request().Context())
			path := MatchedRoute(c)
			if rbacConfig.Skipper != nil && rbacConfig.Skipper(c) {
				return next(c)
			}

			if path = strings.Join(path_util.NewPathWithString(path).RemovePrefixes(), "/"); path == "" {
				return echo.ErrBadRequest
			}
			method := c.Request().Method

			resource, verb, err := rbacConfig.PermissionsMap.Permission(method, path)
			if err != nil {
				logger.Debug().Err(err).Msgf("No mapping found for method=%s path=%s", method, path)
				return echo.ErrNotFound
			}

			xrhid := c.Request().Header.Get(xrhidHeader)
			if xrhid == "" {
				logger.Debug().Msg("x-rh-identity is required")
				return echo.ErrUnauthorized
			}

			if rbacConfig.Exemptions != nil {
				namespace := path_util.NewPathWithString(MatchedRoute(c)).Namespace()
				if rbacConfig.Exemptions.Exempt(c.Request().Context(), namespace, method, path) {
					logger.Debug().Msgf("rbac exemption for method=%s path=%s", method, path)
					return next(c)
				}
			}

			var allowed bool
			if config.FeatureAccessible(c.Request().Context(), config.Get().Features.Kessel) {
				logger.Debug().Msg("using kessel")
				if rule, ok := lightwellRule(c, rbacConfig, method, path); ok {
					var access rbac.LightwellAccess
					access, err = rbacConfig.LightwellResolver.ResolveLightwellAccess(c.Request().Context())
					if err == nil {
						allowed = rule(access)
						c.SetRequest(c.Request().WithContext(rbac.WithLightwellAccess(c.Request().Context(), access)))
					}
				} else {
					allowed, err = rbacConfig.KesselClient.Allowed(c.Request().Context(), resource, verb)
				}
			} else {
				logger.Debug().Msg("using rbac")
				allowed, err = rbacConfig.RbacClient.Allowed(c.Request().Context(), resource, verb)
			}

			data := identity.GetIdentity(c.Request().Context())
			orgID := data.Identity.Internal.OrgID

			if err != nil {
				logger.Error().Err(err).Str("org_id", orgID).Str("resource", string(resource)).Str("verb", string(verb)).Msg("error checking permissions")
				return echo.ErrUnauthorized
			}
			if !allowed {
				logger.Warn().Str("org_id", orgID).Str("resource", string(resource)).Str("verb", string(verb)).Msg("request not allowed")
				return echo.ErrUnauthorized
			}

			return next(c)
		}
	}
}

// lightwellRule returns the Lightwell rule for the matched route when Lightwell permissions
// are enabled for the caller. path has its API prefix already removed.
func lightwellRule(c echo.Context, rbacConfig Rbac, method string, path string) (rbac.LightwellRule, bool) {
	if rbacConfig.LightwellRules == nil || rbacConfig.LightwellResolver == nil {
		return nil, false
	}
	if !config.FeatureAccessible(c.Request().Context(), config.Get().Features.LightwellRbac) {
		return nil, false
	}
	namespace := path_util.NewPathWithString(MatchedRoute(c)).Namespace()
	return rbacConfig.LightwellRules.Rule(namespace, method, path)
}
