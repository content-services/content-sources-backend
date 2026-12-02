package router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/clients/terms_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/handler/lightwell"
	"github.com/content-services/content-sources-backend/pkg/instrumentation"
	"github.com/content-services/content-sources-backend/pkg/middleware"
	"github.com/content-services/content-sources-backend/pkg/rbac"
	test_handler "github.com/content-services/content-sources-backend/pkg/test/handler"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/labstack/echo/v4"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const downloadRepoUUID = "550e8400-e29b-41d4-a716-446655440007"

func downloadPrefixes() []string {
	return []string{lightwell.LightwellAPIPath, api.FullRootPath(), api.MajorRootPath()}
}

func downloadPath(prefix, version, filename string) string {
	return prefix + "/repositories/" + downloadRepoUUID + "/python_packages/Lightwell__Fixture/" + version + "/files/" + url.PathEscape(filename)
}

func downloadContentClient(t *testing.T, origin string, configure ...func(*config.Lightwell)) lightwell_content_client.Client {
	t.Helper()
	previous := config.Get().Clients
	t.Cleanup(func() { config.Get().Clients = previous })
	cfg := &config.Get().Clients
	cfg.Pulp.ContentOrigin, cfg.Pulp.LightwellContentOrigin = origin, ""
	cfg.Pulp.ContentPathPrefix = "/api/pulp-content/"
	cfg.Pulp.Proxy, cfg.Pulp.CACert, cfg.Pulp.CACertPath = "", "", ""
	cfg.Lightwell.Username, cfg.Lightwell.Password = "download-service", "service-password"
	for _, apply := range configure {
		apply(&cfg.Lightwell)
	}
	return lightwell_content_client.NewClient()
}

func downloadHTTPRouter(t *testing.T, content lightwell_content_client.Client, files []zest.PythonPythonPackageContentResponse, version string, allowed bool) *echo.Echo {
	t.Helper()
	features := config.Get().Features
	t.Cleanup(func() { config.Get().Features = features })
	config.Get().Features.Kessel = config.Feature{}
	config.Get().Features.LightwellTerms = config.Feature{}
	// Use the application's global middleware and error handler, with injected
	// DAO/Pulp/RBAC boundaries. This catches middleware swallowing an abort.
	e := ConfigureEcho(context.Background(), false)
	e.Use(middleware.WrapMiddlewareWithSkipper(identity.EnforceIdentity, middleware.SkipMiddleware))
	e.Use(middleware.EnforceOrgId, middleware.EnforceConsistentOrgId)
	e.Use(middleware.CreateMetricsMiddleware(instrumentation.NewMetrics(prometheus.NewRegistry())))
	reg := dao.GetMockDaoRegistry(t)
	pulp := pulp_client.NewMockPulpClient(t)
	// A nil inventory means no repository or Pulp lookup is expected, even
	// when RBAC allows the request.
	if allowed && files != nil {
		repo := api.RepositoryResponse{UUID: downloadRepoUUID, OrgID: "shared-owner", Origin: config.OriginLightwell, ContentType: config.ContentTypePython, PublishedDistBasePath: "python/remediated"}
		reg.RepositoryConfig.On("List", mock.Anything, test_handler.MockOrgId, api.PaginationData{Limit: 1}, api.FilterData{UUID: downloadRepoUUID}).
			Return(api.RepositoryCollectionResponse{Data: []api.RepositoryResponse{repo}}, int64(1), nil).Once()
		reg.Domain.On("Fetch", mock.Anything, "shared-owner").Return("owner-domain", nil).Once()
		pulp.On("WithDomain", "owner-domain").Return(pulp).Once()
		pulp.On("ListPythonPackageFiles", mock.Anything, "python/remediated", "lightwell-fixture", version).Return(files, nil).Once()
	}
	rbacClient := rbac.NewMockClientWrapper(t)
	rbacClient.On("Allowed", mock.Anything, rbac.ResourceRepositories, rbac.RbacVerbRead).Return(allowed, nil).Maybe()
	e.Use(middleware.NewRbac(middleware.Rbac{RbacClient: rbacClient, PermissionsMap: rbac.ServicePermissions}))
	var fs feature_service_client.FeatureServiceClient
	var ts terms_service_client.TermsServiceClient
	terms := middleware.RequireTermsAcceptance(ts, fs)
	lightwell.RegisterLightwellPackageRoutes(e.Group(lightwell.LightwellAPIPath), reg.ToDaoRegistry(), nil, pulp, content, &fs, terms)
	for _, prefix := range []string{api.FullRootPath(), api.MajorRootPath()} {
		handler.RegisterPackageRoutes(e.Group(prefix), reg.ToDaoRegistry(), nil, pulp, content, terms)
	}
	return e
}

func getDownload(t *testing.T, client *http.Client, target string) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	require.NoError(t, err)
	req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
	req.Header.Set("Range", "bytes=1-2")
	req.Header.Set("If-None-Match", "ignored")
	req.Header.Set("If-Modified-Since", "Wed, 21 Oct 2015 07:28:00 GMT")
	resp, err := client.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestPythonFileDownloadHTTPRouteParity(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, tc := range []struct {
			filename, versionPath, version string
			unknown                        bool
			data                           []byte
		}{
			{"fixture-3.0.1+rhlw.2-py3-none-any.whl", "3.0.1%2Brhlw.2", "3.0.1+rhlw.2", false, []byte{'P', 'K', 0, 255, 128}},
			{"fixture-3.0.1+rhlw.1.tar.gz", "3.0.1+rhlw.1", "3.0.1+rhlw.1", false, []byte{31, 139, 8, 0}},
			{"future café \"+%2B.binary", "3.0.1%252Brhlw.2", "3.0.1%2Brhlw.2", true, []byte("unknown kind")},
			{"json-shaped.binary", "3.0.1%2Brhlw.2", "3.0.1+rhlw.2", true, []byte(`{"org_id":"another-private-org"}`)},
			{"empty.whl", "3.0.1%2Brhlw.2", "3.0.1+rhlw.2", false, []byte{}},
		} {
			t.Run(prefix+"/"+tc.filename, func(t *testing.T) {
				var requests atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, "/api/pulp-content/owner-domain/python/remediated/"+strings.ReplaceAll(url.PathEscape(tc.filename), "+", "%2B"), r.RequestURI)
					user, password, ok := r.BasicAuth()
					assert.True(t, ok)
					assert.Equal(t, "download-service", user)
					assert.Equal(t, "service-password", password)
					for _, header := range []string{api.IdentityHeader, "Cookie", "Range", "If-None-Match", "If-Modified-Since"} {
						assert.Empty(t, r.Header.Get(header))
					}
					w.Header().Set("Set-Cookie", "private-secret")
					w.Header().Set("ETag", "private-secret")
					w.Header().Set("Location", "https://private.invalid")
					if tc.unknown {
						assert.NoError(t, http.NewResponseController(w).Flush())
					} else {
						w.Header().Set("Content-Length", strconv.Itoa(len(tc.data)))
					}
					_, _ = w.Write(tc.data)
				}))
				t.Cleanup(upstream.Close)
				file := zest.PythonPythonPackageContentResponse{Filename: &tc.filename, Packagetype: zest.PtrString("future_type")}
				if !tc.unknown {
					file.Size = zest.PtrInt64(int64(len(tc.data)))
				}
				router := downloadHTTPRouter(t, downloadContentClient(t, upstream.URL), []zest.PythonPythonPackageContentResponse{file}, tc.version, true)
				server := httptest.NewServer(router)
				t.Cleanup(server.Close)
				resp := getDownload(t, server.Client(), server.URL+downloadPath(prefix, tc.versionPath, tc.filename)+"?limit=1&offset=999&sort_by=size")
				defer resp.Body.Close()
				data, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.Equal(t, tc.data, data)
				assert.Equal(t, sha256.Sum256(tc.data), sha256.Sum256(data))
				assert.Equal(t, "application/octet-stream", resp.Header.Get("Content-Type"))
				assert.Equal(t, "private, no-store", resp.Header.Get("Cache-Control"))
				assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
				kind, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
				require.NoError(t, err)
				assert.Equal(t, "attachment", kind)
				assert.Equal(t, tc.filename, params["filename"])
				if tc.unknown {
					assert.EqualValues(t, -1, resp.ContentLength)
					assert.Empty(t, resp.Header.Get("Content-Length"))
				} else {
					assert.EqualValues(t, len(data), resp.ContentLength)
				}
				for _, header := range []string{"Set-Cookie", "Location", "ETag", "Accept-Ranges", "WWW-Authenticate"} {
					assert.Empty(t, resp.Header.Get(header))
				}
				assert.EqualValues(t, 1, requests.Load())
			})
		}
	}
}

func TestPythonFileDownloadHTTPAccessDenials(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, hasIdentity := range []bool{false, true} {
			t.Run(prefix+"/identity="+strconv.FormatBool(hasIdentity), func(t *testing.T) {
				e := downloadHTTPRouter(t, nil, nil, "unused", false)
				req := httptest.NewRequest(http.MethodGet, downloadPath(prefix, "3.0.1", "file.whl"), nil)
				if hasIdentity {
					req.Header.Set(api.IdentityHeader, test_handler.EncodedIdentity(t))
				}
				rr := httptest.NewRecorder()
				e.ServeHTTP(rr, req)
				status := http.StatusBadRequest
				if hasIdentity {
					status = http.StatusUnauthorized
				}
				assert.Equal(t, status, rr.Code)
			})
		}
	}
}

func TestPythonFileDownloadHTTPMissingOrg(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, caller := range []identity.Identity{
			{Type: "User", OrgID: "12345", User: &identity.User{Username: "reviewer"}},
			{Type: "Associate"},
		} {
			t.Run(prefix+"/"+caller.Type, func(t *testing.T) {
				encoded := test_handler.EncodedCustomIdentity(t, identity.XRHID{Identity: caller})
				_, err := identity.DecodeAndCheckIdentity(encoded)
				require.NoError(t, err, "the identity middleware must accept this identity")
				upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					t.Error("unexpected binary content request")
				}))
				t.Cleanup(upstream.Close)
				e := downloadHTTPRouter(t, downloadContentClient(t, upstream.URL), nil, "unused", true)
				// Listing already rejects these identities. Downloads must return
				// the same error without any DAO, Pulp, or content requests.
				for _, target := range []string{
					strings.TrimSuffix(downloadPath(prefix, "3.0.1", "file.whl"), "/file.whl"),
					downloadPath(prefix, "3.0.1", "file.whl"),
				} {
					req := httptest.NewRequest(http.MethodGet, target, nil)
					req.Header.Set(api.IdentityHeader, encoded)
					rr := httptest.NewRecorder()
					e.ServeHTTP(rr, req)
					require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
					assert.Contains(t, rr.Body.String(), `"title":"Missing org ID"`)
					assert.Contains(t, rr.Body.String(), `"detail":"Organization ID is required"`)
					assert.Empty(t, rr.Header().Get("Content-Disposition"))
				}
			})
		}
	}
}

func TestPythonFileDownloadHTTPInterruptedStreams(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		for _, http2 := range []bool{false, true} {
			for _, scenario := range []string{"known truncation", "unknown interruption", "inventory short body", "inventory overlong body", "unknown size limit", "unknown body inactivity", "known body inactivity"} {
				t.Run(prefix+"/http2="+strconv.FormatBool(http2)+"/"+scenario, func(t *testing.T) {
					var requests atomic.Int32
					first := []byte("first-chunk\x00\xff")
					finish := make(chan struct{}, 1)
					// Release blocked handlers even if a client assertion fails.
					t.Cleanup(func() { close(finish) })
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						requests.Add(1)
						if scenario == "known truncation" {
							w.Header().Set("Content-Length", "100")
						}
						_, _ = w.Write(first)
						assert.NoError(t, http.NewResponseController(w).Flush())
						select {
						case <-finish:
						case <-r.Context().Done():
							return
						}
						if scenario == "unknown interruption" {
							panic(http.ErrAbortHandler)
						}
						if scenario == "inventory overlong body" || scenario == "unknown size limit" {
							_, _ = w.Write(bytes.Repeat([]byte("x"), 200))
							if scenario == "unknown size limit" {
								assert.NoError(t, http.NewResponseController(w).Flush())
								<-r.Context().Done()
							}
						}
						// Other cases end normally, including a clean chunked EOF
						// inconsistent with inventory's declared size.
					}))
					defer upstream.Close()
					file := zest.PythonPythonPackageContentResponse{Filename: zest.PtrString("file.whl")}
					if !strings.HasPrefix(scenario, "unknown") {
						file.Size = zest.PtrInt64(100)
					}
					content := downloadContentClient(t, upstream.URL, func(cfg *config.Lightwell) {
						cfg.UnknownLengthDownloadMaxBytes = int64(len(first) + 5)
						cfg.DownloadBodyIdleTimeout = 100 * time.Millisecond
					})
					e := downloadHTTPRouter(t, content, []zest.PythonPythonPackageContentResponse{file}, "3.0.1+rhlw.2", true)
					server := httptest.NewUnstartedServer(e)
					server.EnableHTTP2 = http2
					if http2 {
						server.StartTLS()
					} else {
						server.Start()
					}
					defer func() {
						select {
						case finish <- struct{}{}:
						default:
						}
						server.Close()
					}()
					resp := getDownload(t, server.Client(), server.URL+downloadPath(prefix, "3.0.1%2Brhlw.2", "file.whl"))
					defer resp.Body.Close()
					require.Equal(t, http.StatusOK, resp.StatusCode)
					assert.Equal(t, http2, resp.ProtoMajor == 2)
					initial := make([]byte, len(first))
					_, err := io.ReadFull(resp.Body, initial)
					require.NoError(t, err, "must deliver before upstream EOF")
					assert.Equal(t, first, initial)
					if !strings.Contains(scenario, "inactivity") {
						finish <- struct{}{}
					}
					rest, err := io.ReadAll(resp.Body)
					require.Error(t, err, "a partial transfer must never finish successfully")
					assert.NoError(t, resp.Request.Context().Err(), "transfer must abort before the caller's deadline")
					if !http2 {
						assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
					}
					switch scenario {
					case "inventory overlong body":
						assert.Less(t, len(initial)+len(rest), 100, "withhold the final advertised byte until EOF passes")
					case "unknown size limit":
						assert.LessOrEqual(t, len(rest), 5, "must never forward bytes beyond the configured limit")
					default:
						assert.Empty(t, rest, "must not append JSON diagnostics")
					}
					assert.NotContains(t, string(rest), "errors")
					assert.EqualValues(t, 1, requests.Load(), "must not replay failed transfers")
				})
			}
		}
	}
}

func TestPythonFileDownloadHTTPDisconnectCancelsUpstream(t *testing.T) {
	for _, prefix := range downloadPrefixes() {
		t.Run(prefix, func(t *testing.T) {
			cancelled := make(chan struct{})
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, _ = w.Write([]byte("first chunk"))
				assert.NoError(t, http.NewResponseController(w).Flush())
				<-r.Context().Done()
				close(cancelled)
			}))
			defer upstream.Close()
			file := zest.PythonPythonPackageContentResponse{Filename: zest.PtrString("file.whl")}
			e := downloadHTTPRouter(t, downloadContentClient(t, upstream.URL), []zest.PythonPythonPackageContentResponse{file}, "3.0.1", true)
			server := httptest.NewServer(e)
			defer server.Close()
			resp := getDownload(t, server.Client(), server.URL+downloadPath(prefix, "3.0.1", "file.whl"))
			data := make([]byte, len("first chunk"))
			_, err := io.ReadFull(resp.Body, data)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			select {
			case <-cancelled:
			case <-time.After(3 * time.Second):
				t.Fatal("upstream request was not cancelled after downstream disconnect")
			}
			assert.EqualValues(t, 1, requests.Load())
		})
	}
}
