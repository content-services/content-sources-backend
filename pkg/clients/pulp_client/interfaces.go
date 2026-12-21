package pulp_client

import (
	"context"
	"os"
	"time"

	zest "github.com/content-services/zest/release/v2026"
)

type PulpGlobalClient interface {
	// Domains
	LookupOrCreateDomain(ctx context.Context, name string) (string, error)
	LookupDomain(ctx context.Context, name string) (string, error)
	UpdateDomainIfNeeded(ctx context.Context, name string) error
	SetDomainLabel(ctx context.Context, pulpHref string, key, value string) error

	// Tasks
	GetTask(ctx context.Context, taskHref string) (zest.TaskResponse, error)
	PollTask(ctx context.Context, taskHref string) (*zest.TaskResponse, error)
	CancelTask(ctx context.Context, taskHref string) (zest.TaskResponse, error)
	GetContentPath() (string, error)

	// Livez
	Livez(ctx context.Context) error
}

type PulpClient interface {
	// Artifacts
	LookupArtifact(ctx context.Context, sha256sum string) (*string, error)

	// Remotes
	CreateRpmRemote(ctx context.Context, name string, url string, clientCert *string, clientKey *string, caCert *string) (*zest.RpmRpmRemoteResponse, error)
	UpdateRpmRemote(ctx context.Context, pulpHref string, url string, clientCert *string, clientKey *string, caCert *string) (string, error)
	GetRpmRemoteByName(ctx context.Context, name string) (*zest.RpmRpmRemoteResponse, error)
	GetRpmRemoteList(ctx context.Context) ([]zest.RpmRpmRemoteResponse, error)
	DeleteRpmRemote(ctx context.Context, pulpHref string) (string, error)

	// Content Guards
	ListCompositeContentGuards(ctx context.Context) ([]zest.CompositeContentGuardResponse, error)
	FetchCompositeContentGuard(ctx context.Context, name string) (*zest.CompositeContentGuardResponse, error)
	FetchHeaderContentGuard(ctx context.Context, name string) (*zest.HeaderContentGuardResponse, error)
	UpdateCompositeGuardChildren(ctx context.Context, href string, guardHrefs []string) (string, error)
	CreateOrUpdateImageBuilderGuard(ctx context.Context) (string, error)
	CreateOrUpdateGuardsForOrg(ctx context.Context, orgId string) (string, error)
	CreateOrUpdateFeatureGuard(ctx context.Context, featureName string) (string, error)
	CreateOrUpdateGuardsForRhelRepo(ctx context.Context, featureName string) (string, error)

	// Tasks
	GetTask(ctx context.Context, taskHref string) (zest.TaskResponse, error)
	PollTask(ctx context.Context, taskHref string) (*zest.TaskResponse, error)
	CancelTask(ctx context.Context, taskHref string) (zest.TaskResponse, error)
	GetContentPath() (string, error)

	// Package
	SearchVersionPackageNames(ctx context.Context, versionHrefs []string, search string, limit int) ([]zest.ContentViewPackageNameResponse, error)
	UploadPackage(ctx context.Context, artifactHref *string, uploadHref *string) (*string, error)
	LookupPackage(ctx context.Context, sha256sum string) (*string, error)
	ListContentSearchPackages(ctx context.Context, versionHrefs []string, search string, offset, limit int) ([]zest.ContentViewPackageResponse, int, error)
	ListVersionAllPackages(ctx context.Context, versionHref string) (pkgs []zest.RpmPackageResponse, err error)
	ListVersionPackagesWithFilters(ctx context.Context, versionHref string, offset, limit int32, search string, ordering []string) (pkgs []zest.RpmPackageResponse, total int, err error)

	// Rpm Repository
	CreateRpmRepository(ctx context.Context, uuid string, rpmRemotePulpRef *string) (*zest.RpmRpmRepositoryResponse, error)
	GetRpmRepositoryByName(ctx context.Context, name string) (*zest.RpmRpmRepositoryResponse, error)
	GetRpmRepositoryByRemote(ctx context.Context, pulpHref string) (*zest.RpmRpmRepositoryResponse, error)
	SyncRpmRepository(ctx context.Context, rpmRpmRepositoryHref string, remoteHref *string) (string, error)
	DeleteRpmRepository(ctx context.Context, rpmRepositoryHref string) (string, error)

	// Rpm Repository Version
	GetRpmRepositoryVersion(ctx context.Context, href string) (*zest.RepositoryVersionResponse, error)
	DeleteRpmRepositoryVersion(ctx context.Context, href string) (*string, error)
	RepairRpmRepositoryVersion(ctx context.Context, href string) (string, error)
	ModifyRpmRepositoryContent(ctx context.Context, repoHref string, contentHrefsToAdd []string, contentHrefsToRemove []string) (string, error)

	// RpmPublication
	CreateRpmPublication(ctx context.Context, versionHref string) (*string, error)
	GetRpmPublication(ctx context.Context, publicationHref string) (*zest.RpmRpmPublicationResponse, error)
	FindRpmPublicationByVersion(ctx context.Context, versionHref string) (*zest.RpmRpmPublicationResponse, error)

	// Distribution
	CreateRpmDistribution(ctx context.Context, publicationHref string, name string, basePath string, contentGuardHref *string) (*string, error)
	FindDistributionByPath(ctx context.Context, path string) (*zest.RpmRpmDistributionResponse, error)
	DeleteRpmDistribution(ctx context.Context, rpmDistributionHref string) (*string, error)
	UpdateRpmDistribution(ctx context.Context, rpmDistributionHref string, rpmPublicationHref string, distributionName string, basePath string, contentGuardHref *string) (string, error)
	ListDistributions(ctx context.Context) (*[]zest.RpmRpmDistributionResponse, error)
	FindGenericDistributionByBasePath(ctx context.Context, basePath string) (*zest.DistributionResponse, error)

	// Domains
	LookupOrCreateDomain(ctx context.Context, name string) (string, error)
	LookupDomain(ctx context.Context, name string) (string, error)
	UpdateDomainIfNeeded(ctx context.Context, name string) error
	SetDomainLabel(ctx context.Context, pulpHref string, key, value string) error

	// Status
	Status(ctx context.Context) (*zest.StatusResponse, error)

	// Livez
	Livez(ctx context.Context) error

	// Orphans
	OrphanCleanup(ctx context.Context) (string, error)

	// Chainable
	WithDomain(domainName string) PulpClient
	GetDomain() string

	// Uploads
	CreateUpload(ctx context.Context, size int64) (*zest.UploadResponse, int, error)
	UploadChunk(ctx context.Context, uploadHref string, contentRange string, file *os.File, sha256 string) (*zest.UploadResponse, int, error)
	FinishUpload(ctx context.Context, uploadHref string, sha256 string) (*zest.AsyncOperationResponse, int, error)
	DeleteUpload(ctx context.Context, uploadHref string) (int, error)

	// Generic Repository
	FindGenericRepositoryByName(ctx context.Context, name string) (*zest.RepositoryResponse, error)
	ResolveRepositoryFromBasePath(ctx context.Context, basePath string) (*string, error)
	GetLatestVersionHref(ctx context.Context, repoHref string) (*string, error)

	// Maven catalog (MavenPackage units, not artifacts)
	ListMavenPackages(ctx context.Context, repoHref string, search string, limit, offset int) (zest.PaginatedMavenRepositoryPackageListResponse, error)
	ListMavenFlatPackages(ctx context.Context, repoHref string) (zest.PaginatedMavenRepositoryFlatPackageResponseList, error)
	GetMavenRepositoryMetrics(ctx context.Context, repoHref string) (zest.MavenRepositoryMetricsResponse, error)
	GetMavenNewestPackageLastUpdated(ctx context.Context, repoHref string) (time.Time, bool, error)
	ListMavenPackageContent(ctx context.Context, repoHref, groupId, artifactId, baseVersion string) ([]zest.MavenMavenPackageResponse, error)
	ListMavenPackageFiles(ctx context.Context, basePath, group, name, version string) ([]MavenPackageFile, error)

	// npm inventory (caller supplies an authorized distribution base path)
	ListNpmPackageFiles(ctx context.Context, basePath, scope, name, version string) ([]NpmPackageFile, error)

	// Python content (one unit per distribution file)
	ListPythonPackageContent(ctx context.Context, filters PythonPackageContentFilters, each func([]zest.PythonPythonPackageContentResponse) error) error

	// Python distribution inventory (caller supplies an authorized base path and normalized name)
	ListPythonPackageFiles(ctx context.Context, basePath, name, version string) ([]zest.PythonPythonPackageContentResponse, error)
}
