package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var sampleExtensionProfileActionManifest = filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "profile_action.json")

func profileActionTestSettings() sessionfs.ExtensionProfileActionSettings {
	return sessionfs.ExtensionProfileActionSettings{AllowOtherSessions: true, AllowOtherProfiles: true}
}

type profileActionFixture struct {
	list    *listFixture
	actions *fakeProfileActions
	tool    tools.Tool
}

func newProfileActionFixture(t *testing.T, settings sessionfs.ExtensionProfileActionSettings) *profileActionFixture {
	t.Helper()
	f := &profileActionFixture{list: newListFixture(t), actions: &fakeProfileActions{}}
	f.tool = f.build(t, settings, f.actions)
	return f
}

func (f *profileActionFixture) build(t *testing.T, settings sessionfs.ExtensionProfileActionSettings, actions ProfileActions) tools.Tool {
	t.Helper()
	tool, err := NewProfileActionTool(settings, uniqueProfiles{f.list.profiles}, actions)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func (f *profileActionFixture) call(t *testing.T, arguments string, execution tools.ExecutionContext) string {
	t.Helper()
	if execution.SessionKey == "" {
		execution.SessionKey = listCaller
	}
	return callTranscripts(t, f.tool, arguments, execution)
}

// requireRefused fails unless out is the error result with the given code and the port was not
// reached (calls is what the port recorded).
func requireRefused(t *testing.T, label, out, code string, calls []string) {
	t.Helper()
	if !strings.Contains(out, code) {
		t.Fatalf("%s = %s, want %s", label, out, code)
	}
	if len(calls) != 0 {
		t.Fatalf("%s reached the port: %v", label, calls)
	}
}

func TestProfileActionToolDefinition(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	if f.tool.ReadOnly || f.tool.Definition.ID != "extension.profile_action" || f.tool.Definition.Source != "extension" || f.tool.Definition.Name != "profile_action" {
		t.Fatalf("definition = %+v, ReadOnly %v", f.tool.Definition, f.tool.ReadOnly)
	}
	issues, err := f.tool.Validator.Validate(f.tool.ExampleOperation)
	if err != nil || len(issues) != 0 {
		t.Fatalf("the example operation is refused by the schema: %v %v", issues, err)
	}
}

// Both fields are required, the action is compact or reset, and nothing else is accepted.
func TestProfileActionSchemaRequiresActionAndPath(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	for arguments, valid := range map[string]bool{
		`{"action":"compact","path":"profile:dev/reviewer"}`:              true,
		`{"action":"reset","path":"profile:demo/dev/reviewer"}`:           true,
		`{"action":"compact"}`:                                            false,
		`{"path":"profile:dev/reviewer"}`:                                 false,
		`{}`:                                                              false,
		`{"action":"info","path":"profile:dev/reviewer"}`:                 false,
		`{"action":"compact","path":""}`:                                  false,
		`{"action":"compact","path":"profile:dev/reviewer","limit":1}`:    false,
		`{"action":"compact","path":"profile:dev/reviewer","filters":[]}`: false,
	} {
		issues, err := f.tool.Validator.Validate([]byte(arguments))
		if err != nil || (len(issues) == 0) != valid {
			t.Fatalf("%s: valid %v, issues %v, err %v", arguments, valid, issues, err)
		}
	}
}

// A sub-agent is refused every action whatever the switches say (D15): there is no allow_children.
func TestProfileActionChildrenAreAlwaysRefused(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	for _, arguments := range []string{
		`{"action":"compact","path":"profile:dev/reviewer"}`,
		`{"action":"reset","path":"profile:demo/dev/reviewer"}`,
		`{"action":"reset","path":"self"}`,
		`{"action":"compact","path":"profile:dev/coder"}`,
	} {
		out := f.call(t, arguments, tools.ExecutionContext{AgentDepth: 1})
		requireRefused(t, arguments, out, "profile_children_denied", f.actions.calls)
	}
}

// Plan mode refuses in the tool, before the path is read: through the plan flag and the guard flag.
func TestProfileActionPlanModeIsRefusedBeforeThePath(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	for _, execution := range []tools.ExecutionContext{{PlanMode: true}, {PlanGuarded: true}} {
		for _, arguments := range []string{`{"action":"compact","path":"profile:dev/reviewer"}`, `{"action":"reset","path":"nonsense"}`} {
			out := f.call(t, arguments, execution)
			requireRefused(t, arguments, out, "profile_plan_mode_denied", f.actions.calls)
		}
	}
	// A child is refused as a child first.
	out := f.call(t, `{"action":"compact","path":"profile:dev/reviewer"}`, tools.ExecutionContext{AgentDepth: 1, PlanMode: true})
	requireRefused(t, "child in plan mode", out, "profile_children_denied", f.actions.calls)
}

// Only profile:<category>/<name> and profile:<session>/<category>/<name> are paths of this tool.
func TestProfileActionRefusesEveryOtherPathForm(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	for _, path := range []string{"", "self", "session", "session:demo", "agent:reader", "remote:peer/profile:demo/dev/reviewer", "profile:", "profile:reviewer", "profile:a/b/c/d", "dev/reviewer", "profile:dev/../reviewer"} {
		encoded, _ := json.Marshal(path)
		out := f.call(t, `{"action":"compact","path":`+string(encoded)+`}`, tools.ExecutionContext{})
		requireRefused(t, "path "+path, out, "invalid_path", f.actions.calls)
	}
	// The path form is read before the switches: an invalid path is not a denied one.
	settings := profileActionTestSettings()
	settings.AllowOtherSessions, settings.AllowOtherProfiles = false, false
	f = newProfileActionFixture(t, settings)
	out := f.call(t, `{"action":"compact","path":"session:other"}`, tools.ExecutionContext{})
	requireRefused(t, "invalid path with the switches off", out, "invalid_path", f.actions.calls)
}

func TestProfileActionNeedsAKnownCaller(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	// The path form is read before the caller is looked up.
	out := f.call(t, `{"action":"compact","path":"self"}`, tools.ExecutionContext{SessionKey: "demo"})
	requireRefused(t, "invalid path without a caller", out, "invalid_path", f.actions.calls)
	for _, key := range []string{"demo", "demo\x00", "\x00demo", "\x00"} {
		out = f.call(t, `{"action":"compact","path":"profile:dev/reviewer"}`, tools.ExecutionContext{SessionKey: key})
		requireRefused(t, "session key "+key, out, "profile_caller_unknown", f.actions.calls)
	}
}

func TestProfileActionOtherSessionAndProfileSwitches(t *testing.T) {
	settings := profileActionTestSettings()
	settings.AllowOtherSessions = false
	f := newProfileActionFixture(t, settings)
	for _, action := range []string{"compact", "reset"} {
		out := f.call(t, `{"action":"`+action+`","path":"profile:other/dev/reviewer"}`, tools.ExecutionContext{})
		if !strings.Contains(out, `"error":"profile_session_denied"`) {
			t.Fatalf("%s in another session = %s", action, out)
		}
		// The caller's own session is not "another": the long form of it, and the short form, pass.
		for _, path := range []string{"profile:dev/reviewer", "profile:demo/dev/reviewer"} {
			f.actions.calls = nil
			if out := f.call(t, `{"action":"`+action+`","path":"`+path+`"}`, tools.ExecutionContext{}); strings.Contains(out, `"error":`) || len(f.actions.calls) != 1 {
				t.Fatalf("%s %s with allow_other_sessions off = %s, calls %v", action, path, out, f.actions.calls)
			}
		}
		f.actions.calls = nil
	}

	settings = profileActionTestSettings()
	settings.AllowOtherProfiles = false
	f = newProfileActionFixture(t, settings)
	for _, action := range []string{"compact", "reset"} {
		out := f.call(t, `{"action":"`+action+`","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
		if !strings.Contains(out, `"error":"profile_profile_denied"`) {
			t.Fatalf("%s of another profile = %s", action, out)
		}
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a denied action reached the port: %v", f.actions.calls)
	}

	// Both off: the session switch answers first.
	settings.AllowOtherSessions = false
	f = newProfileActionFixture(t, settings)
	out := f.call(t, `{"action":"reset","path":"profile:other/dev/reviewer"}`, tools.ExecutionContext{})
	requireRefused(t, "both switches off", out, "profile_session_denied", f.actions.calls)
}

// A profile may not act on itself, in either path form; the switches do not decide a self target,
// and self is refused before the read policy and the port.
func TestProfileActionSelfIsRefused(t *testing.T) {
	settings := profileActionTestSettings()
	settings.AllowOtherSessions, settings.AllowOtherProfiles = false, false
	f := newProfileActionFixture(t, settings)
	for _, action := range []string{"compact", "reset"} {
		for _, path := range []string{"profile:dev/coder", "profile:demo/dev/coder"} {
			out := f.call(t, `{"action":"`+action+`","path":"`+path+`"}`, tools.ExecutionContext{})
			if !strings.Contains(out, "profile_self") || !strings.Contains(out, "another profile") {
				t.Fatalf("%s of self (%s) = %s", action, path, out)
			}
		}
	}
	coder := f.list.profiles.targets["demo|dev/coder"].Files.Messages
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(coder)}}}
	f.tool = f.build(t, settings, f.actions)
	out := f.call(t, `{"action":"reset","path":"profile:dev/coder"}`, tools.ExecutionContext{})
	if !strings.Contains(out, "profile_self") {
		t.Fatalf("self with a denying read policy = %s", out)
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a self action reached the port: %v", f.actions.calls)
	}
}

// Self is the caller's session and profile together: the same profile name in another session is
// another profile.
func TestProfileActionSameProfileNameInAnotherSessionIsNotSelf(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	if out := f.call(t, `{"action":"reset","path":"profile:elsewhere/dev/coder"}`, tools.ExecutionContext{}); out != "{}\nprofile:elsewhere/dev/coder" {
		t.Fatalf("reset of the same profile in another session = %s", out)
	}
	if strings.Join(f.actions.calls, "|") != "reset elsewhere dev/coder" {
		t.Fatalf("port calls = %v", f.actions.calls)
	}
}

// The read policy applies to the target's transcript, and it comes before the port.
func TestProfileActionReadPolicyDeniesTheTarget(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	reviewer := f.list.profiles.targets["demo|dev/reviewer"].Files.Messages
	settings := profileActionTestSettings()
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(reviewer)}}}
	f.tool = f.build(t, settings, f.actions)
	for _, action := range []string{"compact", "reset"} {
		out := f.call(t, `{"action":"`+action+`","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
		if !strings.Contains(out, `"error":"profile_denied"`) {
			t.Fatalf("%s of a denied transcript = %s", action, out)
		}
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a denied action reached the port: %v", f.actions.calls)
	}
	// Another profile the policy does not deny is acted on.
	if out := f.call(t, `{"action":"compact","path":"profile:ops/never"}`, tools.ExecutionContext{}); out != "{}\nprofile:demo/ops/never" {
		t.Fatalf("compact of an allowed profile = %s", out)
	}
}

// The policy is checked before the port is looked at: a denied target is denied, and an open one
// finds no port.
func TestProfileActionWithoutAPortIsUnavailable(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	f.tool = f.build(t, profileActionTestSettings(), nil)
	out := f.call(t, `{"action":"compact","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
	if !strings.Contains(out, "profile_unavailable") {
		t.Fatalf("compact without a port = %s", out)
	}
	reviewer := f.list.profiles.targets["demo|dev/reviewer"].Files.Messages
	settings := profileActionTestSettings()
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(reviewer)}}}
	f.tool = f.build(t, settings, nil)
	if out := f.call(t, `{"action":"compact","path":"profile:dev/reviewer"}`, tools.ExecutionContext{}); !strings.Contains(out, "profile_denied") {
		t.Fatalf("a denied target without a port = %s", out)
	}
}

// The result names the profile by its canonical path, whichever form the input used, and the port
// gets the resolved session and profile.
func TestProfileActionResultsUseTheCanonicalPath(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	for _, test := range []struct{ arguments, want string }{
		{`{"action":"compact","path":"profile:dev/reviewer"}`, "{}\nprofile:demo/dev/reviewer"},
		{`{"action":"compact","path":"profile:demo/dev/reviewer"}`, "{}\nprofile:demo/dev/reviewer"},
		{`{"action":"reset","path":"profile:dev/reviewer"}`, "{}\nprofile:demo/dev/reviewer"},
		{`{"action":"reset","path":"profile:elsewhere/dev/reviewer"}`, "{}\nprofile:elsewhere/dev/reviewer"},
	} {
		if out := f.call(t, test.arguments, tools.ExecutionContext{}); out != test.want {
			t.Fatalf("%s = %q, want %q", test.arguments, out, test.want)
		}
	}
	want := "compact demo dev/reviewer | compact demo dev/reviewer | reset demo dev/reviewer | reset elsewhere dev/reviewer"
	if got := strings.Join(f.actions.calls, " | "); got != want {
		t.Fatalf("port calls = %q, want %q", got, want)
	}
}

// What the port says is relayed, so a busy reset is reported and not hidden.
func TestProfileActionPortErrorsAreReported(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	f.actions.failErr = errors.New("cannot reset a profile while a run is active")
	out := f.call(t, `{"action":"reset","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
	if !strings.Contains(out, "profile_reset_failed") || !strings.Contains(out, "while a run is active") {
		t.Fatalf("reset while a run is active = %s", out)
	}
	f.actions.failErr = errors.New("compaction failed")
	out = f.call(t, `{"action":"compact","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
	if !strings.Contains(out, "profile_compact_failed") || !strings.Contains(out, "compaction failed") {
		t.Fatalf("compact failure = %s", out)
	}
}

// The sample manifest is the in-code definition, its first line is the lazy summary, and the schema
// and the description stay within their budget (D20).
func TestExtensionProfileActionManifestMatchesTheGoDefinition(t *testing.T) {
	definitions, err := loadDefinitions([]string{sampleExtensionProfileActionManifest})
	if err != nil {
		t.Fatal(err)
	}
	definition := definitions[extensionProfileActionToolID]
	if definition.Name != "profile_action" || definition.Source != "extension" {
		t.Fatalf("definition = %+v", definition)
	}
	if same, err := sameJSON(definition.InputSchema, profileActionInputSchema); err != nil || !same {
		t.Fatalf("manifest inputSchema differs from the Go schema (%v)", err)
	}
	if definition.Description != profileActionDescription {
		t.Fatalf("manifest description differs from the Go one:\n%q\n%q", definition.Description, profileActionDescription)
	}
	if summary := tools.LazySummary(definition.Description, schemaLazySummaryBytes(t)); summary != "Compact or reset another local profile's conversation." {
		t.Fatalf("lazy summary = %q", summary)
	}
	var minified bytes.Buffer
	if err := json.Compact(&minified, definition.InputSchema); err != nil {
		t.Fatal(err)
	}
	if size := minified.Len() + len(definition.Description); size > 600 {
		t.Fatalf("profile_action schema and description are %d bytes, budget 600", size)
	}
}

func extensionProfileActionConfig(t *testing.T, lazy []string) sessionfs.SessionConfig {
	t.Helper()
	config := extensionProfileConfig(t, lazy)
	config.ToolDefinitionPaths = append(config.ToolDefinitionPaths, sampleExtensionProfileActionManifest)
	config.ExtensionProfileAction = &sessionfs.ExtensionProfileActionSettings{AllowOtherSessions: true, AllowOtherProfiles: true}
	return config
}

// executeAs runs a function call with the given execution context, the way a run dispatches it.
func executeAs(t *testing.T, catalog *tools.Catalog, name, arguments string, execution tools.ExecutionContext) string {
	t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "c", "name": name, "arguments": arguments})
	raw, err := catalog.ExecuteFunctionCall(context.Background(), call, execution)
	if err != nil {
		t.Fatal(err)
	}
	return functionCallOutput(t, string(raw))
}

// executeAsV2 is executeAs under the v2 result format, whatever the package default is.
func executeAsV2(t *testing.T, catalog *tools.Catalog, name, arguments string, execution tools.ExecutionContext) string {
	t.Helper()
	return executeAs(t, catalog, name, arguments, execution)
}

func TestBuildCatalogLoadsProfileActionFromTheSampleManifest(t *testing.T) {
	catalog, actions := buildExtensionProfileCatalog(t, extensionProfileActionConfig(t, nil), nil)
	row, found := routeRow(catalog, "profile_action")
	if !found || row.ID != extensionProfileActionToolID || row.Source != "extension" || row.Lazy {
		t.Fatalf("route row = %+v (found %v)", row, found)
	}
	call := `{"action":"compact","path":"profile:dev/reviewer"}`
	if out := executeAsV2(t, catalog, "profile_action", call, tools.ExecutionContext{SessionKey: listCaller}); out != "{}\nprofile:demo/dev/reviewer" {
		t.Fatalf("an eager call = %s", out)
	}
	if strings.Join(actions.calls, "|") != "compact demo dev/reviewer" {
		t.Fatalf("port calls = %v", actions.calls)
	}
	// A missing argument is refused before the tool runs.
	if out := executeAsV2(t, catalog, "profile_action", `{"action":"compact"}`, tools.ExecutionContext{SessionKey: listCaller}); v2HeadOf(t, out)["error"] != "validation_failed" || len(actions.calls) != 1 {
		t.Fatalf("a call without path = %s, calls %v", out, actions.calls)
	}
	// An argument the schema does not know is ignored and named; the tool still runs.
	extra := `{"action":"compact","path":"profile:dev/reviewer","extra":1}`
	if out := executeAsV2(t, catalog, "profile_action", extra, tools.ExecutionContext{SessionKey: listCaller}); !strings.HasPrefix(out, `{"ignored":["extra"]}`+"\n") || len(actions.calls) != 2 {
		t.Fatalf("%s = %s, calls %v", extra, out, actions.calls)
	}
}

func TestExtensionProfileActionNeedsItsDefinition(t *testing.T) {
	config := extensionProfileActionConfig(t, nil)
	config.ToolDefinitionPaths = []string{sampleExtensionProfileInfoManifest, sampleLoadToolManifest}
	_, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}})
	if want := "tools.extension.profile_action is configured but extension.profile_action is missing from tool_definition_paths"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err %v, want %q", err, want)
	}
}

// Named lazy, profile_action is not sent to the model, refuses a direct call and runs through
// load_tool as the eager form runs. A plan-mode call through load_tool is refused in the tool, and
// the catalog of a plan-mode run does not keep the tool (it is not ReadOnly).
func TestLazyProfileActionRunsThroughLoadToolAndRefusesPlanMode(t *testing.T) {
	config := extensionProfileActionConfig(t, []string{"profile_action"})
	catalog, actions := buildExtensionProfileCatalog(t, config, tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil))
	if names := responseToolNames(t, catalog); slices.Contains(names, "profile_action") || !slices.Contains(names, "load_tool") {
		t.Fatalf("response tools = %v", names)
	}
	row, found := routeRow(catalog, "profile_action")
	if !found || !row.Lazy || row.ID != extensionProfileActionToolID {
		t.Fatalf("route row = %+v (found %v)", row, found)
	}
	call := `{"action":"reset","path":"profile:dev/reviewer"}`
	if direct := executeAsV2(t, catalog, "profile_action", call, tools.ExecutionContext{SessionKey: listCaller}); !strings.Contains(direct, "lazy_tool_not_loaded") || len(actions.calls) != 0 {
		t.Fatalf("a direct call of the lazy tool ran: %s", direct)
	}
	encoded, _ := json.Marshal(map[string]any{"run": "profile_action", "arguments": json.RawMessage(call)})
	if via := executeAsV2(t, catalog, "load_tool", string(encoded), tools.ExecutionContext{SessionKey: listCaller}); via != "{}\nprofile:demo/dev/reviewer" || strings.Join(actions.calls, "|") != "reset demo dev/reviewer" {
		t.Fatalf("load_tool run = %s, calls %v", via, actions.calls)
	}
	actions.calls = nil
	for _, execution := range []tools.ExecutionContext{{SessionKey: listCaller, PlanMode: true}, {SessionKey: listCaller, PlanGuarded: true}} {
		if via := executeAsV2(t, catalog, "load_tool", string(encoded), execution); !strings.Contains(via, "profile_plan_mode_denied") || len(actions.calls) != 0 {
			t.Fatalf("a plan-mode load_tool run (%+v) = %s, calls %v", execution, via, actions.calls)
		}
	}
	plan, err := catalog.PlanMode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Has("profile_action") {
		t.Fatal("plan mode kept profile_action")
	}
}

// The catalog hands the tool the read policy and the transcript lookup: a denied target is refused
// through the built tool and never reaches the port.
func TestBuildCatalogGivesProfileActionTheReadPolicy(t *testing.T) {
	list := newListFixture(t)
	config := extensionProfileActionConfig(t, nil)
	reviewer := list.profiles.targets["demo|dev/reviewer"].Files.Messages
	config.ExtensionProfileAction.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(reviewer)}}}
	actions := &fakeProfileActions{}
	messenger := struct {
		*fakeMessenger
		*fakeProfileActions
		uniqueProfiles
	}{&fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}, actions, uniqueProfiles{list.profiles}}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}, Messenger: messenger})
	if err != nil {
		t.Fatal(err)
	}
	denied := executeAsV2(t, catalog, "profile_action", `{"action":"compact","path":"profile:dev/reviewer"}`, tools.ExecutionContext{SessionKey: listCaller})
	if !strings.Contains(denied, "profile_denied") || len(actions.calls) != 0 {
		t.Fatalf("a denied target = %s, calls %v", denied, actions.calls)
	}
	if out := executeAsV2(t, catalog, "profile_action", `{"action":"compact","path":"profile:ops/never"}`, tools.ExecutionContext{SessionKey: listCaller}); out != "{}\nprofile:demo/ops/never" {
		t.Fatalf("an allowed target = %s", out)
	}
}
