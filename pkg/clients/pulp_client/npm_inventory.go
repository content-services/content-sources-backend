package pulp_client

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/lightwell/coords"
	zest "github.com/content-services/zest/release/v2026"
)

// NpmPackageFile is a discovered npm content file.
type NpmPackageFile = PackageFile

// ListNpmPackageFiles discovers files for an exact scoped name and full release
// in an authorized distribution. Pulp npm supports a name filter, but no version
// filter: read every page in one repository snapshot before selecting the release.
// Never synthesize a tarball path or follow inventory URLs. Size and SHA-256 come
// only from core artifact metadata; npm shasum/integrity are different algorithms.
func (r *pulpDaoImpl) ListNpmPackageFiles(ctx context.Context, basePath, scope, name, version string) ([]NpmPackageFile, error) {
	fullName, ok := coords.NpmPackageName(scope, name)
	if basePath == "" || !ok || !validPackageInventorySegment(version) {
		return nil, fmt.Errorf("npm inventory requires a base path, valid scope/name, and exact version")
	}
	versionHref, err := r.packageDistributionVersion(ctx, basePath)
	if err != nil {
		return nil, err
	}
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return nil, err
	}
	files := []NpmPackageFile{}
	byContent := map[string]zest.NpmPackageResponse{}
	var offset, total int32
	for {
		page, resp, err := client.ContentPackagesAPI.ContentNpmPackagesList(ctx, r.domainName).
			RepositoryVersion(versionHref).Name(fullName).Ordering([]string{"pulp_created", "pk"}).
			Fields([]string{"pulp_href", "artifact", "name", "version"}).
			Limit(packageFilePageSize).Offset(offset).Execute()
		if err != nil {
			if resp != nil {
				defer resp.Body.Close()
			}
			return nil, errorWithResponseBody("error listing npm package files", resp, err)
		}
		if resp != nil {
			resp.Body.Close()
		}
		if page == nil || page.Results == nil {
			return nil, fmt.Errorf("empty or malformed npm inventory response")
		}
		if offset == 0 {
			total = page.Count
		}
		end, err := packageInventoryPageEnd(offset, total, page.Count, len(page.Results))
		if err != nil {
			return nil, err
		}
		previousCount := len(byContent)
		for _, row := range page.Results {
			if row.GetName() != fullName || !validPackageInventorySegment(row.GetVersion()) || row.GetPulpHref() == "" {
				return nil, fmt.Errorf("npm inventory record does not match the requested package or has no identity")
			}
			if previous, exists := byContent[row.GetPulpHref()]; exists {
				if previous.GetName() != row.GetName() || previous.GetVersion() != row.GetVersion() ||
					previous.GetArtifact() != row.GetArtifact() {
					return nil, fmt.Errorf("conflicting npm inventory content records")
				}
				continue
			}
			byContent[row.GetPulpHref()] = row
			if row.GetVersion() != version {
				continue
			}
			files = append(files, NpmPackageFile{PulpHref: row.GetPulpHref(), Artifact: row.GetArtifact()})
		}
		if len(page.Results) > 0 && len(byContent) == previousCount {
			return nil, fmt.Errorf("npm inventory pagination made no progress")
		}
		if end == total {
			break
		}
		offset = end
	}
	if int64(len(byContent)) != int64(total) {
		return nil, fmt.Errorf("incomplete npm inventory after deduplication")
	}
	byFilename := map[string]bool{}
	for i := range files {
		if err := r.resolveNpmPackageFilePath(ctx, client, versionHref, &files[i]); err != nil {
			return nil, err
		}
		if byFilename[files[i].Filename] {
			return nil, fmt.Errorf("conflicting npm inventory filenames")
		}
		byFilename[files[i].Filename] = true
	}
	if err := r.enrichPackageFiles(ctx, client, versionHref, files); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Filename < files[j].Filename })
	return files, nil
}

// The npm serializer's relative_path is computed from name/version, so it can
// differ from the stored ContentArtifact path used by the content app. The core
// content endpoint exposes the actual mapping, including deferred (null) artifacts.
// Pulp npm stores one artifact per content unit and one unit per name/version.
func (r *pulpDaoImpl) resolveNpmPackageFilePath(ctx context.Context, client *zest.APIClient, versionHref string, file *NpmPackageFile) error {
	fields := []string{"pulp_href", "artifacts"}
	budget, err := packageInventoryHrefBudget(ctx, client, r.domainName, versionHref, "ContentAPIService.ContentList", "content", fields)
	if err != nil {
		return err
	}
	if len(url.QueryEscape(file.PulpHref)) > budget {
		return fmt.Errorf("npm content filter exceeds request-line limit")
	}
	page, resp, err := client.ContentAPI.ContentList(ctx, r.domainName).
		RepositoryVersion(versionHref).PulpHrefIn([]string{file.PulpHref}).Fields(fields).
		Ordering([]string{"pk"}).Limit(packageFilePageSize).Offset(0).Execute()
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		return errorWithResponseBody("error listing npm stored artifacts", resp, err)
	}
	if page == nil || page.Count != 1 || len(page.Results) != 1 || page.Results[0].GetPulpHref() != file.PulpHref || len(page.Results[0].Artifacts) != 1 {
		return fmt.Errorf("missing or inconsistent npm stored artifact mapping")
	}
	for relativePath, artifact := range page.Results[0].Artifacts {
		artifactHref := ""
		if artifact != nil {
			var ok bool
			artifactHref, ok = artifact.(string)
			if !ok || artifactHref == "" {
				return fmt.Errorf("invalid npm stored artifact identity")
			}
		}
		if artifactHref != file.Artifact {
			return fmt.Errorf("conflicting npm stored artifact identity")
		}
		parts := strings.Split(relativePath, "/")
		for _, part := range parts {
			if !validPackageInventorySegment(part) {
				return fmt.Errorf("invalid npm inventory relative path")
			}
		}
		if strings.Contains(parts[0], ":") {
			return fmt.Errorf("invalid npm inventory relative path")
		}
		file.Filename, file.RelativePath = parts[len(parts)-1], relativePath
	}
	return nil
}
