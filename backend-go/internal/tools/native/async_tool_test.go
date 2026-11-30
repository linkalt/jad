package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var sampleAsyncManifest = filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "async.json")

type asyncFakeDriver struct {
	host       *AsyncHost
	mu         sync.Mutex
	stop       []string
	latestText string
}

func (d *asyncFakeDriver) latest(id string, info latestInfo, progress any, cfg asyncmgr.Config, now time.Time) (string, any) {
	if d.latestText == "" {
		return "", progress
	}
	return d.latestText, progress
}

func (d *asyncFakeDriver) Kind() asyncmgr.Kind { return "fake" }

func (d *asyncFakeDriver) Stop(id, reason string) {
	d.mu.Lock()
	d.stop = append(d.stop, id)
	d.mu.Unlock()
	_, _ = d.host.Manager().Complete(id, asyncmgr.Result{State: asyncmgr.StateStopped, Reason: reason})
}

func asyncConfig(t *testing.T) sessionfs.SessionConfig {
	t.Helper()
	dir := t.TempDir()
	return sessionfs.SessionConfig{
		SettingPath:         filepath.Join(dir, "setting.json"),
		ToolDefinitionPaths: []string{sampleAsyncManifest},
		StoragePaths:        sessionfs.SessionStoragePaths{ToolStorage: filepath.Join(dir, "tools")},
		NativeAsync:         &sessionfs.NativeAsyncSettings{Config: asyncmgr.DefaultConfig()},
	}
}

// shortWaitConfig is the production async config with the wait floor (min_wait_ms) off, for
// tests whose deliberately short positive wait_ms must expire as asked.
func shortWaitConfig() asyncmgr.Config {
	cfg := asyncmgr.DefaultConfig()
	cfg.MinWaitMs = 0
	return cfg
}

func newAsyncToolFixture(t *testing.T) (tools.Tool, *AsyncHost, *asyncFakeDriver) {
	t.Helper()
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), shortWaitConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	driver := &asyncFakeDriver{host: host}
	if err := host.Manager().AddDriver(driver); err != nil {
		t.Fatal(err)
	}
	tool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	return tool, host, driver
}

func callAsync(t *testing.T, tool tools.Tool, owner string, arguments map[string]any) string {
	t.Helper()
	return callAsyncFormat(t, tool, owner, arguments)
}

// callAsyncV2 is callAsync under the v2 result format, whatever the package default is.
func callAsyncV2(t *testing.T, tool tools.Tool, owner string, arguments map[string]any) string {
	t.Helper()
	return callAsyncFormat(t, tool, owner, arguments)
}

func callAsyncFormat(t *testing.T, tool tools.Tool, owner string, arguments map[string]any) string {
	t.Helper()
	if tool.NormalizeArguments != nil {
		arguments = tool.NormalizeArguments(arguments)
	}
	output, err := execToolText(tool, context.Background(), arguments, tools.ExecutionContext{CallID: "c1", SessionKey: owner})
	if err != nil {
		t.Fatal(err)
	}
	return output
}

func TestAsyncToolIsRegisteredFromTheSampleManifest(t *testing.T) {
	catalog, err := BuildCatalog(asyncConfig(t))
	if err != nil {
		t.Fatalf("BuildCatalog: %v", err)
	}
	definitions := catalog.Definitions()
	if len(definitions) != 1 || definitions[0].ID != asyncToolID || definitions[0].Name != "async" {
		t.Fatalf("definitions = %#v", definitions)
	}
}

func TestAsyncToolRequiresItsManifest(t *testing.T) {
	config := asyncConfig(t)
	config.ToolDefinitionPaths = nil
	if _, err := BuildCatalog(config); err == nil || !strings.Contains(err.Error(), "tools.native.async is configured but native.async is missing from tool_definition_paths") {
		t.Fatalf("error = %v", err)
	}
}

func TestAsyncToolAbsentWhenNotConfigured(t *testing.T) {
	catalog, err := BuildCatalog(sessionfs.SessionConfig{SettingPath: "setting.json"})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Definitions()) != 0 {
		t.Fatalf("definitions = %v", catalog.Definitions())
	}
}

func TestAsyncToolChangesStateOnlyForStop(t *testing.T) {
	catalog, err := BuildCatalog(asyncConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		`{"action":"wait","wait_ms":5}`: false, `{"action":"list"}`: false, `{"action":"status","id":"x"}`: false,
		`{"action":"stop","id":"x"}`: true, `{"action":"kill","id":"x"}`: true, `{"action":"stop","ids":["x","y"]}`: true, `{"action":"kill","ids":["x","y"]}`: true, `{"id":"x"}`: false, `{}`: false, `{"wait_ms":1}`: false,
	} {
		raw, _ := json.Marshal(map[string]string{"name": "async", "arguments": name})
		if got := catalog.ChangesState(raw); got != want {
			t.Errorf("ChangesState(%s) = %t, want %t", name, got, want)
		}
	}
}

// A sub-agent has async by default (scoped to its own run), like a profile, and scripts never call it.
func TestAsyncToolIsDefaultForASubagentAndNeverInAScript(t *testing.T) {
	tool, _, _ := newAsyncToolFixture(t)
	chosen := childNamesOf(t, agentNamed("plain"), nil, readOnlyTool("read"), tool)
	if !containsName(chosen, "async") {
		t.Fatalf("a child without a tools list did not get async: %v", chosen)
	}
	if !containsName(sessionfs.NativeToolSmithExcludedTools(), "async") {
		t.Fatal("tool_smith scripts may call async")
	}
}

func TestAsyncToolWaitReturnsEveryReadyHandleAndConsumesThem(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	m := host.Manager()
	for _, id := range []string{"h1", "h2", "h3"} {
		if err := m.Register(asyncmgr.Registration{ID: id, Owner: "s1", Kind: "fake", Label: "job " + id}); err != nil {
			t.Fatal(err)
		}
	}
	results := t.TempDir()
	for _, id := range []string{"h1", "h2"} {
		// The result files exist: a missing one would add a ref_error line.
		ref := filepath.Join(results, id)
		if err := os.WriteFile(ref, []byte("out-"+id), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Complete(id, asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Code: "0", Summary: "out-" + id, Ref: ref}); err != nil {
			t.Fatal(err)
		}
	}
	out := callAsyncV2(t, tool, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("2000")})
	for _, want := range []string{"{\"pending\":1}\n", "== h1 done\nout-h1", "== h2 done\nout-h2"} {
		if !strings.Contains(out, want) {
			t.Errorf("wait output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, filepath.Join(results, "h1")) {
		t.Errorf("a v2 wait shows no result path:\n%s", out)
	}
	if strings.Contains(out, "out-h3") {
		t.Errorf("wait returned an unfinished handle:\n%s", out)
	}
	again := callAsyncV2(t, tool, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("0")})
	if strings.Contains(again, "out-h1") || !strings.HasPrefix(again, "{\"pending\":1}") {
		t.Errorf("a delivered signal came back:\n%s", again)
	}
}

func TestAsyncToolWaitWakesOnCompletion(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	m := host.Manager()
	if err := m.Register(asyncmgr.Registration{ID: "slow", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = m.Complete("slow", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "woke"})
	}()
	begun := time.Now()
	out := callAsyncV2(t, tool, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("10000")})
	if !strings.Contains(out, "woke") || time.Since(begun) > 5*time.Second {
		t.Fatalf("wait did not wake on completion (%v):\n%s", time.Since(begun), out)
	}
}

func TestAsyncToolOwnerIsolation(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	if err := host.Manager().Register(asyncmgr.Registration{ID: "mine", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"status", "stop"} {
		out := callAsyncV2(t, tool, "s2", map[string]any{"action": action, "id": "mine"})
		if !strings.Contains(out, "unknown_handle") {
			t.Errorf("%s by another session = %s", action, out)
		}
	}
	if list := callAsyncV2(t, tool, "s2", map[string]any{"action": "list"}); strings.Contains(list, "mine") {
		t.Errorf("another session lists the handle:\n%s", list)
	}
}

func TestAsyncToolStopStatusAndList(t *testing.T) {
	tool, host, driver := newAsyncToolFixture(t)
	if err := host.Manager().Register(asyncmgr.Registration{ID: "job", Owner: "s1", Kind: "fake", Label: "a job"}); err != nil {
		t.Fatal(err)
	}
	if out := callAsyncV2(t, tool, "s1", map[string]any{"id": "job"}); !strings.Contains(out, "== job running") {
		t.Errorf("status = %s", out)
	}
	list := callAsyncV2(t, tool, "s1", map[string]any{})
	if !strings.Contains(list, "job running fake: a job") {
		t.Errorf("list = %s", list)
	}
	stopped := callAsyncV2(t, tool, "s1", map[string]any{"action": "stop", "id": "job"})
	if !strings.HasPrefix(stopped, "{\"state\":\"stopped\"}") || len(driver.stop) != 1 {
		t.Errorf("stop = %s (driver stops %v)", stopped, driver.stop)
	}
	again := callAsyncV2(t, tool, "s1", map[string]any{"action": "stop", "id": "job"})
	if !strings.HasPrefix(again, "{\"state\":\"stopped\"}") || len(driver.stop) != 1 {
		t.Errorf("a second stop must be idempotent: %s (driver stops %v)", again, driver.stop)
	}
	if done := callAsyncV2(t, tool, "s1", map[string]any{"action": "list", "state": "stopped"}); !strings.Contains(done, "job") {
		t.Errorf("state filter list = %s", done)
	}
}

// Only a stop changes files, however many handles a call names.
func TestAsyncToolMayChangeFilesOnlyForStop(t *testing.T) {
	tool, _, _ := newAsyncToolFixture(t)
	for _, tc := range []struct {
		arguments map[string]any
		want      bool
	}{
		{map[string]any{"action": "status", "ids": []any{"a"}}, false},
		{map[string]any{"action": "status", "ids": []any{"a", "b"}}, false},
		{map[string]any{"action": "stop", "ids": []any{"a"}}, true},
		{map[string]any{"action": "stop", "ids": []any{"a", "b"}}, true},
	} {
		if got := tool.MayChangeFiles(tc.arguments); got != tc.want {
			t.Errorf("MayChangeFiles(%v) = %v, want %v", tc.arguments, got, tc.want)
		}
	}
}

// noopDriver knows no run, like a production driver asked about another server's handle.
type noopDriver struct{}

func (noopDriver) Kind() asyncmgr.Kind { return "fake" }
func (noopDriver) Stop(string, string) {}

// A stop of a handle another running server owns in the same folder is refused at once with
// handle_foreign, instead of waiting out the stop wait and reporting it still running.
func TestAsyncToolStopRefusesAnotherServersHandle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".async")
	theirs, err := asyncmgr.Open(asyncmgr.Options{Dir: dir, Config: asyncmgr.DefaultConfig(), Server: asyncmgr.ServerID{PID: 100, Start: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(theirs.Close)
	if err := theirs.AddDriver(noopDriver{}); err != nil {
		t.Fatal(err)
	}
	if err := theirs.Register(asyncmgr.Registration{ID: "theirs", Owner: "s1", Kind: "fake", Label: "their job"}); err != nil {
		t.Fatal(err)
	}
	mine, err := asyncmgr.Open(asyncmgr.Options{
		Dir: dir, Config: asyncmgr.DefaultConfig(), Server: asyncmgr.ServerID{PID: 200, Start: 2},
		ServerAlive: func(id asyncmgr.ServerID) bool { return id.PID == 100 }, StopWait: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mine.Close)
	if err := mine.AddDriver(noopDriver{}); err != nil {
		t.Fatal(err)
	}
	tool, err := NewAsyncTool(&AsyncHost{manager: mine, dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	out := callAsyncV2(t, tool, "s1", map[string]any{"action": "stop", "id": "theirs"})
	if !strings.Contains(out, "handle_foreign") {
		t.Fatalf("stop of another server's handle = %s, want handle_foreign", out)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("stop took %v; want it refused at once", took)
	}
}

func TestAsyncToolRejectsFieldsOfOtherActions(t *testing.T) {
	tool, _, _ := newAsyncToolFixture(t)
	for name, arguments := range map[string]map[string]any{
		"list with wait_ms": {"action": "list", "wait_ms": json.Number("1")},
		"wait with state":   {"action": "wait", "state": "active"},
		"list with ids":     {"action": "list", "ids": []any{"x"}},
		"status with kind":  {"action": "status", "id": "x", "kind": "process"},
	} {
		if out := callAsyncV2(t, tool, "s1", arguments); !strings.Contains(out, "invalid_field") {
			t.Errorf("%s = %s", name, out)
		}
	}
	if out := callAsyncV2(t, tool, "s1", map[string]any{"action": "stop"}); !strings.Contains(out, "invalid_target") {
		t.Errorf("stop without id = %s", out)
	}
	if out := callAsyncV2(t, tool, "s1", map[string]any{"action": "dance"}); !strings.Contains(out, "invalid_action") {
		t.Errorf("unknown action = %s", out)
	}
}

func TestAsyncToolWaitEndsWhenTheCallIsCancelled(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	if err := host.Manager().Register(asyncmgr.Registration{ID: "j", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	_, err := tool.ExecuteResult(ctx, map[string]any{"action": "wait", "wait_ms": json.Number("60000")}, tools.ExecutionContext{SessionKey: "s1"})
	if err != context.Canceled {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if c := host.Manager().Counts("s1"); c.Active != 1 {
		t.Fatalf("cancelled wait changed the handle: %+v", c)
	}
}

// TestAsyncToolWaitIsFlooredByMinWaitMs: an explicit positive wait_ms of the async wait action is
// raised to min_wait_ms, wait_ms 0 is still an immediate poll, and the cap wins over the floor.
func TestAsyncToolWaitIsFlooredByMinWaitMs(t *testing.T) {
	cfg := asyncmgr.DefaultConfig()
	cfg.MinWaitMs, cfg.DefaultWaitMs, cfg.MaxWaitMs = 400, 400, 400
	tool, host := newAsyncToolWithConfig(t, cfg)
	if err := host.Manager().Register(asyncmgr.Registration{ID: "j", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		wait     string
		min, max time.Duration
	}{
		{"floored", "20", 350 * time.Millisecond, 3 * time.Second},
		{"zero polls", "0", 0, 200 * time.Millisecond},
	} {
		start := time.Now()
		out, err := execToolText(tool, context.Background(), map[string]any{"action": "wait", "wait_ms": json.Number(tc.wait)}, tools.ExecutionContext{CallID: "c-" + tc.name, SessionKey: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed < tc.min || elapsed > tc.max || !strings.HasPrefix(out, "{\"pending\":1}") {
			t.Errorf("%s: wait_ms %s took %v (want %v..%v):\n%s", tc.name, tc.wait, elapsed, tc.min, tc.max, out)
		}
	}
}

// TestAsyncToolIgnoresTheRemovedBlockArgument: block_ms, the removed old name of the wait, is no alias: alone or
// beside wait_ms it is ignored and named, and wait_ms ends the wait.
func TestAsyncToolIgnoresTheRemovedBlockArgument(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	if err := host.Manager().Register(asyncmgr.Registration{ID: "j", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	call := func(arguments string) string {
		t.Helper()
		item, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "c1", "name": "async", "arguments": arguments})
		raw, err := catalog.ExecuteFunctionCall(context.Background(), item, tools.ExecutionContext{SessionKey: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		var output struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(raw, &output); err != nil {
			t.Fatal(err)
		}
		return output.Output
	}
	for _, arguments := range []string{`{"action":"wait","wait_ms":50}`, `{"wait_ms":50}`} {
		start := time.Now()
		out := call(arguments)
		// The default wait is 120 s; the handle never ends, so only wait_ms ends this one.
		if elapsed := time.Since(start); elapsed > 5*time.Second || !strings.HasPrefix(out, "{\"pending\":1}") {
			t.Errorf("%s took %v:\n%s", arguments, elapsed, out)
		}
	}
	// block_ms is not a property any more: it is ignored and named, and wait_ms (or the action) rules.
	// A wait without wait_ms would hold for the default 120 s, so only calls that return at once or
	// carry wait_ms are made.
	for _, arguments := range []string{`{"action":"list","block_ms":50}`, `{"action":"wait","wait_ms":50,"block_ms":50}`, `{"action":"wait","wait_ms":50,"block_ms":100}`} {
		start := time.Now()
		out := call(arguments)
		if elapsed := time.Since(start); elapsed > 5*time.Second || strings.Contains(out, "validation_failed") || !strings.Contains(out, `"ignored":["block_ms"]`) {
			t.Errorf("%s was not ignored for block_ms (took %v):\n%s", arguments, elapsed, out)
		}
	}
}

type recordingWaitControl struct {
	mu                 sync.Mutex
	published          []waitPublished
	registrations      []tools.WaitControlRegistration
	nextSession        *recordingWaitSession
	declineStart       bool
	conversationActive bool
}

type waitPublished struct {
	callID   string
	messages string
}

func (r *recordingWaitControl) PublishMessages(callID, messages string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published = append(r.published, waitPublished{callID: callID, messages: messages})
}

func (r *recordingWaitControl) StartWait(reg tools.WaitControlRegistration) (tools.WaitControlSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.registrations = append(r.registrations, reg)
	if r.declineStart || r.nextSession == nil {
		return nil, false
	}
	return r.nextSession, true
}

func (r *recordingWaitControl) IsConversationActive() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conversationActive
}

func (r *recordingWaitControl) snapshot() ([]waitPublished, []tools.WaitControlRegistration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]waitPublished(nil), r.published...), append([]tools.WaitControlRegistration(nil), r.registrations...)
}

type recordingWaitSession struct {
	releaseCh chan struct{}
	mu        sync.Mutex
	finished  []bool
	settled   tools.WaitControlSettlement
}

func newRecordingWaitSession(settled tools.WaitControlSettlement) *recordingWaitSession {
	return &recordingWaitSession{
		releaseCh: make(chan struct{}),
		settled:   settled,
	}
}

func (s *recordingWaitSession) Release() <-chan struct{} {
	return s.releaseCh
}

func (s *recordingWaitSession) Finish(released bool) tools.WaitControlSettlement {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = append(s.finished, released)
	out := s.settled
	if released && !out.UserReleased {
		out.UserReleased = true
	}
	return out
}

func newAsyncToolWithConfig(t *testing.T, cfg asyncmgr.Config, latestText ...string) (tools.Tool, *AsyncHost) {
	t.Helper()
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	text := ""
	if len(latestText) > 0 {
		text = latestText[0]
	}
	driver := &asyncFakeDriver{host: host, latestText: text}
	if err := host.Manager().AddDriver(driver); err != nil {
		t.Fatal(err)
	}
	tool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	return tool, host
}

func TestAsyncToolMessagesValidationAndMayChangeFiles(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}

	// MayChangeFiles stays false for wait with messages.
	rawCall, _ := json.Marshal(map[string]string{
		"name":      "async",
		"arguments": `{"action":"wait","wait_ms":10,"messages":"working on it"}`,
	})
	if catalog.ChangesState(rawCall) {
		t.Fatal("wait with messages must not report ChangesState=true")
	}

	// messages is rejected on list, status, stop (even when empty/whitespace).
	for _, args := range []map[string]any{
		{"action": "list", "messages": "hi"},
		{"action": "list", "messages": "   "},
		{"action": "status", "id": "x", "messages": "hi"},
		{"action": "stop", "id": "x", "messages": "hi"},
	} {
		out := callAsyncV2(t, tool, "s1", args)
		if !strings.Contains(out, "invalid_field") {
			t.Errorf("%v = %s, want invalid_field", args, out)
		}
	}

	// > 8192 bytes is rejected with invalid_messages.
	oversized := strings.Repeat("a", asyncMaxMessagesBytes+1)
	out := callAsyncV2(t, tool, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("0"), "messages": oversized})
	if !strings.Contains(out, "invalid_messages") {
		t.Fatalf("oversized messages = %s, want invalid_messages", out)
	}

	// Exact 8192 bytes (with surrounding whitespace trimmed by NormalizeArguments) succeeds.
	exact := "  " + strings.Repeat("b", asyncMaxMessagesBytes) + "  "
	wc := &recordingWaitControl{}
	normalized := tool.NormalizeArguments(map[string]any{"action": "wait", "wait_ms": json.Number("0"), "messages": exact})
	out, err = execToolText(tool, context.Background(), normalized, tools.ExecutionContext{
		CallID: "c-exact", SessionKey: "s1", WaitControl: wc,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "{}\n" {
		t.Fatalf("exact 8192 byte message failed: %s", out)
	}
	published, _ := wc.snapshot()
	if len(published) != 1 || len(published[0].messages) != asyncMaxMessagesBytes || published[0].callID != "c-exact" {
		t.Fatalf("published = %+v", published)
	}

	// Whitespace-only messages is treated as omitted and does not call PublishMessages.
	wcBlank := &recordingWaitControl{}
	if err := host.Manager().Register(asyncmgr.Registration{ID: "h1", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	normalizedBlank := tool.NormalizeArguments(map[string]any{"action": "wait", "wait_ms": json.Number("0"), "messages": "   \t\n  "})
	out, err = execToolText(tool, context.Background(), normalizedBlank, tools.ExecutionContext{
		CallID: "c-blank", SessionKey: "s1", WaitControl: wcBlank,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "{\"pending\":1}") {
		t.Fatalf("blank message wait failed: %s", out)
	}
	pubBlank, _ := wcBlank.snapshot()
	if len(pubBlank) != 0 {
		t.Fatalf("whitespace-only messages should not publish, got %+v", pubBlank)
	}
}

func TestAsyncToolPublishMessagesBeforeBlockingWithReadyOrZeroPending(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	wc := &recordingWaitControl{}
	// Case 1: Pending == 0 -> PublishMessages called, StartWait NOT called.
	out, err := execToolText(tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("60000"), "messages": "checking now",
	}, tools.ExecutionContext{CallID: "c-zero", SessionKey: "s1", WaitControl: wc})
	if err != nil {
		t.Fatal(err)
	}
	if out != "{}\n" {
		t.Fatalf("out = %s", out)
	}
	pub, regs := wc.snapshot()
	if len(pub) != 1 || pub[0].callID != "c-zero" || pub[0].messages != "checking now" {
		t.Fatalf("published = %+v", pub)
	}
	if len(regs) != 0 {
		t.Fatalf("StartWait should not be called when Pending == 0, got %+v", regs)
	}

	// Case 2: Ready signal -> PublishMessages called, StartWait NOT called.
	if err := host.Manager().Register(asyncmgr.Registration{ID: "h-ready", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Manager().Complete("h-ready", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "done"}); err != nil {
		t.Fatal(err)
	}
	wc2 := &recordingWaitControl{}
	out, err = execToolText(tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("60000"), "messages": "almost ready",
	}, tools.ExecutionContext{CallID: "c-ready", SessionKey: "s1", WaitControl: wc2})
	if err != nil {
		t.Fatal(err)
	}
	if out != "{}\n== h-ready done\ndone" {
		t.Fatalf("out = %s", out)
	}
	pub2, regs2 := wc2.snapshot()
	if len(pub2) != 1 || pub2[0].messages != "almost ready" {
		t.Fatalf("published = %+v", pub2)
	}
	if len(regs2) != 0 {
		t.Fatalf("StartWait should not be called when signal is already ready, got %+v", regs2)
	}
}

func TestAsyncToolWaitControlEligibility(t *testing.T) {
	// Subcase A: wait_ms: 0 poll NEVER qualifies even when min_wait_ms == 0.
	cfgZeroMin := shortWaitConfig()
	cfgZeroMin.WaitingConversation.MinWaitMs = 0
	toolZero, hostZero := newAsyncToolWithConfig(t, cfgZeroMin)
	if err := hostZero.Manager().Register(asyncmgr.Registration{ID: "hz", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	wcPoll := &recordingWaitControl{nextSession: newRecordingWaitSession(tools.WaitControlSettlement{})}
	if _, err := execToolText(toolZero, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("0"),
	}, tools.ExecutionContext{CallID: "c-poll", SessionKey: "s1", WaitControl: wcPoll}); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcPoll.snapshot(); len(regs) != 0 {
		t.Fatalf("wait_ms: 0 must not call StartWait even when min_wait_ms=0, got %+v", regs)
	}

	// Subcase B: effectiveWait < min_wait_ms does not qualify.
	cfgMin := shortWaitConfig()
	cfgMin.WaitingConversation.MinWaitMs = 500
	toolMin, hostMin := newAsyncToolWithConfig(t, cfgMin)
	if err := hostMin.Manager().Register(asyncmgr.Registration{ID: "hm", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	wcShort := &recordingWaitControl{nextSession: newRecordingWaitSession(tools.WaitControlSettlement{})}
	if _, err := execToolText(toolMin, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("20"),
	}, tools.ExecutionContext{CallID: "c-short", SessionKey: "s1", WaitControl: wcShort}); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcShort.snapshot(); len(regs) != 0 {
		t.Fatalf("wait_ms < min_wait_ms must not call StartWait, got %+v", regs)
	}

	// Subcase C: waiting_conversation.enabled == false does not qualify.
	cfgDisabled := shortWaitConfig()
	cfgDisabled.WaitingConversation.Enabled = false
	cfgDisabled.WaitingConversation.MinWaitMs = 10
	toolDis, hostDis := newAsyncToolWithConfig(t, cfgDisabled)
	if err := hostDis.Manager().Register(asyncmgr.Registration{ID: "hd", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	wcDis := &recordingWaitControl{nextSession: newRecordingWaitSession(tools.WaitControlSettlement{})}
	if _, err := execToolText(toolDis, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("30"),
	}, tools.ExecutionContext{CallID: "c-dis", SessionKey: "s1", WaitControl: wcDis}); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcDis.snapshot(); len(regs) != 0 {
		t.Fatalf("disabled waiting_conversation must not call StartWait, got %+v", regs)
	}

	// Subcase D: execution.ForNested() clears WaitControl so nested/subagent calls never qualify.
	wcNested := &recordingWaitControl{nextSession: newRecordingWaitSession(tools.WaitControlSettlement{})}
	parentCtx := tools.ExecutionContext{CallID: "c-parent", SessionKey: "s1", WaitControl: wcNested}
	nestedCtx := parentCtx.ForNested()
	nestedCtx.CallID = "c-nested"
	if _, err := execToolText(toolZero, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("30"),
	}, nestedCtx); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcNested.snapshot(); len(regs) != 0 {
		t.Fatalf("ForNested() must clear WaitControl, got %+v", regs)
	}

	// Subcase E: eligible wait registers StartWait once and settles Finish(false) on timeout.
	cfgElig := shortWaitConfig()
	cfgElig.WaitingConversation.MinWaitMs = 20
	toolElig, hostElig := newAsyncToolWithConfig(t, cfgElig)
	if err := hostElig.Manager().Register(asyncmgr.Registration{ID: "he", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	sess := newRecordingWaitSession(tools.WaitControlSettlement{})
	wcElig := &recordingWaitControl{nextSession: sess}
	if _, err := execToolText(toolElig, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("30"), "messages": "still running",
	}, tools.ExecutionContext{CallID: "c-elig", SessionKey: "s1", WaitControl: wcElig}); err != nil {
		t.Fatal(err)
	}
	pubElig, regsElig := wcElig.snapshot()
	if len(pubElig) != 1 || pubElig[0].messages != "still running" {
		t.Fatalf("published = %+v", pubElig)
	}
	if len(regsElig) != 1 || regsElig[0].CallID != "c-elig" || regsElig[0].EffectiveWaitMs != 30 || regsElig[0].Messages != "still running" {
		t.Fatalf("registrations = %+v", regsElig)
	}
	sess.mu.Lock()
	finished := append([]bool(nil), sess.finished...)
	sess.mu.Unlock()
	if len(finished) != 1 || finished[0] != false {
		t.Fatalf("Finish calls = %v, want [false]", finished)
	}
}

func TestAsyncToolWaitControlMultiTurnContinuity(t *testing.T) {
	cfg := shortWaitConfig()
	cfg.WaitingConversation.MinWaitMs = 30_000
	tool, host := newAsyncToolWithConfig(t, cfg)
	if err := host.Manager().Register(asyncmgr.Registration{ID: "h1", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}

	// 1. Short wait (< MinWaitMs) WITH messages still qualifies as stoppable.
	wcMsg := &recordingWaitControl{nextSession: newRecordingWaitSession(tools.WaitControlSettlement{})}
	if _, err := execToolText(tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("20"), "messages": "Replying while waiting",
	}, tools.ExecutionContext{CallID: "c-short-msg", SessionKey: "s1", WaitControl: wcMsg}); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcMsg.snapshot(); len(regs) != 1 || regs[0].EffectiveWaitMs != 20 || regs[0].Messages != "Replying while waiting" {
		t.Fatalf("short wait with messages registrations = %+v", regs)
	}

	// 2. Short wait (< MinWaitMs) WITHOUT messages qualifies when IsConversationActive() is true.
	wcActive := &recordingWaitControl{
		conversationActive: true,
		nextSession:        newRecordingWaitSession(tools.WaitControlSettlement{}),
	}
	if _, err := execToolText(tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("20"),
	}, tools.ExecutionContext{CallID: "c-short-active", SessionKey: "s1", WaitControl: wcActive}); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcActive.snapshot(); len(regs) != 1 || regs[0].EffectiveWaitMs != 20 {
		t.Fatalf("short wait with active conversation registrations = %+v", regs)
	}

	// 3. wait_ms: 0 poll STILL never qualifies even when messages != "" and IsConversationActive() == true.
	wcPoll := &recordingWaitControl{
		conversationActive: true,
		nextSession:        newRecordingWaitSession(tools.WaitControlSettlement{}),
	}
	if _, err := execToolText(tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("0"), "messages": "Quick poll note",
	}, tools.ExecutionContext{CallID: "c-poll-active", SessionKey: "s1", WaitControl: wcPoll}); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcPoll.snapshot(); len(regs) != 0 {
		t.Fatalf("wait_ms: 0 must not register StartWait even during active conversation, got %+v", regs)
	}

	// 4. Disabled config STILL never qualifies even when messages != "" and IsConversationActive() == true.
	cfgDisabled := shortWaitConfig()
	cfgDisabled.WaitingConversation.Enabled = false
	toolDis, hostDis := newAsyncToolWithConfig(t, cfgDisabled)
	if err := hostDis.Manager().Register(asyncmgr.Registration{ID: "h2", Owner: "s1", Kind: "fake"}); err != nil {
		t.Fatal(err)
	}
	wcDis := &recordingWaitControl{
		conversationActive: true,
		nextSession:        newRecordingWaitSession(tools.WaitControlSettlement{}),
	}
	if _, err := execToolText(toolDis, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("20"), "messages": "Should not register",
	}, tools.ExecutionContext{CallID: "c-dis-active", SessionKey: "s1", WaitControl: wcDis}); err != nil {
		t.Fatal(err)
	}
	if _, regs := wcDis.snapshot(); len(regs) != 0 {
		t.Fatalf("disabled config must not register StartWait, got %+v", regs)
	}
}

func TestAsyncToolUserReleaseReturnsConversationLatestAndSignals(t *testing.T) {
	cfg := shortWaitConfig()
	cfg.WaitingConversation.MinWaitMs = 100
	tool, host := newAsyncToolWithConfig(t, cfg, "progress line 1")
	m := host.Manager()
	if err := m.Register(asyncmgr.Registration{ID: "live", Owner: "s1", Kind: "fake", Label: "long job"}); err != nil {
		t.Fatal(err)
	}

	// 1. Pure user release via releaseCh while handle is live -> Finish(true), conversation, latest.
	sess := newRecordingWaitSession(tools.WaitControlSettlement{
		UserReleased: true,
		Message:      "How long left?",
		ElapsedMs:    150,
		RemainingMs:  9850,
	})
	wc := &recordingWaitControl{nextSession: sess}
	go func() {
		for {
			if _, regs := wc.snapshot(); len(regs) == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		close(sess.releaseCh)
	}()

	out, meta := execToolTextMeta(t, tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("10000"),
	}, tools.ExecutionContext{CallID: "c-rel", SessionKey: "s1", WaitControl: wc})
	// v2 text: the head carries the pending count and the user's message; the guidance prose
	// and the conversation record live in the meta only.
	if want := "{\"pending\":1,\"user\":\"How long left?\"}\n== live latest\nprogress line 1"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	assertUserReleasedMeta(t, meta, "How long left?", 150, 9850, "Background handles are still running (1 pending).")
	sess.mu.Lock()
	if len(sess.finished) != 1 || sess.finished[0] != true {
		t.Errorf("Finish calls = %v, want [true]", sess.finished)
	}
	sess.mu.Unlock()
	if c := m.Counts("s1"); c.Active != 1 {
		t.Fatalf("live handle must remain active after user release, got %+v", c)
	}

	// 2. Empty user message release (with remaining handle still active).
	sessEmpty := newRecordingWaitSession(tools.WaitControlSettlement{
		UserReleased: true,
		Message:      "",
		ElapsedMs:    50,
		RemainingMs:  9950,
	})
	wcEmpty := &recordingWaitControl{nextSession: sessEmpty}
	go func() {
		for {
			if _, regs := wcEmpty.snapshot(); len(regs) == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		close(sessEmpty.releaseCh)
	}()
	outEmpty, metaEmpty := execToolTextMeta(t, tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("10000"),
	}, tools.ExecutionContext{CallID: "c-empty", SessionKey: "s1", WaitControl: wcEmpty})
	if !strings.HasPrefix(outEmpty, "{\"pending\":1,\"user\":\"\"}\n== live latest\n") {
		t.Errorf("empty release output = %q (a release without a message still shows an empty user)", outEmpty)
	}
	assertUserReleasedMeta(t, metaEmpty, "", 50, 9950, "User stopped this async wait without a message (1 pending).")

	// 3. Natural completion/timeout with Finish(false) returning UserReleased=true (HTTP release
	// won concurrently) preserves both completion signals and conversation message.
	if err := m.Register(asyncmgr.Registration{ID: "finishing", Owner: "s1", Kind: "fake", Label: "quick job"}); err != nil {
		t.Fatal(err)
	}
	sessRace := newRecordingWaitSession(tools.WaitControlSettlement{
		UserReleased: true,
		Message:      "Just in time",
		ElapsedMs:    30,
		RemainingMs:  9970,
	})
	wcRace := &recordingWaitControl{nextSession: sessRace}
	go func() {
		for {
			if _, regs := wcRace.snapshot(); len(regs) == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		_, _ = m.Complete("finishing", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "quick-done"})
	}()
	outRace, metaRace := execToolTextMeta(t, tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("10000"),
	}, tools.ExecutionContext{CallID: "c-race", SessionKey: "s1", WaitControl: wcRace})
	for _, want := range []string{
		"{\"pending\":1,\"user\":\"Just in time\"}\n",
		"== finishing done\nquick-done",
	} {
		if !strings.Contains(outRace, want) {
			t.Errorf("concurrent Finish UserReleased=true missing %q:\n%s", want, outRace)
		}
	}
	assertUserReleasedMeta(t, metaRace, "Just in time", 30, 9970, "Background handles are still running (1 pending).")
	sessRace.mu.Lock()
	if len(sessRace.finished) != 1 || sessRace.finished[0] != false {
		t.Errorf("race Finish calls = %v, want [false]", sessRace.finished)
	}
	sessRace.mu.Unlock()

	// 4. All handles finish right as user release commits -> 0 pending guidance.
	sessZero := newRecordingWaitSession(tools.WaitControlSettlement{
		UserReleased: true,
		Message:      "Status?",
		ElapsedMs:    20,
		RemainingMs:  9980,
	})
	wcZero := &recordingWaitControl{nextSession: sessZero}
	go func() {
		for {
			if _, regs := wcZero.snapshot(); len(regs) == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		_, _ = m.Complete("live", asyncmgr.Result{State: asyncmgr.StateDone, OK: true, Summary: "live-done"})
	}()
	outZero, metaZero := execToolTextMeta(t, tool, context.Background(), map[string]any{
		"action": "wait", "wait_ms": json.Number("10000"),
	}, tools.ExecutionContext{CallID: "c-zero-pend", SessionKey: "s1", WaitControl: wcZero})
	if want := "{\"user\":\"Status?\"}\n== live done\nlive-done"; outZero != want {
		t.Errorf("0-pending release output = %q, want %q", outZero, want)
	}
	assertUserReleasedMeta(t, metaZero, "Status?", 20, 9980, "All waited handles have now finished (0 pending).")
}

// assertUserReleasedMeta checks the UI-only conversation record of a wait the user released:
// the v2 text never carries it, so the meta is the only place it is observable.
func assertUserReleasedMeta(t *testing.T, meta tools.ToolMeta, message string, elapsedMs, remainingMs int64, summaryHas string) {
	t.Helper()
	conversation := meta.Conversation
	if conversation == nil || conversation.Reason != "user_released_wait" || conversation.Message != message ||
		conversation.ElapsedMS == nil || *conversation.ElapsedMS != elapsedMs ||
		conversation.RemainingMS == nil || *conversation.RemainingMS != remainingMs {
		t.Errorf("meta.Conversation = %+v, want user_released_wait %q %d/%d", conversation, message, elapsedMs, remainingMs)
	}
	if !meta.OK || meta.Status != tools.StatusOK || !strings.Contains(meta.Summary, summaryHas) {
		t.Errorf("meta = %+v, want an ok result whose summary has %q", meta, summaryHas)
	}
}

func TestAsyncCatalogValidationReportsAgentIssueText(t *testing.T) {
	catalog, err := BuildCatalog(asyncConfig(t))
	if err != nil {
		t.Fatalf("BuildCatalog: %v", err)
	}
	call := func(id, arguments string) string {
		t.Helper()
		raw, err := json.Marshal(map[string]string{
			"type":      "function_call",
			"call_id":   id,
			"name":      "async",
			"arguments": arguments,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := catalog.ExecuteFunctionCall(context.Background(), raw, tools.ExecutionContext{SessionKey: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(out, &item); err != nil {
			t.Fatal(err)
		}
		return item.Output
	}

	// A decimal string such as "10" is normalized to an integer (I9); text that is no number
	// still reaches the schema.
	invalid := call("async-bad", `{"action":"wait","wait_ms":"ten"}`)
	if !strings.HasPrefix(invalid, `{"error":"validation_failed","msg":"wait_ms: got \"ten\"; want integer"`) ||
		strings.Contains(invalid, "ajv_errors") {
		t.Fatalf("async type issue output:\n%s", invalid)
	}

	valid := call("async-ok", `{"action":"list"}`)
	if strings.Contains(valid, `"error"`) || strings.Contains(valid, "validation_failed") {
		t.Fatalf("valid async list failed:\n%s", valid)
	}
}

// A stop of several handles signals every one at once and waits one stop wait for all of them,
// not one per handle.
func TestAsyncToolStopManySharesTheStopWait(t *testing.T) {
	const wait = 400 * time.Millisecond
	cfg := asyncmgr.DefaultConfig()
	cfg.StopWaitMs = int64(wait / time.Millisecond)
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	if err := host.Manager().AddDriver(noopDriver{}); err != nil {
		t.Fatal(err)
	}
	tool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	ids := []any{"slow1", "slow2", "slow3"}
	for _, id := range ids {
		if err := host.Manager().Register(asyncmgr.Registration{ID: id.(string), Owner: "s1", Kind: "fake"}); err != nil {
			t.Fatal(err)
		}
	}
	began := time.Now()
	out := callAsyncV2(t, tool, "s1", map[string]any{"action": "stop", "ids": ids})
	if took := time.Since(began); took < wait || took >= 2*wait {
		t.Fatalf("stop of 3 slow handles took %v, want about one stop wait (%v)", took, wait)
	}
	for _, line := range []string{"slow1 running", "slow2 running", "slow3 running"} {
		if !strings.Contains(out, line) {
			t.Errorf("stop output %q lacks %q", out, line)
		}
	}
}
