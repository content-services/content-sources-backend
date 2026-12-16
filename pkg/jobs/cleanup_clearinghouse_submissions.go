package jobs

import (
	"context"
	"time"

	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/lightwell/clearinghouse"
	"github.com/rs/zerolog/log"
)

// CleanupClearinghouseSubmissions marks expired pending clearinghouse submissions
// stale and purges the files and parsed packages of submissions past their retention.
func CleanupClearinghouseSubmissions(_ []string) {
	lightwell := config.Get().Clients.Lightwell

	var s3Client s3_client.S3Client
	if lightwell.S3.ClearinghouseUploads.Name == "" {
		log.Warn().Msg("clearinghouse uploads s3 not configured, skipping clearinghouse purge")
	} else {
		var err error
		if s3Client, err = s3_client.NewS3Client(lightwell.S3.ClearinghouseUploads); err != nil {
			log.Fatal().Err(err).Msg("Failed to create clearinghouse uploads s3 client")
		}
	}

	result, err := clearinghouse.Cleanup(context.Background(), dao.GetDaoRegistry(db.DB).ClearinghouseUpload, s3Client, time.Now())

	logEvent := log.Info()
	if result.Purged < result.ToPurge {
		logEvent = log.Warn()
	}
	logEvent.
		Int64("marked_stale", result.MarkedStale).
		Int("to_purge", result.ToPurge).
		Int("purged", result.Purged).
		Bool("purge_skipped", result.PurgeSkipped).
		Msg("Finished clearinghouse submissions cleanup")

	// Exit non-zero so a failed purge marks the job as failed, not just logs it.
	if err != nil {
		log.Fatal().Err(err).Msg("Clearinghouse submissions cleanup failed")
	}
}
