package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// The shipped load_tool definition must match the in-code tool: the same ID, name, description
// and input schema, both with their {{lazy_load_max}} tokens. A change to one without the other
// would give the model a different tool than the one the gate checks. The tool NewLoadToolTool
// builds carries the substituted definition, as the catalog build makes it.
func TestLoadToolShippedDefinitionMatchesTheInCodeTool(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "load_tool.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Tools []tools.Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
		t.Fatalf("manifest: %v, %d tools", err, len(document.Tools))
	}
	shipped := document.Tools[0]
	if shipped.Description != loadToolDescription {
		t.Fatalf("shipped description %q, in code %q", shipped.Description, loadToolDescription)
	}
	same, err := sameJSON(shipped.InputSchema, loadToolInputSchema)
	if err != nil || !same {
		t.Fatalf("sample/tools/native/load_tool.json inputSchema differs from the in-code schema (err %v)", err)
	}
	tool, err := NewLoadToolTool(newTestLazySet(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	want, err := tools.ApplyDescriptionParams(shipped, map[string]string{"lazy_load_max": "16"})
	if err != nil {
		t.Fatal(err)
	}
	if want.ID != tool.Definition.ID || want.Name != tool.Definition.Name || want.Source != tool.Definition.Source {
		t.Fatalf("shipped %+v, in code %+v", want, tool.Definition)
	}
	if want.Description != tool.Definition.Description || !strings.Contains(tool.Definition.Description, "up to 16") {
		t.Fatalf("substituted description %q, in code %q", want.Description, tool.Definition.Description)
	}
	if string(want.InputSchema) != string(tool.Definition.InputSchema) || strings.Contains(string(tool.Definition.InputSchema), "{{") {
		t.Fatalf("substituted inputSchema %s, in code %s", want.InputSchema, tool.Definition.InputSchema)
	}
}

// newTestLazySet builds a lazy set naming the MCP tool docs:read, enough for a tool that only
// needs the set to exist.
func newTestLazySet(t *testing.T) *tools.LazySet {
	t.Helper()
	return tools.NewLazySet([]string{"mcp:docs:read"}, 256, nil)
}

// The shipped schema is flat (no oneOf or anyOf: the Anthropic adapter strips them from the top
// level; no required key at the top) and declares exactly filter (a list of patterns, empty
// allowed), name (a non-empty list of non-empty tool name globs) and items (a non-empty list of
// calls). Each item is closed and pairs run, one non-empty tool name, required, with argument, that
// tool's own input, one free-form object, optional. No scalar or parallel key at the top, no old
// key, no item arguments. No maxItems: the limit is enforced at runtime from the profile.
func TestLoadToolShippedSchemaTakesFilterNameAndItems(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "load_tool.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Tools []struct {
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
		t.Fatalf("manifest: %v, %d tools", err, len(document.Tools))
	}
	schema := document.Tools[0].InputSchema
	for _, keyword := range []string{"oneOf", "anyOf", "allOf", "not", "if", "required", "$defs", "definitions"} {
		if _, ok := schema[keyword]; ok {
			t.Errorf("the schema has a top-level %s, which a provider may strip or refuse", keyword)
		}
	}
	keywords := func(where string, value map[string]any, keys ...string) {
		t.Helper()
		got := make([]string, 0, len(value))
		for key := range value {
			got = append(got, key)
		}
		slices.Sort(got)
		if want := slices.Sorted(slices.Values(keys)); !slices.Equal(got, want) {
			t.Errorf("%s has keywords %v, want %v", where, got, want)
		}
	}
	keywords("the schema", schema, "type", "properties", "additionalProperties")
	if schema["type"] != "object" || schema["additionalProperties"] != false {
		t.Errorf("schema = %v, want a flat object with additionalProperties false", schema)
	}
	properties, _ := schema["properties"].(map[string]any)
	if len(properties) != 3 {
		t.Errorf("properties = %v, want only filter, name and items", properties)
	}
	filter, _ := properties["filter"].(map[string]any)
	keywords("filter", filter, "type", "description", "items")
	if items, _ := filter["items"].(map[string]any); filter["type"] != "array" || len(items) != 1 || items["type"] != "string" {
		t.Errorf("filter = %v, want a list of strings", filter)
	}
	if description, _ := filter["description"].(string); !strings.HasPrefix(description, "List ") {
		t.Errorf("filter description %q does not say it lists", description)
	}
	name, _ := properties["name"].(map[string]any)
	keywords("name", name, "type", "minItems", "description", "items")
	if name["type"] != "array" || name["minItems"] != float64(1) {
		t.Errorf("name = %v, want a non-empty list", name)
	}
	nameItem, _ := name["items"].(map[string]any)
	keywords("a name pattern", nameItem, "type", "minLength")
	if nameItem["type"] != "string" || nameItem["minLength"] != float64(1) {
		t.Errorf("a name pattern = %v, want one non-empty string", nameItem)
	}
	if description, _ := name["description"].(string); !strings.Contains(description, "{{lazy_load_max}}") {
		t.Errorf("name description %q does not show the limit", description)
	}
	items, _ := properties["items"].(map[string]any)
	keywords("items", items, "type", "minItems", "description", "items")
	if items["type"] != "array" || items["minItems"] != float64(1) {
		t.Errorf("items = %v, want a non-empty list", items)
	}
	if description, _ := items["description"].(string); !strings.Contains(description, "{{lazy_load_max}}") {
		t.Errorf("items description %q does not show the limit", description)
	}
	item, _ := items["items"].(map[string]any)
	keywords("an item", item, "type", "properties", "required", "additionalProperties")
	if required, _ := item["required"].([]any); item["type"] != "object" || item["additionalProperties"] != false || len(required) != 1 || required[0] != "run" {
		t.Errorf("an item = %v, want a closed object that requires run", item)
	}
	itemProperties, _ := item["properties"].(map[string]any)
	if len(itemProperties) != 2 {
		t.Errorf("item properties = %v, want only run and argument", itemProperties)
	}
	run, _ := itemProperties["run"].(map[string]any)
	keywords("run", run, "type", "minLength", "description")
	if run["type"] != "string" || run["minLength"] != float64(1) {
		t.Errorf("run = %v, want one non-empty string", run)
	}
	argument, _ := itemProperties["argument"].(map[string]any)
	keywords("argument", argument, "type", "description")
	if argument["type"] != "object" {
		t.Errorf("argument = %v, want one free-form object", argument)
	}
}

// The published schema takes the canonical calls, at their boundaries, and refuses the forms the
// backend still runs (a name given as one text, run and argument or arguments outside items, the
// parallel lists, names, runs, an item's arguments). Those forms still pass the private runtime
// schema the catalog checks a call against, and still run
// (TestLoadToolRunsThePublishedAndTheBackendForms).
func TestLoadToolPublishedSchemaRefusesTheFormsOnlyTheBackendTakes(t *testing.T) {
	tool, err := NewLoadToolTool(newTestLazySetWithTool(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	published, err := tools.CompileSchema(tool.Definition.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	for _, arguments := range []string{
		`{}`, `{"filter":[]}`, `{"filter":["re*","file"]}`, `{"name":["read"]}`, `{"name":["re*","mcp:docs:*","re*"]}`,
		`{"items":[{"run":"read"}]}`, `{"items":[{"run":"read","argument":{}}]}`,
		`{"items":[{"run":"read","argument":{"path":"a","deep":{"x":[1]},"extra":null}},{"run":"read","argument":{"path":"b"}},{"run":"read"}]}`,
	} {
		if issues, _ := published.Validate([]byte(arguments)); len(issues) != 0 {
			t.Errorf("%s was refused by the published schema: %v", arguments, issues)
		}
	}
	for name, arguments := range map[string]string{
		"scalar run":                `{"run":"read"}`,
		"scalar run with argument":  `{"run":"read","argument":{"path":"a"}}`,
		"scalar run with arguments": `{"run":"read","arguments":{}}`,
		"names":                     `{"names":["read"]}`,
		"name as one text":          `{"name":"read"}`,
		"runs":                      `{"runs":[{"run":"read"}]}`,
		"item arguments":            `{"items":[{"run":"read","arguments":{"path":"a"}}]}`,
	} {
		if issues, _ := published.Validate([]byte(arguments)); len(issues) == 0 {
			t.Errorf("%s: %s passed the published schema", name, arguments)
		}
		if issues, _ := tool.Validator.Validate([]byte(arguments)); len(issues) != 0 {
			t.Errorf("%s: %s was refused by the runtime schema: %v", name, arguments, issues)
		}
	}
	for name, arguments := range map[string]string{
		"empty items":              `{"items":[]}`,
		"items not a list":         `{"items":{"run":"read"}}`,
		"an item not an object":    `{"items":["read"]}`,
		"an item without run":      `{"items":[{"argument":{}}]}`,
		"empty run":                `{"items":[{"run":""}]}`,
		"run a number":             `{"items":[{"run":1}]}`,
		"run a list":               `{"items":[{"run":["read"]}]}`,
		"argument a list":          `{"items":[{"run":"read","argument":[{}]}]}`,
		"argument a string":        `{"items":[{"run":"read","argument":"x"}]}`,
		"argument null":            `{"items":[{"run":"read","argument":null}]}`,
		"an unknown item key":      `{"items":[{"run":"read","extra":1}]}`,
		"an unknown key":           `{"extra":1}`,
		"filter not a list":        `{"filter":"read"}`,
		"filter holds a number":    `{"filter":[1]}`,
		"empty name":               `{"name":[]}`,
		"name holds an empty text": `{"name":["read",""]}`,
		"name holds a number":      `{"name":[1]}`,
		"top-level argument":       `{"argument":{}}`,
		"top-level argument list":  `{"argument":[{}]}`,
	} {
		if issues, _ := published.Validate([]byte(arguments)); len(issues) == 0 {
			t.Errorf("%s: %s passed the published schema", name, arguments)
		}
	}
	// The parallel lists of the interim declaration are refused by both: the backend takes run
	// outside items only as one tool name with one input object.
	for name, arguments := range map[string]string{
		"parallel run":              `{"run":["read"]}`,
		"parallel run and argument": `{"run":["read","read"],"argument":[{"path":"a"},{}]}`,
		"run list, one argument":    `{"run":["read"],"argument":{"path":"a"}}`,
		"run, argument list":        `{"run":"read","argument":[{"path":"a"}]}`,
		"run, arguments list":       `{"run":"read","arguments":[{"path":"a"}]}`,
	} {
		if issues, _ := published.Validate([]byte(arguments)); len(issues) == 0 {
			t.Errorf("%s: %s passed the published schema", name, arguments)
		}
		if issues, _ := tool.Validator.Validate([]byte(arguments)); len(issues) == 0 {
			t.Errorf("%s: %s passed the runtime schema", name, arguments)
		}
	}
	// The example shown with a refusal is a canonical call.
	if string(tool.ExampleOperation) != `{"items":[{"run":"example_tool","argument":{}}]}` {
		t.Errorf("ExampleOperation = %s", tool.ExampleOperation)
	}
	if issues, _ := published.Validate(tool.ExampleOperation); len(issues) != 0 {
		t.Errorf("ExampleOperation %s is refused by the published schema: %v", tool.ExampleOperation, issues)
	}
}

// Through the catalog, the published calls do what they say: filter lists the tools it matches
// without describing them, name describes the tools its globs match, and items runs each item with
// its own input and returns every output in the order sent, a batch of one included. A name given
// as one text, the old names selector, a run outside items and the old runs batch with arguments,
// which the published schema does not declare, still work as before.
func TestLoadToolRunsThePublishedAndTheBackendForms(t *testing.T) {
	f := newBatchFixture(t, 0, 16, sessionfs.HooksSettings{})
	for name, tc := range map[string]struct {
		arguments string
		wants     []string
		absent    []string
	}{
		"filter":             {`{"filter":["peek*"]}`, []string{"peek — ", "peek2 — ", "peek3 — "}, []string{"name: ", "id: ", "inputSchema", "lookup", "writer"}},
		"name":               {`{"name":["peek?","mcp:docs:look*"]}`, []string{"id: mcp:docs:lookup", "inputSchema: ", "name: peek2", "inputSchema: ", "name: peek3", "inputSchema: "}, []string{"name: peek\n", "writer"}},
		"name as one text":   {`{"name":"mcp:docs:lookup"}`, []string{"id: mcp:docs:lookup", "inputSchema: "}, []string{"peek"}},
		"names":              {`{"names":["peek"]}`, []string{"name: peek", "inputSchema: "}, []string{"peek2", "lookup"}},
		"items":              {`{"items":[{"run":"mcp:docs:lookup","argument":{"word":"a"}},{"run":"mcp:docs:lookup","argument":{"word":"b"}},{"run":"peek"}]}`, []string{"== 1 mcp:docs:lookup", "found a", "== 2 mcp:docs:lookup", "found b", "== 3 peek", "out-peek"}, nil},
		"items of one":       {`{"items":[{"run":"mcp:docs:lookup","argument":{"word":"c"}}]}`, []string{"== 1 mcp:docs:lookup", "found c"}, nil},
		"scalar run":         {`{"run":"mcp:docs:lookup","argument":{"word":"d"}}`, []string{"found d"}, []string{"== 1"}},
		"scalar arguments":   {`{"run":"mcp:docs:lookup","arguments":{"word":"e"}}`, []string{"found e"}, []string{"== 1"}},
		"runs with argument": {`{"runs":[{"run":"mcp:docs:lookup","arguments":{"word":"f"}},{"run":"peek"}]}`, []string{"== 1 mcp:docs:lookup", "found f", "== 2 peek", "out-peek"}, nil},
	} {
		_, output := callEnvelope(t, f.catalog, "load_tool", tc.arguments, tools.ExecutionContext{})
		text := outputText(t, output)
		if strings.Contains(text, "invalid_input") || strings.Contains(text, `"error"`) {
			t.Errorf("%s: %s", name, text)
			continue
		}
		requireInOrder(t, text, tc.wants...)
		for _, absent := range tc.absent {
			if strings.Contains(text, absent) {
				t.Errorf("%s shows %q: %s", name, absent, text)
			}
		}
	}
}

// runLoadTool runs the tool's executor as the catalog does and returns the text of its result.
func runLoadTool(t *testing.T, tool tools.Tool, arguments map[string]any, execution tools.ExecutionContext) string {
	t.Helper()
	raw, err := tool.ExecuteOutput(context.Background(), arguments, execution)
	if err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("output %s is not a text: %v", raw, err)
	}
	return text
}

// A describe batch over the limit is refused with the configured limit named, and nothing is described.
func TestLoadToolRefusesABatchOverTheLimit(t *testing.T) {
	set := tools.NewLazySet([]string{"mcp:docs:read", "mcp:docs:grep"}, 256, nil)
	validator, err := tools.CompileSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	set.Bind([]tools.Tool{
		{Definition: tools.Definition{ID: "mcp:docs:read", Source: "mcp", Name: "read", Description: "read a file.", InputSchema: json.RawMessage(`{"type":"object"}`)}, Validator: validator, ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return tools.Result{}, nil
		}},
		{Definition: tools.Definition{ID: "mcp:docs:grep", Source: "mcp", Name: "grep", Description: "grep a file.", InputSchema: json.RawMessage(`{"type":"object"}`)}, Validator: validator, ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return tools.Result{}, nil
		}},
	})
	tool, err := NewLoadToolTool(set, 1)
	if err != nil {
		t.Fatal(err)
	}
	// "*" selects read and grep; the limit of 1 counts both, so the batch is refused.
	output := runLoadTool(t, tool, map[string]any{"names": []any{"*"}}, tools.ExecutionContext{CallID: "call-1"})
	if code, msg := v2Error(t, output); code != "batch_too_large" || msg != "matched 2, limit 1" {
		t.Fatalf("output = %s, want the limit refusal", output)
	}
}

// Duplicate names are refused by the validator, not de-duplicated.
func TestLoadToolValidatorRefusesDuplicateNames(t *testing.T) {
	tool, err := NewLoadToolTool(newTestLazySetWithTool(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := tool.Validator.Validate([]byte(`{"names":["read","read"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 {
		t.Fatal("a duplicate name passed the validator")
	}
}

// The published definition refuses every form it does not declare. The runtime validator still takes
// each form a call may send, and refuses only a wrong type of a key load_tool reads, or a key it does
// not read (which the catalog then strips).
func TestLoadToolValidatorRefusesWhatTheSchemaDoesNotHave(t *testing.T) {
	tool, err := NewLoadToolTool(newTestLazySetWithTool(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	published, err := tools.CompileSchema(tool.Definition.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	// The definition the model sees declares one form of each key.
	for name, arguments := range map[string]string{
		"name as one text":   `{"name":"read"}`,
		"arguments a string": `{"run":"read","arguments":"x"}`,
		"run not a string":   `{"run":1}`,
		"empty run":          `{"run":""}`,
		"unknown key":        `{"run":"read","extra":1}`,
		"empty names":        `{"names":[]}`,
		"arguments an array": `{"run":"read","arguments":[]}`,
		"names not an array": `{"names":"read"}`,
	} {
		issues, err := published.Validate([]byte(arguments))
		if err != nil {
			t.Fatal(err)
		}
		if len(issues) == 0 {
			t.Errorf("%s: %s passed the published schema", name, arguments)
		}
	}
	// The runtime validator checks the type of every key a call may still send; which keys go
	// together is the call parser's rule, so a combination passes here.
	for name, arguments := range map[string]string{
		"name empty":               `{"name":""}`,
		"name an empty list":       `{"name":[]}`,
		"name holds an empty text": `{"name":["read",""]}`,
		"name holds a number":      `{"name":["read",1]}`,
		"name a number":            `{"name":1}`,
		"name null":                `{"name":null}`,
		"name an object":           `{"name":{"read":true}}`,
		"arguments a string":       `{"run":"read","arguments":"x"}`,
		"argument a string":        `{"run":"read","argument":"x"}`,
		"argument holds a string":  `{"run":["read"],"argument":["x"]}`,
		"run not a string":         `{"run":1}`,
		"empty run":                `{"run":""}`,
		"empty run list":           `{"run":[]}`,
		"empty run in a list":      `{"run":["read",""]}`,
		"run list":                 `{"run":["read","read"],"argument":[{"path":"a"},{}]}`,
		"run list of one":          `{"run":["read"]}`,
		"run list, one object":     `{"run":["read"],"argument":{"path":"a"}}`,
		"argument a list":          `{"run":"read","argument":[{"path":"a"}]}`,
		"argument an empty list":   `{"run":"read","argument":[]}`,
		"arguments a list":         `{"run":"read","arguments":[{}]}`,
		"arguments list, run list": `{"run":["read"],"arguments":[{}]}`,
		"unknown key":              `{"run":"read","extra":1}`,
		"empty names":              `{"names":[]}`,
		"names not an array":       `{"names":"read"}`,
		"filter not an array":      `{"filter":"read"}`,
		"filter holds a number":    `{"filter":[1]}`,
		"an item without run":      `{"items":[{"arguments":{}}]}`,
		"runs not an array":        `{"runs":{"run":"read"}}`,
		"empty items":              `{"items":[]}`,
		"item argument a list":     `{"items":[{"run":"read","argument":[{}]}]}`,
		"item argument null":       `{"runs":[{"run":"read"},{"run":"read","argument":null}]}`,
	} {
		issues, err := tool.Validator.Validate([]byte(arguments))
		if err != nil {
			t.Fatal(err)
		}
		if len(issues) == 0 {
			t.Errorf("%s: %s passed the runtime validator", name, arguments)
		}
	}
	for name, arguments := range map[string]string{
		"list":                        `{}`,
		"describe":                    `{"names":["read"]}`,
		"filter":                      `{"filter":["re*"]}`,
		"empty filter":                `{"filter":[]}`,
		"run":                         `{"run":"read"}`,
		"run with arguments":          `{"run":"read","arguments":{"path":"a"}}`,
		"one argument object":         `{"run":"read","argument":{"path":"a","extra":{"deep":1}}}`,
		"argument object":             `{"run":"read","argument":{}}`,
		"items":                       `{"items":[{"run":"read","arguments":{"path":"a"}}]}`,
		"runs":                        `{"runs":[{"run":"read"}]}`,
		"items with argument":         `{"items":[{"run":"read","argument":{"path":"a","extra":{"deep":1}}},{"run":"read","arguments":{}}]}`,
		"item argument and arguments": `{"runs":[{"run":"read","argument":{},"arguments":{}}]}`,
		"items and runs":              `{"items":[{"run":"read"}],"runs":[{"run":"other"}]}`,
		"argument and arguments":      `{"run":"read","argument":{},"arguments":{}}`,
		"filter with run":             `{"filter":[],"run":"read"}`,
		"name":                        `{"name":["re*","re*"]}`,
		"name text":                   `{"name":"read"}`,
		"name with run":               `{"name":["read"],"run":"read"}`,
	} {
		if issues, _ := tool.Validator.Validate([]byte(arguments)); len(issues) != 0 {
			t.Errorf("%s: %s was refused by the runtime validator: %v", name, arguments, issues)
		}
	}
}

// newTestLazySetWithTool builds a lazy set that binds one MCP tool, docs:read (provider name "read").
func newTestLazySetWithTool(t *testing.T) *tools.LazySet {
	t.Helper()
	set := newTestLazySet(t)
	validator, err := tools.CompileSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	set.Bind([]tools.Tool{{
		Definition: tools.Definition{ID: "mcp:docs:read", Source: "mcp", Name: "read", Description: "read a file.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		Validator:  validator,
		ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return tools.Result{}, nil
		},
	}})
	return set
}

// With no names and no run load_tool lists the lazy tools and says how to describe and run them; with
// names it describes them (name, id, description, inputSchema). Neither writes the lazy set.
func TestLoadToolListsAndDescribes(t *testing.T) {
	set := newTestLazySetWithTool(t)
	tool, err := NewLoadToolTool(set, 16)
	if err != nil {
		t.Fatal(err)
	}
	list := runLoadTool(t, tool, map[string]any{}, tools.ExecutionContext{CallID: "call-1"})
	if want := "{}\nread — read a file."; list != want {
		t.Fatalf("list = %q, want %q", list, want)
	}
	described := runLoadTool(t, tool, map[string]any{"names": []any{"read", "nothing", "*"}}, tools.ExecutionContext{CallID: "call-2"})
	for _, want := range []string{"name: read\nid: mcp:docs:read\ndescription: read a file.\ninputSchema: {\"type\":\"object\"}", "nothing: not a lazy tool of this profile", "read: already described above"} {
		if !strings.Contains(described, want) {
			t.Errorf("describe = %q, missing %q", described, want)
		}
	}
	if strings.Contains(described, "Loaded") {
		t.Error("a describe said it loaded a tool")
	}
	if none := runLoadTool(t, tool, map[string]any{"names": []any{"bash", "grep"}}, tools.ExecutionContext{CallID: "call-3"}); strings.Contains(none, "name: ") {
		t.Errorf("a describe that matched nothing = %q, want only the no-match lines", none)
	}
}

// load_tool is always listed once enabled: no Listed rule, ReadOnly, and never a leaf. Enabling the key is
// the only switch.
func TestLoadToolIsAlwaysListedReadOnlyAndNoLeaf(t *testing.T) {
	tool, err := NewLoadToolTool(newTestLazySetWithTool(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	if tool.Listed != nil {
		t.Fatal("load_tool has a Listed rule; it must be listed whenever it is enabled")
	}
	if !tool.ReadOnly || tool.LeafBudget || tool.Delegate == nil {
		t.Fatalf("ReadOnly=%v LeafBudget=%v Delegate set=%v, want a read-only runner that is no leaf", tool.ReadOnly, tool.LeafBudget, tool.Delegate != nil)
	}
}

// Delegate is a pure parse of the arguments: only run without names runs anything.
func TestLoadToolDelegateParsesOnlyARun(t *testing.T) {
	for name, tc := range map[string]struct {
		arguments map[string]any
		target    string
		ok        bool
	}{
		"list":                    {map[string]any{}, "", false},
		"describe":                {map[string]any{"names": []any{"read"}}, "", false},
		"run":                     {map[string]any{"run": "read"}, "read", true},
		"run by id":               {map[string]any{"run": "mcp:docs:fetch", "arguments": map[string]any{"a": 1}}, "mcp:docs:fetch", true},
		"run and names":           {map[string]any{"run": "read", "names": []any{"read"}}, "", false},
		"arguments not an object": {map[string]any{"run": "read", "arguments": "x"}, "", false},
		"arguments alone":         {map[string]any{"arguments": map[string]any{}}, "", false},
		"run and runs":            {map[string]any{"run": "read", "runs": []any{map[string]any{"run": "read"}}}, "", false},
		"runs":                    {map[string]any{"runs": []any{map[string]any{"run": "read"}}}, "", false},
		"run in a list":           {map[string]any{"run": []any{"read"}, "argument": []any{map[string]any{"a": 1}}}, "", false},
		"run in a list, no input": {map[string]any{"run": []any{"read"}}, "", false},
		"argument in a list":      {map[string]any{"run": "read", "argument": []any{map[string]any{"a": 1}}}, "", false},
		"arguments in a list":     {map[string]any{"run": "read", "arguments": []any{map[string]any{"a": 1}}}, "", false},
		"items of one":            {map[string]any{"items": []any{map[string]any{"run": "read"}}}, "", false},
		"one argument object":     {map[string]any{"run": "read", "argument": map[string]any{"a": 1}}, "read", true},
		"several runs":            {map[string]any{"run": []any{"read", "read"}}, "", false},
		"argument and arguments":  {map[string]any{"run": "read", "argument": map[string]any{}, "arguments": map[string]any{}}, "", false},
		"filter":                  {map[string]any{"filter": []any{"read"}}, "", false},
		"filter empty with run":   {map[string]any{"filter": []any{}, "run": "read"}, "", false},
		"an unknown key":          {map[string]any{"run": "read", "bogus": 1}, "read", true},
		"name":                    {map[string]any{"name": []any{"read"}}, "", false},
		"name text":               {map[string]any{"name": "read"}, "", false},
		"run and name":            {map[string]any{"run": "read", "name": "read"}, "", false},
		"items and name":          {map[string]any{"items": []any{map[string]any{"run": "read"}}, "name": []any{"read"}}, "", false},
	} {
		target, arguments, ok := loadToolDelegate(tc.arguments)
		if target != tc.target || ok != tc.ok || (ok && arguments == nil) {
			t.Errorf("%s: Delegate = %q %v %v, want %q %v", name, target, arguments, ok, tc.target, tc.ok)
		}
	}
}
