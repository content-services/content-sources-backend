package sonatype_bridge

import (
	"fmt"
	"io"
	"net/http"

	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/rs/zerolog/log"
)

// simulate queues the full remediation pipeline for a posted CloudEvents
// body, without consuming from Kafka. The body must be the same CloudEvents
// envelope the bridge receives on platform.lightwell.advisory-created (see
// ParseRemediations). Unlike the Kafka path it does not apply the eventtype
// gate, so any ecosystem can be exercised.
//
// The body is parsed and embargo-checked synchronously. Each GAV that passes
// is queued as a config.SonatypeBridgeSimulateTask, because the pipeline can
// outlast the gateway timeout. The response lists each GAV as "rejected" or
// "accepted" with its task_uuid; follow progress with GET /tasks/{task_uuid}.
// The status is 202 if any task was queued, 500 if queueing failed and
// nothing was queued, and 200 if every GAV was rejected.
//
// Example:
//
//	curl -X POST https://<host>/api/content-sources/v1/admin/sonatype_bridge/simulate \
//	  -H 'Content-Type: application/json' \
//	  -H "x-rh-identity: $(echo -n '{"identity":{"type":"Associate","account_number":"11111"}}' | base64 -w0)" \
//	  -d '{
//	    "specversion": "1.0",
//	    "type": "com.redhat.console.lightwelll.lightwell-advisory-created",
//	    "source": "urn:redhat:source:console:app:lightwell",
//	    "eventtype": "java-remediated",
//	    "data": [{
//	      "metadata": {},
//	      "payload": {
//	        "package_name": "org.springframework:spring-core",
//	        "releases": [{
//	          "release_names": [{"name": "5.3.18.rhlw-00003"}],
//	          "related_cve": [{"cve": "CVE-2025-41249", "severity": "important"}]
//	        }]
//	      }
//	    }]
//	  }'
func (h *adminHandler) simulate(c echo.Context) error {
	defer c.Request().Body.Close()
	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error reading body", err.Error())
	}

	remediations, err := ParseRemediations(body)
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Error parsing remediations", err.Error())
	}

	id := identity.GetIdentity(c.Request().Context())
	requestID := c.Response().Header().Get(config.HeaderRequestId)

	results := []map[string]string{}
	var queued, enqueueFailures int
	for _, rem := range remediations {
		gav := gavKey(rem)
		if err := ValidateNotificationCVEs(rem); err != nil {
			log.Warn().Err(err).Str("gav", gav).Msg("embargo check rejected")
			results = append(results, map[string]string{
				"gav":    gav,
				"status": "rejected",
				"error":  err.Error(),
			})
			continue
		}
		taskID, err := h.taskClient.Enqueue(queue.Task{
			Typename:  config.SonatypeBridgeSimulateTask,
			Payload:   SimulatePayload{Remediation: rem},
			OrgId:     id.Identity.Internal.OrgID,
			AccountId: id.Identity.AccountNumber,
			RequestID: requestID,
		})
		if err != nil {
			enqueueFailures++
			log.Error().Err(err).Str("gav", gav).Msg("simulate enqueue failed")
			results = append(results, map[string]string{
				"gav":    gav,
				"status": "failed",
				"error":  fmt.Sprintf("enqueue task: %v", err),
			})
			continue
		}
		queued++
		results = append(results, map[string]string{
			"gav":       gav,
			"status":    "accepted",
			"task_uuid": taskID.String(),
		})
	}

	status := http.StatusOK
	switch {
	case queued > 0:
		status = http.StatusAccepted
	case enqueueFailures > 0:
		status = http.StatusInternalServerError
	}
	return c.JSON(status, results)
}

func (h *adminHandler) status(c echo.Context) error {
	cfg := config.Get().SonatypeBridge
	// Never include S3 credentials in this response.
	status := map[string]interface{}{
		"enabled":          cfg.Enabled,
		"s3_url":           cfg.S3.URL,
		"s3_bucket":        cfg.S3.Name,
		"s3_region":        cfg.S3.Region,
		"registry_url":     cfg.RegistryURL,
		"registry_osv_url": cfg.RegistryOSVURL,
		"registry_vex_url": cfg.RegistryVEXURL,
	}
	return c.JSON(http.StatusOK, status)
}
