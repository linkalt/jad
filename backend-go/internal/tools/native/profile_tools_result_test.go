package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// profileToolCall runs a tool through a catalog that renders format and returns the model-visible
// output with the core metadata.
func profileToolCall(t *testing.T, tool tools.Tool, format tools.ResultFormat, arguments string, execution tools.ExecutionContext) (string, tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	if execution.SessionKey == "" {
		execution.SessionKey = listCaller
	}
	execution.CallID = "call_1"
	raw, meta, err := catalog.WithResultFormat(format).ExecuteFunctionCallWithMeta(context.Background(),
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

// profileBoth runs a call in v1 and v2.
func profileBoth(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) (v1, v2 string, m1, m2 tools.ToolMeta) {
	t.Helper()
	v1, m1 = profileToolCall(t, tool, tools.ResultFormatV1, arguments, execution)
	v2, m2 = profileToolCall(t, tool, tools.ResultFormatV2, arguments, execution)
	return v1, v2, m1, m2
}

// requireProfileOK checks a success: v1 is the raw text, v2 the empty head and that same text, and
// both carry the ok meta.
func requireProfileOK(t *testing.T, label, v1, v2 string, m1, m2 tools.ToolMeta, wantV1 string) {
	t.Helper()
	if wantV1 != "" && v1 != wantV1 {
		t.Fatalf("%s v1 = %s\nwant %s", label, v1, wantV1)
	}
	if strings.Contains(v1, "error_code") || !strings.HasPrefix(v2, "{}\n") {
		t.Fatalf("%s: v1 = %s\nv2 = %s", label, v1, v2)
	}
	if body := strings.TrimPrefix(v2, "{}\n"); body != v1 {
		t.Fatalf("%s: v2 body = %s\nv1 = %s", label, body, v1)
	}
	for _, meta := range []tools.ToolMeta{m1, m2} {
		if meta.V != 1 || !meta.OK || meta.Status != tools.StatusOK || meta.Code != "" {
			t.Fatalf("%s meta = %+v", label, meta)
		}
	}
}

// requireProfileError checks an error: v1 names the code, v2 has the code in the head, and both
// metas say not ok. It returns the v2 head.
func requireProfileError(t *testing.T, label, v1, v2 string, m1, m2 tools.ToolMeta, code string) map[string]any {
	t.Helper()
	if !strings.Contains(v1, "error_code: "+code+"\n") {
		t.Fatalf("%s v1 = %s", label, v1)
	}
	head, _ := parseV2HeadAndBody(t, v2)
	if head["error"] != code {
		t.Fatalf("%s v2 = %s", label, v2)
	}
	for _, meta := range []tools.ToolMeta{m1, m2} {
		if meta.OK || meta.Code != code {
			t.Fatalf("%s meta = %+v", label, meta)
		}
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

func TestProfileInfoResultV1AndV2(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	if f.tool.Execute != nil || f.tool.ExecuteResult == nil || f.tool.ExecuteOutput != nil {
		t.Fatal("profile_info must use ExecuteResult only")
	}
	f.actions.config = sampleProfileConfig()
	f.actions.entries = historyEntries()
	f.actions.tokens = new(int64)

	t.Run("sections", func(t *testing.T) {
		for _, arguments := range []string{``, `{}`, `{"section":"config"}`, `{"section":"history","limit":2}`, `{"path":"session","limit":1}`} {
			if arguments == "" {
				arguments = `{}`
			}
			v1, v2, m1, m2 := profileBoth(t, f.tool, arguments, tools.ExecutionContext{})
			requireProfileOK(t, arguments, v1, v2, m1, m2, "")
			if (strings.Contains(arguments, "limit")) && !strings.Contains(v2, `"cursor"`) {
				t.Fatalf("%s: the cursor stays in the v2 body: %s", arguments, v2)
			}
		}
	})

	t.Run("effective omits host paths in v2 only", func(t *testing.T) {
		v1, v2, m1, m2 := profileBoth(t, f.tool, `{"section":"effective"}`, tools.ExecutionContext{})
		if !strings.Contains(v1, `"own_dir":"/work/own/coder"`) || !strings.Contains(v1, `"data_dir":"/work/data/coder"`) {
			t.Fatalf("v1 = %s", v1)
		}
		if !strings.HasPrefix(v2, "{}\n") || !m1.OK || !m2.OK {
			t.Fatalf("v2 = %s", v2)
		}
		requireNoText(t, "v2 effective", v2, "/work", "own_dir", "data_dir")
		var view struct {
			DataWritable bool `json:"data_writable"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(v2, "{}\n")), &view); err != nil || !view.DataWritable {
			t.Fatalf("v2 effective body = %s (%v)", v2, err)
		}
	})

	t.Run("agent", func(t *testing.T) {
		a := newAgentFixture(t, profileInfoTestSettings(), nil)
		for _, section := range []string{"summary", "config"} {
			v1, v2, m1, m2 := profileBoth(t, a.tool, `{"path":"agent:reader","section":"`+section+`"}`, tools.ExecutionContext{})
			requireProfileOK(t, "agent "+section, v1, v2, m1, m2, "")
		}
		v1, v2, m1, m2 := profileBoth(t, a.tool, `{"path":"agent:reader","section":"effective"}`, tools.ExecutionContext{})
		if !m1.OK || !m2.OK || !strings.Contains(v1, `"model_path"`) || !strings.Contains(v1, `"prompt_documents"`) || !strings.Contains(v1, `"dir"`) {
			t.Fatalf("v1 effective = %s", v1)
		}
		requireNoText(t, "v2 agent effective", v2, a.dir, `"dir"`, "model_path", "prompt_documents")
		if !strings.Contains(v2, `"prompt_bytes"`) {
			t.Fatalf("v2 = %s", v2)
		}
		// The config's host file is named in a too_large v1 only.
		settings := profileInfoTestSettings()
		settings.ResponseMaxBytes = 16
		small := newAgentFixture(t, settings, nil)
		v1, v2, m1, m2 = profileBoth(t, small.tool, `{"path":"agent:reader","section":"config"}`, tools.ExecutionContext{})
		head := requireProfileError(t, "agent too_large", v1, v2, m1, m2, "too_large")
		if !strings.Contains(v1, filepath.Join(small.dir, "reader", "agent.json")) || head["max_bytes"] != float64(16) || head["bytes"] == nil {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		requireNoText(t, "v2 too_large", v2, small.dir, "response_max_bytes", "tools.extension")
		// A file that cannot be opened must not leak its host path in v2.
		if err := os.Remove(filepath.Join(a.dir, "reader", "agent.json")); err != nil {
			t.Fatal(err)
		}
		v1, v2, m1, m2 = profileBoth(t, a.tool, `{"path":"agent:reader","section":"config"}`, tools.ExecutionContext{})
		head = requireProfileError(t, "agent open", v1, v2, m1, m2, "profile_config_failed")
		if !strings.Contains(v1, a.dir) || head["msg"] != "could not read the agent definition" {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		requireNoText(t, "v2 open failure", v2, a.dir)
	})

	t.Run("remote summary", func(t *testing.T) {
		p := startPeer(t, peerGrant)
		tool := remoteInfoTool(t, p, nil, []string{"peer"})
		v1, v2, m1, m2 := profileBoth(t, tool, `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{})
		requireProfileOK(t, "remote", v1, v2, m1, m2, "")
		if !strings.Contains(v1, `"summary"`) {
			t.Fatalf("v1 = %s", v1)
		}
	})

	t.Run("invalid_path and invalid_cursor", func(t *testing.T) {
		v1, v2, m1, m2 := profileBoth(t, f.tool, `{"path":"bogus"}`, tools.ExecutionContext{})
		head := requireProfileError(t, "invalid_path", v1, v2, m1, m2, "invalid_path")
		fix, _ := head["fix"].(map[string]any)
		oneOf, _ := fix["one_of"].([]any)
		if !strings.Contains(v1, "valid: self, profile:") || len(oneOf) != 4 || oneOf[0] != "self" || oneOf[3] != "session:<id>" || head["msg"] != nil {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		v1, v2, m1, m2 = profileBoth(t, f.tool, `{"cursor":"zzz"}`, tools.ExecutionContext{})
		head = requireProfileError(t, "invalid_cursor", v1, v2, m1, m2, "invalid_cursor")
		if head["msg"] != nil || head["retry"] != nil {
			t.Fatalf("head = %v", head)
		}
	})

	t.Run("too_large config", func(t *testing.T) {
		config := sampleProfileConfig()
		config.Contents = json.RawMessage(`{"instructions":"` + strings.Repeat("x", 3000) + `"}`)
		f.actions.config = config
		settings := profileInfoTestSettings()
		settings.ResponseMaxBytes = 1000
		tool := f.build(t, settings)
		v1, v2, m1, m2 := profileBoth(t, tool, `{"section":"config"}`, tools.ExecutionContext{})
		head := requireProfileError(t, "too_large", v1, v2, m1, m2, "too_large")
		if !strings.Contains(v1, "response_max_bytes: 1000") || !strings.Contains(v1, "/work/profiles/dev/coder/profile.json") {
			t.Fatalf("v1 = %s", v1)
		}
		if head["max_bytes"] != float64(1000) || head["bytes"] == nil || head["msg"] != nil {
			t.Fatalf("head = %v", head)
		}
		requireNoText(t, "v2 too_large", v2, "/work", "response_max_bytes", "tools.extension", "xxxx")
		f.actions.config = sampleProfileConfig()
	})

	t.Run("too_large page keeps its hint", func(t *testing.T) {
		settings := profileInfoTestSettings()
		settings.ResponseMaxBytes = 100
		tool := f.build(t, settings)
		v1, v2, m1, m2 := profileBoth(t, tool, `{"path":"session"}`, tools.ExecutionContext{})
		head := requireProfileError(t, "too_large page", v1, v2, m1, m2, "too_large")
		if head["msg"] != "lower limit to shorten the page" || !strings.Contains(v1, "lower limit") {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
	})

	t.Run("too_many", func(t *testing.T) {
		settings := profileInfoTestSettings()
		settings.ScanMaxEntries = 1
		tool := f.build(t, settings)
		v1, v2, m1, m2 := profileBoth(t, tool, `{"path":"session"}`, tools.ExecutionContext{})
		head := requireProfileError(t, "too_many", v1, v2, m1, m2, "too_many")
		if !strings.Contains(v1, "scan_max_entries") || head["max_entries"] != float64(1) || head["matched"] == nil || head["msg"] != "add filters" {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		requireNoText(t, "v2 too_many", v2, "scan_max_entries", "tools.extension")
	})

	t.Run("children", func(t *testing.T) {
		settings := profileInfoTestSettings()
		settings.AllowChildren = false
		tool := f.build(t, settings)
		v1, v2, m1, m2 := profileBoth(t, tool, `{}`, tools.ExecutionContext{AgentDepth: 1})
		head := requireProfileError(t, "allow_children", v1, v2, m1, m2, "profile_children_denied")
		if !strings.Contains(v1, "allow_children") || head["msg"] != nil {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		v1, v2, m1, m2 = profileBoth(t, f.tool, `{"section":"config"}`, tools.ExecutionContext{AgentDepth: 1})
		head = requireProfileError(t, "child section", v1, v2, m1, m2, "profile_children_denied")
		if !strings.Contains(v1, "it is for a profile's own runs") || head["msg"] != "A sub-agent may not read config" {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
	})

	t.Run("denials drop the config-key prose in v2", func(t *testing.T) {
		for _, test := range []struct {
			mutate    func(*sessionfs.ExtensionProfileInfoSettings)
			arguments string
			code      string
			key       string
		}{
			{func(s *sessionfs.ExtensionProfileInfoSettings) { s.AllowOtherSessions = false }, `{"path":"profile:other/dev/x"}`, "profile_session_denied", "allow_other_sessions"},
			{func(s *sessionfs.ExtensionProfileInfoSettings) { s.AllowOtherProfiles = false }, `{"path":"profile:dev/reviewer"}`, "profile_profile_denied", "allow_other_profiles"},
			{func(s *sessionfs.ExtensionProfileInfoSettings) { s.AllowOtherSessions = false }, `{"path":"session:other"}`, "profile_session_denied", "allow_other_sessions"},
		} {
			settings := profileInfoTestSettings()
			test.mutate(&settings)
			v1, v2, m1, m2 := profileBoth(t, f.build(t, settings), test.arguments, tools.ExecutionContext{})
			head := requireProfileError(t, test.code, v1, v2, m1, m2, test.code)
			if !strings.Contains(v1, test.key) || head["msg"] != nil {
				t.Fatalf("%s: v1 = %s\nhead = %v", test.code, v1, head)
			}
		}
		coder := f.list.profiles.targets["demo|dev/coder"].Files.Messages
		settings := profileInfoTestSettings()
		settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(coder)}}}
		v1, v2, m1, m2 := profileBoth(t, f.build(t, settings), `{}`, tools.ExecutionContext{})
		head := requireProfileError(t, "profile_denied", v1, v2, m1, m2, "profile_denied")
		if !strings.Contains(v1, "session_files.paths") || head["msg"] != nil {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		unavailable, err := NewProfileInfoTool(profileInfoTestSettings(), nil, nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		v1, v2, m1, m2 = profileBoth(t, unavailable, `{}`, tools.ExecutionContext{})
		head = requireProfileError(t, "profile_unavailable", v1, v2, m1, m2, "profile_unavailable")
		if head["msg"] != nil {
			t.Fatalf("head = %v", head)
		}
	})

	t.Run("remote errors", func(t *testing.T) {
		p := startPeerWith(t, peerGrant, nil, 0)
		tool := remoteInfoTool(t, p, nil, []string{"peer"})
		v1, v2, m1, m2 := profileBoth(t, tool, `{"path":"remote:other/profile:main/review/reviewer"}`, tools.ExecutionContext{})
		head := requireProfileError(t, "unknown_remote", v1, v2, m1, m2, "unknown_remote")
		fix, _ := head["fix"].(map[string]any)
		if oneOf, _ := fix["one_of"].([]any); len(oneOf) != 1 || oneOf[0] != "peer" || head["msg"] != "unknown remote other" || !strings.Contains(v1, "available: peer") {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		disabled := remoteInfoTool(t, p, func(s *sessionfs.ExtensionProfileInfoSettings) { s.AllowRemote = false }, []string{"peer"})
		v1, v2, m1, m2 = profileBoth(t, disabled, `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{})
		head = requireProfileError(t, "remote_disabled", v1, v2, m1, m2, "remote_disabled")
		if head["msg"] != nil || !strings.Contains(v1, "allow_remote") {
			t.Fatalf("v1 = %s\nhead = %v", v1, head)
		}
		// A remote that cannot be used now is worth trying again; its binding failing to load is
		// the same error, so the helper is checked on its own.
		unavailable := (&profileInfoTool{}).remoteUnavailable("peer", errors.New("cannot connect"))
		if unavailable.Error != "remote_unavailable" || !unavailable.Retry || unavailable.Msg == "" || unavailable.Meta.OK {
			t.Fatalf("remote_unavailable = %+v", unavailable)
		}
		hop := startPeerWith(t, peerGrant, func(o *remoteapi.Options) { o.MaxHops = 1 }, 0)
		v1, v2, m1, m2 = profileBoth(t, remoteInfoTool(t, hop, nil, []string{"peer"}), `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{RemoteHops: 1})
		head = requireProfileError(t, "remote_failed", v1, v2, m1, m2, "remote_failed")
		if head["retry"] != nil || head["msg"] == nil {
			t.Fatalf("remote_failed head = %v", head)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, err := f.tool.ExecuteResult(ctx, map[string]any{"path": "session"}, tools.ExecutionContext{SessionKey: listCaller, ResultFormat: tools.ResultFormatV2})
		if err != nil || res.Error != "profile_cancelled" || res.Msg != "" || res.Retry || res.Meta.OK {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})
}

func TestProfileInfoHidePathsAndV2BothOmitHostPaths(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.HidePaths = true
	f := newProfileInfoFixture(t, settings)
	f.actions.config = sampleProfileConfig()
	v1, v2, _, _ := profileBoth(t, f.tool, `{"section":"effective"}`, tools.ExecutionContext{})
	requireNoText(t, "hide_paths", v1+v2, "/work", "own_dir", "data_dir")
}

func TestProfileActionResultV1AndV2(t *testing.T) {
	f := newProfileActionFixture(t, profileActionTestSettings())
	if f.tool.Execute != nil || f.tool.ExecuteResult == nil || f.tool.ExecuteOutput != nil {
		t.Fatal("profile_action must use ExecuteResult only")
	}
	for _, test := range []struct{ arguments, v1 string }{
		{`{"action":"compact","path":"profile:dev/reviewer"}`, "compacted profile:demo/dev/reviewer"},
		{`{"action":"reset","path":"profile:elsewhere/dev/reviewer"}`, "reset profile:elsewhere/dev/reviewer"},
	} {
		v1, v2, m1, m2 := profileBoth(t, f.tool, test.arguments, tools.ExecutionContext{})
		if v1 != test.v1 || strings.Contains(v1, "{") || !m1.OK || !m2.OK || m2.Status != tools.StatusOK {
			t.Fatalf("v1 = %q, meta %+v %+v", v1, m1, m2)
		}
		if want := "{}\n" + strings.SplitN(test.v1, " ", 2)[1]; v2 != want {
			t.Fatalf("v2 = %q, want %q", v2, want)
		}
	}

	v1, v2, m1, m2 := profileBoth(t, f.tool, `{"action":"compact","path":"self"}`, tools.ExecutionContext{})
	head := requireProfileError(t, "invalid_path", v1, v2, m1, m2, "invalid_path")
	fix, _ := head["fix"].(map[string]any)
	if oneOf, _ := fix["one_of"].([]any); len(oneOf) != 2 || head["msg"] != nil || !strings.Contains(v1, "valid: profile:<category>/<name>") {
		t.Fatalf("v1 = %s\nhead = %v", v1, head)
	}

	for _, test := range []struct {
		mutate    func(*sessionfs.ExtensionProfileActionSettings)
		arguments string
		code      string
		key       string
	}{
		{func(s *sessionfs.ExtensionProfileActionSettings) { s.AllowOtherSessions = false }, `{"action":"reset","path":"profile:other/dev/reviewer"}`, "profile_session_denied", "allow_other_sessions"},
		{func(s *sessionfs.ExtensionProfileActionSettings) { s.AllowOtherProfiles = false }, `{"action":"reset","path":"profile:dev/reviewer"}`, "profile_profile_denied", "allow_other_profiles"},
	} {
		settings := profileActionTestSettings()
		test.mutate(&settings)
		v1, v2, m1, m2 := profileBoth(t, f.build(t, settings, f.actions), test.arguments, tools.ExecutionContext{})
		head := requireProfileError(t, test.code, v1, v2, m1, m2, test.code)
		if !strings.Contains(v1, test.key) || head["msg"] != nil {
			t.Fatalf("%s: v1 = %s\nhead = %v", test.code, v1, head)
		}
	}
	coder := f.list.profiles.targets["demo|dev/reviewer"].Files.Messages
	settings := profileActionTestSettings()
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(coder)}}}
	v1, v2, m1, m2 = profileBoth(t, f.build(t, settings, f.actions), `{"action":"reset","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_denied", v1, v2, m1, m2, "profile_denied"); head["msg"] != nil || !strings.Contains(v1, "session_files.paths") {
		t.Fatalf("v1 = %s\nhead = %v", v1, head)
	}
	v1, v2, m1, m2 = profileBoth(t, f.build(t, profileActionTestSettings(), nil), `{"action":"reset","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_unavailable", v1, v2, m1, m2, "profile_unavailable"); head["msg"] != nil {
		t.Fatalf("head = %v", head)
	}

	// Errors that carry an actionable message keep it in v2.
	v1, v2, m1, m2 = profileBoth(t, f.tool, `{"action":"reset","path":"profile:dev/coder"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_self", v1, v2, m1, m2, "profile_self"); head["msg"] == nil || head["retry"] != nil {
		t.Fatalf("head = %v", head)
	}
	res, err := f.tool.ExecuteResult(context.Background(), map[string]any{"action": "reset", "path": "profile:dev/reviewer"}, tools.ExecutionContext{SessionKey: listCaller, PlanMode: true, ResultFormat: tools.ResultFormatV2})
	if err != nil || res.Error != "profile_plan_mode_denied" || res.Msg == "" {
		t.Fatalf("plan mode: %+v, %v", res, err)
	}
	failing := &fakeProfileActions{failErr: errors.New("it is running")}
	for _, action := range []string{"compact", "reset"} {
		v1, v2, m1, m2 = profileBoth(t, f.build(t, profileActionTestSettings(), failing), `{"action":"`+action+`","path":"profile:dev/reviewer"}`, tools.ExecutionContext{})
		head := requireProfileError(t, action, v1, v2, m1, m2, "profile_"+action+"_failed")
		if head["msg"] != "it is running" || head["retry"] != nil {
			t.Fatalf("head = %v", head)
		}
	}
}

func TestProfileEditResultV1AndV2(t *testing.T) {
	port := newEditPort()
	tool := newProfileEditFixture(t, port)
	if tool.Execute != nil || tool.ExecuteResult == nil || tool.ExecuteOutput != nil {
		t.Fatal("profile_edit must use ExecuteResult only")
	}
	edit := `{"if_match":"r","set":{"name":"x"}}`
	port.result = sessionfs.ProfileEditResult{Changed: true, Revision: `"r2"`, HistoryID: "000002-aaaaaaaaaaaa",
		Documents: []sessionfs.ProfileDocumentRecord{{Path: "n.md", NewRevision: `"d1"`}, {Path: "old.md", OldRevision: `"d0"`}}, File: "/abs/profile.json"}
	want := `{"revision":"\"r2\"","history_id":"000002-aaaaaaaaaaaa","files":{"documents/n.md":"\"d1\"","documents/old.md":null}}`
	v1, v2, m1, m2 := profileBoth(t, tool, edit, tools.ExecutionContext{})
	requireProfileOK(t, "edit", v1, v2, m1, m2, want)
	requireNoText(t, "edit", v1+v2, "/abs")

	port.result = sessionfs.ProfileEditResult{Changed: false, Revision: `"r2"`}
	v1, v2, m1, m2 = profileBoth(t, tool, edit, tools.ExecutionContext{})
	requireProfileOK(t, "no-op", v1, v2, m1, m2, `{"changed":false,"revision":"\"r2\""}`)

	v1, v2, m1, m2 = profileBoth(t, tool, `{"if_match":"r","path":"agent:reader"}`, tools.ExecutionContext{})
	head := requireProfileError(t, "unsupported_target", v1, v2, m1, m2, "unsupported_target")
	fix, _ := head["fix"].(map[string]any)
	if oneOf, _ := fix["one_of"].([]any); len(oneOf) != 1 || oneOf[0] != "self" || head["msg"] == nil || !strings.Contains(v1, "valid: self") {
		t.Fatalf("v1 = %s\nhead = %v", v1, head)
	}
	v1, v2, m1, m2 = profileBoth(t, tool, `{"if_match":"r","path":"bogus"}`, tools.ExecutionContext{})
	head = requireProfileError(t, "invalid_path", v1, v2, m1, m2, "invalid_path")
	fix, _ = head["fix"].(map[string]any)
	if oneOf, _ := fix["one_of"].([]any); len(oneOf) != 1 || head["msg"] != nil {
		t.Fatalf("head = %v", head)
	}
	v1, v2, m1, m2 = profileBoth(t, newProfileEditFixture(t, nil), `{"if_match":"r"}`, tools.ExecutionContext{})
	if head := requireProfileError(t, "profile_unavailable", v1, v2, m1, m2, "profile_unavailable"); head["msg"] != nil {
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
		v1, v2, m1, m2 := profileBoth(t, tool, test.arguments, test.execution)
		head := requireProfileError(t, test.code, v1, v2, m1, m2, test.code)
		if head["msg"] == nil || head["retry"] != nil {
			t.Fatalf("%s head = %v", test.code, head)
		}
	}
	res, err := tool.ExecuteResult(context.Background(), map[string]any{"if_match": "r", "set": map[string]any{"name": "x"}}, tools.ExecutionContext{SessionKey: listCaller, PlanMode: true, ResultFormat: tools.ResultFormatV2})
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
		v1, v2, m1, m2 := profileBoth(t, newProfileEditFixture(t, failing), edit, tools.ExecutionContext{})
		head := requireProfileError(t, test.code, v1, v2, m1, m2, test.code)
		if head["msg"] != test.err.Error() || head["retry"] != nil || m2.Status != test.status {
			t.Fatalf("%s: head = %v, meta %+v", test.code, head, m2)
		}
	}
}

// Every production tool is off the legacy string executor: the P4 removal of Tool.Execute needs no
// registered tool to depend on it.
func TestAllRegisteredToolsOffLegacyExecute(t *testing.T) {
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
	sections, err := BuildCatalogSections(fullContractConfig(t), CatalogDeps{Messenger: messenger})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range sections.Tools() {
		names = append(names, tool.Definition.Name)
		if tool.Execute != nil {
			t.Errorf("%s still has Execute", tool.Definition.Name)
		}
		if tool.ExecuteResult == nil && tool.ExecuteOutput == nil {
			t.Errorf("%s has no ExecuteResult or ExecuteOutput", tool.Definition.Name)
		}
	}
	want := []string{
		"exec", "lsp", "read_image", "async", "task", "code_context", "records", "request_draft", "skill", "tool_smith",
		"decide_systemone", "web_search",
		"transcript", "transcripts", "profile_info", "profile_action", "profile_edit", "subagent", "profile_message", "load_tool",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("registered tools = %v, want %v", names, want)
	}
}
