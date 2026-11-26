package native

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

func makeTaskManifest(t *testing.T, directory string, tamper bool) string {
	t.Helper()
	tool, err := NewTaskTool(taskTestSettings(filepath.Join(directory, "tasks")), nil)
	if err != nil {
		t.Fatalf("NewTaskTool: %v", err)
	}
	definition := tool.Definition
	if tamper {
		var schema map[string]any
		if err := json.Unmarshal(definition.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		properties := schema["properties"].(map[string]any)
		limit := properties["limit"].(map[string]any)
		limit["minimum"] = float64(2)
		definition.InputSchema, err = json.Marshal(schema)
		if err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(struct {
		SchemaVersion int `json:"schema_version"`
		Tools         any `json:"tools"`
	}{SchemaVersion: 1, Tools: []any{definition}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "task.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildCatalogLoadsConfiguredNativeTask(t *testing.T) {
	directory := t.TempDir()
	settings := taskTestSettings(filepath.Join(directory, "tasks"))
	manifest := makeTaskManifest(t, directory, false)
	catalog, err := BuildCatalog(sessionfs.SessionConfig{
		SettingPath:         filepath.Join(directory, "setting.json"),
		ToolDefinitionPaths: []string{manifest},
		ExtensionTask:       &settings,
	})
	if err != nil {
		t.Fatalf("BuildCatalog: %v", err)
	}
	definitions := catalog.Definitions()
	if len(definitions) != 1 || definitions[0].ID != taskToolID || definitions[0].Name != "task" {
		t.Fatalf("task catalog definitions = %#v", definitions)
	}
}

func TestBuildCatalogRequiresExactNativeTaskManifest(t *testing.T) {
	directory := t.TempDir()
	settings := taskTestSettings(filepath.Join(directory, "tasks"))
	_, err := BuildCatalog(sessionfs.SessionConfig{SettingPath: filepath.Join(directory, "setting.json"), ExtensionTask: &settings})
	if err == nil || !strings.Contains(err.Error(), "missing from tool_definition_paths") {
		t.Fatalf("missing task manifest error = %v", err)
	}

	manifest := makeTaskManifest(t, directory, true)
	_, err = BuildCatalog(sessionfs.SessionConfig{
		SettingPath:         filepath.Join(directory, "setting.json"),
		ToolDefinitionPaths: []string{manifest},
		ExtensionTask:       &settings,
	})
	if err == nil || !strings.Contains(err.Error(), "inputSchema must exactly match") {
		t.Fatalf("tampered task schema error = %v", err)
	}
}

func TestNativeTaskDefinitionMatchesTypeScriptFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "native-task-definition.json"))
	if err != nil {
		t.Fatal(err)
	}
	var typescriptDefinition struct {
		ID          string          `json:"id"`
		Source      string          `json:"source"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	if err := json.Unmarshal(data, &typescriptDefinition); err != nil {
		t.Fatal(err)
	}
	tool, err := NewTaskTool(taskTestSettings(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	definition := tool.Definition
	// The frozen fixture is the native-era definition (native.task, source native). T-091 moved the tool to
	// tools.extension, so the identity is the one asserted delta; name and description stay equal.
	if typescriptDefinition.ID != "native.task" || typescriptDefinition.Source != "native" {
		t.Fatalf("frozen task fixture identity = %s/%s, want native.task/native", typescriptDefinition.ID, typescriptDefinition.Source)
	}
	if definition.ID != "extension.task" || definition.Source != "extension" || definition.Name != typescriptDefinition.Name || definition.Description != typescriptDefinition.Description {
		t.Fatalf("Go extension.task definition = %+v, TypeScript definition = %+v", definition, typescriptDefinition)
	}
	// The one intended difference is the filter description (T-089: the shared filter language);
	// everything else, including the parameter's type and items, must stay equal.
	const typescriptFilterDescription = "List: patterns that must all match id, title, tags, or data_ext keys/values (* and ? glob, else substring)."
	const goFilterDescription = `List: on id, title, tags, data_ext; !>&>OR: items OR, a&b AND, !a NOT; any case; * ? glob else substring; \ esc.`
	goSchema, typescriptSchema := decodeTaskSchema(t, definition.InputSchema), decodeTaskSchema(t, typescriptDefinition.InputSchema)
	if got := setTaskFilterDescription(t, goSchema, typescriptFilterDescription); got != goFilterDescription {
		t.Fatalf("Go native.task filter description = %q, want %q", got, goFilterDescription)
	}
	if got := setTaskFilterDescription(t, typescriptSchema, typescriptFilterDescription); got != typescriptFilterDescription {
		t.Fatalf("TypeScript native.task filter description = %q, want %q", got, typescriptFilterDescription)
	}
	if !reflect.DeepEqual(goSchema, typescriptSchema) {
		t.Fatalf("Go native.task inputSchema differs from TypeScript beyond the filter description:\n%v\n%v", goSchema, typescriptSchema)
	}
}

func decodeTaskSchema(t *testing.T, schema json.RawMessage) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(schema, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// setTaskFilterDescription replaces properties.filter.description and returns the previous text.
func setTaskFilterDescription(t *testing.T, schema map[string]any, replacement string) string {
	t.Helper()
	filter, ok := schema["properties"].(map[string]any)["filter"].(map[string]any)
	if !ok {
		t.Fatal("task schema has no properties.filter")
	}
	previous, _ := filter["description"].(string)
	filter["description"] = replacement
	return previous
}

func writeTaskDefinition(t *testing.T, directory, description string, schema json.RawMessage) string {
	t.Helper()
	data, err := json.Marshal(struct {
		SchemaVersion int `json:"schema_version"`
		Tools         any `json:"tools"`
	}{SchemaVersion: 1, Tools: []any{map[string]any{"id": taskToolID, "source": "extension", "name": "task", "description": description, "inputSchema": schema}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "task-old.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildCatalogAcceptsTheTaskManifestBeforeOps(t *testing.T) {
	directory := t.TempDir()
	settings := taskTestSettings(filepath.Join(directory, "tasks"))
	if same, err := sameJSON(taskInputSchemaV1, taskInputSchema); err != nil || same {
		t.Fatalf("the frozen schema must differ from the current one: same = %v, error = %v", same, err)
	}
	for name, description := range map[string]string{"old description": taskDescriptionV1, "custom description": "Our own task text."} {
		manifest := writeTaskDefinition(t, directory, description, taskInputSchemaV1)
		catalog, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         filepath.Join(directory, "setting.json"),
			ToolDefinitionPaths: []string{manifest},
			ExtensionTask:       &settings,
		})
		if err != nil {
			t.Fatalf("%s: BuildCatalog with the old task manifest: %v", name, err)
		}
		definitions := catalog.Definitions()
		if len(definitions) != 1 {
			t.Fatalf("%s: definitions = %#v", name, definitions)
		}
		if same, err := sameJSON(definitions[0].InputSchema, taskInputSchema); err != nil || !same {
			t.Fatalf("%s: the model is not shown the current schema (%v, %v):\n%s", name, same, err, definitions[0].InputSchema)
		}
		wantDescription := description
		if description == taskDescriptionV1 {
			wantDescription = taskDescription
		}
		if definitions[0].Description != wantDescription {
			t.Fatalf("%s: description = %q, want %q", name, definitions[0].Description, wantDescription)
		}
	}
	// A schema that is neither version still fails with the replace-the-file hint.
	var schema map[string]any
	if err := json.Unmarshal(taskInputSchemaV1, &schema); err != nil {
		t.Fatal(err)
	}
	schema["properties"].(map[string]any)["limit"].(map[string]any)["minimum"] = float64(2)
	tampered, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	_, err = BuildCatalog(sessionfs.SessionConfig{
		SettingPath:         filepath.Join(directory, "setting.json"),
		ToolDefinitionPaths: []string{writeTaskDefinition(t, directory, taskDescriptionV1, tampered)},
		ExtensionTask:       &settings,
	})
	if err == nil || !strings.Contains(err.Error(), "inputSchema must exactly match") || !strings.Contains(err.Error(), "sample/tools/extension/task.json") {
		t.Fatalf("tampered old task schema error = %v", err)
	}
}

func TestSampleTaskManifestMatchesTheToolDefinition(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "task.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Tools []struct {
			ID          string          `json:"id"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil || len(manifest.Tools) != 1 {
		t.Fatalf("decode the sample task manifest: %v", err)
	}
	if manifest.Tools[0].ID != taskToolID || manifest.Tools[0].Description != taskDescription {
		t.Fatalf("sample manifest = %+v", manifest.Tools[0])
	}
	if same, err := sameJSON(manifest.Tools[0].InputSchema, taskInputSchema); err != nil || !same {
		t.Fatalf("sample task manifest schema matches the code = %v, error = %v", same, err)
	}
}

// T-091: task and records moved to tools.extension. A definition file that still holds the native-era
// identity (native.<name>, source native) is refused, never adopted, and the error names what is missing.
func TestBuildCatalogRefusesAnUnmigratedNativeTaskOrRecordsManifest(t *testing.T) {
	taskSettings := taskTestSettings(t.TempDir())
	recordsSettings := sessionfs.NativeRecordsSettings{StorageDir: t.TempDir()}
	for _, tc := range []struct {
		name, id, source string
		schema           json.RawMessage
		want             string
	}{
		{"task, native identity", "native.task", "native", taskInputSchema, "tools.extension.task is configured but extension.task is missing from tool_definition_paths"},
		{"task, extension id with source native", taskToolID, "native", taskInputSchema, "extension.task must define the extension task tool"},
		{"task, frozen pre-P3 schema under the native identity", "native.task", "native", taskInputSchemaPreP3, "tools.extension.task is configured but extension.task is missing from tool_definition_paths"},
		{"records, native identity", "native.records", "native", recordsInputSchema, "tools.extension.records is configured but extension.records is missing from tool_definition_paths"},
		{"records, extension id with source native", recordsToolID, "native", recordsInputSchema, "extension.records must define the extension records tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := strings.TrimPrefix(strings.TrimPrefix(tc.id, "native."), "extension.")
			data, err := json.Marshal(map[string]any{"schema_version": 1, "tools": []any{map[string]any{"id": tc.id, "source": tc.source, "name": name, "description": "old", "inputSchema": json.RawMessage(tc.schema)}}})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "old.json")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			config := sessionfs.SessionConfig{SettingPath: "setting.json", ToolDefinitionPaths: []string{path}}
			if name == "task" {
				config.ExtensionTask = &taskSettings
			} else {
				config.ExtensionRecords = &recordsSettings
			}
			_, err = BuildCatalog(config)
			var configError *sessionfs.ConfigError
			if !errors.As(err, &configError) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("BuildCatalog error = %v, want a config error containing %q", err, tc.want)
			}
		})
	}
}
