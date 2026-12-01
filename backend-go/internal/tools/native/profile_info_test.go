package native

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/webui"
)

func profileInfoTestSettings() sessionfs.ExtensionProfileInfoSettings {
	return sessionfs.ExtensionProfileInfoSettings{ResponseMaxBytes: 16384}
}

// fakeProfileInspector records every inspection and answers the configured one. judge, when set,
// is called with the request before it answers. As the caller checker, it records every check and
// answers callerErr.
type fakeProfileInspector struct {
	mu         sync.Mutex
	requests   []ProfileInspectionRequest
	inspection ProfileInspection
	err        error
	judge      func(ProfileInspectionRequest)
	checks     []tools.ExecutionContext
	callerErr  error
	// subagentRequests are the sub-agent inspections asked for; subagent answers them, with
	// subagentErr.
	subagentRequests []SubagentInspectionRequest
	subagent         SubagentInspection
	subagentErr      error
}

func (f *fakeProfileInspector) InspectSubagent(_ context.Context, request SubagentInspectionRequest) (SubagentInspection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subagentRequests = append(f.subagentRequests, request)
	return f.subagent, f.subagentErr
}

func (f *fakeProfileInspector) CheckProfileCaller(_ context.Context, execution tools.ExecutionContext) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks = append(f.checks, execution)
	return f.callerErr
}

func (f *fakeProfileInspector) callerChecks() []tools.ExecutionContext {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.checks)
}

func (f *fakeProfileInspector) InspectProfile(_ context.Context, request ProfileInspectionRequest) (ProfileInspection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, request)
	if f.judge != nil {
		f.judge(request)
	}
	return f.inspection, f.err
}

func (f *fakeProfileInspector) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func newProfileInfoTestTool(t *testing.T, settings sessionfs.ExtensionProfileInfoSettings, inspector ProfileInspector) tools.Tool {
	t.Helper()
	tool, err := NewProfileInfoTool(settings, inspector, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

// ownProfileInspection is an own profile's inspection with every detail field set.
func ownProfileInspection() ProfileInspection {
	input, output, zero := int64(1200), int64(30), int64(0)
	return ProfileInspection{Workspace: "main", Session: "demo", Profile: "dev/coder", Detail: &ProfileDetail{
		CWD:            "/work",
		StateDir:       "/state/demo/dev/coder",
		Messages:       "/state/demo/dev/coder/messages.jsonl",
		MessagesBackup: "/state/demo/dev/coder/messages.backup.jsonl",
		ProfilePath:    "/work/.jad/profiles/dev/coder.json",
		CurrentUsage:   &webui.TokenUsage{InputTokens: &input, CachedInputTokens: &zero},
		TotalUsage:     &webui.TokenUsage{InputTokens: &input, OutputTokens: &output},
		ConfigRevision: `"rev-1"`,
		Config:         json.RawMessage("{\n  \"description\": \"Codes\",\n  \"limit\": 1.50\n}\n"),
		Documents:      &ProfileFileRevisions{Revisions: map[string]string{"notes.md": `"doc-1"`}},
	}}
}

// ownSubagentInspection is a sub-agent run the caller may see in full.
func ownSubagentInspection() SubagentInspection {
	input, output := int64(900), int64(20)
	return SubagentInspection{Workspace: "main", Session: "demo", Profile: "reader", ID: "sub_0123abcd", Detail: &SubagentDetail{
		CWD:           "/work",
		CallerProfile: "dev/coder",
		StateDir:      "/state/demo/dev/coder/tools/.subagents/call-1a2b3c4d",
		Messages:      "/state/demo/dev/coder/tools/.subagents/call-1a2b3c4d/messages.jsonl",
		ConfigPath:    "/work/.jad/subagents/reader/agent.json",
		CurrentUsage:  &webui.TokenUsage{InputTokens: &input},
		TotalUsage:    &webui.TokenUsage{InputTokens: &input, OutputTokens: &output},
		ConfigKind:    "json",
		Config:        []byte("{\n  \"description\": \"Reads\"\n}\n"),
	}}
}

// The address reaches the inspector trimmed, omitted and blank as the caller's own (empty), with
// the call's execution, the hide-paths setting and a transcript guard.
func TestProfileInfoPassesTheAddressAndTheCallersAuthority(t *testing.T) {
	inspector := &fakeProfileInspector{inspection: ownProfileInspection()}
	settings := profileInfoTestSettings()
	settings.HidePaths = true
	tool := newProfileInfoTestTool(t, settings, inspector)
	for arguments, want := range map[string]string{
		`{}`:                                  "",
		`{"profile":""}`:                      "",
		`{"profile":"   "}`:                   "",
		`{"profile":" dev/coder "}`:           "dev/coder",
		`{"profile":"other/dev/reviewer"}`:    "other/dev/reviewer",
		`{"profile":"local:main/demo/dev/x"}`: "local:main/demo/dev/x",
		`{"profile":"self"}`:                  "self",
		`{"profile":"agent:reader"}`:          "agent:reader",
	} {
		inspector.requests = nil
		v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{PlanMode: true})
		if !meta.OK || len(inspector.requests) != 1 {
			t.Fatalf("%s: %s (%d inspections)", arguments, v2, len(inspector.requests))
		}
		request := inspector.requests[0]
		if request.Address != want || request.Execution.SessionKey != listCaller || !request.Execution.PlanMode || !request.HidePaths || request.TranscriptDenied == nil {
			t.Fatalf("%s: request = %+v", arguments, request)
		}
	}
}

// A profile or a sub-agent that is not text is refused before anything is inspected, on the
// catalog route and on a direct call.
func TestProfileInfoRefusesBeforeInspecting(t *testing.T) {
	inspector := &fakeProfileInspector{inspection: ownProfileInspection()}
	tool := newProfileInfoTestTool(t, profileInfoTestSettings(), inspector)
	for arguments, code := range map[string]string{
		`{"profile":5}`:                 "validation_failed",
		`{"profile":null}`:              "validation_failed",
		`{"profile":["dev/coder"]}`:     "validation_failed",
		`{"subagent":5}`:                "validation_failed",
		`{"subagent":null}`:             "validation_failed",
		`{"subagent":["sub_0123abcd"]}`: "validation_failed",
	} {
		v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{})
		requireProfileError(t, arguments, v2, meta, code)
	}
	for _, direct := range []map[string]any{{"profile": 5}, {"profile": nil}, {"subagent": 5}, {"subagent": nil}, {"profile": "", "subagent": []any{"x"}}} {
		res, err := tool.ExecuteResult(context.Background(), direct, tools.ExecutionContext{SessionKey: listCaller})
		if err != nil || res.Meta.OK || res.Error != "invalid_input" {
			t.Fatalf("direct %v: %+v, %v", direct, res, err)
		}
	}
	if inspector.calls() != 0 || len(inspector.subagentRequests) != 0 || len(inspector.callerChecks()) != 0 {
		t.Fatalf("a refused call was inspected %d+%d times, its caller checked %d", inspector.calls(), len(inspector.subagentRequests), len(inspector.callerChecks()))
	}
}

// A key profile_info does not take is ignored, not refused: a direct call names it under ignored
// on its successful result and the catalog names the keys it stripped.
func TestProfileInfoIgnoresUnknownKeys(t *testing.T) {
	inspector := &fakeProfileInspector{inspection: ownProfileInspection()}
	tool := newProfileInfoTestTool(t, profileInfoTestSettings(), inspector)
	for arguments, ignored := range map[string]string{
		`{"path":"dev/coder"}`:                  `"ignored":["path"]`,
		`{"filters":["dev"],"limit":2}`:         `"ignored":["filters","limit"]`,
		`{"profile":"","action":"x"}`:           `"ignored":["action"]`,
		`{"profile":"dev/coder","section":"x"}`: `"ignored":["section"]`,
	} {
		v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{SessionKey: listCaller})
		if !meta.OK || !strings.Contains(v2, ignored) {
			t.Fatalf("%s: %s", arguments, v2)
		}
	}
	direct, err := tool.ExecuteResult(context.Background(), map[string]any{"profile": "", "section": "config", "cursor": "x"}, tools.ExecutionContext{SessionKey: listCaller})
	if err != nil || !direct.Meta.OK || len(direct.Head) != 1 || direct.Head[0].Key != "ignored" || !slices.Equal(direct.Head[0].Value.([]string), []string{"cursor", "section"}) {
		t.Fatalf("direct = %+v, %v", direct, err)
	}
	if plain, err := tool.ExecuteResult(context.Background(), map[string]any{}, tools.ExecutionContext{SessionKey: listCaller}); err != nil || tools.HasHeadKey(plain.Head, "ignored") {
		t.Fatalf("a call with no extra key names ignored: %+v, %v", plain, err)
	}
}

// A call is about a sub-agent run when subagent is given or when a sub-agent run names no
// profile; every other call is about a profile, a sub-agent caller's included.
func TestProfileInfoRoutesProfilesAndSubagents(t *testing.T) {
	cases := []struct {
		name      string
		arguments map[string]any
		depth     int
		subagent  bool
		profile   string
		run       string
	}{
		{"a profile run", map[string]any{}, 0, false, "", ""},
		{"a profile run with a profile", map[string]any{"profile": "dev/coder"}, 0, false, "dev/coder", ""},
		{"a profile run with a run", map[string]any{"subagent": " sub_0123abcd "}, 0, true, "", "sub_0123abcd"},
		{"a profile run with both", map[string]any{"profile": "other/dev/reviewer", "subagent": "sub_0123abcd"}, 0, true, "other/dev/reviewer", "sub_0123abcd"},
		{"a sub-agent run", map[string]any{}, 1, true, "", ""},
		{"a sub-agent run, blank run", map[string]any{"subagent": "  "}, 2, true, "", ""},
		{"a sub-agent run with a profile", map[string]any{"profile": "dev/coder"}, 1, false, "dev/coder", ""},
		{"a sub-agent run with a run", map[string]any{"subagent": "sub_0123abcd"}, 1, true, "", "sub_0123abcd"},
		{"a sub-agent run with both", map[string]any{"profile": "dev/coder", "subagent": "sub_0123abcd"}, 2, true, "dev/coder", "sub_0123abcd"},
	}
	for _, c := range cases {
		inspector := &fakeProfileInspector{inspection: ownProfileInspection(), subagent: ownSubagentInspection()}
		tool := newProfileInfoTestTool(t, profileInfoTestSettings(), inspector)
		res, err := tool.ExecuteResult(context.Background(), c.arguments, tools.ExecutionContext{SessionKey: listCaller, AgentDepth: c.depth, ProcessOwner: "sub_ffffffff"})
		if err != nil || !res.Meta.OK {
			t.Fatalf("%s: %+v, %v", c.name, res, err)
		}
		switch {
		case c.subagent && (len(inspector.subagentRequests) != 1 || inspector.calls() != 0):
			t.Fatalf("%s: inspections %d profile, %d sub-agent", c.name, inspector.calls(), len(inspector.subagentRequests))
		case !c.subagent && (inspector.calls() != 1 || len(inspector.subagentRequests) != 0):
			t.Fatalf("%s: inspections %d profile, %d sub-agent", c.name, inspector.calls(), len(inspector.subagentRequests))
		case c.subagent:
			request := inspector.subagentRequests[0]
			if request.Profile != c.profile || request.Subagent != c.run || request.Execution.SessionKey != listCaller || request.Execution.ProcessOwner != "sub_ffffffff" || request.TranscriptDenied == nil {
				t.Fatalf("%s: request = %+v", c.name, request)
			}
		default:
			if request := inspector.requests[0]; request.Address != c.profile || request.Execution.AgentDepth != c.depth {
				t.Fatalf("%s: request = %+v", c.name, request)
			}
		}
	}
}

// Every failed inspection answers its class, never the reason text, a path or a loader diagnostic.
func TestProfileInfoAnswersEachInspectionFailure(t *testing.T) {
	secret := "/host/secret/profiles/dev/coder.json: invalid character"
	cases := []struct {
		err    error
		code   string
		status tools.Status
	}{
		{&ProfileInspectionError{Class: ProfileInspectionInvalidAddress}, "invalid_profile_ref", tools.StatusInvalidInput},
		{&ProfileInspectionError{Class: ProfileInspectionNoCaller}, "profile_caller_unknown", tools.StatusForbidden},
		{&ProfileInspectionError{Class: ProfileInspectionUnknown}, "unknown_profile", tools.StatusNotFound},
		{&ProfileInspectionError{Class: ProfileInspectionUnknownSubagent}, "unknown_subagent", tools.StatusNotFound},
		{&ProfileInspectionError{Class: ProfileInspectionTranscriptDenied}, "profile_denied", tools.StatusForbidden},
		{&ProfileInspectionError{Class: ProfileInspectionPathsHidden}, "profile_paths_hidden", tools.StatusForbidden},
		{&ProfileInspectionError{Class: ProfileInspectionUnavailable, Reason: secret}, "profile_unavailable", tools.StatusError},
		{errors.New(secret), "profile_unavailable", tools.StatusError},
		{&ProfileDeniedError{By: "session", Action: "read"}, "profile_denied", tools.StatusForbidden},
	}
	for _, c := range cases {
		tool := newProfileInfoTestTool(t, profileInfoTestSettings(), &fakeProfileInspector{err: c.err})
		v2, meta := profileV2(t, tool, `{"profile":"other/dev/reviewer"}`, tools.ExecutionContext{})
		requireProfileError(t, c.code, v2, meta, c.code)
		if meta.Status != c.status {
			t.Errorf("%s: status %s, want %s", c.code, meta.Status, c.status)
		}
		requireNoText(t, c.code, v2, "/host", "invalid character", "other/dev/reviewer")
		res, _ := tool.ExecuteResult(context.Background(), map[string]any{"profile": "other/dev/reviewer"}, tools.ExecutionContext{SessionKey: listCaller})
		requireNoText(t, c.code+" v1", res.Msg+res.Body, "/host", "invalid character")
	}
	v2, meta := profileV2(t, newProfileInfoTestTool(t, profileInfoTestSettings(), nil), `{}`, tools.ExecutionContext{})
	requireProfileError(t, "no inspector", v2, meta, "profile_unavailable")
}

// The caller's own profile shows the full body; another profile the restricted non-success
// result, with no path; both are bounded by response_max_bytes.
func TestProfileInfoRendersTheInspection(t *testing.T) {
	own := ownProfileInspection()
	tool := newProfileInfoTestTool(t, profileInfoTestSettings(), &fakeProfileInspector{inspection: own})
	v2, meta := profileV2(t, tool, `{}`, tools.ExecutionContext{})
	want := renderProfileInspection(own, 16384).Body
	requireProfileOK(t, "own", v2, meta, want)
	for _, part := range []string{"profile: \"dev/coder\"\n", "profile config path: \"/work/.jad/profiles/dev/coder.json\"\n", "config revision: ", "file revisions: ", "```json\n{\"description\":\"Codes\",\"limit\":1.50}\n```"} {
		if !strings.Contains(v2, part) {
			t.Fatalf("own body lacks %q:\n%s", part, v2)
		}
	}
	tokens := int64(77)
	foreign := ProfileInspection{Workspace: "main", Session: "other", Profile: "dev/reviewer", ContextTokens: &tokens}
	tool = newProfileInfoTestTool(t, profileInfoTestSettings(), &fakeProfileInspector{inspection: foreign})
	v2, meta = profileV2(t, tool, `{"profile":"other/dev/reviewer"}`, tools.ExecutionContext{})
	requireProfileError(t, "foreign", v2, meta, profileDetailUnavailableCode)
	if !strings.Contains(v2, "current input tokens: 77") {
		t.Fatalf("foreign = %s", v2)
	}
	requireNoText(t, "foreign", v2, "/state", "/work", "```")
	settings := profileInfoTestSettings()
	settings.ResponseMaxBytes = int64(len(want)) - 1
	tool = newProfileInfoTestTool(t, settings, &fakeProfileInspector{inspection: own})
	v2, meta = profileV2(t, tool, `{}`, tools.ExecutionContext{})
	if !meta.OK || meta.Status != tools.StatusOK {
		t.Fatalf("cut result is not ok: %+v\n%s", meta, v2)
	}
	for _, part := range []string{`"cut":true`, `"bytes":` + strconv.Itoa(len(want)), `"max_bytes":` + strconv.Itoa(len(want)-1), "profile: \"dev/coder\"\n", profileInfoCutMarker} {
		if !strings.Contains(v2, part) {
			t.Fatalf("cut result lacks %q:\n%s", part, v2)
		}
	}
	if strings.Contains(v2, "too_large") {
		t.Fatalf("cut result is a refusal:\n%s", v2)
	}
}

// The transcript guard is the caller's read path rules bound to its execution: it denies a
// transcript under a denied folder and admits another.
func TestProfileInfoTranscriptGuardIsTheCallersReadPolicy(t *testing.T) {
	dir := t.TempDir()
	denied, admitted := filepath.Join(dir, "denied", "messages.jsonl"), filepath.Join(dir, "open", "messages.jsonl")
	settings := profileInfoTestSettings()
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(denied)}}}
	var judged []bool
	inspector := &fakeProfileInspector{inspection: ownProfileInspection(), judge: func(request ProfileInspectionRequest) {
		judged = append(judged, request.TranscriptDenied(denied), request.TranscriptDenied(admitted))
	}}
	profileV2(t, newProfileInfoTestTool(t, settings, inspector), `{}`, tools.ExecutionContext{})
	if len(judged) != 2 || !judged[0] || judged[1] {
		t.Fatalf("guard = %v", judged)
	}
}

func TestProfileInfoSchemaValidates(t *testing.T) {
	tool := newProfileInfoTestTool(t, profileInfoTestSettings(), nil)
	for _, valid := range []string{`{}`, `{"profile":""}`, `{"profile":"dev/coder"}`} {
		if issues, err := tool.Validator.Validate([]byte(valid)); err != nil || len(issues) != 0 {
			t.Errorf("%s: %v %v", valid, issues, err)
		}
	}
	for _, invalid := range []string{`{"profile":1}`, `{"profile":null}`, `{"path":"x"}`} {
		if issues, err := tool.Validator.Validate([]byte(invalid)); err != nil || len(issues) == 0 {
			t.Errorf("%s validated", invalid)
		}
	}
}
