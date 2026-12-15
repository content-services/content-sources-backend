package jfrog_bridge

import (
	"context"
	"encoding/json"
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

// SimulatePayload is the payload of a config.BridgeSimulateTask.
type SimulatePayload struct {
	Partner     string      `json:"partner"`
	Remediation Remediation `json:"remediation"`
}

var (
	workerBridgesMu sync.Mutex
	workerBridges   = map[string]*BridgeHandler{}
)

// workerBridgeHandler builds the named partner's pipeline from config once per
// process and caches it for later tasks.
func workerBridgeHandler(name string) (*BridgeHandler, error) {
	workerBridgesMu.Lock()
	defer workerBridgesMu.Unlock()

	if bh, ok := workerBridges[name]; ok {
		return bh, nil
	}
	p, known := lookupPartner(name)
	if !known {
		return nil, fmt.Errorf("unknown bridge partner %q", name)
	}
	if !p.enabled() {
		return nil, fmt.Errorf("bridge partner %q is disabled", name)
	}
	handler, err := p.newHandler()
	if err != nil {
		return nil, fmt.Errorf("bridge partner %q is not configured: %w", name, err)
	}
	bh := NewBridgeHandler(handler, getSharedMetrics())
	workerBridges[name] = bh
	return bh, nil
}

// SimulateTaskHandler runs the partner's full pipeline for the remediation
// queued by the admin simulate endpoint. A returned error marks the task
// failed and is visible through the tasks API.
func SimulateTaskHandler(ctx context.Context, task *models.TaskInfo, _ *queue.Queue) error {
	payload, err := parseSimulatePayload(task)
	if err != nil {
		return err
	}
	bh, err := workerBridgeHandler(payload.Partner)
	if err != nil {
		return err
	}
	return runSimulateTask(ctx, bh, task, payload)
}

func parseSimulatePayload(task *models.TaskInfo) (SimulatePayload, error) {
	var payload SimulatePayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil {
		return payload, fmt.Errorf("payload incorrect type for %s: %w", config.BridgeSimulateTask, err)
	}
	return payload, nil
}

func runSimulateTask(ctx context.Context, bh *BridgeHandler, task *models.TaskInfo, payload SimulatePayload) error {
	rem := payload.Remediation
	gav := gavKey(rem)
	taskLog := tasks.LogForTask(task.Id.String(), task.Typename, task.RequestID).
		With().Str(logComponentKey, logComponentValue).Logger()

	// The endpoint already checked this; re-check so nothing embargoed can
	// reach a partner whatever ends up in the payload.
	if err := ValidateNotificationCVEs(rem); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, simulateTimeout)
	defer cancel()

	start := time.Now()
	if err := bh.process(ctx, rem); err != nil {
		taskLog.Error().Err(err).Str("partner", payload.Partner).Str("gav", gav).Dur("duration", time.Since(start)).Msg("simulate pipeline failed")
		return fmt.Errorf("%s: %w", gav, err)
	}
	taskLog.Info().Str("partner", payload.Partner).Str("gav", gav).Dur("duration", time.Since(start)).Msg("simulate pipeline completed")
	return nil
}
