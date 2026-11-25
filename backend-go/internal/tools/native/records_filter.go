package native

import (
	"strconv"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// recordsValuePatterns is a prepared filter for the records list tool. It is a filterExpr (see
// filter_expr.go): array elements combine with OR, "&" separates AND terms inside an element
// and a leading "!" negates a term. A term holds for a record when its pattern matches at
// least one candidate of the record's JSON data, anywhere in the record (a negated term holds
// when no candidate matches), so different terms may be settled by different candidates. The
// candidates are every object member name and every scalar: string text, number text and the
// literals true, false and null; objects and arrays are walked, never matched as a whole. A
// pattern without * or ? is a substring test; with them it must match the whole candidate
// (* any run of runes, ? exactly one rune). Matching is case-insensitive and applies alike to
// member names and values.
type recordsValuePatterns struct {
	expr filterExpr
}

// newRecordsValuePatterns validates raw against the configured filter limits and
// prepares it once for many records. Each element is one expression (never split on
// spaces). A blank element or an element with a syntax error is an error, so an
// empty array is the only way to ask for no restriction. Limits are applied to the raw
// input: MaxFilterFields to the element count and MaxQueryBytes to the total bytes.
func newRecordsValuePatterns(raw []string, policy sessionfs.NativeRecordsSettings) (recordsValuePatterns, error) {
	if int64(len(raw)) > policy.MaxFilterFields {
		return recordsValuePatterns{}, &RecordsStoreError{Message: "records filter exceeds configured limits (filter patterns)"}
	}
	var total int64
	for _, item := range raw {
		total += int64(len(item))
		if total > policy.MaxQueryBytes {
			return recordsValuePatterns{}, &RecordsStoreError{Message: "records filter exceeds configured limits (filter bytes)"}
		}
		if strings.TrimSpace(item) == "" {
			return recordsValuePatterns{}, &RecordsStoreError{Message: "records filter patterns must not be blank"}
		}
	}
	expr, err := compileFilterExpr(raw)
	if err != nil {
		return recordsValuePatterns{}, &RecordsStoreError{Message: "records filter is invalid: " + err.Error()}
	}
	return recordsValuePatterns{expr: expr}, nil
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

// matches reports whether value satisfies the filter. No patterns match without traversing
// value; the traversal is one pass and ends as soon as an element without negated terms has
// all its terms matched.
func (p recordsValuePatterns) matches(value *recordsJSONValue) bool {
	if p.expr.Empty() {
		return true
	}
	state := p.expr.newMatchState()
	// offer submits one candidate to every term that has not matched yet.
	offer := func(candidate string) bool {
		return state.observe(strings.ToLower(candidate))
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
	visit(value)
	return state.matched()
}
