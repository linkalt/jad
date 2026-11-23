package native

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var sampleExtensionProfileInfoManifest = filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "profile_info.json")

// profileInfoMessenger is the messenger of these tests: the fake profile_message messenger with the profile
// port, which the catalog reads through ProfileMessenger.
type profileInfoMessenger struct {
	*fakeMessenger
	*fakeProfileActions
}

func extensionProfileConfig(t *testing.T, lazy []string) sessionfs.SessionConfig {
	t.Helper()
	settings := profileInfoTestSettings()
	return sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		Profile:              "main",
		Profiles:             []string{"main"},
		ToolDefinitionPaths:  []string{sampleExtensionProfileInfoManifest, sampleLoadToolManifest},
		ExtensionProfileInfo: &settings,
		NativeLoadTool:       &sessionfs.NativeLoadToolSettings{Lazy: lazy, SummaryBytes: 256, LoadMax: 16},
	}
}

func buildExtensionProfileCatalog(t *testing.T, config sessionfs.SessionConfig, set *tools.LazySet) (*tools.Catalog, *fakeProfileActions) {
	t.Helper()
	tokens := int64(7)
	actions := &fakeProfileActions{tokens: &tokens}
	messenger := profileInfoMessenger{&fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}, actions}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}, Messenger: messenger, Lazy: set})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	return catalog, actions
}

const profileInfoSummaryCall = `{"path":"profile:demo/dev/coder"}`

// The sample manifest is the in-code definition: the schema equals, the description is the same text,
// and the lazy summary is its first line. The schema and the description stay within their budget.
func TestExtensionProfileInfoManifestMatchesTheGoDefinition(t *testing.T) {
	definitions, err := loadDefinitions([]string{sampleExtensionProfileInfoManifest})
	if err != nil {
		t.Fatal(err)
	}
	definition := definitions[extensionProfileInfoToolID]
	if definition.Name != "profile_info" || definition.Source != "extension" {
		t.Fatalf("definition = %+v", definition)
	}
	if same, err := sameJSON(definition.InputSchema, profileInfoInputSchema); err != nil || !same {
		t.Fatalf("manifest inputSchema differs from the Go schema (%v)", err)
	}
	if definition.Description != profileInfoDescription {
		t.Fatalf("manifest description differs from the Go one:\n%q\n%q", definition.Description, profileInfoDescription)
	}
	if summary := tools.LazySummary(definition.Description, schemaLazySummaryBytes(t)); summary != "Inspect profiles and agent definitions; no arguments returns your summary." {
		t.Fatalf("lazy summary = %q", summary)
	}
	var minified bytes.Buffer
	if err := json.Compact(&minified, definition.InputSchema); err != nil {
		t.Fatal(err)
	}
	if size := minified.Len() + len(definition.Description); size > 1300 {
		t.Fatalf("profile_info schema and description are %d bytes, budget 1300", size)
	}
}

func TestBuildCatalogLoadsProfileInfoFromTheSampleManifest(t *testing.T) {
	catalog, _ := buildExtensionProfileCatalog(t, extensionProfileConfig(t, nil), nil)
	row, found := routeRow(catalog, "profile_info")
	if !found || row.ID != extensionProfileInfoToolID || row.Source != "extension" || row.Lazy {
		t.Fatalf("route row = %+v (found %v)", row, found)
	}
	if out := functionCallOutput(t, executeNamedCall(t, catalog, "profile_info", profileInfoSummaryCall)); out != "{}\n"+`{"path":"profile:demo/dev/coder","context_tokens":7}` {
		t.Fatalf("an eager call = %s", out)
	}
	// An argument the schema does not know is ignored and named; the tool still runs.
	if out := functionCallOutput(t, executeNamedCall(t, catalog, "profile_info", `{"path":"profile:demo/dev/coder","action":"info"}`)); out != `{"ignored":["action"]}`+"\n"+`{"path":"profile:demo/dev/coder","context_tokens":7}` {
		t.Fatalf("a call with an unknown argument = %s", out)
	}
}

func TestExtensionProfileInfoNeedsItsDefinition(t *testing.T) {
	for _, paths := range [][]string{nil, {sampleLoadToolManifest}} {
		config := extensionProfileConfig(t, nil)
		config.ToolDefinitionPaths = paths
		if paths == nil {
			config.NativeLoadTool = nil
		}
		_, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}})
		if want := "tools.extension.profile_info is configured but extension.profile_info is missing from tool_definition_paths"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("paths %v: err %v, want %q", paths, err, want)
		}
	}
}

// Named lazy, profile_info is not sent to the model, is a lazy route row listed by load_tool with its
// first line, refuses a direct call, and runs through load_tool the way the eager form runs.
func TestLazyProfileInfoRunsThroughLoadTool(t *testing.T) {
	config := extensionProfileConfig(t, []string{"profile_info"})
	catalog, _ := buildExtensionProfileCatalog(t, config, tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil))
	if names := responseToolNames(t, catalog); slices.Contains(names, "profile_info") || !slices.Contains(names, "load_tool") {
		t.Fatalf("response tools = %v", names)
	}
	row, found := routeRow(catalog, "profile_info")
	if !found || !row.Lazy || row.ID != extensionProfileInfoToolID {
		t.Fatalf("route row = %+v (found %v)", row, found)
	}
	if listing := executeNamedCall(t, catalog, "load_tool", `{}`); !strings.Contains(listing, "profile_info — Inspect profiles and agent definitions; no arguments returns your summary.") {
		t.Fatalf("load_tool does not list profile_info:\n%s", listing)
	}
	if direct := executeNamedCall(t, catalog, "profile_info", profileInfoSummaryCall); !strings.Contains(direct, "lazy_tool_not_loaded") {
		t.Fatalf("a direct call of the lazy tool ran: %s", direct)
	}
	eager, _ := buildExtensionProfileCatalog(t, extensionProfileConfig(t, nil), nil)
	via := functionCallOutput(t, executeThroughLoadTool(t, catalog, "profile_info", profileInfoSummaryCall))
	if want := functionCallOutput(t, executeNamedCall(t, eager, "profile_info", profileInfoSummaryCall)); via != want || !strings.Contains(via, `"context_tokens":7`) {
		t.Fatalf("load_tool run = %s, eager = %s", via, want)
	}
}

// profile_info is ReadOnly: a plan-mode run keeps it.
func TestProfileInfoIsKeptInPlanMode(t *testing.T) {
	catalog, _ := buildExtensionProfileCatalog(t, extensionProfileConfig(t, nil), nil)
	plan, err := catalog.PlanMode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Has("profile_info") {
		t.Fatal("plan mode dropped profile_info")
	}
}

// The catalog hands profile_info the configured agents and the session's tools.deny, so an agent's
// effective tools carry the session deny first (D16). The tool is built before the subagent tool, so
// this reads the settings and not a built tool.
func TestBuildCatalogGivesProfileInfoTheAgentsAndTheSessionDeny(t *testing.T) {
	config := extensionProfileConfig(t, nil)
	config.ToolDefinitionPaths = append(config.ToolDefinitionPaths, filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "subagent.json"))
	config.ProfileTools = sessionfs.ProfileToolSettings{Restricted: true, Deny: []string{"web_search"}}
	reader := agentNamed("reader")
	reader.Description, reader.DenyTools = "Reads code", []string{"exec"}
	config.NativeSubagent = &sessionfs.NativeSubagentSettings{ResultMaxBytes: 1024, MaxConcurrent: 2, ListMaxBytes: 4096, KeepFinished: 10, MaxQueued: 4, StorageDir: t.TempDir(), MaxDepth: 1, Agents: []sessionfs.NativeSubagentAgent{reader}}
	catalog, _ := buildExtensionProfileCatalog(t, config, nil)
	out := functionCallOutput(t, executeNamedCall(t, catalog, "profile_info", `{"path":"agent:reader","section":"effective"}`))
	if !strings.Contains(out, `"tools":{"deny":["web_search","exec"]}`) {
		t.Fatalf("effective = %s", out)
	}
	if out := functionCallOutput(t, executeNamedCall(t, catalog, "profile_info", `{"path":"agent:reader"}`)); !strings.Contains(out, `"description":"Reads code"`) {
		t.Fatalf("summary = %s", out)
	}
}
