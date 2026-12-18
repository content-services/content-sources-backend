package external_repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/rs/zerolog/log"
)

const coprCatalogSchemaVersion = 1
const maxRepositoryNameLength = 255

// allowedCatalogStreams are the facets.stream values this importer materializes. A repository with
// no stream facet at all (e.g. the catalog's OVS DOCA entries) is treated as stable, not excluded.
var allowedCatalogStreams = map[string]bool{"": true, "stable": true}

type coprCatalogPayload struct {
	SchemaVersion int                  `json:"schema_version"`
	Partners      []coprCatalogPartner `json:"partners"`
}

// coprCatalogPartner has two shapes in practice: a partner that wraps multiple product families
// uses Groups; a partner with a single offering puts the group fields directly on itself (Groups
// empty/absent). normalizedGroups() reconciles the two into one list.
type coprCatalogPartner struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Groups       []coprCatalogGroup `json:"groups"`
	GroupBy      string             `json:"group_by"`
	Published    *bool              `json:"published"`
	Keys         []coprCatalogKey   `json:"keys"`
	Repositories []coprCatalogRepo  `json:"repositories"`
}

type coprCatalogGroup struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	GroupBy      string            `json:"group_by"`
	Published    *bool             `json:"published"`
	Keys         []coprCatalogKey  `json:"keys"`
	Repositories []coprCatalogRepo `json:"repositories"`
}

// normalizedGroups returns the partner's groups, treating a partner with no groups key as a
// single implicit group built from its own fields.
func (p coprCatalogPartner) normalizedGroups() []coprCatalogGroup {
	if len(p.Groups) > 0 {
		return p.Groups
	}
	return []coprCatalogGroup{{
		ID:           p.ID,
		Name:         p.Name,
		GroupBy:      p.GroupBy,
		Published:    p.Published,
		Keys:         p.Keys,
		Repositories: p.Repositories,
	}}
}

type coprCatalogKey struct {
	Name      string                   `json:"name"`
	Armor     string                   `json:"armor"`
	Locations []coprCatalogKeyLocation `json:"locations"`
}

// coprCatalogKeyLocation is a (path, rhel-versions) pair: the catalog's trust signal for which
// RHEL major versions a key is meant to be used with. A key with no locations at all is retired.
type coprCatalogKeyLocation struct {
	Path string              `json:"path"`
	RHEL coprStringOrStrings `json:"rhel"`
}

// coprStringOrStrings decodes a JSON field that is sometimes a single string ("9") and sometimes
// an array of strings (["9", "10"]), normalizing to a slice either way.
type coprStringOrStrings []string

func (s *coprStringOrStrings) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*s = []string{single}
		return nil
	}
	var multiple []string
	if err := json.Unmarshal(data, &multiple); err != nil {
		return fmt.Errorf("rhel field is neither a string nor an array of strings: %w", err)
	}
	*s = multiple
	return nil
}

type coprCatalogRepo struct {
	ID            string                    `json:"id"`
	Name          string                    `json:"name"`
	URL           string                    `json:"url"`
	Facets        coprCatalogFacets         `json:"facets"`
	Architectures []coprCatalogArchitecture `json:"architectures"`
}

type coprCatalogFacets struct {
	RHEL   string `json:"rhel"`   // major ("9"), or major.minor ("10.2"), which isn't imported
	Stream string `json:"stream"` // "stable", "candidate", "staging", or absent
}

type coprCatalogArchitecture struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// CoprCatalogImporter materializes the published, stable-stream contents of the Copr
// partner-repositories catalog into repository_configurations, the way SnapshotRepoImporter does
// for Red Hat/community repos. It does not create any content itself -- snapshots still come
// exclusively from the Kafka copr.build.end -> CreatePartnerSnapshot pipeline.
type CoprCatalogImporter struct {
	daoReg     *dao.DaoRegistry
	httpClient *http.Client
	url        string
}

func NewCoprCatalogImporter(daoReg *dao.DaoRegistry, httpClient *http.Client) *CoprCatalogImporter {
	return &CoprCatalogImporter{
		daoReg:     daoReg,
		httpClient: httpClient,
		url:        config.Get().CoprIngest.CoprCatalogURL,
	}
}

// LoadAndSave fetches the catalog and upserts a repository configuration for every architecture of
// every stable-stream, major-version repository in a published group.
func (c *CoprCatalogImporter) LoadAndSave(ctx context.Context) error {
	payload, err := c.fetch(ctx)
	if err != nil {
		return fmt.Errorf("fetch Copr partner-repositories catalog: %w", err)
	}
	if payload.SchemaVersion != coprCatalogSchemaVersion {
		return fmt.Errorf("unexpected Copr partner-repositories catalog schema_version %d (expected %d), refusing to import",
			payload.SchemaVersion, coprCatalogSchemaVersion)
	}

	seenNames := make(map[string]bool)
	var errs []error
	imported := 0
	for _, partner := range payload.Partners {
		for _, group := range partner.normalizedGroups() {
			if group.Published == nil || !*group.Published {
				continue
			}
			for _, repo := range group.Repositories {
				if !allowedCatalogStreams[repo.Facets.Stream] {
					continue
				}
				// a repository configuration does not support a minor version
				if isMinorRHELVersion(repo.Facets.RHEL) {
					log.Info().Str("repository", repo.ID).Str("rhel", repo.Facets.RHEL).
						Msg("skipping Copr catalog repository built for a RHEL minor version")
					continue
				}
				for _, arch := range repo.Architectures {
					if err := c.importArch(ctx, group, repo, arch, seenNames); err != nil {
						errs = append(errs, err)
						continue
					}
					imported++
				}
			}
		}
	}
	log.Info().Int("imported", imported).Int("errors", len(errs)).Msg("Copr partner-repositories catalog import complete")
	return errors.Join(errs...)
}

func isMinorRHELVersion(version string) bool {
	return strings.Contains(version, ".")
}

// importArch upserts the repository configuration for one (repository, architecture) pair.
func (c *CoprCatalogImporter) importArch(ctx context.Context, group coprCatalogGroup, repo coprCatalogRepo, arch coprCatalogArchitecture, seenNames map[string]bool) error {
	owner, project, err := parseCoprOwnerProject(repo.URL)
	if err != nil {
		return fmt.Errorf("repository %q: %w", repo.ID, err)
	}
	chroot, err := parseCoprChroot(repo.URL, arch.URL)
	if err != nil {
		return fmt.Errorf("repository %q architecture %q: %w", repo.ID, arch.Name, err)
	}
	coprProjectID := owner + "/" + project

	if !config.ValidArchLabel(arch.Name) {
		return fmt.Errorf("repository %q has invalid architecture %q, skipping", repo.ID, arch.Name)
	}

	version := repo.Facets.RHEL
	if valid, _ := config.ValidDistributionVersionLabels([]string{version}); !valid {
		return fmt.Errorf("repository %q has invalid RHEL version %q, skipping", repo.ID, repo.Facets.RHEL)
	}

	// The catalog's own repository name is the display name partners chose for this content; it
	// doesn't vary per architecture, so the architecture is appended to keep names unique.
	if repo.Name == "" {
		return fmt.Errorf("repository %q has no name, skipping", repo.ID)
	}
	name := fmt.Sprintf("%s %s", repo.Name, arch.Name) // e.g. "CUDA for RHEL 10 x86_64"
	if len(name) > maxRepositoryNameLength {
		return fmt.Errorf("repository %q architecture %q: name %q is longer than %d characters, skipping",
			repo.ID, arch.Name, name, maxRepositoryNameLength)
	}
	if seenNames[name] {
		return fmt.Errorf("repository %q architecture %q: name %q collides with another repository in this import, skipping",
			repo.ID, arch.Name, name)
	}
	seenNames[name] = true

	gpgKey := coprCatalogGpgKey(group.Keys, version)

	req := api.RepositoryRequest{
		Name:                 utils.Ptr(name),
		DistributionVersions: utils.Ptr([]string{version}),
		DistributionArch:     utils.Ptr(arch.Name),
		GpgKey:               utils.Ptr(gpgKey),
		MetadataVerification: utils.Ptr(false),
		Snapshot:             utils.Ptr(true),
		Origin:               utils.Ptr(config.OriginUpload),
	}

	if _, err := c.daoReg.RepositoryConfig.InternalOnly_UpsertCoprCatalogRepo(ctx, req, coprProjectID, chroot); err != nil {
		return fmt.Errorf("repository %q architecture %q: upsert failed: %w", repo.ID, arch.Name, err)
	}
	return nil
}

// coprCatalogGpgKey returns the armored keys a repository on RHEL major version rhelMajor should
// trust, joined into a single block.
//
// The catalog declares keys on the partner group, not on individual repositories, so a repository's
// own RHEL major version is the only thing narrowing them down. A key's locations are the key files
// the catalog publishes it in, each tagged with the RHEL versions that file ships on, so they also
// serve as the list of versions the key is meant for. A key with no locations has been retired and
// matches nothing.
//
// More than one key can match, and the result is then several armored blocks in one string: partner
// content is dual-signed (an RSA key plus a post-quantum one), and a repository needs both to verify
// either signature. The GpgKey field carries that fine -- readGpgKeys in pkg/dao splits a multi-key
// value back apart.
func coprCatalogGpgKey(keys []coprCatalogKey, rhelMajor string) string {
	var armors []string
	for _, key := range keys {
		for _, loc := range key.Locations {
			if slices.Contains([]string(loc.RHEL), rhelMajor) {
				armors = append(armors, key.Armor)
				break
			}
		}
	}
	return strings.Join(armors, "\n")
}

// parseCoprOwnerProject derives the Copr owner and project from a repository URL, e.g.
// ".../@partner-repos-nvidia-rm/cuda-monorepo-rhel-10/" -> ("@partner-repos-nvidia-rm", "cuda-monorepo-rhel-10").
func parseCoprOwnerProject(repoURL string) (owner, project string, err error) {
	u, err := url.Parse(repoURL)
	if err != nil {
		return "", "", fmt.Errorf("invalid url %q: %w", repoURL, err)
	}
	segments := nonEmptySegments(u.Path)
	if len(segments) < 2 {
		return "", "", fmt.Errorf("url %q does not have an @owner/project path", repoURL)
	}
	owner, project = segments[len(segments)-2], segments[len(segments)-1]
	if !strings.HasPrefix(owner, "@") {
		return "", "", fmt.Errorf("url %q owner segment %q does not start with '@'", repoURL, owner)
	}
	return owner, project, nil
}

// parseCoprChroot takes the chroot as the single path segment of archURL beyond repoURL, e.g.
// archURL ".../cuda-monorepo-rhel-10/custom-1-x86_64/" with repoURL ".../cuda-monorepo-rhel-10/"
// yields "custom-1-x86_64".
func parseCoprChroot(repoURL, archURL string) (string, error) {
	if !strings.HasPrefix(archURL, repoURL) {
		return "", fmt.Errorf("architecture url %q is not nested under repository url %q", archURL, repoURL)
	}
	remainder := strings.Trim(strings.TrimPrefix(archURL, repoURL), "/")
	if remainder == "" || strings.Contains(remainder, "/") {
		return "", fmt.Errorf("architecture url %q does not resolve to a single chroot segment", archURL)
	}
	return remainder, nil
}

// nonEmptySegments splits a URL path on "/" and drops empty segments (leading/trailing/duplicate slashes).
func nonEmptySegments(path string) []string {
	parts := strings.Split(path, "/")
	segments := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			segments = append(segments, p)
		}
	}
	return segments
}

func (c *CoprCatalogImporter) fetch(ctx context.Context) (coprCatalogPayload, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return coprCatalogPayload{}, fmt.Errorf("build request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return coprCatalogPayload{}, fmt.Errorf("request %s: %w", c.url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return coprCatalogPayload{}, fmt.Errorf("request %s: HTTP %s", c.url, strconv.Itoa(resp.StatusCode))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return coprCatalogPayload{}, fmt.Errorf("read response body: %w", err)
	}
	var payload coprCatalogPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return coprCatalogPayload{}, fmt.Errorf("decode catalog json: %w", err)
	}
	return payload, nil
}
