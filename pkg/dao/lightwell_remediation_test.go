package dao

import (
	"context"
	"sort"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/lightwell/db/store"
	"github.com/content-services/content-sources-backend/pkg/lightwell/rhlw"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type remediationFixture struct {
	t       *testing.T
	ctx     context.Context
	tx      pgx.Tx
	dao     lightwellPackageDaoImpl
	feature string
	repo    string
}

func newRemediationFixture(t *testing.T) *remediationFixture {
	t.Helper()
	ctx := context.Background()
	tx, err := db.LightwellPool().Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, tx.Rollback(ctx)) })
	f := &remediationFixture{
		t: t, ctx: ctx, tx: tx, dao: lightwellPackageDaoImpl{querier: store.New(tx)},
		feature: "lightwell-remediations-" + uuid.NewString(),
	}
	f.repo = f.repository(config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellOrg, "unrelated, "+f.feature+" ")
	return f
}

func (f *remediationFixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.tx.Exec(f.ctx, query, args...)
	require.NoError(f.t, err)
}

func (f *remediationFixture) repository(ecosystem, security, origin, org, feature string) string {
	f.t.Helper()
	repo, rc := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO repositories (uuid, created_at, updated_at, content_type, security_level, origin)
		VALUES ($1, NOW(), NOW(), $2, $3, $4)`, repo, ecosystem, security, origin)
	f.exec(`INSERT INTO repository_configurations
		(uuid, created_at, updated_at, repository_uuid, name, org_id, feature_name, arch, versions, snapshot, label)
		VALUES ($1, NOW(), NOW(), $2, $5, $3, $4, 'any', '{any}', false, $5)`, rc, repo, org, feature, rc)
	return rc
}

func (f *remediationFixture) packages(repo, name string, versions ...string) string {
	f.t.Helper()
	pkg := uuid.NewString()
	f.exec(`INSERT INTO lightwell_packages (uuid, repository_configuration_uuid, name) VALUES ($1, $2, $3)`, pkg, repo, name)
	for _, version := range versions {
		upstream, _ := rhlw.SplitVersion(version)
		f.exec(`INSERT INTO lightwell_package_versions
			(uuid, lightwell_package_uuid, repository_configuration_uuid, version, upstream_version)
			VALUES ($1, $2, $3, $4, $5)`, uuid.NewString(), pkg, repo, version, upstream)
	}
	return pkg
}

func (f *remediationFixture) advisory(repo, name, id string, versions, upstream []string) string {
	f.t.Helper()
	advisory := uuid.NewString()
	f.exec(`INSERT INTO lightwell_advisories
		(uuid, repository_configuration_uuid, repo_name, advisory_id, package_name, fixed_versions, upstream, summary, checksum)
		VALUES ($1, $2, 'test', $3, $4, $5, $6, $7, 'test')`,
		advisory, repo, id, name, versions, upstream, "Summary for "+id)
	return advisory
}

func (f *remediationFixture) options() ListLightwellRemediationsOptions {
	return ListLightwellRemediationsOptions{EntitledFeatures: []string{f.feature}, Limit: 100}
}

func (f *remediationFixture) list(opts ListLightwellRemediationsOptions, count int64) []api.LightwellRemediationResponse {
	f.t.Helper()
	rows, total, err := f.dao.ListRemediations(f.ctx, opts)
	require.NoError(f.t, err)
	require.Equal(f.t, count, total)
	require.NotNil(f.t, rows)
	return rows
}

func TestRemediationsExactAssociations(t *testing.T) {
	f := newRemediationFixture(t)
	const first, second, third, other = "1.0+rhlw.1", "1.0+rhlw.2", "1.0+rhlw.3", "2.0+rhlw.1"
	f.packages(f.repo, "Demo__Lib", first, second, third, other)
	f.packages(f.repo, "demo.lib", first)
	// Both explicit versions have the same rebuild rank and must remain distinct.
	f.advisory(f.repo, "DEMO...lib", "A", []string{first, other, "9.0+rhlw.9"}, []string{"CVE-2026-1234", "GHSA-aaaa-bbbb-cccc"})
	f.advisory(f.repo, "demo-lib", "B", []string{first}, []string{})
	f.advisory(f.repo, "other-package", "wrong-package", []string{first}, []string{"CVE-2026-1234"})
	f.advisory(f.repo, "demo-lib", "upstream-only", []string{"1.0"}, []string{})
	derived := f.advisory(f.repo, "demo-lib", "id+rhlw.3", []string{}, []string{})
	f.exec(`INSERT INTO lightwell_advisory_releases (advisory_uuid, release_version, rhlw_baseline) VALUES ($1, $2, 3)`, derived, third)
	otherRepo := f.repository(config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	f.advisory(otherRepo, "demo-lib", "wrong-repo", []string{second}, []string{"CVE-2026-1234"})
	f.packages(f.repo, "empty-package")

	rows := f.list(f.options(), 4)
	require.Len(t, rows, 4)
	assert.Equal(t, []string{first, second, third, other}, []string{rows[0].ReleaseVersion, rows[1].ReleaseVersion, rows[2].ReleaseVersion, rows[3].ReleaseVersion})
	assert.Equal(t, "demo-lib", rows[0].PackageName)
	assert.Equal(t, "python", rows[0].Ecosystem)
	assert.Equal(t, f.repo, rows[0].RepositoryUUID)
	assert.Equal(t, "1.0", rows[0].UpstreamVersion)
	require.Len(t, rows[0].Advisories, 2)
	assert.Equal(t, "A", rows[0].Advisories[0].AdvisoryID)
	assert.Equal(t, "Summary for A", rows[0].Advisories[0].Summary)
	assert.Equal(t, []string{"CVE-2026-1234", "GHSA-aaaa-bbbb-cccc"}, rows[0].Advisories[0].Upstream)
	assert.Equal(t, []string{}, rows[0].Advisories[1].Upstream)
	assert.Equal(t, []api.LightwellRemediationAdvisory{}, rows[1].Advisories)
	assert.Equal(t, []api.LightwellRemediationAdvisory{}, rows[2].Advisories)
	require.Len(t, rows[3].Advisories, 1)
	assert.Equal(t, "A", rows[3].Advisories[0].AdvisoryID)

	// Current mirror retention applies even while the advisory remains stored.
	f.exec(`DELETE FROM lightwell_package_versions WHERE repository_configuration_uuid = $1 AND version = $2`, f.repo, first)
	assert.Len(t, f.list(f.options(), 3), 3)
}

func TestRemediationsFiltersAndPagination(t *testing.T) {
	f := newRemediationFixture(t)
	f.packages(f.repo, "Foo__Bar", "1.0+rhlw.1", "1.0+rhlw.2", "2.0+rhlw.1")
	f.packages(f.repo, "z-package", "3.0+rhlw.1")
	f.advisory(f.repo, "foo.bar", "A", []string{"1.0+rhlw.1"}, []string{"CVE-2026-1234"})
	f.advisory(f.repo, "foo-bar", "B", []string{"1.0+rhlw.1"}, []string{"CVE-2026-5678"})

	for _, tc := range []struct {
		name   string
		update func(*ListLightwellRemediationsOptions)
		count  int64
	}{
		{"repository", func(o *ListLightwellRemediationsOptions) { o.RepositoryUUID = &f.repo }, 4},
		{"unknown repository", func(o *ListLightwellRemediationsOptions) { o.RepositoryUUID = ptr(uuid.NewString()) }, 0},
		{"normalized package", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("FOO..__bar") }, 3},
		{"exact package", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("foo") }, 0},
		{"upstream", func(o *ListLightwellRemediationsOptions) { o.UpstreamVersion = ptr("1.0") }, 2},
		{"release", func(o *ListLightwellRemediationsOptions) { o.ReleaseVersion = ptr("1.0+rhlw.2") }, 1},
		{"CVE", func(o *ListLightwellRemediationsOptions) { o.CveID = ptr("CVE-2026-1234") }, 1},
		{"unknown CVE", func(o *ListLightwellRemediationsOptions) { o.CveID = ptr("CVE-2026-9999") }, 0},
		{"combined", func(o *ListLightwellRemediationsOptions) {
			o.RepositoryUUID, o.PackageName, o.UpstreamVersion, o.ReleaseVersion, o.CveID = &f.repo, ptr("foo.bar"), ptr("1.0"), ptr("1.0+rhlw.1"), ptr("CVE-2026-1234")
		}, 1},
		{"conflicting", func(o *ListLightwellRemediationsOptions) {
			o.UpstreamVersion, o.ReleaseVersion = ptr("2.0"), ptr("1.0+rhlw.1")
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := f.options()
			tc.update(&opts)
			rows := f.list(opts, tc.count)
			assert.Len(t, rows, int(tc.count))
			if tc.name == "CVE" || tc.name == "combined" {
				require.Len(t, rows[0].Advisories, 2)
			}
		})
	}

	otherRepo := f.repository(config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	f.packages(otherRepo, "Foo__Bar", "1.0+rhlw.1")
	all := f.list(f.options(), 5)
	keys := make([]string, 0, len(all))
	for _, row := range all {
		keys = append(keys, row.RepositoryUUID+"/"+row.PackageName+"/"+row.ReleaseVersion)
	}
	assert.True(t, sort.StringsAreSorted(keys))
	for offset := range 7 {
		opts := f.options()
		opts.Offset, opts.Limit = int32(offset), 1
		rows := f.list(opts, 5)
		if offset < len(all) {
			require.Len(t, rows, 1)
			assert.Equal(t, all[offset], rows[0])
		} else {
			assert.Empty(t, rows)
		}
	}

	// Old rows with no upstream split use the same fallback as package versions.
	f.exec(`UPDATE lightwell_package_versions SET upstream_version = '' WHERE repository_configuration_uuid = $1`, f.repo)
	opts := f.options()
	opts.ReleaseVersion = ptr("1.0+rhlw.2")
	opts.UpstreamVersion = ptr("1.0+rhlw.2")
	rows := f.list(opts, 1)
	require.Len(t, rows, 1)
	assert.Equal(t, "1.0+rhlw.2", rows[0].UpstreamVersion)
}

func TestRemediationsConflictingUpstreamVersions(t *testing.T) {
	f := newRemediationFixture(t)
	const release = "1.0+rhlw.1"
	f.packages(f.repo, "Foo.Bar", release)
	alias := f.packages(f.repo, "foo_bar", release)
	f.exec(`UPDATE lightwell_package_versions SET upstream_version = '1.0.0' WHERE lightwell_package_uuid = $1`, alias)
	f.advisory(f.repo, "foo-bar", "A", []string{release}, []string{"CVE-2026-1234"})

	// Equivalent names still identify one release, even with conflicting metadata.
	rows := f.list(f.options(), 1)
	require.Len(t, rows, 1)
	assert.Equal(t, "1.0.0", rows[0].UpstreamVersion)

	for _, upstream := range []string{"1.0", "1.0.0"} {
		t.Run(upstream, func(t *testing.T) {
			opts := f.options()
			opts.PackageName, opts.UpstreamVersion = ptr("FOO..BAR"), &upstream
			opts.ReleaseVersion, opts.CveID = ptr(release), ptr("CVE-2026-1234")
			rows, total, err := f.dao.ListRemediations(f.ctx, opts)
			require.NoError(t, err)
			assert.Equal(t, int64(1), total)
			require.Len(t, rows, 1)
			assert.Equal(t, upstream, rows[0].UpstreamVersion)
			assert.Equal(t, release, rows[0].ReleaseVersion)
			require.Len(t, rows[0].Advisories, 1)
			assert.Equal(t, "A", rows[0].Advisories[0].AdvisoryID)

			opts.Limit, opts.Offset = 1, 1
			rows, total, err = f.dao.ListRemediations(f.ctx, opts)
			require.NoError(t, err)
			assert.Equal(t, int64(1), total)
			assert.Empty(t, rows)
		})
	}
	opts := f.options()
	opts.UpstreamVersion = ptr("2.0")
	assert.Empty(t, f.list(opts, 0))
}

func TestRemediationsRepositoryVisibility(t *testing.T) {
	f := newRemediationFixture(t)
	f.packages(f.repo, "demo", "1.0+rhlw.1")
	predisclosure := f.repository(config.ContentTypePython, "predisclosure", config.OriginLightwell, config.LightwellOrg, f.feature)
	f.packages(predisclosure, "demo", "1.0+rhlw.2")
	f.advisory(predisclosure, "demo", "predisclosure-fix", []string{"1.0+rhlw.2"}, []string{"CVE-2026-1234"})
	for _, tc := range []struct{ ecosystem, security, origin, org, feature string }{
		{config.ContentTypePython, "validated", config.OriginLightwell, config.LightwellOrg, f.feature},
		{config.ContentTypePython, "predisclosure", config.OriginLightwell, config.LightwellOrg, f.feature + "-other"},
		{config.ContentTypeMaven, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature},
		{config.ContentTypeNpm, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature},
		{config.ContentTypePython, "remediated", config.OriginExternal, config.LightwellOrg, f.feature},
		{config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature + "-other"},
	} {
		repo := f.repository(tc.ecosystem, tc.security, tc.origin, tc.org, tc.feature)
		f.packages(repo, "demo", "1.0+rhlw.1")
	}
	deleted := f.repository(config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	f.packages(deleted, "demo", "1.0+rhlw.1")
	f.exec(`UPDATE repository_configurations SET deleted_at = NOW() WHERE uuid = $1`, deleted)
	demo := f.repository(config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellDemoOrg, f.feature)
	f.packages(demo, "demo", "1.0+rhlw.1")
	rows := f.list(f.options(), 2)
	require.Len(t, rows, 2)
	assert.ElementsMatch(t, []string{f.repo, predisclosure}, []string{rows[0].RepositoryUUID, rows[1].RepositoryUUID})
	opts := f.options()
	opts.RepositoryUUID = &predisclosure
	rows = f.list(opts, 1)
	require.Len(t, rows, 1)
	assert.Equal(t, config.ContentTypePython, rows[0].Ecosystem)
	assert.Equal(t, "1.0+rhlw.2", rows[0].ReleaseVersion)
	require.Len(t, rows[0].Advisories, 1)
	assert.Equal(t, "predisclosure-fix", rows[0].Advisories[0].AdvisoryID)
	opts = f.options()
	opts.Demo = true
	rows = f.list(opts, 1)
	require.Len(t, rows, 1)
	assert.Equal(t, demo, rows[0].RepositoryUUID)
	opts = f.options()
	opts.EntitledFeatures = nil
	assert.Empty(t, f.list(opts, 0))
	opts.EntitledFeatures = []string{"unentitled"}
	assert.Empty(t, f.list(opts, 0))
	opts = f.options()
	opts.RepositoryUUID = &deleted
	assert.Empty(t, f.list(opts, 0))
}

func TestRemediationsIgnoredRepositories(t *testing.T) {
	f := newRemediationFixture(t)
	visible := f.repository(config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	for _, repo := range []string{f.repo, visible} {
		f.packages(repo, "demo", "1.0+rhlw.1")
		f.advisory(repo, "demo", "A", []string{"1.0+rhlw.1"}, []string{"CVE-2026-1234"})
	}
	demo := f.repository(config.ContentTypePython, "remediated", config.OriginLightwell, config.LightwellDemoOrg, f.feature)
	f.packages(demo, "demo", "1.0+rhlw.1")

	oldIgnored := config.Get().Options.LightwellIgnoreRepos
	t.Cleanup(func() { config.Get().Options.LightwellIgnoreRepos = oldIgnored })
	// Repository names in this fixture equal their configuration UUIDs. Match exact
	// names just as the repository list and importer do.
	config.Get().Options.LightwellIgnoreRepos = []string{f.repo + "-other"}
	assert.Len(t, f.list(f.options(), 2), 2)
	config.Get().Options.LightwellIgnoreRepos = []string{f.repo, demo}
	rows := f.list(f.options(), 1)
	require.Len(t, rows, 1)
	assert.Equal(t, visible, rows[0].RepositoryUUID)

	opts := f.options()
	opts.RepositoryUUID = &f.repo
	assert.Empty(t, f.list(opts, 0))
	opts = f.options()
	opts.CveID = ptr("CVE-2026-1234")
	rows = f.list(opts, 1)
	require.Len(t, rows, 1)
	assert.Equal(t, visible, rows[0].RepositoryUUID)
	opts.RepositoryUUID = &f.repo
	assert.Empty(t, f.list(opts, 0))
	opts = f.options()
	opts.Limit, opts.Offset = 1, 1
	assert.Empty(t, f.list(opts, 1))
	opts = f.options()
	opts.Demo = true
	assert.Empty(t, f.list(opts, 0))
}
