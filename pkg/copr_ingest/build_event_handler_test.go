package copr_ingest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/IBM/sarama"
	cloudevents "github.com/cloudevents/sdk-go/v2"
	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/tasks/client"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
)

const (
	testChroot       = "rhel-9-x86_64"
	testEventID      = "test-event-001"
	testEventSource  = "urn:content-sources:test"
	testRawRequestID = "copr-build-1001-rhel-9-x86_64"
)

type BuildEventHandlerSuite struct {
	suite.Suite
}

func TestBuildEventHandlerSuite(t *testing.T) {
	suite.Run(t, new(BuildEventHandlerSuite))
}

func validBuildEndData() buildEndData {
	return buildEndData{
		PublicationHref: "/api/pulp/copr/api/v3/publications/rpm/rpm/0002/",
		Chroot:          testChroot,
		Build:           1001,
		Owner:           "@nvidia",
		Copr:            "cuda",
		Status:          new(1),
	}
}

func expectedValidBuildEnd() validBuildEnd {
	return validBuildEnd{
		PublicationHref: "/api/pulp/copr/api/v3/publications/rpm/rpm/0002/",
		Build:           1001,
		Owner:           "@nvidia",
		Copr:            "cuda",
		Chroot:          testChroot,
		Distro:          "rhel",
		Version:         "9",
		Arch:            "x86_64",
	}
}

func expectedPayload() payloads.CreatePartnerSnapshotPayload {
	return payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   "/api/pulp/copr/api/v3/publications/rpm/rpm/0002/",
		RepositoryName:    "@nvidia/cuda for RHEL 9 x86_64",
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "@nvidia/cuda",
		CoprChroot:        testChroot,
		CoprBuildID:       "1001",
	}
}

// newTestHandler builds a handler with no catalog lookup (nil disables catalog-first matching),
// so every build falls back to chroot parsing -- the behavior these tests exercise by default.
func newTestHandler(t *testing.T) (*BuildEventHandler, *client.MockTaskClient) {
	t.Helper()
	taskClient := client.NewMockTaskClient(t)
	h := NewBuildEventHandler(taskClient, nil, nil)
	h.enqueueRetryBackoff = time.Millisecond
	return h, taskClient
}

// newTestHandlerWithCatalog builds a handler with a mock catalog lookup DAO, for tests that
// exercise catalog-first matching.
func newTestHandlerWithCatalog(t *testing.T) (*BuildEventHandler, *client.MockTaskClient, *dao.MockRepositoryConfigDao) {
	t.Helper()
	taskClient := client.NewMockTaskClient(t)
	catalogDao := dao.NewMockRepositoryConfigDao(t)
	h := NewBuildEventHandler(taskClient, nil, catalogDao)
	h.enqueueRetryBackoff = time.Millisecond
	return h, taskClient, catalogDao
}

func (s *BuildEventHandlerSuite) TestParseChroot_Simple() {
	distro, version, arch, err := parseChroot(testChroot)
	s.Require().NoError(err)
	s.Equal("rhel", distro)
	s.Equal("9", version)
	s.Equal("x86_64", arch)
}

func (s *BuildEventHandlerSuite) TestParseChroot_TooFewParts() {
	_, _, _, err := parseChroot("rhel-9")
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, `invalid chroot "rhel-9"`)
}

func (s *BuildEventHandlerSuite) TestParseChroot_EmptyValue() {
	_, _, _, err := parseChroot("")
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, `invalid chroot ""`)
}

func (s *BuildEventHandlerSuite) TestSupportedChroot_RHEL10Aarch64() {
	s.True(supportedChroot("rhel", config.El10, config.AARCH64))
}

func (s *BuildEventHandlerSuite) TestSupportedChroot_UnknownDistro() {
	s.False(supportedChroot("centos-stream", config.El9, config.X8664))
}

func (s *BuildEventHandlerSuite) TestSupportedChroot_WildcardVersion() {
	s.False(supportedChroot("rhel", config.ANY_VERSION, config.X8664))
}

func (s *BuildEventHandlerSuite) TestSupportedChroot_InvalidVersion() {
	s.False(supportedChroot("rhel", "11", config.X8664))
}

func (s *BuildEventHandlerSuite) TestSupportedChroot_WildcardArch() {
	s.False(supportedChroot("rhel", config.El9, config.ANY_ARCH))
}

func (s *BuildEventHandlerSuite) TestSupportedChroot_InvalidArch() {
	s.False(supportedChroot("rhel", config.El9, "i386"))
}

func (s *BuildEventHandlerSuite) TestParseValidBuildEnd_Complete() {
	build, err := parseValidBuildEnd(validBuildEndData())
	s.Require().NoError(err)
	s.Equal(expectedValidBuildEnd(), build)
}

func (s *BuildEventHandlerSuite) TestParseValidBuildEnd_MultipleMissingFields() {
	data := validBuildEndData()
	data.PublicationHref = ""
	data.Build = 0
	data.Copr = ""
	_, err := parseValidBuildEnd(data)
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "invalid build end data: missing publication_href, build, copr")
}

func (s *BuildEventHandlerSuite) TestHandleBuildEnd_MissingStatus() {
	h, _ := newTestHandler(s.T())
	data := validBuildEndData()
	data.Status = nil
	err := h.handleBuildEnd(context.Background(), testEventID, data)
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "invalid build end data: missing status")
}

// TestHandleBuildEnd_CatalogMatch_CustomChroot is the CUDA regression: a custom chroot that
// supportedChroot would reject outright resolves via the catalog instead.
func (s *BuildEventHandlerSuite) TestHandleBuildEnd_CatalogMatch_CustomChroot() {
	h, taskClient, catalogDao := newTestHandlerWithCatalog(s.T())
	data := validBuildEndData()
	data.Chroot = "custom-1-x86_64"

	catalogRepo := api.RepositoryResponse{
		UUID:                 "11111111-1111-1111-1111-111111111111",
		Name:                 "CUDA monorepo for RHEL 9 x86_64",
		DistributionVersions: []string{"9"},
		DistributionArch:     "x86_64",
	}
	catalogDao.EXPECT().
		InternalOnly_FetchRepoConfigByCoprProjectChroot(mock.Anything, config.Get().Clients.Pulp.CoprOrgID, "@nvidia/cuda", "custom-1-x86_64").
		Return(catalogRepo, nil).Once()

	expectedPayload := payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   data.PublicationHref,
		RepositoryName:    catalogRepo.Name,
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "@nvidia/cuda",
		CoprChroot:        "custom-1-x86_64",
		CoprBuildID:       "1001",
	}
	taskClient.EXPECT().Enqueue(expectedTask(testEventID, expectedPayload)).Return(uuid.New(), nil).Once()

	err := h.handleBuildEnd(context.Background(), testEventID, data)
	s.NoError(err)
}

// TestHandleBuildEnd_CatalogMiss_FallsBackToChroot covers a Copr project the catalog does not know
// about: today's chroot-parsing path still applies, unchanged.
func (s *BuildEventHandlerSuite) TestHandleBuildEnd_CatalogMiss_FallsBackToChroot() {
	h, taskClient, catalogDao := newTestHandlerWithCatalog(s.T())
	data := validBuildEndData()

	catalogDao.EXPECT().
		InternalOnly_FetchRepoConfigByCoprProjectChroot(mock.Anything, config.Get().Clients.Pulp.CoprOrgID, "@nvidia/cuda", testChroot).
		Return(api.RepositoryResponse{}, &ce.DaoError{NotFound: true}).Once()
	taskClient.EXPECT().Enqueue(expectedTask(testEventID, expectedPayload())).Return(uuid.New(), nil).Once()

	err := h.handleBuildEnd(context.Background(), testEventID, data)
	s.NoError(err)
}

// TestHandleBuildEnd_CatalogMiss_UnsupportedChrootSkipped preserves today's behavior for a chroot
// the catalog doesn't know and parseChroot doesn't support: skipped, not an error.
func (s *BuildEventHandlerSuite) TestHandleBuildEnd_CatalogMiss_UnsupportedChrootSkipped() {
	h, taskClient, catalogDao := newTestHandlerWithCatalog(s.T())
	data := validBuildEndData()
	data.Chroot = "custom-1-x86_64" // catalog doesn't know it either, so it falls back to chroot parsing and "custom" isn't a supported distro

	catalogDao.EXPECT().
		InternalOnly_FetchRepoConfigByCoprProjectChroot(mock.Anything, config.Get().Clients.Pulp.CoprOrgID, "@nvidia/cuda", "custom-1-x86_64").
		Return(api.RepositoryResponse{}, &ce.DaoError{NotFound: true}).Once()

	err := h.handleBuildEnd(context.Background(), testEventID, data)
	s.NoError(err)
	taskClient.AssertNumberOfCalls(s.T(), "Enqueue", 0)
}

// TestHandleBuildEnd_CatalogLookupError surfaces a non-NotFound catalog lookup failure as an error
// rather than silently falling back -- dropped builds are only acceptable when there is genuinely
// no catalog match, not when the lookup itself failed.
func (s *BuildEventHandlerSuite) TestHandleBuildEnd_CatalogLookupError() {
	h, taskClient, catalogDao := newTestHandlerWithCatalog(s.T())
	data := validBuildEndData()

	catalogDao.EXPECT().
		InternalOnly_FetchRepoConfigByCoprProjectChroot(mock.Anything, config.Get().Clients.Pulp.CoprOrgID, "@nvidia/cuda", testChroot).
		Return(api.RepositoryResponse{}, errors.New("db unavailable")).Once()

	err := h.handleBuildEnd(context.Background(), testEventID, data)
	s.ErrorContains(err, "catalog lookup")
	taskClient.AssertNumberOfCalls(s.T(), "Enqueue", 0)
}

func (s *BuildEventHandlerSuite) TestToSnapshotTaskPayload_MapsAllFields() {
	build := expectedValidBuildEnd()
	payload, err := toSnapshotTaskPayload(build, build.Owner+"/"+build.Copr)
	s.Require().NoError(err)
	s.Equal(expectedPayload(), payload)
}

func (s *BuildEventHandlerSuite) TestToSnapshotTaskPayload_RepositoryNameOneOverLimit() {
	build := expectedValidBuildEnd()
	suffix := " for RHEL 9 x86_64"
	build.Copr = strings.Repeat("a", maxRepositoryNameLength-len(build.Owner+"/")-len(suffix)+1)
	_, err := toSnapshotTaskPayload(build, build.Owner+"/"+build.Copr)
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "longer than 255 characters")
}

func (s *BuildEventHandlerSuite) TestToSnapshotTaskPayloadFromCatalog_MapsAllFields() {
	build := expectedValidBuildEnd()
	build.Chroot = "custom-1-x86_64"
	repo := api.RepositoryResponse{
		UUID:                 "11111111-1111-1111-1111-111111111111",
		Name:                 "CUDA monorepo for RHEL 9 x86_64",
		DistributionVersions: []string{"9"},
		DistributionArch:     "x86_64",
	}
	payload, err := toSnapshotTaskPayloadFromCatalog(build, "@nvidia/cuda", repo)
	s.Require().NoError(err)
	s.Equal(payloads.CreatePartnerSnapshotPayload{
		PublicationHref:   build.PublicationHref,
		RepositoryName:    repo.Name,
		RepositoryVersion: "9",
		RepositoryArch:    "x86_64",
		CoprProjectID:     "@nvidia/cuda",
		CoprChroot:        "custom-1-x86_64",
		CoprBuildID:       "1001",
	}, payload)
}

func (s *BuildEventHandlerSuite) TestToSnapshotTaskPayloadFromCatalog_NoDistributionVersion() {
	build := expectedValidBuildEnd()
	_, err := toSnapshotTaskPayloadFromCatalog(build, "@nvidia/cuda", api.RepositoryResponse{UUID: "repo-uuid"})
	s.ErrorContains(err, "no distribution version")
}

func (s *BuildEventHandlerSuite) TestParseEnvelope_InvalidJSON() {
	_, err := parseEnvelope([]byte(`{"specversion": "1.0",`))
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "cannot decode cloudevent")
}

func (s *BuildEventHandlerSuite) TestParseBuildEndPayload_MissingData() {
	event := cloudevents.NewEvent()
	event.SetID(testEventID)
	event.SetSource(testEventSource)
	event.SetType(BuildEndEventType)

	_, err := parseBuildEndPayload(event)
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "invalid build end data: missing data")
}

func (s *BuildEventHandlerSuite) TestHandleCloudEvent_UnrelatedEventTypeSkipped() {
	h, taskClient := newTestHandler(s.T())
	event := cloudevents.NewEvent()
	event.SetID(testEventID)
	event.SetSource(testEventSource)
	event.SetType("copr.build.start")
	s.Require().NoError(event.SetData(cloudevents.ApplicationJSON, map[string]any{"build": "not-a-number"}))
	value, err := json.Marshal(event)
	s.Require().NoError(err)
	msg := &sarama.ConsumerMessage{Value: value}

	err = h.handleCloudEvent(context.Background(), msg)
	s.NoError(err)
	taskClient.AssertNumberOfCalls(s.T(), "Enqueue", 0)
}

func (s *BuildEventHandlerSuite) TestHandleMessage_CloudEventDispatched() {
	h, taskClient := newTestHandler(s.T())
	taskClient.EXPECT().Enqueue(expectedTask(testEventID)).Return(uuid.New(), nil).Once()
	event := cloudevents.NewEvent()
	event.SetID(testEventID)
	event.SetSource(testEventSource)
	event.SetType(BuildEndEventType)
	s.Require().NoError(event.SetData(cloudevents.ApplicationJSON, validBuildEndData()))
	value, err := json.Marshal(event)
	s.Require().NoError(err)

	err = h.handleMessage(context.Background(), &sarama.ConsumerMessage{Value: value})
	s.NoError(err)
}

func (s *BuildEventHandlerSuite) TestHandleMessage_InvalidJSON() {
	h, _ := newTestHandler(s.T())

	err := h.handleMessage(context.Background(), &sarama.ConsumerMessage{Value: []byte(`{"body": `)})
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "cannot decode message")
}

func (s *BuildEventHandlerSuite) TestHandleMessage_MissingAttributeInvalidCloudEvent() {
	h, _ := newTestHandler(s.T())
	value := []byte(`{"specversion": "1.0", "source": "urn:content-sources:test", "type": "copr.build.end", "data": {"build": 1001}}`)

	err := h.handleMessage(context.Background(), &sarama.ConsumerMessage{Value: value})
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "invalid cloudevent")
}

func rawBuildEndValue(t *testing.T) []byte {
	t.Helper()
	value, err := json.Marshal(validBuildEndData())
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func topicHeader(topic string) []*sarama.RecordHeader {
	return []*sarama.RecordHeader{{Key: []byte("topic"), Value: []byte(topic)}}
}

func (s *BuildEventHandlerSuite) TestHandleMessage_RawDispatched() {
	h, taskClient := newTestHandler(s.T())
	taskClient.EXPECT().Enqueue(expectedTask(testRawRequestID)).Return(uuid.New(), nil).Once()
	msg := &sarama.ConsumerMessage{Value: rawBuildEndValue(s.T()), Headers: topicHeader(BuildEndEventType)}

	err := h.handleMessage(context.Background(), msg)
	s.NoError(err)
}

func (s *BuildEventHandlerSuite) TestHandleMessage_RawUnrelatedTypeSkipped() {
	h, taskClient := newTestHandler(s.T())
	msg := &sarama.ConsumerMessage{Value: []byte(`{"build": "not-a-number"}`), Headers: topicHeader("copr.build.start")}

	err := h.handleMessage(context.Background(), msg)
	s.NoError(err)
	taskClient.AssertNumberOfCalls(s.T(), "Enqueue", 0)
}

func (s *BuildEventHandlerSuite) TestHandleMessage_RawMissingTopicInvalid() {
	h, _ := newTestHandler(s.T())

	err := h.handleMessage(context.Background(), &sarama.ConsumerMessage{Value: rawBuildEndValue(s.T())})
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "invalid raw message: missing topic header")
}

func (s *BuildEventHandlerSuite) TestHandleMessage_RawUndecodableBuildEndInvalid() {
	h, _ := newTestHandler(s.T())
	msg := &sarama.ConsumerMessage{Value: []byte(`{"build": "not-a-number"}`), Headers: topicHeader(BuildEndEventType)}

	err := h.handleMessage(context.Background(), msg)
	s.ErrorIs(err, errInvalidMessage)
	s.ErrorContains(err, "cannot decode build end data")
}
