package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	"github.com/content-services/content-sources-backend/pkg/dao"
	"github.com/content-services/content-sources-backend/pkg/db"
	"github.com/content-services/content-sources-backend/pkg/handler"
	"github.com/content-services/content-sources-backend/pkg/lightwell/coords"
	"github.com/content-services/content-sources-backend/pkg/lightwell/rhlw"
	"github.com/content-services/tang/pkg/tangy"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
	"gorm.io/gorm"
)

const importMaxConcurrentRepos = 10
const importPageSize = 300

// loadMavenCentralMetadata is replaced in tests so the import does not call Maven Central.
var loadMavenCentralMetadata = handler.FetchMavenCentralMetadata

func ImportLightwellPackagesAction(c *cli.Context) error {
	ctx := c.Context
	ecosystems, err := parseLightwellImportEcosystems(c.String("ecosystem"))
	if err != nil {
		return err
	}
	filter := dao.LightwellRepoImportFilter{Ecosystems: ecosystems, Name: c.String("repository")}
	force := c.Bool("force")
	forceRequest, err := lightwellPackageForceRequest()
	if err != nil {
		return err
	}
	if needsTang(ecosystems) && config.Tang == nil {
		if err := config.ConfigureTang(); err != nil {
			return fmt.Errorf("failed to configure tang: %w", err)
		}
	}
	if err := importLightwellPackages(ctx, db.DB, force, filter, forceRequest); err != nil {
		log.Error().Err(err).Msg("Failed to import lightwell packages")
		return err
	}
	log.Info().Msg("Successfully imported lightwell packages.")
	return nil
}

// needsTang reports whether the import reads from Tang. Only npm does. Maven and Python read from Pulp.
func needsTang(ecosystems []string) bool {
	return len(ecosystems) == 0 || slices.Contains(ecosystems, config.ContentTypeNpm)
}

func lightwellPackageForceRequest() (string, error) {
	raw := strings.TrimSpace(config.Get().Options.LightwellPackageImportForceAt)
	if raw == "" {
		return "", nil
	}
	if _, err := time.Parse(time.RFC3339, raw); err != nil {
		return "", fmt.Errorf("options.lightwell_package_import_force_at must be an RFC3339 timestamp or empty: %w", err)
	}
	return raw, nil
}

func parseLightwellImportEcosystems(ecosystem string) ([]string, error) {
	if ecosystem == "" {
		return nil, nil
	}
	switch ecosystem {
	case config.ContentTypeMaven, config.ContentTypePython, config.ContentTypeNpm:
		return []string{ecosystem}, nil
	default:
		return nil, fmt.Errorf("invalid ecosystem %q: must be maven, python, or npm", ecosystem)
	}
}

func importLightwellPackages(ctx context.Context, database *gorm.DB, force bool, filter dao.LightwellRepoImportFilter, forceRequest string) error {
	if forceRequest != "" {
		log.Info().Str("force_at", forceRequest).Msg("Lightwell package import force request is set")
	}
	daoReg := dao.GetDaoRegistry(database)
	repos, err := daoReg.RepositoryConfig.InternalOnly_ListLightwellReposToImport(ctx, filter)
	if err != nil {
		return fmt.Errorf("error listing lightwell repos: %w", err)
	}

	errsByIdx := make([]error, len(repos))
	var wg sync.WaitGroup
	sem := make(chan struct{}, importMaxConcurrentRepos)

	for i, repo := range repos {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, r dao.LightwellRepoToImport) {
			defer wg.Done()
			defer func() { <-sem }()

			domain, err := daoReg.Domain.FetchOrCreateDomain(ctx, r.OrgID)
			if err != nil {
				log.Error().Err(err).Str("repo", r.Name).Msg("Failed to fetch domain, continuing")
				errsByIdx[idx] = fmt.Errorf("repo %s: %w", r.Name, err)
				return
			}
			pulpClient := pulp_client.GetPulpClientWithDomain(domain)

			if err := importRepo(ctx, daoReg, pulpClient, r, force, forceRequest); err != nil {
				log.Error().Err(err).Str("repo", r.Name).Msg("Failed to import lightwell repo, continuing")
				errsByIdx[idx] = fmt.Errorf("repo %s: %w", r.Name, err)
			}
		}(i, repo)
	}
	wg.Wait()

	var errs []error
	for _, e := range errsByIdx {
		if e != nil {
			errs = append(errs, e)
		}
	}
	return errors.Join(errs...)
}

// ImportLightwellRepo imports one Lightwell repository into the package mirror.
func ImportLightwellRepo(ctx context.Context, database *gorm.DB, pulpClient pulp_client.PulpClient, repo dao.LightwellRepoToImport, force bool) error {
	return importRepo(ctx, dao.GetDaoRegistry(database), pulpClient, repo, force, "")
}

func importRepo(ctx context.Context, daoReg *dao.DaoRegistry, pulpClient pulp_client.PulpClient, repo dao.LightwellRepoToImport, force bool, forceRequest string) error {
	if repo.BasePath == "" {
		return nil
	}

	repoHref, err := pulpClient.ResolveRepositoryFromBasePath(ctx, repo.BasePath)
	if err != nil {
		return err
	}
	if repoHref == nil {
		log.Warn().Str("repo", repo.Name).Msg("distribution not found, skipping")
		return nil
	}

	currentVersion, err := pulpClient.GetLatestVersionHref(ctx, *repoHref)
	if err != nil {
		return err
	}

	// stateToken is the value compared against LastImportRepositoryVersion and stored after an
	// import. For a versioned repository it is the latest version href (unchanged behavior).
	// versionHref is the repository version passed to the fetch path; it is empty for an
	// unversioned repository, which has no repository version.
	stateToken := currentVersion
	versionHref := ""
	if currentVersion != nil {
		versionHref = *currentVersion
	}

	// An unversioned repository has no latest version href. There is no repository version to
	// diff, so change detection uses a synthetic content token instead. Only Maven is supported;
	// Python and npm still depend on a repository version for their fetch.
	if currentVersion != nil && *currentVersion == "" {
		if repo.ContentType != config.ContentTypeMaven {
			log.Warn().Str("repo", repo.Name).Str("content_type", repo.ContentType).
				Msg("unversioned lightwell repo is only supported for maven, skipping")
			return saveStoredContentCounts(ctx, daoReg, repo)
		}
		token, err := unversionedMavenStateToken(ctx, pulpClient, *repoHref)
		if err != nil {
			return err
		}
		stateToken = &token
		versionHref = ""
	}

	// A new options.lightwell_package_import_force_at value forces this repository once.
	// The stored value is that request, so the same value does not force it again.
	requested := forceRequest != "" && repo.PackageImportForcedAt != forceRequest
	forced := force || requested
	if !shouldImport(stateToken, repo.LastImportRepositoryVersion, forced) {
		return saveStoredContentCounts(ctx, daoReg, repo)
	}

	if err := syncRepoPackages(ctx, daoReg, pulpClient, repo, *repoHref, versionHref, forced); err != nil {
		return err
	}
	// Counts are saved before the version stamp. A failure here leaves the repository
	// eligible for the next import instead of skipping it with stale counts.
	if err := saveStoredContentCounts(ctx, daoReg, repo); err != nil {
		return err
	}
	return daoReg.RepositoryConfig.InternalOnly_UpdateLastImportRepositoryVersion(ctx, repo.RepoConfigUUID, *stateToken, forceRequest)
}

// unversionedMavenStateToken builds a change-detection token for an unversioned Maven repository.
// The token combines the distinct GAV build count with the newest package membership time, so it
// changes when a package is added (newest time advances), removed (count drops), or swapped (an
// add always advances the newest time). It replaces the latest version href that versioned
// repositories diff against.
func unversionedMavenStateToken(ctx context.Context, pulpClient pulp_client.PulpClient, repoHref string) (string, error) {
	metrics, err := pulpClient.GetMavenRepositoryMetrics(ctx, repoHref)
	if err != nil {
		return "", err
	}
	newest, ok, err := pulpClient.GetMavenNewestPackageLastUpdated(ctx, repoHref)
	if err != nil {
		return "", err
	}
	updated := ""
	if ok {
		updated = newest.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("unversioned|%d|%s", metrics.GetBuildCount(), updated), nil
}

// syncRepoPackages writes the packages in currentVersion to the mirror.
// A Python repository that was imported before only applies the changes since that import.
// If those changes cannot be read, the whole repository is imported instead.
func syncRepoPackages(ctx context.Context, daoReg *dao.DaoRegistry, pulpClient pulp_client.PulpClient, repo dao.LightwellRepoToImport, repoHref, currentVersion string, forced bool) error {
	if repo.ContentType == config.ContentTypePython {
		if base, ok := incrementalBaseVersion(repoHref, repo.LastImportRepositoryVersion, forced); ok {
			upserts, removals, err := fetchPythonPackageChanges(ctx, pulpClient, base, currentVersion)
			if err == nil {
				log.Debug().Str("repo", repo.Name).Str("base_version", base).Str("version", currentVersion).
					Int("upserted_packages", len(upserts)).Int("removed_versions", len(removals)).
					Msg("applying python package changes")
				return daoReg.LightwellPackage.ApplyPackageChangesForRepository(ctx, repo.RepoConfigUUID, upserts, removals)
			}
			log.Warn().Err(err).Str("repo", repo.Name).Str("base_version", base).
				Msg("failed to read python package changes, importing the full repository")
		}
	}

	pkgs, err := fetchRepoPackages(ctx, daoReg.MavenPackages, pulpClient, repo.ContentType, repoHref, currentVersion)
	if err != nil {
		return err
	}
	return daoReg.LightwellPackage.SyncPackagesForRepository(ctx, repo.RepoConfigUUID, pkgs)
}

// incrementalBaseVersion returns the last imported version when the mirror can be updated from it.
// A forced import, a first import, or a last version from another repository needs a full import.
func incrementalBaseVersion(repoHref, lastVersion string, forced bool) (string, bool) {
	if forced || lastVersion == "" || repoHref == "" || !strings.HasPrefix(lastVersion, repoHref) {
		return "", false
	}
	return lastVersion, true
}

func saveStoredContentCounts(ctx context.Context, daoReg *dao.DaoRegistry, repo dao.LightwellRepoToImport) error {
	packageCount, buildCount, versionCount, err := daoReg.LightwellPackage.InternalOnlyCountStoredContent(ctx, repo.RepoConfigUUID)
	if err != nil {
		return err
	}
	if packageCount == repo.PackageCount && buildCount == repo.BuildCount && versionCount == repo.VersionCount {
		return nil
	}
	return daoReg.Repository.InternalOnly_UpdateCounts(ctx, repo.RepositoryUUID, packageCount, buildCount, versionCount)
}

func shouldImport(current *string, last string, force bool) bool {
	if current == nil {
		return false
	}
	if force {
		return true
	}
	return *current != last
}

func fetchRepoPackages(ctx context.Context, packages dao.MavenPackagesDao, pulpClient pulp_client.PulpClient, contentType, repoHref, versionHref string) ([]dao.LightwellPackageInput, error) {
	switch contentType {
	case config.ContentTypeMaven:
		resp, err := pulpClient.ListMavenFlatPackages(ctx, repoHref)
		if err != nil {
			return nil, err
		}
		return mapMavenFlatPackageInputs(resp.Results, newMavenCentralLookup(ctx, packages, loadMavenCentralMetadata)), nil
	case config.ContentTypePython:
		return fetchPythonPackages(ctx, pulpClient, versionHref)
	case config.ContentTypeNpm:
		if config.Tang == nil {
			return nil, fmt.Errorf("tang is not configured")
		}
		var all []dao.LightwellPackageInput
		offset := 0
		for {
			resp, err := (*config.Tang).NpmPackageList(ctx, repoHref, tangy.NpmPackageListFilters{}, tangy.PageOptions{Offset: offset, Limit: importPageSize})
			if err != nil {
				return nil, err
			}
			all = append(all, mapNpmPackageInputs(resp)...)
			offset += len(resp.Results)
			if len(resp.Results) == 0 || offset >= resp.Total {
				break
			}
		}
		return all, nil
	default:
		return nil, nil
	}
}

type mavenCentralLookup struct {
	ctx      context.Context
	packages dao.MavenPackagesDao
	load     func(context.Context, string, string, string) (handler.MavenCentralMetadata, error)
	cache    map[string]*dao.LightwellPackageVersionDetailsInput
	// local is keyed by group and artifact. maven_packages has one row per coordinate, not per version.
	local map[string]cachedMavenPackage
}

type cachedMavenPackage struct {
	found   bool
	details *dao.LightwellPackageVersionDetailsInput
}

func newMavenCentralLookup(ctx context.Context, packages dao.MavenPackagesDao, load func(context.Context, string, string, string) (handler.MavenCentralMetadata, error)) *mavenCentralLookup {
	return &mavenCentralLookup{
		ctx:      ctx,
		packages: packages,
		load:     load,
		cache:    map[string]*dao.LightwellPackageVersionDetailsInput{},
		local:    map[string]cachedMavenPackage{},
	}
}

// details loads text for one group, artifact, and upstream version.
// Request-path reads still fill maven_packages and fall through to Maven Central.
// That path will be removed, and Maven Central will be called only from this sync.
// Until then, use a maven_packages row when one exists and call Central only when it does not.
// A read error is logged and treated as a miss. A missing POM falls back to the flat row.
// Any other Central error writes empty text.
func (l *mavenCentralLookup) details(group, artifact, upstream string, row zest.MavenRepositoryFlatPackageResponse) *dao.LightwellPackageVersionDetailsInput {
	key := group + "\x00" + artifact + "\x00" + upstream
	if got, ok := l.cache[key]; ok {
		return got
	}

	if l.packages != nil {
		if local := l.mavenPackageDetails(group, artifact); local != nil {
			l.cache[key] = local
			return local
		}
	}

	var details *dao.LightwellPackageVersionDetailsInput
	meta, err := l.load(l.ctx, group, artifact, upstream)
	switch {
	case err == nil:
		details = &dao.LightwellPackageVersionDetailsInput{
			ProjectURL:  meta.ProjectURL,
			License:     meta.License,
			Summary:     meta.Summary,
			Description: meta.Description,
			Author:      meta.Author,
			AuthorEmail: meta.AuthorEmail,
		}
	case handler.IsMavenCentralNotFound(err):
		details = &dao.LightwellPackageVersionDetailsInput{
			Summary:     row.Description,
			Description: row.Description,
			License:     joinMavenLicenseNames(row.Licenses),
		}
	default:
		log.Warn().Err(err).Str("group_id", group).Str("artifact_id", artifact).Str("upstream_version", upstream).Msg("failed to fetch maven central metadata")
		details = &dao.LightwellPackageVersionDetailsInput{}
	}
	l.cache[key] = details
	return details
}

// mavenPackageDetails returns the cached maven_packages row for a group and artifact.
// A second call for the same coordinate does not read the table again.
// The table stores the POM description in summary, so both summary and description get that text.
// A read error is logged once for this coordinate and then treated as a miss.
func (l *mavenCentralLookup) mavenPackageDetails(group, artifact string) *dao.LightwellPackageVersionDetailsInput {
	key := group + "\x00" + artifact
	if got, ok := l.local[key]; ok {
		if !got.found {
			return nil
		}
		return got.details
	}

	existing, err := l.packages.Fetch(l.ctx, group, artifact)
	if err != nil {
		log.Warn().Err(err).Str("group_id", group).Str("artifact_id", artifact).Msg("failed to read maven_packages, falling back to maven central")
		l.local[key] = cachedMavenPackage{}
		return nil
	}
	if existing == nil {
		l.local[key] = cachedMavenPackage{}
		return nil
	}

	summary := stringOrEmpty(existing.Summary)
	details := &dao.LightwellPackageVersionDetailsInput{
		ProjectURL:  stringOrEmpty(existing.ProjectURL),
		License:     stringOrEmpty(existing.License),
		Summary:     summary,
		Description: summary,
		Author:      stringOrEmpty(existing.Author),
	}
	l.local[key] = cachedMavenPackage{found: true, details: details}
	return details
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func joinMavenLicenseNames(licenses []zest.MavenPackageLicenseResponse) string {
	names := make([]string, 0, len(licenses))
	for _, lic := range licenses {
		if name := strings.TrimSpace(lic.Name); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

func mapMavenFlatPackageInputs(rows []zest.MavenRepositoryFlatPackageResponse, lookup *mavenCentralLookup) []dao.LightwellPackageInput {
	type packageKey struct {
		group    string
		artifact string
	}
	order := make([]packageKey, 0)
	grouped := make(map[packageKey][]zest.MavenRepositoryFlatPackageResponse)
	for _, row := range rows {
		key := packageKey{group: row.GroupId, artifact: row.ArtifactId}
		if _, ok := grouped[key]; !ok {
			order = append(order, key)
		}
		grouped[key] = append(grouped[key], row)
	}

	out := make([]dao.LightwellPackageInput, 0, len(order))
	for _, key := range order {
		groupRows := grouped[key]
		versions := make([]dao.LightwellPackageVersionInput, 0, len(groupRows))
		for _, row := range groupRows {
			upstream, _ := rhlw.SplitVersion(row.Version)
			versions = append(versions, dao.LightwellPackageVersionInput{
				Version:     row.Version,
				PublishedAt: row.LastUpdated.UTC().Format(time.RFC3339),
				Purl:        coords.BuildPURL(config.ContentTypeMaven, row.GroupId, row.ArtifactId, row.Version),
				Details:     lookup.details(row.GroupId, row.ArtifactId, upstream, row),
			})
		}
		out = append(out, dao.LightwellPackageInput{Name: key.artifact, Group: key.group, Versions: versions})
	}
	return out
}

func mapNpmPackageInputs(resp tangy.NpmPackageListResponse) []dao.LightwellPackageInput {
	out := make([]dao.LightwellPackageInput, 0, len(resp.Results))
	for _, item := range resp.Results {
		scope, name := handler.ParseNpmPackageName(item.Name)
		created := make(map[string]string, len(item.LatestVersions))
		for _, v := range item.LatestVersions {
			created[v.Version] = v.CreatedAt
		}
		versions := make([]dao.LightwellPackageVersionInput, 0, len(item.Versions))
		for _, v := range item.Versions {
			versions = append(versions, dao.LightwellPackageVersionInput{
				Version:     v,
				PublishedAt: created[v],
				Purl:        coords.BuildPURL(config.ContentTypeNpm, scope, name, v),
			})
		}
		out = append(out, dao.LightwellPackageInput{Name: name, Group: scope, Versions: versions})
	}
	return out
}
