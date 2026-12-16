package clearinghouse

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func runPurge(files []dao.ClearinghouseUploadFile) func(context.Context, uuid.UUID, func([]dao.ClearinghouseUploadFile) error) error {
	return func(_ context.Context, _ uuid.UUID, deleteObjects func([]dao.ClearinghouseUploadFile) error) error {
		return deleteObjects(files)
	}
}

func TestCleanup(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	uploads := dao.NewMockClearinghouseUploadDao(t)
	s3Client := s3_client.NewMockS3Client(t)

	first := dao.ClearinghouseUpload{UUID: uuid.New(), OrgID: "org"}
	failing := dao.ClearinghouseUpload{UUID: uuid.New(), OrgID: "org"}
	last := dao.ClearinghouseUpload{UUID: uuid.New(), OrgID: "org"}

	uploads.On("MarkStale", ctx, now.Add(-45*24*time.Hour)).Return(int64(2), nil).Once()
	uploads.On("ListForPurge", ctx, dao.ClearinghousePurgeCutoffs{
		ProcessedBefore:      now.Add(-7 * 24 * time.Hour),
		StaleCreatedBefore:   now.Add(-52 * 24 * time.Hour),
		ExpiredCreatedBefore: now.Add(-90 * 24 * time.Hour),
	}).Return([]dao.ClearinghouseUpload{first, failing, last}, nil).Once()

	uploads.On("Purge", ctx, first.UUID, mock.Anything).Return(runPurge([]dao.ClearinghouseUploadFile{
		{Filepath: "uploads/a/submission.json"},
		{Filepath: "uploads/a/reproducer.py"},
	})).Once()
	uploads.On("Purge", ctx, failing.UUID, mock.Anything).Return(runPurge([]dao.ClearinghouseUploadFile{
		{Filepath: "uploads/b/submission.json"},
	})).Once()
	uploads.On("Purge", ctx, last.UUID, mock.Anything).Return(runPurge(nil)).Once()

	s3Client.On("Delete", ctx, "uploads/a/submission.json").Return(nil).Once()
	s3Client.On("Delete", ctx, "uploads/a/reproducer.py").Return(nil).Once()
	// A failed delete aborts that purge, and the run continues with the next submission.
	s3Client.On("Delete", ctx, "uploads/b/submission.json").Return(errors.New("s3 down")).Once()

	result, err := Cleanup(ctx, uploads, s3Client, now)
	// The failed purge is reported once the remaining submissions are processed.
	require.Error(t, err)
	assert.ErrorContains(t, err, failing.UUID.String())
	assert.ErrorContains(t, err, "s3 down")
	assert.NotContains(t, err.Error(), first.UUID.String())
	assert.NotContains(t, err.Error(), last.UUID.String())
	assert.Equal(t, CleanupResult{MarkedStale: 2, ToPurge: 3, Purged: 2}, result)
}

func TestCleanupAllPurged(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	uploads := dao.NewMockClearinghouseUploadDao(t)
	s3Client := s3_client.NewMockS3Client(t)
	upload := dao.ClearinghouseUpload{UUID: uuid.New(), OrgID: "org"}

	uploads.On("MarkStale", ctx, mock.Anything).Return(int64(0), nil).Once()
	uploads.On("ListForPurge", ctx, mock.Anything).Return([]dao.ClearinghouseUpload{upload}, nil).Once()
	uploads.On("Purge", ctx, upload.UUID, mock.Anything).Return(runPurge([]dao.ClearinghouseUploadFile{
		{Filepath: "uploads/a/submission.json"},
	})).Once()
	s3Client.On("Delete", ctx, "uploads/a/submission.json").Return(nil).Once()

	result, err := Cleanup(ctx, uploads, s3Client, now)
	require.NoError(t, err)
	assert.Equal(t, CleanupResult{ToPurge: 1, Purged: 1}, result)
}

func TestCleanupStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	uploads := dao.NewMockClearinghouseUploadDao(t)
	s3Client := s3_client.NewMockS3Client(t)
	first := dao.ClearinghouseUpload{UUID: uuid.New(), OrgID: "org"}
	second := dao.ClearinghouseUpload{UUID: uuid.New(), OrgID: "org"}

	uploads.On("MarkStale", ctx, mock.Anything).Return(int64(0), nil).Once()
	uploads.On("ListForPurge", ctx, mock.Anything).Return([]dao.ClearinghouseUpload{first, second}, nil).Once()
	// The context is cancelled during the first purge, so the second is never attempted.
	uploads.On("Purge", ctx, first.UUID, mock.Anything).Return(func(context.Context, uuid.UUID, func([]dao.ClearinghouseUploadFile) error) error {
		cancel()
		return nil
	}).Once()

	result, err := Cleanup(ctx, uploads, s3Client, time.Now())
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, CleanupResult{ToPurge: 2, Purged: 1}, result)
}

func TestCleanupWithoutS3(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	uploads := dao.NewMockClearinghouseUploadDao(t)

	uploads.On("MarkStale", ctx, now.Add(-45*24*time.Hour)).Return(int64(1), nil).Once()

	// Stale marking still runs, but nothing is purged without the bucket.
	result, err := Cleanup(ctx, uploads, nil, now)
	require.NoError(t, err)
	assert.Equal(t, CleanupResult{MarkedStale: 1, PurgeSkipped: true}, result)
}

func TestCleanupMarkStaleError(t *testing.T) {
	ctx := context.Background()
	uploads := dao.NewMockClearinghouseUploadDao(t)
	uploads.On("MarkStale", ctx, mock.Anything).Return(int64(0), errors.New("db down")).Once()

	_, err := Cleanup(ctx, uploads, s3_client.NewMockS3Client(t), time.Now())
	assert.ErrorContains(t, err, "db down")
}

func TestCleanupListForPurgeError(t *testing.T) {
	ctx := context.Background()
	uploads := dao.NewMockClearinghouseUploadDao(t)
	uploads.On("MarkStale", ctx, mock.Anything).Return(int64(0), nil).Once()
	uploads.On("ListForPurge", ctx, mock.Anything).Return(nil, errors.New("db down")).Once()

	_, err := Cleanup(ctx, uploads, s3_client.NewMockS3Client(t), time.Now())
	assert.ErrorContains(t, err, "db down")
}
