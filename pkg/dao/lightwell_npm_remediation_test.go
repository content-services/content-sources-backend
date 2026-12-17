package dao

import (
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Release formats here are synthetic; producer formats still need verification.
func TestNpmRemediationsExactAssociations(t *testing.T) {
	f := newRemediationFixture(t)
	f.repo = f.repository(config.ContentTypeNpm, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	const first, second, third, other = "1.0.0+rhlw.1", "1.0.0+rhlw.2", "1.0.0+rhlw.3", "2.0.0+rhlw.1"
	const fullName = "@example/commons-lib"
	f.packagesWithGroup(f.repo, "@example", "commons-lib", first, second, third, other)
	f.packagesWithGroup(f.repo, "@other", "commons-lib", first)
	f.packagesWithGroup(f.repo, "@Example", "commons-lib", first)
	f.packagesWithGroup(f.repo, "@example", "Commons-Lib", first)
	f.packagesWithGroup(f.repo, "@example", "empty")
	f.advisory(f.repo, fullName, "A", []string{first, other, "9.0.0+rhlw.9"}, []string{"CVE-2026-1234", "CVE-2026-5678"})
	f.advisory(f.repo, fullName, "B", []string{first}, []string{})
	f.advisory(f.repo, "@other/commons-lib", "other-group", []string{second}, []string{"CVE-other-group"})
	f.advisory(f.repo, "commons-lib", "unscoped-advisory", []string{third}, []string{"CVE-unscoped-advisory"})
	f.advisory(f.repo, fullName, "upstream-only", []string{"1.0.0"}, []string{})
	derived := f.advisory(f.repo, fullName, "derived+rhlw.3", []string{}, []string{})
	f.exec(`INSERT INTO lightwell_advisory_releases (advisory_uuid, release_version, rhlw_baseline) VALUES ($1, $2, 3)`, derived, third)
	otherRepo := f.repository(config.ContentTypeNpm, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
	f.advisory(otherRepo, fullName, "wrong-repo", []string{second}, []string{"CVE-2026-1234"})

	opts := f.options()
	opts.Ecosystem = config.ContentTypeNpm
	all := f.list(opts, 7)
	require.Len(t, all, 7)
	for _, row := range all {
		assert.Equal(t, config.ContentTypeNpm, row.Ecosystem)
		assert.Equal(t, f.repo, row.RepositoryUUID)
		if row.PackageName == fullName && (row.ReleaseVersion == first || row.ReleaseVersion == other) {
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
		{"fullName", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr(fullName) }, 4},
		{"other scope", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("@other/commons-lib") }, 1},
		{"scope case", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("@Example/commons-lib") }, 1},
		{"name case", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("@example/Commons-Lib") }, 1},
		{"unscoped filter", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("commons-lib") }, 0},
		{"no normalization", func(o *ListLightwellRemediationsOptions) { o.PackageName = ptr("@EXAMPLE/commons_lib") }, 0},
		{"upstream", func(o *ListLightwellRemediationsOptions) { o.UpstreamVersion = ptr("1.0.0") }, 6},
		{"exact rebuild", func(o *ListLightwellRemediationsOptions) { o.ReleaseVersion = ptr(second) }, 1},
		{"unmirrored", func(o *ListLightwellRemediationsOptions) { o.ReleaseVersion = ptr("9.0.0+rhlw.9") }, 0},
		{"first CVE", func(o *ListLightwellRemediationsOptions) { o.CveID = ptr("CVE-2026-1234") }, 2},
		{"second CVE", func(o *ListLightwellRemediationsOptions) { o.CveID = ptr("CVE-2026-5678") }, 2},
		{"no carry forward", func(o *ListLightwellRemediationsOptions) {
			o.CveID, o.ReleaseVersion = ptr("CVE-2026-1234"), ptr(second)
		}, 0},
		{"combined", func(o *ListLightwellRemediationsOptions) {
			o.RepositoryUUID, o.PackageName, o.ReleaseVersion, o.CveID = &f.repo, ptr(fullName), ptr(first), ptr("CVE-2026-1234")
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

	// The package CVE filters must use the same full name and exact-release associations.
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
			assert.Equal(t, "@example", row.Group)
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

func TestNpmRemediationsUnscopedIdentity(t *testing.T) {
	for _, group := range []string{"-", ""} {
		t.Run("group="+group, func(t *testing.T) {
			f := newRemediationFixture(t)
			f.repo = f.repository(config.ContentTypeNpm, "remediated", config.OriginLightwell, config.LightwellOrg, f.feature)
			const first, second, alternate = "1.0.0-rhlw.1", "1.0.0-rhlw.2", "1.0.0+rhlw.1"
			f.packagesWithGroup(f.repo, group, "demo-lib", first, second, alternate)
			f.packagesWithGroup(f.repo, "@example", "demo-lib", first)
			f.packagesWithGroup(f.repo, group, "demo.lib", first)
			f.packagesWithGroup(f.repo, group, "demo_lib", first)
			f.advisory(f.repo, "demo-lib", "unscoped", []string{first}, []string{"CVE-unscoped"})
			f.advisory(f.repo, "@example/demo-lib", "scoped", []string{first}, []string{"CVE-scoped"})
			opts := f.options()
			opts.Ecosystem, opts.PackageName = config.ContentTypeNpm, ptr("demo-lib")
			rows := f.list(opts, 3)
			require.Len(t, rows, 3)
			for _, row := range rows {
				assert.Equal(t, "demo-lib", row.PackageName)
				if row.ReleaseVersion == first {
					require.Len(t, row.Advisories, 1)
					assert.Equal(t, "unscoped", row.Advisories[0].AdvisoryID)
				} else {
					assert.Empty(t, row.Advisories)
				}
			}
			opts.CveID = ptr("CVE-unscoped")
			rows = f.list(opts, 1)
			require.Len(t, rows, 1)
			assert.Equal(t, first, rows[0].ReleaseVersion)
			opts.CveID = ptr("CVE-scoped")
			assert.Empty(t, f.list(opts, 0))
			opts.CveID, opts.PackageName = nil, ptr("-/demo-lib")
			assert.Empty(t, f.list(opts, 0))
			opts.PackageName = ptr("%40example%2Fdemo-lib")
			assert.Empty(t, f.list(opts, 0))

			for _, resolved := range []bool{true, false} {
				versions := ListLightwellPackageVersionsOptions{Repository: &f.repo, EntitledFeatures: []string{f.feature}, Limit: 100}
				want := []string{first}
				if resolved {
					versions.ResolvesCveID = ptr("CVE-unscoped")
				} else {
					versions.VulnerableToCveID = ptr("CVE-unscoped")
					want = []string{alternate, second}
				}
				rows, total, err := f.dao.ListPackageVersions(f.ctx, versions)
				require.NoError(t, err)
				assert.Equal(t, int64(len(want)), total)
				got := []string{}
				for _, row := range rows {
					assert.Equal(t, group, row.Group)
					assert.Equal(t, "demo-lib", row.Name)
					got = append(got, row.Version)
				}
				assert.Equal(t, want, got)
			}
		})
	}
}
