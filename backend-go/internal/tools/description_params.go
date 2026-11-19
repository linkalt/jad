package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

const descriptionTokenOpen = "{{"

var (
	descriptionSpaceRuns   = regexp.MustCompile(` {2,}`)
	descriptionSpaceBefore = regexp.MustCompile(` ([.;,)])`)
)

// ApplyDescriptionParams returns def with every {{key}} token of its description and of the
// description of each schema property replaced by params[key]. It is the second phase of a
// catalog build: the definition file was already checked against the Go schema with its tokens in
// place, and a value that depends on the session (a limit, an optional note) is put in only here.
//
// Only a string that held a token is touched: the empty value of an optional note leaves doubled
// spaces and a space before punctuation, which are cleaned up per line. Validation keywords of the
// schema are never changed, and a definition without a token comes back unchanged, byte for byte.
// A token no params entry names is an error naming the tool, so a template never reaches a model.
func ApplyDescriptionParams(def Definition, params map[string]string) (Definition, error) {
	inSchema := bytes.Contains(def.InputSchema, []byte(descriptionTokenOpen))
	if !inSchema && !strings.Contains(def.Description, descriptionTokenOpen) {
		return def, nil
	}
	replacer := descriptionReplacer(params)
	def.Description = substituteDescription(replacer, def.Description)
	if inSchema {
		schema, err := substituteSchema(replacer, def.InputSchema)
		if err != nil {
			return Definition{}, fmt.Errorf("%s: description parameters: %w", definitionLabel(def), err)
		}
		def.InputSchema = schema
	}
	if token, found := unresolvedToken(def.Description); found {
		return Definition{}, fmt.Errorf("%s: description has no value for parameter %s", definitionLabel(def), token)
	}
	if token, found := unresolvedToken(string(def.InputSchema)); found {
		return Definition{}, fmt.Errorf("%s: input schema has no value for parameter %s", definitionLabel(def), token)
	}
	return def, nil
}

func definitionLabel(def Definition) string {
	if def.ID != "" {
		return def.ID
	}
	return def.Name
}

func descriptionReplacer(params map[string]string) *strings.Replacer {
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	pairs := make([]string, 0, 2*len(keys))
	for _, key := range keys {
		pairs = append(pairs, "{{"+key+"}}", params[key])
	}
	return strings.NewReplacer(pairs...)
}

// substituteDescription replaces the tokens of text and cleans up the spaces they leave. Text
// with no token is returned as it is.
func substituteDescription(replacer *strings.Replacer, text string) string {
	if !strings.Contains(text, descriptionTokenOpen) {
		return text
	}
	lines := strings.Split(replacer.Replace(text), "\n")
	for index, line := range lines {
		line = descriptionSpaceRuns.ReplaceAllString(line, " ")
		line = descriptionSpaceBefore.ReplaceAllString(line, "$1")
		lines[index] = strings.Trim(line, " ")
	}
	return strings.Join(lines, "\n")
}

func substituteSchema(replacer *strings.Replacer, schema json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(schema))
	// UseNumber keeps an integer bound such as minimum 0 an integer when the schema is written back.
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("decode input schema: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("decode input schema: trailing data")
	}
	walkSchemaDescriptions(replacer, document)
	encoded, err := MarshalJSON(document)
	if err != nil {
		return nil, fmt.Errorf("encode input schema: %w", err)
	}
	return encoded, nil
}

// walkSchemaDescriptions substitutes the description of a schema and of the subschemas under its
// properties, items, allOf, anyOf and oneOf. No other keyword is read or changed.
func walkSchemaDescriptions(replacer *strings.Replacer, node any) {
	schema, ok := node.(map[string]any)
	if !ok {
		return
	}
	if text, isText := schema["description"].(string); isText {
		schema["description"] = substituteDescription(replacer, text)
	}
	if properties, isMap := schema["properties"].(map[string]any); isMap {
		for _, property := range properties {
			walkSchemaDescriptions(replacer, property)
		}
	}
	walkSchemaDescriptions(replacer, schema["items"])
	if items, isList := schema["items"].([]any); isList {
		for _, item := range items {
			walkSchemaDescriptions(replacer, item)
		}
	}
	for _, keyword := range []string{"allOf", "anyOf", "oneOf"} {
		if branches, isList := schema[keyword].([]any); isList {
			for _, branch := range branches {
				walkSchemaDescriptions(replacer, branch)
			}
		}
	}
}

// unresolvedToken reports the first {{...}} token left in text.
func unresolvedToken(text string) (string, bool) {
	start := strings.Index(text, descriptionTokenOpen)
	if start < 0 {
		return "", false
	}
	if end := strings.Index(text[start:], "}}"); end >= 0 {
		return text[start : start+end+2], true
	}
	return descriptionTokenOpen, true
}
