package handler

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

// ListPythonPackageFiles godoc
// @Summary      List Python Package Files
// @ID           listPythonPackageFiles
// @Description  List actual Python distribution files for one exact full release, including its build suffix. Returns metadata; append /{filename} to this route to download a selected file and verify its SHA-256 when available. Security artifacts are not included. Unknown metadata is null. Uses the complete Pulp inventory independently of the package mirror.
// @Tags         packages
// @Param        uuid path string true "Repository UUID"
// @Param        name path string true "Python package name (PEP 503 normalized)"
// @Param        version path string true "Exact full Python version; encode + as %2B"
// @Param        limit query int false "Default 100; zero uses default; positive maximum 200; any negative value is unlimited"
// @Param        offset query int false "Default 0; negative values select from the beginning"
// @Param        sort_by query string false "filename, filename:asc, or filename:desc (default filename:asc)"
// @Accept       json
// @Produce      json
// @Success      200 {object} api.PythonPackageFileCollectionResponse
// @Failure      400 {object} ce.ErrorResponse
// @Failure      401 {object} ce.ErrorResponse
// @Failure      403 {object} ce.ErrorResponse
// @Failure      404 {object} ce.ErrorResponse
// @Failure      428 {object} ce.ErrorResponse
// @Failure      500 {object} ce.ErrorResponse
// @Router       /repositories/{uuid}/python_packages/{name}/{version}/files [get]
func (ph *PackageHandler) ListPythonPackageFiles(c echo.Context) error {
	coordinates, err := pythonFilesCoordinatesFromPath(c)
	if err != nil {
		return err
	}
	page := ParsePagination(c)
	switch page.SortBy {
	case "", "filename", "filename:asc", "filename:desc":
	default:
		return ce.NewErrorResponse(http.StatusBadRequest, "Invalid sort_by", "Use filename, filename:asc, or filename:desc")
	}

	inventory, err := ph.lookupPythonPackageFiles(c, coordinates)
	if err != nil {
		var lookupErr *pythonFilesLookupError
		if errors.As(err, &lookupErr) {
			return pythonFilesServerError(c, lookupErr.Unwrap())
		}
		return err
	}
	files := inventory.files
	// The adapter has already validated, deduplicated, and sorted every page.
	if page.SortBy == "filename:desc" {
		slices.Reverse(files)
	}
	count := len(files)
	start := max(0, min(page.Offset, count))
	end := count
	if page.Limit > 0 && page.Limit < count-start {
		end = start + page.Limit
	}
	response := api.PythonPackageFileCollectionResponse{Data: make([]api.PythonPackageFileResponse, 0, end-start)}
	for _, file := range files[start:end] {
		response.Data = append(response.Data, pythonPackageFileResponse(file))
	}
	SetCollectionResponseMetadataForPage(&response, c, page, int64(count))
	return c.JSON(http.StatusOK, response)
}

func pythonFilesServerError(c echo.Context, err error) error {
	// Adapter errors intentionally retain internal URLs and upstream bodies.
	log.Ctx(c.Request().Context()).Error().Err(err).Msg("Error listing Python package files")
	return ce.NewErrorResponse(http.StatusInternalServerError, "Error listing package files", "Unable to retrieve package files.")
}

func pythonPackageFileResponse(file zest.PythonPythonPackageContentResponse) api.PythonPackageFileResponse {
	packagetype := file.GetPackagetype()
	if packagetype == "" {
		switch {
		case strings.HasSuffix(file.GetFilename(), ".whl"):
			packagetype = "bdist_wheel"
		case strings.HasSuffix(file.GetFilename(), ".tar.gz"):
			packagetype = "sdist"
		}
	}
	item := api.PythonPackageFileResponse{
		Filename: file.GetFilename(), Category: "unknown", Size: file.Size, Sha256: file.Sha256,
	}
	if packagetype != "" {
		item.Packagetype = &packagetype
	}
	if packagetype == "bdist_wheel" || packagetype == "sdist" {
		item.Category = "package"
	}
	return item
}
