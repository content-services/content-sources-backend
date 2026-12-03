package lightwell

import (
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/labstack/echo/v4"
)

// Used by swag for OpenAPI generation.
var _ ce.ErrorResponse

// downloadPythonPackageFile godoc
// @Summary      Download a Python Package File
// @ID           downloadLightwellPythonPackageFile
// @Description  Stream one exact, case-sensitive filename from the complete authorized Python inventory for an exact full release, including its build suffix; there is no latest-build fallback. Percent-encode each path segment once, including + as %2B. Listing pagination and sorting do not constrain selection. Returns the full 200 representation even when Range or conditional headers are supplied; range/resume and conditional downloads are not supported. Errors before streaming use the JSON error envelope. An interrupted transfer closes the connection or resets the stream without appending JSON; check read errors and verify the completed file against listing's SHA-256 when available. Inventory and content are separate requests against a mutable distribution.
// @Tags         lightwell
// @Security     RhIdentity
// @Param        uuid path string true "Repository configuration UUID"
// @Param        name path string true "Python package name, normalized before lookup"
// @Param        version path string true "Exact full Python version, including any build suffix; encode + as %2B"
// @Param        filename path string true "Exact inventory filename (case-sensitive); encode once as one path segment; separators, controls, . and .. are rejected"
// @Produce      application/octet-stream
// @x-error-content-type "application/json"
// @Success      200 {file} file "Complete file bytes; a 200 status alone does not establish transfer completion"
// @Header       200 {string} Content-Disposition "Attachment with the selected inventory filename, safely quoted or encoded"
// @Header       200 {integer} Content-Length "File size in bytes when known and consistent, including zero; omitted when unknown"
// @Header       200 {string} Cache-Control "private, no-store"
// @Header       200 {string} X-Content-Type-Options "nosniff"
// @Failure      400 {object} ce.ErrorResponse "Invalid coordinates or filename, missing identity, or a non-Python Lightwell repository"
// @Failure      401 {object} ce.ErrorResponse "Access denied by identity or RBAC middleware"
// @Failure      403 {object} ce.ErrorResponse "Forbidden"
// @Failure      404 {object} ce.ErrorResponse "Repository, exact release, or filename unavailable to the caller, or selected content no longer available"
// @Failure      428 {object} ce.ErrorResponse "Lightwell terms acceptance required"
// @Failure      500 {object} ce.ErrorResponse "Sanitized inventory, mapping, configuration, or upstream failure before streaming"
// @Router       /repositories/{uuid}/python_packages/{name}/{version}/files/{filename} [get]
func (h *LightwellPackageHandler) downloadPythonPackageFile(c echo.Context) error {
	return h.PackageHandler.DownloadPythonPackageFile(c)
}
