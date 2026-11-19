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

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

type execAsyncFixture struct {
	host  *AsyncHost
	exec  tools.Tool
	async tools.Tool
	root  string
	// format is the result format the fixture's calls ask for; "" is the package default.
	format tools.ResultFormat
}

// v2 is the fixture with its exec and async calls bound to the v2 result format.
func (f execAsyncFixture) v2() execAsyncFixture {
	f.format = tools.ResultFormatV2
	return f
}

// v1 is the fixture with its exec and async calls bound to the v1 result format.
func (f execAsyncFixture) v1() execAsyncFixture {
	f.format = tools.ResultFormatV1
	return f
}

// callAsync calls the fixture's async tool as owner, in the fixture's result format.
func (f execAsyncFixture) callAsync(t *testing.T, owner string, arguments map[string]any) string {
	t.Helper()
	return callAsyncFormat(t, f.async, f.format, owner, arguments)
}

func newExecAsyncFixture(t *testing.T) execAsyncFixture {
	t.Helper()
	return newExecAsyncFixtureTimeout(t, 20_000)
}

func newExecAsyncFixtureTimeout(t *testing.T, timeoutMs int64) execAsyncFixture {
	t.Helper()
	return newExecAsyncFixtureConfig(t, timeoutMs, func(*asyncmgr.Config) {})
}

// newShortBlockExecFixture is newExecAsyncFixture over shortBlockConfig, for the tests whose
// short positive block_ms must expire into a handle.
func newShortBlockExecFixture(t *testing.T) execAsyncFixture {
	t.Helper()
	return newExecAsyncFixtureConfig(t, 20_000, func(c *asyncmgr.Config) { c.MinBlockMs = 0 })
}

// shortBlockConfig is the production async default with the explicit-block_ms floor
// (min_block_ms) off, for tests whose deliberately short positive block_ms must expire
// rather than be raised to 10 s. Tests of the floor itself use asyncmgr.DefaultConfig().
func shortBlockConfig() asyncmgr.Config {
	cfg := asyncmgr.DefaultConfig()
	cfg.MinBlockMs = 0
	return cfg
}

// newExecAsyncFixtureConfig is the fixture over a host whose async config the tweak adjusts
// from the production default (floor included); only the named short-block variants turn the
// floor off.
func newExecAsyncFixtureConfig(t *testing.T, timeoutMs int64, tweak func(*asyncmgr.Config)) execAsyncFixture {
	t.Helper()
	requireInterpreters(t, "bash")
	root := t.TempDir()
	cfg := asyncmgr.DefaultConfig()
	tweak(&cfg)
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	settings.Child.TimeoutMs = timeoutMs
	settings.Child.MaxTimeoutMs = 30_000
	execTool, err := NewExecTool(settings, "", host)
	if err != nil {
		t.Fatal(err)
	}
	asyncTool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	return execAsyncFixture{host: host, exec: execTool, async: asyncTool, root: root}
}

func (f execAsyncFixture) runCtx(ctx context.Context, t *testing.T, owner string, arguments string) string {
	t.Helper()
	var decoded map[string]any
	decoder := json.NewDecoder(strings.NewReader(arguments))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	out, err := execToolText(f.exec, ctx, f.exec.NormalizeArguments(decoded), tools.ExecutionContext{CallID: "exec", WorkspaceRoot: f.root, SessionDir: f.root, SessionKey: owner, ResultFormat: f.format})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f execAsyncFixture) run(t *testing.T, owner string, arguments string) string {
	t.Helper()
	return f.runCtx(context.Background(), t, owner, arguments)
}

func execRunIDOf(t *testing.T, result string) string {
	t.Helper()
	id := execField(result, "run")
	if !execRunID.MatchString(id) {
		t.Fatalf("no exec run id in:\n%s", result)
	}
	return id
}

func (f execAsyncFixture) waitState(t *testing.T, owner, id string, want asyncmgr.State) asyncmgr.Entry {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		entry, err := f.host.Manager().Status(owner, id)
		if err == nil && entry.State == want {
			return entry
		}
		if time.Now().After(deadline) {
			t.Fatalf("handle %s = %+v %v, want %s", id, entry, err, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExecFinishingWithinBlockMsReturnsInlineAndConsumesTheSignal(t *testing.T) {
	// The omitted default and the explicit request are both 1 ms, so only the production
	// min_block_ms floor (the DefaultConfig 10 s) can keep the 0.3 s command inline: ignoring
	// the floor or dropping the request turns this into a running handle.
	f := newExecAsyncFixtureConfig(t, 20_000, func(c *asyncmgr.Config) {
		c.DefaultBlockMs = 1
	}).v2()
	out := f.run(t, "s1", `{"code":"sleep 0.3; echo quick","block_ms":1}`)
	if out != "{}\nquick\n" {
		t.Fatalf("result:\n%s", out)
	}
	if later := f.callAsync(t, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("0")}); strings.Contains(later, "exec_") {
		t.Fatalf("the signal was delivered twice:\n%s", later)
	}
	if list := f.callAsync(t, "s1", map[string]any{"action": "list", "state": "all"}); !strings.Contains(list, "exec_") || !strings.Contains(list, "exec") {
		t.Fatalf("the finished run is not listed as an exec handle:\n%s", list)
	}
}

func TestExecOutlastingBlockMsGivesAHandleDeliveredOnceAndLeavesNothingBehind(t *testing.T) {
	tmp := useOwnTempDir(t)
	f := newShortBlockExecFixture(t).v2()
	baseline := runtime.NumGoroutine()
	started := f.run(t, "s1", `{"code":"sleep 1; echo slow-answer","block_ms":50}`)
	id := execRunIDV2(t, started)
	if !strings.HasPrefix(started, `{"run":"`+id+`"}`+"\n") || !strings.Contains(started, "running") {
		t.Fatalf("expected a running handle:\n%s", started)
	}
	if entry, err := f.host.Manager().Status("s1", id); err != nil || entry.State != asyncmgr.StateRunning || entry.Kind != asyncKindExec {
		t.Fatalf("handle after the call returned: %+v %v", entry, err)
	}
	if _, err := f.host.Manager().Status("other", id); err == nil {
		t.Fatal("another owner can see the handle")
	}
	waited := f.callAsync(t, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("10000")})
	if strings.Count(waited, "== "+id+" done\n") != 1 || !strings.Contains(waited, "slow-answer") {
		t.Fatalf("wait lacks the result, once:\n%s", waited)
	}
	if again := f.callAsync(t, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("0")}); strings.Contains(again, id) {
		t.Fatalf("the result was returned twice:\n%s", again)
	}
	entry, err := f.host.Manager().Status("s1", id)
	if err != nil || entry.Ref == "" || !entry.OK || entry.State != asyncmgr.StateDone {
		t.Fatalf("status: %+v %v", entry, err)
	}
	if data, err := os.ReadFile(entry.Ref); err != nil || string(data) != "{}\nslow-answer\n" || filepath.Base(filepath.Dir(entry.Ref)) != "exec" {
		t.Fatalf("the ref file %s: %q %v", entry.Ref, data, err)
	}
	requireGoroutinesSettle(t, baseline+2)
	requireNoLeftovers(t, tmp)
}

func TestExecHandleSurvivesTheCallIsStoppedByAsyncStopAndByTheOwnerFanOut(t *testing.T) {
	tmp := useOwnTempDir(t)
	f := newExecAsyncFixture(t).v2()
	baseline := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	first := execRunIDV2(t, f.runCtx(ctx, t, "s1", `{"code":"sleep 30","block_ms":0}`))
	cancel()
	if entry, err := f.host.Manager().Status("s1", first); err != nil || entry.State != asyncmgr.StateRunning {
		t.Fatalf("the program did not survive the call: %+v %v", entry, err)
	}
	second := execRunIDV2(t, f.run(t, "s1", `{"code":"sleep 30","block_ms":0}`))
	if stop := f.callAsync(t, "s1", map[string]any{"action": "stop", "id": second}); !strings.HasPrefix(stop, `{"state":"stopped"}`) {
		t.Fatalf("stop = %s", stop)
	}
	f.waitState(t, "s1", second, asyncmgr.StateStopped)
	if n := f.host.Manager().CancelOwner("s1", "session_stopped"); n != 1 {
		t.Fatalf("CancelOwner reached %d handles, want the one still running", n)
	}
	entry := f.waitState(t, "s1", first, asyncmgr.StateStopped)
	if entry.Reason != "session_stopped" {
		t.Fatalf("reason = %q", entry.Reason)
	}
	requireGoroutinesSettle(t, baseline+2)
	requireNoLeftovers(t, tmp)
}

func TestExecHandleFoundRunningAfterARestartIsLost(t *testing.T) {
	f := newExecAsyncFixture(t).v2()
	id := execRunIDV2(t, f.run(t, "s1", `{"code":"sleep 30","block_ms":0}`))
	second, err := NewAsyncHost(f.host.dir, asyncmgr.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	second.attachShell(execAsync)
	entry, err := second.Manager().Status("s1", id)
	if err != nil || entry.State != asyncmgr.StateLost || entry.Reason != asyncmgr.ReasonRestarted {
		t.Fatalf("after a restart the handle = %+v, %v; want lost", entry, err)
	}
	f.host.Manager().CancelOwner("s1", "test_cleanup")
}

func TestExecTimeoutIsTimedOutAndAFailedStartIsFailed(t *testing.T) {
	f := newExecAsyncFixture(t).v2()
	short := newExecAsyncFixtureTimeout(t, 1).v2()
	slow := execRunIDV2(t, short.run(t, "s1", `{"code":"sleep 30","block_ms":0}`))
	if entry := short.waitState(t, "s1", slow, asyncmgr.StateTimedOut); entry.Kind != asyncKindExec {
		t.Fatalf("entry = %+v", entry)
	}
	failing := execRunIDV2(t, f.run(t, "s1", `{"code":"echo oops >&2; exit 3","block_ms":0}`))
	waited := f.callAsync(t, "s1", map[string]any{"action": "wait", "ids": []any{failing}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, "== "+failing+" done (3)") || strings.Contains(waited, "== "+failing+" done\n") {
		t.Fatalf("a non-zero exit must not be ok:\n%s", waited)
	}
}

func TestExecWithoutAHostOrAnOwnerRunsToItsEnd(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	for name, host := range map[string]*AsyncHost{"no host": nil, "no owner": newTestAsyncHost(t)} {
		tool, err := NewExecTool(settings, "", host)
		if err != nil {
			t.Fatal(err)
		}
		owner := "s1"
		if host != nil {
			owner = ""
		}
		out, err := execToolText(tool, context.Background(), tool.NormalizeArguments(map[string]any{"code": "sleep 0.3; echo inline-result", "block_ms": json.Number("0")}),
			tools.ExecutionContext{CallID: "exec", WorkspaceRoot: root, SessionDir: root, SessionKey: owner, ResultFormat: tools.ResultFormatV2})
		if err != nil || out != "{}\ninline-result\n" {
			t.Fatalf("%s: must run to its end: %s %v", name, out, err)
		}
	}
}

func TestExecRefusedCallsRegisterNoHandle(t *testing.T) {
	f := newExecAsyncFixture(t).v2()
	out := f.run(t, "s1", `{"lang":"nosuchlang","code":"echo x","block_ms":0}`)
	if !strings.HasPrefix(out, `{"error":"unknown_lang"`) {
		t.Fatalf("result:\n%s", out)
	}
	list, err := f.host.Manager().List(asyncmgr.ListQuery{Owner: "s1", State: "all", Limit: 10})
	if err != nil || len(list.Items) != 0 {
		t.Fatalf("a refused call left handles: %+v %v", list, err)
	}
}

func TestExecSchemaAndDescriptionOfferBlockMs(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Minimum *int `json:"minimum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(execInputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if wait, has := schema.Properties["wait_ms"]; !has || wait.Minimum == nil || *wait.Minimum != 0 {
		t.Fatalf("wait_ms in the schema: %+v", schema.Properties["wait_ms"])
	}
	if _, has := schema.Properties["block_ms"]; has {
		t.Fatal("block_ms is still in the schema")
	}
	if !strings.Contains(execDescription, "wait_ms") || !strings.Contains(execDescription, "async") {
		t.Fatal("the description must tell the model about wait_ms and async")
	}
	normalized := normalizeExecArguments(map[string]any{"code": "x", "block_ms": json.Number("-5")}, "bash")
	if _, has := normalized["block_ms"]; has || normalized["wait_ms"] != json.Number("0") {
		t.Fatalf("normalized = %v, want wait_ms 0 and no block_ms", normalized)
	}
}

// TestAsyncHostCloseWaitsForAStubbornRun is P6BM-07: Close must not return while a run it
// stopped is still finishing. The child ignores SIGTERM, so it outlives the stop wait and
// only ends when the kill grace is over; the result file and the completion of the handle
// are written after that.
func TestAsyncHostCloseWaitsForAStubbornRun(t *testing.T) {
	root := t.TempDir()
	cfg := asyncmgr.DefaultConfig()
	cfg.StopWaitMs = 200
	host, err := NewAsyncHost(filepath.Join(root, ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	settings.Child.KillGraceMs = 1_000
	settings.Child.TimeoutMs = 10_000
	settings.Child.MaxTimeoutMs = 10_000
	execTool, err := NewExecTool(settings, "", host)
	if err != nil {
		t.Fatal(err)
	}
	// The flag makes the test wait for the child to be inside the sleep: a stop that
	// arrives before the child exists ends the run without a stubborn child at all.
	flag := filepath.Join(root, "stubborn-child-started")
	var decoded map[string]any
	decoder := json.NewDecoder(strings.NewReader(`{"code":"trap '' TERM; : > stubborn-child-started; exec sleep 30","block_ms":0}`))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	out, err := execToolText(execTool, context.Background(), execTool.NormalizeArguments(decoded), tools.ExecutionContext{CallID: "exec", WorkspaceRoot: root, SessionDir: root, SessionKey: "s1", ResultFormat: tools.ResultFormatV2})
	if err != nil {
		t.Fatal(err)
	}
	id := execRunIDV2(t, out)
	if !strings.HasPrefix(out, `{"run":"`+id+`"}`+"\n") || !strings.Contains(out, "running") {
		t.Fatalf("expected a running handle:\n%s", out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(flag); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	began := time.Now()
	host.Close()
	if _, err := os.Stat(host.shellResultPath(execAsync, id)); err != nil {
		t.Fatalf("Close returned after %s without the result of the run it stopped: %v", time.Since(began), err)
	}
	if entry, err := host.Manager().Status("s1", id); err == nil && entry.State == asyncmgr.StateRunning {
		t.Fatalf("the run is still live after Close: %+v", entry)
	}
	// The child ends only when its kill grace is over, past the stop wait: Close waits for
	// it, so the handle ends as the stop it was, on disk too, not as lost.
	reopened, err := NewAsyncHost(filepath.Join(root, ".async"), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := reopened.Manager().Status("s1", id); err != nil || entry.State != asyncmgr.StateStopped || entry.Reason != asyncmgr.ReasonShutdown {
		t.Fatalf("the stopped run after a restart = %+v, %v; want stopped by the shutdown", entry, err)
	}
	reopened.Close()
	// A run that would start after Close is refused: it would be registered without anyone
	// to complete it.
	late, err := execToolText(execTool, context.Background(), execTool.NormalizeArguments(decoded), tools.ExecutionContext{CallID: "exec", WorkspaceRoot: root, SessionDir: root, SessionKey: "s1", ResultFormat: tools.ResultFormatV2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(late, `{"error":"spawn_failed"`) || !strings.Contains(late, "shutting down") {
		t.Fatalf("a run started after Close was not refused:\n%s", late)
	}
}

// A stopped child may take its kill grace, then the kill deadline or the output drain; the
// child's own defaults stand in for a zero deadline or drain, as bash_child applies them.
func TestShellStopBoundAddsTheGraceDeadlineAndDrain(t *testing.T) {
	for _, tc := range []struct {
		settings sessionfs.NativeBashSettings
		want     time.Duration
	}{
		{sessionfs.NativeBashSettings{KillGraceMs: 1_000, KillDeadlineMs: 300, DrainAfterExitMs: 200}, 1_500 * time.Millisecond},
		{sessionfs.NativeBashSettings{KillGraceMs: 1_000}, time.Second + bashKillDeadline + bashDrainAfterExit},
	} {
		if got := shellStopBound(tc.settings); got != tc.want {
			t.Fatalf("shellStopBound(%+v) = %s, want %s", tc.settings, got, tc.want)
		}
	}
}
