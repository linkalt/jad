package native

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/tools"
)

func setManifestTags(t *testing.T, f *runsFixture, id string, tags []string) {
	t.Helper()
	store := newSubagentStore(f.storage, nil)
	for _, manifest := range store.load() {
		if manifest.ID == id {
			manifest.Tags = tags
			if err := store.write(manifest); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("manifest %s not found", id)
}

func TestTranscriptsRunListingTags(t *testing.T) {
	f := newRunsFixture(t)
	f.addRun(t, "sub_aaaaaaaa", runOwn, subagentRunDone, "researcher", "call_00_abc", "{\"type\":\"message\"}\n", time.Hour)
	f.addRun(t, "sub_bbbbbbbb", runOwn, subagentRunRunning, "planner", "", "", time.Minute)
	f.addRun(t, "sub_cccccccc", runOwn, subagentRunDone, "researcher", "call_01_def", "", 2*time.Hour)
	f.addRun(t, "sub_dddddddd", runOwn, subagentRunDone, "researcher", "", "", 3*time.Hour)
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	outside := t.TempDir()
	link := filepath.Join(f.storage, "call_x-0a1b2c3d")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	store := newSubagentStore(f.storage, nil)
	for _, manifest := range store.load() {
		if manifest.ID == "sub_dddddddd" {
			manifest.Dir = link
			if err := store.write(manifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	recBefore := &recordingTranscriptsOutput{}
	toolBefore, err := newTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil, remoteReader{}, recBefore)
	if err != nil {
		t.Fatal(err)
	}
	_ = callTranscripts(t, toolBefore, `{"path":"dev/coder"}`, toolsExecutionRunOwn())
	tags := []string{`q"uote`, "a | b", "x y"}
	for _, id := range []string{"sub_aaaaaaaa", "sub_bbbbbbbb", "sub_cccccccc", "sub_dddddddd"} {
		setManifestTags(t, f, id, tags)
	}
	recAfter := &recordingTranscriptsOutput{}
	toolAfter, err := newTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil, remoteReader{}, recAfter)
	if err != nil {
		t.Fatal(err)
	}
	_ = callTranscripts(t, toolAfter, `{"path":"dev/coder"}`, toolsExecutionRunOwn())
	beforeByID := map[string]string{}
	for _, item := range recBefore.pages[0].items {
		beforeByID[item.key] = item.line
	}
	afterByID := map[string]string{}
	for _, item := range recAfter.pages[0].items {
		afterByID[item.key] = item.line
	}
	const segment = ` | tags ["q\"uote","a | b","x y"]`
	for id, suffix := range map[string]string{
		"sub_aaaaaaaa": " | active ",
		"sub_bbbbbbbb": " | no transcript yet | path ",
		"sub_cccccccc": " | no transcript yet | path ",
		"sub_dddddddd": " | unreadable: ",
	} {
		line := afterByID[id]
		index := strings.Index(line, segment)
		if index < 0 || !strings.HasPrefix(line[index+len(segment):], suffix) {
			t.Errorf("%s line lacks tags before %q: %s", id, suffix, line)
		}
		if got := strings.Replace(line, segment, "", 1); got != beforeByID[id] {
			t.Errorf("%s line differs apart from tags:\n%s\n%s", id, got, beforeByID[id])
		}
	}
	v2Out := f.calls(t, nil, `{"path":"dev/coder"}`)
	if strings.Contains(v2Out, "tags") {
		t.Errorf("v2 transcripts output should omit tags:\n%s", v2Out)
	}
}

func toolsExecutionRunOwn() tools.ExecutionContext {
	return tools.ExecutionContext{CallID: "call_1", SessionKey: runOwn}
}

func TestTranscriptsLiveRunTags(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	f := newRunsFixture(t)
	async := newSubagentAsyncFixture(t, asyncmgr.DefaultConfig(), localTagsSettings(agentNamed("explore")), blockedLauncher(release, nil))
	id := runIDOf(t, async.start(t, runOwn, map[string]any{"task": "go", "tags": []any{"live", "t|1"}, "wait_ms": int64(0)}))
	plain := runIDOf(t, async.start(t, runOwn, map[string]any{"task": "plain", "wait_ms": int64(0)}))
	f.target.Runs = async.manager
	f.set()
	rec := &recordingTranscriptsOutput{}
	tool, err := newTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, async.manager, remoteReader{}, rec)
	if err != nil {
		t.Fatal(err)
	}
	_ = callTranscripts(t, tool, `{"path":"dev/coder"}`, toolsExecutionRunOwn())
	lines := map[string]string{}
	for _, item := range rec.pages[0].items {
		lines[item.key] = item.line
	}
	if line := lines[id]; !strings.Contains(line, ` | tags ["live","t|1"]`) {
		t.Errorf("live tagged line: %s", line)
	}
	if line := lines[plain]; strings.Contains(line, "tags") {
		t.Errorf("live untagged line: %s", line)
	}
	v2Out := f.calls(t, async.manager, `{"path":"dev/coder"}`)
	if !strings.Contains(v2Out, id) || !strings.Contains(v2Out, plain) || strings.Contains(v2Out, "tags") {
		t.Errorf("v2 live run listing: %s", v2Out)
	}
	run := async.manager.byID(id)
	if got := run.view().tags; len(got) != 2 {
		t.Fatalf("tags = %v", got)
	}
}
