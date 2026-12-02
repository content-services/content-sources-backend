package dao

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/clients/roadmap_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/seeds"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/content-services/tang/pkg/tangy"
	"github.com/content-services/yummy/pkg/yum"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

type RpmSuite struct {
	*DaoSuite
	repoConfig        *models.RepositoryConfiguration
	repo              *models.Repository
	repoPrivate       *models.Repository
	mockRoadmapClient *roadmap_client.MockRoadmapClient
}

func (s *RpmSuite) SetupTest() {
	s.DaoSuite.SetupTest()

	repo := repoPublicTest.DeepCopy()
	if err := s.tx.Create(repo).Error; err != nil {
		s.FailNow("Preparing Repository record: %w", err)
	}
	s.repo = repo

	repoPrivate := repoPrivateTest.DeepCopy()
	if err := s.tx.Create(repoPrivate).Error; err != nil {
		s.FailNow("Preparing private Repository record: %w", err)
	}
	s.repoPrivate = repoPrivate

	repoConfig := repoConfigTest1.DeepCopy()
	repoConfig.RepositoryUUID = repo.UUID
	if err := s.tx.Create(repoConfig).Error; err != nil {
		s.FailNow("Preparing RepositoryConfiguration record: %w", err)
	}
	s.repoConfig = repoConfig
}

func TestRpmSuite(t *testing.T) {
	m := DaoSuite{}
	r := RpmSuite{DaoSuite: &m, mockRoadmapClient: roadmap_client.NewMockRoadmapClient(t)}
	suite.Run(t, &r)
}

const (
	scenario0 int = iota
	scenario3
	scenarioUnderThreshold
	scenarioThreshold
	scenarioOverThreshold
)

func (s *RpmSuite) TestRpmList() {
	var err error
	t := s.T()

	// Prepare RepositoryRpm records
	rpm1 := repoRpmTest1.DeepCopy()
	rpm2 := repoRpmTest2.DeepCopy()
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)

	err = s.tx.Create(&rpm1).Error
	assert.NoError(t, err)
	err = s.tx.Create(&rpm2).Error
	assert.NoError(t, err)
	err = s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: s.repo.Base.UUID,
		RpmUUID:        rpm1.Base.UUID,
	}).Error
	assert.NoError(t, err)
	err = s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: s.repo.Base.UUID,
		RpmUUID:        rpm2.Base.UUID,
	}).Error
	assert.NoError(t, err)

	var repoRpmList api.RepositoryRpmCollectionResponse
	var count int64
	repoRpmList, count, err = dao.List(context.Background(), orgIDTest, s.repoConfig.UUID, 10, 0, "", "")
	assert.NoError(t, err)
	assert.Equal(t, count, int64(2))
	assert.Equal(t, repoRpmList.Meta.Count, count)
	assert.Equal(t, repoRpmList.Data[0].Name, repoRpmTest2.Name) // Asserts name:asc by default

	repoRpmList, count, err = dao.List(context.Background(), orgIDTest, s.repoConfig.UUID, 10, 0, "test-package", "")
	assert.NoError(t, err)
	assert.Equal(t, count, int64(1))
	assert.Equal(t, repoRpmList.Meta.Count, count)

	repoRpmList, count, err = dao.List(context.Background(), orgIDTest, s.repoConfig.UUID, 10, 0, "", "name:desc")
	assert.NoError(t, err)
	assert.Equal(t, count, int64(2))
	assert.Equal(t, repoRpmList.Data[0].Name, repoRpmTest1.Name) // Asserts name:desc

	repoRpmList, count, err = dao.List(context.Background(), orgIDTest, s.repoConfig.UUID, 10, 0, "non-existing-repo", "")
	assert.NoError(t, err)
	assert.Equal(t, count, int64(0))
}

func (s *RpmSuite) TestRpmListRedHatRepositories() {
	var err error
	t := s.T()

	redHatRepo := repoPublicTest.DeepCopy()
	redHatRepo.URL = "https://www.public.redhat.com"
	if err := s.tx.Create(redHatRepo).Error; err != nil {
		s.FailNow("Preparing Repository record: %w", err)
	}

	redhatRepoConfig := repoConfigTest1.DeepCopy()
	redhatRepoConfig.OrgID = config.RedHatOrg
	redhatRepoConfig.Name = "Demo Redhat Repository Config"
	redhatRepoConfig.RepositoryUUID = redHatRepo.UUID
	if err := s.tx.Create(redhatRepoConfig).Error; err != nil {
		s.FailNow("Preparing RepositoryConfiguration record: %w", err)
	}

	// Prepare RepositoryRpm records
	rpm1 := repoRpmTest1.DeepCopy()
	rpm2 := repoRpmTest2.DeepCopy()
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)

	err = s.tx.Create(&rpm1).Error
	assert.NoError(t, err)
	err = s.tx.Create(&rpm2).Error
	assert.NoError(t, err)

	// Add one red hat repo
	err = s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: redHatRepo.Base.UUID,
		RpmUUID:        rpm1.Base.UUID,
	}).Error
	assert.NoError(t, err)

	// Add one regular repository
	err = s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: s.repo.Base.UUID,
		RpmUUID:        rpm2.Base.UUID,
	}).Error

	assert.NoError(t, err)

	var repoRpmList api.RepositoryRpmCollectionResponse
	var count int64

	// Check red hat repo package (matched "-1" orgID)
	repoRpmList, count, err = dao.List(context.Background(), "ThisOrgIdWontMatter", redhatRepoConfig.UUID, 10, 0, "", "")
	assert.NoError(t, err)
	assert.Equal(t, int64(1), count)
	assert.Equal(t, repoRpmList.Meta.Count, count)
	assert.Equal(t, repoRpmTest1.Name, repoRpmList.Data[0].Name) // Asserts name:asc by default

	// Check custom repo package (checks orgId)
	repoRpmList, count, err = dao.List(context.Background(), orgIDTest, s.repoConfig.UUID, 10, 0, "", "")
	assert.NoError(t, err)
	assert.Equal(t, int64(1), count)
	assert.Equal(t, repoRpmList.Meta.Count, count)
	assert.Equal(t, repoRpmTest2.Name, repoRpmList.Data[0].Name) // Asserts name:asc by default
}

func (s *RpmSuite) TestRpmListCommunityRepositories() {
	var err error
	t := s.T()

	communityRepo := repoPublicTest.DeepCopy()
	communityRepo.URL = "https://www.public.redhat.com"
	if err := s.tx.Create(communityRepo).Error; err != nil {
		s.FailNow("Preparing Repository record: %w", err)
	}

	communityRepoConfig := repoConfigTest1.DeepCopy()
	communityRepoConfig.OrgID = config.CommunityOrg
	communityRepoConfig.Name = "Demo Community Repository Config"
	communityRepoConfig.RepositoryUUID = communityRepo.UUID
	if err := s.tx.Create(communityRepoConfig).Error; err != nil {
		s.FailNow("Preparing RepositoryConfiguration record: %w", err)
	}

	// Prepare RepositoryRpm records
	rpm1 := repoRpmTest1.DeepCopy()
	rpm2 := repoRpmTest2.DeepCopy()
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)

	err = s.tx.Create(&rpm1).Error
	assert.NoError(t, err)
	err = s.tx.Create(&rpm2).Error
	assert.NoError(t, err)

	// Add one red hat repo
	err = s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: communityRepo.Base.UUID,
		RpmUUID:        rpm1.Base.UUID,
	}).Error
	assert.NoError(t, err)

	// Add one regular repository
	err = s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: s.repo.Base.UUID,
		RpmUUID:        rpm2.Base.UUID,
	}).Error

	assert.NoError(t, err)

	var repoRpmList api.RepositoryRpmCollectionResponse
	var count int64

	// Check red hat repo package (matched "-1" orgID)
	repoRpmList, count, err = dao.List(context.Background(), "ThisOrgIdWontMatter", communityRepoConfig.UUID, 10, 0, "", "")
	assert.NoError(t, err)
	assert.Equal(t, int64(1), count)
	assert.Equal(t, repoRpmList.Meta.Count, count)
	assert.Equal(t, repoRpmTest1.Name, repoRpmList.Data[0].Name) // Asserts name:asc by default

	// Check custom repo package (checks orgId)
	repoRpmList, count, err = dao.List(context.Background(), orgIDTest, s.repoConfig.UUID, 10, 0, "", "")
	assert.NoError(t, err)
	assert.Equal(t, int64(1), count)
	assert.Equal(t, repoRpmList.Meta.Count, count)
	assert.Equal(t, repoRpmTest2.Name, repoRpmList.Data[0].Name) // Asserts name:asc by default
}

func (s *RpmSuite) TestRpmListRepoNotFound() {
	t := s.T()
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)

	_, count, err := dao.List(context.Background(), orgIDTest, uuid.NewString(), 10, 0, "", "")
	assert.Equal(t, count, int64(0))
	assert.Error(t, err)
	daoError, ok := err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)

	rpm1 := repoRpmTest1.DeepCopy()
	err = s.tx.Create(&rpm1).Error
	assert.NoError(t, err)
	err = s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: s.repo.Base.UUID,
		RpmUUID:        rpm1.Base.UUID,
	}).Error
	assert.NoError(t, err)

	_, count, err = dao.List(context.Background(), seeds.RandomOrgId(), s.repoConfig.UUID, 10, 0, "", "")
	assert.Equal(t, count, int64(0))
	assert.Error(t, err)
	daoError, ok = err.(*ce.DaoError)
	assert.True(t, ok)
	assert.True(t, daoError.NotFound)
}

func (s *RpmSuite) TestRpmSearch() {
	var err error
	t := s.T()
	tx := s.tx

	epelUrl := "https://dl.fedoraproject.org/pub/epel/8/Everything/x86_64/"
	epelRpm := models.Rpm{
		Name:     "epel-package-foo",
		Arch:     "x86_64",
		Version:  "1",
		Release:  "2",
		Epoch:    0,
		Summary:  "epel summary",
		Checksum: "abcdefg",
	}
	s.addRepositoryRpm(epelUrl, epelRpm)

	urls, uuids := s.prepRpms()
	// Add module with same name as package
	s.prepModule(uuids[0], "demo-package", "0", "123")
	s.prepModule(uuids[0], "demo-package", "0", "001")
	s.prepModule(uuids[0], "demo-package", "1", "456")

	redHatRepo := repoPublicTest.DeepCopy()
	redHatRepo.URL = "https://www.public.redhat.com"
	urls = append(urls, redHatRepo.URL)
	if err := s.tx.Create(redHatRepo).Error; err != nil {
		s.FailNow("Preparing Repository record: %w", err)
	}

	redhatRepoConfig := repoConfigTest1.DeepCopy()
	redhatRepoConfig.OrgID = config.RedHatOrg
	redhatRepoConfig.Name = "Demo Redhat Repository Config"
	redhatRepoConfig.RepositoryUUID = redHatRepo.UUID
	redhatRepoConfig.Versions = pq.StringArray{config.El10}
	if err := s.tx.Create(redhatRepoConfig).Error; err != nil {
		s.FailNow("Preparing RepositoryConfiguration record: %w", err)
	}

	rpmRh := repoRpmTest1.DeepCopy()
	rpmRh.Name = "test-package-rh"
	s.addRepositoryRpm(redHatRepo.URL, *rpmRh)

	config.Get().Clients.Roadmap.Server = "http://example.com"
	expectedRoadmap := roadmap_client.AppstreamsResponse{
		Meta: roadmap_client.Meta{},
		Data: []roadmap_client.AppstreamEntity{
			{
				Name:      "demo-package",
				Stream:    "0",
				StartDate: "01-01-01",
				EndDate:   "02-02-02",
				Impl:      "dnf_module",
				OsMajor:   10,
			},
			{
				Name:      "demo-package",
				Stream:    "1",
				StartDate: "01-01-01",
				EndDate:   "02-02-02",
				Impl:      "dnf_module",
				OsMajor:   10,
			},
			{
				Name:      "demo-package",
				StartDate: "01-01-01",
				EndDate:   "02-02-02",
				Impl:      "package",
				OsMajor:   10,
			},
		},
	}
	s.mockRoadmapClient.On("GetAppstreams", context.Background()).Return(expectedRoadmap, 0, nil)

	expectedLifecycle := map[int]roadmap_client.LifecycleEntity{
		10: {
			Name:      "rhel",
			StartDate: "01-01-01",
			EndDate:   "02-02-02",
			Major:     10,
			Minor:     2,
		},
		9: {
			Name:      "rhel",
			StartDate: "01-01-01",
			EndDate:   "02-02-02",
			Major:     9,
			Minor:     2,
		},
		8: {
			Name:      "rhel",
			StartDate: "01-01-01",
			EndDate:   "02-02-02",
			Major:     8,
			Minor:     2,
		},
	}
	s.mockRoadmapClient.On("GetRhelLifecycleForLatestMajorVersions", context.Background()).Return(expectedLifecycle, nil)

	// Test Cases
	type TestCaseGiven struct {
		orgId string
		input api.ContentUnitSearchRequest
	}
	type TestCase struct {
		name     string
		given    TestCaseGiven
		expected []api.SearchRpmResponse
	}
	testCases := []TestCase{
		{
			name: "The returned items are ordered by epoch",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					Search: "",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
				{
					PackageName: "test-package",
					Summary:     "test-package Epoch",
				},
			},
		},
		{
			name: "The limit is applied correctly, and the order is respected",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					Search: "",
					Limit:  utils.Ptr(1),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Search for the url[2] private repository",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[2],
					},
					Search: "",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
				{
					PackageName: "test-package",
					Summary:     "test-package Epoch",
				},
			},
		},
		{
			name: "Search for a popular url",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						epelUrl,
					},
					Search: "epel-package-",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: epelRpm.Name,
					Summary:     epelRpm.Summary,
				},
			},
		},
		{
			name: "Search for url[0] and url[1] filtering for %%demo-%% packages and it returns 1 entry",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					Search: "demo-",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Search for url[0] and url[1] filtering for %%demo-%% packages testing case insensitivity and it returns 1 entry",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					Search: "Demo-",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Search for uuid[0] filtering for %%demo-%% packages and it returns 1 entry",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					UUIDs: []string{
						uuids[0],
					},
					Search: "demo-",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Search for (uuid[0] or URL) and filtering for demo-%% packages and it returns 1 entry",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					UUIDs: []string{
						uuids[0],
					},
					Search: "demo-",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Test Default limit parameter",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					UUIDs: []string{
						uuids[0],
					},
					Search: "demo-",
					Limit:  nil,
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Test maximum limit parameter",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					UUIDs: []string{
						uuids[0],
					},
					Search: "demo-",
					Limit:  utils.Ptr(api.ContentUnitSearchRequestLimitMaximum * 2),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Check sub-string search",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					UUIDs: []string{
						uuids[0],
					},
					Search: "mo-pack",
					Limit:  utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{},
		},
		{
			name: "Exact matched items are returned",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[0],
						urls[1],
					},
					Search:     "package",
					ExactNames: []string{"demo-package"},
					Limit:      utils.Ptr(50),
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
				},
			},
		},
		{
			name: "Module info is added and correct if requested",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					UUIDs: []string{
						uuids[0],
						redhatRepoConfig.UUID,
					},
					URLs:                  []string{urls[3]},
					Search:                "demo-package",
					Limit:                 utils.Ptr(50),
					IncludePackageSources: true,
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "demo-package",
					Summary:     "demo-package Epoch",
					PackageSources: []api.PackageSourcesResponse{
						{
							Type:        "module",
							Name:        "demo-package",
							Stream:      "0",
							Context:     "context",
							Arch:        "x86_64",
							Version:     "123",
							Description: "desc",
							StartDate:   "01-01-01",
							EndDate:     "02-02-02",
						},
						{
							Type:        "module",
							Name:        "demo-package",
							Stream:      "1",
							Context:     "context",
							Arch:        "x86_64",
							Version:     "456",
							Description: "desc",
							StartDate:   "01-01-01",
							EndDate:     "02-02-02",
						},
						{
							Type:      "package",
							Name:      "demo-package",
							StartDate: "01-01-01",
							EndDate:   "02-02-02",
						},
					},
				},
			},
		},
		{
			name: "Package sources correctly get rhel eol",
			given: TestCaseGiven{
				orgId: orgIDTest,
				input: api.ContentUnitSearchRequest{
					URLs: []string{
						urls[3],
					},
					Search:                "test-package-rh",
					Limit:                 utils.Ptr(50),
					IncludePackageSources: true,
				},
			},
			expected: []api.SearchRpmResponse{
				{
					PackageName: "test-package-rh",
					Summary:     "Test package summary",
					PackageSources: []api.PackageSourcesResponse{
						{
							Type:    "package",
							Name:    "test-package-rh",
							EndDate: "02-02-02",
						},
					},
				},
			},
		},
	}

	// Running all the test cases
	dao := GetRpmDao(tx, s.mockRoadmapClient)
	for _, caseTest := range testCases {
		t.Log(caseTest.name)
		var searchRpmResponse []api.SearchRpmResponse
		searchRpmResponse, err = dao.Search(context.Background(), caseTest.given.orgId, caseTest.given.input)
		require.NoError(t, err)
		assert.Equal(t, len(caseTest.expected), len(searchRpmResponse), "TestCase: %v failed expected response size", caseTest.name)
		for i, expected := range caseTest.expected {
			if i < len(searchRpmResponse) {
				assert.Equal(t, expected.PackageName, searchRpmResponse[i].PackageName, "TestCase: %v; expectedIndex: %i", caseTest.name, i)
				assert.Contains(t, searchRpmResponse[i].Summary, expected.Summary, "TestCase: %v; expectedIndex: %i", caseTest.name, i)
			}
			if expected.PackageSources != nil {
				assert.Equal(t, expected.PackageSources, searchRpmResponse[i].PackageSources, "TestCase: %v; expectedIndex: %i", caseTest.name, i)
			}
		}
	}

	// ensure errors returned for invalid repo uuid / url
	_, err = dao.Search(context.Background(), "fake-org", api.ContentUnitSearchRequest{
		UUIDs: []string{
			"fake-uuid",
		},
		Search: "fake-package",
		Limit:  utils.Ptr(50),
	})
	assert.Error(t, err)
	_, err = dao.Search(context.Background(), "fake-org", api.ContentUnitSearchRequest{
		URLs: []string{
			"https://fake-url.com",
		},
		Search: "fake-package",
		Limit:  utils.Ptr(50),
	})
	assert.Error(t, err)
}

// func (s *RpmSuite) randomPackageName(size int) string {
func randomPackageName(size int) string {
	const lookup string = "0123456789abcdefghijklmnopqrstuvwxyz"
	return seeds.RandStringWithChars(size, lookup)
}

// func (s *RpmSuite) randomHexadecimal(size int) string {
func randomHexadecimal(size int) string {
	const lookup string = "0123456789abcdef"
	return seeds.RandStringWithChars(size, lookup)
}

// func (s *RpmSuite) randomYumPackage() yum.Package {
func randomYumPackage(pkg *yum.Package) {
	if pkg == nil {
		return
	}
	pkgName := randomPackageName(32)
	pkg.Name = pkgName
	pkg.Arch = "x86_64"
	pkg.Summary = pkgName + " summary"
	pkg.Version = yum.Version{
		Version: "1.0.0",
		Release: "dev",
		Epoch:   0,
	}
	pkg.Type = "rpm"
	pkg.Checksum = yum.Checksum{
		Type:  "sha256",
		Value: randomHexadecimal(64),
	}
}

func makeYumPackage(size int) []yum.Package {
	var pkgs = []yum.Package{}

	if size < 0 {
		panic("size can not be a negative number")
	}

	if size == 0 {
		return pkgs
	}

	pkgs = make([]yum.Package, size)
	for i := 0; i < size; i++ {
		randomYumPackage(&pkgs[i])
	}

	return pkgs
}

func (s *RpmSuite) prepareScenarioRpms(scenario int, limit int) []yum.Package {
	s.db.CreateBatchSize = limit

	switch scenario {
	case scenario0:
		{
			return makeYumPackage(0)
		}
	case scenario3:
		// The reason of this scenario is to make debugging easier
		{
			return makeYumPackage(3)
		}
	case scenarioUnderThreshold:
		{
			return makeYumPackage(limit - 1)
		}
	case scenarioThreshold:
		{
			return makeYumPackage(limit)
		}
	case scenarioOverThreshold:
		{
			return makeYumPackage(limit + 1)
		}
	default:
		{
			return makeYumPackage(0)
		}
	}
}

func (s *RpmSuite) TestRpmSearchError() {
	var err error
	t := s.T()
	tx := s.tx
	txSP := strings.ToLower("TestRpmSearchError")

	var searchRpmResponse []api.SearchRpmResponse
	dao := GetRpmDao(tx, s.mockRoadmapClient)
	// We are going to launch database operations that evoke errors, so we need to restore
	// the state previous to the error to let the test do more actions
	tx.SavePoint(txSP)

	searchRpmResponse, err = dao.Search(context.Background(), "", api.ContentUnitSearchRequest{Search: "", URLs: []string{"https:/noreturn.org"}, Limit: utils.Ptr(100)})
	require.Error(t, err)
	assert.Equal(t, int(0), len(searchRpmResponse))
	assert.Equal(t, err.Error(), "orgID cannot be an empty string")
	tx.RollbackTo(txSP)

	searchRpmResponse, err = dao.Search(context.Background(), orgIDTest, api.ContentUnitSearchRequest{Search: "", Limit: utils.Ptr(100)})
	require.Error(t, err)
	assert.Equal(t, int(0), len(searchRpmResponse))
	assert.Equal(t, err.Error(), "must contain at least 1 URL or 1 UUID")
	tx.RollbackTo(txSP)
}

type TestInsertForRepositoryCase struct {
	given    int
	expected string
}

var testCases []TestInsertForRepositoryCase = []TestInsertForRepositoryCase{
	{
		given:    scenario0,
		expected: "",
	},
	{
		given:    scenario3,
		expected: "",
	},
	{
		given:    scenarioUnderThreshold,
		expected: "",
	},
	{
		given:    scenarioThreshold,
		expected: "",
	},
	{
		given:    scenarioOverThreshold,
		expected: "",
	},
}

func (s *RpmSuite) genericInsertForRepository(testCase TestInsertForRepositoryCase) {
	t := s.T()
	tx := s.tx

	dao := GetRpmDao(tx, s.mockRoadmapClient)

	p := s.prepareScenarioRpms(testCase.given, 10)
	records, err := dao.InsertForRepository(context.Background(), s.repo.UUID, p)

	var rpmCount = 0
	tx.Select("count(*) as rpm_count").
		Table(models.TableNameRpm).
		Joins("inner join "+models.TableNameRpmsRepositories+" on rpms.uuid = "+models.TableNameRpmsRepositories+".rpm_uuid").
		Where(models.TableNameRpmsRepositories+".repository_uuid = ?", s.repo.Base.UUID).
		Scan(&rpmCount)
	require.NoError(t, tx.Error)

	if testCase.expected != "" {
		assert.Error(t, err)
		assert.Contains(t, err.Error(), testCase.expected)
	} else {
		assert.NoError(t, err)
		assert.Equal(t, int64(len(p)), records)
		assert.Equal(t, int64(rpmCount), records)
	}
}

func (s *RpmSuite) TestInsertForRepositoryScenario0() {
	s.genericInsertForRepository(testCases[scenario0])
}

func (s *RpmSuite) TestInsertForRepositoryScenario3() {
	s.genericInsertForRepository(testCases[scenario3])
}

func (s *RpmSuite) TestInsertForRepositoryScenarioUnderThreshold() {
	s.genericInsertForRepository(testCases[scenarioUnderThreshold])
}
func (s *RpmSuite) TestInsertForRepositoryScenarioThreshold() {
	s.genericInsertForRepository(testCases[scenarioThreshold])
}
func (s *RpmSuite) TestInsertForRepositoryScenarioOverThreshold() {
	s.genericInsertForRepository(testCases[scenarioOverThreshold])
}

func repoRpmCount(db *gorm.DB, repoUuid string) (int64, error) {
	var rpmCount int64
	err := db.
		Table("rpms").
		Joins("inner join repositories_rpms on repositories_rpms.rpm_uuid = rpms.uuid").
		Where("repositories_rpms.repository_uuid = ?", repoUuid).
		Count(&rpmCount).
		Error
	return rpmCount, err
}
func (s *RpmSuite) TestInsertForRepositoryWithExistingChecksums() {
	t := s.T()
	tx := s.tx
	var rpm_count int64

	pagedRpmInsertsLimit := 10
	groupCount := 5

	dao := GetRpmDao(tx, s.mockRoadmapClient)
	p := s.prepareScenarioRpms(scenarioThreshold, pagedRpmInsertsLimit)
	records, err := dao.InsertForRepository(context.Background(), s.repo.UUID, p[0:groupCount])
	assert.NoError(t, err)
	assert.Equal(t, int64(len(p[0:groupCount])), records)
	rpm_count, err = repoRpmCount(tx, s.repo.UUID)
	assert.NoError(t, err)
	assert.Equal(t, int64(len(p[0:groupCount])), rpm_count)

	records, err = dao.InsertForRepository(context.Background(), s.repo.UUID, p[groupCount:])
	assert.NoError(t, err)
	assert.Equal(t, int64(len(p[groupCount:])), records)
	rpm_count, err = repoRpmCount(tx, s.repo.UUID)
	assert.NoError(t, err)
	assert.Equal(t, int64(len(p[groupCount:])), rpm_count)

	records, err = dao.InsertForRepository(context.Background(), s.repoPrivate.UUID, p[1:groupCount+1])
	assert.NoError(t, err)

	assert.Equal(t, int64(groupCount), records)
	rpm_count, err = repoRpmCount(tx, s.repoPrivate.UUID)
	assert.NoError(t, err)
	assert.Equal(t, int64(len(p[1:groupCount+1])), rpm_count)

	records, err = dao.InsertForRepository(context.Background(), s.repoPrivate.UUID, p[1:groupCount+1])
	assert.NoError(t, err)
	assert.Equal(t, int64(0), records) // Rpms have already been inserted

	rpm_count, err = repoRpmCount(tx, s.repoPrivate.UUID)
	assert.NoError(t, err)
	assert.Equal(t, int64(len(p[1:groupCount+1])), rpm_count)
}

func (s *RpmSuite) TestInsertForRepositoryDeleteUnneeded() {
	t := s.T()
	tx := s.tx
	var rpm_count int64

	dao := GetRpmDao(tx, s.mockRoadmapClient)

	initialRpms := makeYumPackage(3)
	records, err := dao.InsertForRepository(context.Background(), s.repo.UUID, initialRpms)
	assert.NoError(t, err)
	assert.Equal(t, int64(3), records)

	rpm_count, err = repoRpmCount(tx, s.repo.UUID)
	assert.NoError(t, err)
	assert.Equal(t, int64(3), rpm_count)

	reducedRpms := makeYumPackage(2)
	records, err = dao.InsertForRepository(context.Background(), s.repo.UUID, reducedRpms)
	assert.NoError(t, err)
	assert.Equal(t, int64(2), records)

	rpm_count, err = repoRpmCount(tx, s.repo.UUID)
	assert.NoError(t, err)
	assert.Equal(t, int64(2), rpm_count)
}

func (s *RpmSuite) TestInsertForRepositoryWithLotsOfRpms() {
	t := s.T()
	tx := s.tx
	defer func() { DbInClauseLimit = 60000 }()
	DbInClauseLimit = 100
	rpms := makeYumPackage(333)
	dao := GetRpmDao(tx, s.mockRoadmapClient)
	records, err := dao.InsertForRepository(context.Background(), s.repo.UUID, rpms)

	assert.NoError(t, err)
	assert.Equal(t, records, int64(333))
}

func (s *RpmSuite) TestInsertForRepositoryWithWrongRepoUUID() {
	t := s.T()
	tx := s.tx

	pagedRpmInsertsLimit := 100

	dao := GetRpmDao(tx, s.mockRoadmapClient)
	p := s.prepareScenarioRpms(scenario3, pagedRpmInsertsLimit)
	records, err := dao.InsertForRepository(context.Background(), uuid.NewString(), p)

	assert.Error(t, err)
	assert.Equal(t, records, int64(0))
}

func (s *RpmSuite) TestOrphanCleanup() {
	var err error
	var count int64

	t := s.T()

	// Prepare RepositoryRpm records
	rpm1 := repoRpmTest1.DeepCopy()
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)

	err = s.tx.Create(&rpm1).Error
	assert.NoError(t, err)

	s.tx.Model(&rpm1).Where("uuid = ?", rpm1.UUID).Count(&count)
	assert.Equal(t, int64(1), count)

	err = dao.OrphanCleanup(context.Background())
	assert.NoError(t, err)

	s.tx.Model(&rpm1).Where("uuid = ?", rpm1.UUID).Count(&count)
	assert.NoError(t, err)
	assert.Equal(t, int64(0), count)

	// Repeat the call for 'len(danglingRpmUuids) == 0'
	err = dao.OrphanCleanup(context.Background())
	assert.NoError(t, err)
}

func (s *RpmSuite) TestEmptyOrphanCleanup() {
	var count int64
	var countAfter int64
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	err := dao.OrphanCleanup(context.Background()) // Clear out any existing orphaned rpms in the db
	assert.NoError(s.T(), err)

	s.tx.Model(&repoRpmTest1).Count(&count)
	err = dao.OrphanCleanup(context.Background())
	assert.NoError(s.T(), err)

	s.tx.Model(&repoRpmTest1).Count(&countAfter)
	assert.Equal(s.T(), count, countAfter)
}

func TestDifference(t *testing.T) {
	var (
		a []string
		b []string
		c []string
	)
	a = []string{"a", "b", "c"}
	b = []string{"b", "c", "d"}

	c = difference(a, b)
	assert.Equal(t, []string{"a"}, c)
}

func TestStringInSlice(t *testing.T) {
	var result bool
	slice := []string{"a", "b", "c"}

	result = stringInSlice("a", slice)
	assert.True(t, result)

	result = stringInSlice("d", slice)
	assert.False(t, result)
}

func TestFilteredConvert(t *testing.T) {
	givenYumPackages := []yum.Package{
		{
			Name: "package1",
			Arch: config.X8664,
			Type: "",
			Version: yum.Version{
				Version: "1.0.0",
				Release: "dev1",
				Epoch:   int32(0),
			},
			Checksum: yum.Checksum{
				Value: "e551de76480925a2745772787e18d2006c7546d86f12a59669dbd7b8a773204f",
				Type:  "sha256",
			},
		},
		{
			Name: "package2",
			Arch: config.AARCH64,
			Type: "",
			Version: yum.Version{
				Version: "1.0.0",
				Release: "dev2",
				Epoch:   int32(0),
			},
			Checksum: yum.Checksum{
				Value: "0835c9f490226b2d19e29be271c7eb3cf8174b95fd194cb40d5343ecd8e6069f",
				Type:  "sha256",
			},
		},
	}
	givenExcludeChecksums := []string{"0835c9f490226b2d19e29be271c7eb3cf8174b95fd194cb40d5343ecd8e6069f"}

	expected := []models.Rpm{
		{
			Name:     givenYumPackages[0].Name,
			Arch:     givenYumPackages[0].Arch,
			Version:  givenYumPackages[0].Version.Version,
			Release:  givenYumPackages[0].Version.Release,
			Epoch:    givenYumPackages[0].Version.Epoch,
			Checksum: givenYumPackages[0].Checksum.Value,
			Summary:  givenYumPackages[0].Summary,
		},
	}

	result := FilteredConvert(givenYumPackages, givenExcludeChecksums)
	assert.Equal(t, len(expected), len(result))
	assert.Equal(t, expected[0].Name, givenYumPackages[0].Name)
	assert.Equal(t, expected[0].Arch, givenYumPackages[0].Arch)
	assert.Equal(t, expected[0].Version, givenYumPackages[0].Version.Version)
	assert.Equal(t, expected[0].Release, givenYumPackages[0].Version.Release)
	assert.Equal(t, expected[0].Epoch, givenYumPackages[0].Version.Epoch)
	assert.Equal(t, expected[0].Checksum, givenYumPackages[0].Checksum.Value)
	assert.Equal(t, expected[0].Summary, givenYumPackages[0].Summary)
}

func mockTangy(t *testing.T) (*tangy.MockTangy, *tangy.Tangy) {
	originalTangy := config.Tang
	var mockTangy *tangy.MockTangy
	var realTangy tangy.Tangy
	mockTangy = tangy.NewMockTangy(t)
	realTangy = mockTangy
	config.Tang = &realTangy
	return mockTangy, originalTangy
}

func setTangToZestRpmSearchForTest(t *testing.T, enabled bool) {
	t.Helper()
	original := config.Get().Features.TangToZestRpmSearch
	config.Get().Features.TangToZestRpmSearch = config.Feature{Enabled: enabled}
	t.Cleanup(func() { config.Get().Features.TangToZestRpmSearch = original })
}

func (s *RpmSuite) TestSearchRpmsForSnapshotsTang() {
	ctx := context.Background()
	orgID := seeds.RandomOrgId()
	setTangToZestRpmSearchForTest(s.T(), false)
	tang, originalTang := mockTangy(s.T())
	s.T().Cleanup(func() { config.Tang = originalTang })
	repos, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{OrgID: orgID})
	require.NoError(s.T(), err)
	snaps, err := seeds.SeedSnapshots(s.tx, repos[0].UUID, 1)
	require.NoError(s.T(), err)
	tang.On("RpmRepositoryVersionPackageSearch", ctx, []string{snaps[0].VersionHref}, "GIR", 55).
		Return([]tangy.RpmPackageSearch{{Name: "giraffe", Summary: "a giraffe"}}, nil).Once()
	// No domain or Pulp mock expectations are needed when the API feature is disabled.
	dao := &rpmDaoImpl{db: s.tx, pulpClient: pulp_client.NewMockPulpClient(s.T())}
	response, err := dao.SearchSnapshotRpms(ctx, orgID, api.SnapshotSearchRpmRequest{
		UUIDs: []string{snaps[0].UUID}, Search: "GIR", Limit: utils.Ptr(55),
	})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), []api.SearchRpmResponse{{PackageName: "giraffe", Summary: "a giraffe"}}, response)
	s.Run("missing Tang configuration", func() {
		config.Tang = nil
		_, err := dao.SearchSnapshotRpms(ctx, orgID, api.SnapshotSearchRpmRequest{UUIDs: []string{snaps[0].UUID}})
		require.ErrorContains(s.T(), err, "no tang configuration present")
	})
}

func (s *RpmSuite) TestSearchSnapshotRpmsEnriches() {
	setTangToZestRpmSearchForTest(s.T(), true)
	originalTang := config.Tang
	config.Tang = nil
	s.T().Cleanup(func() { config.Tang = originalTang })
	ctx := context.Background()
	orgID := seeds.RandomOrgId()
	repos, err := seeds.SeedRepositoryConfigurations(s.tx, 2, seeds.SeedOptions{OrgID: orgID})
	require.NoError(s.T(), err)
	snaps, err := seeds.SeedSnapshots(s.tx, repos[0].UUID, 1)
	require.NoError(s.T(), err)
	require.NoError(s.T(), s.tx.Create(&models.Domain{OrgId: orgID, DomainName: "caller-domain"}).Error)

	// Only the module belonging to the searched snapshot should enrich the result.
	s.prepModule(repos[0].UUID, "postgresql", "2", "1")
	s.prepModule(repos[1].UUID, "postgresql", "2", "2")

	originalServer := config.Get().Clients.Roadmap.Server
	config.Get().Clients.Roadmap.Server = "http://example.com"
	s.T().Cleanup(func() { config.Get().Clients.Roadmap.Server = originalServer })
	s.mockRoadmapClient.On("GetAppstreams", ctx).Return(roadmap_client.AppstreamsResponse{}, 0, nil)
	s.mockRoadmapClient.On("GetRhelLifecycleForLatestMajorVersions", ctx).Return(map[int]roadmap_client.LifecycleEntity{}, nil)

	pulp := pulp_client.NewMockPulpClient(s.T())
	pulp.On("LookupOrCreateDomain", ctx, "caller-domain").Return("/domains/caller/", nil).Once()
	pulp.On("WithDomain", "caller-domain").Return(pulp).Once()
	pulp.On("SearchVersionPackageNames", ctx, []string{snaps[0].VersionHref}, "postgres", 55).
		Return([]zest.ContentViewPackageNameResponse{
			{Name: "postgresql", Summary: "first build"},
			{Name: "postgresql-server", Summary: "another package"},
		}, nil).Once()
	dao := &rpmDaoImpl{db: s.tx, roadmapClient: s.mockRoadmapClient, pulpClient: pulp}
	response, err := dao.SearchSnapshotRpms(ctx, orgID, api.SnapshotSearchRpmRequest{
		UUIDs: []string{snaps[0].UUID}, Search: "postgres", Limit: utils.Ptr(55), IncludePackageSources: true,
	})
	require.NoError(s.T(), err)
	// Only the searched repository supplies module sources.
	assert.Equal(s.T(), []api.SearchRpmResponse{
		{
			PackageName: "postgresql", Summary: "first build",
			PackageSources: []api.PackageSourcesResponse{{
				Type: "module", Name: "postgresql", Stream: "2", Context: "context",
				Arch: "x86_64", Version: "1", Description: "desc",
			}},
		},
		{PackageName: "postgresql-server", Summary: "another package"},
	}, response)

	s.Run("invalid snapshot UUID", func() {
		_, err := dao.SearchSnapshotRpms(ctx, orgID, api.SnapshotSearchRpmRequest{UUIDs: []string{"fake-uuid"}})
		require.Error(s.T(), err)
	})
}

func (s *RpmSuite) TestSearchSnapshotRpmsVisibility() {
	setTangToZestRpmSearchForTest(s.T(), true)
	t := s.T()
	ctx := context.Background()
	orgID := seeds.RandomOrgId()
	otherOrg := seeds.RandomOrgId()
	pulp := pulp_client.NewMockPulpClient(t)
	dao := &rpmDaoImpl{db: s.tx, roadmapClient: s.mockRoadmapClient, pulpClient: pulp}
	require.NoError(t, s.tx.Create(&models.Domain{OrgId: orgID, DomainName: "caller-domain"}).Error)

	var ids, readableHrefs, hiddenIDs []string
	for _, tc := range []struct {
		name, orgID                  string
		partner, published, readable bool
	}{
		{name: "own", orgID: orgID, readable: true},
		{name: "redhat", orgID: config.RedHatOrg, readable: true},
		{name: "community", orgID: config.CommunityOrg, readable: true},
		{name: "private", orgID: otherOrg},
		{name: "published partner", orgID: otherOrg, partner: true, published: true, readable: true},
		{name: "unpublished partner", orgID: otherOrg, partner: true},
	} {
		repos, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{OrgID: tc.orgID})
		require.NoError(t, err)
		require.NoError(t, s.tx.Model(&repos[0]).Update("partner", tc.partner).Error)
		snaps, err := seeds.SeedSnapshots(s.tx, repos[0].UUID, 1)
		require.NoError(t, err)
		href := "/version/" + strings.ReplaceAll(tc.name, " ", "-") + "/"
		require.NoError(t, s.tx.Model(&snaps[0]).Updates(map[string]interface{}{"version_href": href, "published": tc.published}).Error)
		ids = append(ids, snaps[0].UUID)
		if tc.readable {
			readableHrefs = append(readableHrefs, href)
		} else {
			hiddenIDs = append(hiddenIDs, snaps[0].UUID)
		}
	}
	pulp.On("LookupOrCreateDomain", ctx, "caller-domain").Return("/domains/caller/", nil).Once()
	pulp.On("WithDomain", "caller-domain").Return(pulp).Once()
	pulp.On("SearchVersionPackageNames", ctx, mock.Anything, "", 100).
		Run(func(args mock.Arguments) {
			assert.ElementsMatch(t, readableHrefs, args.Get(1))
		}).Return([]zest.ContentViewPackageNameResponse{}, nil).Once()
	results, err := dao.SearchSnapshotRpms(ctx, orgID, api.SnapshotSearchRpmRequest{UUIDs: ids})
	require.NoError(t, err)
	assert.Empty(t, results)
	// Unreadable versions never reach Pulp, including a request containing only hidden snapshots.
	results, err = dao.SearchSnapshotRpms(ctx, orgID, api.SnapshotSearchRpmRequest{UUIDs: hiddenIDs})
	require.NoError(t, err)
	assert.Empty(t, results)
}

func (s *RpmSuite) TestSearchSharedSnapshotRpmsRetriesDomainCreation() {
	setTangToZestRpmSearchForTest(s.T(), true)
	t := s.T()
	ctx := context.Background()
	orgID := seeds.RandomOrgId()
	repos, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{OrgID: config.RedHatOrg})
	require.NoError(t, err)
	snaps, err := seeds.SeedSnapshots(s.tx, repos[0].UUID, 1)
	require.NoError(t, err)
	domains := domainDaoImpl{db: s.tx}
	domainName, err := domains.Fetch(ctx, orgID)
	require.NoError(t, err)
	require.Empty(t, domainName)

	request := api.SnapshotSearchRpmRequest{UUIDs: []string{snaps[0].UUID}, Search: "giraffe"}

	// A failed Pulp creation leaves the local mapping available for retry.
	failedPulp := pulp_client.NewMockPulpClient(t)
	failedPulp.On("LookupOrCreateDomain", ctx, mock.Anything).
		Return("", fmt.Errorf("domain provisioning failed")).Once()
	dao := &rpmDaoImpl{db: s.tx, pulpClient: failedPulp}
	results, err := dao.SearchSnapshotRpms(ctx, orgID, request)
	require.ErrorContains(t, err, "domain provisioning failed")
	assert.Empty(t, results)
	domainName, err = domains.Fetch(ctx, orgID)
	require.NoError(t, err)
	require.NotEmpty(t, domainName)
	failedPulp.AssertCalled(t, "LookupOrCreateDomain", ctx, domainName)

	// Retry provisions Pulp using that same mapping and searches the shared version.
	pulp := pulp_client.NewMockPulpClient(t)
	pulp.On("LookupOrCreateDomain", ctx, domainName).Return("/domains/caller/", nil).Once()
	pulp.On("WithDomain", domainName).Return(pulp).Once()
	pulp.On("SearchVersionPackageNames", ctx, []string{snaps[0].VersionHref}, "giraffe", 100).
		Return([]zest.ContentViewPackageNameResponse{{Name: "giraffe", Summary: "a giraffe"}}, nil).Once()
	dao.pulpClient = pulp
	results, err = dao.SearchSnapshotRpms(ctx, orgID, request)
	require.NoError(t, err)
	assert.Equal(t, []api.SearchRpmResponse{{PackageName: "giraffe", Summary: "a giraffe"}}, results)
}

func (s *RpmSuite) TestSearchSnapshotRpmsPulpError() {
	setTangToZestRpmSearchForTest(s.T(), true)
	orgID := seeds.RandomOrgId()
	repos, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{OrgID: orgID})
	require.NoError(s.T(), err)
	snaps, err := seeds.SeedSnapshots(s.tx, repos[0].UUID, 1)
	require.NoError(s.T(), err)
	require.NoError(s.T(), s.tx.Create(&models.Domain{OrgId: orgID, DomainName: "caller-domain"}).Error)
	pulp := pulp_client.NewMockPulpClient(s.T())
	pulp.On("LookupOrCreateDomain", context.Background(), "caller-domain").Return("/domains/caller/", nil)
	pulp.On("WithDomain", "caller-domain").Return(pulp)
	pulp.On("SearchVersionPackageNames", context.Background(), []string{snaps[0].VersionHref}, "giraffe", 100).
		Return(nil, fmt.Errorf("Pulp unavailable"))
	dao := &rpmDaoImpl{db: s.tx, roadmapClient: s.mockRoadmapClient, pulpClient: pulp}
	results, err := dao.SearchSnapshotRpms(context.Background(), orgID, api.SnapshotSearchRpmRequest{UUIDs: []string{snaps[0].UUID}, Search: "giraffe"})
	require.ErrorContains(s.T(), err, "Pulp unavailable")
	assert.Empty(s.T(), results)
}

func (s *RpmSuite) TestListRpmsAndErrataForSnapshots() {
	setTangToZestRpmListForTest(s.T(), false)
	orgId := seeds.RandomOrgId()
	mTangy, origTangy := mockTangy(s.T())
	defer func() { config.Tang = origTangy }()
	ctx := context.Background()

	hrefs := []string{"some_pulp_version_href"}
	expected := []tangy.RpmListItem{{
		Name:    "Foodidly",
		Summary: "there was a great foo",
	}}

	// Create a repo config, and snapshot, update its version_href to expected href
	_, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{
		OrgID:     orgId,
		BatchSize: 0,
	})
	require.NoError(s.T(), err)
	repoConfig := models.RepositoryConfiguration{}
	res := s.tx.Where("org_id = ?", orgId).First(&repoConfig)
	require.NoError(s.T(), res.Error)
	snaps, err := seeds.SeedSnapshots(s.tx, repoConfig.UUID, 1)
	require.NoError(s.T(), err)
	res = s.tx.Model(&models.Snapshot{}).Where("repository_configuration_uuid = ?", repoConfig.UUID).Update("version_href", hrefs[0])
	require.NoError(s.T(), res.Error)

	total := 5
	search := "wake"
	page := api.PaginationData{Limit: 3, Offset: 101}
	mTangy.On("RpmRepositoryVersionPackageList", ctx, hrefs, tangy.RpmListFilters{Name: search}, tangy.PageOptions{Offset: 101, Limit: 3}).Return(expected, total, nil)

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	ret, totalRec, err := dao.ListSnapshotRpms(ctx, orgId, []string{snaps[0].UUID}, search, page)

	require.NoError(s.T(), err)

	assert.Equal(s.T(), total, totalRec)
	assert.Equal(s.T(), []api.SnapshotRpm{{
		Name:    expected[0].Name,
		Summary: expected[0].Summary,
	}}, ret)

	expectedErrataItem := []tangy.ErrataListItem{
		{
			ErrataId: "Foodidly",
			Summary:  "there was a great foo",
			Type:     "bugfix",
			CVEs:     []string{},
		},
		{
			ErrataId: "Foodidly2",
			Summary:  "there was another great foo",
			Type:     "security",
			CVEs:     []string{},
		},
	}

	page = api.PaginationData{Limit: 3, Offset: 101, SortBy: "type:asc"}
	mTangy.On("RpmRepositoryVersionErrataList", ctx, hrefs, tangy.ErrataListFilters{}, tangy.PageOptions{Offset: 101, Limit: 3, SortBy: "type:asc"}).Return(expectedErrataItem, total, nil)
	resp, totalRec, err := dao.ListSnapshotErrata(ctx, orgId, []string{snaps[0].UUID}, tangy.ErrataListFilters{}, page)

	require.NoError(s.T(), err)

	assert.Equal(s.T(), total, totalRec)
	assert.Equal(s.T(), []api.SnapshotErrata{
		{
			ErrataId: expectedErrataItem[0].ErrataId,
			Summary:  expectedErrataItem[0].Summary,
			Type:     expectedErrataItem[0].Type,
			CVEs:     expectedErrataItem[0].CVEs,
		},
		{
			ErrataId: expectedErrataItem[1].ErrataId,
			Summary:  expectedErrataItem[1].Summary,
			Type:     expectedErrataItem[1].Type,
			CVEs:     expectedErrataItem[1].CVEs,
		},
	}, resp)
}

func (s *RpmSuite) addRepositoryRpm(url string, rpm models.Rpm) {
	t := s.T()
	tx := s.tx

	result := tx.Create(&rpm)
	assert.NoError(t, result.Error)

	repo := models.Repository{}
	result = tx.Model(models.Repository{}).Where("url = ?", url).First(&repo)
	assert.NoError(t, result.Error)

	// Create a orphaned repo if it doesn't already exist
	if repo.UUID == "" {
		result = tx.Create(&models.Repository{URL: url})
		assert.NoError(t, result.Error)
	}

	result = tx.Create(&models.RepositoryRpm{
		RepositoryUUID: repo.UUID,
		RpmUUID:        rpm.UUID,
	})
	assert.NoError(t, result.Error)
}

func (s *RpmSuite) prepRpms() ([]string, []string) {
	t := s.T()
	tx := s.tx

	// Prepare Rpm records
	urls := []string{
		"https://repo-test-package.org",
		"https://repo-demo-package.org",
		"https://repo-private-package.org",
	}
	rpms := make([]models.Rpm, 4)
	repoRpmTest1.DeepCopyInto(&rpms[0])
	repoRpmTest2.DeepCopyInto(&rpms[1])
	repoRpmTest1.DeepCopyInto(&rpms[2])
	repoRpmTest2.DeepCopyInto(&rpms[3])
	rpms[0].Name = "test-package"
	rpms[1].Name = "demo-package"
	rpms[2].Name = "test-package"
	rpms[3].Name = "demo-package"
	rpms[0].Epoch = 0
	rpms[1].Epoch = 0
	rpms[2].Epoch = 1
	rpms[3].Epoch = 1
	rpms[0].Summary = "test-package Epoch 0"
	rpms[1].Summary = "demo-package Epoch 0"
	rpms[2].Summary = "test-package Epoch 1"
	rpms[3].Summary = "demo-package Epoch 1"
	rpms[0].Checksum = "SHA256:" + uuid.NewString()
	rpms[1].Checksum = "SHA256:" + uuid.NewString()
	rpms[2].Checksum = "SHA256:" + uuid.NewString()
	rpms[3].Checksum = "SHA256:" + uuid.NewString()
	err := tx.Create(&rpms).Error
	require.NoError(t, err)

	// Prepare Repository records
	repositories := make([]models.Repository, 3)
	repoPublicTest.DeepCopyInto(&repositories[0])
	repoPublicTest.DeepCopyInto(&repositories[1])
	repoPublicTest.DeepCopyInto(&repositories[2])
	repositories[0].URL = urls[0]
	repositories[1].URL = urls[1]
	repositories[2].URL = urls[2]
	repositories[0].Public = true
	repositories[1].Public = true
	repositories[2].Public = false
	err = tx.Create(&repositories).Error
	require.NoError(t, err)

	// Prepare RepositoryConfiguration records
	repositoryConfigurations := make([]models.RepositoryConfiguration, 1)
	repoConfigTest1.DeepCopyInto(&repositoryConfigurations[0])
	repositoryConfigurations[0].Name = "private-repository-configuration"
	repositoryConfigurations[0].RepositoryUUID = repositories[2].UUID
	err = tx.Create(&repositoryConfigurations).Error
	require.NoError(t, err)

	// Prepare relations repositories_rpms
	repositoriesRpms := make([]models.RepositoryRpm, 8)
	repositoriesRpms[0].RepositoryUUID = repositories[0].UUID
	repositoriesRpms[0].RpmUUID = rpms[0].UUID
	repositoriesRpms[1].RepositoryUUID = repositories[0].UUID
	repositoriesRpms[1].RpmUUID = rpms[1].UUID
	repositoriesRpms[2].RepositoryUUID = repositories[1].UUID
	repositoriesRpms[2].RpmUUID = rpms[2].UUID
	repositoriesRpms[3].RepositoryUUID = repositories[1].UUID
	repositoriesRpms[3].RpmUUID = rpms[3].UUID
	// Add rpms to private repository
	repositoriesRpms[4].RepositoryUUID = repositories[2].UUID
	repositoriesRpms[4].RpmUUID = rpms[0].UUID
	repositoriesRpms[5].RepositoryUUID = repositories[2].UUID
	repositoriesRpms[5].RpmUUID = rpms[1].UUID
	repositoriesRpms[6].RepositoryUUID = repositories[2].UUID
	repositoriesRpms[6].RpmUUID = rpms[2].UUID
	repositoriesRpms[7].RepositoryUUID = repositories[2].UUID
	repositoriesRpms[7].RpmUUID = rpms[3].UUID
	err = tx.Create(&repositoriesRpms).Error
	require.NoError(t, err)

	uuids := []string{
		repositoryConfigurations[0].UUID,
	}

	return urls, uuids
}

func (s *RpmSuite) prepModule(repoConfigUUID string, name string, stream string, version string) {
	var repoConfig models.RepositoryConfiguration
	err := s.tx.Where("uuid = ?", repoConfigUUID).First(&repoConfig).Error
	require.NoError(s.T(), err)

	module := models.ModuleStream{
		Name:         name,
		Stream:       stream,
		Version:      version,
		Context:      "context",
		Arch:         "x86_64",
		Summary:      "summary",
		Description:  "desc",
		PackageNames: []string{name},
		HashValue:    uuid.NewString(),
	}
	err = s.tx.Create([]*models.ModuleStream{&module}).Error
	require.NoError(s.T(), err)

	repoUUID := repoConfig.RepositoryUUID
	err = s.tx.Create([]models.RepositoryModuleStream{
		{RepositoryUUID: repoUUID, ModuleStreamUUID: module.UUID},
	}).Error
	require.NoError(s.T(), err)
}

func (s *RpmSuite) TestListRpmsForTemplates() {
	setTangToZestRpmListForTest(s.T(), false)
	orgId := seeds.RandomOrgId()
	mTangy, origTangy := mockTangy(s.T())
	defer func() { config.Tang = origTangy }()
	ctx := context.Background()

	hrefs := []string{"some_pulp_version_href"}
	expected := []tangy.RpmListItem{{
		Name:    "Foodidly",
		Summary: "there was a great foo",
	}}

	_, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{
		OrgID:     orgId,
		BatchSize: 0,
	})
	require.NoError(s.T(), err)
	repoConfig := models.RepositoryConfiguration{}
	res := s.tx.Where("org_id = ?", orgId).First(&repoConfig)
	require.NoError(s.T(), res.Error)

	snaps, err := seeds.SeedSnapshots(s.tx, repoConfig.UUID, 1)
	require.NoError(s.T(), err)
	res = s.tx.Model(&models.Snapshot{}).Where("repository_configuration_uuid = ?", repoConfig.UUID).Update("version_href", hrefs[0])
	require.NoError(s.T(), res.Error)

	_, err = seeds.SeedTemplates(s.tx, 1, seeds.TemplateSeedOptions{OrgID: orgId, RepositoryConfigUUIDs: []string{repoConfig.UUID}, Snapshots: []models.Snapshot{snaps[0]}})
	require.NoError(s.T(), err)
	template := models.Template{}
	res = s.tx.Where("org_id = ?", orgId).First(&template)
	require.NoError(s.T(), res.Error)

	total := 5
	search := "wake"
	page := api.PaginationData{Limit: 3, Offset: 101}
	mTangy.On("RpmRepositoryVersionPackageList", ctx, hrefs, tangy.RpmListFilters{Name: search}, tangy.PageOptions{Offset: 101, Limit: 3}).Return(expected, total, nil)

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	ret, totalRec, err := dao.ListTemplateRpms(ctx, orgId, template.UUID, search, page)
	require.NoError(s.T(), err)

	assert.Equal(s.T(), total, totalRec)
	assert.Equal(s.T(), []api.SnapshotRpm{{
		Name:    expected[0].Name,
		Summary: expected[0].Summary,
	}}, ret)
}

func setTangToZestRpmListForTest(t *testing.T, enabled bool) {
	t.Helper()
	original := config.Get().Features.TangToZestRpmList
	config.Get().Features.TangToZestRpmList = config.Feature{Enabled: enabled}
	t.Cleanup(func() { config.Get().Features.TangToZestRpmList = original })
}

// disableTangForTest proves the Pulp path makes no Tang calls: any Tang use would fail.
func disableTangForTest(t *testing.T) {
	t.Helper()
	original := config.Tang
	config.Tang = nil
	t.Cleanup(func() { config.Tang = original })
}

func (s *RpmSuite) TestListSnapshotRpmsAPI() {
	t := s.T()
	setTangToZestRpmListForTest(t, true)
	disableTangForTest(t)
	ctx := context.Background()
	orgID := seeds.RandomOrgId()
	require.NoError(t, s.tx.Create(&models.Domain{OrgId: orgID, DomainName: "caller-domain"}).Error)
	own, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{OrgID: orgID})
	require.NoError(t, err)
	redhat, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{OrgID: config.RedHatOrg})
	require.NoError(t, err)
	ownSnaps, err := seeds.SeedSnapshots(s.tx, own[0].UUID, 1)
	require.NoError(t, err)
	redhatSnaps, err := seeds.SeedSnapshots(s.tx, redhat[0].UUID, 1)
	require.NoError(t, err)

	pulp := pulp_client.NewMockPulpClient(t)
	pulp.On("LookupOrCreateDomain", ctx, "caller-domain").Return("/domains/caller/", nil)
	pulp.On("WithDomain", "caller-domain").Return(pulp)
	// Both versions go in one request, and the partial mixed-case prefix is passed on as the search.
	pulp.On("ListContentSearchPackages", ctx, mock.Anything, "Red", 1, 3).
		Run(func(args mock.Arguments) {
			assert.ElementsMatch(t, []string{ownSnaps[0].VersionHref, redhatSnaps[0].VersionHref}, args.Get(1))
		}).
		Return([]zest.ContentViewPackageResponse{
			{PulpHref: utils.Ptr("/api/pulp/redhat/api/v3/content/rpm/packages/a/"), Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0", Summary: "release file"},
			{PulpHref: utils.Ptr("/api/pulp/caller/api/v3/content/rpm/packages/b/"), Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0", Summary: "release file"},
			{PulpHref: utils.Ptr("/api/pulp/redhat/api/v3/content/rpm/packages/c/"), Name: "redhat-release-eula", Version: "9.4", Release: "0.4.el9", Arch: "noarch", Epoch: "0", Summary: "EULA"},
		}, 4, nil).Once()
	dao := &rpmDaoImpl{db: s.tx, pulpClient: pulp}

	rpms, total, err := dao.ListSnapshotRpms(ctx, orgID, []string{ownSnaps[0].UUID, redhatSnaps[0].UUID}, "Red", api.PaginationData{Offset: 1, Limit: 3})

	require.NoError(t, err)
	// Pulp's filtered count is the total; its order is kept and distinct content with the same NEVRA stays distinct.
	assert.Equal(t, 4, total)
	assert.Equal(t, []api.SnapshotRpm{
		{Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0", Summary: "release file"},
		{Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0", Summary: "release file"},
		{Name: "redhat-release-eula", Version: "9.4", Release: "0.4.el9", Arch: "noarch", Epoch: "0", Summary: "EULA"},
	}, rpms)

	s.Run("Pulp error", func() {
		pulp.On("ListContentSearchPackages", ctx, []string{ownSnaps[0].VersionHref}, "", 0, 10).
			Return(nil, 0, fmt.Errorf("Pulp unavailable")).Once()
		rpms, total, err := dao.ListSnapshotRpms(ctx, orgID, []string{ownSnaps[0].UUID}, "", api.PaginationData{Limit: 10})
		require.ErrorContains(s.T(), err, "Pulp unavailable")
		assert.Empty(s.T(), rpms)
		assert.Zero(s.T(), total)
	})
}

func (s *RpmSuite) TestListTemplateRpmsAPI() {
	t := s.T()
	setTangToZestRpmListForTest(t, true)
	disableTangForTest(t)
	ctx := context.Background()
	orgID := seeds.RandomOrgId()
	require.NoError(t, s.tx.Create(&models.Domain{OrgId: orgID, DomainName: "caller-domain"}).Error)
	repos, err := seeds.SeedRepositoryConfigurations(s.tx, 2, seeds.SeedOptions{OrgID: orgID})
	require.NoError(t, err)
	var snaps []models.Snapshot
	for _, repo := range repos {
		repoSnaps, err := seeds.SeedSnapshots(s.tx, repo.UUID, 1)
		require.NoError(t, err)
		snaps = append(snaps, repoSnaps[0])
	}
	templates, err := seeds.SeedTemplates(s.tx, 1, seeds.TemplateSeedOptions{
		OrgID: orgID, RepositoryConfigUUIDs: []string{repos[0].UUID, repos[1].UUID}, Snapshots: snaps, UseLatest: true,
	})
	require.NoError(t, err)

	pulp := pulp_client.NewMockPulpClient(t)
	pulp.On("LookupOrCreateDomain", ctx, "caller-domain").Return("/domains/caller/", nil).Once()
	pulp.On("WithDomain", "caller-domain").Return(pulp).Once()
	pulp.On("ListContentSearchPackages", ctx, mock.Anything, "Red", 0, 2).
		Run(func(args mock.Arguments) {
			assert.ElementsMatch(t, []string{snaps[0].VersionHref, snaps[1].VersionHref}, args.Get(1))
		}).
		Return([]zest.ContentViewPackageResponse{
			{PulpHref: utils.Ptr("/api/pulp/caller/api/v3/content/rpm/packages/a/"), Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0", Summary: "release file"},
		}, 1, nil).Once()
	dao := &rpmDaoImpl{db: s.tx, pulpClient: pulp}

	rpms, total, err := dao.ListTemplateRpms(ctx, orgID, templates[0].UUID, "Red", api.PaginationData{Limit: 2})

	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, []api.SnapshotRpm{
		{Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0", Summary: "release file"},
	}, rpms)
}

func (s *RpmSuite) TestListErrataForTemplates() {
	orgId := seeds.RandomOrgId()
	mTangy, origTangy := mockTangy(s.T())
	defer func() { config.Tang = origTangy }()
	ctx := context.Background()

	hrefs := []string{"some_pulp_version_href"}

	// Create a repo config, and snapshot, update its version_href to expected href
	_, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{
		OrgID:     orgId,
		BatchSize: 0,
	})
	require.NoError(s.T(), err)

	repoConfig := models.RepositoryConfiguration{}
	res := s.tx.Where("org_id = ?", orgId).First(&repoConfig)
	require.NoError(s.T(), res.Error)

	snaps, err := seeds.SeedSnapshots(s.tx, repoConfig.UUID, 1)
	require.NoError(s.T(), err)

	res = s.tx.Model(&models.Snapshot{}).Where("repository_configuration_uuid = ?", repoConfig.UUID).Update("version_href", hrefs[0])
	require.NoError(s.T(), res.Error)

	templates, err := seeds.SeedTemplates(s.tx, 1, seeds.TemplateSeedOptions{OrgID: orgId, RepositoryConfigUUIDs: []string{repoConfig.UUID}, Snapshots: []models.Snapshot{snaps[0]}})
	require.NoError(s.T(), err)
	template := templates[0]

	expectedErrataItem := []tangy.ErrataListItem{{
		ErrataId: "Foodidly",
		Summary:  "there was a great foo",
		CVEs:     []string{"CVE-1"},
	}}

	total := 5
	search := "wake"
	page := api.PaginationData{Limit: 3, Offset: 101}
	mTangy.On("RpmRepositoryVersionErrataList", ctx, hrefs, tangy.ErrataListFilters{Search: search}, tangy.PageOptions{Offset: 101, Limit: 3}).Return(expectedErrataItem, total, nil)

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	resp, totalRec, err := dao.ListTemplateErrata(ctx, orgId, template.UUID, tangy.ErrataListFilters{Search: search}, page)
	require.NoError(s.T(), err)

	assert.Equal(s.T(), total, totalRec)
	assert.Equal(s.T(), []api.SnapshotErrata{{
		ErrataId: expectedErrataItem[0].ErrataId,
		Summary:  expectedErrataItem[0].Summary,
		CVEs:     expectedErrataItem[0].CVEs,
	}}, resp)
}

func (s *RpmSuite) TestFetchTemplateErrataIDs() {
	mTangy, origTangy := mockTangy(s.T())
	defer func() { config.Tang = origTangy }()
	ctx := context.Background()
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	orgId := seeds.RandomOrgId()
	hrefs := []string{"some_pulp_version_href"}

	_, err := seeds.SeedRepositoryConfigurations(s.tx, 1, seeds.SeedOptions{
		OrgID: orgId,
	})
	require.NoError(s.T(), err)
	repoConfig := models.RepositoryConfiguration{}
	res := s.tx.Where("org_id = ?", orgId).First(&repoConfig)
	require.NoError(s.T(), res.Error)

	snaps, err := seeds.SeedSnapshots(s.tx, repoConfig.UUID, 1)
	require.NoError(s.T(), err)
	res = s.tx.Model(&models.Snapshot{}).Where("repository_configuration_uuid = ?", repoConfig.UUID).Update("version_href", hrefs[0])
	require.NoError(s.T(), res.Error)

	templates, err := seeds.SeedTemplates(s.tx, 1, seeds.TemplateSeedOptions{OrgID: orgId, RepositoryConfigUUIDs: []string{repoConfig.UUID}, Snapshots: []models.Snapshot{snaps[0]}})
	require.NoError(s.T(), err)
	template := templates[0]

	pageLimit := TemplateErrataIDsPageLimit
	page1 := makeErrataListItems(pageLimit) // adv-1 ... adv-10000
	// add duplicates plus a new unique one
	page2 := []tangy.ErrataListItem{
		{
			Id:       page1[0].Id,
			ErrataId: page1[0].ErrataId,
		},
		{
			Id:       page1[1].Id,
			ErrataId: page1[1].ErrataId,
		},
		{
			Id:       fmt.Sprintf("%d", pageLimit+1),
			ErrataId: fmt.Sprintf("adv-%d", pageLimit+1),
		},
	}
	total := pageLimit + 1

	mTangy.On("RpmRepositoryVersionErrataList", ctx, hrefs, tangy.ErrataListFilters{},
		tangy.PageOptions{Offset: 0, Limit: pageLimit}).Return(page1, total, nil)
	mTangy.On("RpmRepositoryVersionErrataList", ctx, hrefs, tangy.ErrataListFilters{},
		tangy.PageOptions{Offset: pageLimit, Limit: pageLimit}).Return(page2, total, nil)

	ids, err := dao.FetchTemplateErrataIDs(ctx, orgId, template.UUID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), pageLimit+1, len(ids)) // 501 unique, duplicates removed
	assert.True(s.T(), slices.IsSorted(ids))
}

func (s *RpmSuite) TestReadableRepositoryQueryPartnerVisibility() {
	t := s.T()
	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	partnerRepo := models.Repository{
		Base:        models.Base{UUID: uuid.NewString()},
		Origin:      config.OriginUpload,
		ContentType: config.ContentTypeRpm,
		Public:      false,
	}
	require.NoError(t, s.tx.Create(&partnerRepo).Error)

	partnerRepoConfig := createTestPartnerRepoConfig(t, s.tx, partnerRepo, ownerOrg, "partner rpm repo", true)

	rpm := models.Rpm{
		Base:     models.Base{UUID: uuid.NewString()},
		Name:     "partner-pkg",
		Arch:     "x86_64",
		Version:  "1.0",
		Release:  "1",
		Epoch:    0,
		Summary:  "partner package",
		Checksum: uuid.NewString(),
	}
	require.NoError(t, s.tx.Create(&rpm).Error)
	require.NoError(t, s.tx.Create(&models.RepositoryRpm{
		RepositoryUUID: partnerRepo.UUID,
		RpmUUID:        rpm.UUID,
	}).Error)

	uuids := []string{partnerRepoConfig.UUID}

	// Before public=true: viewer org should NOT find the partner repo
	var repoUUIDs []string
	err := readableRepositoryQuery(s.tx, viewerOrg, []string{}, uuids).Pluck("repositories.uuid", &repoUUIDs).Error
	require.NoError(t, err)
	assert.Empty(t, repoUUIDs)

	// Owner org should always find its own partner repo
	repoUUIDs = nil
	err = readableRepositoryQuery(s.tx, ownerOrg, []string{}, uuids).Pluck("repositories.uuid", &repoUUIDs).Error
	require.NoError(t, err)
	assert.Contains(t, repoUUIDs, partnerRepo.UUID)

	// After public=true: viewer org should find the partner repo
	require.NoError(t, s.tx.Model(&partnerRepo).Update("public", true).Error)
	repoUUIDs = nil
	err = readableRepositoryQuery(s.tx, viewerOrg, []string{}, uuids).Pluck("repositories.uuid", &repoUUIDs).Error
	require.NoError(t, err)
	assert.Contains(t, repoUUIDs, partnerRepo.UUID)
}

func (s *RpmSuite) TestRpmListForeignPartner() {
	t := s.T()
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()
	domainName := "domain-" + uuid.NewString()

	require.NoError(t, s.tx.Create(&models.Domain{OrgId: ownerOrg, DomainName: domainName}).Error)

	partnerRepo := models.Repository{
		Base:        models.Base{UUID: uuid.NewString()},
		Origin:      config.OriginUpload,
		ContentType: config.ContentTypeRpm,
		Public:      false,
	}
	require.NoError(t, s.tx.Create(&partnerRepo).Error)
	partnerRepoConfig := createTestPartnerRepoConfig(t, s.tx, partnerRepo, ownerOrg, "foreign partner rpm repo", true)

	// A newer, unpublished snapshot must be ignored in favor of the latest published one.
	require.NoError(t, s.tx.Create(&models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/published",
		PublicationHref:             "/pulp/publication/published",
		DistributionPath:            "/content/published",
		RepositoryPath:              "/content/published",
		DistributionHref:            "/pulp/distribution/published",
		RepositoryConfigurationUUID: partnerRepoConfig.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}).Error)
	require.NoError(t, s.tx.Create(&models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/unpublished",
		PublicationHref:             "/pulp/publication/unpublished",
		DistributionPath:            "/content/unpublished",
		RepositoryPath:              "/content/unpublished",
		DistributionHref:            "/pulp/distribution/unpublished",
		RepositoryConfigurationUUID: partnerRepoConfig.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   false,
	}).Error)

	pulpPkgs := []zest.RpmPackageResponse{{
		Name:    utils.Ptr("partner-pkg"),
		Arch:    utils.Ptr("x86_64"),
		Version: utils.Ptr("1.0"),
		Release: utils.Ptr("1"),
		Epoch:   utils.Ptr("2"),
		Summary: utils.Ptr("partner package"),
		Sha256:  utils.Ptr("abc123checksum"),
	}}

	mockPulp := pulp_client.NewMockPulpClient(t)
	mockPulp.On("WithDomain", domainName).Return(mockPulp)
	mockPulp.On("ListVersionPackagesWithFilters", ctx, "/pulp/version/published", int32(0), int32(100), "part", []string{"name"}).
		Return(pulpPkgs, 1, nil)

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	impl, ok := dao.(*rpmDaoImpl)
	require.True(t, ok)
	impl.pulpClient = mockPulp

	resp, total, err := dao.List(ctx, viewerOrg, partnerRepoConfig.UUID, 100, 0, "part", "name:asc")
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "partner-pkg", resp.Data[0].Name)
	assert.Equal(t, "abc123checksum", resp.Data[0].Checksum)
	assert.Equal(t, int32(2), resp.Data[0].Epoch)
	// UUID must not be exposed for foreign partner views (served from Pulp).
	assert.Empty(t, resp.Data[0].UUID)
}

func (s *RpmSuite) TestRpmListForeignNonPartnerNotFound() {
	t := s.T()
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	repo := models.Repository{
		Base:        models.Base{UUID: uuid.NewString()},
		Origin:      config.OriginUpload,
		ContentType: config.ContentTypeRpm,
	}
	require.NoError(t, s.tx.Create(&repo).Error)
	repoConfig := createTestPartnerRepoConfig(t, s.tx, repo, ownerOrg, "foreign non-partner repo", false)

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	_, _, err := dao.List(ctx, viewerOrg, repoConfig.UUID, 100, 0, "", "")
	require.Error(t, err)
	daoErr, ok := err.(*ce.DaoError)
	require.True(t, ok)
	assert.True(t, daoErr.NotFound)
}

func (s *RpmSuite) TestRpmListForeignPartnerNoPublishedSnapshot() {
	t := s.T()
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()

	partnerRepo := models.Repository{
		Base:        models.Base{UUID: uuid.NewString()},
		Origin:      config.OriginUpload,
		ContentType: config.ContentTypeRpm,
		Public:      false,
	}
	require.NoError(t, s.tx.Create(&partnerRepo).Error)
	partnerRepoConfig := createTestPartnerRepoConfig(t, s.tx, partnerRepo, ownerOrg, "partner repo no published snap", true)

	// Add only an unpublished snapshot
	require.NoError(t, s.tx.Create(&models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/unpublished",
		PublicationHref:             "/pulp/publication/unpublished",
		DistributionPath:            "/content/unpublished",
		RepositoryPath:              "/content/unpublished",
		DistributionHref:            "/pulp/distribution/unpublished",
		RepositoryConfigurationUUID: partnerRepoConfig.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   false,
	}).Error)

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	_, total, err := dao.List(ctx, viewerOrg, partnerRepoConfig.UUID, 100, 0, "", "")
	require.Error(t, err)
	assert.Equal(t, int64(0), total)
	daoErr, ok := err.(*ce.DaoError)
	require.True(t, ok)
	assert.True(t, daoErr.NotFound)
}

func (s *RpmSuite) TestRpmListForeignPartnerPulpError() {
	t := s.T()
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()
	domainName := "domain-" + uuid.NewString()

	require.NoError(t, s.tx.Create(&models.Domain{OrgId: ownerOrg, DomainName: domainName}).Error)

	partnerRepo := models.Repository{
		Base:        models.Base{UUID: uuid.NewString()},
		Origin:      config.OriginUpload,
		ContentType: config.ContentTypeRpm,
		Public:      false,
	}
	require.NoError(t, s.tx.Create(&partnerRepo).Error)
	partnerRepoConfig := createTestPartnerRepoConfig(t, s.tx, partnerRepo, ownerOrg, "partner repo pulp error", true)

	require.NoError(t, s.tx.Create(&models.Snapshot{
		Base:                        models.Base{UUID: uuid.NewString()},
		VersionHref:                 "/pulp/version/published",
		PublicationHref:             "/pulp/publication/published",
		DistributionPath:            "/content/published",
		RepositoryPath:              "/content/published",
		DistributionHref:            "/pulp/distribution/published",
		RepositoryConfigurationUUID: partnerRepoConfig.UUID,
		ContentCounts:               models.ContentCountsType{},
		AddedCounts:                 models.ContentCountsType{},
		RemovedCounts:               models.ContentCountsType{},
		Published:                   true,
	}).Error)

	mockPulp := pulp_client.NewMockPulpClient(t)
	mockPulp.On("WithDomain", domainName).Return(mockPulp)
	mockPulp.On("ListVersionPackagesWithFilters", ctx, "/pulp/version/published", int32(0), int32(100), "", []string{"name"}).
		Return(nil, 0, fmt.Errorf("pulp connection failure"))

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	impl, ok := dao.(*rpmDaoImpl)
	require.True(t, ok)
	impl.pulpClient = mockPulp

	_, _, err := dao.List(ctx, viewerOrg, partnerRepoConfig.UUID, 100, 0, "", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "error listing packages for partner snapshot")
	assert.Contains(t, err.Error(), "pulp connection failure")
}

func (s *RpmSuite) TestRpmListForeignPartnerInvalidPagination() {
	t := s.T()
	ctx := context.Background()

	ownerOrg := seeds.RandomOrgId()
	viewerOrg := seeds.RandomOrgId()
	partnerRepo := models.Repository{
		Base:        models.Base{UUID: uuid.NewString()},
		Origin:      config.OriginUpload,
		ContentType: config.ContentTypeRpm,
	}
	require.NoError(t, s.tx.Create(&partnerRepo).Error)
	partnerRepoConfig := createTestPartnerRepoConfig(t, s.tx, partnerRepo, ownerOrg, "invalid pagination partner repo", true)

	testCases := []struct {
		name   string
		limit  int
		offset int
		want   string
	}{
		{name: "negative limit", limit: -1, offset: 0, want: "non-negative"},
		{name: "negative offset", limit: 100, offset: -1, want: "non-negative"},
		{name: "limit exceeds int32", limit: int(math.MaxInt32) + 1, offset: 0, want: "less than or equal"},
		{name: "offset exceeds int32", limit: 100, offset: int(math.MaxInt32) + 1, want: "less than or equal"},
	}

	for _, testCase := range testCases {
		s.Run(testCase.name, func() {
			dao := GetRpmDao(s.tx, s.mockRoadmapClient)
			_, _, err := dao.List(ctx, viewerOrg, partnerRepoConfig.UUID, testCase.limit, testCase.offset, "", "")

			var daoErr *ce.DaoError
			require.ErrorAs(t, err, &daoErr)
			assert.True(t, daoErr.BadValidation)
			assert.Contains(t, daoErr.Error(), testCase.want)
		})
	}
}

func (s *RpmSuite) TestRpmListOwnedNegativePagination() {
	t := s.T()
	ctx := context.Background()
	dao := GetRpmDao(s.tx, s.mockRoadmapClient)

	for _, testCase := range []struct {
		name   string
		limit  int
		offset int
	}{
		{name: "negative limit", limit: -1, offset: 0},
		{name: "negative offset", limit: 100, offset: -1},
	} {
		s.Run(testCase.name, func() {
			_, _, err := dao.List(ctx, orgIDTest, s.repoConfig.UUID, testCase.limit, testCase.offset, "", "")

			var daoErr *ce.DaoError
			require.ErrorAs(t, err, &daoErr)
			assert.True(t, daoErr.BadValidation)
			assert.Equal(t, "limit and offset must be non-negative", daoErr.Error())
		})
	}
}

func (s *RpmSuite) TestRpmListEmptyOrgId() {
	t := s.T()
	ctx := context.Background()

	dao := GetRpmDao(s.tx, s.mockRoadmapClient)
	_, _, err := dao.List(ctx, "", uuid.NewString(), 100, 0, "", "")
	require.Error(t, err)
	assert.Equal(t, "orgID cannot be an empty string", err.Error())
}

func (s *RpmSuite) TestPulpPackageToRepositoryRpm() {
	t := s.T()

	testCases := []struct {
		name          string
		input         zest.RpmPackageResponse
		expectedEpoch int32
	}{
		{
			name: "valid numeric epoch",
			input: zest.RpmPackageResponse{
				Name:    utils.Ptr("kernel"),
				Arch:    utils.Ptr("x86_64"),
				Version: utils.Ptr("5.14.0"),
				Release: utils.Ptr("1.el9"),
				Epoch:   utils.Ptr("2"),
				Summary: utils.Ptr("Linux Kernel"),
				Sha256:  utils.Ptr("sha256checksum"),
			},
			expectedEpoch: 2,
		},
		{
			name: "zero epoch string",
			input: zest.RpmPackageResponse{
				Epoch: utils.Ptr("0"),
			},
			expectedEpoch: 0,
		},
		{
			name: "non-numeric epoch string falls back to 0",
			input: zest.RpmPackageResponse{
				Epoch: utils.Ptr("invalid"),
			},
			expectedEpoch: 0,
		},
		{
			name: "empty epoch string falls back to 0",
			input: zest.RpmPackageResponse{
				Epoch: utils.Ptr(""),
			},
			expectedEpoch: 0,
		},
		{
			name:          "nil epoch falls back to 0",
			input:         zest.RpmPackageResponse{},
			expectedEpoch: 0,
		},
	}

	for _, tc := range testCases {
		s.Run(tc.name, func() {
			rpm := pulpPackageToRepositoryRpm(tc.input)
			assert.Equal(t, tc.expectedEpoch, rpm.Epoch)
			assert.Empty(t, rpm.UUID)
			assert.Equal(t, tc.input.GetName(), rpm.Name)
			assert.Equal(t, tc.input.GetArch(), rpm.Arch)
			assert.Equal(t, tc.input.GetVersion(), rpm.Version)
			assert.Equal(t, tc.input.GetRelease(), rpm.Release)
			assert.Equal(t, tc.input.GetSummary(), rpm.Summary)
			assert.Equal(t, tc.input.GetSha256(), rpm.Checksum)
		})
	}
}

func makeErrataListItems(count int) []tangy.ErrataListItem {
	items := make([]tangy.ErrataListItem, count)
	for i := range items {
		items[i] = tangy.ErrataListItem{
			Id:       fmt.Sprintf("%d", i+1),
			ErrataId: fmt.Sprintf("adv-%d", i+1),
		}
	}
	return items
}
