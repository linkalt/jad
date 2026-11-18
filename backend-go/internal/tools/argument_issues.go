package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

const (
	maxArgumentIssueGotBytes          = 60
	omittedArgumentGot                = "<omitted>"
	maxArgumentIssueRequiredWantBytes = 120
	maxArgumentIssueLineBytes         = maxReportedValidationTextSize
	maxArgumentIssues                 = maxReportedValidationIssues
	maxAllowedPropertyNamesHint       = 12
)

const (
	issueSpecificityCombinator  = 1
	issueSpecificityFallback    = 2
	issueSpecificityRestriction = 3
	issueSpecificityLeaf        = 4
)

// ArgumentIssue is one thing wrong with a call's arguments, in the agent's terms.
type ArgumentIssue struct {
	Path string // where, in argument syntax: "ids[0]", "items[2].start"; "" for the arguments object
	Got  string // the sent value, JSON, cut to 60 bytes; "" when nothing was sent (missing)
	Want string // what would pass, derived from the schema: "integer >= 1", "one of: read, update, ..."
	Hint string // optional: a RejectedProperties hint, a closest name, or the property's description

	message         string
	unknownProperty string
	missing         bool
	segments        []pathSegment
	specificity     int
	allowed         []string
	oneOf           []any
}

type pathSegment struct {
	key     string
	index   int
	isIndex bool
}

// DescribeArgumentIssues renders bounded single-line issue descriptions using the
// standard tool-report caps (up to 20 lines plus an omitted count, 200 bytes per line).
func DescribeArgumentIssues(issues []ArgumentIssue) []string {
	return DescribeBoundedArgumentIssues(issues, maxArgumentIssues, maxArgumentIssueLineBytes)
}

// DescribeBoundedArgumentIssues renders at most maxIssues single-line issue
// descriptions cut to maxLineBytes, plus a trailing omitted count when truncated.
func DescribeBoundedArgumentIssues(issues []ArgumentIssue, maxIssues, maxLineBytes int) []string {
	if len(issues) == 0 {
		return []string{}
	}
	if maxIssues < 0 {
		maxIssues = 0
	}
	kept := issues
	omitted := 0
	if len(kept) > maxIssues {
		kept = kept[:maxIssues]
		omitted = len(issues) - maxIssues
	}
	lines := make([]string, 0, len(kept)+1)
	for _, issue := range kept {
		line := formatArgumentIssue(issue)
		if maxLineBytes > 0 {
			line = cutWithEllipsis(line, maxLineBytes)
		}
		lines = append(lines, line)
	}
	if omitted > 0 {
		line := fmt.Sprintf("%d more issues omitted", omitted)
		if maxLineBytes > 0 {
			line = cutWithEllipsis(line, maxLineBytes)
		}
		lines = append(lines, line)
	}
	return lines
}

func formatArgumentIssue(issue ArgumentIssue) string {
	var body string
	switch {
	case issue.message != "":
		body = issue.message
	case issue.missing || (issue.Got == "" && issue.Want != ""):
		body = "missing; want " + issue.Want
	case issue.Got != "" && issue.Want != "":
		body = "got " + issue.Got + "; want " + issue.Want
	case issue.Got != "":
		body = "got " + issue.Got
	case issue.Want != "":
		body = "want " + issue.Want
	}
	if issue.Hint != "" {
		if body != "" {
			body += "; " + issue.Hint
		} else {
			body = issue.Hint
		}
	}
	line := body
	if issue.Path != "" {
		if body != "" {
			line = issue.Path + ": " + body
		} else {
			line = issue.Path
		}
	}
	return singleLineText(line)
}

func literalArgumentIssue(path, message string) ArgumentIssue {
	return ArgumentIssue{
		Path:        path,
		message:     singleLineText(message),
		specificity: issueSpecificityLeaf,
	}
}

// ApplyArgumentIssueHints returns a copy of issues with Hint replaced for any
// unknown property present in rejected, without mutating the input slice.
func ApplyArgumentIssueHints(issues []ArgumentIssue, rejected map[string]string) []ArgumentIssue {
	if len(issues) == 0 || len(rejected) == 0 {
		return append([]ArgumentIssue(nil), issues...)
	}
	updated := append([]ArgumentIssue(nil), issues...)
	for index := range updated {
		prop := updated[index].unknownProperty
		if prop == "" {
			continue
		}
		if hint, ok := rejected[prop]; ok && hint != "" {
			updated[index].Hint = hint
			updated[index].allowed = nil
		}
	}
	return updated
}

func (v *SchemaValidator) validateArguments(raw []byte, orderSource []byte) ([]ArgumentIssue, error) {
	if v == nil || v.compiled == nil {
		return nil, errors.New("JSON Schema validator is not initialized")
	}
	if !json.Valid(raw) {
		return nil, errors.New("instance must be valid JSON")
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode JSON instance: %w", err)
	}
	if err := v.compiled.Validate(instance); err != nil {
		var validationErr *jsonschema.ValidationError
		if !errors.As(err, &validationErr) {
			return nil, fmt.Errorf("validate JSON instance: %w", err)
		}
		printer := message.NewPrinter(language.English)
		issues := translateValidationError(validationErr, v.document, v.propOrder, instance, printer, v.omittedArgumentValues)
		issues = deduplicateArgumentIssues(issues)
		source := orderSource
		if len(bytes.TrimSpace(source)) == 0 {
			source = raw
		}
		positions := collectJSONPositions(source)
		sortArgumentIssues(issues, positions)
		return issues, nil
	}
	return []ArgumentIssue{}, nil
}

func translateValidationError(
	validationErr *jsonschema.ValidationError,
	schemaDoc any,
	propOrder map[string][]string,
	instance any,
	printer *message.Printer,
	omitted map[string]struct{},
) []ArgumentIssue {
	if validationErr == nil {
		return nil
	}

	switch typed := validationErr.ErrorKind.(type) {
	case *kind.Schema, *kind.Group, *kind.Reference, *kind.AllOf:
		if len(validationErr.Causes) == 0 {
			return []ArgumentIssue{fallbackArgumentIssue(validationErr, instance, printer, omitted)}
		}
		var issues []ArgumentIssue
		for _, cause := range validationErr.Causes {
			issues = append(issues, translateValidationError(cause, schemaDoc, propOrder, instance, printer, omitted)...)
		}
		return issues

	case *kind.AnyOf:
		return translateUnionError(validationErr, schemaDoc, propOrder, instance, printer, "anyOf", nil, omitted)

	case *kind.OneOf:
		return translateUnionError(validationErr, schemaDoc, propOrder, instance, printer, "oneOf", typed.Subschemas, omitted)

	case *kind.FalseSchema, *kind.Not:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			message:     "not allowed here",
			segments:    segs,
			specificity: issueSpecificityRestriction,
		}}

	case *kind.Required:
		return translateRequiredProperties(validationErr, schemaDoc, propOrder, instance, typed.Missing, "")

	case *kind.Dependency:
		return translateRequiredProperties(validationErr, schemaDoc, propOrder, instance, typed.Missing, fmt.Sprintf("required when %s is present", typed.Prop))

	case *kind.DependentRequired:
		return translateRequiredProperties(validationErr, schemaDoc, propOrder, instance, typed.Missing, fmt.Sprintf("required when %s is present", typed.Prop))

	case *kind.AdditionalProperties:
		baseSegs := instancePathSegments(instance, validationErr.InstanceLocation)
		allowed := schemaPropertyNames(schemaDoc, propOrder, validationErr.SchemaURL)
		issues := make([]ArgumentIssue, 0, len(typed.Properties))
		for _, prop := range typed.Properties {
			segs := appendPathSegment(baseSegs, pathSegment{key: prop})
			hint := ""
			if match, ok := closestName(prop, allowed); ok {
				hint = fmt.Sprintf("did you mean %q?", match)
			} else if len(allowed) > 0 {
				hint = formatAllowedPropertiesHint(allowed)
			}
			var issueAllowed []string
			if len(allowed) > 0 && len(allowed) <= maxAllowedPropertyNamesHint && !shouldOmitArgumentValues(segs, omitted) {
				issueAllowed = append([]string(nil), allowed...)
			}
			issues = append(issues, ArgumentIssue{
				Path:            formatPathSegments(segs),
				Hint:            hint,
				message:         "unknown property",
				unknownProperty: prop,
				segments:        segs,
				specificity:     issueSpecificityLeaf,
				allowed:         issueAllowed,
			})
		}
		return issues

	case *kind.PropertyNames:
		baseSegs := instancePathSegments(instance, validationErr.InstanceLocation)
		segs := appendPathSegment(baseSegs, pathSegment{key: typed.Property})
		want := "valid property name"
		if len(validationErr.Causes) > 0 {
			childIssues := translateValidationError(validationErr.Causes[0], schemaDoc, propOrder, typed.Property, printer, nil)
			if len(childIssues) > 0 && childIssues[0].Want != "" {
				want = childIssues[0].Want
			}
		}
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedLiteralGot(typed.Property, segs, omitted),
			Want:        want,
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.Type:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		wantTypes := schemaDeclaredTypes(schemaDoc, validationErr.SchemaURL, typed.Want)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedGotValue(instance, validationErr.InstanceLocation, segs, omitted),
			Want:        strings.Join(wantTypes, " or "),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.Enum:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		hint := ""
		if gotStr, ok := typed.Got.(string); ok {
			if match, ok := closestName(gotStr, stringCandidates(typed.Want)); ok {
				hint = fmt.Sprintf("did you mean %q?", match)
			}
		}
		var oneOf []any
		if len(typed.Want) > 0 && len(typed.Want) <= maxAllowedPropertyNamesHint && !shouldOmitArgumentValues(segs, omitted) && allJSONScalars(typed.Want) {
			oneOf = append([]any(nil), typed.Want...)
		}
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedLiteralGot(typed.Got, segs, omitted),
			Want:        formatEnumWant(typed.Want),
			Hint:        hint,
			segments:    segs,
			specificity: issueSpecificityLeaf,
			oneOf:       oneOf,
		}}

	case *kind.Const:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		hint := ""
		if gotStr, ok := typed.Got.(string); ok {
			if wantStr, ok := typed.Want.(string); ok {
				if match, ok := closestName(gotStr, []string{wantStr}); ok {
					hint = fmt.Sprintf("did you mean %q?", match)
				}
			}
		}
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedLiteralGot(typed.Got, segs, omitted),
			Want:        formatCompactJSON(typed.Want),
			Hint:        hint,
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.Pattern:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		hint := schemaNodeDescriptionSentence(schemaDoc, validationErr.SchemaURL)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedLiteralGot(typed.Got, segs, omitted),
			Want:        "a string matching " + typed.Want,
			Hint:        hint,
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.MinLength:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedGotValue(instance, validationErr.InstanceLocation, segs, omitted),
			Want:        fmt.Sprintf("at least %d %s", typed.Want, pluralWord(typed.Want, "character", "characters")),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.MaxLength:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedGotValue(instance, validationErr.InstanceLocation, segs, omitted),
			Want:        fmt.Sprintf("at most %d %s", typed.Want, pluralWord(typed.Want, "character", "characters")),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.MinItems:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         fmt.Sprintf("%d %s", typed.Got, pluralWord(typed.Got, "item", "items")),
			Want:        fmt.Sprintf("at least %d", typed.Want),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.MaxItems:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         fmt.Sprintf("%d %s", typed.Got, pluralWord(typed.Got, "item", "items")),
			Want:        fmt.Sprintf("at most %d", typed.Want),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.AdditionalItems:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		val, _ := lookupInstanceValue(instance, validationErr.InstanceLocation)
		arr, _ := val.([]any)
		limit := len(arr) - typed.Count
		if limit < 0 {
			limit = 0
		}
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         fmt.Sprintf("%d %s", len(arr), pluralWord(len(arr), "item", "items")),
			Want:        fmt.Sprintf("at most %d", limit),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.MinProperties:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         fmt.Sprintf("%d %s", typed.Got, pluralWord(typed.Got, "property", "properties")),
			Want:        fmt.Sprintf("at least %d", typed.Want),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.MaxProperties:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         fmt.Sprintf("%d %s", typed.Got, pluralWord(typed.Got, "property", "properties")),
			Want:        fmt.Sprintf("at most %d", typed.Want),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.Minimum:
		return numericComparisonIssue(validationErr, schemaDoc, instance, "minimum", ">=", typed.Want, omitted)

	case *kind.Maximum:
		return numericComparisonIssue(validationErr, schemaDoc, instance, "maximum", "<=", typed.Want, omitted)

	case *kind.ExclusiveMinimum:
		return numericComparisonIssue(validationErr, schemaDoc, instance, "exclusiveMinimum", ">", typed.Want, omitted)

	case *kind.ExclusiveMaximum:
		return numericComparisonIssue(validationErr, schemaDoc, instance, "exclusiveMaximum", "<", typed.Want, omitted)

	case *kind.MultipleOf:
		return numericComparisonIssue(validationErr, schemaDoc, instance, "multipleOf", "multiple of", typed.Want, omitted)

	case *kind.UniqueItems:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		i, j := typed.Duplicates[0], typed.Duplicates[1]
		if i > j {
			i, j = j, i
		}
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedGotValue(instance, validationErr.InstanceLocation, segs, omitted),
			Want:        "unique items",
			Hint:        fmt.Sprintf("items %d and %d are identical", i, j),
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	case *kind.Contains:
		segs := instancePathSegments(instance, validationErr.InstanceLocation)
		want := "at least 1 matching item"
		if node, _ := resolveSchemaNode(schemaDoc, schemaPointerFromURL(validationErr.SchemaURL)); node != nil {
			if m, ok := node.(map[string]any); ok {
				if containsSchema, ok := m["contains"]; ok {
					if summary := summarizeSchemaExpectation(schemaDoc, containsSchema, nil, 0); summary != "" && summary != "value" {
						want = "at least 1 item matching " + summary
					}
				}
			}
		}
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedGotValue(instance, validationErr.InstanceLocation, segs, omitted),
			Want:        want,
			segments:    segs,
			specificity: issueSpecificityLeaf,
		}}

	default:
		return []ArgumentIssue{fallbackArgumentIssue(validationErr, instance, printer, omitted)}
	}
}

func fallbackArgumentIssue(validationErr *jsonschema.ValidationError, instance any, printer *message.Printer, omitted map[string]struct{}) ArgumentIssue {
	segs := instancePathSegments(instance, validationErr.InstanceLocation)
	msg := "does not match the schema"
	if !shouldOmitArgumentValues(segs, omitted) {
		msg = singleLineText(validationErr.ErrorKind.LocalizedString(printer))
	}
	return ArgumentIssue{
		Path:        formatPathSegments(segs),
		message:     msg,
		segments:    segs,
		specificity: issueSpecificityFallback,
	}
}

func numericComparisonIssue(validationErr *jsonschema.ValidationError, schemaDoc any, instance any, keyword, op string, limit *big.Rat, omitted map[string]struct{}) []ArgumentIssue {
	segs := instancePathSegments(instance, validationErr.InstanceLocation)
	return []ArgumentIssue{{
		Path:        formatPathSegments(segs),
		Got:         formatProtectedGotValue(instance, validationErr.InstanceLocation, segs, omitted),
		Want:        formatNumericComparisonWant(schemaDoc, validationErr.SchemaURL, keyword, op, limit),
		segments:    segs,
		specificity: issueSpecificityLeaf,
	}}
}

func translateRequiredProperties(
	validationErr *jsonschema.ValidationError,
	schemaDoc any,
	propOrder map[string][]string,
	instance any,
	missing []string,
	extraHint string,
) []ArgumentIssue {
	baseSegs := instancePathSegments(instance, validationErr.InstanceLocation)
	issues := make([]ArgumentIssue, 0, len(missing))
	for _, prop := range missing {
		segs := appendPathSegment(baseSegs, pathSegment{key: prop})
		want := requiredPropertyWant(schemaDoc, validationErr.SchemaURL, prop)
		issues = append(issues, ArgumentIssue{
			Path:        formatPathSegments(segs),
			Got:         "",
			Want:        want,
			Hint:        extraHint,
			missing:     true,
			segments:    segs,
			specificity: issueSpecificityLeaf,
		})
	}
	return issues
}

func translateUnionError(
	validationErr *jsonschema.ValidationError,
	schemaDoc any,
	propOrder map[string][]string,
	instance any,
	printer *message.Printer,
	keyword string,
	matchedSubschemas []int,
	omitted map[string]struct{},
) []ArgumentIssue {
	segs := instancePathSegments(instance, validationErr.InstanceLocation)
	val, _ := lookupInstanceValue(instance, validationErr.InstanceLocation)
	if len(matchedSubschemas) > 0 {
		return []ArgumentIssue{{
			Path:        formatPathSegments(segs),
			Got:         formatProtectedLiteralGot(val, segs, omitted),
			Want:        "exactly one matching schema",
			Hint:        "matched multiple schemas",
			segments:    segs,
			specificity: issueSpecificityCombinator,
		}}
	}

	ptr := schemaPointerFromURL(validationErr.SchemaURL)
	node, resolvedPtr := resolveSchemaNode(schemaDoc, ptr)
	var branches []any
	if nodeMap, ok := node.(map[string]any); ok {
		branches, _ = nodeMap[keyword].([]any)
	}

	activeRefs := make(map[string]struct{}, 4)
	activeRefs[ptr] = struct{}{}
	activeRefs[resolvedPtr] = struct{}{}

	if len(branches) > 0 && len(validationErr.Causes) == len(branches) {
		var compatible []int
		uncertain := false
		for i, branch := range branches {
			switch branchAcceptsValueType(schemaDoc, branch, val, activeRefs) {
			case branchCompatible:
				compatible = append(compatible, i)
			case branchUnknown:
				uncertain = true
			}
		}
		if !uncertain && len(compatible) == 1 {
			branchIssues := translateValidationError(validationErr.Causes[compatible[0]], schemaDoc, propOrder, instance, printer, omitted)
			if len(branchIssues) > 0 {
				if desc := schemaNodeDescriptionSentence(schemaDoc, validationErr.SchemaURL); desc != "" {
					for i := range branchIssues {
						if branchIssues[i].Hint == "" && len(branchIssues[i].segments) == len(segs) {
							branchIssues[i].Hint = desc
						}
					}
				}
				return branchIssues
			}
		}
	}

	var expectations []string
	seen := make(map[string]struct{}, len(branches))
	for _, branch := range branches {
		exp := summarizeSchemaExpectation(schemaDoc, branch, activeRefs, 0)
		if exp == "" {
			continue
		}
		if _, dup := seen[exp]; dup {
			continue
		}
		seen[exp] = struct{}{}
		expectations = append(expectations, exp)
	}
	want := "a valid value"
	if len(expectations) == 1 {
		want = expectations[0]
	} else if len(expectations) > 1 {
		want = strings.Join(expectations, ", or ")
	}
	return []ArgumentIssue{{
		Path:        formatPathSegments(segs),
		Got:         formatProtectedLiteralGot(val, segs, omitted),
		Want:        want,
		Hint:        schemaNodeDescriptionSentence(schemaDoc, validationErr.SchemaURL),
		segments:    segs,
		specificity: issueSpecificityCombinator,
	}}
}

func requiredPropertyWant(schemaDoc any, schemaURL, propName string) string {
	ptr := schemaPointerFromURL(schemaURL)
	candidates := sameInstanceSchemaPointers(ptr)

	var expectation string
	var description string

	for _, candidatePtr := range candidates {
		node, _ := resolveSchemaNode(schemaDoc, candidatePtr)
		nodeMap, ok := node.(map[string]any)
		if !ok {
			continue
		}
		propsMap, ok := nodeMap["properties"].(map[string]any)
		if !ok {
			continue
		}
		propSchema, exists := propsMap[propName]
		if !exists {
			continue
		}
		resolvedProp, _ := resolveSchemaValue(schemaDoc, propSchema, 0)
		if expectation == "" {
			if exp := summarizeSchemaExpectation(schemaDoc, resolvedProp, nil, 0); exp != "" && exp != "value" {
				expectation = exp
			}
		}
		if description == "" {
			if propMap, ok := resolvedProp.(map[string]any); ok {
				if desc, _ := propMap["description"].(string); desc != "" {
					description = strings.TrimSuffix(firstSentence(desc), ".")
				}
			}
		}
		if expectation != "" && description != "" {
			break
		}
	}

	if expectation == "" {
		expectation = "value"
	}
	if description != "" {
		return cutWithEllipsis(expectation+" ("+description+")", maxArgumentIssueRequiredWantBytes)
	}
	return cutWithEllipsis(expectation, maxArgumentIssueRequiredWantBytes)
}

func sameInstanceSchemaPointers(ptr string) []string {
	var pointers []string
	current := ptr
	for {
		pointers = append(pointers, current)
		parent, ok := enclosingSameInstancePointer(current)
		if !ok {
			break
		}
		current = parent
	}
	return pointers
}

func enclosingSameInstancePointer(ptr string) (string, bool) {
	if ptr == "" || !strings.HasPrefix(ptr, "/") {
		return "", false
	}
	rawSegments := strings.Split(ptr[1:], "/")
	if len(rawSegments) == 0 {
		return "", false
	}
	last := decodeJSONPointerToken(rawSegments[len(rawSegments)-1])
	if len(rawSegments) >= 2 {
		prev := decodeJSONPointerToken(rawSegments[len(rawSegments)-2])
		// Single-segment conditional keywords: .../if, .../then, .../else, .../not
		if (last == "if" || last == "then" || last == "else" || last == "not") && !isSchemaMapKeyContainer(prev) {
			return joinPointerTokens(rawSegments[:len(rawSegments)-1]), true
		}
		// Two-segment combinator/dependent keywords: .../allOf/0, .../anyOf/1, .../oneOf/0, .../dependentSchemas/k, .../dependencies/k
		if prev == "allOf" || prev == "anyOf" || prev == "oneOf" {
			if _, err := strconv.Atoi(last); err == nil {
				return joinPointerTokens(rawSegments[:len(rawSegments)-2]), true
			}
		}
		if prev == "dependentSchemas" || prev == "dependencies" {
			if len(rawSegments) == 2 || !isSchemaMapKeyContainer(decodeJSONPointerToken(rawSegments[len(rawSegments)-3])) {
				return joinPointerTokens(rawSegments[:len(rawSegments)-2]), true
			}
		}
	} else {
		if last == "if" || last == "then" || last == "else" || last == "not" {
			return "", true
		}
	}
	return "", false
}

func isSchemaMapKeyContainer(keyword string) bool {
	switch keyword {
	case "properties", "patternProperties", "definitions", "$defs", "dependentSchemas", "dependencies":
		return true
	default:
		return false
	}
}

func joinPointerTokens(rawSegments []string) string {
	if len(rawSegments) == 0 {
		return ""
	}
	return "/" + strings.Join(rawSegments, "/")
}

func schemaPointerFromURL(schemaURL string) string {
	hash := strings.IndexByte(schemaURL, '#')
	if hash < 0 {
		return ""
	}
	frag := schemaURL[hash+1:]
	if frag == "" {
		return ""
	}
	if strings.Contains(frag, "%") {
		if unescaped, err := url.PathUnescape(frag); err == nil {
			frag = unescaped
		}
	}
	return frag
}

func resolveSchemaNode(schemaDoc any, pointer string) (any, string) {
	node, ok := lookupJSONPointer(schemaDoc, pointer)
	if !ok {
		return nil, pointer
	}
	return resolveSchemaValueWithPointer(schemaDoc, node, pointer, 0)
}

func resolveSchemaValue(schemaDoc any, node any, depth int) (any, bool) {
	resolved, _ := resolveSchemaValueWithPointer(schemaDoc, node, "", depth)
	return resolved, resolved != nil
}

func resolveSchemaValueWithPointer(schemaDoc any, node any, pointer string, depth int) (any, string) {
	current := node
	currentPtr := pointer
	visited := make(map[string]struct{}, 4)
	for depth < 16 {
		m, ok := current.(map[string]any)
		if !ok {
			break
		}
		ref, hasRef := m["$ref"].(string)
		if !hasRef || !strings.HasPrefix(ref, "#") {
			break
		}
		refPtr := schemaPointerFromURL(ref)
		if _, seen := visited[refPtr]; seen {
			break
		}
		visited[refPtr] = struct{}{}
		target, ok := lookupJSONPointer(schemaDoc, refPtr)
		if !ok {
			break
		}
		current = target
		currentPtr = refPtr
		depth++
	}
	return current, currentPtr
}

func schemaDeclaredTypes(schemaDoc any, schemaURL string, fallback []string) []string {
	node, _ := resolveSchemaNode(schemaDoc, schemaPointerFromURL(schemaURL))
	if m, ok := node.(map[string]any); ok {
		if declared, ok := m["type"].([]any); ok {
			ordered := make([]string, 0, len(declared))
			for _, item := range declared {
				s, ok := item.(string)
				if !ok {
					ordered = nil
					break
				}
				ordered = append(ordered, s)
			}
			if len(ordered) > 0 {
				return ordered
			}
		} else if single, ok := m["type"].(string); ok && single != "" {
			return []string{single}
		}
	}
	return append([]string(nil), fallback...)
}

func schemaNodeDescriptionSentence(schemaDoc any, schemaURL string) string {
	ptr := schemaPointerFromURL(schemaURL)
	if rawNode, ok := lookupJSONPointer(schemaDoc, ptr); ok {
		if m, ok := rawNode.(map[string]any); ok {
			if desc, _ := m["description"].(string); desc != "" {
				return firstSentence(desc)
			}
		}
	}
	node, _ := resolveSchemaNode(schemaDoc, ptr)
	if m, ok := node.(map[string]any); ok {
		if desc, _ := m["description"].(string); desc != "" {
			return firstSentence(desc)
		}
	}
	return ""
}

func schemaPropertyNames(schemaDoc any, propOrder map[string][]string, schemaURL string) []string {
	ptr := schemaPointerFromURL(schemaURL)
	_, resolvedPtr := resolveSchemaNode(schemaDoc, ptr)
	if names := propOrder[resolvedPtr]; len(names) > 0 {
		return append([]string(nil), names...)
	}
	node, _ := resolveSchemaNode(schemaDoc, ptr)
	m, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	props, ok := m["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func summarizeSchemaExpectation(schemaDoc any, schema any, activeRefs map[string]struct{}, depth int) string {
	if depth > 6 {
		return "value"
	}
	if b, ok := schema.(bool); ok {
		if b {
			return "any value"
		}
		return "nothing"
	}
	m, ok := schema.(map[string]any)
	if !ok {
		return "value"
	}
	if ref, hasRef := m["$ref"].(string); hasRef {
		if !strings.HasPrefix(ref, "#") {
			return "value"
		}
		refPtr := schemaPointerFromURL(ref)
		if _, seen := activeRefs[refPtr]; seen {
			return "value"
		}
		target, found := lookupJSONPointer(schemaDoc, refPtr)
		if !found {
			return "value"
		}
		nextRefs := activeRefs
		if nextRefs == nil {
			nextRefs = make(map[string]struct{}, 4)
		}
		nextRefs[refPtr] = struct{}{}
		defer delete(nextRefs, refPtr)
		return summarizeSchemaExpectation(schemaDoc, target, nextRefs, depth+1)
	}

	if constVal, hasConst := m["const"]; hasConst {
		return formatCompactJSON(constVal)
	}
	if enumSlice, ok := m["enum"].([]any); ok && len(enumSlice) > 0 {
		return formatEnumWant(enumSlice)
	}
	for _, comb := range []string{"anyOf", "oneOf"} {
		if subs, ok := m[comb].([]any); ok && len(subs) > 0 {
			var parts []string
			seenParts := make(map[string]struct{}, len(subs))
			for _, sub := range subs {
				part := summarizeSchemaExpectation(schemaDoc, sub, activeRefs, depth+1)
				if part == "" {
					continue
				}
				if _, dup := seenParts[part]; dup {
					continue
				}
				seenParts[part] = struct{}{}
				parts = append(parts, part)
			}
			if len(parts) > 0 {
				return strings.Join(parts, ", or ")
			}
		}
	}

	var typePart string
	switch t := m["type"].(type) {
	case string:
		typePart = t
	case []any:
		var types []string
		for _, item := range t {
			if s, ok := item.(string); ok {
				types = append(types, s)
			}
		}
		typePart = strings.Join(types, " or ")
	}

	if pattern, ok := m["pattern"].(string); ok && pattern != "" {
		if typePart == "" || typePart == "string" {
			return "a string matching " + pattern
		}
		return typePart + " matching " + pattern
	}

	var qualifiers []string
	qualifiers = appendNumericBoundQualifiers(qualifiers, m["minimum"], m["exclusiveMinimum"], ">=", ">")
	qualifiers = appendNumericBoundQualifiers(qualifiers, m["maximum"], m["exclusiveMaximum"], "<=", "<")
	if minLen, ok := schemaInt(m["minLength"]); ok && minLen > 0 {
		qualifiers = append(qualifiers, fmt.Sprintf("length >= %d", minLen))
	}
	if maxLen, ok := schemaInt(m["maxLength"]); ok {
		qualifiers = append(qualifiers, fmt.Sprintf("length <= %d", maxLen))
	}
	if minItems, ok := schemaInt(m["minItems"]); ok && minItems > 0 {
		qualifiers = append(qualifiers, fmt.Sprintf("at least %d %s", minItems, pluralWord(minItems, "item", "items")))
	}
	if maxItems, ok := schemaInt(m["maxItems"]); ok {
		qualifiers = append(qualifiers, fmt.Sprintf("at most %d %s", maxItems, pluralWord(maxItems, "item", "items")))
	}
	if req, ok := m["required"].([]any); ok && len(req) > 0 {
		var reqNames []string
		for _, item := range req {
			if s, ok := item.(string); ok {
				reqNames = append(reqNames, s)
			}
		}
		if len(reqNames) > 0 {
			prefix := "object"
			if typePart != "" {
				prefix = typePart
			}
			return prefix + " with " + strings.Join(reqNames, ", ")
		}
	}

	if typePart != "" {
		if len(qualifiers) > 0 {
			return typePart + " " + strings.Join(qualifiers, ", ")
		}
		return typePart
	}
	if len(qualifiers) > 0 {
		return strings.Join(qualifiers, ", ")
	}
	switch {
	case hasAnyKey(m, "properties", "required", "minProperties", "maxProperties", "additionalProperties", "propertyNames", "dependencies", "dependentRequired", "dependentSchemas"):
		return "object"
	case hasAnyKey(m, "items", "prefixItems", "additionalItems", "minItems", "maxItems", "uniqueItems", "contains"):
		return "array"
	case hasAnyKey(m, "minLength", "maxLength", "pattern"):
		return "string"
	case hasAnyKey(m, "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf"):
		return "number"
	}
	return "value"
}

type branchCompatibility uint8

const (
	branchIncompatible branchCompatibility = iota
	branchCompatible
	branchUnknown
)

const (
	maxCompatTraversalDepth = 32
	maxCompatTraversalSteps = 256
)

type compatTraversal struct {
	schemaDoc  any
	activeRefs map[string]struct{}
	steps      int
}

func branchAcceptsValueType(schemaDoc any, branch any, val any, seedRefs map[string]struct{}) branchCompatibility {
	activeRefs := make(map[string]struct{}, len(seedRefs)+4)
	for ptr := range seedRefs {
		activeRefs[ptr] = struct{}{}
	}
	traversal := compatTraversal{
		schemaDoc:  schemaDoc,
		activeRefs: activeRefs,
	}
	return traversal.check(branch, val, 0)
}

func (t *compatTraversal) check(branch any, val any, depth int) branchCompatibility {
	t.steps++
	if depth >= maxCompatTraversalDepth || t.steps > maxCompatTraversalSteps {
		return branchUnknown
	}
	if b, ok := branch.(bool); ok {
		if b {
			return branchCompatible
		}
		return branchIncompatible
	}
	m, ok := branch.(map[string]any)
	if !ok {
		return branchCompatible
	}
	if ref, hasRef := m["$ref"].(string); hasRef {
		if !strings.HasPrefix(ref, "#") {
			return branchUnknown
		}
		refPtr := schemaPointerFromURL(ref)
		if _, seen := t.activeRefs[refPtr]; seen {
			return branchUnknown
		}
		target, found := lookupJSONPointer(t.schemaDoc, refPtr)
		if !found {
			return branchUnknown
		}
		t.activeRefs[refPtr] = struct{}{}
		compat := t.check(target, val, depth+1)
		delete(t.activeRefs, refPtr)
		return compat
	}

	if rawType, hasType := m["type"]; hasType {
		switch tp := rawType.(type) {
		case string:
			if !valueMatchesJSONType(val, tp) {
				return branchIncompatible
			}
		case []any:
			matched := false
			for _, item := range tp {
				if s, ok := item.(string); ok && valueMatchesJSONType(val, s) {
					matched = true
					break
				}
			}
			if !matched {
				return branchIncompatible
			}
		}
		return branchCompatible
	}

	if constVal, hasConst := m["const"]; hasConst {
		if valueHasCompatibleKind(val, constVal) {
			return branchCompatible
		}
		return branchIncompatible
	}
	if enumSlice, ok := m["enum"].([]any); ok && len(enumSlice) > 0 {
		for _, item := range enumSlice {
			if valueHasCompatibleKind(val, item) {
				return branchCompatible
			}
		}
		return branchIncompatible
	}

	hasCombinator := false
	result := branchCompatible
	for _, comb := range []string{"anyOf", "oneOf"} {
		if subs, ok := m[comb].([]any); ok && len(subs) > 0 {
			hasCombinator = true
			combCompat := branchIncompatible
			for _, sub := range subs {
				subCompat := t.check(sub, val, depth+1)
				if subCompat == branchCompatible {
					combCompat = branchCompatible
					break
				}
				if subCompat == branchUnknown {
					combCompat = branchUnknown
				}
			}
			result = combineBranchAnd(result, combCompat)
			if result == branchIncompatible {
				return branchIncompatible
			}
		}
	}
	if subs, ok := m["allOf"].([]any); ok && len(subs) > 0 {
		hasCombinator = true
		allCompat := branchCompatible
		for _, sub := range subs {
			allCompat = combineBranchAnd(allCompat, t.check(sub, val, depth+1))
			if allCompat == branchIncompatible {
				return branchIncompatible
			}
		}
		result = combineBranchAnd(result, allCompat)
	}
	if hasCombinator {
		return result
	}

	if hasAnyKey(m, "properties", "required", "minProperties", "maxProperties", "additionalProperties", "propertyNames", "dependencies", "dependentRequired", "dependentSchemas") {
		if valueMatchesJSONType(val, "object") {
			return branchCompatible
		}
		return branchIncompatible
	}
	if hasAnyKey(m, "items", "prefixItems", "additionalItems", "minItems", "maxItems", "uniqueItems", "contains") {
		if valueMatchesJSONType(val, "array") {
			return branchCompatible
		}
		return branchIncompatible
	}
	if hasAnyKey(m, "minLength", "maxLength", "pattern") {
		if valueMatchesJSONType(val, "string") {
			return branchCompatible
		}
		return branchIncompatible
	}
	if hasAnyKey(m, "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf") {
		if valueMatchesJSONType(val, "number") {
			return branchCompatible
		}
		return branchIncompatible
	}
	return branchCompatible
}

func combineBranchAnd(a, b branchCompatibility) branchCompatibility {
	if a == branchIncompatible || b == branchIncompatible {
		return branchIncompatible
	}
	if a == branchUnknown || b == branchUnknown {
		return branchUnknown
	}
	return branchCompatible
}

func hasAnyKey(m map[string]any, keys ...string) bool {
	for _, key := range keys {
		if _, ok := m[key]; ok {
			return true
		}
	}
	return false
}

func valueMatchesJSONType(val any, wantType string) bool {
	switch wantType {
	case "null":
		return val == nil
	case "boolean":
		_, ok := val.(bool)
		return ok
	case "string":
		_, ok := val.(string)
		return ok
	case "array":
		_, ok := val.([]any)
		return ok
	case "object":
		_, ok := val.(map[string]any)
		return ok
	case "number":
		return isJSONNumeric(val)
	case "integer":
		return isJSONNumeric(val) && isJSONInteger(val)
	default:
		return false
	}
}

func valueHasCompatibleKind(got, target any) bool {
	switch target.(type) {
	case nil:
		return got == nil
	case bool:
		_, ok := got.(bool)
		return ok
	case string:
		_, ok := got.(string)
		return ok
	case []any:
		_, ok := got.([]any)
		return ok
	case map[string]any:
		_, ok := got.(map[string]any)
		return ok
	default:
		if isJSONNumeric(target) {
			return isJSONNumeric(got)
		}
		return false
	}
}

func argumentIssuesFix(issues []ArgumentIssue) any {
	switch len(issues) {
	case 0:
		return nil
	case 1:
		if len(issues[0].allowed) > 0 {
			return map[string]any{"allowed": append([]string(nil), issues[0].allowed...)}
		}
		if len(issues[0].oneOf) > 0 {
			return map[string]any{"one_of": append([]any(nil), issues[0].oneOf...)}
		}
		return nil
	default:
		first := issues[0].allowed
		if len(first) == 0 {
			return nil
		}
		for _, issue := range issues[1:] {
			if !slices.Equal(issue.allowed, first) {
				return nil
			}
		}
		return map[string]any{"allowed": append([]string(nil), first...)}
	}
}

func allJSONScalars(values []any) bool {
	for _, val := range values {
		if !isJSONScalar(val) {
			return false
		}
	}
	return true
}

func isJSONScalar(val any) bool {
	if val == nil {
		return true
	}
	switch val.(type) {
	case string, bool:
		return true
	default:
		return isJSONNumeric(val)
	}
}

func isJSONNumeric(val any) bool {
	switch val.(type) {
	case json.Number, float64, float32, int, int64:
		return true
	default:
		return false
	}
}

func isJSONInteger(val any) bool {
	rat, ok := new(big.Rat).SetString(fmt.Sprint(val))
	return ok && rat.IsInt()
}

func instancePathSegments(instance any, loc []string) []pathSegment {
	if len(loc) == 0 {
		return nil
	}
	segs := make([]pathSegment, 0, len(loc))
	cur := instance
	for _, tok := range loc {
		switch node := cur.(type) {
		case []any:
			idx, err := strconv.Atoi(tok)
			if err == nil && idx >= 0 && idx < len(node) {
				segs = append(segs, pathSegment{index: idx, isIndex: true})
				cur = node[idx]
				continue
			}
			segs = append(segs, pathSegment{key: tok})
			cur = nil
		case map[string]any:
			segs = append(segs, pathSegment{key: tok})
			cur = node[tok]
		default:
			segs = append(segs, pathSegment{key: tok})
			cur = nil
		}
	}
	return segs
}

func appendPathSegment(base []pathSegment, seg pathSegment) []pathSegment {
	out := make([]pathSegment, len(base)+1)
	copy(out, base)
	out[len(base)] = seg
	return out
}

func formatPathSegments(segs []pathSegment) string {
	if len(segs) == 0 {
		return ""
	}
	var b strings.Builder
	for i, seg := range segs {
		if seg.isIndex {
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(seg.index))
			b.WriteByte(']')
			continue
		}
		if isSimpleIdentifier(seg.key) {
			if i > 0 {
				b.WriteByte('.')
			}
			b.WriteString(seg.key)
			continue
		}
		b.WriteByte('[')
		b.WriteString(formatCompactJSONString(seg.key))
		b.WriteByte(']')
	}
	return b.String()
}

func isSimpleIdentifier(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha {
				return false
			}
		} else if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

func segmentsKey(segs []pathSegment) string {
	if len(segs) == 0 {
		return ""
	}
	var b strings.Builder
	for i, seg := range segs {
		if i > 0 {
			b.WriteByte('/')
		}
		if seg.isIndex {
			b.WriteString("I:")
			b.WriteString(strconv.Itoa(seg.index))
		} else {
			b.WriteString("K:")
			b.WriteString(strconv.Itoa(len(seg.key)))
			b.WriteByte(':')
			b.WriteString(seg.key)
		}
	}
	return b.String()
}

func lookupInstanceValue(instance any, loc []string) (any, bool) {
	cur := instance
	for _, tok := range loc {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[tok]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(tok)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func shouldOmitArgumentValues(segs []pathSegment, omitted map[string]struct{}) bool {
	if len(omitted) == 0 {
		return false
	}
	if len(segs) == 0 {
		return true
	}
	if segs[0].isIndex {
		return false
	}
	_, ok := omitted[segs[0].key]
	return ok
}

func formatProtectedGotValue(instance any, loc []string, segs []pathSegment, omitted map[string]struct{}) string {
	if shouldOmitArgumentValues(segs, omitted) {
		return omittedArgumentGot
	}
	val, _ := lookupInstanceValue(instance, loc)
	return formatGotValue(val)
}

func formatProtectedLiteralGot(val any, segs []pathSegment, omitted map[string]struct{}) string {
	if shouldOmitArgumentValues(segs, omitted) {
		return omittedArgumentGot
	}
	return formatGotValue(val)
}

func formatGotValue(val any) string {
	return cutWithEllipsis(singleLineText(formatCompactJSON(val)), maxArgumentIssueGotBytes)
}

func formatCompactJSON(val any) string {
	if val == nil {
		return "null"
	}
	encoded, err := MarshalJSON(val)
	if err != nil {
		return fmt.Sprint(val)
	}
	return string(encoded)
}

func formatCompactJSONString(text string) string {
	encoded, err := MarshalJSON(text)
	if err != nil {
		return strconv.Quote(text)
	}
	return string(encoded)
}

func formatEnumWant(values []any) string {
	if len(values) == 0 {
		return "an allowed value"
	}
	if len(values) == 1 {
		return formatCompactJSON(values[0])
	}
	parts := make([]string, 0, len(values))
	for _, item := range values {
		if s, ok := item.(string); ok && isSimpleEnumToken(s) {
			parts = append(parts, s)
		} else {
			parts = append(parts, formatCompactJSON(item))
		}
	}
	return "one of: " + strings.Join(parts, ", ")
}

func isSimpleEnumToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func stringCandidates(values []any) []string {
	out := make([]string, 0, len(values))
	for _, item := range values {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func formatAllowedPropertiesHint(allowed []string) string {
	if len(allowed) <= maxAllowedPropertyNamesHint {
		return "allowed: " + strings.Join(allowed, ", ")
	}
	return fmt.Sprintf("allowed: %s (+%d more)", strings.Join(allowed[:maxAllowedPropertyNamesHint], ", "), len(allowed)-maxAllowedPropertyNamesHint)
}

func closestName(got string, candidates []string) (string, bool) {
	if got == "" || len(candidates) == 0 {
		return "", false
	}
	lowerGot := strings.ToLower(got)
	gotRunes := []rune(lowerGot)

	best := ""
	bestDist := 0
	bestPrefix := false
	bestLenDiff := 0
	found := false

	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		lowerCand := strings.ToLower(cand)
		candRunes := []rune(lowerCand)
		dist := runeEditDistance(gotRunes, candRunes)
		isPrefix := strings.HasPrefix(lowerCand, lowerGot) || strings.HasPrefix(lowerGot, lowerCand)
		if dist > 2 && !isPrefix {
			continue
		}
		lenDiff := len(candRunes) - len(gotRunes)
		if lenDiff < 0 {
			lenDiff = -lenDiff
		}
		if !found ||
			dist < bestDist ||
			(dist == bestDist && isPrefix && !bestPrefix) ||
			(dist == bestDist && isPrefix == bestPrefix && lenDiff < bestLenDiff) ||
			(dist == bestDist && isPrefix == bestPrefix && lenDiff == bestLenDiff && cand < best) {
			found = true
			best = cand
			bestDist = dist
			bestPrefix = isPrefix
			bestLenDiff = lenDiff
		}
	}
	return best, found
}

func runeEditDistance(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 0
			if a[i-1] != b[j-1] {
				cost = 1
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			best := del
			if ins < best {
				best = ins
			}
			if sub < best {
				best = sub
			}
			curr[j] = best
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func deduplicateArgumentIssues(issues []ArgumentIssue) []ArgumentIssue {
	if len(issues) <= 1 {
		return issues
	}
	indexByPath := make(map[string]int, len(issues))
	deduped := make([]ArgumentIssue, 0, len(issues))
	for _, issue := range issues {
		key := segmentsKey(issue.segments)
		existingIdx, exists := indexByPath[key]
		if !exists {
			indexByPath[key] = len(deduped)
			deduped = append(deduped, issue)
			continue
		}
		if preferArgumentIssue(issue, deduped[existingIdx]) {
			deduped[existingIdx] = issue
		}
	}
	return deduped
}

func preferArgumentIssue(candidate, existing ArgumentIssue) bool {
	if candidate.specificity != existing.specificity {
		return candidate.specificity > existing.specificity
	}
	// Deterministic tie-breaker when specificity is equal.
	cText := formatArgumentIssue(candidate)
	eText := formatArgumentIssue(existing)
	return cText < eText
}

func sortArgumentIssues(issues []ArgumentIssue, positions map[string]int) {
	if len(issues) <= 1 {
		return
	}
	sort.SliceStable(issues, func(i, j int) bool {
		return compareArgumentIssues(issues[i], issues[j], positions) < 0
	})
}

func compareArgumentIssues(a, b ArgumentIssue, positions map[string]int) int {
	minLen := len(a.segments)
	if len(b.segments) < minLen {
		minLen = len(b.segments)
	}
	for depth := 0; depth < minLen; depth++ {
		segA := a.segments[depth]
		segB := b.segments[depth]
		if segA == segB {
			continue
		}
		posA, okA := positions[segmentsKey(a.segments[:depth+1])]
		posB, okB := positions[segmentsKey(b.segments[:depth+1])]
		if okA != okB {
			if okA {
				return -1
			}
			return 1
		}
		if okA && okB && posA != posB {
			if posA < posB {
				return -1
			}
			return 1
		}
		if segA.isIndex != segB.isIndex {
			if segA.isIndex {
				return -1
			}
			return 1
		}
		if segA.isIndex {
			if segA.index < segB.index {
				return -1
			}
			return 1
		}
		if segA.key != segB.key {
			if segA.key < segB.key {
				return -1
			}
			return 1
		}
	}
	if len(a.segments) != len(b.segments) {
		if len(a.segments) < len(b.segments) {
			return -1
		}
		return 1
	}
	aText := formatArgumentIssue(a)
	bText := formatArgumentIssue(b)
	if aText < bText {
		return -1
	}
	if aText > bText {
		return 1
	}
	return 0
}

func collectJSONPositions(raw []byte) map[string]int {
	positions := make(map[string]int)
	if len(bytes.TrimSpace(raw)) == 0 {
		return positions
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	seq := 0
	var walk func(prefix []pathSegment) error
	walk = func(prefix []pathSegment) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		seq++
		positions[segmentsKey(prefix)] = seq
		delim, isDelim := tok.(json.Delim)
		if !isDelim {
			return nil
		}
		switch delim {
		case '{':
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyTok.(string)
				if !ok {
					return errors.New("expected object key string")
				}
				child := appendPathSegment(prefix, pathSegment{key: key})
				if err := walk(child); err != nil {
					return err
				}
			}
			_, err := dec.Token() // '}'
			return err
		case '[':
			index := 0
			for dec.More() {
				child := appendPathSegment(prefix, pathSegment{index: index, isIndex: true})
				if err := walk(child); err != nil {
					return err
				}
				index++
			}
			_, err := dec.Token() // ']'
			return err
		}
		return nil
	}
	_ = walk(nil)
	return positions
}

func collectSchemaPropertyOrder(raw []byte) map[string][]string {
	order := make(map[string][]string)
	if len(bytes.TrimSpace(raw)) == 0 {
		return order
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var walk func(ptr string, parentPtr string, currentKey string) error
	walk = func(ptr string, parentPtr string, currentKey string) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, isDelim := tok.(json.Delim)
		if !isDelim {
			return nil
		}
		switch delim {
		case '{':
			var keys []string
			recordKeys := currentKey == "properties"
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyTok.(string)
				if !ok {
					return errors.New("expected object key string")
				}
				if recordKeys {
					keys = append(keys, key)
				}
				childPtr := ptr + "/" + escapeJSONPointerToken(key)
				if err := walk(childPtr, ptr, key); err != nil {
					return err
				}
			}
			if recordKeys && len(keys) > 0 {
				order[parentPtr] = keys
			}
			_, err := dec.Token() // '}'
			return err
		case '[':
			index := 0
			for dec.More() {
				childPtr := ptr + "/" + strconv.Itoa(index)
				if err := walk(childPtr, ptr, ""); err != nil {
					return err
				}
				index++
			}
			_, err := dec.Token() // ']'
			return err
		}
		return nil
	}
	_ = walk("", "", "")
	return order
}

func escapeJSONPointerToken(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}

func firstSentence(text string) string {
	cleaned := singleLineText(strings.TrimSpace(text))
	if cleaned == "" {
		return ""
	}
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] == '.' {
			if i+1 < len(cleaned) && cleaned[i+1] != ' ' {
				continue
			}
			prefix := strings.ToLower(cleaned[:i])
			if strings.HasSuffix(prefix, "e.g") || strings.HasSuffix(prefix, "i.e") {
				continue
			}
			return strings.TrimSpace(cleaned[:i+1])
		}
	}
	return cleaned
}

func singleLineText(text string) string {
	if text == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch r {
		case '\r':
			if i+1 < len(text) && text[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
			b.WriteByte(' ')
		case '\n', '\t', '\u2028', '\u2029':
			b.WriteByte(' ')
			i += size
		default:
			if r < 0x20 || unicode.IsControl(r) {
				b.WriteByte(' ')
			} else {
				b.WriteString(text[i : i+size])
			}
			i += size
		}
	}
	return b.String()
}

func cutWithEllipsis(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	if maxBytes <= 3 {
		cut, _ := CutText(text, int64(maxBytes))
		return cut
	}
	cut, _ := CutText(text, int64(maxBytes-3))
	return cut + "..."
}

const (
	maxExactNumericBoundBytes  = 80
	maxExactDecimalBoundDigits = 40
	maxExactRatBoundBytes      = 40

	// BitLen upper bounds derived from the byte/digit caps above using
	// ceil(n * 3.322) >= ceil(n * log2(10)) for 10^n:
	// - Integer <= 80 bytes is < 10^80 (BitLen <= 266).
	// - Decimal denominator <= 10^40 (2^40 * 5^40) has BitLen <= 133.
	// - Compact "num/denom" <= 40 bytes has each part <= 38 bytes (< 10^38, BitLen <= 127).
	maxExactNumericBitLen      = (maxExactNumericBoundBytes*3322 + 999) / 1000
	maxExactDecimalDenomBitLen = (maxExactDecimalBoundDigits*3322 + 999) / 1000
	maxExactRatComponentBitLen = ((maxExactRatBoundBytes-2)*3322 + 999) / 1000
)

func formatNumericComparisonWant(schemaDoc any, schemaURL, keyword, op string, limit *big.Rat) string {
	if spelling, ok := lookupSchemaNumericSpelling(schemaDoc, schemaURL, keyword, limit); ok {
		return op + " " + spelling
	}
	if exact, ok := formatExactRat(limit); ok {
		return op + " " + exact
	}
	switch op {
	case ">=", ">":
		return "a larger value"
	case "<=", "<":
		return "a smaller value"
	case "multiple of":
		return "a valid multiple"
	default:
		return "a valid number"
	}
}

func lookupSchemaNumericSpelling(schemaDoc any, schemaURL, keyword string, limit *big.Rat) (string, bool) {
	if schemaDoc == nil || limit == nil || keyword == "" {
		return "", false
	}
	ptr := schemaPointerFromURL(schemaURL)
	current, ok := lookupJSONPointer(schemaDoc, ptr)
	if !ok {
		return "", false
	}
	visited := make(map[string]struct{}, 4)
	for depth := 0; depth < 16; depth++ {
		m, ok := current.(map[string]any)
		if !ok {
			return "", false
		}
		if rawVal, exists := m[keyword]; exists {
			if spelling, matched := exactNumericSpellingIfMatches(rawVal, limit); matched {
				return spelling, true
			}
		}
		switch keyword {
		case "exclusiveMinimum":
			if ex, _ := m["exclusiveMinimum"].(bool); ex {
				if rawVal, exists := m["minimum"]; exists {
					if spelling, matched := exactNumericSpellingIfMatches(rawVal, limit); matched {
						return spelling, true
					}
				}
			}
		case "exclusiveMaximum":
			if ex, _ := m["exclusiveMaximum"].(bool); ex {
				if rawVal, exists := m["maximum"]; exists {
					if spelling, matched := exactNumericSpellingIfMatches(rawVal, limit); matched {
						return spelling, true
					}
				}
			}
		}
		ref, hasRef := m["$ref"].(string)
		if !hasRef || !strings.HasPrefix(ref, "#") {
			return "", false
		}
		refPtr := schemaPointerFromURL(ref)
		if _, seen := visited[refPtr]; seen {
			return "", false
		}
		visited[refPtr] = struct{}{}
		next, ok := lookupJSONPointer(schemaDoc, refPtr)
		if !ok {
			return "", false
		}
		current = next
	}
	return "", false
}

func exactNumericSpellingIfMatches(rawVal any, limit *big.Rat) (string, bool) {
	var spelling string
	switch v := rawVal.(type) {
	case json.Number:
		spelling = v.String()
	case int:
		spelling = strconv.Itoa(v)
	case int64:
		spelling = strconv.FormatInt(v, 10)
	case float64:
		spelling = strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return "", false
	}
	if spelling == "" || len(spelling) > maxExactNumericBoundBytes {
		return "", false
	}
	parsed, ok := new(big.Rat).SetString(spelling)
	if !ok || parsed.Cmp(limit) != 0 {
		return "", false
	}
	return spelling, true
}

func formatExactRat(value *big.Rat) (string, bool) {
	if value == nil {
		return "0", true
	}
	if value.IsInt() {
		if value.Num().BitLen() > maxExactNumericBitLen {
			return "", false
		}
		s := value.Num().String()
		if len(s) > maxExactNumericBoundBytes {
			return "", false
		}
		return s, true
	}

	num := value.Num()
	rawDenom := value.Denom()
	maxDenomBitLen := max(maxExactDecimalDenomBitLen, maxExactRatComponentBitLen)
	maxNumBitLen := max(maxExactNumericBitLen, maxExactRatComponentBitLen)
	if num.BitLen() > maxNumBitLen || rawDenom.BitLen() > maxDenomBitLen {
		return "", false
	}

	if rawDenom.BitLen() <= maxExactDecimalDenomBitLen && num.BitLen() <= maxExactNumericBitLen {
		c2 := int(rawDenom.TrailingZeroBits())
		if c2 <= maxExactDecimalBoundDigits {
			denom := new(big.Int).Rsh(rawDenom, uint(c2))
			c5 := 0
			five := big.NewInt(5)
			q := new(big.Int)
			rem := new(big.Int)
			for c5 <= maxExactDecimalBoundDigits {
				q.QuoRem(denom, five, rem)
				if rem.Sign() != 0 {
					break
				}
				denom.Set(q)
				c5++
			}
			if c5 <= maxExactDecimalBoundDigits && denom.IsUint64() && denom.Uint64() == 1 {
				scale := max(c2, c5)
				scaled := new(big.Int).Abs(num)
				if scale > c2 {
					mul := new(big.Int).Exp(big.NewInt(2), big.NewInt(int64(scale-c2)), nil)
					scaled.Mul(scaled, mul)
				}
				if scale > c5 {
					mul := new(big.Int).Exp(five, big.NewInt(int64(scale-c5)), nil)
					scaled.Mul(scaled, mul)
				}
				digits := scaled.String()
				var out string
				if len(digits) <= scale {
					out = "0." + strings.Repeat("0", scale-len(digits)) + digits
				} else {
					split := len(digits) - scale
					out = digits[:split] + "." + digits[split:]
				}
				out = strings.TrimRight(out, "0")
				out = strings.TrimRight(out, ".")
				if value.Sign() < 0 {
					out = "-" + out
				}
				if len(out) <= maxExactNumericBoundBytes {
					return out, true
				}
			}
		}
	}

	if num.BitLen() <= maxExactRatComponentBitLen && rawDenom.BitLen() <= maxExactRatComponentBitLen {
		ratStr := value.RatString()
		if len(ratStr) <= maxExactRatBoundBytes {
			return ratStr, true
		}
	}
	return "", false
}

func appendNumericBoundQualifiers(qualifiers []string, inclusiveVal, exclusiveVal any, inclusiveOp, exclusiveOp string) []string {
	if exBool, isBool := exclusiveVal.(bool); isBool {
		if numStr, ok := formatSchemaNumber(inclusiveVal); ok {
			if exBool {
				return append(qualifiers, exclusiveOp+" "+numStr)
			}
			return append(qualifiers, inclusiveOp+" "+numStr)
		}
		return qualifiers
	}
	if numStr, ok := formatSchemaNumber(inclusiveVal); ok {
		qualifiers = append(qualifiers, inclusiveOp+" "+numStr)
	}
	if exStr, ok := formatSchemaNumber(exclusiveVal); ok {
		qualifiers = append(qualifiers, exclusiveOp+" "+exStr)
	}
	return qualifiers
}

func formatSchemaNumber(val any) (string, bool) {
	switch v := val.(type) {
	case json.Number:
		s := v.String()
		return s, s != ""
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 32), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	default:
		return "", false
	}
}

func schemaInt(val any) (int, bool) {
	switch v := val.(type) {
	case json.Number:
		n, err := strconv.Atoi(v.String())
		return n, err == nil
	case float64:
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	default:
		return 0, false
	}
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
