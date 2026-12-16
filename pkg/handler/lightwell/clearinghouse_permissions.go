package lightwell

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/labstack/echo/v4"
)

// clearinghouseCaller holds everything about the requesting identity that the
// clearinghouse permission rules depend on. Every clearinghouse handler checks
// access through its check* methods, and the can_* flags returned on
// submissions are derived from the same methods, so each rule lives in one place.
type clearinghouseCaller struct {
	orgID       string
	username    string
	usernameErr error
	// featureErr is nil when the caller has the Lightwell clearinghouse (customer) feature.
	featureErr error
	// readErr is nil when the caller has the Lightwell clearinghouse read feature.
	readErr error
}

func newClearinghouseCaller(c echo.Context) clearinghouseCaller {
	ctx := c.Request().Context()
	_, orgID := handler.GetAccountIdOrgId(c)
	username, usernameErr := clearinghouseUsername(c)
	return clearinghouseCaller{
		orgID:       orgID,
		username:    username,
		usernameErr: usernameErr,
		featureErr:  handler.CheckLightwellClearinghouseAccessible(ctx),
		readErr:     handler.CheckLightwellClearinghouseReadAccessible(ctx),
	}
}

// listParams returns the caller's org when they have the clearinghouse feature,
// plus the orgs whose CID lists their username when they have clearinghouse read.
// A caller with both sees the union. Read access does not hide the caller's org.
// Submissions only the customer may see (see customerOnly) are only listed for the caller's own org.
func (p clearinghouseCaller) listParams(page clearinghousePageParams) (dao.ListClearinghouseUploadsParams, error) {
	if p.readErr == nil {
		if p.usernameErr != nil {
			return dao.ListClearinghouseUploadsParams{}, p.usernameErr
		}
		orgIDs := config.Get().Clients.Lightwell.ClearinghouseMapping.OrgIDsForUser(p.username)
		if orgIDs == nil {
			orgIDs = []string{}
		}
		if p.featureErr == nil && p.orgID != "" && !slices.Contains(orgIDs, p.orgID) {
			orgIDs = append(orgIDs, p.orgID)
			slices.Sort(orgIDs)
		}
		params := dao.ListClearinghouseUploadsParams{
			OrgIDs:           orgIDs,
			RestrictOrgIDs:   true,
			HideCustomerOnly: true,
			Limit:            page.limit,
			Offset:           page.offset,
		}
		if p.featureErr == nil && p.orgID != "" {
			orgID := p.orgID
			params.CustomerOrgID = &orgID
		}
		return params, nil
	}
	if p.featureErr != nil {
		return dao.ListClearinghouseUploadsParams{}, ce.NewErrorResponse(http.StatusBadRequest, "Cannot access clearinghouse submissions",
			"Neither the user nor account is allowed.")
	}
	orgID := p.orgID
	return dao.ListClearinghouseUploadsParams{
		OrgID:  &orgID,
		Limit:  page.limit,
		Offset: page.offset,
	}, nil
}

// allowsOrg reports whether this caller may see a submission in orgID.
// A customer can see their own org even when they also have clearinghouse read.
// A read caller can see an org when their username is listed on its CID.
func (p clearinghouseCaller) allowsOrg(orgID string) (bool, error) {
	if p.featureErr == nil && p.orgID == orgID {
		return true, nil
	}
	if p.readErr == nil {
		if p.usernameErr != nil {
			return false, p.usernameErr
		}
		return config.Get().Clients.Lightwell.ClearinghouseMapping.Allows(p.username, orgID), nil
	}
	if p.featureErr != nil {
		return false, ce.NewErrorResponse(http.StatusBadRequest, "Cannot access clearinghouse submissions",
			"Neither the user nor account is allowed.")
	}
	return p.orgID == orgID, nil
}

// allowsUpload reports whether this caller may see the submission. Submissions
// only the customer may see (see customerOnly) are never visible through
// clearinghouse read access.
func (p clearinghouseCaller) allowsUpload(upload dao.ClearinghouseUpload) (bool, error) {
	if p.hidesCustomerOnly(upload) {
		return false, nil
	}
	return p.allowsOrg(upload.OrgID)
}

// ownsOrg reports whether orgID is the caller's own org and the caller has the clearinghouse feature.
func (p clearinghouseCaller) ownsOrg(orgID string) bool {
	return p.featureErr == nil && p.orgID == orgID
}

// checkAddFiles allows any member of the submission's org with the clearinghouse
// feature to add files while the submission is pending and within its submit window.
func (p clearinghouseCaller) checkAddFiles(upload dao.ClearinghouseUpload) error {
	if p.featureErr != nil {
		return p.featureErr
	}
	if upload.OrgID != p.orgID {
		return ce.NewErrorResponse(http.StatusNotFound, "Error fetching clearinghouse submission", "Submission not found")
	}
	return checkOpen(upload, "Cannot add files to clearinghouse submission")
}

// checkDeleteSubmission allows only the author to delete a pending submission.
func (p clearinghouseCaller) checkDeleteSubmission(upload dao.ClearinghouseUpload) error {
	return p.checkAuthorPending(upload, "Cannot delete clearinghouse submission", "Only the user who created the submission can delete it")
}

// checkDeleteFile allows only the author to delete files from a pending submission.
func (p clearinghouseCaller) checkDeleteFile(upload dao.ClearinghouseUpload) error {
	return p.checkAuthorPending(upload, "Cannot delete clearinghouse submission file", "Only the user who created the submission can delete files")
}

// checkSubmit allows only the author to submit a pending submission within its submit window.
func (p clearinghouseCaller) checkSubmit(upload dao.ClearinghouseUpload) error {
	if p.featureErr != nil {
		return p.featureErr
	}
	if upload.OrgID != p.orgID {
		return ce.NewErrorResponse(http.StatusNotFound, "Error submitting clearinghouse submission", "Submission not found")
	}
	if p.usernameErr != nil {
		return p.usernameErr
	}
	if upload.Username != p.username {
		return ce.NewErrorResponse(http.StatusForbidden, "Cannot submit clearinghouse submission", "Only the user who created the submission can submit it")
	}
	return checkOpen(upload, "Cannot submit clearinghouse submission")
}

// checkProcess allows a read caller to process a submitted submission when their
// username is listed on that submission's CID.
func (p clearinghouseCaller) checkProcess(upload dao.ClearinghouseUpload) error {
	if p.readErr != nil {
		return p.readErr
	}
	if p.usernameErr != nil {
		return p.usernameErr
	}
	if !config.Get().Clients.Lightwell.ClearinghouseMapping.Allows(p.username, upload.OrgID) || p.hidesCustomerOnly(upload) {
		return ce.NewErrorResponse(http.StatusNotFound, "Error processing clearinghouse submission", "Submission not found")
	}
	if upload.Status != api.ClearinghouseSubmissionStatusSubmitted {
		return ce.NewErrorResponse(http.StatusConflict, "Cannot process clearinghouse submission", clearinghouseProcessConflict(upload.Status))
	}
	return nil
}

// checkDownload allows a read caller to download a submitted or processed
// submission when their username is listed on its CID, until its files are
// deleted. Customers, including the author, cannot download files from a submission.
func (p clearinghouseCaller) checkDownload(upload dao.ClearinghouseUpload) error {
	if p.readErr == nil {
		if p.usernameErr != nil {
			return p.usernameErr
		}
		if !config.Get().Clients.Lightwell.ClearinghouseMapping.Allows(p.username, upload.OrgID) || p.hidesCustomerOnly(upload) {
			return ce.NewErrorResponse(http.StatusNotFound, "Error fetching clearinghouse submission", "Submission not found")
		}
		switch upload.Status {
		case api.ClearinghouseSubmissionStatusSubmitted, api.ClearinghouseSubmissionStatusProcessed:
			return nil
		}
		return ce.NewErrorResponse(http.StatusConflict, "Cannot download clearinghouse submission", clearinghouseDownloadConflict(upload.Status))
	}
	if p.featureErr != nil {
		return p.readErr
	}
	if upload.OrgID == p.orgID {
		return ce.NewErrorResponse(http.StatusForbidden, "Cannot download clearinghouse submission", "Only clearinghouse read users can download submission files")
	}
	return ce.NewErrorResponse(http.StatusNotFound, "Error fetching clearinghouse submission", "Submission not found")
}

func (p clearinghouseCaller) checkAuthorPending(upload dao.ClearinghouseUpload, title, forbidden string) error {
	if p.featureErr != nil {
		return p.featureErr
	}
	if upload.OrgID != p.orgID {
		return ce.NewErrorResponse(http.StatusNotFound, title, "Submission not found")
	}
	if p.usernameErr != nil {
		return p.usernameErr
	}
	if upload.Username != p.username {
		return ce.NewErrorResponse(http.StatusForbidden, title, forbidden)
	}
	return checkOpen(upload, title)
}

// customerOnly reports whether only the customer's org may see the submission:
// it is stale, or it was deleted without ever being submitted.
func customerOnly(upload dao.ClearinghouseUpload) bool {
	switch upload.Status {
	case api.ClearinghouseSubmissionStatusStale:
		return true
	case api.ClearinghouseSubmissionStatusDeleted:
		return upload.SubmittedAt == nil
	}
	return false
}

// hidesCustomerOnly reports whether a customer-only submission is hidden from
// this caller because it is not in the caller's own org.
func (p clearinghouseCaller) hidesCustomerOnly(upload dao.ClearinghouseUpload) bool {
	return customerOnly(upload) && !p.ownsOrg(upload.OrgID)
}

// checkOpen allows changes to a submission that is pending and within its
// submit window. The cleanup job marks expired submissions stale periodically,
// so a pending submission can be past its window until the next run.
func checkOpen(upload dao.ClearinghouseUpload, title string) error {
	switch {
	case upload.Status == api.ClearinghouseSubmissionStatusStale:
		return ce.NewErrorResponse(http.StatusConflict, title, clearinghouseStaleConflict())
	case upload.Status == api.ClearinghouseSubmissionStatusDeleted:
		return ce.NewErrorResponse(http.StatusConflict, title, clearinghouseDeletedConflict)
	case upload.Status != api.ClearinghouseSubmissionStatusPending:
		return ce.NewErrorResponse(http.StatusConflict, title, "Submission has been submitted and can no longer be changed")
	case !time.Now().Before(clearinghouseStaleAt(upload)):
		return ce.NewErrorResponse(http.StatusConflict, title, clearinghouseStaleConflict())
	}
	return nil
}

const clearinghouseDeletedConflict = "Submission files have been deleted"

func clearinghouseStaleConflict() string {
	return fmt.Sprintf("Submission was not submitted within %d days and can no longer be changed", api.ClearinghouseSubmitWindowDays)
}

func clearinghouseProcessConflict(status string) string {
	if status == api.ClearinghouseSubmissionStatusPending {
		return "Submission must be submitted before it can be processed"
	}
	if status == api.ClearinghouseSubmissionStatusProcessed {
		return "Submission has already been processed"
	}
	if status == api.ClearinghouseSubmissionStatusStale {
		return "Submission was not submitted in time and cannot be processed"
	}
	if status == api.ClearinghouseSubmissionStatusDeleted {
		return clearinghouseDeletedConflict
	}
	return "Submission cannot be processed"
}

func clearinghouseDownloadConflict(status string) string {
	if status == api.ClearinghouseSubmissionStatusPending {
		return "Submission must be submitted before it can be downloaded"
	}
	if status == api.ClearinghouseSubmissionStatusDeleted {
		return clearinghouseDeletedConflict
	}
	return "Submission cannot be downloaded"
}

// submission converts a stored upload into the API response, including the
// permission flags for this caller.
func (p clearinghouseCaller) submission(upload dao.ClearinghouseUpload, files []dao.ClearinghouseUploadFile) api.ClearinghouseSubmission {
	canDeleteFile := p.checkDeleteFile(upload) == nil
	canDownload := p.checkDownload(upload) == nil
	outFiles := make([]api.ClearinghouseSubmissionFile, 0, len(files))
	for _, file := range files {
		outFiles = append(outFiles, api.ClearinghouseSubmissionFile{
			UUID:             file.UUID.String(),
			Filename:         file.Filename,
			Username:         file.Username,
			Submission:       file.Submission,
			CreatedAt:        file.CreatedAt,
			ScanStatus:       file.ScanStatus,
			NotScannedReason: file.NotScannedReason,
			FindingsSummary:  file.FindingsSummary,
			CanDelete:        canDeleteFile,
			CanDownload:      canDownload,
		})
	}
	var count *int
	if upload.VulnerabilityCount != nil {
		n := int(*upload.VulnerabilityCount)
		count = &n
	}
	return api.ClearinghouseSubmission{
		UUID:               upload.UUID.String(),
		OrgID:              upload.OrgID,
		Username:           upload.Username,
		Name:               upload.Name,
		CreatedAt:          upload.CreatedAt,
		SubmittedAt:        upload.SubmittedAt,
		SubmittedBy:        upload.SubmittedBy,
		ProcessedAt:        upload.ProcessedAt,
		ProcessedBy:        upload.ProcessedBy,
		VulnerabilityCount: count,
		Status:             upload.Status,
		ErrorMessage:       upload.ErrorMessage,
		Retention:          p.retention(upload, time.Now()),
		PackageSummary:     upload.PackageSummary,
		FindingsSummary:    upload.FindingsSummary,
		CanDelete:          p.checkDeleteSubmission(upload) == nil,
		CanDownload:        canDownload,
		CanAddReproducers:  p.checkAddFiles(upload) == nil,
		CanSubmit:          p.checkSubmit(upload) == nil,
		CanProcess:         p.checkProcess(upload) == nil,
		Files:              outFiles,
	}
}

// submissionWithCID converts a stored upload into the list/get API response.
// The customer identifier is only included for callers with the Lightwell
// clearinghouse read feature.
func (p clearinghouseCaller) submissionWithCID(upload dao.ClearinghouseUpload, files []dao.ClearinghouseUploadFile) api.ClearinghouseSubmissionWithCID {
	cid := ""
	if p.readErr == nil {
		cid = config.Get().Clients.Lightwell.ClearinghouseMapping.CIDForOrg(upload.OrgID)
	}
	return api.ClearinghouseSubmissionWithCID{
		ClearinghouseSubmission: p.submission(upload, files),
		CID:                     cid,
	}
}

// clearinghouseStaleAt is when a pending submission becomes stale if it is not submitted.
func clearinghouseStaleAt(upload dao.ClearinghouseUpload) time.Time {
	return upload.CreatedAt.Add(api.ClearinghouseSubmitWindow)
}

// retention computes when the submission's files are deleted and the warning
// this caller should see about it. Files are deleted when the storage
// retention expires, or earlier: a grace period after the submission is
// processed or becomes stale.
func (p clearinghouseCaller) retention(upload dao.ClearinghouseUpload, now time.Time) api.ClearinghouseRetention {
	staleAt := clearinghouseStaleAt(upload)
	out := api.ClearinghouseRetention{
		ExpiresAt: upload.CreatedAt.Add(api.ClearinghouseS3Retention),
		DeletedAt: upload.DeletedAt,
	}
	switch {
	case upload.Status == api.ClearinghouseSubmissionStatusDeleted && upload.DeletedAt != nil:
		out.FilesDeletionAt = *upload.DeletedAt
	case upload.Status == api.ClearinghouseSubmissionStatusProcessed && upload.ProcessedAt != nil:
		out.FilesDeletionAt = upload.ProcessedAt.Add(api.ClearinghousePurgeGrace)
	case upload.Status == api.ClearinghouseSubmissionStatusPending, upload.Status == api.ClearinghouseSubmissionStatusStale:
		out.FilesDeletionAt = staleAt.Add(api.ClearinghousePurgeGrace)
	default:
		out.FilesDeletionAt = out.ExpiresAt
	}
	if out.FilesDeletionAt.After(out.ExpiresAt) {
		out.FilesDeletionAt = out.ExpiresAt
	}
	if upload.Status == api.ClearinghouseSubmissionStatusPending {
		out.StaleAt = &staleAt
	}
	out.Warning = p.retentionWarning(upload, out, now)
	return out
}

// retentionWarning is the warning for this caller, or nil. A caller in the
// submission's org is warned as the customer: about the submit deadline of a
// pending submission and the files deletion of a stale one. Other callers see
// it through clearinghouse read access and are warned about the storage
// retention of a submitted submission.
func (p clearinghouseCaller) retentionWarning(upload dao.ClearinghouseUpload, retention api.ClearinghouseRetention, now time.Time) *api.ClearinghouseRetentionWarning {
	if p.ownsOrg(upload.OrgID) {
		switch upload.Status {
		case api.ClearinghouseSubmissionStatusPending:
			return clearinghouseWarning(api.ClearinghouseRetentionWarningReasonSubmitDeadline, *retention.StaleAt, now,
				api.ClearinghouseCustomerWarningDays, api.ClearinghouseCustomerCriticalDays)
		case api.ClearinghouseSubmissionStatusStale:
			return clearinghouseWarning(api.ClearinghouseRetentionWarningReasonFilesDeletion, retention.FilesDeletionAt, now,
				api.ClearinghouseCustomerWarningDays, api.ClearinghouseCustomerCriticalDays)
		}
		return nil
	}
	if upload.Status == api.ClearinghouseSubmissionStatusSubmitted {
		return clearinghouseWarning(api.ClearinghouseRetentionWarningReasonFilesDeletion, retention.ExpiresAt, now,
			api.ClearinghouseReaderWarningDays, 0)
	}
	return nil
}

// clearinghouseWarning returns a warning when at is within warningDays of now,
// critical within criticalDays (0 for never critical), or nil.
func clearinghouseWarning(reason string, at, now time.Time, warningDays, criticalDays int) *api.ClearinghouseRetentionWarning {
	days := clearinghouseDaysUntil(at, now)
	var level string
	switch {
	case criticalDays > 0 && days <= criticalDays:
		level = api.ClearinghouseRetentionWarningLevelCritical
	case days <= warningDays:
		level = api.ClearinghouseRetentionWarningLevelWarning
	default:
		return nil
	}
	return &api.ClearinghouseRetentionWarning{Level: level, Reason: reason, At: at, DaysRemaining: days}
}

// clearinghouseDaysUntil is the number of days from now until at, rounded up,
// and zero once at has passed.
func clearinghouseDaysUntil(at, now time.Time) int {
	remaining := at.Sub(now)
	if remaining <= 0 {
		return 0
	}
	const day = 24 * time.Hour
	return int((remaining + day - 1) / day)
}
