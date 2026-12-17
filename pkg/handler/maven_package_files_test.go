package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mavenFilesTestBase    = "maven/remediated"
	mavenFilesTestGroup   = "ch.qos.logback"
	mavenFilesTestName    = "logback-core"
	mavenFilesTestVersion = "1.2.12.rhlw-00005"
)

type mavenFilesHandlerTest struct{ *pythonFilesHandlerTest }

func newMavenFilesHandlerTest(t *testing.T, query string) *mavenFilesHandlerTest {
	t.Helper()
	f := &mavenFilesHandlerTest{newPythonFilesHandlerTest(t, query)}
	f.repo.ContentType, f.repo.PublishedDistBasePath = config.ContentTypeMaven, mavenFilesTestBase
	f.c.Request().URL.Path = "/api/lightwell/v0.1/repositories/" + filesTestUUID + "/java_packages/" + mavenFilesTestGroup + "/" + mavenFilesTestName + "/" + mavenFilesTestVersion + "/files"
	f.c.Request().URL.RawPath = ""
	f.c.SetPath("/api/lightwell/v0.1/repositories/:uuid/java_packages/:group/:name/:version/files")
	f.c.SetParamNames("uuid", "group", "name", "version")
	f.c.SetParamValues(filesTestUUID, mavenFilesTestGroup, mavenFilesTestName, mavenFilesTestVersion)
	f.handler.ContentClient = mavenDownloadClientFunc(func(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
		t.Error("unexpected Maven content request")
		return nil, errors.New("unexpected content request")
	})
	return f
}

func (f *mavenFilesHandlerTest) expectInventory(files []pulp_client.MavenPackageFile, err error) {
	f.t.Helper()
	f.reg.Domain.On("Fetch", f.c.Request().Context(), f.repo.OrgID).Return(filesTestDomain, nil).Once()
	scoped := pulp_client.NewMockPulpClient(f.t)
	f.pulp.On("WithDomain", filesTestDomain).Return(scoped).Once()
	scoped.On("ListMavenPackageFiles", f.c.Request().Context(), mavenFilesTestBase, f.c.Param("group"), f.c.Param("name"), f.c.Param("version")).Return(files, err).Once()
}

func (f *mavenFilesHandlerTest) download(filename string) {
	f.c.SetParamNames("uuid", "group", "name", "version", "filename")
	f.c.SetParamValues(f.c.Param("uuid"), f.c.Param("group"), f.c.Param("name"), f.c.Param("version"), filename)
}

func (f *mavenFilesHandlerTest) serve(download bool) {
	f.t.Helper()
	var err error
	if download {
		err = f.handler.DownloadMavenPackageFile(f.c)
	} else {
		err = f.handler.ListMavenPackageFiles(f.c)
	}
	if err != nil {
		f.c.Error(err)
	}
}

func (f *mavenFilesHandlerTest) response() api.MavenPackageFileCollectionResponse {
	f.t.Helper()
	f.serve(false)
	require.Equal(f.t, http.StatusOK, f.rr.Code, f.rr.Body.String())
	var response api.MavenPackageFileCollectionResponse
	require.NoError(f.t, json.Unmarshal(f.rr.Body.Bytes(), &response))
	return response
}

func mavenFilesTestInventory() []pulp_client.MavenPackageFile {
	files := make([]pulp_client.MavenPackageFile, 3)
	for i, filename := range []string{"A.jar", "b.pom", "c-sources.jar"} {
		files[i] = pulp_client.MavenPackageFile{
			Filename: filename, RelativePath: "ch/qos/logback/logback-core/" + mavenFilesTestVersion + "/" + filename,
			PulpHref: "/private/content/" + filename, Artifact: "/private/artifact/" + filename,
		}
	}
	return files
}

func TestMavenPackageFilesMappingAndNullableFields(t *testing.T) {
	f := newMavenFilesHandlerTest(t, "")
	f.expectRepository()
	digest := strings.Repeat("ab", 32)
	files := mavenFilesTestInventory()
	files[0].Size, files[0].Sha256 = zest.PtrInt64(0), &digest
	files = append(files, pulp_client.MavenPackageFile{Filename: "d.unfamiliar", RelativePath: "private/path/d.unfamiliar"})
	f.expectInventory(files, nil)
	f.serve(false)
	require.Equal(t, http.StatusOK, f.rr.Code, f.rr.Body.String())
	var response struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(f.rr.Body.Bytes(), &response))
	require.Len(t, response.Data, 4)
	for _, item := range response.Data {
		assert.Len(t, item, 5)
		for _, key := range []string{"filename", "category", "packagetype", "size", "sha256"} {
			assert.Contains(t, item, key)
		}
	}
	assert.Equal(t, "package", response.Data[0]["category"])
	assert.Equal(t, "jar", response.Data[0]["packagetype"])
	assert.Equal(t, float64(0), response.Data[0]["size"])
	assert.Equal(t, digest, response.Data[0]["sha256"])
	assert.Equal(t, "pom", response.Data[1]["packagetype"])
	assert.Equal(t, "jar", response.Data[2]["packagetype"])
	assert.Equal(t, "unknown", response.Data[3]["category"])
	assert.Nil(t, response.Data[3]["packagetype"])
	assert.Nil(t, response.Data[3]["size"])
	assert.Nil(t, response.Data[3]["sha256"])
	for _, private := range []string{"private", "relative_path", "pulp_href", "artifact"} {
		assert.NotContains(t, f.rr.Body.String(), private)
	}
}

func TestMavenPackageFilesExactCoordinatesAndOwner(t *testing.T) {
	for _, owner := range []string{config.LightwellOrg, config.LightwellDemoOrg, "shared-owner"} {
		for _, group := range []string{"com.Example", "org.Example"} {
			for _, version := range []string{"1.0.rhlw-00001", "1.0.rhlw-00002", "1.0+rhlw.2"} {
				t.Run(owner+"/"+group+"/"+version, func(t *testing.T) {
					f := newMavenFilesHandlerTest(t, "")
					f.repo.OrgID = owner
					f.c.SetParamValues(filesTestUUID, group, "Library_Core", version)
					f.expectRepository()
					f.expectInventory(mavenFilesTestInventory(), nil)
					assert.Len(t, f.response().Data, 3)
				})
			}
		}
	}
}

func TestMavenPackageFilesPaginationAndSorting(t *testing.T) {
	for _, tc := range []struct {
		query         string
		limit, offset int
		names         []string
	}{
		{query: "", limit: 100, names: []string{"A.jar", "b.pom", "c-sources.jar"}},
		{query: "limit=0", limit: 100, names: []string{"A.jar", "b.pom", "c-sources.jar"}},
		{query: "limit=9999", limit: 200, names: []string{"A.jar", "b.pom", "c-sources.jar"}},
		{query: "limit=1&offset=1", limit: 1, offset: 1, names: []string{"b.pom"}},
		{query: "limit=-1&offset=1", limit: -1, offset: 1, names: []string{"b.pom", "c-sources.jar"}},
		{query: "offset=-3&limit=2", limit: 2, offset: -3, names: []string{"A.jar", "b.pom"}},
		{query: "sort_by=filename&limit=2", limit: 2, names: []string{"A.jar", "b.pom"}},
		{query: "sort_by=filename:asc&limit=2", limit: 2, names: []string{"A.jar", "b.pom"}},
		{query: "sort_by=filename:desc&limit=2", limit: 2, names: []string{"c-sources.jar", "b.pom"}},
		{query: "offset=1000&limit=2", limit: 2, offset: 1000, names: []string{}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			f := newMavenFilesHandlerTest(t, tc.query)
			f.expectRepository()
			f.expectInventory(mavenFilesTestInventory(), nil)
			response := f.response()
			names := make([]string, 0, len(response.Data))
			for _, item := range response.Data {
				names = append(names, item.Filename)
			}
			assert.NotNil(t, response.Data)
			assert.Equal(t, tc.names, names)
			assert.Equal(t, api.ResponseMetadata{Count: 3, Limit: tc.limit, Offset: tc.offset}, response.Meta)
		})
	}
}

func TestMavenPackageFilesValidationBeforeLookup(t *testing.T) {
	for _, download := range []bool{false, true} {
		for _, tc := range []struct {
			name, uuid, group, nameParam, version string
		}{
			{"UUID", "invalid", mavenFilesTestGroup, mavenFilesTestName, mavenFilesTestVersion},
			{"empty group", filesTestUUID, "", mavenFilesTestName, mavenFilesTestVersion},
			{"empty group segment", filesTestUUID, "org..example", mavenFilesTestName, mavenFilesTestVersion},
			{"slash group", filesTestUUID, "org/example", mavenFilesTestName, mavenFilesTestVersion},
			{"unicode group", filesTestUUID, "org.K", mavenFilesTestName, mavenFilesTestVersion},
			{"space artifact", filesTestUUID, mavenFilesTestGroup, "bad name", mavenFilesTestVersion},
			{"dot artifact", filesTestUUID, mavenFilesTestGroup, "..", mavenFilesTestVersion},
			{"empty version", filesTestUUID, mavenFilesTestGroup, mavenFilesTestName, ""},
			{"slash version", filesTestUUID, mavenFilesTestGroup, mavenFilesTestName, "1.0/other"},
			{"control version", filesTestUUID, mavenFilesTestGroup, mavenFilesTestName, "1.0\x00"},
		} {
			t.Run(fmt.Sprintf("%s/download=%t", tc.name, download), func(t *testing.T) {
				f := newMavenFilesHandlerTest(t, "")
				f.c.SetParamValues(tc.uuid, tc.group, tc.nameParam, tc.version)
				if download {
					f.download("A.jar")
				}
				f.serve(download)
				assert.Equal(t, http.StatusBadRequest, f.rr.Code)
			})
		}
	}
	for _, query := range []string{"sort_by=size", "sort_by=filename:bad", "sort_by=filename:", "sort_by=filename,size"} {
		f := newMavenFilesHandlerTest(t, query)
		f.serve(false)
		assert.Equal(t, http.StatusBadRequest, f.rr.Code)
	}
	for _, filename := range []string{"", ".", "..", "a/b", "a\\b", "a\x00b", "a\nb", "a\rb", "a\x7fb", "a\u0085b", "a\xffb"} {
		t.Run("filename/"+strconv.Quote(filename), func(t *testing.T) {
			f := newMavenFilesHandlerTest(t, "")
			f.download(filename)
			f.serve(true)
			assert.Equal(t, http.StatusBadRequest, f.rr.Code)
		})
	}
}

func TestMavenPackageFilesGuardsAndSanitizedErrors(t *testing.T) {
	for _, download := range []bool{false, true} {
		for _, scenario := range []string{"hidden", "DAO failure", "non-Lightwell", "wrong type", "missing base", "missing owner", "domain failure", "empty domain", "inventory failure", "empty release"} {
			t.Run(fmt.Sprintf("%s/download=%t", scenario, download), func(t *testing.T) {
				f := newMavenFilesHandlerTest(t, "")
				if download {
					f.download("A.jar")
				}
				status := http.StatusInternalServerError
				privateErr := errors.New("secret https://admin:password@internal.invalid/raw-body")
				var logs bytes.Buffer
				logger := zerolog.New(&logs)
				f.c.SetRequest(f.c.Request().WithContext(logger.WithContext(f.c.Request().Context())))
				switch scenario {
				case "hidden", "DAO failure":
					var err error
					if scenario == "DAO failure" {
						err = privateErr
					} else {
						status = http.StatusNotFound
					}
					f.reg.RepositoryConfig.On("List", f.c.Request().Context(), test_handler.MockOrgId, api.PaginationData{Limit: 1}, api.FilterData{UUID: filesTestUUID}).
						Return(api.RepositoryCollectionResponse{}, int64(0), err).Once()
				default:
					switch scenario {
					case "non-Lightwell":
						f.repo.Origin, status = config.OriginExternal, http.StatusNotFound
					case "wrong type":
						f.repo.ContentType, status = config.ContentTypePython, http.StatusBadRequest
					case "missing base":
						f.repo.PublishedDistBasePath = ""
					case "missing owner":
						f.repo.OrgID = ""
					}
					f.expectRepository()
					switch scenario {
					case "domain failure":
						f.reg.Domain.On("Fetch", f.c.Request().Context(), f.repo.OrgID).Return("", privateErr).Once()
					case "empty domain":
						f.reg.Domain.On("Fetch", f.c.Request().Context(), f.repo.OrgID).Return("", nil).Once()
					case "inventory failure":
						f.expectInventory(mavenFilesTestInventory(), privateErr)
					case "empty release":
						f.expectInventory(nil, nil)
						status = http.StatusNotFound
					}
				}
				f.serve(download)
				assert.Equal(t, status, f.rr.Code, f.rr.Body.String())
				for _, private := range []string{"secret", "password", "internal.invalid", "raw-body", "private/content"} {
					assert.NotContains(t, f.rr.Body.String()+logs.String(), private)
				}
				assert.Empty(t, f.rr.Header().Get("Content-Disposition"))
			})
		}
	}
}

type mavenDownloadClientFunc func(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error)

func (f mavenDownloadClientFunc) OpenMavenPackageFile(ctx context.Context, domain, base, path string, size *int64) (*lightwell_content_client.FileResponse, error) {
	return f(ctx, domain, base, path, size)
}

func (f mavenDownloadClientFunc) OpenPythonPackageFile(context.Context, string, string, zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
	return nil, errors.New("unexpected Python content request")
}

func TestMavenPackageFileDownloadBytesAndSelection(t *testing.T) {
	for _, tc := range []struct {
		filename string
		length   int64
		data     []byte
	}{
		{"A.jar", 6, []byte{'P', 'K', 0, 255, 128, '\n'}},
		{"b.pom", 4, []byte("<p/>")},
		{"c-sources.jar", -1, []byte("unknown size")},
		{"empty.jar", 0, []byte{}},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			f := newMavenFilesHandlerTest(t, "limit=1&offset=999&sort_by=size")
			f.download(tc.filename)
			f.repo.OrgID = "shared-owner"
			f.expectRepository()
			file := pulp_client.MavenPackageFile{Filename: tc.filename, RelativePath: "ch/qos/logback/logback-core/" + mavenFilesTestVersion + "/" + tc.filename}
			if tc.length >= 0 {
				file.Size = &tc.length
			}
			f.expectInventory([]pulp_client.MavenPackageFile{{Filename: "different.jar"}, file}, nil)
			body := &pythonDownloadBody{Reader: bytes.NewReader(tc.data)}
			var openedContext context.Context
			f.handler.ContentClient = mavenDownloadClientFunc(func(ctx context.Context, domain, base, relativePath string, size *int64) (*lightwell_content_client.FileResponse, error) {
				openedContext = ctx
				assert.NoError(t, ctx.Err())
				assert.Equal(t, filesTestDomain, domain)
				assert.Equal(t, mavenFilesTestBase, base)
				assert.Equal(t, file.RelativePath, relativePath)
				assert.Equal(t, file.Size, size)
				return &lightwell_content_client.FileResponse{Body: body, ContentLength: tc.length}, nil
			})
			f.c.Request().Header.Set("Range", "bytes=0-1")
			f.c.Request().Header.Set("If-None-Match", "ignored")
			f.serve(true)
			assert.Equal(t, http.StatusOK, f.rr.Code)
			assert.True(t, bytes.Equal(tc.data, f.rr.Body.Bytes()))
			assert.Equal(t, sha256.Sum256(tc.data), sha256.Sum256(f.rr.Body.Bytes()))
			assert.True(t, body.closed)
			require.NotNil(t, openedContext)
			assert.ErrorIs(t, openedContext.Err(), context.Canceled)
			assert.Equal(t, "application/octet-stream", f.rr.Header().Get("Content-Type"))
			assert.Equal(t, "private, no-store", f.rr.Header().Get("Cache-Control"))
			assert.Equal(t, "nosniff", f.rr.Header().Get("X-Content-Type-Options"))
			kind, params, err := mime.ParseMediaType(f.rr.Header().Get("Content-Disposition"))
			require.NoError(t, err)
			assert.Equal(t, "attachment", kind)
			assert.Equal(t, tc.filename, params["filename"])
			if tc.length < 0 {
				assert.Empty(t, f.rr.Header().Get("Content-Length"))
			} else {
				assert.Equal(t, strconv.FormatInt(tc.length, 10), f.rr.Header().Get("Content-Length"))
			}
			for _, header := range []string{"Set-Cookie", "WWW-Authenticate", "Location", "Accept-Ranges", "ETag"} {
				assert.Empty(t, f.rr.Header().Get(header))
			}
		})
	}
	for _, filename := range []string{"absent.jar", "a.jar"} {
		t.Run("missing/"+filename, func(t *testing.T) {
			f := newMavenFilesHandlerTest(t, "")
			f.download(filename)
			f.expectRepository()
			f.expectInventory(mavenFilesTestInventory(), nil)
			f.serve(true)
			assert.Equal(t, http.StatusNotFound, f.rr.Code)
		})
	}
}

func TestMavenPackageFileDownloadOpenErrors(t *testing.T) {
	for _, kind := range []lightwell_content_client.ErrorKind{lightwell_content_client.NotFoundError, lightwell_content_client.UpstreamError, lightwell_content_client.TransportError, "untyped", "nil client"} {
		t.Run(string(kind), func(t *testing.T) {
			f := newMavenFilesHandlerTest(t, "")
			f.download("A.jar")
			var logs bytes.Buffer
			logger := zerolog.New(&logs)
			f.c.SetRequest(f.c.Request().WithContext(logger.WithContext(f.c.Request().Context())))
			f.expectRepository()
			f.expectInventory(mavenFilesTestInventory(), nil)
			f.handler.ContentClient = mavenDownloadClientFunc(func(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
				if kind == "untyped" {
					return nil, errors.New("secret https://user:password@internal.invalid/raw-body")
				}
				return nil, fmt.Errorf("secret https://user:password@internal.invalid/raw-body: %w", &lightwell_content_client.Error{Kind: kind, StatusCode: 502})
			})
			if kind == "nil client" {
				f.handler.ContentClient = nil
			}
			f.serve(true)
			status := http.StatusInternalServerError
			if kind == lightwell_content_client.NotFoundError {
				status = http.StatusNotFound
			}
			assert.Equal(t, status, f.rr.Code)
			for _, private := range []string{"secret", "password", "internal.invalid", "raw-body"} {
				assert.NotContains(t, f.rr.Body.String()+logs.String(), private)
			}
			assert.Empty(t, f.rr.Header().Get("Content-Disposition"))
		})
	}
}

func (f mavenDownloadClientFunc) OpenNpmPackageFile(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
	return nil, errors.New("unexpected npm content request")
}
