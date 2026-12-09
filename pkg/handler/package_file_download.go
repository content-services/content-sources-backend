package handler

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/content-services/content-sources-backend/pkg/clients/lightwell_content_client"
	ce "github.com/content-services/content-sources-backend/pkg/errors"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

// DownloadPythonPackageFile godoc
// @Summary      Download a Python Package File
// @ID           downloadPythonPackageFile
// @Description  Stream one exact, case-sensitive filename from the complete authorized Python inventory for an exact full release, including its build suffix; there is no latest-build fallback. Percent-encode each path segment once, including + as %2B. Listing pagination and sorting do not constrain selection. Returns the full 200 representation even when Range or conditional headers are supplied; range/resume and conditional downloads are not supported. Errors before streaming use the JSON error envelope. An interrupted transfer closes the connection or resets the stream without appending JSON; check read errors and verify the completed file against listing's SHA-256 when available. Inventory and content are separate requests against a mutable distribution.
// @Tags         packages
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
func (ph *PackageHandler) DownloadPythonPackageFile(c echo.Context) error {
	// Streaming skips EnforceConsistentOrgId's response buffering, so retain
	// its caller-org validation here before any repository or content lookup.
	_, orgID := GetAccountIdOrgId(c)
	if orgID == "" {
		return ce.NewErrorResponse(http.StatusBadRequest, "Missing org ID", "Organization ID is required")
	}
	coordinates, err := pythonFilesCoordinatesFromPath(c)
	if err != nil {
		return err
	}
	filename, err := packageFilesPathParam(c, "filename")
	if err != nil || !validPackageDownloadFilename(filename) {
		return ce.NewErrorResponse(http.StatusBadRequest, "Bad Request", "A valid filename is required")
	}
	inventory, err := ph.lookupPythonPackageFiles(c, coordinates)
	if err != nil {
		var lookupErr *pythonFilesLookupError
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
	return streamPackageFile(c, selected.GetFilename(), selected.Size, func(ctx context.Context) (*lightwell_content_client.FileResponse, error) {
		return ph.ContentClient.OpenPythonPackageFile(ctx, inventory.domain, inventory.repository.PublishedDistBasePath, selected)
	})
}

// streamPackageFile applies the same bounded streaming and response semantics
// after an ecosystem-specific, authorized inventory has selected one file.
func streamPackageFile(c echo.Context, filename string, size *int64, open func(context.Context) (*lightwell_content_client.FileResponse, error)) error {
	ctx, cancel := context.WithCancel(c.Request().Context())
	defer cancel()
	file, err := open(ctx)
	if err != nil {
		var contentErr *lightwell_content_client.Error
		if errors.As(err, &contentErr) && contentErr.Kind == lightwell_content_client.NotFoundError {
			logPackageFileDownloadError(c, "open", err, "Package file no longer available")
			return ce.NewErrorResponse(http.StatusNotFound, "File not found", "The selected file is no longer available.")
		}
		return packageFileDownloadServerError(c, "open", err)
	}
	if file == nil || file.Body == nil {
		return packageFileDownloadServerError(c, "metadata", nil)
	}
	defer func() {
		cancel()
		file.Body.Close()
	}()
	length := file.ContentLength
	if length < -1 || (size != nil && (length != *size || length < 0)) {
		return packageFileDownloadServerError(c, "metadata", errPackageFileDownloadLengthMismatch)
	}
	if length == 0 {
		// A zero Content-Length is complete as soon as headers arrive. Confirm
		// EOF before committing so an invalid empty stream can still fail.
		var probe [1]byte
		if n, err := io.ReadFull(file.Body, probe[:]); n != 0 || err != io.EOF {
			if n != 0 || err == nil {
				err = errPackageFileDownloadLengthMismatch
			}
			return packageFileDownloadServerError(c, "empty body", err)
		}
	}
	header := c.Response().Header()
	header.Set(echo.HeaderContentType, "application/octet-stream")
	header.Set(echo.HeaderContentDisposition, mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	header.Set(echo.HeaderCacheControl, "private, no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	if length >= 0 {
		header.Set(echo.HeaderContentLength, strconv.FormatInt(length, 10))
	}
	c.Response().WriteHeader(http.StatusOK)
	if length == 0 {
		return nil
	}
	writer := packageFileDownloadWriter{response: c.Response()}
	// Commit unknown sizes as streaming responses, including small files, rather
	// than allowing net/http to synthesize a Content-Length after buffering.
	if err := writer.flush(); err != nil {
		abortPackageFileDownload(c, err)
	}
	if err := copyPackageFileDownload(writer, file.Body, length); err != nil {
		abortPackageFileDownload(c, err)
	}
	return nil
}

func validPackageDownloadFilename(filename string) bool {
	return filename != "" && filename != "." && filename != ".." && utf8.ValidString(filename) &&
		!strings.ContainsAny(filename, "/\\") && !strings.ContainsFunc(filename, unicode.IsControl)
}

var errPackageFileDownloadLengthMismatch = errors.New("download length mismatch")

// Wrapped inventory/transport/read errors may contain secrets. Log only static
// classifications and the content client's safe kind and HTTP status fields.
func logPackageFileDownloadError(c echo.Context, stage string, err error, message string) {
	event := log.Ctx(c.Request().Context()).Error().Str("stage", stage).
		Str("error_class", packageFileDownloadErrorClass(c.Request().Context(), err))
	var contentErr *lightwell_content_client.Error
	if errors.As(err, &contentErr) {
		event = event.Str("kind", string(contentErr.Kind)).Int("status_code", contentErr.StatusCode)
	}
	event.Msg(message)
}

func packageFileDownloadErrorClass(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, lightwell_content_client.ErrBodyInactivityTimeout):
		return "body_inactivity_timeout"
	case errors.Is(err, lightwell_content_client.ErrDownloadSizeLimit):
		return "size_limit"
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errPackageFileDownloadLengthMismatch) || errors.Is(err, io.ErrUnexpectedEOF):
		return "length_mismatch"
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return "timeout"
	}
	return "other"
}

func packageFileDownloadServerError(c echo.Context, stage string, err error) error {
	logPackageFileDownloadError(c, stage, err, "Error downloading package file")
	return ce.NewErrorResponse(http.StatusInternalServerError, "Error downloading package file", "Unable to download package file.")
}

func abortPackageFileDownload(c echo.Context, err error) {
	logPackageFileDownloadError(c, "stream", err, "Package file transfer interrupted")
	// net/http closes HTTP/1 connections or resets HTTP/2 streams for this
	// sentinel. Returning an error would let a chunked response finish normally.
	panic(http.ErrAbortHandler)
}

type packageFileDownloadWriter struct{ response *echo.Response }

func (w packageFileDownloadWriter) flush() error {
	return http.NewResponseController(w.response.Writer).Flush()
}

func (w packageFileDownloadWriter) Write(data []byte) (int, error) {
	n, err := w.response.Write(data)
	if err == nil {
		err = w.flush()
	}
	return n, err
}

func copyPackageFileDownload(writer io.Writer, body io.Reader, length int64) error {
	buffer := make([]byte, 32*1024)
	if length < 0 {
		// Hide WriterTo so the fixed buffer bounds reads even for alternate
		// injected bodies. Writes/flushes retain downstream backpressure.
		_, err := io.CopyBuffer(writer, struct{ io.Reader }{body}, buffer)
		return err
	}
	n, err := io.CopyBuffer(writer, io.LimitReader(body, length-1), buffer)
	if err != nil {
		return err
	}
	if n != length-1 {
		return io.ErrUnexpectedEOF
	}
	// Keep the last byte until EOF is confirmed. Otherwise an overlong or
	// errored upstream could look complete to a Content-Length-aware client.
	var tail [2]byte
	nTail, err := io.ReadFull(body, tail[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}
	if nTail != 1 || err != io.ErrUnexpectedEOF {
		return errPackageFileDownloadLengthMismatch
	}
	_, err = writer.Write(tail[:1])
	return err
}
