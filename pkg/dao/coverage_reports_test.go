package dao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/coverage/cve"
	"github.com/content-services/content-sources-backend/pkg/coverage/matcher"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/seeds"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type CoverageReportDaoSuite struct {
	*DaoSuite
}

func TestCoverageReportDaoSuite(t *testing.T) {
	m := DaoSuite{}
	r := CoverageReportDaoSuite{DaoSuite: &m}
	suite.Run(t, &r)
}

func (s *CoverageReportDaoSuite) dao() coverageReportDaoImpl {
	return coverageReportDaoImpl{db: s.tx}
}

func (s *CoverageReportDaoSuite) createReport(orgID string, status string, options ...*models.CoverageReport) models.CoverageReport {
	report := models.CoverageReport{
		OrgID:  orgID,
		Status: status,
	}
	if len(options) > 0 && options[0] != nil {
		o := options[0]
		report.SessionUUID = o.SessionUUID
		if o.CreatedBy != nil {
			report.CreatedBy = o.CreatedBy
		}
		if o.Filename != nil {
			report.Filename = o.Filename
		}
		if !o.CreatedAt.IsZero() {
			report.CreatedAt = o.CreatedAt
		}
	}
	err := s.tx.Create(&report).Error
	require.NoError(s.T(), err)
	return report
}

func (s *CoverageReportDaoSuite) createUpload() models.CoverageUpload {
	upload := models.CoverageUpload{
		StorageKey: "storage/key",
		Sha256:     "testsha",
		SizeBytes:  1024,
	}
	err := s.tx.Create(&upload).Error
	require.NoError(s.T(), err)
	return upload
}

func (s *CoverageReportDaoSuite) createPackage(reportUUID string, name string, version string, ecosystem string, matchStatus string, cveCritical, cveImportant, cveModerate, cveLow int) models.CoverageReportPackage {
	pkg := models.CoverageReportPackage{
		CoverageReportUUID: reportUUID,
		Name:               name,
		Version:            version,
		Ecosystem:          ecosystem,
		MatchStatus:        matchStatus,
		CveCritical:        cveCritical,
		CveImportant:       cveImportant,
		CveModerate:        cveModerate,
		CveLow:             cveLow,
	}
	err := s.tx.Create(&pkg).Error
	require.NoError(s.T(), err)
	return pkg
}

func (s *CoverageReportDaoSuite) TestFetch() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)
	report.Total = utils.Ptr(10)
	report.ExactMatches = utils.Ptr(8)
	report.PartialMatches = utils.Ptr(1)
	report.Unmatched = utils.Ptr(1)
	report.InputFormat = utils.Ptr("CycloneDX")
	report.EcosystemCoverageSummary = &models.EcosystemCoverageSummary{
		{Ecosystem: "Java", Supported: true, Total: 9, ExactMatches: 7, PartialMatches: 1, Unmatched: 1},
		{Ecosystem: "JavaScript", Supported: false, Total: 1, Unmatched: 1},
	}
	require.NoError(s.T(), s.tx.Save(&report).Error)

	resp, err := s.dao().Fetch(context.Background(), orgID, report.UUID, "test-user-1", false)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), report.UUID, resp.UUID)
	assert.Nil(s.T(), resp.Session)
	assert.Equal(s.T(), "completed", resp.Status)
	assert.Equal(s.T(), 10, resp.Total)
	assert.Equal(s.T(), 8, resp.ExactMatches)
	assert.Equal(s.T(), 1, resp.PartialMatches)
	assert.Equal(s.T(), 1, resp.Unmatched)
	assert.Equal(s.T(), "CycloneDX", resp.InputFormat)
	require.Len(s.T(), resp.EcosystemCoverageSummary, 2)
	assert.Equal(s.T(), "Java", resp.EcosystemCoverageSummary[0].Ecosystem)
	assert.True(s.T(), resp.EcosystemCoverageSummary[0].Supported)
	assert.Equal(s.T(), 9, resp.EcosystemCoverageSummary[0].Total)
	assert.Equal(s.T(), 7, resp.EcosystemCoverageSummary[0].ExactMatches)
	assert.Equal(s.T(), 1, resp.EcosystemCoverageSummary[0].PartialMatches)
	assert.Equal(s.T(), 1, resp.EcosystemCoverageSummary[0].Unmatched)
	assert.Equal(s.T(), "JavaScript", resp.EcosystemCoverageSummary[1].Ecosystem)
	assert.False(s.T(), resp.EcosystemCoverageSummary[1].Supported)
	assert.Equal(s.T(), 1, resp.EcosystemCoverageSummary[1].Total)
	assert.Equal(s.T(), 1, resp.EcosystemCoverageSummary[1].Unmatched)
}

func (s *CoverageReportDaoSuite) TestFetchCoveragePercentages() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)
	report.EcosystemCoverageSummary = &models.EcosystemCoverageSummary{
		{Ecosystem: "Java", Supported: true, Total: 7, ExactMatches: 2, PartialMatches: 4, Unmatched: 1},
		{Ecosystem: "JavaScript", Supported: false, Total: 1, Unmatched: 1},
		{Ecosystem: "Python", Supported: true, Total: 0},
	}
	require.NoError(s.T(), s.tx.Save(&report).Error)

	for _, pkg := range []models.CoverageReportPackage{
		{Name: "exact-a", MatchStatus: models.CoverageMatchStatusExact, MatchSegment: models.CoverageMatchSegmentNone},
		{Name: "exact-b", MatchStatus: models.CoverageMatchStatusExact, MatchSegment: models.CoverageMatchSegmentNone},
		{Name: "major", MatchStatus: models.CoverageMatchStatusPartial, MatchSegment: models.CoverageMatchSegmentMajor},
		{Name: "minor", MatchStatus: models.CoverageMatchStatusPartial, MatchSegment: models.CoverageMatchSegmentMinor},
		{Name: "patch", MatchStatus: models.CoverageMatchStatusPartial, MatchSegment: models.CoverageMatchSegmentPatch},
		{Name: "name-only", MatchStatus: models.CoverageMatchStatusPartial, MatchSegment: models.CoverageMatchSegmentNone},
		{Name: "missing", MatchStatus: models.CoverageMatchStatusNone, MatchSegment: models.CoverageMatchSegmentNone},
	} {
		pkg.CoverageReportUUID = report.UUID
		pkg.Ecosystem = "Java"
		pkg.Version = "1.0.0"
		require.NoError(s.T(), s.tx.Create(&pkg).Error)
	}
	s.createPackage(report.UUID, "lodash", "4.17.21", "JavaScript", models.CoverageMatchStatusNone, 0, 0, 0, 0)

	resp, err := s.dao().Fetch(context.Background(), orgID, report.UUID, "test-user-1", false)
	require.NoError(s.T(), err)
	require.Len(s.T(), resp.EcosystemCoveragePercentages, 3)

	require.Len(s.T(), resp.EcosystemCoverageCounts, 3)
	assert.Equal(s.T(), api.EcosystemCoverageCounts{
		Ecosystem: "Java", Exact: 2, Major: 1, Minor: 1, Patch: 1, None: 1, NoCoverage: 1,
	}, resp.EcosystemCoverageCounts[0])
	assert.Equal(s.T(), api.EcosystemCoverageCounts{Ecosystem: "JavaScript", NoCoverage: 1}, resp.EcosystemCoverageCounts[1])
	assert.Equal(s.T(), api.EcosystemCoverageCounts{Ecosystem: "Python"}, resp.EcosystemCoverageCounts[2])

	java := resp.EcosystemCoveragePercentages[0]
	assert.Equal(s.T(), "Java", java.Ecosystem)
	assert.InDelta(s.T(), 28.5, java.Exact, 0.001)
	assert.InDelta(s.T(), 14.3, java.Major, 0.001)
	assert.InDelta(s.T(), 14.3, java.Minor, 0.001)
	assert.InDelta(s.T(), 14.3, java.Patch, 0.001)
	assert.InDelta(s.T(), 14.3, java.None, 0.001)
	assert.InDelta(s.T(), 14.3, java.NoCoverage, 0.001)

	javascript := resp.EcosystemCoveragePercentages[1]
	assert.Equal(s.T(), "JavaScript", javascript.Ecosystem)
	assert.Equal(s.T(), 0.0, javascript.Exact)
	assert.Equal(s.T(), 100.0, javascript.NoCoverage)

	python := resp.EcosystemCoveragePercentages[2]
	assert.Equal(s.T(), "Python", python.Ecosystem)
	assert.Equal(s.T(), api.EcosystemCoveragePercentages{Ecosystem: "Python"}, python)
}

func (s *CoverageReportDaoSuite) TestFetchReportSession() {
	ctx, org, owner := context.Background(), seeds.RandomOrgId(), "owner"
	session := models.CoverageReportSession{OrgID: org, CreatedBy: &owner, DisplayName: "manifest.csv", InitialCoveredCount: utils.Ptr(0), CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
	require.NoError(s.T(), s.tx.Create(&session).Error)

	report := s.createReport(org, config.TaskStatusCompleted, &models.CoverageReport{SessionUUID: &session.UUID, CreatedBy: &owner})
	require.NoError(s.T(), s.tx.Model(&session).Updates(map[string]interface{}{"last_report_uuid": report.UUID, "tracking_status": api.TrackingActive}).Error)

	resp, err := s.dao().Fetch(ctx, org, report.UUID, owner, false)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), resp.Session)
	assert.True(s.T(), session.CreatedAt.Equal(resp.Session.CreatedAt))
	assert.Equal(s.T(), session.UUID, resp.Session.UUID)
	assert.Equal(s.T(), session.DisplayName, resp.Session.DisplayName)
	assert.Equal(s.T(), api.TrackingActive, resp.Session.TrackingStatus)
	assert.Equal(s.T(), utils.Ptr(0), resp.Session.InitialCoveredCount)
}

func (s *CoverageReportDaoSuite) TestFetchNotFound() {
	_, err := s.dao().Fetch(context.Background(), seeds.RandomOrgId(), "00000000-0000-0000-0000-000000000099", "test-user-1", false)
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	ok := errors.As(err, &daoErr)
	require.True(s.T(), ok)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestFetchWrongOrg() {
	report := s.createReport("org-1", config.TaskStatusCompleted)

	_, err := s.dao().Fetch(context.Background(), "org-2", report.UUID, "test-user-1", false)
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	ok := errors.As(err, &daoErr)
	require.True(s.T(), ok)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestListPackages() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)

	s.createPackage(report.UUID, "spring-core", "6.1.5", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	s.createPackage(report.UUID, "idna", "3.7", "Python", models.CoverageMatchStatusPartial, 0, 0, 0, 0)
	s.createPackage(report.UUID, "lodash", "4.17.21", "JavaScript", models.CoverageMatchStatusNone, 0, 0, 0, 0)

	resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0}, api.ListCoverageReportPackagesRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	assert.Equal(s.T(), 3, len(resp.Data))

	byName := map[string]api.CoverageReportPackageResponse{}
	for _, p := range resp.Data {
		byName[p.Name] = p
	}
	assert.True(s.T(), byName["spring-core"].Covered)
	assert.Equal(s.T(), "6.1.5", byName["spring-core"].Version)
	assert.Equal(s.T(), "Java", byName["spring-core"].Ecosystem)
	assert.True(s.T(), byName["idna"].Covered)
	assert.Equal(s.T(), "Python", byName["idna"].Ecosystem)
	assert.False(s.T(), byName["lodash"].Covered)
	assert.Equal(s.T(), "JavaScript", byName["lodash"].Ecosystem)
	assert.Equal(s.T(), models.CoverageMatchStatusExact, byName["spring-core"].MatchStatus)
	assert.Equal(s.T(), models.CoverageMatchStatusPartial, byName["idna"].MatchStatus)
	assert.Equal(s.T(), models.CoverageMatchStatusNone, byName["lodash"].MatchStatus)
	assert.Equal(s.T(), models.CoverageMatchSegmentNone, byName["spring-core"].MatchSegment)
	assert.Empty(s.T(), byName["spring-core"].NearestHigherVersion)
	assert.Empty(s.T(), byName["spring-core"].LightwellVersions)
}

func (s *CoverageReportDaoSuite) TestListPackagesFilterByEcosystem() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)

	s.createPackage(report.UUID, "spring-core", "6.1.5", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	s.createPackage(report.UUID, "lodash", "4.17.21", "JavaScript", models.CoverageMatchStatusNone, 0, 0, 0, 0)

	resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{Ecosystem: "Java"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), "Java", resp.Data[0].Ecosystem)

	resp, total, err = s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{Ecosystem: "Java,JavaScript"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total)
}

func (s *CoverageReportDaoSuite) TestListPackagesFilterBySearch() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)

	s.createPackage(report.UUID, "spring-core", "6.1.5", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	s.createPackage(report.UUID, "lodash", "4.17.21", "JavaScript", models.CoverageMatchStatusNone, 0, 0, 0, 0)

	resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{Search: "spring"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), "spring-core", resp.Data[0].Name)
}

func (s *CoverageReportDaoSuite) TestListPackagesFilterByMatchStatus() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)

	s.createPackage(report.UUID, "spring-core", "6.1.5", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	s.createPackage(report.UUID, "idna", "3.7", "Python", models.CoverageMatchStatusPartial, 0, 0, 0, 0)

	resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{MatchStatus: "exact"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), "spring-core", resp.Data[0].Name)

	resp, total, err = s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{MatchStatus: "partial"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), "idna", resp.Data[0].Name)

	resp, total, err = s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{MatchStatus: "partial,exact"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total)
}

func (s *CoverageReportDaoSuite) TestListPackagesFilterByMatchView() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)

	exact := s.createPackage(report.UUID, "exact-pkg", "1.0.0", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	patch := s.createPackage(report.UUID, "patch-pkg", "1.0.0", "Java", models.CoverageMatchStatusPartial, 0, 0, 0, 0)
	minor := s.createPackage(report.UUID, "minor-pkg", "1.0.0", "Java", models.CoverageMatchStatusPartial, 0, 0, 0, 0)
	major := s.createPackage(report.UUID, "major-pkg", "1.0.0", "Java", models.CoverageMatchStatusPartial, 0, 0, 0, 0)
	nameOnly := s.createPackage(report.UUID, "name-pkg", "1.0.0", "Java", models.CoverageMatchStatusPartial, 0, 0, 0, 0)
	missing := s.createPackage(report.UUID, "missing-pkg", "1.0.0", "Java", models.CoverageMatchStatusNone, 0, 0, 0, 0)

	setSegment := func(pkg models.CoverageReportPackage, segment string) {
		require.NoError(s.T(), s.tx.Model(&pkg).Update("match_segment", segment).Error)
	}
	setSegment(patch, models.CoverageMatchSegmentPatch)
	setSegment(minor, models.CoverageMatchSegmentMinor)
	setSegment(major, models.CoverageMatchSegmentMajor)
	setSegment(nameOnly, models.CoverageMatchSegmentNone)
	setSegment(exact, models.CoverageMatchSegmentNone)
	setSegment(missing, models.CoverageMatchSegmentNone)

	names := func(view string) []string {
		resp, _, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
			api.PaginationData{Limit: 100, Offset: 0},
			api.ListCoverageReportPackagesRequest{MatchView: view})
		require.NoError(s.T(), err)
		out := make([]string, len(resp.Data))
		for i, pkg := range resp.Data {
			out[i] = pkg.Name
		}
		return out
	}

	assert.Equal(s.T(), []string{"exact-pkg"}, names("exact"))
	assert.Equal(s.T(), []string{"patch-pkg"}, names("patch"))
	assert.Equal(s.T(), []string{"minor-pkg"}, names("minor"))
	assert.Equal(s.T(), []string{"major-pkg"}, names("major"))
	assert.ElementsMatch(s.T(), []string{"name-pkg", "missing-pkg"}, names("none"))
	assert.ElementsMatch(s.T(), []string{"exact-pkg", "patch-pkg"}, names("exact,patch"))
}

func (s *CoverageReportDaoSuite) TestListPackagesFilterByCveSeverities() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)

	s.createPackage(report.UUID, "pkg-critical", "1.0.0", "Java", models.CoverageMatchStatusExact, 1, 0, 0, 0)
	s.createPackage(report.UUID, "pkg-low", "1.0.0", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 2)
	s.createPackage(report.UUID, "pkg-none", "1.0.0", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)

	resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{CveSeverities: "critical"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), "pkg-critical", resp.Data[0].Name)

	resp, total, err = s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{CveSeverities: "low"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), "pkg-low", resp.Data[0].Name)

	resp, total, err = s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0},
		api.ListCoverageReportPackagesRequest{CveSeverities: "critical,low"})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total)
}

func (s *CoverageReportDaoSuite) TestListPackagesFilterByNewlyCovered() {
	org := seeds.RandomOrgId()
	createdBy := "test-user-1"
	session := models.CoverageReportSession{OrgID: org, CreatedBy: &createdBy}
	require.NoError(s.T(), s.tx.Create(&session).Error)

	opts := &models.CoverageReport{SessionUUID: &session.UUID, CreatedBy: &createdBy}
	upload := s.createReport(org, config.TaskStatusCompleted, opts)
	current := s.createReport(org, config.TaskStatusCompleted, opts)

	require.NoError(s.T(), s.tx.Model(&session).Update("initial_report_uuid", upload.UUID).Error)

	addPackage := func(reportUUID, name, status, segment string) {
		require.NoError(s.T(), s.tx.Create(&models.CoverageReportPackage{
			CoverageReportUUID: reportUUID, Name: name, Version: "1", Ecosystem: "Python",
			MatchStatus: status, MatchSegment: segment,
		}).Error)
	}
	for _, item := range []struct{ name, before, beforeSegment, now, nowSegment string }{
		{"new-exact", "none", "none", "exact", "none"},
		{"new-partial", "none", "none", "partial", "minor"},
		{"same-major", "partial", "major-lower", "partial", "major"},
		{"unclassified-to-exact", "partial", "none", "exact", "none"},
		{"already-covered", "partial", "patch", "exact", "none"},
		{"different-major", "none", "none", "partial", "major-higher"},
		{"unclassified", "none", "none", "partial", "none"},
		{"still-missing", "none", "none", "none", "none"},
	} {
		addPackage(upload.UUID, item.name, item.before, item.beforeSegment)
		addPackage(current.UUID, item.name, item.now, item.nowSegment)
	}
	s.createPackage(current.UUID, "new-exact", "2", "Python", "exact", 0, 0, 0, 0)

	resp, total, err := s.dao().ListPackages(context.Background(), org, current.UUID, createdBy, false,
		api.PaginationData{Limit: 10}, api.ListCoverageReportPackagesRequest{NewlyCovered: true})
	require.NoError(s.T(), err)
	require.EqualValues(s.T(), 4, total)
	var names []string
	for _, pkg := range resp.Data {
		names = append(names, pkg.Name)
	}
	assert.ElementsMatch(s.T(), []string{"new-exact", "new-partial", "same-major", "unclassified-to-exact"}, names)
}

func (s *CoverageReportDaoSuite) TestListPackagesPagination() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)

	s.createPackage(report.UUID, "aaa", "1.0.0", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	s.createPackage(report.UUID, "bbb", "2.0.0", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	s.createPackage(report.UUID, "ccc", "3.0.0", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)

	resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 2, Offset: 0}, api.ListCoverageReportPackagesRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	assert.Equal(s.T(), 2, len(resp.Data))
	assert.Equal(s.T(), "aaa", resp.Data[0].Name)
	assert.Equal(s.T(), "bbb", resp.Data[1].Name)

	resp, total, err = s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 2, Offset: 2}, api.ListCoverageReportPackagesRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	assert.Equal(s.T(), 1, len(resp.Data))
	assert.Equal(s.T(), "ccc", resp.Data[0].Name)
}

func (s *CoverageReportDaoSuite) TestListPackagesReportNotFound() {
	_, _, err := s.dao().ListPackages(context.Background(), seeds.RandomOrgId(), "00000000-0000-0000-0000-000000000099", "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0}, api.ListCoverageReportPackagesRequest{})
	require.Error(s.T(), err)
	daoErr, ok := err.(*ce.DaoError)
	require.True(s.T(), ok)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestCreate() {
	uploadUUID := uuid.NewString()

	report, err := s.dao().Create(context.Background(),
		CreateCoverageReportParams{
			OrgID:     orgIDTest,
			AccountID: utils.Ptr("account-1"),
			CreatedBy: utils.Ptr("uploader"),
			Filename:  utils.Ptr("my-manifest.json"),
		},
		CreateCoverageUploadParams{
			UUID:       uploadUUID,
			StorageKey: "coverage-uploads/" + uploadUUID,
			Sha256:     "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			SizeBytes:  1024,
		},
	)
	require.NoError(s.T(), err)

	var readReport models.CoverageReport
	err = s.tx.Where("uuid = ?", report.UUID).First(&readReport).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), config.TaskStatusPending, readReport.Status)
	assert.Equal(s.T(), orgIDTest, readReport.OrgID)
	require.NotNil(s.T(), readReport.AccountID)
	assert.Equal(s.T(), "account-1", *readReport.AccountID)
	require.NotNil(s.T(), readReport.SessionUUID)

	var session models.CoverageReportSession
	err = s.tx.First(&session, "uuid = ?", *readReport.SessionUUID).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), orgIDTest, session.OrgID)
	require.NotNil(s.T(), session.CreatedBy)
	assert.Equal(s.T(), "uploader", *session.CreatedBy)
	assert.Equal(s.T(), "my-manifest.json", session.DisplayName)
	assert.Equal(s.T(), api.TrackingDisabled, session.TrackingStatus)
	assert.Nil(s.T(), session.LastReportUUID, "pending reports are not the latest completed report")
	assert.Nil(s.T(), session.LastAnalyzedAt)

	var readUpload models.CoverageUpload
	err = s.tx.Where("uuid = ?", uploadUUID).First(&readUpload).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "coverage-uploads/"+uploadUUID, readUpload.StorageKey)
	assert.Equal(s.T(), "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", readUpload.Sha256)
	assert.Equal(s.T(), int64(1024), readUpload.SizeBytes)
}

func (s *CoverageReportDaoSuite) TestInternalOnlyFetchCoverageUpload() {
	modelUpload := s.createUpload()

	upload, err := s.dao().InternalOnlyFetchCoverageUpload(context.Background(), modelUpload.UUID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), modelUpload.UUID, upload.UUID)
	assert.Equal(s.T(), modelUpload.Sha256, upload.Sha256)
	assert.Equal(s.T(), modelUpload.SizeBytes, upload.SizeBytes)
	assert.Equal(s.T(), modelUpload.StorageKey, upload.StorageKey)
}

func (s *CoverageReportDaoSuite) TestInternalOnlyFetchCoverageUploadNotFound() {
	_, err := s.dao().InternalOnlyFetchCoverageUpload(context.Background(), uuid.NewString())
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	ok := errors.As(err, &daoErr)
	require.True(s.T(), ok)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestFetchAnalysisInput() {
	orgID := seeds.RandomOrgId()
	session := models.CoverageReportSession{OrgID: orgID, DisplayName: "manifest.csv"}
	require.NoError(s.T(), s.tx.Create(&session).Error)
	report := models.CoverageReport{
		OrgID: orgID, SessionUUID: &session.UUID, Status: config.TaskStatusCompleted,
	}
	require.NoError(s.T(), s.tx.Create(&report).Error)
	require.NoError(s.T(), s.tx.Model(&session).Updates(map[string]interface{}{"last_report_uuid": report.UUID, "tracking_status": api.TrackingActive}).Error)
	first := models.CoverageReportPackage{
		CoverageReportUUID: report.UUID, Ecosystem: "Java", Namespace: utils.Ptr("org.example"),
		Name: "lib", Version: "1.0", MatchStatus: models.CoverageMatchStatusPartial,
	}
	second := models.CoverageReportPackage{
		CoverageReportUUID: report.UUID, Ecosystem: "Python", Name: "flask",
		Version: "", MatchStatus: models.CoverageMatchStatusNone,
	}
	require.NoError(s.T(), s.tx.Create(&first).Error)
	require.NoError(s.T(), s.tx.Create(&second).Error)

	input, err := s.dao().InternalOnlyFetchAnalysisInput(context.Background(), session.UUID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), session.UUID, input.Session.UUID)
	assert.Equal(s.T(), report.UUID, input.Report.UUID)
	require.Len(s.T(), input.Packages, 2)
	byName := map[string]models.CoverageReportPackage{}
	for _, pkg := range input.Packages {
		byName[pkg.Name] = pkg
	}
	require.NotNil(s.T(), byName["lib"].Namespace)
	assert.Equal(s.T(), "org.example", *byName["lib"].Namespace)
	assert.Equal(s.T(), "1.0", byName["lib"].Version)
	assert.Equal(s.T(), models.CoverageMatchStatusPartial, byName["lib"].MatchStatus)
	assert.Nil(s.T(), byName["flask"].Namespace)
	assert.Empty(s.T(), byName["flask"].Version)
	assert.Equal(s.T(), models.CoverageMatchStatusNone, byName["flask"].MatchStatus)
}

func (s *CoverageReportDaoSuite) TestFetchAnalysisInputSkipsPendingSession() {
	session := models.CoverageReportSession{OrgID: seeds.RandomOrgId(), TrackingStatus: api.TrackingPending}
	require.NoError(s.T(), s.tx.Create(&session).Error)
	input, err := s.dao().InternalOnlyFetchAnalysisInput(context.Background(), session.UUID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), input.Packages)
}

func (s *CoverageReportDaoSuite) TestFetchAnalysisInputSkipsDisabledSession() {
	session := models.CoverageReportSession{OrgID: seeds.RandomOrgId()}
	require.NoError(s.T(), s.tx.Create(&session).Error)
	input, err := s.dao().InternalOnlyFetchAnalysisInput(context.Background(), session.UUID)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), session.UUID, input.Session.UUID)
	assert.Empty(s.T(), input.Packages)
}

func (s *CoverageReportDaoSuite) TestFetchAnalysisInputRejectsOtherSessionReport() {
	session := models.CoverageReportSession{OrgID: seeds.RandomOrgId()}
	require.NoError(s.T(), s.tx.Create(&session).Error)
	report := s.createReport(session.OrgID, config.TaskStatusCompleted)
	require.NoError(s.T(), s.tx.Model(&session).Updates(map[string]interface{}{"last_report_uuid": report.UUID, "tracking_status": api.TrackingActive}).Error)
	_, err := s.dao().InternalOnlyFetchAnalysisInput(context.Background(), session.UUID)
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	require.ErrorAs(s.T(), err, &daoErr)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestSaveAnalysisResult() {
	orgID := seeds.RandomOrgId()
	session := models.CoverageReportSession{OrgID: orgID}
	require.NoError(s.T(), s.tx.Create(&session).Error)
	previous := models.CoverageReport{OrgID: orgID, SessionUUID: &session.UUID, Status: config.TaskStatusCompleted}
	require.NoError(s.T(), s.tx.Create(&previous).Error)
	require.NoError(s.T(), s.tx.Model(&session).Updates(map[string]interface{}{"last_report_uuid": previous.UUID, "tracking_status": api.TrackingActive}).Error)

	taskID := uuid.NewString()
	params := SaveCoverageAnalysisParams{
		InputFormat: "csv",
		Results: []matcher.MatchResult{{
			Package:     matcher.Package{Ecosystem: "Java", Namespace: "org.example", Name: "lib", Version: "1.0"},
			MatchStatus: matcher.MatchStatusPartial,
		}},
		Summary: matcher.MatchSummary{
			Total: 1, PartialMatches: 1, CatalogSnapshotAt: time.Now().UTC(),
			EcosystemCoverageSummary: []matcher.EcosystemSummary{
				{Ecosystem: "Java", Supported: true, Total: 1, PartialMatches: 1},
			},
		},
	}
	newUUID, err := s.dao().SaveAnalysisResult(context.Background(), session.UUID, previous.UUID, taskID, false, params)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), newUUID)
	require.NoError(s.T(), s.tx.First(&session, "uuid = ?", session.UUID).Error)
	require.NotNil(s.T(), session.LastReportUUID)
	assert.Equal(s.T(), previous.UUID, *session.LastReportUUID)
	assert.NotNil(s.T(), session.LastAnalyzedAt)
	var count int64
	require.NoError(s.T(), s.tx.Model(&models.CoverageReport{}).Where("session_uuid = ?", session.UUID).Count(&count).Error)
	assert.Equal(s.T(), int64(1), count)

	newUUID, err = s.dao().SaveAnalysisResult(context.Background(), session.UUID, previous.UUID, taskID, true, params)
	require.NoError(s.T(), err)
	assert.NotEmpty(s.T(), newUUID)
	require.NoError(s.T(), s.tx.First(&session, "uuid = ?", session.UUID).Error)
	require.NotNil(s.T(), session.LastReportUUID)
	assert.Equal(s.T(), newUUID, *session.LastReportUUID)
	var latest models.CoverageReport
	require.NoError(s.T(), s.tx.First(&latest, "uuid = ?", newUUID).Error)
	assert.Equal(s.T(), config.TaskStatusCompleted, latest.Status)
	assert.Equal(s.T(), &taskID, latest.AnalysisTaskUUID)
	require.NotNil(s.T(), latest.SessionUUID)
	assert.Equal(s.T(), session.UUID, *latest.SessionUUID)
	require.NoError(s.T(), s.tx.Model(&models.CoverageReport{}).Where("session_uuid = ?", session.UUID).Count(&count).Error)
	assert.Equal(s.T(), int64(2), count)
	require.NoError(s.T(), s.tx.Model(&models.CoverageDemandSignal{}).
		Where("coverage_report_uuid = ?", newUUID).Count(&count).Error)
	assert.Zero(s.T(), count, "session re-analysis does not create upload demand signals")

	_, err = s.dao().SaveAnalysisResult(context.Background(), session.UUID, previous.UUID, taskID, true, params)
	require.Error(s.T(), err, "a stale run must not overwrite the newer report")
}

func (s *CoverageReportDaoSuite) TestChangedSessionAnalysisRetainsFailedReport() {
	orgID := seeds.RandomOrgId()
	session := models.CoverageReportSession{OrgID: orgID}
	require.NoError(s.T(), s.tx.Create(&session).Error)
	previous := models.CoverageReport{OrgID: orgID, SessionUUID: &session.UUID, Status: config.TaskStatusCompleted}
	require.NoError(s.T(), s.tx.Create(&previous).Error)
	require.NoError(s.T(), s.tx.Model(&session).Updates(map[string]interface{}{"last_report_uuid": previous.UUID, "tracking_status": api.TrackingActive}).Error)

	taskID := uuid.NewString()
	_, err := s.dao().SaveAnalysisResult(context.Background(), session.UUID, previous.UUID, taskID, true,
		SaveCoverageAnalysisParams{
			Results: []matcher.MatchResult{{
				Package:     matcher.Package{Name: "lib", Version: "1.0"}, // Missing ecosystem fails package validation.
				MatchStatus: matcher.MatchStatusExact,
			}},
			Summary: matcher.MatchSummary{Total: 1, ExactMatches: 1, CatalogSnapshotAt: time.Now().UTC()},
		})
	require.Error(s.T(), err)
	require.NoError(s.T(), s.tx.First(&session, "uuid = ?", session.UUID).Error)
	require.NotNil(s.T(), session.LastReportUUID)
	assert.Equal(s.T(), previous.UUID, *session.LastReportUUID)
	assert.Nil(s.T(), session.LastAnalyzedAt)

	var reports []models.CoverageReport
	require.NoError(s.T(), s.tx.Where("session_uuid = ?", session.UUID).Find(&reports).Error)
	require.Len(s.T(), reports, 2)
	for _, report := range reports {
		if report.UUID == previous.UUID {
			continue
		}
		assert.Equal(s.T(), config.TaskStatusFailed, report.Status)
		assert.Equal(s.T(), &taskID, report.AnalysisTaskUUID)
		require.NotNil(s.T(), report.AnalysisTaskError)
		assert.NotEmpty(s.T(), *report.AnalysisTaskError)
		assert.NotNil(s.T(), report.CompletedAt)
		var count int64
		require.NoError(s.T(), s.tx.Model(&models.CoverageReportPackage{}).
			Where("coverage_report_uuid = ?", report.UUID).Count(&count).Error)
		assert.Zero(s.T(), count)
	}
}

func (s *CoverageReportDaoSuite) TestSetAnalysisTaskUUID() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)
	taskUUID := uuid.NewString()

	err := s.dao().SetAnalysisTaskUUID(context.Background(), report.UUID, taskUUID)
	require.NoError(s.T(), err)

	var readReport models.CoverageReport
	err = s.tx.Where("uuid = ?", report.UUID).First(&readReport).Error
	require.NoError(s.T(), err)
	require.NotNil(s.T(), readReport.AnalysisTaskUUID)
	assert.Equal(s.T(), taskUUID, *readReport.AnalysisTaskUUID)
}

func (s *CoverageReportDaoSuite) TestSetAnalysisTaskUUIDNotFound() {
	err := s.dao().SetAnalysisTaskUUID(context.Background(), uuid.NewString(), uuid.NewString())
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	ok := errors.As(err, &daoErr)
	require.True(s.T(), ok)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestUpdateCoverageReportStatus() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusPending)

	err := s.dao().UpdateCoverageReportStatus(context.Background(), report.UUID, config.TaskStatusRunning, nil)
	require.NoError(s.T(), err)
	var readReport models.CoverageReport
	err = s.tx.Where("uuid = ?", report.UUID).First(&readReport).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), config.TaskStatusRunning, readReport.Status)
	assert.Nil(s.T(), readReport.AnalysisTaskError)
	assert.Nil(s.T(), readReport.CompletedAt)

	errMsg := "analysis failed"
	err = s.dao().UpdateCoverageReportStatus(context.Background(), report.UUID, config.TaskStatusFailed, &errMsg)
	require.NoError(s.T(), err)

	err = s.tx.Where("uuid = ?", report.UUID).First(&readReport).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), config.TaskStatusFailed, readReport.Status)
	require.NotNil(s.T(), readReport.AnalysisTaskError)
	assert.Equal(s.T(), errMsg, *readReport.AnalysisTaskError)
	assert.NotNil(s.T(), readReport.CompletedAt)
}

func (s *CoverageReportDaoSuite) TestUpdateCoverageReportStatusNotFound() {
	err := s.dao().UpdateCoverageReportStatus(context.Background(), uuid.NewString(), config.TaskStatusRunning, nil)
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	ok := errors.As(err, &daoErr)
	require.True(s.T(), ok)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestSaveCoverageAnalysis() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusRunning)
	hash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	snapshotAt := time.Now().UTC().Truncate(time.Microsecond)

	err := s.dao().SaveCoverageAnalysis(context.Background(), report.UUID, SaveCoverageAnalysisParams{
		UploadSHA256:   hash,
		InputFormat:    "csv",
		SkippedEntries: 9,
		Results: []matcher.MatchResult{
			{Package: matcher.Package{Ecosystem: "Java", Name: "spring-core", Version: "6.1.0", Namespace: "org.springframework"}, MatchStatus: matcher.MatchStatusExact},
			{Package: matcher.Package{Ecosystem: "Python", Name: "flask", Version: "2.0.0"}, MatchStatus: matcher.MatchStatusPartial},
			{Package: matcher.Package{Ecosystem: "Python", Name: "custom-lib", Version: "0.1.0"}, MatchStatus: matcher.MatchStatusNone},
			{Package: matcher.Package{Ecosystem: "JavaScript", Name: "express", Version: "4.18.2"}, MatchStatus: matcher.MatchStatusNone},
		},
		Summary: matcher.MatchSummary{
			Total:          4,
			ExactMatches:   1,
			PartialMatches: 1,
			Unmatched:      2,
			EcosystemCoverageSummary: []matcher.EcosystemSummary{
				{Ecosystem: "Java", Supported: true, Total: 1, ExactMatches: 1},
				{Ecosystem: "Python", Supported: true, Total: 2, PartialMatches: 1, Unmatched: 1},
				{Ecosystem: "JavaScript", Supported: false, Total: 1, Unmatched: 1},
			},
			CatalogSnapshotAt: snapshotAt,
		},
	})
	require.NoError(s.T(), err)

	var readReport models.CoverageReport
	err = s.tx.Where("uuid = ?", report.UUID).First(&readReport).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), config.TaskStatusCompleted, readReport.Status)
	require.NotNil(s.T(), readReport.SkippedEntries)
	assert.Equal(s.T(), 9, *readReport.SkippedEntries)
	response := s.dao().modelToResponse(readReport)
	require.NotNil(s.T(), response.SkippedEntries)
	assert.Equal(s.T(), 9, *response.SkippedEntries)
	require.NotNil(s.T(), readReport.InputFormat)
	assert.Equal(s.T(), "csv", *readReport.InputFormat)
	require.NotNil(s.T(), readReport.Total)
	assert.Equal(s.T(), 4, *readReport.Total)
	require.NotNil(s.T(), readReport.ExactMatches)
	assert.Equal(s.T(), 1, *readReport.ExactMatches)
	require.NotNil(s.T(), readReport.PartialMatches)
	assert.Equal(s.T(), 1, *readReport.PartialMatches)
	require.NotNil(s.T(), readReport.Unmatched)
	assert.Equal(s.T(), 2, *readReport.Unmatched)
	assert.NotNil(s.T(), readReport.CompletedAt)
	require.NotNil(s.T(), readReport.CatalogSnapshotAt)
	assert.True(s.T(), snapshotAt.Equal(*readReport.CatalogSnapshotAt))
	require.NotNil(s.T(), readReport.EcosystemCoverageSummary)
	assert.Len(s.T(), *readReport.EcosystemCoverageSummary, 3)
	byEcosystem := map[string]models.EcosystemCoverageSummaryEntry{}
	for _, entry := range *readReport.EcosystemCoverageSummary {
		byEcosystem[entry.Ecosystem] = entry
	}
	assert.True(s.T(), byEcosystem["Java"].Supported)
	assert.True(s.T(), byEcosystem["Python"].Supported)
	assert.False(s.T(), byEcosystem["JavaScript"].Supported)

	var packages []models.CoverageReportPackage
	err = s.tx.Where("coverage_report_uuid = ?", report.UUID).Order("name ASC").Find(&packages).Error
	require.NoError(s.T(), err)
	require.Len(s.T(), packages, 4)
	assert.Equal(s.T(), "custom-lib", packages[0].Name)
	assert.Equal(s.T(), "Python", packages[0].Ecosystem)
	assert.Nil(s.T(), packages[0].Namespace)
	assert.Equal(s.T(), models.CoverageMatchStatusNone, packages[0].MatchStatus)
	assert.Equal(s.T(), "express", packages[1].Name)
	assert.Equal(s.T(), "JavaScript", packages[1].Ecosystem)
	assert.Equal(s.T(), models.CoverageMatchStatusNone, packages[1].MatchStatus)
	assert.Nil(s.T(), packages[1].Namespace)
	assert.Equal(s.T(), "flask", packages[2].Name)
	assert.Equal(s.T(), "Python", packages[2].Ecosystem)
	assert.Equal(s.T(), models.CoverageMatchStatusPartial, packages[2].MatchStatus)
	assert.Nil(s.T(), packages[2].Namespace)
	assert.Equal(s.T(), "spring-core", packages[3].Name)
	assert.Equal(s.T(), "Java", packages[3].Ecosystem)
	require.NotNil(s.T(), packages[3].Namespace)
	assert.Equal(s.T(), "org.springframework", *packages[3].Namespace)
	assert.Equal(s.T(), models.CoverageMatchStatusExact, packages[3].MatchStatus)

	var signals []models.CoverageDemandSignal
	err = s.tx.Where("created_at > ?", snapshotAt).Order("name ASC").Find(&signals).Error
	require.NoError(s.T(), err)
	require.Len(s.T(), signals, 3)
	for _, signal := range signals {
		assert.Equal(s.T(), &report.UUID, signal.CoverageReportUUID)
		assert.Equal(s.T(), &hash, signal.UploadSHA256)
	}
	assert.Equal(s.T(), "custom-lib", signals[0].Name)
	assert.Equal(s.T(), models.CoverageDemandMatchStatusNone, signals[0].MatchStatus)
	assert.Equal(s.T(), models.CoverageDemandSourceProspectDriven, signals[0].Source)
	assert.Equal(s.T(), "express", signals[1].Name)
	assert.Equal(s.T(), models.CoverageDemandMatchStatusNone, signals[1].MatchStatus)
	assert.Equal(s.T(), "flask", signals[2].Name)
	assert.Equal(s.T(), models.CoverageDemandMatchStatusPartial, signals[2].MatchStatus)
}

func (s *CoverageReportDaoSuite) TestSaveCoverageAnalysisPersistsNearestVersion() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusRunning)

	err := s.dao().SaveCoverageAnalysis(context.Background(), report.UUID, SaveCoverageAnalysisParams{
		InputFormat: "csv",
		Results: []matcher.MatchResult{
			{
				Package:              matcher.Package{Ecosystem: "Python", Name: "flask", Version: "1.0.2"},
				MatchStatus:          matcher.MatchStatusPartial,
				LightwellVersions:    []string{"1.0.0", "1.0.9", "1.1.0"},
				NearestHigherVersion: "1.0.9",
				MatchSegment:         matcher.MatchSegmentMinor,
			},
			{
				Package:      matcher.Package{Ecosystem: "Python", Name: "missing", Version: "1.0.0"},
				MatchStatus:  matcher.MatchStatusNone,
				MatchSegment: matcher.MatchSegmentNone,
			},
		},
		Summary: matcher.MatchSummary{
			Total:          2,
			PartialMatches: 1,
			Unmatched:      1,
			EcosystemCoverageSummary: []matcher.EcosystemSummary{
				{Ecosystem: "Python", Supported: true, Total: 2, PartialMatches: 1, Unmatched: 1},
			},
		},
	})
	require.NoError(s.T(), err)

	resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0}, api.ListCoverageReportPackagesRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total)

	byName := map[string]api.CoverageReportPackageResponse{}
	for _, pkg := range resp.Data {
		byName[pkg.Name] = pkg
	}
	assert.Equal(s.T(), []string{"1.0.0", "1.0.9", "1.1.0"}, byName["flask"].LightwellVersions)
	assert.Equal(s.T(), "1.0.9", byName["flask"].NearestHigherVersion)
	assert.Equal(s.T(), matcher.MatchSegmentMinor, byName["flask"].MatchSegment)
	assert.True(s.T(), byName["flask"].Covered)
	assert.Empty(s.T(), byName["missing"].LightwellVersions)
	assert.Empty(s.T(), byName["missing"].NearestHigherVersion)
	assert.Equal(s.T(), matcher.MatchSegmentNone, byName["missing"].MatchSegment)
	assert.False(s.T(), byName["missing"].Covered)
}

func (s *CoverageReportDaoSuite) TestSaveCoverageAnalysisPersistsCVEData() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusRunning)

	err := s.dao().SaveCoverageAnalysis(context.Background(), report.UUID, SaveCoverageAnalysisParams{
		InputFormat: "csv",
		Results: []matcher.MatchResult{
			{Package: matcher.Package{Ecosystem: "Java", Name: "spring-core", Version: "6.1.0", Namespace: "org.springframework"}, MatchStatus: matcher.MatchStatusExact},
			{Package: matcher.Package{Ecosystem: "Python", Name: "flask", Version: "2.0.0"}, MatchStatus: matcher.MatchStatusNone},
		},
		PackageCVEs: []cve.PackageCVE{
			{Count: cve.Count{Critical: 1, Important: 3, Moderate: 6, Low: 20}, Range: &cve.Range{Low: 1.2, High: 9.8}},
			{},
		},
		CveSummary: cve.Count{Critical: 1, Important: 3, Moderate: 6, Low: 20},
		Summary: matcher.MatchSummary{
			Total:             2,
			ExactMatches:      1,
			Unmatched:         1,
			CatalogSnapshotAt: time.Now().UTC(),
		},
	})
	require.NoError(s.T(), err)

	// Report-level cve_summary is surfaced by Fetch.
	resp, err := s.dao().Fetch(context.Background(), orgID, report.UUID, "test-user-1", false)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), api.CveCount{Critical: 1, Important: 3, Moderate: 6, Low: 20}, resp.CveSummary)

	// Per-package cve_count and cve_range are surfaced by ListPackages.
	pkgResp, _, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
		api.PaginationData{Limit: 100, Offset: 0}, api.ListCoverageReportPackagesRequest{})
	require.NoError(s.T(), err)
	byName := map[string]api.CoverageReportPackageResponse{}
	for _, p := range pkgResp.Data {
		byName[p.Name] = p
	}

	spring := byName["org.springframework:spring-core"]
	assert.Equal(s.T(), api.CveCount{Critical: 1, Important: 3, Moderate: 6, Low: 20}, spring.CveCount)
	require.NotNil(s.T(), spring.CveRange)
	assert.Equal(s.T(), float32(1.2), spring.CveRange.Low)
	assert.Equal(s.T(), float32(9.8), spring.CveRange.High)

	flask := byName["flask"]
	assert.Equal(s.T(), api.CveCount{}, flask.CveCount)
	assert.Nil(s.T(), flask.CveRange, "a package with no CVEs should have no cve_range")
}

func (s *CoverageReportDaoSuite) TestInitialAnalysisUpdatesSessionLastReport() {
	uploadUUID := uuid.NewString()
	created, err := s.dao().Create(context.Background(),
		CreateCoverageReportParams{OrgID: orgIDTest, TrackingRequested: true, Filename: utils.Ptr("manifest.csv")},
		CreateCoverageUploadParams{
			UUID: uploadUUID, StorageKey: "coverage-uploads/" + uploadUUID,
			Sha256: "sha256", SizeBytes: 1024,
		},
	)
	require.NoError(s.T(), err)

	var report models.CoverageReport
	err = s.tx.First(&report, "uuid = ?", created.UUID).Error
	require.NoError(s.T(), err)
	require.NotNil(s.T(), report.SessionUUID)

	err = s.dao().SaveCoverageAnalysis(context.Background(), report.UUID, SaveCoverageAnalysisParams{
		InputFormat: "csv",
		Results: []matcher.MatchResult{{
			Package:     matcher.Package{Ecosystem: "Java", Name: "lib", Version: "1.0"},
			MatchStatus: matcher.MatchStatusPartial, MatchSegment: matcher.MatchSegmentMinor,
		}, {
			Package:     matcher.Package{Ecosystem: "Java", Name: "other", Version: "1.0"},
			MatchStatus: matcher.MatchStatusPartial, MatchSegment: matcher.MatchSegmentMajorHigher,
		}},
		Summary: matcher.MatchSummary{Total: 2, PartialMatches: 2, CatalogSnapshotAt: time.Now().UTC()},
	})
	require.NoError(s.T(), err)
	err = s.tx.First(&report, "uuid = ?", report.UUID).Error
	require.NoError(s.T(), err)

	var session models.CoverageReportSession
	err = s.tx.First(&session, "uuid = ?", *report.SessionUUID).Error
	require.NoError(s.T(), err)
	require.NotNil(s.T(), session.LastReportUUID)
	assert.Equal(s.T(), report.UUID, *session.LastReportUUID)
	require.NotNil(s.T(), session.LastAnalyzedAt)
	require.NotNil(s.T(), report.CompletedAt)
	assert.Equal(s.T(), *report.CompletedAt, *session.LastAnalyzedAt)
	assert.Equal(s.T(), utils.Ptr(1), session.InitialCoveredCount)
	assert.Equal(s.T(), utils.Ptr(1), session.NotificationCheckpointCoveredCount)
	assert.Equal(s.T(), &report.UUID, session.InitialReportUUID)

	next := s.createReport(report.OrgID, config.TaskStatusPending, &models.CoverageReport{SessionUUID: report.SessionUUID})
	require.NoError(s.T(), s.dao().SaveCoverageAnalysis(context.Background(), next.UUID, SaveCoverageAnalysisParams{
		Summary: matcher.MatchSummary{Total: 2, ExactMatches: 1, PartialMatches: 1},
	}))
	require.NoError(s.T(), s.tx.First(&session, "uuid = ?", session.UUID).Error)
	assert.Equal(s.T(), utils.Ptr(next.UUID), session.LastReportUUID)
	assert.Equal(s.T(), utils.Ptr(1), session.InitialCoveredCount)
	assert.Equal(s.T(), &report.UUID, session.InitialReportUUID)
}

func (s *CoverageReportDaoSuite) TestSaveCoverageAnalysisUpdatesSessionLastReport() {
	uploadUUID := uuid.NewString()
	created, err := s.dao().Create(context.Background(),
		CreateCoverageReportParams{OrgID: orgIDTest},
		CreateCoverageUploadParams{
			UUID: uploadUUID, StorageKey: "coverage-uploads/" + uploadUUID,
			Sha256: "sha256", SizeBytes: 1024,
		},
	)
	require.NoError(s.T(), err)

	var fallbackReport models.CoverageReport
	require.NoError(s.T(), s.tx.First(&fallbackReport, "uuid = ?", created.UUID).Error)
	require.NotNil(s.T(), fallbackReport.SessionUUID)

	var fallbackSession models.CoverageReportSession
	require.NoError(s.T(), s.tx.First(&fallbackSession, "uuid = ?", *fallbackReport.SessionUUID).Error)
	assert.Equal(s.T(), models.DefaultCoverageReportSessionDisplayName, fallbackSession.DisplayName)

	summary := matcher.MatchSummary{
		Total: 1, ExactMatches: 1, CatalogSnapshotAt: time.Now().UTC(),
		EcosystemCoverageSummary: []matcher.EcosystemSummary{
			{Ecosystem: "Java", Supported: true, Total: 1, ExactMatches: 1},
		},
	}
	require.NoError(s.T(), s.dao().SaveCoverageAnalysis(context.Background(), created.UUID, SaveCoverageAnalysisParams{
		InputFormat: "csv",
		Results: []matcher.MatchResult{{
			Package:     matcher.Package{Ecosystem: "Java", Namespace: "org.example", Name: "lib", Version: "1.0"},
			MatchStatus: matcher.MatchStatusExact,
		}},
		Summary: summary,
	}))

	var original models.CoverageReport
	require.NoError(s.T(), s.tx.First(&original, "uuid = ?", created.UUID).Error)
	require.NotNil(s.T(), original.SessionUUID)

	var session models.CoverageReportSession
	require.NoError(s.T(), s.tx.First(&session, "uuid = ?", *original.SessionUUID).Error)
	require.NotNil(s.T(), session.LastReportUUID)
	assert.Equal(s.T(), created.UUID, *session.LastReportUUID)
	require.NotNil(s.T(), original.CompletedAt)
	require.NotNil(s.T(), session.LastAnalyzedAt)
	assert.Equal(s.T(), *original.CompletedAt, *session.LastAnalyzedAt)

	// A later completed report in the same session becomes the latest report.
	next := models.CoverageReport{
		OrgID: orgIDTest, SessionUUID: original.SessionUUID, Status: config.TaskStatusPending,
	}
	require.NoError(s.T(), s.tx.Create(&next).Error)
	require.NoError(s.T(), s.dao().SaveCoverageAnalysis(context.Background(), next.UUID, SaveCoverageAnalysisParams{
		InputFormat: "csv",
		Results: []matcher.MatchResult{{
			Package:     matcher.Package{Ecosystem: "Java", Namespace: "org.example", Name: "lib", Version: "1.0"},
			MatchStatus: matcher.MatchStatusExact,
		}},
		Summary: summary,
	}))
	require.NoError(s.T(), s.tx.First(&session, "uuid = ?", *original.SessionUUID).Error)
	require.NotNil(s.T(), session.LastReportUUID)
	assert.Equal(s.T(), next.UUID, *session.LastReportUUID)

	var completedNext models.CoverageReport
	require.NoError(s.T(), s.tx.First(&completedNext, "uuid = ?", next.UUID).Error)
	require.NotNil(s.T(), completedNext.CompletedAt)
	require.NotNil(s.T(), session.LastAnalyzedAt)
	assert.Equal(s.T(), *completedNext.CompletedAt, *session.LastAnalyzedAt)
}

func (s *CoverageReportDaoSuite) TestSaveCoverageAnalysisNotFound() {
	err := s.dao().SaveCoverageAnalysis(context.Background(), uuid.NewString(), SaveCoverageAnalysisParams{
		InputFormat: "csv",
		Summary:     matcher.MatchSummary{CatalogSnapshotAt: time.Now().UTC()},
	})
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	ok := errors.As(err, &daoErr)
	require.True(s.T(), ok)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestCoverageReportSkippedEntriesResponse() {
	for _, count := range []*int{nil, utils.Ptr(0), utils.Ptr(9)} {
		response := (coverageReportDaoImpl{}).modelToResponse(models.CoverageReport{SkippedEntries: count})
		payload, err := json.Marshal(response)
		require.NoError(s.T(), err)
		var fields map[string]json.RawMessage
		require.NoError(s.T(), json.Unmarshal(payload, &fields))
		if count == nil {
			assert.NotContains(s.T(), fields, "skipped_entries")
		} else {
			var got int
			require.NoError(s.T(), json.Unmarshal(fields["skipped_entries"], &got))
			assert.Equal(s.T(), *count, got)
		}
	}
}

func (s *CoverageReportDaoSuite) TestListPackagesFullNameOrder() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)
	for _, tc := range []struct {
		id, namespace, name, version string
	}{
		{"00000000-0000-0000-0000-000000000003", "github.com/z", "aaa", "1.0.0"},
		{"00000000-0000-0000-0000-000000000002", "github.com/a/module", "v2", "2.0.0"},
		{"00000000-0000-0000-0000-000000000001", "github.com/a/module", "v2", "1.0.0"},
	} {
		pkg := models.CoverageReportPackage{
			UUID: tc.id, CoverageReportUUID: report.UUID,
			Ecosystem: "Go", Namespace: utils.Ptr(tc.namespace), Name: tc.name, Version: tc.version,
			MatchStatus: models.CoverageMatchStatusNone,
		}
		require.NoError(s.T(), s.tx.Create(&pkg).Error)
	}

	var names, versions []string
	for offset := 0; offset < 3; offset++ {
		resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
			api.PaginationData{Limit: 1, Offset: offset}, api.ListCoverageReportPackagesRequest{})
		require.NoError(s.T(), err)
		require.Equal(s.T(), int64(3), total)
		require.Len(s.T(), resp.Data, 1)
		names = append(names, resp.Data[0].Name)
		versions = append(versions, resp.Data[0].Version)
	}
	assert.Equal(s.T(), []string{
		"github.com/a/module/v2", "github.com/a/module/v2", "github.com/z/aaa",
	}, names)
	assert.Equal(s.T(), []string{"1.0.0", "2.0.0", "1.0.0"}, versions)
}

func (s *CoverageReportDaoSuite) TestListPackagesNamespacedIdentity() {
	orgID := seeds.RandomOrgId()
	report := s.createReport(orgID, config.TaskStatusCompleted)
	otherReport := s.createReport(orgID, config.TaskStatusCompleted)
	for _, tc := range []struct {
		ecosystem, namespace, name, fullName string
	}{
		{"Go", "github.com/pelletier/go-toml", "v2", "github.com/pelletier/go-toml/v2"},
		{"Go", "github.com/other/module", "v2", "github.com/other/module/v2"},
		{"JavaScript", "@angular", "core", "@angular/core"},
		{"Java", "org.springframework", "spring-core", "org.springframework:spring-core"},
	} {
		pkg := s.createPackage(report.UUID, tc.name, "2.0.0", tc.ecosystem, models.CoverageMatchStatusNone, 0, 0, 0, 0)
		require.NoError(s.T(), s.tx.Model(&pkg).Update("namespace", tc.namespace).Error)
		other := s.createPackage(otherReport.UUID, tc.name, "2.0.0", tc.ecosystem, models.CoverageMatchStatusNone, 0, 0, 0, 0)
		require.NoError(s.T(), s.tx.Model(&other).Update("namespace", tc.namespace).Error)
		for _, search := range []string{tc.namespace, tc.fullName} {
			resp, total, err := s.dao().ListPackages(context.Background(), orgID, report.UUID, "test-user-1", false,
				api.PaginationData{Limit: 100}, api.ListCoverageReportPackagesRequest{Search: search})
			require.NoError(s.T(), err)
			require.Equal(s.T(), int64(1), total)
			require.Len(s.T(), resp.Data, 1)
			assert.Equal(s.T(), tc.fullName, resp.Data[0].Name)
		}
	}
}

func (s *CoverageReportDaoSuite) createDemandSignal(ecosystem string, namespace *string, name string, version string, createdAt time.Time) {
	signal := models.CoverageDemandSignal{
		CreatedAt:   createdAt,
		Ecosystem:   ecosystem,
		Namespace:   namespace,
		Name:        name,
		Version:     version,
		MatchStatus: models.CoverageDemandMatchStatusNone,
		Source:      models.CoverageDemandSourceProspectDriven,
	}
	require.NoError(s.T(), s.tx.Create(&signal).Error)
}

func (s *CoverageReportDaoSuite) TestListDemandSignalsGroupsAndCounts() {
	eco := "test-" + uuid.NewString()
	now := time.Now()
	for i := 0; i < 3; i++ {
		s.createDemandSignal(eco, utils.Ptr("org.a"), "lib", "1.0", now)
	}
	s.createDemandSignal(eco, utils.Ptr("org.a"), "lib", "2.0", now)
	s.createDemandSignal(eco, utils.Ptr("org.b"), "lib", "1.0", now)
	s.createDemandSignal(eco, utils.Ptr("org.b"), "lib", "1.0", now)

	resp, total, err := s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 100}, api.AdminDemandSignalFilterData{Ecosystem: eco})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	require.Len(s.T(), resp.Data, 3)

	expected := []api.AdminDemandSignalResponse{
		{Count: 3, Namespace: utils.Ptr("org.a"), Name: "lib", Version: "1.0", Ecosystem: eco},
		{Count: 1, Namespace: utils.Ptr("org.a"), Name: "lib", Version: "2.0", Ecosystem: eco},
		{Count: 2, Namespace: utils.Ptr("org.b"), Name: "lib", Version: "1.0", Ecosystem: eco},
	}
	assert.Equal(s.T(), expected, resp.Data)
}

func (s *CoverageReportDaoSuite) TestListDemandSignalsNullNamespace() {
	eco := "test-" + uuid.NewString()
	now := time.Now()
	s.createDemandSignal(eco, nil, "zlib", "1.0", now)
	s.createDemandSignal(eco, nil, "zlib", "1.0", now)
	s.createDemandSignal(eco, utils.Ptr("org.a"), "zlib", "1.0", now)

	resp, total, err := s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 100}, api.AdminDemandSignalFilterData{Ecosystem: eco})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total)
	require.Len(s.T(), resp.Data, 2)
	require.NotNil(s.T(), resp.Data[0].Namespace)
	assert.Equal(s.T(), "org.a", *resp.Data[0].Namespace)
	assert.Equal(s.T(), int64(1), resp.Data[0].Count)
	assert.Nil(s.T(), resp.Data[1].Namespace)
	assert.Equal(s.T(), int64(2), resp.Data[1].Count)
}

func (s *CoverageReportDaoSuite) createDateBoundarySignals(eco string, cutoff time.Time) {
	s.createDemandSignal(eco, utils.Ptr("ns"), "a", "1", cutoff.Add(-time.Second))
	s.createDemandSignal(eco, utils.Ptr("ns"), "b", "1", cutoff)
	s.createDemandSignal(eco, utils.Ptr("ns"), "c", "1", cutoff.Add(24*time.Hour))
}

func demandSignalNames(data []api.AdminDemandSignalResponse) []string {
	names := make([]string, 0, len(data))
	for _, d := range data {
		names = append(names, d.Name)
	}
	return names
}

func (s *CoverageReportDaoSuite) TestListDemandSignalsBeforeCreatedDate() {
	eco := "test-" + uuid.NewString()
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s.createDateBoundarySignals(eco, cutoff)

	resp, total, err := s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 100}, api.AdminDemandSignalFilterData{Ecosystem: eco, BeforeCreatedDate: &cutoff})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), []string{"a"}, demandSignalNames(resp.Data))

	_, total, err = s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 100}, api.AdminDemandSignalFilterData{Ecosystem: eco})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
}

func (s *CoverageReportDaoSuite) TestListDemandSignalsAfterCreatedDate() {
	eco := "test-" + uuid.NewString()
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s.createDateBoundarySignals(eco, cutoff)

	resp, total, err := s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 100}, api.AdminDemandSignalFilterData{Ecosystem: eco, AfterCreatedDate: &cutoff})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total)
	assert.Equal(s.T(), []string{"b", "c"}, demandSignalNames(resp.Data))

	nextDay := cutoff.Add(24 * time.Hour)
	resp, total, err = s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 100}, api.AdminDemandSignalFilterData{Ecosystem: eco, AfterCreatedDate: &cutoff, BeforeCreatedDate: &nextDay})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	assert.Equal(s.T(), []string{"b"}, demandSignalNames(resp.Data))
}

func (s *CoverageReportDaoSuite) TestListDemandSignalsPagination() {
	eco := "test-" + uuid.NewString()
	now := time.Now()
	for i := 0; i < 5; i++ {
		s.createDemandSignal(eco, utils.Ptr("ns"), fmt.Sprintf("p%d", i), "1", now)
	}

	resp, total, err := s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 2, Offset: 2}, api.AdminDemandSignalFilterData{Ecosystem: eco})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(5), total)
	assert.Equal(s.T(), []string{"p2", "p3"}, demandSignalNames(resp.Data))
}

func (s *CoverageReportDaoSuite) TestListDemandSignalsByCoverageReport() {
	eco := "test-" + uuid.NewString()
	hash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	// A signal recorded before coverage reports were tracked, which has no report
	// UUID and so cannot be attributed to one.
	s.createDemandSignal(eco, nil, "lib", "1.0", time.Now())
	// ids[2] was analyzed without a hashed upload, so it has a report UUID but no
	// upload_sha256; it is still a known coverage report and must be reported.
	for _, report := range []struct {
		uuid string
		hash *string
	}{{ids[0], &hash}, {ids[0], &hash}, {ids[1], &hash}, {ids[2], nil}} {
		signal := models.CoverageDemandSignal{
			CoverageReportUUID: utils.Ptr(report.uuid),
			UploadSHA256:       report.hash,
			Ecosystem:          eco,
			Name:               "lib",
			Version:            "1.0",
			MatchStatus:        models.CoverageDemandMatchStatusNone,
			Source:             models.CoverageDemandSourceProspectDriven,
		}
		require.NoError(s.T(), s.tx.Create(&signal).Error)
	}

	resp, total, err := s.dao().ListDemandSignals(context.Background(),
		api.PaginationData{Limit: 100}, api.AdminDemandSignalFilterData{Ecosystem: eco, GroupByCoverageReport: true})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	require.Len(s.T(), resp.Data, 3)
	counts := map[string]int64{}
	hashes := map[string]*string{}
	for _, row := range resp.Data {
		require.NotNil(s.T(), row.CoverageReportUUID)
		counts[*row.CoverageReportUUID] = row.Count
		hashes[*row.CoverageReportUUID] = row.UploadSHA256
	}
	assert.Equal(s.T(), map[string]int64{ids[0]: 2, ids[1]: 1, ids[2]: 1}, counts)
	assert.Equal(s.T(), map[string]*string{ids[0]: &hash, ids[1]: &hash, ids[2]: nil}, hashes)
}

func (s *CoverageReportDaoSuite) TestListPagination() {
	orgID := seeds.RandomOrgId()
	s.createReport(orgID, config.TaskStatusCompleted, &models.CoverageReport{CreatedBy: utils.Ptr("test-user-1"), Filename: utils.Ptr("test-1.json")})
	s.createReport(orgID, config.TaskStatusCompleted, &models.CoverageReport{CreatedBy: utils.Ptr("test-user-1"), Filename: utils.Ptr("test-2.json")})
	s.createReport(orgID, config.TaskStatusCompleted, &models.CoverageReport{CreatedBy: utils.Ptr("test-user-1"), Filename: utils.Ptr("test-3.json")})

	resp, total, err := s.dao().List(context.Background(), orgID, "test-user-1", false, api.PaginationData{Limit: 2, Offset: 0})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	assert.Equal(s.T(), 2, len(resp.Data))

	resp, total, err = s.dao().List(context.Background(), orgID, "test-user-1", false, api.PaginationData{Limit: 2, Offset: 2})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	assert.Equal(s.T(), 1, len(resp.Data))
}

func (s *CoverageReportDaoSuite) TestListOrgIsolation() {
	org1 := seeds.RandomOrgId()
	org2 := seeds.RandomOrgId()
	s.createReport(org1, config.TaskStatusCompleted, &models.CoverageReport{CreatedBy: utils.Ptr("test-user-1"), Filename: utils.Ptr("test-1.json")})
	s.createReport(org2, config.TaskStatusCompleted, &models.CoverageReport{CreatedBy: utils.Ptr("test-user-1"), Filename: utils.Ptr("test-2.json")})

	resp, total, err := s.dao().List(context.Background(), org1, "test-user-1", false, api.PaginationData{Limit: 10, Offset: 0})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	require.Len(s.T(), resp.Data, 1)
	assert.Equal(s.T(), "test-1.json", *resp.Data[0].Filename)

	resp, total, err = s.dao().List(context.Background(), org2, "test-user-1", false, api.PaginationData{Limit: 10, Offset: 0})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	require.Len(s.T(), resp.Data, 1)
	assert.Equal(s.T(), "test-2.json", *resp.Data[0].Filename)
}

func (s *CoverageReportDaoSuite) TestListSessions() {
	orgID := seeds.RandomOrgId()
	completed := models.CoverageReportSession{OrgID: orgID, CreatedBy: utils.Ptr("test-user-1"), DisplayName: "first.csv"}
	pending := models.CoverageReportSession{OrgID: orgID, CreatedBy: utils.Ptr("test-user-1"), DisplayName: "pending.csv"}
	err := s.tx.Create(&completed).Error
	require.NoError(s.T(), err)
	err = s.tx.Create(&pending).Error
	require.NoError(s.T(), err)
	s.createReport(orgID, config.TaskStatusPending, &models.CoverageReport{SessionUUID: &pending.UUID})

	report := models.CoverageReport{
		OrgID: orgID, SessionUUID: &completed.UUID, Status: config.TaskStatusCompleted,
		EcosystemCoverageSummary: &models.EcosystemCoverageSummary{{Ecosystem: "Python", Total: 2, ExactMatches: 1, PartialMatches: 1}},
		Total:                    utils.Ptr(2), ExactMatches: utils.Ptr(1), PartialMatches: utils.Ptr(1),
	}
	err = s.tx.Create(&report).Error
	require.NoError(s.T(), err)
	s.createPackage(report.UUID, "exact", "1", "Python", "exact", 0, 0, 0, 0)
	s.createPackage(report.UUID, "unknown", "1", "Python", "partial", 0, 0, 0, 0)
	updatedAt := completed.CreatedAt.Add(time.Hour).UTC().Truncate(time.Second)
	err = s.tx.Model(&completed).Updates(map[string]interface{}{"last_report_uuid": report.UUID, "updated_at": updatedAt, "initial_covered_count": 2}).Error
	require.NoError(s.T(), err)

	resp, total, err := s.dao().ListSessions(context.Background(), orgID, "test-user-1", false, api.PaginationData{Limit: 10}, api.ListCoverageReportSessionsRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total)
	require.Len(s.T(), resp.Data, 2)
	byName := map[string]api.CoverageReportSessionResponse{}
	for _, item := range resp.Data {
		byName[item.DisplayName] = item
	}
	assert.Equal(s.T(), completed.UUID, byName["first.csv"].UUID)
	assert.True(s.T(), updatedAt.Equal(byName["first.csv"].UpdatedAt))
	require.NotNil(s.T(), byName["first.csv"].LastReport)
	assert.Equal(s.T(), report.UUID, byName["first.csv"].LastReport.UUID)
	assert.Equal(s.T(), 2, byName["first.csv"].LastReport.Total)
	assert.Equal(s.T(), []api.EcosystemCoverageCounts{{Ecosystem: "Python", Exact: 1, None: 1}}, byName["first.csv"].LastReport.EcosystemCoverageCounts)
	assert.Equal(s.T(), pending.UUID, byName["pending.csv"].UUID)
	assert.Nil(s.T(), byName["pending.csv"].LastReport)
	assert.Nil(s.T(), byName["pending.csv"].LastReportUUID)
	assert.Nil(s.T(), byName["pending.csv"].InitialCoveredCount)
	assert.Equal(s.T(), utils.Ptr(2), byName["first.csv"].InitialCoveredCount)

	resp, total, err = s.dao().ListSessions(context.Background(), orgID, "test-user-1", false, api.PaginationData{Limit: 1}, api.ListCoverageReportSessionsRequest{Search: "IRS"})
	require.NoError(s.T(), err)
	assert.EqualValues(s.T(), 1, total)
	require.Len(s.T(), resp.Data, 1)
	assert.Equal(s.T(), completed.UUID, resp.Data[0].UUID)
}

func (s *CoverageReportDaoSuite) TestListSessionsPagination() {
	orgID := seeds.RandomOrgId()
	now := time.Now().UTC().Truncate(time.Microsecond)

	for i := 0; i < 3; i++ {
		session := models.CoverageReportSession{
			OrgID: orgID, CreatedBy: utils.Ptr("test-user-1"),
			DisplayName: fmt.Sprintf("analysis-%d", i), CreatedAt: now.Add(time.Duration(i) * time.Hour),
		}
		err := s.tx.Create(&session).Error
		require.NoError(s.T(), err)
		s.createReport(session.OrgID, config.TaskStatusPending, &models.CoverageReport{SessionUUID: &session.UUID})
	}

	first, total, err := s.dao().ListSessions(context.Background(), orgID, "test-user-1", false, api.PaginationData{Limit: 2}, api.ListCoverageReportSessionsRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	require.Len(s.T(), first.Data, 2)
	assert.Equal(s.T(), "analysis-2", first.Data[0].DisplayName)
	assert.Equal(s.T(), "analysis-1", first.Data[1].DisplayName)

	second, total, err := s.dao().ListSessions(context.Background(), orgID, "test-user-1", false, api.PaginationData{Limit: 2, Offset: 2}, api.ListCoverageReportSessionsRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(3), total)
	require.Len(s.T(), second.Data, 1)
	assert.Equal(s.T(), "analysis-0", second.Data[0].DisplayName)
}

func (s *CoverageReportDaoSuite) TestListSessionsOrgIsolation() {
	orgID := seeds.RandomOrgId()
	otherOrgID := seeds.RandomOrgId()

	for _, tc := range []struct{ orgID, user, name string }{
		{orgID, "test-user-1", "own.csv"},
		{orgID, "test-user-2", "other-user.csv"},
		{otherOrgID, "test-user-1", "other-org.csv"},
	} {
		session := models.CoverageReportSession{OrgID: tc.orgID, CreatedBy: utils.Ptr(tc.user), DisplayName: tc.name}
		err := s.tx.Create(&session).Error
		require.NoError(s.T(), err)
		s.createReport(session.OrgID, config.TaskStatusPending, &models.CoverageReport{SessionUUID: &session.UUID})
	}

	resp, total, err := s.dao().ListSessions(context.Background(), orgID, "test-user-1", false, api.PaginationData{Limit: 10}, api.ListCoverageReportSessionsRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), total)
	require.Len(s.T(), resp.Data, 1)
	assert.Equal(s.T(), "own.csv", resp.Data[0].DisplayName)

	resp, total, err = s.dao().ListSessions(context.Background(), orgID, "test-user-1", true, api.PaginationData{Limit: 10}, api.ListCoverageReportSessionsRequest{})
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), total, "org admin sees other users but not other orgs")
	assert.Len(s.T(), resp.Data, 2)
}

func (s *CoverageReportDaoSuite) TestUpdateSessionDisplayName() {
	orgID := seeds.RandomOrgId()
	session := models.CoverageReportSession{OrgID: orgID, CreatedBy: utils.Ptr("test-user-1"), DisplayName: "manifest.csv"}
	err := s.tx.Create(&session).Error
	require.NoError(s.T(), err)

	err = s.dao().UpdateSession(context.Background(), orgID, "test-user-1", false, session.UUID,
		api.UpdateCoverageReportSessionRequest{DisplayName: utils.Ptr("  Production dependencies  ")})
	require.NoError(s.T(), err)
	err = s.tx.First(&session, "uuid = ?", session.UUID).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "Production dependencies", session.DisplayName)
	assert.Equal(s.T(), api.TrackingDisabled, session.TrackingStatus)
	assert.Nil(s.T(), session.NotificationCheckpointCoveredCount)
}

func (s *CoverageReportDaoSuite) TestUpdateSessionValidation() {
	orgID := seeds.RandomOrgId()
	session := models.CoverageReportSession{OrgID: orgID, CreatedBy: utils.Ptr("test-user-1")}
	err := s.tx.Create(&session).Error
	require.NoError(s.T(), err)

	for _, tc := range []struct {
		name    string
		request api.UpdateCoverageReportSessionRequest
		message string
	}{
		{
			name:    "enabling is upload-only",
			request: api.UpdateCoverageReportSessionRequest{TrackingEnabled: utils.Ptr(true)},
			message: "Tracking can only be requested at upload.",
		},
		{
			name:    "blank display name",
			request: api.UpdateCoverageReportSessionRequest{DisplayName: utils.Ptr("  ")},
			message: "Display name cannot be blank.",
		},
		{
			name:    "empty patch",
			request: api.UpdateCoverageReportSessionRequest{},
			message: "No session fields provided.",
		},
	} {
		err = s.dao().UpdateSession(context.Background(), orgID, "test-user-1", false, session.UUID, tc.request)
		require.Error(s.T(), err, tc.name)
		var daoErr *ce.DaoError
		require.ErrorAs(s.T(), err, &daoErr, tc.name)
		assert.True(s.T(), daoErr.BadValidation, tc.name)
		assert.Equal(s.T(), tc.message, daoErr.Message, tc.name)
	}

	err = s.tx.First(&session, "uuid = ?", session.UUID).Error
	require.NoError(s.T(), err)
	assert.Equal(s.T(), api.TrackingDisabled, session.TrackingStatus)
	assert.Nil(s.T(), session.NotificationCheckpointCoveredCount)
}

func (s *CoverageReportDaoSuite) TestUpdateSessionOrgIsolation() {
	orgID := seeds.RandomOrgId()
	session := models.CoverageReportSession{OrgID: orgID, CreatedBy: utils.Ptr("test-user-1")}
	err := s.tx.Create(&session).Error
	require.NoError(s.T(), err)

	// Only a same-org admin can update another uploader's session.
	for _, tc := range []struct {
		orgID, user string
		admin       bool
	}{
		{orgID: orgID, user: "test-user-2"},
		{orgID: seeds.RandomOrgId(), user: "test-user-1", admin: true},
	} {
		err = s.dao().UpdateSession(context.Background(), tc.orgID, tc.user, tc.admin, session.UUID, api.UpdateCoverageReportSessionRequest{TrackingEnabled: utils.Ptr(false)})
		require.Error(s.T(), err)
		var daoErr *ce.DaoError
		require.ErrorAs(s.T(), err, &daoErr)
		assert.True(s.T(), daoErr.NotFound)
	}
	err = s.dao().UpdateSession(context.Background(), orgID, "test-user-2", true,
		session.UUID, api.UpdateCoverageReportSessionRequest{TrackingEnabled: utils.Ptr(false)})
	require.NoError(s.T(), err)
}

func (s *CoverageReportDaoSuite) TestUpdateSessionNotFound() {
	err := s.dao().UpdateSession(context.Background(), seeds.RandomOrgId(), "test-user-1", false,
		uuid.NewString(), api.UpdateCoverageReportSessionRequest{TrackingEnabled: utils.Ptr(false)})
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	require.ErrorAs(s.T(), err, &daoErr)
	assert.True(s.T(), daoErr.NotFound)
}

func (s *CoverageReportDaoSuite) TestDelete() {
	orgID := seeds.RandomOrgId()
	r := s.createReport(orgID, config.TaskStatusCompleted, &models.CoverageReport{CreatedBy: utils.Ptr("test-user-1"), Filename: utils.Ptr("test.json")})
	s.createPackage(r.UUID, "pkg-a", "1.0.0", "Java", models.CoverageMatchStatusExact, 0, 0, 0, 0)
	s.createPackage(r.UUID, "pkg-b", "2.0.0", "Java", models.CoverageMatchStatusNone, 0, 0, 0, 0)

	err := s.dao().Delete(context.Background(), orgID, "test-user-1", false, r.UUID)
	require.NoError(s.T(), err)

	var count int64
	s.tx.Model(&models.CoverageReport{}).Where("uuid = ?", r.UUID).Count(&count)
	assert.Equal(s.T(), int64(0), count)

	s.tx.Model(&models.CoverageReportPackage{}).Where("coverage_report_uuid = ?", r.UUID).Count(&count)
	assert.Equal(s.T(), int64(0), count)
}

func (s *CoverageReportDaoSuite) TestDeleteSessionLatestReport() {
	ctx := context.Background()
	orgID := seeds.RandomOrgId()
	owner := "test-user-1"
	session := models.CoverageReportSession{OrgID: orgID, CreatedBy: &owner}
	err := s.tx.Create(&session).Error
	require.NoError(s.T(), err)
	opts := &models.CoverageReport{SessionUUID: &session.UUID, CreatedBy: &owner}
	older := s.createReport(orgID, config.TaskStatusCompleted, opts)
	historical := s.createReport(orgID, config.TaskStatusCompleted, opts)
	latest := models.CoverageReport{
		OrgID: orgID, CreatedBy: &owner, SessionUUID: &session.UUID, Status: config.TaskStatusCompleted,
		Total: utils.Ptr(2), ExactMatches: utils.Ptr(1), PartialMatches: utils.Ptr(0),
	}
	err = s.tx.Create(&latest).Error
	require.NoError(s.T(), err)
	err = s.tx.Model(&session).Update("last_report_uuid", latest.UUID).Error
	require.NoError(s.T(), err)

	// Check ownership before revealing which report the session needs.
	err = s.dao().Delete(ctx, orgID, "test-user-2", false, latest.UUID)
	var daoErr *ce.DaoError
	require.ErrorAs(s.T(), err, &daoErr)
	assert.True(s.T(), daoErr.NotFound)
	err = s.dao().Delete(ctx, seeds.RandomOrgId(), owner, true, latest.UUID)
	require.ErrorAs(s.T(), err, &daoErr)
	assert.True(s.T(), daoErr.NotFound)

	// Tracking protects only the latest completed report, even for an org admin.
	require.NoError(s.T(), s.tx.Model(&session).Update("tracking_status", api.TrackingActive).Error)
	// A constraint failure aborts the suite transaction unless we roll back to a savepoint.
	require.NoError(s.T(), s.tx.SavePoint("before_protected_delete").Error)
	err = s.dao().Delete(ctx, orgID, "test-user-2", true, latest.UUID)
	require.ErrorAs(s.T(), err, &daoErr)
	assert.True(s.T(), daoErr.BadValidation)
	assert.Contains(s.T(), daoErr.Message, "Disable tracking before deleting")
	require.NoError(s.T(), s.tx.RollbackTo("before_protected_delete").Error)
	err = s.dao().Delete(ctx, orgID, owner, false, historical.UUID)
	require.NoError(s.T(), err)

	// Deleting while paused clears the pointer without selecting an older report.
	err = s.dao().UpdateSession(ctx, orgID, owner, false, session.UUID, api.UpdateCoverageReportSessionRequest{TrackingEnabled: utils.Ptr(false)})
	require.NoError(s.T(), err)
	err = s.dao().Delete(ctx, orgID, owner, false, latest.UUID)
	require.NoError(s.T(), err)

	var remaining models.CoverageReportSession
	err = s.tx.First(&remaining, "uuid = ?", session.UUID).Error
	require.NoError(s.T(), err)
	assert.Nil(s.T(), remaining.LastReportUUID)
	assert.Equal(s.T(), api.TrackingDisabled, remaining.TrackingStatus)
	_, err = s.dao().Fetch(ctx, orgID, older.UUID, owner, false)
	require.NoError(s.T(), err)
}

func (s *CoverageReportDaoSuite) TestDeleteNotFound() {
	err := s.dao().Delete(context.Background(), seeds.RandomOrgId(), "test-user-1", false, uuid.NewString())
	require.Error(s.T(), err)
	var daoErr *ce.DaoError
	require.True(s.T(), errors.As(err, &daoErr))
	assert.True(s.T(), daoErr.NotFound)
}
