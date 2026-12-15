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
	npmFilesTestBase    = "javascript/remediated"
	npmFilesTestScope   = "@fixture"
	npmFilesTestName    = "fixture-package"
	npmFilesTestVersion = "1.2.12-rhlw.5"
)

type npmFilesHandlerTest struct{ *pythonFilesHandlerTest }

func newNpmFilesHandlerTest(t *testing.T, query string) *npmFilesHandlerTest {
	t.Helper()
	f := &npmFilesHandlerTest{newPythonFilesHandlerTest(t, query)}
	f.repo.ContentType, f.repo.PublishedDistBasePath = config.ContentTypeNpm, npmFilesTestBase
	f.c.Request().URL.Path = "/api/lightwell/v0.1/repositories/" + filesTestUUID + "/javascript_packages/" + npmFilesTestScope + "/" + npmFilesTestName + "/" + npmFilesTestVersion + "/files"
	f.c.Request().URL.RawPath = ""
	f.c.SetPath("/api/lightwell/v0.1/repositories/:uuid/javascript_packages/:scope/:name/:version/files")
	f.c.SetParamNames("uuid", "scope", "name", "version")
	f.c.SetParamValues(filesTestUUID, npmFilesTestScope, npmFilesTestName, npmFilesTestVersion)
	f.handler.ContentClient = npmDownloadClientFunc(func(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
		t.Error("unexpected Npm content request")
		return nil, errors.New("unexpected content request")
	})
	return f
}

func (f *npmFilesHandlerTest) expectInventory(files []pulp_client.NpmPackageFile, err error) {
	f.t.Helper()
	f.reg.Domain.On("Fetch", f.c.Request().Context(), f.repo.OrgID).Return(filesTestDomain, nil).Once()
	scoped := pulp_client.NewMockPulpClient(f.t)
	f.pulp.On("WithDomain", filesTestDomain).Return(scoped).Once()
	scoped.On("ListNpmPackageFiles", f.c.Request().Context(), npmFilesTestBase, f.c.Param("scope"), f.c.Param("name"), f.c.Param("version")).Return(files, err).Once()
}

func (f *npmFilesHandlerTest) download(filename string) {
	f.c.SetParamNames("uuid", "scope", "name", "version", "filename")
	f.c.SetParamValues(f.c.Param("uuid"), f.c.Param("scope"), f.c.Param("name"), f.c.Param("version"), filename)
}

func (f *npmFilesHandlerTest) serve(download bool) {
	f.t.Helper()
	var err error
	if download {
		err = f.handler.DownloadNpmPackageFile(f.c)
	} else {
		err = f.handler.ListNpmPackageFiles(f.c)
	}
	if err != nil {
		f.c.Error(err)
	}
}

func (f *npmFilesHandlerTest) response() api.NpmPackageFileCollectionResponse {
	f.t.Helper()
	f.serve(false)
	require.Equal(f.t, http.StatusOK, f.rr.Code, f.rr.Body.String())
	var response api.NpmPackageFileCollectionResponse
	require.NoError(f.t, json.Unmarshal(f.rr.Body.Bytes(), &response))
	return response
}

func npmFilesTestInventory() []pulp_client.NpmPackageFile {
	files := make([]pulp_client.NpmPackageFile, 3)
	for i, filename := range []string{"A.tgz", "b.tar.gz", "c-sources.tgz"} {
		files[i] = pulp_client.NpmPackageFile{
			Filename: filename, RelativePath: "@fixture/fixture-package/" + npmFilesTestVersion + "/" + filename,
			PulpHref: "/private/content/" + filename, Artifact: "/private/artifact/" + filename,
		}
	}
	return files
}

func TestNpmPackageFilesMappingAndNullableFields(t *testing.T) {
	f := newNpmFilesHandlerTest(t, "")
	f.expectRepository()
	digest := strings.Repeat("ab", 32)
	files := npmFilesTestInventory()
	files[0].Size, files[0].Sha256 = zest.PtrInt64(0), &digest
	files = append(files, pulp_client.NpmPackageFile{Filename: "d.unfamiliar", RelativePath: "private/path/d.unfamiliar"})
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
	assert.Equal(t, "tgz", response.Data[0]["packagetype"])
	assert.Equal(t, float64(0), response.Data[0]["size"])
	assert.Equal(t, digest, response.Data[0]["sha256"])
	assert.Equal(t, "tar.gz", response.Data[1]["packagetype"])
	assert.Equal(t, "tgz", response.Data[2]["packagetype"])
	assert.Equal(t, "unknown", response.Data[3]["category"])
	assert.Nil(t, response.Data[3]["packagetype"])
	assert.Nil(t, response.Data[3]["size"])
	assert.Nil(t, response.Data[3]["sha256"])
	for _, private := range []string{"private", "relative_path", "pulp_href", "artifact"} {
		assert.NotContains(t, f.rr.Body.String(), private)
	}
}

func TestNpmPackageFilesExactCoordinatesAndOwner(t *testing.T) {
	for _, owner := range []string{config.LightwellOrg, config.LightwellDemoOrg, "shared-owner"} {
		for _, scope := range []string{"-", "@one", "@two"} {
			for _, version := range []string{"1.0.0-rhlw.1", "1.0.0-rhlw.2", "1.0.0+rhlw.2"} {
				t.Run(owner+"/"+scope+"/"+version, func(t *testing.T) {
					f := newNpmFilesHandlerTest(t, "")
					f.repo.OrgID = owner
					f.c.SetParamValues(filesTestUUID, scope, "library_core", version)
					f.expectRepository()
					f.expectInventory(npmFilesTestInventory(), nil)
					assert.Len(t, f.response().Data, 3)
				})
			}
		}
	}
}

func TestNpmPackageFilesPaginationAndSorting(t *testing.T) {
	for _, tc := range []struct {
		query         string
		limit, offset int
		names         []string
	}{
		{query: "", limit: 100, names: []string{"A.tgz", "b.tar.gz", "c-sources.tgz"}},
		{query: "limit=0", limit: 100, names: []string{"A.tgz", "b.tar.gz", "c-sources.tgz"}},
		{query: "limit=9999", limit: 200, names: []string{"A.tgz", "b.tar.gz", "c-sources.tgz"}},
		{query: "limit=1&offset=1", limit: 1, offset: 1, names: []string{"b.tar.gz"}},
		{query: "limit=-1&offset=1", limit: -1, offset: 1, names: []string{"b.tar.gz", "c-sources.tgz"}},
		{query: "offset=-3&limit=2", limit: 2, offset: -3, names: []string{"A.tgz", "b.tar.gz"}},
		{query: "sort_by=filename&limit=2", limit: 2, names: []string{"A.tgz", "b.tar.gz"}},
		{query: "sort_by=filename:asc&limit=2", limit: 2, names: []string{"A.tgz", "b.tar.gz"}},
		{query: "sort_by=filename:desc&limit=2", limit: 2, names: []string{"c-sources.tgz", "b.tar.gz"}},
		{query: "offset=1000&limit=2", limit: 2, offset: 1000, names: []string{}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			f := newNpmFilesHandlerTest(t, tc.query)
			f.expectRepository()
			f.expectInventory(npmFilesTestInventory(), nil)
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

func TestNpmPackageFilesValidationBeforeLookup(t *testing.T) {
	for _, download := range []bool{false, true} {
		for _, tc := range []struct {
			name, uuid, scope, nameParam, version string
		}{
			{"UUID", "invalid", npmFilesTestScope, npmFilesTestName, npmFilesTestVersion},
			{"empty scope", filesTestUUID, "", npmFilesTestName, npmFilesTestVersion},
			{"slash scope", filesTestUUID, "@bad/scope", npmFilesTestName, npmFilesTestVersion},
			{"missing at sign", filesTestUUID, "other", npmFilesTestName, npmFilesTestVersion},
			{"unicode scope", filesTestUUID, "@K", npmFilesTestName, npmFilesTestVersion},
			{"space package name", filesTestUUID, npmFilesTestScope, "bad name", npmFilesTestVersion},
			{"dot package name", filesTestUUID, npmFilesTestScope, "..", npmFilesTestVersion},
			{"empty version", filesTestUUID, npmFilesTestScope, npmFilesTestName, ""},
			{"slash version", filesTestUUID, npmFilesTestScope, npmFilesTestName, "1.0/other"},
			{"control version", filesTestUUID, npmFilesTestScope, npmFilesTestName, "1.0\x00"},
		} {
			t.Run(fmt.Sprintf("%s/download=%t", tc.name, download), func(t *testing.T) {
				f := newNpmFilesHandlerTest(t, "")
				f.c.SetParamValues(tc.uuid, tc.scope, tc.nameParam, tc.version)
				if download {
					f.download("A.tgz")
				}
				f.serve(download)
				assert.Equal(t, http.StatusBadRequest, f.rr.Code)
			})
		}
	}
	for _, query := range []string{"sort_by=size", "sort_by=filename:bad", "sort_by=filename:", "sort_by=filename,size"} {
		f := newNpmFilesHandlerTest(t, query)
		f.serve(false)
		assert.Equal(t, http.StatusBadRequest, f.rr.Code)
	}
	for _, filename := range []string{"", ".", "..", "a/b", "a\\b", "a\x00b", "a\nb", "a\rb", "a\x7fb", "a\u0085b", "a\xffb"} {
		t.Run("filename/"+strconv.Quote(filename), func(t *testing.T) {
			f := newNpmFilesHandlerTest(t, "")
			f.download(filename)
			f.serve(true)
			assert.Equal(t, http.StatusBadRequest, f.rr.Code)
		})
	}
}

func TestNpmPackageFilesGuardsAndSanitizedErrors(t *testing.T) {
	for _, download := range []bool{false, true} {
		for _, scenario := range []string{"hidden", "DAO failure", "non-Lightwell", "wrong type", "missing base", "missing owner", "domain failure", "empty domain", "inventory failure", "empty release"} {
			t.Run(fmt.Sprintf("%s/download=%t", scenario, download), func(t *testing.T) {
				f := newNpmFilesHandlerTest(t, "")
				if download {
					f.download("A.tgz")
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
						f.expectInventory(npmFilesTestInventory(), privateErr)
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

type npmDownloadClientFunc func(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error)

func (f npmDownloadClientFunc) OpenNpmPackageFile(ctx context.Context, domain, base, path string, size *int64) (*lightwell_content_client.FileResponse, error) {
	return f(ctx, domain, base, path, size)
}

func (f npmDownloadClientFunc) OpenPythonPackageFile(context.Context, string, string, zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
	return nil, errors.New("unexpected Python content request")
}

func TestNpmPackageFileDownloadBytesAndSelection(t *testing.T) {
	for _, tc := range []struct {
		filename string
		length   int64
		data     []byte
	}{
		{"A.tgz", 6, []byte{'P', 'K', 0, 255, 128, '\n'}},
		{"b.tar.gz", 4, []byte("<p/>")},
		{"c-sources.tgz", -1, []byte("unknown size")},
		{"empty.tgz", 0, []byte{}},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			f := newNpmFilesHandlerTest(t, "limit=1&offset=999&sort_by=size")
			f.download(tc.filename)
			f.repo.OrgID = "shared-owner"
			f.expectRepository()
			file := pulp_client.NpmPackageFile{Filename: tc.filename, RelativePath: "@fixture/fixture-package/" + npmFilesTestVersion + "/" + tc.filename}
			if tc.length >= 0 {
				file.Size = &tc.length
			}
			f.expectInventory([]pulp_client.NpmPackageFile{{Filename: "different.tgz"}, file}, nil)
			body := &pythonDownloadBody{Reader: bytes.NewReader(tc.data)}
			var openedContext context.Context
			f.handler.ContentClient = npmDownloadClientFunc(func(ctx context.Context, domain, base, relativePath string, size *int64) (*lightwell_content_client.FileResponse, error) {
				openedContext = ctx
				assert.NoError(t, ctx.Err())
				assert.Equal(t, filesTestDomain, domain)
				assert.Equal(t, npmFilesTestBase, base)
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
	for _, filename := range []string{"absent.tgz", "a.tgz"} {
		t.Run("missing/"+filename, func(t *testing.T) {
			f := newNpmFilesHandlerTest(t, "")
			f.download(filename)
			f.expectRepository()
			f.expectInventory(npmFilesTestInventory(), nil)
			f.serve(true)
			assert.Equal(t, http.StatusNotFound, f.rr.Code)
		})
	}
}

func TestNpmPackageFileDownloadOpenErrors(t *testing.T) {
	for _, kind := range []lightwell_content_client.ErrorKind{lightwell_content_client.NotFoundError, lightwell_content_client.UpstreamError, lightwell_content_client.TransportError, "untyped", "nil client"} {
		t.Run(string(kind), func(t *testing.T) {
			f := newNpmFilesHandlerTest(t, "")
			f.download("A.tgz")
			var logs bytes.Buffer
			logger := zerolog.New(&logs)
			f.c.SetRequest(f.c.Request().WithContext(logger.WithContext(f.c.Request().Context())))
			f.expectRepository()
			f.expectInventory(npmFilesTestInventory(), nil)
			f.handler.ContentClient = npmDownloadClientFunc(func(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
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

func (f npmDownloadClientFunc) OpenMavenPackageFile(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
	return nil, errors.New("unexpected Maven content request")
}
