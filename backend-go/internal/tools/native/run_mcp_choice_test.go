package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// execOnlyChoice narrows only exec: it leaves how a stdio MCP server starts as it was.
func execOnlyChoice() sessionfs.SandboxChoice {
	sandbox := bwrapSandbox()
	sandbox.Template, sandbox.Tools = "exec-only", []string{"exec"}
	return sessionfs.SandboxChoice{Name: "exec-only", Sandbox: sandbox}
}

// mcpChoiceSettings is choiceSettings with the exec-only choice too.
func mcpChoiceSettings(agents ...sessionfs.NativeSubagentAgent) sessionfs.NativeSubagentSettings {
	settings := choiceSettings(agents...)
	settings.SandboxChoices = append(settings.SandboxChoices, execOnlyChoice())
	settings.SandboxChoice = sessionfs.SandboxChoiceNames(settings.SandboxChoices)
	return settings
}

// sessionMCPSandbox is a session sandbox that lists mcp and that the reader choice fits in.
func sessionMCPSandbox() *sessionfs.SandboxSettings {
	sandbox := bwrapSandbox()
	sandbox.PlanWritablePaths = []string{"{tmp}"}
	return sandbox
}

// callAs is a subagent call of the owner's catalog from a caller in execution.
func callAs(t *testing.T, ctx context.Context, catalog *tools.Catalog, execution tools.ExecutionContext, arguments string) string {
	t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_c", "name": "subagent", "arguments": arguments})
	raw, err := catalog.ExecuteFunctionCall(ctx, call, execution)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output
}

// SEC-15: a run in the session's folder whose sandbox choice binds its stdio MCP servers (the
// choice lists mcp) gets servers of its own, started in the session's folder under the chosen
// sandbox, and its calls reach them and nothing else; they stop when the run ends, and a call after
// that fails rather than reaching the shared servers. Without a choice, or with one that narrows
// only exec, the run keeps the shared servers and starts none.
func TestSandboxChoiceGivesARunInTheSessionsFolderServersOfItsOwn(t *testing.T) {
	folder := t.TempDir()
	loader := &fakeRunMCP{t: t}
	var executions []tools.ExecutionContext
	var inRun, outside routeAnswer
	launcher := &fakeLauncher{run: func(_ context.Context, request SubagentRequest) (SubagentResult, error) {
		executions = append(executions, request.Execution)
		inRun = askRouteAs(t, request.Execution.MCPRoute, request.Execution, "zvec", "search")
		outside = askRouteAs(t, request.Execution.MCPRoute, request.Execution, "web", "fetch")
		return SubagentResult{Text: "done"}, nil
	}}
	settings := mcpChoiceSettings(mcpAgent(writerAgent("inplace", "read", "exec")))
	settings.StorageDir = t.TempDir()
	catalog := buildIsolatedWithMCP(t, settings, launcher, loader.load)

	out := worktreeCall(t, catalog, folder, `{"agent":"inplace","task":"x","sandbox":"reader","wait_ms":3000}`)
	if loads, closes := loader.counts(); loads != 1 || closes != 1 {
		t.Fatalf("starts %d, stops %d after the run, want 1 and 1\n%s", loads, closes, out)
	}
	request := loader.requests[0]
	if request.Key != "" || request.Workspace != folder || request.Origin != folder {
		t.Fatalf("request %+v for a run in %s", request, folder)
	}
	if request.Environment == nil || request.Environment.Sandbox == nil || request.Environment.Sandbox.Template != "reader" || strings.Join(request.Environment.Sandbox.WritablePaths, ",") != "{tmp}" {
		t.Fatalf("the servers were asked for in %+v, want the chosen reader sandbox", request.Environment)
	}
	if !inRun.covered || inRun.err != nil || inRun.output != `"run-start-1"` {
		t.Fatalf("a call to the run's stdio server: %+v", inRun)
	}
	if outside.covered {
		t.Fatalf("a call to a server the run did not start was covered: %+v", outside)
	}
	child := executions[0]
	if after := askRouteAs(t, child.MCPRoute, child, "zvec", "search"); !after.covered || !errors.Is(after.err, errRunMCPEnded) {
		t.Fatalf("a call after the run: %+v", after)
	}

	for _, arguments := range []string{`{"agent":"inplace","task":"x","wait_ms":3000}`, `{"agent":"inplace","task":"x","sandbox":"exec-only","wait_ms":3000}`} {
		worktreeCall(t, catalog, folder, arguments)
		if loads, _ := loader.counts(); loads != 1 {
			t.Fatalf("%s: %d starts, want the shared servers", arguments, loads)
		}
		if executions[len(executions)-1].MCPRoute != nil {
			t.Fatalf("%s: the run got a route", arguments)
		}
	}
}

// A choice that narrows a session sandbox that lists mcp binds the servers too (the shared ones
// started in the session's), even one that names only exec: a narrowed sandbox lists the tools of
// both.
func TestSandboxChoiceNarrowingTheSessionsMCPSandboxGivesServersOfItsOwn(t *testing.T) {
	loader := &fakeRunMCP{t: t}
	launcher := &fakeLauncher{}
	settings := mcpChoiceSettings(mcpAgent(writerAgent("inplace", "read", "exec")))
	settings.StorageDir = t.TempDir()
	catalog := buildIsolatedWithMCP(t, settings, launcher, loader.load)
	session := tools.ExecutionContext{WorkspaceRoot: t.TempDir(), SessionDir: "/sess", SessionKey: testSessionKey, Environment: &tools.Environment{Sandbox: sessionMCPSandbox()}}
	if out := callAs(t, context.Background(), catalog, session, `{"agent":"inplace","task":"x","wait_ms":3000}`); !strings.HasPrefix(out, `{"run":"sub_`) {
		t.Fatalf("a plain call:\n%s", out)
	}
	if loads, _ := loader.counts(); loads != 0 {
		t.Fatalf("%d starts for a run whose MCP sandbox is the session's", loads)
	}
	for _, choice := range []string{"reader", "exec-only"} {
		if out := callAs(t, context.Background(), catalog, session, `{"agent":"inplace","task":"x","sandbox":"`+choice+`","wait_ms":3000}`); !strings.HasPrefix(out, `{"run":"sub_`) {
			t.Fatalf("%s:\n%s", choice, out)
		}
	}
	if loads, closes := loader.counts(); loads != 2 || closes != 2 || strings.Join(loader.requests[0].Environment.Sandbox.WritablePaths, ",") != "{tmp}" || loader.requests[1].Environment.Sandbox.Template != "exec-only" {
		t.Fatalf("starts %d, stops %d, requests %+v", loads, closes, loader.requests)
	}
}

// A confined run whose servers do not start ends before its child runs, failed, timed out or
// stopped as its context says; it never falls back to the shared servers, and nothing is left
// running. A run stopped while its child runs stops its servers before the call returns.
func TestConfinedRunEndsCleanlyWhenItsMCPServersFailOrItStops(t *testing.T) {
	settings := mcpChoiceSettings(mcpAgent(writerAgent("inplace", "read", "exec")))
	settings.StorageDir = t.TempDir()
	folder := t.TempDir()

	failing := &fakeRunMCP{t: t, err: errors.New("MCP server zvec failed to start")}
	launcher := &fakeLauncher{}
	catalog := buildIsolatedWithMCP(t, settings, launcher, failing.load)
	out := worktreeCall(t, catalog, folder, `{"agent":"inplace","task":"x","sandbox":"reader","wait_ms":3000}`)
	if !strings.Contains(out, "subagent_failed") || !strings.Contains(out, "the run's MCP servers could not be started: MCP server zvec failed to start") {
		t.Fatalf("result:\n%s", out)
	}
	if len(launcher.requests) != 0 {
		t.Fatalf("the child ran %d times without its servers", len(launcher.requests))
	}

	quick := settings
	quick.Agents = []sessionfs.NativeSubagentAgent{mcpAgent(writerAgent("inplace", "read", "exec"))}
	quick.Agents[0].TimeoutMS = 100
	var hung atomic.Int32
	hanging := func(ctx context.Context, _ RunMCPRequest) (RunMCPServers, error) {
		hung.Add(1)
		<-ctx.Done()
		return RunMCPServers{}, ctx.Err()
	}
	catalog = buildIsolatedWithMCP(t, quick, launcher, hanging)
	if out := worktreeCall(t, catalog, folder, `{"agent":"inplace","task":"x","sandbox":"reader","wait_ms":3000}`); !strings.Contains(out, "subagent_timeout") || hung.Load() != 1 || len(launcher.requests) != 0 {
		t.Fatalf("a start that outlived the run's timeout (%d starts, %d child runs):\n%s", hung.Load(), len(launcher.requests), out)
	}

	loader := &fakeRunMCP{t: t}
	entered := make(chan struct{})
	held := &fakeLauncher{run: func(ctx context.Context, _ SubagentRequest) (SubagentResult, error) {
		close(entered)
		<-ctx.Done()
		return SubagentResult{}, ctx.Err()
	}}
	catalog = buildIsolatedWithMCP(t, settings, held, loader.load)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	out = callAs(t, ctx, catalog, tools.ExecutionContext{WorkspaceRoot: folder, SessionDir: "/sess", SessionKey: testSessionKey}, `{"agent":"inplace","task":"x","sandbox":"reader","wait_ms":3000}`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if loads, closes := loader.counts(); loads == 1 && closes == 1 {
			break
		}
		if time.Now().After(deadline) {
			loads, closes := loader.counts()
			t.Fatalf("a stopped run: starts %d, stops %d\n%s", loads, closes, out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A resume runs in the sandbox its source ran in, so it is confined again, on fresh servers.
func TestResumedConfinedRunStartsFreshConfinedServers(t *testing.T) {
	folder := t.TempDir()
	loader := &fakeRunMCP{t: t}
	var routed []routeAnswer
	launcher := &fakeLauncher{run: func(_ context.Context, request SubagentRequest) (SubagentResult, error) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "messages.jsonl"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		request.OnTranscript(dir)
		routed = append(routed, askRouteAs(t, request.Execution.MCPRoute, request.Execution, "zvec", "search"))
		return SubagentResult{Text: "done"}, nil
	}}
	settings := mcpChoiceSettings(mcpAgent(writerAgent("inplace", "read", "exec")))
	settings.StorageDir = t.TempDir()
	catalog := buildIsolatedWithMCP(t, settings, launcher, loader.load)
	run := runIDOf(t, worktreeCall(t, catalog, folder, `{"agent":"inplace","task":"one","sandbox":"reader","wait_ms":3000}`))
	second := worktreeCall(t, catalog, folder, `{"resume":"`+run+`","task":"two","wait_ms":3000}`)
	if v2HeadOf(t, second)["resumed_from"] != run {
		t.Fatalf("second result:\n%s", second)
	}
	loads, closes := loader.counts()
	if loads != 2 || closes != 2 || len(routed) != 2 || routed[1].output != `"run-start-2"` {
		t.Fatalf("starts %d, stops %d, the resume reached %+v", loads, closes, routed)
	}
	if got := loader.requests[1].Environment; got == nil || got.Sandbox.Template != "reader" {
		t.Fatalf("the resume's servers were asked for in %+v", got)
	}
}

// A child nested in a confined run is confined too, as its environment is narrowed from the
// run's: it gets servers of its own, and the parent's route and servers are its own still. A child
// in an isolated run's worktree with a narrower choice gets a set of its own in that run, and the
// parent's set and route stay.
func TestChildrenOfConfinedRunsGetServersOfTheirOwn(t *testing.T) {
	t.Run("nested in a confined run", func(t *testing.T) {
		loader := &fakeRunMCP{t: t}
		var parentExecution tools.ExecutionContext
		var leafExecution tools.ExecutionContext
		var parentBefore, parentAfter, leafAnswer routeAnswer
		boss := mcpAgent(writerAgent("boss", "read", "exec", "subagent"))
		leaf := mcpAgent(writerAgent("leaf", "read", "exec"))
		settings := mcpChoiceSettings(boss, leaf)
		settings.MaxDepth, settings.MaxConcurrent = 2, 4
		settings.StorageDir = t.TempDir()
		launcher := &fakeLauncher{}
		launcher.run = func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
			if request.Agent.Name == "leaf" {
				leafExecution = request.Execution
				leafAnswer = askRouteAs(t, request.Execution.MCPRoute, request.Execution, "zvec", "search")
				return SubagentResult{Text: "leaf done"}, nil
			}
			parentExecution = request.Execution
			parentBefore = askRouteAs(t, request.Execution.MCPRoute, request.Execution, "zvec", "search")
			childCall(t, ctx, request, "subagent", `{"agent":"leaf","task":"y","wait_ms":3000}`)
			parentAfter = askRouteAs(t, request.Execution.MCPRoute, request.Execution, "zvec", "search")
			return SubagentResult{Text: "boss done"}, nil
		}
		catalog := buildIsolatedWithMCP(t, settings, launcher, loader.load)
		worktreeCall(t, catalog, t.TempDir(), `{"agent":"boss","task":"x","sandbox":"reader","wait_ms":3000}`)
		loads, closes := loader.counts()
		if loads != 2 || closes != 2 {
			t.Fatalf("starts %d, stops %d, want a set for each run", loads, closes)
		}
		if parentBefore.output != `"run-start-1"` || parentAfter.output != `"run-start-1"` || leafAnswer.output != `"run-start-2"` {
			t.Fatalf("parent before %+v, after %+v, leaf %+v", parentBefore, parentAfter, leafAnswer)
		}
		if got := loader.requests[1].Environment; got == nil || got.Sandbox.Template != "reader" {
			t.Fatalf("the leaf's servers were asked for in %+v", got)
		}
		// The leaf's servers are over with it; the parent's route never answered the leaf.
		if answer := askRouteAs(t, leafExecution.MCPRoute, leafExecution, "zvec", "search"); !errors.Is(answer.err, errRunMCPEnded) {
			t.Fatalf("a call on the leaf's route after it ended: %+v", answer)
		}
		if answer := askRouteAs(t, parentExecution.MCPRoute, leafExecution, "zvec", "search"); !answer.covered || answer.err == nil {
			t.Fatalf("the parent's route answered the leaf: %+v", answer)
		}
	})
	t.Run("nested in an isolated run", func(t *testing.T) {
		root, tree := isolatedTree(t, "sub_choice")
		route, _ := openRunMCP(tree, root, nil)
		loader := &fakeRunMCP{t: t}
		parent := tools.ExecutionContext{WorkspaceRoot: tree.Workspace, SessionDir: "/sess", SessionKey: testSessionKey, MCPRoute: route, Environment: &tools.Environment{Sandbox: sessionMCPSandbox()}}
		if err := startRunMCP(context.Background(), parent, "", loader.load); err != nil {
			t.Fatal(err)
		}
		var childAnswer routeAnswer
		launcher := &fakeLauncher{run: func(_ context.Context, request SubagentRequest) (SubagentResult, error) {
			childAnswer = askRouteAs(t, request.Execution.MCPRoute, request.Execution, "zvec", "search")
			return SubagentResult{Text: "done"}, nil
		}}
		settings := mcpChoiceSettings(mcpAgent(writerAgent("inplace", "read", "exec")))
		settings.StorageDir = t.TempDir()
		catalog := buildIsolatedWithMCP(t, settings, launcher, loader.load)
		out := callAs(t, context.Background(), catalog, parent, `{"agent":"inplace","task":"x","sandbox":"reader","wait_ms":3000}`)
		if loads, closes := loader.counts(); loads != 2 || closes != 0 {
			t.Fatalf("starts %d, stops %d, want the child's set beside the parent's, both kept by the run\n%s", loads, closes, out)
		}
		if got := loader.requests[1]; got.Workspace != tree.Workspace || got.Environment == nil || got.Environment.Sandbox.Template != "reader" {
			t.Fatalf("the child's servers were asked for in %+v", got)
		}
		if childAnswer.output != `"run-start-2"` {
			t.Fatalf("the child reached %+v", childAnswer)
		}
		if answer := askRouteAs(t, route, parent, "zvec", "search"); answer.output != `"run-start-1"` {
			t.Fatalf("the parent reached %+v after its child", answer)
		}
		forgetIsolatedRun(tree)
		if loads, closes := loader.counts(); loads != 2 || closes != 2 {
			t.Fatalf("after the run: starts %d, stops %d", loads, closes)
		}
	})
}
