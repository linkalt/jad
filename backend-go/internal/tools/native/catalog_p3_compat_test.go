package native

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

// Step S13-1 (D24, §11): the schema and the description of task are frozen as they were before the
// P3 rewrite and a definition file copied from that version still loads; the exec, profile_message
// and subagent schemas that took block_ms are no longer accepted (T-054). The {{key}} tokens of a
// definition are replaced by the session's values as the second phase of a catalog build.

// tweakedManifests copies the 20 sample manifests into a temp folder, letting tweak change each
// tool (decoded) on the way, and returns the paths in allSampleManifestPaths order.
func tweakedManifests(t *testing.T, tweak func(tool map[string]any)) []string {
	t.Helper()
	directory := t.TempDir()
	var written []string
	for _, path := range allSampleManifestPaths() {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, tool := range document["tools"].([]any) {
			tweak(tool.(map[string]any))
		}
		data, err = json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(directory, filepath.Base(filepath.Dir(path))+"_"+filepath.Base(path))
		if err := os.WriteFile(target, data, 0o600); err != nil {
			t.Fatal(err)
		}
		written = append(written, target)
	}
	return written
}

func rawSchemaValue(t *testing.T, schema json.RawMessage) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(schema, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func builtDefinition(t *testing.T, catalog *tools.Catalog, name string) tools.Definition {
	t.Helper()
	for _, definition := range catalog.Definitions() {
		if definition.Name == name {
			return definition
		}
	}
	t.Fatalf("catalog has no %s tool", name)
	return tools.Definition{}
}

// Since S14-2 the task schema takes cursor for offset, so it differs from the frozen copy; task
// keeps its pre-P3 description until S15. The copy is a separate value, so editing the current
// schema does not move it.
func TestFrozenPreP3TaskSchemaDiffersFromTheCurrentOne(t *testing.T) {
	if same, err := sameJSON(taskInputSchemaPreP3, taskInputSchema); err != nil || same {
		t.Errorf("task: frozen pre-P3 schema still equals the current one (%v, %v)", same, err)
	}
	if taskDescriptionPreP3 == taskDescription {
		t.Errorf("taskDescriptionPreP3 still equals the current description %q", taskDescription)
	}
}

func TestBuildCatalogAcceptsTheFrozenPreP3Manifests(t *testing.T) {
	messenger := &fakeMessenger{}
	optional := func(schema json.RawMessage, model, sandbox string, keepModel, keepSandbox bool) json.RawMessage {
		return optionalPropertiesSchema(schema, []optionalProperty{{model, keepModel}, {sandbox, keepSandbox}})
	}
	for _, tc := range []struct {
		name, id  string
		schema    json.RawMessage
		desc      string
		wantDesc  string
		wantShown json.RawMessage
	}{
		{"task with the pre-P3 description", taskToolID, taskInputSchemaPreP3, taskDescriptionPreP3, taskDescription, taskInputSchema},
		{"task with a custom description", taskToolID, taskInputSchemaPreP3, "Our own task text.", "Our own task text.", taskInputSchema},
		{"profile_message without sandbox", profileMessageToolID, optional(profileMessageInputSchema, profileMessageModelProperty, profileMessageSandboxProperty, true, false), "my message", "my message", nil},
		{"profile_message without model and sandbox", profileMessageToolID, optional(profileMessageInputSchema, profileMessageModelProperty, profileMessageSandboxProperty, false, false), "my message", "my message", nil},
		{"subagent without sandbox", subagentToolID, optional(subagentInputSchema, subagentModelProperty, subagentSandboxProperty, true, false), "my subagent", "my subagent", nil},
		{"subagent without model and sandbox", subagentToolID, optional(subagentInputSchema, subagentModelProperty, subagentSandboxProperty, false, false), "my subagent", "my subagent", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := tweakedManifests(t, func(tool map[string]any) {
				if tool["id"] == tc.id {
					tool["description"] = tc.desc
					tool["inputSchema"] = rawSchemaValue(t, tc.schema)
				}
			})
			config := fullContractConfig(t)
			config.ToolDefinitionPaths = paths
			catalog, err := BuildCatalogWith(config, CatalogDeps{Messenger: messenger})
			if err != nil {
				t.Fatalf("BuildCatalogWith with a pre-P3 %s manifest: %v", tc.name, err)
			}
			name := tc.id[strings.Index(tc.id, ".")+1:]
			shown := builtDefinition(t, catalog, name)
			if !strings.HasPrefix(shown.Description, tc.wantDesc) {
				t.Errorf("description = %q, want it to start with %q", shown.Description, tc.wantDesc)
			}
			if strings.Contains(shown.Description, "{{") || strings.Contains(string(shown.InputSchema), "{{") {
				t.Errorf("a token reached the model:\n%s\n%s", shown.Description, shown.InputSchema)
			}
			if tc.wantShown != nil {
				want, err := applyToolSchemaParams(config, tc.id, tc.wantShown)
				if err != nil {
					t.Fatal(err)
				}
				if same, err := sameJSON(shown.InputSchema, want); err != nil || !same {
					t.Errorf("the model is not shown the current, substituted schema:\n%s", shown.InputSchema)
				}
			}
			// A frozen file is shown the current schema with the session's values in place.
			for key, value := range descriptionParamsFor(config, tc.id) {
				if (key == "max_wait_ms" || key == "timeout_ms") && !strings.Contains(string(shown.InputSchema), value+" ms") {
					t.Errorf("%s = %s is not in the shown schema:\n%s", key, value, shown.InputSchema)
				}
			}
		})
	}
}

// A definition file whose schema takes block_ms, the removed old name of wait_ms, is refused like
// any other changed schema: the message names the sample file to copy again.
func TestBuildCatalogRefusesARemovedBlockArgumentManifest(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		schema   json.RawMessage
	}{
		{"exec", execToolID, execInputSchema},
		{"profile_message", profileMessageToolID, profileMessageInputSchema},
		{"subagent", subagentToolID, subagentInputSchema},
		{"tool_smith", toolSmithToolID, toolSmithInputSchema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := json.RawMessage(strings.Replace(string(tc.schema), `"wait_ms"`, `"block_ms"`, 1))
			if string(old) == string(tc.schema) {
				t.Fatal("the current schema has no wait_ms to rename")
			}
			paths := tweakedManifests(t, func(tool map[string]any) {
				if tool["id"] == tc.id {
					tool["inputSchema"] = rawSchemaValue(t, old)
				}
			})
			config := fullContractConfig(t)
			config.ToolDefinitionPaths = paths
			_, err := BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
			var configError *sessionfs.ConfigError
			want := "must be replaced with sample/tools/native/" + tc.name + ".json of this version"
			if !errors.As(err, &configError) || !strings.Contains(err.Error(), want) {
				t.Fatalf("a block_ms %s manifest: err = %v, want it to contain %q", tc.name, err, want)
			}
		})
	}
}

func TestBuildCatalogRefusesAModifiedRecordsManifest(t *testing.T) {
	paths := tweakedManifests(t, func(tool map[string]any) {
		if tool["id"] == recordsToolID {
			schema := rawSchemaValue(t, recordsInputSchema).(map[string]any)
			schema["properties"].(map[string]any)["limit"].(map[string]any)["minimum"] = float64(7)
			tool["inputSchema"] = schema
		}
	})
	config := fullContractConfig(t)
	config.ToolDefinitionPaths = paths
	_, err := BuildCatalogWith(config, CatalogDeps{})
	if err == nil || !strings.Contains(err.Error(), "must be replaced with sample/tools/native/records.json of this version") {
		t.Fatalf("modified records manifest error = %v", err)
	}
}

// templatedDescriptions are the descriptions the Phase-2 tests put in the definition files: every
// parameter of §11.1 in the tool that owns it.
var templatedDescriptions = map[string]string{
	loadToolID:                   "list at most {{lazy_load_max}} lazy tools",
	execToolID:                   "runs {{default_lang}} code; limit {{timeout_ms}} ms",
	extension.WebSearchToolID:    "returns up to {{max_results}} results",
	extensionProfileInfoToolID:   "answers within {{response_max_bytes}} bytes",
	requestDraftToolID:           "waits {{headless_timeout_ms}} ms headless",
	extensionTranscriptToolID:    "Reads a transcript. {{allow_path_note}}",
	subagentToolID:               "waits at most {{max_wait_ms}} ms",
	profileMessageToolID:         "waits at most {{max_wait_ms}} ms",
	toolSmithToolID:              "waits at most {{max_wait_ms}} ms",
	extensionTranscriptsToolID:   "plain transcripts text",
	extensionProfileActionToolID: "plain profile_action text",
}

func templatedConfig(t *testing.T, paths []string) sessionfs.SessionConfig {
	t.Helper()
	config := fullContractConfig(t)
	config.ToolDefinitionPaths = paths
	return config
}

func templatedPaths(t *testing.T) []string {
	return tweakedManifests(t, func(tool map[string]any) {
		if text, templated := templatedDescriptions[tool["id"].(string)]; templated {
			tool["description"] = text
		}
	})
}

func TestBuildCatalogSubstitutesTheEffectiveSettingsIntoDescriptions(t *testing.T) {
	config := templatedConfig(t, templatedPaths(t))
	config.NativeLoadTool.LoadMax = 7
	config.ExtensionWebSearch.MaxResults = 9
	config.ExtensionProfileInfo.ResponseMaxBytes = 4096
	config.NativeRequestDraft.HeadlessAutoAcceptTimeoutMS = 1234
	config.ExtensionTranscript.AllowPath = true
	config.NativeExec.DefaultLang = "python"
	config.NativeExec.Child.TimeoutMs = 5000
	async := asyncmgr.DefaultConfig()
	async.MaxWaitMs, async.DefaultWaitMs = 60000, 60000
	config.NativeAsync = &sessionfs.NativeAsyncSettings{Config: async}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	for name, want := range map[string]string{
		"load_tool":       "list at most 7 lazy tools",
		"exec":            "runs python code; limit 5000 ms",
		"web_search":      "returns up to 9 results",
		"profile_info":    "answers within 4096 bytes",
		"request_draft":   "waits 1234 ms headless",
		"transcript":      "Reads a transcript. path:<file> allowed.",
		"subagent":        "waits at most 60000 ms",
		"profile_message": "waits at most 60000 ms",
		"tool_smith":      "waits at most 60000 ms",
		"transcripts":     "plain transcripts text",
	} {
		if got := builtDefinition(t, catalog, name).Description; !strings.HasPrefix(got, want) {
			t.Errorf("%s description = %q, want it to start with %q", name, got, want)
		}
	}
	for _, definition := range catalog.Definitions() {
		if strings.Contains(definition.Description, "{{") || strings.Contains(string(definition.InputSchema), "{{") {
			t.Errorf("%s still has a token: %q", definition.Name, definition.Description)
		}
	}
}

func TestBuildCatalogSubstitutesDefaultsWhenASettingIsUnset(t *testing.T) {
	config := templatedConfig(t, templatedPaths(t))
	config.NativeLoadTool.LoadMax = 0
	config.ExtensionWebSearch.MaxResults = 0
	config.ExtensionProfileInfo.ResponseMaxBytes = 0
	config.NativeRequestDraft.HeadlessAutoAcceptTimeoutMS = 0
	config.ExtensionTranscript.AllowPath = false
	config.NativeExec.DefaultLang = ""
	config.NativeExec.Child.TimeoutMs = 0
	config.NativeAsync = &sessionfs.NativeAsyncSettings{Config: asyncmgr.DefaultConfig()}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	for name, want := range map[string]string{
		"load_tool":     "list at most 16 lazy tools",
		"exec":          "runs bash code; limit 120000 ms",
		"web_search":    "returns up to 10 results",
		"profile_info":  "answers within 16384 bytes",
		"request_draft": "waits 600000 ms headless",
		"transcript":    "Reads a transcript.",
		"subagent":      "waits at most 120000 ms",
	} {
		if got := builtDefinition(t, catalog, name).Description; got != want && !strings.HasPrefix(got, want) {
			t.Errorf("%s description = %q, want it to start with %q", name, got, want)
		}
	}
}

func TestDescriptionParamsForTheOptionalTranscriptNotes(t *testing.T) {
	var config sessionfs.SessionConfig
	if got := descriptionParamsFor(config, extensionTranscriptToolID); got["allow_path_note"] != "" || got["allow_remote_note"] != "" {
		t.Fatalf("no transcript settings: %v", got)
	}
	config.ExtensionTranscript = &sessionfs.NativeTranscriptSettings{AllowRemote: true}
	if got := descriptionParamsFor(config, extensionTranscriptToolID); got["allow_remote_note"] != "" {
		t.Fatalf("allow_remote without remotes: %v", got)
	}
	config.ExtensionTranscript = &sessionfs.NativeTranscriptSettings{AllowPath: true, AllowRemote: true, Remotes: []string{"box"}}
	got := descriptionParamsFor(config, extensionTranscriptToolID)
	if got["allow_path_note"] != "path:<file> allowed." || !strings.HasPrefix(got["allow_remote_note"], "remote:<name>/") || !strings.HasSuffix(got["allow_remote_note"], "another JAD server.") {
		t.Fatalf("allow_path and allow_remote with a remote: %v", got)
	}
	if descriptionParamsFor(config, readImageToolID) != nil || descriptionParamsFor(config, recordsToolID) != nil {
		t.Fatal("a tool with no parameter got some")
	}
}

// The base description a sandboxed child's exec or tool_smith is built from is the substituted one,
// before the sandbox sentence.
func TestSandboxedChildReadsTheSubstitutedBaseDescription(t *testing.T) {
	smithManifest := tweakedManifestOf(t, sampleToolSmithManifest, func(tool map[string]any) {
		tool["description"] = "smith waits at most {{max_wait_ms}} ms."
	})
	session, reader := bwrapSandbox(), bwrapSandbox()
	reader.WritablePaths, reader.PlanWritablePaths = []string{"{tmp}"}, []string{"{tmp}"}
	smith := sessionfs.NativeToolSmithSettings{}
	smith.Child.Sandbox = session
	boxed := agentNamed("boxed")
	boxed.Sandbox = reader
	subagent := subagentSettings(boxed)
	subagent.StorageDir = t.TempDir()
	async := asyncmgr.DefaultConfig()
	async.MaxWaitMs, async.DefaultWaitMs = 45000, 45000
	config := sessionfs.SessionConfig{
		SettingPath:         filepath.Join(t.TempDir(), "setting.json"),
		ToolDefinitionPaths: []string{smithManifest, sampleManifestPath("native", "async"), filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "subagent.json")},
		NativeToolSmith:     &smith,
		NativeSubagent:      &subagent,
		NativeAsync:         &sessionfs.NativeAsyncSettings{Config: async},
		StoragePaths:        sessionfs.SessionStoragePaths{ToolStorage: t.TempDir()},
	}
	launcher := &fakeLauncher{}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Launcher: launcher})
	if err != nil {
		t.Fatal(err)
	}
	subagentCall(t, catalog, `{"task":"x","agent":"boxed"}`)
	got := childDescriptionOf(t, launcher, "boxed", toolSmithToolID)
	want := "smith waits at most 45000 ms." + sandboxDescription(reader)
	if got != want {
		t.Fatalf("child tool_smith description = %q, want %q", got, want)
	}
	if parent := builtDefinition(t, catalog, "tool_smith").Description; parent != "smith waits at most 45000 ms."+sandboxDescription(session) {
		t.Fatalf("parent tool_smith description = %q", parent)
	}
}

func tweakedManifestOf(t *testing.T, path string, tweak func(tool map[string]any)) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	for _, tool := range document["tools"].([]any) {
		tweak(tool.(map[string]any))
	}
	if data, err = json.Marshal(document); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), filepath.Base(path))
	if err := os.WriteFile(target, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return target
}

func TestBuildCatalogRejectsAnUnknownDescriptionToken(t *testing.T) {
	for _, id := range []string{readImageToolID, loadToolID, execToolID, extensionTranscriptsToolID, subagentToolID, profileMessageToolID} {
		t.Run(id, func(t *testing.T) {
			paths := tweakedManifests(t, func(tool map[string]any) {
				if tool["id"] == id {
					tool["description"] = "has an unknown {{bogus}} token"
				}
			})
			config := templatedConfig(t, paths)
			_, err := BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
			var configError *sessionfs.ConfigError
			if !errors.As(err, &configError) || !strings.HasPrefix(err.Error(), "setting.json: ") || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "{{bogus}}") {
				t.Fatalf("err = %v (%T)", err, err)
			}
		})
	}
}

// The schema a constructor built for profile_message goes through the same substitution, without
// scanning the description that carries the profile list (subagent substitutes in its constructor).
func TestApplyToolSchemaParamsSubstitutesAConstructorSchema(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "setting.json"}
	schema := json.RawMessage(`{"type":"object","properties":{"wait_ms":{"type":"integer","minimum":0,"description":"At most {{max_wait_ms}} ms."}},"additionalProperties":false}`)
	got, err := applyToolSchemaParams(config, subagentToolID, schema)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"additionalProperties":false,"properties":{"wait_ms":{"description":"At most 120000 ms.","minimum":0,"type":"integer"}},"type":"object"}`
	if string(got) != want {
		t.Fatalf("schema = %s", got)
	}
	if _, err := applyToolSchemaParams(config, readImageToolID, schema); err == nil || !strings.Contains(err.Error(), "{{max_wait_ms}}") {
		t.Fatalf("a token the tool has no value for: %v", err)
	}
}

// requireSubstitutedSubagentSchema fails unless a subagent schema says wait and has no token left.
func requireSubstitutedSubagentSchema(t *testing.T, label string, schema json.RawMessage, wait string) {
	t.Helper()
	if text := string(schema); strings.Contains(text, "{{") || !strings.Contains(text, "(at most "+wait+" ms)") {
		t.Fatalf("%s subagent schema = %s, want it substituted with %s", label, text, wait)
	}
}

// The subagent schema a nesting child is offered is the substituted one: BuildCatalog passes the
// session's async max_wait_ms into the constructor, which substitutes before the tool keeps the
// copy that child catalogs carry.
func TestBuildCatalogSubstitutesTheNestedSubagentSchema(t *testing.T) {
	nester := nestingAgent("nester", "subagent")
	subagent := subagentSettings(nester)
	subagent.MaxDepth = 2
	subagent.StorageDir = t.TempDir()
	async := asyncmgr.DefaultConfig()
	async.MaxWaitMs, async.DefaultWaitMs = 45000, 45000
	config := sessionfs.SessionConfig{
		SettingPath:         filepath.Join(t.TempDir(), "setting.json"),
		ToolDefinitionPaths: []string{sampleManifestPath("native", "async"), sampleManifestPath("native", "subagent")},
		NativeSubagent:      &subagent,
		NativeAsync:         &sessionfs.NativeAsyncSettings{Config: async},
		StoragePaths:        sessionfs.SessionStoragePaths{ToolStorage: t.TempDir()},
	}
	launcher := &fakeLauncher{}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Launcher: launcher})
	if err != nil {
		t.Fatal(err)
	}
	requireSubstitutedSubagentSchema(t, "owner", builtDefinition(t, catalog, "subagent").InputSchema, "45000")
	subagentCall(t, catalog, `{"task":"x","agent":"nester"}`)
	if len(launcher.requests) == 0 {
		t.Fatal("the nester did not run")
	}
	requireSubstitutedSubagentSchema(t, "nested", builtDefinition(t, launcher.requests[0].Tools, "subagent").InputSchema, "45000")
}

// A subagent tool built outside BuildCatalog substitutes the async default, in the tool it returns
// and in the copy a nesting child is offered.
func TestDirectSubagentToolSubstitutesTheDefaultWait(t *testing.T) {
	settings := subagentSettings(nestingAgent("nester", "subagent"))
	settings.MaxDepth = 2
	settings.StorageDir = t.TempDir()
	mcp := NewSubagentMCP(sessionfs.HooksSettings{}, "")
	owner, err := newSubagentToolDescribed(settings, nil, nil, nil, &fakeLauncher{}, mcp, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wait := formatInt(asyncmgr.DefaultConfig().MaxWaitMs)
	requireSubstitutedSubagentSchema(t, "owner", owner.Definition.InputSchema, wait)
	requireSubstitutedSubagentSchema(t, "nested", mcp.tool.nestedSelf().Definition.InputSchema, wait)
}

// requireOptionalPropertiesDefinition accepts the schema without sandbox and the schema without
// model and sandbox, and refuses anything else; the schema that took block_ms is no longer known.
func TestRequireOptionalPropertiesDefinitionAcceptsTheOlderForms(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "setting.json"}
	for name, properties := range map[string][]optionalProperty{
		"full":                      {{subagentModelProperty, true}, {subagentSandboxProperty, true}},
		"without sandbox":           {{subagentModelProperty, true}, {subagentSandboxProperty, false}},
		"without model and sandbox": {{subagentModelProperty, false}, {subagentSandboxProperty, false}},
	} {
		file := tools.Definition{ID: subagentToolID, Source: "native", Name: "subagent", Description: "mine", InputSchema: optionalPropertiesSchema(subagentInputSchema, properties)}
		got, err := requireOptionalPropertiesDefinition(config, map[string]tools.Definition{subagentToolID: file}, "subagent", subagentToolID, subagentInputSchema, subagentModelProperty, subagentSandboxProperty)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Description != "mine" {
			t.Fatalf("%s: the definition lost its description: %q", name, got.Description)
		}
	}
	renamed := json.RawMessage(strings.Replace(string(subagentInputSchema), `"wait_ms"`, `"block_ms"`, 1))
	for name, schema := range map[string]json.RawMessage{
		"block_ms":  renamed,
		"unrelated": json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	} {
		other := tools.Definition{ID: subagentToolID, Source: "native", Name: "subagent", InputSchema: schema}
		_, err := requireOptionalPropertiesDefinition(config, map[string]tools.Definition{subagentToolID: other}, "subagent", subagentToolID, subagentInputSchema, subagentModelProperty, subagentSandboxProperty)
		if err == nil || !strings.Contains(err.Error(), "sample/tools/native/subagent.json") {
			t.Fatalf("%s schema: %v", name, err)
		}
	}
}
