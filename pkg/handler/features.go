package handler

import (
	"context"
	"net/http"
	"reflect"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/rs/zerolog/log"
)

type FeaturesHandler struct {
	FeatureServiceClient feature_service_client.FeatureServiceClient
}

func RegisterFeaturesRoutes(engine *echo.Group, fsClient *feature_service_client.FeatureServiceClient) {
	if fsClient == nil {
		panic("fsClient is nil")
	}
	fh := FeaturesHandler{FeatureServiceClient: *fsClient}
	addRepoRoute(engine, http.MethodGet, "/features/", fh.ListFeatures, rbac.RbacVerbRead)
}

// ListFeatures godoc
// @Summary      List Features within the application, whether they are enabled, and whether the requesting user can use them
// @ID           listFeatures
// @Description  Get features enables retrieving information about the features within an application, regardless of their current status (enabled or disabled) and the user's access to them.
// @Tags         features
// @Accept       json
// @Produce      json
// @Success      200 {object} api.FeatureSet
// @Router       /features/ [get]
func (fh *FeaturesHandler) ListFeatures(c echo.Context) error {
	set := make(api.FeatureSet)
	elem := reflect.ValueOf(config.Get().Features)

	for i := 0; i < elem.NumField(); i++ {
		name := strings.ToLower(elem.Type().Field(i).Name)
		value := elem.Field(i).Interface()
		feature, valid := value.(config.Feature)
		if !valid {
			continue
		}
		accessible := false
		if supportsLightwellEntitlements(name) {
			accessible = lightwellLensFeatureAccessible(c.Request().Context(), feature, fh.FeatureServiceClient)
		} else {
			accessible = config.FeatureAccessible(c.Request().Context(), feature)
		}
		set[name] = api.Feature{
			Enabled:    feature.Enabled,
			Accessible: accessible,
		}
	}
	orgID, username := lightwellCaller(c.Request().Context())
	mapping := config.Get().Clients.Lightwell.ClearinghouseMapping
	write := mapping.HasOrg(orgID)
	read := mapping.HasUser(username)
	set["lightwellclearinghouse"] = api.Feature{Enabled: write, Accessible: write}
	set["lightwellclearinghouseread"] = api.Feature{Enabled: read, Accessible: read}
	set["lightwellbeacon"] = api.Feature{Enabled: read, Accessible: read}
	return c.JSON(http.StatusOK, set)
}

func lightwellCaller(ctx context.Context) (orgID, username string) {
	id := identity.GetIdentity(ctx)
	orgID = id.Identity.Internal.OrgID
	if id.Identity.User != nil && id.Identity.User.Username != "" {
		username = id.Identity.User.Username
	} else if id.Identity.ServiceAccount != nil {
		username = id.Identity.ServiceAccount.Username
	}
	return orgID, username
}

func supportsLightwellEntitlements(featureName string) bool {
	return featureName == "lightwelllens" || featureName == "lightwellstoreuploads"
}

// LightwellEntitledFeatureAccessible reports whether the caller can use a Lightwell
// feature that is granted either by the feature's config allowlists or by the org's
// Lightwell entitlements from the feature service.
func LightwellEntitledFeatureAccessible(
	ctx context.Context, feature config.Feature, fsClient feature_service_client.FeatureServiceClient,
) bool {
	return lightwellLensFeatureAccessible(ctx, feature, fsClient)
}

func lightwellLensFeatureAccessible(
	ctx context.Context, feature config.Feature, fsClient feature_service_client.FeatureServiceClient,
) bool {
	if !feature.Enabled {
		return false
	}
	if config.FeatureAccessible(ctx, feature) {
		return true
	}
	entitledFeatures := config.Get().Features.LightwellLensInternalEntitledFeatures
	if entitledFeatures == nil {
		return false
	}

	xrhid := identity.GetIdentity(ctx)
	if fsClient == nil || xrhid.Identity.OrgID == "" {
		return false
	}

	features, err := fsClient.GetEntitledFeatures(ctx, xrhid.Identity.OrgID)
	if err != nil {
		log.Logger.Error().Err(err).Msg("error getting entitled features")
		return false
	}

	return utils.ContainsAny(features, *entitledFeatures)
}

func CheckSnapshotAccessible(ctx context.Context) (err error) {
	if !config.Get().Features.Snapshots.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Snapshotting Feature is disabled.", "")
	} else if config.FeatureAccessible(ctx, config.Get().Features.Snapshots) {
		return nil
	} else {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot manage repository snapshots",
			"Neither the user nor the account is allowed.")
	}
}

func CheckAdminTaskAccessible(ctx context.Context) (err error) {
	if !config.Get().Features.AdminTasks.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot manage admin tasks",
			"Admin tasks feature is disabled.")
	} else if config.FeatureAccessible(ctx, config.Get().Features.AdminTasks) {
		return nil
	} else {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot manage admin tasks",
			"Neither the user nor account is allowed.")
	}
}

func CheckAdminPartnerRepositoriesAccessible(ctx context.Context) (err error) {
	if !config.Get().Features.AdminPartnerRepositories.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot administer partner repositories",
			"Administration of Partner repositories feature is disabled.")
	} else if config.FeatureAccessible(ctx, config.Get().Features.AdminPartnerRepositories) {
		return nil
	} else {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot administer partner repositories",
			"Neither the user nor account is allowed.")
	}
}

func CheckLightwellNotificationsAccessible(ctx context.Context) (err error) {
	if !config.Get().Features.LightwellNotifications.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot manage lightwell notification preferences",
			"Lightwell notifications feature is disabled.")
	} else if config.FeatureAccessible(ctx, config.Get().Features.LightwellNotifications) {
		return nil
	} else {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot manage lightwell notification preferences",
			"Neither the user nor account is allowed.")
	}
}

func CheckAdminNotificationsAccessible(ctx context.Context) (err error) {
	if !config.Get().Features.AdminNotifications.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot send test notifications",
			"Admin notifications feature is disabled.")
	} else if config.FeatureAccessible(ctx, config.Get().Features.AdminNotifications) {
		return nil
	} else {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot send test notifications",
			"Neither the user nor account is allowed.")
	}
}

func CheckAdminLensDemandSignalsAccessible(ctx context.Context) (err error) {
	if !config.Get().Features.AdminLensDemandSignals.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot list demand signals",
			"Admin lens demand signals feature is disabled.")
	} else if config.FeatureAccessible(ctx, config.Get().Features.AdminLensDemandSignals) {
		return nil
	} else {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot list demand signals",
			"Neither the user nor account is allowed.")
	}
}

func CheckLightwellClearinghouseAccessible(ctx context.Context) (err error) {
	orgID, _ := lightwellCaller(ctx)
	if config.Get().Clients.Lightwell.ClearinghouseMapping.HasOrg(orgID) {
		return nil
	}
	return ce.NewErrorResponse(http.StatusBadRequest, "Cannot upload a clearinghouse submission",
		"Neither the user nor account is allowed.")
}

func CheckLightwellClearinghouseReadAccessible(ctx context.Context) (err error) {
	_, username := lightwellCaller(ctx)
	if config.Get().Clients.Lightwell.ClearinghouseMapping.HasUser(username) {
		return nil
	}
	return ce.NewErrorResponse(http.StatusBadRequest, "Cannot read clearinghouse submissions",
		"Neither the user nor account is allowed.")
}

func CheckLightwellBeaconAccessible(ctx context.Context) (err error) {
	_, username := lightwellCaller(ctx)
	if config.Get().Clients.Lightwell.ClearinghouseMapping.HasUser(username) {
		return nil
	}
	return ce.NewErrorResponse(http.StatusBadRequest, "Cannot access Lightwell Beacon",
		"Neither the user nor account is allowed.")
}

func CheckLightwellTermsEnabled(ctx context.Context) (err error) {
	if !config.Get().Features.LightwellTerms.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot check Lightwell terms",
			"Lightwell Terms feature is disabled.")
	} else if config.FeatureAccessible(ctx, config.Get().Features.LightwellTerms) {
		return nil
	} else {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot check Lightwell terms",
			"Neither the user nor account is allowed.")
	}
}

func CheckLightwellLensAccessible(ctx context.Context, fsClient feature_service_client.FeatureServiceClient) (err error) {
	feature := config.Get().Features.LightwellLens
	if !feature.Enabled {
		return ce.NewErrorResponse(http.StatusBadRequest, "Cannot access Lightwell Lens",
			"Lightwell Lens is disabled.")
	}
	if lightwellLensFeatureAccessible(ctx, feature, fsClient) {
		return nil
	}
	return ce.NewErrorResponse(http.StatusBadRequest, "Cannot access Lightwell Lens",
		"Neither the user nor account is allowed.")
}
