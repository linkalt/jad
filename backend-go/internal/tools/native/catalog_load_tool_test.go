package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var sampleLoadToolManifest = filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "load_tool.json")

// load_tool is built only when tools.native.load_tool is enabled, and from its definition file.
func TestCatalogBuildsLoadToolOnlyWhenEnabled(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "setting.json", ToolDefinitionPaths: []string{sampleLoadToolManifest}}
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Definitions()) != 0 {
		t.Fatalf("definitions without load_tool = %v, want none", catalog.Definitions())
	}
	config.NativeLoadTool = &sessionfs.NativeLoadToolSettings{}
	catalog, err = BuildCatalog(config)
	if err != nil {
		t.Fatalf("load_tool enabled: %v", err)
	}
	definitions := catalog.Definitions()
	if len(definitions) != 1 || definitions[0].ID != loadToolID || definitions[0].Name != "load_tool" {
		t.Fatalf("definitions = %v, want load_tool", definitions)
	}
}

// load_tool enabled with no lazy list is listed in the array and lists nothing: a profile that
// enables the tool without a lazy list is not refused, and the key alone decides whether it is listed.
func TestLoadToolWithNoLazySetListsNothing(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "setting.json", ToolDefinitionPaths: []string{sampleLoadToolManifest}, NativeLoadTool: &sessionfs.NativeLoadToolSettings{}}
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(catalog.Definitions()) != 1 {
		t.Fatalf("definitions = %v, want load_tool", catalog.Definitions())
	}
	// load_tool is in the tools array sent to the model, although nothing is lazy.
	array, err := catalog.ResponseTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(array) != 1 || !strings.Contains(string(array[0]), `"name":"load_tool"`) {
		t.Fatalf("tools array = %s, want load_tool listed", array)
	}
	// The list call with no names runs against the empty set the profile has.
	tool, err := NewLoadToolTool(nil, 16)
	if err != nil {
		t.Fatal(err)
	}
	text := runLoadTool(t, tool, map[string]any{}, tools.ExecutionContext{CallID: "call-1"})
	if text != "{}\n" {
		t.Fatalf("list = %q, want %q", text, "{}\n")
	}
}

// A missing definition for an enabled load_tool is a configuration error that names it.
func TestLoadToolNeedsItsDefinition(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "setting.json", NativeLoadTool: &sessionfs.NativeLoadToolSettings{}}
	if _, err := BuildCatalog(config); err == nil || !strings.Contains(err.Error(), "native.load_tool is missing from tool_definition_paths") {
		t.Fatalf("err = %v, want the missing-definition error", err)
	}
}

// A configured load_tool definition must be the shipped one: a copy that is otherwise the same but
// keeps the inputSchema of an older version, the scalar one from before items carried the paired
// calls, the one with parallel run and argument lists, or the filter and items one from before name
// (forms the backend may still run), fails at startup naming native.load_tool and the file to copy
// again. The shipped copy builds.
func TestLoadToolConfiguredDefinitionMustDeclareThePairedItems(t *testing.T) {
	data, err := os.ReadFile(sampleLoadToolManifest)
	if err != nil {
		t.Fatal(err)
	}
	build := func(inputSchema string) error {
		t.Helper()
		var document map[string]any
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
		if inputSchema != "" {
			var schema any
			if err := json.Unmarshal([]byte(inputSchema), &schema); err != nil {
				t.Fatal(err)
			}
			document["tools"].([]any)[0].(map[string]any)["inputSchema"] = schema
		}
		encoded, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "load_tool.json")
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err = BuildCatalog(sessionfs.SessionConfig{SettingPath: "setting.json", ToolDefinitionPaths: []string{path}, NativeLoadTool: &sessionfs.NativeLoadToolSettings{}})
		return err
	}
	if err := build(""); err != nil {
		t.Fatalf("the shipped definition: %v", err)
	}
	for name, inputSchema := range map[string]string{
		"scalar run and arguments":        `{"type":"object","properties":{"names":{"type":"array","minItems":1,"uniqueItems":true,"description":"Describe lazy tools: name or pattern (mcp:<server>:<tool>, mcp:<server>:*, *). At most {{lazy_load_max}} matched tools.","items":{"type":"string","minLength":1}},"run":{"type":"string","minLength":1,"description":"Run one lazy tool by exact name or mcp:<server>:<tool> (no pattern), with arguments as its inputSchema says."},"arguments":{"type":"object","description":"The arguments of the tool named in run. Defaults to {}. Used only with run.","default":{}},"items":{"type":"array","minItems":1,"description":"Run several: each {run, arguments}. At most {{lazy_load_max}} items. Read-only ones run together, else in order.","items":{"type":"object","properties":{"run":{"type":"string","minLength":1},"arguments":{"type":"object","default":{}}},"required":["run"],"additionalProperties":false}}},"additionalProperties":false}`,
		"parallel run and argument lists": `{"type":"object","properties":{"filter":{"type":"array","description":"Describe lazy tools every pattern matches by name or description (any case); * ? glob the whole field, else substring.","items":{"type":"string"}},"run":{"type":"array","minItems":1,"description":"Up to {{lazy_load_max}} lazy tools to run, in order: exact names or mcp:<server>:<tool>, no patterns. Repeats allowed.","items":{"type":"string","minLength":1}},"argument":{"type":"array","minItems":1,"description":"Input objects for run by position: argument[i] goes to run[i]. Omit to send {} to each.","items":{"type":"object"}}},"additionalProperties":false}`,
		"filter and items, no name":       `{"type":"object","properties":{"filter":{"type":"array","description":"Describe lazy tools every pattern matches by name or description (any case); * ? glob the whole field, else substring.","items":{"type":"string"}},"items":{"type":"array","minItems":1,"description":"Up to {{lazy_load_max}} lazy tool calls, results in this order; repeats allowed. Each pairs one tool with its own input.","items":{"type":"object","properties":{"run":{"type":"string","minLength":1,"description":"Exact lazy tool name or mcp:<server>:<tool>, no patterns."},"argument":{"type":"object","description":"This tool's input, as its inputSchema says. Omit to send {}."}},"required":["run"],"additionalProperties":false}}},"additionalProperties":false}`,
	} {
		err := build(inputSchema)
		if err == nil || !strings.Contains(err.Error(), "native.load_tool inputSchema must exactly match the native tool schema") ||
			!strings.Contains(err.Error(), "replaced with sample/tools/native/load_tool.json of this version") {
			t.Errorf("%s: err = %v, want the definition mismatch naming native.load_tool and its file", name, err)
		}
	}
}
