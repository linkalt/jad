package native

import (
	"strconv"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// recordsValuePatterns is a prepared list of patterns for the records list tool. A record
// matches when every pattern matches at least one candidate of the record's JSON data
// (different patterns may match different candidates, anywhere in the record). The
// candidates are every object member name and every scalar: string text, number text
// and the literals true, false and null; objects and arrays are walked, never matched
// as a whole. A pattern without * or ? is a substring test; with them it must match
// the whole candidate (* any run of runes, ? exactly one rune). Matching is
// case-insensitive and applies alike to member names and values.
type recordsValuePatterns struct {
	filters []toolSmithFilter
}

// newRecordsValuePatterns validates raw against the configured filter limits and
// prepares it once for many records. Each element is one pattern (never split on
// spaces); elements are trimmed and lower-cased. A blank element is an error, so an
// empty array is the only way to ask for no restriction. Limits are applied to the raw
// input: MaxFilterFields to the element count and MaxQueryBytes to the total bytes.
func newRecordsValuePatterns(raw []string, policy sessionfs.NativeRecordsSettings) (recordsValuePatterns, error) {
	if int64(len(raw)) > policy.MaxFilterFields {
		return recordsValuePatterns{}, &RecordsStoreError{Message: "records filter exceeds configured limits (filter patterns)"}
	}
	var total int64
	filters := make([]toolSmithFilter, 0, len(raw))
	for _, item := range raw {
		total += int64(len(item))
		if total > policy.MaxQueryBytes {
			return recordsValuePatterns{}, &RecordsStoreError{Message: "records filter exceeds configured limits (filter bytes)"}
		}
		text := strings.ToLower(strings.TrimSpace(item))
		if text == "" {
			return recordsValuePatterns{}, &RecordsStoreError{Message: "records filter patterns must not be blank"}
		}
		filters = append(filters, newToolSmithFilter(text))
	}
	return recordsValuePatterns{filters: filters}, nil
}

// parseRecordsFilterPatterns converts a decoded tool argument into a string list: it
// must be an array whose elements are all strings.
func parseRecordsFilterPatterns(value any) ([]string, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, &RecordsStoreError{Message: "filter must be an array of strings"}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, &RecordsStoreError{Message: "filter must be an array of strings"}
		}
		out = append(out, text)
	}
	return out, nil
}

// matches reports whether value satisfies every pattern. No patterns match without
// traversing value; the traversal is one pass and ends as soon as every pattern has matched.
func (p recordsValuePatterns) matches(value *recordsJSONValue) bool {
	if len(p.filters) == 0 {
		return true
	}
	matched := make([]bool, len(p.filters))
	remaining := len(p.filters)
	// offer submits one candidate to every pattern that has not matched yet.
	offer := func(candidate string) bool {
		text := strings.ToLower(candidate)
		for i, filter := range p.filters {
			if !matched[i] && filter.matches(text) {
				matched[i] = true
				remaining--
			}
		}
		return remaining == 0
	}
	var visit func(*recordsJSONValue) bool
	visit = func(node *recordsJSONValue) bool {
		switch node.kind {
		case recordsString, recordsNumber:
			return offer(node.text)
		case recordsBool:
			return offer(strconv.FormatBool(node.bool))
		case recordsNull:
			return offer("null")
		case recordsArray:
			for _, entry := range node.array {
				if visit(entry) {
					return true
				}
			}
		case recordsObject:
			for _, pair := range node.object {
				if offer(pair.key) || visit(pair.value) {
					return true
				}
			}
		}
		return false
	}
	return visit(value)
}
