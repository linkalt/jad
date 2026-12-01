package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/catalog"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// modelsSettings is a subagent section with model_choice on and three shared models: two of
// category openai, one of cheap.
func modelsSettings() sessionfs.NativeSubagentSettings {
	settings := subagentSettings(agentNamed("explore"))
	settings.ModelChoice = true
	settings.ProfileModels = map[string]string{"openai/b": "/m/openai/b.json", "openai/a": "/m/openai/a.json", "cheap/c": "/m/cheap/c.json"}
	return settings
}

// A call's models narrow the profile's shared models with profile selectors; without model the
// first selected ID in sorted order runs, and the run records that choice.
func TestSubagentModelsPickTheFirstSelectedModel(t *testing.T) {
	for name, c := range map[string]struct{ arguments, model, path string }{
		"one file":           {`{"task":"x","models":["cheap/c"]}`, "cheap/c", "/m/cheap/c.json"},
		"category":           {`{"task":"x","models":["openai"]}`, "openai/a", "/m/openai/a.json"},
		"several, any order": {`{"task":"x","models":["openai/b","cheap"]}`, "cheap/c", "/m/cheap/c.json"},
		"all":                {`{"task":"x","models":["*"]}`, "cheap/c", "/m/cheap/c.json"},
		"model among them":   {`{"task":"x","models":["openai"],"model":"openai/b"}`, "openai/b", "/m/openai/b.json"},
	} {
		launcher := &fakeLauncher{}
		catalog, _ := buildSubagentCatalogV2(t, modelsSettings(), launcher, readOnlyTool("read"))
		if out := subagentCall(t, catalog, c.arguments); !strings.Contains(out, "found it") {
			t.Fatalf("%s: the run did not finish:\n%s", name, out)
		}
		request := lastRequest(t, launcher)
		if request.Agent.Model != c.model || request.Agent.ModelPath != c.path || request.Agent.ReasoningEffort != "" {
			t.Fatalf("%s: agent model %q path %q effort %q, want %q %q", name, request.Agent.Model, request.Agent.ModelPath, request.Agent.ReasoningEffort, c.model, c.path)
		}
		if request.Caller.ModelChoice != c.model {
			t.Fatalf("%s: the run records model choice %q, want %q", name, request.Caller.ModelChoice, c.model)
		}
	}
}

// Without models a call is what it was: the agent's model, or the one model names among the
// profile's models.
func TestSubagentWithoutModelsKeepsTheModelRules(t *testing.T) {
	launcher := &fakeLauncher{}
	catalog, _ := buildSubagentCatalogV2(t, modelsSettings(), launcher, readOnlyTool("read"))
	subagentCall(t, catalog, `{"task":"x"}`)
	if request := lastRequest(t, launcher); request.Agent.Model != "" || request.Agent.ModelPath != "" || request.Caller.ModelChoice != "" {
		t.Fatalf("a call without a model changed the agent's: %+v %q", request.Agent, request.Caller.ModelChoice)
	}
	subagentCall(t, catalog, `{"task":"x","model":"openai/b"}`)
	if request := lastRequest(t, launcher); request.Agent.ModelPath != "/m/openai/b.json" || request.Caller.ModelChoice != "openai/b" {
		t.Fatalf("model alone: %+v %q", request.Agent, request.Caller.ModelChoice)
	}
}

// Every refusal of models is model_unavailable and starts no run.
func TestSubagentModelsRefusals(t *testing.T) {
	for name, c := range map[string]struct{ arguments, text string }{
		"empty":             {`{"task":"x","models":[]}`, "models selects no model"},
		"repeated":          {`{"task":"x","models":["openai","openai"]}`, `models[1] repeats \"openai\"`},
		"bad selector":      {`{"task":"x","models":["openai/"]}`, "models: selector"},
		"padded selector":   {`{"task":"x","models":[" openai"]}`, "models: selector"},
		"not offered":       {`{"task":"x","models":["anthropic"]}`, `models: model \"anthropic\" is not available here`},
		"model not in them": {`{"task":"x","models":["openai"],"model":"cheap/c"}`, "Model cheap/c is not one models selects"},
		"unknown model":     {`{"task":"x","models":["openai"],"model":"openai/z"}`, "Model openai/z is not one models selects"},
	} {
		launcher := &fakeLauncher{}
		catalog, _ := buildSubagentCatalogV2(t, modelsSettings(), launcher, readOnlyTool("read"))
		out := subagentCall(t, catalog, c.arguments)
		if !strings.Contains(out, "model_unavailable") || !strings.Contains(out, c.text) {
			t.Fatalf("%s: got\n%s", name, out)
		}
		if len(launcher.requests) != 0 {
			t.Fatalf("%s: a run started", name)
		}
	}
	// A profile that offers sub-agents no model has none to select.
	settings := modelsSettings()
	settings.ProfileModels = nil
	launcher := &fakeLauncher{}
	catalog, _ := buildSubagentCatalogV2(t, settings, launcher, readOnlyTool("read"))
	if out := subagentCall(t, catalog, `{"task":"x","models":["*"]}`); !strings.Contains(out, noSubagentModelChoice) || len(launcher.requests) != 0 {
		t.Fatalf("no models offered:\n%s", out)
	}
}

// The loader's offer keeps each model's scope: a scope prefix picks only an offered model, so a
// selector cannot reach the entry of another scope the profile did not offer.
func TestSubagentModelsNarrowOnlyTheOfferedEntries(t *testing.T) {
	settings := modelsSettings()
	settings.ProfileModels = map[string]string{"openai/a": "/g/openai/a.json", "cheap/c": "/w/cheap/c.json"}
	settings.ProfileModelOffer = catalog.FromEntries("model", []catalog.Entry{
		{Category: "openai", Name: "a", Path: "/g/openai/a.json", Scope: catalog.ScopeGlobal},
		{Category: "cheap", Name: "c", Path: "/w/cheap/c.json", Scope: catalog.ScopeWorkspace},
	})
	launcher := &fakeLauncher{}
	cat, _ := buildSubagentCatalogV2(t, settings, launcher, readOnlyTool("read"))
	subagentCall(t, cat, `{"task":"x","models":["global:openai"]}`)
	if request := lastRequest(t, launcher); request.Agent.ModelPath != "/g/openai/a.json" {
		t.Fatalf("global:openai picked %q", request.Agent.ModelPath)
	}
	subagentCall(t, cat, `{"task":"x","models":["workspace:*"]}`)
	if request := lastRequest(t, launcher); request.Agent.ModelPath != "/w/cheap/c.json" {
		t.Fatalf("workspace:* picked %q", request.Agent.ModelPath)
	}
	before := len(launcher.requests)
	for _, selector := range []string{"workspace:openai/a", "profile:*", "global:cheap"} {
		out := subagentCall(t, cat, `{"task":"x","models":["`+selector+`"]}`)
		if !strings.Contains(out, "model_unavailable") || len(launcher.requests) != before {
			t.Fatalf("%s reached a model the profile does not offer:\n%s", selector, out)
		}
	}
}

// A model ID with an effort keeps its effort check under models.
func TestSubagentModelsKeepTheEffortCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.json")
	if err := os.WriteFile(path, []byte(`{"provider":"openai","model":"m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := modelsSettings()
	settings.ProfileModels = map[string]string{"openai/a": path}
	launcher := &fakeLauncher{}
	catalog, _ := buildSubagentCatalogV2(t, settings, launcher, readOnlyTool("read"))
	if out := subagentCall(t, catalog, `{"task":"x","models":["openai"],"model":"openai/a@turbo"}`); !strings.Contains(out, "model_unavailable") || len(launcher.requests) != 0 {
		t.Fatalf("an effort the model does not offer was not refused:\n%s", out)
	}
}

// With model_choice off the tool has no models argument: one a call still sends is ignored and
// reported, and the run is the one the call would start without it.
func TestSubagentModelsIsIgnoredWithModelChoiceOff(t *testing.T) {
	settings := modelsSettings()
	settings.ModelChoice = false
	launcher := &fakeLauncher{}
	catalog, tool := buildSubagentCatalogV2(t, settings, launcher, readOnlyTool("read"))
	if strings.Contains(string(tool.Definition.InputSchema), `"models"`) {
		t.Fatalf("the schema offers models with model_choice off: %s", tool.Definition.InputSchema)
	}
	out := subagentCall(t, catalog, `{"task":"x","models":["openai"]}`)
	if !strings.Contains(out, "found it") || !strings.Contains(out, `"ignored":[`) || !strings.Contains(out, `"models"`) {
		t.Fatalf("models was not ignored:\n%s", out)
	}
	if request := lastRequest(t, launcher); request.Agent.ModelPath != "" || request.Caller.ModelChoice != "" {
		t.Fatalf("an ignored models chose a model: %+v", request.Agent)
	}
	on := modelsSettings()
	_, onTool := buildSubagentCatalogV2(t, on, &fakeLauncher{}, readOnlyTool("read"))
	if !strings.Contains(string(onTool.Definition.InputSchema), `"models"`) {
		t.Fatalf("the schema has no models with model_choice on: %s", onTool.Definition.InputSchema)
	}
}

// A remote agent runs on its remote's model, so models is refused before any request.
func TestRemoteAgentRefusesModels(t *testing.T) {
	res, refused := refuseRemoteChoices("c", map[string]any{"models": []any{"openai"}})
	if !refused || res.Error != "model_unavailable" || !strings.Contains(res.Msg, "leave models out") {
		t.Fatalf("models on a remote agent: refused %v, %+v", refused, res)
	}
	if _, refused := refuseRemoteChoices("c", map[string]any{"task": "x"}); refused {
		t.Fatal("a call without choices was refused")
	}
}

// A resume takes models as it takes model: the new run runs on the selected model.
func TestResumeTakesModels(t *testing.T) {
	root := t.TempDir()
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	settings := modelsSettings()
	settings.StorageDir, settings.PersistRuns = root, true
	parent := withExecutors(t, readOnlyTool("read"))
	launcher := transcribingLauncher(t, root)
	tool, err := NewSubagentToolWithManager(settings, parent, launcher, nil, manager)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog(append(parent, tool))
	if err != nil {
		t.Fatal(err)
	}
	id := finishedSource(t, catalog, manager, testSessionKey)
	out := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more","models":["openai/b"]}`)
	if v2HeadOf(t, out)["resumed_from"] != id {
		t.Fatalf("the resume did not run:\n%s", out)
	}
	if request := lastRequest(t, launcher); request.Agent.ModelPath != "/m/openai/b.json" || request.Caller.ModelChoice != "openai/b" {
		t.Fatalf("the resumed run's model: %+v", request.Agent)
	}
	if out := resumeCall(t, catalog, testSessionKey, `{"resume":"`+id+`","task":"more","models":["nope"]}`); !strings.Contains(out, "model_unavailable") {
		t.Fatalf("a resume with a bad selector:\n%s", out)
	}
}

// A definition file with the subagent schema from before models (the full one, and the one
// without sandbox) still loads, and the tool offers models all the same; any other schema is
// still refused.
func TestSubagentDefinitionFromBeforeModelsStillLoads(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "setting.json"}
	without := []optionalProperty{{subagentModelsProperty, false}}
	previous := optionalPropertiesSchema(subagentInputSchema, without)
	previousWithoutSandbox := optionalPropertiesSchema(optionalPropertiesSchema(subagentInputSchema, []optionalProperty{{subagentModelProperty, true}, {subagentSandboxProperty, false}}), without)
	for name, schema := range map[string]json.RawMessage{"previous": previous, "previous without sandbox": previousWithoutSandbox} {
		file := tools.Definition{ID: subagentToolID, Source: "native", Name: "subagent", Description: "mine", InputSchema: schema}
		got, err := requireOptionalPropertiesDefinition(config, map[string]tools.Definition{subagentToolID: file}, "subagent", subagentToolID, subagentInputSchema, subagentModelProperty, subagentSandboxProperty, subagentModelsProperty)
		if err != nil || got.Description != "mine" {
			t.Fatalf("%s: %v %q", name, err, got.Description)
		}
		// Without later lines (profile_message) the same schema is not known.
		if _, err := requireOptionalPropertiesDefinition(config, map[string]tools.Definition{subagentToolID: file}, "subagent", subagentToolID, subagentInputSchema, subagentModelProperty, subagentSandboxProperty); err == nil {
			t.Fatalf("%s: accepted without naming models as a later line", name)
		}
	}
	for name, schema := range map[string]string{
		"models without model": strings.Replace(string(subagentInputSchema), `
    "model":{"type":"string","description":"Model ID for this run, optionally @<effort>: one listed below. Omit for the agent's model, else the session default."},`, "", 1),
		"changed previous": strings.Replace(string(previous), `"minLength":1`, `"minLength":2`, 1),
	} {
		file := tools.Definition{ID: subagentToolID, Source: "native", Name: "subagent", InputSchema: json.RawMessage(schema)}
		if _, err := requireOptionalPropertiesDefinition(config, map[string]tools.Definition{subagentToolID: file}, "subagent", subagentToolID, subagentInputSchema, subagentModelProperty, subagentSandboxProperty, subagentModelsProperty); err == nil || !strings.Contains(err.Error(), "inputSchema must exactly match") {
			t.Fatalf("%s: %v", name, err)
		}
	}

	// Through the catalog: the previous file loads and the tool the model sees has models.
	directory := t.TempDir()
	path := filepath.Join(directory, "subagent.json")
	document, _ := json.Marshal(map[string]any{"tools": []map[string]any{{"id": subagentToolID, "source": "native", "name": "subagent", "description": "subagent tool", "inputSchema": previous}}})
	if err := os.WriteFile(path, document, 0o600); err != nil {
		t.Fatal(err)
	}
	subagent := modelsSettings()
	subagent.StorageDir, subagent.MaxDepth = t.TempDir(), 1
	built, err := BuildCatalogWith(sessionfs.SessionConfig{SettingPath: filepath.Join(directory, "setting.json"), ToolDefinitionPaths: []string{path}, NativeSubagent: &subagent}, CatalogDeps{Launcher: &fakeLauncher{}})
	if err != nil {
		t.Fatalf("the definition file from before models was refused: %v", err)
	}
	found := false
	for _, definition := range built.Definitions() {
		if definition.Name == "subagent" {
			found = strings.Contains(string(definition.InputSchema), `"models"`)
		}
	}
	if !found {
		t.Fatal("the subagent tool built from the previous definition file offers no models")
	}
}
