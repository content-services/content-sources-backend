// Package lightwell_content_client opens binary content from the configured
// Lightwell origin. Repository authorization and inventory selection belong to
// the caller; inventory URLs and management credentials are never fetch targets.
package lightwell_content_client

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/content-services/content-sources-backend/pkg/config"
	zest "github.com/content-services/zest/release/v2026"
)

type Client interface {
	// OpenPythonPackageFile requires an authorized owner domain, distribution
	// base path, and a record selected from the complete exact-release inventory.
	// On success the caller owns Body and must close it, including on disconnect.
	OpenPythonPackageFile(ctx context.Context, domain, basePath string, selectedFile zest.PythonPythonPackageContentResponse) (*FileResponse, error)
	// OpenMavenPackageFile requires a relative path and size selected from the
	// complete exact-release inventory in an authorized repository.
	// On success the caller owns Body and must close it, including on disconnect.
	OpenMavenPackageFile(ctx context.Context, domain, basePath, relativePath string, size *int64) (*FileResponse, error)
	// OpenNpmPackageFile uses the relative_path selected from authorized npm inventory.
	OpenNpmPackageFile(ctx context.Context, domain, basePath, relativePath string, size *int64) (*FileResponse, error)
}

type FileResponse struct {
	Body io.ReadCloser
	// ContentLength is -1 only when neither upstream nor inventory knows the
	// size. A known inventory size is retained even for a chunked response.
	// The caller must check the actual transferred count against this value.
	ContentLength int64
}

type ErrorKind string

const (
	ConfigurationError ErrorKind = "configuration"
	MappingError       ErrorKind = "mapping"
	NotFoundError      ErrorKind = "not_found"
	UpstreamError      ErrorKind = "upstream"
	TransportError     ErrorKind = "transport"
	MetadataError      ErrorKind = "metadata"
)

// Error exposes only safe classifications and HTTP status, never response
// bodies, Location headers, URLs, or credentials. Unwrap supports cancellation
// and timeout checks; handlers must not serialize the underlying cause.
type Error struct {
	Kind       ErrorKind
	StatusCode int
	cause      error
}

func (e *Error) Error() string {
	message := "Lightwell content request failed: " + string(e.Kind)
	if e.StatusCode != 0 {
		message += " (HTTP " + strconv.Itoa(e.StatusCode) + ")"
	}
	return message
}

func (e *Error) Unwrap() error { return e.cause }

type client struct {
	httpClient            http.Client
	origin                url.URL
	prefix                []string
	username              string
	password              string
	initErr               error
	unknownLengthMaxBytes int64
	bodyIdleTimeout       time.Duration
}

// NewClient snapshots configuration and builds one reusable HTTP client.
// Invalid/missing optional content configuration fails closed on Open, without
// preventing unrelated API routes from starting. Configuration is not reloaded
// per request.
func NewClient() Client {
	c := &client{}
	c.initErr = c.configure()
	return c
}

// Use Pulp's CA/proxy configuration without its shared transport or management
// client certificate. The content gateway uses Lightwell service Basic Auth.
type contentCertUser struct{ config.PulpCertUser }

func (*contentCertUser) Label() string { return "lightwell_content" }

func (c *client) configure() error {
	cfg := config.Get().Clients
	if cfg.Lightwell.UnknownLengthDownloadMaxBytes <= 0 || cfg.Lightwell.DownloadBodyIdleTimeout <= 0 {
		return &Error{Kind: ConfigurationError}
	}
	c.unknownLengthMaxBytes = cfg.Lightwell.UnknownLengthDownloadMaxBytes
	c.bodyIdleTimeout = cfg.Lightwell.DownloadBodyIdleTimeout
	origin := cfg.Pulp.LightwellContentOrigin
	if origin == "" {
		origin = cfg.Pulp.ContentOrigin
	}
	u, err := url.Parse(origin)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(origin, "#") {
		return &Error{Kind: ConfigurationError}
	}
	originParts, ok := pathSegments(u.Path)
	if !ok {
		return &Error{Kind: ConfigurationError}
	}
	prefixParts, ok := pathSegments(cfg.Pulp.ContentPathPrefix)
	if !ok || strings.Contains(cfg.Lightwell.Username, ":") || (cfg.Lightwell.Username == "" && cfg.Lightwell.Password != "") {
		return &Error{Kind: ConfigurationError}
	}
	httpClient, err := config.GetHTTPClient(&contentCertUser{}, false)
	if err != nil {
		return &Error{Kind: ConfigurationError, cause: err}
	}
	transport, ok := httpClient.Transport.(*http.Transport)
	if !ok {
		return &Error{Kind: ConfigurationError}
	}
	// Clone before applying download-specific policy, even though our distinct
	// CertUser label already keeps this transport separate from management.
	transport = transport.Clone()
	transport.DisableCompression = true
	transport.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 10 * time.Second
	transport.ResponseHeaderTimeout = 60 * time.Second
	transport.ExpectContinueTimeout = time.Second
	transport.IdleConnTimeout = 90 * time.Second
	transport.MaxIdleConns = 100
	httpClient.Transport = transport
	// No total body deadline: large files may exceed the ordinary 90 seconds.
	// Individual body reads have an inactivity timeout. Connection/TLS/headers
	// are also bounded. Deployment gateway timeouts need independent verification.
	httpClient.Timeout = 0
	httpClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	c.httpClient, c.origin = httpClient, *u
	c.prefix = append(originParts, prefixParts...)
	c.username, c.password = cfg.Lightwell.Username, cfg.Lightwell.Password
	return nil
}

func (c *client) OpenPythonPackageFile(ctx context.Context, domain, basePath string, file zest.PythonPythonPackageContentResponse) (*FileResponse, error) {
	return c.openPackageFile(ctx, domain, basePath, []string{file.GetFilename()}, file.Size)
}

func (c *client) OpenMavenPackageFile(ctx context.Context, domain, basePath, relativePath string, size *int64) (*FileResponse, error) {
	return c.openRelativePackageFile(ctx, domain, basePath, relativePath, size)
}

func (c *client) OpenNpmPackageFile(ctx context.Context, domain, basePath, relativePath string, size *int64) (*FileResponse, error) {
	return c.openRelativePackageFile(ctx, domain, basePath, relativePath, size)
}

func (c *client) openRelativePackageFile(ctx context.Context, domain, basePath, relativePath string, size *int64) (*FileResponse, error) {
	fileParts, ok := pathSegments(relativePath)
	// Unlike a configured base path, a discovered package content path must be
	// relative and include a filename, with no leading or trailing separator.
	if !ok || strings.Trim(relativePath, "/") != relativePath {
		fileParts = nil
	}
	return c.openPackageFile(ctx, domain, basePath, fileParts, size)
}

func (c *client) openPackageFile(ctx context.Context, domain, basePath string, fileParts []string, size *int64) (*FileResponse, error) {
	if c.initErr != nil {
		return nil, c.initErr
	}
	if err := ctx.Err(); err != nil {
		return nil, &Error{Kind: TransportError, cause: err}
	}
	baseParts, ok := pathSegments(basePath)
	if !ok || len(baseParts) == 0 || !safeSegment(domain) || len(fileParts) == 0 || (size != nil && *size < 0) {
		return nil, &Error{Kind: MappingError}
	}
	for _, part := range fileParts {
		if !safeSegment(part) {
			return nil, &Error{Kind: MappingError}
		}
	}
	parts := append([]string{}, c.prefix...)
	parts = append(parts, domain)
	parts = append(parts, baseParts...)
	parts = append(parts, fileParts...)
	escaped := make([]string, len(parts))
	for i, part := range parts {
		// Pulp paths must preserve literal plus and percent text through one
		// decode. PathEscape leaves plus alone, so encode it explicitly.
		escaped[i] = strings.ReplaceAll(url.PathEscape(part), "+", "%2B")
	}
	u := c.origin
	u.Path, u.RawPath = "/"+strings.Join(parts, "/"), "/"+strings.Join(escaped, "/")
	ctx, cancel := context.WithCancelCause(ctx)
	bodyReturned := false
	defer func() {
		if !bodyReturned {
			cancel(nil)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, &Error{Kind: MappingError}
	}
	req.Header.Set("Accept-Encoding", "identity")
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &Error{Kind: TransportError, cause: err}
	}
	if resp.StatusCode != http.StatusOK {
		// Do not read error bodies: status alone supplies bounded diagnostics,
		// and bodies/redirect locations can contain secrets or stall forever.
		resp.Body.Close()
		kind := UpstreamError
		if resp.StatusCode == http.StatusNotFound {
			kind = NotFoundError
		}
		return nil, &Error{Kind: kind, StatusCode: resp.StatusCode}
	}
	if resp.Uncompressed || !identityEncoding(resp.Header.Values("Content-Encoding")) || resp.ContentLength < -1 ||
		(size != nil && resp.ContentLength >= 0 && *size != resp.ContentLength) {
		resp.Body.Close()
		return nil, &Error{Kind: MetadataError}
	}
	length := resp.ContentLength
	if size != nil {
		length = *size
	}
	remaining := int64(-1)
	if length < 0 {
		remaining = c.unknownLengthMaxBytes
	}
	bodyReturned = true
	return &FileResponse{Body: &downloadBody{
		ReadCloser: resp.Body, ctx: ctx, cancel: cancel,
		idleTimeout: c.bodyIdleTimeout, remaining: remaining,
	}, ContentLength: length}, nil
}

func identityEncoding(values []string) bool {
	return len(values) == 0 || (len(values) == 1 && strings.EqualFold(strings.TrimSpace(values[0]), "identity"))
}

func pathSegments(value string) ([]string, bool) {
	value = strings.Trim(value, "/")
	if value == "" {
		return nil, true
	}
	parts := strings.Split(value, "/")
	for _, part := range parts {
		if !safeSegment(part) {
			return nil, false
		}
	}
	return parts, true
}

func safeSegment(value string) bool {
	return value != "" && value != "." && value != ".." && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "/\\") && !strings.ContainsFunc(value, unicode.IsControl)
}
