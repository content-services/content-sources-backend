package lightwell

import (
	"math"
	"net/http"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

type LightwellRemediationHandler struct {
	DaoRegistry          dao.DaoRegistry
	FeatureServiceClient feature_service_client.FeatureServiceClient
}

func RegisterLightwellRemediationRoutes(engine *echo.Group, daoReg *dao.DaoRegistry, fsClient *feature_service_client.FeatureServiceClient, middleware ...echo.MiddlewareFunc) {
	h := LightwellRemediationHandler{DaoRegistry: *daoReg, FeatureServiceClient: *fsClient}
	addLightwellRoute(engine, http.MethodGet, "/remediations", h.listRemediations, rbac.RbacVerbRead, rbac.LightwellPackagesAny, middleware...)
}

// listRemediations godoc
// @Summary      List remediated package releases and their recorded advisories
// @ID           listLightwellNetworkRemediations
// @Description  List exact, currently mirrored Python, Maven or npm releases in remediated or predisclosure repositories and their explicitly associated advisories. Empty advisories means no associations are recorded; it does not establish that a release is vulnerability-free or has no patches. Associations do not carry into later builds. Results are ordered by repository UUID, package name (normalized for Python, groupId:artifactId for Maven, @scope/name or unscoped name for npm), and full release version. Count and pagination apply to releases. A CVE filter selects releases and preserves all their associated advisories.
// @Tags         lightwell
// @Accept       json
// @Produce      json
// @Param        repository_uuid  query  string  false  "Filter by repository configuration UUID" format(uuid)
// @Param        ecosystem        query  string  false  "Filter by ecosystem" Enums(python,maven,npm) default(python)
// @Param        package_name     query  string  false  "Filter by exact package name: PEP 503 normalization for Python; case-sensitive groupId:artifactId for Maven; case-sensitive @scope/name or unscoped name for npm (URL-encode query values)"
// @Param        upstream_version query  string  false  "Filter by exact upstream version"
// @Param        release_version  query  string  false  "Filter by exact full release version, including the rebuild suffix"
// @Param        cve_id           query  string  false  "Select releases with an advisory containing this exact upstream CVE identifier"
// @Param        demo             query  bool    false  "Return demo repositories instead of production ones (default false)"
// @Param        limit            query  int     false  "Limit of releases to return (default 100; 0 uses the default; values above 200 are capped)" minimum(0) default(100)
// @Param        offset           query  int     false  "Offset into releases (nonnegative, at most 2147483647)" minimum(0) maximum(2147483647) default(0)
// @Success      200 {object} api.LightwellRemediationCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      401 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /remediations [get]
func (h *LightwellRemediationHandler) listRemediations(c echo.Context) error {
	var repositoryUUID, ecosystem, packageName, upstreamVersion, releaseVersion, cveID string
	var demo bool
	var rawLimit, rawOffset int
	err := echo.QueryParamsBinder(c).
		String("repository_uuid", &repositoryUUID).
		String("ecosystem", &ecosystem).
		String("package_name", &packageName).
		String("upstream_version", &upstreamVersion).
		String("release_version", &releaseVersion).
		String("cve_id", &cveID).
		Bool("demo", &demo).
		Int("limit", &rawLimit).
		Int("offset", &rawOffset).
		BindError()
	if err != nil {
		return ce.NewErrorResponse(http.StatusBadRequest, "Invalid remediation filters", err.Error())
	}
	if rawLimit < 0 || rawOffset < 0 || rawOffset > math.MaxInt32 {
		return ce.NewErrorResponse(http.StatusBadRequest, "Invalid remediation pagination", "limit must be nonnegative and offset must be between 0 and 2147483647")
	}
	if ecosystem == "" {
		ecosystem = config.ContentTypePython
	}
	if ecosystem != config.ContentTypePython && ecosystem != config.ContentTypeMaven && ecosystem != config.ContentTypeNpm {
		return ce.NewErrorResponse(http.StatusBadRequest, "Invalid ecosystem filter", "only python, maven and npm are supported")
	}
	if repositoryUUID != "" {
		id, err := uuid.Parse(repositoryUUID)
		if err != nil {
			return ce.NewErrorResponse(http.StatusBadRequest, "Invalid repository UUID", err.Error())
		}
		repositoryUUID = id.String()
	}

	response := api.LightwellRemediationCollectionResponse{Data: []api.LightwellRemediationResponse{}}
	_, orgID := handler.GetAccountIdOrgId(c)
	features, err := h.FeatureServiceClient.GetEntitledFeatures(c.Request().Context(), orgID)
	if err != nil {
		log.Error().Err(err).Msg("error checking entitled features")
		return c.JSON(http.StatusOK, handler.SetCollectionResponseMetadata(&response, c, 0))
	}
	lightwellFeatures := make([]string, 0, len(features))
	for _, feature := range features {
		if strings.HasPrefix(feature, "lightwell-") {
			lightwellFeatures = append(lightwellFeatures, feature)
		}
	}
	if len(lightwellFeatures) == 0 {
		return c.JSON(http.StatusOK, handler.SetCollectionResponseMetadata(&response, c, 0))
	}

	page := handler.ParsePagination(c)
	opts := dao.ListLightwellRemediationsOptions{
		Ecosystem:        ecosystem,
		Demo:             demo,
		EntitledFeatures: lightwellFeatures,
		Limit:            int32(page.Limit),  //nolint:gosec // bounded by MaxLimit (200)
		Offset:           int32(page.Offset), //nolint:gosec // validated above as a nonnegative int32
	}
	if repositoryUUID != "" {
		opts.RepositoryUUID = &repositoryUUID
	}
	if packageName != "" {
		opts.PackageName = &packageName
	}
	if upstreamVersion != "" {
		opts.UpstreamVersion = &upstreamVersion
	}
	if releaseVersion != "" {
		opts.ReleaseVersion = &releaseVersion
	}
	if cveID != "" {
		opts.CveID = &cveID
	}

	data, total, err := h.DaoRegistry.LightwellPackage.ListRemediations(c.Request().Context(), opts)
	if err != nil {
		return ce.NewErrorResponse(http.StatusInternalServerError, "Error listing remediations", err.Error())
	}
	if data != nil {
		response.Data = data
	}
	for i := range response.Data {
		if response.Data[i].Advisories == nil {
			response.Data[i].Advisories = []api.LightwellRemediationAdvisory{}
		}
		for j := range response.Data[i].Advisories {
			if response.Data[i].Advisories[j].Upstream == nil {
				response.Data[i].Advisories[j].Upstream = []string{}
			}
		}
	}
	return c.JSON(http.StatusOK, handler.SetCollectionResponseMetadata(&response, c, total))
}
