package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/IBM/sarama/mocks"
	cloudevents "github.com/cloudevents/sdk-go/v2"
	"github.com/cloudevents/sdk-go/v2/protocol"
	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/event"
	"github.com/content-services/content-sources-backend/pkg/external_repos"
	vp "github.com/content-services/content-sources-backend/pkg/external_repos/vulnerability_parser"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// fakeCloudEventsClient is a minimal cloudevents.Client stub that records
// events sent so tests can assert on count and payload content.
type fakeCloudEventsClient struct {
	sent   int
	events []cloudevents.Event
}

func (f *fakeCloudEventsClient) Send(_ context.Context, e cloudevents.Event) protocol.Result {
	f.sent++
	f.events = append(f.events, e)
	return nil
}

func (f *fakeCloudEventsClient) Request(_ context.Context, _ cloudevents.Event) (*cloudevents.Event, protocol.Result) {
	return nil, nil
}

func (f *fakeCloudEventsClient) StartReceiver(_ context.Context, _ any) error {
	return nil
}

func setupFakeBridgeClient(t *testing.T) *fakeCloudEventsClient {
	t.Helper()
	fake := &fakeCloudEventsClient{}
	orig := config.Get().LightwellAdvisoryCreatedClient
	config.Get().LightwellAdvisoryCreatedClient = fake
	t.Cleanup(func() {
		config.Get().LightwellAdvisoryCreatedClient = orig
	})
	return fake
}

func setupMockProducer(t *testing.T, expectedMessages int) *mocks.SyncProducer {
	t.Helper()
	mockProducer := mocks.NewSyncProducer(t, nil)
	for range expectedMessages {
		mockProducer.ExpectSendMessageAndSucceed()
	}
	origProducer := config.Get().NotificationsProducer
	config.Get().NotificationsProducer = &config.NotificationsKafkaProducer{
		Producer: mockProducer,
		Topic:    "test-notifications",
	}
	t.Cleanup(func() {
		config.Get().NotificationsProducer = origProducer
	})
	return mockProducer
}

const testRepoConfigUUID = "test-repo-config-uuid"
const testRepoName = "lightwell/java/remediated"

const testManifest = "RHLW-2026-0000000000000001.json,checksum-aaa,1500\nRHLW-2026-0000000000000002.json,checksum-bbb,2500\n"

const testOSVAdvisory1 = `{
	"id": "ADV-001",
	"details": "First advisory",
	"severity": [{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N"}],
	"references": [{"url": "https://example.com/1", "type": "WEB"}],
	"affected": [{"package": {"name": "com.example:lib-a", "ecosystem": "Maven"}, "ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}, {"fixed": "1.0.1"}]}]}]
}`

const testOSVAdvisory2 = `{
	"id": "ADV-002",
	"details": "Second advisory",
	"affected": [{"package": {"name": "com.example:lib-b", "ecosystem": "Maven"}, "ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}, {"fixed": "2.0.0"}]}]}]
}`

func setupTestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	origOrigin := config.Get().Clients.Pulp.ContentOrigin
	origPrefix := config.Get().Clients.Pulp.ContentPathPrefix
	config.Get().Clients.Pulp.ContentOrigin = server.URL
	config.Get().Clients.Pulp.ContentPathPrefix = ""
	t.Cleanup(func() {
		config.Get().Clients.Pulp.ContentOrigin = origOrigin
		config.Get().Clients.Pulp.ContentPathPrefix = origPrefix
	})

	return server
}

func mockRepoConfigFetch(mockDao *dao.MockDaoRegistry) {
	mockDao.RepositoryConfig.On("InternalOnly_FetchRepoConfigByName",
		mock.Anything,
		config.LightwellOrg,
		testRepoName,
	).Return(api.RepositoryResponse{UUID: testRepoConfigUUID}, nil)
}

// mockFSClient returns a feature service client mock. Entries without a
// feature gate never trigger a lookup, so an unconfigured mock is sufficient
// for the common case.
func mockFSClient(t *testing.T) *feature_service_client.MockFeatureServiceClient {
	return feature_service_client.NewMockFeatureServiceClient(t)
}

func testEntry() external_repos.LightwellAllowlistEntry {
	return external_repos.LightwellAllowlistEntry{
		Name:     testRepoName,
		Type:     "maven",
		BasePath: "java/remediated",
		OsvPath:  "lightwell/osv/java/remediated",
	}
}

func TestProcessOsvForEntry_Success(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()

	// 2 orgs × 1 message each = 2 expected sends
	setupMockProducer(t, 2)

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		return len(advisories) == 2
	})).Return(nil)

	unnotified := []dao.LightwellNotificationData{
		{PackageName: "com.example:lib-a", AdvisoryID: "ADV-001", Severity: "9.8", FixedVersions: []string{"1.0.1"}},
		{PackageName: "com.example:lib-b", AdvisoryID: "ADV-002", Severity: "7.5", FixedVersions: []string{"2.0.0"}},
	}
	mockDao.UserPreference.On("ListDistinctOrgsByPreference", mock.Anything,
		models.UserPreferenceLightwellNotificationEnabled, "true",
	).Return([]string{"org-1", "org-2"}, nil)
	mockDao.LightwellAdvisory.On("ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-1").Return(unnotified, nil)
	mockDao.LightwellAdvisory.On("ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-2").Return(unnotified, nil)
	mockDao.LightwellAdvisory.On("MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-1", unnotified).Return(nil)
	mockDao.LightwellAdvisory.On("MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-2", unnotified).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)

	mockDao.LightwellAdvisory.AssertCalled(t, "SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		if len(advisories) != 2 {
			return false
		}
		return advisories[0].AdvisoryID == "ADV-001" &&
			advisories[0].PackageName == "com.example:lib-a" &&
			len(advisories[0].FixedVersions) == 1 && advisories[0].FixedVersions[0] == "1.0.1" &&
			advisories[0].Checksum == "checksum-aaa" &&
			advisories[1].AdvisoryID == "ADV-002" &&
			advisories[1].Checksum == "checksum-bbb"
	}))

	mockDao.LightwellAdvisory.AssertCalled(t, "ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-1")
	mockDao.LightwellAdvisory.AssertCalled(t, "ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-2")
	mockDao.LightwellAdvisory.AssertCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-1", unnotified)
	mockDao.LightwellAdvisory.AssertCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-2", unnotified)
}

// gatedTestEntry returns an entry with a network feature gate.
func gatedTestEntry() external_repos.LightwellAllowlistEntry {
	e := testEntry()
	e.FeatureName = "lightwell-network"
	return e
}

// setupGatedSyncMocks wires the common mux/server and DAO expectations shared by
// the entitlement-gating tests, returning the mock registry and the test server.
func setupGatedSyncMocks(t *testing.T, orgs []string, unnotified []dao.LightwellNotificationData) (*dao.MockDaoRegistry, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})
	server := setupTestServer(t, mux)

	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.Anything).Return(nil)
	mockDao.UserPreference.On("ListDistinctOrgsByPreference", mock.Anything,
		models.UserPreferenceLightwellNotificationEnabled, "true",
	).Return(orgs, nil)
	return mockDao, server
}

func TestProcessOsvForEntry_SkipsUnentitledOrg(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()

	// Only the entitled org should produce a notification send.
	setupMockProducer(t, 1)

	unnotified := []dao.LightwellNotificationData{
		{PackageName: "com.example:lib-a", AdvisoryID: "ADV-001", Severity: "9.8", FixedVersions: []string{"1.0.1"}},
	}
	mockDao, server := setupGatedSyncMocks(t, []string{"org-entitled", "org-unentitled"}, unnotified)
	mockDao.LightwellAdvisory.On("ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-entitled").Return(unnotified, nil)
	mockDao.LightwellAdvisory.On("MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-entitled", unnotified).Return(nil)

	fsClient := mockFSClient(t)
	fsClient.On("GetEntitledFeatures", mock.Anything, "org-entitled").Return([]string{"lightwell-network"}, nil)
	fsClient.On("GetEntitledFeatures", mock.Anything, "org-unentitled").Return([]string{"some-other-feature"}, nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), fsClient, server.Client(), config.LightwellOrg, gatedTestEntry(), false)
	assert.NoError(t, err)

	// Unentitled org must not be queried for advisories or marked notified.
	mockDao.LightwellAdvisory.AssertNotCalled(t, "ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-unentitled")
	mockDao.LightwellAdvisory.AssertNotCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-unentitled", mock.Anything)
	mockDao.LightwellAdvisory.AssertCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-entitled", unnotified)
}

func TestProcessOsvForEntry_SkipsOrgOnEntitlementLookupError(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()

	// No sends expected: the only org fails its entitlement lookup (fail-closed).
	setupMockProducer(t, 0)

	unnotified := []dao.LightwellNotificationData{
		{PackageName: "com.example:lib-a", AdvisoryID: "ADV-001", Severity: "9.8", FixedVersions: []string{"1.0.1"}},
	}
	mockDao, server := setupGatedSyncMocks(t, []string{"org-err"}, unnotified)

	fsClient := mockFSClient(t)
	fsClient.On("GetEntitledFeatures", mock.Anything, "org-err").Return([]string(nil), fmt.Errorf("feature service unavailable"))

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), fsClient, server.Client(), config.LightwellOrg, gatedTestEntry(), false)
	assert.NoError(t, err)

	// Advisories stay unnotified so they can be retried next sync.
	mockDao.LightwellAdvisory.AssertNotCalled(t, "ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-err")
	mockDao.LightwellAdvisory.AssertNotCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-err", mock.Anything)
}

func TestProcessOsvForEntry_BridgeSendsOnlyUnnotified(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()

	fakeClient := setupFakeBridgeClient(t)

	const testSHA = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})
	mux.HandleFunc("/java/remediated/com/example/lib-a/1.0.1/lib-a-1.0.1.jar.sha256", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testSHA)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.Anything).Return(nil)

	bridgeUnnotified := []dao.LightwellNotificationData{
		{PackageName: "com.example:lib-a", AdvisoryID: "ADV-001", Severity: "9.8", FixedVersions: []string{"1.0.1"}},
	}
	mockDao.LightwellAdvisory.On("ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, bridgeNotificationOrgID).Return(bridgeUnnotified, nil)
	mockDao.LightwellAdvisory.On("MarkAsNotified", mock.Anything, testRepoConfigUUID, bridgeNotificationOrgID, bridgeUnnotified).Return(nil)

	mockDao.UserPreference.On("ListDistinctOrgsByPreference", mock.Anything,
		models.UserPreferenceLightwellNotificationEnabled, "true",
	).Return([]string{}, nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)

	assert.Equal(t, 1, fakeClient.sent, "bridge event should be sent exactly once")
	mockDao.LightwellAdvisory.AssertCalled(t, "ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, bridgeNotificationOrgID)
	mockDao.LightwellAdvisory.AssertCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, bridgeNotificationOrgID, bridgeUnnotified)

	// Verify the sent CloudEvents payload contains artifact checksums.
	require.Len(t, fakeClient.events, 1)
	var notifications []event.NotificationEvent
	err = json.Unmarshal(fakeClient.events[0].Data(), &notifications)
	require.NoError(t, err)
	require.NotEmpty(t, notifications)

	raw, _ := json.Marshal(notifications[0].Payload)
	var payload event.LightwellPackagePayload
	require.NoError(t, json.Unmarshal(raw, &payload))
	require.NotEmpty(t, payload.Releases)
	assert.Equal(t, testSHA, payload.Releases[0].ArtifactChecksums["lib-a-1.0.1.jar"])
}

func TestProcessOsvForEntry_BridgeSkippedWhenAllNotified(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()

	fakeClient := setupFakeBridgeClient(t)

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.Anything).Return(nil)

	// Everything already sent to the bridge: no new events, nothing to mark.
	mockDao.LightwellAdvisory.On("ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, bridgeNotificationOrgID).Return([]dao.LightwellNotificationData{}, nil)

	mockDao.UserPreference.On("ListDistinctOrgsByPreference", mock.Anything,
		models.UserPreferenceLightwellNotificationEnabled, "true",
	).Return([]string{}, nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)

	assert.Equal(t, 0, fakeClient.sent, "no bridge event should be sent when nothing is unnotified")
	mockDao.LightwellAdvisory.AssertNotCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, bridgeNotificationOrgID, mock.Anything)
}

func TestProcessOsvForEntry_SkipsNotificationsWhenFeatureDisabled(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = false

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		return len(advisories) == 2
	})).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)

	mockDao.LightwellAdvisory.AssertNotCalled(t, "ListUnnotifiedAdvisories", mock.Anything, mock.Anything, mock.Anything)
	mockDao.UserPreference.AssertNotCalled(t, "ListDistinctOrgsByPreference", mock.Anything, mock.Anything, mock.Anything)
}

func TestProcessOsvForEntry_PersistsOSVMetadata(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = false

	const richOSV = `{
		"schema_version": "1.6.8",
		"id": "x_RHLW-CVE-2015-6748-1.7.2",
		"published": "2026-09-17T18:39:42Z",
		"modified": "2026-09-17T18:39:42Z",
		"summary": "Improper Neutralization of Input During Web Page Generation in Jsoup",
		"details": "Cross-site scripting (XSS) vulnerability in jsoup before 1.8.3.",
		"aliases": ["GHSA-48rh-qgjr-xfj6", "CVE-2015-6748"],
		"affected": [{
			"package": {"ecosystem": "Maven", "name": "org.jsoup:jsoup"},
			"versions": ["1.7.2"],
			"ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}, {"fixed": "1.7.2.rhlw-00001"}]}]
		}],
		"database_specific": {"lightwell": {"source": "pnc-build", "backport_base_version": "1.7.2"}}
	}`

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "RHLW-2026-02416b185203289c.json,checksum-jsoup,1500\n")
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-02416b185203289c.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, richOSV)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		if len(advisories) != 1 {
			return false
		}
		a := advisories[0]
		return a.AdvisoryID == "x_RHLW-CVE-2015-6748-1.7.2" &&
			a.PackageName == "org.jsoup:jsoup" &&
			a.PackageVersion == "1.7.2" &&
			a.Source == "" &&
			a.SchemaVersion == "1.6.8" &&
			a.Summary == "Improper Neutralization of Input During Web Page Generation in Jsoup" &&
			len(a.Aliases) == 2 && a.Aliases[1] == "CVE-2015-6748" &&
			a.Published != nil && a.Modified != nil
	})).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)
}

func TestProcessOsvForEntry_UpdatesWhenChecksumChanges(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = false

	const updatedOSV = `{
		"schema_version": "1.7.0",
		"id": "ADV-001",
		"summary": "Updated summary",
		"details": "Updated details",
		"affected": [{
			"package": {"name": "com.example:lib-a", "ecosystem": "Maven"},
			"versions": ["1.0.1"],
			"ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}, {"fixed": "1.0.2"}]}]
		}]
	}`

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "RHLW-2026-0000000000000001.json,checksum-zzz,1600\n")
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, updatedOSV)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	existing := dao.LightwellAdvisoryInput{
		AdvisoryID:    "ADV-001",
		PackageName:   "com.example:lib-a",
		Checksum:      "checksum-aaa",
		Details:       "Original details",
		Summary:       "Original summary",
		FixedVersions: []string{"1.0.1"},
	}
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{existing}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		if len(advisories) != 1 {
			return false
		}
		a := advisories[0]
		return a.AdvisoryID == "ADV-001" &&
			a.Checksum == "checksum-zzz" &&
			a.Details == "Updated details" &&
			a.Summary == "Updated summary" &&
			a.PackageVersion == "1.0.1" &&
			a.SchemaVersion == "1.7.0" &&
			len(a.FixedVersions) == 1 && a.FixedVersions[0] == "1.0.2"
	})).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)
}

func TestProcessOsvForEntry_SkipsExistingByChecksum(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = false

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	existingAdvisory := dao.LightwellAdvisoryInput{
		AdvisoryID: "ADV-001",
		Checksum:   "checksum-aaa",
	}
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{existingAdvisory}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		return len(advisories) == 2
	})).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)
}

func TestProcessOsvForEntry_SkipsSyncWhenAllChecksumsMatch(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()

	setupMockProducer(t, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	existing := []dao.LightwellAdvisoryInput{
		{AdvisoryID: "ADV-001", PackageName: "com.example:lib-a", Checksum: "checksum-aaa"},
		{AdvisoryID: "ADV-002", PackageName: "com.example:lib-b", Checksum: "checksum-bbb"},
	}
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return(existing, nil)

	unnotified := []dao.LightwellNotificationData{
		{PackageName: "com.example:lib-a", AdvisoryID: "ADV-001", Severity: "9.8", FixedVersions: []string{"1.0.1"}},
	}
	mockDao.UserPreference.On("ListDistinctOrgsByPreference", mock.Anything,
		models.UserPreferenceLightwellNotificationEnabled, "true",
	).Return([]string{"org-1"}, nil)
	mockDao.LightwellAdvisory.On("ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-1").Return(unnotified, nil)
	mockDao.LightwellAdvisory.On("MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-1", unnotified).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)

	mockDao.LightwellAdvisory.AssertNotCalled(t, "SyncForRepository", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	mockDao.LightwellAdvisory.AssertCalled(t, "ListUnnotifiedAdvisories", mock.Anything, testRepoConfigUUID, "org-1")
	mockDao.LightwellAdvisory.AssertCalled(t, "MarkAsNotified", mock.Anything, testRepoConfigUUID, "org-1", unnotified)
}

func TestProcessOsvForEntry_ForceRefetchesAll(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = false

	advisory1Fetched := false
	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		advisory1Fetched = true
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	existingAdvisory := dao.LightwellAdvisoryInput{
		AdvisoryID: "ADV-001",
		Checksum:   "checksum-aaa",
	}
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{existingAdvisory}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		return len(advisories) == 2
	})).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), true)
	assert.NoError(t, err)
	assert.True(t, advisory1Fetched, "advisory-1.json should be re-fetched when force is true")
}

func TestProcessOsvForEntry_RepoConfigNotFound(t *testing.T) {
	server := setupTestServer(t, http.NewServeMux())
	mockDao := dao.GetMockDaoRegistry(t)

	mockDao.RepositoryConfig.On("InternalOnly_FetchRepoConfigByName", mock.Anything, mock.Anything, mock.Anything).
		Return(api.RepositoryResponse{}, fmt.Errorf("Could not find repository with name %s", testRepoName))

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "error finding repository")
}

func TestProcessOsvForEntry_ManifestFetchError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "error fetching manifest")
}

func TestProcessOsvForEntry_SkipsFailedOSVFetch(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = false

	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)

	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		return len(advisories) == 1 && advisories[0].AdvisoryID == "ADV-002"
	})).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)
}

func TestProcessOsvForEntry_ImportsOnlyRootRHLWFiles(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = false

	const manifest = "legacy/RHLW-2026-0000000000000003.json,checksum-legacy,1800\n" +
		"x_RHLW-CVE-2015-6748-1.7.2.json,checksum-old,900\n" +
		"legacy-not-a-directory.json,checksum-nope,100\n" +
		"RHLW-2026-0000000000000001.json,checksum-aaa,1500\n" +
		"./RHLW-2026-0000000000000002.json,checksum-bbb,2500\n"

	files := map[string]string{
		"/lightwell/osv/java/remediated/PULP_MANIFEST":                          manifest,
		"/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json":        testOSVAdvisory1,
		"/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json":        testOSVAdvisory2,
		"/lightwell/osv/java/remediated/legacy/RHLW-2026-0000000000000003.json": testOSVAdvisory1,
		"/lightwell/osv/java/remediated/x_RHLW-CVE-2015-6748-1.7.2.json":        testOSVAdvisory1,
		"/lightwell/osv/java/remediated/legacy-not-a-directory.json":            testOSVAdvisory1,
	}

	var (
		requested []string
		mu        sync.Mutex
	)
	server := setupTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))

	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		if len(advisories) != 2 {
			return false
		}
		return advisories[0].AdvisoryID == "ADV-001" && advisories[0].Checksum == "checksum-aaa" &&
			advisories[1].AdvisoryID == "ADV-002" && advisories[1].Checksum == "checksum-bbb"
	})).Return(nil)

	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellOrg, testEntry(), false)
	assert.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"/lightwell/osv/java/remediated/PULP_MANIFEST",
		"/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json",
		"/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json",
	}, requested)
}

func TestSelectRootRHLWEntries(t *testing.T) {
	entries := []vp.ManifestEntry{
		{Filename: "advisory-root.json", Checksum: "root", Size: 1},
		{Filename: "x_RHLW-CVE-2015-6748-1.7.2.json", Checksum: "old", Size: 2},
		{Filename: "legacy/RHLW-2026-0000000000000003.json", Checksum: "legacy", Size: 3},
		{Filename: "RHLW-2026-0000000000000001.json", Checksum: "aaa", Size: 4},
		{Filename: "./RHLW-2026-0000000000000002.json", Checksum: "bbb", Size: 5},
		{Filename: "legacy/nested/advisory-4.json", Checksum: "ccc", Size: 6},
		{Filename: "RHLW-2026-0000000000000004.txt", Checksum: "txt", Size: 7},
	}

	selected := selectRootRHLWEntries(entries)

	require.Len(t, selected, 2)
	assert.Equal(t, "RHLW-2026-0000000000000001.json", selected[0].Filename)
	assert.Equal(t, "aaa", selected[0].Checksum)
	assert.Equal(t, int64(4), selected[0].Size)
	assert.Equal(t, "RHLW-2026-0000000000000002.json", selected[1].Filename)
	assert.Equal(t, "bbb", selected[1].Checksum)
}

func TestBuildChecksumRequests(t *testing.T) {
	inputs := []event.LightwellNotificationInput{
		{PackageName: "org.example:lib-a", FixedVersions: []string{"1.0.0", "1.0.1"}},
		{PackageName: "org.example:lib-b", FixedVersions: []string{"1.0.0"}},
		{PackageName: "org.example:lib-a", FixedVersions: []string{"1.0.0"}},
	}

	requests := buildChecksumRequests(inputs)

	assert.Len(t, requests, 3)
	assert.Equal(t, event.ArtifactChecksumRequest{PackageName: "org.example:lib-a", Version: "1.0.0"}, requests[0])
	assert.Equal(t, event.ArtifactChecksumRequest{PackageName: "org.example:lib-a", Version: "1.0.1"}, requests[1])
	assert.Equal(t, event.ArtifactChecksumRequest{PackageName: "org.example:lib-b", Version: "1.0.0"}, requests[2])
}

func TestBuildChecksumRequestsEmpty(t *testing.T) {
	requests := buildChecksumRequests(nil)
	assert.Empty(t, requests)
}

func TestBuildContentBaseURL(t *testing.T) {
	origOrigin := config.Get().Clients.Pulp.ContentOrigin
	origPrefix := config.Get().Clients.Pulp.ContentPathPrefix
	origLW := config.Get().Clients.Pulp.LightwellContentOrigin
	defer func() {
		config.Get().Clients.Pulp.ContentOrigin = origOrigin
		config.Get().Clients.Pulp.ContentPathPrefix = origPrefix
		config.Get().Clients.Pulp.LightwellContentOrigin = origLW
	}()

	config.Get().Clients.Pulp.ContentOrigin = "https://packages.redhat.com"
	config.Get().Clients.Pulp.ContentPathPrefix = "lightwell"
	config.Get().Clients.Pulp.LightwellContentOrigin = ""

	entry := external_repos.LightwellAllowlistEntry{
		Name:     testRepoName,
		BasePath: "java/remediated",
	}

	result, err := buildContentBaseURL(entry)
	require.NoError(t, err)
	assert.Equal(t, "https://packages.redhat.com/lightwell/java/remediated", result)
}

func TestBuildContentBaseURLLightwellOriginOverride(t *testing.T) {
	origOrigin := config.Get().Clients.Pulp.ContentOrigin
	origPrefix := config.Get().Clients.Pulp.ContentPathPrefix
	origLW := config.Get().Clients.Pulp.LightwellContentOrigin
	defer func() {
		config.Get().Clients.Pulp.ContentOrigin = origOrigin
		config.Get().Clients.Pulp.ContentPathPrefix = origPrefix
		config.Get().Clients.Pulp.LightwellContentOrigin = origLW
	}()

	config.Get().Clients.Pulp.ContentOrigin = "https://default.example.com"
	config.Get().Clients.Pulp.ContentPathPrefix = "lightwell"
	config.Get().Clients.Pulp.LightwellContentOrigin = "https://override.example.com"

	entry := external_repos.LightwellAllowlistEntry{
		Name:     testRepoName,
		BasePath: "java/remediated",
	}

	result, err := buildContentBaseURL(entry)
	require.NoError(t, err)
	assert.Equal(t, "https://override.example.com/lightwell/java/remediated", result)
}

func TestProcessOsvForEntry_DemoOrgSyncsWithoutNotifications(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()
	bridge := setupFakeBridgeClient(t)

	const demoRepoName = "lightwell/java/predisclosure-demo"
	const demoOsvPath = "public-lightwell-demo/osv/java/predisclosure"

	mux := http.NewServeMux()
	mux.HandleFunc("/"+demoOsvPath+"/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/"+demoOsvPath+"/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/"+demoOsvPath+"/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})

	server := setupTestServer(t, mux)
	mockDao := dao.GetMockDaoRegistry(t)
	mockDao.RepositoryConfig.On("InternalOnly_FetchRepoConfigByName", mock.Anything, config.LightwellDemoOrg, demoRepoName).
		Return(api.RepositoryResponse{UUID: testRepoConfigUUID}, nil)
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, demoRepoName, mock.MatchedBy(func(advisories []dao.LightwellAdvisoryInput) bool {
		return len(advisories) == 2
	})).Return(nil)

	entry := external_repos.LightwellAllowlistEntry{
		Name:        demoRepoName,
		Type:        "maven",
		BasePath:    "java/predisclosure",
		FeatureName: "lightwell-network-demo",
		OsvPath:     demoOsvPath,
	}
	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellDemoOrg, entry, false)
	require.NoError(t, err)

	mockDao.LightwellAdvisory.AssertCalled(t, "SyncForRepository", mock.Anything, testRepoConfigUUID, demoRepoName, mock.Anything)
	mockDao.UserPreference.AssertNotCalled(t, "ListDistinctOrgsByPreference", mock.Anything, mock.Anything, mock.Anything)
	assert.Equal(t, 0, bridge.sent, "demo advisories must not be published to the bridge")
}

func TestLoadAdvisorySyncGroups_DemoDisabled(t *testing.T) {
	orig := config.Get().Options.LoadLightwellDemo
	config.Get().Options.LoadLightwellDemo = false
	t.Cleanup(func() { config.Get().Options.LoadLightwellDemo = orig })

	groups, err := loadAdvisorySyncGroups()
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, config.LightwellOrg, groups[0].orgID)
	assert.NotEmpty(t, groups[0].entries)
}

func TestLoadAdvisorySyncGroups_DemoEnabled(t *testing.T) {
	orig := config.Get().Options.LoadLightwellDemo
	config.Get().Options.LoadLightwellDemo = true
	t.Cleanup(func() { config.Get().Options.LoadLightwellDemo = orig })

	groups, err := loadAdvisorySyncGroups()
	require.NoError(t, err)
	require.Len(t, groups, 2)
	assert.Equal(t, config.LightwellOrg, groups[0].orgID)
	assert.Equal(t, config.LightwellDemoOrg, groups[1].orgID)

	demoEntries, err := external_repos.LoadLightwellDemoAllowlist()
	require.NoError(t, err)
	assert.Equal(t, demoEntries, groups[1].entries)
}

// TestSyncAdvisoryGroups_DemoFailureDoesNotBlockProduction verifies a failing
// demo entry is reported but does not prevent production entries from syncing.
func TestSyncAdvisoryGroups_DemoFailureDoesNotBlockProduction(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/lightwell/osv/java/remediated/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testManifest)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000001.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory1)
	})
	mux.HandleFunc("/lightwell/osv/java/remediated/RHLW-2026-0000000000000002.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, testOSVAdvisory2)
	})
	server := setupTestServer(t, mux)

	const demoRepoName = "lightwell/java/remediated-demo"
	mockDao := dao.GetMockDaoRegistry(t)
	mockRepoConfigFetch(mockDao)
	mockDao.RepositoryConfig.On("InternalOnly_FetchRepoConfigByName", mock.Anything, config.LightwellDemoOrg, demoRepoName).
		Return(api.RepositoryResponse{}, fmt.Errorf("Could not find repository with name %s", demoRepoName))
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)
	mockDao.LightwellAdvisory.On("SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.Anything).Return(nil)

	groups := []advisorySyncGroup{
		{orgID: config.LightwellDemoOrg, entries: []external_repos.LightwellAllowlistEntry{{
			Name: demoRepoName, Type: "maven", BasePath: "java/remediated", OsvPath: "public-lightwell-demo/osv/java/remediated",
		}}},
		{orgID: config.LightwellOrg, entries: []external_repos.LightwellAllowlistEntry{testEntry()}},
	}

	err := syncAdvisoryGroups(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), groups, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), demoRepoName)
	mockDao.LightwellAdvisory.AssertCalled(t, "SyncForRepository", mock.Anything, testRepoConfigUUID, testRepoName, mock.Anything)
}

// TestSyncAdvisoryGroups_AllowlistManifestURLs runs every OSV-enabled entry in the
// real production and demo allowlists through the sync and asserts the manifest is
// requested from <content_path_prefix>/<pulp domain>/osv/<base_path>/PULP_MANIFEST.
func TestSyncAdvisoryGroups_AllowlistManifestURLs(t *testing.T) {
	var mu sync.Mutex
	var requested []string
	server := setupTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	config.Get().Clients.Pulp.ContentPathPrefix = "/api/pulp-content/"
	origLWOrigin := config.Get().Clients.Pulp.LightwellContentOrigin
	config.Get().Clients.Pulp.LightwellContentOrigin = ""
	t.Cleanup(func() { config.Get().Clients.Pulp.LightwellContentOrigin = origLWOrigin })

	prodEntries, err := external_repos.LoadLightwellAllowlist()
	require.NoError(t, err)
	demoEntries, err := external_repos.LoadLightwellDemoAllowlist()
	require.NoError(t, err)

	var expected []string
	for _, e := range prodEntries {
		if e.OsvPath != "" {
			expected = append(expected, "/api/pulp-content/"+config.LightwellDomainName+"/osv/"+e.BasePath+"/PULP_MANIFEST")
		}
	}
	for _, e := range demoEntries {
		if e.OsvPath != "" {
			expected = append(expected, "/api/pulp-content/"+config.LightwellDemoDomainName+"/osv/"+e.BasePath+"/PULP_MANIFEST")
		}
	}
	require.NotEmpty(t, expected)

	mockDao := dao.GetMockDaoRegistry(t)
	mockDao.RepositoryConfig.On("InternalOnly_FetchRepoConfigByName", mock.Anything, mock.Anything, mock.Anything).
		Return(api.RepositoryResponse{UUID: testRepoConfigUUID}, nil)

	groups := []advisorySyncGroup{
		{orgID: config.LightwellOrg, entries: prodEntries},
		{orgID: config.LightwellDemoOrg, entries: demoEntries},
	}
	// Manifests 404, so every entry errors after its manifest request; only the URLs matter here.
	_ = syncAdvisoryGroups(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), groups, false)

	assert.ElementsMatch(t, expected, requested)
}

// TestProcessOsvForEntry_DemoSkipsBridgeLookup verifies demo repos (which have no
// LightwellEventType) never consult the bridge notification tracking.
func TestProcessOsvForEntry_DemoSkipsBridgeLookup(t *testing.T) {
	config.Get().Features.LightwellNotifications.Enabled = true
	defer func() { config.Get().Features.LightwellNotifications.Enabled = false }()
	setupFakeBridgeClient(t)

	const demoRepoName = "lightwell/java/remediated-demo"
	const demoOsvPath = "public-lightwell-demo/osv/java/remediated"
	mux := http.NewServeMux()
	mux.HandleFunc("/"+demoOsvPath+"/PULP_MANIFEST", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "")
	})
	server := setupTestServer(t, mux)

	mockDao := dao.GetMockDaoRegistry(t)
	mockDao.RepositoryConfig.On("InternalOnly_FetchRepoConfigByName", mock.Anything, config.LightwellDemoOrg, demoRepoName).
		Return(api.RepositoryResponse{UUID: testRepoConfigUUID}, nil)
	mockDao.LightwellAdvisory.On("ListByRepository", mock.Anything, testRepoConfigUUID).Return([]dao.LightwellAdvisoryInput{}, nil)

	entry := external_repos.LightwellAllowlistEntry{Name: demoRepoName, Type: "maven", BasePath: "java/remediated", OsvPath: demoOsvPath}
	err := processOSVForEntry(context.Background(), mockDao.ToDaoRegistry(), mockFSClient(t), server.Client(), config.LightwellDemoOrg, entry, false)
	require.NoError(t, err)

	mockDao.LightwellAdvisory.AssertNotCalled(t, "ListUnnotifiedAdvisories", mock.Anything, mock.Anything, mock.Anything)
	mockDao.LightwellAdvisory.AssertNotCalled(t, "MarkAsNotified", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}
