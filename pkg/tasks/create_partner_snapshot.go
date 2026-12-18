package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/db"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/content-services/yummy/pkg/yum"
	"github.com/rs/zerolog"
)

func CreatePartnerSnapshotHandler(ctx context.Context, task *models.TaskInfo, queue *queue.Queue) error {
	opts := payloads.CreatePartnerSnapshotPayload{}
	if err := json.Unmarshal(task.Payload, &opts); err != nil {
		return fmt.Errorf("payload incorrect type for CreatePartnerSnapshot")
	}

	logger := LogForTask(task.Id.String(), task.Typename, task.RequestID)
	daoReg := dao.GetDaoRegistry(db.DB)
	// Resolve through the DAO so the org's domain mapping is persisted and matches what other tasks use
	domainName, err := daoReg.Domain.FetchOrCreateDomain(ctx, task.OrgId)
	if err != nil {
		return fmt.Errorf("failed to fetch or create domain: %w", err)
	}
	pulpClient := pulp_client.GetPulpClientWithDomain(domainName)

	cps := CreatePartnerSnapshot{
		orgID:      task.OrgId,
		accountID:  task.AccountId,
		domainName: domainName,
		daoReg:     daoReg,
		pulpClient: pulpClient,
		task:       task,
		payload:    &opts,
		queue:      queue,
		ctx:        ctx,
		logger:     logger,
	}

	return cps.Run()
}

type CreatePartnerSnapshot struct {
	orgID      string
	accountID  string
	domainName string
	daoReg     *dao.DaoRegistry
	pulpClient pulp_client.PulpClient
	payload    *payloads.CreatePartnerSnapshotPayload
	task       *models.TaskInfo
	queue      *queue.Queue
	ctx        context.Context
	logger     *zerolog.Logger
	repoConfig api.RepositoryResponse
}

func (cps *CreatePartnerSnapshot) Run() error {
	// Ensure the Copr domain exists in Pulp
	_, err := cps.pulpClient.LookupOrCreateDomain(cps.ctx, cps.domainName)
	if err != nil {
		return fmt.Errorf("failed to lookup or create Copr domain: %w", err)
	}

	// Get publication to extract the Copr repository href and repository version href
	publication, err := cps.pulpClient.GetRpmPublication(cps.ctx, cps.payload.PublicationHref)
	if err != nil {
		return fmt.Errorf("failed to get publication: %w", err)
	}
	if publication == nil {
		return fmt.Errorf("publication not found")
	}
	if publication.Repository == nil || *publication.Repository == "" {
		return fmt.Errorf("publication is missing repository href")
	}
	if publication.RepositoryVersion == nil || *publication.RepositoryVersion == "" {
		return fmt.Errorf("publication is missing repository version")
	}
	coprRepoHref := *publication.Repository
	versionHref := *publication.RepositoryVersion

	// Find or create repository configuration (by Copr repository href)
	cps.repoConfig, err = cps.findOrCreateRepoConfig(coprRepoHref)
	if err != nil {
		return fmt.Errorf("failed to find or create repository config: %w", err)
	}

	// Check if snapshot already exists
	existingSnap, err := cps.daoReg.Snapshot.FetchSnapshotByVersionHref(
		cps.ctx,
		cps.repoConfig.UUID,
		versionHref,
	)
	if err != nil {
		return fmt.Errorf("failed to check for existing snapshot: %w", err)
	}
	if existingSnap != nil {
		cps.logger.Debug().
			Str("snapshot_uuid", existingSnap.UUID).
			Str("version_href", versionHref).
			Msg("Snapshot already exists for this version, skipping creation")
		return nil // Success - idempotent
	}

	helper := SnapshotHelper{
		pulpClient: cps.pulpClient,
		ctx:        cps.ctx,
		payload:    cps,
		logger:     cps.logger,
		orgId:      cps.orgID,
		repo:       cps.repoConfig,
		daoReg:     cps.daoReg,
		domainName: cps.domainName,
	}

	err = helper.Run(versionHref)
	if err != nil {
		return fmt.Errorf("failed to create snapshot: %w", err)
	}

	err = cps.ImportPackageData(versionHref)
	if err != nil {
		return fmt.Errorf("failed to import package data: %w", err)
	}

	// Update snapshot with Copr build ID
	if cps.payload.SnapshotUUID != nil && cps.payload.CoprBuildID != "" {
		err = cps.daoReg.Snapshot.InternalOnly_UpdateCoprBuildID(
			cps.ctx,
			*cps.payload.SnapshotUUID,
			cps.payload.CoprBuildID,
		)
		if err != nil {
			return fmt.Errorf("failed to update snapshot with Copr build ID: %w", err)
		}
	}

	return nil
}

// findOrCreateRepoConfig resolves the repository configuration for this build, in order:
//  1. By Copr repository href -- the fast path once Copr sends it directly on build.end.
//  2. By (copr_project_id, copr_chroot) -- the identity a catalog-imported row is known by before
//     any publication (and therefore any href) exists. A hit here is what makes catalog rows
//     load-bearing instead of inert: the href is stamped onto the existing row.
//  3. Miss -> create a new ad hoc repository configuration, as before.
func (cps *CreatePartnerSnapshot) findOrCreateRepoConfig(coprRepoHref string) (api.RepositoryResponse, error) {
	repoConfig, err := cps.daoReg.RepositoryConfig.InternalOnly_FetchRepoConfigByCoprRepositoryHref(
		cps.ctx,
		cps.orgID,
		coprRepoHref,
	)
	if err == nil {
		cps.logger.Debug().
			Str("repo_config_uuid", repoConfig.UUID).
			Str("copr_repository_href", coprRepoHref).
			Msg("Found existing repository configuration by Copr repository href")
		return repoConfig, nil
	}

	var daoErr *ce.DaoError
	if !errors.As(err, &daoErr) || !daoErr.NotFound {
		return api.RepositoryResponse{}, err
	}

	if cps.payload.CoprChroot != "" {
		repoConfig, err = cps.daoReg.RepositoryConfig.InternalOnly_FetchRepoConfigByCoprProjectChroot(
			cps.ctx,
			cps.orgID,
			cps.payload.CoprProjectID,
			cps.payload.CoprChroot,
		)
		if err == nil {
			// Writing the same project+chroot back is a no-op for the unique index, so this cannot
			// itself trip a conflict.
			if err := cps.daoReg.RepositoryConfig.InternalOnly_UpdateCoprMetadata(
				cps.ctx, repoConfig.UUID, cps.payload.CoprProjectID, coprRepoHref, cps.payload.CoprChroot,
			); err != nil {
				return api.RepositoryResponse{}, fmt.Errorf("failed to stamp Copr repository href onto catalog repository config: %w", err)
			}
			cps.logger.Debug().
				Str("repo_config_uuid", repoConfig.UUID).
				Str("copr_project_id", cps.payload.CoprProjectID).
				Str("copr_chroot", cps.payload.CoprChroot).
				Str("copr_repository_href", coprRepoHref).
				Msg("Found existing catalog-imported repository configuration by Copr project and chroot")
			return repoConfig, nil
		}
		if !errors.As(err, &daoErr) || !daoErr.NotFound {
			return api.RepositoryResponse{}, err
		}
	}

	cps.logger.Debug().
		Str("repository_name", cps.payload.RepositoryName).
		Str("version", cps.payload.RepositoryVersion).
		Str("arch", cps.payload.RepositoryArch).
		Str("copr_project_id", cps.payload.CoprProjectID).
		Str("copr_repository_href", coprRepoHref).
		Msg("Creating new repository configuration")

	newRepoReq := api.RepositoryRequest{
		Name:                 utils.Ptr(cps.payload.RepositoryName),
		DistributionVersions: utils.Ptr([]string{cps.payload.RepositoryVersion}),
		DistributionArch:     utils.Ptr(cps.payload.RepositoryArch),
		OrgID:                utils.Ptr(cps.orgID),
		AccountID:            utils.Ptr(cps.accountID),
		Origin:               utils.Ptr(config.OriginUpload),
		Snapshot:             utils.Ptr(true),
	}

	repoConfig, err = cps.daoReg.RepositoryConfig.Create(cps.ctx, newRepoReq)
	if err != nil {
		return api.RepositoryResponse{}, fmt.Errorf("failed to create repository config: %w", err)
	}

	err = cps.daoReg.RepositoryConfig.InternalOnly_UpdateCoprMetadata(
		cps.ctx,
		repoConfig.UUID,
		cps.payload.CoprProjectID,
		coprRepoHref,
		cps.payload.CoprChroot,
	)
	if err != nil {
		var conflictErr *ce.DaoError
		if cps.payload.CoprChroot != "" && errors.As(err, &conflictErr) && conflictErr.AlreadyExists {
			// A concurrent task for the same project+chroot won the race; use the row it created
			// instead of failing. The ad hoc row this call just created is left behind as
			// partner=false, no copr metadata, orphan cleanup reaps it later.
			cps.logger.Debug().
				Str("copr_project_id", cps.payload.CoprProjectID).
				Str("copr_chroot", cps.payload.CoprChroot).
				Msg("Lost race to create repository config for Copr project and chroot, re-fetching")
			return cps.daoReg.RepositoryConfig.InternalOnly_FetchRepoConfigByCoprProjectChroot(
				cps.ctx, cps.orgID, cps.payload.CoprProjectID, cps.payload.CoprChroot,
			)
		}
		return api.RepositoryResponse{}, fmt.Errorf("failed to update Copr metadata: %w", err)
	}

	if err := cps.daoReg.RepositoryConfig.SetPartnerRepo(cps.ctx, repoConfig.UUID, true); err != nil {
		return api.RepositoryResponse{}, fmt.Errorf("failed to mark repository config as partner: %w", err)
	}
	repoConfig.Partner = true

	cps.logger.Info().
		Str("repo_config_uuid", repoConfig.UUID).
		Str("repository_uuid", repoConfig.RepositoryUUID).
		Str("copr_repository_href", coprRepoHref).
		Msg("Created new repository configuration with Copr metadata")

	return repoConfig, nil
}

// ImportPackageData lists the packages Copr added to the repository version and records them
// locally, the same way AddUploads does for ordinary upload snapshots, so repositories.package_count
// reflects Copr-ingested content instead of staying at its default of 0.
func (cps *CreatePartnerSnapshot) ImportPackageData(versionHref string) error {
	pkgs, err := cps.pulpClient.ListVersionAllPackages(cps.ctx, versionHref)
	if err != nil {
		return fmt.Errorf("could not list all packages: %w", err)
	}
	yumPkgs := []yum.Package{}
	for _, rpm := range pkgs {
		epoch := int32(0)
		if rpm.Epoch != nil {
			epochConv, err := strconv.ParseInt(*rpm.Epoch, 10, 32)
			if err != nil {
				return err
			}
			if epochConv < math.MinInt32 || epochConv > math.MaxInt32 {
				return fmt.Errorf("invalid epoch %d", epoch)
			}
			epoch = int32(epochConv)
		}

		if rpm.Name == nil || rpm.Arch == nil || rpm.Version == nil || rpm.Release == nil || rpm.Sha256 == nil || rpm.Summary == nil {
			return fmt.Errorf("received nil values for rpm packages in version %v from pulp", versionHref)
		}
		yumPkgs = append(yumPkgs, yum.Package{
			Name: *rpm.Name,
			Arch: *rpm.Arch,
			Version: yum.Version{
				Version: *rpm.Version,
				Release: *rpm.Release,
				Epoch:   epoch,
			},
			Checksum: yum.Checksum{
				Value: *rpm.Sha256,
			},
			Summary: *rpm.Summary,
		})
	}
	_, err = cps.daoReg.Rpm.InsertForRepository(cps.ctx, cps.repoConfig.RepositoryUUID, yumPkgs)
	if err != nil {
		return fmt.Errorf("could not insert packages: %w", err)
	}
	currentTime := time.Now()
	return cps.daoReg.Repository.Update(cps.ctx, dao.RepositoryUpdate{
		UUID:                         cps.repoConfig.RepositoryUUID,
		LastIntrospectionTime:        utils.Ptr(currentTime),
		LastIntrospectionSuccessTime: utils.Ptr(currentTime),
		LastIntrospectionUpdateTime:  utils.Ptr(currentTime),
		LastIntrospectionError:       nil,
		LastIntrospectionStatus:      utils.Ptr(config.StatusValid),
		PackageCount:                 utils.Ptr(len(yumPkgs)),
		FailedIntrospectionsCount:    utils.Ptr(0),
	})
}

// ResumableSnapshotInterface implementation

func (cps *CreatePartnerSnapshot) SavePublicationTaskHref(href string) error {
	// No-op - publication already exists (created by Copr)
	return nil
}

func (cps *CreatePartnerSnapshot) GetPublicationTaskHref() *string {
	return nil // Publication created by Copr, not by us
}

func (cps *CreatePartnerSnapshot) SaveDistributionTaskHref(href string) error {
	if href == "" {
		cps.payload.DistributionTaskHref = nil
	} else {
		cps.payload.DistributionTaskHref = &href
	}
	return cps.UpdatePayload()
}

func (cps *CreatePartnerSnapshot) GetDistributionTaskHref() *string {
	return cps.payload.DistributionTaskHref
}

func (cps *CreatePartnerSnapshot) SaveSnapshotIdent(id string) error {
	if id == "" {
		cps.payload.SnapshotIdent = nil
	} else {
		cps.payload.SnapshotIdent = &id
	}
	return cps.UpdatePayload()
}

func (cps *CreatePartnerSnapshot) GetSnapshotIdent() *string {
	return cps.payload.SnapshotIdent
}

func (cps *CreatePartnerSnapshot) SaveSnapshotUUID(uuid string) error {
	if uuid == "" {
		cps.payload.SnapshotUUID = nil
	} else {
		cps.payload.SnapshotUUID = &uuid
	}
	return cps.UpdatePayload()
}

func (cps *CreatePartnerSnapshot) GetSnapshotUUID() *string {
	return cps.payload.SnapshotUUID
}

func (cps *CreatePartnerSnapshot) UpdatePayload() error {
	var err error
	a := *cps.payload
	cps.task, err = (*cps.queue).UpdatePayload(cps.task, a)
	return err
}
