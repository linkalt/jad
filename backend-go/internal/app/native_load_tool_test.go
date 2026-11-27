package app

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// sessionToolRows returns the names the session's tools endpoint lists for the profile, split into the
// tools the model sees and the lazy ones the route marks lazy.
func sessionToolRows(t *testing.T, f subagentFixture) (eager, lazy []string) {
	t.Helper()
	status, body := f.sessionTools(t)
	if status != 200 {
		t.Fatalf("tools status = %d, body %s", status, body)
	}
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
			Lazy bool   `json:"lazy"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatalf("tools body %s: %v", body, err)
	}
	for _, tool := range listed.Tools {
		if tool.Lazy {
			lazy = append(lazy, tool.Name)
		} else {
			eager = append(eager, tool.Name)
		}
	}
	return eager, lazy
}

// sessionToolNames returns the names of the tools the model sees, which the route lists without a lazy mark.
func sessionToolNames(t *testing.T, f subagentFixture) []string {
	t.Helper()
	eager, _ := sessionToolRows(t, f)
	return eager
}

// load_tool is not added by the app: it exists only where tools.native.load_tool is configured. Its lazy
// tools come from that config's toolset, so a toolset that configures load_tool without its definition file is
// refused at load, and the session never runs with lazy tools and no load_tool. The payload toolset here is real
// and declares the fixture server; the refusal is the missing definition, not the payload.
func TestLoadToolIsAbsentWithoutItsNativeKey(t *testing.T) {
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "__session": profileSession(map[string]any{"allow": []string{"skill", "load_tool", "mcp:fixture:lookup"}}), "__load_tool_no_definition": true, "__lazy_payload": lazyServer}, false, nil, &mcpFixture{calls: &atomic.Int32{}})
	status, body := f.sessionTools(t)
	if status == http.StatusOK {
		t.Fatalf("a session with a load_tool toolset and no load_tool definition was not refused: %s", body)
	}
	if !strings.Contains(body, "tools.native.load_tool is configured but native.load_tool is missing") {
		t.Fatalf("refusal = %s, want the missing load_tool key named", body)
	}
}

// A tool declared by a tools.native.load_tool.toolset payload is allowed without an allow entry, and so is load_tool
// while the profile has lazy tools: an allow that names neither still lists load_tool, and the lazy web_search is
// never listed, before or after load_tool runs it.
func TestLazyToolsNeedNoAllowEntry(t *testing.T) {
	steps := []subagentStep{runStep("web_search", searchCall)}
	f, _ := lazyFixtureWithProfile(t, map[string]any{"allow": []string{"mcp:fixture:lookup"}}, lazyWebSearch, nil, steps)
	status, body := f.sessionTools(t)
	if status != http.StatusOK {
		t.Fatalf("a lazy profile whose allow names neither read nor load_tool was refused: %d %s", status, body)
	}
	if names := sessionToolNames(t, f); slices.Contains(names, "web_search") || !slices.Contains(names, "load_tool") {
		t.Fatalf("before a run the route lists %v, want load_tool and no lazy web_search", names)
	}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	if names := sessionToolNames(t, f); slices.Contains(names, "web_search") || !slices.Contains(names, "load_tool") {
		t.Fatalf("after a run the route lists %v, want load_tool and still no lazy web_search", names)
	}
	if got := lastRequestText(t, parentRequests(f)); !strings.Contains(got, "Lazy search hit") {
		t.Fatalf("load_tool did not run the lazy web_search:\n%s", got)
	}
}

// deny still wins over the tools of tools.native.load_tool.toolset: a lazy profile whose deny names load_tool is refused,
// since load_tool is the only way to load its lazy tools.
func TestLoadToolHiddenByDenyRefusesALazyProfile(t *testing.T) {
	f, _ := lazyFixtureWithProfile(t, map[string]any{"deny": []string{"load_tool"}}, lazyWebSearch, nil, nil)
	status, body := f.sessionTools(t)
	if status == http.StatusOK {
		t.Fatalf("a lazy profile whose deny hides load_tool was not refused: %s", body)
	}
	if !strings.Contains(body, `hides \"load_tool\"`) || !strings.Contains(body, "tools.deny") {
		t.Fatalf("refusal = %s, want it to name the hidden load_tool and tools.deny", body)
	}
}

// With tools.native.load_tool enabled and a toolset that declares a lazy tool, the session lists load_tool.
func TestLoadToolIsListedWhenEnabled(t *testing.T) {
	f, _ := lazyFixture(t, lazyWebSearch, nil)
	if !slices.Contains(sessionToolNames(t, f), "load_tool") {
		t.Fatal("load_tool is not listed with tools.native.load_tool enabled")
	}
}

func TestLazyRouteListsALazyExtensionToolAsLazyOnly(t *testing.T) {
	steps := []subagentStep{runStep("web_search", searchCall)}
	f, _ := lazyFixture(t, lazyWebSearch, steps)
	if names := sessionToolNames(t, f); slices.Contains(names, "web_search") || !slices.Contains(names, "load_tool") {
		t.Fatalf("before a run the route lists %v, want load_tool and no lazy web_search", names)
	}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	if names := sessionToolNames(t, f); slices.Contains(names, "web_search") {
		t.Fatalf("after a run the route lists %v, want no lazy web_search", names)
	}
}

func TestLazyRouteListsALazyMCPToolAsLazyOnly(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{runStep("mcp:fixture:lookup", `{"word":"answer"}`)}
	f, _ := lazyFixture(t, lazyServer, steps)
	for _, when := range []string{"before", "after"} {
		if when == "after" {
			if body := f.run(t); !strings.Contains(body, "event: completed") {
				t.Fatalf("run did not complete:\n%s", body)
			}
		}
		eager, lazy := sessionToolRows(t, f)
		if slices.Contains(eager, name) || !slices.Contains(eager, "load_tool") || !slices.Contains(lazy, name) {
			t.Fatalf("%s a run the route lists %v and lazy %v, want load_tool eager and %s lazy", when, eager, lazy, name)
		}
	}
}

// A tools.native.load_tool toolset whose payload declares a lazy tool, without the load_tool definition, refuses the
// session at load, and the error names the key and the missing definition. The configured carrier and payload are
// real: this is a missing definition, not retired input.
func TestLazyWithoutLoadToolRefusesTheSession(t *testing.T) {
	profileTools := map[string]any{"allow": []string{"skill", "mcp:fixture:lookup"}}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "__session": profileSession(profileTools), "__load_tool_no_definition": true, "__lazy_payload": lazyServer}, false, nil, &mcpFixture{calls: &atomic.Int32{}})
	status, body := f.sessionTools(t)
	if status == 200 {
		t.Fatalf("tools status = 200 with a lazy payload and no load_tool definition; body %s", body)
	}
	for _, want := range []string{"tools.native.load_tool", "tool_definition_paths"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal %s does not name %s", body, want)
		}
	}
}

// An extension tool is lazy like an MCP tool: it is never in the tools array, load_tool lists it, describes it
// (id, description, inputSchema) and runs it, the extension's own server answers, the array is the same bytes
// in every request, and no state file is written.
func TestLazyExtensionToolIsListedDescribedAndRunThroughLoadTool(t *testing.T) {
	steps := []subagentStep{
		{"load_tool", `{}`},
		describeStep("web_search"),
		runStep("web_search", searchCall),
		{"web_search", searchCall},
	}
	f, _ := lazyFixture(t, lazyWebSearch, steps)
	requireCompleted(t, f)
	parent := parentRequests(f)
	requireStableTools(t, parent, "web_search")
	history := lastRequestText(t, parent)
	for _, want := range []string{"web_search — Search the web", "id: extension.web_search", "inputSchema: ", "Lazy search hit"} {
		if !strings.Contains(history, want) {
			t.Errorf("the history lacks %q:\n%s", want, history)
		}
	}
	if f.searchCalls.Load() != 1 {
		t.Errorf("the search server saw %d requests, want 1: the run (the direct call is refused)", f.searchCalls.Load())
	}
	if !strings.Contains(history[strings.LastIndex(history, `"call_id":"call-step-4"`):], "lazy_tool_not_loaded") {
		t.Errorf("the direct call of the lazy extension tool was not refused:\n%s", history)
	}
	if eager, lazy := sessionToolRows(t, f); slices.Contains(eager, "web_search") || !slices.Contains(lazy, "web_search") {
		t.Errorf("the tools route lists %v and lazy %v, want web_search as a lazy row only", eager, lazy)
	}
	requireNoLazyFile(t, f)
}

// A tool no lazy entry names is always listed and called by its own name, whatever the profile makes lazy: skill
// (an extension tool since T-091, so it could be lazy, but no entry names it) stays in the tools array and a
// direct call runs it, beside a lazy extension tool and a lazy MCP tool.
func TestNativeToolStaysEagerBesideLazyExtensionAndMCPTools(t *testing.T) {
	steps := []subagentStep{{"skill", notesCall}, describeStep("*")}
	f, _ := lazyFixture(t, lazyBoth, steps)
	requireCompleted(t, f)
	parent := parentRequests(f)
	requireStableTools(t, parent, "web_search", mcpToolNameFor("fixture", "lookup"))
	if !slices.Contains(parent[0].Tools, "skill") || !slices.Contains(parent[0].Tools, "load_tool") {
		t.Fatalf("tools = %v, want skill and load_tool listed", parent[0].Tools)
	}
	history := lastRequestText(t, parent)
	call1 := history[strings.Index(history, `"call_id":"call-step-1"`):strings.Index(history, `"call_id":"call-step-2"`)]
	if strings.Contains(call1, "lazy_tool_not_loaded") || !strings.Contains(call1, "the secret is 42") {
		t.Errorf("the direct call of skill did not run:\n%s", call1)
	}
	// "*" describes the lazy tools only: the extension and the MCP tool, never a native one.
	describe := history[strings.Index(history, `"call_id":"call-step-2"`):]
	if !strings.Contains(describe, "name: web_search") || !strings.Contains(describe, "name: "+mcpToolNameFor("fixture", "lookup")) || strings.Contains(describe, "name: skill") || strings.Contains(describe, "name: load_tool") {
		t.Errorf("* did not describe exactly the lazy extension and MCP tools:\n%s", describe)
	}
}

// A session whose tools.native.load_tool.toolset names a toolset that sets a native tool does not load: a native
// tool is never lazy, and the error names the carrier's key, the payload toolset and the rule.
func TestLoadToolPayloadSettingANativeToolRefusesTheSession(t *testing.T) {
	f := buildSubagentFixtureWithMCP(t, map[string]any{
		"model":       "child.json",
		"__load_tool": true,
		"__session": map[string]any{
			"__load_tool_config": map[string]any{"toolset": []string{lazyPayloadID}},
			"__profile_extra":    map[string]any{"tools": map[string]any{"allow": []string{"subagent", "load_tool"}}},
		},
		"__toolsets": map[string]any{lazyPayloadID: map[string]any{"native": map[string]any{"subagent": map[string]any{}}}},
	}, false, nil, nil)
	status, body := f.sessionTools(t)
	if status == http.StatusOK {
		t.Fatalf("a session whose lazy payload sets a native tool loaded: %s", body)
	}
	for _, want := range []string{"tools.native.load_tool.toolset", lazyPayloadID, "native tools are never lazy"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal %s does not contain %q", body, want)
		}
	}
}
