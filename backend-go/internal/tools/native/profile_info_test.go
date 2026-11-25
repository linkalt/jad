package native

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/webui"
)

func profileInfoTestSettings() sessionfs.ExtensionProfileInfoSettings {
	return sessionfs.ExtensionProfileInfoSettings{MaxEntries: 50, ScanMaxEntries: 2000, ResponseMaxBytes: 16384, AllowChildren: true}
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

// A call with another argument, a profile that is not text or a sub-agent caller is refused
// before anything is inspected, on the catalog route and on a direct call.
func TestProfileInfoRefusesBeforeInspecting(t *testing.T) {
	inspector := &fakeProfileInspector{inspection: ownProfileInspection()}
	tool := newProfileInfoTestTool(t, profileInfoTestSettings(), inspector)
	for arguments, code := range map[string]string{
		`{"profile":5}`:                        "validation_failed",
		`{"profile":null}`:                     "validation_failed",
		`{"profile":["dev/coder"]}`:            "validation_failed",
		`{"path":"dev/coder"}`:                 "unknown_argument",
		`{"section":"config"}`:                 "unknown_argument",
		`{"cursor":"abc"}`:                     "unknown_argument",
		`{"filters":["dev"],"limit":2}`:        "unknown_argument",
		`{"profile":"dev/coder","action":"x"}`: "unknown_argument",
	} {
		v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{})
		head := requireProfileError(t, arguments, v2, meta, code)
		if code == "unknown_argument" {
			keys, _ := head["keys"].([]any)
			if len(keys) == 0 || keys[0] == "profile" || !strings.Contains(v2, "takes only profile") {
				t.Fatalf("%s: %s", arguments, v2)
			}
		}
	}
	if v2, meta := profileV2(t, tool, `{"filters":["dev"],"limit":2}`, tools.ExecutionContext{}); meta.OK || !strings.Contains(v2, `"keys":["filters","limit"]`) {
		t.Fatalf("keys = %s", v2)
	}
	for _, direct := range []map[string]any{{"profile": 5}, {"profile": nil}, {"path": "dev/coder"}, {"profile": "", "section": "config"}} {
		res, err := tool.ExecuteResult(context.Background(), direct, tools.ExecutionContext{SessionKey: listCaller})
		if err != nil || res.Meta.OK || (res.Error != "invalid_input" && res.Error != "unknown_argument") {
			t.Fatalf("direct %v: %+v, %v", direct, res, err)
		}
	}
	for _, settings := range []bool{true, false} {
		s := profileInfoTestSettings()
		s.AllowChildren = settings
		child := newProfileInfoTestTool(t, s, inspector)
		for _, arguments := range []string{`{}`, `{"profile":"dev/coder"}`, `{"profile":"other/dev/reviewer"}`, `{"profile":"remote:peer/main/dev/coder"}`} {
			for _, depth := range []int{1, -1} {
				v2, meta := profileV2(t, child, arguments, tools.ExecutionContext{AgentDepth: depth})
				requireProfileError(t, "child "+arguments, v2, meta, "profile_children_denied")
			}
		}
	}
	if inspector.calls() != 0 || len(inspector.callerChecks()) != 0 {
		t.Fatalf("a refused call was inspected %d times, its caller checked %d", inspector.calls(), len(inspector.callerChecks()))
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
		{&ProfileInspectionError{Class: ProfileInspectionChildDenied}, "profile_children_denied", tools.StatusForbidden},
		{&ProfileInspectionError{Class: ProfileInspectionUnknown}, "unknown_profile", tools.StatusNotFound},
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
	head := requireProfileError(t, "too_large", v2, meta, "too_large")
	if head["bytes"] != float64(len(want)) {
		t.Fatalf("too_large head = %v", head)
	}
	requireNoText(t, "too_large", v2, "/state", "Codes")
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
