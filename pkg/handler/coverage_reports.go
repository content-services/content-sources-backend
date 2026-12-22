package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/content-services/content-sources-backend/pkg/tasks"
	"github.com/content-services/content-sources-backend/pkg/tasks/client"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
)

const maxCoverageUploadSizeBytes = 15 * 1024 * 1024 // 15 MiB

// Coverage report packages are narrow rows that the frontend pulls in full for PDF exports, so
// allow larger pages than MaxLimit to cut the number of round trips for big reports.
const coverageReportPackagesMaxLimit = 1000

type CoverageReportHandler struct {
	DaoRegistry          dao.DaoRegistry
	TaskClient           client.TaskClient
	S3                   s3_client.S3Client
	FeatureServiceClient feature_service_client.FeatureServiceClient
}

func checkLightwellLensAccessible(fsClient feature_service_client.FeatureServiceClient) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if err := CheckLightwellLensAccessible(c.Request().Context(), fsClient); err != nil {
				return err
			}
			return next(c)
		}
	}
}

func getCreatedBy(c echo.Context) string {
	id := identity.Get(c.Request().Context())
	if id.Identity.User != nil && id.Identity.User.Username != "" {
		return id.Identity.User.Username
	} else if id.Identity.ServiceAccount != nil && id.Identity.ServiceAccount.Username != "" {
		return id.Identity.ServiceAccount.Username
	}
	return ""
}

func isOrgAdmin(c echo.Context) bool {
	id := identity.Get(c.Request().Context())
	if id.Identity.User != nil && id.Identity.User.OrgAdmin {
		return true
	}
	return false
}

func RegisterCoverageReportRoutes(engine *echo.Group, daoReg *dao.DaoRegistry, taskClient *client.TaskClient, s3Client s3_client.S3Client, fsClient *feature_service_client.FeatureServiceClient, middleware ...echo.MiddlewareFunc) {
	if fsClient == nil {
		panic("fsClient is nil")
	}
	ch := CoverageReportHandler{
		DaoRegistry:          *daoReg,
		TaskClient:           *taskClient,
		S3:                   s3Client,
		FeatureServiceClient: *fsClient,
	}
	routeMiddleware := append([]echo.MiddlewareFunc{checkLightwellLensAccessible(ch.FeatureServiceClient)}, middleware...)
	addRepoRoute(engine, http.MethodPost, "/coverage_reports/", ch.createCoverageReport, rbac.RbacVerbRead, routeMiddleware...)
	addRepoRoute(engine, http.MethodGet, "/coverage_reports/:uuid", ch.getCoverageReport, rbac.RbacVerbRead, routeMiddleware...)
	addRepoRoute(engine, http.MethodGet, "/coverage_reports/:uuid/packages", ch.listCoverageReportPackages, rbac.RbacVerbRead, routeMiddleware...)
	addRepoRoute(engine, http.MethodGet, "/coverage_reports/", ch.listCoverageReports, rbac.RbacVerbRead, routeMiddleware...)
	addRepoRoute(engine, http.MethodDelete, "/coverage_reports/:uuid", ch.deleteCoverageReport, rbac.RbacVerbRead, routeMiddleware...)
	addRepoRoute(engine, http.MethodGet, "/coverage_report_sessions/", ch.listCoverageReportSessions, rbac.RbacVerbRead, routeMiddleware...)
	addRepoRoute(engine, http.MethodPatch, "/coverage_report_sessions/:uuid", ch.updateCoverageReportSession, rbac.RbacVerbRead, routeMiddleware...)
}

// CreateCoverageReport godoc
// @Summary      Create coverage report
// @ID           createCoverageReport
// @Description  Upload a manifest file and start coverage analysis.
// @Tags         coverage_reports
// @Accept       multipart/form-data
// @Produce      json
// @Param        file formData file true "Manifest file (CycloneDX, SPDX, etc.)"
// @Param        catalog_source formData string false "Catalog source for analysis: db (default) or pulp"
// @Param        tracking_requested formData boolean false "Enable tracking after the first completed analysis with coverage metrics (default false)"
// @Success      201 {object} api.CoverageReportResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      401 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /coverage_reports/ [post]
func (ch *CoverageReportHandler) createCoverageReport(c echo.Context) error {
	accountID, orgID := GetAccountIdOrgId(c)

	trackingRequested := false
	if raw := c.FormValue("tracking_requested"); raw != "" {
		var err error
		trackingRequested, err = strconv.ParseBool(raw)
		if err != nil {
			return ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", "tracking_requested must be a boolean")
		}
	}
	if trackingRequested && !config.FeatureAccessible(c.Request().Context(), config.Get().Features.LightwellLensCoverageTracking) {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot create coverage report", "Coverage tracking feature is disabled.")
	}
	catalogSource := c.FormValue("catalog_source")
	if !config.ValidCatalogSource(catalogSource) {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", "Catalog source must be empty, pulp, or db")
	}
	catalogSource = config.ResolveCatalogSource(catalogSource)
	fileHeader, err := c.FormFile("file")
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", "File is required")
	}
	if fileHeader.Size <= 0 {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", "Size must be greater than 0")
	}
	if fileHeader.Size > maxCoverageUploadSizeBytes {
		return ce.NewErrorResponse(http.StatusRequestEntityTooLarge, "Error reading upload", "File exceeds maximum upload size")
	}

	file, err := fileHeader.Open()
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error opening upload", err.Error())
	}
	defer file.Close()

	uploadUUID := uuid.NewString()
	storageKey := "coverage-uploads/" + uploadUUID

	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, maxCoverageUploadSizeBytes+1))
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", err.Error())
	}

	if n > maxCoverageUploadSizeBytes {
		return ce.NewErrorResponse(http.StatusRequestEntityTooLarge, "Error reading upload", "File exceeds maximum upload size")
	}

	storeUploadsAccessible := lightwellLensFeatureAccessible(c.Request().Context(), config.Get().Features.LightwellStoreUploads, ch.FeatureServiceClient)
	if !storeUploadsAccessible && !config.Get().Options.SeedLightwellCoverageReports {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot create coverage report", "Coverage uploads are disabled.")
	}
	if storeUploadsAccessible {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading coverage report", err.Error())
		}
		if ch.S3 == nil {
			return ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading coverage report", "s3 not configured")
		}
		if err := ch.S3.Put(c.Request().Context(), storageKey, file, n); err != nil {
			return ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading coverage report", err.Error())
		}
	}

	sha256Hex := hex.EncodeToString(hash.Sum(nil))
	sizeBytes := n

	reportParams := dao.CreateCoverageReportParams{OrgID: orgID, CreatedBy: utils.Ptr(getCreatedBy(c)), Filename: utils.Ptr(fileHeader.Filename), TrackingRequested: trackingRequested}
	if accountID != "" {
		reportParams.AccountID = utils.Ptr(accountID)
	}
	uploadParams := dao.CreateCoverageUploadParams{
		UUID:       uploadUUID,
		StorageKey: storageKey,
		Sha256:     sha256Hex,
		SizeBytes:  sizeBytes,
	}

	report, err := ch.DaoRegistry.CoverageReport.Create(c.Request().Context(), reportParams, uploadParams)
	if err != nil {
		return ce.NewErrorResponse(ce.HttpCodeForDaoError(err), "Error creating coverage report", err.Error())
	}

	if storeUploadsAccessible {
		ch.enqueueCoverageAnalysisEvent(c, report, uploadUUID, fileHeader.Filename, catalogSource)
	}

	return c.JSON(http.StatusCreated, report)
}

// GetCoverageReport godoc
// @Summary      Get coverage report
// @ID           getCoverageReport
// @Description  Return a coverage report by UUID.
// @Tags         coverage_reports
// @Produce      json
// @Param        uuid path string true "Coverage report UUID"
// @Success      200 {object} api.CoverageReportResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /coverage_reports/{uuid} [get]
func (ch *CoverageReportHandler) getCoverageReport(c echo.Context) error {
	_, orgID := GetAccountIdOrgId(c)
	createdBy := getCreatedBy(c)
	isAdmin := isOrgAdmin(c)

	report, err := ch.DaoRegistry.CoverageReport.Fetch(c.Request().Context(), orgID, c.Param("uuid"), createdBy, isAdmin)
	if err != nil {
		return ce.NewErrorResponse(ce.HttpCodeForDaoError(err), "Error fetching coverage report", err.Error())
	}

	return c.JSON(http.StatusOK, report)
}

// ListCoverageReportPackages godoc
// @Summary      List coverage report packages
// @ID           listCoverageReportPackages
// @Description  Return paginated packages for a completed coverage report.
// @Tags         coverage_reports
// @Produce      json
// @Param        uuid path string true "Coverage report UUID"
// @Param        search query string false "Filter by package name"
// @Param        ecosystem query string false "A comma separated list of ecosystems to filter on"
// @Param        newly_covered query bool false "Show unmatched packages at upload that are now covered in this report"
// @Param        match_status query string false "A comma separated list of match statuses to filter on (exact, partial, none)"
// @Param        match_view query string false "A comma separated list of Lens match buckets to filter on (exact, patch, minor, major, none)"
// @Param        cve_severities query string false "A comma separated list of CVE severities to filter on (critical, important, moderate, low)"
// @Param        offset query int false "Starting point for pagination. Default: 0"
// @Param        limit query int false "Number of items per page. Default: 100, maximum: 1000"
// @Success      200 {object} api.CoverageReportPackageCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /coverage_reports/{uuid}/packages [get]
func (ch *CoverageReportHandler) listCoverageReportPackages(c echo.Context) error {
	_, orgID := GetAccountIdOrgId(c)
	createdBy := getCreatedBy(c)
	isAdmin := isOrgAdmin(c)

	req := api.ListCoverageReportPackagesRequest{}
	if err := c.Bind(&req); err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", err.Error())
	}

	pageData := ParsePaginationWithMaxLimit(c, coverageReportPackagesMaxLimit)

	response, totalCount, err := ch.DaoRegistry.CoverageReport.ListPackages(c.Request().Context(), orgID, c.Param("uuid"), createdBy, isAdmin, pageData, req)
	if err != nil {
		return ce.NewErrorResponse(ce.HttpCodeForDaoError(err), "Error listing coverage report packages", err.Error())
	}

	return c.JSON(http.StatusOK, SetCollectionResponseMetadataForPage(&response, c, pageData, totalCount))
}

// ListCoverageReports godoc
// @Summary      List coverage reports
// @ID           listCoverageReports
// @Description  List coverage reports.
// @Tags         coverage_reports
// @Produce      json
// @Param        offset query int false "Starting point for pagination. Default: 0"
// @Param        limit query int false "Number of items per page. Default: 100, maximum: 100"
// @Success      200 {object} api.CoverageReportCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /coverage_reports/ [get]
func (ch *CoverageReportHandler) listCoverageReports(c echo.Context) error {
	_, orgID := GetAccountIdOrgId(c)
	createdBy := getCreatedBy(c)
	isAdmin := isOrgAdmin(c)

	pageData := ParsePagination(c)

	resp, total, err := ch.DaoRegistry.CoverageReport.List(c.Request().Context(), orgID, createdBy, isAdmin, pageData)
	if err != nil {
		return ce.NewErrorResponse(ce.HttpCodeForDaoError(err), "Error listing coverage reports", err.Error())
	}

	return c.JSON(http.StatusOK, SetCollectionResponseMetadataForPage(&resp, c, pageData, total))
}

// DeleteCoverageReport godoc
// @Summary      Delete coverage report
// @ID           deleteCoverageReport
// @Description  Delete a coverage report.
// @Tags         coverage_reports
// @Produce      json
// @Param        uuid path string true "Coverage report UUID"
// @Success      204
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /coverage_reports/{uuid} [delete]
func (ch *CoverageReportHandler) deleteCoverageReport(c echo.Context) error {
	_, orgID := GetAccountIdOrgId(c)
	createdBy := getCreatedBy(c)
	isAdmin := isOrgAdmin(c)

	if err := ch.DaoRegistry.CoverageReport.Delete(c.Request().Context(), orgID, createdBy, isAdmin, c.Param("uuid")); err != nil {
		return ce.NewErrorResponse(ce.HttpCodeForDaoError(err), "Error deleting coverage report", err.Error())
	}

	return c.NoContent(http.StatusNoContent)
}

// ListCoverageReportSessions godoc
// @Summary      List coverage report sessions
// @ID           listCoverageReportSessions
// @Description  List coverage report sessions with at least one report.
// @Tags         coverage_report_sessions
// @Produce      json
// @Param        offset query int false "Starting point for pagination. Default: 0"
// @Param        limit query int false "Number of items per page. Default: 100, maximum: 100"
// @Param        search query string false "Filter by session display name"
// @Param        tracking_status query string false "Filter by session tracking status (disabled, pending, active)"
// @Success      200 {object} api.CoverageReportSessionCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /coverage_report_sessions/ [get]
func (ch *CoverageReportHandler) listCoverageReportSessions(c echo.Context) error {
	_, orgID := GetAccountIdOrgId(c)
	createdBy := getCreatedBy(c)
	isAdmin := isOrgAdmin(c)
	pageData := ParsePagination(c)

	var req api.ListCoverageReportSessionsRequest
	if err := c.Bind(&req); err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", err.Error())
	}
	switch req.TrackingStatus {
	case "", api.TrackingDisabled, api.TrackingPending, api.TrackingActive:
	default:
		return ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", "tracking_status must be disabled, pending, or active")
	}
	resp, total, err := ch.DaoRegistry.CoverageReport.ListSessions(c.Request().Context(), orgID, createdBy, isAdmin, pageData, req)
	if err != nil {
		return ce.NewErrorResponse(ce.HttpCodeForDaoError(err), "Error listing coverage report sessions", err.Error())
	}
	return c.JSON(http.StatusOK, SetCollectionResponseMetadataForPage(&resp, c, pageData, total))
}

// UpdateCoverageReportSession godoc
// @Summary      Update coverage report session
// @ID           updateCoverageReportSession
// @Description  Update a coverage report session.
// @Tags         coverage_report_sessions
// @Accept       json
// @Produce      json
// @Param        uuid path string true "Coverage report session UUID"
// @Param        body body api.UpdateCoverageReportSessionRequest true "Session fields to update"
// @Success      204
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /coverage_report_sessions/{uuid} [patch]
func (ch *CoverageReportHandler) updateCoverageReportSession(c echo.Context) error {
	_, orgID := GetAccountIdOrgId(c)
	createdBy := getCreatedBy(c)
	isAdmin := isOrgAdmin(c)

	var req api.UpdateCoverageReportSessionRequest
	if err := c.Bind(&req); err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", err.Error())
	}

	if req.TrackingEnabled != nil && !config.FeatureAccessible(c.Request().Context(), config.Get().Features.LightwellLensCoverageTracking) {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot update coverage tracking", "Coverage tracking feature is disabled.")
	}

	if err := ch.DaoRegistry.CoverageReport.UpdateSession(c.Request().Context(), orgID, createdBy, isAdmin, c.Param("uuid"), req); err != nil {
		return ce.NewErrorResponse(ce.HttpCodeForDaoError(err), "Error updating coverage report session", err.Error())
	}
	return c.NoContent(http.StatusNoContent)
}

func (ch *CoverageReportHandler) enqueueCoverageAnalysisEvent(c echo.Context, report api.CoverageReportResponse, uploadUUID string, filename string, catalogSource string) uuid.UUID {
	accountID, orgID := GetAccountIdOrgId(c)
	payload := payloads.CoverageAnalysisPayload{
		CoverageReportUUID: report.UUID,
		CoverageUploadUUID: uploadUUID,
		Filename:           filename,
		CatalogSource:      catalogSource,
	}
	task := queue.Task{
		Typename:  config.CoverageAnalysisTask,
		Payload:   payload,
		OrgId:     orgID,
		AccountId: accountID,
		RequestID: c.Response().Header().Get(config.HeaderRequestId),
	}
	taskID, err := ch.TaskClient.Enqueue(task)
	logger := tasks.LogForTask(taskID.String(), task.Typename, task.RequestID)
	if err != nil {
		logger.Error().Msg("error enqueuing task")
	}
	if err == nil {
		if err = ch.DaoRegistry.CoverageReport.SetAnalysisTaskUUID(c.Request().Context(), report.UUID, taskID.String()); err != nil {
			logger.Error().Msg("error updating analysis task UUID")
		}
	}

	return taskID
}
