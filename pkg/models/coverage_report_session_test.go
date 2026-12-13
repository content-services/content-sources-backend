package models

import (
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type CoverageReportSessionSuite struct {
	*ModelsSuite
}

func TestCoverageReportSessionSuite(t *testing.T) {
	m := ModelsSuite{}
	s := CoverageReportSessionSuite{&m}
	suite.Run(t, &s)
}

func (s *CoverageReportSessionSuite) TestCoverageReportSessionCreate() {
	session := CoverageReportSession{
		OrgID:       "12345",
		CreatedBy:   utils.Ptr("uploader"),
		DisplayName: "my-manifest.json",
	}
	require.NoError(s.T(), s.tx.Create(&session).Error)

	var readSession CoverageReportSession
	require.NoError(s.T(), s.tx.Where("uuid = ?", session.UUID).First(&readSession).Error)
	assert.NotEmpty(s.T(), readSession.UUID)
	assert.Equal(s.T(), session.UUID, readSession.UUID)
	assert.Equal(s.T(), "12345", readSession.OrgID)
	require.NotNil(s.T(), readSession.CreatedBy)
	assert.Equal(s.T(), "uploader", *readSession.CreatedBy)
	assert.Equal(s.T(), "my-manifest.json", readSession.DisplayName)
	assert.Equal(s.T(), api.TrackingDisabled, readSession.TrackingStatus)
	assert.Nil(s.T(), readSession.LastReportUUID)
	assert.False(s.T(), readSession.CreatedAt.IsZero())
	assert.False(s.T(), readSession.UpdatedAt.IsZero())
}

func (s *CoverageReportSessionSuite) TestCoverageReportSessionDefaultDisplayName() {
	session := CoverageReportSession{OrgID: "12345"}
	require.NoError(s.T(), s.tx.Create(&session).Error)

	var readSession CoverageReportSession
	require.NoError(s.T(), s.tx.Where("uuid = ?", session.UUID).First(&readSession).Error)
	assert.Equal(s.T(), DefaultCoverageReportSessionDisplayName, readSession.DisplayName)
}

func (s *CoverageReportSessionSuite) TestCoverageReportSessionValidations() {
	s.tx.SavePoint("testcoveragereportsessionvalidations")
	err := s.tx.Create(&CoverageReportSession{DisplayName: "my-manifest.json"}).Error
	assert.EqualError(s.T(), err, "Org ID cannot be blank.")
	s.tx.RollbackTo("testcoveragereportsessionvalidations")
}
