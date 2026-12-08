package handler

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	spec_api "github.com/content-services/content-sources-backend/api"
	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/cache"
	"github.com/content-services/content-sources-backend/pkg/clients/candlepin_client"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/clients/terms_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/sonatype_bridge"
	"github.com/content-services/content-sources-backend/pkg/tasks/client"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

const (
	DefaultOffset              = 0
	DefaultLimit               = 100
	DefaultSortBy              = ""
	DefaultSearch              = ""
	DefaultArch                = ""
	DefaultVersion             = ""
	DefaultAvailableForArch    = ""
	DefaultAvailableForVersion = ""
	DefaultStatus              = ""
	MaxLimit                   = 200
	DefaultAdminTaskStatus     = ""
	DefaultOrgId               = ""
	DefaultAccountId           = ""
	DefaultURL                 = ""
	DefaultUUID                = ""
)

// nolint: lll
// @title ContentSourcesBackend
// DO NOT EDIT version MANUALLY - this variable is modified by generate_docs.sh
// @version  v1.0.0
// @description The API for the repositories of the content sources that you can use to create and manage repositories between third-party applications and the [Red Hat Hybrid Cloud Console](https://console.redhat.com). With these repositories, you can build and deploy images using Image Builder for Cloud, on-Premise, and Edge. You can handle tasks, search for required RPMs, fetch a GPGKey from the URL, and list the features within applications.
// @description
// @license.name Apache 2.0
// @license.url https://www.apache.org/licenses/LICENSE-2.0
// @Host console.redhat.com
// @BasePath /api/content-sources/v1.0/
// @query.collection.format multi
// @securityDefinitions.apikey RhIdentity
// @in header
// @name x-rh-identity

func RegisterRoutes(ctx context.Context, engine *echo.Echo) {
	var (
		err     error
		pgqueue queue.PgQueue
	)
	paths := []string{api.FullRootPath(), api.MajorRootPath()}
	pgqueue, err = queue.NewPgQueue(ctx, db.GetUrl())
	if err != nil {
		panic(err)
	}
	taskClient := client.NewTaskClient(&pgqueue)
	cpClient := candlepin_client.NewCandlepinClient()
	fsClient, err := feature_service_client.NewFeatureServiceClient()
	if err != nil {
		panic(err)
	}
	var tsClient terms_service_client.TermsServiceClient
	termsClientReady := false
	if config.TermsServiceConfigured() {
		tsClient, err = terms_service_client.NewTermsServiceClient()
		if err != nil {
			log.Error().Err(err).Msg("failed to create terms service client; terms routes will not be registered")
		} else {
			termsClientReady = true
		}
	}

	var termsMiddleware []echo.MiddlewareFunc
	if termsClientReady {
		termsMiddleware = append(termsMiddleware, middleware.RequireTermsAcceptance(tsClient, fsClient))
	}

	var s3Client s3_client.S3Client
	if config.Get().Clients.Lightwell.S3.CoverageUploads.Name == "" {
		log.Warn().Msg("s3 not configured")
	} else {
		s3Client, err = s3_client.NewS3Client(config.Get().Clients.Lightwell.S3.CoverageUploads)
		if err != nil {
			panic(err)
		}
	}
	ch := cache.Initialize()

	contentClient := lightwell_content_client.NewClient()
	for i := 0; i < len(paths); i++ {
		group := engine.Group(paths[i])
		group.GET("/openapi.json", openapi)

		daoReg := dao.GetDaoRegistry(db.DB)
		RegisterRepositoryRoutes(group, daoReg, &taskClient, &fsClient)
		RegisterRepositoryParameterRoutes(group, daoReg, &fsClient)
		RegisterRpmRoutes(group, daoReg)
		RegisterPopularRepositoriesRoutes(group, daoReg)
		RegisterTaskInfoRoutes(group, daoReg, &taskClient)
		RegisterSnapshotRoutes(group, daoReg, &taskClient)
		RegisterAdminTaskRoutes(group, daoReg, &fsClient, &cpClient)
		RegisterAdminRepositoriesRoutes(group, daoReg)
		RegisterAdminNotificationsRoutes(group)
		RegisterAdminLensRoutes(group, daoReg)
		jfrog_bridge.RegisterJFrogBridgeRoutes(group, taskClient)
		sonatype_bridge.RegisterSonatypeBridgeRoutes(group, taskClient)
		RegisterFeaturesRoutes(group, &fsClient)
		RegisterPublicRepositoriesRoutes(group, daoReg)
		RegisterPackageGroupRoutes(group, daoReg)
		RegisterEnvironmentRoutes(group, daoReg)
		RegisterTemplateRoutes(group, daoReg, &taskClient)
		RegisterPulpRoutes(group, daoReg)
		RegisterCandlepinRoutes(group, &cpClient, &ch)
		RegisterModuleStreamsRoutes(group, daoReg)
		RegisterUserPreferencesRoutes(group, daoReg)
		RegisterLightwellVulnerabilityRoutes(group, daoReg, termsMiddleware...)
		RegisterCoverageReportRoutes(group, daoReg, &taskClient, s3Client, &fsClient, termsMiddleware...)
		RegisterLightwellAdvisoryRoutes(group, daoReg, &fsClient, termsMiddleware...)
		if termsClientReady {
			RegisterLightwellTermsRoutes(group, &tsClient, &fsClient)
		}

		pulpClient := pulp_client.GetPulpClientWithDomain("")
		if config.Tang == nil {
			err = config.ConfigureTang()
			if err != nil {
				panic(err)
			}
		}
		if config.Tang != nil {
			RegisterPackageRoutes(group, daoReg, *config.Tang, pulpClient, contentClient, termsMiddleware...)
			RegisterLightwellPackageRoutes(group, daoReg, *config.Tang, pulpClient, &fsClient, termsMiddleware...)
		}
	}

	data, err := json.MarshalIndent(engine.Routes(), "", "  ")
	if err == nil {
		log.Debug().Msg(string(data))
	}
}

func RegisterPing(engine *echo.Echo) {
	engine.GET("/ping", ping)
	engine.GET("/ping/", ping)
}

var PulpConnected bool

func ping(c echo.Context) error {
	if config.LoadedConfig.Clients.Pulp.Server != "" && !PulpConnected {
		_, err := pulp_client.GetGlobalPulpClient().LookupDomain(c.Request().Context(), pulp_client.DefaultDomain)
		if err != nil {
			return c.JSON(502, echo.Map{
				"message": err.Error(),
			})
		}
		PulpConnected = true
	}

	return c.JSON(200, echo.Map{
		"message": "pong",
	})
}

func openapi(c echo.Context) error {
	var foo, err = spec_api.Openapi()
	if err != nil {
		return err
	}
	return c.JSONBlob(200, foo)
}

func createLink(c echo.Context, limit int, offset int) string {
	req := c.Request()
	q := req.URL.Query()
	filters := ParseFilters(c)

	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(offset))

	if filters.Search != "" {
		q.Set("search", filters.Search)
	}
	if filters.Arch != "" {
		q.Set("arch", filters.Arch)
	}
	if filters.Version != "" {
		q.Set("version", filters.Version)
	}
	if filters.AvailableForArch != "" {
		q.Set("available_for_arch", filters.AvailableForArch)
	}

	if filters.AvailableForVersion != "" {
		q.Set("available_for_version", filters.AvailableForVersion)
	}

	return fmt.Sprintf("%v?%v", req.URL.EscapedPath(), q.Encode())
}

// SetCollectionResponseMetadata determines metadata of collection response based on context and collection size.
// Returns collection response with updated metadata.
func SetCollectionResponseMetadata(collection api.CollectionMetadataSettable, c echo.Context, totalCount int64) api.CollectionMetadataSettable {
	return SetCollectionResponseMetadataForPage(collection, c, ParsePagination(c), totalCount)
}

// SetCollectionResponseMetadataForPage is SetCollectionResponseMetadata for handlers that parsed
// pagination with a non-default cap, so the reported limit and page links match the page served.
func SetCollectionResponseMetadataForPage(collection api.CollectionMetadataSettable, c echo.Context, page api.PaginationData, totalCount int64) api.CollectionMetadataSettable {
	return setCollectionMetadata(collection, c, page, totalCount, createLink)
}

func setCollectionMetadata(collection api.CollectionMetadataSettable, c echo.Context, page api.PaginationData, totalCount int64, pageLink func(echo.Context, int, int) string) api.CollectionMetadataSettable {
	count := int(totalCount)
	lastPage := count - count%page.Limit
	if count > 0 && count%page.Limit == 0 {
		lastPage = count - page.Limit
		if lastPage < 0 { // The mathematical offset exceeds the platform integer range.
			lastPage = count
		}
	}
	links := api.Links{
		First: pageLink(c, page.Limit, 0),
		Last:  pageLink(c, page.Limit, lastPage),
	}
	// Preserve shared negative-limit/offset semantics, but omit links whose
	// mathematical offsets cannot be represented instead of wrapping integers.
	next := page.Offset + page.Limit
	if ((page.Limit > 0 && next > page.Offset) || (page.Limit < 0 && next < page.Offset)) && next < count {
		links.Next = pageLink(c, page.Limit, next)
	}
	prev := page.Offset - page.Limit
	if ((page.Limit > 0 && prev < page.Offset) || (page.Limit < 0 && prev > page.Offset)) && prev >= 0 {
		links.Prev = pageLink(c, page.Limit, prev)
	}

	collection.SetMetadata(api.ResponseMetadata{
		Count:  totalCount,
		Limit:  page.Limit,
		Offset: page.Offset,
	}, links)
	return collection
}

func ParsePagination(c echo.Context) api.PaginationData {
	return ParsePaginationWithMaxLimit(c, MaxLimit)
}

// ParsePaginationWithMaxLimit is ParsePagination with a caller-chosen cap on limit, for endpoints
// whose rows are cheap enough to serve in larger pages than MaxLimit allows.
func ParsePaginationWithMaxLimit(c echo.Context, maxLimit int) api.PaginationData {
	pageData := api.PaginationData{Limit: DefaultLimit, Offset: DefaultOffset, SortBy: DefaultSortBy}
	err := echo.QueryParamsBinder(c).
		Int("limit", &pageData.Limit).
		Int("offset", &pageData.Offset).
		String("sort_by", &pageData.SortBy).
		BindError()

	if err != nil {
		log.Ctx(c.Request().Context()).Info().Err(err).Msg("Failed to bind pagination.")
	}

	if pageData.SortBy == DefaultSortBy {
		err = c.Request().ParseForm()
		if err != nil {
			log.Ctx(c.Request().Context()).Info().Msg("Failed to bind pagination.")
		}
		q := c.Request().Form
		pageData.SortBy = strings.Join(q["sort_by[]"], ",")
	}

	if pageData.Limit > maxLimit {
		pageData.Limit = maxLimit
	}
	if pageData.Limit == 0 {
		pageData.Limit = DefaultLimit
	}
	return pageData
}

func ParseFilters(c echo.Context) api.FilterData {
	filterData := api.FilterData{
		Search:              DefaultSearch,
		Arch:                DefaultArch,
		Version:             DefaultVersion,
		AvailableForArch:    DefaultAvailableForArch,
		AvailableForVersion: DefaultAvailableForVersion,
		Status:              DefaultStatus,
		UUID:                DefaultUUID,
		URL:                 DefaultURL,
	}
	err := echo.QueryParamsBinder(c).
		String("uuid", &filterData.UUID).
		String("search", &filterData.Search).
		String("arch", &filterData.Arch).
		String("version", &filterData.Version).
		String("available_for_arch", &filterData.AvailableForArch).
		String("available_for_version", &filterData.AvailableForVersion).
		String("name", &filterData.Name).
		String("url", &filterData.URL).
		String("status", &filterData.Status).
		String("origin", &filterData.Origin).
		String("content_type", &filterData.ContentType).
		String("extended_release", &filterData.ExtendedRelease).
		String("extended_release_version", &filterData.ExtendedReleaseVersion).
		String("feature_name", &filterData.FeatureName).
		String("partner", &filterData.Partner).
		BindError()

	if err != nil {
		log.Ctx(c.Request().Context()).Info().Err(err).Msg("error parsing filters")
	}

	return filterData
}
