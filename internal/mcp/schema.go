package mcp

import (
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
)

// inputSchemaFor builds a JSON Schema for T that allows additional properties so
// LLM-hallucinated optional fields (e.g. max_depth) do not fail tool validation.
func inputSchemaFor[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("mcp input schema: %v", err))
	}
	// Empty schema accepts any JSON value for additional properties.
	schema.AdditionalProperties = &jsonschema.Schema{}
	return schema
}
