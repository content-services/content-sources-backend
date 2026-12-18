package lightwell

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"sort"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/lightwell/scan"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
)

const (
	maxClearinghouseFilesPerRequest = 20
	maxClearinghouseFileBytes       = 50 * 1024 * 1024
	// clearinghouseSubmissionFilename is the fixed filename the intake JSON is
	// stored under in S3. The user-facing name is tracked separately.
	clearinghouseSubmissionFilename = "submission.json"
)

type ClearinghouseHandler struct {
	Uploads dao.ClearinghouseUploadDao
	S3      s3_client.S3Client
}

func checkLightwellClearinghouseAccessible() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if err := handler.CheckLightwellClearinghouseAccessible(c.Request().Context()); err != nil {
				return err
			}
			return next(c)
		}
	}
}

func RegisterClearinghouseRoutes(engine *echo.Group, uploads dao.ClearinghouseUploadDao, s3Client s3_client.S3Client) {
	h := ClearinghouseHandler{Uploads: uploads, S3: s3Client}
	clearinghouse := checkLightwellClearinghouseAccessible()
	addLightwellRoute(engine, http.MethodPost, "/clearinghouse/submissions/create", h.createSubmission, rbac.RbacVerbRead, rbac.LightwellSubmissionUpload, clearinghouse)
	addLightwellRoute(engine, http.MethodPost, "/clearinghouse/submissions/create/csv", h.createCSVSubmission, rbac.RbacVerbRead, rbac.LightwellSubmissionUpload, clearinghouse)
	addLightwellRoute(engine, http.MethodPost, "/clearinghouse/submissions/:uuid/files", h.addSubmissionFiles, rbac.RbacVerbRead, rbac.LightwellSubmissionUpload, clearinghouse)
	addLightwellRoute(engine, http.MethodDelete, "/clearinghouse/submissions/:uuid/files/:filename", h.deleteSubmissionFile, rbac.RbacVerbRead, rbac.LightwellSubmissionUpload, clearinghouse)
	addLightwellRoute(engine, http.MethodPost, "/clearinghouse/submissions/:uuid/submit", h.submitSubmission, rbac.RbacVerbRead, rbac.LightwellSubmissionUpload, clearinghouse)
	addLightwellRoute(engine, http.MethodPost, "/clearinghouse/submissions/:uuid/process", h.processSubmission, rbac.RbacVerbRead, nil)
	addLightwellRoute(engine, http.MethodGet, "/clearinghouse/submissions", h.listSubmissions, rbac.RbacVerbRead, rbac.LightwellSubmissionRead)
	addLightwellRoute(engine, http.MethodGet, "/clearinghouse/submissions/:uuid", h.getSubmission, rbac.RbacVerbRead, rbac.LightwellSubmissionRead)
	addLightwellRoute(engine, http.MethodGet, "/clearinghouse/submissions/:uuid/packages", h.listSubmissionPackages, rbac.RbacVerbRead, rbac.LightwellSubmissionRead)
	addLightwellRoute(engine, http.MethodDelete, "/clearinghouse/submissions/:uuid", h.deleteSubmission, rbac.RbacVerbRead, rbac.LightwellSubmissionUpload, clearinghouse)
	addLightwellRoute(engine, http.MethodGet, "/clearinghouse/submissions/:uuid/submission", h.downloadSubmission, rbac.RbacVerbRead, rbac.LightwellSubmissionRead)
	addLightwellRoute(engine, http.MethodGet, "/clearinghouse/submissions/:uuid/archive", h.downloadSubmissionArchive, rbac.RbacVerbRead, rbac.LightwellSubmissionRead)
	addLightwellRoute(engine, http.MethodGet, "/clearinghouse/submissions/:uuid/files/:filename", h.downloadSubmissionFile, rbac.RbacVerbRead, rbac.LightwellSubmissionRead)

	// Clearinghouse access for STAMS is controlled by the CID-to-username mapping, so mapped users
	// need no permission to read submissions, and process needs none at all (its handler rejects
	// callers outside the mapping). Users outside the mapping still need submission:read to read.
	exemptions := rbac.ServiceExemptions
	exemptions.Add(rbac.NamespaceLightwell, http.MethodPost, "/clearinghouse/submissions/:uuid/process", func(context.Context) bool { return true })
	for _, path := range []string{
		"/clearinghouse/submissions",
		"/clearinghouse/submissions/:uuid",
		"/clearinghouse/submissions/:uuid/packages",
		"/clearinghouse/submissions/:uuid/submission",
		"/clearinghouse/submissions/:uuid/archive",
		"/clearinghouse/submissions/:uuid/files/:filename",
	} {
		exemptions.Add(rbac.NamespaceLightwell, http.MethodGet, path, isClearinghouseMappedUser)
	}
}

// createSubmission godoc
// @Summary      Create a clearinghouse submission
// @ID           createClearinghouseSubmission
// @Description  Create a new clearinghouse submission from an intake submission JSON body, up to 50 MiB. The body must contain a name and a non-empty vulnerabilities array. The name is a user-facing label returned on the submission; the JSON itself is stored as submission.json. Requires the Lightwell clearinghouse feature.
// @Tags         lightwell
// @Accept       json
// @Produce      json
// @Param        body body api.IntakeSubmission true "Intake submission. Must contain a non-empty vulnerabilities array."
// @Success      201 {object} api.ClearinghouseSubmission
// @Failure      400 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      413 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/create [post]
func (h *ClearinghouseHandler) createSubmission(c echo.Context) error {
	_, orgID := handler.GetAccountIdOrgId(c)
	if orgID == "" {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot upload a clearinghouse submission", "Org ID is required")
	}
	username, err := clearinghouseUsername(c)
	if err != nil {
		return err
	}
	body, name, vulns, err := readIntakeSubmission(c)
	if err != nil {
		return err
	}
	return h.createIntakeSubmission(c, orgID, username, name, body, vulns)
}

// createIntakeSubmission stores a validated intake submission JSON body as
// submission.json and responds with the created submission.
func (h *ClearinghouseHandler) createIntakeSubmission(c echo.Context, orgID, username, name string, body []byte, vulns []intakeVulnerability) error {
	// Count possible personal data and secrets. The body is stored unchanged.
	stats, err := scan.JSON(body)
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error reading submission", "Invalid JSON submission")
	}
	count := int32(len(vulns)) //nolint:gosec // vulnerability count is bounded by the 50 MiB body limit
	packages, summary := clearinghousePackages(vulns)

	upload, files, err := h.storeNewClearinghouseJSONSubmission(c, dao.CreateClearinghouseUploadParams{
		UUID:               uuid.New(),
		OrgID:              orgID,
		Username:           username,
		Name:               name,
		Filename:           clearinghouseSubmissionFilename,
		VulnerabilityCount: &count,
		Status:             api.ClearinghouseSubmissionStatusPending,
		Packages:           packages,
		PackageSummary:     &summary,
		FindingsSummary:    clearinghouseFindingsSummary(stats),
	}, body)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, newClearinghouseCaller(c).submission(upload, files))
}

// readIntakeSubmission reads and validates the intake submission JSON body. It
// returns the raw bytes exactly as received (preserving any additional top-level
// metadata), the submission name to store it under, and the vulnerabilities it
// contains.
func readIntakeSubmission(c echo.Context) ([]byte, string, []intakeVulnerability, error) {
	body, err := io.ReadAll(io.LimitReader(c.Request().Body, maxClearinghouseFileBytes+1))
	if err != nil {
		return nil, "", nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading submission", err.Error())
	}
	if int64(len(body)) > maxClearinghouseFileBytes {
		return nil, "", nil, ce.NewErrorResponse(http.StatusRequestEntityTooLarge, "Error reading submission", "Submission exceeds maximum size")
	}
	var parsed struct {
		Name            string                `json:"name"`
		Vulnerabilities []intakeVulnerability `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, "", nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading submission", "Invalid JSON submission")
	}
	name, err := validateIntakeName(parsed.Name)
	if err != nil {
		return nil, "", nil, err
	}
	if len(parsed.Vulnerabilities) == 0 {
		return nil, "", nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading submission", "At least one vulnerability is required")
	}
	for i, v := range parsed.Vulnerabilities {
		if missing := v.missingRequiredField(); missing != "" {
			return nil, "", nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading submission",
				fmt.Sprintf("vulnerabilities[%d] is missing required field %q", i, missing))
		}
	}
	return body, name, parsed.Vulnerabilities, nil
}

// clearinghouseFindingsSummary converts scan counts into the summary stored on
// the submission. It is stored even when nothing was found, so a zero count is
// distinguishable from a submission created before scanning was added.
func clearinghouseFindingsSummary(stats scan.Stats) *api.ClearinghouseFindingsSummary {
	return &api.ClearinghouseFindingsSummary{
		Total:         stats.Total(),
		Emails:        stats[scan.CategoryEmail],
		HomeUsernames: stats[scan.CategoryPathUser],
		Credentials:   stats[scan.CategoryCredential],
		IPAddresses:   stats[scan.CategoryIP],
	}
}

// validateIntakeName returns the trimmed submission name, or an error when it is
// blank or too long.
func validateIntakeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ce.NewErrorResponse(http.StatusBadRequest, "Error reading submission", "A name is required")
	}
	if len(name) > 255 {
		return "", ce.NewErrorResponse(http.StatusBadRequest, "Error reading submission", "Name is too long")
	}
	return name, nil
}

// intakeVulnerability mirrors the required fields of a ReportedVulnerability
// that we verify are present.
type intakeVulnerability struct {
	VulnerabilityID string `json:"vulnerability_id"`
	Packageurl      string `json:"packageurl"`
	Title           string `json:"title"`
	Description     string `json:"description"`
}

// missingRequiredField returns the JSON name of the first required field that is
// absent or empty, or "" when all required fields are present.
func (v intakeVulnerability) missingRequiredField() string {
	for _, f := range []struct {
		name  string
		value string
	}{
		{"vulnerability_id", v.VulnerabilityID},
		{"packageurl", v.Packageurl},
		{"title", v.Title},
		{"description", v.Description},
	} {
		if strings.TrimSpace(f.value) == "" {
			return f.name
		}
	}
	return ""
}

// addSubmissionFiles godoc
// @Summary      Add files to a clearinghouse submission
// @ID           addClearinghouseSubmissionFiles
// @Description  Upload more files onto an existing clearinghouse submission while it is pending and before its stale_at. Anyone in the same org can add files. Requires the Lightwell clearinghouse feature.
// @Tags         lightwell
// @Accept       multipart/form-data
// @Produce      json
// @Param        uuid  path   string true "Clearinghouse submission UUID"
// @Param        files formData file true "Files to add. Repeat the field to upload multiple files."
// @Success      200 {object} api.ClearinghouseSubmission
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      413 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/files [post]
func (h *ClearinghouseHandler) addSubmissionFiles(c echo.Context) error {
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return clearinghouseStoreError(err, "Error fetching clearinghouse submission")
	}
	caller := newClearinghouseCaller(c)
	if err := caller.checkAddFiles(upload); err != nil {
		return err
	}

	headers, err := clearinghouseFormFiles(c)
	if err != nil {
		return err
	}
	prepared, err := prepareClearinghouseFiles(headers)
	if err != nil {
		return err
	}
	if _, err = h.storeClearinghouseFiles(c, upload.UUID, prepared); err != nil {
		return err
	}
	files, err := h.Uploads.ListFiles(c.Request().Context(), upload.UUID)
	if err != nil {
		return clearinghouseStoreError(err, "Error listing clearinghouse submission files")
	}
	return c.JSON(http.StatusOK, caller.submission(upload, files))
}

// deleteSubmissionFile godoc
// @Summary      Delete a clearinghouse submission file
// @ID           deleteClearinghouseSubmissionFile
// @Description  Delete one file from a clearinghouse submission while it is pending. Deleting the file that was uploaded with the submission removes the submission and every file stored with it. Only the user who created the submission can delete files. Requires the Lightwell clearinghouse feature.
// @Tags         lightwell
// @Param        uuid     path string true "Clearinghouse submission UUID"
// @Param        filename path string true "File name"
// @Success      204 "Deleted"
// @Failure      400 {object} ce.ErrorResponse
// @Failure      403 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/files/{filename} [delete]
func (h *ClearinghouseHandler) deleteSubmissionFile(c echo.Context) error {
	filename, err := cleanClearinghouseFilename(c.Param("filename"))
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error deleting clearinghouse submission file", err.Error())
	}
	upload, err := h.fetchClearinghouseUpload(c, "Cannot delete clearinghouse submission file")
	if err != nil {
		return err
	}
	err = newClearinghouseCaller(c).checkDeleteFile(upload)
	if err != nil {
		return err
	}
	if filename == upload.Filename {
		err = h.Uploads.DeleteIfUploading(c.Request().Context(), upload.UUID, func(files []dao.ClearinghouseUploadFile) error {
			for _, file := range files {
				if err := h.deleteClearinghouseObject(c, file.Filepath); err != nil {
					return err
				}
			}
			return nil
		})
	} else {
		err = h.Uploads.DeleteFileIfUploading(c.Request().Context(), upload.UUID, filename, func(file dao.ClearinghouseUploadFile) error {
			return h.deleteClearinghouseObject(c, file.Filepath)
		})
	}
	if err != nil {
		return clearinghouseDeleteError(err, "Error deleting clearinghouse submission file", "File not found")
	}
	return c.NoContent(http.StatusNoContent)
}

// deleteSubmission godoc
// @Summary      Delete a clearinghouse submission
// @ID           deleteClearinghouseSubmission
// @Description  Delete a clearinghouse submission and its files while it is pending. Only the user who created the submission can delete it. Requires the Lightwell clearinghouse feature.
// @Tags         lightwell
// @Param        uuid path string true "Clearinghouse submission UUID"
// @Success      204 "Deleted"
// @Failure      400 {object} ce.ErrorResponse
// @Failure      403 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid} [delete]
func (h *ClearinghouseHandler) deleteSubmission(c echo.Context) error {
	upload, err := h.fetchClearinghouseUpload(c, "Cannot delete clearinghouse submission")
	if err != nil {
		return err
	}
	err = newClearinghouseCaller(c).checkDeleteSubmission(upload)
	if err != nil {
		return err
	}
	err = h.Uploads.DeleteIfUploading(c.Request().Context(), upload.UUID, func(files []dao.ClearinghouseUploadFile) error {
		for _, file := range files {
			if err := h.deleteClearinghouseObject(c, file.Filepath); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return clearinghouseDeleteError(err, "Error deleting clearinghouse submission", "Submission not found")
	}
	return c.NoContent(http.StatusNoContent)
}

// fetchClearinghouseUpload loads the submission named by the :uuid path parameter.
// It does not check whether the caller may access it.
func (h *ClearinghouseHandler) fetchClearinghouseUpload(c echo.Context, title string) (dao.ClearinghouseUpload, error) {
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return dao.ClearinghouseUpload{}, err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return dao.ClearinghouseUpload{}, clearinghouseStoreError(err, title)
	}
	return upload, nil
}

func (h *ClearinghouseHandler) deleteClearinghouseObject(c echo.Context, storageKey string) error {
	if h.S3 == nil {
		return ce.NewErrorResponse(http.StatusInternalServerError, "Error deleting clearinghouse submission", "s3 not configured")
	}
	if err := h.S3.Delete(c.Request().Context(), storageKey); err != nil {
		return ce.NewErrorResponse(http.StatusInternalServerError, "Error deleting clearinghouse submission", err.Error())
	}
	return nil
}

func clearinghouseDeleteError(err error, title, missing string) error {
	var response ce.ErrorResponse
	if errors.As(err, &response) {
		return response
	}
	if errors.Is(err, dao.ErrClearinghouseSubmissionClosed) {
		return ce.NewErrorResponse(http.StatusConflict, title, "Submission has been submitted and can no longer be changed")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ce.NewErrorResponse(http.StatusNotFound, title, missing)
	}
	return clearinghouseStoreError(err, title)
}

// submitSubmission godoc
// @Summary      Submit a clearinghouse submission
// @ID           submitClearinghouseSubmission
// @Description  Conclude a clearinghouse submission. Sets its status from pending to submitted and records the time and the username of the caller. Only the user who created the submission can submit it, before its stale_at; after that the submission becomes stale. Requires the Lightwell clearinghouse feature.
// @Tags         lightwell
// @Produce      json
// @Param        uuid path string true "Clearinghouse submission UUID"
// @Success      200 {object} api.ClearinghouseSubmission
// @Failure      400 {object} ce.ErrorResponse
// @Failure      403 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/submit [post]
func (h *ClearinghouseHandler) submitSubmission(c echo.Context) error {
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return clearinghouseStoreError(err, "Error submitting clearinghouse submission")
	}
	caller := newClearinghouseCaller(c)
	if err := caller.checkSubmit(upload); err != nil {
		return err
	}
	updated, err := h.Uploads.Submit(c.Request().Context(), upload.UUID, caller.username)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ce.NewErrorResponse(http.StatusConflict, "Cannot submit clearinghouse submission", "Submission has been submitted and can no longer be changed")
		}
		return clearinghouseStoreError(err, "Error submitting clearinghouse submission")
	}
	files, err := h.Uploads.ListFiles(c.Request().Context(), upload.UUID)
	if err != nil {
		return clearinghouseStoreError(err, "Error listing clearinghouse submission files")
	}
	return c.JSON(http.StatusOK, caller.submission(updated, files))
}

// processSubmission godoc
// @Summary      Process a clearinghouse submission
// @ID           processClearinghouseSubmission
// @Description  Mark a submitted clearinghouse submission as processed. Records the time and the username of the caller. Requires the Lightwell clearinghouse read feature, and the caller must be listed on the submission's CID.
// @Tags         lightwell
// @Produce      json
// @Param        uuid path string true "Clearinghouse submission UUID"
// @Success      200 {object} api.ClearinghouseSubmission
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/process [post]
func (h *ClearinghouseHandler) processSubmission(c echo.Context) error {
	caller := newClearinghouseCaller(c)
	// Reject callers without the read feature before looking the submission up.
	if caller.readErr != nil {
		return caller.readErr
	}
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return clearinghouseStoreError(err, "Error processing clearinghouse submission")
	}
	if err := caller.checkProcess(upload); err != nil {
		return err
	}
	updated, err := h.Uploads.Process(c.Request().Context(), upload.UUID, caller.username)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ce.NewErrorResponse(http.StatusConflict, "Cannot process clearinghouse submission", "Submission cannot be processed")
		}
		return clearinghouseStoreError(err, "Error processing clearinghouse submission")
	}
	files, err := h.Uploads.ListFiles(c.Request().Context(), upload.UUID)
	if err != nil {
		return clearinghouseStoreError(err, "Error listing clearinghouse submission files")
	}
	return c.JSON(http.StatusOK, caller.submission(updated, files))
}

// listSubmissions godoc
// @Summary      List clearinghouse submissions
// @ID           listClearinghouseSubmissions
// @Description  Customers with Lightwell clearinghouse see every submission in their org, including submissions that are still pending. Callers with Lightwell clearinghouse read see submissions for CIDs that list their username, except stale ones and deleted ones that were never submitted. File contents are not included. Once a submission's files are deleted its status is deleted, and it is still listed without files.
// @Tags         lightwell
// @Produce      json
// @Param        limit  query int false "Number of items to include in response. Default value: 100."
// @Param        offset query int false "Starting point for retrieving a subset of results. Default value: 0."
// @Success      200 {object} api.ClearinghouseSubmissionCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions [get]
func (h *ClearinghouseHandler) listSubmissions(c echo.Context) error {
	caller := newClearinghouseCaller(c)
	page := clearinghousePage(c)
	params, err := caller.listParams(page)
	if err != nil {
		return err
	}
	uploads, err := h.Uploads.List(c.Request().Context(), params)
	if err != nil {
		return clearinghouseStoreError(err, "Error listing clearinghouse submissions")
	}
	total, err := h.Uploads.Count(c.Request().Context(), params)
	if err != nil {
		return clearinghouseStoreError(err, "Error listing clearinghouse submissions")
	}

	filesByUpload := map[uuid.UUID][]dao.ClearinghouseUploadFile{}
	if len(uploads) > 0 {
		ids := make([]uuid.UUID, len(uploads))
		for i, upload := range uploads {
			ids[i] = upload.UUID
		}
		files, filesErr := h.Uploads.ListFilesByUploads(c.Request().Context(), ids)
		if filesErr != nil {
			return clearinghouseStoreError(filesErr, "Error listing clearinghouse submission files")
		}
		for _, file := range files {
			filesByUpload[file.UploadUUID] = append(filesByUpload[file.UploadUUID], file)
		}
	}

	response := api.ClearinghouseSubmissionCollectionResponse{Data: make([]api.ClearinghouseSubmissionWithCID, 0, len(uploads))}
	for _, upload := range uploads {
		response.Data = append(response.Data, caller.submissionWithCID(upload, filesByUpload[upload.UUID]))
	}
	return c.JSON(http.StatusOK, handler.SetCollectionResponseMetadata(&response, c, total))
}

// getSubmission godoc
// @Summary      Get a clearinghouse submission
// @ID           getClearinghouseSubmission
// @Description  Customers with Lightwell clearinghouse can fetch their own submission. Callers with Lightwell clearinghouse read can fetch a submission when their username is listed on its CID, unless it is stale or was deleted without being submitted. File contents are not included.
// @Tags         lightwell
// @Produce      json
// @Param        uuid path string true "Clearinghouse submission UUID"
// @Success      200 {object} api.ClearinghouseSubmissionWithCID
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid} [get]
func (h *ClearinghouseHandler) getSubmission(c echo.Context) error {
	caller := newClearinghouseCaller(c)
	upload, err := h.visibleUpload(c, caller)
	if err != nil {
		return err
	}
	files, err := h.Uploads.ListFiles(c.Request().Context(), upload.UUID)
	if err != nil {
		return clearinghouseStoreError(err, "Error listing clearinghouse submission files")
	}
	return c.JSON(http.StatusOK, caller.submissionWithCID(upload, files))
}

// listSubmissionPackages godoc
// @Summary      List the packages in a clearinghouse submission
// @ID           listClearinghouseSubmissionPackages
// @Description  List the unique packages referenced by the vulnerabilities in a submission's JSON, in the order they first appear. Packages are unique by ecosystem, namespace, name and version. A packageurl is valid when it parses as a Package URL and includes a version. A packageurl without a version keeps its ecosystem with valid_purl false; one that does not parse is listed under the Unknown ecosystem with valid_purl false. Visible to the same callers as the submission.
// @Tags         lightwell
// @Produce      json
// @Param        uuid       path  string true  "Clearinghouse submission UUID"
// @Param        ecosystem  query string false "A comma separated list of ecosystems to filter on, for example Java,Unknown"
// @Param        valid_purl query bool   false "Only list packages whose packageurl is (true) or is not (false) valid. Valid means it parses as a Package URL and includes a version."
// @Param        limit      query int    false "Number of items to include in response. Use it to control the number of items, particularly when dealing with large datasets. Default value: `100`."
// @Param        offset     query int    false "Starting point for retrieving a subset of results. Default value: 0."
// @Success      200 {object} api.ClearinghouseSubmissionPackageCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/packages [get]
func (h *ClearinghouseHandler) listSubmissionPackages(c echo.Context) error {
	upload, err := h.visibleUpload(c, newClearinghouseCaller(c))
	if err != nil {
		return err
	}
	params, err := clearinghousePackageFilters(c)
	if err != nil {
		return err
	}
	page := clearinghousePage(c)
	params.Limit = page.limit
	params.Offset = page.offset
	packages, total, err := h.Uploads.ListPackages(c.Request().Context(), upload.UUID, params)
	if err != nil {
		return clearinghouseStoreError(err, "Error listing clearinghouse submission packages")
	}
	response := api.ClearinghouseSubmissionPackageCollectionResponse{Data: make([]api.ClearinghouseSubmissionPackage, 0, len(packages))}
	for _, pkg := range packages {
		response.Data = append(response.Data, clearinghouseSubmissionPackage(pkg))
	}
	return c.JSON(http.StatusOK, handler.SetCollectionResponseMetadata(&response, c, total))
}

// downloadSubmission godoc
// @Summary      Download a clearinghouse submission
// @ID           downloadClearinghouseSubmission
// @Description  Download the file that was uploaded when the clearinghouse submission was created. Only callers with the Lightwell clearinghouse read feature can download it, once the submission is submitted or processed and their username is listed on its CID, until its files are deleted (status deleted). Customers, including the author, cannot download it.
// @Tags         lightwell
// @Produce      application/octet-stream
// @Param        uuid path string true "Clearinghouse submission UUID"
// @Success      200 {file} file
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/submission [get]
func (h *ClearinghouseHandler) downloadSubmission(c echo.Context) error {
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return clearinghouseStoreError(err, "Error fetching clearinghouse submission")
	}
	return h.downloadClearinghouseFile(c, upload.Filename)
}

// downloadSubmissionArchive godoc
// @Summary      Download a clearinghouse submission archive
// @ID           downloadClearinghouseSubmissionArchive
// @Description  Download the submission file and every other file in the submission as a zip archive. Only callers with the Lightwell clearinghouse read feature can download it, once the submission is submitted or processed and their username is listed on its CID, until its files are deleted (status deleted). Customers, including the author, cannot download it.
// @Tags         lightwell
// @Produce      application/zip
// @Param        uuid path string true "Clearinghouse submission UUID"
// @Success      200 {file} file
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/archive [get]
func (h *ClearinghouseHandler) downloadSubmissionArchive(c echo.Context) error {
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return clearinghouseStoreError(err, "Error downloading clearinghouse submission")
	}
	if err := newClearinghouseCaller(c).checkDownload(upload); err != nil {
		return err
	}
	files, err := h.Uploads.ListFiles(c.Request().Context(), uploadID)
	if err != nil {
		return clearinghouseStoreError(err, "Error downloading clearinghouse submission")
	}
	if h.S3 == nil {
		return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading clearinghouse submission", "s3 not configured")
	}

	ordered := clearinghouseArchiveFiles(files, upload.Filename)
	bodies := make([]io.ReadCloser, 0, len(ordered))
	closeBodies := func(from int) {
		for i := from; i < len(bodies); i++ {
			bodies[i].Close()
		}
	}
	for _, file := range ordered {
		body, err := h.S3.Get(c.Request().Context(), file.Filepath)
		if err != nil {
			closeBodies(0)
			return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading clearinghouse submission", err.Error())
		}
		bodies = append(bodies, body)
	}

	c.Response().Header().Set(echo.HeaderContentType, "application/zip")
	c.Response().Header().Set(echo.HeaderContentDisposition, "attachment; filename=\""+uploadID.String()+".zip\"")
	c.Response().WriteHeader(http.StatusOK)
	archive := zip.NewWriter(c.Response())
	for i, file := range ordered {
		entry, err := archive.Create(file.Filename)
		if err != nil {
			closeBodies(i)
			_ = archive.Flush()
			return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading clearinghouse submission", err.Error())
		}
		_, err = io.Copy(entry, bodies[i])
		bodies[i].Close()
		if err != nil {
			closeBodies(i + 1)
			_ = archive.Flush()
			return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading clearinghouse submission", err.Error())
		}
	}
	if err := archive.Close(); err != nil {
		return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading clearinghouse submission", err.Error())
	}
	return nil
}

func clearinghouseArchiveFiles(files []dao.ClearinghouseUploadFile, submissionFilename string) []dao.ClearinghouseUploadFile {
	ordered := append([]dao.ClearinghouseUploadFile(nil), files...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Filename == submissionFilename {
			return true
		}
		if ordered[j].Filename == submissionFilename {
			return false
		}
		return ordered[i].Filename < ordered[j].Filename
	})
	return ordered
}

// downloadSubmissionFile godoc
// @Summary      Download a clearinghouse submission file
// @ID           downloadClearinghouseSubmissionFile
// @Description  Download a file stored with a clearinghouse submission. Only callers with the Lightwell clearinghouse read feature can download it, once the submission is submitted or processed and their username is listed on its CID, until its files are deleted (status deleted). Customers, including the author, cannot download it.
// @Tags         lightwell
// @Produce      application/octet-stream
// @Param        uuid     path string true "Clearinghouse submission UUID"
// @Param        filename path string true "File name"
// @Success      200 {file} file
// @Failure      400 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      409 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /clearinghouse/submissions/{uuid}/files/{filename} [get]
func (h *ClearinghouseHandler) downloadSubmissionFile(c echo.Context) error {
	filename, err := cleanClearinghouseFilename(c.Param("filename"))
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error downloading clearinghouse submission file", err.Error())
	}
	return h.downloadClearinghouseFile(c, filename)
}

func (h *ClearinghouseHandler) downloadClearinghouseFile(c echo.Context, filename string) error {
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return clearinghouseStoreError(err, "Error fetching clearinghouse submission")
	}
	if err := newClearinghouseCaller(c).checkDownload(upload); err != nil {
		return err
	}
	file, err := h.Uploads.GetFileByName(c.Request().Context(), uploadID, filename)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ce.NewErrorResponse(http.StatusNotFound, "Error downloading clearinghouse submission file", "File not found")
		}
		return clearinghouseStoreError(err, "Error downloading clearinghouse submission file")
	}
	if h.S3 == nil {
		return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading clearinghouse submission file", "s3 not configured")
	}
	body, err := h.S3.Get(c.Request().Context(), file.Filepath)
	if err != nil {
		return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading clearinghouse submission file", err.Error())
	}
	defer body.Close()
	c.Response().Header().Set(echo.HeaderContentDisposition, "attachment; filename=\""+filename+"\"")
	return c.Stream(http.StatusOK, "application/octet-stream", body)
}

type preparedClearinghouseFile struct {
	name   string
	header *multipart.FileHeader
}

func clearinghouseFormFiles(c echo.Context) ([]*multipart.FileHeader, error) {
	form, err := c.MultipartForm()
	if err != nil {
		return nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", "Files are required")
	}
	files := form.File["files"]
	if len(files) == 0 {
		return nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", "At least one file is required")
	}
	if len(files) > maxClearinghouseFilesPerRequest {
		return nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", "Too many files")
	}
	return files, nil
}

func prepareClearinghouseFiles(headers []*multipart.FileHeader) ([]preparedClearinghouseFile, error) {
	prepared := make([]preparedClearinghouseFile, 0, len(headers))
	seen := map[string]struct{}{}
	for _, header := range headers {
		name, err := cleanClearinghouseFilename(header.Filename)
		if err != nil {
			return nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", err.Error())
		}
		if _, ok := seen[name]; ok {
			return nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", "Duplicate filename "+name)
		}
		seen[name] = struct{}{}
		if header.Size <= 0 {
			return nil, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", "Size must be greater than 0")
		}
		if header.Size > maxClearinghouseFileBytes {
			return nil, ce.NewErrorResponse(http.StatusRequestEntityTooLarge, "Error reading upload", "File exceeds maximum upload size")
		}
		prepared = append(prepared, preparedClearinghouseFile{name: name, header: header})
	}
	return prepared, nil
}

type openedClearinghouseFile struct {
	body multipart.File
	size int64
	scan scan.FileResult
}

func (h *ClearinghouseHandler) storeNewClearinghouseJSONSubmission(c echo.Context, upload dao.CreateClearinghouseUploadParams, body []byte) (dao.ClearinghouseUpload, []dao.ClearinghouseUploadFile, error) {
	username, err := clearinghouseUsername(c)
	if err != nil {
		return dao.ClearinghouseUpload{}, nil, err
	}
	if h.S3 == nil {
		return dao.ClearinghouseUpload{}, nil, ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading clearinghouse submission", "s3 not configured")
	}
	params := []dao.CreateClearinghouseUploadFileParams{{
		UUID:       uuid.New(),
		UploadUUID: upload.UUID,
		Filename:   upload.Filename,
		Filepath:   clearinghouseStorageKey(upload.UUID, upload.Filename),
		Username:   username,
		Submission: true,
	}}

	var uploaded []string
	storedUpload, storedFiles, err := h.Uploads.CreateWithFiles(c.Request().Context(), upload, params, func(rows []dao.ClearinghouseUploadFile) error {
		for i := range rows {
			if err := h.S3.Put(c.Request().Context(), rows[i].Filepath, bytes.NewReader(body), int64(len(body))); err != nil {
				return err
			}
			uploaded = append(uploaded, rows[i].Filepath)
		}
		return nil
	})
	if err != nil {
		return dao.ClearinghouseUpload{}, nil, h.failClearinghouseStore(c, uploaded, err)
	}
	return storedUpload, storedFiles, nil
}

func (h *ClearinghouseHandler) storeClearinghouseFiles(c echo.Context, uploadID uuid.UUID, files []preparedClearinghouseFile) ([]dao.ClearinghouseUploadFile, error) {
	opened, params, closeOpened, err := h.prepareClearinghouseStore(c, uploadID, files)
	if err != nil {
		return nil, err
	}
	defer closeOpened()

	var uploaded []string
	stored, err := h.Uploads.CreateFiles(c.Request().Context(), params, func(rows []dao.ClearinghouseUploadFile) error {
		return h.putClearinghouseObjects(c, opened, rows, &uploaded)
	})
	if err != nil {
		return nil, h.failClearinghouseStore(c, uploaded, err)
	}
	return stored, nil
}

func (h *ClearinghouseHandler) prepareClearinghouseStore(c echo.Context, uploadID uuid.UUID, files []preparedClearinghouseFile) ([]openedClearinghouseFile, []dao.CreateClearinghouseUploadFileParams, func(), error) {
	username, err := clearinghouseUsername(c)
	if err != nil {
		return nil, nil, nil, err
	}
	if h.S3 == nil {
		return nil, nil, nil, ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading clearinghouse submission", "s3 not configured")
	}
	opened := make([]openedClearinghouseFile, 0, len(files))
	closeOpened := func() {
		for i := range opened {
			opened[i].body.Close()
		}
	}
	for i := range files {
		body, size, err := openClearinghouseFile(files[i])
		if err != nil {
			closeOpened()
			return nil, nil, nil, err
		}
		result, err := scanClearinghouseFile(body, size)
		if err != nil {
			body.Close()
			closeOpened()
			return nil, nil, nil, err
		}
		opened = append(opened, openedClearinghouseFile{body: body, size: size, scan: result})
	}
	params := make([]dao.CreateClearinghouseUploadFileParams, len(files))
	for i := range files {
		params[i] = dao.CreateClearinghouseUploadFileParams{
			UUID:       uuid.New(),
			UploadUUID: uploadID,
			Filename:   files[i].name,
			Filepath:   clearinghouseStorageKey(uploadID, files[i].name),
			Username:   username,
		}
		setClearinghouseFileScan(&params[i], opened[i].scan)
	}
	return opened, params, closeOpened, nil
}

func (h *ClearinghouseHandler) putClearinghouseObjects(c echo.Context, opened []openedClearinghouseFile, rows []dao.ClearinghouseUploadFile, uploaded *[]string) error {
	for i := range rows {
		if err := h.S3.Put(c.Request().Context(), rows[i].Filepath, opened[i].body, opened[i].size); err != nil {
			return err
		}
		*uploaded = append(*uploaded, rows[i].Filepath)
	}
	return nil
}

func (h *ClearinghouseHandler) failClearinghouseStore(c echo.Context, uploaded []string, err error) error {
	cleanupErr := h.removeClearinghouseObjects(c, uploaded)
	if cleanupErr != nil {
		err = errors.Join(err, cleanupErr)
	}
	if errors.Is(err, dao.ErrClearinghouseSubmissionClosed) {
		return ce.NewErrorResponse(http.StatusConflict, "Cannot add files to clearinghouse submission", "Submission has been submitted and can no longer be changed")
	}
	if errors.Is(err, dao.ErrClearinghouseSubmissionExpired) {
		return ce.NewErrorResponse(http.StatusConflict, "Cannot add files to clearinghouse submission", clearinghouseStaleConflict())
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) || errors.Is(err, pgx.ErrNoRows) {
		return clearinghouseStoreError(err, "Error creating clearinghouse submission file")
	}
	return ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading clearinghouse submission", err.Error())
}

func (h *ClearinghouseHandler) removeClearinghouseObjects(c echo.Context, keys []string) error {
	var errs []error
	for _, key := range keys {
		if err := h.S3.Delete(c.Request().Context(), key); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func openClearinghouseFile(file preparedClearinghouseFile) (multipart.File, int64, error) {
	body, err := file.header.Open()
	if err != nil {
		return nil, 0, ce.NewErrorResponse(http.StatusBadRequest, "Error opening upload", err.Error())
	}
	n, err := io.Copy(io.Discard, io.LimitReader(body, maxClearinghouseFileBytes+1))
	if err != nil {
		body.Close()
		return nil, 0, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", err.Error())
	}
	if n > maxClearinghouseFileBytes {
		body.Close()
		return nil, 0, ce.NewErrorResponse(http.StatusRequestEntityTooLarge, "Error reading upload", "File exceeds maximum upload size")
	}
	if _, err = body.Seek(0, io.SeekStart); err != nil {
		body.Close()
		return nil, 0, ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading clearinghouse submission", err.Error())
	}
	return body, n, nil
}

// scanClearinghouseFile counts the possible personal data and secrets in an
// opened reproducer file, then rewinds it so it is stored unchanged.
func scanClearinghouseFile(body multipart.File, size int64) (scan.FileResult, error) {
	result, err := scan.File(body, size)
	if err != nil {
		return scan.FileResult{}, ce.NewErrorResponse(http.StatusBadRequest, "Error reading upload", err.Error())
	}
	if _, err = body.Seek(0, io.SeekStart); err != nil {
		return scan.FileResult{}, ce.NewErrorResponse(http.StatusInternalServerError, "Error uploading clearinghouse submission", err.Error())
	}
	return result, nil
}

// setClearinghouseFileScan stores a file's scan result on its row.
func setClearinghouseFileScan(params *dao.CreateClearinghouseUploadFileParams, result scan.FileResult) {
	params.ScanStatus = &result.Status
	if result.Reason != "" {
		params.NotScannedReason = &result.Reason
	}
	if result.Stats != nil {
		params.FindingsSummary = clearinghouseFindingsSummary(result.Stats)
	}
}

func (h *ClearinghouseHandler) visibleUpload(c echo.Context, caller clearinghouseCaller) (dao.ClearinghouseUpload, error) {
	uploadID, err := parseClearinghouseUUID(c.Param("uuid"))
	if err != nil {
		return dao.ClearinghouseUpload{}, err
	}
	upload, err := h.Uploads.Get(c.Request().Context(), uploadID)
	if err != nil {
		return dao.ClearinghouseUpload{}, clearinghouseStoreError(err, "Error fetching clearinghouse submission")
	}
	allowed, err := caller.allowsUpload(upload)
	if err != nil {
		return dao.ClearinghouseUpload{}, err
	}
	if !allowed {
		return dao.ClearinghouseUpload{}, ce.NewErrorResponse(http.StatusNotFound, "Error fetching clearinghouse submission", "Submission not found")
	}
	return upload, nil
}

type clearinghousePageParams struct {
	limit  int32
	offset int32
}

func clearinghousePage(c echo.Context) clearinghousePageParams {
	page := handler.ParsePagination(c)
	if page.Offset < 0 {
		page.Offset = 0
	}
	return clearinghousePageParams{limit: int32(page.Limit), offset: int32(page.Offset)} //nolint:gosec // pagination limit is capped at 200
}

func parseClearinghouseUUID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.UUID{}, ce.NewErrorResponse(http.StatusBadRequest, "Error binding parameters", "Invalid submission UUID")
	}
	return id, nil
}

func cleanClearinghouseFilename(name string) (string, error) {
	if name == "" || path.Base(name) != name || name == "." || name == ".." || strings.ContainsAny(name, "/\\\"\r\n") {
		return "", errors.New("invalid filename")
	}
	if len(name) > 255 {
		return "", errors.New("filename is too long")
	}
	return name, nil
}

func clearinghouseStorageKey(uploadID uuid.UUID, filename string) string {
	return "uploads/" + uploadID.String() + "/" + filename
}

func clearinghouseStoreError(err error, title string) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ce.NewErrorResponse(http.StatusConflict, title, "A file with that name already exists")
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ce.NewErrorResponse(http.StatusNotFound, title, "Submission not found")
	}
	return ce.NewErrorResponse(http.StatusInternalServerError, title, err.Error())
}

// isClearinghouseMappedUser reports whether the caller is listed on a CID in the clearinghouse mapping.
func isClearinghouseMappedUser(ctx context.Context) bool {
	return handler.CheckLightwellClearinghouseReadAccessible(ctx) == nil
}

func clearinghouseUsername(c echo.Context) (string, error) {
	id := identity.GetIdentity(c.Request().Context())
	if id.Identity.User != nil && id.Identity.User.Username != "" {
		return id.Identity.User.Username, nil
	}
	if id.Identity.ServiceAccount != nil && id.Identity.ServiceAccount.Username != "" {
		return id.Identity.ServiceAccount.Username, nil
	}
	return "", ce.NewErrorResponse(http.StatusBadRequest, "Missing user identity", "Username is required")
}
