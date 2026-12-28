package dao

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/seeds"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/content-services/tang/pkg/tangy"
	"github.com/content-services/yummy/pkg/yum"
	zest "github.com/content-services/zest/release/v2026"
	uuid2 "github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

type SnapshotsSuite struct {
	*DaoSuite
}

func TestSnapshotsSuite(t *testing.T) {
	m := DaoSuite{}
	r := SnapshotsSuite{DaoSuite: &m}
	suite.Run(t, &r)
}

var testContentPath = "http://pulp-content/pulp/content"

func (s *SnapshotsSuite) createSnapshotAtSpecifiedTime(rConfig models.RepositoryConfiguration, CreatedAt time.Time) models.Snapshot {
	t := s.T()
	tx := s.tx

	snap := models.Snapshot{
		Base:                        models.Base{CreatedAt: CreatedAt},
		VersionHref:                 "/pulp/version",
		PublicationHref:             "/pulp/publication",
		DistributionPath:            fmt.Sprintf("/path/to/%v", uuid2.NewString()),
		RepositoryConfigurationUUID: rConfig.UUID,
		ContentCounts:               models.ContentCountsType{"rpm.package": int64(3), "rpm.advisory": int64(1)},
		AddedCounts:                 models.ContentCountsType{"rpm.package": int64(1), "rpm.advisory": int64(3)},
		RemovedCounts:               models.ContentCountsType{"rpm.package": int64(2), "rpm.advisory": int64(2)},
	}

	sDao := GetSnapshotDao(tx)
	err := sDao.Create(context.Background(), &snap)
	assert.NoError(t, err)
	return snap
}

func (s *SnapshotsSuite) createTemplate(orgID string, rConfigs ...models.RepositoryConfiguration) api.TemplateResponse {
	t := s.T()
	tx := s.tx

	var repoUUIDs []string
	for _, repo := range rConfigs {
		repoUUIDs = append(repoUUIDs, repo.UUID)
		createSnapshot(t, tx, repo)
	}

	timeNow := time.Now()
	reqTemplate := api.TemplateRequest{
		Name:            utils.Ptr("template test"),
		Description:     utils.Ptr("template test description"),
		RepositoryUUIDS: repoUUIDs,
		Arch:            utils.Ptr(config.AARCH64),
		Version:         utils.Ptr(config.El8),
		Date:            (*api.EmptiableDate)(&timeNow),
		OrgID:           &orgID,
		UseLatest:       utils.Ptr(false),
	}

	tDao := templateDaoImpl{db: tx}
	template, err := tDao.Create(context.Background(), reqTemplate)
	assert.NoError(t, err)
	return template
}

func (s *SnapshotsSuite) TestCreateAndList() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockFsClient := feature_service_client.NewMockFeatureServiceClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient, fsClient: mockFsClient}

	if config.Get().Features.Snapshots.Enabled {
		mockPulpClient.WithDomainMock().On("GetContentPath").Return(testContentPath, nil)
	} else {
		mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	}

	repoDaoImpl := repositoryConfigDaoImpl{db: tx, yumRepo: &yum.MockYumRepository{}, pulpClient: mockPulpClient, fsClient: mockFsClient}
	rConfig := createRepository(t, tx, "", false)

	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
	}

	snap := createSnapshot(t, tx, rConfig)

	mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), rConfig.OrgID).Return([]string{}, nil)
	collection, total, err := sDao.List(ctx, rConfig.OrgID, rConfig.UUID, pageData, filterData)

	repository, _ := repoDaoImpl.fetchRepoConfig(ctx, rConfig.OrgID, rConfig.UUID, false)
	repositoryList, repoCount, _ := repoDaoImpl.List(ctx, rConfig.OrgID, api.PaginationData{Limit: -1}, api.FilterData{Origin: "external"})

	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 1, len(collection.Data))
	if len(collection.Data) > 0 {
		assert.Equal(t, snap.RepositoryPath, collection.Data[0].RepositoryPath)
		assert.Equal(t, snap.ContentCounts, models.ContentCountsType(collection.Data[0].ContentCounts))
		assert.Equal(t, snap.AddedCounts, models.ContentCountsType(collection.Data[0].AddedCounts))
		assert.Equal(t, snap.RemovedCounts, models.ContentCountsType(collection.Data[0].RemovedCounts))
		assert.False(t, collection.Data[0].CreatedAt.IsZero())
		// Check that the repositoryConfig has the appropriate values
		assert.Equal(t, snap.UUID, repository.LastSnapshotUUID)
		assert.EqualValues(t, snap.AddedCounts, repository.LastSnapshot.AddedCounts)
		assert.EqualValues(t, snap.RemovedCounts, repository.LastSnapshot.RemovedCounts)
		// Check that the list repositoryConfig has the appropriate values
		assert.Equal(t, int64(1), repoCount)
		assert.Equal(t, snap.UUID, repositoryList.Data[0].LastSnapshotUUID)
		assert.EqualValues(t, snap.AddedCounts, repositoryList.Data[0].LastSnapshot.AddedCounts)
		assert.EqualValues(t, snap.RemovedCounts, repositoryList.Data[0].LastSnapshot.RemovedCounts)
	}
}

func (s *SnapshotsSuite) TestCreateAndListRedHatRepo() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockFsClient := feature_service_client.NewMockFeatureServiceClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient, fsClient: mockFsClient}

	if config.Get().Features.Snapshots.Enabled {
		mockPulpClient.WithDomainMock().On("GetContentPath").Return(testContentPath, nil)
	} else {
		mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	}

	repoDao := repositoryConfigDaoImpl{db: tx, yumRepo: &yum.MockYumRepository{}, pulpClient: mockPulpClient, fsClient: mockFsClient}

	redhatRepositoryConfig := createRepository(t, tx, "", true)
	redhatSnap := createSnapshot(t, tx, redhatRepositoryConfig)

	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
	}

	mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), "ShouldNotMatter").Return([]string{}, nil)
	collection, total, err := sDao.List(context.Background(), "ShouldNotMatter", redhatRepositoryConfig.UUID, pageData, filterData)
	assert.NoError(t, err)

	repository, err := repoDao.fetchRepoConfig(context.Background(), "ShouldNotMatter", redhatRepositoryConfig.UUID, true)
	assert.NoError(t, err)

	repositoryList, repoCount, err := repoDao.List(context.Background(), "ShouldNotMatter", api.PaginationData{Limit: -1}, api.FilterData{Origin: config.OriginRedHat, Name: redhatRepositoryConfig.Name})
	assert.NoError(t, err)

	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 1, len(collection.Data))
	if len(collection.Data) > 0 {
		assert.Equal(t, redhatSnap.RepositoryPath, collection.Data[0].RepositoryPath)
		assert.Equal(t, redhatSnap.ContentCounts, models.ContentCountsType(collection.Data[0].ContentCounts))
		assert.Equal(t, redhatSnap.AddedCounts, models.ContentCountsType(collection.Data[0].AddedCounts))
		assert.Equal(t, redhatSnap.RemovedCounts, models.ContentCountsType(collection.Data[0].RemovedCounts))
		assert.False(t, collection.Data[0].CreatedAt.IsZero())
		// Check that the repositoryConfig has the appropriate values
		assert.Equal(t, redhatSnap.UUID, repository.LastSnapshotUUID)
		assert.EqualValues(t, redhatSnap.AddedCounts, repository.LastSnapshot.AddedCounts)
		assert.EqualValues(t, redhatSnap.RemovedCounts, repository.LastSnapshot.RemovedCounts)
		// Check that the list repositoryConfig has the appropriate values
		assert.Equal(t, int64(1), repoCount)
		assert.Equal(t, redhatSnap.UUID, repositoryList.Data[0].LastSnapshotUUID)
		assert.EqualValues(t, redhatSnap.AddedCounts, repositoryList.Data[0].LastSnapshot.AddedCounts)
		assert.EqualValues(t, redhatSnap.RemovedCounts, repositoryList.Data[0].LastSnapshot.RemovedCounts)
	}
}

func (s *SnapshotsSuite) TestListNoSnapshots() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)

	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
	}

	testRepository := models.Repository{
		URL:                    "https://example.com",
		LastIntrospectionTime:  nil,
		LastIntrospectionError: nil,
	}
	err := tx.Create(&testRepository).Error
	assert.NoError(t, err)

	rConfig := models.RepositoryConfiguration{
		Name:           "toSnapshot",
		OrgID:          "someOrg",
		RepositoryUUID: testRepository.UUID,
	}

	err = tx.Create(&rConfig).Error
	assert.NoError(t, err)

	collection, total, err := sDao.List(context.Background(), rConfig.OrgID, rConfig.UUID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(0), total)
	assert.Equal(t, 0, len(collection.Data))
}

func (s *SnapshotsSuite) TestListPageLimit() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDaoImpl := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)

	rConfig := createRepository(t, tx, "", false)
	pageData := api.PaginationData{
		Limit:  10,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
	}

	for i := 0; i < 11; i++ {
		createSnapshot(t, tx, rConfig)
	}

	collection, total, err := sDaoImpl.List(context.Background(), rConfig.OrgID, rConfig.UUID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(11), total)
	assert.Equal(t, 10, len(collection.Data))
}

func (s *SnapshotsSuite) TestListNotFound() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)

	rConfig := createRepository(t, tx, "", false)
	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
	}

	createSnapshot(t, tx, rConfig)

	collection, total, err := sDao.List(context.Background(), rConfig.OrgID, "bad-uuid", pageData, filterData)
	assert.Error(t, err)
	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
	assert.Equal(t, int64(0), total)
	assert.Equal(t, 0, len(collection.Data))
}

func (s *SnapshotsSuite) TestListNotFoundBadOrgId() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)

	testRepository := models.Repository{
		URL:                    "https://example.com",
		LastIntrospectionTime:  nil,
		LastIntrospectionError: nil,
	}
	err := tx.Create(&testRepository).Error
	assert.NoError(t, err)

	rConfig := models.RepositoryConfiguration{
		Name:           "toSnapshot",
		OrgID:          "not-banana-id",
		RepositoryUUID: testRepository.UUID,
	}

	err = tx.Create(&rConfig).Error
	assert.NoError(t, err)

	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
	}

	createSnapshot(t, tx, rConfig)

	collection, total, err := sDao.List(context.Background(), "bad-banana-id", rConfig.UUID, pageData, filterData)
	assert.Error(t, err)
	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
	assert.Equal(t, int64(0), total)
	assert.Equal(t, 0, len(collection.Data))
	assert.ErrorContains(t, err, "Repository with UUID "+rConfig.UUID+" not found")
}

func (s *SnapshotsSuite) TestFetchForRepoUUID() {
	t := s.T()
	tx := s.tx

	repoConfig := createRepository(t, tx, "", false)
	createSnapshot(t, tx, repoConfig)

	sDao := GetSnapshotDao(tx)
	snaps, err := sDao.FetchForRepoConfigUUID(context.Background(), repoConfig.UUID, false)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(snaps))
	assert.Equal(t, snaps[0].RepositoryConfigurationUUID, repoConfig.UUID)

	assert.NoError(t, tx.Delete(&snaps[0]).Error)

	snaps, err = sDao.FetchForRepoConfigUUID(context.Background(), repoConfig.UUID, false)
	assert.NoError(t, err)
	assert.Equal(t, 0, len(snaps))

	snaps, err = sDao.FetchForRepoConfigUUID(context.Background(), repoConfig.UUID, true)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(snaps))
}

func (s *SnapshotsSuite) TestFetchLatestSnapshot() {
	t := s.T()
	tx := s.tx

	repoConfig := createRepository(t, tx, "", false)
	createSnapshot(t, tx, repoConfig)
	latestSnapshot := createSnapshot(t, tx, repoConfig)

	sDao := GetSnapshotDao(tx)
	response, err := sDao.FetchLatestSnapshot(context.Background(), repoConfig.UUID)
	assert.NoError(t, err)
	// Need to truncate because PostgreSQL has microsecond precision
	assert.True(t, latestSnapshot.Base.CreatedAt.Truncate(time.Microsecond).Equal(response.CreatedAt))
	assert.Equal(t, latestSnapshot.RepositoryPath, response.RepositoryPath)
}

func (s *SnapshotsSuite) TestFetchLatestSnapshotForDistributionPartnerUsesPublished() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "dist latest partner", true)

	publishedOlder := createPublishedSnapshot(t, tx, repoConfig)
	_ = createSnapshot(t, tx, repoConfig) // newer unpublished

	overall, err := sDao.FetchLatestSnapshotModel(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.NotEqual(t, publishedOlder.UUID, overall.UUID)
	assert.False(t, overall.Published)

	forDist, err := sDao.FetchLatestSnapshotForDistribution(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.Equal(t, publishedOlder.UUID, forDist.UUID)
	assert.True(t, forDist.Published)

	// API FetchLatestSnapshot follows distribution semantics for partner repos
	apiSnap, err := sDao.FetchLatestSnapshot(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.Equal(t, publishedOlder.UUID, apiSnap.UUID)
	assert.True(t, apiSnap.Published)
}

func (s *SnapshotsSuite) TestFetchLatestSnapshotForDistributionNonPartnerUsesOverall() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createRepository(t, tx, "", false)
	createSnapshot(t, tx, repoConfig)
	latest := createSnapshot(t, tx, repoConfig)

	forDist, err := sDao.FetchLatestSnapshotForDistribution(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.Equal(t, latest.UUID, forDist.UUID)
}

func (s *SnapshotsSuite) TestFetchLatestSnapshotForDistributionPartnerNoPublished() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "dist latest no published", true)
	createSnapshot(t, tx, repoConfig)

	_, err := sDao.FetchLatestSnapshotForDistribution(ctx, repoConfig.UUID)
	assert.Error(t, err)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func (s *SnapshotsSuite) TestFetchLatestPublishedSnapshotModel() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "latest published", true)

	publishedOlder := createPublishedSnapshot(t, tx, repoConfig)
	_ = createSnapshot(t, tx, repoConfig) // newer unpublished

	latestOverall, err := sDao.FetchLatestSnapshotModel(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.NotEqual(t, publishedOlder.UUID, latestOverall.UUID)
	assert.False(t, latestOverall.Published)

	latestPublished, err := sDao.FetchLatestPublishedSnapshotModel(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.Equal(t, publishedOlder.UUID, latestPublished.UUID)
	assert.True(t, latestPublished.Published)

	unpublishedOnly := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "no published", true)
	createSnapshot(t, tx, unpublishedOnly)
	_, err = sDao.FetchLatestPublishedSnapshotModel(ctx, unpublishedOnly.UUID)
	assert.Error(t, err)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func (s *SnapshotsSuite) TestFetchSnapshotsByDateAndRepository() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)

	repoConfig := createRepository(t, tx, "", false)
	baseTime := time.Now()
	s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(-time.Hour*30)) // Before Date
	second := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime)          // Target Date
	s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(time.Hour*1))   // After Date

	request := api.ListSnapshotByDateRequest{}

	request.Date = second.CreatedAt.Add(time.Minute * 31)

	request.RepositoryUUIDS = []string{repoConfig.UUID}

	response, err := sDao.FetchSnapshotsByDateAndRepository(context.Background(), repoConfig.OrgID, request)

	assert.NoError(t, err)
	assert.Equal(t, 1, len(response.Data))
	assert.Equal(t, false, response.Data[0].IsAfter)
	assert.Equal(t, second.UUID, response.Data[0].Match.UUID)
	assert.Equal(t, second.CreatedAt.Day(), response.Data[0].Match.CreatedAt.Day())
	assert.NotEmpty(t, response.Data[0].Match.URL)
}

func (s *SnapshotsSuite) TestFetchSnapshotsModelByDateAndRepositoryNew() {
	t := s.T()
	tx := s.tx

	repoConfig := createRepository(t, tx, "", false)
	baseTime := time.Now()
	first := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(-time.Hour*30)) // Before Date
	second := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime)                   // Target Date
	third := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(time.Hour*1))   // After Date

	sDao := GetSnapshotDao(tx)
	// Exact match to second
	response, err := sDao.FetchSnapshotsModelByDateAndRepository(context.Background(), repoConfig.OrgID, api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{repoConfig.UUID},
		Date:            second.CreatedAt.Add(time.Second * 1),
	})
	assert.NoError(t, err)
	assert.Equal(t, 1, len(response))
	assert.Equal(t, second.UUID, response[0].UUID)

	// 31 minutes after should still use second
	response, err = sDao.FetchSnapshotsModelByDateAndRepository(context.Background(), repoConfig.OrgID, api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{repoConfig.UUID},
		Date:            second.CreatedAt.Add(time.Minute * 31),
	})
	assert.NoError(t, err)
	assert.Equal(t, 1, len(response))
	assert.Equal(t, second.UUID, response[0].UUID)

	// 31 minutes after should still use second, but specify EDT time
	tz, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	response, err = sDao.FetchSnapshotsModelByDateAndRepository(context.Background(), repoConfig.OrgID, api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{repoConfig.UUID},
		Date:            second.Base.CreatedAt.Add(time.Minute * 31).In(tz),
	})
	assert.NoError(t, err)
	assert.Equal(t, 1, len(response))
	assert.Equal(t, second.UUID, response[0].UUID)

	// 1 minute before should use first
	response, err = sDao.FetchSnapshotsModelByDateAndRepository(context.Background(), repoConfig.OrgID, api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{repoConfig.UUID},
		Date:            second.CreatedAt.Add(time.Minute * -1),
	})
	assert.NoError(t, err)
	assert.Equal(t, 1, len(response))
	assert.Equal(t, first.UUID, response[0].UUID)

	// 2 hours after should use third
	response, err = sDao.FetchSnapshotsModelByDateAndRepository(context.Background(), repoConfig.OrgID, api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{repoConfig.UUID},
		Date:            second.CreatedAt.Add(time.Minute * 120),
	})
	assert.NoError(t, err)
	assert.Equal(t, 1, len(response))
	assert.Equal(t, third.UUID, response[0].UUID)
}

func (s *SnapshotsSuite) TestFetchSnapshotsByDateAndRepositoryMulti() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)

	repoConfig := createRepository(t, tx, "", false)
	repoConfig2 := createRepository(t, tx, "", false)
	redhatRepo := createRepository(t, tx, "", true)

	baseTime := time.Now()
	s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(-time.Hour*24)) // Before Date
	target1 := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime)         // Closest to Target Date
	s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(time.Hour*24))  // After Date

	target2 := s.createSnapshotAtSpecifiedTime(repoConfig2, baseTime.Add(time.Hour*30)) // Target Date with IsAfter = true
	s.createSnapshotAtSpecifiedTime(repoConfig2, baseTime.Add(time.Hour*70))            // After Date
	s.createSnapshotAtSpecifiedTime(repoConfig2, baseTime.Add(time.Hour*90))            // After Date

	s.createSnapshotAtSpecifiedTime(redhatRepo, baseTime.Add(-time.Hour*600))            // Before Date
	s.createSnapshotAtSpecifiedTime(redhatRepo, baseTime.Add(-time.Hour*200))            // Before Date
	target3 := s.createSnapshotAtSpecifiedTime(redhatRepo, baseTime.Add(-time.Hour*100)) // Closest to Target Date

	request := api.ListSnapshotByDateRequest{}
	request.Date = target1.CreatedAt

	request.RepositoryUUIDS = []string{
		repoConfig.UUID,
		repoConfig2.UUID,
		redhatRepo.UUID,
	}

	fullRepsonse, err := sDao.FetchSnapshotsByDateAndRepository(context.Background(), repoConfig.OrgID, request)
	response := fullRepsonse.Data
	assert.NoError(t, err)
	assert.Equal(t, 3, len(response))
	// target 1
	assert.Equal(t, false, response[0].IsAfter)
	assert.Equal(t, target1.UUID, response[0].Match.UUID)
	// We have to round to the nearest second as go times are at a different precision than postgresql times and won't be exactly equal
	assert.Equal(t, target1.CreatedAt.Round(time.Second), response[0].Match.CreatedAt.Round(time.Second))

	// target 2
	assert.Equal(t, true, response[1].IsAfter)
	assert.Equal(t, target2.UUID, response[1].Match.UUID)
	assert.Equal(t, target2.CreatedAt.Round(time.Second), response[1].Match.CreatedAt.Round(time.Second))

	// target 3 < RedHat repo before the expected date
	assert.Equal(t, false, response[2].IsAfter)
	assert.Equal(t, target3.UUID, response[2].Match.UUID)
	assert.Equal(t, target3.CreatedAt.Round(time.Second), response[2].Match.CreatedAt.Round(time.Second))
}

func (s *SnapshotsSuite) TestFetchSnapshotsByDateAndRepositoryNotFound() {
	t := s.T()
	tx := s.tx

	request := api.ListSnapshotByDateRequest{}
	request.Date = time.Now()
	invalidUUID, _ := uuid2.NewUUID()

	request.RepositoryUUIDS = []string{
		invalidUUID.String(),
	}

	sDao := GetSnapshotDao(tx)
	_, err := sDao.FetchSnapshotsByDateAndRepository(context.Background(), orgIDTest, request)
	assert.Error(t, err)
	assert.Equal(t, err.Error(), "One or more repository UUIDs was invalid.")
}

func (s *SnapshotsSuite) TestListByTemplate() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)

	repoConfig := createRepository(t, tx, "Last", false)
	repoConfig2 := createRepository(t, tx, "First", false)
	redhatRepo := createRepository(t, tx, "", true)
	template := s.createTemplate(repoConfig.OrgID, repoConfig, repoConfig2, redhatRepo)
	template.RepositoryUUIDS = []string{repoConfig.UUID, repoConfig2.UUID, redhatRepo.UUID}

	baseTime := time.Now()
	t1b := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(-time.Hour*30)) // Before Date
	t1 := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime)                     // Closest to Target Date
	t1a := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(time.Hour*30))  // After Date

	t2 := s.createSnapshotAtSpecifiedTime(repoConfig2, baseTime.Add(time.Hour*30))   // Target Date with IsAfter = true
	t2a := s.createSnapshotAtSpecifiedTime(repoConfig2, baseTime.Add(time.Hour*70))  // After Date
	t2aa := s.createSnapshotAtSpecifiedTime(repoConfig2, baseTime.Add(time.Hour*90)) // After Date

	s.createSnapshotAtSpecifiedTime(redhatRepo, baseTime.Add(-time.Hour*600))       // Before Date
	s.createSnapshotAtSpecifiedTime(redhatRepo, baseTime.Add(-time.Hour*200))       // Before Date
	t3 := s.createSnapshotAtSpecifiedTime(redhatRepo, baseTime.Add(-time.Hour*100)) // Closest to Target Date

	const NonRedHatRepoSearch = "to"
	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
		SortBy: "repository_name:desc",
	}

	tDao := templateDaoImpl{db: tx}
	err := tDao.UpdateSnapshots(context.Background(), template.UUID, template.RepositoryUUIDS, []models.Snapshot{t1, t2, t3})
	assert.NoError(t, err)

	snapshots, totalSnapshots, err := sDao.ListByTemplate(context.Background(), repoConfig.OrgID, template, NonRedHatRepoSearch, pageData)

	assert.NoError(t, err)
	assert.Equal(t, 2, len(snapshots.Data))
	assert.Equal(t, int64(2), totalSnapshots)

	// target 1
	assert.True(t, snapshots.Data[0].CreatedAt.After(t1b.CreatedAt))
	assert.True(t, snapshots.Data[0].CreatedAt.Before(t1a.CreatedAt))
	assert.True(t, bytes.Contains([]byte(snapshots.Data[0].RepositoryName), []byte("Last")))
	assert.Equal(t, t1.CreatedAt.Day(), snapshots.Data[0].CreatedAt.Day())
	assert.Equal(t, repoConfig.UUID, snapshots.Data[0].RepositoryUUID)

	// target 2
	assert.True(t, snapshots.Data[1].CreatedAt.Before(t2a.CreatedAt))
	assert.True(t, snapshots.Data[1].CreatedAt.Before(t2aa.CreatedAt))
	assert.True(t, bytes.Contains([]byte(snapshots.Data[1].RepositoryName), []byte("First")))
	assert.Equal(t, t2.CreatedAt.Day(), snapshots.Data[1].CreatedAt.Day())
	assert.Equal(t, repoConfig2.UUID, snapshots.Data[1].RepositoryUUID)
}

func (s *SnapshotsSuite) TestListByTemplateWithPagination() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)

	repoConfig := createRepository(t, tx, "Last", false)
	repoConfig2 := createRepository(t, tx, "First", false)
	redhatRepo := createRepository(t, tx, "", true)
	template := s.createTemplate(repoConfig.OrgID, repoConfig, repoConfig2, redhatRepo)
	template.RepositoryUUIDS = []string{repoConfig.UUID, repoConfig2.UUID, redhatRepo.UUID}

	baseTime := time.Now()
	t1 := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(-time.Hour*30))
	t2 := s.createSnapshotAtSpecifiedTime(repoConfig2, baseTime)
	t3 := s.createSnapshotAtSpecifiedTime(redhatRepo, baseTime.Add(-time.Hour*100))

	// First call
	pageData := api.PaginationData{
		Limit:  1,
		Offset: 1,
		SortBy: "created_at:desc",
	}

	tDao := templateDaoImpl{db: tx}
	err := tDao.UpdateSnapshots(context.Background(), template.UUID, template.RepositoryUUIDS, []models.Snapshot{t1, t2, t3})
	assert.NoError(t, err)

	snapshots, totalSnapshots, err := sDao.ListByTemplate(context.Background(), repoConfig.OrgID, template, "", pageData)

	assert.NoError(t, err)
	assert.Equal(t, 1, len(snapshots.Data))
	assert.Equal(t, int64(3), totalSnapshots)

	// target
	assert.True(t, bytes.Contains([]byte(snapshots.Data[0].RepositoryName), []byte("Last")))
	assert.Equal(t, t1.CreatedAt.Day(), snapshots.Data[0].CreatedAt.Day())
	assert.Equal(t, repoConfig.UUID, snapshots.Data[0].RepositoryUUID)

	// Second call (test for no nil snapshot overflow)
	pageData = api.PaginationData{
		Limit:  5,
		Offset: 1,
		SortBy: "created_at:desc",
	}

	snapshots, totalSnapshots, err = sDao.ListByTemplate(context.Background(), repoConfig.OrgID, template, "", pageData)

	assert.NoError(t, err)
	assert.Equal(t, 2, len(snapshots.Data))
	assert.Equal(t, int64(3), totalSnapshots)
}

func (s *SnapshotsSuite) TestFetchLatestSnapshotNotFound() {
	t := s.T()
	tx := s.tx

	repoConfig := createRepository(t, tx, "", false)

	sDao := GetSnapshotDao(tx)
	_, err := sDao.FetchLatestSnapshot(context.Background(), repoConfig.UUID)
	assert.Equal(t, err, gorm.ErrRecordNotFound)
}

func (s *SnapshotsSuite) TestGetRepositoryConfigurationFile() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	testRepository := models.Repository{
		URL:                    "https://example.com",
		LastIntrospectionTime:  nil,
		LastIntrospectionError: nil,
	}
	err := tx.Create(&testRepository).Error
	assert.NoError(t, err)

	repoConfig := models.RepositoryConfiguration{
		Name:           "!!my repo?test15()",
		OrgID:          "someOrg",
		RepositoryUUID: testRepository.UUID,
	}
	err = tx.Create(&repoConfig).Error
	assert.NoError(t, err)
	expectedRepoID := "[__my_repo_test15__]"

	snapshot := createSnapshot(t, tx, repoConfig)

	// Test happy scenario
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil).Once()
	repoConfigFile, err := sDao.GetRepositoryConfigurationFile(context.Background(), repoConfig.OrgID, snapshot.UUID, false)
	assert.NoError(t, err)
	assert.Contains(t, repoConfigFile, repoConfig.Name)
	assert.Contains(t, repoConfigFile, expectedRepoID)
	assert.Contains(t, repoConfigFile, testContentPath)
	assert.Contains(t, repoConfigFile, "module_hotfixes=0")

	// Test error from pulp call
	mockPulpClient.On("GetContentPath").Return("", fmt.Errorf("some error")).Once()
	repoConfigFile, err = sDao.GetRepositoryConfigurationFile(context.Background(), repoConfig.OrgID, snapshot.UUID, false)
	assert.Error(t, err)
	assert.Empty(t, repoConfigFile)

	// Test red hat repo gpg key path is correct
	repoConfigRh := models.RepositoryConfiguration{
		Name:           "rh repo",
		OrgID:          config.RedHatOrg,
		RepositoryUUID: testRepository.UUID,
		GpgKey:         "gpg key",
	}
	err = tx.Create(&repoConfigRh).Error
	assert.NoError(t, err)
	snapshot.RepositoryConfigurationUUID = repoConfigRh.UUID
	err = tx.Updates(&snapshot).Error
	assert.NoError(t, err)

	mockPulpClient.On("GetContentPath").Return(testContentPath, nil).Once()
	repoConfigFile, err = sDao.GetRepositoryConfigurationFile(context.Background(), repoConfigRh.OrgID, snapshot.UUID, false)
	assert.NoError(t, err)
	assert.Contains(t, repoConfigFile, repoConfigRh.Name)
	assert.Contains(t, repoConfigFile, config.RedHatGpgKeyPath)
}

func (s *SnapshotsSuite) TestGetRepositoryConfigurationFileNotFound() {
	t := s.T()
	tx := s.tx

	mockPulpClient := pulp_client.MockPulpClient{}
	mockFsClient := feature_service_client.MockFeatureServiceClient{}
	sDao := snapshotDaoImpl{db: tx, pulpClient: &mockPulpClient, fsClient: &mockFsClient}
	repoConfig := createRepository(t, tx, "", false)
	snapshot := createSnapshot(t, tx, repoConfig)

	if config.Get().Features.Snapshots.Enabled {
		mockPulpClient.On("GetContentPath").Return(testContentPath, nil).Times(3)
	}
	mockFsClient.Mock.On("GetEntitledFeatures", context.Background()).Return([]string{}, nil)

	// Test bad snapshot UUID
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil).Once()
	repoConfigFile, err := sDao.GetRepositoryConfigurationFile(context.Background(), repoConfig.OrgID, uuid2.NewString(), false)
	assert.Error(t, err)
	if err != nil {
		daoError, ok := err.(*ce.DaoError)
		assert.True(t, ok)
		assert.True(t, daoError.NotFound)
		assert.Contains(t, daoError.Message, "not found")
	}
	assert.Empty(t, repoConfigFile)

	//  Test bad org ID
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil).Once()
	repoConfigFile, err = sDao.GetRepositoryConfigurationFile(context.Background(), "bad orgID", snapshot.UUID, false)
	assert.Error(t, err)
	if err != nil {
		daoError, ok := err.(*ce.DaoError)
		assert.True(t, ok)
		assert.True(t, daoError.NotFound)
	}
	assert.Empty(t, repoConfigFile)
}

func (s *SnapshotsSuite) TestFetchSnapshotByVersionHref() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)
	repoConfig := createRepository(t, tx, "", false)
	snapshot := createSnapshot(t, tx, repoConfig)

	snap, err := sDao.FetchSnapshotByVersionHref(context.Background(), repoConfig.UUID, snapshot.VersionHref)
	require.NoError(t, err)
	assert.NotNil(t, snap)

	snap, err = sDao.FetchSnapshotByVersionHref(context.Background(), repoConfig.UUID, "Not areal href")
	require.NoError(t, err)
	assert.Nil(t, snap)
}

func (s *SnapshotsSuite) TestSoftDeleteSnapshot() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)
	repoConfig := createRepository(t, tx, "", false)
	_ = createSnapshot(t, tx, repoConfig)
	snapshot := createSnapshot(t, tx, repoConfig)

	err := sDao.SoftDelete(context.Background(), snapshot.UUID)
	assert.NoError(t, err)

	snap, err := sDao.Fetch(context.Background(), repoConfig.OrgID, snapshot.UUID)
	assert.Error(t, err)
	assert.Equal(t, api.SnapshotResponse{}, snap)

	snapUnscoped, err := sDao.FetchModel(context.Background(), snapshot.UUID, true)
	assert.NoError(t, err)
	assert.Equal(t, snapshot.UUID, snapUnscoped.UUID)
	assert.True(t, snapUnscoped.DeletedAt.Valid)
}

func (s *SnapshotsSuite) TestSoftDeleteSnapshotNotFound() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)

	uuid := uuid2.NewString()
	err := sDao.SoftDelete(context.Background(), uuid)
	assert.Error(t, err)

	var daoError *ce.DaoError
	ok := errors.As(err, &daoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
	assert.Equal(t, fmt.Sprintf("Snapshot with UUID %s not found", uuid), daoError.Message)
}

func (s *SnapshotsSuite) TestSoftDeleteSnapshotAlreadyDeleted() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)
	repoConfig := createRepository(t, tx, "", false)
	_ = createSnapshot(t, tx, repoConfig)
	snapshot := createSnapshot(t, tx, repoConfig)

	err := sDao.SoftDelete(context.Background(), snapshot.UUID)
	assert.NoError(t, err)

	err = sDao.SoftDelete(context.Background(), snapshot.UUID)
	assert.NoError(t, err)
}

func (s *SnapshotsSuite) TestClearDeletedAt() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)
	repoConfig := createRepository(t, tx, "", false)
	snapshot := createSnapshot(t, tx, repoConfig)

	err := sDao.SoftDelete(context.Background(), snapshot.UUID)
	assert.NoError(t, err)

	err = sDao.ClearDeletedAt(context.Background(), snapshot.UUID)
	assert.NoError(t, err)

	snap, err := sDao.Fetch(context.Background(), repoConfig.OrgID, snapshot.UUID)
	assert.NoError(t, err)
	assert.Equal(t, snapshot.UUID, snap.UUID)
}

func (s *SnapshotsSuite) TestClearDeletedAtNotFound() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)

	uuid := uuid2.NewString()
	err := sDao.ClearDeletedAt(context.Background(), uuid)
	assert.Error(t, err)

	var daoError *ce.DaoError
	ok := errors.As(err, &daoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
	assert.Equal(t, fmt.Sprintf("Snapshot with UUID %s not found", uuid), daoError.Message)
}

func (s *SnapshotsSuite) TestBulkDelete() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)
	repoConfig := createRepository(t, tx, "", false)
	s1 := createSnapshot(t, tx, repoConfig)
	s2 := createSnapshot(t, tx, repoConfig)
	s3 := createSnapshot(t, tx, repoConfig)

	errs := sDao.BulkDelete(context.Background(), []string{s2.UUID, s3.UUID})
	assert.Len(t, errs, 0)

	_, err := sDao.Fetch(context.Background(), repoConfig.OrgID, s2.UUID)
	assert.Error(t, err)
	_, err = sDao.Fetch(context.Background(), repoConfig.OrgID, s3.UUID)
	assert.Error(t, err)

	snaps, err := sDao.FetchForRepoConfigUUID(context.Background(), repoConfig.UUID, false)
	assert.NoError(t, err)
	assert.Len(t, snaps, 1)
	assert.Equal(t, s1.UUID, snaps[0].UUID)
}

func (s *SnapshotsSuite) TestBulkDeleteNotFound() {
	t := s.T()
	tx := s.tx

	sDao := GetSnapshotDao(tx)
	repoConfig := createRepository(t, tx, "", false)
	s1 := createSnapshot(t, tx, repoConfig)
	s2 := createSnapshot(t, tx, repoConfig)
	s3 := createSnapshot(t, tx, repoConfig)

	err := sDao.SoftDelete(context.Background(), s2.UUID)
	assert.NoError(t, err)

	errs := sDao.BulkDelete(context.Background(), []string{s2.UUID, s3.UUID})
	assert.Len(t, slices.DeleteFunc(errs, func(e error) bool { return e == nil }), 1)
	assert.Equal(t, fmt.Sprintf("Snapshot with UUID %s not found: record not found", s2.UUID), errs[0].Error())

	snaps, err := sDao.FetchForRepoConfigUUID(context.Background(), repoConfig.UUID, false)
	assert.NoError(t, err)
	assert.Len(t, snaps, 2)
	assert.True(t, slices.ContainsFunc(snaps, func(snap models.Snapshot) bool { return snap.UUID == s1.UUID }))
	assert.True(t, slices.ContainsFunc(snaps, func(snap models.Snapshot) bool { return snap.UUID == s3.UUID }))
}

func (s *SnapshotsSuite) TestSetDetectedOSVersion() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	setTangToZestRpmListForTest(t, false)
	mTangy, origTangy := mockTangy(s.T())
	defer func() { config.Tang = origTangy }()

	repoConfig := createRepository(t, tx, "", true)
	snap := createSnapshot(t, tx, repoConfig)
	assert.Empty(t, snap.DetectedOSVersion)

	expectedPackages := []tangy.RpmListItem{
		{
			Name:    "redhat-release",
			Arch:    "x86_64",
			Version: "9.4",
			Release: "0.4.el9",
			Epoch:   "0",
			Summary: "Red Hat Enterprise Linux release file",
		},
		{
			Name:    "redhat-release",
			Arch:    "x86_64",
			Version: "9.3",
			Release: "0.4.el9",
			Epoch:   "0",
			Summary: "Red Hat Enterprise Linux release file",
		},
	}

	mTangy.On("RpmRepositoryVersionPackageList",
		ctx,
		[]string{"/pulp/version"},
		tangy.RpmListFilters{Name: "redhat-release"},
		tangy.PageOptions{Offset: 0, Limit: 1000},
	).Return(expectedPackages, 1, nil)

	sDao := snapshotDaoImpl{db: tx}
	version, err := sDao.SetDetectedOSVersion(ctx, snap.UUID)
	assert.NoError(t, err)
	assert.Equal(t, "9.4", version)

	var updatedSnap models.Snapshot
	err = tx.Where("uuid = ?", snap.UUID).First(&updatedSnap).Error
	assert.NoError(t, err)
	assert.Equal(t, "9.4", updatedSnap.DetectedOSVersion)

	s.Run("lists through Pulp when the flag is on", func() {
		t := s.T()
		setTangToZestRpmListForTest(t, true)
		disableTangForTest(t)
		snap := createSnapshot(t, tx, repoConfig)
		domainName, err := (domainDaoImpl{db: tx}).FetchOrCreateDomain(ctx, config.RedHatOrg)
		require.NoError(t, err)
		pulp := pulp_client.NewMockPulpClient(t)
		pulp.On("LookupOrCreateDomain", ctx, domainName).Return("/domains/redhat/", nil).Once()
		pulp.On("WithDomain", domainName).Return(pulp).Once()
		pulp.On("ListContentSearchPackages", ctx, []string{snap.VersionHref}, "redhat-release", 0, 1000).
			Return([]zest.ContentViewPackageResponse{
				{Name: "redhat-release", Arch: "x86_64", Version: "9.5", Release: "0.1.el9", Epoch: "0"},
				{Name: "redhat-release", Arch: "x86_64", Version: "9.6", Release: "0.1.el9", Epoch: "0"},
			}, 2, nil).Once()

		version, err := (&snapshotDaoImpl{db: tx, pulpClient: pulp}).SetDetectedOSVersion(ctx, snap.UUID)

		require.NoError(t, err)
		assert.Equal(t, "9.6", version)
		var updatedSnap models.Snapshot
		require.NoError(t, tx.Where("uuid = ?", snap.UUID).First(&updatedSnap).Error)
		assert.Equal(t, "9.6", updatedSnap.DetectedOSVersion)
	})
}

func createPublishedSnapshot(t *testing.T, tx *gorm.DB, rConfig models.RepositoryConfiguration) models.Snapshot {
	t.Helper()
	snap := createSnapshot(t, tx, rConfig)
	err := tx.Model(&models.Snapshot{}).Where("uuid = ?", snap.UUID).Update("published", true).Error
	require.NoError(t, err)
	snap.Published = true
	return snap
}

func (s *SnapshotsSuite) TestListPartnerRepoForeignViewerSeesOnlyPublished() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner list repo", true)
	unpublished := createSnapshot(t, tx, repoConfig)
	published := createPublishedSnapshot(t, tx, repoConfig)

	pageData := api.PaginationData{Limit: 100, Offset: 0}

	ownerCollection, ownerTotal, err := sDao.List(ctx, ownerOrg, repoConfig.UUID, pageData, api.FilterData{})
	assert.NoError(t, err)
	assert.Equal(t, int64(2), ownerTotal)
	assert.Len(t, ownerCollection.Data, 2)

	viewerCollection, viewerTotal, err := sDao.List(ctx, viewerOrg, repoConfig.UUID, pageData, api.FilterData{})
	assert.NoError(t, err)
	assert.Equal(t, int64(1), viewerTotal)
	require.Len(t, viewerCollection.Data, 1)
	assert.Equal(t, published.UUID, viewerCollection.Data[0].UUID)
	assert.True(t, viewerCollection.Data[0].Published)
	assert.NotEqual(t, unpublished.UUID, viewerCollection.Data[0].UUID)
}

// TestReadableSnapshotsForeignPartnerExcludesUnpublished covers the UUID-based leak path:
// when a partner repo has at least one published snapshot, foreignPartnerVisibleSQL (EXISTS)
// would previously unlock *all* snaps of that repo via readableSnapshots. Callers such as
// ListSnapshotRpms / ListByTemplate filter only by snapshot UUID, so an unpublished snap UUID
// must still be excluded for foreign viewers. Owners keep access to unpublished snaps.
func (s *SnapshotsSuite) TestReadableSnapshotsForeignPartnerExcludesUnpublished() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner readableSnapshots", true)
	unpublished := createSnapshot(t, tx, repoConfig)
	published := createPublishedSnapshot(t, tx, repoConfig)

	var viewerUUIDs []string
	err := readableSnapshots(tx.WithContext(ctx), viewerOrg).
		Where("snapshots.uuid IN ?", []string{unpublished.UUID, published.UUID}).
		Pluck("snapshots.uuid", &viewerUUIDs).Error
	assert.NoError(t, err)
	assert.Equal(t, []string{published.UUID}, viewerUUIDs)

	var unpublishedForViewer []string
	err = readableSnapshots(tx.WithContext(ctx), viewerOrg).
		Where("snapshots.uuid = ?", unpublished.UUID).
		Pluck("snapshots.uuid", &unpublishedForViewer).Error
	assert.NoError(t, err)
	assert.Empty(t, unpublishedForViewer)

	var ownerUUIDs []string
	err = readableSnapshots(tx.WithContext(ctx), ownerOrg).
		Where("snapshots.uuid IN ?", []string{unpublished.UUID, published.UUID}).
		Pluck("snapshots.uuid", &ownerUUIDs).Error
	assert.NoError(t, err)
	assert.ElementsMatch(t, []string{unpublished.UUID, published.UUID}, ownerUUIDs)
}

func (s *SnapshotsSuite) TestListPartnerRepoUnpublishedNotVisibleToForeignViewer() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	sDao := snapshotDaoImpl{db: tx}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner unpublished only", true)
	createSnapshot(t, tx, repoConfig)

	_, _, err := sDao.List(ctx, viewerOrg, repoConfig.UUID, api.PaginationData{Limit: 100}, api.FilterData{})
	assert.Error(t, err)
	var daoError *ce.DaoError
	require.True(t, errors.As(err, &daoError))
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestFetchPartnerSnapshotAccessControl() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner fetch repo", true)
	unpublished := createSnapshot(t, tx, repoConfig)
	published := createPublishedSnapshot(t, tx, repoConfig)

	snap, err := sDao.Fetch(ctx, ownerOrg, unpublished.UUID)
	assert.NoError(t, err)
	assert.Equal(t, unpublished.UUID, snap.UUID)
	assert.False(t, snap.Published)

	snap, err = sDao.Fetch(ctx, viewerOrg, published.UUID)
	assert.NoError(t, err)
	assert.Equal(t, published.UUID, snap.UUID)
	assert.True(t, snap.Published)

	_, err = sDao.Fetch(ctx, viewerOrg, unpublished.UUID)
	assert.Error(t, err)
	var daoError *ce.DaoError
	require.True(t, errors.As(err, &daoError))
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestFetchSnapshotsByDatePartnerPublishedOnly() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()
	baseTime := time.Now()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner date repo", true)
	s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(-time.Hour))
	published := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime)
	err := tx.Model(&models.Snapshot{}).Where("uuid = ?", published.UUID).Update("published", true).Error
	require.NoError(t, err)

	request := api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{repoConfig.UUID},
		Date:            baseTime,
	}

	ownerResp, err := sDao.FetchSnapshotsByDateAndRepository(ctx, ownerOrg, request)
	assert.NoError(t, err)
	require.Len(t, ownerResp.Data, 1)
	require.NotNil(t, ownerResp.Data[0].Match)
	// Owner can match nearest snap (published at baseTime)
	assert.Equal(t, published.UUID, ownerResp.Data[0].Match.UUID)

	viewerResp, err := sDao.FetchSnapshotsByDateAndRepository(ctx, viewerOrg, request)
	assert.NoError(t, err)
	require.Len(t, viewerResp.Data, 1)
	require.NotNil(t, viewerResp.Data[0].Match)
	assert.Equal(t, published.UUID, viewerResp.Data[0].Match.UUID)
	assert.True(t, viewerResp.Data[0].Match.Published)

	// Unpublished-only partner repo is not readable for foreign viewer
	unpublishedOnly := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner date unpublished", true)
	s.createSnapshotAtSpecifiedTime(unpublishedOnly, baseTime)
	_, err = sDao.FetchSnapshotsByDateAndRepository(ctx, viewerOrg, api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{unpublishedOnly.UUID},
		Date:            baseTime,
	})
	assert.Error(t, err)
	var daoError *ce.DaoError
	require.True(t, errors.As(err, &daoError))
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestFetchSnapshotsByDatePartnerNearestUnpublishedForeignGetsPublished() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()
	baseTime := time.Now()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner date nearest unpublished", true)
	publishedOlder := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime.Add(-2*time.Hour))
	err := tx.Model(&models.Snapshot{}).Where("uuid = ?", publishedOlder.UUID).Update("published", true).Error
	require.NoError(t, err)
	unpublishedNearest := s.createSnapshotAtSpecifiedTime(repoConfig, baseTime)

	request := api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{repoConfig.UUID},
		Date:            baseTime,
	}

	ownerResp, err := sDao.FetchSnapshotsByDateAndRepository(ctx, ownerOrg, request)
	assert.NoError(t, err)
	require.Len(t, ownerResp.Data, 1)
	require.NotNil(t, ownerResp.Data[0].Match)
	assert.Equal(t, unpublishedNearest.UUID, ownerResp.Data[0].Match.UUID)
	assert.False(t, ownerResp.Data[0].Match.Published)

	viewerResp, err := sDao.FetchSnapshotsByDateAndRepository(ctx, viewerOrg, request)
	assert.NoError(t, err)
	require.Len(t, viewerResp.Data, 1)
	require.NotNil(t, viewerResp.Data[0].Match)
	assert.Equal(t, publishedOlder.UUID, viewerResp.Data[0].Match.UUID)
	assert.True(t, viewerResp.Data[0].Match.Published)
}

func (s *SnapshotsSuite) TestGetRepositoryConfigurationFilePartnerAccessControl() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner config.repo", true)
	unpublished := createSnapshot(t, tx, repoConfig)
	published := createPublishedSnapshot(t, tx, repoConfig)

	mockPulpClient.On("GetContentPath").Return(testContentPath, nil).Once()

	file, err := sDao.GetRepositoryConfigurationFile(ctx, viewerOrg, published.UUID, false)
	assert.NoError(t, err)
	assert.Contains(t, file, repoConfig.Name)
	assert.Contains(t, file, testContentPath)

	file, err = sDao.GetRepositoryConfigurationFile(ctx, viewerOrg, unpublished.UUID, false)
	assert.Error(t, err)
	assert.Empty(t, file)
	var daoError *ce.DaoError
	require.True(t, errors.As(err, &daoError))
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestGetLatestRepoConfigurationFilePartnerForeignUsesPublished() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner latest config.repo", true)
	published := createPublishedSnapshot(t, tx, repoConfig)
	_ = createSnapshot(t, tx, repoConfig) // newer unpublished tip

	overall, err := sDao.FetchLatestSnapshotModel(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.False(t, overall.Published)

	latest, err := sDao.FetchLatestSnapshot(ctx, repoConfig.UUID)
	assert.NoError(t, err)
	assert.Equal(t, published.UUID, latest.UUID)
	assert.True(t, latest.Published)

	mockPulpClient.On("GetContentPath").Return(testContentPath, nil).Once()
	file, err := sDao.GetRepositoryConfigurationFile(ctx, viewerOrg, latest.UUID, true)
	assert.NoError(t, err)
	assert.Contains(t, file, repoConfig.Name)
	assert.Contains(t, file, fmt.Sprintf("%s/latest", repoConfig.UUID))

	_, err = sDao.GetRepositoryConfigurationFile(ctx, viewerOrg, overall.UUID, true)
	assert.Error(t, err)
	var daoError *ce.DaoError
	require.True(t, errors.As(err, &daoError))
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestListNonPartnerRepoNotVisibleToForeignViewer() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	sDao := snapshotDaoImpl{db: tx}
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "non-partner upload", false)
	createSnapshot(t, tx, repoConfig)

	_, _, err := sDao.List(ctx, viewerOrg, repoConfig.UUID, api.PaginationData{Limit: 100}, api.FilterData{})
	assert.Error(t, err)
	var daoError *ce.DaoError
	require.True(t, errors.As(err, &daoError))
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestListPartnerRepoOwnerSeesUnpublishedOnly() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner owner unpublished only", true)
	unpublished := createSnapshot(t, tx, repoConfig)

	collection, total, err := sDao.List(ctx, ownerOrg, repoConfig.UUID, api.PaginationData{Limit: 100}, api.FilterData{})
	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, collection.Data, 1)
	assert.Equal(t, unpublished.UUID, collection.Data[0].UUID)
	assert.False(t, collection.Data[0].Published)
}

func (s *SnapshotsSuite) TestListPartnerRepoForeignViewerSeesPublishedOnlyRepo() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "partner published only", true)
	published := createPublishedSnapshot(t, tx, repoConfig)

	collection, total, err := sDao.List(ctx, viewerOrg, repoConfig.UUID, api.PaginationData{Limit: 100}, api.FilterData{})
	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, collection.Data, 1)
	assert.Equal(t, published.UUID, collection.Data[0].UUID)
	assert.True(t, collection.Data[0].Published)
}

func (s *SnapshotsSuite) TestFetchSnapshotsByDateOwnedAndForeignPartnerMixed() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	viewerOrg := seeds.RandomOrgId()
	partnerOwnerOrg := seeds.RandomOrgId()
	baseTime := time.Now()

	mockPulpClient := pulp_client.NewMockPulpClient(t)
	mockPulpClient.On("GetContentPath").Return(testContentPath, nil)
	sDao := snapshotDaoImpl{db: tx, pulpClient: mockPulpClient}

	ownedRepo := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), viewerOrg, "viewer owned repo", false)
	ownedSnap := s.createSnapshotAtSpecifiedTime(ownedRepo, baseTime)

	partnerRepo := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), partnerOwnerOrg, "foreign partner repo", true)
	partnerSnap := s.createSnapshotAtSpecifiedTime(partnerRepo, baseTime)
	err := tx.Model(&models.Snapshot{}).Where("uuid = ?", partnerSnap.UUID).Update("published", true).Error
	require.NoError(t, err)

	resp, err := sDao.FetchSnapshotsByDateAndRepository(ctx, viewerOrg, api.ListSnapshotByDateRequest{
		RepositoryUUIDS: []string{ownedRepo.UUID, partnerRepo.UUID},
		Date:            baseTime,
	})
	assert.NoError(t, err)
	require.Len(t, resp.Data, 2)

	byRepo := map[string]*api.SnapshotResponse{}
	for i := range resp.Data {
		require.NotNil(t, resp.Data[i].Match)
		byRepo[resp.Data[i].RepositoryUUID] = resp.Data[i].Match
	}
	require.Contains(t, byRepo, ownedRepo.UUID)
	require.Contains(t, byRepo, partnerRepo.UUID)
	assert.Equal(t, ownedSnap.UUID, byRepo[ownedRepo.UUID].UUID)
	assert.Equal(t, partnerSnap.UUID, byRepo[partnerRepo.UUID].UUID)
	assert.True(t, byRepo[partnerRepo.UUID].Published)
}

func (s *SnapshotsSuite) TestFetchNonPartnerSnapshotByForeignOrg() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), ownerOrg, "non-partner fetch by uuid", false)
	snap := createSnapshot(t, tx, repoConfig)

	// Fetch ACL currently only denies unpublished foreign *partner* snapshots.
	// Non-partner snapshots remain fetchable by UUID regardless of org.
	fetched, err := sDao.Fetch(ctx, viewerOrg, snap.UUID)
	assert.NoError(t, err)
	assert.Equal(t, snap.UUID, fetched.UUID)
	assert.False(t, fetched.Published)
}

func (s *SnapshotsSuite) TestUpdatePublishedStatus() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "publish status repo", true)
	snap := createSnapshot(t, tx, repoConfig)

	// Publish the snapshot
	resp, err := sDao.UpdatePublishedStatus(ctx, repoConfig.OrgID, true, repoConfig.UUID, snap.UUID)
	assert.NoError(t, err)
	assert.True(t, resp.Published)

	// Verify snapshot is published in DB
	var updated models.Snapshot
	err = tx.Where("uuid = ?", snap.UUID).First(&updated).Error
	assert.NoError(t, err)
	assert.True(t, updated.Published)

	// Verify repository.public is synced
	var repo models.Repository
	err = tx.Where("uuid = ?", repoConfig.RepositoryUUID).First(&repo).Error
	assert.NoError(t, err)
	assert.True(t, repo.Public)
}

func (s *SnapshotsSuite) TestUpdatePublishedStatusUnpublish() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "unpublish status repo", true)
	snap := createSnapshot(t, tx, repoConfig)

	// Publish then unpublish
	_, err := sDao.UpdatePublishedStatus(ctx, repoConfig.OrgID, true, repoConfig.UUID, snap.UUID)
	assert.NoError(t, err)

	resp, err := sDao.UpdatePublishedStatus(ctx, repoConfig.OrgID, false, repoConfig.UUID, snap.UUID)
	assert.NoError(t, err)
	assert.False(t, resp.Published)

	var updated models.Snapshot
	err = tx.Where("uuid = ?", snap.UUID).First(&updated).Error
	assert.NoError(t, err)
	assert.False(t, updated.Published)

	// Verify repository.public is false when no published snapshots remain
	var repo models.Repository
	err = tx.Where("uuid = ?", repoConfig.RepositoryUUID).First(&repo).Error
	assert.NoError(t, err)
	assert.False(t, repo.Public)
}

func (s *SnapshotsSuite) TestUpdatePublishedStatusIdempotent() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "idempotent publish repo", true)
	snap := createSnapshot(t, tx, repoConfig)

	// Publish twice — should not error
	_, err := sDao.UpdatePublishedStatus(ctx, repoConfig.OrgID, true, repoConfig.UUID, snap.UUID)
	assert.NoError(t, err)

	resp, err := sDao.UpdatePublishedStatus(ctx, repoConfig.OrgID, true, repoConfig.UUID, snap.UUID)
	assert.NoError(t, err)
	assert.True(t, resp.Published)

	var repo models.Repository
	err = tx.Where("uuid = ?", repoConfig.RepositoryUUID).First(&repo).Error
	assert.NoError(t, err)
	assert.True(t, repo.Public)
}

func (s *SnapshotsSuite) TestUpdatePublishedStatusSnapshotNotFound() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "missing snapshot repo", true)
	bogusUUID := uuid2.NewString()

	_, err := sDao.UpdatePublishedStatus(ctx, repoConfig.OrgID, true, repoConfig.UUID, bogusUUID)
	assert.Error(t, err)

	var daoError *ce.DaoError
	ok := errors.As(err, &daoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestUpdatePublishedStatusWrongRepo() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	orgID := seeds.RandomOrgId()
	repoConfig1 := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), orgID, "wrong repo a", true)
	repoConfig2 := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), orgID, "wrong repo b", true)
	snap := createSnapshot(t, tx, repoConfig1)

	// Snapshot belongs to repoConfig1, but we pass repoConfig2
	_, err := sDao.UpdatePublishedStatus(ctx, repoConfig2.OrgID, true, repoConfig2.UUID, snap.UUID)
	assert.Error(t, err)

	var daoError *ce.DaoError
	ok := errors.As(err, &daoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
}

func (s *SnapshotsSuite) TestUpdatePublishedStatusNotPartner() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "non partner repo", false)
	snap := createSnapshot(t, tx, repoConfig)

	_, err := sDao.UpdatePublishedStatus(ctx, repoConfig.OrgID, true, repoConfig.UUID, snap.UUID)
	assert.Error(t, err)

	var daoError *ce.DaoError
	ok := errors.As(err, &daoError)
	assert.True(t, ok)
	assert.True(t, daoError.BadValidation)
	assert.Contains(t, daoError.Message, "non-partner")
}

func (s *SnapshotsSuite) TestUpdatePublishedStatusForbidden() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "forbidden publish repo", true)
	snap := createSnapshot(t, tx, repoConfig)

	_, err := sDao.UpdatePublishedStatus(ctx, "other-org", true, repoConfig.UUID, snap.UUID)
	assert.Error(t, err)

	var daoError *ce.DaoError
	ok := errors.As(err, &daoError)
	assert.True(t, ok)
	assert.True(t, daoError.Forbidden)
	assert.Contains(t, daoError.Message, "outside your organization")
}

func (s *SnapshotsSuite) TestUpdateLastPublishTaskUUID() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "publish task uuid repo", true)
	snap := createSnapshot(t, tx, repoConfig)

	taskUUID := uuid2.New()
	err := tx.Create(utils.Ptr(models.TaskInfo{
		Id:         taskUUID,
		OrgId:      repoConfig.OrgID,
		Typename:   config.UpdateSnapshotPublishedTask,
		Status:     config.TaskStatusPending,
		ObjectUUID: uuid2.MustParse(repoConfig.UUID),
		ObjectType: utils.Ptr(config.ObjectTypeRepository),
		Token:      uuid2.New(),
	})).Error
	assert.NoError(t, err)

	err = sDao.UpdateLastPublishTaskUUID(ctx, snap.UUID, taskUUID.String())
	assert.NoError(t, err)

	var updated models.Snapshot
	err = tx.Where("uuid = ?", snap.UUID).First(&updated).Error
	assert.NoError(t, err)
	assert.Equal(t, taskUUID.String(), updated.LastPublishTaskUUID)
}

func (s *SnapshotsSuite) TestInternalOnly_UpdateCoprBuildID() {
	t := s.T()
	tx := s.tx
	ctx := context.Background()

	sDao := GetSnapshotDao(tx)
	repoConfig := createTestPartnerRepoConfig(t, tx, createTestUploadRepository(t, tx), seeds.RandomOrgId(), "copr build id repo", true)
	snap := createSnapshot(t, tx, repoConfig)

	// Verify snapshot starts with no Copr build ID
	var initial models.Snapshot
	err := tx.Where("uuid = ?", snap.UUID).First(&initial).Error
	assert.NoError(t, err)
	assert.Empty(t, initial.CoprBuildID)

	// Update Copr build ID
	coprBuildID := "test-build-12345"
	err = sDao.InternalOnly_UpdateCoprBuildID(ctx, snap.UUID, coprBuildID)
	assert.NoError(t, err)

	// Verify the update
	var updated models.Snapshot
	err = tx.Where("uuid = ?", snap.UUID).First(&updated).Error
	assert.NoError(t, err)
	assert.Equal(t, coprBuildID, updated.CoprBuildID)
}
