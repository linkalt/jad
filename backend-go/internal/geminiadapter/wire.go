package geminiadapter

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// isAbsent reports whether a field is missing or null, which the Responses API treats alike.
func isAbsent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || string(trimmed) == "null"
}

// isJSONValue reports whether raw is exactly the JSON literal want (a bool or a string).
func isJSONValue(raw json.RawMessage, want string) bool {
	return string(bytes.TrimSpace(raw)) == want
}

func boolJSON(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// safeParam is the parameter path of a caller-named field: parent.name, or name alone for
// a top-level field. A name that is long or not made of plain characters is left out, so an
// error never repeats arbitrary request text.
func safeParam(parent, name string) string {
	if len(name) > 64 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" || name == "" {
		return parent
	}
	if parent == "" {
		return name
	}
	return parent + "." + name
}

// marshalJSON encodes value as JSON without HTML escaping, so strings, schemas and other
// raw values reach the API as written.
func marshalJSON(value any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// compactJSON removes insignificant whitespace from raw JSON and changes nothing else:
// no escaping, no number rewriting.
func compactJSON(raw []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// setIfPresent sets fields[name] when value is not nil.
func setIfPresent(fields map[string][]byte, name string, value []byte) {
	if value != nil {
		fields[name] = value
	}
}

// encodeObject writes a JSON object from encoded values, keys sorted, so the output does
// not depend on map order. Values must be valid JSON already.
func encodeObject(fields map[string][]byte) []byte {
	size := 2
	for name, value := range fields {
		size += len(name) + len(value) + 4
	}
	out := make([]byte, 0, size)
	out = append(out, '{')
	for index, name := range slices.Sorted(maps.Keys(fields)) {
		if index > 0 {
			out = append(out, ',')
		}
		key, _ := marshalJSON(name)
		out = append(out, key...)
		out = append(out, ':')
		out = append(out, fields[name]...)
	}
	return append(out, '}')
}
