package handler

import (
	"errors"
	"net/http"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/content-services/content-sources-backend/pkg/lightwell/coords"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

type npmFilesCoordinates struct {
	repoUUID, scope, name, version string
}

type npmFilesInventory struct {
	repository api.RepositoryResponse
	domain     string
	files      []pulp_client.NpmPackageFile
}

type npmFilesLookupError struct {
	stage string
	cause error
}

func (err *npmFilesLookupError) Error() string { return err.cause.Error() }
func (err *npmFilesLookupError) Unwrap() error { return err.cause }

func npmFilesCoordinatesFromPath(c echo.Context) (npmFilesCoordinates, error) {
	var result npmFilesCoordinates
	values := []*string{&result.repoUUID, &result.scope, &result.name, &result.version}
	for i, key := range []string{"uuid", "scope", "name", "version"} {
		value, err := packageFilesPathParam(c, key)
		if err != nil {
			return result, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid Npm release coordinates")
		}
		*values[i] = value
	}
	if _, err := uuid.Parse(result.repoUUID); err != nil {
		return result, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid repository UUID")
	}
	if _, ok := coords.NpmPackageName(result.scope, result.name); !ok || !validPackageDownloadFilename(result.version) {
		return result, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid npm release coordinates")
	}
	return result, nil
}

// Authorize before any Pulp access and use the visible repository owner's domain.
// The exact inventory, rather than the asynchronous package mirror, establishes
// release existence and the set of files eligible for download.
func (ph *PackageHandler) lookupNpmPackageFiles(c echo.Context, coordinates npmFilesCoordinates) (*npmFilesInventory, error) {
	repo, err := ph.fetchLightwellRepo(c, coordinates.repoUUID)
	if err != nil {
		var daoErr *ce.DaoError
		if errors.As(err, &daoErr) && daoErr.NotFound {
			return nil, ce.NewErrorResponse(http.StatusNotFound, "Repository not found", "Repository not found")
		}
		return nil, &npmFilesLookupError{stage: "repository", cause: err}
	}
	if repo.Origin != config.OriginLightwell {
		return nil, ce.NewErrorResponse(http.StatusNotFound, "Repository not found", "Repository not found")
	}
	if repo.ContentType != config.ContentTypeNpm {
		return nil, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Repository is not an npm repository")
	}
	if repo.OrgID == "" || repo.PublishedDistBasePath == "" {
		return nil, &npmFilesLookupError{stage: "mapping", cause: errors.New("missing npm repository owner or distribution mapping")}
	}
	ctx := c.Request().Context()
	domain, err := ph.DaoRegistry.Domain.Fetch(ctx, repo.OrgID)
	if err != nil {
		return nil, &npmFilesLookupError{stage: "domain", cause: err}
	}
	if domain == "" {
		return nil, &npmFilesLookupError{stage: "mapping", cause: errors.New("missing npm repository domain mapping")}
	}
	files, err := ph.PulpClient.WithDomain(domain).ListNpmPackageFiles(ctx, repo.PublishedDistBasePath, coordinates.scope, coordinates.name, coordinates.version)
	if err != nil {
		return nil, &npmFilesLookupError{stage: "inventory", cause: err}
	}
	if len(files) == 0 {
		return nil, ce.NewErrorResponse(http.StatusNotFound, "Package release not found", "No files were found for the requested package release.")
	}
	return &npmFilesInventory{repository: repo, domain: domain, files: files}, nil
}

func (inventory *npmFilesInventory) selectFile(filename string) (pulp_client.NpmPackageFile, error) {
	for _, file := range inventory.files {
		if file.Filename == filename {
			return file, nil
		}
	}
	return pulp_client.NpmPackageFile{}, ce.NewErrorResponse(http.StatusNotFound, "File not found", "No file was found for the requested filename.")
}
