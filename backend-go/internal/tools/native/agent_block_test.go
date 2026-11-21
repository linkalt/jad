package native

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// TestAgentBlockUsesTheToolsOwnDefault: a call without wait_ms waits the tool's
// default_wait_ms (zero: the async default_wait_ms), within max_wait_ms; wait_ms wins. A
// call that later calls of its response wait behind takes the async default_wait_ms instead.
func TestAgentBlockUsesTheToolsOwnDefault(t *testing.T) {
	config := asyncmgr.DefaultConfig() // max_wait_ms 120 s, min_wait_ms 10 s
	config.DefaultWaitMs = 10_000      // the async default, apart from the tools' own 90 s
	for name, tc := range map[string]struct {
		arguments    map[string]any
		toolDefault  int64
		batchWaiting bool
		want         time.Duration
	}{
		"tool default":              {map[string]any{}, 90_000, false, 90 * time.Second},
		"zero is async default":     {map[string]any{}, 0, false, 10 * time.Second},
		"clamped to the cap":        {map[string]any{}, 600_000, false, 120 * time.Second},
		"short wait_ms is floored":  {map[string]any{"wait_ms": json.Number("250")}, 90_000, false, 10 * time.Second},
		"wait_ms wins":              {map[string]any{"wait_ms": json.Number("30000")}, 90_000, false, 30 * time.Second},
		"wait_ms zero is a run":     {map[string]any{"wait_ms": json.Number("0")}, 90_000, false, 0},
		"held batch: async default": {map[string]any{}, 90_000, true, 10 * time.Second},
		"held batch: wait_ms wins":  {map[string]any{"wait_ms": json.Number("90000")}, 90_000, true, 90 * time.Second},
	} {
		if got := agentWait(config, tc.arguments, tc.toolDefault, tc.batchWaiting); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	floored := config
	floored.MinWaitMs = 5_000
	floored.DefaultWaitMs = 2_000 // below the floor: an omitted wait_ms must not be raised to it
	for name, tc := range map[string]struct {
		arguments    map[string]any
		toolDefault  int64
		batchWaiting bool
		want         time.Duration
	}{
		"floor raises a request":   {map[string]any{"wait_ms": json.Number("250")}, 90_000, false, 5 * time.Second},
		"floor keeps zero":         {map[string]any{"wait_ms": json.Number("0")}, 90_000, false, 0},
		"floor skips tool default": {map[string]any{}, 1_000, false, time.Second},
		"floor skips held batch":   {map[string]any{}, 90_000, true, 2 * time.Second},
		"floor skips async dflt":   {map[string]any{}, 0, false, 2 * time.Second},
	} {
		if got := agentWait(floored, tc.arguments, tc.toolDefault, tc.batchWaiting); got != tc.want {
			t.Errorf("min_wait_ms 5 s, %s: %v, want %v", name, got, tc.want)
		}
	}
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	message := &profileMessageTool{settings: sessionfs.NativeProfileMessageSettings{DefaultWaitMs: 90_000}, host: host}
	if got := message.waitFor(map[string]any{}, tools.ExecutionContext{}); got != 90*time.Second {
		t.Errorf("profile_message block = %v, want its default_wait_ms", got)
	}
	if got := message.waitFor(map[string]any{}, tools.ExecutionContext{BatchWaiting: true}); got != 10*time.Second {
		t.Errorf("profile_message block with calls waiting behind it = %v, want the async default_wait_ms", got)
	}
}

// TestSubagentCallWithoutWaitMsWaitsItsDefaultBlock: through the tool, a call that sends no
// wait_ms returns a run id after the agent tool's default_wait_ms, not the async default.
func TestSubagentCallWithoutWaitMsWaitsItsDefaultBlock(t *testing.T) {
	dir := t.TempDir()
	host, err := NewAsyncHost(filepath.Join(dir, ".async"), asyncmgr.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: filepath.Join(dir, "sub"), Keep: 10})
	defer manager.Close()
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		<-ctx.Done()
		return SubagentResult{}, ctx.Err()
	}}
	settings := subagentSettings(agentNamed("explore"))
	settings.DefaultWaitMs = 300
	sub, err := newSubagentToolAsync(settings, withExecutors(t, readOnlyTool("read")), nil, launcher, nil, manager, host)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, err := execToolText(sub, context.Background(), map[string]any{"task": "look"}, tools.ExecutionContext{CallID: "c", WorkspaceRoot: dir, SessionKey: "s1"})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	id := runIDOf(t, out)
	defer host.Manager().Stop(context.Background(), "s1", id, "test_cleanup")
	if !strings.Contains(out, "running") || elapsed < 250*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("returned after %v (default_wait_ms 300, async default 120 s):\n%s", elapsed, out)
	}
}
