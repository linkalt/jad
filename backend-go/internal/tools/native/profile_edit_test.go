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

var sampleExtensionProfileEditManifest = filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "profile_edit.json")

// editPort is the profile port of these tests: it records every edit request whole and answers with
// a canned result or error.
type editPort struct {
	fakeProfileActions
	requests []sessionfs.ProfileEditRequest
	owners   []string
	result   sessionfs.ProfileEditResult
	err      error
}

func (p *editPort) EditProfile(_ context.Context, ownerKey string, request sessionfs.ProfileEditRequest) (sessionfs.ProfileEditResult, error) {
	p.requests = append(p.requests, request)
	p.owners = append(p.owners, ownerKey)
	return p.result, p.err
}

func newEditPort() *editPort {
	return &editPort{result: sessionfs.ProfileEditResult{Changed: true, Revision: `"r2"`, HistoryID: "000001-0123456789ab"}}
}

func newProfileEditFixture(t *testing.T, port ProfileActions) tools.Tool {
	t.Helper()
	tool, err := NewProfileEditTool(port)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

// callEdit runs the tool as a run dispatches it: the raw arguments are the text the model wrote.
func callEdit(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) string {
	t.Helper()
	if execution.SessionKey == "" {
		execution.SessionKey = listCaller
	}
	if execution.RawArguments == nil {
		execution.RawArguments = []byte(arguments)
	}
	return callToolArguments(t, tool, arguments, execution)
}

func TestProfileEditToolDefinition(t *testing.T) {
	tool := newProfileEditFixture(t, newEditPort())
	if tool.ReadOnly || tool.Definition.ID != "extension.profile_edit" || tool.Definition.Source != "extension" || tool.Definition.Name != "profile_edit" {
		t.Fatalf("definition = %+v, ReadOnly %v", tool.Definition, tool.ReadOnly)
	}
	issues, err := tool.Validator.Validate(tool.ExampleOperation)
	if err != nil || len(issues) != 0 {
		t.Fatalf("the example operation is refused by the schema: %v %v", issues, err)
	}
}

// if_match is required; every field has the shape of the contract and nothing else is accepted.
func TestProfileEditSchema(t *testing.T) {
	tool := newProfileEditFixture(t, newEditPort())
	for arguments, valid := range map[string]bool{
		`{"if_match":"r","set":{"description":"x"}}`:                                   true,
		`{"if_match":"r","unset":["description"]}`:                                     true,
		`{"if_match":"r","documents":[{"path":"a.md","content":"x","if_match":"d"}]}`:  true,
		`{"if_match":"r","documents":[{"path":"a.md","delete":true,"if_match":"d"}]}`:  true,
		`{"if_match":"r","models":[{"id":"dev/m","content":{"based_on":"global:x"}}]}`: true,
		`{"if_match":"r","toolsets":[{"id":"dev/t","delete":true,"if_match":"t"}]}`:    true,
		`{"if_match":"r","revert":"000001-0123456789ab"}`:                              true,
		`{"if_match":"r","path":"self","set":{}}`:                                      true,
		`{"set":{"description":"x"}}`:                                                  false,
		`{"if_match":""}`:                                                              false,
		`{"if_match":"r","set":"x"}`:                                                   false,
		`{"if_match":"r","unset":"description"}`:                                       false,
		`{"if_match":"r","unset":[1]}`:                                                 false,
		`{"if_match":"r","documents":[]}`:                                              false,
		`{"if_match":"r","documents":[{"content":"x"}]}`:                               false,
		`{"if_match":"r","documents":[{"path":"a","extra":1}]}`:                        false,
		`{"if_match":"r","models":[{"id":"a","content":"text"}]}`:                      false,
		`{"if_match":"r","revert":""}`:                                                 false,
		`{"if_match":"r","contents":{}}`:                                               false,
		`{"if_match":"r","action":"edit"}`:                                             false,
		`{"if_match":"r","history_id":"x"}`:                                            false,
	} {
		issues, err := tool.Validator.Validate([]byte(arguments))
		if err != nil || (len(issues) == 0) != valid {
			t.Fatalf("%s: valid %v, issues %v, err %v", arguments, valid, issues, err)
		}
	}
}

// The gates run in this order, and none reaches the port: a sub-agent, plan mode (either flag), a
// run another run started (a chain, a run node or a remote hop), an unknown caller, a path of an
// agent, a path of another profile, an absent port, a missing revision, an empty change.
func TestProfileEditGateOrder(t *testing.T) {
	port := newEditPort()
	tool := newProfileEditFixture(t, port)
	// Every gate is violated at once; each step repairs the gate that fired.
	// A session key without a profile is no caller.
	execution := tools.ExecutionContext{SessionKey: "no-caller", AgentDepth: 1, PlanMode: true, PlanGuarded: true, ChainDepth: 1, RunNode: "n", RemoteHops: 1}
	arguments := `{"path":"agent:reader"}`
	run := func() string {
		t.Helper()
		return callEdit(t, tool, arguments, execution)
	}
	steps := []struct {
		code   string
		repair func()
	}{
		{"profile_children_denied", func() { execution.AgentDepth = 0 }},
		{"profile_plan_mode_denied", func() { execution.PlanMode = false }},
		{"profile_plan_mode_denied", func() { execution.PlanGuarded = false }},
		{"profile_started_run_denied", func() { execution.ChainDepth = 0 }},
		{"profile_started_run_denied", func() { execution.RunNode = "" }},
		{"profile_started_run_denied", func() { execution.RemoteHops = 0 }},
		{"profile_caller_unknown", func() { execution.SessionKey = listCaller }},
		{"unsupported_target", func() { arguments = `{"path":"dev/other"}` }},
		{"profile_self_only", func() { arguments = `{"path":"self"}` }},
	}
	for index, step := range steps {
		if out := run(); !strings.Contains(out, step.code) {
			t.Fatalf("step %d: want %s, got %s", index, step.code, out)
		}
		step.repair()
	}
	// Own path and caller, no revision: the port is reached only past the input checks.
	if out := run(); !strings.Contains(out, "if_match_required") {
		t.Fatalf("no if_match = %s", out)
	}
	arguments = `{"if_match":"r"}`
	if out := run(); !strings.Contains(out, "invalid_input") {
		t.Fatalf("no change = %s", out)
	}
	if len(port.requests) != 0 {
		t.Fatalf("a refused call reached the port: %+v", port.requests)
	}
	// A missing port is reported before the input is read.
	unavailable := newProfileEditFixture(t, nil)
	if out := callEdit(t, unavailable, `{}`, tools.ExecutionContext{}); !strings.Contains(out, "profile_unavailable") {
		t.Fatalf("no port = %s", out)
	}
}

// The path of an agent is not supported yet, any other profile is refused as not yours, a path that
// is no profile path is invalid, and the caller's own profile is accepted in each form.
func TestProfileEditPathForms(t *testing.T) {
	port := newEditPort()
	tool := newProfileEditFixture(t, port)
	for path, want := range map[string]string{
		"agent:reader":               "unsupported_target",
		"agent:":                     "unsupported_target",
		"dev/other":                  "profile_self_only",
		"other/dev/coder":            "profile_self_only",
		"demo/dev/other":             "profile_self_only",
		"session:demo":               "invalid_path",
		"profile:dev/coder":          "invalid_path",
		"local:main/demo":            "invalid_path",
		"local:main":                 "invalid_path",
		"main/other/dev/coder":       "profile_self_only",
		"local:main/other/dev/coder": "profile_self_only",
		"local:main/demo/dev/other":  "profile_self_only",
		"session":                    "invalid_path",
		"remote:r/demo/dev/coder":    "invalid_path",
		"nonsense":                   "invalid_path",
		"profile:":                   "invalid_path",
		"demo/dev/coder/x/y":         "invalid_path",
		"":                           "",
		"self":                       "",
		"dev/coder":                  "",
		"demo/dev/coder":             "",
		"main/demo/dev/coder":        "",
		"local:main/demo/dev/coder":  "",
	} {
		encoded, _ := json.Marshal(path)
		before := len(port.requests)
		out := callEdit(t, tool, `{"path":`+string(encoded)+`,"if_match":"r","set":{"name":"x"}}`, tools.ExecutionContext{})
		if want == "" {
			if len(port.requests) != before+1 || strings.Contains(out, `"code"`) {
				t.Fatalf("path %q was refused: %s", path, out)
			}
			continue
		}
		if !strings.Contains(out, want) || len(port.requests) != before {
			t.Fatalf("path %q = %s (want %s), requests %d", path, out, want, len(port.requests))
		}
	}
	// Editing an agent is said not to be supported, not that it is forbidden.
	out := callEdit(t, tool, `{"path":"agent:reader","if_match":"r","set":{"name":"x"}}`, tools.ExecutionContext{})
	if !strings.Contains(out, "not supported yet") {
		t.Fatalf("agent path text = %s", out)
	}
}

// The boundary refuses what no edit could mean, before the port.
func TestProfileEditValidation(t *testing.T) {
	port := newEditPort()
	tool := newProfileEditFixture(t, port)
	for _, test := range []struct{ name, arguments, code string }{
		{"key in set and unset", `{"if_match":"r","set":{"name":"x"},"unset":["name"]}`, "invalid_input"},
		{"set and unset of another key", `{"if_match":"r","set":{"name":"x"},"unset":["description"]}`, ""},
		{"nothing", `{"if_match":"r"}`, "invalid_input"},
		{"empty set", `{"if_match":"r","set":{}}`, "invalid_input"},
		{"empty unset", `{"if_match":"r","unset":[]}`, "invalid_input"},
		{"empty set and unset", `{"if_match":"r","set":{},"unset":[]}`, "invalid_input"},
		{"set is not an object", `{"if_match":"r","set":"x"}`, "invalid_input"},
		{"unset is not an array", `{"if_match":"r","unset":"x"}`, "invalid_input"},
		{"unset holds a blank key", `{"if_match":"r","unset":[""]}`, "invalid_input"},
		{"unset names a key twice", `{"if_match":"r","unset":["name","name"]}`, "invalid_input"},
		{"documents name a path twice", `{"if_match":"r","documents":[{"path":"a.md","content":"1"},{"path":"a.md","delete":true,"if_match":"d"}]}`, "invalid_input"},
		{"models name an id twice", `{"if_match":"r","models":[{"id":"dev/m","content":{}},{"id":"dev/m","content":{}}]}`, "invalid_input"},
		{"toolsets name an id twice", `{"if_match":"r","toolsets":[{"id":"dev/t","content":{}},{"id":"dev/t","content":{}}]}`, "invalid_input"},
		{"the same name in two kinds is fine", `{"if_match":"r","documents":[{"path":"a","content":"1"}],"models":[{"id":"a","content":{}}]}`, ""},
		{"document with content and delete", `{"if_match":"r","documents":[{"path":"a.md","content":"x","delete":true}]}`, "invalid_documents"},
		{"document with neither", `{"if_match":"r","documents":[{"path":"a.md"}]}`, "invalid_documents"},
		{"document without a path", `{"if_match":"r","documents":[{"path":"","content":"x"}]}`, "invalid_documents"},
		{"model with content and delete", `{"if_match":"r","models":[{"id":"dev/m","content":{},"delete":true}]}`, "invalid_models"},
		{"toolset with neither", `{"if_match":"r","toolsets":[{"id":"dev/t"}]}`, "invalid_toolsets"},
		{"revert with set", `{"if_match":"r","revert":"h","set":{"name":"x"}}`, "invalid_input"},
		{"revert with an empty set", `{"if_match":"r","revert":"h","set":{}}`, "invalid_input"},
		{"revert with unset", `{"if_match":"r","revert":"h","unset":["name"]}`, "invalid_input"},
		{"revert with documents", `{"if_match":"r","revert":"h","documents":[{"path":"a","content":"x"}]}`, "invalid_input"},
		{"revert with models", `{"if_match":"r","revert":"h","models":[{"id":"a","content":{}}]}`, "invalid_input"},
		{"revert with toolsets", `{"if_match":"r","revert":"h","toolsets":[{"id":"a","content":{}}]}`, "invalid_input"},
		{"revert with a blank id", `{"if_match":"r","revert":"  "}`, "history_id_required"},
		{"blank if_match", `{"if_match":"  ","set":{"name":"x"}}`, "if_match_required"},
	} {
		before := len(port.requests)
		out := callEdit(t, tool, test.arguments, tools.ExecutionContext{})
		if test.code == "" {
			if len(port.requests) != before+1 || strings.Contains(out, `"code"`) {
				t.Errorf("%s: refused: %s", test.name, out)
			}
			continue
		}
		if !strings.Contains(out, test.code) || len(port.requests) != before {
			t.Errorf("%s: %s (want %s), requests %d", test.name, out, test.code, len(port.requests)-before)
		}
	}
}

// The request carries the caller's own owner key only, the arguments as given and the audit of the
// call; set keeps the order the model wrote.
func TestProfileEditRequestReachesThePort(t *testing.T) {
	port := newEditPort()
	tool := newProfileEditFixture(t, port)
	arguments := `{"if_match":"\"r1\"","set":{"name":"x","description":"y","a":{"b":1}},"unset":["old","older"],` +
		`"documents":[{"path":"n.md","content":" text \n","if_match":"d1"},{"path":"gone.md","delete":true,"if_match":"d2"}],` +
		`"models":[{"id":"dev/m","content":{"set":{"b":1},"based_on":"global:x"}}],"toolsets":[{"id":"dev/t","delete":true,"if_match":"t1"}]}`
	callEdit(t, tool, arguments, tools.ExecutionContext{CallID: "call-9"})
	if len(port.requests) != 1 || port.owners[0] != listCaller {
		t.Fatalf("requests %+v owners %q", port.requests, port.owners)
	}
	request := port.requests[0]
	if request.Action != sessionfs.ProfileEditActionEdit || request.IfMatch != `"r1"` || request.HistoryID != "" || len(request.Contents) != 0 {
		t.Fatalf("request = %+v", request)
	}
	if string(request.Set) != `{"name":"x","description":"y","a":{"b":1}}` || !slices.Equal(request.Unset, []string{"old", "older"}) {
		t.Fatalf("set %s unset %v", request.Set, request.Unset)
	}
	if len(request.Documents) != 2 || string(request.Documents[0].Content) != " text \n" || request.Documents[0].IfMatch != "d1" || !request.Documents[1].Delete || request.Documents[1].IfMatch != "d2" {
		t.Fatalf("documents = %+v", request.Documents)
	}
	if len(request.Models) != 1 || string(request.Models[0].Content) != `{"set":{"b":1},"based_on":"global:x"}` {
		t.Fatalf("models = %+v", request.Models)
	}
	if len(request.Toolsets) != 1 || !request.Toolsets[0].Delete || request.Toolsets[0].IfMatch != "t1" {
		t.Fatalf("toolsets = %+v", request.Toolsets)
	}
	if request.Audit.CallID != "call-9" || request.Audit.Origin == "" {
		t.Fatalf("audit = %+v", request.Audit)
	}
	// Raw text that says something else than the parsed arguments is not used for the key order.
	stale := tools.ExecutionContext{RawArguments: []byte(`{"if_match":"r","set":{"name":"other"}}`)}
	callEdit(t, tool, `{"if_match":"r","set":{"name":"x"}}`, stale)
	if got := string(port.requests[1].Set); got != `{"name":"x"}` {
		t.Fatalf("set with stale raw arguments = %s", got)
	}
	// A revert reaches the port as a revert, with nothing else.
	callEdit(t, tool, `{"if_match":"r","revert":"000001-0123456789ab"}`, tools.ExecutionContext{})
	reverted := port.requests[2]
	if reverted.Action != sessionfs.ProfileEditActionRevert || reverted.HistoryID != "000001-0123456789ab" || reverted.Set != nil || reverted.Unset != nil || reverted.Documents != nil {
		t.Fatalf("revert request = %+v", reverted)
	}
	// An empty set next to other changes is left out.
	callEdit(t, tool, `{"if_match":"r","set":{},"unset":["a"]}`, tools.ExecutionContext{})
	if port.requests[3].Set != nil || !slices.Equal(port.requests[3].Unset, []string{"a"}) {
		t.Fatalf("empty set request = %+v", port.requests[3])
	}
}

// A change answers with the new revision, the history entry and the revision of every own file it
// touched under kind/path (null: deleted), as compact JSON; a change that changed nothing answers
// with the no-op shape.
func TestProfileEditResults(t *testing.T) {
	port := newEditPort()
	tool := newProfileEditFixture(t, port)
	port.result = sessionfs.ProfileEditResult{Changed: true, Revision: `"r2"`, HistoryID: "000002-aaaaaaaaaaaa",
		Documents: []sessionfs.ProfileDocumentRecord{{Path: "n.md", Change: sessionfs.ProfileDocumentCreated, NewRevision: `"d1"`}, {Path: "old.md", Change: sessionfs.ProfileDocumentDeleted, OldRevision: `"d0"`}},
		Models:    []sessionfs.ProfileDocumentRecord{{Path: "dev/m", Change: sessionfs.ProfileDocumentReplaced, OldRevision: `"m0"`, NewRevision: `"m1"`}},
		Toolsets:  []sessionfs.ProfileDocumentRecord{{Path: "dev/t", Change: sessionfs.ProfileDocumentCreated, NewRevision: `"t1"`}},
		Note:      "saved; the running run keeps the settings it started with", ChangedKeys: []string{"description"}, File: "/abs/profile.json", SelfEdit: "on"}
	out := callEdit(t, tool, `{"if_match":"r","set":{"name":"x"}}`, tools.ExecutionContext{})
	want := "{}\n" + `{"revision":"\"r2\"","history_id":"000002-aaaaaaaaaaaa","files":{"documents/n.md":"\"d1\"","documents/old.md":null,"models/dev/m":"\"m1\"","toolsets/dev/t":"\"t1\""}}`
	if out != want {
		t.Fatalf("result = %s\nwant     %s", out, want)
	}
	// Only a change of the profile file lists no files.
	port.result = sessionfs.ProfileEditResult{Changed: true, Revision: `"r3"`, HistoryID: "000003-bbbbbbbbbbbb"}
	if out := callEdit(t, tool, `{"if_match":"r","set":{"name":"x"}}`, tools.ExecutionContext{}); out != "{}\n"+`{"revision":"\"r3\"","history_id":"000003-bbbbbbbbbbbb"}` {
		t.Fatalf("profile-only result = %s", out)
	}
	// A revert names the entry it restored.
	port.result = sessionfs.ProfileEditResult{Changed: true, Revision: `"r4"`, HistoryID: "000004-cccccccccccc", RevertedTo: "000003-bbbbbbbbbbbb"}
	if out := callEdit(t, tool, `{"if_match":"r","revert":"000003-bbbbbbbbbbbb"}`, tools.ExecutionContext{}); out != "{}\n"+`{"revision":"\"r4\"","history_id":"000004-cccccccccccc","reverted_to":"000003-bbbbbbbbbbbb"}` {
		t.Fatalf("revert result = %s", out)
	}
	// Nothing changed: the no-op shape, with the revision that still holds.
	port.result = sessionfs.ProfileEditResult{Changed: false, Revision: `"r4"`, OldRevision: `"r4"`, Note: "nothing changed"}
	if out := callEdit(t, tool, `{"if_match":"r","set":{"name":"x"}}`, tools.ExecutionContext{}); out != "{}\n"+`{"changed":false,"revision":"\"r4\""}` {
		t.Fatalf("no-op result = %s", out)
	}
}

// What the port refuses is told with the code of the reason, the port is asked once and a stale
// revision is never retried.
func TestProfileEditFailureCodes(t *testing.T) {
	for _, test := range []struct {
		err    error
		code   string
		status string
	}{
		{&sessionfs.CatalogError{Kind: sessionfs.CatalogPreconditionFailed, Message: "the profile file changed"}, "profile_revision_changed", "error"},
		{&sessionfs.CatalogError{Kind: sessionfs.CatalogPreconditionRequired, Message: "if_match is required"}, "if_match_required", "error"},
		{&sessionfs.ConflictError{Message: "another edit is running"}, "profile_edit_conflict", "error"},
		{&sessionfs.ClientError{Message: "the change does not load"}, "profile_edit_refused", "invalid_input"},
		{errors.New("disk full"), "profile_edit_failed", "error"},
	} {
		port := newEditPort()
		port.err = test.err
		tool := newProfileEditFixture(t, port)
		res, err := tool.ExecuteResult(context.Background(), map[string]any{"if_match": "r", "set": map[string]any{"name": "x"}}, tools.ExecutionContext{SessionKey: listCaller})
		if err != nil || string(res.Meta.Status) != test.status {
			t.Errorf("%T: meta status = %q, want %q (err %v)", test.err, res.Meta.Status, test.status, err)
		}
		out, err := tools.Render(res)
		if err != nil {
			t.Fatal(err)
		}
		code, msg := v2Error(t, out)
		if code != test.code || !strings.Contains(msg, test.err.Error()) {
			t.Errorf("%T: %s (want %s)", test.err, out, test.code)
		}
		if len(port.requests) != 1 {
			t.Errorf("%T: the port was asked %d times", test.err, len(port.requests))
		}
	}
}

// The sample manifest is the in-code definition, its first line is the lazy summary, and the schema
// and the description stay within their budget (D20), and say nothing about editing agents.
func TestExtensionProfileEditManifestMatchesTheGoDefinition(t *testing.T) {
	definitions, err := loadDefinitions([]string{sampleExtensionProfileEditManifest})
	if err != nil {
		t.Fatal(err)
	}
	definition := definitions[extensionProfileEditToolID]
	if definition.Name != "profile_edit" || definition.Source != "extension" {
		t.Fatalf("definition = %+v", definition)
	}
	if same, err := sameJSON(definition.InputSchema, profileEditInputSchema); err != nil || !same {
		t.Fatalf("manifest inputSchema differs from the Go schema (%v)", err)
	}
	if definition.Description != profileEditDescription {
		t.Fatalf("manifest description differs from the Go one:\n%q\n%q", definition.Description, profileEditDescription)
	}
	if summary := tools.LazySummary(definition.Description, schemaLazySummaryBytes(t)); summary != "Edit or revert your own profile for future runs." {
		t.Fatalf("lazy summary = %q", summary)
	}
	if !strings.Contains(definition.Description, "from your next run") {
		t.Fatalf("the description does not say that a change applies from the next run: %q", definition.Description)
	}
	for _, claim := range []string{"agent:", "agent definition", "agent_paths"} {
		if strings.Contains(strings.ToLower(definition.Description+string(definition.InputSchema)), claim) {
			t.Fatalf("the manifest claims %q: P1 does not edit agents", claim)
		}
	}
	var minified bytes.Buffer
	if err := json.Compact(&minified, definition.InputSchema); err != nil {
		t.Fatal(err)
	}
	if size := minified.Len() + len(definition.Description); size > 2200 {
		t.Fatalf("profile_edit schema and description are %d bytes, budget 2200", size)
	}
}

func extensionProfileEditConfig(t *testing.T, lazy []string) sessionfs.SessionConfig {
	t.Helper()
	config := extensionProfileConfig(t, lazy)
	config.ToolDefinitionPaths = append(config.ToolDefinitionPaths, sampleExtensionProfileEditManifest)
	config.ExtensionProfileEdit = &sessionfs.ExtensionProfileEditSettings{}
	return config
}

func TestBuildCatalogLoadsProfileEditFromTheSampleManifest(t *testing.T) {
	catalog, actions := buildExtensionProfileCatalog(t, extensionProfileEditConfig(t, nil), nil)
	row, found := routeRow(catalog, "profile_edit")
	if !found || row.ID != extensionProfileEditToolID || row.Source != "extension" || row.Lazy {
		t.Fatalf("route row = %+v (found %v)", row, found)
	}
	out := executeAsV2(t, catalog, "profile_edit", `{"if_match":"r","set":{"name":"x"}}`, tools.ExecutionContext{SessionKey: listCaller})
	if out != "{}\n"+`{"changed":false,"revision":""}` || len(actions.calls) != 1 || !strings.HasPrefix(actions.calls[0], "edit demo dev/coder r") {
		t.Fatalf("an eager call = %s, calls %v", out, actions.calls)
	}
	// A missing if_match is refused before the tool runs.
	if out := executeAsV2(t, catalog, "profile_edit", `{"set":{"name":"x"}}`, tools.ExecutionContext{SessionKey: listCaller}); v2HeadOf(t, out)["error"] != "validation_failed" || len(actions.calls) != 1 {
		t.Fatalf("a call without if_match = %s, calls %v", out, actions.calls)
	}
	// An argument the schema does not know is ignored and named; the tool still runs.
	extra := `{"if_match":"r","set":{"name":"x"},"contents":{}}`
	if out := executeAsV2(t, catalog, "profile_edit", extra, tools.ExecutionContext{SessionKey: listCaller}); !strings.HasPrefix(out, `{"ignored":["contents"]}`+"\n") || len(actions.calls) != 2 {
		t.Fatalf("%s = %s, calls %v", extra, out, actions.calls)
	}
}

func TestExtensionProfileEditNeedsItsDefinition(t *testing.T) {
	config := extensionProfileEditConfig(t, nil)
	config.ToolDefinitionPaths = []string{sampleExtensionProfileInfoManifest, sampleLoadToolManifest}
	_, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}})
	if want := "tools.extension.profile_edit is configured but extension.profile_edit is missing from tool_definition_paths"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err %v, want %q", err, want)
	}
}

// Named lazy, profile_edit is not sent to the model, refuses a direct call and runs through load_tool
// as the eager form runs. A plan-mode call through load_tool is refused in the tool, and the catalog
// of a plan-mode run does not keep the tool (it is not ReadOnly).
func TestLazyProfileEditRunsThroughLoadToolAndRefusesPlanMode(t *testing.T) {
	config := extensionProfileEditConfig(t, []string{"profile_edit"})
	catalog, actions := buildExtensionProfileCatalog(t, config, tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil))
	if names := responseToolNames(t, catalog); slices.Contains(names, "profile_edit") || !slices.Contains(names, "load_tool") {
		t.Fatalf("response tools = %v", names)
	}
	row, found := routeRow(catalog, "profile_edit")
	if !found || !row.Lazy || row.ID != extensionProfileEditToolID {
		t.Fatalf("route row = %+v (found %v)", row, found)
	}
	call := `{"if_match":"r","set":{"name":"x"}}`
	if direct := executeAsV2(t, catalog, "profile_edit", call, tools.ExecutionContext{SessionKey: listCaller}); !strings.Contains(direct, "lazy_tool_not_loaded") || len(actions.calls) != 0 {
		t.Fatalf("a direct call of the lazy tool ran: %s", direct)
	}
	encoded, _ := json.Marshal(map[string]any{"run": "profile_edit", "arguments": json.RawMessage(call)})
	if via := executeAsV2(t, catalog, "load_tool", string(encoded), tools.ExecutionContext{SessionKey: listCaller}); via != "{}\n"+`{"changed":false,"revision":""}` || len(actions.calls) != 1 {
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
	if plan.Has("profile_edit") {
		t.Fatal("plan mode kept profile_edit")
	}
}
