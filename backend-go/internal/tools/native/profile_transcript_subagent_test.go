package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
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

// ptWriteManifest records run id in storage with its folder at dir, wherever that is.
func ptWriteManifest(t *testing.T, storage, id, owner, dir string) {
	t.Helper()
	runs := filepath.Join(storage, subagentManifestDir)
	if err := os.MkdirAll(runs, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(subagentManifest{Version: subagentManifestVersion, ID: id, Owner: owner, Agent: "finder", State: subagentRunDone, StartedAt: time.Now(), Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, id+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProfileTranscriptSubagentLiveManager(t *testing.T) {
	f, storage := ptSubagentFixture(t)
	liveDir := filepath.Join(storage, "run-live")
	shadowDir := filepath.Join(storage, "run-shadow")
	for _, dir := range []string{liveDir, shadowDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ptTestWrite(t, filepath.Join(liveDir, "messages.jsonl"), ptRunLines("live only")...)
	ptTestWrite(t, filepath.Join(shadowDir, "messages.jsonl"), ptRunLines("live shadow")...)
	manager := &SubagentManager{runs: map[string]*subagentRun{
		"sub_0000aaaa": {id: "sub_0000aaaa", owner: ptCaller, agent: "finder", dir: liveDir},
		"sub_00000001": {id: "sub_00000001", owner: ptCaller, agent: "finder", dir: shadowDir},
	}}
	f.profiles.targets[""] = TranscriptTarget{Session: "demo", Profile: "dev/coder", SubagentDir: storage, Runs: manager}
	if out := f.call(map[string]any{"subagent": "sub_0000aaaa"}); out.errorCode() != "" || out.head["subagent"] != "sub_0000aaaa" || !strings.Contains(out.body, "live only") {
		t.Fatalf("live run without manifest: %v %q", out.head, out.body)
	}
	// The live manager wins over a manifest of the same id.
	out := f.call(map[string]any{"subagent": "sub_00000001", "source": "default"})
	if out.errorCode() != "" || !strings.Contains(out.body, "live shadow") || strings.Contains(out.body, "run one live") {
		t.Fatalf("precedence: %v %q", out.head, out.body)
	}
	// Without a profile port the tool's own storage and manager answer.
	tool, err := newProfileTranscriptToolWithRuns(f.settings, TranscriptFiles{Messages: f.messages, Backup: f.backup}, nil, remoteReader{}, false, storage, manager)
	if err != nil {
		t.Fatal(err)
	}
	got := f.callWith(tool, f.exec, map[string]any{"subagent": "sub_0000aaaa"})
	if got.errorCode() != "" || !strings.Contains(got.body, "live only") {
		t.Fatalf("no profile port: %v %q", got.head, got.body)
	}
	if got := f.callWith(tool, f.exec, map[string]any{"subagent": "sub_00000002"}); got.errorCode() != "" || !strings.Contains(got.body, "run two") {
		t.Fatalf("no profile port, manifest run: %v %q", got.head, got.body)
	}
	if got := f.callWith(tool, f.exec, map[string]any{"profile": "dev/other", "subagent": "sub_0000aaaa"}); got.errorCode() != "profile_unavailable" {
		t.Fatalf("no profile port, named profile: %v", got.head)
	}
}

func TestProfileTranscriptSubagentCallerReadsOthers(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	f.addOther("dev/other", false)
	f.settings.AllowChildren = true
	f.exec.AgentDepth, f.exec.ProcessOwner = 1, "sub_00000001"
	if out := f.call(map[string]any{"subagent": "sub_00000002"}); out.errorCode() != "" || out.head["subagent"] != "sub_00000002" || !strings.Contains(out.body, "run two") {
		t.Fatalf("another run: %v %q", out.head, out.body)
	}
	// A profile and no run reads the profile, not a run.
	out := f.call(map[string]any{"profile": "dev/other"})
	if out.errorCode() != "" || out.head["subagent"] != nil || out.head["profile"] != "demo/dev/other" || !strings.Contains(out.body, "other answer") {
		t.Fatalf("profile read: %v %q", out.head, out.body)
	}
	// With no run id and no run naming it, the call never falls back to the profile's transcript.
	f.exec.ProcessOwner = ""
	got := f.call(map[string]any{})
	if got.errorCode() != "no_such_run" || strings.Contains(got.body, "question") {
		t.Fatalf("no run id: %v %q", got.head, got.body)
	}
}

func TestProfileTranscriptSubagentProfileCallerAddresses(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	other := filepath.Join(f.dir, "other-subagents")
	ptAddRun(t, other, "sub_000000a1", "demo\x00dev/other", map[string][]string{"messages.jsonl": ptRunLines("other run")})
	f.profiles.targets["dev/other"] = TranscriptTarget{Session: "demo", Profile: "dev/other", SubagentDir: other}
	for _, profile := range []string{"dev/other", "demo/dev/other", "local:main/demo/dev/other"} {
		out := f.call(map[string]any{"profile": profile, "subagent": "sub_000000a1"})
		if out.errorCode() != "" || out.head["subagent"] != "sub_000000a1" || !strings.Contains(out.body, "other run") {
			t.Fatalf("address %q: %v %q", profile, out.head, out.body)
		}
	}
	// A profile caller naming no run still reads its own profile, with no run in the head.
	if out := f.call(map[string]any{"source": "default", "turn_part": []any{"3.1"}}); out.head["subagent"] != nil || out.body != "3.1 user: third question" {
		t.Fatalf("own profile: %v %q", out.head, out.body)
	}
	// A run on another profile shows reasoning once the setting allows it, and not before.
	f.settings.AllowOtherReasoning = true
	if out := f.call(map[string]any{"profile": "dev/other", "subagent": "sub_000000a1", "search": []any{"secret"}}); !strings.Contains(out.body, "run secret") {
		t.Fatalf("reasoning allowed: %v %q", out.head, out.body)
	}
}

func TestProfileTranscriptSubagentSourcesAndQueries(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	// A run with no backup answers the default source alone; a missing named source is no transcript.
	if out := f.call(map[string]any{"subagent": "sub_00000002"}); out.errorCode() != "" || !strings.Contains(out.body, "run two") {
		t.Fatalf("no backup: %v %q", out.head, out.body)
	}
	for _, source := range []string{"backup", "test", "other"} {
		if out := f.call(map[string]any{"subagent": "sub_00000002", "source": source}); out.errorCode() != "no_transcript" {
			t.Fatalf("source %q: %v %q", source, out.head, out.body)
		}
	}
	// Search reads the file the source names; with none, backup and default are one transcript.
	for source, want := range map[string]string{"backup": "run one old answer", "default": "run one live answer", "": "run one live answer"} {
		out := f.call(map[string]any{"subagent": "sub_00000001", "source": source, "search": []any{"answer"}})
		if out.errorCode() != "" || !strings.Contains(out.body, want) {
			t.Fatalf("search %q: %v %q", source, out.head, out.body)
		}
	}
	if out := f.call(map[string]any{"subagent": "sub_00000001", "source": "test", "part": []any{"user"}}); out.body != "1.1 user: run one tag" {
		t.Fatalf("part: %q", out.body)
	}
	if out := f.call(map[string]any{"subagent": "sub_00000001", "source": "default", "turn_part": []any{"1.1"}}); out.body != "1.1 user: run one live" {
		t.Fatalf("turn_part: %q", out.body)
	}
	if out := f.call(map[string]any{"subagent": "sub_00000001", "source": "backup", "get_part": []any{"1.1"}}); out.errorCode() != "" || !strings.Contains(out.body, "run one old") {
		t.Fatalf("get_part: %v %q", out.head, out.body)
	}
}

func TestProfileTranscriptSubagentCursorOnAnotherProfile(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	other := filepath.Join(f.dir, "other-subagents")
	var lines []string
	for turn := 1; turn <= 4; turn++ {
		lines = append(lines, ptTestUser("turn "+string(rune('a'+turn))), ptTestResponse(turn, 1, ptTestMessage("reply")))
	}
	ptAddRun(t, other, "sub_000000a1", "demo\x00dev/other", map[string][]string{"messages.jsonl": lines})
	f.profiles.targets["dev/other"] = TranscriptTarget{Session: "demo", Profile: "dev/other", SubagentDir: other}
	f.settings.MaxListEntries = 3
	first := f.call(map[string]any{"profile": "dev/other", "subagent": "sub_000000a1", "source": "default"})
	cursor := first.cursor()
	if first.errorCode() != "" || cursor == "" {
		t.Fatalf("first page: %v", first.head)
	}
	next := f.call(map[string]any{"cursor": cursor})
	if next.errorCode() != "" || next.head["subagent"] != "sub_000000a1" || next.head["profile"] != "demo/dev/other" || next.body == first.body {
		t.Fatalf("second page: %v %q", next.head, next.body)
	}
	for _, extra := range []map[string]any{{"subagent": "sub_000000a1"}, {"profile": "dev/other"}} {
		extra["cursor"] = cursor
		if got := f.call(extra); got.errorCode() != "conflicting_selectors" {
			t.Fatalf("cursor and %v: %v", extra, got.head)
		}
	}
}

func TestProfileTranscriptSubagentFileEdges(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	f.settings.AllowFile = true
	out := f.call(map[string]any{"source": "file://" + f.messages, "profile": "dev/other", "subagent": "sub_00000001", "turn_part": []any{"3.1"}})
	if ignored, _ := json.Marshal(out.head["ignored"]); out.errorCode() != "" || string(ignored) != `["profile","subagent"]` || out.head["subagent"] != nil || out.body != "3.1 user: third question" {
		t.Fatalf("both ignored: %v %q", out.head, out.body)
	}
	f.settings.AllowChildren = false
	f.exec.AgentDepth, f.exec.ProcessOwner = 1, "sub_00000001"
	// A file:// read is no read of the run itself: it needs allow_children.
	for _, arguments := range []map[string]any{{"source": "file://" + f.messages}, {"source": "file://" + f.messages, "subagent": "sub_00000002"}} {
		if got := f.call(arguments); got.errorCode() != "profile_transcript_children_denied" {
			t.Fatalf("file from a run %v: %v", arguments, got.head)
		}
	}
	f.settings.AllowChildren = true
	if got := f.call(map[string]any{"source": "file://" + f.messages, "turn_part": []any{"3.1"}}); got.head["ignored"] != nil {
		t.Fatalf("omitted subagent is not ignored: %v", got.head)
	}
}

func TestProfileTranscriptSubagentContainmentAndRules(t *testing.T) {
	f, storage := ptSubagentFixture(t)
	elsewhere := filepath.Join(f.dir, "elsewhere")
	ptAddRun(t, elsewhere, "sub_0000bbbb", ptCaller, map[string][]string{"messages.jsonl": ptRunLines("escaped")})
	outside := filepath.Join(elsewhere, "run-sub_0000bbbb")
	ptWriteManifest(t, storage, "sub_0000bbbb", ptCaller, outside)
	// A manifest whose folder lies outside the storage is dropped on load, so the run has no transcript.
	if out := f.call(map[string]any{"subagent": "sub_0000bbbb"}); out.errorCode() != "no_transcript" || strings.Contains(out.text, "escaped") {
		t.Fatalf("manifest dir outside storage: %v", out.head)
	}
	// A live run whose folder lies outside it is denied by the tool.
	manager := &SubagentManager{runs: map[string]*subagentRun{"sub_0000dddd": {id: "sub_0000dddd", owner: ptCaller, dir: outside}}}
	f.profiles.targets[""] = TranscriptTarget{Session: "demo", Profile: "dev/coder", SubagentDir: storage, Runs: manager}
	if out := f.call(map[string]any{"subagent": "sub_0000dddd"}); out.errorCode() != "path_denied" || strings.Contains(out.text, "escaped") {
		t.Fatalf("live dir outside storage: %v", out.head)
	}
	f.profiles.targets[""] = TranscriptTarget{Session: "demo", Profile: "dev/coder", SubagentDir: storage}
	link := filepath.Join(storage, "run-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	ptWriteManifest(t, storage, "sub_0000cccc", ptCaller, link)
	if out := f.call(map[string]any{"subagent": "sub_0000cccc"}); out.errorCode() != "path_denied" || strings.Contains(out.text, "escaped") {
		t.Fatalf("symlink out of storage: %v", out.head)
	}
	// A read path rule that denies the run's transcript.
	f.settings.Policy.Paths = append(f.settings.Policy.Paths, sessionfs.NativePathRule{Action: "deny", Path: filepath.Join(storage, "run-sub_00000002", "messages.jsonl")})
	if out := f.call(map[string]any{"subagent": "sub_00000002"}); out.errorCode() != "path_denied" || strings.Contains(out.text, "run two") {
		t.Fatalf("denied file: %v", out.head)
	}
	if out := f.call(map[string]any{"subagent": "sub_00000001", "source": "default"}); out.errorCode() != "" {
		t.Fatalf("another run is not denied: %v", out.head)
	}
}

func TestProfileTranscriptSubagentRemoteProfile(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	f.settings.Remotes = []string{"peer"}
	build := func(reader remoteReader) tools.Tool {
		tool, err := newProfileTranscriptTool(f.settings, TranscriptFiles{}, nil, reader, false)
		if err != nil {
			t.Fatal(err)
		}
		return tool
	}
	reader := readerWithEntry(t, `"review/*"`)
	// The peer is example.invalid: a call that reached it would fail as a remote error, not as this.
	if out := f.callWith(build(reader), f.exec, map[string]any{"profile": "remote:peer/main/review/a", "subagent": "sub_00000001"}); out.errorCode() != "transcript_subagent_denied" {
		t.Fatalf("remote profile and run: %v %q", out.head, out.body)
	}
	if out := f.callWith(build(reader), f.exec, map[string]any{"profile": "remote:peer/main/dev/coder", "subagent": "sub_00000001"}); out.errorCode() != "remote_not_allowed" {
		t.Fatalf("not allowed is judged first: %v", out.head)
	}
	other := reader
	other.names = []string{"another"}
	if out := f.callWith(build(other), f.exec, map[string]any{"profile": "remote:peer/main/review/a", "subagent": "sub_00000001"}); out.errorCode() != "unknown_remote" {
		t.Fatalf("unknown remote is judged first: %v", out.head)
	}
}

func TestProfileTranscriptSubagentCatalogDropsUnknownKey(t *testing.T) {
	f, _ := ptSubagentFixture(t)
	catalog, err := tools.NewCatalog([]tools.Tool{f.tool()})
	if err != nil {
		t.Fatal(err)
	}
	arguments, _ := json.Marshal(map[string]any{"subagent": "sub_00000001", "source": "default", "bogus": "x"})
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
	if !strings.Contains(head, `"subagent":"sub_00000001"`) || !strings.Contains(head, `"ignored":["bogus"]`) || !strings.Contains(body, "run one live") {
		t.Fatalf("output = %q", item.Output)
	}
}
