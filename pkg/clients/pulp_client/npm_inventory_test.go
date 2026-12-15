package pulp_client

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	npmTestBase     = "javascript/remediated"
	npmTestSnapshot = "/api/pulp/lightwell/api/v3/repositories/npm/npm/repository/versions/4/"
	npmTestContent  = "/api/pulp/lightwell/api/v3/content/npm/packages/"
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

func TestListNpmPackageFilesExactScopeReleasePaginationAndMetadata(t *testing.T) {
	for _, scope := range []string{"-", "@one", "@two"} {
		t.Run(scope, func(t *testing.T) {
			name := "fixture"
			if scope != "-" {
				name = scope + "/" + name
			}
			rows := []map[string]any{
				npmInventoryRow(name, "1.0.0-rhlw.1", "old", name+"/-/fixture-1.0.0-rhlw.1.tgz"),
				npmInventoryRow(name, "1.0.0-rhlw.2+build", "wanted", name+"/-/custom-discovered-name.tgz"),
				npmInventoryRow(name, "1.0.0-rhlw.3", "new", name+"/-/fixture-1.0.0-rhlw.3.tgz"),
			}
			rows[1]["artifact"] = npmTestCore + "wanted/"
			var offsets []string
			mappings, metadata := 0, 0
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveNpmFileMapping(t, w, r) {
					mappings++
					return
				}
				switch r.URL.Path {
				case npmTestContent:
					q := r.URL.Query()
					assert.Equal(t, name, q.Get("name"))
					assert.Equal(t, npmTestSnapshot, q.Get("repository_version"))
					assert.Equal(t, "pulp_created,pk", q.Get("ordering"))
					assert.Equal(t, "100", q.Get("limit"))
					assert.NotContains(t, q, "version", "Pulp npm has no version filter")
					assert.ElementsMatch(t, []string{"pulp_href", "artifact", "name", "version", "relative_path"}, q["fields"])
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
			assert.Equal(t, []string{"0", "1", "2"}, offsets)
			assert.Equal(t, 1, mappings)
			assert.Equal(t, 1, metadata)
			assert.Equal(t, "custom-discovered-name.tgz", files[0].Filename)
			assert.Equal(t, name+"/-/custom-discovered-name.tgz", files[0].RelativePath)
			require.NotNil(t, files[0].Size)
			assert.Zero(t, *files[0].Size)
			require.NotNil(t, files[0].Sha256)
			assert.Equal(t, strings.Repeat("ab", 32), *files[0].Sha256)
		})
	}
}

func TestListNpmPackageFilesRejectsInvalidRecordsAndPaths(t *testing.T) {
	for _, tc := range []struct {
		field string
		value string
	}{
		{"name", "@other/fixture"}, {"name", "fixture"}, {"version", ""}, {"pulp_href", ""},
		{"relative_path", ""}, {"relative_path", "../file.tgz"}, {"relative_path", "/absolute/file.tgz"},
		{"relative_path", "@one//file.tgz"}, {"relative_path", "@one/./file.tgz"}, {"relative_path", "@one/../file.tgz"},
		{"relative_path", "@one/"}, {"relative_path", "https://untrusted.invalid/file.tgz"},
		{"relative_path", "@one/a\\b.tgz"}, {"relative_path", "@one/file\n.tgz"},
	} {
		t.Run(tc.field+"/"+strconv.Quote(tc.value), func(t *testing.T) {
			row := npmInventoryRow("@one/fixture", "1.0.0-rhlw.2", "one", "@one/fixture/-/fixture.tgz")
			row[tc.field] = tc.value
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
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
			row := npmInventoryRow("fixture", "1.0.0-rhlw.1", "one", "fixture/-/one.tgz")
			// A SHA-1 shasum and SRI value must never become SHA-256.
			row["shasum"] = strings.Repeat("a", 40)
			row["integrity"] = "sha512-not-a-sha256"
			if wanted {
				row["version"] = "1.0.0-rhlw.2"
			}
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if !serveNpmFileMapping(t, w, r) {
					writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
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
