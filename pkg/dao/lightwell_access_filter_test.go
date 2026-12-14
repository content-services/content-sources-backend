package dao

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *LightwellPackageSuite) TestListPackagesRestrictedByLightwellAccess() {
	ctx, dao := s.dao()
	testID := fmt.Sprintf("lwaccess-%d", time.Now().UnixNano())
	validatedRepo, _ := s.createLightwellRepoWithFeature(ctx, testID+"-v", "lightwell-maven", "validated", config.ContentTypeMaven)
	predisclosureRepo, _ := s.createLightwellRepoWithFeature(ctx, testID+"-p", "lightwell-maven", "predisclosure", config.ContentTypeMaven)
	name := "com.example:" + testID
	s.createPackageWithVersions(ctx, validatedRepo, name, "com.example", []string{"1.0"}, []string{""}, []string{"pkg:maven/com.example/a@1.0"})
	s.createPackageWithVersions(ctx, predisclosureRepo, name, "com.example", []string{"2.0"}, []string{""}, []string{"pkg:maven/com.example/a@2.0"})

	listRepos := func(ctx context.Context, securityLevel *string) []string {
		rows, _, err := dao.ListPackages(ctx, ListLightwellPackagesOptions{
			Name: ptr(testID), SecurityLevel: securityLevel, EntitledFeatures: []string{"lightwell-maven"}, Limit: 100,
		})
		s.Require().NoError(err)
		repos := []string{}
		for _, r := range rows {
			repos = append(repos, r.RepositoryConfigurationUUID)
		}
		return repos
	}
	listVersionRepos := func(ctx context.Context) []string {
		rows, _, err := dao.ListPackageVersions(ctx, ListLightwellPackageVersionsOptions{
			Name: ptr(testID), EntitledFeatures: []string{"lightwell-maven"}, Limit: 100,
		})
		s.Require().NoError(err)
		repos := []string{}
		for _, r := range rows {
			repos = append(repos, r.RepositoryConfigurationUUID)
		}
		return repos
	}

	novelCtx := lightwellAccessCtx(rbac.PermLightwellNovelRead)
	vrCtx := lightwellAccessCtx(rbac.PermLightwellRebuildsRead, rbac.PermLightwellBackportsRead)

	s.ElementsMatch([]string{validatedRepo, predisclosureRepo}, listRepos(ctx, nil), "no access in context is unrestricted")
	s.ElementsMatch([]string{predisclosureRepo}, listRepos(novelCtx, nil))
	s.ElementsMatch([]string{validatedRepo}, listRepos(vrCtx, nil))
	s.Empty(listRepos(vrCtx, ptr("predisclosure")), "a security_level filter cannot widen access")

	s.ElementsMatch([]string{validatedRepo, predisclosureRepo}, listVersionRepos(ctx))
	s.ElementsMatch([]string{predisclosureRepo}, listVersionRepos(novelCtx))
	s.ElementsMatch([]string{validatedRepo}, listVersionRepos(vrCtx))
}

func (s *LightwellAdvisorySuite) createCommittedLightwellRepoConfigWithSecurity(name, featureName, securityLevel string) string {
	repo := models.Repository{
		Origin:                  config.OriginLightwell,
		ContentType:             config.ContentTypeMaven,
		SecurityLevel:           securityLevel,
		LastIntrospectionStatus: config.StatusValid,
	}
	s.Require().NoError(db.DB.Create(&repo).Error)
	repoConfig := models.RepositoryConfiguration{
		Name:           name,
		OrgID:          config.LightwellOrg,
		RepositoryUUID: repo.UUID,
		FeatureName:    featureName,
	}
	s.Require().NoError(db.DB.Create(&repoConfig).Error)
	s.T().Cleanup(func() {
		_ = db.DB.Where("repository_configuration_uuid = ?", repoConfig.UUID).Delete(&models.LightwellAdvisory{}).Error
		_ = db.DB.Where("uuid = ?", repoConfig.UUID).Delete(&models.RepositoryConfiguration{}).Error
		_ = db.DB.Where("uuid = ?", repo.UUID).Delete(&models.Repository{}).Error
	})
	return repoConfig.UUID
}

func (s *LightwellAdvisorySuite) TestListAdvisoriesRestrictedByLightwellAccess() {
	s.Require().NotNil(db.LightwellQueries)
	daoImpl := GetDaoRegistry(db.DB).LightwellAdvisory
	suffix := time.Now().UnixNano()
	remediatedRepo := fmt.Sprintf("lightwell/java/access-remediated-%d", suffix)
	predisclosureRepo := fmt.Sprintf("lightwell/java/access-predisclosure-%d", suffix)
	remediatedUUID := s.createCommittedLightwellRepoConfigWithSecurity(remediatedRepo, "lightwell-network", "remediated")
	predisclosureUUID := s.createCommittedLightwellRepoConfigWithSecurity(predisclosureRepo, "lightwell-network", "predisclosure")

	pkg := fmt.Sprintf("com.example:access-filter-%d", suffix)
	s.Require().NoError(daoImpl.SyncForRepository(context.Background(), remediatedUUID, remediatedRepo, []LightwellAdvisoryInput{
		{AdvisoryID: "x_RHLW-CVE-2026-1001-1.0.0", PackageName: pkg, PackageVersion: "1.0.0", Checksum: "rem-1", FixedVersions: []string{"1.0.0.rhlw-00001"}},
	}))
	s.Require().NoError(daoImpl.SyncForRepository(context.Background(), predisclosureUUID, predisclosureRepo, []LightwellAdvisoryInput{
		{AdvisoryID: "x_RHLW-CVE-2026-1002-1.0.0", PackageName: pkg, PackageVersion: "1.0.0", Checksum: "pre-1", FixedVersions: []string{"1.0.0.rhlw-00001"}},
	}))

	listRepos := func(ctx context.Context) []string {
		data, _, err := daoImpl.ListAdvisories(ctx, ListLightwellAdvisoriesOptions{
			PackageName: &pkg, EntitledFeatures: []string{"lightwell-network"}, Limit: 100,
		})
		s.Require().NoError(err)
		repos := []string{}
		for _, a := range data {
			repos = append(repos, a.Repository)
		}
		return repos
	}

	s.ElementsMatch([]string{remediatedRepo, predisclosureRepo}, listRepos(context.Background()))
	s.ElementsMatch([]string{remediatedRepo}, listRepos(lightwellAccessCtx(rbac.PermLightwellRebuildsRead, rbac.PermLightwellBackportsRead)))
	s.ElementsMatch([]string{predisclosureRepo}, listRepos(lightwellAccessCtx(rbac.PermLightwellNovelRead)))
	s.Empty(listRepos(lightwellAccessCtx(rbac.PermLightwellRebuildsRead)))
}

func TestRemediationsRestrictedByLightwellAccess(t *testing.T) {
	f := newRemediationFixture(t)
	predisclosure := f.repository(config.ContentTypePython, "predisclosure", config.OriginLightwell, config.LightwellOrg, f.feature)
	f.packages(f.repo, "access-lib", "1.0+rhlw.1")
	f.packages(predisclosure, "access-lib", "2.0+rhlw.1")

	repos := func(ctx context.Context) []string {
		rows, _, err := f.dao.ListRemediations(ctx, f.options())
		require.NoError(t, err)
		out := []string{}
		for _, r := range rows {
			out = append(out, r.RepositoryUUID)
		}
		return out
	}

	assert.ElementsMatch(t, []string{f.repo, predisclosure}, repos(f.ctx))
	assert.ElementsMatch(t, []string{f.repo}, repos(lightwellAccessCtx(rbac.PermLightwellBackportsRead)))
	assert.ElementsMatch(t, []string{predisclosure}, repos(lightwellAccessCtx(rbac.PermLightwellNovelRead)))
	assert.Empty(t, repos(lightwellAccessCtx(rbac.PermLightwellRebuildsRead)), "validated repos never have remediations")
}
