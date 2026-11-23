// Package extrabody merges a model file's extra_body into an adapter's upstream request
// body. Objects merge key by key, recursively; extra_body wins on every conflict; a null
// in extra_body removes the key. Values stay raw JSON, so numbers keep their literal text.
package extrabody

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// MergeValue overlays over onto base (base may be empty: the adapter set nothing).
// keep is false when over is null: the caller removes the key. An object over merges into
// an object base key by key; against a non-object base it replaces it, and the nulls
// inside it are still dropped. Scalars and arrays replace; null elements inside an array
// are data and stay. Neither argument is modified.
func MergeValue(base, over json.RawMessage) (merged json.RawMessage, keep bool, err error) {
	over = bytes.TrimSpace(over)
	if len(over) == 0 || !json.Valid(over) {
		return nil, false, errors.New("not valid JSON")
	}
	if string(over) == "null" {
		return nil, false, nil
	}
	if over[0] != '{' {
		compacted, err := compact(over)
		return compacted, true, err
	}
	var overObject map[string]json.RawMessage
	if err := json.Unmarshal(over, &overObject); err != nil {
		return nil, false, err
	}
	var baseObject map[string]json.RawMessage
	if base = bytes.TrimSpace(base); len(base) > 0 && base[0] == '{' {
		if err := json.Unmarshal(base, &baseObject); err != nil {
			return nil, false, fmt.Errorf("base: %w", err)
		}
	}
	fields, err := MergeMap(baseObject, overObject)
	if err != nil {
		return nil, false, err
	}
	encoded, err := EncodeObject(fields)
	return encoded, true, err
}

// MergeMap overlays extra onto base with MergeValue per key, in sorted key order so an
// error is deterministic. The result is a new map; base and extra are not modified.
func MergeMap(base, extra map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	merged := make(map[string]json.RawMessage, len(base)+len(extra))
	for name, value := range base {
		merged[name] = value
	}
	names := make([]string, 0, len(extra))
	for name := range extra {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value, keep, err := MergeValue(merged[name], extra[name])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if keep {
			merged[name] = value
		} else {
			delete(merged, name)
		}
	}
	return merged, nil
}

// MergeJSON overlays extra onto the JSON object baseJSON and returns the new object.
func MergeJSON(baseJSON []byte, extra map[string]json.RawMessage) ([]byte, error) {
	var base map[string]json.RawMessage
	if err := json.Unmarshal(baseJSON, &base); err != nil {
		return nil, err
	}
	merged, err := MergeMap(base, extra)
	if err != nil {
		return nil, err
	}
	return EncodeObject(merged)
}

// EncodeObject writes fields as one compact JSON object with sorted keys. Values are
// written as they are (numbers keep their text) and <, > and & are not escaped.
func EncodeObject(fields map[string]json.RawMessage) ([]byte, error) {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	var out bytes.Buffer
	out.WriteByte('{')
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	for index, name := range names {
		if index > 0 {
			out.WriteByte(',')
		}
		if err := encoder.Encode(name); err != nil {
			return nil, err
		}
		out.Truncate(out.Len() - 1) // Encode appends a newline
		out.WriteByte(':')
		value, err := compact(fields[name])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

func compact(value []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, value); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
