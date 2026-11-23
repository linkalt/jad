package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// maxUnknownStripPasses bounds the validate-and-delete loop of stripUnknownProperties. One pass
// finds every violation a schema reports, so more than one only happens for a nested rule that
// a deletion uncovers.
const maxUnknownStripPasses = 4

// maxIgnoredKeysReported bounds the unknown keys a successful result names in its ignored head
// key, so a call stuffed with junk keys cannot grow the result.
const maxIgnoredKeysReported = 10

// maxIgnoredKeyBytes cuts one stripped path, which names a key the caller chose.
const maxIgnoredKeyBytes = 64

// unknownProperty is one property an additionalProperties rule rejected: the instance location
// of its object (JSON Schema location tokens) and its name.
type unknownProperty struct {
	location []string
	name     string
}

func (p unknownProperty) id() string {
	var b strings.Builder
	for _, token := range p.location {
		b.WriteString(strings.NewReplacer("~", "~0", "/", "~1").Replace(token))
		b.WriteByte('/')
	}
	b.WriteString(strings.NewReplacer("~", "~0", "/", "~1").Replace(p.name))
	return b.String()
}

// stripUnknownProperties deletes from object, in place, every property the schema's
// additionalProperties rules reject, and returns where they were (for example "extra",
// "a.extra", "items[0].extra"). Other violations stay for validateArguments to report. An
// object the schema already accepts is validated once and left alone.
//
// It deletes only when the rejection is certain: a property rejected under anyOf or oneOf goes
// only when every branch rejects it, so a key that a branch that was not chosen would have
// allowed is never removed, and a not or if condition is never entered. Schemas that spread
// one object's properties over several allOf branches that each close it with
// additionalProperties false reject every key; such a schema is not supported by this.
func (v *SchemaValidator) stripUnknownProperties(object map[string]any) ([]string, error) {
	if v == nil || v.compiled == nil {
		return nil, errors.New("JSON Schema validator is not initialized")
	}
	var stripped []string
	for range maxUnknownStripPasses {
		raw, err := json.Marshal(object)
		if err != nil {
			return stripped, fmt.Errorf("encode arguments: %w", err)
		}
		instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return stripped, fmt.Errorf("decode JSON instance: %w", err)
		}
		err = v.compiled.Validate(instance)
		if err == nil {
			break
		}
		var validationErr *jsonschema.ValidationError
		if !errors.As(err, &validationErr) {
			return stripped, fmt.Errorf("validate JSON instance: %w", err)
		}
		found := make(map[string]unknownProperty)
		collectUnknownProperties(validationErr, found)
		if len(found) == 0 {
			break
		}
		ids := make([]string, 0, len(found))
		for id := range found {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		removed := 0
		for _, id := range ids {
			property := found[id]
			// The paths are read before the deletion, from the object as it was validated.
			path := formatPathSegments(appendPathSegment(instancePathSegments(object, property.location), pathSegment{key: property.name}))
			if deleteObjectProperty(object, property) {
				stripped = append(stripped, path)
				removed++
			}
		}
		if removed == 0 {
			break
		}
	}
	return stripped, nil
}

// collectUnknownProperties adds to found every property that a rejection in the error tree
// makes certainly unknown.
func collectUnknownProperties(err *jsonschema.ValidationError, found map[string]unknownProperty) {
	if err == nil {
		return
	}
	switch typed := err.ErrorKind.(type) {
	case *kind.AdditionalProperties:
		for _, name := range typed.Properties {
			property := unknownProperty{location: err.InstanceLocation, name: name}
			found[property.id()] = property
		}
		return
	case *kind.Not:
		return
	case *kind.AnyOf, *kind.OneOf:
		var common map[string]unknownProperty
		for index, cause := range err.Causes {
			branch := make(map[string]unknownProperty)
			collectUnknownProperties(cause, branch)
			if index == 0 {
				common = branch
				continue
			}
			for id := range common {
				if _, ok := branch[id]; !ok {
					delete(common, id)
				}
			}
		}
		for id, property := range common {
			found[id] = property
		}
		return
	}
	for _, cause := range err.Causes {
		collectUnknownProperties(cause, found)
	}
}

// deleteObjectProperty removes property from the object at its location in root, and reports
// whether it was there.
func deleteObjectProperty(root map[string]any, property unknownProperty) bool {
	var current any = root
	for _, token := range property.location {
		switch node := current.(type) {
		case map[string]any:
			current = node[token]
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(node) {
				return false
			}
			current = node[index]
		default:
			return false
		}
	}
	object, ok := current.(map[string]any)
	if !ok {
		return false
	}
	if _, has := object[property.name]; !has {
		return false
	}
	delete(object, property.name)
	return true
}

// hasUnknownPropertyIssue reports whether any issue is an unknown property.
func hasUnknownPropertyIssue(issues []ArgumentIssue) bool {
	for _, issue := range issues {
		if issue.unknownProperty != "" {
			return true
		}
	}
	return false
}

// mergeIgnoredKeys joins the keys the catalog stripped with those the tool names as having no
// effect, without repeats, and cuts each stripped path to maxIgnoredKeyBytes and the list to
// maxIgnoredKeysReported entries.
func mergeIgnoredKeys(stripped, ignored []string) []string {
	if len(stripped) == 0 {
		return ignored
	}
	merged := make([]string, 0, len(stripped)+len(ignored))
	seen := make(map[string]struct{}, len(stripped)+len(ignored))
	for _, list := range [][]string{stripped, ignored} {
		for _, key := range list {
			if len(key) > maxIgnoredKeyBytes {
				key = cutWithEllipsis(key, maxIgnoredKeyBytes)
			}
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, key)
		}
	}
	if extra := len(merged) - maxIgnoredKeysReported; extra > 0 {
		merged = append(merged[:maxIgnoredKeysReported], fmt.Sprintf("+%d more", extra))
	}
	return merged
}

// stripUnknownRecovered runs stripUnknownProperties inside the panic boundary of the catalog.
func stripUnknownRecovered(validator *SchemaValidator, object map[string]any) (stripped []string, err error) {
	defer recoverToolPanic(&err)
	return validator.stripUnknownProperties(object)
}
