package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/tools"
)

type recordingTranscriptsOutput struct {
	pages []transcriptsPage
	fails []string
	inner nativeTranscriptsOutput
}

func (r *recordingTranscriptsOutput) rejectRemote() bool   { return r.inner.rejectRemote() }
func (r *recordingTranscriptsOutput) defaultOwnRuns() bool { return r.inner.defaultOwnRuns() }

func (r *recordingTranscriptsOutput) render(execution tools.ExecutionContext, page transcriptsPage) tools.Result {
	r.pages = append(r.pages, page)
	return r.inner.render(execution, page)
}

func (r *recordingTranscriptsOutput) fail(execution tools.ExecutionContext, status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	r.fails = append(r.fails, code)
	return r.inner.fail(execution, status, code, summary, information...)
}

func TestTranscriptsTypedItemFieldsMatchNativeLines(t *testing.T) {
	f := newRunsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Run with transcript (bytes), call, endedAt, agent with spaces.
	content := `{"type":"message"}` + "\n"
	f.addRun(t, "sub_11111111", runOwn, subagentRunDone, "my agent", "call_1", content, 10*time.Minute)

	// 2. Running run with no dir yet (no-transcript-yet, no call).
	f.addRun(t, "sub_22222222", runOwn, subagentRunRunning, "planner", "", "", 5*time.Minute)

	// 3. Queued run with dir created but no messages.jsonl yet (no-transcript-yet, with call).
	queuedDir := filepath.Join(f.storage, "call_3-0a1b2c3d")
	if err := os.MkdirAll(queuedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := newSubagentStore(f.storage, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_33333333",
		Owner:     runOwn,
		Agent:     "queued-agent",
		State:     subagentRunQueued,
		StartedAt: now.Add(-4 * time.Minute),
		Dir:       queuedDir,
	}); err != nil {
		t.Fatal(err)
	}

	// 4. Finished run with no transcript file (missing, endedAt set).
	f.addRun(t, "sub_44444444", runOwn, subagentRunFailed, "designer", "", "", 20*time.Minute)

	// 4b. Finished run with dir created but missing messages.jsonl (missing, call set).
	missingDir := filepath.Join(f.storage, "call_4b-0a1b2c3d")
	if err := os.MkdirAll(missingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := newSubagentStore(f.storage, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_4b4b4b4b",
		Owner:     runOwn,
		Agent:     "designer",
		State:     subagentRunDone,
		StartedAt: now.Add(-22 * time.Minute),
		EndedAt:   now.Add(-21 * time.Minute),
		Dir:       missingDir,
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Finished run with dir whose messages.jsonl is a directory (unreadable).
	badDir := filepath.Join(f.storage, "call_5-0a1b2c3d")
	if err := os.MkdirAll(filepath.Join(badDir, "messages.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := newSubagentStore(f.storage, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_55555555",
		Owner:     runOwn,
		Agent:     "reviewer",
		State:     subagentRunStopped,
		StartedAt: now.Add(-30 * time.Minute),
		EndedAt:   now.Add(-29 * time.Minute),
		Dir:       badDir,
	}); err != nil {
		t.Fatal(err)
	}

	rec := &recordingTranscriptsOutput{}
	tool, err := newTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, fakeSessions{"demo", "other"}, nil, remoteReader{}, rec)
	if err != nil {
		t.Fatal(err)
	}
	out := callTranscripts(t, tool, `{"path":"profile:dev/coder","limit":10}`, tools.ExecutionContext{SessionKey: runOwn})
	if len(rec.pages) != 1 {
		t.Fatalf("pages = %d, out=%s", len(rec.pages), out)
	}
	page := rec.pages[0]
	if page.levelKind != "runs" || !page.hasLimit || page.limit != 10 || page.more || page.nonpersistentRuns {
		t.Fatalf("unexpected page meta: %+v", page)
	}
	byKey := map[string]transcriptsItem{}
	for _, item := range page.items {
		byKey[item.key] = item
	}

	assertContainsAll := func(key string, parts ...string) transcriptsItem {
		t.Helper()
		item, ok := byKey[key]
		if !ok {
			t.Fatalf("missing item %s", key)
		}
		for _, part := range parts {
			if !strings.Contains(item.line, part) {
				t.Errorf("%s line %q missing %q", key, item.line, part)
			}
		}
		return item
	}

	bytesItem := assertContainsAll("sub_11111111", "done", "agent my agent", "call call_1", "19 bytes", "path subagent:sub_11111111")
	if bytesItem.selector != "subagent:sub_11111111" || bytesItem.state != subagentRunDone || bytesItem.sizeKind != transcriptsSizeBytes || bytesItem.bytes != 19 || bytesItem.call != "call_1" || bytesItem.agent != "my agent" {
		t.Errorf("bytesItem = %+v", bytesItem)
	}
	if !strings.Contains(bytesItem.line, "active "+bytesItem.active) {
		t.Errorf("bytesItem active %q not in line %q", bytesItem.active, bytesItem.line)
	}

	runningItem := assertContainsAll("sub_22222222", "running", "agent planner", "no transcript yet", "path subagent:sub_22222222")
	if runningItem.selector != "subagent:sub_22222222" || runningItem.state != subagentRunRunning || runningItem.sizeKind != transcriptsSizeNoTranscriptYet || runningItem.bytes != 0 || runningItem.call != "" || runningItem.agent != "planner" {
		t.Errorf("runningItem = %+v", runningItem)
	}
	if !strings.Contains(runningItem.line, "started "+runningItem.active) {
		t.Errorf("runningItem active %q not in line %q", runningItem.active, runningItem.line)
	}

	queuedItem := assertContainsAll("sub_33333333", "queued", "agent queued-agent", "call call_3", "no transcript yet", "path subagent:sub_33333333")
	if queuedItem.selector != "subagent:sub_33333333" || queuedItem.state != subagentRunQueued || queuedItem.sizeKind != transcriptsSizeNoTranscriptYet || queuedItem.bytes != 0 || queuedItem.call != "call_3" || queuedItem.agent != "queued-agent" {
		t.Errorf("queuedItem = %+v", queuedItem)
	}

	missingItem := assertContainsAll("sub_44444444", "failed", "agent designer", "no transcript yet", "path subagent:sub_44444444")
	if missingItem.selector != "subagent:sub_44444444" || missingItem.state != subagentRunFailed || missingItem.sizeKind != transcriptsSizeMissing || missingItem.bytes != 0 || missingItem.call != "" || missingItem.agent != "designer" {
		t.Errorf("missingItem = %+v", missingItem)
	}
	if !strings.Contains(missingItem.line, "ended "+missingItem.active) {
		t.Errorf("missingItem active %q not in line %q", missingItem.active, missingItem.line)
	}

	missingWithDirItem := assertContainsAll("sub_4b4b4b4b", "done", "agent designer", "call call_4b", "no transcript yet", "path subagent:sub_4b4b4b4b")
	if missingWithDirItem.selector != "subagent:sub_4b4b4b4b" || missingWithDirItem.state != subagentRunDone || missingWithDirItem.sizeKind != transcriptsSizeMissing || missingWithDirItem.bytes != 0 || missingWithDirItem.call != "call_4b" || missingWithDirItem.agent != "designer" {
		t.Errorf("missingWithDirItem = %+v", missingWithDirItem)
	}

	unreadableItem := assertContainsAll("sub_55555555", "stopped", "agent reviewer", "call call_5", "unreadable", "path subagent:sub_55555555")
	if unreadableItem.selector != "subagent:sub_55555555" || unreadableItem.state != subagentRunStopped || unreadableItem.sizeKind != transcriptsSizeUnreadable || unreadableItem.bytes != 0 || unreadableItem.call != "call_5" || unreadableItem.agent != "reviewer" {
		t.Errorf("unreadableItem = %+v", unreadableItem)
	}
	if !strings.Contains(unreadableItem.line, "ended "+unreadableItem.active) {
		t.Errorf("unreadableItem active %q not in line %q", unreadableItem.active, unreadableItem.line)
	}

	// Pagination facts (more, cursor, afterCursor, limit).
	rec.pages = nil
	_ = callTranscripts(t, tool, `{"path":"profile:dev/coder","limit":2}`, tools.ExecutionContext{SessionKey: runOwn})
	if len(rec.pages) != 1 || !rec.pages[0].more || rec.pages[0].cursor == "" || rec.pages[0].afterCursor || !rec.pages[0].hasLimit || rec.pages[0].limit != 2 || len(rec.pages[0].items) != 2 || rec.pages[0].total != 6 {
		t.Fatalf("paginated page 1 = %+v", rec.pages)
	}
	firstCursor := rec.pages[0].cursor
	rec.pages = nil
	_ = callTranscripts(t, tool, `{"cursor":"`+firstCursor+`"}`, tools.ExecutionContext{SessionKey: runOwn})
	if len(rec.pages) != 1 || rec.pages[0].more || !rec.pages[0].afterCursor || rec.pages[0].hasLimit || len(rec.pages[0].items) != 4 {
		t.Fatalf("paginated page 2 = %+v", rec.pages)
	}

	// Session items.
	rec.pages = nil
	out = callTranscripts(t, tool, `{"path":"sessions"}`, tools.ExecutionContext{SessionKey: runOwn})
	if len(rec.pages) != 1 || rec.pages[0].levelKind != "sessions" || rec.pages[0].hasLimit {
		t.Fatalf("sessions page = %+v, out=%s", rec.pages, out)
	}
	if len(rec.pages[0].items) != 2 {
		t.Fatalf("session items = %+v", rec.pages[0].items)
	}
	for _, item := range rec.pages[0].items {
		if item.selector != "session:"+item.key || !strings.Contains(item.line, "path "+item.selector) || !strings.Contains(item.line, "session "+item.key) {
			t.Errorf("session item mismatch: %+v", item)
		}
	}
}

func TestTranscriptsTypedFieldsOtherProfileAndOutsideSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	f := newRunsFixture(t)
	other := f.profiles.targets["demo|dev/reviewer"]
	other.SubagentDir = filepath.Join(f.dir, "storage-reviewer", ".subagents")
	other.PersistRuns = false
	f.profiles.targets["demo|dev/reviewer"] = other
	f.profiles.targets["|dev/reviewer"] = other

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "messages.jsonl"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other.SubagentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(other.SubagentDir, "call_x-0a1b2c3d")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := newSubagentStore(other.SubagentDir, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_66666666",
		Owner:     "demo\x00dev/reviewer",
		Agent:     "rev",
		State:     subagentRunDone,
		StartedAt: time.Now().UTC().Truncate(time.Second),
		Dir:       link,
	}); err != nil {
		t.Fatal(err)
	}

	rec := &recordingTranscriptsOutput{}
	tool, err := newTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil, remoteReader{}, rec)
	if err != nil {
		t.Fatal(err)
	}
	_ = callTranscripts(t, tool, `{"path":"profile:dev/reviewer"}`, tools.ExecutionContext{SessionKey: runOwn})
	if len(rec.pages) != 1 || !rec.pages[0].nonpersistentRuns || len(rec.pages[0].items) != 1 {
		t.Fatalf("pages = %+v", rec.pages)
	}
	item := rec.pages[0].items[0]
	if item.selector != "subagent:demo/dev/reviewer/sub_66666666" || item.sizeKind != transcriptsSizeUnreadable || item.bytes != 0 {
		t.Errorf("other profile unreadable item = %+v", item)
	}
	if !strings.Contains(item.line, "path "+item.selector) {
		t.Errorf("line %q missing selector %q", item.line, item.selector)
	}

	// Verify local fail sites route through transcriptsOutput.fail and nil output falls back identically.
	_ = callTranscripts(t, tool, `{}`, tools.ExecutionContext{SessionKey: runOwn})
	_ = callTranscripts(t, tool, `{"path":"profile:dev/nobody"}`, tools.ExecutionContext{SessionKey: runOwn})
	if len(rec.fails) != 2 || rec.fails[0] != "profiles_moved" || rec.fails[1] != "no_such_profile" {
		t.Errorf("rec.fails = %v", rec.fails)
	}

	nilOutputTool := &transcriptsTool{settings: f.settings, profiles: uniqueProfiles{f.profiles}}
	nativeTool, err := NewTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{}`, `{"path":"profile:dev/reviewer"}`} {
		gotRes := nilOutputTool.execute(context.Background(), mustParseJSONMap(t, args), tools.ExecutionContext{CallID: "c1", SessionKey: runOwn})
		got, err := tools.Render(tools.ResultFormatV2, "c1", gotRes)
		if err != nil {
			t.Fatal(err)
		}
		want := callTranscripts(t, nativeTool, args, tools.ExecutionContext{CallID: "c1", SessionKey: runOwn})
		if stripContentTokens(got) != stripContentTokens(want) {
			t.Errorf("%s nil output fallback != NewTranscriptsTool:\ngot:\n%s\nwant:\n%s", args, got, want)
		}
	}
}

func mustParseJSONMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := jsonUnmarshalMap(text, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func jsonUnmarshalMap(text string, target *map[string]any) error {
	return json.Unmarshal([]byte(text), target)
}

func stripContentTokens(text string) string {
	return contentTokenPattern.ReplaceAllString(text, "token=r_TOKEN")
}
