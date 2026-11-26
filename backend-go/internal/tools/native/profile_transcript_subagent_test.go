package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ptAddRun writes the manifest of a finished sub-agent run in storage and the transcript files of
// its folder: lines by file name (messages.jsonl, messages.backup.jsonl, messages.<tag>.jsonl).
func ptAddRun(t *testing.T, storage, id, owner string, files map[string][]string) {
	t.Helper()
	dir := filepath.Join(storage, "run-"+id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, lines := range files {
		ptTestWrite(t, filepath.Join(dir, name), lines...)
	}
	runs := filepath.Join(storage, subagentManifestDir)
	if err := os.MkdirAll(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := subagentManifest{Version: subagentManifestVersion, ID: id, Owner: owner, Agent: "finder", State: subagentRunDone, StartedAt: time.Now(), Dir: dir}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, id+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ptRunLines(text string) []string {
	return []string{ptTestUser(text), ptTestResponse(1, 1, ptTestReasoning("", "run secret"), ptTestMessage(text+" answer"))}
}

// ptSubagentFixture is the caller's profile with a sub-agent storage folder holding run one (the
// caller's own, with a default, a backup and a test file) and run two.
func ptSubagentFixture(t *testing.T) (*ptFixture, string) {
	f := newPTFixture(t)
	storage := filepath.Join(f.dir, "subagents")
	ptAddRun(t, storage, "sub_00000001", ptCaller, map[string][]string{
		"messages.jsonl": ptRunLines("run one live"), "messages.backup.jsonl": ptRunLines("run one old"), "messages.test.jsonl": ptRunLines("run one tag"),
	})
	ptAddRun(t, storage, "sub_00000002", ptCaller, map[string][]string{"messages.jsonl": ptRunLines("run two")})
	f.profiles.targets[""] = TranscriptTarget{Session: "demo", Profile: "dev/coder", SubagentDir: storage}
	return f, storage
}

func TestProfileTranscriptSubagentSelfDefault(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	f.settings.AllowChildren = false
	f.exec.AgentDepth, f.exec.ProcessOwner = 1, "sub_00000001"
	out := f.call(map[string]any{"source": "default"})
	if out.errorCode() != "" || out.head["subagent"] != "sub_00000001" || out.head["profile"] != nil || !strings.Contains(out.body, "run one live") {
		t.Fatalf("self read: %v %q", out.head, out.body)
	}
	if again := f.call(map[string]any{"subagent": "sub_00000001", "source": "default"}); again.errorCode() != "" || again.body != out.body {
		t.Fatalf("own id: %v %q", again.head, again.body)
	}
	// A depth-2 call is the grandchild's own run, whatever its parent's run info says.
	f.exec.AgentDepth, f.exec.ProcessOwner = 2, "sub_00000002"
	if got := f.call(map[string]any{"source": "default"}); !strings.Contains(got.body, "run two") || got.head["subagent"] != "sub_00000002" {
		t.Fatalf("depth 2: %v %q", got.head, got.body)
	}
	// Any run but its own needs allow_children.
	if got := f.call(map[string]any{"subagent": "sub_00000001"}); got.errorCode() != "profile_transcript_children_denied" {
		t.Fatalf("other run: %v", got.head)
	}
	f.exec.ProcessOwner = ""
	if got := f.call(map[string]any{}); got.errorCode() != "profile_transcript_children_denied" {
		t.Fatalf("no run id: %v", got.head)
	}
	f.settings.AllowChildren = true
	if got := f.call(map[string]any{"subagent": "sub_00000001", "source": "default"}); got.errorCode() != "" || !strings.Contains(got.body, "run one live") {
		t.Fatalf("other run allowed: %v %q", got.head, got.body)
	}
	if got := f.call(map[string]any{}); got.errorCode() != "no_such_run" {
		t.Fatalf("no run id allowed: %v", got.head)
	}
}

func TestProfileTranscriptSubagentSourcesAndProfileCaller(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	for source, want := range map[string]string{"default": "run one live", "backup": "run one old", "test": "run one tag", "": "run one live"} {
		out := f.call(map[string]any{"subagent": "sub_00000001", "source": source})
		if out.errorCode() != "" || out.head["subagent"] != "sub_00000001" || !strings.Contains(out.body, want) {
			t.Fatalf("source %q: %v %q", source, out.head, out.body)
		}
	}
	// A profile caller without subagent reads its profile as before.
	if out := f.call(map[string]any{"source": "default", "turn_part": []any{"3.1"}}); out.head["subagent"] != nil || out.body != "3.1 user: third question" {
		t.Fatalf("profile read: %v %q", out.head, out.body)
	}
	if out := f.call(map[string]any{"subagent": "sub_0000ffff"}); out.errorCode() != "no_such_run" {
		t.Fatalf("unknown run: %v", out.head)
	}
	if out := f.call(map[string]any{"subagent": "../x"}); out.errorCode() != "no_such_run" {
		t.Fatalf("malformed run: %v", out.head)
	}
}

func TestProfileTranscriptSubagentOnAnotherProfile(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	other := filepath.Join(f.dir, "other-subagents")
	ptAddRun(t, other, "sub_000000a1", "demo\x00dev/other", map[string][]string{"messages.jsonl": ptRunLines("other run")})
	f.profiles.targets["dev/other"] = TranscriptTarget{Session: "demo", Profile: "dev/other", SubagentDir: other}
	out := f.call(map[string]any{"profile": "dev/other", "subagent": "sub_000000a1"})
	if out.errorCode() != "" || out.head["profile"] != "demo/dev/other" || out.head["subagent"] != "sub_000000a1" || strings.Contains(out.body, "run secret") {
		t.Fatalf("profile and run: %v %q", out.head, out.body)
	}
	f.settings.AllowOtherReasoning = true
	if out := f.call(map[string]any{"profile": "dev/other", "subagent": "sub_000000a1"}); !strings.Contains(out.body, "run secret") {
		t.Fatalf("reasoning allowed: %v %q", out.head, out.body)
	}
	// The run is not on the caller's own profile, and the denied profile answers before any run lookup.
	if out := f.call(map[string]any{"subagent": "sub_000000a1"}); out.errorCode() != "no_such_run" {
		t.Fatalf("own profile: %v", out.head)
	}
	f.profiles.denied = map[string]bool{"dev/other": true}
	if out := f.call(map[string]any{"profile": "dev/other", "subagent": "sub_000000a1"}); out.errorCode() != "profile_denied" {
		t.Fatalf("denied profile: %v", out.head)
	}
	// A run another profile started needs that profile to admit the caller.
	f.profiles.denied = map[string]bool{"dev/third": true}
	ptAddRun(t, other, "sub_000000a2", "demo\x00dev/third", map[string][]string{"messages.jsonl": ptRunLines("third run")})
	f.profiles.targets["dev/third"] = TranscriptTarget{Session: "demo", Profile: "dev/third"}
	if out := f.call(map[string]any{"profile": "dev/other", "subagent": "sub_000000a2"}); out.errorCode() != "no_such_run" {
		t.Fatalf("unadmitted owner: %v", out.head)
	}
}

func TestProfileTranscriptSubagentCursorAndFile(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	storage := filepath.Join(f.dir, "subagents")
	lines := []string{}
	for turn := 1; turn <= 4; turn++ {
		lines = append(lines, ptTestUser("turn "+string(rune('a'+turn))), ptTestResponse(turn, 1, ptTestMessage("reply")))
	}
	ptAddRun(t, storage, "sub_00000003", ptCaller, map[string][]string{"messages.jsonl": lines})
	f.settings.MaxListEntries = 3
	f.settings.AllowChildren = false
	f.exec.AgentDepth, f.exec.ProcessOwner = 1, "sub_00000003"
	first := f.call(map[string]any{"source": "default"})
	cursor := first.cursor()
	if first.errorCode() != "" || cursor == "" {
		t.Fatalf("first page: %v", first.head)
	}
	if sub, ok := ProfileTranscriptCursorSubagent(cursor); !ok || sub != "sub_00000003" {
		t.Fatalf("cursor run = %q %v", sub, ok)
	}
	// A cursor continues without allow_children, as the read it came from; selectors with it conflict.
	if next := f.call(map[string]any{"cursor": cursor}); next.errorCode() != "" || next.head["subagent"] != "sub_00000003" || next.body == first.body {
		t.Fatalf("second page: %v %q", next.head, next.body)
	}
	if got := f.call(map[string]any{"cursor": cursor, "subagent": "sub_00000003"}); got.errorCode() != "profile_transcript_children_denied" {
		t.Fatalf("cursor and selector: %v", got.head)
	}
	f.exec.ProcessOwner = "sub_00000001"
	if got := f.call(map[string]any{"cursor": cursor}); got.errorCode() != "profile_transcript_children_denied" {
		t.Fatalf("another run's cursor: %v", got.head)
	}

	// file:// ignores profile and subagent.
	f.settings.AllowFile, f.settings.AllowChildren = true, true
	f.exec.AgentDepth, f.exec.ProcessOwner = 0, ""
	out := f.call(map[string]any{"source": "file://" + f.messages, "subagent": "sub_00000001", "turn_part": []any{"3.1"}})
	if out.errorCode() != "" || out.head["subagent"] != nil || out.body != "3.1 user: third question" {
		t.Fatalf("file: %v %q", out.head, out.body)
	}
	if ignored, _ := json.Marshal(out.head["ignored"]); string(ignored) != `["subagent"]` {
		t.Fatalf("ignored = %s", ignored)
	}
	f.exec.AgentDepth, f.exec.ProcessOwner = 1, "sub_00000001"
	if got := f.call(map[string]any{"source": "file://" + f.messages, "turn_part": []any{"3.1"}}); got.errorCode() != "" || got.head["ignored"] != nil {
		t.Fatalf("file from a run: %v", got.head)
	}
}

func TestProfileTranscriptSubagentUnknownKeyIgnored(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	res, err := f.tool().ExecuteResult(t.Context(), map[string]any{"subagent": "sub_00000001", "turns": "9", "source": "default"}, f.exec)
	if err != nil || res.Error != "" {
		t.Fatalf("%v %v", res.Error, err)
	}
}
