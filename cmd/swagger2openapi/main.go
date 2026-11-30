package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
)

// Convert a swagger v2 json document to an OpenApi v3 json document
func main() {
	if len(os.Args) != 3 {
		panic("Usage: ./command  input_filename output_filename")
	}
	inputFile := filepath.Clean(os.Args[1])
	outputFile := filepath.Clean(os.Args[2])

	input, err := os.ReadFile(inputFile) //nolint:gosec // G703: CLI tool; path comes from argv
	if err != nil {
		panic(err)
	}

	var doc openapi2.T
	if err = json.Unmarshal(input, &doc); err != nil {
		panic(err)
	}

	v3, err := openapi2conv.ToV3(&doc)
	if err != nil {
		panic(err)
	}
	setErrorContentTypes(v3)

	openapiJson, err := json.MarshalIndent(v3, "", "    ")
	if err != nil {
		panic(err)
	}

	err = os.WriteFile(outputFile, openapiJson, 0644) //nolint:gosec
	if err != nil {
		panic(err)
	}
}

// Swagger's produces applies to every response. Allow operations with binary
// success and JSON errors to opt into a distinct error media type, without
// changing the generated contract of existing operations.
func setErrorContentTypes(doc *openapi3.T) {
	for _, path := range doc.Paths.Map() {
		for _, operation := range path.Operations() {
			contentType, ok := operation.Extensions["x-error-content-type"].(string)
			if !ok || contentType == "" {
				continue
			}
			for status, response := range operation.Responses.Map() {
				code, err := strconv.Atoi(status)
				if err != nil || code < 400 || code > 599 || response.Value == nil {
					continue
				}
				if content := response.Value.Content["application/octet-stream"]; content != nil {
					response.Value.Content = openapi3.Content{contentType: content}
				}
			}
			delete(operation.Extensions, "x-error-content-type")
		}
	}
}
