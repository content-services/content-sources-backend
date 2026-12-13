package dao

import (
	"context"
	"encoding/json"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/candlepin_client"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/clients/roadmap_client"
	csdb "github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/tang/pkg/tangy"
	"github.com/content-services/yummy/pkg/yum"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type DaoRegistry struct {
	RepositoryConfig       RepositoryConfigDao
	Rpm                    RpmDao
	Repository             RepositoryDao
	Metrics                MetricsDao
	Snapshot               SnapshotDao
	TaskInfo               TaskInfoDao
	AdminTask              AdminTaskDao
	Domain                 DomainDao
	PackageGroup           PackageGroupDao
	ModuleStream           ModuleStreamDao
	Environment            EnvironmentDao
	Template               TemplateDao
	Uploads                UploadDao
	Memo                   MemoDao
	MavenPackages          MavenPackagesDao
	LightwellAdvisory      LightwellAdvisoryDao
	LightwellVulnerability LightwellVulnerabilityDao
	LightwellPackage       LightwellPackageDao
	ClearinghouseUpload    ClearinghouseUploadDao
	UserPreference         UserPreferenceDao
	CoverageReport         CoverageReportDao
}

func GetDaoRegistry(db *gorm.DB) *DaoRegistry {
	fsClient, err := feature_service_client.NewFeatureServiceClient()
	if err != nil {
		panic("error getting fsClient")
	}

	roadmapClient, err := roadmap_client.NewRoadmapClient()
	if err != nil {
		panic("error getting roadmapClient")
	}

	reg := DaoRegistry{
		RepositoryConfig: &repositoryConfigDaoImpl{
			db:         db,
			yumRepo:    &yum.Repository{},
			pulpClient: pulp_client.GetPulpClientWithDomain(""),
			fsClient:   fsClient,
		},
		Rpm: &rpmDaoImpl{
			db:            db,
			roadmapClient: roadmapClient,
			pulpClient:    pulp_client.GetPulpClientWithDomain(""),
		},
		ModuleStream: &moduleStreamsImpl{db: db},
		Repository:   repositoryDaoImpl{db: db},
		Metrics:      metricsDaoImpl{db: db},
		Snapshot: &snapshotDaoImpl{
			db:         db,
			pulpClient: pulp_client.GetPulpClientWithDomain(""),
		},
		TaskInfo:     taskInfoDaoImpl{db: db},
		AdminTask:    adminTaskInfoDaoImpl{db: db, pulpClient: pulp_client.GetGlobalPulpClient()},
		Domain:       domainDaoImpl{db: db, pulpClient: pulp_client.GetGlobalPulpClient(), cpClient: candlepin_client.NewCandlepinClient()},
		PackageGroup: packageGroupDaoImpl{db: db},
		Environment:  environmentDaoImpl{db: db},
		Template: templateDaoImpl{
			db:         db,
			pulpClient: pulp_client.GetPulpClientWithDomain(""),
		},
		Uploads:                uploadDaoImpl{db: db, pulpClient: pulp_client.GetPulpClientWithDomain("")},
		Memo:                   memoDaoImpl{db: db},
		MavenPackages:          mavenPackagesDaoImpl{db: db},
		LightwellAdvisory:      lightwellAdvisoryDaoImpl{db: db, querier: csdb.LightwellQueries},
		LightwellVulnerability: newLightwellVulnerabilityDao(csdb.LightwellQueries),
		LightwellPackage:       lightwellPackageDaoImpl{db: db, querier: csdb.LightwellQueries},
		ClearinghouseUpload:    newClearinghouseUploadDao(csdb.LightwellPool(), csdb.LightwellQueries),
		UserPreference:         userPreferenceDaoImpl{db: db},
		CoverageReport:         coverageReportDaoImpl{db: db},
	}
	return &reg
}

type RepositoryConfigDao interface {
	Create(ctx context.Context, newRepo api.RepositoryRequest) (api.RepositoryResponse, error)
	BulkCreate(ctx context.Context, newRepositories []api.RepositoryRequest) ([]api.RepositoryResponse, []error)
	Update(ctx context.Context, orgID, uuid string, repoParams api.RepositoryUpdateRequest) (bool, error)
	Fetch(ctx context.Context, orgID string, uuid string) (api.RepositoryResponse, error)
	InternalOnly_ListReposToSnapshot(ctx context.Context, filter *ListRepoFilter) ([]models.RepositoryConfiguration, error)
	ListReposWithOutdatedSnapshots(ctx context.Context, olderThanDays int) ([]models.RepositoryConfiguration, error)
	List(ctx context.Context, orgID string, paginationData api.PaginationData, filterData api.FilterData) (api.RepositoryCollectionResponse, int64, error)
	Delete(ctx context.Context, orgID string, uuid string) error
	SoftDelete(ctx context.Context, orgID string, uuid string) error
	BulkDelete(ctx context.Context, orgID string, uuids []string) []error
	SavePublicRepos(ctx context.Context, urls []string) error
	ValidateParameters(ctx context.Context, orgId string, params api.RepositoryValidationRequest, excludedUUIDS []string) (api.RepositoryValidationResponse, error)
	FetchByRepoUuid(ctx context.Context, orgID string, repoUuid string) (api.RepositoryResponse, error)
	FetchRepoUUIDsByURLs(ctx context.Context, orgID string, repoURLs []string) ([]string, error)
	InternalOnly_FetchRepoConfigsForRepoUUID(ctx context.Context, uuid string) []api.RepositoryResponse
	UpdateLastSnapshotTask(ctx context.Context, taskUUID string, orgID string, repoUUID string) error
	UpdateLastSnapshot(ctx context.Context, orgID string, repoConfigUUID string, snapUUID string) error
	InternalOnly_RefreshPredefinedSnapshotRepo(ctx context.Context, request api.RepositoryRequest, label string, featureName string) (*api.RepositoryResponse, error)
	InternalOnly_RefreshLightwellRepo(ctx context.Context, orgID string, name string, securityLevel string, contentType string, publishedDistURL string, basePath string, featureName string) (*api.RepositoryResponse, error)
	InternalOnly_IncrementFailedSnapshotCount(ctx context.Context, rcUuid string) error
	InternalOnly_ResetFailedSnapshotCount(ctx context.Context, rcUuid string) error
	FetchWithoutOrgID(ctx context.Context, uuid string, includeSoftDel bool) (api.RepositoryResponse, error)
	BulkExport(ctx context.Context, orgID string, reposToExport api.RepositoryExportRequest) ([]api.RepositoryExportResponse, error)
	BulkImport(ctx context.Context, reposToImport []api.RepositoryRequest) ([]api.RepositoryImportResponse, []error)
	InternalOnly_FetchRepoConfigsForTemplate(ctx context.Context, template models.Template) ([]models.RepositoryConfiguration, error)
	InternalOnly_FetchRepoConfigForOrg(ctx context.Context, orgID string) ([]api.RepositoryResponse, error)
	SetPartnerRepo(ctx context.Context, repoConfigUUID string, partner bool) error
	InternalOnly_FetchRepoConfigByName(ctx context.Context, orgID string, name string) (api.RepositoryResponse, error)
	InternalOnly_FetchRepoConfigByCoprRepositoryHref(ctx context.Context, orgID string, coprRepoHref string) (api.RepositoryResponse, error)
	InternalOnly_ListLightwellReposToImport(ctx context.Context, filter LightwellRepoImportFilter) ([]LightwellRepoToImport, error)
	InternalOnly_UpdateLastImportRepositoryVersion(ctx context.Context, repoConfigUUID string, versionHref string, forceRequest string) error
	InternalOnly_UpdateCoprMetadata(ctx context.Context, repoConfigUUID string, coprProjectID string, coprRepositoryHref string) error
}

// LightwellRepoImportFilter selects Lightwell repositories for an import or a force request.
// Empty Ecosystems means maven, python, and npm. Empty Name means every repository name.
type LightwellRepoImportFilter struct {
	Ecosystems []string
	Name       string
}

type LightwellRepoToImport struct {
	RepoConfigUUID              string `gorm:"column:repo_config_uuid"`
	OrgID                       string `gorm:"column:org_id"`
	Name                        string `gorm:"column:name"`
	ContentType                 string `gorm:"column:content_type"`
	BasePath                    string `gorm:"column:base_path"`
	LastImportRepositoryVersion string `gorm:"column:last_import_repository_version"`
	PackageImportForcedAt       string `gorm:"column:package_import_forced_at"`
	RepositoryUUID              string `gorm:"column:repository_uuid"`
	PackageCount                int    `gorm:"column:package_count"`
	BuildCount                  int    `gorm:"column:build_count"`
	VersionCount                int    `gorm:"column:version_count"`
}

type ModuleStreamDao interface {
	SearchRepositoryModuleStreams(ctx context.Context, orgID string, request api.SearchModuleStreamsRequest) ([]api.SearchModuleStreams, error)
	SearchSnapshotModuleStreams(ctx context.Context, orgID string, request api.SearchSnapshotModuleStreamsRequest) ([]api.SearchModuleStreams, error)
	InsertForRepository(ctx context.Context, repoUuid string, pkgGroups []yum.ModuleMD) (int64, error)
	OrphanCleanup(ctx context.Context) error
}

type RpmDao interface {
	List(ctx context.Context, orgID string, uuidRepo string, limit int, offset int, search string, sortBy string) (api.RepositoryRpmCollectionResponse, int64, error)
	Search(ctx context.Context, orgID string, request api.ContentUnitSearchRequest) ([]api.SearchRpmResponse, error)
	SearchSnapshotRpms(ctx context.Context, orgId string, request api.SnapshotSearchRpmRequest) ([]api.SearchRpmResponse, error)
	ListSnapshotRpms(ctx context.Context, orgId string, snapshotUUIDs []string, search string, pageOpts api.PaginationData) ([]api.SnapshotRpm, int, error)
	ListSnapshotErrata(ctx context.Context, orgId string, snapshotUUIDs []string, filters tangy.ErrataListFilters, pageOpts api.PaginationData) ([]api.SnapshotErrata, int, error)
	InsertForRepository(ctx context.Context, repoUuid string, pkgs []yum.Package) (int64, error)
	OrphanCleanup(ctx context.Context) error
	ListTemplateRpms(ctx context.Context, orgId string, templateUUID string, search string, pageOpts api.PaginationData) ([]api.SnapshotRpm, int, error)
	ListTemplateErrata(ctx context.Context, orgId string, templateUUID string, filters tangy.ErrataListFilters, pageOpts api.PaginationData) ([]api.SnapshotErrata, int, error)
	FetchForRepository(ctx context.Context, orgID string, repositoryConfigUUID string, rpmUUIDs []string) ([]models.Rpm, error)
	FetchTemplateErrataIDs(ctx context.Context, orgId string, templateUUID string) ([]string, error)
}

type RepositoryDao interface {
	FetchForUrl(ctx context.Context, url string, origin *string) (Repository, error)
	ListForIntrospection(ctx context.Context, urls *[]string, force bool) ([]Repository, error)
	ListPublic(ctx context.Context, paginationData api.PaginationData, _ api.FilterData) (api.PublicRepositoryCollectionResponse, int64, error)
	Update(ctx context.Context, repo RepositoryUpdate) error
	FetchRepositoryRPMCount(ctx context.Context, repoUUID string) (int, error)
	OrphanCleanup(ctx context.Context) error
	MarkAsNotPublic(ctx context.Context, url string) error
	InternalOnly_UpdateCounts(ctx context.Context, repoUUID string, packageCount int, buildCount int, versionCount int) error
}

type SnapshotDao interface {
	Create(ctx context.Context, snap *models.Snapshot) error
	List(ctx context.Context, orgID string, repoConfigUuid string, paginationData api.PaginationData, filterData api.FilterData) (api.SnapshotCollectionResponse, int64, error)
	ListByTemplate(ctx context.Context, orgID string, template api.TemplateResponse, repositorySearch string, paginationData api.PaginationData) (api.SnapshotCollectionResponse, int64, error)
	FetchForRepoConfigUUID(ctx context.Context, repoConfigUUID string, inclSoftDel bool) ([]models.Snapshot, error)
	FetchModel(ctx context.Context, uuid string, includeSoftDel bool) (models.Snapshot, error)
	UpdatePublishedStatus(ctx context.Context, orgID string, published bool, repoConfigUUID, snapshotUUID string) (api.SnapshotResponse, error)
	SoftDelete(ctx context.Context, snapUUID string) error
	Delete(ctx context.Context, snapUUID string) error
	BulkDelete(ctx context.Context, uuids []string) []error
	ClearDeletedAt(ctx context.Context, snapUUID string) error
	FetchLatestSnapshot(ctx context.Context, repoConfigUUID string) (api.SnapshotResponse, error)
	FetchLatestSnapshotModel(ctx context.Context, repoConfigUUID string) (models.Snapshot, error)
	FetchLatestPublishedSnapshotModel(ctx context.Context, repoConfigUUID string) (models.Snapshot, error)
	HasPublishedSnapshot(ctx context.Context, repoConfigUUID string) (bool, error)
	// FetchLatestSnapshotForDistribution returns the snapshot that should back Pulp "{repo}/latest"
	// (newest published for partner repos; newest overall otherwise).
	FetchLatestSnapshotForDistribution(ctx context.Context, repoConfigUUID string) (models.Snapshot, error)
	FetchSnapshotsByDateAndRepository(ctx context.Context, orgID string, request api.ListSnapshotByDateRequest) (api.ListSnapshotByDateResponse, error)
	FetchSnapshotByVersionHref(ctx context.Context, repoConfigUUID string, versionHref string) (*api.SnapshotResponse, error)
	GetRepositoryConfigurationFile(ctx context.Context, orgID, snapshotUUID string, isLatest bool) (string, error)
	Fetch(ctx context.Context, orgID string, uuid string) (api.SnapshotResponse, error)
	FetchSnapshotsModelByDateAndRepository(ctx context.Context, orgID string, request api.ListSnapshotByDateRequest) ([]models.Snapshot, error)
	SetDetectedOSVersion(ctx context.Context, uuid string) (string, error)
	UpdateLastPublishTaskUUID(ctx context.Context, snapshotUUID string, taskUUID string) error
	InternalOnly_UpdateCoprBuildID(ctx context.Context, snapshotUUID string, coprBuildID string) error
}

type MetricsDao interface {
	RepositoriesCount(ctx context.Context) int
	RepositoryConfigsCount(ctx context.Context) int
	RepositoriesIntrospectionCount(ctx context.Context, hours int, public bool) IntrospectionCount
	PublicRepositoriesFailedIntrospectionCount(ctx context.Context) int
	OrganizationTotal(ctx context.Context) int64
	PendingTasksAverageLatency(ctx context.Context) float64
	PendingTasksCount(ctx context.Context) int64
	PendingTasksOldestTask(ctx context.Context) float64
	RHReposSnapshotNotCompletedInLast36HoursCount(ctx context.Context) int64
	TaskPendingTimeAverageByType(ctx context.Context) []TaskTypePendingTimeAverage
	TemplatesUseLatestCount(ctx context.Context) int
	TemplatesUseDateCount(ctx context.Context) int
	TemplatesUpdatedInLast24HoursCount(ctx context.Context) int
	TemplatesAgeAverage(ctx context.Context) float64
}

type TaskInfoDao interface {
	Fetch(ctx context.Context, OrgID string, id string) (api.TaskInfoResponse, error)
	List(ctx context.Context, OrgID string, pageData api.PaginationData, filterData api.TaskInfoFilterData) (api.TaskInfoCollectionResponse, int64, error)
	FetchActiveTasks(ctx context.Context, orgID string, objectUUID string, taskTypes ...string) ([]string, error)
	Cleanup(ctx context.Context) error
}

type AdminTaskDao interface {
	Fetch(ctx context.Context, id string) (api.AdminTaskInfoResponse, error)
	List(ctx context.Context, pageData api.PaginationData, filterData api.AdminTaskFilterData) (api.AdminTaskInfoCollectionResponse, int64, error)
}

type DomainDao interface {
	FetchOrCreateDomain(ctx context.Context, orgId string) (string, error)
	Fetch(ctx context.Context, orgId string) (string, error)
	List(ctx context.Context) ([]models.Domain, error)
	Delete(ctx context.Context, orgId string, domainName string) error
}

type PackageGroupDao interface {
	List(ctx context.Context, orgID string, uuidRepo string, limit int, offset int, search string, sortBy string) (api.RepositoryPackageGroupCollectionResponse, int64, error)
	Search(ctx context.Context, orgID string, request api.ContentUnitSearchRequest) ([]api.SearchPackageGroupResponse, error)
	InsertForRepository(ctx context.Context, repoUuid string, pkgGroups []yum.PackageGroup) (int64, error)
	OrphanCleanup(ctx context.Context) error
	SearchSnapshotPackageGroups(ctx context.Context, orgId string, request api.SnapshotSearchRpmRequest) ([]api.SearchPackageGroupResponse, error)
}

type EnvironmentDao interface {
	List(ctx context.Context, orgID string, uuidRepo string, limit int, offset int, search string, sortBy string) (api.RepositoryEnvironmentCollectionResponse, int64, error)
	Search(ctx context.Context, orgID string, request api.ContentUnitSearchRequest) ([]api.SearchEnvironmentResponse, error)
	InsertForRepository(ctx context.Context, repoUuid string, environments []yum.Environment) (int64, error)
	OrphanCleanup(ctx context.Context) error
	SearchSnapshotEnvironments(ctx context.Context, orgId string, request api.SnapshotSearchRpmRequest) ([]api.SearchEnvironmentResponse, error)
}

type TemplateDao interface {
	Create(ctx context.Context, templateRequest api.TemplateRequest) (api.TemplateResponse, error)
	Fetch(ctx context.Context, orgID string, uuid string, includeSoftDel bool) (api.TemplateResponse, error)
	InternalOnlyFetchByName(ctx context.Context, name string) (models.Template, error)
	List(ctx context.Context, orgID string, includeSoftDel bool, paginationData api.PaginationData, filterData api.TemplateFilterData) (api.TemplateCollectionResponse, int64, error)
	SoftDelete(ctx context.Context, orgID string, uuid string) error
	Delete(ctx context.Context, orgID string, uuid string) error
	ClearDeletedAt(ctx context.Context, orgID string, uuid string) error
	Update(ctx context.Context, orgID string, uuid string, templParams api.TemplateUpdateRequest) (api.TemplateResponse, error)
	GetRepoChanges(ctx context.Context, templateUUID string, newRepoConfigUUIDs []string) ([]string, []string, []string, []string, error)
	GetDistributionHref(ctx context.Context, templateUUID string, repoConfigUUID string) (*string, error)
	UpdateDistributionHrefs(ctx context.Context, templateUUID string, repoUUIDs []string, snapshots []models.Snapshot, repoDistributionMap map[string]string) error
	DeleteTemplateRepoConfigs(ctx context.Context, templateUUID string, keepRepoConfigUUIDs []string) error
	UpdateLastUpdateTask(ctx context.Context, taskUUID string, orgID string, templateUUID string) error
	UpdateLastError(ctx context.Context, orgID string, templateUUID string, lastUpdateSnapshotError string) error
	SetEnvironmentCreated(ctx context.Context, templateUUID string) error
	UpdateSnapshots(ctx context.Context, templateUUID string, repoUUIDs []string, snapshots []models.Snapshot) error
	DeleteTemplateSnapshot(ctx context.Context, snapshotUUID string) error
	GetRepositoryConfigurationFile(ctx context.Context, orgID string, templateUUID string) (string, error)
	InternalOnlyGetTemplatesForRepoConfig(ctx context.Context, repoUUID string, useLatestOnly bool) ([]api.TemplateResponse, error)
	InternalOnlyGetTemplatesForSnapshots(ctx context.Context, snapUUIDs []string) ([]api.TemplateResponse, error)
}

type UploadDao interface {
	StoreFileUpload(ctx context.Context, orgID string, uploadUUID string, sha256 string, chunkSize int64, uploadSize int64) error
	StoreChunkUpload(ctx context.Context, orgID string, uploadUUID string, sha256 string) error
	GetExistingUploadIDAndCompletedChunks(ctx context.Context, orgID string, sha256 string, chunkSize int64, uploadSize int64) (string, []string, error)
	DeleteUpload(ctx context.Context, uploadUUID string) error
	ListUploadsForCleanup(ctx context.Context) ([]models.Upload, error)
}

type MemoDao interface {
	Read(ctx context.Context, key string) (*models.Memo, error)
	Write(ctx context.Context, key string, memo json.RawMessage) (*models.Memo, error)
	GetLastSuccessfulPulpLogDate(ctx context.Context) (time.Time, error)
	SaveLastSuccessfulPulpLogDate(ctx context.Context, date time.Time) error
}

type MavenPackagesDao interface {
	Create(ctx context.Context, mavenPackage *models.MavenPackage) error
	Fetch(ctx context.Context, groupID, name string) (*models.MavenPackage, error)
}

type LightwellAdvisoryDao interface {
	SyncForRepository(ctx context.Context, repoConfigUUID string, repoName string, advisories []LightwellAdvisoryInput) error
	ListByRepository(ctx context.Context, repoConfigUUID string) ([]LightwellAdvisoryInput, error)
	List(ctx context.Context, offset int, limit int) ([]LightwellAdvisoryInput, int64, error)
	ListUnnotifiedAdvisories(ctx context.Context, repoConfigUUID string, orgID string) ([]LightwellNotificationData, error)
	MarkAsNotified(ctx context.Context, repoConfigUUID string, orgID string, data []LightwellNotificationData) error
	ListAdvisories(ctx context.Context, opts ListLightwellAdvisoriesOptions) ([]api.LightwellAdvisoryResponse, int64, error)
	ListAdvisoriesByCveID(ctx context.Context, cveID string) ([]LightwellAdvisoryCveMatch, error)
	CountAdvisoriesByRepo(ctx context.Context, repoConfigUUID uuid.UUID) (int64, error)
	ListRemediatedAdvisories(ctx context.Context, orgID string, filter RemediatedAdvisoryFilter) ([]RemediatedAdvisory, error)
}

type LightwellVulnerabilityDao interface {
	ListBeaconPackages(ctx context.Context, opts ListLightwellVulnerabilitiesOptions, allAddressed bool) (api.LightwellBeaconPackageCollection, int64, error)
	ListBeaconPackageVulnerabilities(ctx context.Context, opts ListLightwellVulnerabilitiesOptions, key BeaconPackageKey) (api.LightwellBeaconPackageVulnerabilityCollection, int64, error)
	ListCustomerIds(ctx context.Context) ([]string, error)
	ListLtwlsuptTicketIds(ctx context.Context, customerID string) ([]string, error)
	List(ctx context.Context, opts ListLightwellVulnerabilitiesOptions) ([]api.LightwellVulnerabilityResponse, LightwellVulnerabilityAggregates, []LightwellVulnerabilityStageCount, int64, error)
	GlobalStatistics(ctx context.Context, customerID string) (api.LightwellBeaconGlobalStatisticsResponse, error)
	Save(ctx context.Context, input LightwellVulnerabilityInput) (LightwellVulnerabilitySaveOutcome, error)
	DeleteByKey(ctx context.Context, vulnerabilityKey string) (bool, error)
	RecordSuccessfulSync(ctx context.Context, at time.Time) error
	LastProcessedAt(ctx context.Context) (*time.Time, error)
}

type LightwellPackageDao interface {
	ListRemediations(ctx context.Context, opts ListLightwellRemediationsOptions) ([]api.LightwellRemediationResponse, int64, error)
	ListPackages(ctx context.Context, opts ListLightwellPackagesOptions) ([]LightwellPackageRow, int64, error)
	ListRepositoryPackages(ctx context.Context, repoConfigUUID string, search string, sortField string, sortDir string, limit int, offset int) (api.PackageResponse, error)
	ListPackageVersions(ctx context.Context, opts ListLightwellPackageVersionsOptions) ([]LightwellPackageVersionRow, int64, error)
	GetPythonPackageDetail(ctx context.Context, repoConfigUUID string, name string, version string) (api.PythonPackageDetailResponse, error)
	ListPythonPackageVersions(ctx context.Context, repoConfigUUID string, name string) (api.PythonPackageVersionsResponse, error)
	ListMavenPackageVersions(ctx context.Context, repoConfigUUID string, group string, name string) (api.MavenPackageVersionsResponse, error)
	GetMavenPackageDetail(ctx context.Context, repoConfigUUID string, group string, name string, version string) (api.MavenPackageDetailResponse, error)
	ListNpmPackageVersions(ctx context.Context, repoConfigUUID string, scope string, name string) (api.NpmPackageVersionsResponse, error)
	GetNpmPackageDetail(ctx context.Context, repoConfigUUID string, scope string, name string, version string) (api.NpmPackageDetailResponse, error)
	SyncPackagesForRepository(ctx context.Context, repoConfigUUID string, pkgs []LightwellPackageInput) error
	ApplyPackageChangesForRepository(ctx context.Context, repoConfigUUID string, upserts []LightwellPackageInput, removals []LightwellPackageVersionKey) error
	InternalOnlyListLensCatalog(ctx context.Context) ([]LensCatalogPackageRow, error)
	InternalOnlyListStoredPackageVersions(ctx context.Context, repoConfigUUID string, group string, name string) ([]string, error)
	InternalOnlyCountStoredContent(ctx context.Context, repoConfigUUID string) (packageCount int, buildCount int, versionCount int, err error)
}

type ClearinghouseUploadDao interface {
	Create(ctx context.Context, params CreateClearinghouseUploadParams) (ClearinghouseUpload, error)
	CreateWithFiles(ctx context.Context, upload CreateClearinghouseUploadParams, files []CreateClearinghouseUploadFileParams, afterCommit func([]ClearinghouseUploadFile) error) (ClearinghouseUpload, []ClearinghouseUploadFile, error)
	Get(ctx context.Context, uploadID uuid.UUID) (ClearinghouseUpload, error)
	Delete(ctx context.Context, uploadID uuid.UUID) error
	List(ctx context.Context, params ListClearinghouseUploadsParams) ([]ClearinghouseUpload, error)
	Count(ctx context.Context, params ListClearinghouseUploadsParams) (int64, error)
	CreateFile(ctx context.Context, params CreateClearinghouseUploadFileParams) (ClearinghouseUploadFile, error)
	CreateFiles(ctx context.Context, params []CreateClearinghouseUploadFileParams, afterCommit func([]ClearinghouseUploadFile) error) ([]ClearinghouseUploadFile, error)
	DeleteFile(ctx context.Context, fileID uuid.UUID) error
	ListFiles(ctx context.Context, uploadID uuid.UUID) ([]ClearinghouseUploadFile, error)
	ListFilesByUploads(ctx context.Context, uploadIDs []uuid.UUID) ([]ClearinghouseUploadFile, error)
	GetFileByName(ctx context.Context, uploadID uuid.UUID, filename string) (ClearinghouseUploadFile, error)
	Submit(ctx context.Context, uploadID uuid.UUID, username string) (ClearinghouseUpload, error)
	Process(ctx context.Context, uploadID uuid.UUID, username string) (ClearinghouseUpload, error)
	DeleteIfUploading(ctx context.Context, uploadID uuid.UUID, afterCommit func([]ClearinghouseUploadFile) error) error
	DeleteFileIfUploading(ctx context.Context, uploadID uuid.UUID, filename string, afterCommit func(ClearinghouseUploadFile) error) error
	ListPackages(ctx context.Context, uploadID uuid.UUID, params ListClearinghouseUploadPackagesParams) ([]ClearinghouseUploadPackage, int64, error)
	MarkStale(ctx context.Context, cutoff time.Time) (int64, error)
	ListForPurge(ctx context.Context, cutoffs ClearinghousePurgeCutoffs) ([]ClearinghouseUpload, error)
	Purge(ctx context.Context, uploadID uuid.UUID, deleteObjects func([]ClearinghouseUploadFile) error) error
}

type UserPreferenceDao interface {
	List(ctx context.Context, orgID string, userID string) (api.UserPreferencesResponse, error)
	Set(ctx context.Context, orgID string, userID string, label string, value string) (api.UserPreferenceResponse, error)
	ListDistinctOrgsByPreference(ctx context.Context, label string, value string) ([]string, error)
}

type CoverageReportDao interface {
	Create(ctx context.Context, report CreateCoverageReportParams, upload CreateCoverageUploadParams) (api.CoverageReportResponse, error)
	Fetch(ctx context.Context, orgID string, uuid string, createdBy string, isOrgAdmin bool) (api.CoverageReportResponse, error)
	List(ctx context.Context, orgID string, createdBy string, isOrgAdmin bool, pageData api.PaginationData) (api.CoverageReportCollectionResponse, int64, error)
	ListSessions(ctx context.Context, orgID string, createdBy string, isOrgAdmin bool, pageData api.PaginationData, filter api.ListCoverageReportSessionsRequest) (api.CoverageReportSessionCollectionResponse, int64, error)
	UpdateSession(ctx context.Context, orgID, createdBy string, isOrgAdmin bool, sessionUUID string, params api.UpdateCoverageReportSessionRequest) error
	Delete(ctx context.Context, orgID string, createdBy string, isOrgAdmin bool, uuid string) error
	ListPackages(ctx context.Context, orgID string, reportUUID string, createdBy string, isOrgAdmin bool, pageData api.PaginationData, filterData api.ListCoverageReportPackagesRequest) (api.CoverageReportPackageCollectionResponse, int64, error)
	ListDemandSignals(ctx context.Context, pageData api.PaginationData, filterData api.AdminDemandSignalFilterData) (api.AdminDemandSignalCollectionResponse, int64, error)
	InternalOnlyFetchCoverageUpload(ctx context.Context, uploadUUID string) (models.CoverageUpload, error)
	SetAnalysisTaskUUID(ctx context.Context, reportUUID string, taskUUID string) error
	UpdateCoverageReportStatus(ctx context.Context, reportUUID string, status string, errMsg *string) error
	SaveCoverageAnalysis(ctx context.Context, reportUUID string, params SaveCoverageAnalysisParams) error
	InternalOnlyFetchAnalysisInput(ctx context.Context, sessionUUID string) (AnalysisInput, error)
	SaveAnalysisResult(ctx context.Context, sessionUUID, previousReportUUID, taskUUID string, changed bool, params SaveCoverageAnalysisParams) (string, error)
}
