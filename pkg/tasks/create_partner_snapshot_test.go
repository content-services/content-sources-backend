package tasks

import (
	"context"
	"fmt"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/content-services/content-sources-backend/pkg/utils"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
)

type CreatePartnerSnapshotSuite struct {
	suite.Suite
	mockDaoRegistry *dao.MockDaoRegistry
	MockPulpClient  pulp_client.MockPulpClient
	MockQueue       queue.MockQueue
	Queue           queue.Queue
}

func TestCreatePartnerSnapshotSuite(t *testing.T) {
	suite.Run(t, new(CreatePartnerSnapshotSuite))
}

func (s *CreatePartnerSnapshotSuite) SetupTest() {
	s.mockDaoRegistry = dao.GetMockDaoRegistry(s.T())
	s.MockPulpClient = *pulp_client.NewMockPulpClient(s.T())
	s.MockQueue = *queue.NewMockQueue(s.T())
	s.Queue = &s.MockQueue
	config.Get().Clients.Pulp.RepoContentGuards = false
}

func (s *CreatePartnerSnapshotSuite) TestCreatePartnerSnapshot_Idempotent() {
	ctx := context.Background()
	orgID := "test-org-123"
	accountID := "test-account-456"
	domainName := "test-domain"

	publicationHref := "/pulp/api/v3/publications/rpm/rpm/pub-uuid/"
	versionHref := "/pulp/api/v3/repositories/rpm/rpm/repo-uuid/versions/1/"
	coprRepoHref := "/pulp/api/v3/repositories/rpm/rpm/copr-repo-uuid/"

	payload := payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   publicationHref,
		RepositoryName:    "test-partner-repo",
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "copr-project-123",
		CoprBuildID:       "copr-build-456",
	}

	task := models.TaskInfo{
		Id:        uuid.New(),
		OrgId:     orgID,
		AccountId: accountID,
	}

	// Mock domain lookup/create
	domainHref := "/pulp/api/v3/domains/" + domainName + "/"
	s.MockPulpClient.On("LookupOrCreateDomain", ctx, domainName).Return(domainHref, nil)

	// Mock publication lookup
	publication := zest.RpmRpmPublicationResponse{
		PulpHref:          &publicationHref,
		Repository:        &coprRepoHref,
		RepositoryVersion: &versionHref,
	}
	s.MockPulpClient.On("GetRpmPublication", ctx, publicationHref).Return(&publication, nil)

	// Mock repository config lookup - found
	existingRepoConfig := api.RepositoryResponse{
		UUID:           uuid.NewString(),
		RepositoryUUID: uuid.NewString(),
		OrgID:          orgID,
		Name:           "test-partner-repo",
	}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprRepositoryHref", ctx, orgID, coprRepoHref).
		Return(existingRepoConfig, nil)

	// Mock snapshot lookup - FOUND (snapshot already exists)
	existingSnapshot := &api.SnapshotResponse{
		UUID:            uuid.NewString(),
		PublicationHref: publicationHref,
	}
	s.mockDaoRegistry.Snapshot.On("FetchSnapshotByVersionHref", ctx, existingRepoConfig.UUID, versionHref).
		Return(existingSnapshot, nil)

	// Should NOT call any Pulp methods or snapshot creation

	cps := CreatePartnerSnapshot{
		orgID:      orgID,
		accountID:  accountID,
		domainName: domainName,
		daoReg:     s.mockDaoRegistry.ToDaoRegistry(),
		pulpClient: &s.MockPulpClient,
		payload:    &payload,
		task:       &task,
		queue:      &s.Queue,
		ctx:        ctx,
		logger:     &log.Logger,
	}

	err := cps.Run()
	assert.NoError(s.T(), err)
	// Verify no snapshot was created (idempotent)
	s.mockDaoRegistry.Snapshot.AssertNotCalled(s.T(), "Create")
}

// TestCreatePartnerSnapshot_ImportsPackageDataAndUpdatesCount covers the fix for repositories
// showing a package count of 0 after a Copr build: Run() must list the packages Copr added to the
// repository version and write repositories.package_count, the same way AddUploads does for
// ordinary upload snapshots.
func (s *CreatePartnerSnapshotSuite) TestCreatePartnerSnapshot_ImportsPackageDataAndUpdatesCount() {
	ctx := context.Background()
	orgID := "test-org-123"
	accountID := "test-account-456"
	domainName := "test-domain"
	snapshotId := "testImportsPackageData"

	publicationHref := "/pulp/api/v3/publications/rpm/rpm/pub-uuid/"
	versionHref := "/pulp/api/v3/repositories/rpm/rpm/repo-uuid/versions/1/"
	coprRepoHref := "/pulp/api/v3/repositories/rpm/rpm/copr-repo-uuid/"

	payload := payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   publicationHref,
		RepositoryName:    "test-partner-repo",
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "copr-project-123",
		CoprBuildID:       "copr-build-456",
		SnapshotIdent:     &snapshotId,
	}

	task := models.TaskInfo{
		Id:        uuid.New(),
		OrgId:     orgID,
		AccountId: accountID,
	}

	domainHref := "/pulp/api/v3/domains/" + domainName + "/"
	s.MockPulpClient.On("LookupOrCreateDomain", ctx, domainName).Return(domainHref, nil)

	publication := zest.RpmRpmPublicationResponse{
		PulpHref:          &publicationHref,
		Repository:        &coprRepoHref,
		RepositoryVersion: &versionHref,
	}
	s.MockPulpClient.On("GetRpmPublication", ctx, publicationHref).Return(&publication, nil)

	repoConfig := api.RepositoryResponse{
		UUID:           uuid.NewString(),
		RepositoryUUID: uuid.NewString(),
		OrgID:          orgID,
		Name:           "test-partner-repo",
		Partner:        true,
	}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprRepositoryHref", ctx, orgID, coprRepoHref).
		Return(repoConfig, nil)

	s.mockDaoRegistry.Snapshot.On("FetchSnapshotByVersionHref", ctx, repoConfig.UUID, versionHref).
		Return((*api.SnapshotResponse)(nil), nil)

	// Copr already created and published this version, so SnapshotHelper finds the existing
	// publication instead of creating one, and (being a partner repo) skips the latest distribution.
	s.MockPulpClient.On("FindRpmPublicationByVersion", ctx, versionHref).Return(&publication, nil).Once()

	s.MockQueue.On("UpdatePayload", &task, mock.Anything).Return(&task, nil)

	distTaskHref := "distTaskHref"
	distHref := "/pulp/DNAME/api/v3/distributions/rpm/rpm/" + uuid.NewString() + "/"
	distPath := fmt.Sprintf("%s/%s", repoConfig.UUID, snapshotId)
	var guardPath *string
	s.MockPulpClient.On("FindDistributionByPath", ctx, distPath).Return(nil, nil)
	s.MockPulpClient.On("CreateRpmDistribution", ctx, publicationHref, mock.AnythingOfType("string"), distPath, guardPath).
		Return(&distTaskHref, nil).Once()
	completed := pulp_client.COMPLETED
	s.MockPulpClient.On("PollTask", ctx, distTaskHref).Return(&zest.TaskResponse{
		PulpHref:         &distTaskHref,
		State:            &completed,
		CreatedResources: []string{distHref},
	}, nil).Once()

	counts := zest.ContentSummaryResponse{
		Present: map[string]map[string]interface{}{},
		Added:   map[string]map[string]interface{}{},
		Removed: map[string]map[string]interface{}{},
	}
	s.MockPulpClient.On("GetRpmRepositoryVersion", ctx, versionHref).Return(&zest.RepositoryVersionResponse{
		PulpHref:       &versionHref,
		ContentSummary: &counts,
	}, nil)

	current, added, removed := models.ContentSummaryToContentCounts(&counts)
	expectedSnap := models.Snapshot{
		VersionHref:                 versionHref,
		PublicationHref:             publicationHref,
		DistributionHref:            distHref,
		DistributionPath:            distPath,
		RepositoryConfigurationUUID: repoConfig.UUID,
		ContentCounts:               current,
		AddedCounts:                 added,
		RemovedCounts:               removed,
		RepositoryPath:              fmt.Sprintf("%v/%v", domainName, distPath),
	}
	s.mockDaoRegistry.Snapshot.On("Create", ctx, &expectedSnap).Return(nil).Once()

	pkgs := []zest.RpmPackageResponse{
		{
			Name:    utils.Ptr("cuda-toolkit"),
			Arch:    utils.Ptr("x86_64"),
			Version: utils.Ptr("13.0.0"),
			Release: utils.Ptr("1.el10"),
			Sha256:  utils.Ptr("abc123"),
			Summary: utils.Ptr("CUDA toolkit"),
		},
	}
	s.MockPulpClient.On("ListVersionAllPackages", ctx, versionHref).Return(pkgs, nil)
	s.mockDaoRegistry.Rpm.On("InsertForRepository", ctx, repoConfig.RepositoryUUID, mock.Anything).
		Return(int64(len(pkgs)), nil)
	s.mockDaoRegistry.Repository.On("Update", ctx, mock.MatchedBy(func(u dao.RepositoryUpdate) bool {
		return u.UUID == repoConfig.RepositoryUUID && u.PackageCount != nil && *u.PackageCount == len(pkgs)
	})).Return(nil)

	s.mockDaoRegistry.Snapshot.On("InternalOnly_UpdateCoprBuildID", ctx, mock.AnythingOfType("string"), payload.CoprBuildID).
		Return(nil)

	cps := CreatePartnerSnapshot{
		orgID:      orgID,
		accountID:  accountID,
		domainName: domainName,
		daoReg:     s.mockDaoRegistry.ToDaoRegistry(),
		pulpClient: &s.MockPulpClient,
		payload:    &payload,
		task:       &task,
		queue:      &s.Queue,
		ctx:        ctx,
		logger:     &log.Logger,
	}

	err := cps.Run()
	assert.NoError(s.T(), err)
}

func (s *CreatePartnerSnapshotSuite) TestCreatePartnerSnapshot_PublicationNotFound() {
	ctx := context.Background()
	orgID := "test-org-123"
	accountID := "test-account-456"
	domainName := "test-domain"

	publicationHref := "/pulp/api/v3/publications/rpm/rpm/nonexistent/"

	payload := payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   publicationHref,
		RepositoryName:    "test-partner-repo",
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "copr-project-123",
		CoprBuildID:       "copr-build-456",
	}

	task := models.TaskInfo{
		Id:        uuid.New(),
		OrgId:     orgID,
		AccountId: accountID,
	}

	// Mock domain lookup/create
	domainHref := "/pulp/api/v3/domains/" + domainName + "/"
	s.MockPulpClient.On("LookupOrCreateDomain", ctx, domainName).Return(domainHref, nil)

	// Mock publication lookup - returns nil (not found)
	s.MockPulpClient.On("GetRpmPublication", ctx, publicationHref).
		Return((*zest.RpmRpmPublicationResponse)(nil), nil)

	cps := CreatePartnerSnapshot{
		orgID:      orgID,
		accountID:  accountID,
		domainName: domainName,
		daoReg:     s.mockDaoRegistry.ToDaoRegistry(),
		pulpClient: &s.MockPulpClient,
		payload:    &payload,
		task:       &task,
		queue:      &s.Queue,
		ctx:        ctx,
		logger:     &log.Logger,
	}

	err := cps.Run()
	assert.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "publication not found")
}

func (s *CreatePartnerSnapshotSuite) TestCreatePartnerSnapshot_RepositoryCreationFails() {
	ctx := context.Background()
	orgID := "test-org-123"
	accountID := "test-account-456"
	domainName := "test-domain"

	publicationHref := "/pulp/api/v3/publications/rpm/rpm/pub-uuid/"
	versionHref := "/pulp/api/v3/repositories/rpm/rpm/repo-uuid/versions/1/"
	coprRepoHref := "/pulp/api/v3/repositories/rpm/rpm/copr-repo-uuid/"

	payload := payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   publicationHref,
		RepositoryName:    "test-partner-repo",
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "copr-project-123",
		CoprBuildID:       "copr-build-456",
	}

	task := models.TaskInfo{
		Id:        uuid.New(),
		OrgId:     orgID,
		AccountId: accountID,
	}

	// Mock domain lookup/create
	domainHref := "/pulp/api/v3/domains/" + domainName + "/"
	s.MockPulpClient.On("LookupOrCreateDomain", ctx, domainName).Return(domainHref, nil)

	// Mock publication lookup
	publication := zest.RpmRpmPublicationResponse{
		PulpHref:          &publicationHref,
		Repository:        &coprRepoHref,
		RepositoryVersion: &versionHref,
	}
	s.MockPulpClient.On("GetRpmPublication", ctx, publicationHref).Return(&publication, nil)

	// Mock repository config lookup - not found
	notFoundErr := &ce.DaoError{NotFound: true, Message: "Not found"}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprRepositoryHref", ctx, orgID, coprRepoHref).
		Return(api.RepositoryResponse{}, notFoundErr)

	// Mock repository config creation - FAILS
	createErr := fmt.Errorf("database error")
	s.mockDaoRegistry.RepositoryConfig.On("Create", ctx, mock.Anything).
		Return(api.RepositoryResponse{}, createErr)

	cps := CreatePartnerSnapshot{
		orgID:      orgID,
		accountID:  accountID,
		domainName: domainName,
		daoReg:     s.mockDaoRegistry.ToDaoRegistry(),
		pulpClient: &s.MockPulpClient,
		payload:    &payload,
		task:       &task,
		queue:      &s.Queue,
		ctx:        ctx,
		logger:     &log.Logger,
	}

	err := cps.Run()
	assert.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "failed to create repository config")
}

// TestCreatePartnerSnapshot_MatchesCatalogRepoByProjectChroot is the CUDA-style regression: a
// catalog-imported repository configuration, known only by (copr_project_id, copr_chroot) because
// no publication (and therefore no href) existed when it was imported, is found and reused --
// stamping the href onto it -- instead of creating a second, ad hoc repository configuration.
func (s *CreatePartnerSnapshotSuite) TestCreatePartnerSnapshot_MatchesCatalogRepoByProjectChroot() {
	ctx := context.Background()
	orgID := "test-org-123"
	accountID := "test-account-456"
	domainName := "test-domain"

	publicationHref := "/pulp/api/v3/publications/rpm/rpm/pub-uuid/"
	versionHref := "/pulp/api/v3/repositories/rpm/rpm/repo-uuid/versions/1/"
	coprRepoHref := "/pulp/api/v3/repositories/rpm/rpm/copr-repo-uuid/"

	payload := payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   publicationHref,
		RepositoryName:    "CUDA monorepo for RHEL 10 x86_64",
		RepositoryVersion: "10",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "@partner-repos-nvidia-rm/cuda-monorepo-rhel-10",
		CoprChroot:        "custom-1-x86_64",
		CoprBuildID:       "copr-build-456",
	}

	task := models.TaskInfo{Id: uuid.New(), OrgId: orgID, AccountId: accountID}

	domainHref := "/pulp/api/v3/domains/" + domainName + "/"
	s.MockPulpClient.On("LookupOrCreateDomain", ctx, domainName).Return(domainHref, nil)

	publication := zest.RpmRpmPublicationResponse{
		PulpHref:          &publicationHref,
		Repository:        &coprRepoHref,
		RepositoryVersion: &versionHref,
	}
	s.MockPulpClient.On("GetRpmPublication", ctx, publicationHref).Return(&publication, nil)

	// Not found by href -- no publication has pointed at this repo yet.
	notFoundErr := &ce.DaoError{NotFound: true, Message: "Not found"}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprRepositoryHref", ctx, orgID, coprRepoHref).
		Return(api.RepositoryResponse{}, notFoundErr)

	// Found by (project, chroot) -- the catalog-imported row.
	catalogRepoConfig := api.RepositoryResponse{
		UUID:           uuid.NewString(),
		RepositoryUUID: uuid.NewString(),
		OrgID:          orgID,
		Name:           payload.RepositoryName,
		Partner:        true,
	}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprProjectChroot", ctx, orgID, payload.CoprProjectID, payload.CoprChroot).
		Return(catalogRepoConfig, nil)

	// The href is stamped onto the catalog row; writing the same project+chroot back is a no-op
	// for the unique index.
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_UpdateCoprMetadata", ctx, catalogRepoConfig.UUID, payload.CoprProjectID, coprRepoHref, payload.CoprChroot).
		Return(nil)

	// Create/SetPartnerRepo must not be called: the catalog row already exists and is already partner.
	s.mockDaoRegistry.RepositoryConfig.AssertNotCalled(s.T(), "Create", mock.Anything, mock.Anything)
	s.mockDaoRegistry.RepositoryConfig.AssertNotCalled(s.T(), "SetPartnerRepo", mock.Anything, mock.Anything, mock.Anything)

	s.mockDaoRegistry.Snapshot.On("FetchSnapshotByVersionHref", ctx, catalogRepoConfig.UUID, versionHref).
		Return((*api.SnapshotResponse)(nil), nil)

	cps := CreatePartnerSnapshot{
		orgID:      orgID,
		accountID:  accountID,
		domainName: domainName,
		daoReg:     s.mockDaoRegistry.ToDaoRegistry(),
		pulpClient: &s.MockPulpClient,
		payload:    &payload,
		task:       &task,
		queue:      &s.Queue,
		ctx:        ctx,
		logger:     &log.Logger,
	}

	repoConfig, err := cps.findOrCreateRepoConfig(coprRepoHref)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), catalogRepoConfig.UUID, repoConfig.UUID)
	assert.True(s.T(), repoConfig.Partner)
}

// TestCreatePartnerSnapshot_CreateLosesRaceOnProjectChroot covers two concurrent builds for the
// same (project, chroot): the loser's Create succeeds (an ad hoc row), but stamping Copr metadata
// hits the unique index the winner already claimed, so the loser must re-fetch and reuse the
// winner's row instead of failing the task.
func (s *CreatePartnerSnapshotSuite) TestCreatePartnerSnapshot_CreateLosesRaceOnProjectChroot() {
	ctx := context.Background()
	orgID := "test-org-123"
	accountID := "test-account-456"

	coprRepoHref := "/pulp/api/v3/repositories/rpm/rpm/copr-repo-uuid/"
	payload := payloads.CreatePartnerSnapshotPayload{
		RepositoryName:    "test-partner-repo",
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "copr-project-123",
		CoprChroot:        "rhel-9-x86_64",
		CoprBuildID:       "copr-build-456",
	}

	notFoundErr := &ce.DaoError{NotFound: true, Message: "Not found"}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprRepositoryHref", ctx, orgID, coprRepoHref).
		Return(api.RepositoryResponse{}, notFoundErr)
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprProjectChroot", ctx, orgID, payload.CoprProjectID, payload.CoprChroot).
		Return(api.RepositoryResponse{}, notFoundErr).Once()

	adHocRepoConfig := api.RepositoryResponse{UUID: uuid.NewString(), RepositoryUUID: uuid.NewString()}
	s.mockDaoRegistry.RepositoryConfig.On("Create", ctx, mock.Anything).Return(adHocRepoConfig, nil)

	conflictErr := &ce.DaoError{AlreadyExists: true, Message: "already exists"}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_UpdateCoprMetadata", ctx, adHocRepoConfig.UUID, payload.CoprProjectID, coprRepoHref, payload.CoprChroot).
		Return(conflictErr)

	winnerRepoConfig := api.RepositoryResponse{UUID: uuid.NewString(), RepositoryUUID: uuid.NewString(), Partner: true}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprProjectChroot", ctx, orgID, payload.CoprProjectID, payload.CoprChroot).
		Return(winnerRepoConfig, nil).Once()

	cps := CreatePartnerSnapshot{
		orgID:     orgID,
		accountID: accountID,
		daoReg:    s.mockDaoRegistry.ToDaoRegistry(),
		payload:   &payload,
		ctx:       ctx,
		logger:    &log.Logger,
	}

	repoConfig, err := cps.findOrCreateRepoConfig(coprRepoHref)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), winnerRepoConfig.UUID, repoConfig.UUID)
	s.mockDaoRegistry.RepositoryConfig.AssertNotCalled(s.T(), "SetPartnerRepo", mock.Anything, mock.Anything, mock.Anything)
}

// TestCreatePartnerSnapshot_CreateMarksPartner covers the plain ad hoc create path (no catalog
// match at all): the new row must be marked partner=true, both in the DB and in the in-memory
// response the rest of Run() uses immediately afterward.
func (s *CreatePartnerSnapshotSuite) TestCreatePartnerSnapshot_CreateMarksPartner() {
	ctx := context.Background()
	orgID := "test-org-123"
	accountID := "test-account-456"

	coprRepoHref := "/pulp/api/v3/repositories/rpm/rpm/copr-repo-uuid/"
	payload := payloads.CreatePartnerSnapshotPayload{
		RepositoryName:    "test-partner-repo",
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "copr-project-123",
		CoprBuildID:       "copr-build-456",
	}

	notFoundErr := &ce.DaoError{NotFound: true, Message: "Not found"}
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigByCoprRepositoryHref", ctx, orgID, coprRepoHref).
		Return(api.RepositoryResponse{}, notFoundErr)

	newRepoConfig := api.RepositoryResponse{UUID: uuid.NewString(), RepositoryUUID: uuid.NewString()}
	s.mockDaoRegistry.RepositoryConfig.On("Create", ctx, mock.Anything).Return(newRepoConfig, nil)
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_UpdateCoprMetadata", ctx, newRepoConfig.UUID, payload.CoprProjectID, coprRepoHref, payload.CoprChroot).
		Return(nil)
	s.mockDaoRegistry.RepositoryConfig.On("SetPartnerRepo", ctx, newRepoConfig.UUID, true).Return(nil)

	cps := CreatePartnerSnapshot{
		orgID:     orgID,
		accountID: accountID,
		daoReg:    s.mockDaoRegistry.ToDaoRegistry(),
		payload:   &payload,
		ctx:       ctx,
		logger:    &log.Logger,
	}

	repoConfig, err := cps.findOrCreateRepoConfig(coprRepoHref)
	assert.NoError(s.T(), err)
	assert.True(s.T(), repoConfig.Partner)
}

func (s *CreatePartnerSnapshotSuite) TestResumableSnapshotInterface() {
	payload := payloads.CreatePartnerSnapshotPayload{
		PublicationHref: "/pulp/api/v3/publications/rpm/rpm/pub-uuid/",
	}

	task := models.TaskInfo{
		Id: uuid.New(),
	}

	mockQueue := queue.NewMockQueue(s.T())
	var q queue.Queue = mockQueue

	cps := CreatePartnerSnapshot{
		payload: &payload,
		task:    &task,
		queue:   &q,
	}

	// Test GetPublicationTaskHref - should always return nil for Copr repos
	assert.Nil(s.T(), cps.GetPublicationTaskHref())

	// Test SavePublicationTaskHref - should be no-op
	err := cps.SavePublicationTaskHref("some-href")
	assert.NoError(s.T(), err)

	// Test DistributionTaskHref
	distHref := "dist-task-href"
	mockQueue.On("UpdatePayload", &task, mock.Anything).Return(&task, nil)
	err = cps.SaveDistributionTaskHref(distHref)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), distHref, *cps.GetDistributionTaskHref())

	// Test SnapshotIdent
	ident := uuid.NewString()
	err = cps.SaveSnapshotIdent(ident)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), ident, *cps.GetSnapshotIdent())

	// Test SnapshotUUID
	snapUUID := uuid.NewString()
	err = cps.SaveSnapshotUUID(snapUUID)
	assert.NoError(s.T(), err)
	assert.Equal(s.T(), snapUUID, *cps.GetSnapshotUUID())
}
