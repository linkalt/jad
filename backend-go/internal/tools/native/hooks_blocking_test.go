package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func blockingHook(name, match, script string) sessionfs.ToolEventHook {
	hook := eventHook(name, match, script)
	hook.Blocking = true
	return hook
}

// runEventToolV2 is runEventTool under the v2 result format, whatever the package default is.
func runEventToolV2(t *testing.T, tool tools.Tool, root string, arguments map[string]any) string {
	t.Helper()
	output, err := tool.Execute(context.Background(), arguments, tools.ExecutionContext{CallID: "c1", WorkspaceRoot: root, AgentName: "scout", ResultFormat: tools.ResultFormatV2})
	if err != nil {
		t.Fatal(err)
	}
	return output
}

// wantBlockedByHook requires the v2 refusal of a blocking pre-tool hook: its head names the hook and the
// body carries the hook report, whatever the hook said.
func wantBlockedByHook(t *testing.T, output, hook string, wants ...string) {
	t.Helper()
	head := v2HeadOf(t, output)
	if head["error"] != "blocked_by_hook" || head["hook"] != hook {
		t.Errorf("blocked head = %v, want blocked_by_hook by %s:\n%s", head, hook, output)
	}
	for _, want := range wants {
		if !strings.Contains(output, want) {
			t.Errorf("blocked result lacks %q:\n%s", want, output)
		}
	}
}

func TestBlockingPreToolHookStopsTheCallAndReportsWhy(t *testing.T) {
	root := t.TempDir()
	postMark := filepath.Join(root, "post-ran")
	laterMark := filepath.Join(root, "later-ran")
	settings := eventSettings(
		[]sessionfs.ToolEventHook{
			blockingHook("gate", "*", `echo no-writes-today; exit 3`),
			eventHook("later", "*", `touch `+laterMark),
		},
		[]sessionfs.ToolEventHook{eventHook("after", "*", `touch `+postMark)},
	)
	tool, calls := recordingTool("write", "write", "native")
	output := runEventToolV2(t, WithToolEventHooks(tool, settings, ""), root, map[string]any{})
	if *calls != 0 {
		t.Fatalf("the tool ran %d times although a blocking hook failed", *calls)
	}
	wantBlockedByHook(t, output, "gate", "pre-tool hooks for write", "[gate] failed, exit 3", "no-writes-today")
	for _, mark := range []string{postMark, laterMark} {
		if _, err := os.Stat(mark); err == nil {
			t.Errorf("%s exists: a hook ran after the block", filepath.Base(mark))
		}
	}
}

func TestBlockingPreToolHookLetsAPassingCallThrough(t *testing.T) {
	root := t.TempDir()
	settings := eventSettings([]sessionfs.ToolEventHook{blockingHook("gate", "*", `exit 0`)}, nil)
	tool, calls := recordingTool("read", "read", "native")
	output := runEventTool(t, WithToolEventHooks(tool, settings, ""), root, map[string]any{})
	if *calls != 1 || !strings.Contains(output, `"status":"ok"`) || strings.Contains(output, "blocked") {
		t.Fatalf("calls=%d output=%s; a passing blocking hook must not stop the call", *calls, output)
	}
}

func TestBlockingPreToolHookTreatsEveryNonPassAsABlock(t *testing.T) {
	cases := []struct {
		name string
		hook sessionfs.ToolEventHook
		want string
	}{
		{"signal", blockingHook("g", "*", `kill -TERM $$`), "signal"},
		{"missing program", sessionfs.ToolEventHook{Name: "g", Match: "*", Blocking: true, Argv: []string{"/nonexistent/program"}}, "could not start"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			settings := eventSettings([]sessionfs.ToolEventHook{c.hook}, nil)
			tool, calls := recordingTool("read", "read", "native")
			output := runEventToolV2(t, WithToolEventHooks(tool, settings, ""), t.TempDir(), map[string]any{})
			if *calls != 0 {
				t.Fatalf("the tool ran %d times although a blocking hook failed:\n%s", *calls, output)
			}
			wantBlockedByHook(t, output, "g", c.want)
		})
	}
}

func TestBlockingPreToolHookBlocksATimedOutCommand(t *testing.T) {
	settings := eventSettings([]sessionfs.ToolEventHook{blockingHook("slow", "*", `sleep 5`)}, nil)
	settings.TimeoutMS = 300
	tool, calls := recordingTool("read", "read", "native")
	output := runEventToolV2(t, WithToolEventHooks(tool, settings, ""), t.TempDir(), map[string]any{})
	if *calls != 0 {
		t.Fatalf("the tool ran %d times although a blocking hook timed out:\n%s", *calls, output)
	}
	wantBlockedByHook(t, output, "slow", "timed out")
}

func TestNonBlockingPreToolHookStillOnlyReports(t *testing.T) {
	settings := eventSettings([]sessionfs.ToolEventHook{eventHook("note", "*", `exit 3`)}, nil)
	tool, calls := recordingTool("read", "read", "native")
	output := runEventTool(t, WithToolEventHooks(tool, settings, ""), t.TempDir(), map[string]any{})
	if *calls != 1 || !strings.Contains(output, `"status":"ok"`) || !strings.Contains(output, "[note] failed, exit 3") {
		t.Fatalf("calls=%d output=%s", *calls, output)
	}
}

func TestBlockingHookOnlyBlocksTheToolsItMatches(t *testing.T) {
	settings := eventSettings([]sessionfs.ToolEventHook{blockingHook("gate", "write", `exit 1`)}, nil)
	read, readCalls := recordingTool("read", "read", "native")
	write, writeCalls := recordingTool("write", "write", "native")
	runEventTool(t, WithToolEventHooks(read, settings, ""), t.TempDir(), map[string]any{})
	runEventTool(t, WithToolEventHooks(write, settings, ""), t.TempDir(), map[string]any{})
	if *readCalls != 1 || *writeCalls != 0 {
		t.Fatalf("read ran %d times, write ran %d times; want 1 and 0", *readCalls, *writeCalls)
	}
}

func TestBlockingPreToolHookBlocksAnExecuteOutputTool(t *testing.T) {
	ran := 0
	tool := tools.Tool{
		Definition: tools.Definition{ID: "mcp:docs:search", Source: "mcp", Name: "docs_search"},
		ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			ran++
			return json.RawMessage(`[{"type":"input_text","text":"hit"}]`), nil
		},
	}
	settings := eventSettings([]sessionfs.ToolEventHook{blockingHook("gate", "mcp:docs:*", `echo stop; exit 1`)}, nil)
	wrapped := WithToolEventHooks(tool, settings, "")
	output, err := wrapped.ExecuteOutput(context.Background(), map[string]any{}, tools.ExecutionContext{CallID: "c9", WorkspaceRoot: t.TempDir(), ResultFormat: tools.ResultFormatV2})
	if err != nil || ran != 0 {
		t.Fatalf("err=%v ran=%d", err, ran)
	}
	var text string
	if json.Unmarshal(output, &text) != nil {
		t.Fatalf("output = %s", output)
	}
	wantBlockedByHook(t, text, "gate", "stop")
}
