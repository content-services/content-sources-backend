package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/content-services/content-sources-backend/pkg/clients/feature_service_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/event"
	"github.com/content-services/content-sources-backend/pkg/external_repos"
	vp "github.com/content-services/content-sources-backend/pkg/external_repos/vulnerability_parser"
	"github.com/content-services/content-sources-backend/pkg/models"
	"github.com/content-services/content-sources-backend/pkg/utils"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
	"gorm.io/gorm"
)

const maxResponseBytes = 100 * 1024 * 1024 // 100 MB
const maxConcurrentFetches = 10

// bridgeNotificationOrgID is a sentinel org_id used to track which advisories
// have already been published to the org-independent jfrog-bridge topic. It
// reuses the per-org notification tracking table so each advisory is sent to
// the bridge exactly once, instead of re-publishing the full list every sync.
const bridgeNotificationOrgID = "advisory-created"

func SyncLightwellAdvisoriesAction(c *cli.Context) error {
	ctx := c.Context
	force := c.Bool("force")
	err := syncLightwellAdvisories(ctx, db.DB, force)
	if err != nil {
		log.Error().Err(err).Msg("Failed to sync lightwell advisories")
		return err
	}
	log.Info().Msg("Successfully synced lightwell advisories.")
	return nil
}

// advisorySyncGroup pairs allowlist entries with the org that owns their repositories.
type advisorySyncGroup struct {
	orgID   string
	entries []external_repos.LightwellAllowlistEntry
}

func syncLightwellAdvisories(ctx context.Context, database *gorm.DB, force bool) error {
	daoReg := dao.GetDaoRegistry(database)

	groups, err := loadAdvisorySyncGroups()
	if err != nil {
		return err
	}

	fsClient, err := feature_service_client.NewFeatureServiceClient()
	if err != nil {
		return fmt.Errorf("error getting feature service client: %w", err)
	}

	httpClient := &http.Client{Timeout: 90 * time.Second}

	return syncAdvisoryGroups(ctx, daoReg, fsClient, httpClient, groups, force)
}

// loadAdvisorySyncGroups returns the production allowlist, plus the demo
// allowlist when options.load_lightwell_demo is enabled.
func loadAdvisorySyncGroups() ([]advisorySyncGroup, error) {
	lightwellEntries, err := external_repos.LoadLightwellAllowlist()
	if err != nil {
		return nil, fmt.Errorf("error loading lightwell allowlist: %w", err)
	}
	groups := []advisorySyncGroup{{orgID: config.LightwellOrg, entries: lightwellEntries}}

	if config.Get().Options.LoadLightwellDemo {
		demoEntries, err := external_repos.LoadLightwellDemoAllowlist()
		if err != nil {
			return nil, fmt.Errorf("error loading lightwell demo allowlist: %w", err)
		}
		groups = append(groups, advisorySyncGroup{orgID: config.LightwellDemoOrg, entries: demoEntries})
	}
	return groups, nil
}

// syncAdvisoryGroups processes every OSV-enabled entry in each group, continuing
// past per-entry failures and returning them joined.
func syncAdvisoryGroups(
	ctx context.Context,
	daoReg *dao.DaoRegistry,
	fsClient feature_service_client.FeatureServiceClient,
	httpClient *http.Client,
	groups []advisorySyncGroup,
	force bool,
) error {
	var errs []error
	for _, group := range groups {
		for _, entry := range group.entries {
			if entry.OsvPath == "" {
				continue
			}
			if external_repos.IgnoredLightwellRepo(entry.Name) {
				log.Info().Str("entry", entry.Name).Msg("Skipping ignored lightwell repository")
				continue
			}

			err := processOSVForEntry(ctx, daoReg, fsClient, httpClient, group.orgID, entry, force)
			if err != nil {
				log.Error().Err(err).
					Str("entry", entry.Name).
					Str("org_id", group.orgID).
					Str("osv_path", entry.OsvPath).
					Msg("Failed to process OSV entry, continuing with next")
				errs = append(errs, err)
			}
		}
	}

	return errors.Join(errs...)
}

func processOSVForEntry(
	ctx context.Context,
	daoReg *dao.DaoRegistry,
	fsClient feature_service_client.FeatureServiceClient,
	httpClient *http.Client,
	orgID string,
	entry external_repos.LightwellAllowlistEntry,
	force bool,
) error {
	logger := log.With().Str("entry", entry.Name).Str("osv_path", entry.OsvPath).Logger()

	hostname := config.Get().Clients.Pulp.LightwellContentOrigin
	if hostname == "" {
		hostname = config.Get().Clients.Pulp.ContentOrigin
	}

	baseURL, err := url.JoinPath(hostname, config.Get().Clients.Pulp.ContentPathPrefix, entry.OsvPath)
	if err != nil {
		return fmt.Errorf("error constructing base URL: %w", err)
	}
	baseURL = strings.TrimRight(baseURL, "/")

	repoConfig, err := daoReg.RepositoryConfig.InternalOnly_FetchRepoConfigByName(ctx, orgID, entry.Name)
	if err != nil {
		return fmt.Errorf("error finding repository for %q: %w", entry.Name, err)
	}
	repoConfigUUID := repoConfig.UUID

	manifestURL := baseURL + "/PULP_MANIFEST"
	manifestData, err := httpGet(ctx, httpClient, manifestURL)
	if err != nil {
		return fmt.Errorf("error fetching manifest from %s: %w", manifestURL, err)
	}
	manifestEntries := selectRootRHLWEntries(vp.ParseManifest(manifestData))

	existingAdvisories, err := daoReg.LightwellAdvisory.ListByRepository(ctx, repoConfigUUID)
	if err != nil {
		return fmt.Errorf("error listing existing advisories: %w", err)
	}

	existingByChecksum := make(map[string][]dao.LightwellAdvisoryInput, len(existingAdvisories))
	for _, a := range existingAdvisories {
		existingByChecksum[a.Checksum] = append(existingByChecksum[a.Checksum], a)
	}
	advisories, updated := buildAdvisoryInputs(ctx, logger, httpClient, baseURL, manifestEntries, existingByChecksum, force)

	if updated > 0 || len(advisories) != len(existingAdvisories) {
		logger.Info().Int("total", len(advisories)).Int("updated", updated).Msg("Syncing advisories")
		if err := daoReg.LightwellAdvisory.SyncForRepository(ctx, repoConfigUUID, entry.Name, advisories); err != nil {
			return err
		}
	}

	return sendAdvisoryNotifications(ctx, daoReg, fsClient, httpClient, logger, repoConfigUUID, entry)
}

func sendAdvisoryNotifications(
	ctx context.Context,
	daoReg *dao.DaoRegistry,
	fsClient feature_service_client.FeatureServiceClient,
	httpClient *http.Client,
	logger zerolog.Logger,
	repoConfigUUID string,
	entry external_repos.LightwellAllowlistEntry,
) error {
	repoName := entry.Name
	if !config.Get().Features.LightwellNotifications.Enabled {
		logger.Debug().Msg("Lightwell notifications feature is disabled, skipping notifications")
		return nil
	}

	eventType := event.LightwellEventType(repoName)
	if eventType == "" {
		return nil
	}

	// Send bridge event to the dedicated topic (org-independent). Reuse the
	// per-org notification tracking under a sentinel org_id so each advisory is
	// published to the bridge only once, rather than re-sending the full list
	// on every sync.
	if config.Get().LightwellAdvisoryCreatedClient != nil {
		bridgeUnnotified, err := daoReg.LightwellAdvisory.ListUnnotifiedAdvisories(ctx, repoConfigUUID, bridgeNotificationOrgID)
		if err != nil {
			logger.Error().Err(err).Msg("Error listing unnotified bridge advisories")
		} else if len(bridgeUnnotified) > 0 {
			bridgeInputs := make([]event.LightwellNotificationInput, len(bridgeUnnotified))
			for i, a := range bridgeUnnotified {
				bridgeInputs[i] = event.LightwellNotificationInput{
					PackageName:   a.PackageName,
					AdvisoryID:    a.AdvisoryID,
					Severity:      a.Severity,
					FixedVersions: a.FixedVersions,
					ReferenceURLs: a.ReferenceURLs,
					Upstream:      a.Upstream,
				}
			}
			checksumRequests := buildChecksumRequests(bridgeInputs)
			contentBaseURL, urlErr := buildContentBaseURL(entry)
			var checksums map[string]map[string]string
			if urlErr != nil {
				logger.Warn().Err(urlErr).Msg("skipping checksum fetch")
			} else {
				checksums = event.FetchArtifactChecksums(
					ctx, httpClient, contentBaseURL, entry.Type,
					checksumRequests,
					config.Get().Clients.Lightwell.Username,
					config.Get().Clients.Lightwell.Password,
				)
			}
			var opts *event.NotificationBuildOptions
			if len(checksums) > 0 {
				opts = &event.NotificationBuildOptions{ArtifactChecksums: checksums}
			}
			bridgeEvents := event.BuildLightwellNotificationEvents(repoName, bridgeInputs, opts)
			if eventErr := event.SendLightwellAdvisoryCreatedEvent(event.LightwellAdvisoryCreated, eventType, bridgeEvents); eventErr == nil {
				if err := daoReg.LightwellAdvisory.MarkAsNotified(ctx, repoConfigUUID, bridgeNotificationOrgID, bridgeUnnotified); err != nil {
					logger.Error().Err(err).Msg("Error marking bridge advisories as notified")
				}
			} else {
				logger.Error().Err(eventErr).Msg("Error sending bridge advisory event")
			}
		}
	}

	orgs, err := daoReg.UserPreference.ListDistinctOrgsByPreference(ctx,
		models.UserPreferenceLightwellNotificationEnabled, "true")
	if err != nil {
		return fmt.Errorf("error listing opted-in orgs: %w", err)
	}

	if len(orgs) == 0 {
		logger.Debug().Msg("No orgs opted-in for lightwell notifications")
		return nil
	}

	// featureTokens is the repository's entitlement gate (e.g. network/academic).
	// An empty gate means the repository is visible to all orgs, matching the
	// RepositoryConfig.List semantics, so we skip the per-org entitlement lookup.
	featureTokens := utils.ParseFeatures(entry.FeatureName)

	for _, orgID := range orgs {
		if len(featureTokens) > 0 {
			features, err := fsClient.GetEntitledFeatures(ctx, orgID)
			if err != nil {
				// Fail-closed: skip this org on a lookup error and leave its
				// advisories unnotified so they are retried on the next sync.
				logger.Error().Err(err).Str("org_id", orgID).Msg("Error checking entitled features for org, skipping notifications")
				continue
			}
			if !utils.ContainsAny(features, featureTokens) {
				logger.Debug().Str("org_id", orgID).Msg("Org not entitled for repository feature, skipping notifications")
				continue
			}
		}

		unnotified, err := daoReg.LightwellAdvisory.ListUnnotifiedAdvisories(ctx, repoConfigUUID, orgID)
		if err != nil {
			logger.Error().Err(err).Str("org_id", orgID).Msg("Error listing unnotified advisories for org")
			continue
		}
		if len(unnotified) == 0 {
			continue
		}

		inputs := make([]event.LightwellNotificationInput, len(unnotified))
		for i, u := range unnotified {
			inputs[i] = event.LightwellNotificationInput{
				PackageName:   u.PackageName,
				AdvisoryID:    u.AdvisoryID,
				Severity:      u.Severity,
				FixedVersions: u.FixedVersions,
				ReferenceURLs: u.ReferenceURLs,
				Upstream:      u.Upstream,
			}
		}

		events := event.BuildLightwellNotificationEvents(repoName, inputs, nil)
		severity := event.MaximumSeverity(inputs)

		if err := event.SendLightwellNotification(orgID, eventType, severity, events); err != nil {
			logger.Error().Err(err).Str("org_id", orgID).Msg("Failed to send lightwell notification for org")
			continue
		}

		if err := daoReg.LightwellAdvisory.MarkAsNotified(ctx, repoConfigUUID, orgID, unnotified); err != nil {
			logger.Error().Err(err).Str("org_id", orgID).Msg("Error marking advisories as notified for org")
			continue
		}

		logger.Info().Str("org_id", orgID).Int("advisory_count", len(unnotified)).Msg("Sent lightwell advisory notifications")
	}

	return nil
}

type fetchResult struct {
	advisories []dao.LightwellAdvisoryInput
	fetched    bool
}

func buildAdvisoryInputs(
	ctx context.Context,
	logger zerolog.Logger,
	httpClient *http.Client,
	baseURL string,
	manifestEntries []vp.ManifestEntry,
	existingByChecksum map[string][]dao.LightwellAdvisoryInput,
	force bool,
) ([]dao.LightwellAdvisoryInput, int) {
	results := make([]fetchResult, len(manifestEntries))

	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrentFetches)

	for i, me := range manifestEntries {
		if !force {
			if existing, ok := existingByChecksum[me.Checksum]; ok {
				results[i] = fetchResult{advisories: existing}
				continue
			}
		}

		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, entry vp.ManifestEntry) {
			defer wg.Done()
			defer func() { <-sem }()

			fileURL := baseURL + "/" + entry.Filename
			fileData, err := httpGet(ctx, httpClient, fileURL)
			if err != nil {
				logger.Warn().Err(err).Str("file", entry.Filename).Msg("Failed to fetch OSV file, skipping")
				return
			}

			infos, err := vp.ParseOSVAdvisory(fileData)
			if err != nil {
				logger.Warn().Err(err).Str("file", entry.Filename).Msg("Failed to parse OSV file, skipping")
				return
			}

			var advisories []dao.LightwellAdvisoryInput
			for _, info := range infos {
				advisories = append(advisories, dao.LightwellAdvisoryInput{
					AdvisoryID:     info.AdvisoryID,
					Severity:       info.Severity,
					Details:        info.Details,
					ReferenceURLs:  info.References,
					PackageName:    info.PackageName,
					PackageVersion: info.PackageVersion,
					FixedVersions:  info.FixedVersions,
					Checksum:       entry.Checksum,
					Published:      info.Published,
					Modified:       info.Modified,
					Aliases:        info.Aliases,
					SchemaVersion:  info.SchemaVersion,
					Summary:        info.Summary,
				})
			}
			results[idx] = fetchResult{advisories: advisories, fetched: true}
		}(i, me)
	}

	wg.Wait()

	var advisories []dao.LightwellAdvisoryInput
	var updated int
	for _, r := range results {
		advisories = append(advisories, r.advisories...)
		if r.fetched {
			updated++
		}
	}
	return advisories, updated
}

// selectRootRHLWEntries keeps root RHLW-*.json manifest entries. legacy/ files
// and root x_RHLW-* files are left out. A repository whose manifest has no
// matching file syncs an empty set, which deletes its current advisories.
func selectRootRHLWEntries(entries []vp.ManifestEntry) []vp.ManifestEntry {
	selected := make([]vp.ManifestEntry, 0, len(entries))
	for _, entry := range entries {
		name := path.Clean(entry.Filename)
		if strings.Contains(name, "/") || !strings.HasPrefix(name, "RHLW-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		entry.Filename = name
		selected = append(selected, entry)
	}
	return selected
}

func buildChecksumRequests(inputs []event.LightwellNotificationInput) []event.ArtifactChecksumRequest {
	seen := make(map[string]struct{})
	var requests []event.ArtifactChecksumRequest
	for _, input := range inputs {
		for _, v := range input.FixedVersions {
			key := event.ArtifactChecksumKey(input.PackageName, v)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			requests = append(requests, event.ArtifactChecksumRequest{
				PackageName: input.PackageName,
				Version:     v,
			})
		}
	}
	return requests
}

func buildContentBaseURL(entry external_repos.LightwellAllowlistEntry) (string, error) {
	hostname := config.Get().Clients.Pulp.LightwellContentOrigin
	if hostname == "" {
		hostname = config.Get().Clients.Pulp.ContentOrigin
	}
	base, err := url.JoinPath(hostname, config.Get().Clients.Pulp.ContentPathPrefix, entry.BasePath)
	if err != nil {
		return "", fmt.Errorf("error constructing content base URL for %q: %w", entry.Name, err)
	}
	return strings.TrimRight(base, "/"), nil
}

func httpGet(ctx context.Context, client *http.Client, reqURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("error creating request: %w", err)
	}

	if config.Get().Clients.Lightwell.Username != "" {
		req.SetBasicAuth(config.Get().Clients.Lightwell.Username, config.Get().Clients.Lightwell.Password)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, reqURL)
	}

	return io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
}
