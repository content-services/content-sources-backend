package backfill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/jfrog_bridge"
	"github.com/content-services/content-sources-backend/pkg/lightwell/rhlw"
	"github.com/package-url/packageurl-go"
	"github.com/rs/zerolog"
)

const pageLimit = 200

var (
	errCredential           = errors.New("credential failure")
	errUnexpectedRepository = errors.New("unexpected repository")
)

type versionRow struct {
	Repository string
	Ecosystem  string
	Group      string
	Name       string
	Version    string
}

type advisoryRow struct {
	Repository    string
	PackageName   string
	FixedVersions []string
	Upstream      []string
}

type Release struct {
	Purl        string
	PackageName string
	GroupID     string
	ArtifactID  string
	Version     string
	BaseVersion string
	Ecosystem   string
	GAV         string
	CVEsFixed   []string
	Checksums   map[string]string
}

type apiClient struct {
	base   string
	tokens *tokenSource
	http   *http.Client
}

func newAPIClient(in Input) *apiClient {
	tokens := in.tokens
	if tokens == nil {
		account := config.Get().Clients.LightwellAPI
		tokens = newTokenSource(account.ClientID, account.ClientSecret)
	}
	return &apiClient{
		base:   in.APIURL,
		tokens: tokens,
		http:   &http.Client{Timeout: 100 * time.Second},
	}
}

func fetchVersions(ctx context.Context, in Input, row catalogRow, logger zerolog.Logger) ([]versionRow, error) {
	query := url.Values{
		"ecosystem":      {row.Ecosystem},
		"security_level": {row.Channel},
	}
	raw, err := newAPIClient(in).pages(ctx, "package_versions", query)
	if err != nil {
		return nil, err
	}
	out := make([]versionRow, 0, len(raw))
	for _, item := range raw {
		var v api.LightwellPackageVersionResponse
		if err := json.Unmarshal(item, &v); err != nil {
			return nil, fmt.Errorf("package_versions: %w", err)
		}
		if err := guardRepository(logger, row.Repository, v.Repository); err != nil {
			return nil, err
		}
		build, err := fullBuildVersion(v)
		if err != nil {
			return nil, err
		}
		out = append(out, versionRow{
			Repository: v.Repository,
			Ecosystem:  row.Ecosystem,
			Group:      v.Group,
			Name:       v.Name,
			Version:    build,
		})
	}
	return out, nil
}

func fetchAdvisories(ctx context.Context, in Input, row catalogRow, logger zerolog.Logger) ([]advisoryRow, error) {
	query := url.Values{
		"repository": {row.Repository},
	}
	raw, err := newAPIClient(in).pages(ctx, "advisories", query)
	if err != nil {
		return nil, err
	}
	out := make([]advisoryRow, 0, len(raw))
	for _, item := range raw {
		var a api.LightwellAdvisoryResponse
		if err := json.Unmarshal(item, &a); err != nil {
			return nil, fmt.Errorf("advisories: %w", err)
		}
		if err := guardRepository(logger, row.Repository, a.Repository); err != nil {
			return nil, err
		}
		out = append(out, advisoryRow{
			Repository:    a.Repository,
			PackageName:   a.PackageName,
			FixedVersions: a.FixedVersions,
			Upstream:      a.Upstream,
		})
	}
	return out, nil
}

func (c *apiClient) pages(ctx context.Context, resource string, query url.Values) ([]json.RawMessage, error) {
	var all []json.RawMessage
	offset := 0
	for {
		q := url.Values{}
		for k, vals := range query {
			q[k] = append([]string(nil), vals...)
		}
		q.Set("limit", strconv.Itoa(pageLimit))
		q.Set("offset", strconv.Itoa(offset))
		q.Set("demo", "false")
		body, err := c.get(ctx, resource, q)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data json.RawMessage `json:"data"`
			Meta struct {
				Count int64 `json:"count"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("%s: %w", resource, err)
		}
		var rows []json.RawMessage
		if len(page.Data) > 0 && string(page.Data) != "null" {
			if err := json.Unmarshal(page.Data, &rows); err != nil {
				return nil, fmt.Errorf("%s: %w", resource, err)
			}
		}
		if offset == 0 && len(rows) == 0 {
			return nil, errCredential
		}
		all = append(all, rows...)
		offset += len(rows)
		if len(rows) == 0 || page.Meta.Count == 0 || int64(offset) >= page.Meta.Count {
			return all, nil
		}
	}
}

func (c *apiClient) get(ctx context.Context, resource string, q url.Values) ([]byte, error) {
	base, err := url.Parse(c.base)
	if err != nil {
		return nil, fmt.Errorf("api url: %w", err)
	}
	u := base.JoinPath(resource)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if c.tokens == nil {
		return nil, errors.New("clients.lightwell_api.client_id is unset")
	}
	token, err := c.tokens.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lightwell api: HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// fullBuildVersion is the Maven path version. The API version field is the
// upstream version when release is set. The purl keeps the full build, including
// the separator before the release. version and release cannot be joined safely.
func fullBuildVersion(v api.LightwellPackageVersionResponse) (string, error) {
	if v.Purl != "" {
		parsed, err := packageurl.FromString(v.Purl)
		if err == nil && versionHasRelease(parsed.Version, v.Release) {
			return parsed.Version, nil
		}
	}
	if v.Release == "" && v.Version != "" {
		return v.Version, nil
	}
	return "", fmt.Errorf("package_versions: full version is not in the purl for %s:%s", v.Group, v.Name)
}

func versionHasRelease(version, release string) bool {
	if version == "" {
		return false
	}
	if release == "" {
		return true
	}
	idx := strings.LastIndex(version, release)
	if idx <= 0 || idx+len(release) != len(version) {
		return false
	}
	switch version[idx-1] {
	case '.', '-', '+':
		return true
	default:
		return false
	}
}

func guardRepository(logger zerolog.Logger, selected, got string) error {
	if got == selected {
		return nil
	}
	logger.Error().Str("repository", got).Msg(got)
	return errUnexpectedRepository
}

func joinReleases(id ecosystem, versions []versionRow, advisories []advisoryRow) []Release {
	type pair struct {
		pkg string
		ver string
	}
	present := make(map[pair]versionRow, len(versions))
	for _, v := range versions {
		present[pair{id.PackageName(v.Group, v.Name), v.Version}] = v
	}
	var order []string
	acc := map[string]*Release{}
	cves := map[string]map[string]struct{}{}
	for _, adv := range advisories {
		for _, fv := range adv.FixedVersions {
			v, ok := present[pair{adv.PackageName, fv}]
			if !ok {
				continue
			}
			purl := id.Purl(v.Group, v.Name, v.Version)
			if acc[purl] == nil {
				base, _ := rhlw.SplitVersion(v.Version)
				acc[purl] = &Release{
					Purl:        purl,
					PackageName: id.PackageName(v.Group, v.Name),
					GroupID:     id.GroupID(v.Group, v.Name),
					ArtifactID:  id.ArtifactID(v.Group, v.Name),
					Version:     v.Version,
					BaseVersion: base,
					Ecosystem:   v.Ecosystem,
					GAV:         id.GAV(v.Group, v.Name, v.Version),
				}
				cves[purl] = map[string]struct{}{}
				order = append(order, purl)
			}
			for _, up := range adv.Upstream {
				if jfrog_bridge.IsPublicCVE(up) {
					cves[purl][up] = struct{}{}
				}
			}
		}
	}
	out := make([]Release, 0, len(order))
	for _, purl := range order {
		rel := *acc[purl]
		rel.CVEsFixed = sortedSet(cves[purl])
		out = append(out, rel)
	}
	return out
}

func sortedSet(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
