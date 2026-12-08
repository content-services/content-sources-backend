package sonatype_bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/tasks"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
)

// simulateTimeout bounds a single simulate task so a hung upstream cannot
// hold a worker indefinitely.
const simulateTimeout = 30 * time.Minute

// SimulatePayload is the payload of a config.SonatypeBridgeSimulateTask.
type SimulatePayload struct {
	Remediation Remediation `json:"remediation"`
}

var (
	workerBridgeOnce sync.Once
	workerBridge     *BridgeHandler
	workerBridgeErr  error
)

// workerBridgeHandler builds the pipeline clients from config once per process.
func workerBridgeHandler() (*BridgeHandler, error) {
	workerBridgeOnce.Do(func() {
		cfg := loadConfig()
		if !cfg.Enabled {
			workerBridgeErr = errors.New("sonatype bridge is disabled (sonatype_bridge.enabled)")
			return
		}
		uploader, err := newS3Uploader(cfg)
		if err != nil {
			workerBridgeErr = fmt.Errorf("partner S3 is not configured: %w", err)
			return
		}
		workerBridge = NewBridgeHandler(newRegistryClient(cfg), uploader, getSharedMetrics())
	})
	return workerBridge, workerBridgeErr
}

// SimulateTaskHandler runs the full pipeline for the remediation queued by the
// admin simulate endpoint. A returned error marks the task failed and is
// visible through the tasks API.
func SimulateTaskHandler(ctx context.Context, task *models.TaskInfo, _ *queue.Queue) error {
	bh, err := workerBridgeHandler()
	if err != nil {
		return err
	}
	return runSimulateTask(ctx, bh, task)
}

func runSimulateTask(ctx context.Context, bh *BridgeHandler, task *models.TaskInfo) error {
	var payload SimulatePayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return fmt.Errorf("payload incorrect type for %s: %w", config.SonatypeBridgeSimulateTask, err)
	}
	rem := payload.Remediation
	gav := gavKey(rem)
	logger := tasks.LogForTask(task.Id.String(), task.Typename, task.RequestID)

	// The endpoint already checked this; re-check so nothing embargoed can
	// reach the partner bucket whatever ends up in the payload.
	if err := ValidateNotificationCVEs(rem); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, simulateTimeout)
	defer cancel()

	start := time.Now()
	if err := bh.processRemediation(ctx, rem); err != nil {
		logger.Error().Err(err).Str("gav", gav).Dur("duration", time.Since(start)).Msg("simulate pipeline failed")
		return fmt.Errorf("%s: %w", gav, err)
	}
	logger.Info().Str("gav", gav).Dur("duration", time.Since(start)).Msg("simulate pipeline completed")
	return nil
}
