package lightwell

import (
	"errors"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

type clearinghouseFlags struct {
	canDelete, canDownload, canAddReproducers, canSubmit, canProcess bool
}

func TestClearinghouseCallerPermissions(t *testing.T) {
	saved := config.Get().Clients.Lightwell.ClearinghouseMapping
	t.Cleanup(func() {
		config.Get().Clients.Lightwell.ClearinghouseMapping = saved
	})
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(
		`{"CID-1":["org"]}`,
		`{"CID-1":["reader","author"]}`,
	)

	denied := errors.New("denied")
	author := clearinghouseCaller{orgID: "org", username: "author", readErr: denied}
	orgMember := clearinghouseCaller{orgID: "org", username: "member", readErr: denied}
	otherOrg := clearinghouseCaller{orgID: "other-org", username: "author", readErr: denied}
	reader := clearinghouseCaller{orgID: "other-org", username: "reader", featureErr: denied}
	authorReader := clearinghouseCaller{orgID: "org", username: "author"}
	noFeatures := clearinghouseCaller{orgID: "org", username: "author", featureErr: denied, readErr: denied}
	noUsername := clearinghouseCaller{orgID: "org", usernameErr: denied}

	pending := api.ClearinghouseSubmissionStatusPending
	submitted := api.ClearinghouseSubmissionStatusSubmitted
	processed := api.ClearinghouseSubmissionStatusProcessed
	stale := api.ClearinghouseSubmissionStatusStale
	deleted := api.ClearinghouseSubmissionStatusDeleted

	cases := []struct {
		name   string
		caller clearinghouseCaller
		status string
		want   clearinghouseFlags
		// createdAgo is how long ago the submission was created. Zero means one day.
		createdAgo time.Duration
		// submitted sets submitted_at, which decides who sees a deleted submission.
		submitted bool
	}{
		{"author pending", author, pending, clearinghouseFlags{canDelete: true, canAddReproducers: true, canSubmit: true}, 0, false},
		{"author submitted", author, submitted, clearinghouseFlags{}, 0, false},
		{"author processed", author, processed, clearinghouseFlags{}, 0, false},
		{"org member pending", orgMember, pending, clearinghouseFlags{canAddReproducers: true}, 0, false},
		{"org member submitted", orgMember, submitted, clearinghouseFlags{}, 0, false},
		{"other org pending", otherOrg, pending, clearinghouseFlags{}, 0, false},
		{"reader pending", reader, pending, clearinghouseFlags{}, 0, false},
		{"reader submitted", reader, submitted, clearinghouseFlags{canDownload: true, canProcess: true}, 0, false},
		{"reader processed", reader, processed, clearinghouseFlags{canDownload: true}, 0, false},
		{"author with read pending", authorReader, pending, clearinghouseFlags{canDelete: true, canAddReproducers: true, canSubmit: true}, 0, false},
		{"author with read processed", authorReader, processed, clearinghouseFlags{canDownload: true}, 0, false},
		{"author with read submitted", authorReader, submitted, clearinghouseFlags{canDownload: true, canProcess: true}, 0, false},
		{"no features pending", noFeatures, pending, clearinghouseFlags{}, 0, false},
		{"no username pending", noUsername, pending, clearinghouseFlags{canAddReproducers: true}, 0, false},
		{"author stale", author, stale, clearinghouseFlags{}, 0, false},
		{"reader stale", reader, stale, clearinghouseFlags{}, 0, false},
		{"author with read stale", authorReader, stale, clearinghouseFlags{}, 0, false},
		// Past the submit window but not yet marked stale by the cleanup job.
		{"author expired pending", author, pending, clearinghouseFlags{}, 46 * 24 * time.Hour, false},
		{"org member expired pending", orgMember, pending, clearinghouseFlags{}, 46 * 24 * time.Hour, false},
		{"author deleted", author, deleted, clearinghouseFlags{}, 53 * 24 * time.Hour, false},
		{"reader deleted after submit", reader, deleted, clearinghouseFlags{}, 91 * 24 * time.Hour, true},
		{"reader deleted never submitted", reader, deleted, clearinghouseFlags{}, 53 * 24 * time.Hour, false},
		{"author with read deleted after submit", authorReader, deleted, clearinghouseFlags{}, 91 * 24 * time.Hour, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			createdAgo := tc.createdAgo
			if createdAgo == 0 {
				createdAgo = 24 * time.Hour
			}
			upload := dao.ClearinghouseUpload{UUID: id, OrgID: "org", Username: "author", Filename: "submission.json", Status: tc.status,
				CreatedAt: time.Now().Add(-createdAgo)}
			if tc.submitted {
				submittedAt := upload.CreatedAt.Add(time.Hour)
				upload.SubmittedAt = &submittedAt
			}
			if tc.status == api.ClearinghouseSubmissionStatusDeleted {
				deletedAt := time.Now()
				upload.DeletedAt = &deletedAt
			}
			files := []dao.ClearinghouseUploadFile{
				{UUID: uuid.New(), UploadUUID: id, Filename: "submission.json", Submission: true},
				{UUID: uuid.New(), UploadUUID: id, Filename: "reproducer.py"},
			}

			got := tc.caller.submission(upload, files)
			assert.Equal(t, tc.want, clearinghouseFlags{
				canDelete:         got.CanDelete,
				canDownload:       got.CanDownload,
				canAddReproducers: got.CanAddReproducers,
				canSubmit:         got.CanSubmit,
				canProcess:        got.CanProcess,
			})
			assert.Len(t, got.Files, len(files))
			for _, file := range got.Files {
				assert.Equal(t, tc.want.canDelete, file.CanDelete, file.Filename)
				assert.Equal(t, tc.want.canDownload, file.CanDownload, file.Filename)
			}

			// The flags must agree with the checks the endpoints enforce.
			assert.Equal(t, got.CanDelete, tc.caller.checkDeleteSubmission(upload) == nil)
			assert.Equal(t, got.CanDelete, tc.caller.checkDeleteFile(upload) == nil)
			assert.Equal(t, got.CanDownload, tc.caller.checkDownload(upload) == nil)
			assert.Equal(t, got.CanAddReproducers, tc.caller.checkAddFiles(upload) == nil)
			assert.Equal(t, got.CanSubmit, tc.caller.checkSubmit(upload) == nil)
			assert.Equal(t, got.CanProcess, tc.caller.checkProcess(upload) == nil)
		})
	}
}

func TestClearinghouseCallerVisibility(t *testing.T) {
	saved := config.Get().Clients.Lightwell.ClearinghouseMapping
	t.Cleanup(func() {
		config.Get().Clients.Lightwell.ClearinghouseMapping = saved
	})
	config.Get().Clients.Lightwell.ClearinghouseMapping = config.ParseClearinghouseMappings(
		`{"CID-1":["org"]}`,
		`{"CID-1":["reader","author"]}`,
	)
	denied := errors.New("denied")
	author := clearinghouseCaller{orgID: "org", username: "author", readErr: denied}
	reader := clearinghouseCaller{orgID: "other-org", username: "reader", featureErr: denied}
	authorReader := clearinghouseCaller{orgID: "org", username: "author"}
	submittedAt := time.Now()

	for _, tc := range []struct {
		name        string
		caller      clearinghouseCaller
		status      string
		submittedAt *time.Time
		want        bool
	}{
		{"customer sees stale", author, api.ClearinghouseSubmissionStatusStale, nil, true},
		{"reader does not see stale", reader, api.ClearinghouseSubmissionStatusStale, nil, false},
		{"reader sees pending", reader, api.ClearinghouseSubmissionStatusPending, nil, true},
		{"customer with read sees own stale", authorReader, api.ClearinghouseSubmissionStatusStale, nil, true},
		{"customer sees deleted never submitted", author, api.ClearinghouseSubmissionStatusDeleted, nil, true},
		{"reader does not see deleted never submitted", reader, api.ClearinghouseSubmissionStatusDeleted, nil, false},
		{"reader sees deleted after submit", reader, api.ClearinghouseSubmissionStatusDeleted, &submittedAt, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.caller.allowsUpload(dao.ClearinghouseUpload{OrgID: "org", Status: tc.status, SubmittedAt: tc.submittedAt})
			assert.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	readOnly, err := reader.listParams(clearinghousePageParams{limit: 10})
	assert.NoError(t, err)
	assert.True(t, readOnly.HideCustomerOnly)
	assert.Nil(t, readOnly.CustomerOrgID)

	both, err := authorReader.listParams(clearinghousePageParams{limit: 10})
	assert.NoError(t, err)
	assert.True(t, both.HideCustomerOnly)
	if assert.NotNil(t, both.CustomerOrgID) {
		assert.Equal(t, "org", *both.CustomerOrgID)
	}

	customer, err := author.listParams(clearinghousePageParams{limit: 10})
	assert.NoError(t, err)
	assert.False(t, customer.HideCustomerOnly)
}

func TestClearinghouseRetentionDates(t *testing.T) {
	created := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	at := func(days int) time.Time { return created.Add(time.Duration(days) * 24 * time.Hour) }
	ptr := func(days int) *time.Time { t := at(days); return &t }
	// A reader from another org, so no warning is computed for customer statuses.
	reader := clearinghouseCaller{orgID: "other-org", featureErr: errors.New("denied")}

	for _, tc := range []struct {
		name         string
		upload       dao.ClearinghouseUpload
		staleAt      *time.Time
		filesDeleted time.Time
	}{
		{"pending", dao.ClearinghouseUpload{Status: api.ClearinghouseSubmissionStatusPending}, ptr(45), at(52)},
		{"stale", dao.ClearinghouseUpload{Status: api.ClearinghouseSubmissionStatusStale}, nil, at(52)},
		{"submitted", dao.ClearinghouseUpload{Status: api.ClearinghouseSubmissionStatusSubmitted}, nil, at(90)},
		{"processed", dao.ClearinghouseUpload{Status: api.ClearinghouseSubmissionStatusProcessed, ProcessedAt: ptr(10)}, nil, at(17)},
		{"processed near expiry", dao.ClearinghouseUpload{Status: api.ClearinghouseSubmissionStatusProcessed, ProcessedAt: ptr(88)}, nil, at(90)},
		{"deleted", dao.ClearinghouseUpload{Status: api.ClearinghouseSubmissionStatusDeleted, ProcessedAt: ptr(10), DeletedAt: ptr(18)}, nil, at(18)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.upload.CreatedAt = created
			got := reader.retention(tc.upload, created)
			assert.Equal(t, at(90), got.ExpiresAt)
			assert.Equal(t, tc.staleAt, got.StaleAt)
			assert.Equal(t, tc.filesDeleted, got.FilesDeletionAt)
			assert.Equal(t, tc.upload.DeletedAt, got.DeletedAt)
		})
	}
}

func TestClearinghouseRetentionWarning(t *testing.T) {
	created := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	at := func(days float64) time.Time { return created.Add(time.Duration(days * float64(24*time.Hour))) }
	processedAt := at(80)
	denied := errors.New("denied")
	customer := clearinghouseCaller{orgID: "org", username: "author", readErr: denied}
	reader := clearinghouseCaller{orgID: "other-org", username: "reader", featureErr: denied}
	customerReader := clearinghouseCaller{orgID: "org", username: "author"}

	warning := api.ClearinghouseRetentionWarningLevelWarning
	critical := api.ClearinghouseRetentionWarningLevelCritical
	submitDeadline := api.ClearinghouseRetentionWarningReasonSubmitDeadline
	filesDeletion := api.ClearinghouseRetentionWarningReasonFilesDeletion

	for _, tc := range []struct {
		name   string
		caller clearinghouseCaller
		status string
		now    time.Time
		want   *api.ClearinghouseRetentionWarning
	}{
		{"customer pending day 29", customer, api.ClearinghouseSubmissionStatusPending, at(29), nil},
		{"customer pending day 30", customer, api.ClearinghouseSubmissionStatusPending, at(30), &api.ClearinghouseRetentionWarning{Level: warning, Reason: submitDeadline, At: at(45), DaysRemaining: 15}},
		{"customer pending day 37.5 rounds up", customer, api.ClearinghouseSubmissionStatusPending, at(37.5), &api.ClearinghouseRetentionWarning{Level: warning, Reason: submitDeadline, At: at(45), DaysRemaining: 8}},
		{"customer pending day 38", customer, api.ClearinghouseSubmissionStatusPending, at(38), &api.ClearinghouseRetentionWarning{Level: critical, Reason: submitDeadline, At: at(45), DaysRemaining: 7}},
		{"customer pending past deadline", customer, api.ClearinghouseSubmissionStatusPending, at(45.1), &api.ClearinghouseRetentionWarning{Level: critical, Reason: submitDeadline, At: at(45), DaysRemaining: 0}},
		{"customer stale", customer, api.ClearinghouseSubmissionStatusStale, at(46), &api.ClearinghouseRetentionWarning{Level: critical, Reason: filesDeletion, At: at(52), DaysRemaining: 6}},
		{"customer submitted", customer, api.ClearinghouseSubmissionStatusSubmitted, at(85), nil},
		{"customer deleted", customer, api.ClearinghouseSubmissionStatusDeleted, at(85), nil},
		{"reader pending", reader, api.ClearinghouseSubmissionStatusPending, at(40), nil},
		{"reader submitted day 75", reader, api.ClearinghouseSubmissionStatusSubmitted, at(75), nil},
		{"reader submitted day 76", reader, api.ClearinghouseSubmissionStatusSubmitted, at(76), &api.ClearinghouseRetentionWarning{Level: warning, Reason: filesDeletion, At: at(90), DaysRemaining: 14}},
		{"reader submitted day 89 stays warning", reader, api.ClearinghouseSubmissionStatusSubmitted, at(89), &api.ClearinghouseRetentionWarning{Level: warning, Reason: filesDeletion, At: at(90), DaysRemaining: 1}},
		{"reader processed", reader, api.ClearinghouseSubmissionStatusProcessed, at(85), nil},
		// A caller in the submission's org is warned as the customer even with read access.
		{"customer with read pending", customerReader, api.ClearinghouseSubmissionStatusPending, at(40), &api.ClearinghouseRetentionWarning{Level: critical, Reason: submitDeadline, At: at(45), DaysRemaining: 5}},
		{"customer with read submitted", customerReader, api.ClearinghouseSubmissionStatusSubmitted, at(85), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upload := dao.ClearinghouseUpload{OrgID: "org", CreatedAt: created, Status: tc.status}
			switch tc.status {
			case api.ClearinghouseSubmissionStatusProcessed:
				upload.ProcessedAt = &processedAt
			case api.ClearinghouseSubmissionStatusDeleted:
				upload.DeletedAt = &processedAt
			}
			got := tc.caller.retention(upload, tc.now)
			assert.Equal(t, tc.want, got.Warning)
		})
	}
}
