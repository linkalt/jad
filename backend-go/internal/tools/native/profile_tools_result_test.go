package native

import (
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

// profileToolCall runs a tool through a catalog that renders format and returns the model-visible
// output with the core metadata.
func profileToolCall(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) (string, tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	if execution.SessionKey == "" {
		execution.SessionKey = listCaller
	}
	execution.CallID = "call_1"
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(),
		json.RawMessage(`{"type":"function_call","call_id":"call_1","name":`+quoteJSON(tool.Definition.Name)+`,"arguments":`+quoteJSON(arguments)+`}`), execution)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatalf("function_call_output: %v\n%s", err, raw)
	}
	if meta == nil {
		t.Fatal("expected ToolMeta")
	}
	return item.Output, *meta
}

func profileV2(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) (string, tools.ToolMeta) {
	t.Helper()
	return profileToolCall(t, tool, arguments, execution)
}

func requireProfileOK(t *testing.T, label, v2 string, meta tools.ToolMeta, wantBody string) {
	t.Helper()
	if !strings.HasPrefix(v2, "{}\n") {
		t.Fatalf("%s: v2 = %s", label, v2)
	}
	if wantBody != "" {
		if body := strings.TrimPrefix(v2, "{}\n"); body != wantBody {
			t.Fatalf("%s: v2 body = %s\nwant %s", label, body, wantBody)
		}
	}
	if meta.V != 1 || !meta.OK || meta.Status != tools.StatusOK || meta.Code != "" {
		t.Fatalf("%s meta = %+v", label, meta)
	}
}

func requireProfileError(t *testing.T, label, v2 string, meta tools.ToolMeta, code string) map[string]any {
	t.Helper()
	head, _ := parseV2HeadAndBody(t, v2)
	if head["error"] != code {
		t.Fatalf("%s v2 = %s", label, v2)
	}
	if meta.OK || meta.Code != code {
		t.Fatalf("%s meta = %+v", label, meta)
	}
	return head
}

func requireNoText(t *testing.T, label, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) {
			t.Errorf("%s shows %q:\n%s", label, part, text)
		}
	}
}

func TestProfileActionResultV1AndV2(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	if f.tool.ExecuteResult == nil || f.tool.ExecuteOutput != nil {
		t.Fatal("profile_action must use ExecuteResult only")
	}
	for _, test := range []struct{ arguments, canonical string }{
		{`{"action":"compact","path":"dev/reviewer"}`, "local:main/demo/dev/reviewer"},
		{`{"action":"reset","path":"elsewhere/dev/reviewer"}`, "elsewhere/dev/reviewer"},
	} {
		v2, m2 := profileV2(t, f.tool, test.arguments, tools.ExecutionContext{})
		requireProfileOK(t, test.arguments, v2, m2, test.canonical)
	}

	v2, m2 := profileV2(t, f.tool, `{"action":"compact","path":"self"}`, tools.ExecutionContext{})
	head := requireProfileError(t, "invalid_path", v2, m2, "invalid_path")
	fix, _ := head["fix"].(map[string]any)
	if oneOf, _ := fix["one_of"].([]any); len(oneOf) != 4 || oneOf[0] != "<category>/<name>" || head["msg"] != nil {
		t.Fatalf("head = %v", head)
	}

	f.list.profiles.denied = map[string]bool{"other|dev/reviewer": true, "demo|dev/reviewer": true}
	for _, arguments := range []string{`{"action":"reset","path":"other/dev/reviewer"}`, `{"action":"reset","path":"dev/reviewer"}`} {
		v2, m2 := profileV2(t, f.build(t, profileActionTestSettings(), f.actions), arguments, tools.ExecutionContext{})
		head := requireProfileError(t, "target access", v2, m2, "profile_denied")
		if head["msg"] != nil {
			t.Fatalf("%s: head = %v", arguments, head)
		}
	}
	f.list.profiles.denied = nil
	coder := f.list.profiles.targets["demo|dev/reviewer"].Files.Messages
	settings := profileActionTestSettings()
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(coder)}}}
	v2, m2 = profileV2(t, f.build(t, settings, f.actions), `{"action":"reset","path":"dev/reviewer"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_denied", v2, m2, "profile_denied"); head["msg"] != nil {
		t.Fatalf("head = %v", head)
	}
	v2, m2 = profileV2(t, f.build(t, profileActionTestSettings(), nil), `{"action":"reset","path":"dev/reviewer"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_unavailable", v2, m2, "profile_unavailable"); head["msg"] != nil {
		t.Fatalf("head = %v", head)
	}

	// Errors that carry an actionable message keep it in v2.
	v2, m2 = profileV2(t, f.tool, `{"action":"reset","path":"dev/coder"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_self", v2, m2, "profile_self"); head["msg"] == nil || head["retry"] != nil {
		t.Fatalf("head = %v", head)
	}
	res, err := f.tool.ExecuteResult(context.Background(), map[string]any{"action": "reset", "path": "dev/reviewer"}, tools.ExecutionContext{SessionKey: listCaller, PlanMode: true})
	if err != nil || res.Error != "profile_plan_mode_denied" || res.Msg == "" {
		t.Fatalf("plan mode: %+v, %v", res, err)
	}
	failing := &fakeProfileActions{failErr: errors.New("it is running")}
	for _, action := range []string{"compact", "reset"} {
		v2, m2 = profileV2(t, f.build(t, profileActionTestSettings(), failing), `{"action":"`+action+`","path":"dev/reviewer"}`, tools.ExecutionContext{})
		head := requireProfileError(t, action, v2, m2, "profile_"+action+"_failed")
		if head["msg"] != "it is running" || head["retry"] != nil {
			t.Fatalf("head = %v", head)
		}
	}
}

func TestProfileEditResultV1AndV2(t *testing.T) {
	port := newEditPort()
	tool := newProfileEditFixture(t, port)
	if tool.ExecuteResult == nil || tool.ExecuteOutput != nil {
		t.Fatal("profile_edit must use ExecuteResult only")
	}
	edit := `{"if_match":"r","set":{"name":"x"}}`
	port.result = sessionfs.ProfileEditResult{Changed: true, Revision: `"r2"`, HistoryID: "000002-aaaaaaaaaaaa",
		Documents: []sessionfs.ProfileDocumentRecord{{Path: "n.md", NewRevision: `"d1"`}, {Path: "old.md", OldRevision: `"d0"`}}, File: "/abs/profile.json"}
	want := `{"revision":"\"r2\"","history_id":"000002-aaaaaaaaaaaa","files":{"documents/n.md":"\"d1\"","documents/old.md":null}}`
	v2, m2 := profileV2(t, tool, edit, tools.ExecutionContext{})
	requireProfileOK(t, "edit", v2, m2, want)
	requireNoText(t, "edit", v2, "/abs")

	port.result = sessionfs.ProfileEditResult{Changed: false, Revision: `"r2"`}
	v2, m2 = profileV2(t, tool, edit, tools.ExecutionContext{})
	requireProfileOK(t, "no-op", v2, m2, `{"changed":false,"revision":"\"r2\""}`)

	v2, m2 = profileV2(t, tool, `{"if_match":"r","path":"agent:reader"}`, tools.ExecutionContext{})
	head := requireProfileError(t, "unsupported_target", v2, m2, "unsupported_target")
	fix, _ := head["fix"].(map[string]any)
	if oneOf, _ := fix["one_of"].([]any); len(oneOf) != 1 || oneOf[0] != "self" || head["msg"] == nil {
		t.Fatalf("head = %v", head)
	}
	v2, m2 = profileV2(t, tool, `{"if_match":"r","path":"bogus"}`, tools.ExecutionContext{})
	head = requireProfileError(t, "invalid_path", v2, m2, "invalid_path")
	fix, _ = head["fix"].(map[string]any)
	if oneOf, _ := fix["one_of"].([]any); len(oneOf) != 5 || oneOf[0] != "self" || head["msg"] != nil {
		t.Fatalf("head = %v", head)
	}
	v2, m2 = profileV2(t, newProfileEditFixture(t, nil), `{"if_match":"r"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_unavailable", v2, m2, "profile_unavailable"); head["msg"] != nil {
		t.Fatalf("head = %v", head)
	}

	for _, test := range []struct {
		arguments string
		execution tools.ExecutionContext
		code      string
	}{
		{edit, tools.ExecutionContext{AgentDepth: 1}, "profile_children_denied"},
		{edit, tools.ExecutionContext{RemoteHops: 1}, "profile_started_run_denied"},
		{`{"if_match":" ","set":{"name":"x"}}`, tools.ExecutionContext{}, "if_match_required"},
		{`{"if_match":"r","revert":" "}`, tools.ExecutionContext{}, "history_id_required"},
		{`{"if_match":"r","unset":["a"],"set":{"a":1}}`, tools.ExecutionContext{}, "invalid_input"},
		{`{"if_match":"r","documents":[{"path":"a.md"}]}`, tools.ExecutionContext{}, "invalid_documents"},
	} {
		v2, m2 := profileV2(t, tool, test.arguments, test.execution)
		head := requireProfileError(t, test.code, v2, m2, test.code)
		if head["msg"] == nil || head["retry"] != nil {
			t.Fatalf("%s head = %v", test.code, head)
		}
	}
	res, err := tool.ExecuteResult(context.Background(), map[string]any{"if_match": "r", "set": map[string]any{"name": "x"}}, tools.ExecutionContext{SessionKey: listCaller, PlanMode: true})
	if err != nil || res.Error != "profile_plan_mode_denied" || res.Msg == "" {
		t.Fatalf("plan mode: %+v, %v", res, err)
	}

	for _, test := range []struct {
		err    error
		code   string
		status tools.Status
	}{
		{&sessionfs.CatalogError{Kind: sessionfs.CatalogPreconditionFailed, Message: "the profile file changed"}, "profile_revision_changed", tools.StatusError},
		{&sessionfs.ConflictError{Message: "another edit is running"}, "profile_edit_conflict", tools.StatusError},
		{&sessionfs.ClientError{Message: "the change does not load"}, "profile_edit_refused", tools.StatusInvalidInput},
		{errors.New("disk full"), "profile_edit_failed", tools.StatusError},
	} {
		failing := newEditPort()
		failing.err = test.err
		v2, m2 := profileV2(t, newProfileEditFixture(t, failing), edit, tools.ExecutionContext{})
		head := requireProfileError(t, test.code, v2, m2, test.code)
		if head["msg"] != test.err.Error() || head["retry"] != nil || m2.Status != test.status {
			t.Fatalf("%s: head = %v, meta %+v", test.code, head, m2)
		}
	}
}

// Every production tool uses ExecuteResult or ExecuteOutput.
func TestAllRegisteredToolsHaveStructuredOrOutputExecutor(t *testing.T) {
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
	sections, err := BuildCatalogSections(fullContractConfig(t), CatalogDeps{Messenger: messenger})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range sections.Tools() {
		names = append(names, tool.Definition.Name)
		if tool.ExecuteResult == nil && tool.ExecuteOutput == nil {
			t.Errorf("%s has no ExecuteResult or ExecuteOutput", tool.Definition.Name)
		}
	}
	want := []string{
		"exec", "lsp", "read_image", "async", "task", "code_context", "records", "turn_summary", "request_draft", "skill", "tool_smith",
		"decide_systemone", "web_search",
		"profile_transcript", "profile_info", "profile_action", "profile_edit", "profile_list", "subagent", "profile_message", "load_tool",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("registered tools = %v, want %v", names, want)
	}
}
