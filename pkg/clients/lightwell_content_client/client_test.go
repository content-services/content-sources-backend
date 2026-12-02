package lightwell_content_client

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/content-services/content-sources-backend/pkg/config"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testConfig(t *testing.T, origin string) {
	t.Helper()
	previous := config.LoadedConfig
	t.Cleanup(func() { config.LoadedConfig = previous })
	config.LoadedConfig = config.Configuration{Loaded: true}
	config.Get().Clients.Pulp.ContentOrigin = origin
	config.Get().Clients.Pulp.ContentPathPrefix = "/api/pulp-content/"
	config.Get().Clients.Pulp.Username = "management-user"
	config.Get().Clients.Pulp.Password = "management-password"
	config.Get().Clients.Lightwell.Username = "service-user"
	config.Get().Clients.Lightwell.Password = "service-password"
	config.Get().Clients.Lightwell.UnknownLengthDownloadMaxBytes = 1 << 30
	config.Get().Clients.Lightwell.DownloadBodyIdleTimeout = 60 * time.Second
}

func testClient(t *testing.T) *client {
	t.Helper()
	c, ok := NewClient().(*client)
	require.True(t, ok)
	require.NoError(t, c.initErr)
	t.Cleanup(c.httpClient.CloseIdleConnections)
	return c
}

func selectedFile(filename string, size *int64) zest.PythonPythonPackageContentResponse {
	return zest.PythonPythonPackageContentResponse{
		Filename: zest.PtrString(filename), Size: size,
		PulpHref: zest.PtrString("https://untrusted.invalid/content"),
		Artifact: zest.PtrString("https://untrusted.invalid/artifact"),
	}
}

func assertKind(t *testing.T, err error, kind ErrorKind) int {
	t.Helper()
	var failure *Error
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, kind, failure.Kind)
	return failure.StatusCode
}

func TestOpenPythonPackageFilePathsAndBytes(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	_, err := gz.Write([]byte("source archive\x00\xff"))
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	for _, tc := range []struct {
		name, filename, escaped string
		data                    []byte
	}{
		{"wheel", "lightwell_fixture-3.0.1+rhlw.2-py3-none-any.whl", "lightwell_fixture-3.0.1%2Brhlw.2-py3-none-any.whl", []byte{'P', 'K', 0, 255, 128, '\n'}},
		{"source", "lightwell_fixture-3.0.1+rhlw.1.tar.gz", "lightwell_fixture-3.0.1%2Brhlw.1.tar.gz", archive.Bytes()},
		{"percent text", "literal%2B.whl", "literal%252B.whl", []byte("percent")},
		{"unicode and punctuation", "café +?#.future", "caf%C3%A9%20%2B%3F%23.future", []byte{0, 1, 2}},
		{"empty file", "empty.whl", "empty.whl", []byte{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var connections atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/pulp-content/lightwell/python/remediated/"+tc.escaped, r.RequestURI)
				assert.Equal(t, "", r.URL.RawQuery)
				user, password, ok := r.BasicAuth()
				assert.True(t, ok)
				assert.Equal(t, "service-user", user)
				assert.Equal(t, "service-password", password)
				assert.Equal(t, "identity", r.Header.Get("Accept-Encoding"))
				for _, header := range []string{"X-Rh-Identity", "Cookie", "Range", "If-None-Match", "If-Modified-Since", "Proxy-Authorization"} {
					assert.Empty(t, r.Header.Get(header))
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(tc.data)))
				w.Header().Set("Content-Type", "application/gzip")
				_, _ = w.Write(tc.data)
			}))
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			server.Start()
			defer server.Close()
			testConfig(t, server.URL)
			c := testClient(t)
			for range 2 {
				opened, err := c.OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile(tc.filename, zest.PtrInt64(int64(len(tc.data)))))
				require.NoError(t, err)
				data, err := io.ReadAll(opened.Body)
				require.NoError(t, opened.Body.Close())
				require.NoError(t, err)
				assert.Equal(t, int64(len(tc.data)), opened.ContentLength)
				assert.Equal(t, tc.data, data)
				assert.Equal(t, sha256.Sum256(tc.data), sha256.Sum256(data))
			}
			assert.EqualValues(t, 1, connections.Load(), "completed bodies allow connection reuse")
		})
	}
}

func TestContentClientConfiguration(t *testing.T) {
	testConfig(t, "https://fallback.invalid")
	config.Get().Clients.Pulp.LightwellContentOrigin = "https://content.invalid/gateway/"
	config.Get().Clients.Pulp.ContentPathPrefix = "/pulp+content/"
	// Management client keys must not be read or sent to a content origin.
	config.Get().Clients.Pulp.ClientCertPath = "/does-not-exist/client.crt"
	config.Get().Clients.Pulp.ClientKeyPath = "/does-not-exist/client.key"
	management, err := config.GetHTTPClient(&config.PulpCertUser{}, false)
	require.NoError(t, err)
	managementTransport, ok := management.Transport.(*http.Transport)
	require.True(t, ok)
	compression, timeout := managementTransport.DisableCompression, management.Timeout
	c := testClient(t)
	transport, ok := c.httpClient.Transport.(*http.Transport)
	require.True(t, ok)
	assert.NotSame(t, managementTransport, transport)
	assert.Equal(t, compression, managementTransport.DisableCompression)
	assert.Equal(t, timeout, management.Timeout)
	assert.True(t, transport.DisableCompression)
	assert.Zero(t, c.httpClient.Timeout)
	assert.NotNil(t, transport.DialContext)
	assert.Equal(t, 10*time.Second, transport.TLSHandshakeTimeout)
	assert.Equal(t, 60*time.Second, transport.ResponseHeaderTimeout)
	assert.Equal(t, 90*time.Second, transport.IdleConnTimeout)
	assert.False(t, transport.TLSClientConfig.InsecureSkipVerify)
	assert.Empty(t, transport.TLSClientConfig.Certificates)
	assert.Nil(t, c.httpClient.Jar)
	assert.Equal(t, "content.invalid", c.origin.Host)
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, "https://content.invalid/gateway/pulp%2Bcontent/owner%2Bdomain/python/rebuilt%2Bpackages/file.whl", r.URL.String())
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), ContentLength: 0, Header: http.Header{}}, nil
	})
	opened, err := c.OpenPythonPackageFile(context.Background(), "owner+domain", "python/rebuilt+packages", selectedFile("file.whl", nil))
	require.NoError(t, err)
	require.NoError(t, opened.Body.Close())
	config.Get().Clients.Pulp.LightwellContentOrigin = ""
	assert.Equal(t, "fallback.invalid", testClient(t).origin.Host)
}

func TestContentClientInvalidConfiguration(t *testing.T) {
	for _, origin := range []string{"", "relative/path", "file:///etc/passwd", "ftp://content.invalid", "https://", "https://user:secret@content.invalid", "https://content.invalid?token=secret", "https://content.invalid?", "https://content.invalid/#secret", "https://content.invalid/#", "https://content.invalid/a/../escape", "https://content.invalid/%2e%2e/escape", "https://content.invalid/a//b", "https://content.invalid:bad"} {
		t.Run(origin, func(t *testing.T) {
			testConfig(t, origin)
			opened, err := NewClient().OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
			assert.Nil(t, opened)
			assertKind(t, err, ConfigurationError)
			assert.NotContains(t, err.Error(), "secret")
			assert.NotContains(t, err.Error(), "content.invalid")
		})
	}
	for _, tc := range []struct {
		name string
		set  func()
	}{
		{"prefix traversal", func() { config.Get().Clients.Pulp.ContentPathPrefix = "/api/../escape" }},
		{"invalid CA", func() { config.Get().Clients.Pulp.CACert = "not a certificate" }},
		{"missing CA file", func() { config.Get().Clients.Pulp.CACertPath = "/missing/secret.crt" }},
		{"bad proxy", func() { config.Get().Clients.Pulp.Proxy = "://secret" }},
		{"colon in username", func() { config.Get().Clients.Lightwell.Username = "user:secret" }},
		{"password without user", func() { config.Get().Clients.Lightwell.Username = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testConfig(t, "https://content.invalid")
			tc.set()
			opened, err := NewClient().OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
			assert.Nil(t, opened)
			assertKind(t, err, ConfigurationError)
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestOpenPythonPackageFileRejectsUnsafeMapping(t *testing.T) {
	testConfig(t, "https://content.invalid")
	c := testClient(t)
	c.httpClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		t.Error("invalid mapping must not make a request")
		return nil, errors.New("unexpected request")
	})
	for _, unsafe := range []string{"", ".", "..", "a/b", "a\\b", "a\x00b", "a\nb", "a\x7fb", "a\u0085b", "a\xffb"} {
		for _, part := range []string{"domain", "filename"} {
			t.Run(part+"/"+strconv.Quote(unsafe), func(t *testing.T) {
				domain, filename := "lightwell", "file.whl"
				if part == "domain" {
					domain = unsafe
				} else {
					filename = unsafe
				}
				opened, err := c.OpenPythonPackageFile(context.Background(), domain, "python/remediated", selectedFile(filename, nil))
				assert.Nil(t, opened)
				assertKind(t, err, MappingError)
			})
		}
	}
	for _, base := range []string{"", "/", "python/../escape", "./python", "python//remediated", "python\\escape", "python/\x00"} {
		opened, err := c.OpenPythonPackageFile(context.Background(), "lightwell", base, selectedFile("file.whl", nil))
		assert.Nil(t, opened)
		assertKind(t, err, MappingError)
	}
	_, err := c.OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", zest.PtrInt64(-1)))
	assertKind(t, err, MappingError)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackedBody struct {
	reads, closes int
}

func (b *trackedBody) Read(_ []byte) (int, error) {
	b.reads++
	return 0, errors.New("secret upstream body must not be read by Open")
}
func (b *trackedBody) Close() error { b.closes++; return nil }

func TestOpenPythonPackageFileMetadataAndOwnership(t *testing.T) {
	for _, tc := range []struct {
		name           string
		status         int
		encoding       []string
		uncompressed   bool
		upstreamLength int64
		inventorySize  *int64
		wantLength     int64
		kind           ErrorKind
	}{
		{name: "known", status: 200, upstreamLength: 5, inventorySize: zest.PtrInt64(5), wantLength: 5},
		{name: "known upstream only", status: 200, upstreamLength: 5, wantLength: 5},
		{name: "known inventory only", status: 200, upstreamLength: -1, inventorySize: zest.PtrInt64(5), wantLength: 5},
		{name: "unknown", status: 200, upstreamLength: -1, wantLength: -1},
		{name: "zero", status: 200, upstreamLength: 0, inventorySize: zest.PtrInt64(0), wantLength: 0},
		{name: "zero inventory only", status: 200, upstreamLength: -1, inventorySize: zest.PtrInt64(0), wantLength: 0},
		{name: "explicit identity", status: 200, encoding: []string{"identity"}, upstreamLength: -1, wantLength: -1},
		{name: "mismatch", status: 200, upstreamLength: 5, inventorySize: zest.PtrInt64(4), kind: MetadataError},
		{name: "zero mismatch", status: 200, upstreamLength: 5, inventorySize: zest.PtrInt64(0), kind: MetadataError},
		{name: "invalid length", status: 200, upstreamLength: -2, kind: MetadataError},
		{name: "gzip", status: 200, encoding: []string{"gzip"}, kind: MetadataError},
		{name: "empty encoding", status: 200, encoding: []string{""}, kind: MetadataError},
		{name: "multiple encodings", status: 200, encoding: []string{"identity", "gzip"}, kind: MetadataError},
		{name: "already decompressed", status: 200, uncompressed: true, kind: MetadataError},
		{name: "missing", status: 404, kind: NotFoundError},
		{name: "unauthorized", status: 401, kind: UpstreamError},
		{name: "forbidden", status: 403, kind: UpstreamError},
		{name: "throttled", status: 429, kind: UpstreamError},
		{name: "server error", status: 500, kind: UpstreamError},
		{name: "unavailable", status: 503, kind: UpstreamError},
		{name: "partial", status: 206, kind: UpstreamError},
		{name: "conditional", status: 304, kind: UpstreamError},
		{name: "redirect", status: 302, kind: UpstreamError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testConfig(t, "https://content.invalid")
			c := testClient(t)
			body := &trackedBody{}
			c.httpClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Encoding": tc.encoding, "Location": {"https://secret.invalid/?token=secret"}}, Body: body, ContentLength: tc.upstreamLength, Uncompressed: tc.uncompressed}, nil
			})
			opened, err := c.OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", tc.inventorySize))
			assert.Zero(t, body.reads, "Open must not buffer or drain successful/error bodies")
			if tc.kind != "" {
				assert.Nil(t, opened)
				status := assertKind(t, err, tc.kind)
				assert.NotContains(t, err.Error(), "secret")
				if tc.status != 200 {
					assert.Equal(t, tc.status, status)
				}
				assert.Equal(t, 1, body.closes)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.wantLength, opened.ContentLength)
				assert.Zero(t, body.closes, "successful body belongs to caller")
				require.NoError(t, opened.Body.Close())
				assert.Equal(t, 1, body.closes)
			}
		})
	}
}

func TestContentClientRejectsRedirects(t *testing.T) {
	var destinations atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		destinations.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, location := range []string{"/same-origin?token=secret", destination.URL + "/cross-origin?token=secret"} {
			t.Run(strconv.Itoa(status)+location, func(t *testing.T) {
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					http.Redirect(w, r, location, status)
				}))
				defer server.Close()
				testConfig(t, server.URL)
				opened, err := testClient(t).OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
				assert.Nil(t, opened)
				assertKind(t, err, UpstreamError)
				assert.NotContains(t, err.Error(), "secret")
				assert.EqualValues(t, 1, requests.Load())
			})
		}
	}
	assert.Zero(t, destinations.Load(), "redirect targets must receive no request or credentials")
}

func TestContentClientVerifiedTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("bytes"))
	}))
	defer server.Close()
	testConfig(t, server.URL)
	opened, err := testClient(t).OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
	assert.Nil(t, opened)
	assertKind(t, err, TransportError)
	config.Get().Clients.Pulp.CACert = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	opened, err = testClient(t).OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
	require.NoError(t, err)
	defer opened.Body.Close()
	data, err := io.ReadAll(opened.Body)
	require.NoError(t, err)
	assert.Equal(t, "bytes", string(data))
}

func TestContentClientConfiguredProxy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "http://content.invalid/api/pulp-content/lightwell/python/remediated/file.whl", r.URL.String())
		user, password, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "service-user", user)
		assert.Equal(t, "service-password", password)
		_, _ = w.Write([]byte("proxied"))
	}))
	defer proxy.Close()
	testConfig(t, "http://content.invalid")
	config.Get().Clients.Pulp.Proxy = proxy.URL
	opened, err := testClient(t).OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
	require.NoError(t, err)
	defer opened.Body.Close()
	data, err := io.ReadAll(opened.Body)
	require.NoError(t, err)
	assert.Equal(t, "proxied", string(data))
}

func TestContentClientTransportFailureIsSafe(t *testing.T) {
	testConfig(t, "https://content.invalid")
	c := testClient(t)
	sentinel := errors.New("secret low-level failure")
	c.httpClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		// #nosec G101 -- Deliberately fake credentials exercise error redaction.
		return nil, &url.Error{Op: "GET", URL: "https://service-user:service-password@internal.invalid/?token=secret", Err: sentinel}
	})
	opened, err := c.OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
	assert.Nil(t, opened)
	assertKind(t, err, TransportError)
	assert.ErrorIs(t, err, sentinel)
	assert.Equal(t, "Lightwell content request failed: transport", err.Error())
}

func TestContentClientCancellationAndStreaming(t *testing.T) {
	cancelled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "6")
		_, _ = w.Write([]byte("abc"))
		assert.NoError(t, http.NewResponseController(w).Flush())
		<-r.Context().Done()
		close(cancelled)
	}))
	defer server.Close()
	testConfig(t, server.URL)
	c := testClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	opened, err := c.OpenPythonPackageFile(ctx, "lightwell", "python/remediated", selectedFile("file.whl", zest.PtrInt64(6)))
	require.NoError(t, err, "Open must return before upstream EOF")
	defer opened.Body.Close()
	chunk := make([]byte, 3)
	_, err = io.ReadFull(opened.Body, chunk)
	require.NoError(t, err)
	assert.Equal(t, "abc", string(chunk))
	cancel()
	_, err = opened.Body.Read(chunk)
	assert.ErrorIs(t, err, context.Canceled)
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream request was not cancelled")
	}
}

func TestContentClientCloseCancelsUpstream(t *testing.T) {
	cancelled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		assert.NoError(t, http.NewResponseController(w).Flush())
		<-r.Context().Done()
		close(cancelled)
	}))
	defer server.Close()
	testConfig(t, server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	opened, err := testClient(t).OpenPythonPackageFile(ctx, "lightwell", "python/remediated", selectedFile("file.whl", nil))
	require.NoError(t, err)
	assert.EqualValues(t, -1, opened.ContentLength)
	require.NoError(t, opened.Body.Close())
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("closing response body did not cancel upstream")
	}
}

func TestContentClientHeaderTimeoutAndCancelledOpen(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	testConfig(t, server.URL)
	c := testClient(t)
	transport, ok := c.httpClient.Transport.(*http.Transport)
	require.True(t, ok)
	transport.ResponseHeaderTimeout = 20 * time.Millisecond
	opened, err := c.OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", nil))
	assert.Nil(t, opened)
	assertKind(t, err, TransportError)
	var timeout net.Error
	require.ErrorAs(t, err, &timeout)
	assert.True(t, timeout.Timeout())
	c.httpClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		t.Error("already cancelled context must not make a request")
		return nil, errors.New("unexpected request")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opened, err = c.OpenPythonPackageFile(ctx, "lightwell", "python/remediated", selectedFile("file.whl", nil))
	assert.Nil(t, opened)
	assertKind(t, err, TransportError)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestContentClientBodyOutlivesHeaderTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "6")
		_, _ = w.Write([]byte("abc"))
		assert.NoError(t, http.NewResponseController(w).Flush())
		select {
		case <-release:
			_, _ = w.Write([]byte("def"))
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	testConfig(t, server.URL)
	c := testClient(t)
	transport, ok := c.httpClient.Transport.(*http.Transport)
	require.True(t, ok)
	transport.ResponseHeaderTimeout = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	opened, err := c.OpenPythonPackageFile(ctx, "lightwell", "python/remediated", selectedFile("file.whl", nil))
	require.NoError(t, err)
	defer opened.Body.Close()
	// Hold the body open beyond the header timeout, but within the body read
	// allowance, so the remaining bytes must still arrive after release.
	<-time.After(2 * transport.ResponseHeaderTimeout)
	close(release)
	data, err := io.ReadAll(opened.Body)
	require.NoError(t, err)
	assert.Equal(t, "abcdef", string(data))
}

func TestContentClientCancellationBeforeHeaders(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	testConfig(t, server.URL)
	c := testClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		opened, err := c.OpenPythonPackageFile(ctx, "lightwell", "python/remediated", selectedFile("file.whl", nil))
		if opened != nil {
			opened.Body.Close()
		}
		result <- err
	}()
	select {
	case <-started:
		cancel()
	case <-ctx.Done():
		t.Fatal("request did not reach upstream")
	}
	select {
	case err := <-result:
		assertKind(t, err, TransportError)
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("Open did not stop after cancellation")
	}
}

func TestContentClientTruncatedBodyDoesNotRetry(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Length", "6")
		_, _ = w.Write([]byte("abc"))
	}))
	defer server.Close()
	testConfig(t, server.URL)
	opened, err := testClient(t).OpenPythonPackageFile(context.Background(), "lightwell", "python/remediated", selectedFile("file.whl", zest.PtrInt64(6)))
	require.NoError(t, err)
	defer opened.Body.Close()
	data, err := io.ReadAll(opened.Body)
	assert.Equal(t, "abc", string(data))
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.EqualValues(t, 1, requests.Load())
}

func TestContentClientRejectsInvalidDownloadLimits(t *testing.T) {
	for _, value := range []int64{0, -1} {
		for _, field := range []string{"size", "timeout"} {
			t.Run(field+strconv.FormatInt(value, 10), func(t *testing.T) {
				testConfig(t, "http://content.invalid")
				if field == "size" {
					config.Get().Clients.Lightwell.UnknownLengthDownloadMaxBytes = value
				} else {
					config.Get().Clients.Lightwell.DownloadBodyIdleTimeout = time.Duration(value)
				}
				_, err := NewClient().OpenPythonPackageFile(context.Background(), "owner", "python", selectedFile("file.whl", nil))
				assertKind(t, err, ConfigurationError)
			})
		}
	}
}

func TestContentClientUnknownLengthLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  string
		known string
	}{
		{"empty", "", ""},
		{"below limit", "abc", ""},
		{"exact limit", "abcd", ""},
		{"over limit", "abcde", ""},
		{"known inventory above limit", "abcde", "inventory"},
		{"known upstream above limit", "abcde", "upstream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.known == "upstream" {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.data)))
				}
				assert.NoError(t, http.NewResponseController(w).Flush())
				_, _ = io.WriteString(w, tc.data)
			}))
			defer server.Close()
			testConfig(t, server.URL)
			config.Get().Clients.Lightwell.UnknownLengthDownloadMaxBytes = 4
			c := testClient(t)
			// Limits are captured at construction, not read from mutable globals.
			config.Get().Clients.Lightwell.UnknownLengthDownloadMaxBytes = 100
			var size *int64
			if tc.known == "inventory" {
				size = zest.PtrInt64(int64(len(tc.data)))
			}
			opened, err := c.OpenPythonPackageFile(context.Background(), "owner", "python", selectedFile("file.whl", size))
			require.NoError(t, err)
			defer opened.Body.Close()
			data, err := io.ReadAll(opened.Body)
			if tc.name == "over limit" {
				assert.ErrorIs(t, err, ErrDownloadSizeLimit)
				assert.Equal(t, "abcd", string(data))
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tc.data, string(data))
			}
		})
	}
}

func TestContentClientBodyInactivityTimeout(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		for _, length := range []int64{-1, 0, 6} {
			t.Run(fmt.Sprintf("http2=%t/length=%d", http2, length), func(t *testing.T) {
				cancelled := make(chan struct{})
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, http2, r.ProtoMajor == 2)
					// Chunked HTTP/1 or HTTP/2 with no content length can stall
					// even when inventory declares an empty file.
					if length > 0 {
						w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
						_, _ = io.WriteString(w, "abc")
					}
					assert.NoError(t, http.NewResponseController(w).Flush())
					<-r.Context().Done()
					close(cancelled)
				}))
				server.EnableHTTP2 = http2
				server.StartTLS()
				defer server.Close()
				testConfig(t, server.URL)
				config.Get().Clients.Pulp.CACert = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
				config.Get().Clients.Lightwell.DownloadBodyIdleTimeout = 50 * time.Millisecond
				c := testClient(t)
				transport, ok := c.httpClient.Transport.(*http.Transport)
				require.True(t, ok)
				transport.ForceAttemptHTTP2 = http2
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				var size *int64
				if length >= 0 {
					size = zest.PtrInt64(length)
				}
				opened, err := c.OpenPythonPackageFile(ctx, "owner", "python", selectedFile("file.whl", size))
				require.NoError(t, err)
				defer opened.Body.Close()
				_, err = io.ReadAll(opened.Body)
				assert.ErrorIs(t, err, ErrBodyInactivityTimeout)
				assert.NoError(t, ctx.Err(), "body timeout must precede the parent deadline")
				select {
				case <-cancelled:
				case <-ctx.Done():
					t.Fatal("body timeout did not cancel upstream")
				}
			})
		}
	}
}
