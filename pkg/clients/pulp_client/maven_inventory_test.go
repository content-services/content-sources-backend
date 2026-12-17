package pulp_client

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mavenFileTestBase    = "maven/remediated"
	mavenFileTestGroup   = "ch.qos.logback"
	mavenFileTestName    = "logback-core"
	mavenFileTestRelease = "1.2.12.rhlw-00005"
	mavenFileTestRepo    = "/api/pulp/lightwell/api/v3/repositories/maven/maven/repository/"
	mavenFileTestVersion = mavenFileTestRepo + "versions/4/"
	mavenFileTestContent = "/api/pulp/lightwell/api/v3/content/maven/artifact/"
	mavenFileTestCore    = "/api/pulp/lightwell/api/v3/artifacts/"
)

func TestListMavenPackageFilesExactReleasePaginationAndMetadata(t *testing.T) {
	jar := mavenInventoryRow("z.jar", "jar")
	jar["artifact"] = mavenFileTestCore + "jar/"
	pom := mavenInventoryRow("a.pom", "pom")
	rows := []map[string]any{jar, pom}
	var offsets []string
	mappings, metadataRequests := 0, 0
	client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if serveMavenFileMapping(t, w, r) {
			mappings++
			return
		}
		switch r.URL.Path {
		case mavenFileTestContent:
			query := r.URL.Query()
			assert.Equal(t, mavenFileTestVersion, query.Get("repository_version"))
			assert.Equal(t, mavenFileTestGroup, query.Get("group_id"))
			assert.Equal(t, mavenFileTestName, query.Get("artifact_id"))
			assert.Equal(t, mavenFileTestRelease, query.Get("version"))
			assert.Equal(t, "filename", query.Get("ordering"))
			assert.Equal(t, "100", query.Get("limit"))
			assert.NotContains(t, query, "base_version")
			assert.NotContains(t, query, "version__startswith")
			assert.ElementsMatch(t, []string{"pulp_href", "artifact", "group_id", "artifact_id", "version", "filename"}, query["fields"])
			offsets = append(offsets, query.Get("offset"))
			offset, err := strconv.Atoi(query.Get("offset"))
			require.NoError(t, err)
			require.Less(t, offset, len(rows))
			writePythonInventoryJSON(t, w, map[string]any{
				"count": len(rows), "results": rows[offset : offset+1],
				"next": "https://untrusted.invalid/other-repository/",
			})
		case mavenFileTestCore:
			metadataRequests++
			// The core API rejects pulp_href as an ordering field: it is a
			// serialized identity, not an orderable database field.
			if r.URL.Query().Get("ordering") != "pulp_created,pk" {
				w.WriteHeader(http.StatusBadRequest)
				writePythonInventoryJSON(t, w, map[string]any{"ordering": []string{"Invalid ordering field"}})
				return
			}
			assert.Equal(t, mavenFileTestVersion, r.URL.Query().Get("repository_version"))
			assert.Equal(t, mavenFileTestCore+"jar/", r.URL.Query().Get("pulp_href__in"))
			assert.Contains(t, r.URL.Query()["fields"], "file", "Zest requires file when decoding core artifacts")
			writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{
				"pulp_href": mavenFileTestCore + "jar/", "file": "internal/blob/path", "size": 0,
				"sha256": strings.Repeat("AB", 32),
			}}})
		default:
			t.Errorf("unexpected request: %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
	require.NoError(t, err)
	require.Len(t, files, 2)
	assert.Equal(t, []string{"0", "1"}, offsets)
	assert.Equal(t, 1, mappings, "resolve a pinned repository version exactly once")
	assert.Equal(t, 1, metadataRequests)
	assert.Equal(t, "a.pom", files[0].Filename)
	assert.Equal(t, "ch/qos/logback/logback-core/1.2.12.rhlw-00005/a.pom", files[0].RelativePath)
	assert.Nil(t, files[0].Size)
	assert.Nil(t, files[0].Sha256)
	require.NotNil(t, files[1].Size)
	assert.Zero(t, *files[1].Size)
	require.NotNil(t, files[1].Sha256)
	assert.Equal(t, strings.Repeat("ab", 32), *files[1].Sha256)
}

func TestListMavenPackageFilesRejectsIncorrectReleaseAndRecords(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		value any
	}{
		{name: "different group", field: "group_id", value: "other.group"},
		{name: "different artifact", field: "artifact_id", value: "other-artifact"},
		{name: "different rebuild", field: "version", value: "1.2.12.rhlw-00004"},
		{name: "upstream only", field: "version", value: "1.2.12"},
		{name: "missing identity", field: "pulp_href", value: ""},
		{name: "missing filename", field: "filename", value: ""},
		{name: "filename directory", field: "filename", value: "../artifact.jar"},
		{name: "filename backslash", field: "filename", value: "dir\\artifact.jar"},
		{name: "filename control", field: "filename", value: "artifact\n.jar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := mavenInventoryRow("artifact.jar", "one")
			row[tc.field] = tc.value
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if !serveMavenFileMapping(t, w, r) {
					writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
				}
			})
			files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
			require.Error(t, err)
			assert.Nil(t, files)
		})
	}
}

func TestListMavenPackageFilesPagingAndDuplicates(t *testing.T) {
	one := mavenInventoryRow("one.jar", "one")
	two := mavenInventoryRow("two.pom", "two")
	changed := mavenInventoryRow("other.jar", "one")
	collision := mavenInventoryRow("one.jar", "collision")
	for _, tc := range []struct {
		name      string
		pages     []map[string]any
		wantError bool
		wantFiles int
	}{
		{name: "empty", pages: []map[string]any{{"count": 0, "results": []any{}}}},
		{name: "overlapping pages omit a content unit", pages: []map[string]any{
			{"count": 3, "results": []map[string]any{one}}, {"count": 3, "results": []map[string]any{one, two}},
		}, wantError: true},
		{name: "duplicate within a page omits a content unit", pages: []map[string]any{
			{"count": 3, "results": []map[string]any{one, one, two}},
		}, wantError: true},
		{name: "repeated page", pages: []map[string]any{
			{"count": 2, "results": []map[string]any{one}}, {"count": 2, "results": []map[string]any{one}},
		}, wantError: true},
		{name: "conflicting identity", pages: []map[string]any{{"count": 2, "results": []map[string]any{one, changed}}}, wantError: true},
		{name: "conflicting filename", pages: []map[string]any{{"count": 2, "results": []map[string]any{one, collision}}}, wantError: true},
		{name: "changing count", pages: []map[string]any{
			{"count": 2, "results": []map[string]any{one}}, {"count": 3, "results": []map[string]any{two}},
		}, wantError: true},
		{name: "short response", pages: []map[string]any{
			{"count": 2, "results": []map[string]any{one}}, {"count": 2, "results": []any{}},
		}, wantError: true},
		{name: "overfull response", pages: []map[string]any{{"count": 1, "results": []map[string]any{one, two}}}, wantError: true},
		{name: "negative count", pages: []map[string]any{{"count": -1, "results": []any{}}}, wantError: true},
		{name: "missing results", pages: []map[string]any{{"count": 0}}, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := 0
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveMavenFileMapping(t, w, r) {
					return
				}
				require.Less(t, request, len(tc.pages))
				writePythonInventoryJSON(t, w, tc.pages[request])
				request++
			})
			files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
			if tc.wantError {
				require.Error(t, err)
				assert.Nil(t, files, "never return a partial inventory")
			} else {
				require.NoError(t, err)
				assert.Len(t, files, tc.wantFiles)
				assert.NotNil(t, files)
			}
		})
	}
}

func TestListMavenPackageFilesArtifactMetadata(t *testing.T) {
	for _, tc := range []struct {
		name      string
		metadata  map[string]any
		wantError bool
	}{
		{name: "missing local artifact"},
		{name: "unknown metadata", metadata: map[string]any{}},
		{name: "wrong identity", metadata: map[string]any{"pulp_href": mavenFileTestCore + "other/"}, wantError: true},
		{name: "negative size", metadata: map[string]any{"size": -1}, wantError: true},
		{name: "invalid digest", metadata: map[string]any{"sha256": "sha1-is-not-sha256"}, wantError: true},
		{name: "empty digest", metadata: map[string]any{"sha256": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := mavenInventoryRow("one.jar", "one")
			row["artifact"] = mavenFileTestCore + "one/"
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveMavenFileMapping(t, w, r) {
					return
				}
				if r.URL.Path == mavenFileTestContent {
					writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
					return
				}
				assert.Equal(t, mavenFileTestCore, r.URL.Path)
				results := []map[string]any{}
				if tc.metadata != nil {
					metadata := map[string]any{"pulp_href": mavenFileTestCore + "one/", "file": "internal/path"}
					for key, value := range tc.metadata {
						metadata[key] = value
					}
					results = append(results, metadata)
				}
				writePythonInventoryJSON(t, w, map[string]any{"count": len(results), "results": results})
			})
			files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
			if tc.wantError {
				require.Error(t, err)
				assert.Nil(t, files)
			} else {
				require.NoError(t, err)
				require.Len(t, files, 1)
				assert.Nil(t, files[0].Size)
				assert.Nil(t, files[0].Sha256)
			}
		})
	}
}

func TestListMavenPackageFilesPartialFailureAndCancellation(t *testing.T) {
	for _, metadataFailure := range []bool{false, true} {
		t.Run(strconv.FormatBool(metadataFailure), func(t *testing.T) {
			row := mavenInventoryRow("one.jar", "one")
			if metadataFailure {
				row["artifact"] = mavenFileTestCore + "one/"
			}
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveMavenFileMapping(t, w, r) {
					return
				}
				if r.URL.Path == mavenFileTestContent && r.URL.Query().Get("offset") == "0" {
					count := 2
					if metadataFailure {
						count = 1
					}
					writePythonInventoryJSON(t, w, map[string]any{"count": count, "results": []map[string]any{row}})
					return
				}
				w.WriteHeader(http.StatusBadGateway)
				_, err := w.Write([]byte("upstream internal diagnostic"))
				assert.NoError(t, err)
			})
			files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
			require.Error(t, err)
			assert.Nil(t, files)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			files, err = client.ListMavenPackageFiles(ctx, mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
			require.ErrorIs(t, err, context.Canceled)
			assert.Nil(t, files)
		})
	}
}

func TestListMavenPackageFilesMetadataBatchesAndCappedPages(t *testing.T) {
	const count = 103
	rows := make([]map[string]any, count)
	byHref := map[string]int{}
	for i := range rows {
		identity := fmt.Sprintf("%03d", i)
		rows[i] = mavenInventoryRow("artifact-"+identity+".jar", identity)
		href := mavenFileTestCore + identity + "/"
		rows[i]["artifact"] = href
		byHref[href] = i
	}
	metadataPages := 0
	var metadataBatches [][]string
	client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if serveMavenFileMapping(t, w, r) {
			return
		}
		offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
		require.NoError(t, err)
		if r.URL.Path == mavenFileTestContent {
			end := min(offset+41, count)
			writePythonInventoryJSON(t, w, map[string]any{"count": count, "results": rows[offset:end]})
			return
		}
		require.Equal(t, mavenFileTestCore, r.URL.Path)
		batch := strings.Split(r.URL.Query().Get("pulp_href__in"), ",")
		require.LessOrEqual(t, len(batch), 100)
		metadataPages++
		if offset == 0 {
			metadataBatches = append(metadataBatches, batch)
		}
		results := []map[string]any{}
		for _, href := range batch[offset:min(offset+30, len(batch))] {
			i, ok := byHref[href]
			require.True(t, ok)
			results = append(results, map[string]any{"pulp_href": href, "file": "internal/path", "size": i,
				"sha256": fmt.Sprintf("%064x", i),
			})
		}
		writePythonInventoryJSON(t, w, map[string]any{"count": len(batch), "results": results})
	})
	files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
	require.NoError(t, err)
	require.Len(t, files, count)
	assert.Greater(t, metadataPages, len(metadataBatches), "metadata batches must still consume capped upstream pages")
	for i, file := range files {
		require.NotNil(t, file.Size)
		assert.Equal(t, int64(i), *file.Size)
		require.NotNil(t, file.Sha256)
		assert.Equal(t, fmt.Sprintf("%064x", i), *file.Sha256)
	}
}

func TestListMavenPackageFilesMetadataRequestLineLimit(t *testing.T) {
	for _, domain := range []string{"lightwell", strings.Repeat("d", 200)} {
		t.Run(fmt.Sprintf("domain-length-%d", len(domain)), func(t *testing.T) {
			const count = 103
			corePath := "/api/pulp/" + domain + "/api/v3/artifacts/"
			contentPath := "/api/pulp/" + domain + "/api/v3/content/maven/artifact/"
			versionHref := "/api/pulp/" + domain + "/api/v3/repositories/maven/maven/00000000-0000-0000-0000-000000000000/versions/4/"
			rows := make([]map[string]any, count)
			byHref := map[string]int{}
			var expectedHrefs []string
			for i := range rows {
				identity := fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
				rows[i] = mavenInventoryRow(fmt.Sprintf("artifact-%03d.jar", i), identity)
				rows[i]["pulp_href"] = contentPath + identity + "/"
				href := corePath + identity + "/"
				rows[i]["artifact"] = href
				byHref[href] = i
				expectedHrefs = append(expectedHrefs, href)
			}
			metadataRequests, oversizedRequests := 0, 0
			var requestedHrefs []string
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				// httptest accepts longer URLs than Pulp's default Gunicorn
				// configuration, so enforce the real 4094-byte request-line limit.
				if len(r.Method+" "+r.RequestURI+" "+r.Proto) > 4094 {
					oversizedRequests++
					http.Error(w, "Request Line is too large", http.StatusBadRequest)
					return
				}
				if r.URL.Path == "/api/pulp/"+domain+"/api/v3/distributions/" {
					writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{
						"name": mavenFileTestBase, "base_path": mavenFileTestBase, "repository_version": versionHref,
					}}})
					return
				}
				offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
				require.NoError(t, err)
				if r.URL.Path == contentPath {
					writePythonInventoryJSON(t, w, map[string]any{"count": count, "results": rows[offset:min(offset+100, count)]})
					return
				}
				require.Equal(t, corePath, r.URL.Path)
				metadataRequests++
				assert.Equal(t, versionHref, r.URL.Query().Get("repository_version"))
				batch := strings.Split(r.URL.Query().Get("pulp_href__in"), ",")
				if offset == 0 {
					requestedHrefs = append(requestedHrefs, batch...)
				}
				results := []map[string]any{}
				for _, href := range batch[offset:min(offset+7, len(batch))] {
					i, ok := byHref[href]
					require.True(t, ok)
					results = append(results, map[string]any{"pulp_href": href, "file": "internal/path", "size": i,
						"sha256": fmt.Sprintf("%064x", i),
					})
				}
				writePythonInventoryJSON(t, w, map[string]any{"count": len(batch), "results": results})
			}).WithDomain(domain)
			files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
			require.NoError(t, err)
			assert.Zero(t, oversizedRequests)
			assert.Greater(t, metadataRequests, 1)
			assert.Len(t, requestedHrefs, count, "each artifact must be included in exactly one batch")
			assert.ElementsMatch(t, expectedHrefs, requestedHrefs)
			require.Len(t, files, count)
			for i, file := range files {
				require.NotNil(t, file.Size)
				assert.Equal(t, int64(i), *file.Size)
				require.NotNil(t, file.Sha256)
				assert.Equal(t, fmt.Sprintf("%064x", i), *file.Sha256)
			}
		})
	}
}

func TestListMavenPackageFilesRejectsOversizedMetadataFilter(t *testing.T) {
	row := mavenInventoryRow("artifact.jar", "one")
	row["artifact"] = mavenFileTestCore + strings.Repeat("x", 4094) + "/"
	client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if serveMavenFileMapping(t, w, r) {
			return
		}
		require.Equal(t, mavenFileTestContent, r.URL.Path, "oversized metadata filters must not be sent")
		writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
	})
	files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
	require.ErrorContains(t, err, "exceeds request-line limit")
	assert.Nil(t, files)
}

func TestListMavenPackageFilesConflictingArtifactMetadata(t *testing.T) {
	row := mavenInventoryRow("artifact.jar", "one")
	row["artifact"] = mavenFileTestCore + "one/"
	client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if serveMavenFileMapping(t, w, r) {
			return
		}
		if r.URL.Path == mavenFileTestContent {
			writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
			return
		}
		writePythonInventoryJSON(t, w, map[string]any{"count": 2, "results": []map[string]any{
			{"pulp_href": mavenFileTestCore + "one/", "file": "internal/path", "size": 0},
			{"pulp_href": mavenFileTestCore + "one/", "file": "internal/path", "size": 1},
		}})
	})
	files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
	require.ErrorContains(t, err, "conflicting package artifact metadata")
	assert.Nil(t, files)
}

func TestListMavenPackageFilesRejectsIncompleteArtifactMetadata(t *testing.T) {
	rows := []map[string]any{}
	for _, identity := range []string{"one", "two", "three"} {
		row := mavenInventoryRow(identity+".jar", identity)
		row["artifact"] = mavenFileTestCore + identity + "/"
		rows = append(rows, row)
	}
	one := map[string]any{"pulp_href": mavenFileTestCore + "one/", "file": "internal/one", "size": 1}
	two := map[string]any{"pulp_href": mavenFileTestCore + "two/", "file": "internal/two", "size": 2}
	for _, tc := range []struct {
		name  string
		pages [][]map[string]any
	}{
		{name: "overlapping pages", pages: [][]map[string]any{{one}, {one, two}}},
		{name: "duplicate within a page", pages: [][]map[string]any{{one, one, two}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := 0
			client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if serveMavenFileMapping(t, w, r) {
					return
				}
				if r.URL.Path == mavenFileTestContent {
					writePythonInventoryJSON(t, w, map[string]any{"count": 3, "results": rows})
					return
				}
				require.Equal(t, mavenFileTestCore, r.URL.Path)
				require.Less(t, request, len(tc.pages))
				writePythonInventoryJSON(t, w, map[string]any{"count": 3, "results": tc.pages[request]})
				request++
			})
			files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
			require.Error(t, err)
			assert.Nil(t, files, "omitted metadata must not be mistaken for an absent local artifact")
		})
	}
}

func TestListMavenPackageFilesSnapshotPathUsesInventoryFilename(t *testing.T) {
	row := mavenInventoryRow("logback-core-1.2.12-20261209.010101-2-sources.jar", "snapshot")
	row["version"] = "1.2.12-SNAPSHOT"
	client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !serveMavenFileMapping(t, w, r) {
			assert.Equal(t, "1.2.12-SNAPSHOT", r.URL.Query().Get("version"))
			writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{row}})
		}
	})
	files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, "1.2.12-SNAPSHOT")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.Equal(t, "ch/qos/logback/logback-core/1.2.12-SNAPSHOT/logback-core-1.2.12-20261209.010101-2-sources.jar", files[0].RelativePath)
}

func TestListMavenPackageFilesInvalidCoordinatesAndLegacyMapping(t *testing.T) {
	client := pythonInventoryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/pulp/lightwell/api/v3/distributions/", r.URL.Path)
		// Legacy publication-only mapping cannot safely identify the served
		// repository snapshot. Do not fall back to a similarly named repository.
		writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{
			"name": mavenFileTestBase, "base_path": mavenFileTestBase,
		}}})
	})
	for _, coordinates := range [][4]string{
		{"", mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease},
		{mavenFileTestBase, "bad..group", mavenFileTestName, mavenFileTestRelease},
		{mavenFileTestBase, mavenFileTestGroup, "../artifact", mavenFileTestRelease},
		{mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, ""},
	} {
		files, err := client.ListMavenPackageFiles(context.Background(), coordinates[0], coordinates[1], coordinates[2], coordinates[3])
		require.Error(t, err)
		assert.Nil(t, files)
	}
	files, err := client.ListMavenPackageFiles(context.Background(), mavenFileTestBase, mavenFileTestGroup, mavenFileTestName, mavenFileTestRelease)
	require.ErrorContains(t, err, "no repository mapping")
	assert.Nil(t, files)
}

func mavenInventoryRow(filename, identity string) map[string]any {
	return map[string]any{
		"pulp_href": mavenFileTestContent + identity + "/", "artifact": nil,
		"group_id": mavenFileTestGroup, "artifact_id": mavenFileTestName,
		"version": mavenFileTestRelease, "filename": filename,
	}
}

func serveMavenFileMapping(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if r.URL.Path != "/api/pulp/lightwell/api/v3/distributions/" {
		return false
	}
	assert.Equal(t, mavenFileTestBase, r.URL.Query().Get("base_path"))
	writePythonInventoryJSON(t, w, map[string]any{"count": 1, "results": []map[string]any{{
		"name": mavenFileTestBase, "base_path": mavenFileTestBase,
		"repository": mavenFileTestRepo, "repository_version": mavenFileTestVersion,
	}}})
	return true
}
