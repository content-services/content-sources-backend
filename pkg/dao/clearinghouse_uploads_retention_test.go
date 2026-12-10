package dao

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testDay = 24 * time.Hour

// createAgedClearinghouseUpload creates an upload with one submission file and one
// package, then moves it to status with created_at (and processed_at when set) in the past.
func createAgedClearinghouseUpload(t *testing.T, pool *pgxpool.Pool, orgID, status string, createdAgo time.Duration, processedAgo *time.Duration) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	uploadID := uuid.New()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM clearinghouse_uploads WHERE uuid = $1", uploadID)
	})
	_, _, err := GetDaoRegistry(db.DB).ClearinghouseUpload.CreateWithFiles(ctx, CreateClearinghouseUploadParams{
		UUID:     uploadID,
		OrgID:    orgID,
		Username: "author",
		Name:     "Aged " + status,
		Filename: "submission.json",
		Status:   api.ClearinghouseSubmissionStatusPending,
		Packages: []CreateClearinghouseUploadPackageParams{
			{Packageurl: "pkg:maven/org.example/a@1.0", Ecosystem: "Java", Namespace: "org.example", Name: "a", Version: "1.0", ValidPurl: true},
		},
	}, []CreateClearinghouseUploadFileParams{{
		UUID:       uuid.New(),
		UploadUUID: uploadID,
		Filename:   "submission.json",
		Filepath:   "uploads/" + uploadID.String() + "/submission.json",
		Username:   "author",
		Submission: true,
	}}, nil)
	require.NoError(t, err)

	now := time.Now()
	var processedAt *time.Time
	if processedAgo != nil {
		at := now.Add(-*processedAgo)
		processedAt = &at
	}
	_, err = pool.Exec(ctx,
		"UPDATE clearinghouse_uploads SET status = $2, created_at = $3, processed_at = $4, error_message = 'secret detail' WHERE uuid = $1",
		uploadID, status, now.Add(-createdAgo), processedAt)
	require.NoError(t, err)
	return uploadID
}

func ago(d time.Duration) *time.Duration { return &d }

func TestClearinghouseUploadDaoMarkStale(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)
	orgID := "clearinghouse-dao-" + uuid.NewString()

	expired := createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusPending, 46*testDay, nil)
	fresh := createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusPending, 44*testDay, nil)
	oldSubmitted := createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusSubmitted, 60*testDay, nil)

	changed, err := uploads.MarkStale(ctx, time.Now().Add(-45*testDay))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, changed, int64(1))

	for id, want := range map[uuid.UUID]string{
		expired:      api.ClearinghouseSubmissionStatusStale,
		fresh:        api.ClearinghouseSubmissionStatusPending,
		oldSubmitted: api.ClearinghouseSubmissionStatusSubmitted,
	} {
		got, err := uploads.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, want, got.Status, id)
	}
}

func TestClearinghouseUploadDaoRejectsExpiredPending(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)
	orgID := "clearinghouse-dao-" + uuid.NewString()

	// Past the 45 day submit window but not yet marked stale by the cleanup job.
	expired := createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusPending, 46*testDay, nil)

	_, err := uploads.Submit(ctx, expired, "author")
	assert.True(t, errors.Is(err, pgx.ErrNoRows), "expired pending submission cannot be submitted: %v", err)

	_, err = uploads.CreateFiles(ctx, []CreateClearinghouseUploadFileParams{{
		UUID:       uuid.New(),
		UploadUUID: expired,
		Filename:   "reproducer.py",
		Filepath:   "uploads/" + expired.String() + "/reproducer.py",
		Username:   "author",
	}}, nil)
	assert.ErrorIs(t, err, ErrClearinghouseSubmissionExpired)

	fresh := createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusPending, 44*testDay, nil)
	submitted, err := uploads.Submit(ctx, fresh, "author")
	require.NoError(t, err)
	assert.Equal(t, api.ClearinghouseSubmissionStatusSubmitted, submitted.Status)
}

func TestClearinghouseUploadDaoListForPurge(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)
	orgID := "clearinghouse-dao-" + uuid.NewString()

	want := map[uuid.UUID]bool{
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusProcessed, 30*testDay, ago(8*testDay)): true,
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusProcessed, 30*testDay, ago(6*testDay)): false,
		// Processed one day ago, but past the 90 day storage retention.
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusProcessed, 91*testDay, ago(1*testDay)): true,
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusStale, 53*testDay, nil):                true,
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusStale, 51*testDay, nil):                false,
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusSubmitted, 91*testDay, nil):            true,
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusSubmitted, 89*testDay, nil):            false,
		createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusPending, 91*testDay, nil):              false,
	}
	alreadyDeleted := createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusDeleted, 95*testDay, nil)
	want[alreadyDeleted] = false

	now := time.Now()
	listed, err := uploads.ListForPurge(ctx, ClearinghousePurgeCutoffs{
		ProcessedBefore:      now.Add(-7 * testDay),
		StaleCreatedBefore:   now.Add(-52 * testDay),
		ExpiredCreatedBefore: now.Add(-90 * testDay),
	})
	require.NoError(t, err)
	got := map[uuid.UUID]bool{}
	for _, upload := range listed {
		if upload.OrgID == orgID {
			got[upload.UUID] = true
		}
	}
	for id, expected := range want {
		assert.Equal(t, expected, got[id], id)
	}
}

func TestClearinghouseUploadDaoPurge(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)
	orgID := "clearinghouse-dao-" + uuid.NewString()
	uploadID := createAgedClearinghouseUpload(t, pool, orgID, api.ClearinghouseSubmissionStatusProcessed, 30*testDay, ago(8*testDay))

	failed := errors.New("s3 down")
	err := uploads.Purge(ctx, uploadID, func([]ClearinghouseUploadFile) error { return failed })
	assert.ErrorIs(t, err, failed)
	files, err := uploads.ListFiles(ctx, uploadID)
	require.NoError(t, err)
	assert.Len(t, files, 1, "a failed purge changes nothing")
	upload, err := uploads.Get(ctx, uploadID)
	require.NoError(t, err)
	assert.Nil(t, upload.DeletedAt)
	assert.Equal(t, api.ClearinghouseSubmissionStatusProcessed, upload.Status)

	var deleted []string
	err = uploads.Purge(ctx, uploadID, func(files []ClearinghouseUploadFile) error {
		for _, file := range files {
			deleted = append(deleted, file.Filepath)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"uploads/" + uploadID.String() + "/submission.json"}, deleted)

	upload, err = uploads.Get(ctx, uploadID)
	require.NoError(t, err)
	require.NotNil(t, upload.DeletedAt)
	assert.Nil(t, upload.ErrorMessage)
	assert.Equal(t, api.ClearinghouseSubmissionStatusDeleted, upload.Status)
	assert.NotNil(t, upload.ProcessedAt, "processed_at is kept")
	assert.Equal(t, "Aged processed", upload.Name, "the submission row is kept")
	files, err = uploads.ListFiles(ctx, uploadID)
	require.NoError(t, err)
	assert.Empty(t, files)
	_, total, err := uploads.ListPackages(ctx, uploadID, ListClearinghouseUploadPackagesParams{Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, int64(0), total)

	called := false
	err = uploads.Purge(ctx, uploadID, func([]ClearinghouseUploadFile) error {
		called = true
		return nil
	})
	require.NoError(t, err)
	assert.False(t, called, "purging an already deleted submission does nothing")
}

func TestClearinghouseUploadDaoListHidesStale(t *testing.T) {
	ctx := context.Background()
	uploads := GetDaoRegistry(db.DB).ClearinghouseUpload
	pool := db.LightwellPool()
	require.NotNil(t, pool)
	ownOrg := "clearinghouse-dao-" + uuid.NewString()
	otherOrg := "clearinghouse-dao-" + uuid.NewString()

	otherStale := createAgedClearinghouseUpload(t, pool, otherOrg, api.ClearinghouseSubmissionStatusStale, 46*testDay, nil)
	otherSubmitted := createAgedClearinghouseUpload(t, pool, otherOrg, api.ClearinghouseSubmissionStatusSubmitted, 1*testDay, nil)
	ownStale := createAgedClearinghouseUpload(t, pool, ownOrg, api.ClearinghouseSubmissionStatusStale, 46*testDay, nil)
	otherDeletedUnsubmitted := createAgedClearinghouseUpload(t, pool, otherOrg, api.ClearinghouseSubmissionStatusDeleted, 53*testDay, nil)
	otherDeletedSubmitted := createAgedClearinghouseUpload(t, pool, otherOrg, api.ClearinghouseSubmissionStatusDeleted, 91*testDay, nil)
	_, err := pool.Exec(ctx, "UPDATE clearinghouse_uploads SET submitted_at = created_at + INTERVAL '1 day' WHERE uuid = $1", otherDeletedSubmitted)
	require.NoError(t, err)

	params := ListClearinghouseUploadsParams{
		OrgIDs:           []string{ownOrg, otherOrg},
		RestrictOrgIDs:   true,
		HideCustomerOnly: true,
		CustomerOrgID:    &ownOrg,
		Limit:            100,
	}
	listed, err := uploads.List(ctx, params)
	require.NoError(t, err)
	var ids []uuid.UUID
	for _, upload := range listed {
		ids = append(ids, upload.UUID)
	}
	assert.ElementsMatch(t, []uuid.UUID{otherSubmitted, ownStale, otherDeletedSubmitted}, ids)
	assert.NotContains(t, ids, otherStale)
	assert.NotContains(t, ids, otherDeletedUnsubmitted)
	count, err := uploads.Count(ctx, params)
	require.NoError(t, err)
	assert.Equal(t, int64(3), count)

	params.CustomerOrgID = nil
	count, err = uploads.Count(ctx, params)
	require.NoError(t, err)
	assert.Equal(t, int64(2), count, "without an own org no customer-only submission is listed")

	params.HideCustomerOnly = false
	count, err = uploads.Count(ctx, params)
	require.NoError(t, err)
	assert.Equal(t, int64(5), count)
}
