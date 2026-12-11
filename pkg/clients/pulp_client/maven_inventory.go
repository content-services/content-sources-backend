package pulp_client

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	zest "github.com/content-services/zest/release/v2026"
)

const (
	mavenFilePageSize             int32 = 100
	mavenMetadataRequestLineLimit int   = 4094 // Gunicorn's default request-line limit.
)

// MavenPackageFile is an actual Maven artifact content unit. Internal Pulp
// identities and the distribution-relative path must not be exposed publicly.
// Size and SHA-256 are populated only when a local core artifact records them.
type MavenPackageFile struct {
	Filename     string
	RelativePath string
	PulpHref     string
	Artifact     string
	Size         *int64
	Sha256       *string
}

// ListMavenPackageFiles returns all MavenArtifact files for one exact GAV from
// an authorized distribution. It resolves the distribution version once,
// validates every page, and returns no partial inventory on an upstream error.
// Repository metadata and separately stored security artifacts are excluded.
func (r *pulpDaoImpl) ListMavenPackageFiles(ctx context.Context, basePath, group, name, version string) ([]MavenPackageFile, error) {
	if basePath == "" || !validMavenInventorySegment(group) || !validMavenInventorySegment(name) || !validMavenInventorySegment(version) {
		return nil, fmt.Errorf("maven inventory requires a distribution base path and exact group, artifact, and version")
	}
	for _, segment := range strings.Split(group, ".") {
		if !validMavenInventorySegment(segment) {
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
			Limit(mavenFilePageSize).Offset(offset).Execute()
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
		end, err := mavenInventoryPageEnd(offset, total, page.Count, len(page.Results))
		if err != nil {
			return nil, err
		}
		previousCount := len(files)
		for _, row := range page.Results {
			if row.GetGroupId() != group || row.GetArtifactId() != name || row.GetVersion() != version {
				return nil, fmt.Errorf("maven inventory record does not match the requested release")
			}
			if row.GetPulpHref() == "" || !validMavenInventorySegment(row.GetFilename()) {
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
	if err := r.enrichMavenPackageFiles(ctx, client, versionHref, files); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Filename < files[j].Filename })
	return files, nil
}

func mavenInventoryPageEnd(offset, total, count int32, length int) (int32, error) {
	end := int64(offset) + int64(length)
	if count < 0 || count != total || end < 0 || end > math.MaxInt32 || end > int64(total) || (length == 0 && offset < total) {
		return 0, fmt.Errorf("inconsistent or incomplete Maven inventory pagination")
	}
	return int32(end), nil //nolint:gosec // G115: validated above as a nonnegative int32
}

func validMavenInventorySegment(value string) bool {
	return value != "" && value != "." && value != ".." && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "/\\") && !strings.ContainsFunc(value, unicode.IsControl)
}

// Artifact hrefs are filters on a domain-scoped list, never URLs to follow. The
// repository-version filter also prevents enrichment from another repository.
func (r *pulpDaoImpl) enrichMavenPackageFiles(ctx context.Context, client *zest.APIClient, versionHref string, files []MavenPackageFile) error {
	hrefs := []string{}
	wanted := map[string]bool{}
	for _, file := range files {
		if file.Artifact != "" && !wanted[file.Artifact] {
			wanted[file.Artifact] = true
			hrefs = append(hrefs, file.Artifact)
		}
	}
	hrefBudget, err := mavenMetadataHrefBudget(ctx, client, r.domainName, versionHref)
	if err != nil {
		return err
	}
	artifacts := map[string]MavenPackageFile{}
	for start := 0; start < len(hrefs); {
		end, encodedSize := start, 0
		for end < len(hrefs) && end-start < int(mavenFilePageSize) {
			size := len(url.QueryEscape(hrefs[end]))
			if end > start {
				size += len("%2C") // Zest joins the hrefs with an encoded comma.
			}
			if encodedSize+size > hrefBudget {
				break
			}
			encodedSize += size
			end++
		}
		if end == start {
			return fmt.Errorf("maven artifact metadata filter exceeds request-line limit")
		}
		batchStartCount := len(artifacts)
		batch := hrefs[start:end]
		start = end
		batchWanted := map[string]bool{}
		for _, href := range batch {
			batchWanted[href] = true
		}
		var offset, total int32
		for {
			page, httpResp, err := client.ArtifactsAPI.ArtifactsList(ctx, r.domainName).
				RepositoryVersion(versionHref).PulpHrefIn(batch).Fields([]string{"pulp_href", "file", "size", "sha256"}).
				Ordering([]string{"pulp_created", "pk"}).Limit(mavenFilePageSize).Offset(offset).Execute()
			if err != nil {
				if httpResp != nil {
					defer httpResp.Body.Close()
				}
				return errorWithResponseBody("error listing Maven file metadata", httpResp, err)
			}
			if httpResp != nil {
				httpResp.Body.Close()
			}
			if page == nil || page.Results == nil {
				return fmt.Errorf("empty or malformed Maven artifact response")
			}
			if offset == 0 {
				total = page.Count
			}
			end, err := mavenInventoryPageEnd(offset, total, page.Count, len(page.Results))
			if err != nil {
				return err
			}
			previousCount := len(artifacts)
			for _, row := range page.Results {
				if !batchWanted[row.GetPulpHref()] || (row.Size != nil && *row.Size < 0) {
					return fmt.Errorf("invalid Maven artifact metadata")
				}
				metadata := MavenPackageFile{Size: row.Size}
				if value := row.GetSha256(); value != "" {
					digest, err := hex.DecodeString(value)
					if err != nil || len(digest) != 32 {
						return fmt.Errorf("invalid Maven artifact SHA-256 digest")
					}
					metadata.Sha256 = zest.PtrString(strings.ToLower(value))
				}
				if previous, exists := artifacts[row.GetPulpHref()]; exists && !sameMavenArtifactMetadata(previous, metadata) {
					return fmt.Errorf("conflicting Maven artifact metadata")
				}
				artifacts[row.GetPulpHref()] = metadata
			}
			if len(page.Results) > 0 && len(artifacts) == previousCount {
				return fmt.Errorf("maven artifact pagination made no progress")
			}
			if end == total {
				break
			}
			offset = end
		}
		// Missing local artifacts are valid, but every row included in Pulp's
		// count must be present exactly once across this batch's pages.
		if int64(len(artifacts)-batchStartCount) != int64(total) {
			return fmt.Errorf("incomplete Maven artifact metadata after deduplication")
		}
	}
	for i := range files {
		metadata := artifacts[files[i].Artifact]
		files[i].Size, files[i].Sha256 = metadata.Size, metadata.Sha256
	}
	return nil
}

// mavenMetadataHrefBudget reserves the encoded path and fixed query fields for
// the ArtifactsList request used by enrichment. Reserve the largest offset so
// later metadata pages cannot push a valid batch over the request-line limit.
func mavenMetadataHrefBudget(ctx context.Context, client *zest.APIClient, domain, versionHref string) (int, error) {
	baseURL, err := client.GetConfig().ServerURLWithContext(ctx, "ArtifactsAPIService.ArtifactsList")
	if err != nil {
		return 0, err
	}
	requestURL, err := url.Parse(baseURL + "/api/pulp/" + domain + "/api/v3/artifacts/")
	if err != nil {
		return 0, err
	}
	query := requestURL.Query()
	query.Add("repository_version", versionHref)
	query.Add("pulp_href__in", "")
	for _, field := range []string{"pulp_href", "file", "size", "sha256"} {
		query.Add("fields", field)
	}
	query.Add("ordering", "pulp_created,pk")
	query.Add("limit", strconv.FormatInt(int64(mavenFilePageSize), 10))
	query.Add("offset", strconv.FormatInt(math.MaxInt32, 10))
	requestURL.RawQuery = query.Encode()
	return mavenMetadataRequestLineLimit - len("GET  HTTP/1.1") - len(requestURL.RequestURI()), nil
}

func sameMavenArtifactMetadata(a, b MavenPackageFile) bool {
	return (a.Size == nil) == (b.Size == nil) && (a.Size == nil || *a.Size == *b.Size) &&
		(a.Sha256 == nil) == (b.Sha256 == nil) && (a.Sha256 == nil || *a.Sha256 == *b.Sha256)
}
