package pulp_client

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	zest "github.com/content-services/zest/release/v2026"
)

const (
	packageFilePageSize             int32 = 100
	packageMetadataRequestLineLimit int   = 4094 // Gunicorn's default request-line limit.
)

// PackageFile is a discovered file in an exact package release. Internal Pulp
// identities and distribution-relative paths must not be exposed publicly.
// Size and SHA-256 are populated only from local core artifact metadata.
type PackageFile struct {
	Filename     string
	RelativePath string
	PulpHref     string
	Artifact     string
	Size         *int64
	Sha256       *string
}

func packageInventoryPageEnd(offset, total, count int32, length int) (int32, error) {
	end := int64(offset) + int64(length)
	if count < 0 || count != total || end < 0 || end > math.MaxInt32 || end > int64(total) || (length == 0 && offset < total) {
		return 0, fmt.Errorf("inconsistent or incomplete package inventory pagination")
	}
	return int32(end), nil //nolint:gosec // G115: validated above as a nonnegative int32
}

func validPackageInventorySegment(value string) bool {
	return value != "" && value != "." && value != ".." && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "/\\") && !strings.ContainsFunc(value, unicode.IsControl)
}

// Artifact hrefs are filters on a domain-scoped list, never URLs to follow. The
// repository-version filter also prevents enrichment from another repository.
func (r *pulpDaoImpl) enrichPackageFiles(ctx context.Context, client *zest.APIClient, versionHref string, files []PackageFile) error {
	hrefs := []string{}
	wanted := map[string]bool{}
	for _, file := range files {
		if file.Artifact != "" && !wanted[file.Artifact] {
			wanted[file.Artifact] = true
			hrefs = append(hrefs, file.Artifact)
		}
	}
	hrefBudget, err := packageMetadataHrefBudget(ctx, client, r.domainName, versionHref)
	if err != nil {
		return err
	}
	artifacts := map[string]PackageFile{}
	for start := 0; start < len(hrefs); {
		end, encodedSize := start, 0
		for end < len(hrefs) && end-start < int(packageFilePageSize) {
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
			return fmt.Errorf("package artifact metadata filter exceeds request-line limit")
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
				Ordering([]string{"pulp_created", "pk"}).Limit(packageFilePageSize).Offset(offset).Execute()
			if err != nil {
				if httpResp != nil {
					defer httpResp.Body.Close()
				}
				return errorWithResponseBody("error listing package file metadata", httpResp, err)
			}
			if httpResp != nil {
				httpResp.Body.Close()
			}
			if page == nil || page.Results == nil {
				return fmt.Errorf("empty or malformed package artifact response")
			}
			if offset == 0 {
				total = page.Count
			}
			end, err := packageInventoryPageEnd(offset, total, page.Count, len(page.Results))
			if err != nil {
				return err
			}
			previousCount := len(artifacts)
			for _, row := range page.Results {
				if !batchWanted[row.GetPulpHref()] || (row.Size != nil && *row.Size < 0) {
					return fmt.Errorf("invalid package artifact metadata")
				}
				metadata := PackageFile{Size: row.Size}
				if value := row.GetSha256(); value != "" {
					digest, err := hex.DecodeString(value)
					if err != nil || len(digest) != 32 {
						return fmt.Errorf("invalid package artifact SHA-256 digest")
					}
					metadata.Sha256 = zest.PtrString(strings.ToLower(value))
				}
				if previous, exists := artifacts[row.GetPulpHref()]; exists && !samePackageArtifactMetadata(previous, metadata) {
					return fmt.Errorf("conflicting package artifact metadata")
				}
				artifacts[row.GetPulpHref()] = metadata
			}
			if len(page.Results) > 0 && len(artifacts) == previousCount {
				return fmt.Errorf("package artifact pagination made no progress")
			}
			if end == total {
				break
			}
			offset = end
		}
		// Missing local artifacts are valid, but every row included in Pulp's
		// count must be present exactly once across this batch's pages.
		if int64(len(artifacts)-batchStartCount) != int64(total) {
			return fmt.Errorf("incomplete package artifact metadata after deduplication")
		}
	}
	for i := range files {
		metadata := artifacts[files[i].Artifact]
		files[i].Size, files[i].Sha256 = metadata.Size, metadata.Sha256
	}
	return nil
}

// packageMetadataHrefBudget reserves the encoded path and fixed query fields for
// the ArtifactsList request used by enrichment. Reserve the largest offset so
// later metadata pages cannot push a valid batch over the request-line limit.
func packageMetadataHrefBudget(ctx context.Context, client *zest.APIClient, domain, versionHref string) (int, error) {
	return packageInventoryHrefBudget(ctx, client, domain, versionHref, "ArtifactsAPIService.ArtifactsList", "artifacts", []string{"pulp_href", "file", "size", "sha256"})
}

func packageInventoryHrefBudget(ctx context.Context, client *zest.APIClient, domain, versionHref, operation, endpoint string, fields []string) (int, error) {
	baseURL, err := client.GetConfig().ServerURLWithContext(ctx, operation)
	if err != nil {
		return 0, err
	}
	requestURL, err := url.Parse(baseURL + "/api/pulp/" + domain + "/api/v3/" + endpoint + "/")
	if err != nil {
		return 0, err
	}
	query := requestURL.Query()
	query.Add("repository_version", versionHref)
	query.Add("pulp_href__in", "")
	for _, field := range fields {
		query.Add("fields", field)
	}
	// Reserve the longer artifact ordering, including for core content's pk ordering.
	query.Add("ordering", "pulp_created,pk")
	query.Add("limit", strconv.FormatInt(int64(packageFilePageSize), 10))
	query.Add("offset", strconv.FormatInt(math.MaxInt32, 10))
	requestURL.RawQuery = query.Encode()
	return packageMetadataRequestLineLimit - len("GET  HTTP/1.1") - len(requestURL.RequestURI()), nil
}

func samePackageArtifactMetadata(a, b PackageFile) bool {
	return (a.Size == nil) == (b.Size == nil) && (a.Size == nil || *a.Size == *b.Size) &&
		(a.Sha256 == nil) == (b.Sha256 == nil) && (a.Sha256 == nil || *a.Sha256 == *b.Sha256)
}
