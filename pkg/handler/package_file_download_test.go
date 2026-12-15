package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pythonDownloadClientFunc func(context.Context, string, string, zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error)

func (f pythonDownloadClientFunc) OpenPythonPackageFile(ctx context.Context, domain, base string, file zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
	return f(ctx, domain, base, file)
}

func (f pythonDownloadClientFunc) OpenMavenPackageFile(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
	return nil, errors.New("unexpected Maven content request")
}

type pythonDownloadBody struct {
	io.Reader
	closed bool
}

func (b *pythonDownloadBody) Close() error { b.closed = true; return nil }

func newPythonDownloadTest(t *testing.T, filename string) *pythonFilesHandlerTest {
	t.Helper()
	f := newPythonFilesHandlerTest(t, "limit=1&offset=999&sort_by=size")
	f.c.Request().URL.RawPath = "" // Direct-context params are already decoded.
	f.c.SetParamNames("uuid", "name", "version", "filename")
	f.c.SetParamValues(filesTestUUID, "Lightwell__Fixture", filesTestVersion, filename)
	f.handler.ContentClient = pythonDownloadClientFunc(func(context.Context, string, string, zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
		t.Error("unexpected binary content request")
		return nil, errors.New("unexpected content request")
	})
	return f
}

func servePythonDownload(f *pythonFilesHandlerTest) {
	if err := f.handler.DownloadPythonPackageFile(f.c); err != nil {
		f.c.Error(err)
	}
}

func TestPythonFileDownloadBytesAndHeaders(t *testing.T) {
	for _, tc := range []struct {
		filename string
		length   int64
		data     []byte
	}{
		{"fixture-3.0.1+rhlw.2-py3-none-any.whl", 6, []byte{'P', 'K', 0, 255, 128, '\n'}},
		{"fixture-3.0.1+rhlw.1.tar.gz", 4, []byte{31, 139, 8, 0}},
		{"future café \"+%2B.binary", -1, []byte("unknown kind and size")},
		{"empty.whl", 0, []byte{}},
		{"one-byte.whl", 1, []byte{0xff}},
		{"large.whl", 512 * 1024, bytes.Repeat([]byte{0xff}, 512*1024)},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			f := newPythonDownloadTest(t, tc.filename)
			f.repo.OrgID = "shared-owner"
			f.expectRepository()
			file := zest.PythonPythonPackageContentResponse{Filename: &tc.filename, Packagetype: zest.PtrString("future_type"), Sha256: zest.PtrString("digest")}
			if tc.length >= 0 {
				file.Size = &tc.length
			}
			f.expectInventory(append(pythonFilesTestInventory(), file), nil)
			body := &pythonDownloadBody{Reader: bytes.NewReader(tc.data)}
			f.handler.ContentClient = pythonDownloadClientFunc(func(ctx context.Context, domain, base string, selected zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
				assert.NoError(t, ctx.Err())
				assert.Equal(t, filesTestDomain, domain)
				assert.Equal(t, filesTestBasePath, base)
				assert.Equal(t, file, selected)
				return &lightwell_content_client.FileResponse{Body: body, ContentLength: tc.length}, nil
			})
			for _, header := range []string{"Range", "If-None-Match", "If-Modified-Since"} {
				f.c.Request().Header.Set(header, "ignored")
			}
			servePythonDownload(f)
			assert.Equal(t, http.StatusOK, f.rr.Code)
			assert.True(t, bytes.Equal(tc.data, f.rr.Body.Bytes()))
			assert.Equal(t, sha256.Sum256(tc.data), sha256.Sum256(f.rr.Body.Bytes()))
			assert.True(t, body.closed)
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
}

func TestPythonFileDownloadRejectsUnsafeFilename(t *testing.T) {
	for _, name := range []string{"", ".", "..", "a/b", "a\\b", "a\x00b", "a\nb", "a\rb", "a\x7fb", "a\u0085b", "a\xffb"} {
		t.Run(name, func(t *testing.T) {
			f := newPythonDownloadTest(t, name)
			servePythonDownload(f)
			assert.Equal(t, http.StatusBadRequest, f.rr.Code)
		})
	}
	f := newPythonDownloadTest(t, "%bad%")
	f.c.Request().URL.RawPath = "/raw"
	servePythonDownload(f)
	assert.Equal(t, http.StatusBadRequest, f.rr.Code)
}

func TestPythonFileDownloadGuards(t *testing.T) {
	for _, scenario := range []string{"hidden", "DAO failure", "non-Lightwell", "wrong type", "missing base", "missing owner", "domain failure", "empty domain", "inventory failure", "empty release", "missing file", "case mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPythonDownloadTest(t, "A.whl")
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
					f.repo.ContentType, status = config.ContentTypeMaven, http.StatusBadRequest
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
					f.expectInventory(pythonFilesTestInventory(), privateErr)
				case "empty release":
					f.expectInventory(nil, nil)
					status = http.StatusNotFound
				case "missing file", "case mismatch":
					name := "absent.whl"
					if scenario == "case mismatch" {
						name = "a.whl"
					}
					f.c.SetParamValues(filesTestUUID, "Lightwell__Fixture", filesTestVersion, name)
					f.expectInventory(pythonFilesTestInventory(), nil)
					status = http.StatusNotFound
				}
			}
			servePythonDownload(f)
			assert.Equal(t, status, f.rr.Code, f.rr.Body.String())
			if status == http.StatusInternalServerError {
				var diagnostic map[string]any
				require.NoError(t, json.Unmarshal(logs.Bytes(), &diagnostic))
				stage := "mapping"
				switch scenario {
				case "DAO failure":
					stage = "repository"
				case "domain failure":
					stage = "domain"
				case "inventory failure":
					stage = "inventory"
				}
				assert.Equal(t, stage, diagnostic["stage"])
			}
			for _, private := range []string{"secret", "password", "internal.invalid", "raw-body"} {
				assert.NotContains(t, f.rr.Body.String()+logs.String(), private)
			}
			assert.Empty(t, f.rr.Header().Get("Content-Disposition"))
		})
	}
}

func TestPythonFileDownloadOpenErrors(t *testing.T) {
	for _, kind := range []lightwell_content_client.ErrorKind{lightwell_content_client.ConfigurationError, lightwell_content_client.MappingError, lightwell_content_client.NotFoundError, lightwell_content_client.UpstreamError, lightwell_content_client.TransportError, lightwell_content_client.MetadataError, "untyped", "nil client"} {
		t.Run(string(kind), func(t *testing.T) {
			f := newPythonDownloadTest(t, "A.whl")
			var logs bytes.Buffer
			logger := zerolog.New(&logs)
			f.c.SetRequest(f.c.Request().WithContext(logger.WithContext(f.c.Request().Context())))
			f.expectRepository()
			f.expectInventory(pythonFilesTestInventory(), nil)
			f.handler.ContentClient = pythonDownloadClientFunc(func(context.Context, string, string, zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
				if kind == "untyped" {
					return nil, ce.NewErrorResponse(400, "secret", "https://user:password@internal.invalid")
				}
				return nil, fmt.Errorf("secret https://user:password@internal.invalid: %w", &lightwell_content_client.Error{Kind: kind, StatusCode: 502})
			})
			if kind == "nil client" {
				f.handler.ContentClient = nil
			}
			servePythonDownload(f)
			status := http.StatusInternalServerError
			if kind == lightwell_content_client.NotFoundError {
				status = http.StatusNotFound
			}
			assert.Equal(t, status, f.rr.Code)
			var diagnostic map[string]any
			require.NoError(t, json.Unmarshal(logs.Bytes(), &diagnostic))
			if kind != "untyped" && kind != "nil client" {
				assert.Equal(t, string(kind), diagnostic["kind"])
				assert.Equal(t, float64(502), diagnostic["status_code"])
				assert.Equal(t, "open", diagnostic["stage"])
			}
			assert.NotContains(t, f.rr.Body.String()+logs.String(), "secret")
			assert.NotContains(t, f.rr.Body.String()+logs.String(), "internal.invalid")
			assert.Empty(t, f.rr.Header().Get("Content-Disposition"))
		})
	}
}

func TestPythonFileDownloadInvalidResponse(t *testing.T) {
	for _, scenario := range []string{"nil response", "nil body", "invalid length", "inventory mismatch", "nonempty zero", "errored zero"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPythonDownloadTest(t, "A.whl")
			f.expectRepository()
			files := pythonFilesTestInventory()
			if scenario == "inventory mismatch" {
				files[0].Size = zest.PtrInt64(9)
			}
			f.expectInventory(files, nil)
			body := &pythonDownloadBody{Reader: strings.NewReader("extra")}
			opened := &lightwell_content_client.FileResponse{Body: body, ContentLength: 0}
			switch scenario {
			case "nil response":
				opened = nil
			case "nil body":
				opened.Body = nil
			case "invalid length":
				opened.ContentLength = -2
			case "inventory mismatch":
				opened.ContentLength = -1
			case "errored zero":
				body.Reader = errorPythonDownloadReader{}
			}
			f.handler.ContentClient = pythonDownloadClientFunc(func(context.Context, string, string, zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
				return opened, nil
			})
			servePythonDownload(f)
			assert.Equal(t, http.StatusInternalServerError, f.rr.Code)
			assert.Empty(t, f.rr.Header().Get("Content-Disposition"))
			if scenario != "nil response" && scenario != "nil body" {
				assert.True(t, body.closed)
			}
		})
	}
}

type errorPythonDownloadReader struct{}

func (errorPythonDownloadReader) Read([]byte) (int, error) {
	return 0, errors.New("secret upstream read error")
}

func TestPythonFileDownloadStreamFailuresCloseBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		length int64
		reader io.Reader
	}{
		{"short", 100, strings.NewReader("partial")},
		{"overlong", 3, strings.NewReader("longer")},
		{"known read error", 3, io.MultiReader(strings.NewReader("abc"), errorPythonDownloadReader{})},
		{"unknown read error", -1, io.MultiReader(strings.NewReader("partial"), errorPythonDownloadReader{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPythonDownloadTest(t, "A.whl")
			f.expectRepository()
			f.expectInventory(pythonFilesTestInventory(), nil)
			body := &pythonDownloadBody{Reader: tc.reader}
			var openedCtx context.Context
			f.handler.ContentClient = pythonDownloadClientFunc(func(ctx context.Context, _, _ string, _ zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
				openedCtx = ctx
				return &lightwell_content_client.FileResponse{Body: body, ContentLength: tc.length}, nil
			})
			require.PanicsWithValue(t, http.ErrAbortHandler, func() { servePythonDownload(f) })
			assert.True(t, f.c.Response().Committed)
			assert.True(t, body.closed)
			assert.ErrorIs(t, openedCtx.Err(), context.Canceled)
			assert.NotContains(t, f.rr.Body.String(), "secret")
			assert.NotContains(t, f.rr.Body.String(), "errors")
		})
	}
}

type pythonDownloadErrorReader struct{ err error }

func (r pythonDownloadErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestPythonFileDownloadAbortDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name     string
		length   int64
		reader   io.Reader
		canceled bool
	}{
		{"canceled", -1, pythonDownloadErrorReader{context.Canceled}, false},
		{"canceled", -1, errorPythonDownloadReader{}, true},
		{"timeout", -1, pythonDownloadErrorReader{context.DeadlineExceeded}, false},
		{"body_inactivity_timeout", -1, pythonDownloadErrorReader{lightwell_content_client.ErrBodyInactivityTimeout}, false},
		{"size_limit", -1, pythonDownloadErrorReader{lightwell_content_client.ErrDownloadSizeLimit}, false},
		{"length_mismatch", 3, strings.NewReader("ab"), false},
		{"length_mismatch", 3, strings.NewReader("abcd"), false},
		// Cancellation during the final EOF probe must retain its class.
		{"canceled", 3, io.MultiReader(strings.NewReader("ab"), pythonDownloadErrorReader{context.Canceled}), false},
		{"other", -1, errorPythonDownloadReader{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPythonDownloadTest(t, "A.whl")
			var logs bytes.Buffer
			logger := zerolog.New(&logs)
			ctx, cancel := context.WithCancel(logger.WithContext(f.c.Request().Context()))
			defer cancel()
			f.c.SetRequest(f.c.Request().WithContext(ctx))
			f.expectRepository()
			f.expectInventory(pythonFilesTestInventory(), nil)
			body := &pythonDownloadBody{Reader: tc.reader}
			f.handler.ContentClient = pythonDownloadClientFunc(func(context.Context, string, string, zest.PythonPythonPackageContentResponse) (*lightwell_content_client.FileResponse, error) {
				if tc.canceled {
					cancel()
				}
				return &lightwell_content_client.FileResponse{Body: body, ContentLength: tc.length}, nil
			})
			require.PanicsWithValue(t, http.ErrAbortHandler, func() { servePythonDownload(f) })
			assert.True(t, body.closed)
			var diagnostic map[string]any
			require.NoError(t, json.Unmarshal(logs.Bytes(), &diagnostic))
			assert.Equal(t, tc.name, diagnostic["error_class"])
			assert.Equal(t, "stream", diagnostic["stage"])
			assert.NotContains(t, logs.String()+f.rr.Body.String(), "secret")
		})
	}
}

func (f pythonDownloadClientFunc) OpenNpmPackageFile(context.Context, string, string, string, *int64) (*lightwell_content_client.FileResponse, error) {
	return nil, errors.New("unexpected npm content request")
}
