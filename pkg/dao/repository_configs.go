package dao

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/event"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/content-services/yummy/pkg/yum"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lib/pq"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var UploadRepositoryWarning = "upload repository was exported from a different organization, make sure to add content to it manually"

const errMsgCustomEpelRepoCreationNotPermitted = "creating of EPEL repositories is not permitted, please use the community repositories"

// rejectsCustomEpelRepository is true when the request would create a duplicate of shared community/EPEL content in the tenant org.
func rejectsCustomEpelRepository(origin *string, url *string) bool {
	if origin != nil && *origin == config.OriginCommunity {
		return true
	}
	if url != nil && slices.Contains(config.EPELUrls, models.CleanupURL(*url)) {
		return true
	}
	return false
}

type repositoryConfigDaoImpl struct {
	db         *gorm.DB
	yumRepo    yum.YumRepository
	pulpClient pulp_client.PulpClient
	fsClient   feature_service_client.FeatureServiceClient
}

func GetRepositoryConfigDao(db *gorm.DB, pulpClient pulp_client.PulpClient, fsClient feature_service_client.FeatureServiceClient) RepositoryConfigDao {
	return &repositoryConfigDaoImpl{
		db:         db,
		yumRepo:    &yum.Repository{},
		pulpClient: pulpClient,
		fsClient:   fsClient,
	}
}

func RepositoryDBErrorToApi(e error, uuid *string) *ce.DaoError {
	var dupKeyName string
	if e == nil {
		return nil
	}

	pgError, ok := e.(*pgconn.PgError)
	if ok {
		if pgError.Code == "23505" {
			switch pgError.ConstraintName {
			case "repo_config_repo_org_id_deleted_null_unique":
				dupKeyName = "URL"
			case "repositories_unique_url":
				dupKeyName = "URL"
			case "repo_config_name_deleted_org_id_unique":
				dupKeyName = "name"
			case "repo_config_label_deleted_org_id_unique":
				dupKeyName = "label"
			}
			return &ce.DaoError{AlreadyExists: true, Message: "Repository with this " + dupKeyName + " already belongs to organization"}
		}
		if pgError.Code == "22021" {
			return &ce.DaoError{BadValidation: true, Message: "Request parameters contain invalid syntax"}
		}
	}
	dbError, ok := e.(models.Error)
	if ok {
		return &ce.DaoError{BadValidation: dbError.Validation, Message: dbError.Message}
	}

	daoErr := ce.DaoError{}
	if errors.Is(e, gorm.ErrRecordNotFound) {
		msg := "Repository not found"
		if uuid != nil {
			msg = fmt.Sprintf("Repository with UUID %s not found", *uuid)
		}
		daoErr = ce.DaoError{
			Message:  msg,
			NotFound: true,
		}
	} else {
		daoErr = ce.DaoError{
			Message:  e.Error(),
			NotFound: ce.HttpCodeForDaoError(e) == 404, // Check if isNotFoundError
		}
	}

	daoErr.Wrap(e)
	return &daoErr
}

func isCreatableOrigin(origin *string) bool {
	if origin == nil {
		return true // if not specified we default to external
	}
	return slices.Contains([]string{config.OriginExternal, config.OriginUpload, ""}, *origin)
}

func (r repositoryConfigDaoImpl) Create(ctx context.Context, newRepoReq api.RepositoryRequest) (api.RepositoryResponse, error) {
	var newRepo models.Repository
	var newRepoConfig models.RepositoryConfiguration

	if *newRepoReq.OrgID == config.RedHatOrg {
		return api.RepositoryResponse{}, errors.New("creating of Red Hat repositories is not permitted")
	}

	if *newRepoReq.OrgID == config.LightwellOrg || *newRepoReq.OrgID == config.LightwellDemoOrg {
		return api.RepositoryResponse{}, errors.New("creating of Lightwell repositories is not permitted")
	}

	if *newRepoReq.OrgID == config.CommunityOrg {
		return api.RepositoryResponse{}, errors.New(errMsgCustomEpelRepoCreationNotPermitted)
	}

	if rejectsCustomEpelRepository(newRepoReq.Origin, newRepoReq.URL) {
		return api.RepositoryResponse{}, &ce.DaoError{BadValidation: true, Message: errMsgCustomEpelRepoCreationNotPermitted}
	}

	if !isCreatableOrigin(newRepoReq.Origin) {
		return api.RepositoryResponse{}, &ce.DaoError{BadValidation: true, Message: fmt.Sprintf("creating repositories with origin '%v' is not permitted", *newRepoReq.Origin)}
	}

	if newRepoReq.Origin == nil || *newRepoReq.Origin == "" {
		// Default to external origin
		newRepoReq.Origin = utils.Ptr(config.OriginExternal)
	}

	if *newRepoReq.Origin == config.OriginUpload && (newRepoReq.Snapshot == nil || !*newRepoReq.Snapshot) {
		return api.RepositoryResponse{}, &ce.DaoError{BadValidation: true, Message: "Snapshot must be true for upload repositories"}
	}

	ApiFieldsToModel(newRepoReq, &newRepoConfig, &newRepo)

	if newRepo.URL == "" || newRepo.Origin == config.OriginUpload {
		if err := r.db.WithContext(ctx).Create(&newRepo).Error; err != nil {
			return api.RepositoryResponse{}, RepositoryDBErrorToApi(err, nil)
		}
	} else if newRepo.URL != "" {
		cleanedUrl := models.CleanupURL(newRepo.URL)
		// Repo configs with the same URL share a repository object
		if err := r.db.WithContext(ctx).Where("url = ? AND origin = ?", cleanedUrl, newRepo.Origin).FirstOrCreate(&newRepo).Error; err != nil {
			return api.RepositoryResponse{}, RepositoryDBErrorToApi(err, nil)
		}
	}
	if newRepoReq.OrgID != nil {
		newRepoConfig.OrgID = *newRepoReq.OrgID
	}
	if newRepoReq.AccountID != nil {
		newRepoConfig.AccountID = *newRepoReq.AccountID
	}
	newRepoConfig.RepositoryUUID = newRepo.UUID

	if err := r.db.WithContext(ctx).Create(&newRepoConfig).Error; err != nil {
		return api.RepositoryResponse{}, RepositoryDBErrorToApi(err, nil)
	}

	// reload the repoConfig to fetch repository info too
	newRepoConfig, err := r.fetchRepoConfig(ctx, newRepoConfig.OrgID, newRepoConfig.UUID, false)
	if err != nil {
		return api.RepositoryResponse{}, RepositoryDBErrorToApi(err, nil)
	}

	var created api.RepositoryResponse
	newRepoConfig.Repository = newRepo
	ModelToApiFields(newRepoConfig, &created)

	created.URL = newRepo.URL
	created.LastIntrospectionStatus = newRepo.LastIntrospectionStatus

	event.SendNotification(
		newRepoConfig.OrgID,
		event.RepositoryCreated,
		[]event.RepositoryPayload{event.MapRepositoryPayload(created)},
	)

	return created, nil
}

func (r repositoryConfigDaoImpl) BulkCreate(ctx context.Context, newRepositories []api.RepositoryRequest) ([]api.RepositoryResponse, []error) {
	var responses []api.RepositoryResponse
	var errs []error

	_ = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		responses, errs = r.bulkCreate(ctx, tx.WithContext(ctx), newRepositories)
		if len(errs) > 0 {
			err = errors.New("rollback bulk create")
		}
		return err
	})

	payloads := make([]event.RepositoryPayload, len(responses))
	for i := range responses {
		payloads[i] = event.MapRepositoryPayload(responses[i])
	}
	event.SendNotification(*newRepositories[0].OrgID, event.RepositoryCreated, payloads)

	return responses, errs
}

func (r repositoryConfigDaoImpl) bulkCreate(ctx context.Context, tx *gorm.DB, newRepositories []api.RepositoryRequest) ([]api.RepositoryResponse, []error) {
	var dbErr error
	size := len(newRepositories)
	newRepoConfigs := make([]models.RepositoryConfiguration, size)
	newRepos := make([]models.Repository, size)
	responses := make([]api.RepositoryResponse, size)
	errorList := make([]error, size)
	tx.SavePoint("beforecreate")
	for i := 0; i < size; i++ {
		if newRepositories[i].Origin == nil {
			newRepositories[i].Origin = utils.Ptr(config.OriginExternal)
		}

		if *newRepositories[i].OrgID == config.RedHatOrg {
			dbErr = errors.New("creating of Red Hat repositories is not permitted")
			errorList[i] = dbErr
			tx.RollbackTo("beforecreate")
			continue
		}

		if *newRepositories[i].OrgID == config.CommunityOrg {
			dbErr = errors.New(errMsgCustomEpelRepoCreationNotPermitted)
			errorList[i] = dbErr
			tx.RollbackTo("beforecreate")
			continue
		}

		if rejectsCustomEpelRepository(newRepositories[i].Origin, newRepositories[i].URL) {
			dbErr = &ce.DaoError{BadValidation: true, Message: errMsgCustomEpelRepoCreationNotPermitted}
			errorList[i] = dbErr
			tx.RollbackTo("beforecreate")
			continue
		}

		// Validate origin before other checks
		if !isCreatableOrigin(newRepositories[i].Origin) {
			dbErr = &ce.DaoError{BadValidation: true, Message: fmt.Sprintf("creating repositories with origin '%v' is not permitted", *newRepositories[i].Origin)}
			errorList[i] = dbErr
			tx.RollbackTo("beforecreate")
			continue
		}

		if *newRepositories[i].Origin == config.OriginUpload && (newRepositories[i].Snapshot == nil || !*newRepositories[i].Snapshot) {
			dbErr = &ce.DaoError{BadValidation: true, Message: "Snapshot must be true for upload repositories"}
			errorList[i] = dbErr
			tx.RollbackTo("beforecreate")
			continue
		}

		if newRepositories[i].OrgID != nil {
			newRepoConfigs[i].OrgID = *(newRepositories[i].OrgID)
		}

		if newRepositories[i].AccountID != nil {
			newRepoConfigs[i].AccountID = *(newRepositories[i].AccountID)
		}

		ApiFieldsToModel(newRepositories[i], &newRepoConfigs[i], &newRepos[i])
		newRepos[i].LastIntrospectionStatus = "Pending"
		var err error
		if newRepos[i].URL == "" {
			err = tx.Create(&newRepos[i]).Error
		} else {
			cleanedUrl := models.CleanupURL(newRepos[i].URL)
			err = tx.Where("url = ? AND origin = ?", cleanedUrl, newRepos[i].Origin).FirstOrCreate(&newRepos[i]).Error
		}

		if err != nil {
			dbErr = RepositoryDBErrorToApi(err, nil)
			errorList[i] = dbErr
			tx.RollbackTo("beforecreate")
			continue
		}
		newRepoConfigs[i].RepositoryUUID = newRepos[i].UUID
		if err := tx.Create(&newRepoConfigs[i]).Error; err != nil {
			dbErr = RepositoryDBErrorToApi(err, nil)
			errorList[i] = dbErr
			tx.RollbackTo("beforecreate")
			continue
		}
		newRepoConfigs[i].Repository = newRepos[i] // Set repo on config for proper response values

		// If there is at least 1 error, skip creating responses
		if dbErr == nil {
			ModelToApiFields(newRepoConfigs[i], &responses[i])
			responses[i].URL = newRepos[i].URL
		}
	}

	// If there are no errors at all, return empty error slice.
	// If there is at least 1 error, return empty response slice.
	if dbErr == nil {
		return responses, []error{}
	}
	return []api.RepositoryResponse{}, errorList
}

type ListRepoFilter struct {
	URLs            *[]string
	RedhatOnly      *bool
	MinimumInterval *int // return enough repos so that at least this many times per day all repos will be returned
	Force           *bool
}

// Given the total number of non failed repos needing snapshot in a day, find the minimum number to
//
//	snapshot in this iteration
func minimumSnapshotCount(pdb *gorm.DB, runsPerDay int) int {
	var totalCount int64
	query := pdb.Model(&models.RepositoryConfiguration{}).
		Joins("LEFT JOIN tasks on last_snapshot_task_uuid = tasks.id").
		Where("tasks.status != ?", config.TaskStatusFailed).
		Where("snapshot IS TRUE").Count(&totalCount)
	if query.Error != nil {
		log.Logger.Error().Err(query.Error).Msg("Could not calculate total repo count")
		return 0
	}
	return (int(totalCount) / runsPerDay) + 1 // remainder will be less than runsPerDay, so just add 1 each time
}

func extraReposToSnapshot(pdb *gorm.DB, notIn *gorm.DB, count int) ([]models.RepositoryConfiguration, error) {
	extra := []models.RepositoryConfiguration{}
	query := snapshottableRepoConfigs(pdb, []string{config.OriginExternal, config.OriginCommunity}).
		Joins("LEFT JOIN tasks on last_snapshot_task_uuid = tasks.id").
		Where("repository_configurations.uuid not in (?)", notIn.Select("repository_configurations.uuid")).
		Where("tasks.status = ?", config.TaskStatusCompleted).
		Order("tasks.queued_at ASC NULLS FIRST").Limit(count).Find(&extra)
	return extra, query.Error
}

func snapshottableRepoConfigs(db *gorm.DB, origins []string) *gorm.DB {
	originsFilter := []string{config.OriginRedHat, config.OriginExternal, config.OriginCommunity}
	if origins != nil {
		originsFilter = origins
	}
	query := db.Where("snapshot IS TRUE").
		Where("r.origin in ?", originsFilter).
		Joins("INNER JOIN repositories r on r.uuid = repository_configurations.repository_uuid")
	return query
}

/*
listDueRepos filters the input query to return any non Red Hat repos due for a snapshot.
A repo is due for a snapshot if:
  - Its previous snapshot has become stale (older than interval or does not exist)
  - It's an "extra" repo (oldest first, but not stale),
    selected because the minimum number of repos to snapshot has not been met
*/
func (r repositoryConfigDaoImpl) listDueRepos(ctx context.Context, filter *ListRepoFilter) ([]models.RepositoryConfiguration, error) {
	pdb := r.db.WithContext(ctx)
	queryStaleSnapshots := snapshottableRepoConfigs(pdb, []string{config.OriginExternal, config.OriginCommunity})

	queryStaleSnapshots = queryStaleSnapshots.Joins("LEFT JOIN tasks on repository_configurations.last_snapshot_task_uuid = tasks.id")
	if filter != nil {
		if filter.URLs != nil && *filter.URLs != nil {
			queryStaleSnapshots = queryStaleSnapshots.Where("r.url in ?", *filter.URLs)
		}
	}
	queryStaleSnapshots = queryStaleSnapshots.Where(
		pdb.Where("tasks.queued_at <= (now() - cast(? as interval))", config.SnapshotInterval(false)).
			Where("tasks.status IN ?", []string{config.TaskStatusCompleted}).
			Or("last_snapshot_task_uuid is NULL"),
	)

	var staleReposToSnapshot []models.RepositoryConfiguration
	result := queryStaleSnapshots.Preload("Repository").Find(&staleReposToSnapshot)
	if result.Error != nil {
		return nil, fmt.Errorf("error finding stale non-redhat repos: %w", result.Error)
	}

	if filter != nil && filter.MinimumInterval != nil && *filter.MinimumInterval > 0 {
		min := minimumSnapshotCount(pdb, *filter.MinimumInterval)
		if len(staleReposToSnapshot) < min {
			extraRepos, err := extraReposToSnapshot(pdb, queryStaleSnapshots, min-len(staleReposToSnapshot))
			if err != nil {
				return staleReposToSnapshot, err
			}
			staleReposToSnapshot = append(staleReposToSnapshot, extraRepos...)
		}
	}
	return staleReposToSnapshot, nil
}

/*
listDueRedHatRepos filters the input query to return any red hat repos due for a snapshot
A Red Hat repo is due for a snapshot if:
- Its previous snapshot, or any Red Hat repo's previous snapshot, has become stale (older than interval or does not exist)
- i.e. one stale repo means all repos will be returned
*/
func (r repositoryConfigDaoImpl) listDueRedHatRepos(ctx context.Context, filter *ListRepoFilter) ([]models.RepositoryConfiguration, error) {
	var numStaleRepos int64

	pdb := r.db.WithContext(ctx)
	queryAllSnapshots := snapshottableRepoConfigs(pdb, []string{config.OriginRedHat})
	queryStaleCount := snapshottableRepoConfigs(pdb, []string{config.OriginRedHat})

	if filter != nil {
		if filter.URLs != nil && *filter.URLs != nil {
			queryAllSnapshots = queryAllSnapshots.Where("r.url in ?", *filter.URLs)
			queryStaleCount = queryStaleCount.Where("r.url in ?", *filter.URLs)
		}
	}

	queryStaleCount = queryStaleCount.Model(&models.RepositoryConfiguration{}).
		Joins("LEFT JOIN tasks on repository_configurations.last_snapshot_task_uuid = tasks.id").
		Where(
			pdb.Where("tasks.queued_at <= (now() - cast(? as interval))", config.SnapshotInterval(true)).
				Or("last_snapshot_task_uuid is NULL"),
		).
		Count(&numStaleRepos)
	if queryStaleCount.Error != nil {
		return nil, queryStaleCount.Error
	}

	if numStaleRepos == 0 {
		return []models.RepositoryConfiguration{}, nil
	}

	var reposToSnapshot []models.RepositoryConfiguration
	result := queryAllSnapshots.Preload("Repository").Find(&reposToSnapshot)
	if result.Error != nil {
		return nil, result.Error
	}

	return reposToSnapshot, nil
}

/*
failedReposToSnapshot returns all repositories where the last snapshot failed
Returns a Red Hat or Community repo when:
  - The last snapshot has failed

Returns an External or Upload repo when:
  - The last snapshot has failed
  - The last snapshot is older than the interval
  - The failed snapshot limit has not been reached
*/
func (r repositoryConfigDaoImpl) failedReposToSnapshot(pdb *gorm.DB) (failed []models.RepositoryConfiguration, err error) {
	query := pdb.Where("snapshot is TRUE").
		Joins("INNER JOIN repositories r on r.uuid = repository_configurations.repository_uuid").
		Joins("LEFT JOIN tasks on last_snapshot_task_uuid = tasks.id").
		Where(
			pdb.Where("tasks.status = ?", config.TaskStatusFailed).
				Where("r.origin in (?)", []string{config.OriginRedHat, config.OriginCommunity}),
		).
		Or(
			pdb.Where("tasks.status = ?", config.TaskStatusFailed).
				Where("tasks.queued_at <= (now() - cast(? as interval))", config.SnapshotInterval(false)).
				Where("failed_snapshot_count < ?", config.FailedSnapshotLimit),
		)

	result := query.Preload("Repository").Find(&failed)
	if result.Error != nil {
		return nil, result.Error
	}
	return failed, err
}

func (r repositoryConfigDaoImpl) InternalOnly_ListReposToSnapshot(ctx context.Context, filter *ListRepoFilter) ([]models.RepositoryConfiguration, error) {
	var reposToSnapshot []models.RepositoryConfiguration
	var query *gorm.DB
	forceSnapshots := config.Get().Options.AlwaysRunCronTasks || (filter != nil && filter.Force != nil && *filter.Force)

	pdb := r.db.WithContext(ctx)

	if forceSnapshots {
		query = snapshottableRepoConfigs(pdb, nil)
		if filter != nil {
			if filter.URLs != nil && *filter.URLs != nil {
				query = query.Where("r.url in ?", *filter.URLs)
			}
		}
		result := query.Preload("Repository").Find(&reposToSnapshot)
		if result.Error != nil {
			return []models.RepositoryConfiguration{}, result.Error
		}
	} else {
		nonRedHatReposToSnapshot, err := r.listDueRepos(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("error listing due repos: %w", err)
		}
		redHatReposToSnapshot, err := r.listDueRedHatRepos(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("error listing red hat repos: %w", err)
		}
		reposToSnapshot = append(reposToSnapshot, nonRedHatReposToSnapshot...)
		reposToSnapshot = append(reposToSnapshot, redHatReposToSnapshot...)
	}

	failedReposToSnapshot, err := r.failedReposToSnapshot(pdb)
	if err != nil {
		return nil, err
	}
	reposToSnapshot = append(reposToSnapshot, failedReposToSnapshot...)

	return reposToSnapshot, nil
}

func (r repositoryConfigDaoImpl) ListReposWithOutdatedSnapshots(ctx context.Context, olderThanDays int) ([]models.RepositoryConfiguration, error) {
	var dbRepos []models.RepositoryConfiguration
	pdb := r.db.WithContext(ctx)

	query := pdb.
		Distinct("repository_configurations.*").
		Joins("INNER JOIN snapshots s ON repository_configurations.uuid = s.repository_configuration_uuid").
		Where("s.created_at <= (NOW() - CAST(? AS INTERVAL))", fmt.Sprintf("%d days", olderThanDays))
	result := snapshottableRepoConfigs(query, nil).Find(&dbRepos)
	if result.Error != nil {
		return dbRepos, result.Error
	}

	return dbRepos, nil
}

func (r repositoryConfigDaoImpl) List(
	ctx context.Context,
	OrgID string,
	pageData api.PaginationData,
	filterData api.FilterData,
) (api.RepositoryCollectionResponse, int64, error) {
	var totalRepos int64
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	var contentPath string

	accessibleFeatures, err := r.fsClient.GetEntitledFeatures(ctx, OrgID)
	if err != nil {
		log.Error().Err(err).Msg("error getting entitled features, proceeding with default")
	}

	canViewPartnerRepos := canViewPartnerRepos(ctx)

	filteredDB, err := r.filteredDbForList(OrgID, r.db.WithContext(ctx), filterData, accessibleFeatures, canViewPartnerRepos)
	if err != nil {
		return api.RepositoryCollectionResponse{}, totalRepos, err
	}

	versionSortExpr := "(CASE WHEN extended_release_version IS NOT NULL AND extended_release_version != '' THEN split_part(extended_release_version, '.', 1)::int * 10000 + split_part(extended_release_version, '.', 2)::int ELSE (SELECT min(v::int * 10000 - 1) FROM unnest(versions) AS v WHERE v <> 'any') END, cardinality(versions))"

	sortMap := map[string]string{
		"name":                      "name",
		"url":                       "url",
		"distribution_arch":         "arch",
		"distribution_versions":     versionSortExpr,
		"package_count":             "package_count",
		"last_introspection_time":   "last_introspection_time",
		"last_introspection_status": "last_introspection_status",
	}

	order := convertSortByToSQL(pageData.SortBy, sortMap, "name asc")

	// Get count
	filteredDB.
		Model(&repoConfigs).
		Count(&totalRepos)

	if filteredDB.Error != nil {
		return api.RepositoryCollectionResponse{}, totalRepos, filteredDB.Error
	}

	// Get Data
	filteredDB.
		Order(order).
		Preload("Repository").
		Preload("LastSnapshot").
		Preload("LastSnapshotTask").
		Limit(pageData.Limit).
		Offset(pageData.Offset).
		Find(&repoConfigs)

	if filteredDB.Error != nil {
		return api.RepositoryCollectionResponse{}, totalRepos, filteredDB.Error
	}

	if config.Get().Features.Snapshots.Enabled {
		dDao := domainDaoImpl{db: r.db}
		domain, err := dDao.Fetch(ctx, OrgID)
		if err != nil {
			return api.RepositoryCollectionResponse{}, totalRepos, err
		}

		contentPath, err = r.pulpClient.WithDomain(domain).GetContentPath()
		if err != nil {
			return api.RepositoryCollectionResponse{}, totalRepos, err
		}
	}

	applyPartnerResponseOverrides(ctx, r.db, repoConfigs, OrgID)
	repos := convertToResponses(repoConfigs, contentPath)

	// Compute publish states for partner repos in the result set
	partnerUUIDs := make([]string, 0)
	for _, rc := range repoConfigs {
		if rc.Partner {
			partnerUUIDs = append(partnerUUIDs, rc.UUID)
		}
	}
	if len(partnerUUIDs) > 0 {
		publishStates, err := computeSnapshotPublishStates(ctx, r.db, partnerUUIDs)
		if err != nil {
			return api.RepositoryCollectionResponse{}, totalRepos, err
		}
		for i := range repos {
			if ps, ok := publishStates[repos[i].UUID]; ok {
				repos[i].SnapshotPublishState = ps
			}
		}
	}

	return api.RepositoryCollectionResponse{Data: repos}, totalRepos, nil
}

func (r repositoryConfigDaoImpl) filteredDbForList(OrgID string, filteredDB *gorm.DB, filterData api.FilterData, accessibleFeatures []string, canViewPartnerRepos bool) (*gorm.DB, error) {
	orgs := []string{OrgID, config.RedHatOrg, config.CommunityOrg, config.LightwellOrg, config.LightwellDemoOrg}

	orgFilter := r.db.Where("repository_configurations.org_id in ?", orgs)
	if canViewPartnerRepos {
		partnerFilter := r.db.Where(foreignPartnerVisibleSQL, OrgID)
		if projectIDs := config.Get().Options.PartnerRepoListProjectFilter; len(projectIDs) > 0 {
			const projectIDColumn = "repository_configurations.copr_project_id"
			projectFilter := r.db.Where(projectIDColumn, projectIDs).
				Or(projectIDColumn, nil).
				Or(projectIDColumn, "")
			partnerFilter = partnerFilter.Where(projectFilter)
		}
		orgFilter = orgFilter.Or(partnerFilter)
	}

	filteredDB = filteredDB.
		Where(orgFilter).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid")

	if filterData.Name != "" {
		filteredDB = filteredDB.Where("name = ?", filterData.Name)
	}

	if filterData.ContentType != "" {
		filteredDB = filteredDB.Where("repositories.content_type = ?", filterData.ContentType)
	}

	if filterData.URL != "" {
		urls := strings.Split(filterData.URL, ",")
		for i := 0; i < len(urls); i++ {
			urls[i] = models.CleanupURL(urls[i])
		}
		filteredDB = filteredDB.Where("repositories.url IN ?", urls)
	}

	if filterData.UUID != "" {
		uuids := strings.Split(filterData.UUID, ",")
		filteredDB = filteredDB.Where("repository_configurations.uuid IN ?", UuidifyStrings(uuids))
	}

	if filterData.AvailableForArch != "" {
		filteredDB = filteredDB.Where("arch = ? OR arch = '' OR arch = 'any'", filterData.AvailableForArch)
	}
	if filterData.AvailableForVersion != "" {
		filteredDB = filteredDB.
			Where("? = any (versions) OR 'any' = any (versions) OR array_length(versions, 1) IS NULL", filterData.AvailableForVersion)
	}

	if filterData.Search != "" {
		containsSearch := "%" + filterData.Search + "%"
		filteredDB = filteredDB.
			Where("name ILIKE ? OR url ILIKE ?", containsSearch, containsSearch)
	}

	if filterData.Origin != "" {
		origins := strings.Split(filterData.Origin, ",")
		// foreign partner repos are masked as "community" but remain "upload" in the DB, match that behavior for origin list filters
		hasCommunity := slices.Contains(origins, config.OriginCommunity)
		nonForeignOrigin := r.db.Where(
			"repositories.origin IN ? AND NOT ("+foreignPartnerVisibleSQL+")",
			origins, OrgID,
		)
		if hasCommunity {
			filteredDB = filteredDB.Where(nonForeignOrigin.Or(foreignPartnerVisibleSQL, OrgID))
		} else {
			filteredDB = filteredDB.Where(nonForeignOrigin)
		}
	}

	// Hide operator-configured lightwell repos (matched by exact name) from every list endpoint.
	// Gated on the repo's own origin (not the request's Origin filter) so it also applies to the
	// generic /repositories/ endpoint the lightwell UI uses, while never removing a non-lightwell
	// repo with a matching name.
	if ignored := config.Get().Options.LightwellIgnoreRepos; len(ignored) > 0 {
		filteredDB = filteredDB.Where(
			"NOT (repository_configurations.name IN ? AND repositories.origin = ?)",
			ignored, config.OriginLightwell,
		)
	}

	if filterData.Arch != "" {
		arches := strings.Split(filterData.Arch, ",")
		filteredDB = filteredDB.Where("arch IN ?", arches)
	}

	if filterData.Version != "" {
		versionFilters := strings.Split(filterData.Version, ",")
		majorVersions, minorVersions := splitVersionFilters(versionFilters)

		switch {
		case len(majorVersions) > 0 && len(minorVersions) > 0:
			filteredDB = filteredDB.Where(
				"((versions && ? AND (extended_release_version IS NULL OR extended_release_version = '')) OR extended_release_version IN ?)",
				pq.Array(majorVersions),
				minorVersions,
			)
		case len(majorVersions) > 0:
			filteredDB = filteredDB.Where(
				"versions && ? AND (extended_release_version IS NULL OR extended_release_version = '')",
				pq.Array(majorVersions),
			)
		case len(minorVersions) > 0:
			filteredDB = filteredDB.Where("extended_release_version IN ?", minorVersions)
		}
	}

	if filterData.Status != "" {
		statuses := strings.Split(filterData.Status, ",")

		filteredDB = filteredDB.
			Joins("LEFT JOIN tasks ON repository_configurations.last_snapshot_task_uuid = tasks.id").
			Preload("Repository").
			Preload("LastSnapshotTask")

		var filterChain *gorm.DB
		for _, status := range statuses {
			switch status {
			case config.StatusValid, config.StatusUnavailable, config.StatusInvalid, config.StatusPending:
				if filterChain == nil {
					// first where statement, so generate just it
					filterChain = getStatusFilter(status, r.db)
				} else {
					// after the first, OR it with the previous statements
					filterChain = filterChain.Or(getStatusFilter(status, r.db))
				}
			default:
				return filteredDB, &ce.DaoError{
					BadValidation: true,
					Message:       "Invalid status provided: " + status,
				}
			}
		}
		filteredDB = filteredDB.Where(filterChain)
	}

	filteredDB = filteredDB.Where(`(
		repository_configurations.feature_name IS NULL
		OR btrim(repository_configurations.feature_name) = ''
		OR EXISTS (
			SELECT 1
			FROM unnest(string_to_array(repository_configurations.feature_name, ',')) AS t(token)
			WHERE btrim(t.token) IN ?
		)
	)`, accessibleFeatures)

	if filterData.FeatureName != "" {
		features := strings.Split(filterData.FeatureName, ",")
		filteredDB = filteredDB.Where(`EXISTS (
			SELECT 1
			FROM unnest(string_to_array(repository_configurations.feature_name, ',')) AS t(token)
			WHERE btrim(t.token) IN ?
		)`, features)
	}

	switch filterData.Partner {
	case "true":
		filteredDB = filteredDB.Where("repository_configurations.partner = true")
	case "false":
		filteredDB = filteredDB.Where("repository_configurations.partner = false")
	}

	if filterData.ExtendedRelease == "none" {
		filteredDB = filteredDB.Where("repository_configurations.extended_release IS NULL")
	} else if filterData.ExtendedRelease != "" {
		releases := strings.Split(filterData.ExtendedRelease, ",")
		filteredDB = filteredDB.Where("repository_configurations.extended_release IN ?", releases)
	}

	if filterData.ExtendedReleaseVersion != "" {
		versions := strings.Split(filterData.ExtendedReleaseVersion, ",")
		if slices.Contains(versions, "none") {
			filteredDB = filteredDB.Where("repository_configurations.extended_release_version IN ? OR repository_configurations.extended_release_version IS NULL OR repository_configurations.extended_release_version = ?", versions, "")
		} else {
			filteredDB = filteredDB.Where("repository_configurations.extended_release_version IN ?", versions)
		}
	}

	return filteredDB, nil
}

func getStatusFilter(status string, filteredDB *gorm.DB) *gorm.DB {
	uploadSnapshotTaskTypes := "(tasks.type = '" + config.AddUploadsTask + "' OR tasks.type = '" + config.BulkRemoveRpmsTask + "')"

	if status == "Valid" {
		// external and red hat repos
		filteredDB = filteredDB.Where("(repositories.last_introspection_status = 'Valid' AND tasks.type = 'snapshot' AND tasks.status = 'completed')").
			// upload repos
			Or("(repositories.last_introspection_status = 'Valid' AND " + uploadSnapshotTaskTypes + " AND tasks.status = 'completed')").
			// introspect-only repos
			Or("(repositories.last_introspection_status = 'Valid' AND repository_configurations.snapshot = 'false')")
	}
	if status == "Pending" {
		filteredDB = filteredDB.Where(
			// external and red hat repos
			"repositories.last_introspection_status = 'Pending' AND (repository_configurations.last_snapshot_task_uuid IS NULL OR (tasks.type = 'snapshot' AND (tasks.status = 'running' OR tasks.status = 'pending' OR tasks.status = 'completed')))").
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NULL AND tasks.type = 'snapshot' AND (tasks.status = 'running' OR tasks.status = 'pending')").
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NOT NULL AND tasks.type = 'snapshot' AND (tasks.status = 'running' OR tasks.status = 'pending')").
			// upload repos
			Or("repositories.last_introspection_status = 'Pending' AND repository_configurations.last_snapshot_task_uuid IS NULL AND  " + uploadSnapshotTaskTypes + " AND (tasks.status = 'running' OR tasks.status = 'pending' OR tasks.status = 'completed')").
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NULL AND " + uploadSnapshotTaskTypes + " AND (tasks.status = 'running' OR tasks.status = 'pending')").
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NOT NULL AND " + uploadSnapshotTaskTypes + " AND (tasks.status = 'running' OR tasks.status = 'pending')").
			// introspect-only repos
			Or("repositories.last_introspection_status = 'Pending' AND repository_configurations.snapshot = 'false'")
	}
	if status == "Unavailable" {
		filteredDB = filteredDB.Where(
			// external and red hat repos
			"repositories.last_introspection_status = 'Unavailable' AND repository_configurations.last_snapshot_uuid IS NOT NULL AND tasks.type = 'snapshot' AND (tasks.status = 'failed' OR tasks.status = 'completed')").
			Or("repositories.last_introspection_status = 'Invalid' AND repository_configurations.last_snapshot_uuid IS NOT NULL AND tasks.type = 'snapshot' AND tasks.status = 'failed'").
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NOT NULL AND tasks.type = 'snapshot' AND tasks.status = 'failed'").
			// upload repos
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NOT NULL AND " + uploadSnapshotTaskTypes + " AND tasks.status = 'failed'").
			// introspect-only repos
			Or("repositories.last_introspection_status = 'Unavailable' AND repository_configurations.snapshot = 'false'")
	}
	if status == "Invalid" {
		filteredDB = filteredDB.Where(
			// external and red hat repos
			"repositories.last_introspection_status = 'Invalid' AND tasks.type = 'snapshot' AND tasks.status = 'completed'").
			Or("repositories.last_introspection_status = 'Unavailable' AND repository_configurations.last_snapshot_uuid IS NULL AND tasks.type = 'snapshot' AND tasks.status = 'failed'").
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NULL AND tasks.type = 'snapshot' AND tasks.status = 'failed'").
			// upload repos
			Or("repositories.last_introspection_status = 'Valid' AND repository_configurations.last_snapshot_uuid IS NULL AND " + uploadSnapshotTaskTypes + " AND tasks.status = 'failed'").
			// introspect-only repos
			Or("repositories.last_introspection_status = 'Invalid' AND repository_configurations.snapshot = 'false'")
	}
	return filteredDB
}

func (r repositoryConfigDaoImpl) InternalOnly_FetchRepoConfigsForRepoUUID(ctx context.Context, uuid string) []api.RepositoryResponse {
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	filteredDB := r.db.WithContext(ctx).Where("repositories.uuid = ?", UuidifyString(uuid)).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid")

	filteredDB.Preload("Repository").Preload("LastSnapshot").Preload("LastSnapshotTask").Find(&repoConfigs)
	if filteredDB.Error != nil {
		if !errors.Is(filteredDB.Error, context.Canceled) {
			log.Error().Err(filteredDB.Error).Msgf("error fetching repoConfigs for repo")
		}
		return []api.RepositoryResponse{}
	}

	return convertToResponses(repoConfigs, "")
}

func (r repositoryConfigDaoImpl) InternalOnly_FetchRepoConfigForOrg(ctx context.Context, orgID string) ([]api.RepositoryResponse, error) {
	repoConfigs := make([]models.RepositoryConfiguration, 0)
	filteredDB := r.db.WithContext(ctx).Where("repository_configurations.org_id = ?", orgID).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid")
	filteredDB.Preload("Repository").Find(&repoConfigs)
	if filteredDB.Error != nil {
		if !errors.Is(filteredDB.Error, context.Canceled) {
			log.Error().Err(filteredDB.Error).Msgf("error fetching repoConfigs for repo")
		}
		return []api.RepositoryResponse{}, filteredDB.Error
	}
	return convertToResponses(repoConfigs, ""), nil
}

func (r repositoryConfigDaoImpl) InternalOnly_FetchRepoConfigByName(ctx context.Context, orgID string, name string) (api.RepositoryResponse, error) {
	var repoConfig models.RepositoryConfiguration
	result := r.db.WithContext(ctx).
		Where("repository_configurations.org_id = ? AND repository_configurations.name = ?", orgID, name).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Preload("Repository").
		First(&repoConfig)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return api.RepositoryResponse{}, &ce.DaoError{NotFound: true, Message: "Could not find repository with name " + name}
		}
		return api.RepositoryResponse{}, result.Error
	}
	responses := convertToResponses([]models.RepositoryConfiguration{repoConfig}, "")
	return responses[0], nil
}

func (r repositoryConfigDaoImpl) InternalOnly_FetchRepoConfigByCoprRepositoryHref(ctx context.Context, orgID string, coprRepoHref string) (api.RepositoryResponse, error) {
	var repoConfig models.RepositoryConfiguration
	result := r.db.WithContext(ctx).
		Where("repository_configurations.org_id = ? AND repository_configurations.copr_repository_href = ?", orgID, coprRepoHref).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Preload("Repository").
		First(&repoConfig)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return api.RepositoryResponse{}, &ce.DaoError{NotFound: true, Message: "Could not find repository with Copr repository href " + coprRepoHref}
		}
		return api.RepositoryResponse{}, result.Error
	}
	responses := convertToResponses([]models.RepositoryConfiguration{repoConfig}, "")
	return responses[0], nil
}

// InternalOnly_FetchRepoConfigByCoprProjectChroot looks up a catalog-imported repository
// configuration by Copr project ID and chroot, the identity carried on every build.end
// Kafka message even before the first publication exists (unlike copr_repository_href).
func (r repositoryConfigDaoImpl) InternalOnly_FetchRepoConfigByCoprProjectChroot(ctx context.Context, orgID string, coprProjectID string, coprChroot string) (api.RepositoryResponse, error) {
	var repoConfig models.RepositoryConfiguration
	result := r.db.WithContext(ctx).
		Where("repository_configurations.org_id = ? AND repository_configurations.copr_project_id = ? AND repository_configurations.copr_chroot = ?",
			orgID, coprProjectID, coprChroot).
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Preload("Repository").
		First(&repoConfig)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return api.RepositoryResponse{}, &ce.DaoError{NotFound: true, Message: fmt.Sprintf(
				"Could not find repository with Copr project %q and chroot %q", coprProjectID, coprChroot)}
		}
		return api.RepositoryResponse{}, result.Error
	}
	responses := convertToResponses([]models.RepositoryConfiguration{repoConfig}, "")
	return responses[0], nil
}

func (r repositoryConfigDaoImpl) Fetch(ctx context.Context, orgID string, uuid string) (api.RepositoryResponse, error) {
	var repo api.RepositoryResponse
	var contentPath string

	repoConfig, err := r.fetchRepoConfig(ctx, orgID, uuid, true)
	if err != nil {
		return api.RepositoryResponse{}, err
	}

	if repoConfig.LastSnapshot != nil && config.Get().Features.Snapshots.Enabled {
		dDao := domainDaoImpl{db: r.db}
		domainName, err := dDao.Fetch(ctx, orgID)
		if err != nil {
			return api.RepositoryResponse{}, err
		}
		contentPath, err = r.pulpClient.WithDomain(domainName).GetContentPath()
		if err != nil {
			return api.RepositoryResponse{}, err
		}
	}
	repoConfigs := []models.RepositoryConfiguration{repoConfig}
	applyPartnerResponseOverrides(ctx, r.db, repoConfigs, orgID)
	repo = convertToResponses(repoConfigs, contentPath)[0]

	if repoConfig.Partner {
		publishStates, err := computeSnapshotPublishStates(ctx, r.db, []string{repoConfig.UUID})
		if err != nil {
			return api.RepositoryResponse{}, err
		}
		if ps, ok := publishStates[repo.UUID]; ok {
			repo.SnapshotPublishState = ps
		}
	}

	return repo, nil
}

// fetchRepoConfig: "includeSharedRepos" allows the fetching of red_hat, community,
// lightwell, and foreign partner repositories (partner repos require a published snapshot).
func (r repositoryConfigDaoImpl) fetchRepoConfig(ctx context.Context, orgID string, uuid string, includeSharedRepos bool) (models.RepositoryConfiguration, error) {
	found := models.RepositoryConfiguration{}

	orgIdsToCheck := []string{orgID}

	query := r.db.WithContext(ctx).
		Preload("Repository").Preload("LastSnapshot").Preload("LastSnapshotTask")

	if includeSharedRepos {
		orgIdsToCheck = append(orgIdsToCheck, config.RedHatOrg, config.CommunityOrg, config.LightwellOrg, config.LightwellDemoOrg)
		query = query.Where("UUID = ?", UuidifyString(uuid)).
			Where(
				r.db.Where("ORG_ID IN ?", orgIdsToCheck).
					Or(foreignPartnerVisibleSQL, orgID),
			)
	} else {
		query = query.Where("UUID = ? AND ORG_ID IN ?", UuidifyString(uuid), orgIdsToCheck)
	}

	result := query.First(&found)

	if result.Error != nil {
		return found, RepositoryDBErrorToApi(result.Error, &uuid)
	}
	return found, nil
}

func (r repositoryConfigDaoImpl) FetchByRepoUuid(ctx context.Context, orgID string, repoUuid string) (api.RepositoryResponse, error) {
	repoConfig := models.RepositoryConfiguration{}
	repo := api.RepositoryResponse{}

	result := r.db.WithContext(ctx).
		Preload("Repository").Preload("LastSnapshot").Preload("LastSnapshotTask").
		Joins("Inner join repositories on repositories.uuid = repository_configurations.repository_uuid").
		Where("Repositories.UUID = ? AND ORG_ID = ?", UuidifyString(repoUuid), orgID).
		First(&repoConfig)

	if result.Error != nil {
		return repo, RepositoryDBErrorToApi(result.Error, &repoUuid)
	}

	ModelToApiFields(repoConfig, &repo)
	return repo, nil
}

func (r repositoryConfigDaoImpl) FetchRepoUUIDsByURLs(ctx context.Context, orgID string, repoURLs []string) ([]string, error) {
	UUIDs := []string{}
	cleanedUrls := []string{}

	for _, url := range repoURLs {
		cleanedUrls = append(cleanedUrls, models.CleanupURL(url))
	}

	result := r.db.WithContext(ctx).
		Model(models.RepositoryConfiguration{}).
		Preload("Repository").Preload("LastSnapshot").Preload("LastSnapshotTask").
		Joins("Inner join repositories on repositories.uuid = repository_configurations.repository_uuid").
		Where("Repositories.URL IN (?) AND ORG_ID IN (?, ?, ?)", cleanedUrls, config.RedHatOrg, config.CommunityOrg, orgID).
		Pluck("repository_configurations.uuid", &UUIDs)

	if result.Error != nil {
		return []string{}, result.Error
	}
	if len(cleanedUrls) != len(UUIDs) {
		return []string{}, &ce.DaoError{NotFound: true, Message: "One or more repository URLs was invalid."}
	}

	return UUIDs, nil
}

func (r repositoryConfigDaoImpl) FetchWithoutOrgID(ctx context.Context, uuid string, includeSoftDel bool) (api.RepositoryResponse, error) {
	found := models.RepositoryConfiguration{}
	var repo api.RepositoryResponse
	result := r.db.WithContext(ctx)
	if includeSoftDel {
		result = result.Unscoped()
	}

	result = result.Preload("Repository").Preload("LastSnapshot").Preload("LastSnapshotTask").
		Where("UUID = ?", UuidifyString(uuid)).
		First(&found)

	if result.Error != nil {
		return repo, RepositoryDBErrorToApi(result.Error, &uuid)
	}
	ModelToApiFields(found, &repo)
	return repo, nil
}

// Update updates a RepositoryConfig with changed parameters.  Returns whether the url changed, and an error if updating failed
func (r repositoryConfigDaoImpl) Update(ctx context.Context, orgID, uuid string, repoParams api.RepositoryUpdateRequest) (bool, error) {
	var repo models.Repository
	var repoConfig models.RepositoryConfiguration
	var err error
	updatedUrl := false

	// We are updating the repo config & snapshots, so bundle in a transaction
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Setting "includeRedHatRepos" to false here to prevent updating red_hat repositories
		if repoConfig, err = r.fetchRepoConfig(ctx, orgID, uuid, false); err != nil {
			return err
		}
		ApiUpdateFieldsToModel(repoParams, &repoConfig, &repo)

		if repoConfig.Repository.Origin == config.OriginUpload && repoParams.URL != nil && *repoParams.URL != "" {
			return &ce.DaoError{BadValidation: true, Message: "Cannot set URL on upload repositories"}
		}
		if repoConfig.Repository.Origin == config.OriginUpload && (repoParams.Snapshot != nil && !*repoParams.Snapshot) {
			return &ce.DaoError{BadValidation: true, Message: "Snapshot must be true for upload repositories"}
		}

		// If URL is included in params, and not an upload repo, search for existing
		// Repository record, or create a new one.
		// Then replace existing Repository/RepoConfig association.
		if repoParams.URL != nil && repoConfig.Repository.Origin != config.OriginUpload {
			cleanedUrl := models.CleanupURL(*repoParams.URL)
			err = tx.FirstOrCreate(&repo, "url = ?", cleanedUrl).Error
			if err != nil {
				return RepositoryDBErrorToApi(err, nil)
			}
			repoConfig.RepositoryUUID = repo.UUID
			updatedUrl = repoConfig.Repository.URL != cleanedUrl
		}

		repoConfig.Repository = models.Repository{}
		if err := tx.Model(&repoConfig).Omit("LastSnapshot").Updates(repoConfig.MapForUpdate()).Error; err != nil {
			return RepositoryDBErrorToApi(err, nil)
		}

		repositoryResponse := api.RepositoryResponse{}
		ModelToApiFields(repoConfig, &repositoryResponse)

		event.SendNotification(
			orgID,
			event.RepositoryUpdated,
			[]event.RepositoryPayload{event.MapRepositoryPayload(repositoryResponse)},
		)
		return nil
	})
	if err != nil {
		return updatedUrl, err
	}

	repositoryResponse := api.RepositoryResponse{}
	ModelToApiFields(repoConfig, &repositoryResponse)

	event.SendNotification(
		orgID,
		event.RepositoryUpdated,
		[]event.RepositoryPayload{event.MapRepositoryPayload(repositoryResponse)},
	)

	repoConfig.Repository = models.Repository{}
	if err := r.db.WithContext(ctx).Model(&repoConfig).Omit("LastSnapshot").Updates(repoConfig.MapForUpdate()).Error; err != nil {
		return updatedUrl, RepositoryDBErrorToApi(err, nil)
	}

	return updatedUrl, nil
}

func (r repositoryConfigDaoImpl) InternalOnly_ResetFailedSnapshotCount(ctx context.Context, rcUuid string) error {
	res := r.db.WithContext(ctx).Model(models.RepositoryConfiguration{}).Where("uuid = ?", rcUuid).UpdateColumn("failed_snapshot_count", 0)
	if res.Error != nil {
		return fmt.Errorf("failed to update failed_snapshot_count: %w", res.Error)
	}
	return nil
}

func (r repositoryConfigDaoImpl) InternalOnly_IncrementFailedSnapshotCount(ctx context.Context, rcUuid string) error {
	res := r.db.WithContext(ctx).Exec("UPDATE repository_configurations SET failed_snapshot_count = failed_snapshot_count + 1  WHERE uuid = ? AND repository_configurations.deleted_at IS NULL", rcUuid)
	if res.Error != nil {
		return fmt.Errorf("failed to update failed_snapshot_count: %w", res.Error)
	}
	return nil
}

// UpdateLastSnapshotTask updates the RepositoryConfig with the latest SnapshotTask
func (r repositoryConfigDaoImpl) UpdateLastSnapshotTask(ctx context.Context, taskUUID string, orgID string, repoUUID string) error {
	var result *gorm.DB
	if taskUUID != "" {
		result = r.db.WithContext(ctx).Exec(`
			UPDATE repository_configurations 
			SET last_snapshot_task_uuid = ? 
			WHERE repository_configurations.org_id = ?
			AND repository_configurations.repository_uuid = ?`,
			taskUUID,
			orgID,
			repoUUID,
		)
	} else {
		result = r.db.WithContext(ctx).Exec(`
			UPDATE repository_configurations 
			SET last_snapshot_task_uuid = NULL 
			WHERE repository_configurations.org_id = ?
			AND repository_configurations.repository_uuid = ?`,
			orgID,
			repoUUID,
		)
	}

	if result.Error != nil {
		return result.Error
	}
	return nil
}

func (r repositoryConfigDaoImpl) UpdateLastSnapshot(ctx context.Context, orgID, repoConfigUUID, snapUUID string) error {
	result := r.db.WithContext(ctx).Exec(`
			UPDATE repository_configurations
			SET last_snapshot_uuid = ?
			WHERE repository_configurations.org_id = ?
			AND repository_configurations.uuid = ?`,
		snapUUID,
		orgID,
		repoConfigUUID,
	)

	if result.Error != nil {
		return result.Error
	}
	return nil
}

// SavePublicRepos saves a list of urls and marks them as "Public"
// This is meant for the list of repositories that are preloaded for all users.
func (r repositoryConfigDaoImpl) SavePublicRepos(ctx context.Context, urls []string) error {
	var repos []models.Repository
	rhUrls := []string{}
	externalUrls := []string{}
	for _, url := range urls {
		cleanedUrl := models.CleanupURL(url)
		if strings.Contains(url, "redhat") {
			rhUrls = append(rhUrls, cleanedUrl)
		} else {
			externalUrls = append(externalUrls, cleanedUrl)
		}
	}

	for i := 0; i < len(externalUrls); i++ {
		repos = append(repos, models.Repository{URL: models.CleanupURL(externalUrls[i]), Public: true})
	}
	for i := 0; i < len(rhUrls); i++ {
		repos = append(repos, models.Repository{URL: models.CleanupURL(rhUrls[i]), Public: true, Origin: config.OriginRedHat})
	}
	result := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "url"}, {Name: "origin"}},
		DoUpdates: clause.AssignmentColumns([]string{"public"}),
	}).Create(&repos)
	if result.Error != nil {
		return result.Error
	}

	cleanedUrls := append(externalUrls, rhUrls...)
	result = r.db.WithContext(ctx).Model(&models.Repository{}).Where("public = true and url not in (?)", cleanedUrls).Update("public", false)
	return result.Error
}

func (r repositoryConfigDaoImpl) SoftDelete(ctx context.Context, orgID string, uuid string) error {
	var repoConfig models.RepositoryConfiguration
	var err error

	err = r.db.WithContext(ctx).Unscoped().Where("uuid = ? AND org_id = ?", uuid, orgID).First(&repoConfig).Error
	if err != nil {
		return RepositoryDBErrorToApi(err, &uuid)
	}

	if !repoConfig.DeletedAt.Valid {
		err = r.db.WithContext(ctx).Delete(&repoConfig).Error
		if err != nil {
			return err
		}
	}

	repositoryResponse := api.RepositoryResponse{}
	ModelToApiFields(repoConfig, &repositoryResponse)

	event.SendNotification(
		orgID,
		event.RepositoryDeleted,
		[]event.RepositoryPayload{event.MapRepositoryPayload(repositoryResponse)},
	)

	return nil
}

func (r repositoryConfigDaoImpl) Delete(ctx context.Context, orgID string, uuid string) error {
	var repoConfig models.RepositoryConfiguration

	err := r.db.WithContext(ctx).Unscoped().Where("uuid = ? AND org_id = ?", UuidifyString(uuid), orgID).First(&repoConfig).Error
	if err != nil {
		return RepositoryDBErrorToApi(err, &uuid)
	}

	if err = r.db.WithContext(ctx).Unscoped().Delete(&repoConfig).Error; err != nil {
		return err
	}

	return nil
}

func (r repositoryConfigDaoImpl) BulkDelete(ctx context.Context, orgID string, uuids []string) []error {
	var responses []api.RepositoryResponse
	var errs []error

	_ = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		responses, errs = r.bulkDelete(ctx, tx, orgID, uuids)
		if len(errs) > 0 {
			err = errors.New("rollback bulk delete")
		}
		return err
	})

	if len(responses) > 0 {
		payloads := make([]event.RepositoryPayload, len(responses))
		for i := range responses {
			payloads[i] = event.MapRepositoryPayload(responses[i])
		}
		event.SendNotification(orgID, event.RepositoryDeleted, payloads)
	}

	return errs
}

func (r repositoryConfigDaoImpl) bulkDelete(ctx context.Context, tx *gorm.DB, orgID string, uuids []string) ([]api.RepositoryResponse, []error) {
	var dbErr error
	size := len(uuids)
	errors := make([]error, size)
	responses := make([]api.RepositoryResponse, size)
	const save = "beforedelete"

	tx.SavePoint(save)
	for i := 0; i < size; i++ {
		var err error
		var repoConfig models.RepositoryConfiguration

		if repoConfig, err = r.fetchRepoConfig(ctx, orgID, uuids[i], false); err != nil {
			dbErr = RepositoryDBErrorToApi(err, nil)
			errors[i] = dbErr
			tx.RollbackTo(save)
			continue
		}

		if err = tx.Delete(&repoConfig).Error; err != nil {
			dbErr = RepositoryDBErrorToApi(err, nil)
			errors[i] = dbErr
			tx.RollbackTo(save)
			continue
		}

		if dbErr == nil {
			ModelToApiFields(repoConfig, &responses[i])
		}
	}

	if dbErr == nil {
		return responses, []error{}
	} else {
		return []api.RepositoryResponse{}, errors
	}
}

func (r repositoryConfigDaoImpl) BulkExport(ctx context.Context, orgID string, reposToExport api.RepositoryExportRequest) ([]api.RepositoryExportResponse, error) {
	var repoConfigs []models.RepositoryConfiguration

	if err := r.validateRepositoryUUIDs(ctx, orgID, reposToExport.RepositoryUuids); err != nil {
		return []api.RepositoryExportResponse{}, err
	}

	result := r.db.WithContext(ctx).Model(&repoConfigs).
		Preload("Repository").
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Where("repository_configurations.uuid IN ? and (repository_configurations.org_id = ? or repository_configurations.org_id = ? or repository_configurations.org_id = ?)", reposToExport.RepositoryUuids, orgID, config.CommunityOrg, config.RedHatOrg).
		Order("repository_configurations.name asc").
		Find(&repoConfigs)
	if result.Error != nil {
		return []api.RepositoryExportResponse{}, result.Error
	}

	repos := make([]api.RepositoryExportResponse, len(repoConfigs))
	for i := 0; i < len(repoConfigs); i++ {
		ModelToExportRepoApi(repoConfigs[i], &repos[i])
	}

	return repos, nil
}

func (r repositoryConfigDaoImpl) validateRepositoryUUIDs(ctx context.Context, orgId string, uuids []string) error {
	var count int64
	resp := r.db.WithContext(ctx).Model(models.RepositoryConfiguration{}).Where("org_id = ? or org_id = ? or org_id = ?", orgId, config.CommunityOrg, config.RedHatOrg).Where("uuid in ?", UuidifyStrings(uuids)).Count(&count)
	if resp.Error != nil {
		return fmt.Errorf("could not query repository uuids: %w", resp.Error)
	}
	if count != int64(len(uuids)) {
		return &ce.DaoError{NotFound: true, Message: "One or more Repository UUIDs was invalid."}
	}
	return nil
}

func (r repositoryConfigDaoImpl) BulkImport(ctx context.Context, reposToImport []api.RepositoryRequest) ([]api.RepositoryImportResponse, []error) {
	var responses []api.RepositoryImportResponse
	var errs []error

	_ = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		responses, errs = r.bulkImport(tx.WithContext(ctx), reposToImport)
		if len(errs) > 0 {
			err = errors.New("rollback bulk import")
		}
		return err
	})

	return responses, errs
}

func (r repositoryConfigDaoImpl) bulkImport(tx *gorm.DB, reposToImport []api.RepositoryRequest) ([]api.RepositoryImportResponse, []error) {
	var dbErr error
	size := len(reposToImport)
	newRepoConfigs := make([]models.RepositoryConfiguration, size)
	newRepos := make([]models.Repository, size)
	responses := make([]api.RepositoryImportResponse, size)
	errorList := make([]error, size)
	tx.SavePoint("beforeimport")
	for i := range size {
		var existingRepo models.RepositoryConfiguration

		if reposToImport[i].Origin == nil {
			reposToImport[i].Origin = utils.Ptr(config.OriginExternal)
		}

		if reposToImport[i].URL != nil {
			isCustomEPEL := *reposToImport[i].Origin == config.OriginExternal && slices.Contains(config.EPELUrls, models.CleanupURL(*reposToImport[i].URL))
			if *reposToImport[i].Origin == config.OriginCommunity || isCustomEPEL {
				err := tx.
					Preload("Repository").
					Preload("LastSnapshot").
					Preload("LastSnapshotTask").
					Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
					Where("repositories.url = ? and repository_configurations.org_id = ?", models.CleanupURL(*reposToImport[i].URL), config.CommunityOrg).
					First(&existingRepo).Error
				if err != nil {
					if *reposToImport[i].Origin == config.OriginCommunity && errors.Is(err, gorm.ErrRecordNotFound) {
						dbErr = &ce.DaoError{BadValidation: true, Message: fmt.Sprintf("creating repositories with origin '%v' is not permitted", *reposToImport[i].Origin)}
						errorList[i] = dbErr
						tx.RollbackTo("beforeimport")
						continue
					}
					dbErr = RepositoryDBErrorToApi(err, nil)
					errorList[i] = dbErr
					tx.RollbackTo("beforeimport")
					continue
				}

				ModelToImportRepoApi(existingRepo, make([]map[string]any, 0), &responses[i])
				continue
			}
		}

		if !isCreatableOrigin(reposToImport[i].Origin) {
			dbErr = &ce.DaoError{BadValidation: true, Message: fmt.Sprintf("creating repositories with origin '%v' is not permitted", *reposToImport[i].Origin)}
			errorList[i] = dbErr
			tx.RollbackTo("beforeimport")
			continue
		}

		newRepoConfigs[i].OrgID = *reposToImport[i].OrgID
		newRepoConfigs[i].AccountID = *reposToImport[i].AccountID
		ApiFieldsToModel(reposToImport[i], &newRepoConfigs[i], &newRepos[i])

		if *reposToImport[i].Origin == config.OriginUpload {
			// try to import upload repository
			repo, exists, err := importUploadRepository(tx, reposToImport[i], newRepos[i], newRepoConfigs[i])
			if err != nil {
				dbErr = RepositoryDBErrorToApi(err, nil)
				errorList[i] = dbErr
				tx.RollbackTo("beforeimport")
				continue
			}
			// if it exists, check and add warnings
			var warnings []map[string]interface{}
			if exists {
				warnings = checkWarningsOnImport(repo, newRepoConfigs, i)
			} else {
				warnings = []map[string]interface{}{{
					"name":        repo.Name,
					"description": UploadRepositoryWarning,
				}}
			}
			ModelToImportRepoApi(repo, warnings, &responses[i])
			continue
		}

		newRepos[i].LastIntrospectionStatus = "Pending"
		var err error
		cleanedUrl := models.CleanupURL(newRepos[i].URL)
		// check for existing repo
		err = tx.
			Preload("Repository").
			Preload("LastSnapshot").
			Preload("LastSnapshotTask").
			Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
			Where("repositories.url = ? and (repository_configurations.org_id = ? or repository_configurations.org_id = ? or repository_configurations.org_id = ?)", cleanedUrl, newRepoConfigs[i].OrgID, config.CommunityOrg, config.RedHatOrg).
			First(&existingRepo).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			dbErr = RepositoryDBErrorToApi(err, nil)
			errorList[i] = dbErr
			tx.RollbackTo("beforeimport")
			continue
		}

		if err == nil {
			// repo with same URL already exists, check for mismatched fields and don't create repo
			warnings := checkWarningsOnImport(existingRepo, newRepoConfigs, i)
			ModelToImportRepoApi(existingRepo, warnings, &responses[i])
			responses[i].URL = newRepos[i].URL
		} else {
			// no existing repo, create (or find) repo and create repo config
			if err = tx.Where("url = ?", cleanedUrl).FirstOrCreate(&newRepos[i]).Error; err != nil {
				dbErr = RepositoryDBErrorToApi(err, nil)
				errorList[i] = dbErr
				tx.RollbackTo("beforeimport")
				continue
			}
			newRepoConfigs[i].RepositoryUUID = newRepos[i].UUID
			if err = tx.Create(&newRepoConfigs[i]).Error; err != nil {
				dbErr = RepositoryDBErrorToApi(err, nil)
				errorList[i] = dbErr
				tx.RollbackTo("beforeimport")
				continue
			}
			newRepoConfigs[i].Repository = newRepos[i] // Set repo on config for proper response values
			if dbErr == nil {
				ModelToImportRepoApi(newRepoConfigs[i], responses[i].Warnings, &responses[i])
				responses[i].URL = newRepos[i].URL
			}
		}
	}

	// If there are no errors at all, return empty error slice.
	// If there is at least 1 error, return empty response slice.
	if dbErr == nil {
		return responses, []error{}
	}
	return []api.RepositoryImportResponse{}, errorList
}

func importUploadRepository(tx *gorm.DB, repoToImport api.RepositoryRequest, newRepo models.Repository, newRepoConfig models.RepositoryConfiguration) (models.RepositoryConfiguration, bool, error) {
	// check if repo already exists
	var existingRepo models.RepositoryConfiguration
	err := tx.
		Where("repository_configurations.name = ? and repository_configurations.org_id = ?", repoToImport.Name, repoToImport.OrgID).
		First(&existingRepo).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return models.RepositoryConfiguration{}, false, err
	}
	// if it does, return the repo config
	if err == nil {
		return existingRepo, true, nil
	}
	// if it doesn't, create the repo and return the repo config
	if err := tx.Create(&newRepo).Error; err != nil {
		return models.RepositoryConfiguration{}, false, err
	}
	newRepoConfig.RepositoryUUID = newRepo.UUID
	newRepoConfig.Repository.Origin = *repoToImport.Origin
	newRepoConfig.Snapshot = true // upload repositories are always snapshot enabled
	if err := tx.Create(&newRepoConfig).Error; err != nil {
		return models.RepositoryConfiguration{}, false, err
	}
	return newRepoConfig, false, nil
}

func checkWarningsOnImport(existingRepo models.RepositoryConfiguration, newRepoConfigs []models.RepositoryConfiguration, index int) []map[string]interface{} {
	var warnings []map[string]interface{}
	if existingRepo.Repository.URL != "" {
		warnings = append(warnings, map[string]interface{}{
			"field":    "url",
			"existing": existingRepo.Repository.URL,
		})
	} else {
		warnings = append(warnings, map[string]interface{}{
			"field":    "name",
			"existing": existingRepo.Name,
		})
	}
	if existingRepo.Name != newRepoConfigs[index].Name {
		warnings = append(warnings, map[string]interface{}{
			"field":    "name",
			"existing": existingRepo.Name,
			"new":      newRepoConfigs[index].Name,
		})
	}
	if existingRepo.Arch != newRepoConfigs[index].Arch {
		warnings = append(warnings, map[string]interface{}{
			"field":    "distribution_arch",
			"existing": existingRepo.Arch,
			"new":      newRepoConfigs[index].Arch,
		})
	}
	sort.Strings(existingRepo.Versions)
	sort.Strings(newRepoConfigs[index].Versions)
	if !utils.SlicesEqual(existingRepo.Versions, newRepoConfigs[index].Versions) {
		warnings = append(warnings, map[string]interface{}{
			"field":    "distribution_versions",
			"existing": existingRepo.Versions,
			"new":      newRepoConfigs[index].Versions,
		})
	}
	if existingRepo.GpgKey != newRepoConfigs[index].GpgKey {
		warnings = append(warnings, map[string]interface{}{
			"field":    "gpg_key",
			"existing": existingRepo.GpgKey,
			"new":      newRepoConfigs[index].GpgKey,
		})
	}
	if existingRepo.MetadataVerification != newRepoConfigs[index].MetadataVerification {
		warnings = append(warnings, map[string]interface{}{
			"field":    "metadata_verification",
			"existing": existingRepo.MetadataVerification,
			"new":      newRepoConfigs[index].MetadataVerification,
		})
	}
	if existingRepo.ModuleHotfixes != newRepoConfigs[index].ModuleHotfixes {
		warnings = append(warnings, map[string]interface{}{
			"field":    "module_hotfixes",
			"existing": existingRepo.ModuleHotfixes,
			"new":      newRepoConfigs[index].ModuleHotfixes,
		})
	}
	if existingRepo.Snapshot != newRepoConfigs[index].Snapshot {
		warnings = append(warnings, map[string]interface{}{
			"field":    "snapshot",
			"existing": existingRepo.Snapshot,
			"new":      newRepoConfigs[index].Snapshot,
		})
	}
	return warnings
}

func ApiUpdateFieldsToModel(apiRepo api.RepositoryUpdateRequest, repoConfig *models.RepositoryConfiguration, repo *models.Repository) {
	if apiRepo.Name != nil {
		repoConfig.Name = *apiRepo.Name
	}
	if apiRepo.DistributionArch != nil {
		repoConfig.Arch = *apiRepo.DistributionArch
	}
	if apiRepo.DistributionVersions != nil {
		repoConfig.Versions = *apiRepo.DistributionVersions
	}
	if apiRepo.URL != nil {
		repo.URL = *apiRepo.URL
	}
	if apiRepo.GpgKey != nil {
		repoConfig.GpgKey = *apiRepo.GpgKey
	}
	if apiRepo.MetadataVerification != nil {
		repoConfig.MetadataVerification = *apiRepo.MetadataVerification
	}
	if apiRepo.ModuleHotfixes != nil {
		repoConfig.ModuleHotfixes = *apiRepo.ModuleHotfixes
	}
	if apiRepo.Snapshot != nil {
		repoConfig.Snapshot = *apiRepo.Snapshot
	}
}

func ApiFieldsToModel(apiRepo api.RepositoryRequest, repoConfig *models.RepositoryConfiguration, repo *models.Repository) {
	// Origin can only be set on creation, cannot be changed
	if repoConfig.UUID == "" {
		if apiRepo.Origin != nil {
			repo.Origin = *apiRepo.Origin
		}
	}

	// copied from ApiUpdateFieldsToModel
	if apiRepo.Name != nil {
		repoConfig.Name = *apiRepo.Name
	}
	if apiRepo.DistributionArch != nil {
		repoConfig.Arch = *apiRepo.DistributionArch
	}
	if apiRepo.DistributionVersions != nil {
		repoConfig.Versions = *apiRepo.DistributionVersions
	}
	if apiRepo.URL != nil {
		repo.URL = *apiRepo.URL
	}
	if apiRepo.GpgKey != nil {
		repoConfig.GpgKey = *apiRepo.GpgKey
	}
	if apiRepo.MetadataVerification != nil {
		repoConfig.MetadataVerification = *apiRepo.MetadataVerification
	}
	if apiRepo.ModuleHotfixes != nil {
		repoConfig.ModuleHotfixes = *apiRepo.ModuleHotfixes
	}
	if apiRepo.Snapshot != nil {
		repoConfig.Snapshot = *apiRepo.Snapshot
	}
}

func ModelToApiFields(repoConfig models.RepositoryConfiguration, apiRepo *api.RepositoryResponse) {
	apiRepo.UUID = repoConfig.UUID
	apiRepo.PackageCount = repoConfig.Repository.PackageCount
	apiRepo.BuildCount = repoConfig.Repository.BuildCount
	apiRepo.VersionCount = repoConfig.Repository.VersionCount
	apiRepo.Origin = repoConfig.Repository.Origin
	apiRepo.ContentType = repoConfig.Repository.ContentType
	apiRepo.URL = repoConfig.Repository.URL
	apiRepo.Name = repoConfig.Name
	apiRepo.DistributionVersions = repoConfig.Versions
	apiRepo.DistributionArch = repoConfig.Arch
	apiRepo.AccountID = repoConfig.AccountID
	apiRepo.OrgID = repoConfig.OrgID
	apiRepo.Status = combineIntrospectionAndSnapshotStatuses(&repoConfig, &repoConfig.Repository)
	apiRepo.LastIntrospectionStatus = repoConfig.Repository.LastIntrospectionStatus
	apiRepo.GpgKey = repoConfig.GpgKey
	apiRepo.MetadataVerification = repoConfig.MetadataVerification
	apiRepo.ModuleHotfixes = repoConfig.ModuleHotfixes
	apiRepo.FailedIntrospectionsCount = repoConfig.Repository.FailedIntrospectionsCount
	apiRepo.RepositoryUUID = repoConfig.RepositoryUUID
	apiRepo.Snapshot = repoConfig.Snapshot
	apiRepo.Label = repoConfig.Label
	apiRepo.FeatureName = repoConfig.FeatureName
	apiRepo.FailedSnapshotCount = int(repoConfig.FailedSnapshotCount)
	apiRepo.ExtendedRelease = repoConfig.ExtendedRelease
	apiRepo.ExtendedReleaseVersion = repoConfig.ExtendedReleaseVersion
	apiRepo.Partner = repoConfig.Partner
	apiRepo.SecurityLevel = repoConfig.Repository.SecurityLevel
	apiRepo.PublishedDistURL = repoConfig.Repository.PublishedDistURL
	apiRepo.PublishedDistBasePath = repoConfig.Repository.PublishedDistBasePath
	apiRepo.LastImportRepositoryVersion = repoConfig.LastImportRepositoryVersion

	apiRepo.LastSnapshotUUID = repoConfig.LastSnapshotUUID
	if repoConfig.LastSnapshot != nil {
		apiRepo.LastSnapshot = &api.SnapshotResponse{
			UUID:              repoConfig.LastSnapshot.UUID,
			CreatedAt:         repoConfig.LastSnapshot.CreatedAt,
			ContentCounts:     repoConfig.LastSnapshot.ContentCounts,
			AddedCounts:       repoConfig.LastSnapshot.AddedCounts,
			RemovedCounts:     repoConfig.LastSnapshot.RemovedCounts,
			RepositoryPath:    repoConfig.LastSnapshot.RepositoryPath,
			PublicationHref:   repoConfig.LastSnapshot.PublicationHref,
			RepositoryUUID:    repoConfig.UUID,
			RepositoryName:    repoConfig.Name,
			DetectedOSVersion: repoConfig.LastSnapshot.DetectedOSVersion,
			Published:         repoConfig.LastSnapshot.Published,
		}
	}

	apiRepo.LastSnapshotTaskUUID = repoConfig.LastSnapshotTaskUUID
	if repoConfig.LastSnapshotTask != nil {
		apiRepo.LastSnapshotTask = &api.TaskInfoResponse{
			UUID:       repoConfig.LastSnapshotTaskUUID,
			Status:     repoConfig.LastSnapshotTask.Status,
			Typename:   repoConfig.LastSnapshotTask.Typename,
			OrgId:      repoConfig.LastSnapshotTask.OrgId,
			ObjectType: config.ObjectTypeRepository,
			ObjectUUID: repoConfig.UUID,
			ObjectName: repoConfig.Name,
		}
		if repoConfig.LastSnapshotTask.Started != nil {
			apiRepo.LastSnapshotTask.CreatedAt = repoConfig.LastSnapshotTask.Started.Format(time.RFC3339)
		}
		if repoConfig.LastSnapshotTask.Finished != nil {
			apiRepo.LastSnapshotTask.EndedAt = repoConfig.LastSnapshotTask.Finished.Format(time.RFC3339)
		}
		if repoConfig.LastSnapshotTask.Error != nil {
			apiRepo.LastSnapshotTask.Error = *repoConfig.LastSnapshotTask.Error
		}
	}

	if repoConfig.Repository.LastIntrospectionTime != nil {
		apiRepo.LastIntrospectionTime = repoConfig.Repository.LastIntrospectionTime.Format(time.RFC3339)
	}
	if repoConfig.Repository.LastIntrospectionSuccessTime != nil {
		apiRepo.LastIntrospectionSuccessTime = repoConfig.Repository.LastIntrospectionSuccessTime.Format(time.RFC3339)
	}
	if repoConfig.Repository.LastIntrospectionUpdateTime != nil {
		apiRepo.LastIntrospectionUpdateTime = repoConfig.Repository.LastIntrospectionUpdateTime.Format(time.RFC3339)
	}
	if repoConfig.Repository.LastIntrospectionError != nil {
		apiRepo.LastIntrospectionError = *repoConfig.Repository.LastIntrospectionError
	}
}

func ModelToExportRepoApi(model models.RepositoryConfiguration, resp *api.RepositoryExportResponse) {
	resp.URL = model.Repository.URL
	resp.Name = model.Name
	resp.DistributionVersions = model.Versions
	resp.DistributionArch = model.Arch
	resp.GpgKey = model.GpgKey
	resp.MetadataVerification = model.MetadataVerification
	resp.ModuleHotfixes = model.ModuleHotfixes
	resp.Origin = model.Repository.Origin
	resp.Snapshot = model.Snapshot
}

func ModelToImportRepoApi(model models.RepositoryConfiguration, warnings []map[string]interface{}, resp *api.RepositoryImportResponse) {
	ModelToApiFields(model, &resp.RepositoryResponse)
	if warnings != nil {
		resp.Warnings = warnings
	} else {
		resp.Warnings = []map[string]interface{}{}
	}
}

// applyPartnerResponseOverrides masks a foreign partner repo as a community repo
// and ensures LastSnapshot points to the latest published snapshot.
func applyPartnerResponseOverrides(ctx context.Context, db *gorm.DB, repoConfigs []models.RepositoryConfiguration, viewerOrgID string) {
	for i := range repoConfigs {
		if !IsForeignPartnerView(repoConfigs[i], viewerOrgID) {
			continue
		}
		repoConfigs[i].Repository.Origin = config.OriginCommunity
		repoConfigs[i].OrgID = config.CommunityOrg
		repoConfigs[i].AccountID = ""

		if repoConfigs[i].LastSnapshot != nil && repoConfigs[i].LastSnapshot.Published {
			if pkgCount, ok := repoConfigs[i].LastSnapshot.ContentCounts["rpm.package"]; ok {
				repoConfigs[i].Repository.PackageCount = int(pkgCount)
			}
			continue
		}
		var snap models.Snapshot
		err := db.WithContext(ctx).
			Where("repository_configuration_uuid = ? AND published = true AND deleted_at IS NULL", repoConfigs[i].UUID).
			Order("created_at DESC").
			First(&snap).Error
		if err != nil {
			repoConfigs[i].LastSnapshotUUID = ""
			repoConfigs[i].LastSnapshot = nil
			continue
		}
		if pkgCount, ok := snap.ContentCounts["rpm.package"]; ok {
			repoConfigs[i].Repository.PackageCount = int(pkgCount)
		}
		repoConfigs[i].LastSnapshotUUID = snap.UUID
		repoConfigs[i].LastSnapshot = &snap
	}
}

// Converts the database models to our response objects
func convertToResponses(repoConfigs []models.RepositoryConfiguration, pulpContentPath string) []api.RepositoryResponse {
	repos := make([]api.RepositoryResponse, len(repoConfigs))
	for i := 0; i < len(repoConfigs); i++ {
		ModelToApiFields(repoConfigs[i], &repos[i])
		if repoConfigs[i].LastSnapshot != nil {
			repos[i].LastSnapshot.URL = pulpContentURL(pulpContentPath, repos[i].LastSnapshot.RepositoryPath)
			repos[i].LatestSnapshotURL = pulpContentURL(pulpContentPath,
				fmt.Sprintf("%v/%v/%v", strings.Split(repos[i].LastSnapshot.RepositoryPath, "/")[0], repos[i].UUID, "latest"))
		}
	}
	return repos
}

func isTimeout(err error) bool {
	timeout, ok := err.(interface {
		Timeout() bool
	})
	if ok && timeout.Timeout() {
		return true
	}
	return false
}

func (r repositoryConfigDaoImpl) InternalOnly_RefreshPredefinedSnapshotRepo(ctx context.Context, request api.RepositoryRequest, label string, featureName string) (*api.RepositoryResponse, error) {
	newRepoConfig := models.RepositoryConfiguration{}
	newRepo := models.Repository{}

	request.URL = utils.Ptr(models.CleanupURL(*request.URL))
	ApiFieldsToModel(request, &newRepoConfig, &newRepo)

	switch newRepo.Origin {
	case config.OriginRedHat:
		newRepoConfig.OrgID = config.RedHatOrg
	case config.OriginCommunity:
		newRepoConfig.OrgID = config.CommunityOrg
	default:
		return nil, &ce.DaoError{BadValidation: true, Message: "Snapshotted repositories must have origin set to 'red_hat' or 'community' not: " + newRepo.Origin}
	}

	newRepoConfig.Label = label
	newRepoConfig.FeatureName = featureName
	if request.ExtendedRelease != nil {
		newRepoConfig.ExtendedRelease = *request.ExtendedRelease
	}
	if request.ExtendedReleaseVersion != nil {
		newRepoConfig.ExtendedReleaseVersion = *request.ExtendedReleaseVersion
	}
	newRepo.Public = true // Ensure all RH repos can be searched

	result := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "url"}, {Name: "origin"}},
		DoUpdates: clause.AssignmentColumns([]string{"public"}),
	}).Create(&newRepo)
	if result.Error != nil {
		return nil, result.Error
	}

	// If the repo was not updated, we have to load it to get an accurate uuid
	newRepo = models.Repository{}
	result = r.db.WithContext(ctx).Where("URL = ? and origin = ?", request.URL, request.Origin).First(&newRepo)
	if result.Error != nil {
		return nil, result.Error
	}

	newRepoConfig.RepositoryUUID = newRepo.UUID

	result = r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:     []clause.Column{{Name: "repository_uuid"}, {Name: "org_id"}},
		TargetWhere: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: "deleted_at", Value: nil}}},
		DoUpdates:   clause.AssignmentColumns([]string{"name", "arch", "versions", "gpg_key", "label", "feature_name", "extended_release", "extended_release_version"}),
	}).
		Create(&newRepoConfig)
	if result.Error != nil {
		return nil, result.Error
	}
	var created api.RepositoryResponse
	newRepoConfig.Repository = newRepo
	ModelToApiFields(newRepoConfig, &created)
	return &created, nil
}

// coprCatalogUpdateColumns are the columns the catalog importer owns on a repository configuration
// it upserts. copr_repository_href is deliberately excluded: it belongs to the Kafka build-end path
// (pkg/tasks/create_partner_snapshot.go) and must never be clobbered by a catalog refresh.
var coprCatalogUpdateColumns = []string{
	"name", "arch", "versions", "gpg_key", "extended_release", "extended_release_version",
	"partner", "copr_project_id", "copr_chroot",
}

// InternalOnly_UpsertCoprCatalogRepo creates or refreshes a repository configuration materialized
// from the Copr partner-repositories catalog, identified by (org_id, copr_project_id, copr_chroot).
func (r repositoryConfigDaoImpl) InternalOnly_UpsertCoprCatalogRepo(ctx context.Context, request api.RepositoryRequest, coprProjectID string, coprChroot string) (*api.RepositoryResponse, error) {
	newRepoConfig := models.RepositoryConfiguration{}
	newRepo := models.Repository{}
	ApiFieldsToModel(request, &newRepoConfig, &newRepo)

	orgID := config.Get().Clients.Pulp.CoprOrgID
	newRepoConfig.OrgID = orgID
	newRepoConfig.CoprProjectID = coprProjectID
	newRepoConfig.CoprChroot = coprChroot
	newRepoConfig.Partner = true

	// Exact match on (org_id, copr_project_id, copr_chroot).
	var existing models.RepositoryConfiguration
	err := r.db.WithContext(ctx).
		Where("org_id = ? AND copr_project_id = ? AND copr_chroot = ? AND deleted_at IS NULL", orgID, coprProjectID, coprChroot).
		First(&existing).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	var resultUUID string
	if err == nil {
		resultUUID = existing.UUID
		err = r.db.WithContext(ctx).Model(&models.RepositoryConfiguration{}).
			Where("uuid = ?", existing.UUID).
			UpdateColumns(map[string]any{
				"name":            newRepoConfig.Name,
				"arch":            newRepoConfig.Arch,
				"versions":        newRepoConfig.Versions,
				"gpg_key":         newRepoConfig.GpgKey,
				"partner":         true,
				"copr_project_id": coprProjectID,
				"copr_chroot":     coprChroot,
			}).Error
		if err != nil {
			return nil, RepositoryDBErrorToApi(err, &existing.UUID)
		}
	} else {
		// No existing row at all: create a fresh upload-origin Repository (blank URL is valid for
		// upload origin) plus its config. The OnConflict clause only guards against a concurrent
		// importer run or build-end task racing to create the same row; the index predicate must
		// match the partial unique index exactly for Postgres to use it as the conflict target.
		newRepo.Origin = config.OriginUpload
		newRepo.ContentType = config.ContentTypeRpm
		if err := r.db.WithContext(ctx).Create(&newRepo).Error; err != nil {
			return nil, RepositoryDBErrorToApi(err, nil)
		}
		newRepoConfig.RepositoryUUID = newRepo.UUID

		result := r.db.WithContext(ctx).Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "org_id"}, {Name: "copr_project_id"}, {Name: "copr_chroot"}},
			TargetWhere: clause.Where{Exprs: []clause.Expression{
				clause.Expr{SQL: "copr_project_id IS NOT NULL AND copr_chroot IS NOT NULL AND deleted_at IS NULL"},
			}},
			DoUpdates: clause.AssignmentColumns(coprCatalogUpdateColumns),
		}).Create(&newRepoConfig)
		if result.Error != nil {
			return nil, RepositoryDBErrorToApi(result.Error, nil)
		}
		resultUUID = newRepoConfig.UUID
	}

	refreshed, err := r.fetchRepoConfig(ctx, orgID, resultUUID, false)
	if err != nil {
		return nil, err
	}
	responses := convertToResponses([]models.RepositoryConfiguration{refreshed}, "")
	return &responses[0], nil
}

func (r repositoryConfigDaoImpl) InternalOnly_RefreshLightwellRepo(ctx context.Context, orgID string, name string, securityLevel string, contentType string, publishedDistURL string, basePath string, featureName string) (*api.RepositoryResponse, error) {
	newRepo := models.Repository{
		Origin:                  config.OriginLightwell,
		ContentType:             contentType,
		SecurityLevel:           securityLevel,
		PublishedDistURL:        publishedDistURL,
		PublishedDistBasePath:   basePath,
		LastIntrospectionStatus: config.StatusValid,
	}

	result := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "published_distribution_url"}, {Name: "origin"}},
		DoUpdates: clause.AssignmentColumns([]string{"content_type", "security_level", "published_distribution_url", "published_distribution_base_path"}),
	}).Create(&newRepo)
	if result.Error != nil {
		return nil, result.Error
	}

	newRepo = models.Repository{}
	result = r.db.WithContext(ctx).Where("published_distribution_url = ? AND origin = ?", models.CleanupURL(publishedDistURL), config.OriginLightwell).First(&newRepo)
	if result.Error != nil {
		return nil, result.Error
	}

	newRepoConfig := models.RepositoryConfiguration{
		Name:           name,
		OrgID:          orgID,
		RepositoryUUID: newRepo.UUID,
		Snapshot:       false,
		FeatureName:    featureName,
	}

	result = r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:     []clause.Column{{Name: "repository_uuid"}, {Name: "org_id"}},
		TargetWhere: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: "deleted_at", Value: nil}}},
		DoUpdates:   clause.AssignmentColumns([]string{"name", "feature_name"}),
	}).Create(&newRepoConfig)
	if result.Error != nil {
		return nil, result.Error
	}

	var created api.RepositoryResponse
	newRepoConfig.Repository = newRepo
	ModelToApiFields(newRepoConfig, &created)
	return &created, nil
}

func (r repositoryConfigDaoImpl) ValidateParameters(ctx context.Context, orgId string, params api.RepositoryValidationRequest, excludedUUIDS []string) (api.RepositoryValidationResponse, error) {
	var (
		err      error
		response api.RepositoryValidationResponse
	)

	response.Name = api.GenericAttributeValidationResponse{}
	if params.Name == nil {
		response.Name.Skipped = true
	} else {
		err = r.validateName(ctx, orgId, *params.Name, &response.Name, excludedUUIDS)
		if err != nil {
			return response, err
		}
	}

	response.URL = api.UrlValidationResponse{}
	if params.URL == nil {
		response.URL.Skipped = true
	} else {
		url := models.CleanupURL(*params.URL)
		err = r.validateUrl(ctx, orgId, url, &response, excludedUUIDS)
		if err != nil {
			return response, err
		}
		if response.URL.Valid {
			r.yumRepo.Configure(yum.YummySettings{URL: &url, Client: http.DefaultClient})
			r.validateMetadataPresence(ctx, &response)
			if response.URL.MetadataPresent {
				r.checkSignaturePresent(ctx, &params, &response)
			}
		}
	}
	return response, err
}

func (r repositoryConfigDaoImpl) validateName(ctx context.Context, orgId string, name string, response *api.GenericAttributeValidationResponse, excludedUUIDS []string) error {
	if name == "" {
		response.Valid = false
		response.Error = "Name cannot be blank"
		return nil
	}

	found := models.RepositoryConfiguration{}
	query := r.db.WithContext(ctx).Where("name = ? AND ORG_ID = ?", name, orgId)
	if len(excludedUUIDS) != 0 {
		query = query.Where("repository_configurations.uuid NOT IN ?", UuidifyStrings(excludedUUIDS))
	}
	if err := query.Find(&found).Error; err != nil {
		response.Valid = false
		return RepositoryDBErrorToApi(err, nil)
	}

	if found.UUID != "" {
		response.Valid = false
		response.Error = fmt.Sprintf("A repository with the name '%s' already exists.", name)
		return nil
	}

	response.Valid = true
	return nil
}

func (r repositoryConfigDaoImpl) validateUrl(ctx context.Context, orgId string, url string, response *api.RepositoryValidationResponse, excludedUUIDS []string) error {
	if url == "" {
		response.URL.Valid = false
		response.URL.Error = "URL cannot be blank"
		return nil
	}

	var sharedURLs []string
	err := r.db.WithContext(ctx).Model(&models.RepositoryConfiguration{}).Preload("Repository").
		Select("repositories.url").
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Where("repository_configurations.org_id in ?", []string{config.CommunityOrg, config.RedHatOrg}).
		Where("URL = ?", url).Find(&sharedURLs).Error
	if err != nil {
		response.URL.Valid = false
		return RepositoryDBErrorToApi(err, nil)
	}

	if slices.Contains(sharedURLs, url) {
		response.URL.Valid = false
		var errMsg string
		if strings.Contains(url, "redhat") {
			errMsg = "Red Hat"
		} else {
			errMsg = "Community"
		}
		errMsg += " repository with this URL already exists"
		response.URL.Error = errMsg
		return nil
	}

	found := models.RepositoryConfiguration{}

	query := r.db.WithContext(ctx).Preload("Repository").Preload("LastSnapshot").Preload("LastSnapshotTask").
		Joins("inner join repositories on repository_configurations.repository_uuid = repositories.uuid").
		Where("Repositories.URL = ? AND ORG_ID = ?", url, orgId)

	if len(excludedUUIDS) != 0 {
		query = query.Where("repository_configurations.uuid NOT IN ?", UuidifyStrings(excludedUUIDS))
	}

	if err := query.Find(&found).Error; err != nil {
		response.URL.Valid = false
		return RepositoryDBErrorToApi(err, nil)
	}

	if found.UUID != "" {
		response.URL.Valid = false
		response.URL.Error = fmt.Sprintf("A repository with the URL '%s' already exists.", url)
		return nil
	}

	containsWhitespace := strings.ContainsAny(strings.TrimSpace(url), " \t\n\v\r\f")
	if containsWhitespace {
		response.URL.Valid = false
		response.URL.Error = "URL cannot contain whitespace."
		return nil
	}

	response.URL.Valid = true
	return nil
}

func (r repositoryConfigDaoImpl) validateMetadataPresence(ctx context.Context, response *api.RepositoryValidationResponse) {
	_, code, err := r.yumRepo.Repomd(ctx)
	if err != nil {
		response.URL.HTTPCode = code
		if isTimeout(err) {
			response.URL.Error = fmt.Sprintf("Error fetching YUM metadata: %s", "Timeout occurred")
		} else {
			response.URL.Error = fmt.Sprintf("Error fetching YUM metadata: %s", err.Error())
		}
		response.URL.MetadataPresent = false
	} else {
		response.URL.HTTPCode = code
		response.URL.MetadataPresent = code >= 200 && code < 300
	}
}

func (r repositoryConfigDaoImpl) checkSignaturePresent(ctx context.Context, request *api.RepositoryValidationRequest, response *api.RepositoryValidationResponse) {
	if request.GPGKey == nil || *request.GPGKey == "" {
		response.GPGKey.Skipped = true
		response.GPGKey.Valid = true
	} else {
		_, err := LoadGpgKey(request.GPGKey)
		if err == nil {
			response.GPGKey.Valid = true
		} else {
			response.GPGKey.Valid = false
			response.GPGKey.Error = fmt.Sprintf("Error loading GPG Key: %s.  Is this a valid GPG Key?", err.Error())
		}
	}

	sig, _, err := r.yumRepo.Signature(ctx)
	if err != nil || sig == nil {
		response.URL.MetadataSignaturePresent = false
	} else {
		response.URL.MetadataSignaturePresent = true
		if response.GPGKey.Valid && !response.GPGKey.Skipped && request.MetadataVerification { // GPG key is valid & signature present, so validate the signature
			sigErr := ValidateSignature(ctx, r.yumRepo, request.GPGKey)
			if sigErr == nil {
				response.GPGKey.Valid = true
			} else if response.GPGKey.Error == "" {
				response.GPGKey.Valid = false
				response.GPGKey.Error = fmt.Sprintf("Error validating signature: %s. Is this the correct GPG Key?", sigErr.Error())
			}
		}
	}
}

func combineIntrospectionAndSnapshotStatuses(repoConfig *models.RepositoryConfiguration, repo *models.Repository) string {
	// Return introspection status if snapshotting is turned off
	if !repoConfig.Snapshot {
		return repo.LastIntrospectionStatus
	}

	switch repo.LastIntrospectionStatus {
	case config.StatusPending:
		if repoConfig.LastSnapshotTask == nil || repoConfig.LastSnapshotTask.Status == config.TaskStatusRunning || repoConfig.LastSnapshotTask.Status == config.TaskStatusPending || repoConfig.LastSnapshotTask.Status == config.TaskStatusCompleted {
			// Both introspection and snapshot are pending / running or introspection is pending and snapshot has completed
			return config.StatusPending
		}
	case config.StatusUnavailable:
		if repoConfig.LastSnapshotTask == nil {
			return config.StatusUnavailable
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusFailed {
			if repoConfig.LastSnapshotUUID == "" {
				// Introspection unavailable, last snapshot failed, and repo has no previous snapshots
				return config.StatusInvalid
			} else {
				// Introspection unavailable, last snapshot failed, and repo has previous snapshots
				return config.StatusUnavailable
			}
		} else {
			return config.StatusUnavailable
		}
	case config.StatusInvalid:
		if repoConfig.LastSnapshotTask == nil {
			return config.StatusInvalid
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusCompleted {
			// Introspection failed, snapshot successful
			return config.StatusInvalid
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusFailed && repoConfig.LastSnapshotUUID != "" {
			// Both introspection and snapshot failed and repo has previous snapshots
			return config.StatusUnavailable
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusFailed && repoConfig.LastSnapshotUUID == "" {
			// Introspection failed (never succeeded), last snapshot failed, and repo has no previous snapshots
			return config.StatusInvalid
		}
	case config.StatusValid:
		if repoConfig.LastSnapshotTask == nil {
			return config.StatusValid
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusCompleted {
			// Introspection and snapshot successful
			return config.StatusValid
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusRunning || repoConfig.LastSnapshotTask.Status == config.TaskStatusPending {
			// Introspection successful, snapshot is running
			return config.StatusPending
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusFailed && repoConfig.LastSnapshotUUID != "" {
			// Introspection successful, last snapshot has failed, and repo has previous snapshots
			return config.StatusUnavailable
		} else if repoConfig.LastSnapshotTask.Status == config.TaskStatusFailed && repoConfig.LastSnapshotUUID == "" {
			// Introspection successful, last snapshot failed, and repo has no previous snapshots
			return config.StatusInvalid
		}
	}

	return "Unknown"
}

func LoadGpgKey(gpgKey *string) (openpgp.EntityList, error) {
	var keyRing, entity openpgp.EntityList
	var err error

	gpgKeys, err := readGpgKeys(gpgKey)
	if err != nil {
		return nil, err
	}
	for _, k := range gpgKeys {
		entity, err = openpgp.ReadArmoredKeyRing(strings.NewReader(k))
		if err != nil {
			return nil, err
		}
		keyRing = append(keyRing, entity[0])
	}
	return keyRing, nil
}

// readGpgKeys openpgp.ReadArmoredKeyRing does not correctly parse multiple gpg keys from one file.
// This is a work around that returns a list of gpgKey strings to be passed individually
// to openpgp.ReadArmoredKeyRing
func readGpgKeys(gpgKey *string) ([]string, error) {
	if gpgKey == nil {
		return nil, fmt.Errorf("gpg key cannot be nil")
	}
	const EndGpgKey = "-----END PGP PUBLIC KEY BLOCK-----"
	var gpgKeys []string
	gpgKeyCopy := *gpgKey

	for {
		val := strings.Index(gpgKeyCopy, EndGpgKey)
		if val == -1 {
			break
		}
		gpgKeys = append(gpgKeys, gpgKeyCopy[:val+len(EndGpgKey)])
		gpgKeyCopy = gpgKeyCopy[val+len(EndGpgKey):]
	}

	if len(gpgKeys) == 0 {
		return nil, fmt.Errorf("no gpg key was found")
	}
	return gpgKeys, nil
}

func ValidateSignature(ctx context.Context, repo yum.YumRepository, gpgKey *string) error {
	keyRing, err := LoadGpgKey(gpgKey)
	if err != nil {
		return err
	}

	repomd, _, _ := repo.Repomd(ctx)
	signedFileString := repomd.RepomdString
	sig, _, _ := repo.Signature(ctx)
	_, err = openpgp.CheckArmoredDetachedSignature(keyRing, strings.NewReader(*signedFileString), strings.NewReader(*sig), nil)
	if err != nil {
		return err
	}
	return nil
}

func (r repositoryConfigDaoImpl) InternalOnly_FetchRepoConfigsForTemplate(ctx context.Context, template models.Template) ([]models.RepositoryConfiguration, error) {
	var repoConfigUUIDs = make([]string, 0)
	var repoConfigs []models.RepositoryConfiguration

	for _, trc := range template.TemplateRepositoryConfigurations {
		repoConfigUUIDs = append(repoConfigUUIDs, trc.RepositoryConfigurationUUID)
	}

	err := r.db.WithContext(ctx).
		Preload("Repository").
		Where("uuid IN ?", repoConfigUUIDs).
		Find(&repoConfigs).
		Error
	if err != nil {
		return nil, err
	}

	return repoConfigs, nil
}

func (r repositoryConfigDaoImpl) SetPartnerRepo(ctx context.Context, repoConfigUUID string, partner bool) error {
	var repoConfig models.RepositoryConfiguration
	err := r.db.WithContext(ctx).
		Preload("Repository").
		Where("uuid = ?", repoConfigUUID).
		First(&repoConfig).Error
	if err != nil {
		return RepositoryDBErrorToApi(err, &repoConfigUUID)
	}
	if repoConfig.Repository.Origin != config.OriginUpload {
		return &ce.DaoError{BadValidation: true, Message: "Only upload repositories can be marked as partner"}
	}
	if !partner {
		hasPublished, err := HasPublishedSnapshot(ctx, r.db, repoConfigUUID)
		if err != nil {
			return err
		}
		if hasPublished {
			return &ce.DaoError{BadValidation: true,
				Message: "Cannot unmark partner while published snapshots exist; unpublish all snapshots first"}
		}
	}
	return r.db.WithContext(ctx).Model(&repoConfig).Omit("Repository").Update("partner", partner).Error
}

func lightwellImportContentTypes(ecosystems []string) []string {
	if len(ecosystems) == 0 {
		return []string{config.ContentTypeMaven, config.ContentTypePython, config.ContentTypeNpm}
	}
	return ecosystems
}

func sqlPlaceholders(n int) string {
	return strings.Repeat("?,", n-1) + "?"
}

func (r repositoryConfigDaoImpl) InternalOnly_ListLightwellReposToImport(ctx context.Context, filter LightwellRepoImportFilter) ([]LightwellRepoToImport, error) {
	contentTypes := lightwellImportContentTypes(filter.Ecosystems)
	args := []any{config.LightwellOrg, config.LightwellDemoOrg}
	for _, contentType := range contentTypes {
		args = append(args, contentType)
	}
	args = append(args, filter.Name, filter.Name)

	var out []LightwellRepoToImport
	rows, err := r.db.WithContext(ctx).Raw(fmt.Sprintf(`
		SELECT
			rc.uuid,
			rc.org_id,
			rc.name,
			r.content_type,
			COALESCE(r.published_distribution_base_path, ''),
			COALESCE(rc.last_import_repository_version, ''),
			COALESCE(rc.package_import_forced_at, ''),
			r.uuid,
			r.package_count,
			r.build_count,
			r.version_count
		FROM repository_configurations rc
		JOIN repositories r ON r.uuid = rc.repository_uuid
		WHERE rc.org_id IN (?, ?)
			AND r.content_type IN (%s)
			AND rc.deleted_at IS NULL
			AND (? = '' OR lower(rc.name) = lower(?))
	`, sqlPlaceholders(len(contentTypes))), args...).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var item LightwellRepoToImport
		if err := rows.Scan(&item.RepoConfigUUID, &item.OrgID, &item.Name,
			&item.ContentType, &item.BasePath, &item.LastImportRepositoryVersion, &item.PackageImportForcedAt,
			&item.RepositoryUUID, &item.PackageCount, &item.BuildCount, &item.VersionCount); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r repositoryConfigDaoImpl) InternalOnly_UpdateLastImportRepositoryVersion(ctx context.Context, repoConfigUUID string, versionHref string, forceRequest string) error {
	updates := map[string]any{
		"last_import_repository_version": versionHref,
	}
	if forceRequest != "" {
		updates["package_import_forced_at"] = forceRequest
	}
	return r.db.WithContext(ctx).
		Model(&models.RepositoryConfiguration{}).
		Where("uuid = ?", repoConfigUUID).
		UpdateColumns(updates).Error
}

// InternalOnly_UpdateCoprMetadata sets the Copr identity columns on a repository configuration.
// coprChroot may be empty (e.g. for repos discovered before Copr sent chroot information). Two
// concurrent builds racing to adopt the same (org_id, copr_project_id, copr_chroot) return a
// DaoError with AlreadyExists set, so the caller can re-fetch the row the other build created.
func (r repositoryConfigDaoImpl) InternalOnly_UpdateCoprMetadata(ctx context.Context, repoConfigUUID string, coprProjectID string, coprRepositoryHref string, coprChroot string) error {
	updates := map[string]any{
		"copr_project_id":      coprProjectID,
		"copr_repository_href": coprRepositoryHref,
		"copr_chroot":          nullIfEmpty(coprChroot),
	}
	err := r.db.WithContext(ctx).
		Model(&models.RepositoryConfiguration{}).
		Where("uuid = ?", repoConfigUUID).
		UpdateColumns(updates).Error
	if err != nil {
		var pgError *pgconn.PgError
		if errors.As(err, &pgError) && pgError.Code == "23505" {
			return &ce.DaoError{AlreadyExists: true, Message: "another repository configuration already uses this Copr project and chroot", Err: err}
		}
		return RepositoryDBErrorToApi(err, &repoConfigUUID)
	}
	return nil
}

// nullIfEmpty returns nil for an empty string so GORM writes SQL NULL instead of "".
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
