// Package clearinghouse holds Lightwell clearinghouse submission logic that runs
// outside the API, such as the retention cleanup.
package clearinghouse

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/rs/zerolog/log"
)

// CleanupResult counts what one cleanup run changed.
type CleanupResult struct {
	MarkedStale int64
	ToPurge     int
	Purged      int
	// PurgeSkipped is true when no S3 client was given, so nothing was purged.
	PurgeSkipped bool
}

// Cleanup marks pending submissions past their submit window as stale, then
// purges the files and parsed packages of submissions past their retention.
// The submission rows are kept. Purging is skipped when s3Client is nil.
// A submission that fails to purge is logged and retried on the next run; the
// run continues with the remaining submissions and returns the joined purge
// errors alongside the result. A cancelled context stops the run.
func Cleanup(ctx context.Context, uploads dao.ClearinghouseUploadDao, s3Client s3_client.S3Client, now time.Time) (CleanupResult, error) {
	var result CleanupResult
	staleCutoff := now.Add(-api.ClearinghouseSubmitWindow)
	staled, err := uploads.MarkStale(ctx, staleCutoff)
	if err != nil {
		return result, fmt.Errorf("error marking clearinghouse submissions stale: %w", err)
	}
	result.MarkedStale = staled

	if s3Client == nil {
		result.PurgeSkipped = true
		return result, nil
	}

	toPurge, err := uploads.ListForPurge(ctx, dao.ClearinghousePurgeCutoffs{
		ProcessedBefore:      now.Add(-api.ClearinghousePurgeGrace),
		StaleCreatedBefore:   staleCutoff.Add(-api.ClearinghousePurgeGrace),
		ExpiredCreatedBefore: now.Add(-api.ClearinghouseS3Retention),
	})
	if err != nil {
		return result, fmt.Errorf("error listing clearinghouse submissions to purge: %w", err)
	}
	result.ToPurge = len(toPurge)

	var purgeErrs []error
	for _, upload := range toPurge {
		if err := ctx.Err(); err != nil {
			purgeErrs = append(purgeErrs, fmt.Errorf("clearinghouse purge stopped: %w", err))
			break
		}
		logger := log.Logger.With().Str("org_id", upload.OrgID).Str("clearinghouse_submission_uuid", upload.UUID.String()).Logger()
		err := uploads.Purge(ctx, upload.UUID, func(files []dao.ClearinghouseUploadFile) error {
			for _, file := range files {
				// Deleting a key that the bucket lifecycle rule already removed succeeds.
				if err := s3Client.Delete(ctx, file.Filepath); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			logger.Error().Err(err).Msg("error purging clearinghouse submission")
			purgeErrs = append(purgeErrs, fmt.Errorf("error purging clearinghouse submission %s: %w", upload.UUID, err))
			continue
		}
		result.Purged++
	}
	return result, errors.Join(purgeErrs...)
}
