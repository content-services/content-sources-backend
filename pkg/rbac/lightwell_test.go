package rbac

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func grants(perms ...LightwellPermission) map[LightwellPermission]bool {
	m := map[LightwellPermission]bool{}
	for _, p := range perms {
		m[p] = true
	}
	return m
}

func TestNewLightwellAccessMapsPermissionsToSecurityLevels(t *testing.T) {
	tests := []struct {
		name   string
		perms  []LightwellPermission
		levels []string
	}{
		{"none", nil, []string{}},
		{"rebuilds", []LightwellPermission{PermLightwellRebuildsRead}, []string{SecurityLevelValidated}},
		{"backports", []LightwellPermission{PermLightwellBackportsRead}, []string{SecurityLevelRemediated}},
		{"novel", []LightwellPermission{PermLightwellNovelRead}, []string{SecurityLevelPredisclosure}},
		{"validated and remediated reader", []LightwellPermission{PermLightwellRebuildsRead, PermLightwellBackportsRead},
			[]string{SecurityLevelValidated, SecurityLevelRemediated}},
		{"submission only", []LightwellPermission{PermLightwellSubmissionRead, PermLightwellSubmissionUpload}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewLightwellAccess(false, grants(tt.perms...))
			assert.False(t, a.Legacy)
			assert.Equal(t, tt.levels, a.SecurityLevels)
		})
	}
}

func TestNewLightwellAccessLegacyGrantsEverything(t *testing.T) {
	a := NewLightwellAccess(true, nil)
	assert.True(t, a.Legacy)
	assert.True(t, a.Lens)
	assert.True(t, a.SubmissionRead)
	assert.True(t, a.SubmissionUpload)
	assert.ElementsMatch(t, []string{SecurityLevelValidated, SecurityLevelRemediated, SecurityLevelPredisclosure}, a.SecurityLevels)
}

func TestNewLightwellAccessLensRequiresRebuildsAndBackports(t *testing.T) {
	assert.False(t, NewLightwellAccess(false, grants(PermLightwellRebuildsRead)).Lens)
	assert.False(t, NewLightwellAccess(false, grants(PermLightwellBackportsRead)).Lens)
	assert.True(t, NewLightwellAccess(false, grants(PermLightwellRebuildsRead, PermLightwellBackportsRead)).Lens)
}

func TestLightwellRules(t *testing.T) {
	legacy := NewLightwellAccess(true, nil)
	none := NewLightwellAccess(false, nil)
	vr := NewLightwellAccess(false, grants(PermLightwellRebuildsRead, PermLightwellBackportsRead))
	novel := NewLightwellAccess(false, grants(PermLightwellNovelRead))
	chReader := NewLightwellAccess(false, grants(PermLightwellSubmissionRead))
	chEditor := NewLightwellAccess(false, grants(PermLightwellSubmissionRead, PermLightwellSubmissionUpload))
	rebuildsOnly := NewLightwellAccess(false, grants(PermLightwellRebuildsRead))

	tests := []struct {
		name   string
		rule   LightwellRule
		access LightwellAccess
		want   bool
	}{
		{"packages legacy", LightwellPackagesAny, legacy, true},
		{"packages none", LightwellPackagesAny, none, false},
		{"packages v&r", LightwellPackagesAny, vr, true},
		{"packages novel", LightwellPackagesAny, novel, true},
		{"packages clearinghouse reader", LightwellPackagesAny, chReader, false},

		{"any legacy", LightwellAny, legacy, true},
		{"any none", LightwellAny, none, false},
		{"any novel", LightwellAny, novel, true},
		{"any clearinghouse reader", LightwellAny, chReader, true},

		{"lens legacy", LightwellLens, legacy, true},
		{"lens v&r", LightwellLens, vr, true},
		{"lens rebuilds only", LightwellLens, rebuildsOnly, false},
		{"lens novel", LightwellLens, novel, false},

		{"submission read legacy", LightwellSubmissionRead, legacy, true},
		{"submission read reader", LightwellSubmissionRead, chReader, true},
		{"submission read v&r", LightwellSubmissionRead, vr, false},

		{"submission upload legacy", LightwellSubmissionUpload, legacy, true},
		{"submission upload editor", LightwellSubmissionUpload, chEditor, true},
		{"submission upload reader", LightwellSubmissionUpload, chReader, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.rule(tt.access))
		})
	}
}

func TestLightwellAccessContextRoundTrip(t *testing.T) {
	_, ok := LightwellAccessFromContext(context.Background())
	assert.False(t, ok)

	want := NewLightwellAccess(false, grants(PermLightwellNovelRead))
	got, ok := LightwellAccessFromContext(WithLightwellAccess(context.Background(), want))
	require.True(t, ok)
	assert.Equal(t, want, got)
}

func TestLightwellSecurityLevelFilter(t *testing.T) {
	assert.Nil(t, LightwellSecurityLevelFilter(context.Background()), "no access in context is unrestricted")

	legacyCtx := WithLightwellAccess(context.Background(), NewLightwellAccess(true, nil))
	assert.Nil(t, LightwellSecurityLevelFilter(legacyCtx), "legacy is unrestricted")

	novelCtx := WithLightwellAccess(context.Background(), NewLightwellAccess(false, grants(PermLightwellNovelRead)))
	assert.Equal(t, []string{SecurityLevelPredisclosure}, LightwellSecurityLevelFilter(novelCtx))

	noneCtx := WithLightwellAccess(context.Background(), NewLightwellAccess(false, nil))
	levels := LightwellSecurityLevelFilter(noneCtx)
	assert.NotNil(t, levels, "restricted with no levels must not be unrestricted")
	assert.Empty(t, levels)
}

func TestLightwellPermissionKesselRelation(t *testing.T) {
	assert.Equal(t, "lightwell_packages_rebuilds_read", PermLightwellRebuildsRead.KesselRelation())
	assert.Equal(t, "lightwell_packages_backports_read", PermLightwellBackportsRead.KesselRelation())
	assert.Equal(t, "lightwell_packages_novel_read", PermLightwellNovelRead.KesselRelation())
	assert.Equal(t, "lightwell_submission_read", PermLightwellSubmissionRead.KesselRelation())
	assert.Equal(t, "lightwell_submission_upload", PermLightwellSubmissionUpload.KesselRelation())
	assert.Len(t, AllLightwellPermissions, 5)
}

func TestLightwellRulesRegistryKeyedByNamespace(t *testing.T) {
	r := NewLightwellRules()
	r.Add(NamespaceLightwell, http.MethodGet, "/repositories", LightwellPackagesAny)

	rule, ok := r.Rule(NamespaceLightwell, http.MethodGet, "repositories/")
	require.True(t, ok, "paths are trimmed of slashes")
	assert.True(t, rule(NewLightwellAccess(false, grants(PermLightwellNovelRead))))

	_, ok = r.Rule(NamespaceContentSources, http.MethodGet, "repositories")
	assert.False(t, ok, "same path in another namespace must not match")

	_, ok = r.Rule(NamespaceLightwell, http.MethodPost, "repositories")
	assert.False(t, ok)
}

func TestRbacExemptionsKeyedByNamespace(t *testing.T) {
	e := NewRbacExemptions()
	e.Add(NamespaceLightwell, http.MethodPost, "/clearinghouse/submissions/:uuid/process", func(context.Context) bool { return true })

	assert.True(t, e.Exempt(context.Background(), NamespaceLightwell, http.MethodPost, "clearinghouse/submissions/:uuid/process/"))
	assert.False(t, e.Exempt(context.Background(), NamespaceContentSources, http.MethodPost, "clearinghouse/submissions/:uuid/process"))
	assert.False(t, e.Exempt(context.Background(), NamespaceLightwell, http.MethodGet, "clearinghouse/submissions/:uuid/process"))
}

func TestRbacExemptionsEvaluatesPredicate(t *testing.T) {
	type key struct{}
	e := NewRbacExemptions()
	e.Add(NamespaceLightwell, http.MethodGet, "/clearinghouse/submissions", func(ctx context.Context) bool { return ctx.Value(key{}) == "mapped" })

	assert.True(t, e.Exempt(context.WithValue(context.Background(), key{}, "mapped"), NamespaceLightwell, http.MethodGet, "clearinghouse/submissions"))
	assert.False(t, e.Exempt(context.Background(), NamespaceLightwell, http.MethodGet, "clearinghouse/submissions"))
}

func TestLightwellPermissionNames(t *testing.T) {
	assert.Equal(t, LightwellPermission("lightwell:packages.rebuilds:read"), PermLightwellRebuildsRead)
	assert.Equal(t, LightwellPermission("lightwell:packages.backports:read"), PermLightwellBackportsRead)
	assert.Equal(t, LightwellPermission("lightwell:packages.novel:read"), PermLightwellNovelRead)
	assert.Equal(t, LightwellPermission("lightwell:submission:read"), PermLightwellSubmissionRead)
	assert.Equal(t, LightwellPermission("lightwell:submission:upload"), PermLightwellSubmissionUpload)
}
