package pulp_client

import (
	"context"
	"fmt"

	zest "github.com/content-services/zest/release/v2026"
)

const packageSearchLimitMaximum = 1000

// specify fields to workaround https://github.com/pulp/pulp_rpm/issues/3694
var RpmFields = []string{"pulp_href", "name", "version", "release", "arch", "epoch", "sha256", "summary"}

func (r *pulpDaoImpl) UploadPackage(ctx context.Context, artifactHref *string, uploadHref *string) (*string, error) {
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return nil, err
	}

	if artifactHref == nil && uploadHref == nil {
		return nil, fmt.Errorf("must specify either artifactHref or uploadHref")
	}
	if artifactHref != nil && uploadHref != nil {
		return nil, fmt.Errorf("cannot specify both artifactHref and uploadHref")
	}

	api := client.ContentPackagesAPI.ContentRpmPackagesUpload(ctx, r.domainName)
	if artifactHref != nil {
		api = api.Artifact(*artifactHref)
	}
	if uploadHref != nil {
		api = api.Upload(*uploadHref)
	}

	resp, httpResp, err := api.Execute()
	if httpResp != nil {
		defer httpResp.Body.Close()
	}
	if err != nil {
		return nil, errorWithResponseBody("error uploading package", httpResp, err)
	}
	return resp.PulpHref, nil
}

func (r *pulpDaoImpl) LookupPackage(ctx context.Context, sha256sum string) (*string, error) {
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return nil, err
	}

	resp, httpResp, err := client.ContentPackagesAPI.ContentRpmPackagesList(ctx, r.domainName).Sha256(sha256sum).Fields(RpmFields).Execute()
	if httpResp != nil {
		defer httpResp.Body.Close()
	}
	if err != nil {
		return nil, errorWithResponseBody("error listing packages by sha256sum", httpResp, err)
	}
	if len(resp.Results) == 0 {
		return nil, nil
	} else if len(resp.Results) == 1 {
		return resp.Results[0].PulpHref, nil
	} else {
		return nil, fmt.Errorf("unexpected number of packages listed: %d", len(resp.Results))
	}
}

func (r *pulpDaoImpl) ListVersionPackages(ctx context.Context, versionHref string, offset, limit int32) (pkgs []zest.RpmPackageResponse, total int, err error) {
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return pkgs, 0, err
	}
	resp, httpResp, err := client.ContentPackagesAPI.ContentRpmPackagesList(ctx, r.domainName).RepositoryVersion(versionHref).Limit(limit).Fields(RpmFields).Offset(offset).Execute()
	if httpResp != nil {
		defer httpResp.Body.Close()
	}
	if err != nil {
		return pkgs, 0, errorWithResponseBody("error listing packages for version", httpResp, err)
	}
	return resp.Results, int(resp.Count), err
}

// ListVersionPackagesWithFilters lists packages for a repository version, applying an optional
// name-contains search filter and Pulp ordering. It is used to serve RPM listings from a published
// snapshot (e.g. for foreign-org views of partner repositories).
func (r *pulpDaoImpl) ListVersionPackagesWithFilters(ctx context.Context, versionHref string, offset, limit int32, search string, ordering []string) (pkgs []zest.RpmPackageResponse, total int, err error) {
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return pkgs, 0, err
	}
	req := client.ContentPackagesAPI.ContentRpmPackagesList(ctx, r.domainName).
		RepositoryVersion(versionHref).
		Limit(limit).
		Offset(offset).
		Fields(RpmFields)
	if search != "" {
		req = req.NameContains(search)
	}
	if len(ordering) > 0 {
		req = req.Ordering(ordering)
	}
	resp, httpResp, err := req.Execute()
	if httpResp != nil {
		defer httpResp.Body.Close()
	}
	if err != nil {
		return pkgs, 0, errorWithResponseBody("error listing packages for version", httpResp, err)
	}
	return resp.Results, int(resp.Count), nil
}

func (r *pulpDaoImpl) ListVersionAllPackages(ctx context.Context, versionHref string) (pkgs []zest.RpmPackageResponse, err error) {
	initial := int32(0)
	limit := int32(300)
	pkgs, total, err := r.ListVersionPackages(ctx, versionHref, initial, limit)
	if err != nil {
		return nil, err
	}
	for len(pkgs) < total {
		initial += limit
		pkgList, _, err := r.ListVersionPackages(ctx, versionHref, initial, limit)
		if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, pkgList...)
	}
	return pkgs, nil
}

// SearchVersionPackageNames returns distinct RPM names, with summaries, whose names start with
// search (case-insensitive) across immutable versions in any domain, sorted by name.
func (r *pulpDaoImpl) SearchVersionPackageNames(ctx context.Context, versionHrefs []string, search string, limit int) ([]zest.ContentViewPackageNameResponse, error) {
	if len(versionHrefs) == 0 || limit <= 0 {
		return []zest.ContentViewPackageNameResponse{}, nil
	}
	limit = min(limit, packageSearchLimitMaximum)
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return nil, err
	}
	req := client.RpmPackageNamesAPI.
		RpmContentSearchPackageNamesList(ctx, r.domainName).
		RepositoryVersion(versionHrefs).
		Limit(int32(limit))
	if search != "" {
		req = req.Search(search)
	}
	resp, httpResp, err := req.Execute()
	if httpResp != nil {
		defer httpResp.Body.Close()
	}
	if err != nil {
		return nil, errorWithResponseBody("error searching package names in versions", httpResp, err)
	}
	return resp.Results, nil
}

// SearchVersionPackageGroups returns package groups whose names contain search (case-insensitive)
// across immutable versions in any domain, merged by name and ID and sorted by name.
func (r *pulpDaoImpl) SearchVersionPackageGroups(ctx context.Context, versionHrefs []string, search string, limit int) ([]zest.ContentViewPackageGroupResponse, error) {
	if len(versionHrefs) == 0 || limit <= 0 {
		return []zest.ContentViewPackageGroupResponse{}, nil
	}
	limit = min(limit, packageSearchLimitMaximum)
	ctx, client, err := getZestClient(ctx)
	if err != nil {
		return nil, err
	}
	req := client.RpmPackageGroupsAPI.
		RpmContentSearchPackageGroupsList(ctx, r.domainName).
		RepositoryVersion(versionHrefs).
		Limit(int32(limit))
	if search != "" {
		req = req.Search(search)
	}
	resp, httpResp, err := req.Execute()
	if httpResp != nil {
		defer httpResp.Body.Close()
	}
	if err != nil {
		return nil, errorWithResponseBody("error searching package groups in versions", httpResp, err)
	}
	return resp.Results, nil
}
