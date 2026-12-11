package lightwell_content_client

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	zest "github.com/content-services/zest/release/v2026"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenMavenPackageFilePathsAndBytes(t *testing.T) {
	for _, tc := range []struct {
		name, relative, escaped string
	}{
		{"jar", "ch/qos/logback/logback-core/1.2.12.rhlw-00005/logback-core-1.2.12.rhlw-00005.jar", "ch/qos/logback/logback-core/1.2.12.rhlw-00005/logback-core-1.2.12.rhlw-00005.jar"},
		{"pom", "org/example/library/1.0/library-1.0.pom", "org/example/library/1.0/library-1.0.pom"},
		{"classifier", "org/example/library/1.0/library-1.0-sources.jar", "org/example/library/1.0/library-1.0-sources.jar"},
		{"literal plus and percent", "org/example/library/1.0+rhlw.1/library%2B.jar", "org/example/library/1.0%2Brhlw.1/library%252B.jar"},
		{"escaped punctuation", "org/example/library/1.0/café +?#.jar", "org/example/library/1.0/caf%C3%A9%20%2B%3F%23.jar"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte{'P', 'K', 0, 255, 128, '\n'}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/pulp-content/owner/maven/remediated/"+tc.escaped, r.RequestURI)
				assert.Empty(t, r.URL.RawQuery)
				user, password, ok := r.BasicAuth()
				assert.True(t, ok)
				assert.Equal(t, "service-user", user)
				assert.Equal(t, "service-password", password)
				assert.Equal(t, "identity", r.Header.Get("Accept-Encoding"))
				for _, header := range []string{"X-Rh-Identity", "Cookie", "Range", "If-None-Match", "If-Modified-Since", "Proxy-Authorization"} {
					assert.Empty(t, r.Header.Get(header))
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				_, _ = w.Write(data)
			}))
			defer server.Close()
			testConfig(t, server.URL)
			opened, err := testClient(t).OpenMavenPackageFile(context.Background(), "owner", "maven/remediated", tc.relative, zest.PtrInt64(int64(len(data))))
			require.NoError(t, err)
			actual, err := io.ReadAll(opened.Body)
			require.NoError(t, opened.Body.Close())
			require.NoError(t, err)
			assert.Equal(t, int64(len(data)), opened.ContentLength)
			assert.Equal(t, data, actual)
			assert.Equal(t, sha256.Sum256(data), sha256.Sum256(actual))
		})
	}
}

func TestOpenMavenPackageFileRejectsUnsafeMapping(t *testing.T) {
	testConfig(t, "https://content.invalid")
	c := testClient(t)
	c.httpClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		t.Error("invalid mapping must not make a request")
		return nil, errors.New("unexpected request")
	})
	for _, path := range []string{"", "/", "/org/example/file.jar", "org/example/file.jar/", "org//example/file.jar", "org/./file.jar", "org/../file.jar", "../file.jar", "org/example/..", "org\\file.jar", "org/a\x00b/file.jar", "org/a\nb/file.jar", "org/a\x7fb/file.jar", "org/a\u0085b/file.jar", "org/a\xffb/file.jar", "https://untrusted.invalid/file.jar", "//untrusted.invalid/file.jar"} {
		t.Run(strconv.Quote(path), func(t *testing.T) {
			opened, err := c.OpenMavenPackageFile(context.Background(), "owner", "maven/remediated", path, nil)
			assert.Nil(t, opened)
			assertKind(t, err, MappingError)
		})
	}
	for _, tc := range []struct{ domain, base string }{
		{"", "maven/remediated"}, {"../escape", "maven/remediated"}, {"owner", ""}, {"owner", "maven/../escape"}, {"owner", "maven//remediated"},
	} {
		opened, err := c.OpenMavenPackageFile(context.Background(), tc.domain, tc.base, "org/example/file.jar", nil)
		assert.Nil(t, opened)
		assertKind(t, err, MappingError)
	}
	_, err := c.OpenMavenPackageFile(context.Background(), "owner", "maven/remediated", "org/example/file.jar", zest.PtrInt64(-1))
	assertKind(t, err, MappingError)
}

func TestOpenMavenPackageFileMetadataAndOwnership(t *testing.T) {
	for _, tc := range []struct {
		name           string
		status         int
		upstreamLength int64
		inventorySize  *int64
		wantLength     int64
		kind           ErrorKind
	}{
		{name: "known", status: 200, upstreamLength: 5, inventorySize: zest.PtrInt64(5), wantLength: 5},
		{name: "inventory only", status: 200, upstreamLength: -1, inventorySize: zest.PtrInt64(5), wantLength: 5},
		{name: "unknown", status: 200, upstreamLength: -1, wantLength: -1},
		{name: "empty", status: 200, upstreamLength: 0, inventorySize: zest.PtrInt64(0), wantLength: 0},
		{name: "mismatched length", status: 200, upstreamLength: 6, inventorySize: zest.PtrInt64(5), kind: MetadataError},
		{name: "invalid length", status: 200, upstreamLength: -2, kind: MetadataError},
		{name: "missing", status: 404, kind: NotFoundError},
		{name: "redirect", status: 302, kind: UpstreamError},
		{name: "forbidden", status: 403, kind: UpstreamError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testConfig(t, "https://content.invalid")
			c := testClient(t)
			body := &trackedBody{}
			c.httpClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: body, ContentLength: tc.upstreamLength, Header: http.Header{}}, nil
			})
			opened, err := c.OpenMavenPackageFile(context.Background(), "owner", "maven/remediated", "org/example/file.jar", tc.inventorySize)
			if tc.kind != "" {
				assert.Nil(t, opened)
				assertKind(t, err, tc.kind)
				assert.Equal(t, 1, body.closes)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.wantLength, opened.ContentLength)
				assert.Zero(t, body.closes)
				require.NoError(t, opened.Body.Close())
				assert.Equal(t, 1, body.closes)
			}
			assert.Zero(t, body.reads)
		})
	}
}

func TestOpenMavenPackageFileCancellation(t *testing.T) {
	testConfig(t, "https://content.invalid")
	c := testClient(t)
	c.httpClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		t.Error("canceled context must not make a request")
		return nil, errors.New("unexpected request")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opened, err := c.OpenMavenPackageFile(ctx, "owner", "maven/remediated", "org/example/file.jar", nil)
	assert.Nil(t, opened)
	assertKind(t, err, TransportError)
	assert.ErrorIs(t, err, context.Canceled)
}
