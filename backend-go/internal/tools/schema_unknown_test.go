package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func stripFor(t *testing.T, schema, arguments string) (map[string]any, []string) {
	t.Helper()
	validator := mustCompileTestValidator(t, schema)
	decoded, err := jsonschemaDecode([]byte(arguments))
	if err != nil {
		t.Fatal(err)
	}
	object := decoded.(map[string]any)
	stripped, err := validator.stripUnknownProperties(object)
	if err != nil {
		t.Fatalf("stripUnknownProperties(%s) error = %v", arguments, err)
	}
	return object, stripped
}

func encodedObject(t *testing.T, object map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestStripUnknownPropertiesAtEveryDepth(t *testing.T) {
	const schema = `{
		"type":"object",
		"properties":{
			"name":{"type":"string"},
			"nested":{"type":"object","properties":{"k":{"type":"integer"}},"additionalProperties":false},
			"items":{"type":"array","items":{"type":"object","properties":{"id":{"type":"integer"}},"additionalProperties":false}}
		},
		"additionalProperties":false
	}`
	object, stripped := stripFor(t, schema, `{"name":"n","extra":1,"nested":{"k":1,"junk":true},"items":[{"id":1},{"id":2,"x":"y"}]}`)
	if got := encodedObject(t, object); got != `{"items":[{"id":1},{"id":2}],"name":"n","nested":{"k":1}}` {
		t.Fatalf("object = %s", got)
	}
	want := []string{"extra", "items[1].x", "nested.junk"}
	if !reflect.DeepEqual(stripped, want) {
		t.Fatalf("stripped = %#v, want %#v", stripped, want)
	}
}

func TestStripUnknownPropertiesLeavesAcceptedAndOpenObjectsAlone(t *testing.T) {
	const schema = `{
		"type":"object",
		"properties":{
			"name":{"type":"string"},
			"free":{"type":"object"},
			"open":{"type":"object","additionalProperties":true},
			"typed":{"type":"object","additionalProperties":{"type":"integer"}}
		},
		"additionalProperties":false
	}`
	const accepted = `{"free":{"a":1,"b":{"c":2}},"name":"n","open":{"z":1},"typed":{"q":1}}`
	object, stripped := stripFor(t, schema, accepted)
	if len(stripped) != 0 || encodedObject(t, object) != accepted {
		t.Fatalf("an accepted object changed: %s, stripped %#v", encodedObject(t, object), stripped)
	}
	// Free-form members keep their keys while the closed level above them is cleaned.
	object, stripped = stripFor(t, schema, `{"free":{"a":1},"extra":1,"open":{"z":1}}`)
	if got := encodedObject(t, object); got != `{"free":{"a":1},"open":{"z":1}}` || !reflect.DeepEqual(stripped, []string{"extra"}) {
		t.Fatalf("object = %s, stripped %#v", got, stripped)
	}
}

func TestStripUnknownPropertiesKeepsRealIssuesAndNumbers(t *testing.T) {
	const schema = `{"type":"object","properties":{"a":{"type":"string"},"n":{"type":"integer"}},"additionalProperties":false}`
	object, stripped := stripFor(t, schema, `{"a":5,"n":12345678901234567890,"extra":1}`)
	if got := encodedObject(t, object); got != `{"a":5,"n":12345678901234567890}` || !reflect.DeepEqual(stripped, []string{"extra"}) {
		t.Fatalf("object = %s, stripped %#v", got, stripped)
	}
	validator := mustCompileTestValidator(t, schema)
	issues, err := validator.validateArguments([]byte(encodedObject(t, object)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if lines := DescribeArgumentIssues(issues); len(lines) != 1 || !strings.HasPrefix(lines[0], "a: ") {
		t.Fatalf("remaining issues = %#v, want the type issue of a only", lines)
	}
}

func TestStripUnknownPropertiesUnionBranches(t *testing.T) {
	const anyOf = `{
		"type":"object",
		"anyOf":[
			{"properties":{"a":{"type":"integer"}},"required":["a"],"additionalProperties":false},
			{"properties":{"b":{"type":"integer"}},"required":["b"],"additionalProperties":false}
		]
	}`
	oneOf := strings.Replace(anyOf, `"anyOf"`, `"oneOf"`, 1)
	for name, schema := range map[string]string{"anyOf": anyOf, "oneOf": oneOf} {
		t.Run(name, func(t *testing.T) {
			// Every branch rejects x, so it goes, and the chosen branch is left whole.
			object, stripped := stripFor(t, schema, `{"a":1,"x":2}`)
			if got := encodedObject(t, object); got != `{"a":1}` || !reflect.DeepEqual(stripped, []string{"x"}) {
				t.Fatalf("object = %s, stripped %#v", got, stripped)
			}
			// a is rejected by the second branch only, and b by the first only: nothing goes.
			object, stripped = stripFor(t, schema, `{"a":1,"b":2}`)
			if got := encodedObject(t, object); got != `{"a":1,"b":2}` || len(stripped) != 0 {
				t.Fatalf("a key of one branch was stripped: %s, stripped %#v", got, stripped)
			}
			// A branch that fails for another reason makes the rejection uncertain.
			object, stripped = stripFor(t, schema, `{"c":1}`)
			if got := encodedObject(t, object); got != `{}` || !reflect.DeepEqual(stripped, []string{"c"}) {
				t.Fatalf("object = %s, stripped %#v", got, stripped)
			}
		})
	}
	const typedBranches = `{"anyOf":[{"type":"string"},{"type":"object","properties":{"a":{"type":"integer"}},"additionalProperties":false}]}`
	object, stripped := stripFor(t, `{"type":"object","properties":{"v":`+typedBranches+`},"additionalProperties":false}`, `{"v":{"a":1,"x":2}}`)
	if got := encodedObject(t, object); got != `{"v":{"a":1,"x":2}}` || len(stripped) != 0 {
		t.Fatalf("a branch that fails on type made the rejection certain: %s, stripped %#v", got, stripped)
	}
}

func TestStripUnknownPropertiesNeverEntersNotOrIf(t *testing.T) {
	const notSchema = `{"type":"object","not":{"properties":{"a":{"type":"integer"}},"additionalProperties":false}}`
	// not fails because the instance matches its inner schema; the inner rule rejects nothing.
	object, stripped := stripFor(t, notSchema, `{"a":1}`)
	if encodedObject(t, object) != `{"a":1}` || len(stripped) != 0 {
		t.Fatalf("not was entered: %s, %#v", encodedObject(t, object), stripped)
	}
	const ifSchema = `{"type":"object","required":["z"],"properties":{"k":{"type":"string"}},"if":{"properties":{"k":{"const":"x"}},"additionalProperties":false},"then":{"required":["need"]}}`
	object, stripped = stripFor(t, ifSchema, `{"k":"y","other":1}`)
	if encodedObject(t, object) != `{"k":"y","other":1}` || len(stripped) != 0 {
		t.Fatalf("if was entered: %s, %#v", encodedObject(t, object), stripped)
	}
}

func TestSchemaValidatorValidateStillRefusesUnknownProperties(t *testing.T) {
	validator := mustCompileTestValidator(t, `{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false}`)
	issues, err := validator.Validate([]byte(`{"a":"x","extra":1}`))
	if err != nil || len(issues) != 1 || issues[0].unknownProperty != "extra" {
		t.Fatalf("Validate() = %#v, %v; non-tool callers keep the strict rule", issues, err)
	}
}

func TestCatalogIgnoresUnknownPropertiesBeforeAnyExecution(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"deep":{"type":"object","properties":{"k":{"type":"integer"}},"additionalProperties":false},"free":{"type":"object"}},"required":["command"],"additionalProperties":false}`)
	validator, err := CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	var native, external map[string]any
	var nativeIgnored []string
	definition := func(name string) Definition {
		return Definition{ID: "native." + name, Source: "native", Name: name, Description: name, InputSchema: schema}
	}
	nativeTool := Tool{
		Definition:       definition("closed"),
		Validator:        validator,
		IgnoredArguments: func(map[string]any) []string { return []string{"extra", "free"} },
		ExecuteResult: func(_ context.Context, arguments map[string]any, execution ExecutionContext) (Result, error) {
			native, nativeIgnored = arguments, execution.IgnoredKeys
			return Result{Body: "ok", Meta: ToolMeta{OK: true, Status: StatusOK}}, nil
		},
	}
	externalTool := Tool{
		Definition: definition("external"),
		Validator:  validator,
		ExecuteOutput: func(_ context.Context, arguments map[string]any, _ ExecutionContext) (json.RawMessage, error) {
			external = arguments
			return json.RawMessage(`"done"`), nil
		},
	}
	catalog := newTestCatalog(t, nativeTool, externalTool)
	const arguments = `{"command":"go","extra":true,"deep":{"k":1,"junk":2},"free":{"anything":1}}`

	output, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "c1", "closed", arguments), ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	if _, text := decodeOutput(t, output); text != "{\"ignored\":[\"deep.junk\",\"extra\",\"free\"]}\nok" {
		t.Fatalf("output = %q", text)
	}
	if got := encodedObject(t, native); got != `{"command":"go","deep":{"k":1},"free":{"anything":1}}` {
		t.Fatalf("the native tool received %s", got)
	}
	if !reflect.DeepEqual(nativeIgnored, []string{"deep.junk", "extra", "free"}) {
		t.Fatalf("IgnoredKeys = %#v, want the stripped paths and the tool's own, without repeats", nativeIgnored)
	}

	// A tool that forwards its arguments (an MCP tool) never sees the unknown keys.
	if _, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "c2", "external", arguments), ExecutionContext{}); err != nil {
		t.Fatal(err)
	}
	if got := encodedObject(t, external); got != `{"command":"go","deep":{"k":1},"free":{"anything":1}}` {
		t.Fatalf("the external tool received %s", got)
	}

	// An unknown key never hides the real issue, and is not part of its report.
	output, err = catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "c3", "closed", `{"command":5,"extra":1}`), ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	if _, text := decodeOutput(t, output); !strings.HasPrefix(text, `{"error":"validation_failed","msg":"command: got 5; want string"`) || strings.Contains(text, "extra") {
		t.Fatalf("output = %q", text)
	}
}
