package app

import (
	"strings"
	"testing"
)

// itemsStep is the scripted load_tool call with items: each is the JSON object of one {run, argument}.
func itemsStep(items ...string) subagentStep {
	return subagentStep{"load_tool", `{"items":[` + strings.Join(items, ",") + `]}`}
}

// filterStep is the scripted load_tool call with filter.
func filterStep(patterns ...string) subagentStep {
	return subagentStep{"load_tool", `{"filter":["` + strings.Join(patterns, `","`) + `"]}`}
}

// nameStep is the scripted load_tool call with name.
func nameStep(patterns ...string) subagentStep {
	return subagentStep{"load_tool", `{"name":["` + strings.Join(patterns, `","`) + `"]}`}
}

// callSegment is the part of the replayed history from the output of one scripted call to the next
// call: what the model was told by that call, not the call it sent and nothing later calls returned.
func callSegment(t *testing.T, history string, step int) string {
	t.Helper()
	start := strings.Index(history, `"type":"function_call_output","call_id":"call-step-`+string(rune('0'+step))+`"`)
	if start < 0 {
		t.Fatalf("the history has no call %d:\n%s", step, history)
	}
	end := strings.Index(history[start:], `"call_id":"call-step-`+string(rune('0'+step+1))+`"`)
	if end < 0 {
		return history[start:]
	}
	return history[start : start+end]
}

// A model finds a lazy tool with filter, reads its definition with name, then runs it in a separate
// call with items. filter only lists the tool, name describes it, neither runs anything, and the
// tools array is the same bytes in every request. The items call runs each item with its own
// input, in the order sent, though an item and the call both carry keys nobody reads; a second tool
// of another source runs in the same call.
func TestLazyFilterDiscoversAndItemsRunWithEachItemsOwnInput(t *testing.T) {
	name := mcpToolNameFor("fixture", "lookup")
	steps := []subagentStep{
		filterStep("*lookup*"),
		nameStep("fixture:look*"),
		{"load_tool", `{"items":[` +
			`{"run":"mcp:fixture:lookup","argument":{"word":"alpha"},"note":"ignored"},` +
			`{"run":"mcp:fixture:lookup","argument":{"word":"beta"}},` +
			`{"run":"web_search","argument":` + searchCall + `}],"bogus":1}`},
	}
	f, calls := lazyFixture(t, []string{"web_search", "mcp:fixture:lookup"}, steps)
	requireCompleted(t, f)
	parent := parentRequests(f)
	requireStableTools(t, parent, "web_search", name)
	history := lastRequestText(t, parent)
	listing := callSegment(t, history, 1)
	if !strings.Contains(listing, name+" — ") {
		t.Errorf("the filter result does not list %s:\n%s", name, listing)
	}
	for _, unwanted := range []string{"name: ", "id: ", "inputSchema", "web_search", "MCP says", "Lazy search hit"} {
		if strings.Contains(listing, unwanted) {
			t.Errorf("the filter result holds %q: it described a tool, listed one it excludes, or ran one:\n%s", unwanted, listing)
		}
	}
	discovery := callSegment(t, history, 2)
	for _, want := range []string{"name: " + name, "id: mcp:fixture:lookup", "inputSchema: "} {
		if !strings.Contains(discovery, want) {
			t.Errorf("the name result lacks %q:\n%s", want, discovery)
		}
	}
	if strings.Contains(discovery, "web_search") || strings.Contains(discovery, "MCP says") || strings.Contains(discovery, "Lazy search hit") {
		t.Errorf("name described a tool it does not match or ran a tool:\n%s", discovery)
	}
	// The requests after discovery already hold its results and nothing a tool returned.
	for _, request := range parent[1:3] {
		if text := request.Text; strings.Contains(text, "MCP says") || strings.Contains(text, "Lazy search hit") {
			t.Errorf("a tool ran before the items call:\n%s", text)
		}
	}
	run := callSegment(t, history, 3)
	at := 0
	for _, want := range []string{"== 1 mcp:fixture:lookup", "MCP says alpha is 99", "== 2 mcp:fixture:lookup", "MCP says beta is 99", "== 3 web_search", "Lazy search hit"} {
		found := strings.Index(run[at:], want)
		if found < 0 {
			t.Fatalf("%q is missing, or out of order, in the items result:\n%s", want, run)
		}
		at += found + len(want)
	}
	if calls.Load() != 2 || f.searchCalls.Load() != 1 {
		t.Errorf("the MCP server saw %d calls and the search API %d, want 2 and 1: discovery ran nothing", calls.Load(), f.searchCalls.Load())
	}
	if strings.Contains(history, "lazy_tool_not_loaded") || strings.Contains(run, "bogus") || strings.Contains(run, "ignored") {
		t.Errorf("an item was refused, or an ignored key was reported:\n%s", run)
	}
	requireNoLazyFile(t, f)
}

// One item is a batch and answers with its envelope; the scalar run, the form the backend still
// takes, answers with the tool's own output. Each carries its own input.
func TestLazyOneItemBatchAndScalarRunAnswerAlike(t *testing.T) {
	steps := []subagentStep{
		runStep("mcp:fixture:lookup", `{"word":"scalar"}`),
		itemsStep(`{"run":"mcp:fixture:lookup","argument":{"word":"paired"}}`),
	}
	f, calls := lazyFixture(t, []string{"mcp:fixture:lookup"}, steps)
	requireCompleted(t, f)
	history := lastRequestText(t, parentRequests(f))
	scalar, paired := callSegment(t, history, 1), callSegment(t, history, 2)
	if !strings.Contains(scalar, "MCP says scalar is 99") || strings.Contains(scalar, "== 1") {
		t.Errorf("the scalar run is the tool's own output:\n%s", scalar)
	}
	if !strings.Contains(paired, "== 1 mcp:fixture:lookup") || !strings.Contains(paired, "MCP says paired is 99") {
		t.Errorf("a batch of one carries the envelope and its own input:\n%s", paired)
	}
	if calls.Load() != 2 {
		t.Errorf("the MCP server saw %d calls, want 2", calls.Load())
	}
}

// A call refused as a whole runs nothing, and the model is told why: an item that gives its input
// twice, and the list-valued run the schema no longer takes.
func TestLazyRefusedPairedCallsRunNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		step subagentStep
		want string
	}{
		"an item with both input spellings": {itemsStep(`{"run":"mcp:fixture:lookup","argument":{"word":"a"},"arguments":{"word":"a"}}`), "not both argument and arguments"},
		"a list of runs":                    {subagentStep{"load_tool", `{"run":["mcp:fixture:lookup"],"argument":[{"word":"a"}]}`}, "validation_failed"},
		"items beside a run":                {subagentStep{"load_tool", `{"items":[{"run":"mcp:fixture:lookup","argument":{"word":"a"}}],"run":"mcp:fixture:lookup"}`}, "cannot be combined"},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := lazyFixture(t, []string{"web_search", "mcp:fixture:lookup"}, []subagentStep{tc.step})
			requireCompleted(t, f)
			history := lastRequestText(t, parentRequests(f))
			if refusal := callSegment(t, history, 1); !strings.Contains(refusal, tc.want) {
				t.Errorf("the refusal lacks %q:\n%s", tc.want, refusal)
			}
			if calls.Load() != 0 || f.searchCalls.Load() != 0 || strings.Contains(history, "MCP says") {
				t.Errorf("a refused call ran a tool (MCP %d, search %d)", calls.Load(), f.searchCalls.Load())
			}
		})
	}
}
