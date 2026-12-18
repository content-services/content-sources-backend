package external_repos

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
)

const coprCatalogFixturePath = "test_files/copr_catalog_fixture.json"

type CoprCatalogImporterSuite struct {
	suite.Suite
}

func TestCoprCatalogImporterSuite(t *testing.T) {
	suite.Run(t, new(CoprCatalogImporterSuite))
}

// coprUpsertCall records one InternalOnly_UpsertCoprCatalogRepo call for assertions.
type coprUpsertCall struct {
	request       api.RepositoryRequest
	coprProjectID string
	coprChroot    string
}

// newTestServer serves body (or the fixture file, if body is nil) over HTTP.
func (s *CoprCatalogImporterSuite) newTestServer(body []byte) *httptest.Server {
	if body == nil {
		var err error
		body, err = os.ReadFile(coprCatalogFixturePath)
		s.Require().NoError(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	s.T().Cleanup(server.Close)
	return server
}

// newImporter builds an importer pointed at serverURL, with a mock DAO capturing every
// InternalOnly_UpsertCoprCatalogRepo call into calls.
func (s *CoprCatalogImporterSuite) newImporter(serverURL string, calls *[]coprUpsertCall) *CoprCatalogImporter {
	mockDao := dao.NewMockRepositoryConfigDao(s.T())
	mockDao.EXPECT().
		InternalOnly_UpsertCoprCatalogRepo(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, request api.RepositoryRequest, coprProjectID string, coprChroot string) (*api.RepositoryResponse, error) {
			*calls = append(*calls, coprUpsertCall{request: request, coprProjectID: coprProjectID, coprChroot: coprChroot})
			return &api.RepositoryResponse{UUID: coprProjectID + "|" + coprChroot}, nil
		}).
		Maybe()

	return &CoprCatalogImporter{
		daoReg:     &dao.DaoRegistry{RepositoryConfig: mockDao},
		httpClient: http.DefaultClient,
		url:        serverURL,
	}
}

func callByProjectChroot(calls []coprUpsertCall, coprProjectID, coprChroot string) (coprUpsertCall, bool) {
	for _, c := range calls {
		if c.coprProjectID == coprProjectID && c.coprChroot == coprChroot {
			return c, true
		}
	}
	return coprUpsertCall{}, false
}

func (s *CoprCatalogImporterSuite) TestLoadAndSave_Fixture() {
	var calls []coprUpsertCall
	server := s.newTestServer(nil)
	importer := s.newImporter(server.URL, &calls)

	err := importer.LoadAndSave(context.Background())

	// The i386 architecture on the WidgetCo repo is invalid and must surface as an error without
	// aborting the rest of the import.
	s.Require().Error(err)
	s.ErrorContains(err, "i386")
	s.ErrorContains(err, "invalid architecture")

	// Published, stable-stream, major-version rows only: widgets-core-rhel-10 (x86_64, aarch64;
	// custom chroots), widgets-extra-rhel-10 (aarch64 only), widgetco-rpms-el10 (x86_64, s390x,
	// ppc64le -- i386 excluded). acme-gadgets (unpublished group), the *-candidate repo,
	// staging-only (staging stream), and widgetco-rpms-el10.2 (minor version) contribute nothing.
	s.Len(calls, 6)

	// Custom chroot: the catalog's facets.rhel is the only version source for these.
	widgetsX8664, ok := callByProjectChroot(calls, "@partner-repos-acme/widgets-core-rhel-10", "custom-1-x86_64")
	s.Require().True(ok, "expected a call for widgets-core-rhel-10 x86_64")
	s.Equal("Widgets Core for RHEL 10 x86_64", *widgetsX8664.request.Name)
	s.Equal([]string{"10"}, *widgetsX8664.request.DistributionVersions)
	s.Equal("x86_64", *widgetsX8664.request.DistributionArch)
	s.Equal(config.OriginUpload, *widgetsX8664.request.Origin)
	// Retired key (no locations) excluded; both remaining keys' locations include RHEL 10, in
	// declaration order, covering the array form ("rhel": ["9","10"]) and the string-per-location
	// form ("rhel": "9" / "rhel": "10" as separate entries).
	s.Equal("FAKE-ARMOR-ARRAY-9-10\nFAKE-ARMOR-STRING-SPLIT", *widgetsX8664.request.GpgKey)

	widgetsAarch64, ok := callByProjectChroot(calls, "@partner-repos-acme/widgets-core-rhel-10", "custom-1-aarch64")
	s.Require().True(ok)
	s.Equal("Widgets Core for RHEL 10 aarch64", *widgetsAarch64.request.Name)

	// No stream facet at all is treated as stable, not excluded.
	widgetsExtra, ok := callByProjectChroot(calls, "@partner-repos-acme/widgets-extra-rhel-10", "rhel-10-aarch64")
	s.Require().True(ok, "expected a call for widgets-extra-rhel-10 (missing stream facet treated as stable)")
	s.Equal("Widgets Extra for RHEL 10 aarch64", *widgetsExtra.request.Name)

	// A partner declared flat, without groups: the partner itself is the group.
	widgetco, ok := callByProjectChroot(calls, "@widgetco/widgetco-rpms-el10", "rhel-10-x86_64")
	s.Require().True(ok)
	s.Equal("WidgetCo RPMs for RHEL 10 x86_64", *widgetco.request.Name)
	s.Equal([]string{"10"}, *widgetco.request.DistributionVersions)
	s.Equal("FAKE-ARMOR-WIDGETCO", *widgetco.request.GpgKey)

	_, ok = callByProjectChroot(calls, "@widgetco/widgetco-rpms-el10", "rhel-10-s390x")
	s.True(ok)
	_, ok = callByProjectChroot(calls, "@widgetco/widgetco-rpms-el10", "rhel-10-ppc64le")
	s.True(ok)

	_, ok = callByProjectChroot(calls, "@partner-repos-acme/gadgets-rhel-10", "rhel-10-x86_64")
	s.False(ok, "unpublished group must not be imported")
	_, ok = callByProjectChroot(calls, "@partner-repos-acme/widgets-core-rhel-10-candidate", "custom-1-x86_64")
	s.False(ok, "candidate stream must not be imported")
	_, ok = callByProjectChroot(calls, "@widgetco/widgetco-rpms-el10", "rhel-10-i386")
	s.False(ok, "invalid architecture must not be imported")
	_, ok = callByProjectChroot(calls, "@staging-only/staging-only-rhel-10-stg", "rhel-10-x86_64")
	s.False(ok, "staging stream must not be imported")
	for _, call := range calls {
		s.NotEqual("@widgetco/widgetco-rpms-el10.2", call.coprProjectID,
			"a repository built for a RHEL minor version must not be imported")
	}
}

func (s *CoprCatalogImporterSuite) TestSchemaVersionMismatch() {
	body, err := json.Marshal(map[string]any{"schema_version": 2, "partners": []any{}})
	s.Require().NoError(err)
	server := s.newTestServer(body)
	var calls []coprUpsertCall
	importer := s.newImporter(server.URL, &calls)

	err = importer.LoadAndSave(context.Background())
	s.ErrorContains(err, "schema_version")
	s.Empty(calls)
}

func (s *CoprCatalogImporterSuite) TestMalformedRepositoryURL() {
	body, err := json.Marshal(map[string]any{
		"schema_version": 1,
		"partners": []map[string]any{
			{
				"id":        "broken",
				"name":      "Broken",
				"published": true,
				"repositories": []map[string]any{
					{
						"id":   "broken-repo",
						"name": "Broken Repo",
						// No @owner/project path at all.
						"url":           "https://fixtures.example.com/partner-repositories/not-a-project/",
						"facets":        map[string]string{"rhel": "9", "stream": "stable"},
						"architectures": []map[string]string{{"name": "x86_64", "url": "https://fixtures.example.com/partner-repositories/not-a-project/rhel-9-x86_64/"}},
					},
				},
			},
		},
	})
	s.Require().NoError(err)
	server := s.newTestServer(body)
	var calls []coprUpsertCall
	importer := s.newImporter(server.URL, &calls)

	err = importer.LoadAndSave(context.Background())
	s.ErrorContains(err, "owner")
	s.Empty(calls)
}

func coprTestRepo(id, name, rhel string, arches ...string) map[string]any {
	repoURL := "https://fixtures.example.com/partner-repositories/@coprtest/" + id + "/"
	architectures := []map[string]string{}
	for _, arch := range arches {
		architectures = append(architectures, map[string]string{"name": arch, "url": repoURL + "custom-1-" + arch + "/"})
	}
	return map[string]any{
		"id": id, "name": name, "url": repoURL,
		"facets": map[string]any{"rhel": rhel, "stream": "stable"}, "architectures": architectures,
	}
}

func (s *CoprCatalogImporterSuite) coprTestCatalog(repos ...map[string]any) []byte {
	body, err := json.Marshal(map[string]any{
		"schema_version": 1,
		"partners": []map[string]any{{
			"id": "coprtest", "name": "Copr Test", "published": true, "repositories": repos,
		}},
	})
	s.Require().NoError(err)
	return body
}

func (s *CoprCatalogImporterSuite) TestSkipsMinorRHELVersions() {
	var calls []coprUpsertCall
	body := s.coprTestCatalog(
		coprTestRepo("widgets-el10", "Widgets for RHEL 10", "10", "x86_64"),
		coprTestRepo("widgets-el10.2", "Widgets for RHEL 10.2", "10.2", "x86_64", "aarch64"),
		coprTestRepo("gadgets-el9.4", "Gadgets for RHEL 9.4", "9.4", "x86_64"),
		coprTestRepo("gadgets-el9", "Gadgets for RHEL 9", "9", "x86_64"),
	)
	server := s.newTestServer(body)
	importer := s.newImporter(server.URL, &calls)

	// skipped quietly: a minor version is catalog content we don't model, not bad data
	s.Require().NoError(importer.LoadAndSave(context.Background()))

	imported := []string{}
	for _, call := range calls {
		imported = append(imported, call.coprProjectID)
		s.NotContains((*call.request.DistributionVersions)[0], ".")
	}
	sort.Strings(imported)
	s.Equal([]string{"@coprtest/gadgets-el9", "@coprtest/widgets-el10"}, imported)
}

func (s *CoprCatalogImporterSuite) TestIsMinorRHELVersion() {
	s.False(isMinorRHELVersion("10"))
	s.False(isMinorRHELVersion("9"))
	s.True(isMinorRHELVersion("10.2"))
	s.True(isMinorRHELVersion("9.4"))
}

func (s *CoprCatalogImporterSuite) TestFetchFailure() {
	var calls []coprUpsertCall
	// Nothing listens here; the request must fail outright.
	importer := s.newImporter("http://127.0.0.1:0", &calls)

	err := importer.LoadAndSave(context.Background())
	s.ErrorContains(err, "fetch Copr partner-repositories catalog")
	s.Empty(calls)
}

func (s *CoprCatalogImporterSuite) TestParseCoprOwnerProject() {
	owner, project, err := parseCoprOwnerProject("https://fixtures.example.com/partner-repositories/@partner-repos-acme/widgets-core-rhel-10/")
	s.Require().NoError(err)
	s.Equal("@partner-repos-acme", owner)
	s.Equal("widgets-core-rhel-10", project)

	_, _, err = parseCoprOwnerProject("https://fixtures.example.com/partner-repositories/not-at-sign/")
	s.ErrorContains(err, "'@'")

	_, _, err = parseCoprOwnerProject("https://fixtures.example.com/")
	s.ErrorContains(err, "@owner/project")
}

func (s *CoprCatalogImporterSuite) TestParseCoprChroot() {
	chroot, err := parseCoprChroot(
		"https://fixtures.example.com/partner-repositories/@partner-repos-acme/widgets-core-rhel-10/",
		"https://fixtures.example.com/partner-repositories/@partner-repos-acme/widgets-core-rhel-10/custom-1-x86_64/",
	)
	s.Require().NoError(err)
	s.Equal("custom-1-x86_64", chroot)

	_, err = parseCoprChroot(
		"https://fixtures.example.com/partner-repositories/@partner-repos-acme/widgets-core-rhel-10/",
		"https://fixtures.example.com/partner-repositories/@partner-repos-acme/widgets-core-rhel-10/",
	)
	s.ErrorContains(err, "single chroot segment")

	_, err = parseCoprChroot(
		"https://fixtures.example.com/partner-repositories/@partner-repos-acme/widgets-core-rhel-10/",
		"https://fixtures.example.com/partner-repositories/@other-owner/other-project/custom-1-x86_64/",
	)
	s.ErrorContains(err, "not nested under")
}

func (s *CoprCatalogImporterSuite) TestCoprCatalogGpgKey() {
	keys := []coprCatalogKey{
		{Name: "retired", Armor: "RETIRED-ARMOR"},
		{Name: "array", Armor: "ARRAY-ARMOR", Locations: []coprCatalogKeyLocation{{Path: "p1", RHEL: coprStringOrStrings{"9", "10"}}}},
		{Name: "split", Armor: "SPLIT-ARMOR", Locations: []coprCatalogKeyLocation{{Path: "p2", RHEL: coprStringOrStrings{"9"}}, {Path: "p3", RHEL: coprStringOrStrings{"10"}}}},
	}

	// Both the array-form key (["9","10"]) and the split-location key (one location per version)
	// have a location for RHEL 10 and RHEL 9; RHEL 8 matches neither, and the retired key with no
	// locations never matches anything.
	s.Equal("ARRAY-ARMOR\nSPLIT-ARMOR", coprCatalogGpgKey(keys, "10"))
	s.Equal("ARRAY-ARMOR\nSPLIT-ARMOR", coprCatalogGpgKey(keys, "9"))
	s.Equal("", coprCatalogGpgKey(keys, "8"))
}

func (s *CoprCatalogImporterSuite) TestCoprStringOrStrings_UnmarshalJSON() {
	var single coprStringOrStrings
	s.Require().NoError(json.Unmarshal([]byte(`"9"`), &single))
	s.Equal(coprStringOrStrings{"9"}, single)

	var multiple coprStringOrStrings
	s.Require().NoError(json.Unmarshal([]byte(`["9", "10"]`), &multiple))
	s.Equal(coprStringOrStrings{"9", "10"}, multiple)

	var invalid coprStringOrStrings
	s.Error(json.Unmarshal([]byte(`42`), &invalid))
}

func (s *CoprCatalogImporterSuite) TestNormalizedGroups() {
	published := true
	nested := coprCatalogPartner{
		ID:     "nested",
		Groups: []coprCatalogGroup{{ID: "g1", Published: &published}},
	}
	s.Equal([]coprCatalogGroup{{ID: "g1", Published: &published}}, nested.normalizedGroups())

	flat := coprCatalogPartner{ID: "flat", Name: "Flat", GroupBy: "rhel", Published: &published}
	groups := flat.normalizedGroups()
	s.Require().Len(groups, 1)
	s.Equal("flat", groups[0].ID)
	s.Equal("Flat", groups[0].Name)
	s.Same(&published, groups[0].Published)
}
