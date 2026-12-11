package lightwell

import (
	"github.com/content-services/content-sources-backend/pkg/api"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/labstack/echo/v4"
)

// Used by swag for OpenAPI generation.
var _ api.MavenPackageFileCollectionResponse
var _ ce.ErrorResponse

// listMavenPackageFiles godoc
// @Summary      List Maven Package Files
// @ID           listLightwellMavenPackageFiles
// @Description  List discovered Maven artifact files (including JARs, POMs, and classifiers) for one exact full release. No upstream-version grouping or latest-build fallback. Unknown metadata is null. Maven repository metadata and separately stored security artifacts are not included. Append /{filename} to download a selected file.
// @Tags         lightwell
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
func (h *LightwellPackageHandler) listMavenPackageFiles(c echo.Context) error {
	return h.PackageHandler.ListMavenPackageFiles(c)
}

// downloadMavenPackageFile godoc
// @Summary      Download a Maven Package File
// @ID           downloadLightwellMavenPackageFile
// @Description  Stream one exact, case-sensitive filename selected from the complete authorized Maven artifact inventory for an exact full release. Encode each path segment once. Listing pagination does not constrain selection. Returns the full 200 representation; range/resume and conditional downloads are not supported. Interrupted streams abort without appending JSON. Check transfer completion and verify the listing SHA-256 when available. Inventory and content are separate requests against a mutable distribution.
// @Tags         lightwell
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
func (h *LightwellPackageHandler) downloadMavenPackageFile(c echo.Context) error {
	return h.PackageHandler.DownloadMavenPackageFile(c)
}
