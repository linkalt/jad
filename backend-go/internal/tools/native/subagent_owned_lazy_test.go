package native

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const (
	ownedSearchName = "mcp_docs_search_0123456789"
	ownedFetchName  = "mcp_docs_fetch_0123456789"
)

// ownedFetchStub is the toolset's raw MCP tool mcp:docs:fetch. A call asks the run's route for the
// toolset's server set first (as a listed MCP tool of a routed manager does) and runs the route's
// tool when the route covers it; otherwise it runs itself.
func ownedFetchStub(t *testing.T, calls *int, asked *[]string) tools.Tool {
	t.Helper()
	tool := mcpStub(t, "docs", "fetch")
	definition := tool.Definition
	tool.ExecuteOutput = func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
		if execution.MCPRoute != nil {
			*asked = append(*asked, "route")
			if target, covered, err := execution.MCPRoute(searchToolset, definition, execution); covered {
				if err != nil {
					return nil, err
				}
				return target.ExecuteOutput(ctx, arguments, execution)
			}
		}
		*calls++
		return tools.MarshalJSON("toolset fetch ran")
	}
	return tool
}

func testOwnedLoadTool(entries []string, hooks sessionfs.HooksSettings) *ownedLoadTool {
	return &ownedLoadTool{
		entries: entries, summaryBytes: 256, loadMax: 16, hooks: hooks,
		definition: tools.Definition{ID: loadToolID, Source: "native", Name: sessionfs.LoadToolName, Description: "owned load_tool", InputSchema: loadToolInputSchema},
	}
}

type ownedFixture struct {
	hook        *SubagentMCP
	launcher    *fakeLauncher
	owner       *tools.Catalog
	ownerSet    *tools.LazySet
	ownerCalls  int
	searchCalls int
	fetchCalls  int
	asked       []string
	dir         string
}

// buildOwnedFixture builds a subagent tool whose agents use one toolset that owns the lazy tool
// mcp:docs:fetch, next to mcp:docs:search, which has the ID of the owner's own lazy tool. ownerLoads
// gives the owner its own load_tool over that lazy set; without it the owner has none.
func buildOwnedFixture(t *testing.T, ownerLoads bool, settings sessionfs.NativeSubagentSettings) (*ownedFixture, error) {
	t.Helper()
	f := &ownedFixture{dir: t.TempDir(), launcher: &fakeLauncher{}}
	ownerTool := sameIDStub(t, "owner description", "ownerarg", &f.ownerCalls)
	ownerHooks := eventSettings([]sessionfs.ToolEventHook{eventHook("owner", "*", "echo fired >> "+filepath.Join(f.dir, "owner"))}, nil)
	toolsetHooks := eventSettings([]sessionfs.ToolEventHook{
		eventHook("fetch", "mcp:docs:fetch", "echo fired >> "+filepath.Join(f.dir, "fetch")),
		eventHook("loader", sessionfs.LoadToolName, "echo fired >> "+filepath.Join(f.dir, "loader")),
	}, nil)
	f.hook = NewSubagentMCP(ownerHooks, "")
	parentTools := withExecutors(t, readOnlyTool("read"))
	owned := testOwnedLoadTool([]string{"mcp:docs:fetch"}, toolsetHooks)
	tool, err := newSubagentTool(settings, parentTools, map[string]subagentToolset{searchToolset: {native: withExecutors(t, readOnlyTool("grep")), owned: owned}}, f.launcher, f.hook, nil)
	if err != nil {
		return nil, err
	}
	ownerList := parentTools
	if ownerLoads {
		f.ownerSet = tools.NewLazySet([]string{"mcp:docs:search"}, 256, nil)
		f.ownerSet.Bind([]tools.Tool{ownerTool})
		loadTool, err := NewLoadToolTool(f.ownerSet, 16)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.hook.SetLazy(f.ownerSet, &loadTool); err != nil {
			return nil, err
		}
		ownerList = append(ownerList[:len(ownerList):len(ownerList)], loadTool)
	}
	toolsetSearch := sameIDStub(t, "toolset description", "toolsetarg", &f.searchCalls)
	toolsetFetch := ownedFetchStub(t, &f.fetchCalls, &f.asked)
	if err := f.hook.BindToolsets([]tools.Tool{ownerTool}, map[string]ToolsetMCP{searchToolset: {Tools: []tools.Tool{toolsetSearch, toolsetFetch}, Hooks: toolsetHooks, Owned: true, Lazy: []string{"mcp:docs:fetch"}}}); err != nil {
		return nil, err
	}
	if f.owner, err = tools.NewCatalog(append(ownerList, tool)); err != nil {
		t.Fatal(err)
	}
	return f, nil
}

func (f *ownedFixture) child(t *testing.T, agent string) *tools.Catalog {
	t.Helper()
	return f.childUnder(t, agent, nil).Tools
}

// childUnder runs agent from a run whose ceiling (ExecutionContext.Deny) is deny and returns the
// request the launcher got.
func (f *ownedFixture) childUnder(t *testing.T, agent string, deny []string) SubagentRequest {
	t.Helper()
	return launchUnder(t, f.owner, f.launcher, agent, deny)
}

// launchUnder calls the subagent tool of catalog for agent from a run that denies deny and returns
// the request launcher got.
func launchUnder(t *testing.T, catalog *tools.Catalog, launcher *fakeLauncher, agent string, deny []string) SubagentRequest {
	t.Helper()
	before := len(launcher.requests)
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_9", "name": "subagent", "arguments": `{"task":"x","agent":"` + agent + `"}`})
	if _, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{WorkspaceRoot: "/work", SessionDir: "/sess", SessionKey: testSessionKey, Deny: deny}); err != nil {
		t.Fatal(err)
	}
	if len(launcher.requests) != before+1 {
		t.Fatalf("agent %s did not run", agent)
	}
	return launcher.requests[before]
}

func (f *ownedFixture) fired(t *testing.T, marker string) int {
	t.Helper()
	return countLines(t, filepath.Join(f.dir, marker))
}

func executeWithRoute(t *testing.T, catalog *tools.Catalog, name, arguments string, route tools.MCPRouter) string {
	t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "c", "name": name, "arguments": arguments})
	raw, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{SessionKey: testSessionKey, MCPRoute: route})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// An agent whose toolset owns its lazy tools gets a load_tool of its own, over its own copies, with
// its own filter: whether or not the owner has a load_tool, the owner's lazy set gates none of the
// toolset's tools (search, same ID as the owner's lazy tool, is eager), the owner's load_tool lists
// none of them, and two agents of the one toolset with different filters each get their own view.
func TestOwnedToolsetAgentGetsItsOwnLoadToolAndLazyTools(t *testing.T) {
	for _, ownerLoads := range []bool{true, false} {
		wide := toolsetAgent("wide")
		fetcher := toolsetAgent("fetcher", "mcp:docs:fetch")
		narrow := toolsetAgent("narrow", "grep", "mcp:docs:search")
		empty := toolsetAgent("empty")
		empty.Tools, empty.HasTools = []string{}, true
		f, err := buildOwnedFixture(t, ownerLoads, subagentSettings(wide, fetcher, narrow, empty))
		if err != nil {
			t.Fatal(err)
		}

		child := f.child(t, "wide")
		array := responseToolNames(t, child)
		if !slices.Contains(array, sessionfs.LoadToolName) || !slices.Contains(array, ownedSearchName) || slices.Contains(array, ownedFetchName) {
			t.Fatalf("owner load_tool %v: wide's tools array = %v, want load_tool and search, not the lazy fetch", ownerLoads, array)
		}
		if listed := executeNamedCall(t, child, sessionfs.LoadToolName, `{}`); !strings.Contains(listed, "fetch") || strings.Contains(listed, "search") {
			t.Errorf("owner load_tool %v: wide's load_tool lists %s, want fetch only", ownerLoads, listed)
		}
		if out := executeNamedCall(t, child, ownedSearchName, `{}`); !strings.Contains(out, "toolset description ran") || f.searchCalls != 1 || f.ownerCalls != 0 {
			t.Errorf("owner load_tool %v: a direct call of the toolset's search = %s (toolset ran %d, owner ran %d), want the toolset copy run eagerly", ownerLoads, out, f.searchCalls, f.ownerCalls)
		}
		if out := executeNamedCall(t, child, ownedFetchName, `{}`); !strings.Contains(out, "lazy_tool_not_loaded") || f.fetchCalls != 0 || f.fired(t, "fetch") != 1 {
			t.Errorf("owner load_tool %v: a direct call of the lazy fetch = %s (ran %d, hook fired %d), want refused with the hook fired once", ownerLoads, out, f.fetchCalls, f.fired(t, "fetch"))
		}
		if out := executeThroughLoadTool(t, child, "mcp:docs:fetch", `{}`); !strings.Contains(out, "toolset fetch ran") || f.fetchCalls != 1 || f.fired(t, "fetch") != 2 {
			t.Errorf("owner load_tool %v: load_tool run of fetch = %s (ran %d, hook fired %d), want one run with the hook fired once more", ownerLoads, out, f.fetchCalls, f.fired(t, "fetch"))
		}
		// The loader is hooked with the toolset's hooks: its list fires them; a run is delegated to
		// the target (its hook counted above), so the loader's do not fire twice for it.
		if f.fired(t, "loader") != 1 || f.fired(t, "owner") != 0 {
			t.Errorf("owner load_tool %v: the toolset's loader hook fired %d (want 1, the list), the owner's hooks %d (want 0)", ownerLoads, f.fired(t, "loader"), f.fired(t, "owner"))
		}

		// Listing only the lazy tool shows the loader; a filter that leaves the lazy tool out gets no
		// loader and no way to the tool; an explicit empty allow gets nothing.
		if child := f.child(t, "fetcher"); !child.Has(sessionfs.LoadToolName) || !child.Has(ownedFetchName) || child.Has(ownedSearchName) {
			t.Errorf("owner load_tool %v: fetcher's catalog = %v, want load_tool and fetch only", ownerLoads, toolNames(child))
		}
		if child := f.child(t, "narrow"); child.Has(sessionfs.LoadToolName) || child.Has(ownedFetchName) || !child.Has(ownedSearchName) {
			t.Errorf("owner load_tool %v: narrow's catalog = %v, want grep and search, no loader, no fetch", ownerLoads, toolNames(child))
		}
		if child := f.child(t, "empty"); len(toolNames(child)) != 0 {
			t.Errorf("owner load_tool %v: an explicit empty allow got %v", ownerLoads, toolNames(child))
		}

		// The owner's own view is unchanged: its catalog has no toolset tool and its set lists only its own.
		if f.owner.Has(ownedFetchName) {
			t.Errorf("owner load_tool %v: the owner's catalog holds the toolset's fetch", ownerLoads)
		}
		if ownerLoads && len(f.ownerSet.Entries()) != 1 {
			t.Errorf("the owner's lazy set binds %d tools, want its own search only", len(f.ownerSet.Entries()))
		}
	}
}

// A deny of load_tool (the agent's own or the profile's tools.deny) removes the owned lazy tools with
// the loader: they are neither callable nor counted as a tool the agent can use.
func TestOwnedToolsetLazyToolsNeedTheLoader(t *testing.T) {
	denied := toolsetAgent("denied")
	denied.DenyTools = []string{sessionfs.LoadToolName}
	f, err := buildOwnedFixture(t, true, subagentSettings(denied))
	if err != nil {
		t.Fatal(err)
	}
	child := f.child(t, "denied")
	if child.Has(sessionfs.LoadToolName) || child.Has(ownedFetchName) || !child.Has(ownedSearchName) {
		t.Errorf("an agent that denies load_tool got %v, want grep and search", toolNames(child))
	}

	onlyLazy := toolsetAgent("only", "mcp:docs:fetch")
	settings := subagentSettings(onlyLazy)
	settings.DenyTools = []string{sessionfs.LoadToolName}
	if _, err := buildOwnedFixture(t, true, settings); err == nil || !strings.Contains(err.Error(), "agents.only has no tool to use") {
		t.Errorf("an agent whose only tool is lazy under a profile deny of load_tool: %v, want no tool to use", err)
	}

	onlyNative := toolsetAgent("native", "lazyext")
	toolset := subagentToolset{native: withExecutors(t, tools.Tool{Definition: tools.Definition{ID: "extension.lazyext", Source: "extension", Name: "lazyext", Description: "lazyext"}, ReadOnly: true}), owned: testOwnedLoadTool([]string{"lazyext"}, sessionfs.HooksSettings{})}
	onlyNative.DenyTools = []string{sessionfs.LoadToolName}
	if _, err := newSubagentTool(subagentSettings(onlyNative), nil, map[string]subagentToolset{searchToolset: toolset}, &fakeLauncher{}, nil, nil); err == nil || !strings.Contains(err.Error(), "only lazy tools of its toolset") {
		t.Errorf("an allow list of only a lazy extension tool with load_tool denied: %v, want a load error", err)
	}
}

// A deny of load_tool by a run above the child (its inherited ceiling) takes the owned lazy tools with
// the loader for that call: neither a direct call nor load_tool reaches them. A ceiling that denies the
// lazy tool itself leaves the loader, which cannot run it. Without a ceiling the same agent runs it.
func TestOwnedToolsetLazyToolsGoWithAnInheritedDenyOfTheLoader(t *testing.T) {
	f, err := buildOwnedFixture(t, true, subagentSettings(toolsetAgent("wide")))
	if err != nil {
		t.Fatal(err)
	}
	run := f.childUnder(t, "wide", []string{sessionfs.LoadToolName})
	child := run.Tools
	if child.Has(sessionfs.LoadToolName) || child.Has(ownedFetchName) || !child.Has(ownedSearchName) {
		t.Fatalf("under an inherited deny of load_tool the child's catalog = %v, want search and grep only", toolNames(child))
	}
	if run.Execution.RunTools(tools.Definition{Name: ownedFetchName}) {
		t.Error("the child's run tools still cover the owned lazy fetch")
	}
	if out := executeNamedCall(t, child, ownedFetchName, `{}`); !strings.Contains(out, "unknown_tool") || f.fetchCalls != 0 {
		t.Errorf("a direct call of the lazy fetch = %s (ran %d), want unknown_tool", out, f.fetchCalls)
	}

	child = f.childUnder(t, "wide", []string{"mcp:docs:fetch"}).Tools
	if !child.Has(sessionfs.LoadToolName) || child.Has(ownedFetchName) {
		t.Fatalf("under an inherited deny of the fetch the child's catalog = %v, want load_tool and no fetch", toolNames(child))
	}
	if out := executeThroughLoadTool(t, child, "mcp:docs:fetch", `{}`); strings.Contains(out, "toolset fetch ran") || f.fetchCalls != 0 {
		t.Errorf("load_tool run of a denied fetch = %s (ran %d), want refused", out, f.fetchCalls)
	}

	child = f.child(t, "wide")
	if out := executeThroughLoadTool(t, child, "mcp:docs:fetch", `{}`); !strings.Contains(out, "toolset fetch ran") || f.fetchCalls != 1 {
		t.Errorf("load_tool run of fetch without a ceiling = %s (ran %d), want one run", out, f.fetchCalls)
	}
}

// An agent of a toolset that owns its lazy tools gets its own load_tool only for a lazy tool it can
// run or when its allow list names load_tool: an unrestricted agent with no lazy tool gets no empty
// loader (and counts none as a tool to use), an allow list of only load_tool is a usable agent, a deny
// of load_tool refuses that list, and an explicit empty allow still means no tools. A toolset that does
// not own its lazy tools keeps the old rule: load_tool alone is no tool of its own.
func TestOwnedToolsetLoaderNeedsALazyToolOrAnExplicitAllow(t *testing.T) {
	build := func(owned *ownedLoadTool, native []tools.Tool, deny []string, agents ...sessionfs.NativeSubagentAgent) (*tools.Catalog, *fakeLauncher, error) {
		settings := subagentSettings(agents...)
		settings.DenyTools = deny
		launcher := &fakeLauncher{}
		hook := NewSubagentMCP(sessionfs.HooksSettings{}, "")
		tool, err := newSubagentTool(settings, nil, map[string]subagentToolset{searchToolset: {native: native, owned: owned}}, launcher, hook, nil)
		if err != nil {
			return nil, nil, err
		}
		if err := hook.BindToolsets(nil, map[string]ToolsetMCP{searchToolset: {Owned: owned != nil, Lazy: []string{"absent"}}}); err != nil {
			return nil, nil, err
		}
		catalog, err := tools.NewCatalog([]tools.Tool{tool})
		if err != nil {
			t.Fatal(err)
		}
		return catalog, launcher, nil
	}
	// The object form: an array that names only load_tool is a deprecated list that restricts nothing.
	loaderOnly := func() sessionfs.NativeSubagentAgent {
		agent := toolsetAgent("loader", sessionfs.LoadToolName)
		agent.ToolsObject = true
		return agent
	}
	owned := testOwnedLoadTool([]string{"absent"}, sessionfs.HooksSettings{})
	bare := toolsetAgent("bare")
	loader := loaderOnly()
	empty := toolsetAgent("empty")
	empty.Tools, empty.HasTools = []string{}, true
	catalog, launcher, err := build(owned, withExecutors(t, readOnlyTool("grep")), nil, bare, loader, empty)
	if err != nil {
		t.Fatal(err)
	}
	if child := launchUnder(t, catalog, launcher, "bare", nil).Tools; child.Has(sessionfs.LoadToolName) || !child.Has("grep") {
		t.Errorf("an unrestricted agent with no lazy tool got %v, want grep and no load_tool", toolNames(child))
	}
	if child := launchUnder(t, catalog, launcher, "loader", nil).Tools; strings.Join(toolNames(child), ",") != sessionfs.LoadToolName {
		t.Errorf("an allow list of only load_tool got %v, want load_tool", toolNames(child))
	}
	if child := launchUnder(t, catalog, launcher, "empty", nil).Tools; len(toolNames(child)) != 0 {
		t.Errorf("an explicit empty allow got %v", toolNames(child))
	}

	if _, _, err := build(owned, nil, nil, toolsetAgent("bare")); err == nil || !strings.Contains(err.Error(), "agents.bare has no tool to use") {
		t.Errorf("an unrestricted agent whose only tool would be an empty load_tool: %v, want no tool to use", err)
	}
	if _, _, err := build(owned, withExecutors(t, readOnlyTool("grep")), []string{sessionfs.LoadToolName}, loaderOnly()); err == nil || !strings.Contains(err.Error(), "agents.loader has no tool to use") {
		t.Errorf("an allow list of only load_tool under a deny of it: %v, want no tool to use", err)
	}
	if _, _, err := build(nil, withExecutors(t, readOnlyTool("grep")), nil, loaderOnly()); err == nil || !strings.Contains(err.Error(), "agents.loader has no tool to use: its tools list and the profile's tools.deny leave none of the session's tools (enabled: grep)") {
		t.Errorf("an allow list of only load_tool on a toolset that owns no lazy tools: %v, want the load error it had", err)
	}
}

// A run that has MCP servers of its own runs the owned lazy tool on them: load_tool runs the agent's
// gated copy, which asks the run's route for the toolset's server set; a direct call is refused
// before it reaches the route.
func TestOwnedToolsetLazyToolRunsOnTheRunsServers(t *testing.T) {
	f, err := buildOwnedFixture(t, true, subagentSettings(toolsetAgent("wide")))
	if err != nil {
		t.Fatal(err)
	}
	f.hook.SetRunMCP(func(context.Context, RunMCPRequest) (RunMCPServers, error) { return RunMCPServers{}, nil })
	selected, problem := f.hook.tool.selectAgent(map[string]any{"agent": "wide"})
	if problem != "" {
		t.Fatal(problem)
	}
	if plan := f.hook.tool.runMCPFor(selected); plan == nil || plan.key != searchToolset {
		t.Fatalf("run MCP plan = %+v, want the toolset's set %q", plan, searchToolset)
	}
	child := f.child(t, "wide")
	var keys []string
	replacement := withExecutors(t, mcpStub(t, "docs", "fetch"))[0]
	replacement.ExecuteOutput = func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
		return tools.MarshalJSON("run server fetch ran")
	}
	route := func(key string, definition tools.Definition, _ tools.ExecutionContext) (tools.Tool, bool, error) {
		keys = append(keys, key+"|"+definition.ID)
		return replacement, true, nil
	}
	if out := executeWithRoute(t, child, ownedFetchName, `{}`, route); !strings.Contains(out, "lazy_tool_not_loaded") || len(keys) != 0 {
		t.Fatalf("a direct call = %s, route asked %v; want refused before the route", out, keys)
	}
	encoded, _ := json.Marshal(map[string]any{"run": "mcp:docs:fetch", "arguments": json.RawMessage(`{}`)})
	out := executeWithRoute(t, child, sessionfs.LoadToolName, string(encoded), route)
	if !strings.Contains(out, "run server fetch ran") || strings.Join(keys, ",") != searchToolset+"|mcp:docs:fetch" || f.fetchCalls != 0 {
		t.Fatalf("load_tool run = %s, route asked %v, the session's copy ran %d; want the run's server for the toolset's set", out, keys, f.fetchCalls)
	}
	if f.fired(t, "fetch") != 2 {
		t.Errorf("the toolset's hook fired %d, want once per call (2)", f.fired(t, "fetch"))
	}
}

// A derived toolset config that owns its lazy tools (its load_tool lists toolsets) builds, through
// the catalog builder, each agent's own view of the extension tool web_search: gated before the
// toolset's hooks, run through the agent's own load_tool, reached by a script only when the agent's
// own filter shows it, and not narrowed by the owner's allow list or the owner's different load_tool.
func TestOwnedToolsetExtensionToolIsTheAgentsOwnThroughTheCatalogBuilder(t *testing.T) {
	root := shortTempDir(t)
	searches := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		searches.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"results":[{"title":"Owned search hit","url":"https://example.com/hit","content":"found"}]}`))
	}))
	t.Cleanup(server.Close)

	smith := bridgeSettings(t, root)
	smith.Tools = []string{"web_search", "decide_systemone"}
	sample := filepath.Join("..", "..", "..", "..", "sample", "tools")
	// The owner shows its model only the subagent tool and makes decide_systemone lazy with a load_tool
	// of its own; neither narrows the toolset's agents.
	profileTools := sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"subagent"}}
	derived := sessionfs.SessionConfig{
		SettingPath:              filepath.Join(t.TempDir(), "toolset.json"),
		ToolDefinitionPaths:      []string{filepath.Join(sample, "native", "tool_smith.json"), filepath.Join(sample, "native", "load_tool.json"), filepath.Join(sample, "extension", "web_search.json"), filepath.Join(sample, "extension", "decide_systemone.json")},
		NativeToolSmith:          &smith,
		NativeLoadTool:           &sessionfs.NativeLoadToolSettings{Toolset: []string{"extra/lazy"}, ToolsetLazy: []string{"web_search"}, SummaryBytes: 256, LoadMax: 16},
		ExtensionWebSearch:       &sessionfs.ExtensionWebSearchSettings{Provider: sessionfs.WebSearchProviderSearXNG, BaseURL: server.URL + "/search", DefaultResults: 3, MaxResults: 5, TimeoutMS: 5000, MaxResponseBytes: 4096, MaxSnippetChars: 100, MaxQueryChars: 100, UserAgent: "test", AllowedDomains: []string{}, BlockedDomains: []string{}},
		ExtensionDecideSystemone: &sessionfs.ExtensionDecideSystemoneSettings{BaseURL: "http://127.0.0.1:1", APIKeyEnv: "K", Model: "m", TimeoutMS: 1000, MaxQuestions: 1, MaxInputBytes: 10, MaxResponseBytes: 10},
		Profile:                  "main",
		Profiles:                 []string{"main"},
		ProfileTools:             profileTools,
	}
	agent := func(name string, deny []string, names ...string) sessionfs.NativeSubagentAgent {
		built := agentNamed(name)
		built.Toolset = []string{"extra/search"}
		built.Tools, built.HasTools, built.DenyTools = names, true, deny
		return built
	}
	subagent := sessionfs.NativeSubagentSettings{ResultMaxBytes: 1024, MaxConcurrent: 2, ListMaxBytes: 4096, KeepFinished: 10, MaxQueued: 4, StorageDir: t.TempDir(), MaxDepth: 1, Agents: []sessionfs.NativeSubagentAgent{
		agent("scripter", nil, "tool_smith", "web_search", "decide_systemone"),
		agent("hidden", nil, "tool_smith", "decide_systemone"),
		agent("denied", []string{sessionfs.LoadToolName}, "tool_smith", "web_search", "decide_systemone"),
	}}
	owner := sessionfs.SessionConfig{
		SettingPath:         filepath.Join(t.TempDir(), "setting.json"),
		ToolDefinitionPaths: []string{filepath.Join(sample, "native", "subagent.json"), filepath.Join(sample, "native", "load_tool.json")},
		NativeLoadTool:      &sessionfs.NativeLoadToolSettings{ToolsetLazy: []string{"decide_systemone"}, SummaryBytes: 256, LoadMax: 16},
		NativeSubagent:      &subagent,
		Profile:             "main",
		Profiles:            []string{"main"},
		ProfileTools:        profileTools,
		AgentToolsets:       map[string]sessionfs.SessionConfig{"extra/search": derived},
	}
	launcher := &fakeLauncher{}
	catalog, err := BuildCatalogWith(owner, CatalogDeps{Launcher: launcher, Lazy: tools.NewLazySet(owner.LazyTools(), 256, nil)})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	if catalog.Has("web_search") {
		t.Fatal("the owner's catalog holds the toolset's web_search")
	}
	child := func(name string) SubagentRequest {
		before := len(launcher.requests)
		subagentCall(t, catalog, `{"task":"x","agent":"`+name+`"}`)
		if len(launcher.requests) != before+1 {
			t.Fatalf("agent %s did not run", name)
		}
		return launcher.requests[before]
	}
	// A script runs as the child's run calls it: with the run's own tools (RunTools) and deny.
	script := func(request SubagentRequest, code string) string {
		arguments, _ := json.Marshal(map[string]string{"code": code})
		call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "smith-owned", "name": "tool_smith", "arguments": string(arguments)})
		execution := request.Execution
		execution.CallID, execution.WorkspaceRoot, execution.SessionDir, execution.SessionKey = "smith-owned", root, root, testSessionKey
		raw, err := request.Tools.ExecuteFunctionCall(context.Background(), call, execution)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	scripterRun := child("scripter")
	scripter := scripterRun.Tools
	if array := responseToolNames(t, scripter); !slices.Contains(array, sessionfs.LoadToolName) || slices.Contains(array, "web_search") {
		t.Fatalf("scripter's tools array = %v, want its own load_tool and no lazy web_search", array)
	}
	if listed := executeNamedCall(t, scripter, sessionfs.LoadToolName, `{}`); !strings.Contains(listed, "web_search") || strings.Contains(listed, "decide_systemone") {
		t.Errorf("scripter's load_tool lists %s, want its toolset's web_search only", listed)
	}
	if out := executeNamedCall(t, scripter, "web_search", `{"query":"go"}`); !strings.Contains(out, "lazy_tool_not_loaded") || searches.Load() != 0 {
		t.Errorf("a direct call of the lazy web_search = %s (searches %d), want refused", out, searches.Load())
	}
	if out := executeThroughLoadTool(t, scripter, "web_search", `{"query":"go"}`); !strings.Contains(out, "Owned search hit") || searches.Load() != 1 {
		t.Errorf("load_tool run of web_search = %s (searches %d), want one search", out, searches.Load())
	}
	got := script(scripterRun, "const a = await tools.web_search({query: 'go'});\nconst b = await tools.decide_systemone({});\nreturn a.status + ':' + a.content + '|' + b.status + ':' + b.summary;")
	if !strings.Contains(got, "ok:1. Owned search hit") || strings.Contains(got, "not allowed") || searches.Load() != 2 {
		t.Errorf("scripter's script = %s (searches %d), want web_search run and decide_systemone not refused by the owner's allow", got, searches.Load())
	}
	searchScript := "const a = await tools.web_search({query: 'go'});\nreturn a.status + ':' + a.summary;"
	// The toolset's script bridge is narrowed only by the run's own tools: a run without them reaches nothing.
	unnarrowed := scripterRun
	unnarrowed.Execution.RunTools = nil
	if got := script(unnarrowed, searchScript); !strings.Contains(got, "tool web_search not allowed") || searches.Load() != 2 {
		t.Errorf("a script of a run without RunTools = %s (searches %d), want web_search refused", got, searches.Load())
	}
	// A run above the child that denies load_tool takes web_search for the call: no direct call, no
	// loader, no script. One that denies web_search keeps the loader, which cannot run it.
	run := launchUnder(t, catalog, launcher, "scripter", []string{sessionfs.LoadToolName})
	if run.Tools.Has(sessionfs.LoadToolName) || run.Tools.Has("web_search") || !run.Tools.Has("tool_smith") {
		t.Errorf("scripter's catalog under an inherited deny of load_tool = %v, want tool_smith and decide_systemone", toolNames(run.Tools))
	}
	if out := executeNamedCall(t, run.Tools, "web_search", `{"query":"go"}`); !strings.Contains(out, "unknown_tool") {
		t.Errorf("a direct call of web_search under an inherited deny of load_tool = %s, want unknown_tool", out)
	}
	if got := script(run, searchScript); !strings.Contains(got, "tool web_search not allowed") {
		t.Errorf("a script under an inherited deny of load_tool reached web_search: %s", got)
	}
	run = launchUnder(t, catalog, launcher, "scripter", []string{"web_search"})
	if !run.Tools.Has(sessionfs.LoadToolName) || run.Tools.Has("web_search") {
		t.Errorf("scripter's catalog under an inherited deny of web_search = %v, want load_tool without web_search", toolNames(run.Tools))
	}
	if out := executeThroughLoadTool(t, run.Tools, "web_search", `{"query":"go"}`); strings.Contains(out, "Owned search hit") {
		t.Errorf("load_tool ran web_search under an inherited deny of it: %s", out)
	}
	if got := script(run, searchScript); !strings.Contains(got, "tool web_search not allowed") {
		t.Errorf("a script under an inherited deny of web_search reached it: %s", got)
	}

	for _, name := range []string{"hidden", "denied"} {
		run := child(name)
		narrowed := run.Tools
		if narrowed.Has(sessionfs.LoadToolName) || narrowed.Has("web_search") {
			t.Errorf("%s's catalog = %v, want no load_tool and no web_search", name, toolNames(narrowed))
		}
		if got := script(run, "const a = await tools.web_search({query: 'go'});\nreturn a.status + ':' + a.summary;"); !strings.Contains(got, "tool web_search not allowed") {
			t.Errorf("%s's script reached web_search: %s", name, got)
		}
	}
	if searches.Load() != 2 {
		t.Errorf("the search server saw %d requests, want 2", searches.Load())
	}
}
