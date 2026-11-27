package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// lazyFixture is a session whose load_tool names a payload toolset (lazyPayloadID) that declares the
// given lazy tools, scripted to make the given calls in order. Its profile allows skill, load_tool and the
// MCP "lookup" tool of the in-process server; whatever lazy does not declare stays eager.
func lazyFixture(t *testing.T, lazy lazyDecl, steps []subagentStep) (subagentFixture, *atomic.Int32) {
	t.Helper()
	return lazyFixtureWithProfile(t, map[string]any{"allow": []string{"skill", "load_tool", "mcp:fixture:lookup"}}, lazy, nil, steps)
}

// lazyFixtureWithMax is lazyFixture with tools.native.load_tool.lazy_load_max set, for the batch limit.
func lazyFixtureWithMax(t *testing.T, lazy lazyDecl, max int, steps []subagentStep) (subagentFixture, *atomic.Int32) {
	t.Helper()
	return lazyFixtureWithProfile(t, map[string]any{"allow": []string{"skill", "load_tool", "mcp:fixture:lookup"}, "lazy_load_max": max}, lazy, nil, steps)
}

// lazyFixtureWithProfile is lazyFixture with the profile's tools block (allow, deny, the load_tool tuning) and
// more tools on the MCP server, each answering like lookup, given by the caller. The extension web_search
// tool is enabled too, answering from a local server (f.searchCalls counts its requests), so a test can make an
// extension tool lazy.
func lazyFixtureWithProfile(t *testing.T, profileTools map[string]any, lazy lazyDecl, extra []string, steps []subagentStep) (subagentFixture, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "__session": profileSession(profileTools), "__load_tool": true, "__web_search": &atomic.Int32{}, "__lazy_payload": lazy}, false, nil, &mcpFixture{calls: calls, extra: extra})
	f.provider.parentSteps = steps
	return f, calls
}

// parentRequests returns the requests the parent model received, in order.
func parentRequests(f subagentFixture) []providerRequest {
	return f.provider.forModel("parent-model")
}

// lastRequestText is the text of the parent's last request, which holds the whole history.
func lastRequestText(t *testing.T, requests []providerRequest) string {
	t.Helper()
	if len(requests) == 0 {
		t.Fatal("the parent made no request")
	}
	return requests[len(requests)-1].Text
}

// lazyFile is the path lazy_tools.json had in the profile's own state folder. Nothing writes it now.
func (f subagentFixture) lazyFile() string {
	return filepath.Join(f.stateDir, "lazy_tools.json")
}

// requireNoLazyFileAt fails when path exists: a lazy set keeps no state file.
func requireNoLazyFileAt(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s exists or could not be checked (%v): a lazy set keeps no state file", path, err)
	}
}

// runStep is the scripted call load_tool run target with arguments (a JSON object).
func runStep(target, arguments string) subagentStep {
	return subagentStep{"load_tool", `{"run":"` + target + `","arguments":` + arguments + `}`}
}

// describeStep is the scripted call load_tool names.
func describeStep(names ...string) subagentStep {
	encoded, _ := json.Marshal(names)
	return subagentStep{"load_tool", `{"names":` + string(encoded) + `}`}
}

// requireStableTools fails unless every request carried the same tools array byte for byte, and
// none of them names a tool in absent: the array a provider caches does not change with the use of
// load_tool.
func requireStableTools(t *testing.T, requests []providerRequest, absent ...string) {
	t.Helper()
	if len(requests) < 2 {
		t.Fatalf("%d requests, want at least 2 to compare their tools arrays", len(requests))
	}
	first := requests[0].RawTools
	if len(first) == 0 {
		t.Fatal("the first request carried no tools")
	}
	for index, request := range requests {
		if !slices.Equal(request.RawTools, first) {
			t.Fatalf("the tools array of request %d differs from the first:\n%v\n%v", index, request.RawTools, first)
		}
		for _, name := range absent {
			if slices.Contains(request.Tools, name) {
				t.Fatalf("request %d lists the lazy tool %s: %v", index, name, request.Tools)
			}
		}
	}
}

// A lazy set keeps no file: the session's state folder has no lazy_tools.json.
func requireNoLazyFile(t *testing.T, f subagentFixture) {
	t.Helper()
	requireNoLazyFileAt(t, f.lazyFile())
}

func requireCompleted(t *testing.T, f subagentFixture) {
	t.Helper()
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
}

func TestLazyExtensionToolIsRefusedWhenCalledAndRunsThroughLoadToolRun(t *testing.T) {
	steps := []subagentStep{
		{"web_search", searchCall},
		runStep("web_search", searchCall),
	}
	f, _ := lazyFixture(t, lazyWebSearch, steps)
	requireCompleted(t, f)
	// The last request holds the whole history: the refused direct call and the run.
	history := lastRequestText(t, parentRequests(f))
	refused := strings.Index(history, `"call_id":"call-step-1"`)
	ran := strings.Index(history, `"call_id":"call-step-2"`)
	if refused < 0 || ran < 0 {
		t.Fatalf("the history lacks one of the two calls:\n%s", history)
	}
	if !strings.Contains(history[refused:ran], "lazy_tool_not_loaded") || !strings.Contains(history[refused:ran], `\"fix\":{\"use\":\"load_tool\"}`) {
		t.Errorf("the direct call was not refused with the pointer to load_tool run:\n%s", history)
	}
	if strings.Contains(history[ran:], "lazy_tool_not_loaded") || !strings.Contains(history[ran:], "Lazy search hit") {
		t.Errorf("the run did not run the tool:\n%s", history)
	}
	requireStableTools(t, parentRequests(f), "web_search")
	requireNoLazyFile(t, f)
}

// A state folder that still holds the lazy_tools.json of an older version is not an error: the file
// is never read (the tool it names as loaded is still lazy, and refused when called directly), and
// never written.
func TestAnOldLazyStateFileIsIgnoredAndLeftAlone(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		{name, `{"word":"answer"}`},
		runStep("mcp:fixture:lookup", `{"word":"answer"}`),
	}
	f, calls := lazyFixture(t, lazyServer, steps)
	old := []byte(`{"fingerprint":"0000","loaded":["mcp:fixture:lookup"]}`)
	if err := os.MkdirAll(filepath.Dir(f.lazyFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.lazyFile(), old, 0o600); err != nil {
		t.Fatal(err)
	}
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, "lazy_tool_not_loaded") || calls.Load() != 1 {
		t.Errorf("the old file's loaded tool was not kept lazy (MCP calls %d, want 1 through the run):\n%s", calls.Load(), history)
	}
	requireStableTools(t, parentRequests(f), name)
	if got, err := os.ReadFile(f.lazyFile()); err != nil || !bytes.Equal(got, old) {
		t.Errorf("the old lazy_tools.json changed (%v): %s", err, got)
	}
}

func TestLazyMCPToolIsRefusedWhenCalledAndRunsThroughLoadToolRun(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		{name, `{"word":"answer"}`},
		runStep("mcp:fixture:lookup", `{"word":"answer"}`),
		runStep(name, `{"word":"answer"}`),
	}
	f, calls := lazyFixture(t, lazyServer, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, "lazy_tool_not_loaded") {
		t.Errorf("the direct MCP call was not refused:\n%s", history)
	}
	if calls.Load() != 2 || strings.Count(history, "MCP says answer is 99") != 2 {
		t.Errorf("the MCP server saw %d calls (want 2: a run by ID and a run by name); the history:\n%s", calls.Load(), history)
	}
	requireStableTools(t, parentRequests(f), name)
}

func TestLazyMCPToolIsNeverListedAndItsRealSchemaIsDescribedOnRequest(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		describeStep(name),
		runStep(name, `{"word":"answer"}`),
	}
	f, _ := lazyFixture(t, lazyServer, steps)
	requireCompleted(t, f)
	parent := parentRequests(f)
	if len(parent) < 3 {
		t.Fatalf("parent made %d requests, want at least 3", len(parent))
	}
	if !slices.Contains(parent[0].Tools, "load_tool") {
		t.Fatalf("tools = %v, want load_tool", parent[0].Tools)
	}
	requireStableTools(t, parent, name)
	// The describe result carries what the array no longer does: the real description and the server's inputSchema.
	history := lastRequestText(t, parent)
	describe := history[strings.Index(history, `"call_id":"call-step-1"`):strings.Index(history, `"call_id":"call-step-2"`)]
	for _, want := range []string{"name: " + name, "id: mcp:fixture:lookup", "description: looks a word up", "inputSchema: ", "required", "additionalProperties"} {
		if !strings.Contains(describe, want) {
			t.Errorf("the describe result lacks %q:\n%s", want, describe)
		}
	}
	requireNoLazyFile(t, f)
}

// The tools array is the same bytes in every request of a run that lists, describes and runs a lazy tool:
// nothing load_tool does adds to it, so a provider's prompt cache over the tools is not rewritten.
func TestToolsArrayIsByteIdenticalAcrossListDescribeAndRun(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		{"load_tool", `{}`},
		describeStep("mcp:fixture:lookup"),
		runStep("mcp:fixture:lookup", `{"word":"answer"}`),
		{"load_tool", `{}`},
	}
	f, calls := lazyFixture(t, lazyServer, steps)
	requireCompleted(t, f)
	parent := parentRequests(f)
	if len(parent) != 5 {
		t.Fatalf("parent made %d requests, want 5: one per scripted call and the answer", len(parent))
	}
	requireStableTools(t, parent, name)
	if calls.Load() != 1 || !strings.Contains(lastRequestText(t, parent), "MCP says answer is 99") {
		t.Errorf("the run did not reach the MCP server (%d calls)", calls.Load())
	}
}

// Decider ruling (a): the loaded check runs before the real schema. An unloaded lazy native call
// with arguments the real schema rejects is answered lazy_tool_not_loaded, not validation_failed, and
// its pre_tool hook still fires once.
func TestUnloadedLazyCallWithBadArgsIsRefusedBeforeValidation(t *testing.T) {
	steps := []subagentStep{{"web_search", `{"query":5}`}}
	f, marker := lazyHookFixture(t, lazyWebSearch, steps, "web_search")
	f.run(t)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, "lazy_tool_not_loaded") {
		t.Errorf("an unloaded call with bad args was not refused:\n%s", history)
	}
	if strings.Contains(history, "validation_failed") {
		t.Errorf("an unloaded call with bad args was validated against the real schema:\n%s", history)
	}
	if got := fires(t, marker); got != 1 {
		t.Fatalf("pre_tool fired %d times for one refused call with bad args, want 1", got)
	}
}

// Decider ruling (b): with tools.native.load_tool enabled, load_tool is always listed in the tools
// array, even when no lazy tool is bound. With nothing bound, it reports "No lazy tools.".
func TestLoadToolIsListedWhenNoLazyToolIsBound(t *testing.T) {
	calls := &atomic.Int32{}
	profileTools := map[string]any{"allow": []string{"skill", "load_tool"}}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "__session": profileSession(profileTools), "__load_tool": true}, false, nil, &mcpFixture{calls: calls})
	f.provider.parentSteps = []subagentStep{{"load_tool", `{}`}}
	f.run(t)
	parent := parentRequests(f)
	if len(parent) == 0 {
		t.Fatal("the parent made no request")
	}
	if !slices.Contains(parent[0].Tools, "load_tool") {
		t.Errorf("load_tool was not listed with no lazy tool bound: tools = %v", parent[0].Tools)
	}
	if history := lastRequestText(t, parent); !strings.Contains(history, `"call_id":"call-step-1","output":"{}\n"`) {
		t.Errorf("load_tool did not report an empty result:\n%s", history)
	}
}

func TestLazyToolsArrayIsTheSameAfterARestart(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		runStep("mcp:fixture:lookup", `{"word":"answer"}`),
		{"skill", notesCall},
	}
	f, _ := lazyFixture(t, lazyServer, steps)
	requireCompleted(t, f)
	parent := parentRequests(f)
	requireStableTools(t, parent, name)
	before := parent[len(parent)-1].RawTools
	if slices.Index(parent[0].Tools, "skill") < 0 {
		t.Fatalf("tools before restart = %v, want skill", parent[0].Tools)
	}
	f.provider.mu.Lock()
	f.provider.parentSteps = []subagentStep{{"skill", notesCall}}
	f.provider.requests = nil
	f.provider.mu.Unlock()
	f.apiURL = f.restart(t, nil)
	f.run(t)
	after := parentRequests(f)
	if len(after) == 0 {
		t.Fatal("no request after restart")
	}
	if got := after[0].RawTools; !slices.Equal(got, before) {
		t.Errorf("tools after restart = %v, want the same bytes %v", got, before)
	}
}

func TestLazyToolRunsThroughLoadToolAfterARestart(t *testing.T) {
	steps := []subagentStep{runStep("web_search", searchCall)}
	f, _ := lazyFixture(t, lazyWebSearch, steps)
	requireCompleted(t, f)
	f.provider.mu.Lock()
	// The history persists, so the call after the restart is the second scripted step.
	f.provider.parentSteps = []subagentStep{runStep("web_search", searchCall), {"web_search", searchCall}, runStep("web_search", searchCall)}
	f.provider.requests = nil
	f.provider.mu.Unlock()
	f.apiURL = f.restart(t, nil)
	f.run(t)
	history := lastRequestText(t, parentRequests(f))
	after := strings.LastIndex(history, `"call_id":"call-step-3"`)
	if after < 0 {
		t.Fatalf("the run after restart was not made:\n%s", history)
	}
	if strings.Contains(history[after:], "lazy_tool_not_loaded") || !strings.Contains(history[after:], "Lazy search hit") {
		t.Errorf("the run was refused or did not run after restart:\n%s", history[after:])
	}
	if !strings.Contains(history, "lazy_tool_not_loaded") {
		t.Errorf("the direct call after restart was not refused:\n%s", history)
	}
}

// searchCall is a valid call of the extension web_search tool.
const searchCall = `{"query":"go"}`

// lazyHookFixture is lazyFixture plus a pre_tool hook on match that appends one line to a
// marker file for every fire, so a test can count the fires of each call.
func lazyHookFixture(t *testing.T, lazy lazyDecl, steps []subagentStep, match string) (subagentFixture, string) {
	t.Helper()
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	marker := filepath.Join(t.TempDir(), "fires.txt")
	profileTools := map[string]any{"allow": []string{"skill", "load_tool", "mcp:fixture:lookup"}}
	session := map[string]any{
		"hooks": map[string]any{"enabled": true, "pre_tool": []any{
			map[string]any{"name": "log", "match": match, "argv": []string{shell, "-c", "echo fired >> " + marker}},
		}},
	}
	for key, value := range profileSession(profileTools) {
		session[key] = value
	}
	calls := &atomic.Int32{}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "__session": session, "__load_tool": true, "__web_search": &atomic.Int32{}, "__lazy_payload": lazy}, false, nil, &mcpFixture{calls: calls})
	f.provider.parentSteps = steps
	return f, marker
}

// fires counts the lines a hook wrote to its marker file (0 when it never ran).
func fires(t *testing.T, marker string) int {
	t.Helper()
	data, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "fired")
}

// A refused lazy native call still fires its pre_tool hook, once per call, and then returns
// lazy_tool_not_loaded. The hook is an ordinary tool-event hook, so refusal is visible to it.
func TestRefusedLazyExtensionCallFiresItsHookOnce(t *testing.T) {
	steps := []subagentStep{{"web_search", searchCall}}
	f, marker := lazyHookFixture(t, lazyWebSearch, steps, "web_search")
	f.run(t)
	if got := fires(t, marker); got != 1 {
		t.Fatalf("pre_tool fired %d times for one refused read, want 1", got)
	}
	if !strings.Contains(lastRequestText(t, parentRequests(f)), "lazy_tool_not_loaded") {
		t.Error("the call was not refused")
	}
}

func TestLazyExtensionRunFiresTheTargetsHookOnce(t *testing.T) {
	steps := []subagentStep{runStep("web_search", searchCall)}
	f, marker := lazyHookFixture(t, lazyWebSearch, steps, "web_search")
	f.run(t)
	if got := fires(t, marker); got != 1 {
		t.Fatalf("pre_tool fired %d times for one run of the lazy web_search, want 1", got)
	}
	if !strings.Contains(lastRequestText(t, parentRequests(f)), "Lazy search hit") {
		t.Error("the run did not run the tool")
	}
}

// With a hook on every tool, a list fires load_tool's own hook once, and a run fires the target's once and
// not load_tool's: two calls, two firings.
func TestLoadToolHooksFireForAListAndTheTargetOnlyForARun(t *testing.T) {
	steps := []subagentStep{{"load_tool", `{}`}, runStep("web_search", searchCall)}
	f, marker := lazyHookFixture(t, lazyWebSearch, steps, "*")
	f.run(t)
	if got := fires(t, marker); got != 2 {
		t.Fatalf("pre_tool fired %d times for a list and a run, want 2", got)
	}
}

// A lazy MCP tool, refused before load, fires its hook once and is refused.
func TestRefusedLazyMCPCallFiresItsHookOnce(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{{name, `{"word":"answer"}`}}
	f, marker := lazyHookFixture(t, lazyServer, steps, "mcp:fixture:lookup")
	f.run(t)
	if got := fires(t, marker); got != 1 {
		t.Fatalf("pre_tool fired %d times for one refused MCP call, want 1", got)
	}
}

// A profile whose tools.native.load_tool.toolset makes tools lazy and whose deny hides load_tool could never load a lazy tool, and the profile
// would run with the lazy tools unreachable. The profile is refused, and the error names load_tool. An
// allow that leaves load_tool out does not hide it: the lazy tools of its toolsets show load_tool.
// The single derived entry here is a server wildcard covering two registered MCP tools, so the refusal
// must not count entries as tools (it states no number of tools).
func TestLazyProfileWhoseDenyHidesLoadToolIsAConfigError(t *testing.T) {
	registered := []tools.Definition{
		{ID: "native.skill", Source: "native", Name: "skill"},
		{ID: "native.load_tool", Source: "native", Name: "load_tool"},
		{ID: "mcp:fixture:lookup", Source: "mcp", Name: "mcp__fixture__lookup"},
		{ID: "mcp:fixture:extra01", Source: "mcp", Name: "mcp__fixture__extra01"},
	}
	config := sessionfs.SessionConfig{SettingPath: "s.json", Profile: "dev"}
	lazy := []string{"mcp:fixture:*"}
	for name, settings := range map[string]sessionfs.ProfileToolSettings{
		"deny names it":           {Restricted: true, Deny: []string{"load_tool"}},
		"deny names it, allow it": {Restricted: true, HasAllow: true, Allow: []string{"load_tool"}, Deny: []string{"load_tool"}},
	} {
		err := checkLazyLoadToolShown(config, settings, lazy, registered)
		if err == nil {
			t.Errorf("%s: no error, want the hidden-load_tool refusal", name)
			continue
		}
		for _, want := range []string{
			`paths.profiles.dev.tools hides "load_tool"`,
			"tools.native.load_tool.toolset lists toolsets that make tools lazy",
			`only "load_tool" can load them`,
			`remove "load_tool" from tools.deny`,
			"remove those toolsets from tools.native.load_tool.toolset",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: err = %v, want it to contain %q", name, err, want)
			}
		}
		for _, absent := range []string{"tool(s)", "1 tool", "load_tool.lazy"} {
			if strings.Contains(err.Error(), absent) {
				t.Errorf("%s: err = %v, must not contain %q (one entry is not one tool; no retired lazy key)", name, err, absent)
			}
		}
	}
	shown := sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"skill", "load_tool"}}
	if err := checkLazyLoadToolShown(config, shown, lazy, registered); err != nil {
		t.Errorf("allow that shows load_tool: %v", err)
	}
	none := sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"skill"}}
	if err := checkLazyLoadToolShown(config, none, nil, registered); err != nil {
		t.Errorf("no lazy tools: %v", err)
	}
	// A deny that names another tool, or a deny-only list, leaves load_tool shown, so the profile loads.
	for name, valid := range map[string]sessionfs.ProfileToolSettings{
		"deny names another tool": {Restricted: true, Deny: []string{"mcp:fixture:hidden"}},
		"allow with a wildcard":   {Restricted: true, HasAllow: true, Allow: []string{"skill", "mcp:fixture:*", "load_tool"}},
		"allow omits load_tool":   {Restricted: true, HasAllow: true, Allow: []string{"skill"}},
		"empty allow":             {Restricted: true, HasAllow: true, Allow: []string{}},
	} {
		if err := checkLazyLoadToolShown(config, valid, lazy, registered); err != nil {
			t.Errorf("%s: a valid profile was refused: %v", name, err)
		}
	}
}

// A native tool can never be lazy, so a lazy entry that names one names nothing the profile shows: every native
// tool is refused, and an extension tool and an MCP tool are accepted. The loader refuses such an entry earlier
// (sessionfs); this is the check on the registered definitions, run here on a configuration that carries no
// source for the entry: it is refused naming the entry and tools.native.load_tool.toolset, with no toolset ID
// and no panic (the config has no load_tool at all).
func TestLazyEntryNamingANativeToolIsAConfigError(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "s.json", Profile: "dev"}
	settings := sessionfs.ProfileToolSettings{Restricted: true}
	for _, name := range []string{"skill", "subagent", "load_tool", "profile_message", "exec"} {
		err := checkLazyEntriesVisible(config, settings, []string{name}, []tools.Definition{{ID: "native." + name, Source: "native", Name: name}})
		if err == nil || !strings.Contains(err.Error(), `tools.native.load_tool.toolset derives the lazy entry "`+name+`"`) || !strings.Contains(err.Error(), "a native tool never is") ||
			strings.Contains(err.Error(), "load_tool.lazy") || strings.Contains(err.Error(), "lists toolset") {
			t.Errorf("%s: err = %v, want the lazy-entry refusal naming it and the toolset key only", name, err)
		}
	}
	for entry, definition := range map[string]tools.Definition{
		"web_search":      {ID: "extension.web_search", Source: "extension", Name: "web_search"},
		"mcp:docs:search": {ID: "mcp:docs:search", Source: "mcp", Name: "mcp__docs__search"},
	} {
		if err := checkLazyEntriesVisible(config, settings, []string{entry}, []tools.Definition{definition}); err != nil {
			t.Errorf("%s: lazy entry refused: %v", entry, err)
		}
	}
}

// An invisible derived entry is refused naming the toolset recorded for it in ToolsetLazySources, whichever
// of the two entries (each with its own source) is hidden; an entry without a recorded source is refused
// without a toolset ID; a load_tool that has no sources map (nil), or no load_tool at all, is safe. The
// table calls the check directly on a synthetic registry with one MCP tool: it does not exercise two
// toolsets declaring the same entry (derivation, sessionfs) or partial visibility across several tools of
// one server.
func TestLazyEntryTheProfileHidesIsAConfigError(t *testing.T) {
	registered := []tools.Definition{
		{ID: "extension.web_search", Source: "extension", Name: "web_search"},
		{ID: "mcp:fixture:lookup", Source: "mcp", Name: "mcp__fixture__lookup"},
	}
	withSources := sessionfs.SessionConfig{SettingPath: "s.json", Profile: "dev", NativeLoadTool: &sessionfs.NativeLoadToolSettings{
		ToolsetLazy:        []string{"mcp:fixture:*", "web_search"},
		ToolsetLazySources: map[string]string{"mcp:fixture:*": "extra/fixture", "web_search": "extra/search"},
	}}
	noSources := sessionfs.SessionConfig{SettingPath: "s.json", Profile: "dev", NativeLoadTool: &sessionfs.NativeLoadToolSettings{ToolsetLazy: []string{"web_search"}}}
	noLoadTool := sessionfs.SessionConfig{SettingPath: "s.json", Profile: "dev"}
	for name, tc := range map[string]struct {
		config   sessionfs.SessionConfig
		settings sessionfs.ProfileToolSettings
		lazy     []string
		want     []string
		absent   []string
	}{
		"denied, declared by a toolset":      {withSources, sessionfs.ProfileToolSettings{Restricted: true, Deny: []string{"web_search"}}, []string{"mcp:fixture:*", "web_search"}, []string{`lists toolset "extra/search"`, `"web_search"`, "tools.native.load_tool.toolset"}, []string{"lazy[", "load_tool.lazy", "extra/fixture"}},
		"denied, allowed, first is visible":  {withSources, sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"web_search"}, Deny: []string{"web_search"}}, []string{"mcp:fixture:*", "web_search"}, []string{`lists toolset "extra/search"`}, []string{"load_tool.lazy"}},
		"the server's only tool is denied":   {withSources, sessionfs.ProfileToolSettings{Restricted: true, Deny: []string{"mcp:fixture:lookup"}}, []string{"mcp:fixture:*", "web_search"}, []string{`lists toolset "extra/fixture"`, `"mcp:fixture:*"`}, []string{"extra/search"}},
		"denied, no source recorded":         {noSources, sessionfs.ProfileToolSettings{Restricted: true, Deny: []string{"web_search"}}, []string{"web_search"}, []string{`tools.native.load_tool.toolset derives the lazy entry "web_search"`}, []string{"lists toolset", "lazy[", "load_tool.lazy"}},
		"denied, no load_tool":               {noLoadTool, sessionfs.ProfileToolSettings{Restricted: true, Deny: []string{"web_search"}}, []string{"web_search"}, []string{`tools.native.load_tool.toolset derives the lazy entry "web_search"`}, []string{"lists toolset", "lazy[", "load_tool.lazy"}},
		"outside allow":                      {withSources, sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:fixture:lookup"}}, []string{"web_search"}, nil, nil},
		"empty allow":                        {withSources, sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{}}, []string{"web_search"}, nil, nil},
		"visible":                            {withSources, sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"web_search"}}, []string{"web_search"}, nil, nil},
		"no allow, shown":                    {withSources, sessionfs.ProfileToolSettings{Restricted: true}, []string{"mcp:fixture:lookup"}, nil, nil},
		"allow names one tool of the server": {withSources, sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:fixture:lookup"}}, []string{"mcp:fixture:*"}, nil, nil},
	} {
		err := checkLazyEntriesVisible(tc.config, tc.settings, tc.lazy, registered)
		if tc.want == nil {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: no error, want one containing %q", name, tc.want)
			continue
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: err = %v, want it to contain %q", name, err, want)
			}
		}
		for _, absent := range tc.absent {
			if strings.Contains(err.Error(), absent) {
				t.Errorf("%s: err = %v, must not contain %q", name, err, absent)
			}
		}
	}
}

// A child of a profile whose load_tool toolset declares a lazy MCP server gates its lazy MCP tools with the owning profile's set: its
// call before a load is refused as lazy_tool_not_loaded, and the MCP server never runs.
func TestChildOfAParentWithLazyToolsGatesTheLazyMCPTool(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	calls := &atomic.Int32{}
	profileTools := map[string]any{"allow": []string{"subagent", "skill", "load_tool", "mcp:fixture:lookup"}}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "tools": []string{"skill", "mcp:fixture:lookup"}, "__session": profileSession(profileTools), "__load_tool": true, "__lazy_payload": lazyServer}, false, nil, &mcpFixture{calls: calls})
	f.provider.childFirstCall = [2]string{name, `{}`}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	child := f.provider.forModel("child-model")
	if len(child) < 2 {
		t.Fatalf("child made %d requests", len(child))
	}
	history := child[len(child)-1].Text
	if !strings.Contains(history, "lazy_tool_not_loaded") {
		t.Errorf("the child's call to the unloaded lazy tool was not refused:\n%s", history)
	}
	if calls.Load() != 0 {
		t.Errorf("the MCP server ran for an unloaded lazy tool (%d calls)", calls.Load())
	}
}

// A child of a profile with no lazy toolset gets the full, ungated definition: no lazy_tool_not_loaded,
// and the real schema. The child's call with no "word" is rejected by the real schema as
// validation_failed; a gate that did not check the real schema would have accepted it.
func TestChildOfAParentWithoutLazyToolsGetsTheFullMCPTool(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	calls := &atomic.Int32{}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "tools": []string{"skill", "mcp:fixture:lookup"}}, false, nil, &mcpFixture{calls: calls})
	f.provider.childFirstCall = [2]string{name, `{}`}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	child := f.provider.forModel("child-model")
	if len(child) < 2 {
		t.Fatalf("child made %d requests", len(child))
	}
	history := child[len(child)-1].Text
	if strings.Contains(history, "lazy_tool_not_loaded") {
		t.Errorf("the child was refused as a lazy tool:\n%s", history)
	}
	if !strings.Contains(history, "validation_failed") {
		t.Errorf("the child's call was not checked against the real schema:\n%s", history)
	}
	if calls.Load() != 0 {
		t.Errorf("the MCP server ran a call that the real schema should have refused (%d)", calls.Load())
	}
}

// A child whose toolset lists the MCP server the owner has as a lazy session server keeps the toolset's
// copy: the owner's load_tool toolset makes it lazy and gates it, and the toolset's own hooks wrap the gate, so the refused
// direct call and the load_tool run each fire the toolset's pre_tool and post_tool once, and the
// owner's hooks never. The two copies share the server file but not the connection or the hooks; the
// markers tell which copy ran. Before the fix, GateFor swapped in the owner's copy and the toolset's
// hooks were lost (the owner's fired instead).
func TestToolsetChildOfALazyOwnerServerKeepsItsOwnCopyAndHooks(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	for _, tc := range []struct {
		name      string
		call      [2]string
		wantCalls int32
		wantText  string
	}{
		{"a direct call is refused", [2]string{name, `{"word":"answer"}`}, 0, "lazy_tool_not_loaded"},
		{"a load_tool run executes the toolset's copy", [2]string{"load_tool", `{"run":"mcp:fixture:lookup","arguments":{"word":"answer"}}`}, 1, "MCP says answer is 99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ownerMarker, toolsetMarker := filepath.Join(dir, "owner"), filepath.Join(dir, "toolset")
			hooks := func(marker string) map[string]any {
				return map[string]any{"enabled": true,
					"pre_tool":  []any{map[string]any{"name": "pre", "match": "mcp:fixture:lookup", "argv": []string{"sh", "-c", "echo pre >> " + marker}}},
					"post_tool": []any{map[string]any{"name": "post", "match": "mcp:fixture:lookup", "argv": []string{"sh", "-c", "echo post >> " + marker}}},
				}
			}
			calls := &atomic.Int32{}
			profileTools := map[string]any{"allow": []string{"subagent", "skill", "load_tool", "mcp:fixture:lookup"}}
			// The hooks of the session's toolset are the owner's; the agent's toolset has its own.
			f := buildSubagentFixtureWithMCP(t, map[string]any{
				"model": "child.json", "toolset": "extra/lookup", "tools": []string{"load_tool", "mcp:fixture:lookup"},
				"__session": profileSession(profileTools), "__session_toolset": map[string]any{"hooks": hooks(ownerMarker)}, "__load_tool": true, "__lazy_payload": lazyServer,
				"__toolsets": map[string]any{"extra/lookup": map[string]any{
					"native": map[string]any{"load_tool": map[string]any{}},
					"mcp":    map[string]any{"m/fixture": map[string]any{"deny_tools": []string{}}},
					"hooks":  hooks(toolsetMarker),
				}},
			}, false, nil, &mcpFixture{calls: calls})
			f.provider.childFirstCall = tc.call
			if body := f.run(t); !strings.Contains(body, "event: completed") {
				t.Fatalf("run did not complete:\n%s", body)
			}
			child := f.provider.forModel("child-model")
			if len(child) < 2 {
				t.Fatalf("child made %d requests", len(child))
			}
			if history := child[len(child)-1].Text; !strings.Contains(history, tc.wantText) {
				t.Errorf("the child's history lacks %q:\n%s", tc.wantText, history)
			}
			if calls.Load() != tc.wantCalls {
				t.Errorf("the MCP server ran %d times, want %d", calls.Load(), tc.wantCalls)
			}
			if data, _ := os.ReadFile(toolsetMarker); string(data) != "pre\npost\n" {
				t.Errorf("the toolset's hook events = %q, want one pre_tool then one post_tool", data)
			}
			if data, err := os.ReadFile(ownerMarker); err == nil {
				t.Errorf("the owner's hooks fired for the toolset's tool: %q", data)
			}
		})
	}
}

// The lazy entries need no catalog layout: the lazy set keeps nothing in a state folder, so a session without one
// opens a set like any other.
func TestOpenLazySetNeedsNoStateFolder(t *testing.T) {
	config := sessionfs.SessionConfig{SettingPath: "s.json", Profile: "dev", StateDir: "", ProfileTools: sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:fixture:lookup"}}, NativeLoadTool: &sessionfs.NativeLoadToolSettings{ToolsetLazy: []string{"mcp:fixture:*"}, SummaryBytes: 256}}
	if set := openLazySet(config); set == nil {
		t.Fatal("openLazySet with no state folder = nil, want a set")
	}
}

// A profile without lazy entries opens no set at all, so its tools array is what it was.
func TestOpenLazySetIsNilWithoutLazyEntries(t *testing.T) {
	if set := openLazySet(sessionfs.SessionConfig{StateDir: t.TempDir()}); set != nil {
		t.Fatalf("openLazySet with no lazy entries = %v; want nil", set)
	}
}

func TestLazyBatchDescribesSeveralToolsInOneCall(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		describeStep("web_search", name),
		runStep("web_search", searchCall),
		runStep(name, `{"word":"answer"}`),
	}
	f, calls := lazyFixture(t, lazyBoth, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, "name: web_search") || !strings.Contains(history, "name: "+name) {
		t.Errorf("the batch did not describe both tools:\n%s", history)
	}
	if !strings.Contains(history, "Lazy search hit") || calls.Load() != 1 {
		t.Errorf("the described tools did not run (MCP calls %d):\n%s", calls.Load(), history)
	}
	requireStableTools(t, parentRequests(f), "web_search", name)
	requireNoLazyFile(t, f)
}

func TestLazyBatchWithAnUnknownNameDescribesTheRest(t *testing.T) {
	steps := []subagentStep{describeStep("bogus", "web_search")}
	f, _ := lazyFixture(t, lazyWebSearch, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, "bogus: not a lazy tool of this profile") {
		t.Errorf("the unknown name has no section:\n%s", history)
	}
	if !strings.Contains(history, "name: web_search") {
		t.Errorf("the valid name was not described:\n%s", history)
	}
}

func TestLazyBatchOverTheLimitDescribesNothing(t *testing.T) {
	steps := []subagentStep{
		describeStep("mcp:fixture:*", "web_search"),
		{"web_search", searchCall},
	}
	f, _ := lazyFixtureWithMax(t, lazyBoth, 1, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, `{\"error\":\"batch_too_large\",\"msg\":\"matched 2, limit 1\"}`) {
		t.Errorf("the batch was not refused by the limit:\n%s", history)
	}
	if strings.Contains(history, "name: web_search") {
		t.Errorf("a refused batch described a tool:\n%s", history)
	}
	if !strings.Contains(history, "lazy_tool_not_loaded") {
		t.Errorf("a direct call after a refused batch was not refused:\n%s", history)
	}
	requireNoLazyFile(t, f)
}

func TestLazyPatternDescribesEveryLazyToolOfTheServer(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		describeStep("mcp:fixture:*"),
		runStep(name, `{"word":"answer"}`),
	}
	f, calls := lazyFixture(t, lazyServer, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, "name: "+name) || calls.Load() != 1 {
		t.Errorf("the pattern did not describe the server's tool, or the run failed (MCP calls %d):\n%s", calls.Load(), history)
	}
	requireNoLazyFile(t, f)
}

func TestLazyPatternWithNoMatchDescribesTheRest(t *testing.T) {
	steps := []subagentStep{describeStep("mcp:nothere:*", "web_search")}
	f, _ := lazyFixture(t, lazyWebSearch, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if !strings.Contains(history, "no lazy tool matches mcp:nothere:*") {
		t.Errorf("the no-match pattern has no line:\n%s", history)
	}
	if !strings.Contains(history, "name: web_search") {
		t.Errorf("the other pattern was not described:\n%s", history)
	}
}

func TestLazyStarDescribesOnlyTheLazyToolsTheProfileListed(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		describeStep("*"),
		{name, `{"word":"answer"}`},
		runStep("mcp:fixture:lookup", `{"word":"answer"}`),
	}
	f, calls := lazyFixture(t, lazyWebSearch, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	describe := history[strings.Index(history, `"call_id":"call-step-1"`):strings.Index(history, `"call_id":"call-step-2"`)]
	if !strings.Contains(describe, "name: web_search") || strings.Contains(describe, name) {
		t.Errorf("* did not describe read alone:\n%s", describe)
	}
	direct := history[strings.Index(history, `"call_id":"call-step-2"`):strings.Index(history, `"call_id":"call-step-3"`)]
	if strings.Contains(direct, "lazy_tool_not_loaded") || calls.Load() != 1 {
		t.Errorf("a tool the profile did not list as lazy was gated (MCP calls %d):\n%s", calls.Load(), direct)
	}
	if run := history[strings.Index(history, `"call_id":"call-step-3"`):]; !strings.Contains(run, "unknown_lazy_tool") {
		t.Errorf("a run of a tool that is not lazy was not refused:\n%s", run)
	}
}

func TestLazyOverlappingPatternsDescribeAToolOnce(t *testing.T) {
	steps := []subagentStep{describeStep("mcp:fixture:*", "mcp:fixture:lookup")}
	f, _ := lazyFixture(t, lazyServer, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	if strings.Count(history, "name: "+mcpToolNameFor("fixture", "lookup")) != 1 || !strings.Contains(history, "already described above") || strings.Count(history, "inputSchema:") != 1 {
		t.Errorf("the overlap was not described once:\n%s", history)
	}
}

func TestLazyPatternNeverDescribesOrRunsAToolTheProfileHides(t *testing.T) {
	hidden := mcpToolNameFor("fixture", "hidden")
	lookup := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		describeStep("mcp:fixture:*"),
		{hidden, `{"word":"answer"}`},
		runStep("mcp:fixture:hidden", `{"word":"answer"}`),
		runStep("mcp:fixture:lookup", `{"word":"answer"}`),
	}
	profileTools := map[string]any{"allow": []string{"load_tool", "mcp:fixture:*"}, "deny": []string{"mcp:fixture:hidden"}}
	f, calls := lazyFixtureWithProfile(t, profileTools, lazyServer, []string{"hidden"}, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	describe := history[strings.Index(history, `"call_id":"call-step-1"`):strings.Index(history, `"call_id":"call-step-2"`)]
	if strings.Contains(describe, hidden) || strings.Contains(describe, "mcp:fixture:hidden") {
		t.Errorf("the pattern output names the hidden tool:\n%s", describe)
	}
	if !strings.Contains(describe, lookup) {
		t.Errorf("the visible lazy tool is missing from the pattern output:\n%s", describe)
	}
	hiddenResult := history[strings.Index(history, `"call_id":"call-step-2"`):strings.Index(history, `"call_id":"call-step-3"`)]
	if !strings.Contains(hiddenResult, "unknown_tool") || strings.Contains(hiddenResult, "lazy_tool_not_loaded") {
		t.Errorf("the hidden tool's call was not refused as unknown:\n%s", hiddenResult)
	}
	hiddenRun := history[strings.Index(history, `"call_id":"call-step-3"`):strings.Index(history, `"call_id":"call-step-4"`)]
	if !strings.Contains(hiddenRun, "unknown_lazy_tool") {
		t.Errorf("the run of the hidden tool was not refused:\n%s", hiddenRun)
	}
	if calls.Load() != 1 {
		t.Errorf("MCP calls = %d, want 1: the visible lookup only", calls.Load())
	}
}

func TestLazyPatternOverTheLimitOnALargeServerDescribesNothing(t *testing.T) {
	extra := make([]string, 0, 17)
	for index := 1; index <= 17; index++ {
		extra = append(extra, fmt.Sprintf("t%02d", index))
	}
	narrow := mcpToolNameFor("fixture", "t01")
	steps := []subagentStep{
		describeStep("mcp:fixture:*"),
		describeStep("mcp:fixture:t01"),
		runStep("mcp:fixture:t01", `{"word":"answer"}`),
	}
	profileTools := map[string]any{"allow": []string{"load_tool", "mcp:fixture:*"}}
	f, calls := lazyFixtureWithProfile(t, profileTools, lazyServer, extra, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	refused := history[strings.Index(history, `"call_id":"call-step-1"`):strings.Index(history, `"call_id":"call-step-2"`)]
	if !strings.Contains(refused, `{\"error\":\"batch_too_large\",\"msg\":\"matched 18, limit 16\"}`) {
		t.Errorf("the wildcard was not refused by the limit:\n%s", refused)
	}
	described := history[strings.Index(history, `"call_id":"call-step-2"`):strings.Index(history, `"call_id":"call-step-3"`)]
	if !strings.Contains(described, "name: "+narrow) {
		t.Errorf("the narrow selection was not described:\n%s", described)
	}
	if calls.Load() != 1 {
		t.Errorf("MCP calls = %d, want 1 for the narrow tool", calls.Load())
	}
	requireNoLazyFile(t, f)
}

// A child has the owner's load_tool, over the owner's lazy set: it can describe the lazy tools, but it
// writes nothing to the parent's state file and reaches no MCP server by describing.
func TestChildLoadToolDescribesTheOwnersLazyToolsAndWritesNothing(t *testing.T) {
	calls := &atomic.Int32{}
	profileTools := map[string]any{"allow": []string{"subagent", "skill", "load_tool", "mcp:fixture:lookup"}}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "__session": profileSession(profileTools), "__load_tool": true, "__lazy_payload": lazyServer}, false, nil, &mcpFixture{calls: calls})
	f.provider.childFirstCall = [2]string{"load_tool", `{"names":["mcp:fixture:*"]}`}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	child := f.provider.forModel("child-model")
	if len(child) < 2 {
		t.Fatalf("child made %d requests", len(child))
	}
	history := child[len(child)-1].Text
	if strings.Contains(history, "unknown_tool") || !strings.Contains(history, "mcp:fixture:lookup") {
		t.Errorf("the child's load_tool call did not describe the owner's lazy tool:\n%s", history)
	}
	// The parent's set is opened when its run is prepared, so the file exists with an empty loaded
	// list; the child's refused call must not have added to it.
	requireNoLazyFile(t, f)
	if calls.Load() != 0 {
		t.Errorf("the child reached the MCP server by describing a lazy tool (%d calls)", calls.Load())
	}
}

// A child's MCP copy is gated with the owning profile's lazy set: a profile with a lazy subagent whose child
// lists a lazy MCP tool must refuse that child's direct call. The subagent tool itself is native, so it is eager and
// the parent calls it directly. Catalog assembly gates the copies once with the set (native.NewMCPCopies) before
// it binds them into the children (BindCopies), so no order of SetLazy and the binding builds an ungated child copy;
// a child copy built without the set would run, and this test would fail.
func TestLazyMCPProfileGivesTheChildItsLazySetBeforeBindingMCP(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	calls := &atomic.Int32{}
	profileTools := map[string]any{"allow": []string{"subagent", "skill", "load_tool", "mcp:fixture:lookup"}}
	f := buildSubagentFixtureWithMCP(t, map[string]any{"model": "child.json", "tools": []string{"skill", "mcp:fixture:lookup"}, "__session": profileSession(profileTools), "__load_tool": true, "__lazy_payload": lazyServer}, false, nil, &mcpFixture{calls: calls})
	f.provider.parentSteps = []subagentStep{{"subagent", `{"task":"look it up","agent":"explore"}`}}
	f.provider.childFirstCall = [2]string{name, `{}`}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	child := f.provider.forModel("child-model")
	if len(child) < 2 {
		t.Fatalf("child made %d requests", len(child))
	}
	if history := child[len(child)-1].Text; !strings.Contains(history, "lazy_tool_not_loaded") {
		t.Errorf("the child's call to the unloaded lazy MCP tool was not refused:\n%s", history)
	}
	if calls.Load() != 0 {
		t.Errorf("the MCP server ran for an unloaded lazy MCP tool (%d calls)", calls.Load())
	}
}
