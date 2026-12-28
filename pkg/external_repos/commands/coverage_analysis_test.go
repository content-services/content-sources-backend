package commands

import (
	"context"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestRecurringCoverageTask(t *testing.T) {
	session := models.CoverageReportSession{UUID: uuid.NewString(), OrgID: "org", TrackingStatus: api.TrackingActive, LastReport: &models.CoverageReport{OrgID: "org", AccountID: utils.Ptr("account"), Status: config.TaskStatusCompleted}}
	feature := config.Feature{Enabled: true, Organizations: &[]string{"org"}}

	task, err := enqueueCoverageAnalysis(context.Background(), session, config.CatalogSourceDB, feature)
	require.NoError(t, err)
	require.Equal(t, config.CoverageAnalysisTask, task.Typename)
	require.Equal(t, "org", task.OrgId)
	require.Equal(t, "account", task.AccountId)
	require.Equal(t, payloads.CoverageAnalysisPayload{SessionUUID: session.UUID, Mode: payloads.CoverageAnalysisModeStoredPackages, CatalogSource: config.CatalogSourceDB}, task.Payload)

	for _, denied := range []config.Feature{{}, {Enabled: true, Organizations: &[]string{"other"}}} {
		_, err = enqueueCoverageAnalysis(context.Background(), session, config.CatalogSourceDB, denied)
		require.Error(t, err)
	}

	for _, status := range []api.CoverageTrackingStatus{api.TrackingPending, api.TrackingDisabled} {
		session.TrackingStatus = status
		_, err = enqueueCoverageAnalysis(context.Background(), session, config.CatalogSourceDB, feature)
		require.Error(t, err)
	}
}
