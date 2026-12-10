package dao

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/yummy/pkg/yum"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type packageGroupDaoImpl struct {
	db         *gorm.DB
	pulpClient pulp_client.PulpClient
}

func GetPackageGroupDao(db *gorm.DB) PackageGroupDao {
	// Return DAO instance
	return packageGroupDaoImpl{
		db:         db,
		pulpClient: pulp_client.GetPulpClientWithDomain(""),
	}
}

func (r packageGroupDaoImpl) List(ctx context.Context, orgID string, repositoryConfigUUID string, limit int, offset int, search string, sortBy string) (api.RepositoryPackageGroupCollectionResponse, int64, error) {
	// Check arguments
	if orgID == "" {
		return api.RepositoryPackageGroupCollectionResponse{}, 0, fmt.Errorf("orgID can not be an empty string")
	}

	var totalPackageGroups int64
	repoPackageGroups := []models.PackageGroup{}

	if ok, err := isOwnedRepository(r.db.WithContext(ctx), orgID, repositoryConfigUUID); !ok {
		if err != nil {
			return api.RepositoryPackageGroupCollectionResponse{},
				totalPackageGroups,
				RepositoryDBErrorToApi(err, &repositoryConfigUUID)
		}
		return api.RepositoryPackageGroupCollectionResponse{},
			totalPackageGroups,
			&ce.DaoError{
				NotFound: true,
				Message:  "Could not find repository with UUID " + repositoryConfigUUID,
			}
	}

	repositoryConfig := models.RepositoryConfiguration{}
	// Select Repository from RepositoryConfig

	if err := r.db.WithContext(ctx).
		Preload("Repository").
		Find(&repositoryConfig, "uuid = ?", repositoryConfigUUID).
		Error; err != nil {
		return api.RepositoryPackageGroupCollectionResponse{}, totalPackageGroups, err
	}

	filteredDB := r.db.WithContext(ctx).Model(&repoPackageGroups).Joins(strings.Join([]string{"inner join", models.TableNamePackageGroupsRepositories, "on uuid = package_group_uuid"}, " ")).
		Where("repository_uuid = ?", repositoryConfig.Repository.UUID)

	if search != "" {
		containsSearch := "%" + search + "%"
		filteredDB = filteredDB.
			Where("name LIKE ?", containsSearch)
	}

	sortMap := map[string]string{
		"id":           "id",
		"name":         "name",
		"description":  "description",
		"package_list": "package_list",
	}

	order := convertSortByToSQL(sortBy, sortMap, "name asc")

	filteredDB = filteredDB.
		Order(order).
		Count(&totalPackageGroups).
		Offset(offset).
		Limit(limit).
		Find(&repoPackageGroups)

	if filteredDB.Error != nil {
		return api.RepositoryPackageGroupCollectionResponse{}, totalPackageGroups, filteredDB.Error
	}

	// Return the package group list
	repoPackageGroupResponse := r.RepositoryPackageGroupListFromModelToResponse(repoPackageGroups)
	return api.RepositoryPackageGroupCollectionResponse{
		Data: repoPackageGroupResponse,
		Meta: api.ResponseMetadata{
			Count:  totalPackageGroups,
			Offset: offset,
			Limit:  limit,
		},
	}, totalPackageGroups, nil
}

func (r packageGroupDaoImpl) RepositoryPackageGroupListFromModelToResponse(repoPackageGroup []models.PackageGroup) []api.RepositoryPackageGroup {
	repos := make([]api.RepositoryPackageGroup, len(repoPackageGroup))
	for i := 0; i < len(repoPackageGroup); i++ {
		r.modelToApiFields(&repoPackageGroup[i], &repos[i])
	}
	return repos
}

// apiFieldsToModel transform from database model to API request.
// in the source models.PackageGroup structure.
// out the output api.RepositoryPackageGroup structure.
//
// NOTE: This encapsulate transformation into packageGroupDaoImpl implementation
// as the methods are not used outside; if they were used
// out of this place, decouple into a new struct and make
// he methods publics.
func (r packageGroupDaoImpl) modelToApiFields(in *models.PackageGroup, out *api.RepositoryPackageGroup) {
	if in == nil || out == nil {
		return
	}
	out.UUID = in.UUID
	out.ID = in.ID
	out.Name = in.Name
	out.Description = in.Description
	out.PackageList = in.PackageList
}

func (r packageGroupDaoImpl) Search(ctx context.Context, orgID string, request api.ContentUnitSearchRequest) ([]api.SearchPackageGroupResponse, error) {
	// Retrieve the repository id list
	if orgID == "" {
		return nil, fmt.Errorf("orgID can not be an empty string")
	}
	// Verify length of URLs or UUIDs is greater than 1
	if err := checkRequestUrlAndUuids(request); err != nil {
		return nil, err
	}
	// Set to default request limit if null or request limit max (500) if greater than max
	request = checkRequestLimit(request)

	uuids := request.UUIDs

	// Handle whitespaces and slashes in URLs
	var urls []string
	for _, url := range request.URLs {
		url = models.CleanupURL(url)
		urls = append(urls, url)
	}

	// Check that repository uuids and urls exist
	uuidsValid, urlsValid, uuid, url := checkForValidRepoUuidsUrls(ctx, uuids, urls, r.db)
	if !uuidsValid {
		return []api.SearchPackageGroupResponse{}, &ce.DaoError{
			NotFound: true,
			Message:  "Could not find repository with UUID: " + uuid,
		}
	}
	if !urlsValid {
		return []api.SearchPackageGroupResponse{}, &ce.DaoError{
			NotFound: true,
			Message:  "Could not find repository with URL: " + url,
		}
	}

	// These commands add an aggregate function (and remove it first if it already exists)
	// to aggregate and concatenate arrays of package lists and execute the select statement.
	// Using the raw SQL query feature to drop / create an aggregate function to handle arrays of
	// different sizes and execute the select statement with the ARRAY(SELECT DISTINCT UNNEST(...)) construct.
	dataResponse := []api.SearchPackageGroupResponse{}
	db := r.db.WithContext(ctx).
		Select(`
				DISTINCT ON (package_groups.name, package_groups.id)
					package_groups.name AS package_group_name,
					package_groups.id,
					package_groups.description,
					ARRAY(SELECT DISTINCT UNNEST(array_concat_agg(package_groups.package_list))) AS package_list
		`).
		Table(models.TableNamePackageGroup).
		Joins("inner join repositories_package_groups ON repositories_package_groups.package_group_uuid = package_groups.uuid").
		Joins("inner join repositories ON repositories.uuid = repositories_package_groups.repository_uuid").
		Joins("left join repository_configurations ON repository_configurations.repository_uuid = repositories.uuid").
		Where("repository_configurations.org_id = ? OR repositories.public", orgID)

	if len(request.ExactNames) != 0 {
		db = db.Where("package_groups.name in (?)", request.ExactNames)
	} else {
		db = db.Where("package_groups.name ILIKE ?", fmt.Sprintf("%%%s%%", request.Search))
	}

	db = db.Where("package_groups.name ILIKE ?", fmt.Sprintf("%%%s%%", request.Search)).
		Where("(repositories.url IN ? OR repository_configurations.uuid IN ?) AND repository_configurations.deleted_at IS NULL", urls, UuidifyStrings(uuids)).
		Group("package_groups.name, package_groups.id, package_groups.description").
		Order("package_groups.name ASC").
		Limit(*request.Limit).
		Scan(&dataResponse)
	if db.Error != nil {
		return nil, db.Error
	}

	return dataResponse, nil
}

func (r packageGroupDaoImpl) fetchRepo(ctx context.Context, uuid string) (models.Repository, error) {
	found := models.Repository{}
	if err := r.db.WithContext(ctx).
		Where("UUID = ?", uuid).
		First(&found).
		Error; err != nil {
		return found, err
	}
	return found, nil
}

// InsertForRepository inserts a set of yum package groups for a given repository
// and removes any that are not in the list.  This will involve inserting the package groups
// if not present, and adding or removing any associations to the Repository
// Returns a count of new package groups added to the system (not the repo), as well as any error
func (r packageGroupDaoImpl) InsertForRepository(ctx context.Context, repoUuid string, pkgGroups []yum.PackageGroup) (int64, error) {
	var (
		err            error
		repo           models.Repository
		existingHashes []string
	)

	// Retrieve Repository record
	if repo, err = r.fetchRepo(ctx, repoUuid); err != nil {
		return 0, fmt.Errorf("failed to fetchRepo: %w", err)
	}

	// Build the lists of ids, names, and package lists from the package groups and generate a hash for each
	ids := make([]string, len(pkgGroups))
	names := make([]string, len(pkgGroups))
	packageLists := make([][]string, len(pkgGroups))
	hashValues := make([]string, len(pkgGroups))
	for i := 0; i < len(pkgGroups); i++ {
		ids[i] = pkgGroups[i].ID
		names[i] = string(pkgGroups[i].Name)
		packageLists[i] = pkgGroups[i].PackageList
		concatenatedString := concatenateStrings(ids[i], names[i], packageLists[i])
		hash := generateHash(concatenatedString)
		hashValues = append(hashValues, hash)
	}

	// Given the list of hashes, retrieve the list of the ones that exists
	// in the 'package_groups' table (whatever is the repository that it could belong)
	if err = r.db.WithContext(ctx).
		Where("hash_value in (?)", hashValues).
		Model(&models.PackageGroup{}).
		Pluck("hash_value", &existingHashes).Error; err != nil {
		return 0, fmt.Errorf("failed retrieving existing id in package_groups: %w", err)
	}

	// Given a slice of yum.PackageGroup, it converts the groups
	// to the model and returns a slice of models.PackageGroup
	dbPkgGroups := FilteredConvertPackageGroups(pkgGroups, existingHashes)

	// Insert the filtered package groups in package_groups table
	result := r.db.WithContext(ctx).Create(dbPkgGroups)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to PagedPackageGroupInsert: %w", err)
	}

	// Now fetch the uuids of all the package groups we want associated to the repository
	var pkgGroupUuids []string
	if err = r.db.WithContext(ctx).
		Where("hash_value in (?)", hashValues).
		Model(&models.PackageGroup{}).
		Pluck("uuid", &pkgGroupUuids).Error; err != nil {
		return 0, fmt.Errorf("failed retrieving package_groups.uuid for the given package groups: %w", err)
	}

	// Delete PackageGroup and RepositoryPackageGroup entries we don't need
	if err = r.deleteUnneeded(ctx, repo, pkgGroupUuids); err != nil {
		return 0, fmt.Errorf("failed to deleteUnneeded: %w", err)
	}

	// Add the RepositoryPackageGroup entries we do need
	associations := prepRepositoryPackageGroups(repo, pkgGroupUuids)
	result = r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "repository_uuid"}, {Name: "package_group_uuid"}},
		DoNothing: true}).
		Create(&associations)
	if result.Error != nil {
		return result.RowsAffected, fmt.Errorf("failed to Create: %w", result.Error)
	}

	return result.RowsAffected, err
}

// prepRepositoryPackageGroups converts a list of package_group_uuids to a list of RepositoryPackageGroup Objects
func prepRepositoryPackageGroups(repo models.Repository, package_group_uuids []string) []models.RepositoryPackageGroup {
	repoPackageGroups := make([]models.RepositoryPackageGroup, len(package_group_uuids))
	for i := 0; i < len(package_group_uuids); i++ {
		repoPackageGroups[i].RepositoryUUID = repo.UUID
		repoPackageGroups[i].PackageGroupUUID = package_group_uuids[i]
	}
	return repoPackageGroups
}

// deleteUnneeded removes any RepositoryPackageGroup entries that are not in the list of package_group_uuids
func (r packageGroupDaoImpl) deleteUnneeded(ctx context.Context, repo models.Repository, package_group_uuids []string) error {
	// First get uuids that are there:
	var (
		existing_package_group_uuids []string
	)

	// Read existing package_group_uuid associated to repository_uuid
	if err := r.db.WithContext(ctx).Model(&models.RepositoryPackageGroup{}).
		Where("repository_uuid = ?", repo.UUID).
		Pluck("package_group_uuid", &existing_package_group_uuids).
		Error; err != nil {
		return err
	}

	packageGroupsToDelete := difference(existing_package_group_uuids, package_group_uuids)

	// Delete the many2many relationship for the unneeded package groups
	if err := r.db.WithContext(ctx).
		Unscoped().
		Where("repositories_package_groups.repository_uuid = ?", repo.UUID).
		Where("repositories_package_groups.package_group_uuid in (?)", packageGroupsToDelete).
		Delete(&models.RepositoryPackageGroup{}).
		Error; err != nil {
		return err
	}

	return nil
}

func (r packageGroupDaoImpl) OrphanCleanup(ctx context.Context) error {
	var danglingPackageGroupUuids []string

	// Retrieve dangling package_groups.uuid
	if err := r.db.WithContext(ctx).
		Model(&models.PackageGroup{}).
		Where("repositories_package_groups.package_group_uuid is NULL").
		Joins("left join repositories_package_groups on package_groups.uuid = repositories_package_groups.package_group_uuid").
		Pluck("package_groups.uuid", &danglingPackageGroupUuids).
		Error; err != nil {
		return err
	}

	if len(danglingPackageGroupUuids) == 0 {
		return nil
	}

	// Remove dangling package groups
	if err := r.db.WithContext(ctx).
		Where("package_groups.uuid in (?)", danglingPackageGroupUuids).
		Delete(&models.PackageGroup{}).
		Error; err != nil {
		return err
	}
	return nil
}

func (r packageGroupDaoImpl) SearchSnapshotPackageGroups(ctx context.Context, orgId string, request api.SnapshotSearchRpmRequest) ([]api.SearchPackageGroupResponse, error) {
	response := []api.SearchPackageGroupResponse{}

	// Check that snapshot uuids exist
	uuids := request.UUIDs
	uuidsValid, uuid := checkForValidSnapshotUuids(ctx, uuids, r.db)
	if !uuidsValid {
		return []api.SearchPackageGroupResponse{}, &ce.DaoError{
			NotFound: true,
			Message:  "Could not find snapshot with UUID: " + uuid,
		}
	}

	pulpHrefs := []string{}
	res := readableSnapshots(r.db.WithContext(ctx), orgId).Where("snapshots.UUID in ?", UuidifyStrings(request.UUIDs)).Pluck("version_href", &pulpHrefs)
	if res.Error != nil {
		return response, fmt.Errorf("failed to query the db for snapshots: %w", res.Error)
	}
	if len(pulpHrefs) == 0 {
		return response, nil
	}

	var err error
	if config.FeatureAccessible(ctx, config.Get().Features.TangToZestPackageGroups) {
		response, err = r.searchSnapshotPackageGroupsAPI(ctx, orgId, pulpHrefs, request.Search, *request.Limit)
	} else {
		response, err = searchSnapshotPackageGroupsTang(ctx, pulpHrefs, request.Search, *request.Limit)
	}
	if err != nil {
		return []api.SearchPackageGroupResponse{}, fmt.Errorf("error querying package groups in snapshots: %w", err)
	}
	return response, nil
}

func searchSnapshotPackageGroupsTang(ctx context.Context, pulpHrefs []string, search string, limit int) ([]api.SearchPackageGroupResponse, error) {
	response := []api.SearchPackageGroupResponse{}
	if config.Tang == nil {
		return response, fmt.Errorf("no tang configuration present")
	}
	pkgs, err := (*config.Tang).RpmRepositoryVersionPackageGroupSearch(ctx, pulpHrefs, search, limit)
	if err != nil {
		return response, err
	}
	for _, pkg := range pkgs {
		response = append(response, api.SearchPackageGroupResponse{
			PackageGroupName: pkg.Name,
			ID:               pkg.ID,
			Description:      pkg.Description,
			PackageList:      pkg.Packages,
		})
	}
	return response, nil
}

func (r packageGroupDaoImpl) searchSnapshotPackageGroupsAPI(ctx context.Context, orgID string, pulpHrefs []string, search string, limit int) ([]api.SearchPackageGroupResponse, error) {
	// Search through the caller's domain; version hrefs may span other readable domains.
	domainName, err := (domainDaoImpl{db: r.db}).FetchOrCreateDomain(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if _, err := r.pulpClient.LookupOrCreateDomain(ctx, domainName); err != nil {
		return nil, err
	}
	// Pulp takes a merged group's description from the first version listing it; sort for a stable choice.
	hrefs := slices.Sorted(slices.Values(pulpHrefs))
	groups, err := r.pulpClient.WithDomain(domainName).SearchVersionPackageGroups(ctx, hrefs, search, limit)
	if err != nil {
		return nil, err
	}
	response := make([]api.SearchPackageGroupResponse, 0, len(groups))
	for _, group := range groups {
		packageList, err := packageGroupPackageNames(group.Packages)
		if err != nil {
			return nil, fmt.Errorf("error decoding packages of package group %s: %w", group.Id, err)
		}
		response = append(response, api.SearchPackageGroupResponse{
			PackageGroupName: group.Name,
			ID:               group.Id,
			Description:      group.Description,
			PackageList:      packageList,
		})
	}
	return response, nil
}

// packageGroupPackageNames returns the names from a Pulp package group's packages, a list of objects with a name.
func packageGroupPackageNames(packages interface{}) ([]string, error) {
	data, err := json.Marshal(packages)
	if err != nil {
		return nil, err
	}
	var pkgs []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &pkgs); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(pkgs))
	for _, pkg := range pkgs {
		names = append(names, pkg.Name)
	}
	return names, nil
}

// FilteredConvertPackageGroups Given a list of yum.PackageGroup objects, it converts them to model.PackageGroup
// while filtering out any groups with hashes in the excludedHashes parameter
func FilteredConvertPackageGroups(yumPkgGroups []yum.PackageGroup, excludedHashes []string) []models.PackageGroup {
	var dbPkgGroups []models.PackageGroup
	for _, yumPkgGroup := range yumPkgGroups {
		concatenatedString := concatenateStrings(yumPkgGroup.ID, string(yumPkgGroup.Name), yumPkgGroup.PackageList)
		hash := generateHash(concatenatedString)
		if !stringInSlice(hash, excludedHashes) {
			dbPkgGroups = append(dbPkgGroups, models.PackageGroup{
				ID:          yumPkgGroup.ID,
				Name:        string(yumPkgGroup.Name),
				Description: string(yumPkgGroup.Description),
				PackageList: yumPkgGroup.PackageList,
				HashValue:   hash,
			})
		}
	}
	return dbPkgGroups
}

// concatenateStrings given a variable number of arguments of any type, concatenates multiple strings into a single string
func concatenateStrings(strings ...interface{}) string {
	var concatenatedString string
	for _, str := range strings {
		concatenatedString += fmt.Sprint(str)
	}
	return concatenatedString
}

// generateHash generates a SHA-256 hash from a string
func generateHash(input string) string {
	hasher := sha256.New()
	hasher.Write([]byte(input))
	hashBytes := hasher.Sum(nil)
	return hex.EncodeToString(hashBytes)
}
