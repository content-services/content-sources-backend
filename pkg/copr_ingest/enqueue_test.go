package copr_ingest

import (
	"context"
	"errors"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/tasks/queue"
	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"
)

type EnqueueSuite struct {
	suite.Suite
}

func TestEnqueueSuite(t *testing.T) {
	suite.Run(t, new(EnqueueSuite))
}

func expectedTask(requestID string, payload ...payloads.CreatePartnerSnapshotPayload) queue.Task {
	p := expectedPayload()
	if len(payload) > 0 {
		p = payload[0]
	}
	return queue.Task{
		Typename:  config.CreatePartnerSnapshotTask,
		Payload:   p,
		OrgId:     config.Get().Clients.Pulp.CoprOrgID,
		RequestID: requestID,
	}
}

func (s *EnqueueSuite) TestEnqueueRetriesAndSucceeds() {
	h, taskClient := newTestHandler(s.T())
	transientErr := errors.New("db unavailable")
	taskClient.EXPECT().Enqueue(expectedTask(testEventID)).Return(uuid.Nil, transientErr).Times(maxEnqueueAttempts - 1)
	taskClient.EXPECT().Enqueue(expectedTask(testEventID)).Return(uuid.New(), nil).Once()

	err := h.enqueue(context.Background(), testEventID, expectedPayload())
	s.NoError(err)
}

func (s *EnqueueSuite) TestEnqueueExhaustsRetries() {
	h, taskClient := newTestHandler(s.T())
	enqueueErr := errors.New("db unavailable")
	taskClient.EXPECT().Enqueue(expectedTask(testEventID)).Return(uuid.Nil, enqueueErr).Times(maxEnqueueAttempts)

	err := h.enqueue(context.Background(), testEventID, expectedPayload())
	s.ErrorIs(err, enqueueErr)
	s.ErrorContains(err, "enqueue snapshot task after 3 attempts")
}
