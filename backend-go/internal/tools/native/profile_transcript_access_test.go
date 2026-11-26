package native

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// The own profile is read whether it is named or not; another profile goes through the profile
// port, whose answer for a refused caller is profile_denied, and an unknown one names the nearest.
func TestProfileTranscriptProfileAddress(t *testing.T) {
	f := newPTFixture(t)
	f.addOther("dev/other", false)
	out := f.call(map[string]any{"profile": "dev/other"})
	if !strings.Contains(out.body, "1.1 user: other question") || out.head["profile"] == nil {
		t.Fatalf("other: %q %v", out.body, out.head)
	}
	f.profiles.targets["dev/coder"] = TranscriptTarget{Session: "demo", Profile: "dev/coder", Files: TranscriptFiles{Messages: f.messages, Backup: f.backup}}
	if out := f.call(map[string]any{"profile": "dev/coder", "source": "default"}); !strings.HasPrefix(out.body, "3.1 user: third question") || out.head["profile"] != nil {
		t.Fatalf("explicit own: %q %v", out.body, out.head)
	}
	f.profiles.denied = map[string]bool{"dev/other": true}
	if out := f.call(map[string]any{"profile": "dev/other"}); out.errorCode() != "profile_denied" || strings.Contains(out.text, "other question") {
		t.Fatalf("denied: %v", out.head)
	}
	if out := f.call(map[string]any{"profile": "dev/othr"}); out.errorCode() != "no_such_profile" || !strings.Contains(out.text, "dev/other") {
		t.Fatalf("unknown: %q", out.text)
	}
	if out := f.call(map[string]any{"profile": "not a profile"}); out.errorCode() != "invalid_profile" {
		t.Fatalf("invalid: %v", out.head)
	}
	if out := f.call(map[string]any{"profile": "local:ws/sess"}); out.errorCode() != "invalid_profile" {
		t.Fatalf("session address: %v", out.head)
	}
	noProfiles, err := NewProfileTranscriptTool(f.settings, TranscriptFiles{Messages: f.messages}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := f.callWith(noProfiles, f.exec, map[string]any{"profile": "dev/other"}); out.errorCode() != "profile_unavailable" {
		t.Fatalf("no port: %v", out.head)
	}
}

// Another profile's files are read by the path rules too.
func TestProfileTranscriptOtherProfileFilesFollowPathRules(t *testing.T) {
	f := newPTFixture(t)
	files := f.addOther("dev/other", false)
	f.settings.Policy.Paths = nil
	f.settings.Policy.Paths = append(f.settings.Policy.Paths, sessionfs.NativePathRule{Action: "deny", Path: files.Messages})
	if out := f.call(map[string]any{"profile": "dev/other"}); out.errorCode() != "path_denied" {
		t.Fatalf("head = %v", out.head)
	}
}

// Another profile's reasoning is private: it keeps its number, its list line hides it, a search
// does not see it and get_part refuses it, unless allow_other_reasoning.
func TestProfileTranscriptOtherProfileReasoning(t *testing.T) {
	f := newPTFixture(t)
	f.addOther("dev/other", false)
	out := f.call(map[string]any{"profile": "dev/other"})
	if want := "1.1 user: other question\n1.2 reasoning: [reasoning hidden]\n1.3 assistant: other answer"; out.body != want {
		t.Fatalf("body = %q", out.body)
	}
	if out := f.call(map[string]any{"profile": "dev/other", "search": []any{"secret"}}); out.errorCode() != "no_matching_parts" {
		t.Fatalf("search saw the reasoning: %q", out.text)
	}
	if out := f.call(map[string]any{"profile": "dev/other", "get_part": []any{"1.2"}}); out.errorCode() != "reasoning_denied" {
		t.Fatalf("get_part: %v", out.head)
	}
	if out := f.call(map[string]any{"profile": "dev/other", "get_part": []any{"1.3"}}); out.body != "== 1.3 assistant\nother answer" {
		t.Fatalf("other parts stay readable: %q", out.text)
	}
	// Your own reasoning is yours.
	if out := f.call(map[string]any{"search": []any{"alpha content"}}); out.errorCode() != "" {
		t.Fatalf("own: %v", out.head)
	}
	f.settings.AllowOtherReasoning = true
	if out := f.call(map[string]any{"profile": "dev/other", "get_part": []any{"1.2"}}); out.body != "== 1.2 reasoning\nsecret planning" {
		t.Fatalf("allowed: %q", out.text)
	}
	if out := f.call(map[string]any{"profile": "dev/other", "search": []any{"secret"}}); !strings.Contains(out.body, "1.2 reasoning: secret planning") {
		t.Fatalf("allowed search: %q", out.text)
	}
}

// A sub-agent reads nothing unless allow_children.
func TestProfileTranscriptChildren(t *testing.T) {
	f := newPTFixture(t)
	f.addOther("dev/other", false)
	f.exec.AgentDepth = 1
	f.settings.AllowChildren = false
	// Another profile's transcript is a child's read of someone else: refused without allow_children.
	if out := f.call(map[string]any{"profile": "dev/other"}); out.errorCode() != "profile_transcript_children_denied" {
		t.Fatalf("head = %v", out.head)
	}
	f.settings.AllowChildren = true
	if out := f.call(map[string]any{"profile": "dev/other"}); out.errorCode() != "" || out.head["profile"] == nil {
		t.Fatalf("head = %v", out.head)
	}
	// With no profile and no run a sub-agent reads itself, never its starter's transcript: a call
	// that knows no run of its own finds none.
	if out := f.call(map[string]any{}); out.errorCode() != "no_such_run" {
		t.Fatalf("head = %v", out.head)
	}
	f.settings.AllowChildren = false
	if out := f.call(map[string]any{}); out.errorCode() != "profile_transcript_children_denied" {
		t.Fatalf("head = %v", out.head)
	}
}

// Keys the schema does not know are not read: the catalog strips them and names them under
// ignored (T-070), and the tool itself does not refuse a direct call that has one.
func TestProfileTranscriptIgnoresUnknownKeys(t *testing.T) {
	f := newPTFixture(t)
	tool := f.tool()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	arguments, _ := json.Marshal(map[string]any{"source": "default", "turns": "3", "limit": 1, "turn_part": []any{"3.1"}})
	call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": "c1", "name": "profile_transcript", "arguments": string(arguments)})
	raw, _, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, f.exec)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	head, body, _ := strings.Cut(item.Output, "\n")
	if body != "3.1 user: third question" || !strings.Contains(head, `"ignored":["limit","turns"]`) && !strings.Contains(head, `"ignored":["turns","limit"]`) {
		t.Fatalf("output = %q", item.Output)
	}
	if issues, err := tool.Validator.Validate([]byte(`{"turns":"3"}`)); err != nil || len(issues) == 0 {
		t.Fatalf("the schema accepted an unknown key: %v %v", issues, err)
	}
	out := f.callWith(tool, f.exec, map[string]any{"source": "default", "turn_part": []any{"3.1"}})
	if out.errorCode() != "" {
		t.Fatalf("head = %v", out.head)
	}
	// A direct call with an unknown key is not refused either; the key has no effect.
	res, err := tool.ExecuteResult(context.Background(), map[string]any{"turns": "5", "turn_part": []any{"3.1"}, "source": "default"}, f.exec)
	if err != nil || res.Error != "" {
		t.Fatalf("%v %v", res.Error, err)
	}
}

// A cursor of another profile's page reads that profile again, with its access and rules.
func TestProfileTranscriptCursorKeepsTheProfile(t *testing.T) {
	f := newPTFixture(t)
	files := f.addOther("dev/other", false)
	var lines []string
	for turn := 1; turn <= 4; turn++ {
		lines = append(lines, ptTestUser("other question"), ptTestResponse(turn, 1, ptTestMessage("other answer")))
	}
	ptTestWrite(t, files.Messages, lines...)
	f.settings.MaxListEntries = 3
	page := f.call(map[string]any{"profile": "dev/other"})
	if page.cursor() == "" {
		t.Fatalf("no cursor: %q", page.text)
	}
	profile, _, ok := ProfileTranscriptCursorTarget(page.cursor())
	if !ok || profile != page.head["profile"] || profile == "" {
		t.Fatalf("cursor profile %q, head %v", profile, page.head["profile"])
	}
	next := f.call(map[string]any{"cursor": page.cursor()})
	if next.errorCode() != "" || !strings.Contains(next.body, "3.1 user: other question") || next.head["profile"] != page.head["profile"] {
		t.Fatalf("next = %q %v", next.text, next.head)
	}
	f.profiles.denied = map[string]bool{"dev/other": true}
	if out := f.call(map[string]any{"cursor": page.cursor()}); out.errorCode() != "profile_denied" {
		t.Fatalf("a cursor does not carry the access it was made with: %v", out.head)
	}
}

// No result names a file path, whatever the failure: the remote API relies on it.
func TestProfileTranscriptResultsCarryNoFilePath(t *testing.T) {
	f := newPTFixture(t)
	f.settings.HidePaths = true
	f.settings.AllowFile = true
	notes := f.dir + "/notes.txt"
	ptTestWrite(t, notes, "hello")
	calls := []map[string]any{
		{}, {"source": "backup"}, {"source": "test"}, {"source": "file://notes.txt"}, {"source": "file://missing.jsonl"},
		{"source": "file://../../../../etc/passwd"}, {"get_part": []any{"1.1"}}, {"get_part": []any{"99.9"}}, {"search": []any{"zzz"}},
	}
	for _, call := range calls {
		if out := f.call(call); strings.Contains(out.text, f.dir) {
			t.Errorf("%v: result names a path: %q", call, out.text)
		}
	}
	f.settings.ScanMaxBytes = 10
	if out := f.call(map[string]any{}); strings.Contains(out.text, f.dir) {
		t.Errorf("too large names a path: %q", out.text)
	}
}
