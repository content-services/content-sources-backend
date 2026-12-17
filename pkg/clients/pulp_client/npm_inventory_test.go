package pulp_client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	npmTestBase     = "javascript/remediated"
	npmTestSnapshot = "/api/pulp/lightwell/api/v3/repositories/npm/npm/repository/versions/4/"
	npmTestContent  = "/api/pulp/lightwell/api/v3/content/npm/packages/"
	npmTestStored   = "/api/pulp/lightwell/api/v3/content/"
	npmTestCore     = "/api/pulp/lightwell/api/v3/artifacts/"
)

func npmInventoryRow(name, version, id, relative string) map[string]any {
	return map[string]any{"pulp_href": npmTestContent + id + "/", "name": name, "version": version, "relative_path": relative}
}

func serveNpmFileMapping(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if r.URL.Path != "/api/pulp/lightwell/api/v3/distributions/" {
		return false
	}
	assert.Equal(t, npmTestBase, r.URL.Query().Get("base_path"))
	writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{"name": npmTestBase, "base_path": npmTestBase, "repository_version": npmTestSnapshot}}})
	return true
}

func serveNpmStoredFile(t *testing.T, w http.ResponseWriter, r *http.Request, row map[string]any, path string) bool {
	t.Helper()
	if r.URL.Path != npmTestStored {
		return false
	}
	assert.Equal(t, npmTestSnapshot, r.URL.Query().Get("repository_version"))
	assert.Equal(t, row["pulp_href"], r.URL.Query().Get("pulp_href__in"))
	assert.Equal(t, "pk", r.URL.Query().Get("ordering"), "core content supports only pk ordering")
	assert.ElementsMatch(t, []string{"pulp_href", "artifacts"}, r.URL.Query()["fields"])
	writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{
		"pulp_href": row["pulp_href"], "artifacts": map[string]any{path: row["artifact"]},
	}}})
	return true
}

func TestListNpmPackageFilesExactScopeReleaseAndMetadata(t *testing.T) {
	for _, scope := range []string{"-", "@one", "@two"} {
		t.Run(scope, func(t *testing.T) {
			name := "fixture"
			if scope != "-" {
				name = scope + "/" + name
			}
			rows := []map[string]any{
				// The npm serializer computes this canonical path even when the
				// ContentArtifact is stored under a different filename.
				npmInventoryRow(name, "1.0.0-rhlw.2+build", "wanted", name+"/-/fixture-1.0.0-rhlw.2+build.tgz"),
			}
			rows[0]["artifact"] = npmTestCore + "wanted/"
			var offsets []string
			mappings, metadata, stored := 0, 0, 0
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveNpmFileMapping(t, w, r) {
					mappings++
					return
				}
				if serveNpmStoredFile(t, w, r, rows[0], name+"/-/custom-discovered-name.tgz") {
					stored++
					return
				}
				switch r.URL.Path {
				case npmTestContent:
					q := r.URL.Query()
					assert.Equal(t, name, q.Get("name"))
					assert.Equal(t, npmTestSnapshot, q.Get("repository_version"))
					assert.Equal(t, "pulp_created,pk", q.Get("ordering"))
					assert.Equal(t, "100", q.Get("limit"))
					assert.Equal(t, "1.0.0-rhlw.2+build", q.Get("version"))
					assert.ElementsMatch(t, []string{"pulp_href", "artifact", "name", "version"}, q["fields"])
					offset, err := strconv.Atoi(q.Get("offset"))
					require.NoError(t, err)
					require.Less(t, offset, len(rows))
					offsets = append(offsets, q.Get("offset"))
					writePythonInventoryJSON(t, w, map[string]any{"count": len(rows), "results": rows[offset : offset+1], "next": "https://untrusted.invalid/next"})
				case npmTestCore:
					metadata++
					assert.Equal(t, npmTestSnapshot, r.URL.Query().Get("repository_version"))
					assert.Equal(t, npmTestCore+"wanted/", r.URL.Query().Get("pulp_href__in"))
					writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{"pulp_href": npmTestCore + "wanted/", "file": "private/blob", "size": 0, "sha256": strings.Repeat("AB", 32)}}})
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			files, err := client.ListNpmPackageFiles(context.Background(), npmTestBase, scope, "fixture", "1.0.0-rhlw.2+build")
			require.NoError(t, err)
			require.Len(t, files, 1)
			assert.Equal(t, []string{"0"}, offsets, "do not scan unrelated releases")
			assert.Equal(t, 1, mappings)
			assert.Equal(t, 1, metadata)
			assert.Equal(t, 1, stored, "resolve only the exact release's stored path")
			assert.Equal(t, "custom-discovered-name.tgz", files[0].Filename)
			assert.Equal(t, name+"/-/custom-discovered-name.tgz", files[0].RelativePath)
			require.NotNil(t, files[0].Size)
			assert.Zero(t, *files[0].Size)
			require.NotNil(t, files[0].Sha256)
			assert.Equal(t, strings.Repeat("ab", 32), *files[0].Sha256)
		})
	}
}

func TestListNpmPackageFilesRequestedReleasePagination(t *testing.T) {
	for _, version := range []string{"1.0.0-rhlw.1", "1.0.0-rhlw.2", "1.0.0-rhlw.2+build.1", "1.0.0-rhlw.2+build.2"} {
		t.Run(version, func(t *testing.T) {
			rows := []map[string]any{
				npmInventoryRow("fixture", version, "one", "fixture/-/one.tgz"),
				npmInventoryRow("fixture", version, "two", "fixture/-/two.tgz"),
			}
			var offsets []string
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveNpmFileMapping(t, w, r) {
					return
				}
				if r.URL.Path == npmTestStored {
					row := rows[0]
					if r.URL.Query().Get("pulp_href__in") == rows[1]["pulp_href"] {
						row = rows[1]
					}
					serveNpmStoredFile(t, w, r, row, fmt.Sprint(row["relative_path"]))
					return
				}
				require.Equal(t, npmTestContent, r.URL.Path)
				q := r.URL.Query()
				assert.Equal(t, "fixture", q.Get("name"))
				assert.Equal(t, version, q.Get("version"))
				assert.Equal(t, npmTestSnapshot, q.Get("repository_version"))
				offset, err := strconv.Atoi(q.Get("offset"))
				require.NoError(t, err)
				require.Less(t, offset, len(rows))
				offsets = append(offsets, q.Get("offset"))
				writePythonInventoryJSON(t, w, map[string]any{"count": len(rows), "results": rows[offset : offset+1]})
			})
			files, err := client.ListNpmPackageFiles(t.Context(), npmTestBase, "-", "fixture", version)
			require.NoError(t, err)
			require.Len(t, files, 2)
			assert.Equal(t, []string{"0", "1"}, offsets)
			assert.Equal(t, "one.tgz", files[0].Filename)
			assert.Equal(t, "two.tgz", files[1].Filename)
		})
	}
}

func TestListNpmPackageFilesRejectsInvalidRecordsAndPaths(t *testing.T) {
	for _, tc := range []struct {
		field string
		value string
	}{
		{"name", "@other/fixture"}, {"name", "fixture"}, {"version", ""}, {"pulp_href", ""},
		{"version", "1.0.0-rhlw.1"}, {"version", "1.0.0-rhlw.3"}, {"version", "1.0.0-rhlw.2+build"},
		{"relative_path", ""}, {"relative_path", "../file.tgz"}, {"relative_path", "/absolute/file.tgz"},
		{"relative_path", "@one//file.tgz"}, {"relative_path", "@one/./file.tgz"}, {"relative_path", "@one/../file.tgz"},
		{"relative_path", "@one/"}, {"relative_path", "https://untrusted.invalid/file.tgz"},
		{"relative_path", "@one/a\\b.tgz"}, {"relative_path", "@one/file\n.tgz"},
	} {
		t.Run(tc.field+"/"+strconv.Quote(tc.value), func(t *testing.T) {
			row := npmInventoryRow("@one/fixture", "1.0.0-rhlw.2", "one", "@one/fixture/-/fixture.tgz")
			row[tc.field] = tc.value
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveNpmStoredFile(t, w, r, row, fmt.Sprint(row["relative_path"])) {
					return
				}
				if !serveNpmFileMapping(t, w, r) {
					writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
				}
			})
			files, err := client.ListNpmPackageFiles(context.Background(), npmTestBase, "@one", "fixture", "1.0.0-rhlw.2")
			require.Error(t, err)
			assert.Nil(t, files)
		})
	}
}

func TestListNpmPackageFilesFailsClosedOnIncompleteInventory(t *testing.T) {
	for _, scenario := range []string{"empty page", "count changes", "negative count", "overfull page", "overlapping pages", "conflicting content", "filename collision", "missing results", "later failure", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			one := npmInventoryRow("fixture", "1.0.0-rhlw.2", "one", "fixture/-/one.tgz")
			two := npmInventoryRow("fixture", "1.0.0-rhlw.2", "two", "fixture/-/two.tgz")
			calls := 0
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveNpmFileMapping(t, w, r) {
					return
				}
				if r.URL.Path == npmTestStored {
					row := one
					if r.URL.Query().Get("pulp_href__in") == two["pulp_href"] {
						row = two
					}
					serveNpmStoredFile(t, w, r, row, fmt.Sprint(row["relative_path"]))
					return
				}
				require.Equal(t, npmTestContent, r.URL.Path)
				calls++
				count := 2
				rows := []map[string]any{one}
				switch scenario {
				case "empty page":
					rows = []map[string]any{}
				case "count changes":
					if calls > 1 {
						count = 3
						rows = []map[string]any{two}
					}
				case "negative count":
					count = -1
				case "overfull page":
					count = 0
				case "overlapping pages": // Repeated page must not look complete.
				case "conflicting content":
					if calls > 1 {
						two["pulp_href"] = one["pulp_href"]
						two["artifact"] = npmTestCore + "conflicting/"
						rows = []map[string]any{two}
					}
				case "filename collision":
					if calls > 1 {
						two["relative_path"] = "other/-/one.tgz"
						rows = []map[string]any{two}
					}
				case "missing results":
					writePythonInventoryJSON(t, w, map[string]any{"count": 0})
					return
				case "later failure":
					if calls > 1 {
						w.WriteHeader(502)
						return
					}
				case "canceled":
					t.Error("canceled lookup must not make requests")
				}
				writePythonInventoryJSON(t, w, map[string]any{"count": count, "results": rows})
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "canceled" {
				cancel()
			}
			files, err := client.ListNpmPackageFiles(ctx, npmTestBase, "-", "fixture", "1.0.0-rhlw.2")
			require.Error(t, err)
			assert.Nil(t, files)
			assert.LessOrEqual(t, calls, 2)
		})
	}
}

func TestListNpmPackageFilesUnknownMetadataAndMissingRelease(t *testing.T) {
	for _, wanted := range []bool{false, true} {
		t.Run(strconv.FormatBool(wanted), func(t *testing.T) {
			row := npmInventoryRow("fixture", "1.0.0-rhlw.2", "one", "fixture/-/one.tgz")
			// A SHA-1 shasum and SRI value must never become SHA-256.
			row["shasum"] = strings.Repeat("a", 40)
			row["integrity"] = "sha512-not-a-sha256"
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveNpmStoredFile(t, w, r, row, fmt.Sprint(row["relative_path"])) {
					return
				}
				if !serveNpmFileMapping(t, w, r) {
					assert.Equal(t, npmTestContent, r.URL.Path)
					assert.Equal(t, "1.0.0-rhlw.2", r.URL.Query().Get("version"))
					rows := []map[string]any{}
					if wanted {
						rows = append(rows, row)
					}
					writePythonInventoryJSON(t, w, map[string]any{"count": len(rows), "results": rows})
				}
			})
			files, err := client.ListNpmPackageFiles(context.Background(), npmTestBase, "-", "fixture", "1.0.0-rhlw.2")
			require.NoError(t, err)
			require.NotNil(t, files)
			if wanted {
				require.Len(t, files, 1)
				assert.Nil(t, files[0].Size)
				assert.Nil(t, files[0].Sha256)
			} else {
				assert.Empty(t, files)
			}
		})
	}
}

func TestListNpmPackageFilesRejectsIncompleteStoredArtifacts(t *testing.T) {
	for _, scenario := range []string{"missing content", "missing results", "extra content", "wrong content", "missing artifacts", "multiple artifacts", "wrong artifact", "malformed artifact", "upstream failure", "oversized href"} {
		t.Run(scenario, func(t *testing.T) {
			row := npmInventoryRow("fixture", "1.0.0", "one", "fixture/-/fixture-1.0.0.tgz")
			row["artifact"] = npmTestCore + "one/"
			if scenario == "oversized href" {
				row["pulp_href"] = npmTestContent + strings.Repeat("a", packageMetadataRequestLineLimit) + "/"
			}
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveNpmFileMapping(t, w, r) {
					return
				}
				if r.URL.Path == npmTestContent {
					writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
					return
				}
				require.Equal(t, npmTestStored, r.URL.Path)
				stored := map[string]any{"pulp_href": row["pulp_href"], "artifacts": map[string]any{"fixture/-/custom.tgz": row["artifact"]}}
				page := map[string]any{"count": 1, "results": []map[string]any{stored}}
				switch scenario {
				case "missing content":
					page["count"], page["results"] = 0, []map[string]any{}
				case "missing results":
					delete(page, "results")
				case "extra content":
					page["count"] = 2
				case "wrong content":
					stored["pulp_href"] = npmTestContent + "other/"
				case "missing artifacts":
					delete(stored, "artifacts")
				case "multiple artifacts":
					stored["artifacts"] = map[string]any{"fixture/-/one.tgz": row["artifact"], "fixture/-/two.tgz": row["artifact"]}
				case "wrong artifact":
					stored["artifacts"] = map[string]any{"fixture/-/custom.tgz": npmTestCore + "other/"}
				case "malformed artifact":
					stored["artifacts"] = map[string]any{"fixture/-/custom.tgz": 123}
				case "upstream failure":
					w.WriteHeader(http.StatusBadGateway)
					return
				case "oversized href":
					t.Error("oversized filter must not be requested")
				}
				writePythonInventoryJSON(t, w, page)
			})
			files, err := client.ListNpmPackageFiles(t.Context(), npmTestBase, "-", "fixture", "1.0.0")
			require.Error(t, err)
			assert.Nil(t, files)
		})
	}
}

func TestNpmStoredTarballPathDownloadsDiscoveredBytes(t *testing.T) {
	const storedPath = "@one/fixture/-/custom-payload.tgz"
	payload := []byte{31, 139, 0, 255, 128, 10}
	digest := sha256.Sum256(payload)
	checksum := hex.EncodeToString(digest[:])
	row := npmInventoryRow("@one/fixture", "1.0.0", "one", "@one/fixture/-/fixture-1.0.0.tgz")
	row["artifact"] = npmTestCore + "one/"
	downloads := 0
	client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if serveNpmFileMapping(t, w, r) || serveNpmStoredFile(t, w, r, row, storedPath) {
			return
		}
		switch r.URL.Path {
		case npmTestContent:
			assert.Equal(t, "@one/fixture", r.URL.Query().Get("name"))
			assert.Equal(t, "1.0.0", r.URL.Query().Get("version"))
			assert.Equal(t, npmTestSnapshot, r.URL.Query().Get("repository_version"))
			writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
		case npmTestCore:
			writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{"pulp_href": row["artifact"], "file": "private/blob", "size": len(payload), "sha256": checksum}}})
		case "/api/pulp-content/lightwell/" + npmTestBase + "/" + storedPath:
			downloads++
			_, _ = w.Write(payload)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	files, err := client.ListNpmPackageFiles(t.Context(), npmTestBase, "@one", "fixture", "1.0.0")
	require.NoError(t, err)
	require.Len(t, files, 1)
	file := files[0]
	assert.Equal(t, "custom-payload.tgz", file.Filename)
	assert.Equal(t, storedPath, file.RelativePath)
	require.NotNil(t, file.Sha256)
	assert.Equal(t, checksum, *file.Sha256)

	original := config.Get().Clients.Lightwell
	t.Cleanup(func() { config.Get().Clients.Lightwell = original })
	cfg := &config.Get().Clients
	cfg.Pulp.ContentOrigin, cfg.Pulp.LightwellContentOrigin = cfg.Pulp.Server, ""
	cfg.Pulp.ContentPathPrefix = "/api/pulp-content/"
	cfg.Lightwell.Username, cfg.Lightwell.Password = "download-service", "service-password"
	opened, err := lightwell_content_client.NewClient().OpenNpmPackageFile(t.Context(), "lightwell", npmTestBase, file.RelativePath, file.Size)
	require.NoError(t, err)
	defer opened.Body.Close()
	actual, err := io.ReadAll(opened.Body)
	require.NoError(t, err)
	assert.Equal(t, payload, actual)
	assert.EqualValues(t, len(payload), opened.ContentLength)
	assert.Equal(t, 1, downloads)
}
