package dao

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/coverage/cve"
	"github.com/content-services/content-sources-backend/pkg/coverage/matcher"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lib/pq"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// applyCoverageMatchViewFilter limits packages to the Lens display buckets.
// none is every relationship other than exact, patch, minor, and major.
func applyCoverageMatchViewFilter(query *gorm.DB, matchView string) *gorm.DB {
	if matchView == "" {
		return query
	}

	var clauses []string
	var args []any
	for _, view := range strings.Split(matchView, ",") {
		switch strings.TrimSpace(view) {
		case "exact":
			clauses = append(clauses, "match_status = ?")
			args = append(args, models.CoverageMatchStatusExact)
		case "patch":
			clauses = append(clauses, "(match_status = ? AND match_segment = ?)")
			args = append(args, models.CoverageMatchStatusPartial, models.CoverageMatchSegmentPatch)
		case "minor":
			clauses = append(clauses, "(match_status = ? AND match_segment = ?)")
			args = append(args, models.CoverageMatchStatusPartial, models.CoverageMatchSegmentMinor)
		case "major":
			clauses = append(clauses, "(match_status = ? AND match_segment = ?)")
			args = append(args, models.CoverageMatchStatusPartial, models.CoverageMatchSegmentMajor)
		case "none":
			clauses = append(clauses, "(match_status = ? OR (match_status = ? AND match_segment NOT IN ?))")
			args = append(args, models.CoverageMatchStatusNone, models.CoverageMatchStatusPartial, []string{
				models.CoverageMatchSegmentPatch,
				models.CoverageMatchSegmentMinor,
				models.CoverageMatchSegmentMajor,
			})
		}
	}
	if len(clauses) == 0 {
		return query
	}
	return query.Where("("+strings.Join(clauses, " OR ")+")", args...)
}

// Keep search and ordering consistent with matcher.Package.FullName.
const coverageReportPackageFullNameSQL = `(CASE WHEN COALESCE(namespace, '') = '' THEN name
	WHEN ecosystem = 'Java' THEN namespace || ':' || name
	ELSE namespace || '/' || name END)`

// ErrAnalysisSuperseded means tracking on the session was disabled or its latest
// report changed while this run was analyzing. It is not a failed analysis.
var ErrAnalysisSuperseded = errors.New("analysis run superseded")

type CreateCoverageReportParams struct {
	OrgID             string
	AccountID         *string
	CreatedBy         *string
	Filename          *string
	TrackingRequested bool
}

type CreateCoverageUploadParams struct {
	UUID       string
	StorageKey string
	Sha256     string
	SizeBytes  int64
}

type coverageReportDaoImpl struct {
	db *gorm.DB
}

type SaveCoverageAnalysisParams struct {
	UploadSHA256   string
	SkippedEntries int
	InputFormat    string
	Results        []matcher.MatchResult
	PackageCVEs    []cve.PackageCVE // aligned 1:1 with Results; empty when CVE data is unavailable
	CveSummary     cve.Count
	Summary        matcher.MatchSummary
}

type AnalysisInput struct {
	Session  models.CoverageReportSession
	Report   models.CoverageReport
	Packages []models.CoverageReportPackage
}

func (d coverageReportDaoImpl) Create(ctx context.Context, reportParams CreateCoverageReportParams, uploadParams CreateCoverageUploadParams) (api.CoverageReportResponse, error) {
	var report models.CoverageReport
	var upload models.CoverageUpload
	session := models.CoverageReportSession{OrgID: reportParams.OrgID, CreatedBy: reportParams.CreatedBy, TrackingStatus: api.TrackingDisabled}
	if reportParams.TrackingRequested {
		session.TrackingStatus = api.TrackingPending
	}
	if reportParams.Filename != nil {
		session.DisplayName = strings.TrimSpace(*reportParams.Filename)
	}

	d.coverageReportCreateParamsToModels(reportParams, uploadParams, &report, &upload)
	report.Status = config.TaskStatusPending

	err := d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&upload).Error; err != nil {
			return err
		}
		if err := tx.Create(&session).Error; err != nil {
			return err
		}
		report.SessionUUID = &session.UUID
		return tx.Create(&report).Error
	})
	if err != nil {
		return api.CoverageReportResponse{}, d.toApiError(err)
	}

	return d.modelToResponse(report), nil
}

func (d coverageReportDaoImpl) Fetch(ctx context.Context, orgID string, uuid string, createdBy string, isOrgAdmin bool) (api.CoverageReportResponse, error) {
	var report models.CoverageReport
	query := d.db.WithContext(ctx).Where("uuid = ? AND org_id = ?", uuid, orgID)
	if !isOrgAdmin {
		query = query.Where("(created_by = ? OR created_by IS NULL OR created_by = '')", createdBy)
	}
	result := query.First(&report)
	if result.Error != nil {
		return api.CoverageReportResponse{}, d.toApiError(result.Error)
	}
	resp := d.modelToResponse(report)
	if report.SessionUUID != nil && report.Status == config.TaskStatusCompleted {
		sessionQuery := d.db.WithContext(ctx).Model(&models.CoverageReportSession{}).
			Select("uuid, display_name, tracking_status, initial_report_uuid, initial_covered_count, created_at").Where("uuid = ? AND org_id = ?", *report.SessionUUID, orgID)
		if !isOrgAdmin {
			sessionQuery = sessionQuery.Where("created_by = ?", createdBy)
		}
		var session api.CoverageReportSessionSummary
		sessionResult := sessionQuery.Find(&session)
		if sessionResult.Error != nil {
			return api.CoverageReportResponse{}, d.toApiError(sessionResult.Error)
		}
		if sessionResult.RowsAffected != 0 {
			resp.Session = &session
		}
	}
	if report.EcosystemCoverageSummary == nil {
		return resp, nil
	}
	coverage, err := d.ecosystemCoverage(ctx, report.UUID, *report.EcosystemCoverageSummary)
	if err != nil {
		return api.CoverageReportResponse{}, err
	}
	resp.EcosystemCoveragePercentages = coverage.percentages
	resp.EcosystemCoverageCounts = coverage.counts
	resp.CoveredCount = coveredCountFromEcosystemCounts(resp.EcosystemCoverageCounts)
	return resp, nil
}

// coveredBucketSum names the Lens buckets that count as covered.
// If the major version differs, it is not considered a partial match.
// Callers: coveredCountFromEcosystemCounts (populates CoveredCount
// on the response) and saveCoverageAnalysisTx (initial_covered_count and
// notification_checkpoint_covered_count). Adding or removing a bucket here
// forces both callers to update.
func coveredBucketSum(exact, patch, minor, major int) int {
	return exact + patch + minor + major
}

func coveredCountFromEcosystemCounts(counts []api.EcosystemCoverageCounts) int {
	total := 0
	for _, c := range counts {
		total += coveredBucketSum(c.Exact, c.Patch, c.Minor, c.Major)
	}
	return total
}

func (d coverageReportDaoImpl) List(ctx context.Context, orgID string, createdBy string, isOrgAdmin bool, pageData api.PaginationData) (api.CoverageReportCollectionResponse, int64, error) {
	query := d.db.WithContext(ctx).Model(&models.CoverageReport{}).Where("org_id = ?", orgID)
	if !isOrgAdmin {
		query = query.Where("created_by = ?", createdBy)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return api.CoverageReportCollectionResponse{}, 0, d.toApiError(err)
	}

	var reports []models.CoverageReport
	if err := query.Order("created_at DESC").Order("uuid ASC").Offset(pageData.Offset).Limit(pageData.Limit).Find(&reports).Error; err != nil {
		return api.CoverageReportCollectionResponse{}, 0, d.toApiError(err)
	}

	data := make([]api.CoverageReportResponse, len(reports))
	for i, r := range reports {
		resp := d.modelToResponse(r)
		if r.EcosystemCoverageSummary != nil {
			coverage, err := d.ecosystemCoverage(ctx, r.UUID, *r.EcosystemCoverageSummary)
			if err != nil {
				return api.CoverageReportCollectionResponse{}, 0, err
			}
			resp.EcosystemCoveragePercentages = coverage.percentages
			resp.EcosystemCoverageCounts = coverage.counts
			resp.CoveredCount = coveredCountFromEcosystemCounts(resp.EcosystemCoverageCounts)
		}
		data[i] = resp
	}

	return api.CoverageReportCollectionResponse{Data: data}, total, nil
}

func (d coverageReportDaoImpl) Delete(ctx context.Context, orgID string, createdBy string, isOrgAdmin bool, uuid string) error {
	query := d.db.WithContext(ctx).Where("uuid = ? AND org_id = ?", UuidifyString(uuid), orgID)
	if !isOrgAdmin {
		query = query.Where("created_by = ?", createdBy)
	}
	result := query.Delete(&models.CoverageReport{})
	if result.Error != nil {
		return d.toApiError(result.Error)
	}
	if result.RowsAffected == 0 {
		return d.toApiError(gorm.ErrRecordNotFound)
	}
	return nil
}

func (d coverageReportDaoImpl) visibleInitialReportUUID(ctx context.Context, orgID, reportUUID, createdBy string, isOrgAdmin bool) (*string, error) {
	query := d.db.WithContext(ctx).Table("coverage_report_sessions AS session").
		Select("session.initial_report_uuid").
		Joins("JOIN coverage_reports AS viewed ON viewed.session_uuid = session.uuid AND viewed.org_id = session.org_id").
		Joins("JOIN coverage_reports AS original ON original.uuid = session.initial_report_uuid AND original.session_uuid = session.uuid AND original.org_id = session.org_id").
		Where("viewed.uuid = ? AND session.org_id = ?", reportUUID, orgID)
	if !isOrgAdmin {
		query = query.Where("session.created_by = ?", createdBy)
	}
	var session models.CoverageReportSession
	err := query.Scan(&session).Error
	return session.InitialReportUUID, err
}

func (d coverageReportDaoImpl) ListPackages(ctx context.Context, orgID string, reportUUID string, createdBy string, isOrgAdmin bool, pageData api.PaginationData, filterData api.ListCoverageReportPackagesRequest) (api.CoverageReportPackageCollectionResponse, int64, error) {
	var count int64
	countQuery := d.db.WithContext(ctx).Model(&models.CoverageReport{}).Where("uuid = ? AND org_id = ?", reportUUID, orgID)
	if !isOrgAdmin {
		countQuery = countQuery.Where("(created_by = ? OR created_by IS NULL OR created_by = '')", createdBy)
	}
	result := countQuery.Count(&count)
	if result.Error != nil {
		return api.CoverageReportPackageCollectionResponse{}, 0, d.toApiError(result.Error)
	}
	if count == 0 {
		return api.CoverageReportPackageCollectionResponse{}, 0, &ce.DaoError{Message: "Coverage report not found", NotFound: true}
	}

	query := d.db.WithContext(ctx).Model(&models.CoverageReportPackage{}).Where("coverage_report_uuid = ?", reportUUID)

	if filterData.Search != "" {
		query = query.Where(coverageReportPackageFullNameSQL+" ILIKE ?", "%"+filterData.Search+"%")
	}
	if filterData.Ecosystem != "" {
		ecosystems := strings.Split(filterData.Ecosystem, ",")
		query = query.Where("ecosystem IN ?", ecosystems)
	}
	if filterData.MatchStatus != "" {
		matchStatuses := strings.Split(filterData.MatchStatus, ",")
		query = query.Where("match_status IN ?", matchStatuses)
	}
	query = applyCoverageMatchViewFilter(query, filterData.MatchView)
	if filterData.CveSeverities != "" {
		severityClauses := map[string]string{
			"critical":  "cve_critical > 0",
			"important": "cve_important > 0",
			"moderate":  "cve_moderate > 0",
			"low":       "cve_low > 0",
		}
		var clauses []string
		for _, s := range strings.Split(filterData.CveSeverities, ",") {
			s = strings.TrimSpace(s)
			if c, ok := severityClauses[s]; ok {
				clauses = append(clauses, c)
			}
		}
		if len(clauses) > 0 {
			query = query.Where("(" + strings.Join(clauses, " OR ") + ")")
		}
	}
	if filterData.NewlyCovered {
		initialReportUUID, err := d.visibleInitialReportUUID(ctx, orgID, reportUUID, createdBy, isOrgAdmin)
		if err != nil {
			return api.CoverageReportPackageCollectionResponse{}, 0, d.toApiError(err)
		}
		if initialReportUUID == nil {
			return api.CoverageReportPackageCollectionResponse{Data: []api.CoverageReportPackageResponse{}}, 0, nil
		}
		const identity = "ecosystem, COALESCE(namespace, ''), name, version"
		unmatched := d.db.WithContext(ctx).Model(&models.CoverageReportPackage{}).Select(identity).
			Where("coverage_report_uuid = ?", *initialReportUUID)
		unmatched = applyCoverageMatchViewFilter(unmatched, "none")
		query = applyCoverageMatchViewFilter(query, "exact,patch,minor,major").
			Where("("+identity+") IN (?)", unmatched)
	}

	var totalPackages int64
	if err := query.Count(&totalPackages).Error; err != nil {
		return api.CoverageReportPackageCollectionResponse{}, 0, d.toApiError(err)
	}

	var packages []models.CoverageReportPackage
	if err := query.Order(coverageReportPackageFullNameSQL + " ASC").Order("uuid ASC").Offset(pageData.Offset).Limit(pageData.Limit).Find(&packages).Error; err != nil {
		return api.CoverageReportPackageCollectionResponse{}, 0, d.toApiError(err)
	}

	items := make([]api.CoverageReportPackageResponse, len(packages))
	for i, pkg := range packages {
		identity := matcher.Package{Ecosystem: pkg.Ecosystem, Name: pkg.Name}
		if pkg.Namespace != nil {
			identity.Namespace = *pkg.Namespace
		}
		segment := pkg.MatchSegment
		if segment == "" {
			segment = models.CoverageMatchSegmentNone
		}
		items[i] = api.CoverageReportPackageResponse{
			Name:                 identity.FullName(),
			Version:              pkg.Version,
			Ecosystem:            pkg.Ecosystem,
			Covered:              pkg.MatchStatus != models.CoverageMatchStatusNone,
			MatchStatus:          pkg.MatchStatus,
			LightwellVersions:    coverageVersions(pkg.LightwellVersions),
			NearestHigherVersion: pkg.NearestHigherVersion,
			MatchSegment:         segment,
			CveCount: api.CveCount{
				Critical:  pkg.CveCritical,
				Important: pkg.CveImportant,
				Moderate:  pkg.CveModerate,
				Low:       pkg.CveLow,
			},
		}
		if pkg.CveRangeLow != nil && pkg.CveRangeHigh != nil {
			items[i].CveRange = &api.CveRange{Low: *pkg.CveRangeLow, High: *pkg.CveRangeHigh}
		}
	}

	return api.CoverageReportPackageCollectionResponse{Data: items}, totalPackages, nil
}

const sessionHasReports = "EXISTS (SELECT 1 FROM coverage_reports WHERE session_uuid = coverage_report_sessions.uuid)"

func (d coverageReportDaoImpl) ListSessions(ctx context.Context, orgID string, createdBy string, isOrgAdmin bool, pageData api.PaginationData, filterData api.ListCoverageReportSessionsRequest) (api.CoverageReportSessionCollectionResponse, int64, error) {
	query := d.db.WithContext(ctx).Model(&models.CoverageReportSession{}).
		Where("coverage_report_sessions.org_id = ?", orgID).Where(sessionHasReports)
	if !isOrgAdmin {
		query = query.Where("coverage_report_sessions.created_by = ?", createdBy)
	}
	if filterData.Search != "" {
		query = query.Where("coverage_report_sessions.display_name ILIKE ?", "%"+filterData.Search+"%")
	}
	if filterData.TrackingStatus != "" {
		query = query.Where("coverage_report_sessions.tracking_status = ?", filterData.TrackingStatus)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return api.CoverageReportSessionCollectionResponse{}, 0, d.toApiError(err)
	}
	var sessions []models.CoverageReportSession
	if err := query.Joins("LastReport").
		Order("coverage_report_sessions.created_at DESC").Order("coverage_report_sessions.uuid ASC").
		Offset(pageData.Offset).Limit(pageData.Limit).Find(&sessions).Error; err != nil {
		return api.CoverageReportSessionCollectionResponse{}, 0, d.toApiError(err)
	}
	data := make([]api.CoverageReportSessionResponse, len(sessions))
	summaries := make(map[string]models.EcosystemCoverageSummary)
	for i, session := range sessions {
		resp := api.CoverageReportSessionResponse{
			UUID: session.UUID, DisplayName: session.DisplayName, CreatedAt: session.CreatedAt, UpdatedAt: session.UpdatedAt,
			CreatedBy: session.CreatedBy, TrackingStatus: session.TrackingStatus, InitialCoveredCount: session.InitialCoveredCount,
			LastAnalyzedAt: session.LastAnalyzedAt, LastReportUUID: session.LastReportUUID, InitialReportUUID: session.InitialReportUUID,
		}
		if session.LastReportUUID != nil {
			report := session.LastReport
			if report == nil || report.OrgID != session.OrgID || report.SessionUUID == nil ||
				*report.SessionUUID != session.UUID || report.Status != config.TaskStatusCompleted {
				return api.CoverageReportSessionCollectionResponse{}, 0, d.toApiError(fmt.Errorf("session has an inconsistent last report"))
			}
			if report.EcosystemCoverageSummary != nil {
				summaries[report.UUID] = *report.EcosystemCoverageSummary
			}
			latest := d.modelToResponse(*report)
			resp.LastReport = &latest
		}
		data[i] = resp
	}
	// Load the Lens match buckets for the whole page in one query.
	coverage, err := d.ecosystemCoverageByReport(ctx, summaries)
	if err != nil {
		return api.CoverageReportSessionCollectionResponse{}, 0, err
	}
	for _, session := range data {
		if report := session.LastReport; report != nil {
			report.EcosystemCoverageCounts = coverage[report.UUID].counts
			report.CoveredCount = coveredCountFromEcosystemCounts(report.EcosystemCoverageCounts)
		}
	}
	return api.CoverageReportSessionCollectionResponse{Data: data}, total, nil
}

func (d coverageReportDaoImpl) UpdateSession(ctx context.Context, orgID, createdBy string, isOrgAdmin bool, sessionUUID string, params api.UpdateCoverageReportSessionRequest) error {
	updates := make(map[string]interface{})
	if params.DisplayName != nil {
		name := strings.TrimSpace(*params.DisplayName)
		if name == "" {
			return &ce.DaoError{BadValidation: true, Message: "Display name cannot be blank."}
		}
		updates["display_name"] = name
	}
	if params.TrackingEnabled != nil {
		if *params.TrackingEnabled {
			return &ce.DaoError{BadValidation: true, Message: "Tracking can only be requested at upload."}
		}
		updates["tracking_status"] = api.TrackingDisabled
	}
	if len(updates) == 0 {
		return &ce.DaoError{BadValidation: true, Message: "No session fields provided."}
	}
	query := d.db.WithContext(ctx).Model(&models.CoverageReportSession{}).Where("uuid = ? AND org_id = ?", UuidifyString(sessionUUID), orgID)
	if !isOrgAdmin {
		query = query.Where("created_by = ?", createdBy)
	}
	result := query.Updates(updates)
	if result.Error != nil {
		return d.toApiError(result.Error)
	}
	if result.RowsAffected == 0 {
		return d.toApiError(gorm.ErrRecordNotFound)
	}
	return nil
}

func (d coverageReportDaoImpl) InternalOnlyFetchCoverageUpload(ctx context.Context, uploadUUID string) (models.CoverageUpload, error) {
	var upload models.CoverageUpload
	result := d.db.WithContext(ctx).Where("uuid = ?", uploadUUID).First(&upload)
	if result.Error != nil {
		return models.CoverageUpload{}, d.toApiError(result.Error)
	}
	return upload, nil
}

func (d coverageReportDaoImpl) SetAnalysisTaskUUID(ctx context.Context, reportUUID string, taskUUID string) error {
	result := d.db.WithContext(ctx).
		Model(&models.CoverageReport{}).
		Where("uuid = ?", reportUUID).
		Update("analysis_task_uuid", taskUUID)
	if result.Error != nil {
		return d.toApiError(result.Error)
	}
	if result.RowsAffected == 0 {
		return d.toApiError(gorm.ErrRecordNotFound)
	}
	return nil
}

func (d coverageReportDaoImpl) UpdateCoverageReportStatus(ctx context.Context, reportUUID string, status string, errMsg *string) error {
	updates := map[string]interface{}{
		"status": status,
	}
	if status == config.TaskStatusFailed && errMsg != nil {
		updates["analysis_task_error"] = *errMsg
		updates["completed_at"] = time.Now().UTC()
	}

	result := d.db.WithContext(ctx).Model(&models.CoverageReport{}).Where("uuid = ?", reportUUID).Updates(updates)
	if result.Error != nil {
		return d.toApiError(result.Error)
	}
	if result.RowsAffected == 0 {
		return d.toApiError(gorm.ErrRecordNotFound)
	}
	return nil
}

func (d coverageReportDaoImpl) SaveCoverageAnalysis(ctx context.Context, reportUUID string, params SaveCoverageAnalysisParams) error {
	err := d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return d.saveCoverageAnalysisTx(tx, reportUUID, params, true)
	})
	if err != nil {
		return d.toApiError(err)
	}
	return nil
}

// saveCoverageAnalysisTx writes a report and its package rows using the caller's
// transaction. Initial uploads record demand signals; recurring coverage checks do not.
func (d coverageReportDaoImpl) saveCoverageAnalysisTx(tx *gorm.DB, reportUUID string, params SaveCoverageAnalysisParams, initialUpload bool) error {
	packages := make([]models.CoverageReportPackage, 0, len(params.Results))
	demandSignals := make([]models.CoverageDemandSignal, 0)
	var uploadSHA256 *string
	if params.UploadSHA256 != "" {
		uploadSHA256 = &params.UploadSHA256
	}
	var counts coveragePercentCounts
	for i, result := range params.Results {
		counts.add(result.MatchStatus, result.MatchSegment, 1)
		var namespace *string
		if result.Namespace != "" {
			namespace = utils.Ptr(result.Namespace)
		}
		segment := result.MatchSegment
		if segment == "" {
			segment = matcher.MatchSegmentNone
		}
		pkg := models.CoverageReportPackage{
			CoverageReportUUID:   reportUUID,
			Ecosystem:            result.Ecosystem,
			Name:                 result.Name,
			Version:              result.Version,
			Namespace:            namespace,
			MatchStatus:          result.MatchStatus,
			LightwellVersions:    pq.StringArray(coverageVersions(result.LightwellVersions)),
			NearestHigherVersion: result.NearestHigherVersion,
			MatchSegment:         segment,
		}
		if i < len(params.PackageCVEs) {
			pkgCVE := params.PackageCVEs[i]
			pkg.CveCritical = pkgCVE.Count.Critical
			pkg.CveImportant = pkgCVE.Count.Important
			pkg.CveModerate = pkgCVE.Count.Moderate
			pkg.CveLow = pkgCVE.Count.Low
			if pkgCVE.Range != nil {
				pkg.CveRangeLow = utils.Ptr(pkgCVE.Range.Low)
				pkg.CveRangeHigh = utils.Ptr(pkgCVE.Range.High)
			}
		}
		packages = append(packages, pkg)
		if initialUpload && (result.MatchStatus == matcher.MatchStatusNone || result.MatchStatus == matcher.MatchStatusPartial) {
			demandSignals = append(demandSignals, models.CoverageDemandSignal{
				CoverageReportUUID: &reportUUID,
				UploadSHA256:       uploadSHA256,
				Ecosystem:          result.Ecosystem,
				Name:               result.Name,
				Version:            result.Version,
				Namespace:          namespace,
				MatchStatus:        result.MatchStatus,
				Source:             models.CoverageDemandSourceProspectDriven,
			})
		}
	}

	ecosystemSummary := make(models.EcosystemCoverageSummary, 0, len(params.Summary.EcosystemCoverageSummary))
	for _, entry := range params.Summary.EcosystemCoverageSummary {
		ecosystemSummary = append(ecosystemSummary, models.EcosystemCoverageSummaryEntry{
			Ecosystem:      entry.Ecosystem,
			Supported:      entry.Supported,
			Total:          entry.Total,
			ExactMatches:   entry.ExactMatches,
			PartialMatches: entry.PartialMatches,
			Unmatched:      entry.Unmatched,
		})
	}

	now := time.Now().UTC()
	var report models.CoverageReport
	if err := tx.Where("uuid = ?", reportUUID).First(&report).Error; err != nil {
		return err
	}

	report.Status = config.TaskStatusCompleted
	report.InputFormat = utils.Ptr(params.InputFormat)
	report.SkippedEntries = utils.Ptr(params.SkippedEntries)
	report.Total = utils.Ptr(params.Summary.Total)
	report.ExactMatches = utils.Ptr(params.Summary.ExactMatches)
	report.PartialMatches = utils.Ptr(params.Summary.PartialMatches)
	report.Unmatched = utils.Ptr(params.Summary.Unmatched)
	report.EcosystemCoverageSummary = &ecosystemSummary
	report.CveCritical = params.CveSummary.Critical
	report.CveImportant = params.CveSummary.Important
	report.CveModerate = params.CveSummary.Moderate
	report.CveLow = params.CveSummary.Low
	report.CatalogSnapshotAt = utils.Ptr(params.Summary.CatalogSnapshotAt)
	report.CompletedAt = &now

	if err := tx.Model(&report).Updates(report.MapForUpdate()).Error; err != nil {
		return err
	}
	if len(packages) > 0 {
		if err := tx.Create(&packages).Error; err != nil {
			return err
		}
	}
	if len(demandSignals) > 0 {
		if err := tx.Create(&demandSignals).Error; err != nil {
			return err
		}
	}
	if report.SessionUUID != nil {
		updates := map[string]interface{}{"last_report_uuid": report.UUID, "last_analyzed_at": now}
		if initialUpload {
			updates["initial_report_uuid"] = gorm.Expr("COALESCE(initial_report_uuid, ?::uuid)", report.UUID)
		}
		if params.Summary.Total > 0 {
			covered := coveredBucketSum(counts.exact, counts.patch, counts.minor, counts.major)
			updates["initial_covered_count"] = gorm.Expr("CASE WHEN last_report_uuid IS NULL THEN COALESCE(initial_covered_count, ?) ELSE initial_covered_count END", covered)
			// Consume a pending opt-in atomically. Retries must not re-enable a
			// session the user has since untracked or reset its checkpoint.
			updates["tracking_status"] = gorm.Expr("CASE WHEN tracking_status = ? THEN ? ELSE tracking_status END", api.TrackingPending, api.TrackingActive)
			updates["notification_checkpoint_covered_count"] = gorm.Expr(
				"CASE WHEN tracking_status = ? THEN COALESCE(notification_checkpoint_covered_count, ?) ELSE notification_checkpoint_covered_count END",
				api.TrackingPending, covered)
		}
		result := tx.Model(&models.CoverageReportSession{}).
			Where("uuid = ? AND org_id = ?", *report.SessionUUID, report.OrgID).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
	}
	return nil
}

func (d coverageReportDaoImpl) coverageReportCreateParamsToModels(report CreateCoverageReportParams, upload CreateCoverageUploadParams, modelReport *models.CoverageReport, modelUpload *models.CoverageUpload) {
	modelReport.OrgID = report.OrgID
	modelReport.AccountID = report.AccountID
	modelReport.CreatedBy = report.CreatedBy
	modelReport.Filename = report.Filename

	modelUpload.UUID = upload.UUID
	modelUpload.StorageKey = upload.StorageKey
	modelUpload.Sha256 = upload.Sha256
	modelUpload.SizeBytes = upload.SizeBytes
}

func (d coverageReportDaoImpl) modelToResponse(r models.CoverageReport) api.CoverageReportResponse {
	resp := api.CoverageReportResponse{
		CreatedBy:      r.CreatedBy,
		Filename:       r.Filename,
		SkippedEntries: r.SkippedEntries,
		UUID:           r.UUID,
		Status:         r.Status,
		CreatedAt:      r.CreatedAt,
		CompletedAt:    r.CompletedAt,
	}
	if r.InputFormat != nil {
		resp.InputFormat = *r.InputFormat
	}
	if r.Total != nil {
		resp.Total = *r.Total
	}
	if r.ExactMatches != nil {
		resp.ExactMatches = *r.ExactMatches
	}
	if r.PartialMatches != nil {
		resp.PartialMatches = *r.PartialMatches
	}
	if r.Unmatched != nil {
		resp.Unmatched = *r.Unmatched
	}
	resp.CveSummary = api.CveCount{
		Critical:  r.CveCritical,
		Important: r.CveImportant,
		Moderate:  r.CveModerate,
		Low:       r.CveLow,
	}
	if r.AnalysisTaskError != nil {
		resp.AnalysisTaskError = *r.AnalysisTaskError
	}
	if r.AnalysisTaskUUID != nil {
		resp.AnalysisTaskUUID = *r.AnalysisTaskUUID
	}
	if r.EcosystemCoverageSummary != nil {
		summary := make([]api.EcosystemCoverageSummary, len(*r.EcosystemCoverageSummary))
		for i, s := range *r.EcosystemCoverageSummary {
			summary[i] = api.EcosystemCoverageSummary{
				Ecosystem:      s.Ecosystem,
				Supported:      s.Supported,
				Total:          s.Total,
				ExactMatches:   s.ExactMatches,
				PartialMatches: s.PartialMatches,
				Unmatched:      s.Unmatched,
			}
		}
		resp.EcosystemCoverageSummary = summary
	}
	return resp
}

func coverageVersions(versions []string) []string {
	if len(versions) == 0 {
		return []string{}
	}
	out := make([]string, len(versions))
	copy(out, versions)
	return out
}

func (d coverageReportDaoImpl) toApiError(e error) *ce.DaoError {
	if e == nil {
		return nil
	}

	var daoErr *ce.DaoError
	if errors.As(e, &daoErr) {
		return daoErr
	}

	var pgErr *pgconn.PgError

	if errors.As(e, &pgErr) && pgErr.Code == "23514" && pgErr.ConstraintName == "tracking_requires_latest_report" {
		return &ce.DaoError{BadValidation: true, Message: "Tracking requires a completed report. Disable tracking before deleting this session's latest completed report."}
	}

	dbError, ok := e.(models.Error)
	if ok {
		daoError := ce.DaoError{BadValidation: dbError.Validation, Message: dbError.Message}
		daoError.Wrap(e)
		return &daoError
	}

	daoError := ce.DaoError{}
	if errors.Is(e, gorm.ErrRecordNotFound) {
		daoError = ce.DaoError{
			Message:  "Coverage report not found",
			NotFound: true,
		}
	} else {
		daoError = ce.DaoError{
			Message:  e.Error(),
			NotFound: ce.HttpCodeForDaoError(e) == 404,
		}
	}
	daoError.Wrap(e)
	return &daoError
}

const demandSignalGroupBy = "ecosystem, namespace, name, version"

// ListDemandSignals aggregates coverage demand signals across all orgs, grouped by package
// version and, when filterData.GroupByCoverageReport is set, by the coverage report they
// were recorded for.
func (d coverageReportDaoImpl) ListDemandSignals(ctx context.Context, pageData api.PaginationData, filterData api.AdminDemandSignalFilterData) (api.AdminDemandSignalCollectionResponse, int64, error) {
	resp := api.AdminDemandSignalCollectionResponse{Data: []api.AdminDemandSignalResponse{}}

	groupBy := demandSignalGroupBy
	columns := "COUNT(*) AS count, name, version, ecosystem, namespace"
	orderBy := "namespace ASC, name ASC, version ASC, ecosystem ASC"
	if filterData.GroupByCoverageReport {
		groupBy += ", coverage_report_uuid, upload_sha256"
		columns += ", coverage_report_uuid, upload_sha256"
		orderBy += ", coverage_report_uuid ASC, upload_sha256 ASC"
	}

	filtered := func() *gorm.DB {
		query := d.db.WithContext(ctx).Model(&models.CoverageDemandSignal{})
		if filterData.GroupByCoverageReport {
			// upload_sha256 may legitimately be NULL for a known coverage report, so
			// only the report UUID decides whether a signal can be attributed to one.
			query = query.Where("coverage_report_uuid IS NOT NULL")
		}
		if filterData.Ecosystem != "" {
			query = query.Where("ecosystem = ?", filterData.Ecosystem)
		}
		if filterData.BeforeCreatedDate != nil {
			query = query.Where("created_at < ?", *filterData.BeforeCreatedDate)
		}
		if filterData.AfterCreatedDate != nil {
			query = query.Where("created_at >= ?", *filterData.AfterCreatedDate)
		}
		return query
	}

	var total int64
	groups := filtered().Select("1").Group(groupBy)
	if err := d.db.WithContext(ctx).Table("(?) AS g", groups).Count(&total).Error; err != nil {
		return resp, 0, err
	}

	err := filtered().
		Select(columns).
		Group(groupBy).
		Order(orderBy).
		Limit(pageData.Limit).
		Offset(pageData.Offset).
		Scan(&resp.Data).Error
	if err != nil {
		return resp, 0, err
	}
	return resp, total, nil
}

func (d coverageReportDaoImpl) InternalOnlyFetchAnalysisInput(ctx context.Context, sessionUUID string) (AnalysisInput, error) {
	var input AnalysisInput
	if err := d.db.WithContext(ctx).Where("uuid = ?", sessionUUID).First(&input.Session).Error; err != nil {
		return AnalysisInput{}, d.toApiError(err)
	}
	if input.Session.TrackingStatus != api.TrackingActive {
		return input, nil
	}
	if input.Session.LastReportUUID == nil {
		return AnalysisInput{}, &ce.DaoError{Message: "Session has no completed coverage report", NotFound: true}
	}
	if err := d.db.WithContext(ctx).
		Where("uuid = ? AND session_uuid = ? AND org_id = ? AND status = ?",
			*input.Session.LastReportUUID, sessionUUID, input.Session.OrgID, config.TaskStatusCompleted).
		First(&input.Report).Error; err != nil {
		return AnalysisInput{}, d.toApiError(err)
	}
	if err := d.db.WithContext(ctx).
		Where("coverage_report_uuid = ?", input.Report.UUID).
		Order("uuid ASC").Find(&input.Packages).Error; err != nil {
		return AnalysisInput{}, d.toApiError(err)
	}
	if len(input.Packages) == 0 {
		return AnalysisInput{}, &ce.DaoError{Message: "Completed coverage report has no packages", NotFound: true}
	}
	return input, nil
}

// SaveAnalysisResult records a catalog check. An unchanged result
// updates only the session's last analysis time; a changed result creates a
// completed report, or retains a failed report if saving its results fails.
// The session's last report always points to a completed report.
func (d coverageReportDaoImpl) SaveAnalysisResult(ctx context.Context, sessionUUID, previousReportUUID, taskUUID string, changed bool, params SaveCoverageAnalysisParams) (string, error) {
	var newReportUUID string
	var reportSaveErr error

	err := d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var session models.CoverageReportSession
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("uuid = ?", sessionUUID).First(&session).Error; err != nil {
			return err
		}
		if session.TrackingStatus != api.TrackingActive || session.LastReportUUID == nil || *session.LastReportUUID != previousReportUUID {
			return fmt.Errorf("%w: session disabled or latest report changed", ErrAnalysisSuperseded)
		}
		if !changed {
			log.Info().Msgf("no changes detected for session %s, no report will be created", session.UUID)
			return tx.Model(&session).Update("last_analyzed_at", time.Now().UTC()).Error
		}

		var previous models.CoverageReport
		if err := tx.Where("uuid = ? AND org_id = ? AND session_uuid = ? AND status = ?",
			previousReportUUID, session.OrgID, sessionUUID, config.TaskStatusCompleted).First(&previous).Error; err != nil {
			return err
		}
		if taskUUID == "" {
			return errors.New("missing analysis task UUID for recurring report")
		}
		report := models.CoverageReport{
			OrgID:            session.OrgID,
			AccountID:        previous.AccountID,
			CreatedBy:        session.CreatedBy,
			Filename:         previous.Filename,
			SessionUUID:      &session.UUID,
			Status:           config.TaskStatusPending,
			AnalysisTaskUUID: &taskUUID,
		}
		if err := tx.Create(&report).Error; err != nil {
			return err
		}
		// A savepoint keeps the pending report if results cannot be saved. The
		// failed row is then committed while all partial analysis writes roll back.
		reportSaveErr = tx.Transaction(func(saveTx *gorm.DB) error {
			return d.saveCoverageAnalysisTx(saveTx, report.UUID, params, false)
		})
		if reportSaveErr != nil {
			return tx.Model(&report).Updates(map[string]interface{}{
				"status":              config.TaskStatusFailed,
				"analysis_task_error": reportSaveErr.Error(),
				"completed_at":        time.Now().UTC(),
			}).Error
		}
		newReportUUID = report.UUID
		return nil
	})
	if err != nil {
		return "", d.toApiError(err)
	}
	if reportSaveErr != nil {
		return "", reportSaveErr
	}
	return newReportUUID, nil
}
