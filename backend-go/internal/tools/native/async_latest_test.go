package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// latestBlocksOf decodes the == <id> latest blocks of a v2 async response body.
func latestBlocksOf(t *testing.T, out string) []latestBlock {
	t.Helper()
	_, body, hasBody := strings.Cut(out, "\n")
	if !hasBody || body == "" {
		return nil
	}
	var blocks []latestBlock
	lines := strings.Split(body, "\n")
	for i := 0; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "== ") && strings.HasSuffix(lines[i], " latest") {
			id := strings.TrimSuffix(strings.TrimPrefix(lines[i], "== "), " latest")
			var textLines []string
			for i++; i < len(lines); i++ {
				if strings.HasPrefix(lines[i], "== ") {
					i--
					break
				}
				textLines = append(textLines, lines[i])
			}
			if i < len(lines)-1 && len(textLines) > 0 && textLines[len(textLines)-1] == "" {
				textLines = textLines[:len(textLines)-1]
			}
			blocks = append(blocks, latestBlock{ID: id, Text: strings.Join(textLines, "\n")})
		}
	}
	return blocks
}

func latestTextOf(t *testing.T, out, id string) string {
	t.Helper()
	for _, block := range latestBlocksOf(t, out) {
		if block.ID == id {
			return block.Text
		}
	}
	return ""
}

// latestFixture runs bash through exec and hands each run off as an async handle at once,
// so its output is read through the async tool's latest blocks.
type latestFixture struct{ execAsyncFixture }

func newLatestFixture(t *testing.T) latestFixture {
	t.Helper()
	return newLatestFixtureOn(t, newExecAsyncFixture(t))
}

// newShortBlockLatestFixture is newLatestFixture over newShortBlockExecFixture, for the test
// whose short positive wait_ms must expire into a handle.
func newShortBlockLatestFixture(t *testing.T) latestFixture {
	t.Helper()
	return newLatestFixtureOn(t, newShortBlockExecFixture(t))
}

func newLatestFixtureOn(t *testing.T, f execAsyncFixture) latestFixture {
	t.Helper()
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, f.root)
	settings.Child.TimeoutMs, settings.Child.MaxTimeoutMs = 20_000, 30_000
	settings.Child.Stdout = sessionfs.NativeBashStreamBudget{HeadBytes: 1024, TailBytes: 4096}
	settings.Child.Stderr = sessionfs.NativeBashStreamBudget{HeadBytes: 1024, TailBytes: 4096}
	execTool, err := NewExecTool(settings, "", f.host)
	if err != nil {
		t.Fatal(err)
	}
	f.exec = execTool
	return latestFixture{f}
}

// start runs command and returns the id of its handle.
func (f latestFixture) start(t *testing.T, owner, command string) string {
	t.Helper()
	arguments, _ := json.Marshal(map[string]any{"lang": "bash", "code": command, "wait_ms": 0})
	return execRunIDOf(t, f.run(t, owner, string(arguments)))
}

func (f latestFixture) status(t *testing.T, id string) string {
	t.Helper()
	return f.callAsync(t, "s1", map[string]any{"action": "status", "id": id})
}

// waitForOutput waits until the run's live output holds want, without reading a latest
// block (which would move its cursor).
func (f latestFixture) waitForOutput(t *testing.T, id, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.host.mu.Lock()
		run := f.host.shellRuns[id]
		f.host.mu.Unlock()
		if run != nil {
			if collector := run.watch.get(); collector != nil {
				rendered := collector.render()
				if strings.Contains(rendered.stdout.text+rendered.stderr.text, want) {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s never printed %q", id, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLatestShowsOnlyNewOutputOnTheSecondReturn(t *testing.T) {
	f := newLatestFixture(t)
	id := f.start(t, "s1", "sleep 0.3; echo first-line; sleep 0.5; echo second-line; sleep 30")
	f.waitForOutput(t, id, "first-line")
	first := latestTextOf(t, f.status(t, id), id)
	if !strings.Contains(first, "first-line") || !strings.Contains(first, "running") {
		t.Fatalf("first block:\n%s", first)
	}
	f.waitForOutput(t, id, "second-line")
	second := latestTextOf(t, f.status(t, id), id)
	if !strings.Contains(second, "second-line") || strings.Contains(second, "first-line") {
		t.Fatalf("second block must hold only the new line:\n%s", second)
	}
	third := latestTextOf(t, f.status(t, id), id)
	if !strings.Contains(third, "no new output since") || strings.Contains(third, "second-line") {
		t.Fatalf("third block must say nothing is new:\n%s", third)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

func TestLatestKeepsStdoutAndStderrApart(t *testing.T) {
	f := newLatestFixture(t)
	id := f.start(t, "s1", "sleep 0.3; echo to-out; echo to-err >&2; sleep 30")
	f.waitForOutput(t, id, "to-out")
	f.waitForOutput(t, id, "to-err")
	text := latestTextOf(t, f.status(t, id), id)
	out, err, found := strings.Cut(text, "[stderr]\n")
	if !found || !strings.Contains(out, "[stdout]\nto-out") || strings.Contains(out, "to-err") || !strings.HasPrefix(err, "to-err") {
		t.Fatalf("streams mixed:\n%s", text)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

func TestLatestCutsTheFrontWithAMarkerAndStripsControlCodes(t *testing.T) {
	f := newLatestFixture(t)
	id := f.start(t, "s1", `sleep 0.3; printf '\033[31m'; seq 1 600; printf 'END-MARK\033[0m\n'; sleep 30`)
	f.waitForOutput(t, id, "END-MARK")
	text := latestTextOf(t, f.status(t, id), id)
	if !strings.Contains(text, "…+") || !strings.Contains(text, " bytes earlier") || !strings.HasSuffix(strings.TrimSpace(text), "END-MARK") {
		t.Fatalf("want a front cut with a marker and the end kept:\n%s", text)
	}
	if _, body, _ := strings.Cut(text, "[stdout]\n"); strings.Contains(text, "\x1b") || len(body) > 500+len("…+99999 bytes earlier\n") {
		t.Fatalf("escape codes or too many bytes (cap 500 per stream):\n%q", text)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

func TestLatestStartToolReturnsTheBlockAndWaitContinuesFromIt(t *testing.T) {
	f := newShortBlockLatestFixture(t)
	out := f.run(t, "s1", `{"lang":"bash","code":"echo early; sleep 30","wait_ms":300}`)
	id := execRunIDOf(t, out)
	_, latest, _ := strings.Cut(out, "\n")
	if !strings.Contains(latest, "early") {
		t.Fatalf("the still-running start result lacks the latest block:\n%s", out)
	}
	if later := latestTextOf(t, f.status(t, id), id); strings.Contains(later, "early") || !strings.Contains(later, "no new output") {
		t.Fatalf("what the start call showed was shown again:\n%s", later)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

func TestLatestOfSeveralHandlesInOneWaitAndFinishedOnesAreUnchanged(t *testing.T) {
	f := newLatestFixture(t)
	a := f.start(t, "s1", "sleep 0.3; echo from-a; sleep 30")
	b := f.start(t, "s1", "sleep 0.3; echo from-b; sleep 30")
	done := f.start(t, "s1", "sleep 1; echo finished-text")
	f.waitForOutput(t, a, "from-a")
	f.waitForOutput(t, b, "from-b")
	out := f.callAsync(t, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("5000")})
	if !strings.Contains(out, "== "+done+" done") || !strings.Contains(out, "finished-text") {
		t.Fatalf("the finished handle must come back in full:\n%s", out)
	}
	blocks := latestBlocksOf(t, out)
	if len(blocks) != 2 {
		t.Fatalf("want one block per running handle, got %d:\n%s", len(blocks), out)
	}
	for _, block := range blocks {
		if block.ID == done {
			t.Fatalf("a finished handle got a latest block: %+v", block)
		}
	}
	if !strings.Contains(latestTextOf(t, out, a), "from-a") || !strings.Contains(latestTextOf(t, out, b), "from-b") {
		t.Fatalf("blocks:\n%+v", blocks)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": a})
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": b})
}

func TestLatestTotalIsCappedAcrossHandles(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.LatestBytes, cfg.LatestTotalBytes, cfg.LatestValueBytes = 100, 150, 40
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	// Oldest 60 bytes, then the newest 40: the ends are told apart, which all-x text cannot do.
	driver := &fakeLatestDriver{text: strings.Repeat("x", 60) + strings.Repeat("Z", 40)}
	_ = host.manager.AddDriver(driver)
	for _, id := range []string{"h1", "h2", "h3"} {
		if err := host.manager.Register(asyncmgr.Registration{ID: id, Owner: "s1", Kind: "fake"}); err != nil {
			t.Fatal(err)
		}
	}
	blocks := host.latestBlocks("s1", []string{"h1", "h2", "h3"})
	total := 0
	for _, block := range blocks {
		total += len(block.Text)
	}
	if total > 150 || len(blocks) != 2 || len(blocks[1].Text) != 50 {
		t.Fatalf("blocks = %d, total = %d, want 2 blocks within 150 bytes", len(blocks), total)
	}
	// The block that fits only in part keeps what is new (the Z tail) and says what it dropped,
	// marker included in the budget (P6BM-05).
	if second := blocks[1].Text; !strings.HasPrefix(second, "…+71 bytes earlier\n") || !strings.HasSuffix(second, strings.Repeat("Z", 29)) || strings.Contains(second, "x") {
		t.Fatalf("the cut block must keep its newest bytes and mark the rest:\n%q", second)
	}
	if driver.calls["h3"] != 0 {
		t.Fatalf("a handle past the cap must not move its cursor or be asked: %v", driver.calls)
	}
}

type fakeLatestDriver struct {
	text  string
	calls map[string]int
}

func (d *fakeLatestDriver) Kind() asyncmgr.Kind    { return "fake" }
func (d *fakeLatestDriver) Stop(id, reason string) {}
func (d *fakeLatestDriver) latest(id string, _ latestInfo, prev any, _ asyncmgr.Config, _ time.Time) (string, any) {
	if d.calls == nil {
		d.calls = map[string]int{}
	}
	d.calls[id]++
	return d.text, prev
}

func TestLatestForExecAndToolSmithHandles(t *testing.T) {
	f := newShortBlockExecFixture(t)
	started := f.run(t, "s1", `{"code":"echo exec-early; sleep 30","wait_ms":400}`)
	id := execRunIDOf(t, started)
	_, latest, _ := strings.Cut(started, "\n")
	if !strings.Contains(latest, "exec-early") {
		t.Fatalf("exec still-running result lacks the block:\n%s", started)
	}
	status := f.callAsync(t, "s1", map[string]any{"action": "status", "id": id})
	if text := latestTextOf(t, status, id); strings.Contains(text, "exec-early") || !strings.Contains(text, "no new output") {
		t.Fatalf("exec delta:\n%s", text)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

func appendActivity(t *testing.T, path string, lines ...string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func writeActivity(t *testing.T, path string, lines ...string) {
	t.Helper()
	writeTestTranscript(t, path, lines...)
}

func TestLatestActivityShowsCallsAndRepliesNeverReasoningAndOnlyNewSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	writeActivity(t, path,
		userLine("do the task"),
		answerLine(1, 1, map[string]any{"type": "reasoning", "summary": []any{map[string]any{"text": "PRIVATE-MUSING"}}}, callItem("c1", "read", `{"path":"/a/very/long/path/that/goes/on/and/on/and/on/and/on/and/on/and/on/and/on/and/on/and/on/and/on/and/on/file.go"}`)),
		resultLine("c1", "package a"),
	)
	cfg := asyncmgr.DefaultConfig()
	now := time.Now()
	info := latestInfo{state: asyncmgr.StateRunning, started: now.Add(-3 * time.Second)}
	text, next := activityLatest(path, info, nil, cfg, now, true)
	if !strings.Contains(text, "call read") || !strings.Contains(text, "transcript: "+path) || !strings.Contains(text, "last step 1.") || !strings.Contains(text, "last event") {
		t.Fatalf("first block:\n%s", text)
	}
	if strings.Contains(text, "PRIVATE-MUSING") || strings.Contains(text, "reasoning") {
		t.Fatalf("reasoning leaked:\n%s", text)
	}
	if strings.Contains(text, "on/and/on/and/on/and/on/and/on/and/on/and/on/and/on/and/on/and/on/file.go") {
		t.Fatalf("argument values must be shortened:\n%s", text)
	}
	appendActivity(t, path, answerLine(1, 2, textItem("the preview of my answer")))
	text, next = activityLatest(path, info, next, cfg, now, true)
	if !strings.Contains(text, "the preview of my answer") || strings.Contains(text, "call read") || !strings.Contains(text, "1 new step") {
		t.Fatalf("second block must show only the new reply:\n%s", text)
	}
	text, _ = activityLatest(path, info, next, cfg, now, true)
	if !strings.Contains(text, "no new activity since") || strings.Contains(text, "the preview of my answer") || !strings.Contains(text, "transcript: "+path) {
		t.Fatalf("third block:\n%s", text)
	}
}

func TestLatestActivityHonoursTheLineCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	lines := []string{userLine("go")}
	for i := 1; i <= 6; i++ {
		lines = append(lines, answerLine(1, i, callItem(fmt.Sprintf("c%d", i), "read", fmt.Sprintf(`{"path":"f%d.go"}`, i))), resultLine(fmt.Sprintf("c%d", i), "ok"))
	}
	writeActivity(t, path, lines...)
	cfg := asyncmgr.DefaultConfig()
	text, _ := activityLatest(path, latestInfo{state: asyncmgr.StateRunning, started: time.Now()}, nil, cfg, time.Now(), true)
	if strings.Count(text, "call read") != int(cfg.LatestLines) || !strings.Contains(text, "f6.go") || strings.Contains(text, "f3.go") {
		t.Fatalf("want the last %d calls only:\n%s", cfg.LatestLines, text)
	}
}

func TestSubagentHandleReportsItsActivityThroughAsyncStatus(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "child")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, "messages.jsonl")
	writeActivity(t, transcript, userLine("task"), answerLine(1, 1, callItem("c1", "read", `{"path":"one.go"}`)), resultLine("c1", "x"))
	release := make(chan struct{})
	started := make(chan struct{})
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(dir)
		close(started)
		select {
		case <-release:
			return SubagentResult{Text: "done"}, nil
		case <-ctx.Done():
			return SubagentResult{}, ctx.Err()
		}
	}}
	f := newSubagentAsyncFixtureV2(t, shortBlockConfig(), subagentSettings(agentNamed("explore")), launcher)
	out, meta := f.startMeta(t, "s1", map[string]any{"task": "look", "wait_ms": int64(400)})
	<-started
	id := runIDOf(t, out)
	// In v2, the transcript path is in meta.Transcript only (never in the model-visible text).
	_, latest, _ := strings.Cut(out, "\n")
	if !strings.Contains(latest, "call read") || !strings.Contains(latest, "last transcript step 1.1") || strings.Contains(out, transcript) || strings.Contains(latest, "(last step") {
		t.Fatalf("a sub-agent's start result must keep the last step without naming the path:\n%s", out)
	}
	if meta.Transcript != transcript {
		t.Fatalf("meta.Transcript = %q, want %q", meta.Transcript, transcript)
	}
	appendActivity(t, transcript, answerLine(1, 2, textItem("now halfway through")))
	status := f.callAsync(t, "s1", map[string]any{"action": "status", "id": id})
	if text := latestTextOf(t, status, id); !strings.Contains(text, "now halfway through") || strings.Contains(text, "call read") || strings.Contains(status, transcript) || !strings.Contains(text, "last transcript step 1.2") {
		t.Fatalf("a poll shows only the delta and keeps the path out of v2 text:\n%s", text)
	}
	if again := latestTextOf(t, f.callAsync(t, "s1", map[string]any{"action": "status", "id": id}), id); !strings.Contains(again, "no new activity") || strings.Contains(again, transcript) {
		t.Fatalf("a quiet poll holds only the delta without the path:\n%s", again)
	}
	close(release)
}

// Before the child has a transcript folder the result has no transcript item, so nothing may be
// left out of the latest block either: it says there is no transcript yet, and the path shows
// up in a later poll once the folder exists.
func TestSubagentStartResultWithoutFolderThenPollNamesTranscript(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "child")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, "messages.jsonl")
	writeActivity(t, transcript, userLine("task"), answerLine(1, 1, callItem("c1", "read", `{"path":"one.go"}`)), resultLine("c1", "x"))
	release, folder := make(chan struct{}), make(chan struct{})
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		select {
		case <-folder:
			request.OnTranscript(dir)
		case <-ctx.Done():
			return SubagentResult{}, ctx.Err()
		}
		select {
		case <-release:
			return SubagentResult{Text: "done"}, nil
		case <-ctx.Done():
			return SubagentResult{}, ctx.Err()
		}
	}}
	f := newSubagentAsyncFixtureV2(t, shortBlockConfig(), subagentSettings(agentNamed("explore")), launcher)
	out, meta := f.startMeta(t, "s1", map[string]any{"task": "look", "wait_ms": int64(100)})
	id := runIDOf(t, out)
	_, latest, _ := strings.Cut(out, "\n")
	if meta.Transcript != "" || strings.Contains(out, "messages.jsonl") || !strings.Contains(latest, "no transcript yet") {
		t.Fatalf("a run without a folder names no transcript:\n%s", out)
	}
	close(folder)
	deadline := time.Now().Add(5 * time.Second)
	for {
		text := latestTextOf(t, f.callAsync(t, "s1", map[string]any{"action": "status", "id": id}), id)
		if strings.Contains(text, "call read") && !strings.Contains(text, transcript) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a poll after the folder exists must name the transcript once with the news:\n%s", text)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
}

func TestProfileMessageHandleReportsTheTargetsActivity(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	transcript := filepath.Join(t.TempDir(), "messages.jsonl")
	writeActivity(t, transcript, userLine("hi"), answerLine(1, 1, textItem("working on the review")))
	messenger := &pathMessenger{controlMessenger: f.messenger, path: transcript}
	message, err := NewProfileMessageTool(sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024, MaxQueued: 4}, profileMessageTargets, messenger, f.host)
	if err != nil {
		t.Fatal(err)
	}
	f.message = message
	out := f.send(t, tools.ExecutionContext{SessionKey: "s1:main"}, 50)
	id := handleIDPattern.FindString(out)
	_, latest, _ := strings.Cut(out, "\n")
	if id == "" || !strings.Contains(latest, "last transcript step 1.") {
		t.Fatalf("still-running result lacks the activity block:\n%s", out)
	}
	// In v2, neither the running result nor the poll exposes host transcript paths.
	if strings.Contains(out, transcript) || strings.Contains(latest, "(last step") {
		t.Fatalf("latest repeats the transcript path:\n%s", out)
	}
	appendActivity(t, transcript, answerLine(1, 2, textItem("now halfway through")))
	status := callAsyncV2(t, f.async, "s1:main", map[string]any{"action": "status", "id": id})
	if text := latestTextOf(t, status, id); !strings.Contains(text, "now halfway through") || strings.Contains(text, "working on the review") || strings.Contains(status, transcript) {
		t.Fatalf("what ran before the handle started or was shown must not come back, and v2 omits host paths:\n%s", text)
	}
	f.messenger.run(t, 0).finish(ProfileMessageOutcome{Text: "ok"})
}

type pathMessenger struct {
	*controlMessenger
	path string
}

func (m *pathMessenger) Prepare(ctx context.Context, request ProfileMessageRequest) (ProfileMessagePlan, error) {
	plan, err := m.controlMessenger.Prepare(ctx, request)
	return pathPlan{plan: plan, path: m.path}, err
}

type pathPlan struct {
	plan ProfileMessagePlan
	path string
}

func (p pathPlan) Start(ctx context.Context) (ProfileMessageRun, error) { return p.plan.Start(ctx) }
func (p pathPlan) Transcripts() (string, string)                        { return p.path, "" }

func TestRemoteRunLatestNamesNoPaths(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, nil)
	out := f.start(t, remoteAgent, 100, remoteCaller)
	id := remoteRunHandle.FindString(out)
	_, latest, _ := strings.Cut(out, "\n")
	if id == "" || !strings.Contains(latest, "remote agent run rr_") || strings.Contains(latest, "/") {
		t.Fatalf("remote latest:\n%s", out)
	}
	status := f.asyncCall(t, map[string]any{"action": "status", "id": id})
	text := latestTextOf(t, status, id)
	if !strings.Contains(text, "remote agent run rr_") || strings.Contains(text, "transcript") || strings.Contains(text, "messages.jsonl") || strings.Contains(text, string(filepath.Separator)+"tmp") {
		t.Fatalf("a remote run must show its id only, no files:\n%s", text)
	}
	f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "late"})
}

func TestLatestIsNotShownForAFinishedHandle(t *testing.T) {
	f := newLatestFixture(t)
	id := f.start(t, "s1", "sleep 0.2; echo all-done")
	f.waitState(t, "s1", id, asyncmgr.StateDone)
	if status := f.status(t, id); len(latestBlocksOf(t, status)) != 0 {
		t.Fatalf("finished handle shows a latest block:\n%s", status)
	}
}

func TestLatestForARunningToolSmithShowsNewOutputOnlyThenNothingNew(t *testing.T) {
	f := newShortBlockToolSmithFixture(t, `echo smith-early; sleep 30`)
	started := f.run(t, "s1", `{"code":"return 1;","wait_ms":600}`)
	id := smithRunIDV2(t, started)
	_, latest, _ := strings.Cut(started, "\n")
	if !strings.Contains(latest, "smith-early") {
		t.Fatalf("the still-running start result lacks the latest block:\n%s", started)
	}
	status := f.callAsync(t, "s1", map[string]any{"action": "status", "id": id})
	if text := latestTextOf(t, status, id); strings.Contains(text, "smith-early") || !strings.Contains(text, "no new output since") {
		t.Fatalf("what the start call showed was shown again:\n%s", text)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

func TestIndexTranscriptTurnsFromResumesAtATurnStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	writeActivity(t, path,
		userLine("one"), answerLine(1, 1, textItem("a")),
		userLine("two"), answerLine(2, 1, textItem("b")),
		userLine("three"), answerLine(3, 1, textItem("c")),
	)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	ctx, maxLine := context.Background(), asyncmgr.DefaultConfig().LatestScanMaxBytes
	all, complete, err := indexTranscriptTurns(ctx, file, stat.Size(), maxLine)
	if err != nil || len(all) != 3 || all[2].number != 3 {
		t.Fatalf("whole index = %+v, complete %d, err %v", all, complete, err)
	}
	part, partComplete, err := indexTranscriptTurnsFrom(ctx, file, all[2].off, stat.Size(), maxLine, all[2].number)
	if err != nil || partComplete != complete {
		t.Fatalf("resumed index: complete %d, err %v, want complete %d", partComplete, err, complete)
	}
	if len(part) != 1 || part[0] != all[2] {
		t.Fatalf("resumed turns = %+v, want the tail of %+v", part, all)
	}
	// Nothing appended since: the resumed table is the turn it starts at, and the offset a
	// cursor already holds comes back unchanged rather than falling to 0.
	empty, emptyComplete, err := indexTranscriptTurnsFrom(ctx, file, stat.Size(), stat.Size(), maxLine, all[2].number)
	if err != nil || len(empty) != 1 || empty[0].off != stat.Size() || emptyComplete != stat.Size() {
		t.Fatalf("resume at the end = %+v, complete %d, err %v", empty, emptyComplete, err)
	}
	// A line the run is still writing is neither indexed nor reported as complete.
	half, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := half.WriteString(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"c`); err != nil {
		t.Fatal(err)
	}
	if err := half.Close(); err != nil {
		t.Fatal(err)
	}
	unfinished, unfinishedComplete, err := indexTranscriptTurnsFrom(ctx, file, all[2].off, stat.Size(), maxLine, all[2].number)
	if err != nil || unfinishedComplete != complete {
		t.Fatalf("half-written line: complete %d, err %v, want %d", unfinishedComplete, err, complete)
	}
	if len(unfinished) != 1 || unfinished[0] != all[2] {
		t.Fatalf("turns over a half-written line = %+v, want just %+v", unfinished, all[2])
	}
}

func TestResumeTranscriptTurnsFallsBackFromAStaleCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	writeActivity(t, path, userLine("one"), answerLine(1, 1, textItem("a")))
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	turn := int64(len(userLine("one")) + 1)
	if start, number := resumeTranscriptTurns(file, activityProgress{turnOff: turn, turn: 2}, stat.Size()); start != turn || number != 2 {
		t.Fatalf("resume = %d/%d, want %d/2", start, number, turn)
	}
	// A cursor whose turn start is not a line start any more, one that points past the end, and
	// one that never carried a turn all index the transcript from its beginning.
	for _, cursor := range []activityProgress{
		{turnOff: turn - 1, turn: 2},
		{turnOff: stat.Size() + 1, turn: 2},
		{turnOff: turn, turn: 0},
		{turnOff: 0, turn: 2},
	} {
		if start, number := resumeTranscriptTurns(file, cursor, stat.Size()); start != 0 || number != 0 {
			t.Fatalf("resume from %+v = %d/%d, want a whole index", cursor, start, number)
		}
	}
}

func TestLatestActivityIndexesOnlyTheTailAppendedSinceItsCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	head := []string{
		userLine("do the task"),
		answerLine(1, 1, callItem("c1", "read", `{"path":"one.go"}`)),
		resultLine("c1", "ok"),
	}
	// The first poll of a handle indexes the whole file, so turn 2 has to exist before it for
	// there to be a turn start to resume at; that is what a run's second turn looks like.
	writeActivity(t, path, append(head, userLine("and more"))...)
	appendActivity(t, path, messageLine("FIRST-NEWS"))
	cfg := asyncmgr.DefaultConfig()
	now := time.Now()
	info := latestInfo{state: asyncmgr.StateRunning, started: now.Add(-time.Minute)}
	text, next := activityLatest(path, info, nil, cfg, now, true)
	if !strings.Contains(text, "FIRST-NEWS") {
		t.Fatalf("first block:\n%s", text)
	}
	cursor, ok := next.(*activityProgress)
	if !ok || cursor.turnOff != int64(len(strings.Join(head, "\n")+"\n")) || cursor.turn != 2 {
		t.Fatalf("cursor = %+v, want a resume at the start of turn 2", cursor)
	}
	// Turn 1 now says its response was turn 8, which a poll that indexed from the beginning
	// would carry into turn 2 (9) while a poll that resumes at the cursor keeps the number it
	// already had (2). The head is rewritten in place, same length, so nothing else moves.
	before := strings.Join(head, "\n") + "\n"
	mangled := strings.Replace(before, `"session_turn":1`, `"session_turn":8`, 1)
	if len(mangled) != len(before) || mangled == before {
		t.Fatalf("the fixture did not rewrite the head: %q", mangled)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte(mangled), 0); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	appendActivity(t, path, messageLine("SECOND-NEWS"))
	text, next = activityLatest(path, info, cursor, cfg, now, true)
	if !strings.Contains(text, "SECOND-NEWS") || strings.Contains(text, "FIRST-NEWS") {
		t.Fatalf("second block:\n%s", text)
	}
	var step string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "SECOND-NEWS") {
			step = line
		}
	}
	if !strings.HasPrefix(step, "2.") {
		t.Fatalf("the resumed index lost the turn numbers its cursor held (a re-index from 0 numbers it 9):\n%s", text)
	}
	if again, _ := next.(*activityProgress); again == nil || again.turn != 2 || again.turnOff != cursor.turnOff {
		t.Fatalf("cursor after the second poll = %+v", next)
	}
}

// messageLine is an assistant reply as a plain message record: unlike answerLine it carries no
// session_turn, so it takes the turn number of the index around it.
func messageLine(text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}})
	return string(raw)
}

// A caller whose result already names the transcript asks activityLatest not to repeat the
// path: every branch keeps its news and the last step, as "last transcript step", and none
// names the file. The same branches with namePath keep "transcript: <path>" as before.
func TestLatestActivityWithoutPathNamesOnlyTheLastTranscriptStep(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	now := time.Now()
	info := latestInfo{state: asyncmgr.StateRunning, started: now.Add(-3 * time.Second)}

	t.Run("steps", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "messages.jsonl")
		writeActivity(t, path, userLine("do the task"), answerLine(1, 1, callItem("c1", "read", `{"path":"a.go"}`)), resultLine("c1", "package a"))
		text, next := activityLatest(path, info, nil, cfg, now, false)
		if !strings.Contains(text, "call read") || !strings.HasSuffix(text, "\nlast transcript step 1.1") || strings.Contains(text, path) || strings.Contains(text, "(last step") {
			t.Fatalf("news block:\n%s", text)
		}
		text, _ = activityLatest(path, info, next, cfg, now, false)
		if !strings.Contains(text, "no new activity since") || !strings.HasSuffix(text, "\nlast transcript step 1.1") || strings.Contains(text, path) {
			t.Fatalf("no-news block:\n%s", text)
		}
		text, _ = activityLatest(path, info, nil, cfg, now, true)
		if !strings.Contains(text, "transcript: "+path+" (last step 1.1)") || strings.Contains(text, "last transcript step") {
			t.Fatalf("with the path:\n%s", text)
		}
	})
	t.Run("no steps yet", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "messages.jsonl")
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		text, _ := activityLatest(path, info, nil, cfg, now, false)
		if !strings.HasSuffix(text, "; no steps yet") || strings.Contains(text, path) {
			t.Fatalf("no steps, no path:\n%s", text)
		}
		text, _ = activityLatest(path, info, nil, cfg, now, true)
		if !strings.HasSuffix(text, "; no steps yet\ntranscript: "+path) {
			t.Fatalf("no steps, with the path:\n%s", text)
		}
	})
	t.Run("too large", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "messages.jsonl")
		writeActivity(t, path, userLine("do the task"), answerLine(1, 1, textItem("working")))
		small := cfg
		small.LatestScanMaxBytes = 10
		text, _ := activityLatest(path, info, nil, small, now, false)
		if !strings.HasSuffix(text, "\ntranscript too large to summarize (latest_scan_max_bytes)") || strings.Contains(text, path) {
			t.Fatalf("too large, no path:\n%s", text)
		}
		text, _ = activityLatest(path, info, nil, small, now, true)
		if !strings.HasSuffix(text, "(latest_scan_max_bytes); transcript: "+path) {
			t.Fatalf("too large, with the path:\n%s", text)
		}
	})
}

type labelledMessenger struct {
	*pathMessenger
	label string
}

func (m *labelledMessenger) Prepare(ctx context.Context, request ProfileMessageRequest) (ProfileMessagePlan, error) {
	plan, err := m.pathMessenger.Prepare(ctx, request)
	return labelledPlan{pathPlan: plan.(pathPlan), label: m.label}, err
}

// labelledPlan is a target of another workspace: Transcripts is the file, TranscriptLabels is
// what the model is shown instead.
type labelledPlan struct {
	pathPlan
	label string
}

func (p labelledPlan) TranscriptLabels() (string, string) { return p.label, "" }

// A message to a profile of another workspace is shown by its name, never by the file of the
// other workspace: not in the running result, not in the polls of its handle, not in the final
// result's ref_transcript. The host still follows the file, so the activity is reported.
func TestProfileMessageHandleOfAnotherWorkspaceNamesNoPath(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	transcript := filepath.Join(t.TempDir(), "messages.jsonl")
	writeActivity(t, transcript, userLine("hi"), answerLine(1, 1, textItem("working on the review")))
	const label = "b:s1/review/reviewer"
	messenger := &labelledMessenger{pathMessenger: &pathMessenger{controlMessenger: f.messenger, path: transcript}, label: label}
	message, err := NewProfileMessageTool(sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024, MaxQueued: 4}, profileMessageTargets, messenger, f.host)
	if err != nil {
		t.Fatal(err)
	}
	f.message = message
	out := f.send(t, tools.ExecutionContext{SessionKey: "s1:main"}, 50)
	id := handleIDPattern.FindString(out)
	_, latest, _ := strings.Cut(out, "\n")
	if id == "" || strings.Contains(out, transcript) || !strings.Contains(latest, "last transcript step 1.") {
		t.Fatalf("the running result keeps no path and has the activity:\n%s", out)
	}
	appendActivity(t, transcript, answerLine(1, 2, textItem("now halfway through")))
	status := callAsyncV2(t, f.async, "s1:main", map[string]any{"action": "status", "id": id})
	if text := latestTextOf(t, status, id); !strings.Contains(text, "now halfway through") || strings.Contains(status, transcript) {
		t.Fatalf("a poll shows the news and never the file:\n%s", status)
	}
	f.messenger.run(t, 0).finish(ProfileMessageOutcome{Text: "ok"})
	waited, err := f.host.Manager().Wait(context.Background(), "s1:main", []string{id}, 5*time.Second)
	if err != nil || len(waited.Signals) != 1 || waited.Signals[0].RefTranscript != label {
		t.Fatalf("the finished handle's RefTranscript = %+v, err = %v", waited, err)
	}
	final := callAsyncV2(t, f.async, "s1:main", map[string]any{"action": "status", "id": id})
	if strings.Contains(final, transcript) {
		t.Fatalf("the finished handle's status leaked transcript path:\n%s", final)
	}
}

// full_tail shows a shell handle's kept output again from its start on status, list and wait, within
// latest_bytes per stream; the cursor still moves to the end, so the next ordinary call says nothing is new.
func TestAsyncFullTailShowsTheOutputAgainAndLeavesTheCursorAtTheEnd(t *testing.T) {
	f := newLatestFixture(t)
	id := f.start(t, "s1", "echo first-line; echo second-line; sleep 30")
	other := f.start(t, "s1", "echo other-line; sleep 30")
	f.waitForOutput(t, id, "second-line")
	f.waitForOutput(t, other, "other-line")
	first := latestTextOf(t, f.status(t, id), id)
	if !strings.Contains(first, "first-line") || !strings.Contains(first, "second-line") {
		t.Fatalf("first block:\n%s", first)
	}
	if quiet := latestTextOf(t, f.status(t, id), id); !strings.Contains(quiet, "no new output since") {
		t.Fatalf("an ordinary second poll must say nothing is new:\n%s", quiet)
	}
	calls := []struct {
		name      string
		arguments map[string]any
	}{
		{"status", map[string]any{"action": "status", "id": id, "full_tail": true}},
		{"list", map[string]any{"action": "list", "full_tail": true}},
		{"wait", map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("0"), "full_tail": true}},
		{"status of several", map[string]any{"action": "status", "ids": []any{id, other}, "full_tail": true}},
	}
	for _, call := range calls {
		full := latestTextOf(t, f.callAsync(t, "s1", call.arguments), id)
		if !strings.Contains(full, "first-line") || !strings.Contains(full, "second-line") || strings.Contains(full, "no new output since") {
			t.Fatalf("%s with full_tail must show the whole kept output again:\n%s", call.name, full)
		}
		if quiet := latestTextOf(t, f.status(t, id), id); !strings.Contains(quiet, "no new output since") || strings.Contains(quiet, "first-line") {
			t.Fatalf("after %s with full_tail an ordinary poll must say nothing is new:\n%s", call.name, quiet)
		}
	}
	refused := f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id, "full_tail": true})
	if !strings.Contains(refused, "invalid_field") || !strings.Contains(refused, "full_tail") {
		t.Fatalf("stop with full_tail must be refused as invalid_field:\n%s", refused)
	}
	if entry, err := f.host.Manager().Status("s1", id); err != nil || entry.State.Terminal() {
		t.Fatalf("a refused stop must leave the handle running: %+v err %v", entry, err)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": other})
}

// full_tail keeps latest_bytes per stream and latest_total_bytes per response: a long output is cut at
// its front with the earlier-bytes marker, never shown whole.
func TestAsyncFullTailStaysWithinTheLatestBudgets(t *testing.T) {
	f := newLatestFixture(t)
	id := f.start(t, "s1", "for i in $(seq 1 80); do echo yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy; done; echo END; sleep 30")
	f.waitForOutput(t, id, "END")
	f.status(t, id)
	cfg := f.host.Config()
	full := latestTextOf(t, f.callAsync(t, "s1", map[string]any{"action": "status", "id": id, "full_tail": true}), id)
	if !strings.Contains(full, "END") || !strings.Contains(full, "bytes earlier") || int64(len(full)) > cfg.LatestTotalBytes || strings.Count(full, "y") > int(cfg.LatestBytes) {
		t.Fatalf("full tail of %d bytes (latest_bytes %d, latest_total_bytes %d):\n%s", len(full), cfg.LatestBytes, cfg.LatestTotalBytes, full)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

// A shell handle that printed nothing still says so under full_tail.
func TestAsyncFullTailOfASilentHandleSaysNoOutputYet(t *testing.T) {
	f := newLatestFixture(t)
	id := f.start(t, "s1", "sleep 30")
	full := latestTextOf(t, f.callAsync(t, "s1", map[string]any{"action": "status", "id": id, "full_tail": true}), id)
	if !strings.Contains(full, "no output yet") || strings.Contains(full, "no new output since") {
		t.Fatalf("silent handle:\n%s", full)
	}
	f.callAsync(t, "s1", map[string]any{"action": "stop", "id": id})
}

// full_tail on an agent handle walks the transcript from its start again (the newest latest_lines steps,
// within latest_bytes), keeps the stored path and label of a cursor that has no transcript of its own (a
// profile_message handle), and moves the cursor to the current end.
func TestActivityLatestFullTailShowsRecentStepsAgainAndKeepsThePathAndLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	lines := []string{userLine("go")}
	for i := 1; i <= 6; i++ {
		lines = append(lines, answerLine(1, i, callItem(fmt.Sprintf("c%d", i), "read", fmt.Sprintf(`{"path":"f%d.go"}`, i))), resultLine(fmt.Sprintf("c%d", i), "ok"))
	}
	writeActivity(t, path, lines...)
	cfg := asyncmgr.DefaultConfig()
	now := time.Now()
	info := latestInfo{state: asyncmgr.StateRunning, started: now.Add(-time.Minute)}

	_, next := activityLatest(path, info, nil, cfg, now, true)
	quiet, next := activityLatest(path, info, next, cfg, now, true)
	if !strings.Contains(quiet, "no new activity since") || strings.Contains(quiet, "f6.go") {
		t.Fatalf("an ordinary poll after the first:\n%s", quiet)
	}
	full := info
	full.fullTail = true
	text, after := activityLatest(path, full, next, cfg, now, true)
	if strings.Count(text, "call read") != int(cfg.LatestLines) || !strings.Contains(text, "f6.go") || strings.Contains(text, "f3.go") || strings.Contains(text, "no new activity") || !strings.Contains(text, "step(s) in the tail") {
		t.Fatalf("full tail must show the last %d steps again:\n%s", cfg.LatestLines, text)
	}
	if cursor, ok := after.(*activityProgress); !ok || cursor.path != path || cursor.off != int64(len(strings.Join(lines, "\n")+"\n")) {
		t.Fatalf("cursor after a full tail = %+v, want the current end", after)
	}
	if again, _ := activityLatest(path, info, after, cfg, now, true); !strings.Contains(again, "no new activity since") {
		t.Fatalf("an ordinary poll after a full tail:\n%s", again)
	}

	// A profile_message handle passes no transcript: the path and the label come from its cursor.
	seeded := &activityProgress{path: path, label: "the other workspace's transcript", off: int64(len(strings.Join(lines, "\n") + "\n")), shownAt: now}
	if quiet, _ := activityLatest("", info, seeded, cfg, now, true); !strings.Contains(quiet, "no new activity since") {
		t.Fatalf("a seeded cursor at the end:\n%s", quiet)
	}
	text, after = activityLatest("", full, seeded, cfg, now, true)
	if !strings.Contains(text, "f6.go") || !strings.Contains(text, "transcript: the other workspace's transcript") || strings.Contains(text, path) {
		t.Fatalf("full tail of a cursor-only transcript must show the steps under its label:\n%s", text)
	}
	if cursor, ok := after.(*activityProgress); !ok || cursor.path != path || cursor.label != "the other workspace's transcript" {
		t.Fatalf("cursor after = %+v, want the stored path and label kept", after)
	}

	// An empty transcript has no steps yet; one with only the user's message has no activity yet,
	// which under full_tail is not "nothing new since" (there is no earlier block to be new after).
	empty := filepath.Join(t.TempDir(), "messages.jsonl")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if text, _ := activityLatest(empty, full, nil, cfg, now, false); !strings.HasSuffix(text, "; no steps yet") {
		t.Fatalf("empty transcript:\n%s", text)
	}
	userOnly := filepath.Join(t.TempDir(), "messages.jsonl")
	writeActivity(t, userOnly, userLine("go"))
	if text, _ := activityLatest(userOnly, full, nil, cfg, now, false); !strings.Contains(text, "\nno activity yet") || strings.Contains(text, "no new activity since") {
		t.Fatalf("a transcript with no call or reply:\n%s", text)
	}
	if text, _ := activityLatest(userOnly, info, nil, cfg, now, false); !strings.Contains(text, "no new activity since") {
		t.Fatalf("the ordinary poll of the same transcript:\n%s", text)
	}
}

// A transcript over latest_scan_max_bytes is not scanned under full_tail either.
func TestActivityLatestFullTailKeepsTheScanLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	writeActivity(t, path, userLine("go"), answerLine(1, 1, callItem("c1", "read", `{"path":"a.go"}`)), resultLine("c1", "ok"))
	cfg := asyncmgr.DefaultConfig()
	cfg.LatestScanMaxBytes = 10
	text, _ := activityLatest(path, latestInfo{state: asyncmgr.StateRunning, started: time.Now(), fullTail: true}, nil, cfg, time.Now(), false)
	if !strings.Contains(text, "transcript too large to summarize (latest_scan_max_bytes)") || strings.Contains(text, "call read") {
		t.Fatalf("over the scan limit:\n%s", text)
	}
}

// outputLatest under full_tail with a collector that holds nothing says "no output yet" once, and one that
// only ever got output that prints as nothing (an ANSI reset) says so, never "no new output since" (there is no earlier block to be new after).
func TestOutputLatestFullTailWithNothingToShow(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	now := time.Now()
	limits := bashStreamLimits{headBytes: 64, tailBytes: 64}
	info := latestInfo{state: asyncmgr.StateRunning, started: now.Add(-time.Second), fullTail: true}

	silent := newBashOutputCollector(limits, limits, 200, false)
	text, next := outputLatest(silent, info, nil, cfg, now)
	if text != "running 1s, no output yet" || strings.Contains(text, "no new output since") {
		t.Fatalf("silent collector: %q", text)
	}
	if cursor, ok := next.(*outputProgress); !ok || cursor.stdout != 0 || cursor.stderr != 0 {
		t.Fatalf("cursor = %+v", next)
	}

	blank := newBashOutputCollector(limits, limits, 200, false)
	blank.push(bashStdout, []byte("\x1b[0m"))
	text, next = outputLatest(blank, info, nil, cfg, now)
	if !strings.HasSuffix(text, "\nno printable output") || strings.Contains(text, "no new output since") {
		t.Fatalf("blank collector: %q", text)
	}
	if cursor, ok := next.(*outputProgress); !ok || cursor.stdout != 4 {
		t.Fatalf("cursor = %+v, want the produced end", next)
	}
	ordinary := info
	ordinary.fullTail = false
	if text, _ := outputLatest(blank, ordinary, next, cfg, now); !strings.Contains(text, "no new output since") {
		t.Fatalf("ordinary poll after: %q", text)
	}
}
