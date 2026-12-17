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
	return f.packagesWithGroup(repo, "", name, versions...)
}

func (f *remediationFixture) packagesWithGroup(repo, group, name string, versions ...string) string {
	f.t.Helper()
	pkg := uuid.NewString()
	f.exec(`INSERT INTO lightwell_packages (uuid, repository_configuration_uuid, package_group, name) VALUES ($1, $2, $3, $4)`, pkg, repo, group, name)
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

func TestMavenRemediationsExactAssociations(t *testing.T) {
	f := newRemediationFixture(t)
	f.repo = f.repository(config.ContentTypeMaven, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	const first, second, third, other = "1.0.0-rhlw-1", "1.0.0-rhlw-2", "1.0.0-rhlw-3", "2.0.0-rhlw-1"
	const coordinate = "org.example:commons-lib"
	f.packagesWithGroup(f.repo, "org.example", "commons-lib", first, second, third, other)
	f.packagesWithGroup(f.repo, "org.other", "commons-lib", first)
	f.packagesWithGroup(f.repo, "org.Example", "commons-lib", first)
	f.packagesWithGroup(f.repo, "org.example", "Commons-Lib", first)
	f.packagesWithGroup(f.repo, "org.example", "empty")
	f.advisory(f.repo, coordinate, "A", []string{first, other, "9.0.0-rhlw-9"}, []string{"CVE-2026-1234", "CVE-2026-5678"})
	f.advisory(f.repo, coordinate, "B", []string{first}, []string{})
	f.advisory(f.repo, "org.other:commons-lib", "other-group", []string{second}, []string{"CVE-other-group"})
	f.advisory(f.repo, "commons-lib", "artifact-only", []string{third}, []string{"CVE-artifact-only"})
	f.advisory(f.repo, coordinate, "upstream-only", []string{"1.0.0"}, []string{})
	derived := f.advisory(f.repo, coordinate, "derived-rhlw-3", []string{}, []string{})
	f.exec(`INSERT INTO lightwell_advisory_releases (advisory_uuid, release_version, rhlw_baseline) VALUES ($1, $2, 3)`, derived, third)
	otherRepo := f.repository(config.ContentTypeMaven, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	f.advisory(otherRepo, coordinate, "wrong-repo", []string{second}, []string{"CVE-2026-1234"})

	opts := f.options()
	opts.Ecosystem = config.ContentTypeMaven
	all := f.list(opts, 7)
	require.Len(t, all, 7)
	for _, row := range all {
		assert.Equal(t, config.ContentTypeMaven, row.Ecosystem)
		assert.Equal(t, f.repo, row.RepositoryUUID)
		if row.PackageName == coordinate && (row.ReleaseVersion == first || row.ReleaseVersion == other) {
			require.NotEmpty(t, row.Advisories)
			assert.Equal(t, "A", row.Advisories[0].AdvisoryID)
			assert.Equal(t, "Summary for A", row.Advisories[0].Summary)
			assert.Equal(t, []string{"CVE-2026-1234", "CVE-2026-5678"}, row.Advisories[0].Upstream)
			if row.ReleaseVersion == first {
				require.Len(t, row.Advisories, 2)
				assert.Equal(t, "B", row.Advisories[1].AdvisoryID)
				assert.Equal(t, []string{}, row.Advisories[1].Upstream)
			} else {
				assert.Len(t, row.Advisories, 1)
			}
		} else {
			assert.Equal(t, []api.LightwellRemediationAdvisory{}, row.Advisories)
		}
	}
	for _, tc := range []struct {
		name   string
		update func(*ListLightwellRemediationsOptions)
		count  int64
	}{
		{"coordinate", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr(coordinate) }, 4},
		{"other group", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("org.other:commons-lib") }, 1},
		{"group case", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("org.Example:commons-lib") }, 1},
		{"artifact case", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("org.example:Commons-Lib") }, 1},
		{"artifact only", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("commons-lib") }, 0},
		{"no normalization", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("ORG.EXAMPLE:commons_lib") }, 0},
		{"upstream", func(o *ListLightwellRemediationsOptions) { o.UpstreamVersion = ptr("1.0.0") }, 6},
		{"exact rebuild", func(o *ListLightwellRemediationsOptions) { o.ReleaseVersion = ptr(second) }, 1},
		{"unmirrored", func(o *ListLightwellRemediationsOptions) { o.ReleaseVersion = ptr("9.0.0-rhlw-9") }, 0},
		{"first CVE", func(o *ListLightwellRemediationsOptions) { o.CveID = ptr("CVE-2026-1234") }, 2},
		{"second CVE", func(o *ListLightwellRemediationsOptions) { o.CveID = ptr("CVE-2026-5678") }, 2},
		{"no carry forward", func(o *ListLightwellRemediationsOptions) {
			o.CveID, o.ReleaseVersion = ptr("CVE-2026-1234"), ptr(second)
		}, 0},
		{"combined", func(o *ListLightwellRemediationsOptions) {
			o.RepositoryUUID, o.PackageName, o.ReleaseVersion, o.CveID = &f.repo, ptr(coordinate), ptr(first), ptr("CVE-2026-1234")
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filtered := opts
			tc.update(&filtered)
			rows := f.list(filtered, tc.count)
			assert.Len(t, rows, int(tc.count))
			if tc.name == "combined" {
				require.Len(t, rows, 1)
				assert.Len(t, rows[0].Advisories, 2)
			}
		})
	}
	for offset := range 9 {
		page := opts
		page.Limit, page.Offset = 1, int32(offset)
		rows := f.list(page, 7)
		if offset < len(all) {
			require.Len(t, rows, 1)
			assert.Equal(t, all[offset], rows[0])
		} else {
			assert.Empty(t, rows)
		}
	}

	// The package CVE filters must use the same coordinate and exact-release associations.
	for _, resolved := range []bool{true, false} {
		versions := ListLightwellPackageVersionsOptions{
			Repository: &f.repo, EntitledFeatures: []string{f.feature}, Limit: 100,
		}
		want := []string{first, other}
		if resolved {
			versions.ResolvesCveID = ptr("CVE-2026-1234")
		} else {
			versions.VulnerableToCveID = ptr("CVE-2026-1234")
			want = []string{second, third}
		}
		rows, total, err := f.dao.ListPackageVersions(f.ctx, versions)
		require.NoError(t, err)
		assert.Equal(t, int64(2), total)
		got := make([]string, 0, len(rows))
		for _, row := range rows {
			assert.Equal(t, "org.example", row.Group)
			assert.Equal(t, "commons-lib", row.Name)
			got = append(got, row.Version)
		}
		assert.Equal(t, want, got)
	}

	// Removing mirror history does not reconstruct a release from its advisory.
	f.exec(`DELETE FROM lightwell_package_versions WHERE repository_configuration_uuid = $1 AND version = $2`, f.repo, first)
	assert.Len(t, f.list(opts, 3), 3)
	// Legacy rows retain the existing fallback when upstream metadata is missing.
	f.exec(`UPDATE lightwell_package_versions SET upstream_version = '' WHERE repository_configuration_uuid = $1`, f.repo)
	opts.ReleaseVersion, opts.UpstreamVersion = ptr(second), ptr(second)
	rows := f.list(opts, 1)
	require.Len(t, rows, 1)
	assert.Equal(t, second, rows[0].UpstreamVersion)
}

func TestMavenRemediationsConsecutiveRebuilds(t *testing.T) {
	// Producer records can abbreviate the advisory's upstream version while
	// preserving the full fixed release. Associations must use the latter.
	for _, advisoryVersion := range []string{"0.25.0", "0.25"} {
		t.Run(advisoryVersion, func(t *testing.T) {
			f := newRemediationFixture(t)
			f.repo = f.repository(config.ContentTypeMaven, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
			const coordinate = "org.example:compression"
			const first, second, third = "0.25.0.rhlw-00003", "0.25.0.rhlw-00004", "0.25.0.rhlw-00005"
			f.packagesWithGroup(f.repo, "org.example", "compression", first, second, third)
			upstream := map[string][]string{
				first:  {"CVE-2026-1234", "GHSA-aaaa-bbbb-cccc"},
				second: {"CVE-2026-5678", "GHSA-dddd-eeee-ffff"},
				third:  {"CVE-2026-1234", "CVE-2026-5678", "GHSA-aaaa-bbbb-cccc", "GHSA-dddd-eeee-ffff"},
			}
			for _, release := range []string{first, second, third} {
				id := f.advisory(f.repo, coordinate, "advisory-"+release, []string{release}, upstream[release])
				f.exec(`UPDATE lightwell_advisories SET package_version = $1 WHERE uuid = $2`, advisoryVersion, id)
			}
			opts := f.options()
			opts.Ecosystem, opts.RepositoryUUID, opts.PackageName = config.ContentTypeMaven, &f.repo, ptr(coordinate)
			opts.UpstreamVersion = ptr("0.25.0")
			for _, tc := range []struct {
				cve      string
				releases []string
			}{
				{"", []string{first, second, third}},
				{"CVE-2026-1234", []string{first, third}},
				{"CVE-2026-5678", []string{second, third}},
			} {
				filtered := opts
				if tc.cve != "" {
					filtered.CveID = &tc.cve
				}
				rows := f.list(filtered, int64(len(tc.releases)))
				require.Len(t, rows, len(tc.releases))
				for i, row := range rows {
					assert.Equal(t, tc.releases[i], row.ReleaseVersion)
					assert.Equal(t, "0.25.0", row.UpstreamVersion)
					require.Len(t, row.Advisories, 1)
					assert.Equal(t, "advisory-"+row.ReleaseVersion, row.Advisories[0].AdvisoryID)
					assert.Equal(t, upstream[row.ReleaseVersion], row.Advisories[0].Upstream)
				}
			}
		})
	}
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
	for _, ecosystem := range []string{config.ContentTypePython, config.ContentTypeMaven, config.ContentTypeNpm} {
		t.Run(ecosystem, func(t *testing.T) {
			excludedEcosystem := config.ContentTypeMaven
			if ecosystem == config.ContentTypeMaven {
				excludedEcosystem = config.ContentTypePython
			}
			packageName, group := "demo", ""
			switch ecosystem {
			case config.ContentTypeMaven:
				packageName, group = "org.example:demo", "org.example"
			case config.ContentTypeNpm:
				packageName, group = "@example/demo", "@example"
			}
			f := newRemediationFixture(t)
			if ecosystem != config.ContentTypePython {
				f.repo = f.repository(ecosystem, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
			}
			options := func() ListLightwellRemediationsOptions {
				o := f.options()
				o.Ecosystem = ecosystem
				return o
			}

			f.packagesWithGroup(f.repo, group, "demo", "1.0+rhlw.1")
			predisclosure := f.repository(ecosystem, "predisclosure", config.OriginLightwell, config.LightwellOrg, f.feature)
			f.packagesWithGroup(predisclosure, group, "demo", "1.0+rhlw.2")
			f.advisory(predisclosure, packageName, "predisclosure-fix", []string{"1.0+rhlw.2"}, []string{"CVE-2026-1234"})
			for _, tc := range []struct{ ecosystem, security, origin, org, feature string }{
				{ecosystem, "validated", config.OriginLightwell, config.LightwellOrg, f.feature},
				{ecosystem, "predisclosure", config.OriginLightwell, config.LightwellOrg, f.feature + "-other"},
				{excludedEcosystem, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature},
				{"unsupported", "remediated", config.OriginLightwell, config.LightwellOrg, f.feature},
				{ecosystem, "remediated", config.OriginExternal, config.LightwellOrg, f.feature},
				{ecosystem, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature + "-other"},
			} {
				repo := f.repository(tc.ecosystem, tc.security, tc.origin, tc.org, tc.feature)
				f.packagesWithGroup(repo, group, "demo", "1.0+rhlw.1")
			}
			deleted := f.repository(ecosystem, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
			f.packagesWithGroup(deleted, group, "demo", "1.0+rhlw.1")
			f.exec(`UPDATE repository_configurations SET deleted_at = NOW() WHERE uuid = $1`, deleted)
			demo := f.repository(ecosystem, "remediated", config.OriginLightwell, config.LightwellDemoOrg, f.feature)
			f.packagesWithGroup(demo, group, "demo", "1.0+rhlw.1")
			rows := f.list(options(), 2)
			require.Len(t, rows, 2)
			assert.ElementsMatch(t, []string{f.repo, predisclosure}, []string{rows[0].RepositoryUUID, rows[1].RepositoryUUID})
			opts := options()
			opts.RepositoryUUID = &predisclosure
			rows = f.list(opts, 1)
			require.Len(t, rows, 1)
			assert.Equal(t, ecosystem, rows[0].Ecosystem)
			assert.Equal(t, "1.0+rhlw.2", rows[0].ReleaseVersion)
			require.Len(t, rows[0].Advisories, 1)
			assert.Equal(t, "predisclosure-fix", rows[0].Advisories[0].AdvisoryID)
			opts = options()
			opts.Demo = true
			rows = f.list(opts, 1)
			require.Len(t, rows, 1)
			assert.Equal(t, demo, rows[0].RepositoryUUID)
			opts = options()
			opts.EntitledFeatures = nil
			assert.Empty(t, f.list(opts, 0))
			opts.EntitledFeatures = []string{"unentitled"}
			assert.Empty(t, f.list(opts, 0))
			opts = options()
			opts.RepositoryUUID = &deleted
			assert.Empty(t, f.list(opts, 0))
		})
	}
}

func TestRemediationsIgnoredRepositories(t *testing.T) {
	for _, ecosystem := range []string{config.ContentTypePython, config.ContentTypeMaven, config.ContentTypeNpm} {
		t.Run(ecosystem, func(t *testing.T) {
			packageName, group := "demo", ""
			switch ecosystem {
			case config.ContentTypeMaven:
				packageName, group = "org.example:demo", "org.example"
			case config.ContentTypeNpm:
				packageName, group = "@example/demo", "@example"
			}
			f := newRemediationFixture(t)
			if ecosystem != config.ContentTypePython {
				f.repo = f.repository(ecosystem, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
			}
			visible := f.repository(ecosystem, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
			for _, repo := range []string{f.repo, visible} {
				f.packagesWithGroup(repo, group, "demo", "1.0+rhlw.1")
				f.advisory(repo, packageName, "A", []string{"1.0+rhlw.1"}, []string{"CVE-2026-1234"})
			}
			demo := f.repository(ecosystem, "remediated", config.OriginLightwell, config.LightwellDemoOrg, f.feature)
			options := func() ListLightwellRemediationsOptions {
				o := f.options()
				o.Ecosystem = ecosystem
				return o
			}

			f.packagesWithGroup(demo, group, "demo", "1.0+rhlw.1")

			oldIgnored := config.Get().Options.LightwellIgnoreRepos
			t.Cleanup(func() { config.Get().Options.LightwellIgnoreRepos = oldIgnored })
			// Repository names in this fixture equal their configuration UUIDs. Match exact
			// names just as the repository list and importer do.
			config.Get().Options.LightwellIgnoreRepos = []string{f.repo + "-other"}
			assert.Len(t, f.list(options(), 2), 2)
			config.Get().Options.LightwellIgnoreRepos = []string{f.repo, demo}
			rows := f.list(options(), 1)
			require.Len(t, rows, 1)
			assert.Equal(t, visible, rows[0].RepositoryUUID)

			opts := options()
			opts.RepositoryUUID = &f.repo
			assert.Empty(t, f.list(opts, 0))
			opts = options()
			opts.CveID = ptr("CVE-2026-1234")
			rows = f.list(opts, 1)
			require.Len(t, rows, 1)
			assert.Equal(t, visible, rows[0].RepositoryUUID)
			opts.RepositoryUUID = &f.repo
			assert.Empty(t, f.list(opts, 0))
			opts = options()
			opts.Limit, opts.Offset = 1, 1
			assert.Empty(t, f.list(opts, 1))
			opts = options()
			opts.Demo = true
			assert.Empty(t, f.list(opts, 0))
		})
	}
}
