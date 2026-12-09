package handler

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/labstack/echo/v4"
)

// ListMavenPackageFiles godoc
// @Summary      List Maven Package Files
// @ID           listMavenPackageFiles
// @Description  List discovered Maven artifact files (including JARs, POMs, and classifiers) for one exact full release. No upstream-version grouping or latest-build fallback. Unknown metadata is null. Maven repository metadata and separately stored security artifacts are not included. Append /{filename} to download a selected file.
// @Tags         packages
// @Security     RhIdentity
// @Param        uuid path string true "Repository configuration UUID"
// @Param        group path string true "Exact Maven group ID"
// @Param        name path string true "Exact Maven artifact ID"
// @Param        version path string true "Exact full release, including its rebuild suffix; percent-encode each segment once"
// @Param        limit query int false "Default/zero: 100; positive maximum: 200; negative: unlimited"
// @Param        offset query int false "Default: 0; negative values select from the start"
// @Param        sort_by query string false "filename, filename:asc, or filename:desc (default filename:asc)"
// @Accept       json
// @Produce      json
// @Success      200 {object} api.MavenPackageFileCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      401 {object} ce.ErrorResponse
// @Failure      403 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /repositories/{uuid}/java_packages/{group}/{name}/{version}/files [get]
func (ph *PackageHandler) ListMavenPackageFiles(c echo.Context) error {
	coordinates, err := mavenFilesCoordinatesFromPath(c)
	if err != nil {
		return err
	}
	page := ParsePagination(c)
	switch page.SortBy {
	case "", "filename", "filename:asc", "filename:desc":
	default:
		return ce.NewErrorResponse(http.StatusBadRequest, "Invalid sort_by", "Use filename, filename:asc, or filename:desc")
	}
	inventory, err := ph.lookupMavenPackageFiles(c, coordinates)
	if err != nil {
		var lookupErr *mavenFilesLookupError
		if errors.As(err, &lookupErr) {
			logPackageFileDownloadError(c, lookupErr.stage, err, "Error listing Maven package files")
			return ce.NewErrorResponse(http.StatusInternalServerError, "Error listing package files", "Unable to retrieve package files.")
		}
		return err
	}
	files := inventory.files
	if page.SortBy == "filename:desc" {
		slices.Reverse(files)
	}
	count := len(files)
	start, end := max(0, min(page.Offset, count)), count
	if page.Limit > 0 && page.Limit < count-start {
		end = start + page.Limit
	}
	response := api.MavenPackageFileCollectionResponse{Data: make([]api.MavenPackageFileResponse, 0, end-start)}
	for _, file := range files[start:end] {
		response.Data = append(response.Data, mavenPackageFileResponse(file))
	}
	SetCollectionResponseMetadataForPage(&response, c, page, int64(count))
	return c.JSON(http.StatusOK, response)
}

func mavenPackageFileResponse(file pulp_client.MavenPackageFile) api.MavenPackageFileResponse {
	item := api.MavenPackageFileResponse{Filename: file.Filename, Category: "unknown", Size: file.Size, Sha256: file.Sha256}
	for _, extension := range []string{"jar", "pom", "war", "ear", "aar", "zip", "tar.gz"} {
		if strings.HasSuffix(file.Filename, "."+extension) {
			item.Category, item.Packagetype = "package", &extension
			break
		}
	}
	return item
}

// DownloadMavenPackageFile godoc
// @Summary      Download a Maven Package File
// @ID           downloadMavenPackageFile
// @Description  Stream one exact, case-sensitive filename selected from the complete authorized Maven artifact inventory for an exact full release. Encode each path segment once. Listing pagination does not constrain selection. Returns the full 200 representation; range/resume and conditional downloads are not supported. Interrupted streams abort without appending JSON. Check transfer completion and verify the listing SHA-256 when available. Inventory and content are separate requests against a mutable distribution.
// @Tags         packages
// @Security     RhIdentity
// @Param        uuid path string true "Repository configuration UUID"
// @Param        group path string true "Exact Maven group ID"
// @Param        name path string true "Exact Maven artifact ID"
// @Param        version path string true "Exact full release, including its rebuild suffix"
// @Param        filename path string true "Exact inventory filename; separators, controls, . and .. are rejected"
// @Produce      application/octet-stream
// @x-error-content-type "application/json"
// @Success      200 {file} file "Complete file bytes; a 200 status alone does not establish transfer completion"
// @Header       200 {string} Content-Disposition "Attachment with the selected inventory filename"
// @Header       200 {integer} Content-Length "Bytes when known; omitted when unknown"
// @Header       200 {string} Cache-Control "private, no-store"
// @Header       200 {string} X-Content-Type-Options "nosniff"
// @Failure      400 {object} ce.ErrorResponse
// @Failure      401 {object} ce.ErrorResponse
// @Failure      403 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /repositories/{uuid}/java_packages/{group}/{name}/{version}/files/{filename} [get]
func (ph *PackageHandler) DownloadMavenPackageFile(c echo.Context) error {
	_, orgID := GetAccountIdOrgId(c)
	if orgID == "" {
		return ce.NewErrorResponse(http.StatusBadRequest, "Missing org ID", "Organization ID is required")
	}
	coordinates, err := mavenFilesCoordinatesFromPath(c)
	if err != nil {
		return err
	}
	filename, err := packageFilesPathParam(c, "filename")
	if err != nil || !validPackageDownloadFilename(filename) {
		return ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "A valid filename is required")
	}
	inventory, err := ph.lookupMavenPackageFiles(c, coordinates)
	if err != nil {
		var lookupErr *mavenFilesLookupError
		if errors.As(err, &lookupErr) {
			return packageFileDownloadServerError(c, lookupErr.stage, err)
		}
		return err
	}
	selected, err := inventory.selectFile(filename)
	if err != nil {
		return err
	}
	if ph.ContentClient == nil {
		return packageFileDownloadServerError(c, "configuration", nil)
	}
	return streamPackageFile(c, selected.Filename, selected.Size, func(ctx context.Context) (*lightwell_content_client.FileResponse, error) {
		return ph.ContentClient.OpenMavenPackageFile(ctx, inventory.domain, inventory.repository.PublishedDistBasePath, selected.RelativePath, selected.Size)
	})
}
