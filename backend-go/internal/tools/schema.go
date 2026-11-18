// Package tools contains reusable native-tool contracts and validation helpers.
package tools

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const schemaLocation = "memory://native-tool/schema.json"

// SchemaValidator compiles a JSON Schema once and validates JSON instances
// without modifying them. Schemas without an explicit $schema use Draft-07.
type SchemaValidator struct {
	compiled              *jsonschema.Schema
	document              any
	propOrder             map[string][]string
	omittedArgumentValues map[string]struct{}
}

// A failed validation reports at most this many issues and cuts every line to
// this many bytes, so malformed arguments cannot be amplified into a large tool
// result that is persisted and re-sent on every round.
const (
	maxReportedValidationIssues   = 20
	maxReportedValidationTextSize = 200
)

// CompileSchema validates and compiles a schema. External references are
// rejected; callers should provide self-contained tool schemas rather than
// allowing a schema to load arbitrary filesystem or network resources.
func CompileSchema(raw []byte) (*SchemaValidator, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("JSON Schema is required")
	}
	schema, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode JSON Schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft7)
	compiler.UseLoader(rejectExternalSchemaLoader{})
	if err := compiler.AddResource(schemaLocation, schema); err != nil {
		return nil, fmt.Errorf("add JSON Schema resource: %w", err)
	}
	compiled, err := compiler.Compile(schemaLocation)
	if err != nil {
		return nil, fmt.Errorf("compile JSON Schema: %w", err)
	}
	return &SchemaValidator{compiled: compiled, document: schema, propOrder: collectSchemaPropertyOrder(raw)}, nil
}

// WithOmittedArgumentValues returns a shallow copy of v that omits reported Got
// values and library fallback prose at the root and under any named top-level
// property. It reuses the compiled schema and metadata without mutating v.
func (v *SchemaValidator) WithOmittedArgumentValues(properties ...string) *SchemaValidator {
	if v == nil {
		return nil
	}
	copied := *v
	if len(v.omittedArgumentValues) == 0 && len(properties) == 0 {
		copied.omittedArgumentValues = nil
		return &copied
	}
	omitted := make(map[string]struct{}, len(v.omittedArgumentValues)+len(properties))
	for prop := range v.omittedArgumentValues {
		omitted[prop] = struct{}{}
	}
	for _, prop := range properties {
		if prop != "" {
			omitted[prop] = struct{}{}
		}
	}
	if len(omitted) > 0 {
		copied.omittedArgumentValues = omitted
	} else {
		copied.omittedArgumentValues = nil
	}
	return &copied
}

// Validate reports an empty issue slice for valid instances. Invalid JSON is an
// input-decoding error, distinct from a schema validation failure.
func (v *SchemaValidator) Validate(raw []byte) ([]ArgumentIssue, error) {
	return v.validateArguments(raw, raw)
}

type rejectExternalSchemaLoader struct{}

func (rejectExternalSchemaLoader) Load(location string) (any, error) {
	return nil, fmt.Errorf("external JSON Schema reference %q is not allowed", location)
}

func lookupJSONPointer(root any, pointer string) (any, bool) {
	if pointer == "" {
		return root, true
	}
	if !strings.HasPrefix(pointer, "/") {
		return nil, false
	}
	current := root
	for _, encoded := range strings.Split(pointer[1:], "/") {
		token := decodeJSONPointerToken(encoded)
		switch value := current.(type) {
		case map[string]any:
			var exists bool
			current, exists = value[token]
			if !exists {
				return nil, false
			}
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(value) {
				return nil, false
			}
			current = value[index]
		default:
			return nil, false
		}
	}
	return current, true
}

func decodeJSONPointerToken(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
}
