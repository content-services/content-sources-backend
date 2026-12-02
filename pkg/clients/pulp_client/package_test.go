package pulp_client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/config"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListVersionPackagesWithFilters(t *testing.T) {
	var requestQuery url.Values
	var requestPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestPath = r.URL.Path
		requestQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]interface{}{
			"count": 1,
			"results": []map[string]string{{
				"name":    "test-package",
				"arch":    "x86_64",
				"version": "1.2.3",
				"release": "4.el9",
				"epoch":   "2",
				"sha256":  "checksum",
				"summary": "test summary",
			}},
		}); err != nil {
			t.Errorf("failed to encode Pulp response: %v", err)
		}
	}))
	defer server.Close()

	configurePackageTest(t, server.URL)

	packages, total, err := GetPulpClientWithDomain("owner-domain").ListVersionPackagesWithFilters(
		context.Background(),
		"/pulp/api/v3/repositories/rpm/versions/1/",
		7,
		25,
		`test "package"`,
		[]string{"-name", "arch"},
	)

	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, packages, 1)
	assert.Equal(t, "test-package", packages[0].GetName())
	assert.Equal(t, "checksum", packages[0].GetSha256())
	assert.Equal(t, "/api/pulp/owner-domain/api/v3/content/rpm/packages/", requestPath)
	assert.Equal(t, "7", requestQuery.Get("offset"))
	assert.Equal(t, "25", requestQuery.Get("limit"))
	assert.Equal(t, "/pulp/api/v3/repositories/rpm/versions/1/", requestQuery.Get("repository_version"))
	assert.Equal(t, "-name,arch", requestQuery.Get("ordering"))
	assert.Equal(t, `test "package"`, requestQuery.Get("name__contains"))
	assert.ElementsMatch(t, RpmFields, requestQuery["fields"])
}

func TestListContentSearchPackages(t *testing.T) {
	versions := []string{
		"/api/pulp/owner/api/v3/repositories/rpm/rpm/a/versions/1/",
		"/api/pulp/redhat/api/v3/repositories/rpm/rpm/b/versions/2/",
	}
	// Pulp's full, filtered result: the same NEVRA in two distinct content units, plus a newer build.
	rows := []zest.ContentViewPackageResponse{
		{PulpHref: zest.PtrString("/api/pulp/redhat/api/v3/content/rpm/packages/a/"), Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0"},
		{PulpHref: zest.PtrString("/api/pulp/owner/api/v3/content/rpm/packages/b/"), Name: "redhat-release", Version: "9.4", Release: "0.4.el9", Arch: "x86_64", Epoch: "0"},
		{PulpHref: zest.PtrString("/api/pulp/redhat/api/v3/content/rpm/packages/c/"), Name: "redhat-release", Version: "9.5", Release: "0.1.el9", Arch: "x86_64", Epoch: "0"},
	}
	for _, tc := range []struct {
		name          string
		search        string
		offset, limit int
		wantLimit     string
		wantRows      []zest.ContentViewPackageResponse
	}{
		{name: "sends the prefix search, page and all versions", search: "Red", offset: 1, limit: 2, wantLimit: "2", wantRows: rows[1:3]},
		{name: "omits an empty search", limit: 10, wantLimit: "10", wantRows: rows},
		{name: "caps the limit at the Pulp maximum", limit: 1500, wantLimit: "1000", wantRows: rows},
		{name: "offset past the end", offset: 10, limit: 5, wantLimit: "5", wantRows: []zest.ContentViewPackageResponse{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				query := r.URL.Query()
				assert.Equal(t, "/api/pulp/owner/api/v3/rpm/content-search/packages/", r.URL.Path)
				assert.Equal(t, versions, query["repository_version"])
				// search is the case-insensitive prefix filter; name would be an exact match.
				assert.False(t, query.Has("name"))
				assert.Equal(t, tc.search != "", query.Has("search"))
				assert.Equal(t, tc.search, query.Get("search"))
				assert.Equal(t, strconv.Itoa(tc.offset), query.Get("offset"))
				assert.Equal(t, tc.wantLimit, query.Get("limit"))
				limit, err := strconv.Atoi(query.Get("limit"))
				require.NoError(t, err)
				start := min(tc.offset, len(rows))
				end := min(start+limit, len(rows))
				w.Header().Set("Content-Type", "application/json")
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]interface{}{
					"count": len(rows), "results": rows[start:end],
				}))
			}))
			defer server.Close()
			pulpConfig := config.Get().Clients.Pulp
			config.Get().Clients.Pulp.Server = server.URL
			config.Get().Clients.Pulp.Username = "test-user"
			config.Get().Clients.Pulp.Password = "test-password"
			config.Get().Clients.Pulp.CACert = ""
			config.Get().Clients.Pulp.CACertPath = ""
			config.Get().Clients.Pulp.Proxy = ""
			t.Cleanup(func() { config.Get().Clients.Pulp = pulpConfig })

			packages, total, err := GetPulpClientWithDomain("owner").ListContentSearchPackages(context.Background(), versions, tc.search, tc.offset, tc.limit)

			require.NoError(t, err)
			assert.Equal(t, 1, calls)
			assert.Equal(t, len(rows), total)
			require.Len(t, packages, len(tc.wantRows))
			for i, expected := range tc.wantRows {
				assert.Equal(t, expected.GetPulpHref(), packages[i].GetPulpHref())
				assert.Equal(t, expected.Name, packages[i].Name)
				assert.Equal(t, expected.Version, packages[i].Version)
			}
		})
	}
}

func TestListContentSearchPackagesErrors(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, "pulp failure", http.StatusInternalServerError)
	}))
	defer server.Close()
	pulpConfig := config.Get().Clients.Pulp
	config.Get().Clients.Pulp.Server = server.URL
	config.Get().Clients.Pulp.Username = "test-user"
	config.Get().Clients.Pulp.Password = "test-password"
	config.Get().Clients.Pulp.CACert = ""
	config.Get().Clients.Pulp.CACertPath = ""
	config.Get().Clients.Pulp.Proxy = ""
	t.Cleanup(func() { config.Get().Clients.Pulp = pulpConfig })
	client := GetPulpClientWithDomain("owner")

	// Nothing to list makes no request.
	packages, total, err := client.ListContentSearchPackages(context.Background(), nil, "", 0, 100)
	require.NoError(t, err)
	assert.Empty(t, packages)
	assert.Zero(t, total)
	assert.Zero(t, calls)

	_, _, err = client.ListContentSearchPackages(context.Background(), []string{"/version/1/"}, "", 0, 100)
	require.ErrorContains(t, err, "pulp failure")
	assert.Equal(t, 1, calls)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = client.ListContentSearchPackages(ctx, []string{"/version/1/"}, "", 0, 100)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, calls)
}

func TestListVersionPackagesWithFiltersWithoutOptionalFilters(t *testing.T) {
	var requestQuery url.Values
	var requestPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestPath = r.URL.Path
		requestQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]interface{}{
			"count":   0,
			"results": []map[string]string{},
		}); err != nil {
			t.Errorf("failed to encode Pulp response: %v", err)
		}
	}))
	defer server.Close()

	configurePackageTest(t, server.URL)

	packages, total, err := GetPulpClientWithDomain("owner-domain").ListVersionPackagesWithFilters(
		context.Background(),
		"/pulp/api/v3/repositories/rpm/versions/1/",
		0,
		100,
		"",
		nil,
	)

	require.NoError(t, err)
	assert.Equal(t, 0, total)
	assert.Empty(t, packages)
	assert.Equal(t, "/api/pulp/owner-domain/api/v3/content/rpm/packages/", requestPath)
	assert.Equal(t, "0", requestQuery.Get("offset"))
	assert.Equal(t, "100", requestQuery.Get("limit"))
	assert.Equal(t, "/pulp/api/v3/repositories/rpm/versions/1/", requestQuery.Get("repository_version"))
	assert.False(t, requestQuery.Has("ordering"))
	assert.False(t, requestQuery.Has("name__contains"))
	assert.ElementsMatch(t, RpmFields, requestQuery["fields"])
}

func TestListVersionPackagesWithFiltersReturnsPulpError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "pulp failure", http.StatusInternalServerError)
	}))
	defer server.Close()

	configurePackageTest(t, server.URL)

	_, _, err := GetPulpClientWithDomain("owner-domain").ListVersionPackagesWithFilters(
		context.Background(), "/pulp/version/1", 0, 100, "", nil,
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "pulp failure")
}

func TestSearchVersionPackageNames(t *testing.T) {
	versions := []string{
		"/api/pulp/owner/api/v3/repositories/rpm/rpm/a/versions/1/",
		"/api/pulp/redhat/api/v3/repositories/rpm/rpm/b/versions/2/",
	}
	packages := []zest.ContentViewPackageNameResponse{
		{Name: "postgresql", Summary: "PostgreSQL client"},
		{Name: "postgresql-server", Summary: "PostgreSQL server"},
	}
	for _, tc := range []struct {
		name      string
		search    string
		limit     int
		wantLimit int
		total     int
		results   []zest.ContentViewPackageNameResponse
		wantError string
	}{
		{
			name:   "forwards the prefix search and dated limit in one request",
			search: "Postgres & friends", limit: 500, wantLimit: 500, total: 501, results: packages,
		},
		{
			name:  "caps an oversized limit and omits an empty search",
			limit: 1001, wantLimit: 1000, total: 2, results: packages,
		},
		{
			name:   "no matches",
			search: "missing", limit: 100, wantLimit: 100, results: []zest.ContentViewPackageNameResponse{},
		},
		{
			name:  "returns the Pulp error",
			limit: 100, wantLimit: 100, wantError: "search failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				query := r.URL.Query()
				assert.Equal(t, "/api/pulp/owner/api/v3/rpm/content-search/package-names/", r.URL.Path)
				assert.Equal(t, versions, query["repository_version"])
				assert.Equal(t, strconv.Itoa(tc.wantLimit), query.Get("limit"))
				assert.False(t, query.Has("offset"))
				assert.False(t, query.Has("name"))
				assert.Equal(t, tc.search, query.Get("search"))
				assert.Equal(t, tc.search != "", query.Has("search"))
				if tc.wantError != "" {
					http.Error(w, tc.wantError, http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]interface{}{
					"count": tc.total, "results": tc.results,
				}))
			}))
			defer server.Close()
			configurePackageTest(t, server.URL)

			results, err := GetPulpClientWithDomain("owner").SearchVersionPackageNames(context.Background(), versions, tc.search, tc.limit)

			assert.Equal(t, 1, calls)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				assert.Nil(t, results)
				return
			}
			require.NoError(t, err)
			require.Len(t, results, len(tc.results))
			for i, expected := range tc.results {
				assert.Equal(t, expected.Name, results[i].Name)
				assert.Equal(t, expected.Summary, results[i].Summary)
			}
		})
	}
}

func TestSearchVersionPackageNamesEmptyInput(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("empty input should not make an HTTP request")
	}))
	defer server.Close()
	configurePackageTest(t, server.URL)
	client := GetPulpClientWithDomain("owner")
	for _, tc := range []struct {
		name     string
		versions []string
		limit    int
	}{
		{name: "no versions", limit: 100},
		{name: "zero limit", versions: []string{"/version/1/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			packages, err := client.SearchVersionPackageNames(context.Background(), tc.versions, "", tc.limit)
			require.NoError(t, err)
			assert.Empty(t, packages)
		})
	}
}

func configurePackageTest(t *testing.T, serverURL string) {
	t.Helper()
	original := config.Get().Clients.Pulp
	t.Cleanup(func() { config.Get().Clients.Pulp = original })
	config.Get().Clients.Pulp.Server = serverURL
	config.Get().Clients.Pulp.Username = "test-user"
	config.Get().Clients.Pulp.Password = "test-password"
	config.Get().Clients.Pulp.CACert = ""
	config.Get().Clients.Pulp.CACertPath = ""
	config.Get().Clients.Pulp.Proxy = ""
}
