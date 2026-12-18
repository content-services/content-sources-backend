package rbac

import (
	"context"
	"strings"
)

// Lightwell permissions are checked only through Kessel. Requests served by RBAC v1
// keep using the legacy content-sources:repositories:read permission.

// LightwellPermission is a lightwell:* permission granted through a Lightwell role.
type LightwellPermission string

const (
	PermLightwellRebuildsRead     LightwellPermission = "lightwell:packages.rebuilds:read"
	PermLightwellBackportsRead    LightwellPermission = "lightwell:packages.backports:read"
	PermLightwellNovelRead        LightwellPermission = "lightwell:packages.novel:read"
	PermLightwellSubmissionRead   LightwellPermission = "lightwell:submission:read"
	PermLightwellSubmissionUpload LightwellPermission = "lightwell:submission:upload"
)

// AllLightwellPermissions lists every Lightwell permission that is resolved per request.
var AllLightwellPermissions = []LightwellPermission{
	PermLightwellRebuildsRead,
	PermLightwellBackportsRead,
	PermLightwellNovelRead,
	PermLightwellSubmissionRead,
	PermLightwellSubmissionUpload,
}

// KesselRelation returns the Kessel workspace relation for the permission,
// e.g. lightwell:packages.rebuilds:read -> lightwell_packages_rebuilds_read.
func (p LightwellPermission) KesselRelation() string {
	return strings.NewReplacer(":", "_", ".", "_", "-", "_").Replace(string(p))
}

// Repository security levels, as stored in repositories.security_level.
const (
	SecurityLevelValidated     = "validated"
	SecurityLevelRemediated    = "remediated"
	SecurityLevelPredisclosure = "predisclosure"
)

// securityLevelPermissions maps each security level to the permission that grants it, in display order.
var securityLevelPermissions = []struct {
	level      string
	permission LightwellPermission
}{
	{SecurityLevelValidated, PermLightwellRebuildsRead},
	{SecurityLevelRemediated, PermLightwellBackportsRead},
	{SecurityLevelPredisclosure, PermLightwellNovelRead},
}

// LightwellAccess is what a caller may do in Lightwell, resolved once per request.
type LightwellAccess struct {
	// Legacy is true when the caller has content-sources:repositories:read; it grants everything.
	Legacy bool
	// SecurityLevels are the repository security levels the caller may see.
	SecurityLevels   []string
	Lens             bool
	SubmissionRead   bool
	SubmissionUpload bool
}

// NewLightwellAccess builds the access for a caller from the legacy permission and the granted Lightwell permissions.
func NewLightwellAccess(legacy bool, granted map[LightwellPermission]bool) LightwellAccess {
	has := func(p LightwellPermission) bool { return legacy || granted[p] }
	levels := []string{}
	for _, lp := range securityLevelPermissions {
		if has(lp.permission) {
			levels = append(levels, lp.level)
		}
	}
	return LightwellAccess{
		Legacy:           legacy,
		SecurityLevels:   levels,
		Lens:             has(PermLightwellRebuildsRead) && has(PermLightwellBackportsRead),
		SubmissionRead:   has(PermLightwellSubmissionRead),
		SubmissionUpload: has(PermLightwellSubmissionUpload),
	}
}

// LightwellRule decides whether a caller may use a route.
type LightwellRule func(LightwellAccess) bool

// LightwellPackagesAny allows callers that can see at least one repository security level.
func LightwellPackagesAny(a LightwellAccess) bool {
	return a.Legacy || len(a.SecurityLevels) > 0
}

// LightwellAny allows callers with any Lightwell permission.
func LightwellAny(a LightwellAccess) bool {
	return LightwellPackagesAny(a) || a.SubmissionRead || a.SubmissionUpload
}

// LightwellLens allows callers with Lens access (packages.rebuilds:read and packages.backports:read).
func LightwellLens(a LightwellAccess) bool {
	return a.Legacy || a.Lens
}

// LightwellSubmissionRead allows callers that can read clearinghouse submissions.
func LightwellSubmissionRead(a LightwellAccess) bool {
	return a.Legacy || a.SubmissionRead
}

// LightwellSubmissionUpload allows callers that can create and modify clearinghouse submissions.
func LightwellSubmissionUpload(a LightwellAccess) bool {
	return a.Legacy || a.SubmissionUpload
}

type lightwellAccessKey struct{}

// WithLightwellAccess stores the caller's resolved access in the context.
func WithLightwellAccess(ctx context.Context, a LightwellAccess) context.Context {
	return context.WithValue(ctx, lightwellAccessKey{}, a)
}

// LightwellAccessFromContext returns the access stored by WithLightwellAccess.
func LightwellAccessFromContext(ctx context.Context) (LightwellAccess, bool) {
	a, ok := ctx.Value(lightwellAccessKey{}).(LightwellAccess)
	return a, ok
}

// LightwellSecurityLevelFilter returns the security levels a query must be restricted to.
// It returns nil when the query is unrestricted: no access was resolved for the request
// (RBAC v1, non-Lightwell routes, background tasks) or the caller has the legacy permission.
// Otherwise it returns a non-nil slice, which is empty when the caller can see no level.
func LightwellSecurityLevelFilter(ctx context.Context) []string {
	a, ok := LightwellAccessFromContext(ctx)
	if !ok || a.Legacy {
		return nil
	}
	levels := make([]string, len(a.SecurityLevels))
	copy(levels, a.SecurityLevels)
	return levels
}

// API namespaces a Lightwell rule can be registered under. Permission map paths have the
// namespace stripped, so rules must be keyed by namespace to keep the Lightwell API's
// /repositories separate from the content-sources /repositories/ endpoint.
const (
	NamespaceContentSources = "content-sources"
	NamespaceLightwell      = "lightwell"
)

// LightwellRules maps namespace, method and path to the Lightwell rule for a route.
type LightwellRules map[string]LightwellRule

// LightwellPermissions holds the Lightwell rule for each route that accepts Lightwell permissions.
var LightwellPermissions = NewLightwellRules()

func NewLightwellRules() *LightwellRules {
	return &LightwellRules{}
}

func lightwellRuleKey(namespace, method, path string) string {
	return namespace + " " + method + " " + strings.Trim(path, "/")
}

// Add registers the rule for a route.
func (r *LightwellRules) Add(namespace, method, path string, rule LightwellRule) {
	(*r)[lightwellRuleKey(namespace, method, path)] = rule
}

// Rule returns the rule registered for a route, if any.
func (r *LightwellRules) Rule(namespace, method, path string) (LightwellRule, bool) {
	rule, ok := (*r)[lightwellRuleKey(namespace, method, path)]
	return rule, ok
}

// RbacExemption reports whether a request may skip permission checks entirely, for routes
// whose access is controlled by something other than RBAC (e.g. the clearinghouse
// CID-to-username mapping). It applies on every RBAC backend.
type RbacExemption func(ctx context.Context) bool

// RbacExemptions maps namespace, method and path to the exemption for a route.
type RbacExemptions map[string]RbacExemption

// ServiceExemptions holds the exemption for each route that may skip permission checks.
var ServiceExemptions = NewRbacExemptions()

func NewRbacExemptions() *RbacExemptions {
	return &RbacExemptions{}
}

// Add registers the exemption for a route.
func (e *RbacExemptions) Add(namespace, method, path string, exemption RbacExemption) {
	(*e)[lightwellRuleKey(namespace, method, path)] = exemption
}

// Exempt reports whether the request to a route may skip permission checks.
func (e *RbacExemptions) Exempt(ctx context.Context, namespace, method, path string) bool {
	exemption, ok := (*e)[lightwellRuleKey(namespace, method, path)]
	return ok && exemption(ctx)
}
