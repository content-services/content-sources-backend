package router

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/handler/lightwell"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const npmFilesRoute = "/repositories/:uuid/javascript_packages/:scope/:name/:version/files"

func npmFilesPath(prefix, scope, name, version string) string {
	return prefix + "/repositories/" + downloadRepoUUID + "/javascript_packages/" + scope + "/" + name + "/" + version + "/files"
}

func npmDownloadPath(prefix, version, filename string) string {
	return npmFilesPath(prefix, "@fixture", "test-library", version) + "/" + url.PathEscape(filename)
}

func npmFilesHTTPRouter(t *testing.T, content lightwell_content_client.Client, files []pulp_client.NpmPackageFile, version string, allowed bool, guards ...echo.MiddlewareFunc) *echo.Echo {
	t.Helper()
	features := config.Get().Features
	t.Cleanup(func() { config.Get().Features = features })
	config.Get().Features.Kessel = config.Feature{}
	config.Get().Features.LightwellTerms = config.Feature{}
	e := ConfigureEcho(context.Background(), false)
	e.Use(middleware.WrapMiddlewareWithSkipper(identity.EnforceIdentity, middleware.SkipMiddleware))
	e.Use(middleware.EnforceOrgId, middleware.EnforceConsistentOrgId)
	reg := dao.GetMockDaoRegistry(t)
	pulp := pulp_client.NewMockPulpClient(t)
	if allowed && files != nil {
		repo := api.RepositoryResponse{UUID: downloadRepoUUID, OrgID: "shared-owner", Origin: config.OriginLightwell, ContentType: config.ContentTypeNpm, PublishedDistBasePath: "javascript/remediated"}
		reg.RepositoryConfig.On("List", mock.Anything, test_handler.MockOrgId, api.PaginationData{Limit: 1}, api.FilterData{UUID: downloadRepoUUID}).
			Return(api.RepositoryCollectionResponse{Data: []api.RepositoryResponse{repo}}, int64(1), nil).Once()
		reg.Domain.On("Fetch", mock.Anything, "shared-owner").Return("owner-domain", nil).Once()
		pulp.On("WithDomain", "owner-domain").Return(pulp).Once()
		pulp.On("ListNpmPackageFiles", mock.Anything, "javascript/remediated", "@fixture", "test-library", version).Return(files, nil).Once()
	}
	rbacClient := rbac.NewMockClientWrapper(t)
	rbacClient.On("Allowed", mock.Anything, rbac.ResourceRepositories, rbac.RbacVerbRead).Return(allowed, nil).Maybe()
	e.Use(middleware.NewRbac(middleware.Rbac{RbacClient: rbacClient, PermissionsMap: rbac.ServicePermissions}))
	var fs feature_service_client.FeatureServiceClient
	lightwell.RegisterLightwellPackageRoutes(e.Group(lightwell.LightwellAPIPath), reg.ToDaoRegistry(), nil, pulp, content, &fs, guards...)
	for _, prefix := range []string{api.FullRootPath(), api.MajorRootPath()} {
		handler.RegisterPackageRoutes(e.Group(prefix), reg.ToDaoRegistry(), nil, pulp, content, guards...)
	}
	return e
}

func TestNpmPackageFilesHTTPRouteParity(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		t.Run(prefix, func(t *testing.T) {
			files := []pulp_client.NpmPackageFile{
				{Filename: "test-library-1.0.0-rhlw.2-sources.tgz"},
				{Filename: "test-library-1.0.0-rhlw.2.tgz"},
				{Filename: "test-library-1.0.0-rhlw.2.tar.gz"},
			}
			e := npmFilesHTTPRouter(t, nil, files, "1.0.0-rhlw.2", true)
			resource, verb, err := rbac.ServicePermissions.Permission(http.MethodGet, npmFilesRoute)
			require.NoError(t, err)
			assert.Equal(t, rbac.ResourceRepositories, resource)
			assert.Equal(t, rbac.RbacVerbRead, verb)
			target := npmFilesPath(prefix, "%40fixture", "test-library", "1.0.0-rhlw.2")
			req := httptest.NewRequest(http.MethodGet, target+"?limit=1&offset=1&sort_by=filename%3Adesc", nil)
			req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
			rr := httptest.NewRecorder()
			e.ServeHTTP(rr, req)
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			var response struct {
				Data []struct {
					Filename string `json:"filename"`
				} `json:"data"`
				Meta  api.ResponseMetadata `json:"meta"`
				Links api.Links            `json:"links"`
			}
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &response))
			require.Len(t, response.Data, 1)
			assert.Equal(t, "test-library-1.0.0-rhlw.2.tgz", response.Data[0].Filename)
			assert.Equal(t, api.ResponseMetadata{Count: 3, Limit: 1, Offset: 1}, response.Meta)
			for _, raw := range []string{response.Links.First, response.Links.Prev, response.Links.Next, response.Links.Last} {
				link, err := url.Parse(raw)
				require.NoError(t, err)
				assert.Equal(t, target, link.EscapedPath())
				assert.Equal(t, "filename:desc", link.Query().Get("sort_by"))
			}
		})
	}
}

func TestNpmPackageFilesHTTP2WithoutContentType(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		t.Run(prefix, func(t *testing.T) {
			e := npmFilesHTTPRouter(t, nil, []pulp_client.NpmPackageFile{{Filename: "custom-payload.tgz"}}, "1.0.0", true)
			server := httptest.NewUnstartedServer(e)
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+npmFilesPath(prefix, "%40fixture", "test-library", "1.0.0"), nil)
			require.NoError(t, err)
			req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
			req.Header.Set("Accept", "application/json")
			resp, err := server.Client().Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, 2, resp.ProtoMajor)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			var response api.NpmPackageFileCollectionResponse
			require.NoError(t, json.Unmarshal(body, &response))
			require.Len(t, response.Data, 1)
			assert.Equal(t, "custom-payload.tgz", response.Data[0].Filename)
		})
	}
}

func TestNpmFileDownloadHTTPRouteParity(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, http2 := range []bool{false, true} {
			for _, tc := range []struct {
				filename string
				data     []byte
				unknown  bool
			}{
				{"test-library-1.0.0-rhlw.2.tgz", []byte{'P', 'K', 0, 255, 128}, false},
				{"test-library-1.0.0-rhlw.2.tar.gz", []byte("<project/>"), false},
				{"test-library-1.0.0-rhlw.2-sources.tgz", []byte(`{"org_id":"another-private-org"}`), true},
				{"empty.tgz", []byte{}, false},
			} {
				t.Run(prefix+"/http2="+strconv.FormatBool(http2)+"/"+tc.filename, func(t *testing.T) {
					var requests atomic.Int32
					relativePath := "@fixture/test-library/1.0.0-rhlw.2/" + tc.filename
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						requests.Add(1)
						assert.Equal(t, "/api/pulp-content/owner-domain/javascript/remediated/"+relativePath, r.RequestURI)
						user, password, ok := r.BasicAuth()
						assert.True(t, ok)
						assert.Equal(t, "download-service", user)
						assert.Equal(t, "service-password", password)
						for _, header := range []string{api.IdentityHeader, "Cookie", "Range", "If-None-Match", "If-Modified-Since"} {
							assert.Empty(t, r.Header.Get(header))
						}
						if tc.unknown {
							assert.NoError(t, http.NewResponseController(w).Flush())
						} else {
							w.Header().Set("Content-Length", strconv.Itoa(len(tc.data)))
						}
						_, _ = w.Write(tc.data)
					}))
					t.Cleanup(upstream.Close)
					file := pulp_client.NpmPackageFile{Filename: tc.filename, RelativePath: relativePath}
					if !tc.unknown {
						size := int64(len(tc.data))
						file.Size = &size
					}
					e := npmFilesHTTPRouter(t, downloadContentClient(t, upstream.URL), []pulp_client.NpmPackageFile{file}, "1.0.0-rhlw.2", true)
					server := httptest.NewUnstartedServer(e)
					server.EnableHTTP2 = http2
					if http2 {
						server.StartTLS()
					} else {
						server.Start()
					}
					t.Cleanup(server.Close)
					resp := getDownload(t, server.Client(), server.URL+npmDownloadPath(prefix, "1.0.0-rhlw.2", tc.filename)+"?limit=1&offset=999&sort_by=size")
					defer resp.Body.Close()
					data, err := io.ReadAll(resp.Body)
					require.NoError(t, err)
					assert.Equal(t, http.StatusOK, resp.StatusCode)
					assert.Equal(t, http2, resp.ProtoMajor == 2)
					assert.Equal(t, tc.data, data)
					assert.Equal(t, "application/octet-stream", resp.Header.Get("Content-Type"))
					assert.Equal(t, "private, no-store", resp.Header.Get("Cache-Control"))
					assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
					kind, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
					require.NoError(t, err)
					assert.Equal(t, "attachment", kind)
					assert.Equal(t, tc.filename, params["filename"])
					if tc.unknown {
						assert.EqualValues(t, -1, resp.ContentLength)
					} else {
						assert.EqualValues(t, len(data), resp.ContentLength)
					}
					assert.EqualValues(t, 1, requests.Load())
				})
			}
		}
	}
}

func TestNpmPackageFilesHTTPAccessDenials(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, suffix := range []string{"", "/file.tgz"} {
			for _, hasIdentity := range []bool{false, true} {
				t.Run(prefix+suffix+"/identity="+strconv.FormatBool(hasIdentity), func(t *testing.T) {
					e := npmFilesHTTPRouter(t, nil, nil, "unused", false)
					req := httptest.NewRequest(http.MethodGet, npmFilesPath(prefix, "@fixture", "test-library", "1.0")+suffix, nil)
					if hasIdentity {
						req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
					}
					rr := httptest.NewRecorder()
					e.ServeHTTP(rr, req)
					status := http.StatusBadRequest
					if hasIdentity {
						status = http.StatusUnauthorized
					}
					assert.Equal(t, status, rr.Code, rr.Body.String())
				})
			}
		}
	}
}

func TestNpmPackageFilesHTTPMissingOrg(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, suffix := range []string{"", "/file.tgz"} {
			t.Run(prefix+suffix, func(t *testing.T) {
				e := npmFilesHTTPRouter(t, nil, nil, "unused", true)
				req := httptest.NewRequest(http.MethodGet, npmFilesPath(prefix, "@fixture", "test-library", "1.0")+suffix, nil)
				req.Header.Set(api.IdentityHeader, test_handler.EncodedCustomIdentity(t, identity.XRHID{Identity: identity.Identity{Type: "Associate"}}))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				assert.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
				assert.Contains(t, rr.Body.String(), `"title":"Missing org ID"`)
			})
		}
	}
}

func TestNpmPackageFilesHTTPRequireTermsGuard(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, suffix := range []string{"", "/file.tgz"} {
			t.Run(prefix+suffix, func(t *testing.T) {
				guard := func(next echo.HandlerFunc) echo.HandlerFunc {
					return func(c echo.Context) error {
						return c.String(http.StatusPreconditionRequired, "terms guard invoked")
					}
				}
				e := npmFilesHTTPRouter(t, nil, nil, "unused", true, guard)
				req := httptest.NewRequest(http.MethodGet, npmFilesPath(prefix, "@fixture", "test-library", "1.0")+suffix, nil)
				req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				assert.Equal(t, http.StatusPreconditionRequired, rr.Code)
				assert.Equal(t, "terms guard invoked", rr.Body.String())
			})
		}
	}
}

func TestNpmFileDownloadHTTPInterruptedStreams(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, http2 := range []bool{false, true} {
			t.Run(prefix+"/http2="+strconv.FormatBool(http2), func(t *testing.T) {
				first := []byte("partial-jar\x00\xff")
				finish := make(chan struct{})
				t.Cleanup(func() { close(finish) })
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = w.Write(first)
					assert.NoError(t, http.NewResponseController(w).Flush())
					select {
					case <-finish:
					case <-r.Context().Done():
						return
					}
					panic(http.ErrAbortHandler)
				}))
				t.Cleanup(upstream.Close)
				file := pulp_client.NpmPackageFile{Filename: "test-library.tgz", RelativePath: "@fixture/test-library/1.0/test-library.tgz"}
				e := npmFilesHTTPRouter(t, downloadContentClient(t, upstream.URL), []pulp_client.NpmPackageFile{file}, "1.0", true)
				server := httptest.NewUnstartedServer(e)
				server.EnableHTTP2 = http2
				if http2 {
					server.StartTLS()
				} else {
					server.Start()
				}
				t.Cleanup(server.Close)
				resp := getDownload(t, server.Client(), server.URL+npmDownloadPath(prefix, "1.0", file.Filename))
				defer resp.Body.Close()
				require.Equal(t, http.StatusOK, resp.StatusCode)
				initial := make([]byte, len(first))
				_, err := io.ReadFull(resp.Body, initial)
				require.NoError(t, err, "download must flush before upstream completion")
				assert.Equal(t, first, initial)
				finish <- struct{}{}
				rest, err := io.ReadAll(resp.Body)
				require.Error(t, err, "partial downloads must not finish successfully")
				assert.Empty(t, rest, "must not append JSON errors to binary bytes")
				assert.NoError(t, resp.Request.Context().Err())
			})
		}
	}
}

func TestNpmPackageFilesHTTPEncodedCoordinates(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		t.Run(prefix+"/valid", func(t *testing.T) {
			e := npmFilesHTTPRouter(t, nil, []pulp_client.NpmPackageFile{{Filename: "file.tgz"}}, "1.0.0+rhlw.2", true)
			target := npmFilesPath(prefix, "%40fixture", "test%2Dlibrary", "1.0.0%2Brhlw.2")
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
			rr := httptest.NewRecorder()
			e.ServeHTTP(rr, req)
			assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		})
		for _, pair := range [][2]string{{"%40fixture%2Fother", "test-library"}, {"%2540fixture", "test-library"}, {"%40fixture", "test%2Flibrary"}, {"%40fixture", "test%252Flibrary"}} {
			t.Run(prefix+pair[0]+pair[1], func(t *testing.T) {
				e := npmFilesHTTPRouter(t, nil, nil, "unused", true)
				req := httptest.NewRequest(http.MethodGet, npmFilesPath(prefix, pair[0], pair[1], "1.0.0"), nil)
				req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				assert.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
			})
		}
	}
}
