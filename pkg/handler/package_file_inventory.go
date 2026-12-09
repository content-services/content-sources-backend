package handler

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/lightwell/coords"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

var pythonFilePackageName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

type pythonFilesCoordinates struct {
	repoUUID string
	name     string
	version  string
}

type pythonFilesInventory struct {
	repository api.RepositoryResponse
	domain     string
	files      []zest.PythonPythonPackageContentResponse
}

// pythonFilesLookupError keeps internal failures separate from public guard
// errors. Each operation must sanitize and log its cause at its own boundary.
type pythonFilesLookupError struct {
	stage string
	cause error
}

func (err *pythonFilesLookupError) Error() string { return err.cause.Error() }
func (err *pythonFilesLookupError) Unwrap() error { return err.cause }

func pythonFilesCoordinatesFromPath(c echo.Context) (pythonFilesCoordinates, error) {
	repoUUID, err := packageFilesPathParam(c, "uuid")
	if err != nil {
		return pythonFilesCoordinates{}, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid repository UUID")
	}
	if _, err := uuid.Parse(repoUUID); err != nil {
		return pythonFilesCoordinates{}, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid repository UUID")
	}
	name, nameErr := packageFilesPathParam(c, "name")
	version, versionErr := packageFilesPathParam(c, "version")
	if nameErr != nil || versionErr != nil || !pythonFilePackageName.MatchString(name) || version == "" {
		return pythonFilesCoordinates{}, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "A valid Python package name and exact version are required")
	}
	return pythonFilesCoordinates{repoUUID: repoUUID, name: coords.NormalizePythonName(name), version: version}, nil
}

// lookupPythonPackageFiles authorizes the repository and loads the complete
// exact-release inventory before making it available for pagination or selection.
// Callers validate coordinates first and handle pythonFilesLookupError privately.
func (ph *PackageHandler) lookupPythonPackageFiles(c echo.Context, coordinates pythonFilesCoordinates) (*pythonFilesInventory, error) {
	repo, err := ph.fetchLightwellRepo(c, coordinates.repoUUID)
	if err != nil {
		var daoErr *ce.DaoError
		if errors.As(err, &daoErr) && daoErr.NotFound {
			return nil, ce.NewErrorResponse(http.StatusNotFound, "Repository not found", "Repository not found")
		}
		return nil, &pythonFilesLookupError{stage: "repository", cause: err}
	}
	if repo.Origin != config.OriginLightwell {
		return nil, ce.NewErrorResponse(http.StatusNotFound, "Repository not found", "Repository not found")
	}
	if repo.ContentType != config.ContentTypePython {
		return nil, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Repository is not a Python repository")
	}
	if repo.OrgID == "" || repo.PublishedDistBasePath == "" {
		return nil, &pythonFilesLookupError{stage: "mapping", cause: errors.New("missing Python repository owner or distribution mapping")}
	}
	ctx := c.Request().Context()
	// The visible repository can belong to a shared or demo org. Read its
	// trusted owner mapping; never create a domain or use the caller's org.
	domain, err := ph.DaoRegistry.Domain.Fetch(ctx, repo.OrgID)
	if err != nil {
		return nil, &pythonFilesLookupError{stage: "domain", cause: err}
	}
	if domain == "" {
		return nil, &pythonFilesLookupError{stage: "mapping", cause: errors.New("missing Python repository domain mapping")}
	}
	files, err := ph.PulpClient.WithDomain(domain).ListPythonPackageFiles(ctx, repo.PublishedDistBasePath, coordinates.name, coordinates.version)
	if err != nil {
		return nil, &pythonFilesLookupError{stage: "inventory", cause: err}
	}
	if len(files) == 0 {
		return nil, ce.NewErrorResponse(http.StatusNotFound, "Package release not found", "No files were found for the requested package release.")
	}
	return &pythonFilesInventory{repository: repo, domain: domain, files: files}, nil
}

// selectFile matches an already validated filename exactly, including its case.
// Internal identities and unfamiliar file types are retained for content lookup.
func (inventory *pythonFilesInventory) selectFile(filename string) (zest.PythonPythonPackageContentResponse, error) {
	for _, file := range inventory.files {
		if file.GetFilename() == filename {
			return file, nil
		}
	}
	return zest.PythonPythonPackageContentResponse{}, ce.NewErrorResponse(http.StatusNotFound, "File not found", "No file was found for the requested filename.")
}

func packageFilesPathParam(c echo.Context, key string) (string, error) {
	value := c.Param(key)
	// Echo routes against RawPath when present, otherwise against the already
	// decoded Path. Only decode in the former case to avoid a second unescape.
	if c.Request().URL.RawPath != "" {
		return url.PathUnescape(value)
	}
	return value, nil
}
