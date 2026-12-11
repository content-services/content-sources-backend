package handler

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/content-services/content-sources-backend/pkg/api"
	"github.com/content-services/content-sources-backend/pkg/clients/pulp_client"
	"github.com/content-services/content-sources-backend/pkg/config"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

var mavenFileCoordinate = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

type mavenFilesCoordinates struct {
	repoUUID, group, name, version string
}

type mavenFilesInventory struct {
	repository api.RepositoryResponse
	domain     string
	files      []pulp_client.MavenPackageFile
}

type mavenFilesLookupError struct {
	stage string
	cause error
}

func (err *mavenFilesLookupError) Error() string { return err.cause.Error() }
func (err *mavenFilesLookupError) Unwrap() error { return err.cause }

func mavenFilesCoordinatesFromPath(c echo.Context) (mavenFilesCoordinates, error) {
	var result mavenFilesCoordinates
	values := []*string{&result.repoUUID, &result.group, &result.name, &result.version}
	for i, key := range []string{"uuid", "group", "name", "version"} {
		value, err := packageFilesPathParam(c, key)
		if err != nil {
			return result, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid Maven release coordinates")
		}
		*values[i] = value
	}
	if _, err := uuid.Parse(result.repoUUID); err != nil {
		return result, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid repository UUID")
	}
	if !mavenFileCoordinate.MatchString(result.group) || !mavenFileCoordinate.MatchString(result.name) ||
		!validPackageDownloadFilename(result.name) || !validPackageDownloadFilename(result.version) {
		return result, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid Maven release coordinates")
	}
	for _, segment := range strings.Split(result.group, ".") {
		if !validPackageDownloadFilename(segment) {
			return result, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Invalid Maven group ID")
		}
	}
	return result, nil
}

// Authorize before any Pulp access and use the visible repository owner's domain.
// The exact inventory, rather than the asynchronous package mirror, establishes
// release existence and the set of files eligible for download.
func (ph *PackageHandler) lookupMavenPackageFiles(c echo.Context, coordinates mavenFilesCoordinates) (*mavenFilesInventory, error) {
	repo, err := ph.fetchLightwellRepo(c, coordinates.repoUUID)
	if err != nil {
		var daoErr *ce.DaoError
		if errors.As(err, &daoErr) && daoErr.NotFound {
			return nil, ce.NewErrorResponse(http.StatusNotFound, "Repository not found", "Repository not found")
		}
		return nil, &mavenFilesLookupError{stage: "repository", cause: err}
	}
	if repo.Origin != config.OriginLightwell {
		return nil, ce.NewErrorResponse(http.StatusNotFound, "Repository not found", "Repository not found")
	}
	if repo.ContentType != config.ContentTypeMaven {
		return nil, ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "Repository is not a Maven repository")
	}
	if repo.OrgID == "" || repo.PublishedDistBasePath == "" {
		return nil, &mavenFilesLookupError{stage: "mapping", cause: errors.New("missing Maven repository owner or distribution mapping")}
	}
	ctx := c.Request().Context()
	domain, err := ph.DaoRegistry.Domain.Fetch(ctx, repo.OrgID)
	if err != nil {
		return nil, &mavenFilesLookupError{stage: "domain", cause: err}
	}
	if domain == "" {
		return nil, &mavenFilesLookupError{stage: "mapping", cause: errors.New("missing Maven repository domain mapping")}
	}
	files, err := ph.PulpClient.WithDomain(domain).ListMavenPackageFiles(ctx, repo.PublishedDistBasePath, coordinates.group, coordinates.name, coordinates.version)
	if err != nil {
		return nil, &mavenFilesLookupError{stage: "inventory", cause: err}
	}
	if len(files) == 0 {
		return nil, ce.NewErrorResponse(http.StatusNotFound, "Package release not found", "No files were found for the requested package release.")
	}
	return &mavenFilesInventory{repository: repo, domain: domain, files: files}, nil
}

func (inventory *mavenFilesInventory) selectFile(filename string) (pulp_client.MavenPackageFile, error) {
	for _, file := range inventory.files {
		if file.Filename == filename {
			return file, nil
		}
	}
	return pulp_client.MavenPackageFile{}, ce.NewErrorResponse(http.StatusNotFound, "File not found", "No file was found for the requested filename.")
}
