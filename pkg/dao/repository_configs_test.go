package dao

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/seeds"
	"github.com/content-services/content-sources-backend/pkg/test"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/content-services/yummy/pkg/yum"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

var originCustom = config.OriginExternal + "," + config.OriginUpload

type RepositoryConfigSuite struct {
	*DaoSuite
	mockPulpClient *pulp_client.MockPulpClient
	mockFsClient   *feature_service_client.MockFeatureServiceClient
}

func TestRepositoryConfigSuite(t *testing.T) {
	m := DaoSuite{}
	r := RepositoryConfigSuite{
		DaoSuite:       &m,
		mockPulpClient: pulp_client.NewMockPulpClient(t),
		mockFsClient:   feature_service_client.NewMockFeatureServiceClient(t),
	}
	suite.Run(t, &r)
}

func (suite *RepositoryConfigSuite) TestCreate() {
	name := "Updated"
	url := "http://example.com/"
	orgID := seeds.RandomOrgId()
	accountId := seeds.RandomAccountId()
	distributionArch := "x86_64"
	gpgKey := "foo"
	metadataVerification := true
	moduleHotfixes := true
	var err error

	t := suite.T()
	tx := suite.tx

	var foundCount int64 = -1
	foundConfig := []models.RepositoryConfiguration{}
	err = tx.Limit(1).Find(&foundConfig).Error
	require.NoError(t, err)
	tx.Count(&foundCount)
	assert.Equal(t, int64(0), foundCount)

	toCreate := api.RepositoryRequest{
		Name:             &name,
		URL:              &url,
		OrgID:            &orgID,
		AccountID:        &accountId,
		DistributionArch: &distributionArch,
		DistributionVersions: &[]string{
			config.El9,
		},
		GpgKey:               &gpgKey,
		MetadataVerification: &metadataVerification,
		ModuleHotfixes:       &moduleHotfixes,
	}

	dao := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient)
	created, err := dao.Create(context.Background(), toCreate)
	require.Nil(t, err)

	foundRepo, err := dao.Fetch(context.Background(), orgID, created.UUID)
	require.Nil(t, err)
	assert.Equal(t, url, foundRepo.URL)
	assert.Equal(t, true, foundRepo.ModuleHotfixes)
}

func (suite *RepositoryConfigSuite) TestCreateRedHat() {
	name := "Updated"
	url := "http://example.com/"
	orgID := seeds.RandomOrgId()
	accountId := seeds.RandomAccountId()
	distributionArch := "x86_64"
	gpgKey := "foo"
	metadataVerification := true
	moduleHotfixes := true
	var err error

	t := suite.T()
	tx := suite.tx

	var foundCount int64 = -1
	foundConfig := []models.RepositoryConfiguration{}
	err = tx.Limit(1).Find(&foundConfig).Error
	require.NoError(t, err)
	tx.Count(&foundCount)
	assert.Equal(t, int64(0), foundCount)

	toCreate := api.RepositoryRequest{
		Name:             &name,
		URL:              &url,
		OrgID:            &orgID,
		Origin:           utils.Ptr(config.OriginRedHat),
		AccountID:        &accountId,
		DistributionArch: &distributionArch,
		DistributionVersions: &[]string{
			config.El9,
		},
		GpgKey:               &gpgKey,
		MetadataVerification: &metadataVerification,
		ModuleHotfixes:       &moduleHotfixes,
	}

	dao := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient)
	_, err = dao.Create(context.Background(), toCreate)
	require.Error(t, err)
	assert.ErrorContains(t, err, "red_hat")
	assert.ErrorContains(t, err, "is not permitted")
}

func (suite *RepositoryConfigSuite) TestCreateUpload() {
	rcDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	toCreate := api.RepositoryRequest{
		Name:      utils.Ptr("myRepo"),
		URL:       utils.Ptr("http://example.com/"),
		OrgID:     utils.Ptr("123"),
		AccountID: utils.Ptr("123"),
		Origin:    utils.Ptr(config.OriginUpload),
		Snapshot:  utils.Ptr(true),
	}
	_, err := rcDao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "URL cannot be specified for upload repositories.")

	toCreate.URL = nil
	repo, err := rcDao.Create(context.Background(), toCreate)
	assert.NoError(suite.T(), err)
	assert.True(suite.T(), repo.UUID != "")

	// create a second repo
	toCreate2 := api.RepositoryRequest{
		Name:      utils.Ptr("myRepo2"),
		OrgID:     utils.Ptr("123"),
		AccountID: utils.Ptr("123"),
		Origin:    utils.Ptr(config.OriginUpload),
		Snapshot:  utils.Ptr(true),
	}

	repo2, err := rcDao.Create(context.Background(), toCreate2)
	assert.NoError(suite.T(), err)
	assert.True(suite.T(), repo.UUID != "")
	assert.NotEqual(suite.T(), repo.UUID, repo2.UUID)
	assert.NotEmpty(suite.T(), repo.LastIntrospectionTime)
	assert.NotEmpty(suite.T(), repo.LastIntrospectionStatus)
}

func (suite *RepositoryConfigSuite) TestCreateUploadNoSnap() {
	rcDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	toCreate := api.RepositoryRequest{
		Name:      utils.Ptr("myRepo"),
		OrgID:     utils.Ptr("123"),
		AccountID: utils.Ptr("123"),
		Origin:    utils.Ptr(config.OriginUpload),
		Snapshot:  utils.Ptr(false),
	}
	_, err := rcDao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "Snapshot must be true for upload repositories")
}

func (suite *RepositoryConfigSuite) TestCreateUploadURL() {
	rcDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	toCreate := api.RepositoryRequest{
		Name:      utils.Ptr("myRepo"),
		URL:       utils.Ptr("http://example.com/"),
		OrgID:     utils.Ptr("123"),
		AccountID: utils.Ptr("123"),
		Origin:    utils.Ptr(config.OriginUpload),
		Snapshot:  utils.Ptr(true),
	}
	_, err := rcDao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "URL cannot be specified for upload repositories.")
}

func (suite *RepositoryConfigSuite) TestCreateUpdateUploadWithExistingURL() {
	rcDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	url := "http://example.com/testcreateuploadexistingurl/"
	err := suite.tx.Create(&models.Repository{URL: url}).Error
	require.NoError(suite.T(), err)

	repo, err := rcDao.Create(context.Background(), api.RepositoryRequest{
		OrgID:    utils.Ptr("123"),
		Origin:   utils.Ptr("upload"),
		Name:     utils.Ptr(url),
		URL:      utils.Ptr(url),
		Snapshot: utils.Ptr(true),
	})
	assert.NotNil(suite.T(), err)
	assert.Empty(suite.T(), repo.UUID)

	repo, err = rcDao.Create(context.Background(), api.RepositoryRequest{
		OrgID:    utils.Ptr("123"),
		Origin:   utils.Ptr("upload"),
		Name:     utils.Ptr(url),
		Snapshot: utils.Ptr(true),
	})
	assert.Nil(suite.T(), err)
	assert.NotEmpty(suite.T(), repo.UUID)

	_, err = rcDao.Update(context.Background(), repo.OrgID, repo.UUID, api.RepositoryUpdateRequest{URL: &url})
	assert.NotNil(suite.T(), err)
}

func (suite *RepositoryConfigSuite) TestCreateTwiceWithNoSlash() {
	toCreate := api.RepositoryRequest{
		Name:             utils.Ptr(""),
		URL:              utils.Ptr("something-no-slash"),
		OrgID:            utils.Ptr("123"),
		AccountID:        utils.Ptr("123"),
		DistributionArch: utils.Ptr(""),
		DistributionVersions: &[]string{
			config.El9,
		},
	}
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	_, err := dao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "Invalid URL for request.")

	dao = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	_, err = dao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "Invalid URL for request.")
}

func (suite *RepositoryConfigSuite) TestCreateRedHatRepository() {
	toCreate := api.RepositoryRequest{
		Name:             utils.Ptr(""),
		URL:              utils.Ptr("something-no-slash"),
		OrgID:            utils.Ptr(config.RedHatOrg),
		AccountID:        utils.Ptr("123"),
		DistributionArch: utils.Ptr(""),
		DistributionVersions: &[]string{
			config.El9,
		},
	}
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	_, err := dao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "creating of Red Hat repositories is not permitted")
}

func (suite *RepositoryConfigSuite) TestCreateAlreadyExists() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepository(tx, 1, seeds.SeedOptions{})
	assert.NoError(t, err)
	var repo []models.Repository
	err = tx.Limit(1).Find(&repo).Error
	assert.NoError(t, err)

	_, err = seeds.SeedRepositoryConfigurations(tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.NoError(t, err)

	found := models.RepositoryConfiguration{}
	err = tx.
		Preload("Repository").
		First(&found, "org_id = ?", orgID).
		Error
	require.NoError(t, err)

	// Force failure on creating duplicate
	tx.SavePoint("before")
	_, err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), api.RepositoryRequest{
		Name:      &found.Name,
		URL:       &found.Repository.URL,
		OrgID:     &found.OrgID,
		AccountID: &found.AccountID,
	})
	assert.Error(t, err)
	if err != nil {
		daoError, ok := err.(*ce.DaoError)
		assert.True(t, ok)
		if ok {
			assert.True(t, daoError.AlreadyExists)
			assert.Contains(t, err.Error(), "name")
		}
	}
	tx.RollbackTo("before")

	// Force failure on creating duplicate url
	_, err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), api.RepositoryRequest{
		Name:      utils.Ptr("new name"),
		URL:       &found.Repository.URL,
		OrgID:     &found.OrgID,
		AccountID: &found.AccountID,
	})
	assert.Error(t, err)
	if err != nil {
		daoError, ok := err.(*ce.DaoError)
		assert.True(t, ok)
		if ok {
			assert.True(t, daoError.AlreadyExists)
			assert.Contains(t, err.Error(), "URL")
		}
	}
	tx.RollbackTo("before")
}

func (suite *RepositoryConfigSuite) TestCreateDuplicateLabel() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepository(tx, 1, seeds.SeedOptions{})
	assert.NoError(t, err)
	var repo []models.Repository
	err = tx.Limit(1).Find(&repo).Error
	assert.NoError(t, err)

	_, err = seeds.SeedRepositoryConfigurations(tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.NoError(t, err)

	found := models.RepositoryConfiguration{}
	err = tx.
		Preload("Repository").
		First(&found, "org_id = ?", orgID).
		Error
	require.NoError(t, err)
	nameForDupeLabel := strings.ReplaceAll(found.Name, "-", "_")
	nameForDupeLabel = strings.ReplaceAll(nameForDupeLabel, " ", "_")
	resp, err := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), api.RepositoryRequest{
		Name:      &nameForDupeLabel,
		URL:       utils.Ptr("http://example.com"),
		OrgID:     &found.OrgID,
		AccountID: &found.AccountID,
	})
	assert.NoError(t, err)
	assert.Contains(t, resp.Label, found.Label)
}

func (suite *RepositoryConfigSuite) TestCreateRepositoryRejectsCommunityOrg() {
	toCreate := api.RepositoryRequest{
		Name:             utils.Ptr("epel-repo-1"),
		URL:              utils.Ptr("https://epel-repo.org"),
		OrgID:            utils.Ptr(config.CommunityOrg),
		DistributionArch: utils.Ptr("x86_64"),
		DistributionVersions: &[]string{
			config.El9,
		},
	}
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	_, err := dao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "creating of EPEL repositories is not permitted, please use the community repositories")
}

func (suite *RepositoryConfigSuite) TestCreateRepositoryRejectsCommunityOrigin() {
	toCreate := api.RepositoryRequest{
		Name:             utils.Ptr("epel-repo-2"),
		URL:              utils.Ptr("https://epel-repo.org"),
		Origin:           utils.Ptr(config.OriginCommunity),
		OrgID:            utils.Ptr(orgIDTest),
		DistributionArch: utils.Ptr("x86_64"),
		DistributionVersions: &[]string{
			config.El9,
		},
	}
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	_, err := dao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "creating of EPEL repositories is not permitted, please use the community repositories")
}

func (suite *RepositoryConfigSuite) TestCreateRepositoryRejectsOfficialEpelURLInUserOrg() {
	toCreate := api.RepositoryRequest{
		Name:             utils.Ptr("epel-repo-3"),
		URL:              utils.Ptr(config.EPEL10Url),
		OrgID:            utils.Ptr(orgIDTest),
		DistributionArch: utils.Ptr("x86_64"),
		DistributionVersions: &[]string{
			config.El10,
		},
	}
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	_, err := dao.Create(context.Background(), toCreate)
	assert.ErrorContains(suite.T(), err, "creating of EPEL repositories is not permitted, please use the community repositories")
}

func (suite *RepositoryConfigSuite) TestRepositoryUrlInvalid() {
	t := suite.T()
	tx := suite.tx

	invalidURL := "hey/there!"
	invalidURL2 := "golang.org"
	invalidURL3 := "go lang.org"
	name := "name"
	OrgID := seeds.RandomOrgId()

	type testCases struct {
		given    api.RepositoryRequest
		expected string
	}
	invalidItems := []testCases{
		{
			given: api.RepositoryRequest{
				Name:  &name,
				URL:   &invalidURL,
				OrgID: &OrgID,
			},
			expected: "Invalid URL for request.",
		},
		{
			given: api.RepositoryRequest{
				Name:  &name,
				URL:   &invalidURL2,
				OrgID: &OrgID,
			},
			expected: "Invalid URL for request",
		},
		{
			given: api.RepositoryRequest{
				Name:  &name,
				URL:   &invalidURL3,
				OrgID: &OrgID,
			},
			expected: "URL cannot contain whitespace.",
		},
	}
	tx.SavePoint("testrepositorycreateinvalidtest")
	for i := 0; i < len(invalidItems); i++ {
		_, err := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), invalidItems[i].given)
		assert.NotNil(t, err)
		if invalidItems[i].expected == "" {
			assert.NoError(t, err)
		} else {
			assert.Error(t, err)
			if err != nil {
				daoError, ok := err.(*ce.DaoError)
				assert.True(t, ok)
				assert.True(t, daoError.BadValidation)
				assert.Contains(t, daoError.Message, invalidItems[i].expected)
			}
		}
		tx.RollbackTo("testrepositorycreateinvalidtest")
	}
}

func (suite *RepositoryConfigSuite) TestRepositoryCreateBlank() {
	t := suite.T()
	tx := suite.tx

	blank := ""
	name := "name"
	url := "http://foobar.com"
	OrgID := seeds.RandomOrgId()

	type testCases struct {
		given    api.RepositoryRequest
		expected string
	}
	blankItems := []testCases{
		{
			given: api.RepositoryRequest{
				Name:  &blank,
				URL:   &url,
				OrgID: &OrgID,
			},
			expected: "Name cannot be blank.",
		},
		{
			given: api.RepositoryRequest{
				Name:  &name,
				URL:   &blank,
				OrgID: &OrgID,
			},
			expected: "URL cannot be blank for custom and Red Hat repositories",
		},
		{
			given: api.RepositoryRequest{
				Name:  &name,
				URL:   &url,
				OrgID: &blank,
			},
			expected: "Org ID cannot be blank.",
		},
	}
	tx.SavePoint("testrepositorycreateblanktest")
	for i := 0; i < len(blankItems); i++ {
		_, err := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), blankItems[i].given)
		assert.NotNil(t, err)
		if blankItems[i].expected == "" {
			assert.NoError(t, err)
		} else {
			assert.Error(t, err)
			if err != nil {
				daoError, ok := err.(*ce.DaoError)
				assert.True(t, ok)
				assert.True(t, daoError.BadValidation)
				assert.Contains(t, daoError.Message, blankItems[i].expected)
			}
		}
		tx.RollbackTo("testrepositorycreateblanktest")
	}
}

func (suite *RepositoryConfigSuite) TestBulkCreateCleanupURL() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var repository models.Repository

	repo, err := seeds.SeedRepository(tx, 1, seeds.SeedOptions{})
	require.NoError(t, err)

	err = tx.Where("origin not in ?", []string{config.OriginUpload, config.OriginCommunity, config.OriginRedHat}).Where("url = ?", repo[0].URL).First(&repository).Error
	require.NoError(t, err)
	assert.NotEmpty(t, repository)
	urlNoSlash := repository.URL[0 : len(repository.URL)-1]

	// create repository without trailing slash to see that URL is cleaned up before query for repository
	request := []api.RepositoryRequest{
		{
			Name:  utils.Ptr("repo"),
			URL:   utils.Ptr(urlNoSlash),
			OrgID: utils.Ptr(orgID),
		},
	}

	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), request)
	require.Empty(t, errs)
	assert.Equal(t, repository.URL, rr[0].URL)
}

func (suite *RepositoryConfigSuite) TestBulkCreate() {
	t := suite.T()
	tx := suite.tx

	orgID := seeds.RandomOrgId()

	amountToCreate := 15

	requests := make([]api.RepositoryRequest, amountToCreate)
	for i := 0; i < amountToCreate; i++ {
		name := "repo_" + strconv.Itoa(i)
		url := "https://repo_" + strconv.Itoa(i)
		requests[i] = api.RepositoryRequest{
			Name:           &name,
			URL:            &url,
			OrgID:          &orgID,
			ModuleHotfixes: utils.Ptr(i%3 == 0),
		}
	}

	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)
	assert.Empty(t, errs)
	assert.Equal(t, amountToCreate, len(rr))

	for i := 0; i < amountToCreate; i++ {
		var foundRepoConfig models.RepositoryConfiguration
		err := tx.
			Where("name = ? AND org_id = ?", requests[i].Name, orgID).
			Find(&foundRepoConfig).
			Error
		assert.NoError(t, err)
		assert.NotEmpty(t, foundRepoConfig.UUID)
		assert.Equal(t, i%3 == 0, foundRepoConfig.ModuleHotfixes)
	}
}

func (suite *RepositoryConfigSuite) TestBulkCreateRedHat() {
	t := suite.T()
	tx := suite.tx

	orgID := seeds.RandomOrgId()
	requests := make([]api.RepositoryRequest, 1)
	name := "repo_1"
	url := "https://repo.example.com"
	requests[0] = api.RepositoryRequest{
		Name:   &name,
		URL:    &url,
		OrgID:  &orgID,
		Origin: utils.Ptr(config.OriginRedHat),
	}

	_, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)
	assert.Error(t, errs[0])
	assert.ErrorContains(t, errs[0], "origin")
	assert.ErrorContains(t, errs[0], "is not permitted")
}

func (suite *RepositoryConfigSuite) TestBulkCreateUpload() {
	t := suite.T()
	tx := suite.tx

	orgID := seeds.RandomOrgId()
	requests := make([]api.RepositoryRequest, 1)
	requests[0] = api.RepositoryRequest{
		Name:     utils.Ptr("uploadbulktest"),
		Origin:   utils.Ptr(config.OriginUpload),
		OrgID:    &orgID,
		Snapshot: utils.Ptr(true),
	}

	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)
	assert.Empty(t, errs)
	assert.NotEmpty(t, rr[0].LastIntrospectionStatus)

	var foundRepoConfig models.RepositoryConfiguration
	err := tx.
		Where("name = ? AND org_id = ?", requests[0].Name, orgID).
		Find(&foundRepoConfig).
		Error
	assert.NoError(t, err)
	assert.NotEmpty(t, foundRepoConfig.UUID)
}

func (suite *RepositoryConfigSuite) TestBulkCreateUploadSnapshotFalse() {
	t := suite.T()
	tx := suite.tx

	orgID := seeds.RandomOrgId()
	requests := make([]api.RepositoryRequest, 1)
	requests[0] = api.RepositoryRequest{
		Name:     utils.Ptr("uploadbulktest"),
		Origin:   utils.Ptr(config.OriginUpload),
		OrgID:    &orgID,
		Snapshot: utils.Ptr(false),
	}

	_, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)
	assert.NotEmpty(t, errs)
	assert.ErrorContains(t, errs[0], "Snapshot must be true for upload repositories")
}

func (suite *RepositoryConfigSuite) TestBulkCreateOneFails() {
	t := suite.T()
	tx := suite.tx

	orgID := orgIDTest
	accountID := accountIdTest

	requests := []api.RepositoryRequest{
		{
			Name:      utils.Ptr(""),
			URL:       utils.Ptr("https://repo_2_url.org"),
			OrgID:     &orgID,
			AccountID: &accountID,
		},
		{
			Name:      utils.Ptr("repo_1"),
			URL:       utils.Ptr("https://repo_1_url.org"),
			OrgID:     &orgID,
			AccountID: &accountID,
		},
	}

	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)

	assert.NotEmpty(t, errs)
	assert.Empty(t, rr)
	assert.NotNil(t, errs[0])
	assert.Contains(t, errs[0].Error(), "Name")
	assert.Nil(t, errs[1])

	daoError, ok := errs[0].(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.BadValidation)

	urls := []string{}
	for _, request := range requests {
		if request.URL != nil && *request.URL != "" {
			urls = append(urls, *request.URL)
		}
	}
	var count int64
	foundRepoConfig := []models.RepositoryConfiguration{}
	err := tx.Model(&models.RepositoryConfiguration{}).
		Where("repositories.url in (?)", urls).
		Where("repository_configurations.org_id = ?", orgID).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Count(&count).
		Find(&foundRepoConfig).Error
	assert.NoError(t, err)
	assert.Equal(t, int64(0), count)
}

func (suite *RepositoryConfigSuite) TestBulkCreateRejectsCommunityOrg() {
	tx := suite.tx
	requests := []api.RepositoryRequest{
		{
			Name:  utils.Ptr("epel-repo-community-org"),
			URL:   utils.Ptr("https://epel-repo.org"),
			OrgID: utils.Ptr(config.CommunityOrg),
		},
	}
	_, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)
	require.Len(suite.T(), errs, 1)
	assert.ErrorContains(suite.T(), errs[0], "creating of EPEL repositories is not permitted, please use the community repositories")
}

func (suite *RepositoryConfigSuite) TestBulkCreateRejectsCommunityOrigin() {
	tx := suite.tx
	requests := []api.RepositoryRequest{
		{
			Name:   utils.Ptr("epel-repo-community-origin"),
			URL:    utils.Ptr("https://epel-repo.org"),
			OrgID:  utils.Ptr(test_handler.MockOrgId),
			Origin: utils.Ptr(config.OriginCommunity),
		},
	}
	_, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)
	require.Len(suite.T(), errs, 1)
	assert.ErrorContains(suite.T(), errs[0], "creating of EPEL repositories is not permitted, please use the community repositories")
}

func (suite *RepositoryConfigSuite) TestBulkCreateRejectsOfficialEpelURLs() {
	tx := suite.tx
	requests := []api.RepositoryRequest{
		{
			Name:  utils.Ptr("epel-repo-10"),
			URL:   utils.Ptr("https://dl.fedoraproject.org/pub/epel/10/Everything/x86_64/"),
			OrgID: utils.Ptr(test_handler.MockOrgId),
		},
		{
			Name:  utils.Ptr("epel-repo-9"),
			URL:   utils.Ptr("https://dl.fedoraproject.org/pub/epel/9/Everything/x86_64/"),
			OrgID: utils.Ptr(test_handler.MockOrgId),
		},
	}
	_, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkCreate(context.Background(), requests)
	require.Len(suite.T(), errs, 2)
	for i := range errs {
		assert.ErrorContains(suite.T(), errs[i], "creating of EPEL repositories is not permitted, please use the community repositories")
	}
}

func (suite *RepositoryConfigSuite) TestBulkImportNoneExist() {
	t := suite.T()
	tx := suite.tx

	orgID := orgIDTest
	accountID := accountIdTest

	amountToImport := 20

	requests := make([]api.RepositoryRequest, amountToImport)
	for i := range amountToImport {
		name := "repo_" + strconv.Itoa(i)
		url := "https://repo_" + strconv.Itoa(i)
		request := api.RepositoryRequest{
			Name:                 &name,
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
		}
		if i < amountToImport/2 {
			request.URL = utils.Ptr(url)
			request.Snapshot = utils.Ptr(false)
		} else {
			request.Origin = utils.Ptr(config.OriginUpload)
		}
		requests[i] = request
	}
	tx.SavePoint("testbulkimportnoneexist")
	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkImport(context.Background(), requests)
	assert.Empty(t, errs)
	assert.Equal(t, amountToImport, len(rr))
	for i := range rr {
		if rr[i].Origin == config.OriginUpload {
			assert.NotEmpty(t, rr[i].Warnings)
			assert.Equal(t, UploadRepositoryWarning, rr[i].Warnings[0]["description"])
			assert.Equal(t, true, rr[i].Snapshot)
		} else {
			assert.Empty(t, rr[i].Warnings)
		}
	}

	for i := range amountToImport {
		var foundRepoConfig models.RepositoryConfiguration
		err := tx.
			Where("name = ?", requests[i].Name).
			Find(&foundRepoConfig).
			Error
		assert.NoError(t, err)
		assert.NotEmpty(t, foundRepoConfig.UUID)
		if foundRepoConfig.Repository.Origin == config.OriginUpload {
			assert.Equal(t, true, foundRepoConfig.Snapshot)
		}
	}
	tx.RollbackTo("testbulkimportnoneexist")
}

func (suite *RepositoryConfigSuite) TestBulkImportOneExists() {
	t := suite.T()
	tx := suite.tx

	orgID := orgIDTest
	accountID := accountIdTest

	requests := []api.RepositoryRequest{
		{
			Name:                 utils.Ptr("existing_repo"),
			URL:                  utils.Ptr("https://existing_repo_url.org"),
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
			Snapshot:             utils.Ptr(false),
		},
		{
			Name:                 utils.Ptr("new_repo"),
			URL:                  utils.Ptr("https://new_repo_url.org"),
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
			Snapshot:             utils.Ptr(false),
		},
		{
			Name:                 utils.Ptr("existing_upload_repo"),
			Origin:               utils.Ptr(config.OriginUpload),
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
			Snapshot:             utils.Ptr(true),
		},
		{
			Name:                 utils.Ptr("new_upload_repo"),
			Origin:               utils.Ptr(config.OriginUpload),
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
		},
	}

	tx.SavePoint("testbulkimportoneexists")
	_, err := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), requests[0])
	assert.Empty(t, err)
	_, err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), requests[2])
	assert.Empty(t, err)

	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkImport(context.Background(), requests)
	assert.Empty(t, errs)
	assert.Equal(t, 4, len(rr))
	assert.NotEmpty(t, rr[0].Warnings)
	assert.Empty(t, rr[1].Warnings)
	assert.NotEmpty(t, rr[2].Warnings)
	assert.NotEmpty(t, rr[3].Warnings)
	assert.Equal(t, UploadRepositoryWarning, rr[3].Warnings[0]["description"])
	assert.Equal(t, true, rr[3].Snapshot)

	for i := 0; i < 2; i++ {
		var foundRepoConfig models.RepositoryConfiguration
		err := tx.
			Where("name = ?", requests[i].Name).
			Find(&foundRepoConfig).
			Error
		assert.NoError(t, err)
		assert.NotEmpty(t, foundRepoConfig.UUID)
	}
	tx.RollbackTo("testbulkimportoneexists")
}

func (suite *RepositoryConfigSuite) TestBulkImportOneFails() {
	t := suite.T()
	tx := suite.tx

	orgID := orgIDTest
	accountID := accountIdTest

	requests := []api.RepositoryRequest{
		{
			Name:                 utils.Ptr(""),
			URL:                  utils.Ptr("https://existing_repo_url.org"),
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
			Snapshot:             utils.Ptr(false),
		},
		{
			Name:                 utils.Ptr("new_repo"),
			URL:                  utils.Ptr("https://new_repo_url.org"),
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
			Snapshot:             utils.Ptr(false),
		},
	}

	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkImport(context.Background(), requests)

	assert.NotEmpty(t, errs)
	assert.Empty(t, rr)
	assert.NotNil(t, errs[0])
	assert.Contains(t, errs[0].Error(), "Name")
	assert.Nil(t, errs[1])

	daoError, ok := errs[0].(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.BadValidation)

	urls := []string{}
	for _, request := range requests {
		if request.URL != nil && *request.URL != "" {
			urls = append(urls, *request.URL)
		}
	}
	var count int64
	foundRepoConfig := []models.RepositoryConfiguration{}
	err := tx.Model(&models.RepositoryConfiguration{}).
		Where("repositories.url in (?)", urls).
		Where("repository_configurations.org_id = ?", orgID).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Count(&count).
		Find(&foundRepoConfig).Error
	assert.NoError(t, err)
	assert.Equal(t, int64(0), count)
}

func (suite *RepositoryConfigSuite) TestBulkImportCommunityAndEPELRepos() {
	t := suite.T()
	tx := suite.tx

	orgID := orgIDTest
	accountID := accountIdTest

	communityURL := "http://community-import-test.example.com/"

	defer func() {
		config.EPELUrls = []string{config.EPEL8Url, config.EPEL9Url, config.EPEL10Url}
	}()
	config.EPELUrls = []string{communityURL}

	communityRepoRequest := api.RepositoryRequest{
		Name:                 utils.Ptr("community-import-test-repo"),
		URL:                  utils.Ptr(communityURL),
		OrgID:                utils.Ptr(config.CommunityOrg),
		AccountID:            utils.Ptr(accountID),
		DistributionArch:     utils.Ptr("x86_64"),
		DistributionVersions: &[]string{config.El9},
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginCommunity),
	}
	communityRepo := suite.createTestCommunityRepository(communityRepoRequest)

	// Scenario 1: Import an existing communtiy repo, should just return it wihtout warnings.
	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkImport(context.Background(), []api.RepositoryRequest{
		communityRepoRequest,
	})
	assert.Empty(t, errs)
	require.Equal(t, 1, len(rr))
	assert.Equal(t, communityRepo.UUID, rr[0].UUID)
	assert.Empty(t, rr[0].Warnings)

	// Scenario 2: Import with external origin and an "EPEL"" URL.
	// Should detect the EPEL URL and return the existing community EPEL repo.
	rr, errs = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkImport(context.Background(), []api.RepositoryRequest{
		{
			Name:                 utils.Ptr("my-epel-repo"),
			URL:                  utils.Ptr(communityURL),
			OrgID:                &orgID,
			AccountID:            &accountID,
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
			Snapshot:             utils.Ptr(false),
		},
	})
	assert.Empty(t, errs)
	require.Equal(t, 1, len(rr))
	assert.Equal(t, communityRepo.UUID, rr[0].UUID, "should return the community EPEL repo")
	assert.Empty(t, rr[0].Warnings)

	// Scenario 3: Import a community-origin repo that does not exist in the community org, should error
	rr, errs = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkImport(context.Background(), []api.RepositoryRequest{
		{
			Name:                 utils.Ptr("nonexistent-community-repo"),
			URL:                  utils.Ptr("https://nonexistent-community-repo.example.com/"),
			OrgID:                &orgID,
			AccountID:            &accountID,
			Origin:               utils.Ptr(config.OriginCommunity),
			DistributionVersions: &[]string{"any"},
			DistributionArch:     utils.Ptr("any"),
			GpgKey:               utils.Ptr(""),
			MetadataVerification: utils.Ptr(false),
			ModuleHotfixes:       utils.Ptr(false),
			Snapshot:             utils.Ptr(false),
		},
	})
	assert.NotEmpty(t, errs)
	assert.Empty(t, rr)
	assert.NotNil(t, errs[0])
}

func (suite *RepositoryConfigSuite) TestBulkExport() {
	t := suite.T()
	tx := suite.tx

	orgID := orgIDTest
	accountID := accountIdTest
	seedSize := 5
	var repoConfigs []models.RepositoryConfiguration
	var total int64
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, seedSize, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	result := suite.tx.
		Preload("Repository").
		Where("org_id = ?", orgID).
		Order("repository_configurations.name asc").
		Find(&repoConfigs).
		Count(&total)
	assert.Nil(t, result.Error)
	assert.Equal(t, int64(seedSize), total)

	var repoUuids []string
	for i := 0; i < seedSize; i++ {
		repoUuids = append(repoUuids, repoConfigs[i].UUID)
	}
	request := api.RepositoryExportRequest{
		RepositoryUuids: repoUuids,
	}
	uploadRepoName := "yyy_upload_repo_for_export"
	importRequest := api.RepositoryRequest{
		Name:                 utils.Ptr(uploadRepoName),
		OrgID:                &orgID,
		Origin:               utils.Ptr(config.OriginUpload),
		AccountID:            &accountID,
		DistributionVersions: &[]string{"any"},
		DistributionArch:     utils.Ptr("any"),
		GpgKey:               utils.Ptr(""),
		MetadataVerification: utils.Ptr(false),
		ModuleHotfixes:       utils.Ptr(false),
		Snapshot:             utils.Ptr(true),
	}
	rr, errs := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkImport(context.Background(), []api.RepositoryRequest{importRequest})
	assert.Empty(t, errs)
	request.RepositoryUuids = append(request.RepositoryUuids, rr[0].UUID)

	response, err := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).BulkExport(context.Background(), orgID, request)
	assert.Empty(t, err)

	assert.Equal(t, seedSize+1, len(response))

	// Verify upload repo is found or other repos are found
	for _, resp := range response {
		if resp.Origin == config.OriginUpload {
			assert.Equal(t, uploadRepoName, resp.Name)
		} else {
			found := false
			for _, rc := range repoConfigs {
				if rc.Repository.URL == resp.URL {
					assert.Equal(t, rc.Name, resp.Name)
					found = true
					break
				}
			}
			assert.True(t, found)
		}
	}
}

func (suite *RepositoryConfigSuite) TestUpdateWithSlash() {
	suite.updateTest("http://example.com/zoom/")
}

func (suite *RepositoryConfigSuite) TestUpdateNoSlash() {
	suite.updateTest("http://example.com/zoomnoslash")
}

func (suite *RepositoryConfigSuite) updateTest(url string) {
	name := "Updated"
	t := suite.T()
	var err error

	createResp, err := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), api.RepositoryRequest{
		Name:  utils.Ptr("NotUpdated"),
		URL:   &url,
		OrgID: utils.Ptr("MyGreatOrg"),
	})
	assert.Nil(t, err)

	_, err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).Update(context.Background(), createResp.OrgID, createResp.UUID,
		api.RepositoryUpdateRequest{
			Name: &name,
			URL:  &url,
		})
	assert.NoError(t, err)

	found := models.RepositoryConfiguration{}
	err = suite.tx.
		First(&found, "org_id = ?", createResp.OrgID).
		Error
	assert.NoError(t, err)
	assert.Equal(t, "Updated", found.Name)
}

func (suite *RepositoryConfigSuite) TestUpdateAttributes() {
	t := suite.T()
	var err error

	createResp, err := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).Create(context.Background(), api.RepositoryRequest{
		Name:                 utils.Ptr("NotUpdated"),
		URL:                  utils.Ptr("http://example.com/testupdateattributes"),
		OrgID:                utils.Ptr("MyGreatOrg"),
		ModuleHotfixes:       utils.Ptr(false),
		MetadataVerification: utils.Ptr(false),
	})
	assert.Nil(t, err)

	_, err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).Update(context.Background(), createResp.OrgID, createResp.UUID,
		api.RepositoryUpdateRequest{
			ModuleHotfixes:       utils.Ptr(true),
			MetadataVerification: utils.Ptr(true),
		})
	assert.NoError(t, err)

	found := models.RepositoryConfiguration{}
	err = suite.tx.
		First(&found, "org_id = ?", createResp.OrgID).
		Error
	assert.NoError(t, err)
	assert.True(t, found.ModuleHotfixes)
	assert.True(t, found.MetadataVerification)
}

func (suite *RepositoryConfigSuite) TestUpdateDuplicateVersions() {
	t := suite.T()

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{})
	duplicateVersions := []string{config.El7, config.El7}

	assert.Nil(t, err)
	found := models.RepositoryConfiguration{}
	suite.tx.First(&found)
	_, err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).Update(context.Background(), found.OrgID, found.UUID,
		api.RepositoryUpdateRequest{
			DistributionVersions: &duplicateVersions,
		})
	assert.Nil(t, err)

	res := suite.tx.Where("uuid = ?", found.UUID).First(&found)
	assert.Nil(t, res.Error)
	assert.Equal(t, pq.StringArray{config.El7}, found.Versions)
}

func (suite *RepositoryConfigSuite) TestUpdateEmpty() {
	name := "Updated"
	arch := ""
	versions := []string{}
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var err error

	// Create a RepositoryConfiguration record
	repoPublic := repoPublicTest.DeepCopy()
	err = tx.Create(&repoPublic).Error
	require.NoError(t, err)

	repoConfig := repoConfigTest1.DeepCopy()
	repoConfig.RepositoryUUID = repoPublic.UUID
	repoConfig.OrgID = orgID
	err = tx.Create(&repoConfig).Error
	require.NoError(t, err)

	// Retrieve the just created RepositoryConfiguration record
	found := models.RepositoryConfiguration{}
	err = tx.
		First(&found, "uuid = ? AND org_id = ?", repoConfig.UUID, orgID).
		Error
	require.NoError(t, err)
	assert.Equal(t, found.UUID, repoConfig.UUID)
	assert.Equal(t, found.AccountID, repoConfig.AccountID)
	assert.Equal(t, found.Arch, repoConfig.Arch)
	assert.Equal(t, found.Name, repoConfig.Name)
	assert.Equal(t, found.OrgID, repoConfig.OrgID)
	assert.Equal(t, found.RepositoryUUID, repoConfig.RepositoryUUID)
	assert.Equal(t, found.Versions, repoConfig.Versions)
	assert.Equal(t, found.GpgKey, repoConfig.GpgKey)
	assert.Equal(t, found.MetadataVerification, repoConfig.MetadataVerification)
	assert.NotEmpty(t, found.Arch)

	// Update the RepositoryConfiguration record using dao method
	_, err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Update(context.Background(), found.OrgID, found.UUID,
		api.RepositoryUpdateRequest{
			Name:                 &name,
			DistributionArch:     &arch,
			DistributionVersions: &versions,
		})
	assert.NoError(t, err)

	// Check the updated data
	err = tx.
		First(&found, "uuid = ? AND org_id = ?", repoConfig.UUID, orgID).
		Error
	require.NoError(t, err)
	assert.Equal(t, name, found.Name)
	assert.Equal(t, found.Arch, config.ANY_ARCH)
}

func (suite *RepositoryConfigSuite) TestDuplicateUpdate() {
	t := suite.T()
	tx := suite.tx

	var err error
	name := "testduplicateupdate - repository"
	url := "https://testduplicate.com"

	repo := repoPublicTest.DeepCopy()
	repoConfig := repoConfigTest1.DeepCopy()
	var created1 api.RepositoryResponse
	var created2 api.RepositoryResponse

	created1, err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).
		Create(context.Background(), api.RepositoryRequest{
			OrgID:     &repoConfig.OrgID,
			AccountID: &repoConfig.AccountID,
			Name:      &repoConfig.Name,
			URL:       &repo.URL,
		})
	assert.NoError(t, err)

	created2, err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).
		Create(context.Background(), api.RepositoryRequest{
			OrgID:     &created1.OrgID,
			AccountID: &created1.AccountID,
			Name:      &name,
			URL:       &url,
		})
	assert.NoError(t, err)

	_, err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Update(
		context.Background(),
		created2.OrgID,
		created2.UUID,
		api.RepositoryUpdateRequest{
			Name: &created1.Name,
			URL:  utils.Ptr("https://testduplicate2.com"),
		})
	assert.Error(t, err)

	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.AlreadyExists)
}

func (suite *RepositoryConfigSuite) TestUpdateNotFound() {
	name := "unique"
	t := suite.T()
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)
	found := models.RepositoryConfiguration{}
	err = suite.tx.
		First(&found, "org_id = ?", orgID).
		Error
	require.NoError(t, err)

	_, err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).Update(context.Background(), "Wrong OrgID!! zomg hacker", found.UUID,
		api.RepositoryUpdateRequest{
			Name: &name,
			URL:  &name,
		})

	require.Error(t, err)
	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
}

func (suite *RepositoryConfigSuite) TestUpdateBlank() {
	t := suite.T()
	tx := suite.tx

	var err error
	name := "Updated"
	url := "http://someUrl.com"
	blank := ""
	orgID := orgIDTest

	repo := repoPublicTest.DeepCopy()
	err = tx.Create(&repo).Error
	require.NoError(t, err)

	repoConfig := repoConfigTest1.DeepCopy()
	repoConfig.RepositoryUUID = repo.UUID
	err = tx.Create(&repoConfig).Error
	require.NoError(t, err)

	found := models.RepositoryConfiguration{}
	err = tx.
		Preload("Repository").
		First(&found, "uuid = ? AND org_id = ?", repoConfig.UUID, orgID).
		Error
	require.NoError(t, err)

	type testCases struct {
		given    api.RepositoryRequest
		expected string
	}
	blankItems := []testCases{
		{
			given: api.RepositoryRequest{
				Name: &blank,
				URL:  &url,
			},
			expected: "Name cannot be blank.",
		},
		{
			given: api.RepositoryRequest{
				Name: &name,
				URL:  &blank,
			},
			expected: "URL cannot be blank for custom and Red Hat repositories.",
		},
	}
	tx.SavePoint("updateblanktest")
	for i := 0; i < len(blankItems); i++ {
		_, err := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Update(context.Background(), orgID, found.UUID, blankItems[i].given.ToRepositoryUpdateRequest())
		assert.Error(t, err)
		if blankItems[i].expected == "" {
			assert.NoError(t, err)
		} else {
			require.Error(t, err)
			daoError, ok := err.(*ce.DaoError)
			assert.True(t, ok)
			assert.True(t, daoError.BadValidation)
			assert.Contains(t, daoError.Message, blankItems[i].expected)
		}
		tx.RollbackTo("updateblanktest")
	}
}

func (suite *RepositoryConfigSuite) TestFetch() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)
	found := models.RepositoryConfiguration{}
	err = tx.
		Preload("Repository").
		First(&found, "org_id = ?", orgID).
		Error
	assert.NoError(t, err)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	snap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version",
		PublicationHref:             "/pulp/publication",
		DistributionPath:            fmt.Sprintf("/path/to/%v", uuid.NewString()),
		RepositoryConfigurationUUID: found.UUID,
		ContentCounts:               models.ContentCountsType{"rpm.package": int64(3), "rpm.advisory": int64(1)},
		AddedCounts:                 models.ContentCountsType{"rpm.package": int64(1), "rpm.advisory": int64(3)},
		RemovedCounts:               models.ContentCountsType{"rpm.package": int64(2), "rpm.advisory": int64(2)},
	}
	sDao := snapshotDaoImpl{db: tx}
	err = sDao.Create(context.Background(), &snap)
	assert.NoError(t, err)

	err = tx.
		Preload("Repository").Preload("LastSnapshot").
		First(&found, "org_id = ?", orgID).
		Error
	assert.NoError(t, err)

	if config.Get().Features.Snapshots.Enabled {
		suite.mockPulpForListOrFetch(1)
	}

	fetched, err := repoConfigDao.Fetch(context.Background(), found.OrgID, found.UUID)
	assert.Nil(t, err)
	assert.Equal(t, found.UUID, fetched.UUID)
	assert.Equal(t, found.Name, fetched.Name)
	assert.Equal(t, found.Repository.URL, fetched.URL)
	assert.Equal(t, found.LastSnapshot.UUID, fetched.LastSnapshot.UUID)
	assert.Equal(t, found.UUID, fetched.LastSnapshot.RepositoryUUID)
	assert.Equal(t, found.Name, fetched.LastSnapshot.RepositoryName)

	if config.Get().Features.Snapshots.Enabled {
		assert.Equal(t, testContentPath+"/", fetched.LastSnapshot.URL)
		assert.Equal(t, testContentPath+"/"+fetched.UUID+"/latest/", fetched.LatestSnapshotURL)
	}
}

func (suite *RepositoryConfigSuite) TestFetchByRepo() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)
	found := models.RepositoryConfiguration{}
	err = tx.
		Preload("Repository").
		First(&found, "org_id = ?", orgID).
		Error
	assert.NoError(t, err)

	fetched, err := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).FetchByRepoUuid(context.Background(), found.OrgID, found.RepositoryUUID)
	assert.Nil(t, err)
	assert.Equal(t, found.UUID, fetched.UUID)
	assert.Equal(t, found.Name, fetched.Name)
	assert.Equal(t, found.Repository.URL, fetched.URL)
}

func (suite *RepositoryConfigSuite) TestFetchWithoutOrgID() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)
	found := models.RepositoryConfiguration{}
	err = tx.
		First(&found, "org_id = ?", orgID).
		Error
	assert.NoError(t, err)

	fetched, err := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).FetchWithoutOrgID(context.Background(), found.UUID, false)
	assert.Nil(t, err)
	assert.Equal(t, found.UUID, fetched.UUID)
	assert.Equal(t, found.Name, fetched.Name)
}

func (suite *RepositoryConfigSuite) TestFetchNotFound() {
	t := suite.T()
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)
	found := models.RepositoryConfiguration{}
	err = suite.tx.
		First(&found, "org_id = ?", orgID).
		Error
	assert.NoError(t, err)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	_, err = repoConfigDao.Fetch(context.Background(), "bad org id", found.UUID)
	assert.NotNil(t, err)
	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)

	_, err = repoConfigDao.Fetch(context.Background(), orgID, "bad uuid")
	assert.NotNil(t, err)
	daoError, ok = err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
}

func (suite *RepositoryConfigSuite) TestInternalOnly_FetchRepoConfigsForRepoUUID() {
	t := suite.T()
	numberOfRepos := 10 // Tested with up to 10,000 results

	// Create a Repository record
	repoPublic := repoPublicTest.DeepCopy()
	err := suite.tx.Create(&repoPublic).Error
	require.NoError(t, err)

	// Creat a repositoryConfig referencing above repository
	repoConfig := repoConfigTest1.DeepCopy()
	repoConfig.RepositoryUUID = repoPublic.UUID

	for i := 0; i < numberOfRepos; i++ {
		// Make 10 repoConfigs referring to the same repositoryUUID
		repoConfig.OrgID = seeds.RandomOrgId()
		err = suite.tx.Create(&repoConfig).Error
		assert.Nil(t, err)
	}

	results := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).InternalOnly_FetchRepoConfigsForRepoUUID(context.Background(), repoConfig.RepositoryUUID)

	// Confirm all 10 repoConfigs are returned
	assert.Equal(t, numberOfRepos, len(results))
	// Ensure that the url and Name are successfully returned (both required) for notifications
	assert.NotEmpty(t, results[0].URL)
	assert.NotEmpty(t, results[0].Name)
}

func (suite *RepositoryConfigSuite) TestList() {
	t := suite.T()
	repoConfig := models.RepositoryConfiguration{}
	orgID := seeds.RandomOrgId()
	var total int64
	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
		Origin:  originCustom,
		Partner: "false",
	}
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	result := suite.tx.
		Preload("Repository").
		Where("org_id = ?", orgID).
		Find(&repoConfig).
		Count(&total)
	assert.Nil(t, result.Error)
	assert.Equal(t, int64(1), total)

	snap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version",
		PublicationHref:             "/pulp/publication",
		DistributionPath:            fmt.Sprintf("/path/to/%v", uuid.NewString()),
		RepositoryConfigurationUUID: repoConfig.UUID,
		ContentCounts:               models.ContentCountsType{"rpm.package": int64(3), "rpm.advisory": int64(1)},
		AddedCounts:                 models.ContentCountsType{"rpm.package": int64(1), "rpm.advisory": int64(3)},
		RemovedCounts:               models.ContentCountsType{"rpm.package": int64(2), "rpm.advisory": int64(2)},
	}
	sDao := snapshotDaoImpl{db: suite.tx}
	err = sDao.Create(context.Background(), &snap)
	assert.NoError(t, err)

	err = suite.tx.
		Preload("Repository").Preload("LastSnapshot").
		First(&repoConfig, "org_id = ?", orgID).
		Error
	assert.NoError(t, err)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)
	if config.Get().Features.Snapshots.Enabled {
		suite.mockPulpForListOrFetch(1)
	}

	response, total, err := rDao.List(context.Background(), orgID, pageData, filterData)
	assert.Nil(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 1, len(response.Data))
	if len(response.Data) > 0 {
		assert.Equal(t, repoConfig.Name, response.Data[0].Name)
		assert.Equal(t, repoConfig.Repository.URL, response.Data[0].URL)
		assert.Equal(t, repoConfig.LastSnapshot.UUID, response.Data[0].LastSnapshot.UUID)
		assert.Equal(t, repoConfig.LastSnapshot.RepositoryPath, response.Data[0].LastSnapshot.RepositoryPath)
		assert.Equal(t, repoConfig.UUID, response.Data[0].LastSnapshot.RepositoryUUID)
		assert.Equal(t, repoConfig.Name, response.Data[0].LastSnapshot.RepositoryName)
		if config.Get().Features.Snapshots.Enabled {
			assert.Equal(t, testContentPath+"/", response.Data[0].LastSnapshot.URL)
			assert.Equal(t, testContentPath+"/"+response.Data[0].UUID+"/latest/", response.Data[0].LatestSnapshotURL)
		}
	}
}

func (suite *RepositoryConfigSuite) TestListErrorGettingEntitledFeatures() {
	t := suite.T()
	repoConfig := models.RepositoryConfiguration{}
	orgID := seeds.RandomOrgId()
	var total int64
	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
		Origin:  originCustom,
		Partner: "false",
	}
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	result := suite.tx.
		Preload("Repository").
		Where("org_id = ?", orgID).
		Find(&repoConfig).
		Count(&total)
	assert.Nil(t, result.Error)
	assert.Equal(t, int64(1), total)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, errors.New("error getting entitled features"))
	if config.Get().Features.Snapshots.Enabled {
		suite.mockPulpForListOrFetch(1)
	}

	response, total, err := rDao.List(context.Background(), orgID, pageData, filterData)
	assert.Nil(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 1, len(response.Data))
	if len(response.Data) > 0 {
		assert.Equal(t, repoConfig.Name, response.Data[0].Name)
		assert.Equal(t, repoConfig.Repository.URL, response.Data[0].URL)
	}
}

func (suite *RepositoryConfigSuite) TestListPageDataLimit0() {
	t := suite.T()
	repoConfig := models.RepositoryConfiguration{}
	orgID := seeds.RandomOrgId()
	var total int64
	pageData := api.PaginationData{
		// Limit:  0, << defaults to 0
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
		Origin:  originCustom,
		Partner: "false",
	}
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	result := suite.tx.
		Preload("Repository").
		Where("org_id = ?", orgID).
		Find(&repoConfig).
		Count(&total)
	assert.Nil(t, result.Error)
	assert.Equal(t, int64(1), total)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)
	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.Nil(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 0, len(response.Data)) // We have limited the data to 0, so response.data will return 0
}

func (suite *RepositoryConfigSuite) TestListNoRepositories() {
	t := suite.T()
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	orgID := seeds.RandomOrgId()
	var total int64
	pageData := api.PaginationData{
		Limit:  100,
		Offset: 0,
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
		Origin:  originCustom,
		Partner: "false",
	}

	result := suite.tx.Where("org_id = ?", orgID).Find(&repoConfigs).Count(&total)
	assert.Nil(t, result.Error)
	assert.Equal(t, int64(0), total)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)

	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.Nil(t, err)
	assert.Empty(t, response.Data)
	assert.Equal(t, int64(0), total)
}

func (suite *RepositoryConfigSuite) TestListPageLimit() {
	t := suite.T()
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  10,
		Offset: 0,
		SortBy: "name",
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: "",
		Origin:  originCustom,
		Partner: "false",
	}

	var total int64
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 20, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	result := suite.tx.Where("org_id = ?", orgID).Find(&repoConfigs).Count(&total)
	assert.Nil(t, result.Error)
	assert.Equal(t, int64(20), total)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)

	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, len(response.Data), pageData.Limit)
	assert.Equal(t, int64(20), total)

	// Asserts that the first item is lower (alphabetically a-z) than the last item.
	firstItem := strings.ToLower(response.Data[0].Name)
	lastItem := strings.ToLower(response.Data[len(response.Data)-1].Name)
	assert.Equal(t, -1, strings.Compare(firstItem, lastItem))
}

func (suite *RepositoryConfigSuite) TestListFilterName() {
	t := suite.T()
	orgID := seeds.RandomOrgId()
	filterData := api.FilterData{Origin: originCustom}

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, 2, seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El9}})
	assert.Nil(t, err)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(1)
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)

	allRepoResp, _, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.NoError(t, err)
	filterData.Name = allRepoResp.Data[0].Name

	response, total, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 1, len(response.Data))
	assert.Equal(t, 1, int(total))

	assert.Equal(t, filterData.Name, response.Data[0].Name)
}

func (suite *RepositoryConfigSuite) TestListFilterUrl() {
	t := suite.T()
	orgID := seeds.RandomOrgId()

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(4)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)

	filterData := api.FilterData{Origin: originCustom, Partner: "false"}

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, 3, seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El9}})
	assert.Nil(t, err)
	allRepoResp, _, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.NoError(t, err)
	filterData.URL = allRepoResp.Data[0].URL

	response, total, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 1, len(response.Data))
	assert.Equal(t, 1, int(total))

	assert.Equal(t, filterData.URL, response.Data[0].URL)

	filterData.URL = allRepoResp.Data[0].URL + "," + allRepoResp.Data[1].URL

	response, total, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)

	assert.Nil(t, err)
	assert.Equal(t, 2, len(response.Data))
	assert.Equal(t, 2, int(total))

	assert.Equal(t, filterData.URL, response.Data[0].URL+","+response.Data[1].URL)

	// Test that it works with urls missing a trailing slash
	filterData.URL = filterData.URL[:len(filterData.URL)-1]
	response, total, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 2, len(response.Data))
	assert.Equal(t, 2, int(total))
}

func (suite *RepositoryConfigSuite) TestListFilterFeature() {
	t := suite.T()
	orgID := seeds.RandomOrgId()

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(5)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"feature1", "feature2", "feature3"}, nil)

	filterData := api.FilterData{Origin: originCustom, Partner: "false"}

	// Create repos with different feature names
	feature1 := "feature1"
	feature2 := "feature2"
	feature1And2 := "feature1,feature2"

	// Create 2 repos with feature1
	_, err := seeds.SeedRepositoryConfigurations(suite.tx, 2, seeds.SeedOptions{
		OrgID:       orgID,
		Versions:    &[]string{config.El9},
		FeatureName: &feature1,
	})
	assert.Nil(t, err)

	// Create 1 repo with feature2
	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{
		OrgID:       orgID,
		Versions:    &[]string{config.El9},
		FeatureName: &feature2,
	})
	assert.Nil(t, err)

	// Create 1 repo with both feature1 and feature2
	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{
		OrgID:       orgID,
		Versions:    &[]string{config.El9},
		FeatureName: &feature1And2,
	})
	assert.Nil(t, err)

	// Create 1 repo with no feature name
	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{
		OrgID:    orgID,
		Versions: &[]string{config.El9},
	})
	assert.Nil(t, err)

	// Test 1: Filter by feature1 - should return 3 repos (2 with feature1 + 1 with both)
	filterData.FeatureName = "feature1"
	response, total, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 3, len(response.Data))
	assert.Equal(t, 3, int(total))

	// Test 2: Filter by feature2 - should return 2 repos (1 with feature2 + 1 with both)
	filterData.FeatureName = "feature2"
	response, total, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 2, len(response.Data))
	assert.Equal(t, 2, int(total))

	// Test 3: Filter by multiple features (feature1,feature2) - should return all 4 repos with features
	filterData.FeatureName = "feature1,feature2"
	response, total, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 4, len(response.Data))
	assert.Equal(t, 4, int(total))

	// Test 4: Filter by non-existent feature - should return 0 repos
	filterData.FeatureName = "nonexistent"
	response, total, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 0, len(response.Data))
	assert.Equal(t, 0, int(total))

	// Test 5: No feature filter - should return all 5 repos (entitled features allow all)
	filterData.FeatureName = ""
	response, total, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 5, len(response.Data))
	assert.Equal(t, 5, int(total))
}

func (suite *RepositoryConfigSuite) TestListFilterUUIDs() {
	t := suite.T()
	orgID := seeds.RandomOrgId()

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(3)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)

	filterData := api.FilterData{Origin: originCustom}

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, 3, seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El9}})
	assert.Nil(t, err)
	allRepoResp, _, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.NoError(t, err)
	filterData.UUID = allRepoResp.Data[0].UUID

	// Test 1
	response, total, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	assert.Nil(t, err)
	assert.Equal(t, 1, len(response.Data))
	assert.Equal(t, 1, int(total))
	assert.Equal(t, filterData.UUID, response.Data[0].UUID)

	filterData.UUID = allRepoResp.Data[0].UUID + "," + allRepoResp.Data[1].UUID

	response, total, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)

	assert.Nil(t, err)
	assert.Equal(t, 2, len(response.Data))
	assert.Equal(t, 2, int(total))

	assert.Equal(t, filterData.UUID, response.Data[0].UUID+","+response.Data[1].UUID)
}

func (suite *RepositoryConfigSuite) TestListFilterVersion() {
	t := suite.T()

	var total int64
	nonEUSQuantity := 20
	EUSQuantity := 5
	extendedRelease := config.EUS
	extendedReleaseVersion := config.DistributionMinorVersions[4].Label //9.4

	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  nonEUSQuantity + EUSQuantity,
		Offset: 0,
		SortBy: "name:desc",
	}
	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: config.El9,
		Origin:  originCustom,
		Partner: "false",
	}

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, nonEUSQuantity, seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El9}})
	assert.Nil(t, err)
	_, err = seeds.SeedRepositoryConfigurations(suite.tx, EUSQuantity, seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El9}, ExtendedRelease: &extendedRelease, ExtendedReleaseVersion: &extendedReleaseVersion})
	assert.Nil(t, err)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(3)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil)

	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, nonEUSQuantity, len(response.Data))
	assert.Equal(t, nonEUSQuantity, int(total))

	// Asserts that list is sorted by name z-a
	firstItem := strings.ToLower(response.Data[0].Name)
	lastItem := strings.ToLower(response.Data[len(response.Data)-1].Name)
	assert.True(t, firstItem > lastItem)

	filterData = api.FilterData{
		Search:  "",
		Arch:    "",
		Version: extendedReleaseVersion,
		Origin:  originCustom,
		Partner: "false",
	}

	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, EUSQuantity, len(response.Data))
	assert.Equal(t, EUSQuantity, int(total))

	filterData = api.FilterData{
		Search:  "",
		Arch:    "",
		Version: fmt.Sprintf("%v,%v", config.El9, extendedReleaseVersion),
		Origin:  originCustom,
		Partner: "false",
	}

	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, EUSQuantity+nonEUSQuantity, len(response.Data))
	assert.Equal(t, EUSQuantity+nonEUSQuantity, int(total))
}

func (suite *RepositoryConfigSuite) TestListFilterArch() {
	t := suite.T()
	tx := suite.tx
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  20,
		Offset: 0,
		SortBy: "url",
	}

	filterData := api.FilterData{
		Search:  "",
		Arch:    "s390x",
		Version: "",
		Origin:  originCustom,
	}

	var total int64

	quantity := 20
	_, err := seeds.SeedRepositoryConfigurations(tx, quantity, seeds.SeedOptions{OrgID: orgID, Arch: &filterData.Arch})
	assert.Nil(t, err)

	result := tx.
		Where("org_id = ? AND arch = ?", orgID, filterData.Arch).
		Find(&repoConfigs).
		Count(&total)

	assert.Nil(t, result.Error)
	assert.Equal(t, int64(quantity), total)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)

	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, quantity, len(response.Data))
	assert.Equal(t, int64(quantity), total)

	// Asserts that list is sorted by url a-z
	firstItem := strings.ToLower(response.Data[0].URL)
	lastItem := strings.ToLower(response.Data[len(response.Data)-1].URL)
	assert.True(t, firstItem < lastItem)
}

func (suite *RepositoryConfigSuite) TestListFilterOrigin() {
	t := suite.T()
	tx := suite.tx
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  20,
		Offset: 0,
		SortBy: "url",
	}

	filterData := api.FilterData{
		Origin: config.OriginExternal,
	}

	var total int64

	quantity := 20
	_, err := seeds.SeedRepositoryConfigurations(tx, quantity, seeds.SeedOptions{OrgID: orgID, Origin: &filterData.Origin})
	assert.Nil(t, err)
	_, err = seeds.SeedRepositoryConfigurations(tx, quantity, seeds.SeedOptions{OrgID: orgID, Origin: utils.Ptr("SomeOther")})
	assert.Nil(t, err)

	result := tx.Joins("inner join repositories on repositories.uuid = repository_configurations.repository_uuid").
		Where("org_id = ? AND repositories.origin = ?", orgID, filterData.Origin).
		Find(&repoConfigs).
		Count(&total)

	assert.Nil(t, result.Error)
	assert.Equal(t, int64(quantity), total)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(2)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)

	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, quantity, len(response.Data))
	assert.Equal(t, int64(quantity), total)

	filterData.Origin = fmt.Sprintf("%v,%v", config.OriginExternal, "notarealorigin")
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, quantity, len(response.Data))
	assert.Equal(t, int64(quantity), total)
}

func (suite *RepositoryConfigSuite) TestListLightwellIgnoreRepos() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()

	base := "lightwell/java/remediated"
	demo := base + "-demo"
	other := "lightwell/python/predisclosure"

	// Three lightwell repos: a base, a repo that shares its "-demo" suffix, and an unrelated one.
	repos := []models.Repository{
		{Origin: config.OriginLightwell, ContentType: config.ContentTypeRpm, PublishedDistURL: "https://pulp.example.com/java/remediated"},
		{Origin: config.OriginLightwell, ContentType: config.ContentTypeRpm, PublishedDistURL: "https://pulp.example.com/java/remediated-demo"},
		{Origin: config.OriginLightwell, ContentType: config.ContentTypeRpm, PublishedDistURL: "https://pulp.example.com/python/predisclosure"},
	}
	require.NoError(t, tx.Create(&repos).Error)

	repoConfigs := []models.RepositoryConfiguration{
		{Name: base, OrgID: orgID, RepositoryUUID: repos[0].UUID},
		{Name: demo, OrgID: orgID, RepositoryUUID: repos[1].UUID},
		{Name: other, OrgID: orgID, RepositoryUUID: repos[2].UUID},
	}
	require.NoError(t, tx.Create(&repoConfigs).Error)

	// A non-lightwell repo, to confirm the origin guard never removes it.
	external, err := seeds.SeedRepositoryConfigurations(tx, 1, seeds.SeedOptions{OrgID: orgID})
	require.NoError(t, err)
	externalName := external[0].Name

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	suite.mockPulpForListOrFetch(2)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{}, nil)

	// The ignore list is read from config at query time, so drive it explicitly here
	// rather than depending on the ambient config.yaml.
	origIgnore := config.Get().Options.LightwellIgnoreRepos
	defer func() { config.Get().Options.LightwellIgnoreRepos = origIgnore }()

	// The lightwell UI lists through the generic endpoint, which does not set Origin;
	// the ignore filter must still apply there.
	filterData := api.FilterData{}

	namesIn := func(resp api.RepositoryCollectionResponse) map[string]bool {
		out := map[string]bool{}
		for _, d := range resp.Data {
			out[d.Name] = true
		}
		return out
	}

	// With no ignore list configured, all repos are returned.
	config.Get().Options.LightwellIgnoreRepos = nil
	resp, _, err := repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	require.NoError(t, err)
	present := namesIn(resp)
	assert.True(t, present[base])
	assert.True(t, present[demo])
	assert.True(t, present[other])
	assert.True(t, present[externalName])

	// The ignore list matches names exactly: ignoring the base name hides only that repo,
	// leaving its "-demo" twin and every other repo in place.
	config.Get().Options.LightwellIgnoreRepos = []string{base}
	resp, _, err = repoConfigDao.List(context.Background(), orgID, api.PaginationData{Limit: -1}, filterData)
	require.NoError(t, err)
	present = namesIn(resp)
	assert.False(t, present[base])
	assert.True(t, present[demo])
	assert.True(t, present[other])
	assert.True(t, present[externalName])
}

func (suite *RepositoryConfigSuite) TestListFilterContentType() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  20,
		Offset: 0,
		SortBy: "url",
	}

	filterData := api.FilterData{
		ContentType: config.ContentTypeRpm,
		Origin:      originCustom,
		Partner:     "false",
	}

	var total int64

	quantity := 20
	_, err := seeds.SeedRepositoryConfigurations(tx, quantity, seeds.SeedOptions{OrgID: orgID, ContentType: &filterData.ContentType})
	assert.Nil(t, err)
	_, err = seeds.SeedRepositoryConfigurations(tx, quantity, seeds.SeedOptions{OrgID: orgID, ContentType: utils.Ptr("SomeOther")})
	assert.Nil(t, err)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)
	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, quantity, len(response.Data))
	assert.Equal(t, int64(quantity), total)
}

func (suite *RepositoryConfigSuite) TestListFilterExtendedRelease() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()

	repoEUS := models.Repository{URL: "https://eus.example.com"}
	err := tx.Create(&repoEUS).Error
	require.NoError(t, err)

	repoE4S := models.Repository{URL: "https://e4s.example.com"}
	err = tx.Create(&repoE4S).Error
	require.NoError(t, err)

	repoRegular := models.Repository{URL: "https://regular.example.com"}
	err = tx.Create(&repoRegular).Error
	require.NoError(t, err)

	repoEUS2 := models.Repository{URL: "https://eus2.example.com"}
	err = tx.Create(&repoEUS2).Error
	require.NoError(t, err)

	err = tx.Create(&models.RepositoryConfiguration{
		Name:                   "EUS Repo 9.4 x86_64",
		OrgID:                  orgID,
		RepositoryUUID:         repoEUS.UUID,
		Arch:                   config.X8664,
		Versions:               pq.StringArray{config.El9},
		ExtendedRelease:        "eus",
		ExtendedReleaseVersion: "9.4",
		FeatureName:            "RHEL-EUS-x86_64",
	}).Error
	require.NoError(t, err)

	err = tx.Create(&models.RepositoryConfiguration{
		Name:                   "E4S Repo 9.4",
		OrgID:                  orgID,
		RepositoryUUID:         repoE4S.UUID,
		Arch:                   config.X8664,
		Versions:               pq.StringArray{config.El9},
		ExtendedRelease:        "e4s",
		ExtendedReleaseVersion: "9.4",
		FeatureName:            "RHEL-E4S-x86_64",
	}).Error
	require.NoError(t, err)

	err = tx.Create(&models.RepositoryConfiguration{
		Name:           "Regular Repo - RHEL 9",
		OrgID:          orgID,
		RepositoryUUID: repoRegular.UUID,
		Arch:           config.X8664,
		Versions:       pq.StringArray{config.El9},
		FeatureName:    "RHEL-OS-x86_64",
	}).Error
	require.NoError(t, err)

	err = tx.Create(&models.RepositoryConfiguration{
		Name:                   "EUS Repo 9.6 x86_64",
		OrgID:                  orgID,
		RepositoryUUID:         repoEUS2.UUID,
		Arch:                   config.X8664,
		Versions:               pq.StringArray{config.El9},
		ExtendedRelease:        "eus",
		ExtendedReleaseVersion: "9.6",
		FeatureName:            "RHEL-EUS-x86_64",
	}).Error
	require.NoError(t, err)

	repoConfigDao := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient)
	pageData := api.PaginationData{Limit: 20, Offset: 0}

	// Test 1: Filter by extended_release=eus
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData := api.FilterData{ExtendedRelease: "eus", Origin: config.OriginExternal}
	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(2), total)
	assert.Equal(t, 2, len(response.Data))
	for _, repo := range response.Data {
		assert.Equal(t, "eus", repo.ExtendedRelease)
		assert.Equal(t, "RHEL-EUS-x86_64", repo.FeatureName)
	}

	// Test 2: Filter by extended_release_version=9.4
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedReleaseVersion: "9.4", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(2), total)
	assert.Equal(t, 2, len(response.Data))
	for _, repo := range response.Data {
		assert.Equal(t, "9.4", repo.ExtendedReleaseVersion)
	}

	// Test 3: Filter by both extended_release=eus AND extended_release_version=9.4
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedRelease: "eus", ExtendedReleaseVersion: "9.4", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 1, len(response.Data))
	assert.Equal(t, "EUS Repo 9.4 x86_64", response.Data[0].Name)

	// Test 4: Filter by extended_release=eus with NO entitlements
	// Should return no feature-gated repos
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{}, nil).Once()
	filterData = api.FilterData{ExtendedRelease: "eus", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(0), total)
	assert.Equal(t, 0, len(response.Data))

	// Test 5: Filter by comma-separated extended_release_version=9.4,9.6
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedReleaseVersion: "9.4,9.6", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(3), total)
	assert.Equal(t, 3, len(response.Data))

	// Test 6: Filter by comma-separated extended_release=eus,e4s
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedRelease: "eus,e4s", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(3), total)
	assert.Equal(t, 3, len(response.Data))

	// Test 7: Filter by extended_release=none
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedRelease: "none", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 1, len(response.Data))
	assert.Equal(t, "Regular Repo - RHEL 9", response.Data[0].Name)

	// Test 8: Filter by extended_release_version=none
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedReleaseVersion: "none", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, 1, len(response.Data))
	assert.Equal(t, "Regular Repo - RHEL 9", response.Data[0].Name)
	assert.Equal(t, "", response.Data[0].ExtendedReleaseVersion)

	// Test 9: Filter by extended_release_version=9.4,none - should return 9.4 repos and regular repo
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedReleaseVersion: "9.4,none", Origin: config.OriginExternal}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(3), total)
	assert.Equal(t, 3, len(response.Data))
	// Should contain either 9.4 or empty string
	for _, repo := range response.Data {
		assert.Contains(t, []string{"9.4", ""}, repo.ExtendedReleaseVersion)
	}

	// Test 10: Sort by OS version (ascending) - should return regular repo (9), 9.4, 9.4, and 9.6 repo
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-EUS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()
	filterData = api.FilterData{ExtendedReleaseVersion: "9.4,9.6,none", Origin: config.OriginExternal}
	pageData = api.PaginationData{Limit: 20, Offset: 0, SortBy: "distribution_versions"}
	response, total, err = repoConfigDao.List(context.Background(), orgID, pageData, filterData)
	assert.NoError(t, err)
	assert.Equal(t, int64(4), total)
	assert.Equal(t, 4, len(response.Data))
	assert.Equal(t, "", response.Data[0].ExtendedReleaseVersion)
	assert.Equal(t, "9.4", response.Data[1].ExtendedReleaseVersion)
	assert.Equal(t, "9.4", response.Data[2].ExtendedReleaseVersion)
	assert.Equal(t, "9.6", response.Data[3].ExtendedReleaseVersion)
}

func (suite *RepositoryConfigSuite) TestListE4SEntitlementGrantsEEUSFeatureRepos() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()

	repoRow := models.Repository{URL: "https://eeus-overlap.example.com"}
	err := tx.Create(&repoRow).Error
	require.NoError(t, err)

	err = tx.Create(&models.RepositoryConfiguration{
		Name:            "EEUS repo (E4S entitlement overlap)",
		OrgID:           orgID,
		RepositoryUUID:  repoRow.UUID,
		Arch:            config.X8664,
		Versions:        pq.StringArray{config.El10},
		ExtendedRelease: config.EEUS,
		FeatureName:     "RHEL-EEUS-x86_64,RHEL-E4S-x86_64",
	}).Error
	require.NoError(t, err)

	repoConfigDao := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient)
	pageData := api.PaginationData{Limit: 20, Offset: 0}
	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64", "RHEL-E4S-x86_64"}, nil).Once()

	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, api.FilterData{Origin: config.OriginExternal})
	assert.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, response.Data, 1)
	assert.Equal(t, "RHEL-EEUS-x86_64,RHEL-E4S-x86_64", response.Data[0].FeatureName)
}

func (suite *RepositoryConfigSuite) TestListFilterStatus() {
	t := suite.T()
	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  40,
		Offset: 0,
		SortBy: "last_introspection_status",
	}

	filterData := api.FilterData{
		Search: "",
		Status: config.StatusValid + "," + config.StatusPending,
		Origin: originCustom,
	}

	statuses := [4]string{
		config.StatusValid,
		config.StatusPending,
		config.StatusUnavailable,
		config.StatusInvalid,
	}

	quantity := 40

	_, err := seeds.SeedTasks(suite.tx, 20, seeds.TaskSeedOptions{
		OrgID: orgID, Typename: "snapshot", Status: config.TaskStatusCompleted,
	})
	assert.Nil(t, err)
	_, err = seeds.SeedTasks(suite.tx, 20, seeds.TaskSeedOptions{
		OrgID: orgID, Typename: "add-uploads-repository", Status: config.TaskStatusCompleted,
	})
	assert.Nil(t, err)

	tasks := []models.TaskInfo{}
	result := suite.tx.
		Where("org_id = ?", orgID).
		Order("started_at DESC").
		Find(&tasks)
	assert.Nil(t, result.Error)

	for i := 0; i < 4; i++ {
		_, err := seeds.SeedRepositoryConfigurations(suite.tx, quantity/4,
			seeds.SeedOptions{OrgID: orgID, Status: &statuses[i], TaskID: tasks[i].Id.String()})
		assert.Nil(t, err)
	}

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)
	response, count, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, 20, len(response.Data))
	assert.Equal(t, int64(20), count)

	// Asserts that list is sorted by last_introspection_status a-z
	firstItem := strings.ToLower(response.Data[0].LastIntrospectionStatus)
	lastItem := strings.ToLower(response.Data[len(response.Data)-1].LastIntrospectionStatus)
	assert.True(t, firstItem < lastItem)
}

func (suite *RepositoryConfigSuite) TestListFilterMultipleArch() {
	t := suite.T()
	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  20,
		Offset: 0,
		SortBy: "distribution_arch",
	}

	filterData := api.FilterData{
		Search:  "",
		Arch:    "x86_64,s390x",
		Version: "",
		Origin:  originCustom,
		Partner: "false",
	}

	quantity := 20

	x86ref := "x86_64"
	s390xref := "s390x"

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, 10, seeds.SeedOptions{OrgID: orgID, Arch: &s390xref})
	assert.Nil(t, err)
	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 30, seeds.SeedOptions{OrgID: orgID, Arch: &x86ref})
	assert.Nil(t, err)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)
	response, count, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, quantity, len(response.Data))
	assert.Equal(t, int64(40), count)

	// By setting SortBy to "arch asc" we now expect the first page arches to be half and half s390x/x86_64
	firstItem := response.Data[0].DistributionArch
	lastItem := response.Data[len(response.Data)-1].DistributionArch

	assert.Equal(t, firstItem, "s390x")
	assert.Equal(t, lastItem, "x86_64")
}

func (suite *RepositoryConfigSuite) TestListFilterMultipleVersions() {
	t := suite.T()
	orgID := seeds.RandomOrgId()
	pageData := api.PaginationData{
		Limit:  20,
		Offset: 0,
		SortBy: "distribution_versions",
	}

	filterData := api.FilterData{
		Search:  "",
		Arch:    "",
		Version: config.El7 + "," + config.El9,
		Origin:  originCustom,
		Partner: "false",
	}

	quantity := 20

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, quantity/4,
		seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El7, config.El8, config.El9, config.El10}})
	assert.Nil(t, err)

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, quantity/4,
		seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El7}})
	assert.Nil(t, err)

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, quantity/4,
		seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El8, config.El9, config.El10}})
	assert.Nil(t, err)

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, quantity/4,
		seeds.SeedOptions{OrgID: orgID, Versions: &[]string{config.El9, config.El10}})
	assert.Nil(t, err)

	// Seed data to a 2nd org to verify no crossover
	_, err = seeds.SeedRepositoryConfigurations(suite.tx, quantity,
		seeds.SeedOptions{OrgID: "kdksfkdf", Versions: &[]string{config.El7, config.El8, config.El9, config.El10}})
	assert.Nil(t, err)

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)
	response, count, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, quantity, len(response.Data))
	assert.Equal(t, int64(quantity), count)

	// By setting the above seed values and SortBy to "version asc", we expect the first page to
	// contain 5 versions of length 1, 5 versions of length 4, 5 versions of length 3, and 5 versions of length 2:
	// [7], [7, 8, 9, 10], [8, 9, 10], [9, 10]
	firstItem := len(response.Data[0].DistributionVersions)
	secondItem := len(response.Data[5].DistributionVersions)
	thirdItem := len(response.Data[10].DistributionVersions)
	lastItem := len(response.Data[len(response.Data)-1].DistributionVersions)

	assert.Equal(t, firstItem, 1)
	assert.Equal(t, secondItem, 4)
	assert.Equal(t, thirdItem, 3)
	assert.Equal(t, lastItem, 2)
}

func (suite *RepositoryConfigSuite) TestListFilterSearch() {
	t := suite.T()
	tx := suite.tx
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	orgID := seeds.RandomOrgId()
	accountID := seeds.RandomAccountId()
	name := "my repo"
	url := "http://testsearchfilter.example.com"
	var total, quantity int64
	quantity = 1

	pageData := api.PaginationData{
		Limit:  20,
		Offset: 0,
	}

	filterData := api.FilterData{
		Search:  "testsearchfilter",
		Arch:    "",
		Version: "",
		Origin:  originCustom,
	}

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	_, err := repoConfigDao.Create(context.Background(), api.RepositoryRequest{
		OrgID:     &orgID,
		AccountID: &accountID,
		Name:      &name,
		URL:       &url,
	})
	assert.Nil(t, err)

	result := tx.
		Where("org_id = ?", orgID).
		Find(&repoConfigs).
		Count(&total)
	assert.Nil(t, result.Error)
	assert.Equal(t, quantity, total)

	suite.mockPulpForListOrFetch(1)
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), orgID).Return([]string{"RHEL-OS-x86_64"}, nil)
	response, total, err := repoConfigDao.List(context.Background(), orgID, pageData, filterData)

	assert.Nil(t, err)
	assert.Equal(t, int(quantity), len(response.Data))
	assert.Equal(t, quantity, total)
}

func (suite *RepositoryConfigSuite) TestListReposWithOutdatedSnaps() {
	t := suite.T()
	tx := suite.tx

	repoConfigDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	initResponse, err := repoConfigDao.ListReposWithOutdatedSnapshots(context.Background(), 90)
	assert.Nil(t, err)

	repos, err := seeds.SeedRepositoryConfigurations(tx, 3, seeds.SeedOptions{
		OrgID: orgIDTest,
	})
	assert.Nil(t, err)

	r1, r2, r3 := repos[0], repos[1], repos[2]
	_ = suite.createSnapshotAtSpecifiedTime(r1, time.Now().Add(-2*time.Hour))
	_ = suite.createSnapshotAtSpecifiedTime(r1, time.Now().Add(-1*time.Hour))

	_ = suite.createSnapshotAtSpecifiedTime(r2, time.Now().Add(-100*24*time.Hour))
	_ = suite.createSnapshotAtSpecifiedTime(r2, time.Now().Add(-2*time.Hour))

	_ = suite.createSnapshotAtSpecifiedTime(r3, time.Now().Add(-101*24*time.Hour))
	_ = suite.createSnapshotAtSpecifiedTime(r3, time.Now().Add(-100*24*time.Hour))

	response, err := repoConfigDao.ListReposWithOutdatedSnapshots(context.Background(), 90)
	assert.Nil(t, err)
	assert.Len(t, response, len(initResponse)+2)
	assert.NotEqual(t, -1, slices.IndexFunc(response, func(rc models.RepositoryConfiguration) bool {
		return rc.UUID == r2.UUID
	}))
	assert.NotEqual(t, -1, slices.IndexFunc(response, func(rc models.RepositoryConfiguration) bool {
		return rc.UUID == r3.UUID
	}))
}

func (suite *RepositoryConfigSuite) TestSavePublicUrls() {
	t := suite.T()
	tx := suite.tx
	var count int64
	repoUrls := []string{
		"https://somepublicRepo.example.com/",
		"https://anotherpublicRepo.example.com",
	}

	repoUrlsCleaned := []string{
		"https://somepublicRepo.example.com/",
		"https://anotherpublicRepo.example.com/",
	}

	// Create the two Repository records
	err := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).SavePublicRepos(context.Background(), repoUrls)
	require.NoError(t, err)
	repos := []models.Repository{}
	err = tx.
		Model(&models.Repository{}).
		Where("url in (?)", repoUrlsCleaned).
		Count(&count).
		Find(&repos).
		Error
	require.NoError(t, err)
	assert.Equal(t, int64(len(repos)), count)

	// Repeat to check clause on conflict
	err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).SavePublicRepos(context.Background(), repoUrls)
	assert.NoError(t, err)
	err = tx.
		Model(&models.Repository{}).
		Where("url in (?)", repoUrlsCleaned).
		Count(&count).
		Find(&repos).
		Error
	require.NoError(t, err)
	assert.Equal(t, int64(len(repos)), count)

	// Remove one url and check that it was changed back to false
	noLongerPublic := repoUrlsCleaned[0]
	repoUrls = repoUrls[1:2] // remove the first item
	err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).SavePublicRepos(context.Background(), repoUrls)
	assert.NoError(t, err)

	repo := models.Repository{}
	err = tx.Model(&models.Repository{}).Where("url = ?", noLongerPublic).Find(&repo).Error
	require.NoError(t, err)
	assert.False(t, repo.Public)

	repo = models.Repository{}
	err = tx.Model(&models.Repository{}).Where("url = ?", repoUrlsCleaned[1]).Find(&repo).Error
	require.NoError(t, err)
	assert.True(t, repo.Public)
}

func (suite *RepositoryConfigSuite) TestDelete() {
	t := suite.T()
	tx := suite.tx
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepositoryConfigurations(tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	repoConfig := models.RepositoryConfiguration{}
	err = tx.
		First(&repoConfig, "org_id = ?", orgID).
		Error
	require.NoError(t, err)

	err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).SoftDelete(context.Background(), repoConfig.OrgID, repoConfig.UUID)
	assert.NoError(t, err)

	// Verify soft deleted (not visible in normal query)
	repoConfig2 := models.RepositoryConfiguration{}
	err = tx.
		First(&repoConfig2, "org_id = ? AND uuid = ?", repoConfig.OrgID, repoConfig.UUID).
		Error
	require.Error(t, err)
	assert.Equal(t, "record not found", err.Error())

	// Verify still exists in database with unscoped query
	repoConfig3 := models.RepositoryConfiguration{}
	err = tx.Unscoped().
		First(&repoConfig3, "org_id = ? AND uuid = ?", repoConfig.OrgID, repoConfig.UUID).
		Error
	require.NoError(t, err)
	assert.True(t, repoConfig3.DeletedAt.Valid, "DeletedAt should be set for soft deleted repo")

	// Soft deleting twice should not error
	err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).SoftDelete(context.Background(), repoConfig.OrgID, repoConfig.UUID)
	assert.NoError(t, err)

	// Now hard delete the repository
	err = GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient).Delete(context.Background(), repoConfig.OrgID, repoConfig.UUID)
	assert.NoError(t, err)

	// Verify fully deleted
	repoConfig4 := models.RepositoryConfiguration{}
	err = tx.Unscoped().
		First(&repoConfig4, "org_id = ? AND uuid = ?", repoConfig.OrgID, repoConfig.UUID).
		Error
	require.Error(t, err)
	assert.Equal(t, "record not found", err.Error())
}

func (suite *RepositoryConfigSuite) TestDeleteNotFound() {
	t := suite.T()
	orgID := seeds.RandomOrgId()
	var err error

	_, err = seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	found := models.RepositoryConfiguration{}
	err = suite.tx.
		First(&found, "org_id = ?", orgID).
		Error
	require.NoError(t, err)

	err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).SoftDelete(context.Background(), "bad org id", found.UUID)
	assert.Error(t, err)
	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)

	err = GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient).Delete(context.Background(), "bad org id", found.UUID)
	assert.Error(t, err)
	daoError, ok = err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)

	err = suite.tx.
		First(&found, "org_id = ?", orgID).
		Error
	assert.NoError(t, err)
}

func (suite *RepositoryConfigSuite) TestBulkDelete() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	orgID := seeds.RandomOrgId()
	repoConfigCount := 5

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, repoConfigCount, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	var uuids []string
	err = suite.tx.Model(models.RepositoryConfiguration{}).Where("org_id = ?", orgID).Select("uuid").Find(&uuids).Error
	assert.NoError(t, err)
	assert.Len(t, uuids, repoConfigCount)

	errs := dao.BulkDelete(context.Background(), orgID, uuids)
	assert.Len(t, errs, 0)

	var found []models.RepositoryConfiguration
	err = suite.tx.Where("org_id = ?", orgID).Find(&found).Error
	assert.NoError(t, err)
	assert.Len(t, found, 0)
}

func (suite *RepositoryConfigSuite) TestUpdateLastSnapshotTask() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	orgID := seeds.RandomOrgId()
	repoConfigCount := 1

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, repoConfigCount, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	var uuids []string
	err = suite.tx.Model(models.RepositoryConfiguration{}).Where("org_id = ?", orgID).Select("repository_uuid").Find(&uuids).Error
	assert.NoError(t, err)
	assert.Len(t, uuids, repoConfigCount)

	tasks, err := seeds.SeedTasks(suite.tx, 1, seeds.TaskSeedOptions{Status: "finished"})
	require.NoError(t, err)

	taskUUID := tasks[0].Id.String()

	err = dao.UpdateLastSnapshotTask(context.Background(), taskUUID, orgID, uuids[0])
	assert.Nil(t, err)

	var found []models.RepositoryConfiguration
	err = suite.tx.Where("org_id = ?", orgID).Find(&found).Error
	assert.NoError(t, err)
	assert.Equal(t, taskUUID, found[0].LastSnapshotTaskUUID)
}

func (suite *RepositoryConfigSuite) TestBulkDeleteOneNotFound() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	orgID := seeds.RandomOrgId()
	repoConfigCount := 5

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, repoConfigCount, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	var uuids []string
	err = suite.tx.Model(models.RepositoryConfiguration{}).Where("org_id = ?", orgID).Select("uuid").Find(&uuids).Error
	assert.NoError(t, err)
	assert.Len(t, uuids, repoConfigCount)
	uuids[1] = uuid.NewString()

	errs := dao.BulkDelete(context.Background(), orgID, uuids)
	assert.Len(t, errs, repoConfigCount)
	assert.Error(t, errs[1])

	var found []models.RepositoryConfiguration
	err = suite.tx.Where("org_id = ?", orgID).Find(&found).Error
	assert.NoError(t, err)
	assert.Len(t, found, repoConfigCount)
}

func (suite *RepositoryConfigSuite) TestBulkDeleteRedhatRepository() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	orgID := config.RedHatOrg
	repoConfigCount := 5
	existingRepoConfigCount := int64(0)

	suite.tx.Model(models.RepositoryConfiguration{}).Where("org_id = ?", config.RedHatOrg).Count(&existingRepoConfigCount)

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, repoConfigCount, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	errs := dao.BulkDelete(context.Background(), orgID, []string{"doesn't matter"})
	assert.Len(t, errs, 1)
	assert.Equal(t, ce.HttpCodeForDaoError(errs[0]), 404)

	var found []models.RepositoryConfiguration
	err = suite.tx.Where("org_id = ?", orgID).Find(&found).Error
	assert.NoError(t, err)
	assert.Len(t, found, repoConfigCount+int(existingRepoConfigCount))
}

func (suite *RepositoryConfigSuite) TestBulkDeleteMultipleNotFound() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	orgID := seeds.RandomOrgId()
	repoConfigCount := 5

	_, err := seeds.SeedRepositoryConfigurations(suite.tx, repoConfigCount, seeds.SeedOptions{OrgID: orgID})
	assert.Nil(t, err)

	var uuids []string
	err = suite.tx.Model(models.RepositoryConfiguration{}).Where("org_id = ?", orgID).Select("uuid").Find(&uuids).Error
	assert.NoError(t, err)
	assert.Len(t, uuids, repoConfigCount)
	uuids[1] = uuid.NewString()
	uuids[3] = uuid.NewString()

	errs := dao.BulkDelete(context.Background(), orgID, uuids)
	assert.Len(t, errs, repoConfigCount)
	assert.Error(t, errs[1])
	assert.Error(t, errs[3])

	var found []models.RepositoryConfiguration
	err = suite.tx.Where("org_id = ?", orgID).Find(&found).Error
	assert.NoError(t, err)
	assert.Len(t, found, repoConfigCount)
}

type MockTimeoutError struct {
	Message string
	Timeout bool
}

func (e MockTimeoutError) Error() string {
	return e.Message
}

func (suite *RepositoryConfigSuite) TestValidateParameters() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()

	// Duplicated name and url
	parameters := api.RepositoryValidationRequest{
		Name: &repoConfig.Name,
		URL:  &repoConfig.Repository.URL,
		UUID: &repoConfig.UUID,
	}

	mockYumRepo.On("Configure", mock.AnythingOfType("yum.YummySettings"))
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(&yum.Repomd{}, 200, nil)
	mockYumRepo.Mock.On("Signature", context.Background()).Return(test.RepomdSignature(), 200, nil)
	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)

	assert.False(t, response.Name.Valid)
	assert.False(t, response.Name.Skipped)
	assert.Contains(t, response.Name.Error, "already exists.")
	assert.False(t, response.URL.Valid)
	assert.False(t, response.URL.Skipped)
	assert.Contains(t, response.URL.Error, "already exists.")

	// Test again with an edit
	mockYumRepo.Mock.On("Repomd").Return(&yum.Repomd{}, 200, nil)
	mockYumRepo.Mock.On("Signature").Return(test.RepomdSignature(), 200, nil)
	response, err = dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{*parameters.UUID})
	assert.NoError(t, err)

	assert.True(t, response.Name.Valid)
	assert.False(t, response.Name.Skipped)
	assert.True(t, response.URL.Valid)
	assert.True(t, response.URL.MetadataPresent)
	assert.False(t, response.URL.Skipped)
}

func (suite *RepositoryConfigSuite) TestValidateParametersNoNameUrl() {
	t := suite.T()
	_, dao, repoConfig := suite.setupValidationTest()

	// Not providing any name or url
	parameters := api.RepositoryValidationRequest{
		Name: nil,
		URL:  nil,
	}
	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)

	assert.False(t, response.Name.Valid)
	assert.True(t, response.Name.Skipped)
	assert.False(t, response.URL.Valid)
	assert.True(t, response.URL.Skipped)
}

func (suite *RepositoryConfigSuite) TestValidateParametersBlankValues() {
	t := suite.T()
	_, dao, repoConfig := suite.setupValidationTest()

	// Blank values
	parameters := api.RepositoryValidationRequest{
		Name: utils.Ptr(""),
		URL:  utils.Ptr(""),
	}
	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)

	assert.False(t, response.Name.Valid)
	assert.False(t, response.Name.Skipped)
	assert.Contains(t, response.Name.Error, "blank")
	assert.False(t, response.URL.Valid)
	assert.False(t, response.URL.Skipped)
	assert.Contains(t, response.URL.Error, "blank")
}

func (suite *RepositoryConfigSuite) TestValidateParametersValidUrlName() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()
	// Providing a valid url & name
	parameters := api.RepositoryValidationRequest{
		Name: utils.Ptr("Some Other Name"),
		URL:  utils.Ptr("http://example.com/"),
	}

	mockYumRepo.On("Configure", mock.AnythingOfType("yum.YummySettings"))
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(&yum.Repomd{}, 200, nil)
	mockYumRepo.Mock.On("Signature", context.Background()).Return(test.RepomdSignature(), 200, nil)

	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)

	assert.True(t, response.Name.Valid)
	assert.False(t, response.Name.Skipped)
	assert.True(t, response.URL.Valid)
	assert.True(t, response.URL.MetadataPresent)
	assert.False(t, response.URL.Skipped)
}

func (suite *RepositoryConfigSuite) TestValidateParametersBadUUIDAndUrl() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()
	// Providing a bad url that doesn't have a repo
	parameters := api.RepositoryValidationRequest{
		UUID: utils.Ptr("not.a.real.UUID"),
		Name: utils.Ptr("Some bad repo!"),
		URL:  utils.Ptr("http://badrepo.example.com/"),
	}

	mockYumRepo.On("Configure", mock.AnythingOfType("yum.YummySettings"))
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(nil, 404, nil)

	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)

	assert.True(t, response.Name.Valid)
	assert.False(t, response.Name.Skipped)
	assert.True(t, response.URL.Valid) // Even if the metadata isn't present, the URL itself is valid
	assert.Equal(t, response.URL.HTTPCode, 404)
	assert.False(t, response.URL.MetadataPresent)
	assert.False(t, response.URL.Skipped)
}

func (suite *RepositoryConfigSuite) TestValidateParametersNameBadUUID() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()
	// Providing a bad url that doesn't have a repo
	parameters := api.RepositoryValidationRequest{
		Name: utils.Ptr("Somebadrepo!"),
	}
	mockYumRepo.Mock.On("Repomd").Return(nil, 404, nil)

	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{"not.a.real.UUID"})
	assert.NoError(t, err)

	assert.True(t, response.Name.Valid)
	assert.False(t, response.Name.Skipped)
}

func (suite *RepositoryConfigSuite) TestValidateParametersTimeOutUrl() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()
	// Providing a timed out url
	parameters := api.RepositoryValidationRequest{
		Name: utils.Ptr("Some Timeout repo!"),
		URL:  utils.Ptr("http://timeout.example.com"),
	}

	timeoutErr := MockTimeoutError{
		Message: " (Client.Timeout exceeded while awaiting headers)",
		Timeout: true,
	}

	mockYumRepo.On("Configure", mock.AnythingOfType("yum.YummySettings"))
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(nil, 0, timeoutErr)

	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)

	assert.True(t, response.Name.Valid)
	assert.False(t, response.Name.Skipped)
	assert.True(t, response.URL.Valid)
	assert.Equal(t, response.URL.HTTPCode, 0)
	assert.False(t, response.URL.MetadataPresent)
	assert.Contains(t, response.URL.Error, "Timeout")
	assert.False(t, response.URL.Skipped)
}

func (suite *RepositoryConfigSuite) TestValidateParametersGpgKey() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()
	// Providing a timed out url
	parameters := api.RepositoryValidationRequest{
		Name:                 utils.Ptr("Good Gpg"),
		URL:                  utils.Ptr("http://goodgpg.example.com/"),
		GPGKey:               test.GpgKey(),
		MetadataVerification: true,
	}

	mockYumRepo.On("Configure", yum.YummySettings{Client: http.DefaultClient, URL: parameters.URL})
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(test.Repomd, 200, nil)
	mockYumRepo.Mock.On("Signature", context.Background()).Return(test.RepomdSignature(), 200, nil)

	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)
	assert.True(t, response.GPGKey.Valid)
	assert.Equal(t, "", response.GPGKey.Error)
	assert.True(t, response.URL.MetadataSignaturePresent)
	assert.True(t, response.URL.Valid)
}

func (suite *RepositoryConfigSuite) TestValidateParametersBadSig() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()
	parameters := api.RepositoryValidationRequest{
		Name:                 utils.Ptr("Good Gpg"),
		URL:                  utils.Ptr("http://badsig.example.com/"),
		GPGKey:               test.GpgKey(),
		MetadataVerification: true,
	}

	badRepomdXml := *test.Repomd.RepomdString + "<BadXML>"
	badRepomd := yum.Repomd{RepomdString: &badRepomdXml}
	mockYumRepo.On("Configure", mock.AnythingOfType("yum.YummySettings"))
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(&badRepomd, 200, nil)
	mockYumRepo.Mock.On("Signature", context.Background()).Return(test.RepomdSignature(), 200, nil)

	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)
	assert.False(t, response.GPGKey.Valid)
	assert.True(t, response.URL.MetadataSignaturePresent)
	assert.True(t, response.URL.Valid)

	// retest disabling metadata verification
	parameters.MetadataVerification = false
	response, err = dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)
	assert.True(t, response.GPGKey.Valid)
	assert.True(t, response.URL.MetadataSignaturePresent)
	assert.True(t, response.URL.Valid)
}

func (suite *RepositoryConfigSuite) TestValidateParametersBadGpgKey() {
	t := suite.T()
	mockYumRepo, dao, repoConfig := suite.setupValidationTest()
	// Providing a timed out url
	parameters := api.RepositoryValidationRequest{
		Name:                 utils.Ptr("Good Gpg"),
		URL:                  utils.Ptr("http://badsig.example.com/"),
		GPGKey:               utils.Ptr("Not a real key"),
		MetadataVerification: true,
	}

	mockYumRepo.On("Configure", mock.AnythingOfType("yum.YummySettings"))
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(test.Repomd, 200, nil)
	mockYumRepo.Mock.On("Signature", context.Background()).Return(test.RepomdSignature(), 200, nil)

	response, err := dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)
	assert.False(t, response.GPGKey.Valid)
	assert.True(t, response.URL.MetadataSignaturePresent)
	assert.True(t, response.URL.Valid)
}

func (suite *RepositoryConfigSuite) TestValidateParametersInvalidCharacters() {
	t := suite.T()
	orgID := seeds.RandomOrgId()
	mockYumRepo := yum.MockYumRepository{}
	dao := repositoryConfigDaoImpl{db: suite.tx, yumRepo: &mockYumRepo}
	repoConfigs, err := seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.NoError(t, err)
	repoConfig := repoConfigs[0]

	mockYumRepo.On("Configure", mock.AnythingOfType("yum.YummySettings"))
	mockYumRepo.Mock.On("Repomd", context.Background()).Return(&yum.Repomd{}, 200, nil)
	mockYumRepo.Mock.On("Signature", context.Background()).Return(test.RepomdSignature(), 200, nil)

	parameters := api.RepositoryValidationRequest{
		Name: utils.Ptr("\u0000"),
	}
	suite.tx.SavePoint("before")
	_, err = dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.Error(t, err)
	if err != nil {
		daoError, ok := err.(*ce.DaoError)
		assert.True(t, ok)
		if ok {
			assert.True(t, daoError.BadValidation)
		}
	}
	suite.tx.RollbackTo("before")

	parameters = api.RepositoryValidationRequest{
		URL: utils.Ptr("\u0000"),
	}
	suite.tx.SavePoint("before")
	_, err = dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.Error(t, err)
	if err != nil {
		daoError, ok := err.(*ce.DaoError)
		assert.True(t, ok)
		if ok {
			assert.True(t, daoError.BadValidation)
		}
	}
	suite.tx.RollbackTo("before")

	parameters = api.RepositoryValidationRequest{
		GPGKey: utils.Ptr("\u0000"),
		URL:    utils.Ptr("http://example.com/"),
	}

	_, err = dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)

	parameters = api.RepositoryValidationRequest{
		UUID: utils.Ptr("\u0000"),
	}
	_, err = dao.ValidateParameters(context.Background(), repoConfig.OrgID, parameters, []string{})
	assert.NoError(t, err)
}

func (suite *RepositoryConfigSuite) setupValidationTest() (*yum.MockYumRepository, repositoryConfigDaoImpl, models.RepositoryConfiguration) {
	t := suite.T()
	orgId := seeds.RandomOrgId()
	_, err := seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgId})
	assert.NoError(t, err)

	mockYumRepo := yum.MockYumRepository{}
	dao := repositoryConfigDaoImpl{
		db:      suite.tx,
		yumRepo: &mockYumRepo,
	}

	repoConfig := models.RepositoryConfiguration{}
	err = suite.tx.
		Preload("Repository").
		First(&repoConfig, "org_id = ?", orgId).
		Error
	require.NoError(t, err)
	return &mockYumRepo, dao, repoConfig
}

func (suite *RepositoryConfigSuite) TestListReposToSnapshot() {
	defer func() {
		config.Get().Options.AlwaysRunCronTasks = false
	}()

	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	externalRepo, err := dao.Create(context.Background(), api.RepositoryRequest{
		Name:                 utils.Ptr("external-repo"),
		URL:                  utils.Ptr("http://external.example.com/"),
		OrgID:                utils.Ptr("123"),
		AccountID:            utils.Ptr("123"),
		DistributionArch:     utils.Ptr("x86_64"),
		DistributionVersions: &[]string{config.El9},
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginExternal),
	})
	assert.NoError(t, err)

	rhRepo1 := suite.createTestRedHatRepository(api.RepositoryRequest{
		Name:                 utils.Ptr("rh-repo-1"),
		URL:                  utils.Ptr("http://redhat1.example.com/"),
		OrgID:                utils.Ptr(config.RedHatOrg),
		AccountID:            utils.Ptr("123"),
		DistributionArch:     utils.Ptr("x86_64"),
		DistributionVersions: &[]string{config.El9},
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginRedHat),
	})

	rhRepo2 := suite.createTestRedHatRepository(api.RepositoryRequest{
		Name:                 utils.Ptr("rh-repo-2"),
		URL:                  utils.Ptr("http://redhat2.example.com/"),
		OrgID:                utils.Ptr(config.RedHatOrg),
		AccountID:            utils.Ptr("123"),
		DistributionArch:     utils.Ptr("x86_64"),
		DistributionVersions: &[]string{config.El9},
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginRedHat),
	})

	communityRepo := suite.createTestCommunityRepository(api.RepositoryRequest{
		Name:                 utils.Ptr("community-repo"),
		URL:                  utils.Ptr("http://community.example.com/"),
		OrgID:                utils.Ptr(config.CommunityOrg),
		AccountID:            utils.Ptr("123"),
		DistributionArch:     utils.Ptr("x86_64"),
		DistributionVersions: &[]string{config.El9},
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginCommunity),
	})
	assert.NoError(t, err)

	yesterday := time.Now().Add(time.Hour * time.Duration(-48))
	fortyFiveMinutesAgo := time.Now().Add(time.Minute * time.Duration(-46))

	testCases := []struct {
		Name                     string
		Repo                     api.RepositoryResponse
		Opts                     *seeds.TaskSeedOptions
		FailedSnapshotCount      int64
		Included                 bool
		Filter                   *ListRepoFilter
		OptionAlwaysRunCronTasks bool
	}{
		// Basic repo tests
		{
			Name:     "External repo never synced",
			Repo:     externalRepo,
			Opts:     nil,
			Included: true,
		},
		{
			Name:     "External repo with recent successful snapshot",
			Repo:     externalRepo,
			Opts:     &seeds.TaskSeedOptions{Status: config.TaskStatusCompleted},
			Included: false,
		},
		{
			Name:     "External repo with old successful snapshot",
			Repo:     externalRepo,
			Opts:     &seeds.TaskSeedOptions{Status: config.TaskStatusCompleted, QueuedAt: &yesterday},
			Included: true,
		},
		{
			Name:     "External repo with running snapshot",
			Repo:     externalRepo,
			Opts:     &seeds.TaskSeedOptions{Status: config.TaskStatusRunning},
			Included: false,
		},
		{
			Name:     "External repo with filter",
			Repo:     externalRepo,
			Opts:     &seeds.TaskSeedOptions{Status: config.TaskStatusCompleted, QueuedAt: &yesterday},
			Included: false,
			Filter:   &ListRepoFilter{URLs: &[]string{"http://not-found.example.com"}},
		},

		// Red Hat repos stale tests (45 minute interval)
		{
			Name:     "Red Hat repo with recent successful snapshot",
			Repo:     rhRepo1,
			Opts:     &seeds.TaskSeedOptions{Status: config.TaskStatusCompleted},
			Included: false,
			Filter:   &ListRepoFilter{URLs: &[]string{rhRepo1.URL}},
		},
		{
			Name:     "Red Hat repo with old successful snapshot",
			Repo:     rhRepo1,
			Opts:     &seeds.TaskSeedOptions{Status: config.TaskStatusCompleted, QueuedAt: &fortyFiveMinutesAgo},
			Included: true,
			Filter:   &ListRepoFilter{URLs: &[]string{rhRepo1.URL, rhRepo2.URL}},
		},

		// Failed repo tests - Red Hat and Community (always retry)
		{
			Name:                "Red Hat repo with recent failed snapshot",
			Repo:                rhRepo1,
			Opts:                &seeds.TaskSeedOptions{RepoConfigUUID: rhRepo1.UUID, Status: config.TaskStatusFailed},
			FailedSnapshotCount: config.FailedSnapshotLimit + 10, // Above limit but still should retry
			Included:            true,
			Filter:              &ListRepoFilter{URLs: &[]string{rhRepo1.URL}},
		},
		{
			Name:                "Community repo with recent failed snapshot",
			Repo:                communityRepo,
			Opts:                &seeds.TaskSeedOptions{RepoConfigUUID: communityRepo.UUID, Status: config.TaskStatusFailed},
			FailedSnapshotCount: config.FailedSnapshotLimit + 10, // Above limit but still should retry
			Included:            true,
			Filter:              &ListRepoFilter{URLs: &[]string{communityRepo.URL}},
		},

		// Failed repo tests - External (conditional retry)
		{
			Name:                "External repo with recent failed snapshot, below limit (no retry - too recent)",
			Repo:                externalRepo,
			Opts:                &seeds.TaskSeedOptions{RepoConfigUUID: externalRepo.UUID, Status: config.TaskStatusFailed},
			FailedSnapshotCount: config.FailedSnapshotLimit - 1,
			Included:            false,
		},
		{
			Name:                "External repo with old failed snapshot, below limit (retry)",
			Repo:                externalRepo,
			Opts:                &seeds.TaskSeedOptions{RepoConfigUUID: externalRepo.UUID, Status: config.TaskStatusFailed, QueuedAt: &yesterday},
			FailedSnapshotCount: config.FailedSnapshotLimit - 1,
			Included:            true,
		},
		{
			Name:                "External repo with old failed snapshot, above limit (no retry)",
			Repo:                externalRepo,
			Opts:                &seeds.TaskSeedOptions{RepoConfigUUID: externalRepo.UUID, Status: config.TaskStatusFailed, QueuedAt: &yesterday},
			FailedSnapshotCount: config.FailedSnapshotLimit + 1,
			Included:            false,
		},

		// Force snapshot test
		{
			Name:                     "External repo with recent successful snapshot but always run enabled",
			Repo:                     externalRepo,
			Opts:                     &seeds.TaskSeedOptions{RepoConfigUUID: externalRepo.UUID, Status: config.TaskStatusCompleted},
			Included:                 true,
			OptionAlwaysRunCronTasks: true,
		},
	}

	for _, testCase := range testCases {
		var testsAllRHReposReturned bool

		err = suite.tx.Where("uuid = ?", testCase.Repo.UUID).Model(&models.RepositoryConfiguration{}).UpdateColumn("failed_snapshot_count", testCase.FailedSnapshotCount).Error
		assert.NoError(t, err)

		if testCase.Opts != nil {
			testsAllRHReposReturned = testCase.Repo.UUID == rhRepo1.UUID && testCase.Opts.QueuedAt != nil && testCase.Opts.Status == config.TaskStatusCompleted

			taskSeedOptions := testCase.Opts
			taskSeedOptions.RepoConfigUUID = testCase.Repo.UUID
			taskSeedOptions.OrgID = testCase.Repo.OrgID

			tasks, err := seeds.SeedTasks(suite.tx, 1, *taskSeedOptions)
			assert.NoError(t, err)

			err = dao.UpdateLastSnapshotTask(context.Background(), tasks[0].Id.String(), testCase.Repo.OrgID, testCase.Repo.RepositoryUUID)
			assert.NoError(t, err)

			// When RedHatRepo1 is expected due to a stale snapshot, RedHatRepo2 must also be included even if not otherwise due
			if testsAllRHReposReturned {
				seedOptions := seeds.TaskSeedOptions{
					RepoConfigUUID: rhRepo2.UUID,
					OrgID:          rhRepo2.OrgID,
					Status:         config.TaskStatusCompleted,
				}

				rhRepo2Tasks, err := seeds.SeedTasks(suite.tx, 1, seedOptions)
				assert.NoError(t, err)

				err = dao.UpdateLastSnapshotTask(context.Background(), rhRepo2Tasks[0].Id.String(), rhRepo2.OrgID, rhRepo2.RepositoryUUID)
				assert.NoError(t, err)
			}
		}

		config.Get().Options.AlwaysRunCronTasks = testCase.OptionAlwaysRunCronTasks

		afterRepos, err := dao.InternalOnly_ListReposToSnapshot(context.Background(), testCase.Filter)
		assert.NoError(t, err)

		var found bool
		for i := range afterRepos {
			if testCase.Repo.UUID == afterRepos[i].UUID {
				found = true
				break
			}
		}
		assert.Equal(t, testCase.Included, found, "Test case %v, expected to be found: %v, but was: %v", testCase.Name, testCase.Included, found)

		// Verify that red hat repo 2 is also found
		if testsAllRHReposReturned {
			found = false
			for _, repo := range afterRepos {
				if rhRepo2.UUID == repo.UUID {
					found = true
					break
				}
			}
			assert.True(t, found, "RedHatRepo2 should also be included when RedHatRepo1 is expected due to stale snapshot")
		}
	}
}

func (suite *RepositoryConfigSuite) TestListReposToSnapshotExtraRepos() {
	// Delete all repo configs to prevent the minimum repo count from taking effect on random repos
	suite.tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&models.RepositoryConfiguration{})
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	// Test with no repos
	afterRepos, err := dao.InternalOnly_ListReposToSnapshot(context.Background(), &ListRepoFilter{
		MinimumInterval: utils.Ptr(24),
	})
	assert.NoError(t, err)
	assert.Empty(t, afterRepos)

	rconfigs := []models.RepositoryConfiguration{}
	// Populate repo configs with tasks
	for i := 0; i < 49; i++ {
		repo := models.Repository{
			URL: "http://example.com/" + fmt.Sprintf("%v", i) + "/",
		}

		query := suite.tx.Create(&repo)
		assert.NoError(t, query.Error)

		task := models.TaskInfo{
			Typename: config.RepositorySnapshotTask,
			Id:       uuid.New(),
			Token:    uuid.New(),
			Queued:   nil,
			Started:  nil,
			Finished: nil,
			Status:   config.TaskStatusCompleted,
		}
		if i == 0 {
			// first task was 48 hours ago
			task.Finished = utils.Ptr(time.Now().Add(-48 * time.Hour))
		} else {
			task.Finished = utils.Ptr(time.Now().Add(time.Duration(i-49) * time.Minute))
		}
		task.Started = task.Finished
		task.Queued = task.Finished

		query = suite.tx.Create(&task)
		assert.NoError(t, query.Error)

		repoConfig := models.RepositoryConfiguration{
			Name:                 "test-list-repos" + fmt.Sprintf("%v", i),
			AccountID:            "someaccount",
			OrgID:                "someorg",
			RepositoryUUID:       repo.UUID,
			Snapshot:             true,
			LastSnapshotTaskUUID: task.Id.String(),
		}
		query = suite.tx.Create(&repoConfig)
		assert.NoError(t, query.Error)
		rconfigs = append(rconfigs, repoConfig)
	}

	afterRepos, err = dao.InternalOnly_ListReposToSnapshot(context.Background(), &ListRepoFilter{
		MinimumInterval: utils.Ptr(24),
	})
	assert.NoError(t, err)
	assert.Len(t, afterRepos, 3)
	assert.Equal(t, rconfigs[0].UUID, afterRepos[0].UUID)
	assert.Equal(t, rconfigs[1].UUID, afterRepos[1].UUID)
	assert.Equal(t, rconfigs[2].UUID, afterRepos[2].UUID)

	afterRepos, err = dao.InternalOnly_ListReposToSnapshot(context.Background(), &ListRepoFilter{
		MinimumInterval: utils.Ptr(49),
	})
	assert.NoError(t, err)
	assert.Len(t, afterRepos, 2)
	assert.Equal(t, rconfigs[0].UUID, afterRepos[0].UUID)
}

func (suite *RepositoryConfigSuite) TestFetchRepoUUIDsByURLs() {
	t := suite.T()
	tx := suite.tx
	dao := GetRepositoryConfigDao(tx, suite.mockPulpClient, suite.mockFsClient)
	orgID := seeds.RandomOrgId()

	// Create test repositories
	repo1, err := dao.Create(context.Background(), api.RepositoryRequest{
		Name:      utils.Ptr("repo1"),
		URL:       utils.Ptr("http://example.com/repo1/"),
		OrgID:     &orgID,
		AccountID: utils.Ptr("test-account"),
	})
	assert.NoError(t, err)

	repo2, err := dao.Create(context.Background(), api.RepositoryRequest{
		Name:      utils.Ptr("repo2"),
		URL:       utils.Ptr("http://example.com/repo2/"),
		OrgID:     &orgID,
		AccountID: utils.Ptr("test-account"),
	})
	assert.NoError(t, err)

	repo3, err := dao.Create(context.Background(), api.RepositoryRequest{
		Name:      utils.Ptr("repo3"),
		URL:       utils.Ptr("http://example.com/repo3/"),
		OrgID:     &orgID,
		AccountID: utils.Ptr("test-account"),
	})
	assert.NoError(t, err)

	// Test fetching all repos
	urls := []string{repo1.URL, repo2.URL, repo3.URL}
	uuids, err := dao.FetchRepoUUIDsByURLs(context.Background(), orgID, urls)
	assert.NoError(t, err)
	assert.Len(t, uuids, 3)
	assert.Contains(t, uuids, repo1.UUID)
	assert.Contains(t, uuids, repo2.UUID)
	assert.Contains(t, uuids, repo3.UUID)

	// Test fetching subset of repos
	urls = []string{repo1.URL, repo2.URL}
	uuids, err = dao.FetchRepoUUIDsByURLs(context.Background(), orgID, urls)
	assert.NoError(t, err)
	assert.Len(t, uuids, 2)
	assert.Contains(t, uuids, repo1.UUID)
	assert.Contains(t, uuids, repo2.UUID)

	// Test with URLs without trailing slashes (should be cleaned up)
	urls = []string{"http://example.com/repo1", "http://example.com/repo2"}
	uuids, err = dao.FetchRepoUUIDsByURLs(context.Background(), orgID, urls)
	assert.NoError(t, err)
	assert.Len(t, uuids, 2)
	assert.Contains(t, uuids, repo1.UUID)
	assert.Contains(t, uuids, repo2.UUID)

	// Test with non-existent URL
	urls = []string{"http://example.com/nonexistent/"}
	_, err = dao.FetchRepoUUIDsByURLs(context.Background(), orgID, urls)
	assert.Error(t, err)
	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)

	// Test with mix of found and not found URLs
	urls = []string{repo1.URL, "http://example.com/nonexistent/"}
	_, err = dao.FetchRepoUUIDsByURLs(context.Background(), orgID, urls)
	assert.Error(t, err)
	daoError, ok = err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)

	// Test with empty URL list
	urls = []string{}
	uuids, err = dao.FetchRepoUUIDsByURLs(context.Background(), orgID, urls)
	assert.NoError(t, err)
	assert.Empty(t, uuids)

	// Test with wrong org ID
	urls = []string{repo1.URL}
	_, err = dao.FetchRepoUUIDsByURLs(context.Background(), "wrong-org-id", urls)
	assert.Error(t, err)
	daoError, ok = err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
}

func (suite *RepositoryConfigSuite) TestRefreshRedHatRepo() {
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	rhRepo := api.RepositoryRequest{
		UUID:                 nil,
		Name:                 utils.Ptr("Some redhat repo"),
		URL:                  utils.Ptr("https://testurl"),
		DistributionVersions: utils.Ptr([]string{"8"}),
		DistributionArch:     utils.Ptr("x86_64"),
		GpgKey:               nil,
		MetadataVerification: utils.Ptr(false),
		Origin:               utils.Ptr(config.OriginRedHat),
		ContentType:          utils.Ptr(config.ContentTypeRpm),
		Snapshot:             utils.Ptr(true),
	}
	response, err := dao.InternalOnly_RefreshPredefinedSnapshotRepo(context.Background(), rhRepo, "another-label", "test-feature")
	assert.NoError(suite.T(), err)

	assert.NotEmpty(suite.T(), response.UUID)
	assert.Equal(suite.T(), config.OriginRedHat, response.Origin)
	assert.Equal(suite.T(), config.RedHatOrg, response.OrgID)
	assert.Equal(suite.T(), "another-label", response.Label)

	// Change the name
	rhRepo.Name = utils.Ptr("another name")

	response, err = dao.InternalOnly_RefreshPredefinedSnapshotRepo(context.Background(), rhRepo, "some-label", "test-feature")
	assert.NoError(suite.T(), err)

	assert.Equal(suite.T(), *rhRepo.Name, response.Name)
	assert.Equal(suite.T(), "some-label", response.Label)
}

func (suite *RepositoryConfigSuite) TestRefreshCommunityRepo() {
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	communityRepo := api.RepositoryRequest{
		UUID:                 nil,
		Name:                 utils.Ptr("Some commnuity repo"),
		URL:                  utils.Ptr("https://testurl"),
		DistributionVersions: utils.Ptr([]string{"8"}),
		DistributionArch:     utils.Ptr("x86_64"),
		GpgKey:               nil,
		MetadataVerification: utils.Ptr(false),
		Origin:               utils.Ptr(config.OriginCommunity),
		ContentType:          utils.Ptr(config.ContentTypeRpm),
		Snapshot:             utils.Ptr(true),
	}
	response, err := dao.InternalOnly_RefreshPredefinedSnapshotRepo(context.Background(), communityRepo, "", "")
	assert.NoError(suite.T(), err)

	assert.NotEmpty(suite.T(), response.UUID)
	assert.Equal(suite.T(), config.OriginCommunity, response.Origin)
	assert.Equal(suite.T(), config.CommunityOrg, response.OrgID)

	// Change the name
	communityRepo.Name = utils.Ptr("another name")

	response, err = dao.InternalOnly_RefreshPredefinedSnapshotRepo(context.Background(), communityRepo, "", "")
	assert.NoError(suite.T(), err)

	assert.Equal(suite.T(), *communityRepo.Name, response.Name)
}

func (suite *RepositoryConfigSuite) TestRefreshLightwellRepo() {
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)

	response, err := dao.InternalOnly_RefreshLightwellRepo(
		context.Background(), config.LightwellOrg, "java-remediated", "remediated", config.ContentTypeMaven, "https://pulp.example.com/content/lightwell/java-remediated/", "java/remediated", "lightwell-network",
	)
	assert.NoError(suite.T(), err)

	assert.NotEmpty(suite.T(), response.UUID)
	assert.Equal(suite.T(), config.OriginLightwell, response.Origin)
	assert.Equal(suite.T(), config.LightwellOrg, response.OrgID)
	assert.Equal(suite.T(), "java-remediated", response.Name)
	assert.Equal(suite.T(), "remediated", response.SecurityLevel)
	assert.Equal(suite.T(), config.ContentTypeMaven, response.ContentType)
	assert.Equal(suite.T(), "https://pulp.example.com/content/lightwell/java-remediated/", response.PublishedDistURL)
	assert.Equal(suite.T(), "java/remediated", response.PublishedDistBasePath)
	assert.Equal(suite.T(), "lightwell-network", response.FeatureName)
	assert.False(suite.T(), response.Snapshot)

	// Call again with updated name to verify idempotent upsert
	response, err = dao.InternalOnly_RefreshLightwellRepo(
		context.Background(), config.LightwellOrg, "java-remediated-updated", "remediated", config.ContentTypeMaven, "https://pulp.example.com/content/lightwell/java-remediated/", "java/remediated", "lightwell-network",
	)
	assert.NoError(suite.T(), err)
	assert.Equal(suite.T(), "java-remediated-updated", response.Name)
	assert.Equal(suite.T(), "lightwell-network", response.FeatureName)
}

func (suite *RepositoryConfigSuite) mockPulpForListOrFetch(times int) {
	if config.Get().Features.Snapshots.Enabled {
		suite.mockPulpClient.WithDomainMock().On("GetContentPath").Return(testContentPath, nil).Times(times)
	}
}

func (suite *RepositoryConfigSuite) TestCombineStatus() {
	t := suite.T()

	cases := []struct {
		Name       string
		RepoConfig *models.RepositoryConfiguration
		Repo       *models.Repository
		Expected   string
	}{
		{
			Name: "Both introspection and snapshot were successful",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusCompleted},
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusValid,
			},
			Expected: "Valid",
		},
		{
			Name: "Introspection and snapshot both pending / running",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusRunning},
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusPending,
			},
			Expected: "Pending",
		},
		{
			Name: "Introspection successful, snapshot is running, and repo has no previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusRunning},
				LastSnapshotUUID: "",
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusValid,
			},
			Expected: "Pending",
		},
		{
			Name: "Introspection successful, snapshot is pending, and repo has no previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusPending},
				LastSnapshotUUID: "",
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusValid,
			},
			Expected: "Pending",
		},
		{
			Name: "Introspection pending, last snapshot successful, and repo has no previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusCompleted},
				LastSnapshotUUID: "",
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusPending,
			},
			Expected: "Pending",
		},
		{
			Name: "Introspection unavailable, last snapshot failed, and repo has no previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusFailed},
				LastSnapshotUUID: "",
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusUnavailable,
			},
			Expected: "Invalid",
		},
		{
			Name: "Introspection failed and last snapshot was successful",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusCompleted},
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusInvalid,
			},
			Expected: "Invalid",
		},
		{
			Name: "Introspection successful, last snapshot failed, and repo has no previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusFailed},
				LastSnapshotUUID: "",
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusValid,
			},
			Expected: "Invalid",
		},
		{
			Name: "Both introspection and snapshot failed and repo has previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusFailed},
				LastSnapshotUUID: uuid.NewString(),
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusInvalid,
			},
			Expected: "Unavailable",
		},
		{
			Name: "Introspection failed, last snapshot failed, and repo has no previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusFailed},
				LastSnapshotUUID: "",
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusInvalid,
			},
			Expected: "Invalid",
		},
		{
			Name: "Introspection unavailable, last snapshot failed, and repo has previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusFailed},
				LastSnapshotUUID: uuid.NewString(),
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusUnavailable,
			},
			Expected: "Unavailable",
		},
		{
			Name: "Introspection unavailable, last snapshot successful, and repo has previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusCompleted},
				LastSnapshotUUID: uuid.NewString(),
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusUnavailable,
			},
			Expected: "Unavailable",
		},
		{
			Name: "Introspection successful, snapshot is running, and repo has previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusRunning},
				LastSnapshotUUID: uuid.NewString(),
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusValid,
			},
			Expected: "Pending",
		},
		{
			Name: "Introspection successful, snapshot is pending, and repo has previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusPending},
				LastSnapshotUUID: uuid.NewString(),
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusValid,
			},
			Expected: "Pending",
		},
		{
			Name: "Introspection successful, last snapshot failed, and repo has previous snapshots",
			RepoConfig: &models.RepositoryConfiguration{
				Snapshot:         true,
				LastSnapshotTask: &models.TaskInfo{Status: config.TaskStatusFailed},
				LastSnapshotUUID: uuid.NewString(),
			},
			Repo: &models.Repository{
				LastIntrospectionStatus: config.StatusValid,
			},
			Expected: "Unavailable",
		},
	}

	for _, testCase := range cases {
		result := combineIntrospectionAndSnapshotStatuses(testCase.RepoConfig, testCase.Repo)
		assert.Equal(t, testCase.Expected, result, testCase.Name)
	}
}

func (suite *RepositoryConfigSuite) TestIncrementResetFailedSnapshotCount() {
	t := suite.T()
	tx := suite.tx

	rConfigs, err := seeds.SeedRepositoryConfigurations(tx, 1, seeds.SeedOptions{})
	require.NoError(t, err)
	rConfig := rConfigs[0]
	daoReg := GetDaoRegistry(tx)
	err = daoReg.RepositoryConfig.InternalOnly_IncrementFailedSnapshotCount(context.Background(), rConfig.UUID)
	assert.NoError(t, err)
	err = daoReg.RepositoryConfig.InternalOnly_IncrementFailedSnapshotCount(context.Background(), rConfig.UUID)
	assert.NoError(t, err)

	err = tx.Where("uuid = ?", rConfig.UUID).Find(&rConfig).Error
	assert.NoError(t, err)
	assert.Equal(t, int64(2), rConfig.FailedSnapshotCount)

	err = daoReg.RepositoryConfig.InternalOnly_ResetFailedSnapshotCount(context.Background(), rConfig.UUID)
	assert.NoError(t, err)
	err = tx.Where("uuid = ?", rConfig.UUID).Find(&rConfig).Error
	assert.NoError(t, err)
	assert.Equal(t, int64(0), rConfig.FailedSnapshotCount)
}

func (suite *RepositoryConfigSuite) TestIncrementResetFailedSnapshotCountWithNilUUID() {
	t := suite.T()
	tx := suite.tx

	daoReg := GetDaoRegistry(tx)
	err := daoReg.RepositoryConfig.InternalOnly_IncrementFailedSnapshotCount(context.Background(), "")
	assert.NotNil(t, err)

	err = daoReg.RepositoryConfig.InternalOnly_ResetFailedSnapshotCount(context.Background(), "")
	assert.NotNil(t, err)
}

func (suite *RepositoryConfigSuite) TestFetchRepoConfigsForTemplate() {
	t := suite.T()
	tx := suite.tx
	daoReg := GetDaoRegistry(tx)
	orgID := seeds.RandomOrgId()

	repoConfigs, err := seeds.SeedRepositoryConfigurations(tx, 1, seeds.SeedOptions{OrgID: orgID})
	require.NoError(t, err)
	repoConfig := repoConfigs[0]
	err = tx.
		Preload("Repository").
		Where("uuid = ?", repoConfig.UUID).
		First(&repoConfig).
		Error
	require.NoError(t, err)

	snapshots, err := seeds.SeedSnapshots(tx, repoConfig.UUID, 1)
	require.NoError(t, err)

	templates, err := seeds.SeedTemplates(tx, 1, seeds.TemplateSeedOptions{OrgID: orgID, RepositoryConfigUUIDs: []string{repoConfig.UUID}, Snapshots: snapshots})
	require.NoError(t, err)
	template := templates[0]
	err = tx.
		Preload("TemplateRepositoryConfigurations").
		Where("uuid = ?", template.UUID).
		First(&template).
		Error
	require.NoError(t, err)

	templateRepoConfigs, err := daoReg.RepositoryConfig.InternalOnly_FetchRepoConfigsForTemplate(context.Background(), template)
	assert.NoError(t, err)
	assert.Equal(t, len(repoConfigs), len(templateRepoConfigs))
	assert.Equal(t, []models.RepositoryConfiguration{repoConfig}, templateRepoConfigs)
}

func (suite *RepositoryConfigSuite) createSnapshotAtSpecifiedTime(rConfig models.RepositoryConfiguration, CreatedAt time.Time) models.Snapshot {
	t := suite.T()
	tx := suite.tx

	snap := models.Snapshot{
		Base:                        models.Base{CreatedAt: CreatedAt},
		VersionHref:                 "/pulp/version",
		PublicationHref:             "/pulp/publication",
		DistributionPath:            fmt.Sprintf("/path/to/%v", uuid.NewString()),
		RepositoryConfigurationUUID: rConfig.UUID,
		ContentCounts:               models.ContentCountsType{"rpm.package": int64(3), "rpm.advisory": int64(1)},
		AddedCounts:                 models.ContentCountsType{"rpm.package": int64(1), "rpm.advisory": int64(3)},
		RemovedCounts:               models.ContentCountsType{"rpm.package": int64(2), "rpm.advisory": int64(2)},
	}

	sDao := snapshotDaoImpl{db: tx}
	err := sDao.Create(context.Background(), &snap)
	assert.NoError(t, err)
	return snap
}

func (s *RepositoryConfigSuite) getRepoConfigDao() repositoryConfigDaoImpl {
	return repositoryConfigDaoImpl{db: s.tx}
}

func (s *RepositoryConfigSuite) TestSetPartnerRepo_MarkUploadAsPartner() {
	t := s.T()
	ctx := context.Background()
	dao := s.getRepoConfigDao()

	repo := createTestUploadRepository(t, s.tx)
	repoConfig := createTestPartnerRepoConfig(t, s.tx, repo, seeds.RandomOrgId(), "mark as partner", false)

	err := dao.SetPartnerRepo(ctx, repoConfig.UUID, true)
	require.NoError(t, err)

	var updated models.RepositoryConfiguration
	require.NoError(t, s.tx.Where("uuid = ?", repoConfig.UUID).First(&updated).Error)
	assert.True(t, updated.Partner)
}

func (s *RepositoryConfigSuite) TestSetPartnerRepo_RejectExternalOrigin() {
	t := s.T()
	ctx := context.Background()
	dao := s.getRepoConfigDao()

	repo := models.Repository{
		Base:        models.Base{UUID: uuid.NewString()},
		URL:         "https://example.com/repo",
		Origin:      config.OriginExternal,
		ContentType: config.ContentTypeRpm,
	}
	require.NoError(t, s.tx.Create(&repo).Error)

	repoConfig := models.RepositoryConfiguration{
		Base:           models.Base{UUID: uuid.NewString()},
		Name:           "external repo",
		OrgID:          seeds.RandomOrgId(),
		AccountID:      seeds.RandomAccountId(),
		RepositoryUUID: repo.UUID,
	}
	require.NoError(t, s.tx.Create(&repoConfig).Error)

	err := dao.SetPartnerRepo(ctx, repoConfig.UUID, true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Only upload repositories can be marked as partner")
}

func (s *RepositoryConfigSuite) TestSetPartnerRepo_UnmarkWithNoPublishedSnapshots() {
	t := s.T()
	ctx := context.Background()
	dao := s.getRepoConfigDao()

	repo := createTestUploadRepository(t, s.tx)
	repoConfig := createTestPartnerRepoConfig(t, s.tx, repo, seeds.RandomOrgId(), "unmark partner", true)

	err := dao.SetPartnerRepo(ctx, repoConfig.UUID, false)
	require.NoError(t, err)

	var updated models.RepositoryConfiguration
	require.NoError(t, s.tx.Where("uuid = ?", repoConfig.UUID).First(&updated).Error)
	assert.False(t, updated.Partner)
}

func (s *RepositoryConfigSuite) TestSetPartnerRepo_RejectUnmarkWithPublishedSnapshot() {
	t := s.T()
	ctx := context.Background()
	dao := s.getRepoConfigDao()

	repo := createTestUploadRepository(t, s.tx)
	repoConfig := createTestPartnerRepoConfig(t, s.tx, repo, seeds.RandomOrgId(), "has published", true)

	snapshot := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/1",
		PublicationHref:             "/pulp/publication/1",
		DistributionPath:            "/content/1",
		RepositoryPath:              "/content/1",
		DistributionHref:            "/pulp/distribution/1",
		RepositoryConfigurationUUID: repoConfig.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		DetectedOSVersion:           "9",
		Published:                   true,
	}
	require.NoError(t, s.tx.Create(&snapshot).Error)

	err := dao.SetPartnerRepo(ctx, repoConfig.UUID, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Cannot unmark partner while published snapshots exist")
}

func (s *RepositoryConfigSuite) TestSetPartnerRepo_UnmarkWithDeletedPublishedSnapshot() {
	t := s.T()
	ctx := context.Background()
	dao := s.getRepoConfigDao()

	repo := createTestUploadRepository(t, s.tx)
	repoConfig := createTestPartnerRepoConfig(t, s.tx, repo, seeds.RandomOrgId(), "deleted published", true)

	snapshot := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/del",
		PublicationHref:             "/pulp/publication/del",
		DistributionPath:            "/content/del",
		RepositoryPath:              "/content/del",
		DistributionHref:            "/pulp/distribution/del",
		RepositoryConfigurationUUID: repoConfig.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		DetectedOSVersion:           "9",
		Published:                   true,
	}
	require.NoError(t, s.tx.Create(&snapshot).Error)
	deletedAt := gorm.DeletedAt{Time: time.Now(), Valid: true}
	require.NoError(t, s.tx.Model(&snapshot).Update("deleted_at", deletedAt).Error)

	err := dao.SetPartnerRepo(ctx, repoConfig.UUID, false)
	require.NoError(t, err)

	var updated models.RepositoryConfiguration
	require.NoError(t, s.tx.Where("uuid = ?", repoConfig.UUID).First(&updated).Error)
	assert.False(t, updated.Partner)
}

func (s *RepositoryConfigSuite) TestSetPartnerRepo_DoesNotDuplicateRepositoryOrMoveRpms() {
	t := s.T()
	ctx := context.Background()
	dao := s.getRepoConfigDao()

	repo := createTestUploadRepository(t, s.tx)
	repoConfig := createTestPartnerRepoConfig(t, s.tx, repo, seeds.RandomOrgId(), "partner no dup repo", false)

	rpm := models.Rpm{
		Base:     models.Base{UUID: uuid.NewString()},
		Name:     "partner-pkg",
		Arch:     "x86_64",
		Version:  "1.0",
		Release:  "1",
		Epoch:    0,
		Summary:  "pkg",
		Checksum: uuid.NewString(),
	}
	require.NoError(t, s.tx.Create(&rpm).Error)
	require.NoError(t, s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: repo.UUID,
		RpmUUID:        rpm.UUID,
	}).Error)

	var repoCountBefore int64
	require.NoError(t, s.tx.Model(&models.Repository{}).
		Where("origin = ?", config.OriginUpload).
		Count(&repoCountBefore).Error)

	err := dao.SetPartnerRepo(ctx, repoConfig.UUID, true)
	require.NoError(t, err)

	var updated models.RepositoryConfiguration
	require.NoError(t, s.tx.Where("uuid = ?", repoConfig.UUID).First(&updated).Error)
	assert.True(t, updated.Partner)
	assert.Equal(t, repo.UUID, updated.RepositoryUUID, "config must keep pointing at the original repository")

	var repoCountAfter int64
	require.NoError(t, s.tx.Model(&models.Repository{}).
		Where("origin = ?", config.OriginUpload).
		Count(&repoCountAfter).Error)
	assert.Equal(t, repoCountBefore, repoCountAfter, "must not insert an orphan repositories row")

	var linkedRepoUUID string
	require.NoError(t, s.tx.Model(&models.RepositoryRpm{}).
		Select("repository_uuid").
		Where("rpm_uuid = ?", rpm.UUID).
		Scan(&linkedRepoUUID).Error)
	assert.Equal(t, repo.UUID, linkedRepoUUID, "rpm join must stay on the original repository")
}

func setPartnerRepositoriesView(t *testing.T, feature config.Feature, projectIDs ...string) {
	t.Helper()
	cfg := config.Get()
	originalFeature := cfg.Features.PartnerRepositoriesView
	originalProjectFilter := cfg.Options.PartnerRepoListProjectFilter
	t.Cleanup(func() {
		cfg.Features.PartnerRepositoriesView = originalFeature
		cfg.Options.PartnerRepoListProjectFilter = originalProjectFilter
	})
	cfg.Features.PartnerRepositoriesView = feature
	cfg.Options.PartnerRepoListProjectFilter = projectIDs
}

func (suite *RepositoryConfigSuite) TestListPartnerRepoVisibilityToForeignOrg() {
	t := suite.T()
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-visible-repo", true)

	publishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/pub",
		PublicationHref:             "/pulp/publication/pub",
		DistributionPath:            "/content/pub",
		RepositoryPath:              "/content/pub",
		DistributionHref:            "/pulp/distribution/pub",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}
	require.NoError(t, suite.tx.Create(&publishedSnap).Error)
	require.NoError(t, suite.tx.Model(&partnerRC).Update("last_snapshot_uuid", publishedSnap.UUID).Error)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}

	viewerAccount := seeds.RandomAccountId()
	const viewerUsername = "partner-preview-user"
	ctx := identity.WithIdentity(context.Background(), identity.XRHID{Identity: identity.Identity{
		OrgID:         viewerOrg,
		AccountNumber: viewerAccount,
		User:          &identity.User{Username: viewerUsername},
	}})
	for _, tc := range []struct {
		name    string
		feature config.Feature
		visible bool
	}{
		{name: "disabled", feature: config.Feature{Organizations: &[]string{viewerOrg}}},
		{name: "enabled without allowlists", feature: config.Feature{Enabled: true}, visible: true},
		{name: "org not allowlisted", feature: config.Feature{Enabled: true, Organizations: &[]string{ownerOrg}}},
		{name: "org allowlisted", feature: config.Feature{Enabled: true, Organizations: &[]string{viewerOrg}}, visible: true},
		{name: "account not allowlisted", feature: config.Feature{Enabled: true, Accounts: &[]string{"unrelated-account"}}},
		{name: "account allowlisted", feature: config.Feature{Enabled: true, Accounts: &[]string{viewerAccount}}, visible: true},
		{name: "user not allowlisted", feature: config.Feature{Enabled: true, Users: &[]string{"unrelated-user"}}},
		{name: "user allowlisted", feature: config.Feature{Enabled: true, Users: &[]string{viewerUsername}}, visible: true},
	} {
		suite.Run(tc.name, func() {
			t := suite.T()
			setPartnerRepositoriesView(t, tc.feature)
			suite.mockFsClient.Mock.On("GetEntitledFeatures", ctx, viewerOrg).Return([]string{}, nil).Once()
			suite.mockPulpForListOrFetch(1)

			response, total, err := rDao.List(ctx, viewerOrg, api.PaginationData{Limit: 100}, api.FilterData{UUID: partnerRC.UUID})
			require.NoError(t, err)
			if !tc.visible {
				assert.Zero(t, total)
				assert.Empty(t, response.Data)
				return
			}

			assert.EqualValues(t, 1, total)
			require.Len(t, response.Data, 1)
			found := response.Data[0]
			assert.Equal(t, config.OriginCommunity, found.Origin)
			assert.Equal(t, config.CommunityOrg, found.OrgID)
			assert.NotNil(t, found.LastSnapshot)
			assert.Equal(t, publishedSnap.UUID, found.LastSnapshotUUID)
		})
	}
}

func (suite *RepositoryConfigSuite) TestListPartnerRepoProjectFilter() {
	t := suite.T()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()
	createPublishedPartnerRepo := func(name string, projectID *string) string {
		t.Helper()
		repo := createTestUploadRepository(t, suite.tx)
		repoConfig := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, name, true)
		require.NoError(t, suite.tx.Model(&repoConfig).Update("copr_project_id", projectID).Error)
		snaps, err := seeds.SeedSnapshots(suite.tx, repoConfig.UUID, 1)
		require.NoError(t, err)
		require.NoError(t, suite.tx.Model(&snaps[0]).Update("published", true).Error)
		return repoConfig.UUID
	}
	matching := createPublishedPartnerRepo("matching project", utils.Ptr("1234"))
	nonmatching := createPublishedPartnerRepo("other project", utils.Ptr("5678"))
	nullID := createPublishedPartnerRepo("null project id", nil)
	emptyID := createPublishedPartnerRepo("empty project id", utils.Ptr(""))
	allRepos := []string{matching, nonmatching, nullID, emptyID}
	filter := api.FilterData{UUID: strings.Join(allRepos, ",")}
	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}

	for _, tc := range []struct {
		name       string
		orgID      string
		projectIDs []string
		want       []string
	}{
		{name: "empty filter lists all repos", orgID: viewerOrg, want: allRepos},
		{name: "filter lists matching repos and repos without a project ID", orgID: viewerOrg, projectIDs: []string{"1234"}, want: []string{matching, nullID, emptyID}},
		{name: "owner sees all repos", orgID: ownerOrg, projectIDs: []string{"1234"}, want: allRepos},
	} {
		suite.Run(tc.name, func() {
			t := suite.T()
			setPartnerRepositoriesView(t, config.Feature{Enabled: true}, tc.projectIDs...)
			ctx := context.Background()
			suite.mockFsClient.Mock.On("GetEntitledFeatures", ctx, tc.orgID).Return([]string{}, nil).Once()
			suite.mockPulpForListOrFetch(1)

			response, total, err := rDao.List(ctx, tc.orgID, api.PaginationData{Limit: 100}, filter)
			require.NoError(t, err)
			assert.EqualValues(t, len(tc.want), total)
			got := make([]string, len(response.Data))
			for i, repo := range response.Data {
				got[i] = repo.UUID
			}
			assert.ElementsMatch(t, tc.want, got)
		})
	}
}

func (suite *RepositoryConfigSuite) TestListPartnerRepoNotVisibleWithoutPublishedSnapshot() {
	t := suite.T()
	setPartnerRepositoriesView(t, config.Feature{Enabled: true}, "1234")
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-no-snap", true)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}

	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), viewerOrg).Return([]string{}, nil).Once()
	suite.mockPulpForListOrFetch(1)

	response, _, err := rDao.List(context.Background(), viewerOrg, api.PaginationData{Limit: 100}, api.FilterData{})
	require.NoError(t, err)

	for _, r := range response.Data {
		assert.NotEqual(t, partnerRC.UUID, r.UUID, "partner repo without published snapshot should not be visible to foreign org")
	}
}

func (suite *RepositoryConfigSuite) TestListOriginCommunityIncludesForeignPartner() {
	t := suite.T()
	setPartnerRepositoriesView(t, config.Feature{Enabled: true})
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-origin-community", true)

	publishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/origin-community",
		PublicationHref:             "/pulp/publication/origin-community",
		DistributionPath:            "/content/origin-community",
		RepositoryPath:              "/content/origin-community",
		DistributionHref:            "/pulp/distribution/origin-community",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}
	require.NoError(t, suite.tx.Create(&publishedSnap).Error)
	require.NoError(t, suite.tx.Model(&partnerRC).Update("last_snapshot_uuid", publishedSnap.UUID).Error)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), viewerOrg).Return([]string{}, nil).Once()
	suite.mockPulpForListOrFetch(1)

	response, total, err := rDao.List(context.Background(), viewerOrg, api.PaginationData{Limit: 100},
		api.FilterData{Origin: config.OriginCommunity})
	require.NoError(t, err)

	var found *api.RepositoryResponse
	for i := range response.Data {
		if response.Data[i].UUID == partnerRC.UUID {
			found = &response.Data[i]
			break
		}
	}
	require.NotNil(t, found, "foreign partner should match origin=community filter, total=%d", total)
	assert.Equal(t, config.OriginCommunity, found.Origin)
}

func (suite *RepositoryConfigSuite) TestListOriginUploadExcludesForeignPartner() {
	t := suite.T()
	setPartnerRepositoriesView(t, config.Feature{Enabled: true})
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-origin-upload-excl", true)

	publishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/origin-upload",
		PublicationHref:             "/pulp/publication/origin-upload",
		DistributionPath:            "/content/origin-upload",
		RepositoryPath:              "/content/origin-upload",
		DistributionHref:            "/pulp/distribution/origin-upload",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}
	require.NoError(t, suite.tx.Create(&publishedSnap).Error)
	require.NoError(t, suite.tx.Model(&partnerRC).Update("last_snapshot_uuid", publishedSnap.UUID).Error)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), viewerOrg).Return([]string{}, nil).Once()
	suite.mockPulpForListOrFetch(1)

	response, _, err := rDao.List(context.Background(), viewerOrg, api.PaginationData{Limit: 100},
		api.FilterData{Origin: config.OriginUpload})
	require.NoError(t, err)

	for _, r := range response.Data {
		assert.NotEqual(t, partnerRC.UUID, r.UUID, "foreign partner must not match origin=upload")
	}
}

func (suite *RepositoryConfigSuite) TestListPartnerRepoVisibleToOwner() {
	t := suite.T()
	setPartnerRepositoriesView(t, config.Feature{})
	ownerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-owner-view", true)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}

	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), ownerOrg).Return([]string{}, nil).Once()
	suite.mockPulpForListOrFetch(1)

	response, _, err := rDao.List(context.Background(), ownerOrg, api.PaginationData{Limit: 100}, api.FilterData{Origin: config.OriginUpload})
	require.NoError(t, err)

	var found *api.RepositoryResponse
	for i := range response.Data {
		if response.Data[i].UUID == partnerRC.UUID {
			found = &response.Data[i]
			break
		}
	}
	require.NotNil(t, found, "partner repo should always be visible to owner")
	assert.Equal(t, config.OriginUpload, found.Origin, "owner should see the real origin")
	assert.Equal(t, ownerOrg, found.OrgID, "owner should see the real org ID")
}

func (suite *RepositoryConfigSuite) TestListPartnerFilter() {
	t := suite.T()
	ownerOrg := seeds.RandomOrgId()

	repo1 := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo1, ownerOrg, "partner-filter-yes", true)
	repo2 := createTestUploadRepository(t, suite.tx)
	nonPartnerRC := createTestPartnerRepoConfig(t, suite.tx, repo2, ownerOrg, "partner-filter-no", false)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}

	// partner=true should include only partner repos
	suite.mockFsClient.Mock.On("GetEntitledFeatures", context.Background(), ownerOrg).Return([]string{}, nil)
	suite.mockPulpForListOrFetch(2)

	response, _, err := rDao.List(context.Background(), ownerOrg, api.PaginationData{Limit: 100},
		api.FilterData{Origin: config.OriginUpload, Partner: "true"})
	require.NoError(t, err)

	uuids := make([]string, len(response.Data))
	for i, r := range response.Data {
		uuids[i] = r.UUID
	}
	assert.Contains(t, uuids, partnerRC.UUID)
	assert.NotContains(t, uuids, nonPartnerRC.UUID)

	// partner=false should exclude partner repos
	response, _, err = rDao.List(context.Background(), ownerOrg, api.PaginationData{Limit: 100},
		api.FilterData{Origin: config.OriginUpload, Partner: "false"})
	require.NoError(t, err)

	uuids = make([]string, len(response.Data))
	for i, r := range response.Data {
		uuids[i] = r.UUID
	}
	assert.NotContains(t, uuids, partnerRC.UUID)
	assert.Contains(t, uuids, nonPartnerRC.UUID)
}

func (suite *RepositoryConfigSuite) TestFetchPartnerRepoByForeignOrg() {
	t := suite.T()
	// The feature flag controls discovery in List, not direct fetches.
	setPartnerRepositoriesView(t, config.Feature{})
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-fetch-foreign", true)

	publishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/fetch",
		PublicationHref:             "/pulp/publication/fetch",
		DistributionPath:            "/content/fetch",
		RepositoryPath:              "/content/fetch",
		DistributionHref:            "/pulp/distribution/fetch",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}
	require.NoError(t, suite.tx.Create(&publishedSnap).Error)
	require.NoError(t, suite.tx.Model(&partnerRC).Update("last_snapshot_uuid", publishedSnap.UUID).Error)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	suite.mockPulpForListOrFetch(1)

	fetched, err := rDao.Fetch(context.Background(), viewerOrg, partnerRC.UUID)
	require.NoError(t, err)
	assert.Equal(t, partnerRC.UUID, fetched.UUID)
	assert.Equal(t, config.OriginCommunity, fetched.Origin)
	assert.Equal(t, config.CommunityOrg, fetched.OrgID)
}

func (suite *RepositoryConfigSuite) TestFetchPartnerRepoNotFoundWithoutPublishedSnapshot() {
	t := suite.T()
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-fetch-no-snap", true)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}

	_, err := rDao.Fetch(context.Background(), viewerOrg, partnerRC.UUID)
	assert.Error(t, err)
	daoError, ok := err.(*ce.DaoError)
	require.True(t, ok)
	assert.True(t, daoError.NotFound)
}

func (suite *RepositoryConfigSuite) TestPartnerSnapshotOverrideUsesPublished() {
	t := suite.T()
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-snap-override", true)

	publishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/published",
		PublicationHref:             "/pulp/publication/published",
		DistributionPath:            "/content/published",
		RepositoryPath:              "/content/published",
		DistributionHref:            "/pulp/distribution/published",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}
	require.NoError(t, suite.tx.Create(&publishedSnap).Error)

	unpublishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/unpublished",
		PublicationHref:             "/pulp/publication/unpublished",
		DistributionPath:            "/content/unpublished",
		RepositoryPath:              "/content/unpublished",
		DistributionHref:            "/pulp/distribution/unpublished",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   false,
	}
	require.NoError(t, suite.tx.Create(&unpublishedSnap).Error)

	// Set last_snapshot_uuid to the unpublished one (simulating raw state)
	require.NoError(t, suite.tx.Model(&partnerRC).Update("last_snapshot_uuid", unpublishedSnap.UUID).Error)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	suite.mockPulpForListOrFetch(1)

	fetched, err := rDao.Fetch(context.Background(), viewerOrg, partnerRC.UUID)
	require.NoError(t, err)
	assert.Equal(t, publishedSnap.UUID, fetched.LastSnapshotUUID, "foreign viewer should see published snapshot, not the raw unpublished one")
}

func (suite *RepositoryConfigSuite) TestPartnerPackageCountOverrideUsesPublished() {
	t := suite.T()
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := createTestUploadRepository(t, suite.tx)
	// Stale package count as if reflecting the latest (unpublished) snapshot.
	require.NoError(t, suite.tx.Model(&repo).Update("package_count", 100).Error)

	partnerRC := createTestPartnerRepoConfig(t, suite.tx, repo, ownerOrg, "partner-pkg-count-override", true)

	publishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/published-pkg",
		PublicationHref:             "/pulp/publication/published-pkg",
		DistributionPath:            "/content/published-pkg",
		RepositoryPath:              "/content/published-pkg",
		DistributionHref:            "/pulp/distribution/published-pkg",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{"rpm.package": int64(42)},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}
	require.NoError(t, suite.tx.Create(&publishedSnap).Error)

	unpublishedSnap := models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/unpublished-pkg",
		PublicationHref:             "/pulp/publication/unpublished-pkg",
		DistributionPath:            "/content/unpublished-pkg",
		RepositoryPath:              "/content/unpublished-pkg",
		DistributionHref:            "/pulp/distribution/unpublished-pkg",
		RepositoryConfigurationUUID: partnerRC.UUID,
		ContentCounts:               models.ContentCountsType{"rpm.package": int64(100)},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   false,
	}
	require.NoError(t, suite.tx.Create(&unpublishedSnap).Error)
	require.NoError(t, suite.tx.Model(&partnerRC).Update("last_snapshot_uuid", unpublishedSnap.UUID).Error)

	rDao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	suite.mockPulpForListOrFetch(2)

	fetched, err := rDao.Fetch(context.Background(), viewerOrg, partnerRC.UUID)
	require.NoError(t, err)
	assert.Equal(t, 42, fetched.PackageCount, "foreign viewer should see package count from published snapshot content counts")

	fetched, err = rDao.Fetch(context.Background(), ownerOrg, partnerRC.UUID)
	require.NoError(t, err)
	assert.Equal(t, 100, fetched.PackageCount, "owner viewer should see package count from latest repo state")
}

func (suite *RepositoryConfigSuite) TestInternalOnly_ListLightwellReposToImport() {
	t := suite.T()
	ctx := context.Background()

	// Create two Lightwell repos: maven and python
	mavenRepoUUID := uuid.NewString()
	mavenRepoConfigUUID := uuid.NewString()
	err := suite.tx.Exec(`
		INSERT INTO repositories (uuid, created_at, updated_at, origin, content_type, published_distribution_base_path)
		VALUES (?, NOW(), NOW(), ?, ?, ?)`,
		mavenRepoUUID, config.OriginLightwell, config.ContentTypeMaven, "/maven/repo",
	).Error
	require.NoError(t, err)
	err = suite.tx.Exec(`
		INSERT INTO repository_configurations (uuid, created_at, updated_at, name, org_id, repository_uuid, feature_name, arch, versions, snapshot, label)
		VALUES (?, NOW(), NOW(), ?, ?, ?, ?, 'any', '{any}', false, ?)`,
		mavenRepoConfigUUID, "maven-test", config.LightwellOrg, mavenRepoUUID, "lightwell-maven", "maven-test",
	).Error
	require.NoError(t, err)

	pythonRepoUUID := uuid.NewString()
	pythonRepoConfigUUID := uuid.NewString()
	err = suite.tx.Exec(`
		INSERT INTO repositories (uuid, created_at, updated_at, origin, content_type, published_distribution_base_path)
		VALUES (?, NOW(), NOW(), ?, ?, ?)`,
		pythonRepoUUID, config.OriginLightwell, config.ContentTypePython, "/python/repo",
	).Error
	require.NoError(t, err)
	err = suite.tx.Exec(`
		INSERT INTO repository_configurations (uuid, created_at, updated_at, name, org_id, repository_uuid, feature_name, arch, versions, snapshot, label, last_import_repository_version, package_import_forced_at)
		VALUES (?, NOW(), NOW(), ?, ?, ?, ?, 'any', '{any}', false, ?, ?, ?)`,
		pythonRepoConfigUUID, "python-test", config.LightwellDemoOrg, pythonRepoUUID, "lightwell-python", "python-test", "/versions/3/", "2026-10-09T12:00:00Z",
	).Error
	require.NoError(t, err)

	// Create a non-Lightwell repo (should be excluded)
	normalRepoUUID := uuid.NewString()
	normalRepoConfigUUID := uuid.NewString()
	err = suite.tx.Exec(`
		INSERT INTO repositories (uuid, created_at, updated_at, origin, content_type, published_distribution_base_path)
		VALUES (?, NOW(), NOW(), ?, ?, ?)`,
		normalRepoUUID, config.OriginExternal, config.ContentTypeRpm, "/rpm/repo",
	).Error
	require.NoError(t, err)
	err = suite.tx.Exec(`
		INSERT INTO repository_configurations (uuid, created_at, updated_at, name, org_id, repository_uuid, feature_name, arch, versions, snapshot, label)
		VALUES (?, NOW(), NOW(), ?, ?, ?, ?, 'any', '{any}', false, ?)`,
		normalRepoConfigUUID, "normal-test", seeds.RandomOrgId(), normalRepoUUID, "", "normal-test",
	).Error
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = suite.tx.Exec(`DELETE FROM repository_configurations WHERE uuid IN (?, ?, ?)`, mavenRepoConfigUUID, pythonRepoConfigUUID, normalRepoConfigUUID).Error
		_ = suite.tx.Exec(`DELETE FROM repositories WHERE uuid IN (?, ?, ?)`, mavenRepoUUID, pythonRepoUUID, normalRepoUUID).Error
	})

	dao := repositoryConfigDaoImpl{db: suite.tx, pulpClient: suite.mockPulpClient, fsClient: suite.mockFsClient}
	repos, err := dao.InternalOnly_ListLightwellReposToImport(ctx, LightwellRepoImportFilter{})
	require.NoError(t, err)

	// Only the two Lightwell maven/python repos, each with BasePath + ContentType populated
	assert.Len(t, repos, 2)

	// Find maven repo in results
	var mavenRepo *LightwellRepoToImport
	var pythonRepo *LightwellRepoToImport
	for i := range repos {
		switch repos[i].ContentType {
		case config.ContentTypeMaven:
			mavenRepo = &repos[i]
		case config.ContentTypePython:
			pythonRepo = &repos[i]
		}
	}

	require.NotNil(t, mavenRepo)
	assert.Equal(t, mavenRepoConfigUUID, mavenRepo.RepoConfigUUID)
	assert.Equal(t, config.LightwellOrg, mavenRepo.OrgID)
	assert.Equal(t, "maven-test", mavenRepo.Name)
	assert.Equal(t, "/maven/repo", mavenRepo.BasePath)
	assert.Equal(t, "", mavenRepo.LastImportRepositoryVersion)
	assert.Equal(t, "", mavenRepo.PackageImportForcedAt)

	require.NotNil(t, pythonRepo)
	assert.Equal(t, pythonRepoConfigUUID, pythonRepo.RepoConfigUUID)
	assert.Equal(t, config.LightwellDemoOrg, pythonRepo.OrgID)
	assert.Equal(t, "python-test", pythonRepo.Name)
	assert.Equal(t, "/python/repo", pythonRepo.BasePath)
	assert.Equal(t, "/versions/3/", pythonRepo.LastImportRepositoryVersion)
	assert.Equal(t, "2026-10-09T12:00:00Z", pythonRepo.PackageImportForcedAt)

	mavenOnly, err := dao.InternalOnly_ListLightwellReposToImport(ctx, LightwellRepoImportFilter{
		Ecosystems: []string{config.ContentTypeMaven},
		Name:       "maven-test",
	})
	require.NoError(t, err)
	require.Len(t, mavenOnly, 1)
	assert.Equal(t, mavenRepoConfigUUID, mavenOnly[0].RepoConfigUUID)

	none, err := dao.InternalOnly_ListLightwellReposToImport(ctx, LightwellRepoImportFilter{
		Ecosystems: []string{config.ContentTypeNpm},
		Name:       "maven-test",
	})
	require.NoError(t, err)
	assert.Empty(t, none)

	// A successful import stores the version and the force request it completed.
	err = dao.InternalOnly_UpdateLastImportRepositoryVersion(ctx, mavenRepoConfigUUID, "/versions/5/", "2026-10-09T13:00:00Z")
	require.NoError(t, err)
	var rc models.RepositoryConfiguration
	suite.tx.Where("uuid = ?", mavenRepoConfigUUID).First(&rc)
	assert.Equal(t, "/versions/5/", rc.LastImportRepositoryVersion)
	assert.Equal(t, "2026-10-09T13:00:00Z", rc.PackageImportForcedAt)
}

func (suite *RepositoryConfigSuite) TestInternalOnly_UpdateCoprMetadata() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	ctx := context.Background()
	orgID := seeds.RandomOrgId()

	// Create a repository configuration
	repoConfigs, err := seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.NoError(t, err)
	assert.Len(t, repoConfigs, 1)

	repoConfigUUID := repoConfigs[0].UUID

	// Update Copr metadata
	coprProjectID := "test-project-123"
	coprRepoHref := "/pulp/api/v3/repositories/rpm/rpm/test-uuid/"
	coprChroot := "rhel-9-x86_64"

	err = dao.InternalOnly_UpdateCoprMetadata(ctx, repoConfigUUID, coprProjectID, coprRepoHref, coprChroot)
	assert.NoError(t, err)

	// Verify the update
	var updated models.RepositoryConfiguration
	err = suite.tx.Where("uuid = ?", repoConfigUUID).First(&updated).Error
	assert.NoError(t, err)
	assert.Equal(t, coprProjectID, updated.CoprProjectID)
	assert.Equal(t, coprRepoHref, updated.CoprRepositoryHref)
	assert.Equal(t, coprChroot, updated.CoprChroot)
}

func (suite *RepositoryConfigSuite) TestInternalOnly_UpdateCoprMetadata_EmptyChroot() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	ctx := context.Background()
	orgID := seeds.RandomOrgId()

	repoConfigs, err := seeds.SeedRepositoryConfigurations(suite.tx, 1, seeds.SeedOptions{OrgID: orgID})
	assert.NoError(t, err)
	assert.Len(t, repoConfigs, 1)
	repoConfigUUID := repoConfigs[0].UUID

	err = dao.InternalOnly_UpdateCoprMetadata(ctx, repoConfigUUID, "test-project-456", "/pulp/api/v3/repositories/rpm/rpm/test-uuid-2/", "")
	assert.NoError(t, err)

	var updated models.RepositoryConfiguration
	err = suite.tx.Where("uuid = ?", repoConfigUUID).First(&updated).Error
	assert.NoError(t, err)
	assert.Equal(t, "", updated.CoprChroot)
}

func (suite *RepositoryConfigSuite) TestInternalOnly_UpdateCoprMetadata_ConflictingProjectChroot() {
	t := suite.T()
	dao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	ctx := context.Background()
	orgID := seeds.RandomOrgId()

	repoConfigs, err := seeds.SeedRepositoryConfigurations(suite.tx, 2, seeds.SeedOptions{OrgID: orgID})
	assert.NoError(t, err)
	assert.Len(t, repoConfigs, 2)

	coprProjectID := "test-project-conflict"
	coprChroot := "rhel-10-x86_64"
	// Distinct, non-empty hrefs so only the (org_id, copr_project_id, copr_chroot) index --
	// not the separate unique index on copr_repository_href -- can trigger the conflict below.
	err = dao.InternalOnly_UpdateCoprMetadata(ctx, repoConfigs[0].UUID, coprProjectID, "/pulp/api/v3/repositories/rpm/rpm/conflict-first/", coprChroot)
	assert.NoError(t, err)

	// A different repository configuration (same org_id) racing to claim the same project+chroot
	// hits the partial unique index and must come back as an AlreadyExists DaoError so the caller
	// can re-fetch the row that won.
	err = dao.InternalOnly_UpdateCoprMetadata(ctx, repoConfigs[1].UUID, coprProjectID, "/pulp/api/v3/repositories/rpm/rpm/conflict-second/", coprChroot)
	assert.Error(t, err)
	var daoErr *ce.DaoError
	assert.ErrorAs(t, err, &daoErr)
	assert.True(t, daoErr.AlreadyExists)
}

// withTestCoprOrgID points config.Clients.Pulp.CoprOrgID at a fresh random org for the duration of
// the test, since InternalOnly_UpsertCoprCatalogRepo always writes to that org regardless of what
// the caller passes in the request.
func withTestCoprOrgID(t *testing.T) string {
	t.Helper()
	original := config.Get().Clients.Pulp.CoprOrgID
	testOrgID := seeds.RandomOrgId()
	config.Get().Clients.Pulp.CoprOrgID = testOrgID
	t.Cleanup(func() { config.Get().Clients.Pulp.CoprOrgID = original })
	return testOrgID
}

func (suite *RepositoryConfigSuite) TestInternalOnly_UpsertCoprCatalogRepo_CreateAndIdempotent() {
	t := suite.T()
	rcDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	ctx := context.Background()
	testOrgID := withTestCoprOrgID(t)

	coprProjectID := "@acme/widgets"
	coprChroot := "custom-1-x86_64"
	req := api.RepositoryRequest{
		Name:                 utils.Ptr("Widgets for RHEL 10 x86_64"),
		DistributionVersions: utils.Ptr([]string{"10"}),
		DistributionArch:     utils.Ptr("x86_64"),
		GpgKey:               utils.Ptr("FAKE-ARMOR"),
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginUpload),
	}

	created, err := rcDao.InternalOnly_UpsertCoprCatalogRepo(ctx, req, coprProjectID, coprChroot)
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, "Widgets for RHEL 10 x86_64", created.Name)
	assert.Equal(t, []string{"10"}, created.DistributionVersions)
	assert.Equal(t, "x86_64", created.DistributionArch)
	assert.True(t, created.Partner)
	assert.Equal(t, testOrgID, created.OrgID)

	var rcCount int64
	require.NoError(t, suite.tx.Model(&models.RepositoryConfiguration{}).
		Where("copr_project_id = ? AND copr_chroot = ?", coprProjectID, coprChroot).Count(&rcCount).Error)
	assert.Equal(t, int64(1), rcCount)

	var repoCount int64
	require.NoError(t, suite.tx.Model(&models.Repository{}).Where("uuid = ?", created.RepositoryUUID).Count(&repoCount).Error)
	assert.Equal(t, int64(1), repoCount)

	// Re-run with an updated name: idempotent upsert, no duplicate repository_configurations or
	// repositories rows, same UUIDs reused.
	req.Name = utils.Ptr("Widgets for RHEL 10 x86_64 (updated)")
	updated, err := rcDao.InternalOnly_UpsertCoprCatalogRepo(ctx, req, coprProjectID, coprChroot)
	require.NoError(t, err)
	assert.Equal(t, created.UUID, updated.UUID)
	assert.Equal(t, created.RepositoryUUID, updated.RepositoryUUID)
	assert.Equal(t, "Widgets for RHEL 10 x86_64 (updated)", updated.Name)

	require.NoError(t, suite.tx.Model(&models.RepositoryConfiguration{}).
		Where("copr_project_id = ? AND copr_chroot = ?", coprProjectID, coprChroot).Count(&rcCount).Error)
	assert.Equal(t, int64(1), rcCount, "re-running the upsert must not create a duplicate repository_configurations row")

	require.NoError(t, suite.tx.Model(&models.Repository{}).Where("uuid = ?", created.RepositoryUUID).Count(&repoCount).Error)
	assert.Equal(t, int64(1), repoCount, "re-running the upsert must not create an extra repositories row")
}

func (suite *RepositoryConfigSuite) TestInternalOnly_UpsertCoprCatalogRepo_PreservesCoprRepositoryHref() {
	t := suite.T()
	rcDao := GetRepositoryConfigDao(suite.tx, suite.mockPulpClient, suite.mockFsClient)
	ctx := context.Background()
	withTestCoprOrgID(t)

	coprProjectID := "@acme/widgets-href"
	coprChroot := "rhel-9-x86_64"
	req := api.RepositoryRequest{
		Name:                 utils.Ptr("Widgets for RHEL 9 x86_64"),
		DistributionVersions: utils.Ptr([]string{"9"}),
		DistributionArch:     utils.Ptr("x86_64"),
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginUpload),
	}
	created, err := rcDao.InternalOnly_UpsertCoprCatalogRepo(ctx, req, coprProjectID, coprChroot)
	require.NoError(t, err)

	// Simulate the Kafka path stamping a href onto this catalog row once a build publishes.
	href := "/pulp/api/v3/repositories/rpm/rpm/" + uuid.NewString() + "/"
	require.NoError(t, rcDao.InternalOnly_UpdateCoprMetadata(ctx, created.UUID, coprProjectID, href, coprChroot))

	// A subsequent catalog refresh (the next deploy) must not clobber it.
	_, err = rcDao.InternalOnly_UpsertCoprCatalogRepo(ctx, req, coprProjectID, coprChroot)
	require.NoError(t, err)

	var model models.RepositoryConfiguration
	require.NoError(t, suite.tx.Where("uuid = ?", created.UUID).First(&model).Error)
	assert.Equal(t, href, model.CoprRepositoryHref)
}
