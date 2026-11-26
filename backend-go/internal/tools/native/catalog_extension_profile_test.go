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
	*fakeProfileInspector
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
	catalog, actions, _ := buildExtensionProfileCatalogWith(t, config, set)
	return catalog, actions
}

// buildExtensionProfileCatalogWith is buildExtensionProfileCatalog that also returns the inspector
// profile_info reads, which answers a profile of 7 context tokens.
func buildExtensionProfileCatalogWith(t *testing.T, config sessionfs.SessionConfig, set *tools.LazySet) (*tools.Catalog, *fakeProfileActions, *fakeProfileInspector) {
	t.Helper()
	tokens := int64(7)
	actions := &fakeProfileActions{tokens: &tokens}
	inspector := &fakeProfileInspector{inspection: ProfileInspection{Workspace: "main", Session: "demo", Profile: "dev/coder", Status: ProfileStatusRunning, ContextTokens: &tokens}}
	messenger := profileInfoMessenger{&fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}, actions, inspector}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}, Messenger: messenger, Lazy: set})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	return catalog, actions, inspector
}

const profileInfoSummaryCall = `{"profile":"demo/dev/coder"}`

// profileInfoSummaryOutput is what profileInfoSummaryCall answers through the catalog's inspector.
const profileInfoSummaryOutput = `{"error":"profile_detail_unavailable","msg":"full detail is only for your own profile"}` + "\n" +
	"profile: \"dev/coder\"\nsession: \"demo\"\nworkspace: \"main\"\nstatus: \"running\"\ncurrent input tokens: 7\n"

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
	if summary := tools.LazySummary(definition.Description, schemaLazySummaryBytes(t)); summary != "Inspect a profile or sub-agent run: yours in full, others as a summary." {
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
	catalog, _, inspector := buildExtensionProfileCatalogWith(t, extensionProfileConfig(t, nil), nil)
	row, found := routeRow(catalog, "profile_info")
	if !found || row.ID != extensionProfileInfoToolID || row.Source != "extension" || row.Lazy {
		t.Fatalf("route row = %+v (found %v)", row, found)
	}
	if out := functionCallOutput(t, executeNamedCall(t, catalog, "profile_info", profileInfoSummaryCall)); out != profileInfoSummaryOutput {
		t.Fatalf("an eager call = %s", out)
	}
	if len(inspector.requests) != 1 || inspector.requests[0].Address != "demo/dev/coder" || inspector.requests[0].Execution.SessionKey != testSessionKey {
		t.Fatalf("inspections = %+v", inspector.requests)
	}
	// An argument the schema does not know is ignored and named under ignored, on a success.
	inspector.inspection = ownProfileInspection()
	out := functionCallOutput(t, executeNamedCall(t, catalog, "profile_info", `{"profile":"demo/dev/coder","action":"info"}`))
	if !strings.Contains(out, `"ignored":["action"]`) || !strings.Contains(out, "cwd: \"/work\"\n") || len(inspector.requests) != 2 || inspector.requests[1].Address != "demo/dev/coder" {
		t.Fatalf("a call with an unknown argument = %s (%d inspections)", out, len(inspector.requests))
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
	if listing := executeNamedCall(t, catalog, "load_tool", `{}`); !strings.Contains(listing, "profile_info — Inspect a profile or sub-agent run: yours in full, others as a summary.") {
		t.Fatalf("load_tool does not list profile_info:\n%s", listing)
	}
	if direct := executeNamedCall(t, catalog, "profile_info", profileInfoSummaryCall); !strings.Contains(direct, "lazy_tool_not_loaded") {
		t.Fatalf("a direct call of the lazy tool ran: %s", direct)
	}
	eager, _ := buildExtensionProfileCatalog(t, extensionProfileConfig(t, nil), nil)
	via := functionCallOutput(t, executeThroughLoadTool(t, catalog, "profile_info", profileInfoSummaryCall))
	if want := functionCallOutput(t, executeNamedCall(t, eager, "profile_info", profileInfoSummaryCall)); via != want || via != profileInfoSummaryOutput {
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

// Through load_tool, a key the load_tool call itself had stripped is the outer call's, not
// profile_info's: the inner call runs and does not name it. An unknown key of the inner arguments
// is ignored and named by the inner call, and a wrong type is refused before anything is
// inspected.
func TestLazyProfileInfoTellsOuterFromInnerUnknownKeys(t *testing.T) {
	config := extensionProfileConfig(t, []string{"profile_info"})
	catalog, _, inspector := buildExtensionProfileCatalogWith(t, config, tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil))
	outer := functionCallOutput(t, executeNamedCall(t, catalog, "load_tool", `{"run":"profile_info","arguments":`+profileInfoSummaryCall+`,"bogus":1}`))
	if outer != profileInfoSummaryOutput || len(inspector.requests) != 1 {
		t.Fatalf("an outer unknown key = %s (%d inspections)", outer, len(inspector.requests))
	}
	inspector.inspection = ownProfileInspection()
	for arguments, ignored := range map[string]string{
		`{"path":"demo/dev/coder"}`:                  `"ignored":["path"]`,
		`{"profile":"demo/dev/coder","section":"x"}`: `"ignored":["section"]`,
	} {
		out := functionCallOutput(t, executeThroughLoadTool(t, catalog, "profile_info", arguments))
		if !strings.Contains(out, ignored) || !strings.Contains(out, "cwd: ") {
			t.Errorf("%s through load_tool = %s, want %s", arguments, out, ignored)
		}
	}
	inspections := len(inspector.requests)
	for _, arguments := range []string{`{"profile":5}`, `{"profile":null}`, `{"subagent":5}`} {
		out := functionCallOutput(t, executeThroughLoadTool(t, catalog, "profile_info", arguments))
		if !strings.Contains(out, `"error":"validation_failed"`) {
			t.Errorf("%s through load_tool = %s, want validation_failed", arguments, out)
		}
	}
	if len(inspector.requests) != inspections {
		t.Fatalf("a refused nested call was inspected: %+v", inspector.requests)
	}
	both := functionCallOutput(t, executeNamedCall(t, catalog, "load_tool", `{"run":"profile_info","arguments":{"cursor":"c"},"bogus":1}`))
	if !strings.Contains(both, `"ignored":["cursor"]`) || strings.Contains(both, "bogus") {
		t.Fatalf("outer and inner unknown keys = %s", both)
	}
	// A batch item is the same target call: the batch call's own key is not the item's, the
	// item's is named by the item.
	batch := functionCallOutput(t, executeNamedCall(t, catalog, "load_tool", `{"items":[{"run":"profile_info","arguments":`+profileInfoSummaryCall+`},{"run":"profile_info","arguments":{"cursor":"c"}}],"bogus":1}`))
	if !strings.Contains(batch, "cwd: ") || !strings.Contains(batch, `cursor`) || strings.Contains(batch, `bogus`) {
		t.Fatalf("a batch = %s", batch)
	}
}

// The catalog wires the messenger's caller checker: a remote read is admitted by it, eager and
// through load_tool, before the session's remotes are consulted, and nothing is inspected.
func TestProfileInfoRemoteReadIsAdmittedByTheMessengersCallerCheck(t *testing.T) {
	for _, lazy := range [][]string{nil, {"profile_info"}} {
		config := extensionProfileConfig(t, lazy)
		var set *tools.LazySet
		if lazy != nil {
			set = tools.NewLazySet(lazy, 256, nil)
		}
		catalog, _, inspector := buildExtensionProfileCatalogWith(t, config, set)
		run := func(arguments string) string {
			if lazy != nil {
				return functionCallOutput(t, executeThroughLoadTool(t, catalog, "profile_info", arguments))
			}
			return functionCallOutput(t, executeNamedCall(t, catalog, "profile_info", arguments))
		}
		remoteCall := `{"profile":"remote:peer/main/review/reviewer"}`
		inspector.callerErr = &ProfileInspectionError{Class: ProfileInspectionNoCaller}
		if out := run(remoteCall); !strings.Contains(out, `"error":"profile_caller_unknown"`) {
			t.Fatalf("lazy %v: a refused caller = %s", lazy, out)
		}
		inspector.callerErr = nil
		if out := run(remoteCall); !strings.Contains(out, `"error":"remote_disabled"`) {
			t.Fatalf("lazy %v: an admitted caller without remotes = %s", lazy, out)
		}
		checks := inspector.callerChecks()
		if len(checks) != 2 || checks[0].SessionKey != testSessionKey || len(inspector.requests) != 0 {
			t.Fatalf("lazy %v: caller checks %+v, inspections %d", lazy, checks, len(inspector.requests))
		}
	}
}

// A call with subagent runs the sub-agent inspection, eager and through load_tool: an unknown key
// is ignored and named under ignored, the run's facts are returned, and no profile is inspected.
func TestProfileInfoSubagentCallIgnoresUnknownKeys(t *testing.T) {
	config := extensionProfileConfig(t, []string{"profile_info"})
	catalog, _, inspector := buildExtensionProfileCatalogWith(t, config, tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil))
	inspector.subagent = ownSubagentInspection()
	want := renderSubagentInspection(inspector.subagent, 16384).Body
	const arguments = `{"profile":"demo/dev/coder","subagent":"sub_0123abcd","path":"x"}`
	for name, out := range map[string]string{
		"load_tool": functionCallOutput(t, executeThroughLoadTool(t, catalog, "profile_info", arguments)),
		"eager":     functionCallOutput(t, executeNamedCall(t, buildEagerProfileInfo(t), "profile_info", arguments)),
	} {
		if !strings.Contains(out, `"ignored":["path"]`) || !strings.Contains(out, want) {
			t.Errorf("%s = %s, want ignored path and the run's facts", name, out)
		}
	}
	if len(inspector.requests) != 0 || len(inspector.subagentRequests) != 1 || inspector.subagentRequests[0].Subagent != "sub_0123abcd" || inspector.subagentRequests[0].Profile != "demo/dev/coder" {
		t.Fatalf("inspections: %d profile, %+v", len(inspector.requests), inspector.subagentRequests)
	}
}

// buildEagerProfileInfo is an eager catalog whose inspector answers a sub-agent run.
func buildEagerProfileInfo(t *testing.T) *tools.Catalog {
	t.Helper()
	catalog, _, inspector := buildExtensionProfileCatalogWith(t, extensionProfileConfig(t, nil), nil)
	inspector.subagent = ownSubagentInspection()
	return catalog
}
