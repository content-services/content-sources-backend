package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBinaryDownloadErrorContentTypes(t *testing.T) {
	for _, optIn := range []bool{false, true} {
		t.Run(map[bool]string{false: "existing operation", true: "opted-in download"}[optIn], func(t *testing.T) {
			var doc openapi2.T
			require.NoError(t, json.Unmarshal([]byte(`{
				"swagger": "2.0",
				"info": {"title": "test", "version": "1"},
				"paths": {"/download": {"get": {
					"produces": ["application/octet-stream"],
					"responses": {
						"200": {"description": "File", "schema": {"type": "file"}, "headers": {"Content-Length": {"type": "integer"}}},
						"302": {"description": "Other status", "schema": {"type": "string"}},
						"400": {"description": "Bad request", "schema": {"$ref": "#/definitions/Error"}},
						"404": {"description": "Absent", "schema": {"$ref": "#/definitions/Error"}},
						"428": {"description": "Terms required", "schema": {"$ref": "#/definitions/Error"}},
						"500": {"description": "Failed", "schema": {"$ref": "#/definitions/Error"}}
					}
				}}},
				"definitions": {"Error": {"type": "object", "properties": {"message": {"type": "string"}}}}
			}`), &doc))
			if optIn {
				doc.Paths["/download"].Get.Extensions = map[string]interface{}{"x-error-content-type": "application/json"}
			}
			converted, err := openapi2conv.ToV3(&doc)
			require.NoError(t, err)
			setErrorContentTypes(converted)
			require.NoError(t, converted.Validate(context.Background()))
			operation := converted.Paths.Value("/download").Get
			assert.NotContains(t, operation.Extensions, "x-error-content-type")
			success := operation.Responses.Status(200).Value
			require.Len(t, success.Content, 1)
			require.Contains(t, success.Content, "application/octet-stream")
			assert.Equal(t, "binary", success.Content["application/octet-stream"].Schema.Value.Format)
			assert.Contains(t, success.Headers, "Content-Length")
			assert.Contains(t, operation.Responses.Status(302).Value.Content, "application/octet-stream")
			for _, status := range []int{400, 404, 428, 500} {
				contentType := "application/octet-stream"
				if optIn {
					contentType = "application/json"
				}
				response := operation.Responses.Status(status).Value
				require.Len(t, response.Content, 1)
				require.Contains(t, response.Content, contentType)
				assert.Equal(t, "#/components/schemas/Error", response.Content[contentType].Schema.Ref)
			}
		})
	}
}
