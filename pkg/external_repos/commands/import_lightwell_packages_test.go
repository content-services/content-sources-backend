package commands

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/lightwell/rhlw"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/tang/pkg/tangy"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

func TestLightwellPackageForceRequest(t *testing.T) {
	original := config.Get().Options.LightwellPackageImportForceAt
	t.Cleanup(func() { config.Get().Options.LightwellPackageImportForceAt = original })

	config.Get().Options.LightwellPackageImportForceAt = ""
	got, err := lightwellPackageForceRequest()
	assert.NoError(t, err)
	assert.Empty(t, got)

	config.Get().Options.LightwellPackageImportForceAt = "  2026-10-09T13:00:00Z  "
	got, err = lightwellPackageForceRequest()
	assert.NoError(t, err)
	assert.Equal(t, "2026-10-09T13:00:00Z", got)

	config.Get().Options.LightwellPackageImportForceAt = "tomorrow"
	_, err = lightwellPackageForceRequest()
	assert.Error(t, err)
}

func TestParseLightwellImportEcosystems(t *testing.T) {
	got, err := parseLightwellImportEcosystems("")
	assert.NoError(t, err)
	assert.Nil(t, got)

	got, err = parseLightwellImportEcosystems(config.ContentTypePython)
	assert.NoError(t, err)
	assert.Equal(t, []string{config.ContentTypePython}, got)

	_, err = parseLightwellImportEcosystems("rpm")
	assert.Error(t, err)
}

func TestShouldImport(t *testing.T) {
	v := "/versions/5/"
	assert.True(t, shouldImport(&v, "/versions/4/", false))   // changed
	assert.False(t, shouldImport(&v, "/versions/5/", false))  // unchanged
	assert.True(t, shouldImport(&v, "/versions/5/", true))    // force
	assert.False(t, shouldImport(nil, "/versions/5/", false)) // nil current -> nothing to import
}

func TestMapMavenFlatPackageInputs(t *testing.T) {
	var calls int
	lookup := newMavenCentralLookup(context.Background(), nil, func(_ context.Context, _, artifactID, _ string) (handler.MavenCentralMetadata, error) {
		calls++
		if artifactID == "lib" {
			return handler.MavenCentralMetadata{Summary: "lib summary", Description: "lib summary"}, nil
		}
		return handler.MavenCentralMetadata{
			Summary:     "commons summary",
			Description: "commons summary",
			License:     "Apache-2.0",
			Author:      "Apache",
			ProjectURL:  "https://example.com/commons",
		}, nil
	})
	rows := []zest.MavenRepositoryFlatPackageResponse{
		{
			GroupId:     "org.apache",
			ArtifactId:  "commons",
			Version:     "1.2.3",
			LastUpdated: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			GroupId:     "org.apache",
			ArtifactId:  "commons",
			Version:     "1.2.3.rhlw-00001",
			LastUpdated: time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			GroupId:     "org.apache",
			ArtifactId:  "lib",
			Version:     "9.0",
			LastUpdated: time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC),
		},
	}

	got := mapMavenFlatPackageInputs(rows, lookup)
	assert.Len(t, got, 2)
	assert.Equal(t, "commons", got[0].Name)
	assert.Equal(t, "org.apache", got[0].Group)
	assert.Len(t, got[0].Versions, 2)
	assert.Equal(t, "1.2.3", got[0].Versions[0].Version)
	assert.Equal(t, "1.2.3.rhlw-00001", got[0].Versions[1].Version)
	upstream, release := rhlw.SplitVersion(got[0].Versions[1].Version)
	assert.Equal(t, "1.2.3", upstream)
	assert.Equal(t, "rhlw-00001", release)
	assert.Equal(t, "2020-02-01T00:00:00Z", got[0].Versions[1].PublishedAt)
	assert.Equal(t, "pkg:maven/org.apache/commons@1.2.3.rhlw-00001", got[0].Versions[1].Purl)
	assert.Equal(t, "", got[0].Versions[1].Release)
	assert.Same(t, got[0].Versions[0].Details, got[0].Versions[1].Details)
	if assert.NotNil(t, got[0].Versions[0].Details) {
		assert.Equal(t, "commons summary", got[0].Versions[0].Details.Summary)
		assert.Equal(t, "Apache", got[0].Versions[0].Details.Author)
		assert.Equal(t, "", got[0].Versions[0].Details.AuthorEmail)
	}
	assert.Equal(t, "lib", got[1].Name)
	assert.Equal(t, "org.apache", got[1].Group)
	assert.Equal(t, 2, calls)
}

func TestMavenCentralLookup(t *testing.T) {
	flat := zest.MavenRepositoryFlatPackageResponse{
		Description: "from pulp",
		Licenses: []zest.MavenPackageLicenseResponse{
			{Name: "Apache-2.0"},
			{Name: "MIT"},
		},
	}

	t.Run("one fetch per upstream", func(t *testing.T) {
		var calls int
		lookup := newMavenCentralLookup(context.Background(), nil, func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
			calls++
			return handler.MavenCentralMetadata{Summary: "from central", ProjectURL: "https://example.com"}, nil
		})
		first := lookup.details("org.apache", "commons", "1.2.3", flat)
		second := lookup.details("org.apache", "commons", "1.2.3", flat)
		assert.Equal(t, 1, calls)
		assert.Same(t, first, second)
	})

	t.Run("maven_packages row skips central", func(t *testing.T) {
		summary := "cached summary"
		license := "Apache-2.0"
		projectURL := "https://example.com/cached"
		author := "Apache"
		mockPackages := dao.NewMockMavenPackagesDao(t)
		mockPackages.On("Fetch", mock.Anything, "org.apache", "commons").Return(&models.MavenPackage{
			GroupID:    "org.apache",
			Name:       "commons",
			Summary:    &summary,
			License:    &license,
			ProjectURL: &projectURL,
			Author:     &author,
		}, nil).Once()
		var calls int
		lookup := newMavenCentralLookup(context.Background(), mockPackages, func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
			calls++
			return handler.MavenCentralMetadata{Summary: "from central"}, nil
		})
		first := lookup.details("org.apache", "commons", "1.2.3", flat)
		second := lookup.details("org.apache", "commons", "9.0", flat)
		assert.Equal(t, 0, calls)
		assert.Same(t, first, second)
		if assert.NotNil(t, first) {
			assert.Equal(t, "cached summary", first.Summary)
			assert.Equal(t, "cached summary", first.Description)
			assert.Equal(t, "Apache-2.0", first.License)
			assert.Equal(t, "https://example.com/cached", first.ProjectURL)
			assert.Equal(t, "Apache", first.Author)
			assert.Equal(t, "", first.AuthorEmail)
		}
	})

	t.Run("missing maven package fetches central", func(t *testing.T) {
		mockPackages := dao.NewMockMavenPackagesDao(t)
		mockPackages.On("Fetch", mock.Anything, "org.apache", "commons").Return(nil, nil).Once()
		var calls int
		lookup := newMavenCentralLookup(context.Background(), mockPackages, func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
			calls++
			return handler.MavenCentralMetadata{Summary: "from central"}, nil
		})
		first := lookup.details("org.apache", "commons", "1.2.3", flat)
		assert.Equal(t, 1, calls)
		assert.Equal(t, "from central", first.Summary)
	})

	t.Run("maven_packages read error falls back to central", func(t *testing.T) {
		mockPackages := dao.NewMockMavenPackagesDao(t)
		mockPackages.On("Fetch", mock.Anything, "org.apache", "commons").Return(nil, fmt.Errorf("db unavailable")).Once()
		var calls int
		lookup := newMavenCentralLookup(context.Background(), mockPackages, func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
			calls++
			return handler.MavenCentralMetadata{Summary: "from central"}, nil
		})
		first := lookup.details("org.apache", "commons", "1.2.3", flat)
		second := lookup.details("org.apache", "commons", "9.0", flat)
		assert.Equal(t, 2, calls)
		assert.Equal(t, "from central", first.Summary)
		assert.Equal(t, "from central", second.Summary)
	})

	t.Run("not found falls back to pulp", func(t *testing.T) {
		lookup := newMavenCentralLookup(context.Background(), nil, func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
			return handler.MavenCentralMetadata{}, fmt.Errorf("POM not found: https://example.com/missing.pom")
		})
		got := lookup.details("org.apache", "commons", "1.2.3", flat)
		if assert.NotNil(t, got) {
			assert.Equal(t, "from pulp", got.Summary)
			assert.Equal(t, "from pulp", got.Description)
			assert.Equal(t, "Apache-2.0, MIT", got.License)
			assert.Equal(t, "", got.Author)
			assert.Equal(t, "", got.ProjectURL)
		}
	})

	t.Run("other error writes empty details", func(t *testing.T) {
		lookup := newMavenCentralLookup(context.Background(), nil, func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
			return handler.MavenCentralMetadata{}, fmt.Errorf("connection refused")
		})
		got := lookup.details("org.apache", "commons", "1.2.3", flat)
		assert.Equal(t, &dao.LightwellPackageVersionDetailsInput{}, got)
	})
}

func TestMapNpmPackageInputs(t *testing.T) {
	resp := tangy.NpmPackageListResponse{
		Results: []tangy.NpmPackageListItem{{
			Name:           "@types/node",
			Versions:       []string{"20.0.0"},
			LatestVersions: []tangy.NpmVersionInfo{{Version: "20.0.0", CreatedAt: "2022-01-01T00:00:00Z"}},
		}},
	}
	got := mapNpmPackageInputs(resp)
	assert.Len(t, got, 1)
	assert.Equal(t, "node", got[0].Name)
	assert.Equal(t, "@types", got[0].Group)
	assert.Equal(t, "pkg:npm/%40types/node@20.0.0", got[0].Versions[0].Purl)
	assert.Nil(t, got[0].Versions[0].Details)
	_ = config.ContentTypeNpm
}

func TestImportRepo(t *testing.T) {
	tests := []struct {
		name               string
		repo               dao.LightwellRepoToImport
		force              bool
		repoHref           *string
		currentVersion     *string
		expectSyncCalled   bool
		expectUpdateCalled bool
		expectCount        bool
		storedCounts       [3]int
		countErr           error
		syncErr            bool
		expectErr          bool
		forceRequest       string
	}{
		{
			name: "unresolved - distribution not found",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-1",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/1/",
			},
			repoHref:           nil, // ResolveRepositoryFromBasePath returns nil
			expectSyncCalled:   false,
			expectUpdateCalled: false,
			expectErr:          false,
		},
		{
			name: "no-change - current version equals stored",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-2",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
			},
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/5/"), // same as last
			expectSyncCalled:   false,
			expectCount:        true,
			expectUpdateCalled: false,
			expectErr:          false,
		},
		{
			name: "no-change - recounts the mirror when stored counts differ",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-recount",
				RepositoryUUID:              "repo-recount",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
				PackageCount:                1,
				BuildCount:                  1,
				VersionCount:                1,
			},
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/5/"),
			expectSyncCalled:   false,
			expectCount:        true,
			storedCounts:       [3]int{2, 3, 2},
			expectUpdateCalled: false,
			expectErr:          false,
		},
		{
			name: "change - current version different from stored",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-3",
				RepositoryUUID:              "repo-3",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
			},
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/6/"), // different from last
			expectSyncCalled:   true,
			expectCount:        true,
			storedCounts:       [3]int{1, 1, 1},
			expectUpdateCalled: true,
			expectErr:          false,
		},
		{
			name: "force flag imports unchanged version",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-4",
				RepositoryUUID:              "repo-4",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
			},
			force:              true,
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/5/"),
			expectSyncCalled:   true,
			expectCount:        true,
			storedCounts:       [3]int{1, 1, 1},
			expectUpdateCalled: true,
			expectErr:          false,
		},
		{
			name: "sync failure does not record the force request",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-5",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
			},
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/5/"),
			expectSyncCalled:   true,
			expectUpdateCalled: false,
			syncErr:            true,
			expectErr:          true,
			forceRequest:       "2026-10-09T13:00:00Z",
		},
		{
			name: "new force request imports unchanged version",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-6",
				RepositoryUUID:              "repo-6",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
				PackageImportForcedAt:       "2026-10-09T12:00:00Z",
			},
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/5/"),
			expectSyncCalled:   true,
			expectCount:        true,
			storedCounts:       [3]int{1, 1, 1},
			expectUpdateCalled: true,
			forceRequest:       "2026-10-09T13:00:00Z",
		},
		{
			name: "count failure does not record the imported version",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-count-fail",
				RepositoryUUID:              "repo-count-fail",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
			},
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/6/"),
			expectSyncCalled:   true,
			expectCount:        true,
			countErr:           fmt.Errorf("count failed"),
			expectUpdateCalled: false,
			expectErr:          true,
		},
		{
			name: "completed force request does not import again",
			repo: dao.LightwellRepoToImport{
				RepoConfigUUID:              "uuid-7",
				OrgID:                       "org1",
				Name:                        "test-repo",
				ContentType:                 config.ContentTypeMaven,
				BasePath:                    "test/path",
				LastImportRepositoryVersion: "/versions/5/",
				PackageImportForcedAt:       "2026-10-09T13:00:00Z",
			},
			repoHref:           strPtr("/repo/href/"),
			currentVersion:     strPtr("/versions/5/"),
			expectSyncCalled:   false,
			expectCount:        true,
			expectUpdateCalled: false,
			forceRequest:       "2026-10-09T13:00:00Z",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			origLoad := loadMavenCentralMetadata
			t.Cleanup(func() { loadMavenCentralMetadata = origLoad })
			loadMavenCentralMetadata = func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
				return handler.MavenCentralMetadata{}, nil
			}

			mockPulpClient := pulp_client.NewMockPulpClient(t)
			mockRepoConfigDao := dao.NewMockRepositoryConfigDao(t)
			mockRepositoryDao := dao.NewMockRepositoryDao(t)
			mockLightwellPkgDao := dao.NewMockLightwellPackageDao(t)
			mockMavenPackages := dao.NewMockMavenPackagesDao(t)
			daoReg := &dao.DaoRegistry{
				RepositoryConfig: mockRepoConfigDao,
				Repository:       mockRepositoryDao,
				LightwellPackage: mockLightwellPkgDao,
				MavenPackages:    mockMavenPackages,
			}
			var callOrder []string

			// Mock ResolveRepositoryFromBasePath
			mockPulpClient.On("ResolveRepositoryFromBasePath", mock.Anything, tt.repo.BasePath).Return(tt.repoHref, nil)

			if tt.repoHref != nil {
				// Mock GetLatestVersionHref
				mockPulpClient.On("GetLatestVersionHref", mock.Anything, *tt.repoHref).Return(tt.currentVersion, nil)

				if tt.expectSyncCalled {
					mockResp := zest.PaginatedMavenRepositoryFlatPackageResponseList{
						Results: []zest.MavenRepositoryFlatPackageResponse{{
							GroupId:     "org.test",
							ArtifactId:  "test-artifact",
							Version:     "1.0",
							LastUpdated: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
						}},
						Count: 1,
					}
					mockPulpClient.On("ListMavenFlatPackages", mock.Anything, *tt.repoHref).Return(mockResp, nil)
					mockMavenPackages.On("Fetch", mock.Anything, "org.test", "test-artifact").Return(nil, nil)

					syncErr := error(nil)
					if tt.syncErr {
						syncErr = fmt.Errorf("sync failed")
					}
					mockLightwellPkgDao.On("SyncPackagesForRepository", mock.Anything, tt.repo.RepoConfigUUID, mock.Anything).
						Run(func(mock.Arguments) { callOrder = append(callOrder, "sync") }).
						Return(syncErr)

					if tt.expectUpdateCalled {
						mockRepoConfigDao.On("InternalOnly_UpdateLastImportRepositoryVersion", mock.Anything, tt.repo.RepoConfigUUID, *tt.currentVersion, tt.forceRequest).
							Run(func(mock.Arguments) { callOrder = append(callOrder, "version") }).
							Return(nil)
					}
				}
				if tt.expectCount {
					mockLightwellPkgDao.On("InternalOnlyCountStoredContent", mock.Anything, tt.repo.RepoConfigUUID).
						Run(func(mock.Arguments) { callOrder = append(callOrder, "count") }).
						Return(tt.storedCounts[0], tt.storedCounts[1], tt.storedCounts[2], tt.countErr)
					countsDiffer := tt.storedCounts[0] != tt.repo.PackageCount || tt.storedCounts[1] != tt.repo.BuildCount || tt.storedCounts[2] != tt.repo.VersionCount
					if tt.countErr == nil && countsDiffer {
						mockRepositoryDao.On("InternalOnly_UpdateCounts", mock.Anything, tt.repo.RepositoryUUID, tt.storedCounts[0], tt.storedCounts[1], tt.storedCounts[2]).
							Run(func(mock.Arguments) { callOrder = append(callOrder, "counts") }).
							Return(nil)
					}
				}
			}

			err := importRepo(context.Background(), daoReg, mockPulpClient, tt.repo, tt.force, tt.forceRequest)

			if tt.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}

			mockPulpClient.AssertExpectations(t)
			if tt.expectSyncCalled || tt.expectCount {
				mockLightwellPkgDao.AssertExpectations(t)
				mockRepoConfigDao.AssertExpectations(t)
				mockRepositoryDao.AssertExpectations(t)
			}
			if tt.name == "change - current version different from stored" {
				assert.Equal(t, []string{"sync", "count", "counts", "version"}, callOrder)
			}
		})
	}
}

func TestUnversionedMavenStateToken(t *testing.T) {
	ctx := context.Background()
	repoHref := "/repo/href/"
	updated := time.Date(2026, 12, 1, 21, 0, 36, 334486000, time.UTC)

	t.Run("packages present", func(t *testing.T) {
		mp := pulp_client.NewMockPulpClient(t)
		mp.On("GetMavenRepositoryMetrics", mock.Anything, repoHref).Return(zest.MavenRepositoryMetricsResponse{BuildCount: 7}, nil)
		mp.On("GetMavenNewestPackageLastUpdated", mock.Anything, repoHref).Return(updated, true, nil)
		got, err := unversionedMavenStateToken(ctx, mp, repoHref)
		assert.NoError(t, err)
		assert.Equal(t, "unversioned|7|"+updated.UTC().Format(time.RFC3339Nano), got)
	})

	t.Run("empty repo has a stable token", func(t *testing.T) {
		mp := pulp_client.NewMockPulpClient(t)
		mp.On("GetMavenRepositoryMetrics", mock.Anything, repoHref).Return(zest.MavenRepositoryMetricsResponse{BuildCount: 0}, nil)
		mp.On("GetMavenNewestPackageLastUpdated", mock.Anything, repoHref).Return(time.Time{}, false, nil)
		got, err := unversionedMavenStateToken(ctx, mp, repoHref)
		assert.NoError(t, err)
		assert.Equal(t, "unversioned|0|", got)
	})

	t.Run("metrics error propagates", func(t *testing.T) {
		mp := pulp_client.NewMockPulpClient(t)
		mp.On("GetMavenRepositoryMetrics", mock.Anything, repoHref).Return(zest.MavenRepositoryMetricsResponse{}, fmt.Errorf("boom"))
		_, err := unversionedMavenStateToken(ctx, mp, repoHref)
		assert.Error(t, err)
	})
}

func TestImportRepoUnversioned(t *testing.T) {
	origLoad := loadMavenCentralMetadata
	t.Cleanup(func() { loadMavenCentralMetadata = origLoad })
	loadMavenCentralMetadata = func(context.Context, string, string, string) (handler.MavenCentralMetadata, error) {
		return handler.MavenCentralMetadata{}, nil
	}

	repoHref := "/repo/href/"
	updated := time.Date(2026, 12, 1, 21, 0, 36, 334486000, time.UTC)
	token := "unversioned|7|" + updated.UTC().Format(time.RFC3339Nano)

	type mocks struct {
		pulp *pulp_client.MockPulpClient
		rc   *dao.MockRepositoryConfigDao
		repo *dao.MockRepositoryDao
		lw   *dao.MockLightwellPackageDao
		mvn  *dao.MockMavenPackagesDao
		reg  *dao.DaoRegistry
	}
	newMocks := func(t *testing.T) mocks {
		m := mocks{
			pulp: pulp_client.NewMockPulpClient(t),
			rc:   dao.NewMockRepositoryConfigDao(t),
			repo: dao.NewMockRepositoryDao(t),
			lw:   dao.NewMockLightwellPackageDao(t),
			mvn:  dao.NewMockMavenPackagesDao(t),
		}
		m.reg = &dao.DaoRegistry{
			RepositoryConfig: m.rc,
			Repository:       m.repo,
			LightwellPackage: m.lw,
			MavenPackages:    m.mvn,
		}
		return m
	}
	// expectTokenBuild wires the two calls that build the unversioned Maven token (build_count = 7, newest = updated).
	expectTokenBuild := func(m mocks) {
		m.pulp.On("GetMavenRepositoryMetrics", mock.Anything, repoHref).Return(zest.MavenRepositoryMetricsResponse{BuildCount: 7}, nil)
		m.pulp.On("GetMavenNewestPackageLastUpdated", mock.Anything, repoHref).Return(updated, true, nil)
	}
	// expectFetchAndSync wires the repo-scoped flat fetch and the mirror sync.
	expectFetchAndSync := func(m mocks, repoConfigUUID string) {
		m.pulp.On("ListMavenFlatPackages", mock.Anything, repoHref).Return(zest.PaginatedMavenRepositoryFlatPackageResponseList{
			Results: []zest.MavenRepositoryFlatPackageResponse{{
				GroupId:     "org.test",
				ArtifactId:  "test-artifact",
				Version:     "1.0",
				LastUpdated: updated,
			}},
			Count: 1,
		}, nil)
		m.mvn.On("Fetch", mock.Anything, "org.test", "test-artifact").Return(nil, nil)
		m.lw.On("SyncPackagesForRepository", mock.Anything, repoConfigUUID, mock.Anything).Return(nil)
	}
	// expectCounts wires the post-import recount; counts match stored so no UpdateCounts is expected.
	expectCountsUnchanged := func(m mocks, repoConfigUUID string) {
		m.lw.On("InternalOnlyCountStoredContent", mock.Anything, repoConfigUUID).Return(1, 1, 1, nil)
	}

	mavenRepo := func(uuid string) dao.LightwellRepoToImport {
		return dao.LightwellRepoToImport{
			RepoConfigUUID: uuid,
			RepositoryUUID: "repo-" + uuid,
			OrgID:          "org1",
			Name:           "unv-repo",
			ContentType:    config.ContentTypeMaven,
			BasePath:       "test/path",
			PackageCount:   1,
			BuildCount:     1,
			VersionCount:   1,
		}
	}

	t.Run("first import of an unversioned maven repo stamps the token", func(t *testing.T) {
		m := newMocks(t)
		repo := mavenRepo("uuid-u1")
		repo.LastImportRepositoryVersion = ""
		m.pulp.On("ResolveRepositoryFromBasePath", mock.Anything, repo.BasePath).Return(&repoHref, nil)
		m.pulp.On("GetLatestVersionHref", mock.Anything, repoHref).Return(strPtr(""), nil)
		expectTokenBuild(m)
		expectFetchAndSync(m, repo.RepoConfigUUID)
		expectCountsUnchanged(m, repo.RepoConfigUUID)
		m.rc.On("InternalOnly_UpdateLastImportRepositoryVersion", mock.Anything, repo.RepoConfigUUID, token, "").Return(nil)

		assert.NoError(t, importRepo(context.Background(), m.reg, m.pulp, repo, false, ""))
	})

	t.Run("unchanged token skips the import", func(t *testing.T) {
		m := newMocks(t)
		repo := mavenRepo("uuid-u2")
		repo.LastImportRepositoryVersion = token // already imported this state
		m.pulp.On("ResolveRepositoryFromBasePath", mock.Anything, repo.BasePath).Return(&repoHref, nil)
		m.pulp.On("GetLatestVersionHref", mock.Anything, repoHref).Return(strPtr(""), nil)
		expectTokenBuild(m)
		expectCountsUnchanged(m, repo.RepoConfigUUID)

		assert.NoError(t, importRepo(context.Background(), m.reg, m.pulp, repo, false, ""))
	})

	t.Run("changed token triggers a re-import", func(t *testing.T) {
		m := newMocks(t)
		repo := mavenRepo("uuid-u3")
		repo.LastImportRepositoryVersion = "unversioned|6|2026-11-01T00:00:00Z" // older state
		m.pulp.On("ResolveRepositoryFromBasePath", mock.Anything, repo.BasePath).Return(&repoHref, nil)
		m.pulp.On("GetLatestVersionHref", mock.Anything, repoHref).Return(strPtr(""), nil)
		expectTokenBuild(m)
		expectFetchAndSync(m, repo.RepoConfigUUID)
		expectCountsUnchanged(m, repo.RepoConfigUUID)
		m.rc.On("InternalOnly_UpdateLastImportRepositoryVersion", mock.Anything, repo.RepoConfigUUID, token, "").Return(nil)

		assert.NoError(t, importRepo(context.Background(), m.reg, m.pulp, repo, false, ""))
	})

	t.Run("force re-imports an unchanged unversioned repo", func(t *testing.T) {
		m := newMocks(t)
		repo := mavenRepo("uuid-u4")
		repo.LastImportRepositoryVersion = token // unchanged, but forced
		m.pulp.On("ResolveRepositoryFromBasePath", mock.Anything, repo.BasePath).Return(&repoHref, nil)
		m.pulp.On("GetLatestVersionHref", mock.Anything, repoHref).Return(strPtr(""), nil)
		expectTokenBuild(m)
		expectFetchAndSync(m, repo.RepoConfigUUID)
		expectCountsUnchanged(m, repo.RepoConfigUUID)
		m.rc.On("InternalOnly_UpdateLastImportRepositoryVersion", mock.Anything, repo.RepoConfigUUID, token, "").Return(nil)

		assert.NoError(t, importRepo(context.Background(), m.reg, m.pulp, repo, true, ""))
	})

	t.Run("unversioned non-maven repo is skipped with counts kept current", func(t *testing.T) {
		m := newMocks(t)
		repo := mavenRepo("uuid-u5")
		repo.ContentType = config.ContentTypePython
		repo.LastImportRepositoryVersion = ""
		m.pulp.On("ResolveRepositoryFromBasePath", mock.Anything, repo.BasePath).Return(&repoHref, nil)
		m.pulp.On("GetLatestVersionHref", mock.Anything, repoHref).Return(strPtr(""), nil)
		// No metrics / newest / fetch / sync / stamp calls: it must bail out before building a token.
		expectCountsUnchanged(m, repo.RepoConfigUUID)

		assert.NoError(t, importRepo(context.Background(), m.reg, m.pulp, repo, false, ""))
	})
}

func strPtr(s string) *string {
	return &s
}
