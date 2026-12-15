package pulp_client

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// MavenPackageFile is a discovered Maven artifact file.
type MavenPackageFile = PackageFile

// ListMavenPackageFiles returns all MavenArtifact files for one exact GAV from
// an authorized distribution. It resolves the distribution version once,
// validates every page, and returns no partial inventory on an upstream error.
// Repository metadata and separately stored security artifacts are excluded.
func (r *pulpDaoImpl) ListMavenPackageFiles(ctx context.Context, basePath, group, name, version string) ([]MavenPackageFile, error) {
	if basePath == "" || !validPackageInventorySegment(group) || !validPackageInventorySegment(name) || !validPackageInventorySegment(version) {
		return nil, fmt.Errorf("maven inventory requires a distribution base path and exact group, artifact, and version")
	}
	for _, segment := range strings.Split(group, ".") {
		if !validPackageInventorySegment(segment) {
			return nil, fmt.Errorf("maven inventory requires a valid group")
		}
	}
	versionHref, err := r.packageDistributionVersion(ctx, basePath)
	if err != nil {
		return nil, err
	}
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return nil, err
	}
	files := []MavenPackageFile{}
	byContent := map[string]MavenPackageFile{}
	byFilename := map[string]string{}
	var offset, total int32
	for {
		page, httpResp, err := client.ContentArtifactAPI.ContentMavenArtifactList(ctx, r.domainName).
			RepositoryVersion(versionHref).GroupId(group).ArtifactId(name).Version(version).
			Ordering([]string{"filename"}).Fields([]string{"pulp_href", "artifact", "group_id", "artifact_id", "version", "filename"}).
			Limit(packageFilePageSize).Offset(offset).Execute()
		if err != nil {
			if httpResp != nil {
				defer httpResp.Body.Close()
			}
			return nil, errorWithResponseBody("error listing Maven package files", httpResp, err)
		}
		if httpResp != nil {
			httpResp.Body.Close()
		}
		if page == nil || page.Results == nil {
			return nil, fmt.Errorf("empty or malformed Maven inventory response")
		}
		if offset == 0 {
			total = page.Count
		}
		end, err := packageInventoryPageEnd(offset, total, page.Count, len(page.Results))
		if err != nil {
			return nil, err
		}
		previousCount := len(files)
		for _, row := range page.Results {
			if row.GetGroupId() != group || row.GetArtifactId() != name || row.GetVersion() != version {
				return nil, fmt.Errorf("maven inventory record does not match the requested release")
			}
			if row.GetPulpHref() == "" || !validPackageInventorySegment(row.GetFilename()) {
				return nil, fmt.Errorf("maven inventory record has no identity or valid filename")
			}
			// Pulp's MavenContentMixin parses these coordinates from the actual
			// group/artifact/version/filename repository path. Keep the inventory
			// filename, including timestamped SNAPSHOT names and classifiers.
			// https://github.com/pulp/pulp_maven/blob/main/pulp_maven/app/models.py
			file := MavenPackageFile{
				Filename: row.GetFilename(), PulpHref: row.GetPulpHref(), Artifact: row.GetArtifact(),
				RelativePath: strings.ReplaceAll(group, ".", "/") + "/" + name + "/" + version + "/" + row.GetFilename(),
			}
			if previous, exists := byContent[file.PulpHref]; exists {
				if previous != file {
					return nil, fmt.Errorf("conflicting Maven inventory content records")
				}
				continue
			}
			if _, exists := byFilename[file.Filename]; exists {
				return nil, fmt.Errorf("conflicting Maven inventory filenames")
			}
			byContent[file.PulpHref] = file
			byFilename[file.Filename] = file.PulpHref
			files = append(files, file)
		}
		if len(page.Results) > 0 && len(files) == previousCount {
			return nil, fmt.Errorf("maven inventory pagination made no progress")
		}
		if end == total {
			break
		}
		offset = end
	}
	// Pulp counts distinct content units. Overlapping pages can reach the
	// advertised offset while omitting a file, so deduplication alone is unsafe.
	if int64(len(files)) != int64(total) {
		return nil, fmt.Errorf("incomplete Maven inventory after deduplication")
	}
	if err := r.enrichPackageFiles(ctx, client, versionHref, files); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Filename < files[j].Filename })
	return files, nil
}
