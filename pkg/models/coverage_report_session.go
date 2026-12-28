package models

import (
	"strings"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const TableNameCoverageReportSessions = "coverage_report_sessions"
const DefaultCoverageReportSessionDisplayName = "untitled analysis"

// CoverageReportSession groups coverage reports for one analysis over time.
// Tracking is optional and belongs to the session, not to an individual report.
type CoverageReportSession struct {
	UUID                               string                     `json:"uuid" gorm:"primary_key;column:uuid"`
	OrgID                              string                     `json:"org_id" gorm:"not null"`
	CreatedBy                          *string                    `json:"created_by,omitempty"`
	DisplayName                        string                     `json:"display_name" gorm:"not null"`
	TrackingStatus                     api.CoverageTrackingStatus `json:"tracking_status" gorm:"type:text;not null;default:disabled"`
	InitialReportUUID                  *string                    `json:"initial_report_uuid" gorm:"type:uuid"`
	LastReportUUID                     *string                    `json:"last_report_uuid,omitempty" gorm:"type:uuid"`
	LastReport                         *CoverageReport            `json:"last_report,omitempty" gorm:"foreignKey:LastReportUUID"`
	LastAnalyzedAt                     *time.Time                 `json:"last_analyzed_at,omitempty"`
	InitialCoveredCount                *int                       `json:"initial_covered_count"`
	NotificationCheckpointCoveredCount *int                       `json:"notification_checkpoint_covered_count,omitempty"`
	CreatedAt                          time.Time                  `json:"created_at" gorm:"not null"`
	UpdatedAt                          time.Time                  `json:"updated_at" gorm:"not null"`
}

func (*CoverageReportSession) TableName() string {
	return TableNameCoverageReportSessions
}

func (s *CoverageReportSession) BeforeCreate(*gorm.DB) error {
	if s.UUID == "" {
		s.UUID = uuid.NewString()
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	if strings.TrimSpace(s.DisplayName) == "" {
		s.DisplayName = DefaultCoverageReportSessionDisplayName
	}
	if s.OrgID == "" {
		return Error{Message: "Org ID cannot be blank.", Validation: true}
	}
	return nil
}
