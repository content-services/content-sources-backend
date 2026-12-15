package pulp_client

import (
	"context"
	"fmt"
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
	byFilename := map[string]bool{}
	var offset, total int32
	for {
		page, resp, err := client.ContentPackagesAPI.ContentNpmPackagesList(ctx, r.domainName).
			RepositoryVersion(versionHref).Name(fullName).Ordering([]string{"pulp_created", "pk"}).
			Fields([]string{"pulp_href", "artifact", "name", "version", "relative_path"}).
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
					previous.GetArtifact() != row.GetArtifact() || previous.GetRelativePath() != row.GetRelativePath() {
					return nil, fmt.Errorf("conflicting npm inventory content records")
				}
				continue
			}
			byContent[row.GetPulpHref()] = row
			if row.GetVersion() != version {
				continue
			}
			// relative_path is returned by Pulp's single-artifact serializer. Preserve
			// it verbatim, validating each segment before the content transport uses it.
			relativePath := row.GetRelativePath()
			parts := strings.Split(relativePath, "/")
			for _, part := range parts {
				if !validPackageInventorySegment(part) {
					return nil, fmt.Errorf("invalid npm inventory relative path")
				}
			}
			if strings.Contains(parts[0], ":") {
				return nil, fmt.Errorf("invalid npm inventory relative path")
			}
			filename := parts[len(parts)-1]
			if byFilename[filename] {
				return nil, fmt.Errorf("conflicting npm inventory filenames")
			}
			byFilename[filename] = true
			files = append(files, NpmPackageFile{Filename: filename, RelativePath: relativePath, PulpHref: row.GetPulpHref(), Artifact: row.GetArtifact()})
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
	if err := r.enrichPackageFiles(ctx, client, versionHref, files); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Filename < files[j].Filename })
	return files, nil
}
