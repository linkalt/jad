package tools

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// Argument normalizers shared by the tools' NormalizeArguments hooks (I1/I9). Each helper edits
// a map the caller already owns: clone the model's arguments with CloneArguments first, so the
// map the hooks and the log see is never changed behind them. A value a helper cannot read is
// left as it is, so the schema validator reports it with the true issue.

const maxSafeInteger = 9_007_199_254_740_991

var enumSeparatorRuns = regexp.MustCompile(`[ _-]+`)

// CloneArguments returns a shallow copy of args, a non-nil empty map for nil.
func CloneArguments(args map[string]any) map[string]any {
	cloned := make(map[string]any, len(args))
	for key, value := range args {
		cloned[key] = value
	}
	return cloned
}

// NormalizeAliasKey folds each alias into canonical, in the order given. An alias is moved when
// canonical is absent, and dropped when canonical holds an equal value. A differing pair stays
// as it is: the canonical key keeps its value and the catalog ignores the alias as an unknown
// property, so the alias never wins silently.
func NormalizeAliasKey(args map[string]any, canonical string, aliases ...string) {
	for _, alias := range aliases {
		value, has := args[alias]
		if !has {
			continue
		}
		existing, hasCanonical := args[canonical]
		switch {
		case !hasCanonical:
			args[canonical] = value
			delete(args, alias)
		case aliasValuesEqual(existing, value):
			delete(args, alias)
		}
	}
}

func aliasValuesEqual(a, b any) bool {
	if ai, ok := parseNormalizedInt(a); ok {
		if bi, ok := parseNormalizedInt(b); ok {
			return ai == bi
		}
	}
	if as, ok := a.(string); ok {
		if bs, ok := b.(string); ok {
			return strings.EqualFold(strings.TrimSpace(as), strings.TrimSpace(bs))
		}
	}
	return reflect.DeepEqual(a, b)
}

// NormalizeEnum trims and lower-cases the string at key. A non-empty separator also collapses
// each run of spaces, underscores and hyphens to it ("Type-Definition" with "_" is
// "type_definition"). A value that is not a string is left for the schema.
func NormalizeEnum(args map[string]any, key, separator string) {
	text, ok := args[key].(string)
	if !ok {
		return
	}
	text = strings.ToLower(strings.TrimSpace(text))
	if separator != "" {
		text = enumSeparatorRuns.ReplaceAllString(text, separator)
	}
	args[key] = text
}

// NormalizeInt rewrites an integer given as a number or a decimal string to a json.Number,
// without clamping, so a value below a hard bound (line, column) still fails the schema.
func NormalizeInt(args map[string]any, key string) {
	if value, ok := normalizedIntAt(args, key); ok {
		args[key] = json.Number(strconv.FormatInt(value, 10))
	}
}

// NormalizeIntMin is NormalizeInt that raises a value below minVal to minVal, for the soft
// bounds (wait_ms >= 0, limit >= 1).
func NormalizeIntMin(args map[string]any, key string, minVal int64) {
	value, ok := normalizedIntAt(args, key)
	if !ok {
		return
	}
	args[key] = json.Number(strconv.FormatInt(max(value, minVal), 10))
}

func normalizedIntAt(args map[string]any, key string) (int64, bool) {
	raw, exists := args[key]
	if !exists {
		return 0, false
	}
	return parseNormalizedInt(raw)
}

// parseNormalizedInt reads a safe integer from a number or a base-10 string. A fraction, an
// unsafe magnitude, an empty or non-numeric string and any other type are not integers.
func parseNormalizedInt(value any) (int64, bool) {
	if integer, ok := SafeInteger(value); ok {
		return integer, true
	}
	text, ok := value.(string)
	if !ok {
		return 0, false
	}
	integer, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil || integer > maxSafeInteger || integer < -maxSafeInteger {
		return 0, false
	}
	return integer, true
}

// NormalizeScalarToArray wraps a scalar (string or number) at key in a one-element array.
// Arrays, null, objects and booleans are left for the schema.
func NormalizeScalarToArray(args map[string]any, key string) {
	raw, exists := args[key]
	if !exists {
		return
	}
	switch raw.(type) {
	case string, json.Number, int, int64, float64:
		args[key] = []any{raw}
	}
}
