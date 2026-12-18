package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	cloudevents "github.com/cloudevents/sdk-go/v2"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/kafka"
	"github.com/labstack/echo/v4"
	clowder "github.com/redhatinsights/app-common-go/pkg/api/v1"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/rs/zerolog/log"
	"github.com/spf13/viper"
)

const DefaultAppName = "content-sources"

type Configuration struct {
	Database                       Database
	Logging                        Logging
	Loaded                         bool
	Certs                          Certs
	Options                        Options
	Kafka                          kafka.KafkaConfig
	ITKafka                        kafka.KafkaConfig `mapstructure:"it_kafka"`
	Cloudwatch                     Cloudwatch
	Metrics                        Metrics
	Clients                        Clients `mapstructure:"clients"`
	Mocks                          Mocks   `mapstructure:"mocks"`
	Sentry                         Sentry  `mapstructure:"sentry"`
	NotificationsProducer          *NotificationsKafkaProducer
	TemplateEventClient            cloudevents.Client `mapstructure:"template_event_client"`
	LightwellAdvisoryCreatedClient cloudevents.Client `mapstructure:"lightwell_advisory_created_client"`
	Tasking                        Tasking            `mapstructure:"tasking"`
	Features                       FeatureSet         `mapstructure:"features"`
	JFrogBridge                    JFrogBridge        `mapstructure:"jfrog_bridge"`
	SonatypeBridge                 SonatypeBridge     `mapstructure:"sonatype_bridge"`
	CoprIngest                     CoprIngest         `mapstructure:"copr_ingest"`
}

type JFrogBridge struct {
	Enabled         bool   `mapstructure:"enabled"`
	CatalogURL      string `mapstructure:"catalog_url"`
	CatalogRepo     string `mapstructure:"catalog_repo"`
	CatalogToken    string `mapstructure:"catalog_token"`
	RegistryURL     string `mapstructure:"registry_url"`
	RegistryOSVURL  string `mapstructure:"registry_osv_url"`
	RegistryVEXURL  string `mapstructure:"registry_vex_url"`
	ConsumerGroupID string `mapstructure:"consumer_group_id"`
	MaxRetries      int    `mapstructure:"max_retries"`
	RequestTimeout  int    `mapstructure:"request_timeout"`
}

// SonatypeBridge configures the bridge that uploads remediated artifacts to a
// partner-owned S3 bucket. The S3 settings are unrelated to any other object
// store configured for this service.
type SonatypeBridge struct {
	Enabled         bool        `mapstructure:"enabled"`
	S3              ObjectStore `mapstructure:"s3"`
	UsePathStyle    bool        `mapstructure:"use_path_style"`
	RegistryURL     string      `mapstructure:"registry_url"`
	RegistryOSVURL  string      `mapstructure:"registry_osv_url"`
	RegistryVEXURL  string      `mapstructure:"registry_vex_url"`
	ConsumerGroupID string      `mapstructure:"consumer_group_id"`
	MaxRetries      int         `mapstructure:"max_retries"`
	RequestTimeout  int         `mapstructure:"request_timeout"`
}

type CoprIngest struct {
	Enabled         bool   `mapstructure:"enabled"`
	Topic           string `mapstructure:"topic"`
	ConsumerGroupID string `mapstructure:"consumer_group_id"`
	KafkaCluster    string `mapstructure:"kafka_cluster"`
}

type Jira struct {
	URL   string `mapstructure:"url"`
	User  string `mapstructure:"user"`
	Token string `mapstructure:"token"`
}

type Clients struct {
	RbacEnabled bool   `mapstructure:"rbac_enabled"`
	RbacBaseUrl string `mapstructure:"rbac_base_url"`
	RbacTimeout int    `mapstructure:"rbac_timeout"`
	// RbacAuthenticated and RbacCaCertPath come from the Clowder v2 rbac endpoint
	RbacAuthenticated bool           `mapstructure:"rbac_authenticated"`
	RbacCaCertPath    string         `mapstructure:"rbac_ca_cert_path"`
	Kessel            Kessel         `mapstructure:"kessel"`
	Pulp              Pulp           `mapstructure:"pulp"`
	Lightwell         Lightwell      `mapstructure:"lightwell"`
	Redis             Redis          `mapstructure:"redis"`
	Candlepin         Candlepin      `mapstructure:"candlepin"`
	FeatureService    FeatureService `mapstructure:"feature_service"`
	TermsService      TermsService   `mapstructure:"terms_service"`
	PulpLogParser     PulpLogParser  `mapstructure:"pulp_log_parser"`
	Roadmap           Roadmap        `mapstructure:"roadmap"`
	Jira              Jira           `mapstructure:"jira"`
}

type Mocks struct {
	Namespace string `mapstructure:"namespace"`
	Rbac      struct {
		UserReadWrite     []string `mapstructure:"user_read_write"`
		UserRead          []string `mapstructure:"user_read"`
		UserNoPermissions []string `mapstructure:"user_no_permissions"`
		// set the predefined response path for the indicated application
		// Applications map[string]string
	} `mapstructure:"rbac"`
	Kessel MockKessel `mapstructure:"kessel"`
}

type MockKessel struct {
	UserReadWrite     []string `mapstructure:"user_read_write"`
	UserRead          []string `mapstructure:"user_read"`
	UserNoPermissions []string `mapstructure:"user_no_permissions"`
	// UserPermissions grants lightwell_* Kessel relations per user, e.g. {"lw-user": ["lightwell_packages_novel_read"]}
	UserPermissions map[string][]string `mapstructure:"user_permissions"`
}
type FeatureSet struct {
	TangToZestRpmSearch                   Feature   `mapstructure:"tang_to_zest_rpm_search"`
	LightwellLensInternalEntitledFeatures *[]string `mapstructure:"lightwell_lens_internal_entitled_features"` // Internal Lens entitlements; values must be in options.feature_filter
	Snapshots                             Feature
	AdminTasks                            Feature `mapstructure:"admin_tasks"`
	Kessel                                Feature `mapstructure:"kessel"`
	ExtendedReleaseRepos                  Feature `mapstructure:"extended_release_repos"`
	Lightwell                             Feature `mapstructure:"lightwell"`
	LightwellNotifications                Feature `mapstructure:"lightwell_notifications"`
	PartnerRepositories                   Feature `mapstructure:"partner_repositories"`
	AdminPartnerRepositories              Feature `mapstructure:"admin_partner_repositories"`
	PartnerRepositoriesView               Feature `mapstructure:"partner_repositories_view"`
	AdminNotifications                    Feature `mapstructure:"admin_notifications"`
	LightwellLens                         Feature `mapstructure:"lightwell_lens"`
	LightwellStoreUploads                 Feature `mapstructure:"lightwell_store_uploads"`
	LightwellTerms                        Feature `mapstructure:"lightwell_terms"`
	LightwellRbac                         Feature `mapstructure:"lightwell_rbac"` // Accept lightwell:* permissions via Kessel
	AdminJfrogUpload                      Feature `mapstructure:"admin_jfrog_upload"`
	AdminSonatypeUpload                   Feature `mapstructure:"admin_sonatype_upload"`
	AdminLensDemandSignals                Feature `mapstructure:"admin_lens_demand_signals"`
	LightwellLensCoverageTracking         Feature `mapstructure:"lightwell_lens_coverage_tracking"`
}

type Feature struct {
	Enabled       bool
	Accounts      *[]string // Only allow access if in the accounts list
	Organizations *[]string // Or org id is in the list
	Users         *[]string // or username in the users list
}

const STORAGE_TYPE_LOCAL = "local"
const STORAGE_TYPE_OBJECT = "object"

type Pulp struct {
	Server                 string
	Username               string
	Password               string
	StorageType            string       `mapstructure:"storage_type"` // s3 or local
	CustomRepoObjects      *ObjectStore `mapstructure:"custom_repo_objects"`
	DownloadPolicy         string       `mapstructure:"download_policy"`            // on_demand or immediate
	GuardSubjectDn         string       `mapstructure:"guard_subject_dn"`           // DN to allow access to via x509 identity subject_dn
	ImageBuilderUsername   string       `mapstructure:"image_builder_username"`     // TBR login in orgID|username format; empty omits the Image Builder child guard
	RepoContentGuards      bool         `mapstructure:"custom_repo_content_guards"` // To turn on or off the creation of content guards for repos
	Database               Database     `mapstructure:"database"`                   // for use with tangy
	ClientCert             string       `mapstructure:"client_cert"`
	ClientKey              string       `mapstructure:"client_key"`
	CACert                 string       `mapstructure:"ca_cert"`
	ClientCertPath         string       `mapstructure:"client_cert_path"`
	ClientKeyPath          string       `mapstructure:"client_key_path"`
	CACertPath             string       `mapstructure:"ca_cert_path"`
	ContentOrigin          string       `mapstructure:"content_origin"`           // hostname of the location of pulp content
	LightwellContentOrigin string       `mapstructure:"lightwell_content_origin"` // Used to pull content from lightwell
	ContentPathPrefix      string       `mapstructure:"content_path_prefix"`
	Proxy                  string       `mapstructure:"proxy"`
	CoprDomain             string       `mapstructure:"copr_domain"` // Pulp domain for Copr-initiated snapshots
	CoprOrgID              string       `mapstructure:"copr_org_id"`
}

// ImageBuilderIdentity parses the TBR login; an empty login leaves the guard unconfigured.
func (p Pulp) ImageBuilderIdentity() (string, string, error) {
	if p.ImageBuilderUsername == "" {
		return "", "", nil
	}
	orgID, username, found := strings.Cut(p.ImageBuilderUsername, "|")
	if !found || strings.TrimSpace(orgID) == "" || strings.TrimSpace(username) == "" || strings.Contains(username, "|") {
		return "", "", fmt.Errorf("clients.pulp.image_builder_username must be in orgID|username format with both values non-empty")
	}
	return orgID, username, nil
}

type Lightwell struct {
	Username                      string
	Password                      string
	S3                            S3            `mapstructure:"s3"`
	UnknownLengthDownloadMaxBytes int64         `mapstructure:"unknown_length_download_max_bytes"`
	DownloadBodyIdleTimeout       time.Duration `mapstructure:"download_body_idle_timeout"`
	// CIDOrgID is the mapping object from the cid-org-id-mapping secret
	// (app-interface/lightwell-stams/<env>/cid_org_id, key mapping).
	// Shape: {"CID-00000": ["20007461", "20012872"]}.
	CIDOrgID string `mapstructure:"cid_org_id"`
	// CIDUserMapping is the mapping object from the cid-user-mapping secret
	// (app-interface/lightwell-stams/<env>/cid-user-mapping, key mapping).
	// Shape: {"CID-00000": ["content7", "mmarusak-et"]}.
	CIDUserMapping string `mapstructure:"cid_user_mapping"`
	// ClearinghouseMapping is parsed from CIDOrgID and CIDUserMapping during Load.
	ClearinghouseMapping ClearinghouseMapping `mapstructure:"-"`
}

type S3 struct {
	CoverageUploads      ObjectStore `mapstructure:"coverage_uploads"`
	ClearinghouseUploads ObjectStore `mapstructure:"clearinghouse_uploads"`
}

type Candlepin struct {
	Server     string
	Username   string
	Password   string
	ClientCert string `mapstructure:"client_cert"`
	ClientKey  string `mapstructure:"client_key"`
	CACert     string `mapstructure:"ca_cert"`
	DevelOrg   bool   `mapstructure:"devel_org"` // For use only in dev envs
	// OverrideExposed sets the x-rh-override-exposed header on candlepin requests.
	// Only populated in stage (from the content-sources-candlepin secret); empty elsewhere.
	OverrideExposed string `mapstructure:"override_exposed"`
}

type FeatureService struct {
	Server         string
	ClientCert     string `mapstructure:"client_cert"`
	ClientKey      string `mapstructure:"client_key"`
	CACert         string `mapstructure:"ca_cert"`
	ClientCertPath string `mapstructure:"client_cert_path"`
	ClientKeyPath  string `mapstructure:"client_key_path"`
	CACertPath     string `mapstructure:"ca_cert_path"`
}

type TermsService struct {
	Server          string `mapstructure:"server"`
	Site            string `mapstructure:"site"`
	EventFeatureMap string `mapstructure:"event_feature_map"` // "event:feature,event:feature"
	CacheVersion    string `mapstructure:"cache_version"`     // Rotate across replicas to invalidate terms cache entries.
	ClientCert      string `mapstructure:"client_cert"`
	ClientKey       string `mapstructure:"client_key"`
	CACert          string `mapstructure:"ca_cert"`
	ClientCertPath  string `mapstructure:"client_cert_path"`
	ClientKeyPath   string `mapstructure:"client_key_path"`
	CACertPath      string `mapstructure:"ca_cert_path"`
}

func (ts TermsService) EventFeatures() map[string]string {
	return parseEventFeatureMap(ts.EventFeatureMap)
}

// Events returns the terms event names, parsed from EventFeatureMap
func (ts TermsService) Events() []string {
	return slices.Collect(maps.Keys(ts.EventFeatures()))
}

type PulpLogParser struct {
	Cloudwatch Cloudwatch  `mapstructure:"cloudwatch"`
	S3         ObjectStore `mapstructure:"s3"`
}

type Roadmap struct {
	Server   string
	Username string
	Password string
	Proxy    string
}

type Kessel struct {
	Server  string        `mapstructure:"server"`
	Auth    KesselAuth    `mapstructure:"auth"`
	Timeout time.Duration `mapstructure:"timeout"`
}

type KesselAuth struct {
	Enabled      bool   `mapstructure:"enabled"`
	ClientID     string `mapstructure:"client_id"`
	ClientSecret string `mapstructure:"client_secret"`
	OIDCIssuer   string `mapstructure:"oidc_issuer"`
	GrpcInsecure bool   `mapstructure:"grpc_insecure"`
}

const RepoClowderBucketName = "content-sources-central-pulp-s3"
const LightwellCoverageUploadsBucketName = "lightwell-ui-coverage-uploads"
const LightwellClearinghouseUploadsBucketName = "lightwell-ui-clearinghouse-uploads"

type ObjectStore struct {
	URL        string
	AccessKey  string `mapstructure:"access_key"`
	SecretKey  string `mapstructure:"secret_key"`
	Name       string
	Region     string
	FilePrefix string `mapstructure:"file_prefix"`
}

type Tasking struct {
	PGXLogging          bool          `mapstructure:"pgx_logging"`
	Heartbeat           time.Duration `mapstructure:"heartbeat"`
	WorkerCount         int           `mapstructure:"worker_count"`
	RetryWaitUpperBound time.Duration `mapstructure:"retry_wait_upper_bound"`
	PoolLimit           int           `mapstructure:"pool_limit"`
}

type Database struct {
	Host              string
	Port              int
	User              string
	Password          string
	Name              string
	CACertPath        string        `mapstructure:"ca_cert_path"`
	PoolLimit         int           `mapstructure:"pool_limit"`
	SlowQueryDuration time.Duration `mapstructure:"slow_query_duration"`
}

type Logging struct {
	Level        string
	MetricsLevel string `mapstructure:"metrics_level"`
	DBLevel      string `mapstructure:"db_level"`
	Console      bool
	Color        bool `mapstructure:"color"`
}

type Certs struct {
	CertPath          string `mapstructure:"cert_path"`
	CdnCertPair       *tls.Certificate
	CdnCertPairString *string
}

type Cloudwatch struct {
	Region  string
	Key     string
	Secret  string
	Session string
	Group   string
	Stream  string
}

type Redis struct {
	Host       string
	Port       int
	Username   string
	Password   string
	DB         int
	Expiration Expiration `mapstructure:"expiration"`
}

type Expiration struct {
	Rbac              time.Duration `mapstructure:"rbac"`
	SubscriptionCheck time.Duration `mapstructure:"subscription_check"`
	Roadmap           time.Duration `mapstructure:"roadmap"`
	Terms             time.Duration `mapstructure:"terms"` // Values <= 0 disable only terms caching.
}

type Sentry struct {
	Dsn string
}

// https://stackoverflow.com/questions/54844546/how-to-unmarshal-golang-viper-snake-case-values
type Options struct {
	PagedRpmInsertsLimit      int `mapstructure:"paged_rpm_inserts_limit"`
	IntrospectApiTimeLimitSec int `mapstructure:"introspect_api_time_limit_sec"`
	// If true, introspection and snapshotting always runs for nightly job invocation, regardless of how soon they happened previously.  Used for testing.
	AlwaysRunCronTasks     bool   `mapstructure:"always_run_cron_tasks"`
	EnableNotifications    bool   `mapstructure:"enable_notifications"`
	NotificationsTopic     string `mapstructure:"notifications_topic"`
	LightwellBridgeTopic   string `mapstructure:"lightwell_bridge_topic"`
	TemplateEventTopic     string `mapstructure:"template_event_topic"`
	RepositoryImportFilter string `mapstructure:"repository_import_filter"` // Used by qe to control which repos are imported
	// url (https://servername) to access the api, used to reference gpg keys
	// Supports partial hostnames (i.e. http://.server.example.com).
	// If this is encountered (and clowder is used), it will prepend the envName from clowder
	ExternalURL                   string   `mapstructure:"external_url"`
	SnapshotRetainDaysLimit       int      `mapstructure:"snapshot_retain_days_limit"`
	FeatureFilter                 []string `mapstructure:"feature_filter"` // Used to control which repos are imported based on feature name
	EntitleAll                    bool     `mapstructure:"entitle_all"`    // Used in ephemeral to allow access to all layered repos
	InternalUser                  string   `mapstructure:"internal_user"`
	PartnerRepoListProjectFilter  []string `mapstructure:"partner_repo_list_project_filter"` // Filters foreign partner repos that have a COPR project ID. An empty list allows all projects.
	LoadLightwellDemo             bool     `mapstructure:"load_lightwell_demo"`
	SeedLightwell                 bool     `mapstructure:"seed_lightwell"`
	SeedLightwellCoverageReports  bool     `mapstructure:"seed_lightwell_coverage_reports"`
	LightwellPackageImportForceAt string   `mapstructure:"lightwell_package_import_force_at"`
	LightwellIgnoreRepos          []string `mapstructure:"lightwell_ignore_repos"` // Lightwell repository names (as defined in the seed allowlist) to hide from the list API and skip during repository import.
	// LightwellPromoteByJiraState, when true, promotes a validation-stage vulnerability to the
	// Lightwell Network stage based solely on its Jira state, without the publication package check.
	// Intended for local development where Pulp is unreachable but Jira is. Do not enable in deployment.
	LightwellPromoteByJiraState bool `mapstructure:"lightwell_promote_by_jira_state"`
}

type Metrics struct {
	// Defines the path to the metrics server that the app should be configured to
	// listen on for metric traffic.
	Path string `mapstructure:"path"`

	// Defines the metrics port that the app should be configured to listen on for
	// metric traffic.
	Port int `mapstructure:"port"`

	// How often (in seconds) to run queries to collect some metrics
	CollectionFrequency int `mapstructure:"collection_frequency"`
}

const (
	DefaultPagedRpmInsertsLimit      = 500
	DefaultIntrospectApiTimeLimitSec = 30
)

var featureFilter = [...]string{"RHEL-OS-x86_64"}

var LoadedConfig Configuration

func Get() *Configuration {
	if !LoadedConfig.Loaded {
		Load()
	}
	return &LoadedConfig
}

func RedisUrl() string {
	return fmt.Sprintf("%s:%d", Get().Clients.Redis.Host, Get().Clients.Redis.Port)
}

func readConfigFile(v *viper.Viper) {
	v.SetConfigName("config.yaml")
	v.SetConfigType("yaml")
	v.AddConfigPath("./configs/")
	v.AddConfigPath("../../configs/")
	v.AddConfigPath("../../../configs")

	if path, ok := os.LookupEnv("CONFIG_PATH"); ok {
		v.AddConfigPath(path)
	}
	err := v.ReadInConfig()
	if err != nil {
		log.Logger.Warn().Msgf("config.yaml file not loaded: %s", err.Error())
	}
}

func setDefaults(v *viper.Viper) {
	v.SetDefault("Loaded", true)
	// In viper you have to set defaults, otherwise loading from ENV doesn't work
	//   without a config file present
	v.SetDefault("features.tang_to_zest_rpm_search.enabled", false)
	v.SetDefault("database.host", "")
	v.SetDefault("database.port", "")
	v.SetDefault("database.user", "")
	v.SetDefault("database.password", "")
	v.SetDefault("database.name", "")
	v.SetDefault("database.pool_limit", 20)
	v.SetDefault("database.slow_query_duration", 200*time.Millisecond)
	v.SetDefault("certs.cert_path", "")
	v.SetDefault("options.paged_rpm_inserts_limit", DefaultPagedRpmInsertsLimit)
	v.SetDefault("options.introspect_api_time_limit_sec", DefaultIntrospectApiTimeLimitSec)
	v.SetDefault("options.always_run_cron_tasks", false)
	v.SetDefault("options.enable_notifications", false)
	v.SetDefault("options.notifications_topic", "platform.notifications.ingress")
	v.SetDefault("options.lightwell_bridge_topic", "platform.lightwell.advisory-created")
	v.SetDefault("options.template_event_topic", "platform.content-sources.template")
	v.SetDefault("options.repository_import_filter", "")
	v.SetDefault("options.feature_filter", featureFilter)
	v.SetDefault("options.external_url", "http://pulp.content:8000")
	v.SetDefault("options.snapshot_retain_days_limit", 365)
	v.SetDefault("options.internal_user", "")
	v.SetDefault("options.load_lightwell_demo", true)
	v.SetDefault("options.seed_lightwell", false)
	v.SetDefault("options.seed_lightwell_coverage_reports", false)
	v.SetDefault("options.lightwell_package_import_force_at", "")
	v.SetDefault("options.lightwell_ignore_repos", []string{})
	v.SetDefault("options.lightwell_promote_by_jira_state", false)
	v.SetDefault("options.partner_repo_list_project_filter", []string{})
	v.SetDefault("logging.level", "info")
	v.SetDefault("logging.metrics_level", "error")
	v.SetDefault("logging.db_level", "")
	v.SetDefault("logging.console", true)
	v.SetDefault("logging.color", false)
	v.SetDefault("metrics.path", "/metrics")
	v.SetDefault("metrics.port", 9000)
	v.SetDefault("metrics.collection_frequency", 60)
	v.SetDefault("clients.jira.url", "")
	v.SetDefault("clients.jira.user", "")
	v.SetDefault("clients.jira.token", "")
	v.SetDefault("clients.rbac_enabled", true)
	v.SetDefault("clients.rbac_base_url", "http://rbac-service:8000/api/rbac/v1")
	v.SetDefault("clients.rbac_timeout", 30)
	v.SetDefault("clients.rbac_authenticated", false)
	v.SetDefault("clients.rbac_ca_cert_path", "")
	v.SetDefault("clients.kessel.server", "")
	v.SetDefault("clients.kessel.auth.enabled", false)
	v.SetDefault("clients.kessel.auth.client_id", "")
	v.SetDefault("clients.kessel.auth.client_secret", "")
	v.SetDefault("clients.kessel.auth.oidc_issuer", "")
	v.SetDefault("clients.kessel.auth.grpc_insecure", false)
	v.SetDefault("clients.kessel.timeout", 30*time.Second)

	v.SetDefault("clients.candlepin.server", "")
	v.SetDefault("clients.candlepin.username", "")
	v.SetDefault("clients.candlepin.password", "")
	v.SetDefault("clients.candlepin.client_cert", "")
	v.SetDefault("clients.candlepin.client_key", "")
	v.SetDefault("clients.candlepin.ca_cert", "")
	v.SetDefault("clients.candlepin.devel_org", false)
	v.SetDefault("clients.candlepin.override_exposed", "")

	v.SetDefault("clients.lightwell.username", "")
	v.SetDefault("clients.lightwell.password", "")
	v.SetDefault("clients.lightwell.unknown_length_download_max_bytes", int64(1<<30))
	v.SetDefault("clients.lightwell.download_body_idle_timeout", 60*time.Second)

	v.SetDefault("clients.pulp.server", "")
	v.SetDefault("clients.pulp.download_policy", "immediate")
	v.SetDefault("clients.pulp.username", "")
	v.SetDefault("clients.pulp.password", "")
	v.SetDefault("clients.pulp.guard_subject_dn", "default-content-sources-dn") // Use a default, so we always create one
	v.SetDefault("clients.pulp.image_builder_username", "")
	v.SetDefault("clients.pulp.custom_repo_content_guards", false)
	v.SetDefault("clients.pulp.database.host", "")
	v.SetDefault("clients.pulp.database.port", 0)
	v.SetDefault("clients.pulp.database.user", "")
	v.SetDefault("clients.pulp.database.password", "")
	v.SetDefault("clients.pulp.database.name", "")
	v.SetDefault("clients.pulp.client_cert", "")
	v.SetDefault("clients.pulp.client_key", "")
	v.SetDefault("clients.pulp.ca_cert", "")
	v.SetDefault("clients.pulp.client_cert_path", "")
	v.SetDefault("clients.pulp.client_key_path", "")
	v.SetDefault("clients.pulp.ca_cert_path", "")
	v.SetDefault("clients.pulp.content_origin", "http://pulp.content:8081/")
	v.SetDefault("clients.pulp.lightwell_content_origin", "")
	v.SetDefault("clients.pulp.content_path_prefix", "/api/pulp-content/")
	v.SetDefault("clients.pulp.proxy", "")
	v.SetDefault("clients.pulp.copr_domain", "cs-partner")
	v.SetDefault("clients.pulp.copr_org_id", "-5")

	v.SetDefault("sentry.dsn", "")

	v.SetDefault("cloudwatch.region", "")
	v.SetDefault("cloudwatch.group", "")
	v.SetDefault("cloudwatch.stream", DefaultLogwatchStream())
	v.SetDefault("cloudwatch.session", "")
	v.SetDefault("cloudwatch.secret", "")
	v.SetDefault("cloudwatch.key", "")

	v.SetDefault("clients.redis.host", "")
	v.SetDefault("clients.redis.port", "")
	v.SetDefault("clients.redis.username", "")
	v.SetDefault("clients.redis.password", "")
	v.SetDefault("clients.redis.db", 0)
	v.SetDefault("clients.redis.expiration.rbac", 1*time.Minute)
	v.SetDefault("clients.redis.expiration.subscription_check", 1*time.Hour)
	v.SetDefault("clients.redis.expiration.roadmap", 24*time.Hour)
	v.SetDefault("clients.redis.expiration.terms", 24*time.Hour)

	v.SetDefault("clients.feature_service.server", "")
	v.SetDefault("clients.feature_service.client_cert", "")
	v.SetDefault("clients.feature_service.client_key", "")
	v.SetDefault("clients.feature_service.ca_cert", "")
	v.SetDefault("clients.feature_service.client_cert_path", "")
	v.SetDefault("clients.feature_service.client_key_path", "")
	v.SetDefault("clients.feature_service.ca_cert_path", "")

	v.SetDefault("clients.terms_service.server", "")
	v.SetDefault("clients.terms_service.site", "")
	v.SetDefault("clients.terms_service.event_feature_map", "")
	v.SetDefault("clients.terms_service.cache_version", "1")
	v.SetDefault("clients.terms_service.client_cert", "")
	v.SetDefault("clients.terms_service.client_key", "")
	v.SetDefault("clients.terms_service.ca_cert", "")
	v.SetDefault("clients.terms_service.client_cert_path", "")
	v.SetDefault("clients.terms_service.client_key_path", "")
	v.SetDefault("clients.terms_service.ca_cert_path", "")

	v.SetDefault("clients.roadmap.server", "")
	v.SetDefault("clients.roadmap.username", "")
	v.SetDefault("clients.roadmap.password", "")
	v.SetDefault("clients.roadmap.proxy", "")

	v.SetDefault("clients.pulp_log_parser.cloudwatch.region", "")
	v.SetDefault("clients.pulp_log_parser.cloudwatch.key", "")
	v.SetDefault("clients.pulp_log_parser.cloudwatch.secret", "")
	v.SetDefault("clients.pulp_log_parser.cloudwatch.group", "")

	v.SetDefault("clients.pulp_log_parser.s3.name", "")
	v.SetDefault("clients.pulp_log_parser.s3.access_key", "")
	v.SetDefault("clients.pulp_log_parser.s3.secret_key", "")
	v.SetDefault("clients.pulp_log_parser.s3.region", "")
	v.SetDefault("clients.pulp_log_parser.s3.file_prefix", "")

	v.SetDefault("clients.lightwell.s3.coverage_uploads.url", "")
	v.SetDefault("clients.lightwell.s3.coverage_uploads.name", "")
	v.SetDefault("clients.lightwell.s3.coverage_uploads.access_key", "")
	v.SetDefault("clients.lightwell.s3.coverage_uploads.secret_key", "")
	v.SetDefault("clients.lightwell.s3.coverage_uploads.region", "")
	v.SetDefault("clients.lightwell.s3.coverage_uploads.file_prefix", "")

	v.SetDefault("clients.lightwell.s3.clearinghouse_uploads.url", "")
	v.SetDefault("clients.lightwell.s3.clearinghouse_uploads.name", "")
	v.SetDefault("clients.lightwell.s3.clearinghouse_uploads.access_key", "")
	v.SetDefault("clients.lightwell.s3.clearinghouse_uploads.secret_key", "")
	v.SetDefault("clients.lightwell.s3.clearinghouse_uploads.region", "")
	v.SetDefault("clients.lightwell.s3.clearinghouse_uploads.file_prefix", "")
	v.SetDefault("clients.lightwell.cid_org_id", "")
	v.SetDefault("clients.lightwell.cid_user_mapping", "")

	v.SetDefault("tasking.heartbeat", 1*time.Minute)
	v.SetDefault("tasking.worker_count", 3)
	v.SetDefault("tasking.pgx_logging", true)
	v.SetDefault("tasking.retry_wait_upper_bound", time.Hour*12)
	v.SetDefault("tasking.pool_limit", 20)

	v.SetDefault("features.snapshots.enabled", false)
	v.SetDefault("features.snapshots.accounts", nil)
	v.SetDefault("features.snapshots.organizations", nil)
	v.SetDefault("features.snapshots.users", nil)
	v.SetDefault("features.admin_tasks.enabled", false)
	v.SetDefault("features.admin_tasks.accounts", nil)
	v.SetDefault("features.admin_tasks.organizations", nil)
	v.SetDefault("features.admin_tasks.users", nil)
	v.SetDefault("features.extended_release_repos.enabled", false)
	v.SetDefault("features.kessel.enabled", false)
	v.SetDefault("features.kessel.accounts", nil)
	v.SetDefault("features.kessel.organizations", nil)
	v.SetDefault("features.kessel.users", nil)
	v.SetDefault("features.lightwell.enabled", false)
	v.SetDefault("features.lightwell_notifications.enabled", false)
	v.SetDefault("features.partner_repositories.enabled", false)
	v.SetDefault("features.partner_repositories.accounts", nil)
	v.SetDefault("features.partner_repositories.organizations", nil)
	v.SetDefault("features.partner_repositories.users", nil)
	v.SetDefault("features.admin_partner_repositories.enabled", false)
	v.SetDefault("features.admin_partner_repositories.accounts", nil)
	v.SetDefault("features.admin_partner_repositories.organizations", nil)
	v.SetDefault("features.admin_partner_repositories.users", nil)
	v.SetDefault("features.partner_repositories_view.enabled", false)
	v.SetDefault("features.partner_repositories_view.accounts", nil)
	v.SetDefault("features.partner_repositories_view.organizations", nil)
	v.SetDefault("features.partner_repositories_view.users", nil)
	v.SetDefault("features.admin_notifications.enabled", false)
	v.SetDefault("features.admin_notifications.accounts", nil)
	v.SetDefault("features.admin_notifications.organizations", nil)
	v.SetDefault("features.admin_notifications.users", nil)
	v.SetDefault("features.admin_lens_demand_signals.enabled", false)
	v.SetDefault("features.admin_lens_demand_signals.accounts", nil)
	v.SetDefault("features.admin_lens_demand_signals.organizations", nil)
	v.SetDefault("features.admin_lens_demand_signals.users", nil)
	v.SetDefault("features.lightwell_lens.enabled", false)
	v.SetDefault("features.lightwell_lens.accounts", nil)
	v.SetDefault("features.lightwell_lens.organizations", nil)
	v.SetDefault("features.lightwell_lens.users", nil)
	v.SetDefault("features.lightwell_lens_coverage_tracking.enabled", false)
	v.SetDefault("features.lightwell_lens_coverage_tracking.accounts", nil)
	v.SetDefault("features.lightwell_lens_coverage_tracking.organizations", nil)
	v.SetDefault("features.lightwell_lens_coverage_tracking.users", nil)
	v.SetDefault("features.lightwell_store_uploads.enabled", false)
	v.SetDefault("features.lightwell_store_uploads.accounts", nil)
	v.SetDefault("features.lightwell_store_uploads.organizations", nil)
	v.SetDefault("features.lightwell_store_uploads.users", nil)
	v.SetDefault("features.lightwell_terms.enabled", false)
	v.SetDefault("features.lightwell_terms.accounts", nil)
	v.SetDefault("features.lightwell_terms.organizations", nil)
	v.SetDefault("features.lightwell_terms.users", nil)
	v.SetDefault("features.lightwell_rbac.enabled", false)
	v.SetDefault("features.lightwell_rbac.accounts", nil)
	v.SetDefault("features.lightwell_rbac.organizations", nil)
	v.SetDefault("features.lightwell_rbac.users", nil)
	v.SetDefault("features.admin_jfrog_upload.enabled", false)
	v.SetDefault("features.admin_jfrog_upload.accounts", nil)
	v.SetDefault("features.admin_jfrog_upload.organizations", nil)
	v.SetDefault("features.admin_jfrog_upload.users", nil)
	v.SetDefault("features.admin_sonatype_upload.enabled", false)
	v.SetDefault("features.admin_sonatype_upload.accounts", nil)
	v.SetDefault("features.admin_sonatype_upload.organizations", nil)
	v.SetDefault("features.admin_sonatype_upload.users", nil)
	v.SetDefault("features.lightwell_lens_internal_entitled_features", nil)

	v.SetDefault("mocks.kessel.user_read_write", []string{"write-user"})
	v.SetDefault("mocks.kessel.user_read", []string{"read-user"})
	v.SetDefault("mocks.kessel.user_no_permissions", []string{"user-no-perms"})

	v.SetDefault("jfrog_bridge.enabled", false)
	v.SetDefault("jfrog_bridge.catalog_url", "https://jfscatalogpartners.jfrog.io")
	v.SetDefault("jfrog_bridge.catalog_repo", "redhat-partner-maven-lightwell")
	v.SetDefault("jfrog_bridge.catalog_token", "")
	v.SetDefault("jfrog_bridge.registry_url", "https://packages.redhat.com/lightwell/java/remediated")
	v.SetDefault("jfrog_bridge.registry_osv_url", "https://packages.redhat.com/lightwell/osv/java/remediated")
	v.SetDefault("jfrog_bridge.registry_vex_url", "https://packages.redhat.com/lightwell/vex/java/remediated")
	v.SetDefault("jfrog_bridge.consumer_group_id", "content-sources-jfrog-bridge")
	v.SetDefault("jfrog_bridge.max_retries", 3)
	v.SetDefault("jfrog_bridge.request_timeout", 60)

	v.SetDefault("sonatype_bridge.enabled", false)
	v.SetDefault("sonatype_bridge.s3.url", "")
	v.SetDefault("sonatype_bridge.s3.name", "")
	v.SetDefault("sonatype_bridge.s3.region", "")
	v.SetDefault("sonatype_bridge.s3.access_key", "")
	v.SetDefault("sonatype_bridge.s3.secret_key", "")
	v.SetDefault("sonatype_bridge.use_path_style", false)
	v.SetDefault("sonatype_bridge.registry_url", "https://packages.redhat.com/lightwell/java/remediated")
	v.SetDefault("sonatype_bridge.registry_osv_url", "https://packages.redhat.com/lightwell/osv/java/remediated")
	v.SetDefault("sonatype_bridge.registry_vex_url", "https://packages.redhat.com/lightwell/vex/java/remediated")
	v.SetDefault("sonatype_bridge.consumer_group_id", "content-sources-sonatype-bridge")
	v.SetDefault("sonatype_bridge.max_retries", 3)
	v.SetDefault("sonatype_bridge.request_timeout", 60)
	v.SetDefault("copr_ingest.enabled", false)
	v.SetDefault("copr_ingest.topic", "copr.build.events")
	v.SetDefault("copr_ingest.consumer_group_id", "content-sources-copr")
	v.SetDefault("copr_ingest.kafka_cluster", "clowder")

	addEventConfigDefaults(v)
	addStorageDefaults(v)
}

func addStorageDefaults(v *viper.Viper) {
	v.SetDefault("clients.pulp.storage_type", "local")
	v.SetDefault("clients.pulp.custom_repo_objects.url", "")
	v.SetDefault("clients.pulp.custom_repo_objects.name", "")
	v.SetDefault("clients.pulp.custom_repo_objects.region", "")
	v.SetDefault("clients.pulp.custom_repo_objects.secret_key", "")
	v.SetDefault("clients.pulp.custom_repo_objects.access_key", "")
}

func Load() {
	var err error
	err = loadPopularRepos()
	if err != nil {
		log.Fatal().Err(err).Msg("Could not load popular repos file")
	}

	v := viper.New()

	readConfigFile(v)
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	setDefaults(v)

	if clowder.IsClowderEnabled() {
		cfg := clowder.LoadedConfig

		v.Set("database.host", cfg.Database.Hostname)
		v.Set("database.port", cfg.Database.Port)
		v.Set("database.user", cfg.Database.Username)
		v.Set("database.password", cfg.Database.Password)
		v.Set("database.name", cfg.Database.Name)

		v.Set("cloudwatch.region", cfg.Logging.Cloudwatch.Region)
		v.Set("cloudwatch.group", cfg.Logging.Cloudwatch.LogGroup)
		v.Set("cloudwatch.secret", cfg.Logging.Cloudwatch.SecretAccessKey)
		v.Set("cloudwatch.key", cfg.Logging.Cloudwatch.AccessKeyId)

		v.Set("clients.redis.host", cfg.InMemoryDb.Hostname)
		v.Set("clients.redis.port", cfg.InMemoryDb.Port)
		v.Set("clients.redis.username", cfg.InMemoryDb.Username)
		v.Set("clients.redis.password", cfg.InMemoryDb.Password)

		if v.GetBool("clients.rbac_enabled") {
			rbacURL, rbacCaPath, rbacAuthenticated, err := ClowderRbacEndpoint()
			if err != nil {
				log.Fatal().Err(err).Msg("Cannot resolve rbac endpoint")
			}
			v.Set("clients.rbac_base_url", rbacURL)
			v.Set("clients.rbac_ca_cert_path", rbacCaPath)
			v.Set("clients.rbac_authenticated", rbacAuthenticated)
		}

		if clowder.LoadedConfig != nil {
			v.Set("options.external_url", GetClowderExternalURL(cfg, v.GetString("options.external_url")))

			path, err := clowder.LoadedConfig.RdsCa()
			if err == nil {
				v.Set("database.ca_cert_path", path)
				v.Set("clients.pulp.database.ca_cert_path", path)
			} else {
				log.Error().Err(err).Msg("Cannot read RDS CA cert")
			}

			bucket, ok := clowder.ObjectBuckets[RepoClowderBucketName]
			if !ok {
				log.Logger.Error().Msgf("Expected S3 Bucket named %v but not found", RepoClowderBucketName)
			} else {
				v.Set("clients.pulp.storage_type", "object")
				v.Set("clients.pulp.custom_repo_objects.url", ClowderS3Url(*clowder.LoadedConfig.ObjectStore))
				v.Set("clients.pulp.custom_repo_objects.name", bucket.Name)
				log.Logger.Warn().Msgf("Bucket name: %v", bucket.Name)
				if bucket.Region == nil || *bucket.Region == "" {
					// Minio doesn't use regions, but pulp requires a region name, its generally ignored
					v.Set("clients.pulp.custom_repo_objects.region", "DummyRegion")
				} else {
					v.Set("clients.pulp.custom_repo_objects.region", bucket.Region)
				}
				if bucket.SecretKey == nil || *bucket.SecretKey == "" {
					log.Error().Msg("Object store secret Key is empty or nil!")
				} else {
					v.Set("clients.pulp.custom_repo_objects.secret_key", *bucket.SecretKey)
				}
				if bucket.AccessKey == nil || *bucket.AccessKey == "" {
					log.Error().Msg("Object store Access Key is empty or nil!")
				} else {
					v.Set("clients.pulp.custom_repo_objects.access_key", bucket.AccessKey)
				}
			}

			lightwellBucket, ok := clowder.ObjectBuckets[LightwellCoverageUploadsBucketName]
			if !ok {
				log.Logger.Error().Msgf("Expected S3 Bucket named %v but not found", LightwellCoverageUploadsBucketName)
			} else {
				v.Set("clients.lightwell.s3.coverage_uploads.url", ClowderS3Url(*clowder.LoadedConfig.ObjectStore))
				v.Set("clients.lightwell.s3.coverage_uploads.name", lightwellBucket.Name)
				log.Logger.Warn().Msgf("Bucket name: %v", lightwellBucket.Name)
				if lightwellBucket.Region == nil || *lightwellBucket.Region == "" {
					v.Set("clients.lightwell.s3.coverage_uploads.region", "DummyRegion")
				} else {
					v.Set("clients.lightwell.s3.coverage_uploads.region", lightwellBucket.Region)
				}
				if lightwellBucket.SecretKey == nil || *lightwellBucket.SecretKey == "" {
					log.Error().Msg("Object store secret Key is empty or nil!")
				} else {
					v.Set("clients.lightwell.s3.coverage_uploads.secret_key", *lightwellBucket.SecretKey)
				}
				if lightwellBucket.AccessKey == nil || *lightwellBucket.AccessKey == "" {
					log.Error().Msg("Object store Access Key is empty or nil!")
				} else {
					v.Set("clients.lightwell.s3.coverage_uploads.access_key", lightwellBucket.AccessKey)
				}
			}

			clearinghouseBucket, ok := clowder.ObjectBuckets[LightwellClearinghouseUploadsBucketName]
			if !ok {
				log.Logger.Error().Msgf("Expected S3 Bucket named %v but not found", LightwellClearinghouseUploadsBucketName)
			} else {
				v.Set("clients.lightwell.s3.clearinghouse_uploads.url", ClowderS3Url(*clowder.LoadedConfig.ObjectStore))
				v.Set("clients.lightwell.s3.clearinghouse_uploads.name", clearinghouseBucket.Name)
				log.Logger.Warn().Msgf("Bucket name: %v", clearinghouseBucket.Name)
				if clearinghouseBucket.Region == nil || *clearinghouseBucket.Region == "" {
					v.Set("clients.lightwell.s3.clearinghouse_uploads.region", "DummyRegion")
				} else {
					v.Set("clients.lightwell.s3.clearinghouse_uploads.region", clearinghouseBucket.Region)
				}
				if clearinghouseBucket.SecretKey == nil || *clearinghouseBucket.SecretKey == "" {
					log.Error().Msg("Object store secret Key is empty or nil!")
				} else {
					v.Set("clients.lightwell.s3.clearinghouse_uploads.secret_key", *clearinghouseBucket.SecretKey)
				}
				if clearinghouseBucket.AccessKey == nil || *clearinghouseBucket.AccessKey == "" {
					log.Error().Msg("Object store Access Key is empty or nil!")
				} else {
					v.Set("clients.lightwell.s3.clearinghouse_uploads.access_key", clearinghouseBucket.AccessKey)
				}
			}
		}

		// Read configuration for instrumentation
		v.Set("metrics.path", cfg.MetricsPath)
		v.Set("metrics.port", cfg.MetricsPort)
	}

	err = v.Unmarshal(&LoadedConfig)
	if err != nil {
		panic(err)
	}
	cert, certString, err := ConfigureCertificate()
	if err != nil {
		log.Fatal().Err(err).Msg("Could not read or parse cdn certificate.")
	}
	LoadedConfig.Certs.CdnCertPairString = certString
	LoadedConfig.Certs.CdnCertPair = cert
	LoadedConfig.Clients.Lightwell.ClearinghouseMapping = ParseClearinghouseMappings(
		LoadedConfig.Clients.Lightwell.CIDOrgID,
		LoadedConfig.Clients.Lightwell.CIDUserMapping,
	)

	if LoadedConfig.Clients.Redis.Host == "" {
		log.Warn().Msg("Caching is disabled.")
	}
	if LoadedConfig.Clients.Pulp.Server == "" && LoadedConfig.Features.Snapshots.Enabled {
		log.Warn().Msg("Snapshots feature is turned on, but Pulp isn't configured, disabling snapshots.")
		LoadedConfig.Features.Snapshots.Enabled = false
	}
}

func ClowderS3Url(c clowder.ObjectStoreConfig) string {
	host := c.Hostname
	port := c.Port

	url, err := url.Parse(host)
	if err != nil {
		log.Error().Err(err).Msgf("Cannot parse object store hostname as url %v", host)
		return ""
	}

	var proto string
	if c.Tls {
		proto = "https"
	} else {
		proto = "http"
	}
	url.Scheme = proto

	return fmt.Sprintf("%v:%v", url.String(), port)
}

// This is for passing the certificate and key directly, not the file path.
const RhCertEnv = "RH_CDN_CERT_PAIR"

// ConfigureCertificate loads in a cert keypair from either, an
// environment variable if specified, or a file path (see configs/config.yaml.example)
// If no certificate is specified, we return no error
// however if a certificate is specified but cannot be loaded
// an error is returned.
func ConfigureCertificate() (*tls.Certificate, *string, error) {
	var (
		err       error
		certBytes []byte
	)

	if certString := os.Getenv(RhCertEnv); certString != "" {
		certBytes = []byte(certString)
	} else if Get().Certs.CertPath != "" {
		certBytes, err = os.ReadFile(Get().Certs.CertPath)
		if err != nil {
			return nil, nil, err
		}
	} else {
		log.Warn().Msg("No Red Hat CDN cert pair configured.")
		return nil, nil, nil
	}
	cert, err := tls.X509KeyPair(certBytes, certBytes)
	if err != nil {
		return nil, nil, err
	}
	certString := string(certBytes)

	return &cert, &certString, nil
}

func CDNCertDaysTillExpiration() (int, error) {
	if Get().Certs.CdnCertPair == nil {
		return 0, nil
	}
	return DaysTillExpiration(Get().Certs.CdnCertPair)
}

// DaysTillExpiration Finds the number of days until the specified certificate expired
// tls.Certificate allows for multiple certs to be combined, so this takes the expiration date
// that is coming the soonest
func DaysTillExpiration(certs *tls.Certificate) (int, error) {
	expires := time.Time{}.UTC()
	found := false
	if certs == nil {
		return 0, nil
	}
	for _, tlsCert := range certs.Certificate {
		fonCert, err := x509.ParseCertificate(tlsCert)
		if err != nil {
			continue
		}
		if !found || fonCert.NotAfter.Before(expires) {
			expires = fonCert.NotAfter
			found = true
		}
	}
	if !found {
		return 0, nil
	}
	diff := time.Until(expires)
	return int(diff.Hours() / 24), nil
}

func ProgramString() string {
	return strings.Join(os.Args, " ")
}

func PulpConfigured() bool {
	return Get().Clients.Pulp.Server != ""
}

func CandlepinConfigured() bool {
	return Get().Clients.Candlepin.Server != ""
}

func FeatureServiceConfigured() bool {
	return Get().Clients.FeatureService.Server != ""
}

func TermsServiceConfigured() bool {
	return Get().Clients.TermsService.Server != ""
}

func RoadmapConfigured() bool {
	return Get().Clients.Roadmap.Server != ""
}

func KesselConfigured() bool { return Get().Clients.Kessel.Server != "" }

func CustomHTTPErrorHandler(err error, c echo.Context) {
	var code int
	var message ce.ErrorResponse

	if c.Response().Committed {
		c.Logger().Error(err)
		return
	}

	if errResp, ok := err.(ce.ErrorResponse); ok {
		code = ce.GetGeneralResponseCode(errResp)
		message = errResp
	} else if he, ok := err.(*echo.HTTPError); ok {
		errResp := ce.NewErrorResponseFromEchoError(he)
		code = errResp.Errors[0].Status
		message = errResp
	} else {
		code = http.StatusInternalServerError
		message = ce.NewErrorResponse(code, "", http.StatusText(http.StatusInternalServerError))
	}

	// Send response
	if c.Request().Method == http.MethodHead {
		err = c.NoContent(code)
	} else {
		err = c.JSON(code, message)
	}
	if err != nil {
		log.Error().Msg(err.Error())
	}
}

// ClowderRbacEndpoint resolves the rbac base url, CA path and auth mode from the Clowder v2 dependency endpoint
func ClowderRbacEndpoint() (baseURL string, caPath string, authenticated bool, err error) {
	ep, ok := clowder.GetV2DependencyEndpoint("rbac", "service")
	if !ok || ep.Uri == "" {
		return "", "", false, fmt.Errorf("clowder v2 dependency endpoint rbac.service not found, is rbac listed in the ClowdApp dependencies?")
	}
	if ep.CaCertificate != nil {
		caPath = *ep.CaCertificate
	}
	return strings.TrimRight(ep.Uri, "/") + "/api/rbac/v1", caPath, ep.Authenticated, nil
}

func GetClowderExternalURL(clowdConfig *clowder.AppConfig, existingUrl string) string {
	u, err := url.Parse(existingUrl)
	if err != nil {
		log.Error().Err(err).Msg("Could not parse options.external_url as a valid url")
		return existingUrl
	} else if strings.HasPrefix(u.Host, ".") && clowdConfig.Metadata.EnvName != nil {
		u.Host = *clowdConfig.Metadata.EnvName + u.Host
		return u.String()
	}
	return existingUrl
}

func FeatureAccessible(ctx context.Context, feature Feature) bool {
	if !feature.Enabled {
		return false
	}
	if feature.Accounts == nil && feature.Users == nil && feature.Organizations == nil {
		return true
	}
	identity := identity.GetIdentity(ctx)
	if feature.Accounts != nil && slices.Contains(*feature.Accounts, identity.Identity.AccountNumber) {
		return true
	}
	if feature.Organizations != nil && slices.Contains(*feature.Organizations, identity.Identity.OrgID) {
		return true
	}
	if feature.Users != nil && ((identity.Identity.User != nil && slices.Contains(*feature.Users, identity.Identity.User.Username)) ||
		(identity.Identity.ServiceAccount != nil && slices.Contains(*feature.Users, identity.Identity.ServiceAccount.Username))) {
		return true
	}
	return false
}

func parseEventFeatureMap(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return make(map[string]string)
	}

	// Handle JSON object format (e.g. from app-interface deployment config)
	if strings.HasPrefix(raw, "{") {
		parsed := make(map[string]string)
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			return parsed
		}
		log.Warn().Str("raw", raw).Msg("event_feature_map looks like JSON but failed to parse, falling back to key:value format")
	}

	// Simple key:value,key:value format
	eventFeatures := make(map[string]string)
	for _, pair := range strings.Split(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		event, feature, ok := strings.Cut(pair, ":")
		event = strings.TrimSpace(event)
		feature = strings.TrimSpace(feature)
		if !ok || event == "" || feature == "" {
			continue
		}
		eventFeatures[event] = feature
	}
	return eventFeatures
}
