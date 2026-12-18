package lightwell

import (
	"net/http"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/labstack/echo/v4"
)

// These imports are used by swag for OpenAPI generation
var _ api.FeatureSet

type LightwellFeaturesHandler struct {
	FeatureServiceClient feature_service_client.FeatureServiceClient
}

func RegisterLightwellFeaturesRoutes(engine *echo.Group, fsClient *feature_service_client.FeatureServiceClient) {
	if fsClient == nil {
		panic("fsClient is nil")
	}
	h := LightwellFeaturesHandler{FeatureServiceClient: *fsClient}
	addLightwellRoute(engine, http.MethodGet, "/features/", h.listFeatures, rbac.RbacVerbRead, rbac.LightwellAny)
}

// listFeatures godoc
// @Summary      List Lightwell features, whether they are enabled, and whether the requesting user can use them
// @ID           listLightwellFeatures
// @Description  Lists Lightwell features and the caller's access to each. `network` is accessible when the caller's org is entitled to Lightwell. `clearinghouse` is accessible when the caller's org is a clearinghouse customer.
// @Tags         features
// @Accept       json
// @Produce      json
// @Success      200 {object} api.FeatureSet
// @Router       /features/ [get]
func (h *LightwellFeaturesHandler) listFeatures(c echo.Context) error {
	ctx := c.Request().Context()
	features := config.Get().Features

	entitled := func(feature config.Feature) api.Feature {
		return api.Feature{
			Enabled:    feature.Enabled,
			Accessible: handler.LightwellEntitledFeatureAccessible(ctx, feature, h.FeatureServiceClient),
		}
	}
	configured := func(feature config.Feature) api.Feature {
		return api.Feature{Enabled: feature.Enabled, Accessible: config.FeatureAccessible(ctx, feature)}
	}
	// Clearinghouse access comes from the CID mappings rather than a configured
	// feature, so it is enabled exactly when it is accessible.
	mapped := func(err error) api.Feature {
		return api.Feature{Enabled: err == nil, Accessible: err == nil}
	}

	set := api.FeatureSet{
		"network":                entitled(features.LightwellLens),
		"store_uploads":          entitled(features.LightwellStoreUploads),
		"lens_coverage_tracking": configured(features.LightwellLensCoverageTracking),
		"notifications":          configured(features.LightwellNotifications),
		"terms":                  configured(features.LightwellTerms),
		"clearinghouse":          mapped(handler.CheckLightwellClearinghouseAccessible(ctx)),
		"clearinghouse_read":     mapped(handler.CheckLightwellClearinghouseReadAccessible(ctx)),
		"beacon":                 mapped(handler.CheckLightwellBeaconAccessible(ctx)),
	}
	return c.JSON(http.StatusOK, set)
}
