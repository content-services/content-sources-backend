package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	ce "github.com/content-services/content-sources-backend/pkg/errors"
	zest "github.com/content-services/zest/release/v2026"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPythonFilesInventorySelection(t *testing.T) {
	files := append(pythonFilesTestInventory(), zest.PythonPythonPackageContentResponse{
		Filename: zest.PtrString("future+%2B.binary"), Packagetype: zest.PtrString("future_type"),
		PulpHref: zest.PtrString("/internal/content/future"), Artifact: zest.PtrString("/internal/artifact/future"),
		Size: zest.PtrInt64(0), Sha256: zest.PtrString(strings.Repeat("ab", 32)),
	})
	for _, tc := range []struct {
		filename string
		index    int
	}{
		{filename: "A.whl", index: 0},
		{filename: "c.whl", index: 2},
		{filename: "future+%2B.binary", index: 3},
		{filename: "a.whl", index: -1},
		{filename: "missing.whl", index: -1},
		{filename: "future++.binary", index: -1},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			// Listing options cannot limit, reorder, or reject a download lookup.
			f := newPythonFilesHandlerTest(t, "limit=1&offset=999&sort_by=size")
			f.expectRepository()
			f.expectInventory(files, nil)
			coordinates, err := pythonFilesCoordinatesFromPath(f.c)
			require.NoError(t, err)
			inventory, err := f.handler.lookupPythonPackageFiles(f.c, coordinates)
			require.NoError(t, err)
			assert.Equal(t, f.repo, inventory.repository)
			assert.Equal(t, filesTestDomain, inventory.domain)
			assert.Equal(t, files, inventory.files)
			selected, err := inventory.selectFile(tc.filename)
			if tc.index < 0 {
				assert.Equal(t, ce.NewErrorResponse(http.StatusNotFound, "File not found", "No file was found for the requested filename."), err)
				assert.Equal(t, zest.PythonPythonPackageContentResponse{}, selected)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, files[tc.index], selected, "retain internal identity, type, and nullable metadata")
		})
	}
}

func TestPythonFilesInventoryFailureReturnsNoSelectableFiles(t *testing.T) {
	f := newPythonFilesHandlerTest(t, "")
	f.expectRepository()
	f.expectInventory(pythonFilesTestInventory(), context.DeadlineExceeded)
	coordinates, err := pythonFilesCoordinatesFromPath(f.c)
	require.NoError(t, err)
	inventory, err := f.handler.lookupPythonPackageFiles(f.c, coordinates)
	assert.Nil(t, inventory, "a partial inventory must never be available for filename selection")
	var lookupErr *pythonFilesLookupError
	require.ErrorAs(t, err, &lookupErr)
	assert.ErrorIs(t, lookupErr, context.DeadlineExceeded)
}

func TestPythonPackageFilesValidationPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, uuid, packageName, version, title, detail string
	}{
		{name: "UUID before coordinates and sort", uuid: "bad", packageName: "_bad", title: "Bad Request", detail: "Invalid repository UUID"},
		{name: "name before sort", uuid: filesTestUUID, packageName: "_bad", version: filesTestVersion, title: "Bad Request", detail: "A valid Python package name and exact version are required"},
		{name: "version before sort", uuid: filesTestUUID, packageName: "fixture", title: "Bad Request", detail: "A valid Python package name and exact version are required"},
		{name: "sort before repository", uuid: filesTestUUID, packageName: "fixture", version: filesTestVersion, title: "Invalid sort_by", detail: "Use filename, filename:asc, or filename:desc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPythonFilesHandlerTest(t, "sort_by=size")
			f.c.SetParamValues(tc.uuid, tc.packageName, tc.version)
			err := f.handler.ListPythonPackageFiles(f.c)
			assert.Equal(t, ce.NewErrorResponse(http.StatusBadRequest, tc.title, tc.detail), err)
		})
	}
}
