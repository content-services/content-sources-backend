package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/clients/s3_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/coverage/matcher"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/tasks/payloads"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/content-services/tang/pkg/tangy"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

type CoverageAnalysisSuite struct {
	suite.Suite
	mockDaoRegistry *dao.MockDaoRegistry
	s3Mock          *s3_client.MockS3Client
	mockPulp        *pulp_client.MockPulpClient
	mockTang        *tangy.MockTangy
}

func TestCoverageAnalysisSuite(t *testing.T) {
	suite.Run(t, new(CoverageAnalysisSuite))
}

func (s *CoverageAnalysisSuite) SetupTest() {
	s.mockDaoRegistry = dao.GetMockDaoRegistry(s.T())
	s.s3Mock = s3_client.NewMockS3Client(s.T())
	s.mockPulp = pulp_client.NewMockPulpClient(s.T())
	s.mockTang = tangy.NewMockTangy(s.T())
}

func (s *CoverageAnalysisSuite) newTask(ctx context.Context, payload *payloads.CoverageAnalysisPayload) *CoverageAnalysis {
	return &CoverageAnalysis{
		task:       &models.TaskInfo{Id: uuid.New()},
		ctx:        ctx,
		payload:    payload,
		daoReg:     s.mockDaoRegistry.ToDaoRegistry(),
		s3Client:   s.s3Mock,
		pulpClient: s.mockPulp,
		tang:       s.mockTang,
	}
}

func (s *CoverageAnalysisSuite) mockFetchManifest(ctx context.Context, reportUUID, filename string, manifest []byte) payloads.CoverageAnalysisPayload {
	hash := sha256.Sum256(manifest)
	upload := models.CoverageUpload{
		UUID:       uuid.NewString(),
		StorageKey: "coverage-uploads/" + uuid.NewString(),
		Sha256:     hex.EncodeToString(hash[:]),
		SizeBytes:  int64(len(manifest)),
	}
	s.mockDaoRegistry.CoverageReport.On("InternalOnlyFetchCoverageUpload", ctx, upload.UUID).Return(upload, nil).Once()
	s.s3Mock.On("Get", ctx, upload.StorageKey).Return(io.NopCloser(bytes.NewReader(manifest)), nil).Once()
	return payloads.CoverageAnalysisPayload{
		CoverageReportUUID: reportUUID,
		CoverageUploadUUID: upload.UUID,
		Filename:           filename,
	}
}

func (s *CoverageAnalysisSuite) mockCatalogRepos(ctx context.Context) {
	domainName := "test-domain"
	s.mockDaoRegistry.Domain.On("FetchOrCreateDomain", ctx, config.LightwellOrg).Return(domainName, nil)
	s.mockPulp.On("WithDomain", domainName).Return(s.mockPulp)
	s.mockDaoRegistry.RepositoryConfig.On("InternalOnly_FetchRepoConfigForOrg", ctx, config.LightwellOrg).Return([]api.RepositoryResponse{
		{
			UUID:                  "repo-1",
			Name:                  "test-repo-1",
			PublishedDistBasePath: "java/validated",
			ContentType:           config.ContentTypeMaven,
		},
		{
			UUID:                  "repo-2",
			Name:                  "test-repo-2",
			PublishedDistBasePath: "python/validated",
			ContentType:           config.ContentTypePython,
		},
	}, nil)
}

func (s *CoverageAnalysisSuite) mockJavaCatalog(ctx context.Context, groupID, artifactID, version string) {
	javaHref := "test-repo-href-1"
	s.mockPulp.On("ResolveRepositoryFromBasePath", ctx, "java/validated").Return(utils.Ptr(javaHref), nil)
	s.mockPulp.On("ListMavenPackages", ctx, javaHref, "", 500, 0).
		Return(zest.PaginatedMavenRepositoryPackageListResponse{
			Count: 1,
			Results: []zest.MavenRepositoryPackageResponse{
				{GroupId: groupID, ArtifactId: artifactID, Versions: []string{version}},
			},
		}, nil)
}

func (s *CoverageAnalysisSuite) mockPythonCatalog(ctx context.Context, name, version string) {
	pythonHref := "test-repo-href-2"
	s.mockPulp.On("ResolveRepositoryFromBasePath", ctx, "python/validated").Return(utils.Ptr(pythonHref), nil)
	s.mockTang.On("PythonPackageList", ctx, pythonHref, tangy.PythonPackageListFilters{}, tangy.PageOptions{Offset: 0, Limit: tangy.DefaultLimit}).
		Return(tangy.PythonPackageListResponse{
			Results: []tangy.PythonPackageListItem{
				{Name: name, NameNormalized: name, Versions: []string{version}},
			},
			Total:  1,
			Limit:  tangy.DefaultLimit,
			Offset: 0,
		}, nil)
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysis() {
	ctx := context.Background()
	reportUUID := uuid.NewString()
	manifest := []byte("packageurl\npkg:maven/commons-io/commons-io@2.11.0\npkg:pypi/flask@3.0.3\ninvalid\n")
	payload := s.mockFetchManifest(ctx, reportUUID, "manifest.csv", manifest)
	payload.CatalogSource = config.CatalogSourcePulp
	s.mockDaoRegistry.CoverageReport.On("UpdateCoverageReportStatus", ctx, reportUUID, config.TaskStatusRunning, (*string)(nil)).Return(nil).Once()
	s.mockCatalogRepos(ctx)
	s.mockJavaCatalog(ctx, "commons-io", "commons-io", "2.11.0")
	s.mockPythonCatalog(ctx, "flask", "3.0.3")

	expectedFilter := dao.RemediatedAdvisoryFilter{
		MavenPackageKeys:  []string{"commons-io:commons-io"},
		PythonPackageKeys: []string{"flask"},
	}
	s.mockDaoRegistry.LightwellAdvisory.On("ListRemediatedAdvisories", ctx, config.LightwellOrg, expectedFilter).Return([]dao.RemediatedAdvisory{
		{ContentType: config.ContentTypeMaven, PackageName: "commons-io:commons-io", AdvisoryID: "RHLW-2026-0001", SeverityScore: 9.8, PackageVersion: "2.11.0", Upstream: pq.StringArray{"CVE-1"}},
	}, nil).Once()

	var savedParams dao.SaveCoverageAnalysisParams
	s.mockDaoRegistry.CoverageReport.On("SaveCoverageAnalysis", ctx, reportUUID, mock.Anything).
		Run(func(args mock.Arguments) {
			params, ok := args.Get(2).(dao.SaveCoverageAnalysisParams)
			require.True(s.T(), ok)
			savedParams = params
		}).Return(nil).Once()

	err := s.newTask(ctx, &payload).Run()
	require.NoError(s.T(), err)

	hash := sha256.Sum256(manifest)
	assert.Equal(s.T(), hex.EncodeToString(hash[:]), savedParams.UploadSHA256)
	assert.Equal(s.T(), 1, savedParams.CveSummary.Critical)
	require.Len(s.T(), savedParams.PackageCVEs, len(savedParams.Results))
	byName := map[string]int{}
	for i, result := range savedParams.Results {
		byName[result.Name] = savedParams.PackageCVEs[i].Count.Critical
	}
	assert.Equal(s.T(), 1, savedParams.SkippedEntries)
	assert.Equal(s.T(), 1, byName["commons-io"], "the java package should carry the remediated-repo CVE")
	assert.Equal(s.T(), 0, byName["flask"])
	byResult := map[string]matcher.MatchResult{}
	for _, result := range savedParams.Results {
		byResult[result.Name] = result
	}
	assert.Equal(s.T(), []string{"2.11.0"}, byResult["commons-io"].LightwellVersions)
	assert.Empty(s.T(), byResult["commons-io"].NearestHigherVersion)
	assert.Equal(s.T(), matcher.MatchSegmentNone, byResult["commons-io"].MatchSegment)
	assert.Equal(s.T(), []string{"3.0.3"}, byResult["flask"].LightwellVersions)
	assert.Equal(s.T(), matcher.MatchSegmentNone, byResult["flask"].MatchSegment)
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisVerifyManifest() {
	ctx := context.Background()
	manifest := []byte("packageurl\npkg:maven/commons-io/commons-io@2.11.0\n")
	upload := models.CoverageUpload{
		UUID:       uuid.NewString(),
		StorageKey: "coverage-uploads/" + uuid.NewString(),
		Sha256:     "wrongsha",
		SizeBytes:  int64(len(manifest)),
	}
	s.mockDaoRegistry.CoverageReport.On("InternalOnlyFetchCoverageUpload", ctx, upload.UUID).
		Return(upload, nil).Once()
	s.s3Mock.On("Get", ctx, upload.StorageKey).
		Return(io.NopCloser(bytes.NewReader(manifest)), nil).Once()

	payload := payloads.CoverageAnalysisPayload{
		CoverageReportUUID: uuid.NewString(),
		CoverageUploadUUID: upload.UUID,
		Filename:           "manifest.csv",
	}
	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "sha256 mismatch")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisUploadNotFound() {
	ctx := context.Background()
	uploadUUID := uuid.NewString()
	payload := payloads.CoverageAnalysisPayload{
		CoverageReportUUID: uuid.NewString(),
		CoverageUploadUUID: uploadUUID,
	}

	s.mockDaoRegistry.CoverageReport.On("InternalOnlyFetchCoverageUpload", ctx, uploadUUID).
		Return(models.CoverageUpload{}, gorm.ErrRecordNotFound).Once()

	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "fetch upload")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisS3GetFails() {
	ctx := context.Background()
	upload := models.CoverageUpload{
		UUID:       uuid.NewString(),
		StorageKey: "coverage-uploads/" + uuid.NewString(),
	}

	s.mockDaoRegistry.CoverageReport.On("InternalOnlyFetchCoverageUpload", ctx, upload.UUID).
		Return(upload, nil).Once()
	s.s3Mock.On("Get", ctx, upload.StorageKey).Return(nil, fmt.Errorf("s3 unavailable")).Once()

	payload := payloads.CoverageAnalysisPayload{
		CoverageReportUUID: uuid.NewString(),
		CoverageUploadUUID: upload.UUID,
	}
	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "download manifest")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisFilenameUnsupported() {
	ctx := context.Background()
	reportUUID := uuid.NewString()
	payload := s.mockFetchManifest(ctx, reportUUID, "manifest.json", []byte(`{"components":[]}`))

	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "parse manifest")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisManifestEmpty() {
	ctx := context.Background()
	reportUUID := uuid.NewString()
	payload := s.mockFetchManifest(ctx, reportUUID, "manifest.csv", []byte("packageurl\n"))

	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "no packages found in manifest")
	assert.Contains(s.T(), err.Error(), "containing a package inventory")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisBuildProvenance() {
	ctx := context.Background()
	payload := s.mockFetchManifest(ctx, uuid.NewString(), "sbom.json", []byte(
		`{"_type":"https://in-toto.io/Statement/v0.1","predicateType":"https://slsa.dev/provenance/v0.2","predicate":{}}`))
	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "build provenance attestation")
	assert.Contains(s.T(), err.Error(), "SPDX or CycloneDX SBOM")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisNoPURLs() {
	ctx := context.Background()
	reportUUID := uuid.NewString()
	manifest := []byte(`{"spdxVersion":"SPDX-2.3","packages":[` +
		`{"name":"flask","SPDXID":"SPDXRef-1","versionInfo":"3.0.3","downloadLocation":"NOASSERTION"}]}`)
	payload := s.mockFetchManifest(ctx, reportUUID, "sbom.spdx.json", manifest)

	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "Package URL")
	assert.Contains(s.T(), err.Error(), "1 package entries")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisCatalogLoadFails() {
	ctx := context.Background()
	reportUUID := uuid.NewString()
	manifest := []byte("packageurl\npkg:maven/commons-io/commons-io@2.11.0\n")
	payload := s.mockFetchManifest(ctx, reportUUID, "manifest.csv", manifest)
	payload.CatalogSource = config.CatalogSourcePulp
	s.mockDaoRegistry.CoverageReport.On("UpdateCoverageReportStatus", ctx, reportUUID, config.TaskStatusRunning, (*string)(nil)).Return(nil).Once()

	s.mockDaoRegistry.Domain.On("FetchOrCreateDomain", ctx, config.LightwellOrg).
		Return("", errors.New("domain unavailable"))

	err := s.newTask(ctx, &payload).Run()
	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "load catalog")
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisEmptyCatalogSourceUsesDB() {
	ctx := context.Background()
	reportUUID := uuid.NewString()
	manifest := []byte("packageurl\npkg:pypi/flask@1.0.1\n")
	payload := s.mockFetchManifest(ctx, reportUUID, "manifest.csv", manifest)
	s.mockDaoRegistry.CoverageReport.On("UpdateCoverageReportStatus", ctx, reportUUID, config.TaskStatusRunning, (*string)(nil)).Return(nil).Once()
	s.mockDaoRegistry.LightwellPackage.On("InternalOnlyListLensCatalog", ctx).Return([]dao.LensCatalogPackageRow{
		{Ecosystem: config.ContentTypePython, Name: "flask", Version: "1.0.2", UpstreamVersion: "1.0.2", PublishedAt: "2024-01-01T00:00:00Z"},
	}, nil).Once()
	s.mockDaoRegistry.LightwellAdvisory.On("ListRemediatedAdvisories", ctx, config.LightwellOrg, mock.Anything).Return([]dao.RemediatedAdvisory{}, nil).Once()
	var saved dao.SaveCoverageAnalysisParams
	s.mockDaoRegistry.CoverageReport.On("SaveCoverageAnalysis", ctx, reportUUID, mock.Anything).Run(func(args mock.Arguments) {
		params, ok := args.Get(2).(dao.SaveCoverageAnalysisParams)
		require.True(s.T(), ok)
		saved = params
	}).Return(nil).Once()

	require.NoError(s.T(), s.newTask(ctx, &payload).Run())

	require.Len(s.T(), saved.Results, 1)
	assert.Equal(s.T(), config.CatalogSourceDB, payload.CatalogSource)
	assert.Equal(s.T(), matcher.MatchStatusPartial, saved.Results[0].MatchStatus)
	assert.Equal(s.T(), "1.0.2", saved.Results[0].NearestHigherVersion)
	assert.Equal(s.T(), matcher.MatchSegmentMinor, saved.Results[0].MatchSegment)
	assert.Equal(s.T(), []string{"1.0.2"}, saved.Results[0].LightwellVersions)
}

func (s *CoverageAnalysisSuite) TestJavaScriptCoverageAnalysis() {
	ctx := context.Background()
	reportUUID := uuid.NewString()
	manifest := []byte(`{"bomFormat":"CycloneDX","specVersion":"1.5","components":[
 {"type":"library","name":"core","purl":"pkg:npm/%40angular/core@15.0.0"},
 {"type":"library","name":"express","purl":"pkg:npm/express@4.18.2"},
 {"type":"library","name":"core","purl":"pkg:npm/%40angular/core@14.0.0"},
 {"type":"library","name":"core","purl":"pkg:npm/%40other/core@15.0.0"}
 ]}`)
	payload := s.mockFetchManifest(ctx, reportUUID, "sbom.cdx.json", manifest)
	payload.CatalogSource = config.CatalogSourceDB
	s.mockDaoRegistry.CoverageReport.On("UpdateCoverageReportStatus", ctx, reportUUID, config.TaskStatusRunning, (*string)(nil)).Return(nil).Once()
	s.mockDaoRegistry.LightwellPackage.On("InternalOnlyListLensCatalog", ctx).Return([]dao.LensCatalogPackageRow{
		{Ecosystem: config.ContentTypeNpm, Group: "@angular", Name: "core", Version: "15.0.0+rhlw.1", UpstreamVersion: "15.0.0"},
		{Ecosystem: config.ContentTypeNpm, Group: "-", Name: "express", Version: "4.18.2"},
	}, nil).Once()
	s.mockDaoRegistry.LightwellAdvisory.On("ListRemediatedAdvisories", ctx, config.LightwellOrg, mock.Anything).Return([]dao.RemediatedAdvisory{}, nil).Once()
	var saved dao.SaveCoverageAnalysisParams
	s.mockDaoRegistry.CoverageReport.On("SaveCoverageAnalysis", ctx, reportUUID, mock.Anything).Run(func(args mock.Arguments) {
		params, ok := args.Get(2).(dao.SaveCoverageAnalysisParams)
		require.True(s.T(), ok)
		saved = params
	}).Return(nil).Once()
	require.NoError(s.T(), s.newTask(ctx, &payload).Run())
	assert.Equal(s.T(), "CycloneDX", saved.InputFormat)
	require.Len(s.T(), saved.Results, 4)
	assert.Equal(s.T(), []string{"15.0.0"}, saved.Results[0].LightwellVersions)
	assert.Empty(s.T(), saved.Results[0].NearestHigherVersion)
	assert.Equal(s.T(), matcher.MatchSegmentNone, saved.Results[0].MatchSegment)
	assert.Equal(s.T(), matcher.MatchStatusPartial, saved.Results[2].MatchStatus)
	assert.Equal(s.T(), "15.0.0", saved.Results[2].NearestHigherVersion)
	assert.Equal(s.T(), matcher.MatchSegmentMajorLower, saved.Results[2].MatchSegment)
	assert.Empty(s.T(), saved.Results[3].LightwellVersions)
	assert.Equal(s.T(), matcher.MatchSegmentNone, saved.Results[3].MatchSegment)
	assert.Equal(s.T(), 4, saved.Summary.Total)
	assert.Equal(s.T(), 2, saved.Summary.ExactMatches)
	assert.Equal(s.T(), 1, saved.Summary.PartialMatches)
	assert.Equal(s.T(), 1, saved.Summary.Unmatched)
	require.Len(s.T(), saved.Summary.EcosystemCoverageSummary, 1)
	assert.Equal(s.T(), "JavaScript", saved.Summary.EcosystemCoverageSummary[0].Ecosystem)
	assert.True(s.T(), saved.Summary.EcosystemCoverageSummary[0].Supported)
}

func (s *CoverageAnalysisSuite) TestIgnoredJavaScriptIsUnsupported() {
	old := config.Get().Options.LightwellIgnoreRepos
	s.T().Cleanup(func() { config.Get().Options.LightwellIgnoreRepos = old })
	config.Get().Options.LightwellIgnoreRepos = []string{
		"lightwell/python/predisclosure", "lightwell/npm/validated", "lightwell/npm/remediated",
		"lightwell/javascript/remediated", "lightwell/javascript/validated",
	}
	ctx := context.Background()
	reportUUID := uuid.NewString()
	manifest := []byte("packageurl\npkg:npm/express@4.18.2\npkg:maven/org.example/example@1.0\n")
	payload := s.mockFetchManifest(ctx, reportUUID, "manifest.csv", manifest)
	payload.CatalogSource = config.CatalogSourceDB
	s.mockDaoRegistry.CoverageReport.On("UpdateCoverageReportStatus", ctx, reportUUID, config.TaskStatusRunning, (*string)(nil)).Return(nil).Once()
	s.mockDaoRegistry.LightwellPackage.On("InternalOnlyListLensCatalog", ctx).Return([]dao.LensCatalogPackageRow{
		{Ecosystem: config.ContentTypeMaven, Group: "org.example", Name: "example", Version: "1.0"},
	}, nil).Once()
	s.mockDaoRegistry.LightwellAdvisory.On("ListRemediatedAdvisories", ctx, config.LightwellOrg, mock.Anything).Return([]dao.RemediatedAdvisory{}, nil).Once()
	var saved dao.SaveCoverageAnalysisParams
	s.mockDaoRegistry.CoverageReport.On("SaveCoverageAnalysis", ctx, reportUUID, mock.Anything).Run(func(args mock.Arguments) {
		params, ok := args.Get(2).(dao.SaveCoverageAnalysisParams)
		require.True(s.T(), ok)
		saved = params
	}).Return(nil).Once()
	require.NoError(s.T(), s.newTask(ctx, &payload).Run())
	require.Len(s.T(), saved.Results, 2)
	assert.Equal(s.T(), 1, saved.Summary.ExactMatches)
	assert.Equal(s.T(), 1, saved.Summary.Unmatched)
	require.Len(s.T(), saved.Summary.EcosystemCoverageSummary, 2)
	for _, ecosystem := range saved.Summary.EcosystemCoverageSummary {
		assert.Equal(s.T(), ecosystem.Ecosystem != "JavaScript", ecosystem.Supported)
	}
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisStoredPackagesMode() {
	for _, tc := range []struct {
		name, previousStatus, previousSegment, catalogVersion, wantStatus string
		changed                                                           bool
	}{
		{"changed", "none", "none", "1.0", "exact", true},
		{"different major becomes same major", "partial", "major-lower", "1.1", "partial", true},
		{"same segment", "partial", "major", "1.1", "partial", false},
		{"unchanged", "exact", "none", "1.0", "exact", false},
	} {
		s.Run(tc.name, func() {
			ctx := context.Background()
			sessionUUID := uuid.NewString()
			reportUUID := uuid.NewString()
			s.mockDaoRegistry.CoverageReport.On("InternalOnlyFetchAnalysisInput", ctx, sessionUUID).
				Return(dao.AnalysisInput{
					Session: models.CoverageReportSession{UUID: sessionUUID, TrackingStatus: api.TrackingActive},
					Report:  models.CoverageReport{UUID: reportUUID, Status: config.TaskStatusCompleted, InputFormat: utils.Ptr("csv"), SkippedEntries: utils.Ptr(2)},
					Packages: []models.CoverageReportPackage{{
						Ecosystem: "Java", Namespace: utils.Ptr("org.example"), Name: "lib",
						Version: "1.0", MatchStatus: tc.previousStatus, MatchSegment: tc.previousSegment,
					}},
				}, nil).Once()
			s.mockDaoRegistry.LightwellPackage.On("InternalOnlyListLensCatalog", ctx).Return([]dao.LensCatalogPackageRow{{
				Ecosystem: config.ContentTypeMaven, Group: "org.example", Name: "lib", Version: tc.catalogVersion,
			}}, nil).Once()
			s.mockDaoRegistry.LightwellAdvisory.On("ListRemediatedAdvisories", ctx, config.LightwellOrg, mock.Anything).
				Return([]dao.RemediatedAdvisory{}, nil).Once()
			analysis := s.newTask(ctx, &payloads.CoverageAnalysisPayload{Mode: payloads.CoverageAnalysisModeStoredPackages, SessionUUID: sessionUUID})
			s.mockDaoRegistry.CoverageReport.On("SaveAnalysisResult", ctx, sessionUUID, reportUUID, analysis.task.Id.String(), tc.changed, mock.Anything).
				Run(func(args mock.Arguments) {
					params, ok := args.Get(5).(dao.SaveCoverageAnalysisParams)
					require.True(s.T(), ok)
					assert.Equal(s.T(), "csv", params.InputFormat)
					assert.Equal(s.T(), 2, params.SkippedEntries)
					require.Len(s.T(), params.Results, 1)
					assert.Equal(s.T(), tc.wantStatus, params.Results[0].MatchStatus)
					assert.Equal(s.T(), "org.example", params.Results[0].Namespace)
				}).Return("", nil).Once()

			require.NoError(s.T(), analysis.Run())
		})
	}
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisSkippedWhenTrackingDisabled() {
	ctx := context.Background()
	sessionUUID := uuid.NewString()
	s.mockDaoRegistry.CoverageReport.On("InternalOnlyFetchAnalysisInput", ctx, sessionUUID).
		Return(dao.AnalysisInput{Session: models.CoverageReportSession{UUID: sessionUUID, TrackingStatus: api.TrackingDisabled}}, nil).Once()

	analysis := s.newTask(ctx, &payloads.CoverageAnalysisPayload{Mode: payloads.CoverageAnalysisModeStoredPackages, SessionUUID: sessionUUID})
	require.ErrorIs(s.T(), analysis.Run(), dao.ErrAnalysisSuperseded)
}

func (s *CoverageAnalysisSuite) TestCoverageAnalysisHandlerRejectsInvalidPayload() {
	for _, tc := range []struct{ name, payload, wantError string }{
		{"missing session UUID", `{"Mode":"stored-packages"}`, "invalid stored-packages payload"},
		{"unknown mode", `{"Mode":"unknown"}`, "invalid coverage analysis mode"},
	} {
		s.Run(tc.name, func() {
			err := CoverageAnalysisHandler(context.Background(), &models.TaskInfo{Payload: []byte(tc.payload)}, nil)
			require.ErrorContains(s.T(), err, tc.wantError)
		})
	}
}
