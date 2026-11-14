package app

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// tools.native.load_tool.toolset names toolsets that load_tool owns: the profile's own toolset list does
// not name them, and their extension and MCP tools are lazy. These tests run the real loader, resolver
// and routes.

// loadToolToolsetFixture is a session whose profile toolset ("coding/default") carries load_tool with
// toolset ["extra/lazy"] and no lazy list. Only extra/lazy attaches the MCP server (its file exists, but the
// profile's toolset does not use it). agent, when not nil, is the subagent's setting (model child.json).
func loadToolToolsetFixture(t *testing.T, profileTools map[string]any, extra []string, steps []subagentStep, agent map[string]any) (subagentFixture, *atomic.Int32) {
	t.Helper()
	session := map[string]any{"__load_tool_config": map[string]any{"toolset": []string{"extra/lazy"}}}
	if profileTools != nil {
		session["__profile_extra"] = map[string]any{"tools": profileTools}
	}
	setting := map[string]any{"model": "child.json"}
	for key, value := range agent {
		setting[key] = value
	}
	setting["__session"] = session
	setting["__load_tool"] = true
	setting["__toolsets"] = map[string]any{"extra/lazy": map[string]any{
		"mcp": map[string]any{"m/fixture": map[string]any{"deny_tools": []string{}}},
	}}
	calls := &atomic.Int32{}
	f := buildSubagentFixtureWithMCP(t, setting, false, nil, &mcpFixture{onlyFile: true, calls: calls, extra: extra})
	f.provider.parentSteps = steps
	return f, calls
}

// The profile's toolset list lacks extra/lazy; load_tool's toolset names it. The MCP tool is registered
// but absent from the model's tools array, listed lazy by the route, described and run by load_tool, and
// a direct call is refused.
func TestLoadToolToolsetMakesItsToolsLazyWithoutTheProfileNamingIt(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		{name, `{"word":"direct"}`},
		describeStep("mcp:fixture:lookup"),
		runStep("mcp:fixture:lookup", `{"word":"answer"}`),
	}
	f, calls := loadToolToolsetFixture(t, nil, nil, steps, nil)
	eager, lazy := sessionToolRows(t, f)
	if slices.Contains(eager, name) || !slices.Contains(lazy, name) || !slices.Contains(eager, "load_tool") {
		t.Fatalf("the route lists %v and lazy %v, want load_tool eager and %s lazy", eager, lazy, name)
	}
	requireCompleted(t, f)
	requests := parentRequests(f)
	requireStableTools(t, requests, name)
	if !slices.Contains(requests[0].Tools, "load_tool") {
		t.Errorf("the model's tools = %v, want load_tool", requests[0].Tools)
	}
	history := lastRequestText(t, requests)
	for _, want := range []string{"lazy_tool_not_loaded", "name: " + name, "MCP says answer is 99"} {
		if !strings.Contains(history, want) {
			t.Errorf("the history lacks %q:\n%s", want, history)
		}
	}
	if strings.Contains(history, "MCP says direct is 99") || calls.Load() != 1 {
		t.Errorf("the MCP server ran %d times (want 1, the load_tool run only):\n%s", calls.Load(), history)
	}
}

// A restricted profile whose allow list names neither the tool nor its server still gets the tool lazy:
// a lazy entry counts as allowed, a derived one too.
func TestLoadToolToolsetToolIsLazyUnderAnAllowListThatDoesNotNameIt(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{runStep("mcp:fixture:lookup", `{"word":"answer"}`)}
	f, calls := loadToolToolsetFixture(t, map[string]any{"allow": []string{"skill", "subagent"}}, nil, steps, nil)
	eager, lazy := sessionToolRows(t, f)
	if slices.Contains(eager, name) || !slices.Contains(lazy, name) || !slices.Contains(eager, "load_tool") {
		t.Fatalf("the route lists %v and lazy %v, want load_tool eager and %s lazy", eager, lazy, name)
	}
	requireCompleted(t, f)
	if history := lastRequestText(t, parentRequests(f)); !strings.Contains(history, "MCP says answer is 99") || calls.Load() != 1 {
		t.Errorf("load_tool did not run the tool (MCP calls %d):\n%s", calls.Load(), history)
	}
}

// A deny that hides every tool of a derived entry is refused at load, naming tools.native.load_tool.toolset
// and the toolset that declared the server, not a lazy[i] index; a deny of load_tool names the toolset key.
func TestLoadToolToolsetDeniedToolIsRefusedNamingTheToolset(t *testing.T) {
	for label, tc := range map[string]struct {
		deny   []string
		want   []string
		reject []string
	}{
		"deny hides the server's only tool": {[]string{"mcp:fixture:lookup"}, []string{"tools.native.load_tool.toolset", `\"extra/lazy\"`, "mcp:fixture:*"}, []string{"load_tool.lazy"}},
		"deny hides load_tool":              {[]string{"load_tool"}, []string{"tools.native.load_tool.toolset", `hides \"load_tool\"`, "tools.deny"}, []string{"load_tool.lazy"}},
	} {
		t.Run(label, func(t *testing.T) {
			f, _ := loadToolToolsetFixture(t, map[string]any{"deny": tc.deny}, nil, nil, nil)
			status, body := f.sessionTools(t)
			if status != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422; body %s", status, body)
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("refusal %s does not contain %q", body, want)
				}
			}
			for _, reject := range tc.reject {
				if strings.Contains(body, reject) {
					t.Errorf("refusal %s names %q, a key the user did not write", body, reject)
				}
			}
		})
	}
}

// A subagent without a toolset of its own follows the owner's derived lazy set: a direct call of the tool
// is refused, and a load_tool run reaches it.
func TestAgentFollowsTheOwnersLoadToolToolset(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	for label, tc := range map[string]struct {
		call      [2]string
		wantCalls int32
		wantText  string
	}{
		"a direct call is refused":   {[2]string{name, `{"word":"answer"}`}, 0, "lazy_tool_not_loaded"},
		"a load_tool run reaches it": {[2]string{"load_tool", `{"run":"mcp:fixture:lookup","arguments":{"word":"answer"}}`}, 1, "MCP says answer is 99"},
	} {
		t.Run(label, func(t *testing.T) {
			f, calls := loadToolToolsetFixture(t, nil, nil, nil, map[string]any{"tools": []string{"load_tool", "mcp:fixture:lookup"}})
			f.provider.childFirstCall = tc.call
			requireCompleted(t, f)
			child := f.provider.forModel("child-model")
			if len(child) < 2 {
				t.Fatalf("child made %d requests", len(child))
			}
			if slices.Contains(child[0].Tools, name) {
				t.Errorf("the child's tools array %v lists the lazy tool", child[0].Tools)
			}
			if history := child[len(child)-1].Text; !strings.Contains(history, tc.wantText) {
				t.Errorf("the child's history lacks %q:\n%s", tc.wantText, history)
			}
			if calls.Load() != tc.wantCalls {
				t.Errorf("the MCP server ran %d times, want %d", calls.Load(), tc.wantCalls)
			}
		})
	}
}

// Every tool of an MCP server a load_tool toolset declares is lazy (the derived entry is mcp:<server>:*),
// and a pattern describe lists them all.
func TestLoadToolToolsetMakesTheWholeMCPServerLazy(t *testing.T) {
	names := []string{mcpToolNameFor("fixture", "lookup"), mcpToolNameFor("fixture", "extra01")}
	steps := []subagentStep{describeStep("mcp:fixture:*"), runStep("mcp:fixture:extra01", `{"word":"answer"}`)}
	f, calls := loadToolToolsetFixture(t, nil, []string{"extra01"}, steps, nil)
	eager, lazy := sessionToolRows(t, f)
	for _, name := range names {
		if slices.Contains(eager, name) || !slices.Contains(lazy, name) {
			t.Fatalf("the route lists %v and lazy %v, want %s lazy", eager, lazy, name)
		}
	}
	requireCompleted(t, f)
	requests := parentRequests(f)
	requireStableTools(t, requests, names...)
	history := lastRequestText(t, requests)
	for _, name := range names {
		if !strings.Contains(history, "name: "+name) {
			t.Errorf("the pattern describe did not list %s:\n%s", name, history)
		}
	}
	if !strings.Contains(history, "MCP says answer is 99") || calls.Load() != 1 {
		t.Errorf("load_tool did not run extra01 (MCP calls %d):\n%s", calls.Load(), history)
	}
}
