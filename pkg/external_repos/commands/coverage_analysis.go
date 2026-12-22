package commands

import (
	"context"
	"fmt"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/tasks/client"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/google/uuid"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
)

func CoverageAnalysisAction(c *cli.Context) error {
	if mode := c.String("mode"); mode != payloads.CoverageAnalysisModeStoredPackages {
		return fmt.Errorf("unsupported --mode %q: expected %s", mode, payloads.CoverageAnalysisModeStoredPackages)
	}
	sessionUUID, err := uuid.Parse(c.String("session-uuid"))
	if err != nil {
		return fmt.Errorf("invalid --session-uuid: %w", err)
	}
	source := c.String("catalog-source")
	if !config.ValidCatalogSource(source) {
		return fmt.Errorf("--catalog-source must be db or pulp")
	}

	var session models.CoverageReportSession
	if err := db.DB.WithContext(c.Context).Preload("LastReport", "session_uuid = ?", sessionUUID).First(&session, "uuid = ?", sessionUUID).Error; err != nil {
		return fmt.Errorf("error loading coverage report session %s: %w", sessionUUID, err)
	}

	task, err := enqueueCoverageAnalysis(c.Context, session, config.ResolveCatalogSource(source), config.Get().Features.LightwellLensCoverageTracking)
	if err != nil {
		return err
	}

	q, err := queue.NewPgQueue(c.Context, db.GetUrl())
	if err != nil {
		return fmt.Errorf("error opening task queue: %w", err)
	}
	defer q.Close()

	taskID, err := client.NewTaskClient(&q).Enqueue(task)
	if err != nil {
		return fmt.Errorf("error enqueuing coverage check for session %s: %w", sessionUUID, err)
	}
	log.Info().Str("task_id", taskID.String()).Str("session_uuid", sessionUUID.String()).Msg("Queued recurring coverage analysis")
	return nil
}

func enqueueCoverageAnalysis(ctx context.Context, session models.CoverageReportSession, source string, feature config.Feature) (queue.Task, error) {
	if session.TrackingStatus != api.TrackingActive {
		return queue.Task{}, fmt.Errorf("session %s is not actively tracked (status: %s)", session.UUID, session.TrackingStatus)
	}

	report := session.LastReport
	if report == nil || report.OrgID != session.OrgID || report.Status != config.TaskStatusCompleted {
		return queue.Task{}, fmt.Errorf("session %s has no completed baseline report", session.UUID)
	}

	// The CLI has no request identity. Evaluate the tracking allowlist for the
	// persisted session owner, not the operator or a caller-supplied org ID.
	owner := identity.Identity{OrgID: session.OrgID}
	if session.CreatedBy != nil {
		owner.User = &identity.User{Username: *session.CreatedBy}
	}
	if report.AccountID != nil {
		owner.AccountNumber = *report.AccountID
	}
	if !config.FeatureAccessible(identity.WithIdentity(ctx, identity.XRHID{Identity: owner}), feature) {
		return queue.Task{}, fmt.Errorf("coverage tracking feature is not accessible for the owner of this session %s", session.UUID)
	}

	return queue.Task{Typename: config.CoverageAnalysisTask, OrgId: session.OrgID, AccountId: owner.AccountNumber, Payload: payloads.CoverageAnalysisPayload{Mode: payloads.CoverageAnalysisModeStoredPackages, SessionUUID: session.UUID, CatalogSource: source}}, nil
}
