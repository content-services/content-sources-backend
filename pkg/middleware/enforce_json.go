package middleware

import (
	"mime"
	"net/http"

	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/labstack/echo/v4"
)

const (
	JSONMimeType                   = "application/json"
	FormDataMimeType               = "multipart/form-data"
	URLEncodedMimeType             = "application/x-www-form-urlencoded"
	pythonPackageFileDownloadRoute = "/repositories/:uuid/python_packages/:name/:version/files/:filename"
	npmPackageFileListRoute        = "/repositories/:uuid/javascript_packages/:scope/:name/:version/files"
	npmPackageFileDownloadRoute    = npmPackageFileListRoute + "/:filename"
	mavenPackageFileDownloadRoute  = "/repositories/:uuid/java_packages/:group/:name/:version/files/:filename"
)

// hasNoBody reports whether an incoming server request carries no body.
// HTTP/1.1 uses http.NoBody; HTTP/2 supplies a reader even when HEADERS ends
// the stream, identified by ContentLength == 0. Unknown lengths (-1) are
// treated as having a body.
func hasNoBody(r *http.Request) bool {
	return r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0
}

func enforceJSONContentTypeSkipper(c echo.Context) bool {
	noBody := hasNoBody(c.Request())
	contentType := c.Request().Header.Get("Content-Type")
	if contentType != "" {
		mediatype, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			return false
		}
		return noBody || mediatype == FormDataMimeType || mediatype == URLEncodedMimeType
	}
	return noBody
}

func EnforceJSONContentType(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		if enforceJSONContentTypeSkipper(c) {
			return next(c)
		}
		mediatype, _, err := mime.ParseMediaType(c.Request().Header.Get("Content-Type"))
		if err != nil {
			err = ce.NewErrorResponse(http.StatusUnsupportedMediaType, "Error parsing content type", err.Error())
			c.Error(err)
			return nil
		}
		if mediatype != JSONMimeType {
			err = ce.NewErrorResponse(http.StatusUnsupportedMediaType, "Incorrect content type", "Content-Type must be application/json")
			c.Error(err)
			return nil
		}
		return next(c)
	}
}
