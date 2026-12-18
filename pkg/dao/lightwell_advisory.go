package dao

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	csdb "github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/event"
	"github.com/content-services/content-sources-backend/pkg/lightwell/db/store"
	"github.com/content-services/content-sources-backend/pkg/lightwell/rhlw"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/lib/pq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type LightwellAdvisoryInput struct {
	RepoName       string
	AdvisoryID     string
	Severity       string
	Details        string
	ReferenceURLs  []string
	PackageName    string
	PackageVersion string
	FixedVersions  []string
	Checksum       string
	Published      *time.Time
	Modified       *time.Time
	Aliases        []string
	SchemaVersion  string
	Source         string
	Summary        string
}

// securityLevelRemediated is the Repository.SecurityLevel value for remediated repos
// (derived from a "<ecosystem>/remediated" published distribution base path).
const securityLevelRemediated = "remediated"

// RemediatedAdvisory is a CVE that fixes a package in a remediated repository.
// PackageVersion is the upstream package version the advisory applies to (the version as
// found in a customer's manifest), not the Red Hat-specific fixed version.
type RemediatedAdvisory struct {
	ContentType    string         `gorm:"column:content_type"`
	PackageName    string         `gorm:"column:package_name"`
	AdvisoryID     string         `gorm:"column:advisory_id"`
	SeverityScore  float32        `gorm:"column:severity_score"`
	PackageVersion string         `gorm:"column:package_version"`
	Upstream       pq.StringArray `gorm:"column:upstream;type:text[]"`
}

// RemediatedAdvisoryFilter restricts ListRemediatedAdvisories to advisories whose
// normalized package name matches one of the given keys. Maven keys must already be
// lowercased "groupId:artifactId" values, as produced by the CVE matcher. Python keys
// may be raw or normalized names; the DAO applies the shared database normalization
// function to both stored package names and filter keys.
type RemediatedAdvisoryFilter struct {
	MavenPackageKeys  []string
	PythonPackageKeys []string
}

type LightwellNotificationData struct {
	PackageName   string
	AdvisoryID    string
	Severity      string
	FixedVersions []string
	ReferenceURLs []string
	Upstream      []string
}

type ListLightwellAdvisoriesOptions struct {
	RepoName         *string
	PackageName      *string
	PackageVersion   *string
	SeverityMin      string
	CveID            *string
	AdvisoryID       *string
	Name             *string
	LatestRelease    bool
	Demo             bool
	EntitledFeatures []string
	Limit            int32
	Offset           int32
}

type LightwellAdvisoryCveMatch struct {
	PackageName   string
	FixedVersions []string
	RepoName      string
	Severity      string
}

type lightwellAdvisoryDaoImpl struct {
	db      *gorm.DB
	querier store.Querier
}

func GetLightwellAdvisoryDao(db *gorm.DB) LightwellAdvisoryDao {
	return lightwellAdvisoryDaoImpl{db: db, querier: csdb.LightwellQueries}
}

func (d lightwellAdvisoryDaoImpl) ListByRepository(ctx context.Context, repoConfigUUID string) ([]LightwellAdvisoryInput, error) {
	var advisories []models.LightwellAdvisory
	result := d.db.WithContext(ctx).Where("repository_configuration_uuid = ?", repoConfigUUID).Find(&advisories)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to list advisories for repository configuration %s: %w", repoConfigUUID, result.Error)
	}
	return advisoryInputs(advisories), nil
}

// List pages through advisories in production Lightwell repositories. Demo
// repositories (LightwellDemoOrg) are excluded so their advisories cannot
// promote Beacon vulnerabilities to the Lightwell Network stage.
func (d lightwellAdvisoryDaoImpl) List(ctx context.Context, offset int, limit int) ([]LightwellAdvisoryInput, int64, error) {
	var total int64
	query := d.db.WithContext(ctx).
		Table("lightwell_advisories AS la").
		Joins("JOIN repository_configurations rc ON rc.uuid = la.repository_configuration_uuid").
		Where("rc.org_id = ?", config.LightwellOrg)
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("failed to count advisories: %w", err)
	}
	var advisories []models.LightwellAdvisory
	result := query.Select("la.*").Order("la.uuid ASC").Offset(offset).Limit(limit).Find(&advisories)
	if result.Error != nil {
		return nil, 0, fmt.Errorf("failed to list advisories: %w", result.Error)
	}
	return advisoryInputs(advisories), total, nil
}

func advisoryInputs(advisories []models.LightwellAdvisory) []LightwellAdvisoryInput {
	inputs := make([]LightwellAdvisoryInput, len(advisories))
	for i, a := range advisories {
		inputs[i] = LightwellAdvisoryInput{
			RepoName:       a.RepoName,
			AdvisoryID:     a.AdvisoryID,
			Severity:       a.Severity,
			Details:        a.Details,
			ReferenceURLs:  a.ReferenceURLs,
			PackageName:    a.PackageName,
			PackageVersion: a.PackageVersion,
			FixedVersions:  a.FixedVersions,
			Checksum:       a.Checksum,
			Published:      a.Published,
			Modified:       a.Modified,
			Aliases:        a.Aliases,
			SchemaVersion:  a.SchemaVersion,
			Source:         a.Source,
			Summary:        a.Summary,
		}
	}
	return inputs
}

func parseSeverityScore(severity string) float32 {
	f, err := strconv.ParseFloat(severity, 32)
	if err != nil {
		return 0
	}
	return float32(f)
}

var severityLabelThresholds = map[string]float32{
	"critical":  9.0,
	"important": 7.0,
	"moderate":  4.0,
	"low":       0.1,
}

func parseSeverityMin(s string) (pgtype.Float4, error) {
	if s == "" {
		return pgtype.Float4{}, nil
	}
	if threshold, ok := severityLabelThresholds[strings.ToLower(s)]; ok {
		return pgtype.Float4{Float32: threshold, Valid: true}, nil
	}
	f, err := strconv.ParseFloat(s, 32)
	if err != nil {
		return pgtype.Float4{}, fmt.Errorf("invalid severity_min: %s (must be a label like critical/important/moderate/low or a numeric score)", s)
	}
	return pgtype.Float4{Float32: float32(f), Valid: true}, nil
}

func (d lightwellAdvisoryDaoImpl) SyncForRepository(ctx context.Context, repoConfigUUID string, repoName string, advisories []LightwellAdvisoryInput) error {
	if len(advisories) == 0 {
		return nil
	}

	return d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		modelAdvisories := make([]models.LightwellAdvisory, len(advisories))
		advisoryPackagePairs := make([]string, len(advisories))
		args := []interface{}{repoConfigUUID}
		for i, a := range advisories {
			advisoryPackagePairs[i] = "(?, ?)"
			args = append(args, a.AdvisoryID, a.PackageName)
			modelAdvisories[i] = models.LightwellAdvisory{
				RepoName:                    repoName,
				AdvisoryID:                  a.AdvisoryID,
				Severity:                    a.Severity,
				SeverityScore:               parseSeverityScore(a.Severity),
				Details:                     a.Details,
				ReferenceURLs:               a.ReferenceURLs,
				PackageName:                 a.PackageName,
				PackageVersion:              a.PackageVersion,
				FixedVersions:               a.FixedVersions,
				RepositoryConfigurationUUID: repoConfigUUID,
				Checksum:                    a.Checksum,
				Published:                   a.Published,
				Modified:                    a.Modified,
				Aliases:                     pq.StringArray(emptyStrings(a.Aliases)),
				Upstream:                    pq.StringArray(emptyStrings(a.Aliases)),
				SchemaVersion:               a.SchemaVersion,
				Summary:                     a.Summary,
			}
		}

		result := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "repository_configuration_uuid"},
				{Name: "advisory_id"},
				{Name: "package_name"},
			},
			DoUpdates: clause.AssignmentColumns([]string{
				"repo_name", "severity", "severity_score", "details",
				"reference_urls", "fixed_versions", "checksum", "updated_at",
				"published", "modified", "aliases", "upstream", "schema_version",
				"summary", "package_version",
			}),
		}).CreateInBatches(&modelAdvisories, 100)
		if result.Error != nil {
			return fmt.Errorf("failed to upsert advisories: %w", result.Error)
		}

		keptQuery := fmt.Sprintf(
			"repository_configuration_uuid = ? AND (advisory_id, package_name) IN (%s)",
			strings.Join(advisoryPackagePairs, ", "),
		)
		var kept []models.LightwellAdvisory
		result = tx.Where(keptQuery, args...).Find(&kept)
		if result.Error != nil {
			return fmt.Errorf("failed to load upserted advisories: %w", result.Error)
		}
		if err := replaceAdvisoryReleases(tx, kept); err != nil {
			return err
		}

		staleQuery := fmt.Sprintf(
			"repository_configuration_uuid = ? AND (advisory_id, package_name) NOT IN (%s)",
			strings.Join(advisoryPackagePairs, ", "),
		)
		result = tx.Where(staleQuery, args...).Delete(&models.LightwellAdvisory{})
		if result.Error != nil {
			return fmt.Errorf("failed to delete stale advisories: %w", result.Error)
		}

		return nil
	})
}

func replaceAdvisoryReleases(tx *gorm.DB, advisories []models.LightwellAdvisory) error {
	if len(advisories) == 0 {
		return nil
	}
	uuids := make([]string, len(advisories))
	rows := make([]models.LightwellAdvisoryRelease, 0, len(advisories))
	for i, a := range advisories {
		uuids[i] = a.UUID
		for _, rel := range rhlw.Releases(a.FixedVersions, a.AdvisoryID) {
			rows = append(rows, models.LightwellAdvisoryRelease{
				AdvisoryUUID:   a.UUID,
				ReleaseVersion: rel.Version,
				RhlwBaseline:   rel.Rank.Baseline,
				RhlwNovel:      rel.Rank.Novel,
				RhlwHotfix:     rel.Rank.Hotfix,
			})
		}
	}
	if err := tx.Where("advisory_uuid IN ?", uuids).Delete(&models.LightwellAdvisoryRelease{}).Error; err != nil {
		return fmt.Errorf("failed to delete advisory releases: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	if err := tx.CreateInBatches(&rows, 100).Error; err != nil {
		return fmt.Errorf("failed to insert advisory releases: %w", err)
	}
	return nil
}

func (d lightwellAdvisoryDaoImpl) ListUnnotifiedAdvisories(ctx context.Context, repoConfigUUID string, orgID string) ([]LightwellNotificationData, error) {
	var advisories []models.LightwellAdvisory
	result := d.db.WithContext(ctx).
		Table("lightwell_advisories AS la").
		Select("la.*").
		Joins("LEFT JOIN lightwell_advisory_notifications AS lan ON la.repository_configuration_uuid = lan.repository_configuration_uuid AND la.advisory_id = lan.advisory_id AND la.package_name = lan.package_name AND lan.org_id = ?", orgID).
		Where("la.repository_configuration_uuid = ? AND lan.uuid IS NULL", repoConfigUUID).
		Find(&advisories)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to list unnotified advisories for repository configuration %s: %w", repoConfigUUID, result.Error)
	}

	data := make([]LightwellNotificationData, len(advisories))
	for i, a := range advisories {
		data[i] = LightwellNotificationData{
			PackageName:   a.PackageName,
			AdvisoryID:    a.AdvisoryID,
			Severity:      a.Severity,
			FixedVersions: a.FixedVersions,
			ReferenceURLs: a.ReferenceURLs,
			Upstream:      []string(a.Upstream),
		}
	}
	return data, nil
}

func (d lightwellAdvisoryDaoImpl) MarkAsNotified(ctx context.Context, repoConfigUUID string, orgID string, data []LightwellNotificationData) error {
	if len(data) == 0 {
		return nil
	}

	notifications := make([]models.LightwellAdvisoryNotification, 0, len(data))
	for _, d := range data {
		notifications = append(notifications, models.LightwellAdvisoryNotification{
			RepositoryConfigurationUUID: repoConfigUUID,
			AdvisoryID:                  d.AdvisoryID,
			PackageName:                 d.PackageName,
			OrgID:                       orgID,
		})
	}

	result := d.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "repository_configuration_uuid"},
			{Name: "advisory_id"},
			{Name: "package_name"},
			{Name: "org_id"},
		},
		DoNothing: true,
	}).CreateInBatches(&notifications, 100)
	if result.Error != nil {
		return fmt.Errorf("failed to mark advisories as notified: %w", result.Error)
	}
	return nil
}

func (d lightwellAdvisoryDaoImpl) ListAdvisories(ctx context.Context, opts ListLightwellAdvisoriesOptions) ([]api.LightwellAdvisoryResponse, int64, error) {
	severityMin, err := parseSeverityMin(opts.SeverityMin)
	if err != nil {
		return nil, 0, err
	}

	params := store.ListAdvisoriesParams{
		RepoName:       opts.RepoName,
		PackageName:    opts.PackageName,
		PackageVersion: opts.PackageVersion,
		SeverityMin:    severityMin,
		CveID:          opts.CveID,
		AdvisoryID:     opts.AdvisoryID,
		Name:           opts.Name,
		// nil unless the caller is restricted by Lightwell permissions
		AllowedSecurityLevels: rbac.LightwellSecurityLevelFilter(ctx),
		DemoOrg:               config.LightwellDemoOrg,
		IsDemo:                opts.Demo,
		PageOffset:            opts.Offset,
		PageLimit:             opts.Limit,
	}
	if opts.LatestRelease {
		params.LatestRelease = pgtype.Bool{Bool: true, Valid: true}
	}
	if len(opts.EntitledFeatures) > 0 {
		params.EntitledFeatures = opts.EntitledFeatures
	}

	rows, err := d.querier.ListAdvisories(ctx, params)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list advisories: %w", err)
	}

	var totalCount int64
	if len(rows) > 0 {
		totalCount = rows[0].TotalCount
	}

	data := make([]api.LightwellAdvisoryResponse, 0, len(rows))
	for _, row := range rows {
		upstream := emptyStrings(row.Upstream)
		data = append(data, api.LightwellAdvisoryResponse{
			AdvisoryID:     row.AdvisoryID,
			Severity:       event.CVSSScoreToLabel(row.Severity),
			SeverityScore:  row.SeverityScore,
			Summary:        row.Summary,
			Details:        row.Details,
			ReferenceURLs:  emptyStrings(row.ReferenceUrls),
			PackageName:    row.PackageName,
			PackageVersion: row.PackageVersion,
			FixedVersions:  emptyStrings(row.FixedVersions),
			Repository:     row.RepoName,
			Published:      row.Published,
			Modified:       row.Modified,
			Aliases:        upstream,
			Upstream:       upstream,
			SchemaVersion:  row.SchemaVersion,
			CreatedAt:      row.CreatedAt,
			UpdatedAt:      row.UpdatedAt,
		})
	}
	return data, totalCount, nil
}

func emptyStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (d lightwellAdvisoryDaoImpl) ListAdvisoriesByCveID(ctx context.Context, cveID string) ([]LightwellAdvisoryCveMatch, error) {
	rows, err := d.querier.ListAdvisoriesByCveID(ctx, cveID)
	if err != nil {
		return nil, fmt.Errorf("failed to list advisories by CVE ID: %w", err)
	}
	matches := make([]LightwellAdvisoryCveMatch, 0, len(rows))
	for _, row := range rows {
		matches = append(matches, LightwellAdvisoryCveMatch{
			PackageName:   row.PackageName,
			FixedVersions: row.FixedVersions,
			RepoName:      row.RepoName,
			Severity:      row.Severity,
		})
	}
	return matches, nil
}

func (d lightwellAdvisoryDaoImpl) CountAdvisoriesByRepo(ctx context.Context, repoConfigUUID uuid.UUID) (int64, error) {
	count, err := d.querier.CountAdvisoriesByRepo(ctx, repoConfigUUID)
	if err != nil {
		return 0, fmt.Errorf("failed to count advisories for repo %s: %w", repoConfigUUID, err)
	}
	return count, nil
}

// pythonPackageNameExpr uses the same PEP 503 normalization function as package
// and remediation queries. Its parity with the Go helpers is guarded by a DAO test.
const pythonPackageNameExpr = "lightwell_normalize_python_name(la.package_name)"

// ListRemediatedAdvisories returns the advisories for an org that fix a package in a
// remediated repository (security level "remediated"). Only advisories with at least
// one fixed version are returned, since those represent CVEs actually fixed there.
//
// The filter restricts results to advisories whose normalized package name matches a key
// in the filter, so callers fetch only the advisories relevant to a given set of packages
// instead of the whole catalog. When the filter is empty no advisory can match, so an
// empty result is returned without querying.
func (d lightwellAdvisoryDaoImpl) ListRemediatedAdvisories(ctx context.Context, orgID string, filter RemediatedAdvisoryFilter) ([]RemediatedAdvisory, error) {
	if len(filter.MavenPackageKeys) == 0 && len(filter.PythonPackageKeys) == 0 {
		return nil, nil
	}

	var advisories []RemediatedAdvisory
	err := d.db.WithContext(ctx).
		Table("lightwell_advisories la").
		Select("r.content_type AS content_type, la.package_name AS package_name, la.advisory_id AS advisory_id, la.severity_score AS severity_score, la.package_version AS package_version, la.upstream AS upstream").
		Joins("JOIN repository_configurations rc ON rc.uuid = la.repository_configuration_uuid").
		Joins("JOIN repositories r ON r.uuid = rc.repository_uuid").
		Where("rc.org_id = ?", orgID).
		Where("rc.deleted_at IS NULL").
		Where("r.security_level = ?", securityLevelRemediated).
		Where("la.package_name <> ''").
		Where("cardinality(la.fixed_versions) > 0").
		Where(d.remediatedPackageFilter(filter)).
		Scan(&advisories).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list remediated advisories: %w", err)
	}
	return advisories, nil
}

// remediatedPackageFilter builds the grouped-OR condition matching each repository content
// type's normalized package name against the corresponding filter keys. At least one key
// slice is guaranteed non-empty by the caller.
func (d lightwellAdvisoryDaoImpl) remediatedPackageFilter(filter RemediatedAdvisoryFilter) *gorm.DB {
	cond := d.db
	hasMaven := len(filter.MavenPackageKeys) > 0
	if hasMaven {
		cond = cond.Where("r.content_type = ? AND lower(la.package_name) = ANY(?)",
			config.ContentTypeMaven, pq.Array(filter.MavenPackageKeys))
	}
	if len(filter.PythonPackageKeys) > 0 {
		pythonCond := "r.content_type = ? AND " + pythonPackageNameExpr + " IN (SELECT lightwell_normalize_python_name(name) FROM unnest(?::text[]) AS names(name))"
		if hasMaven {
			cond = cond.Or(pythonCond, config.ContentTypePython, pq.Array(filter.PythonPackageKeys))
		} else {
			cond = cond.Where(pythonCond, config.ContentTypePython, pq.Array(filter.PythonPackageKeys))
		}
	}
	return cond
}
