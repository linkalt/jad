package native

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// dispatched is one call a lazy tool of dispatchFixture received: its provider name, its arguments
// (canonical JSON) and the keys its execution context said were ignored.
type dispatched struct {
	name      string
	arguments string
	ignored   []string
}

// dispatchFixture is a catalog with load_tool (cap loadMax) and these lazy tools: read-only rd, the
// writer wr (both take any object), read-only strict (only x, unknown keys stripped by its own
// schema) and read-only img (a content array). hidden is bound in the lazy set but the catalog does
// not hold it. Every call a tool receives is recorded in order.
type dispatchFixture struct {
	catalog *tools.Catalog
	mu      sync.Mutex
	calls   []dispatched
}

func newDispatchFixture(t *testing.T, loadMax int, hooks sessionfs.HooksSettings) *dispatchFixture {
	t.Helper()
	f := &dispatchFixture{}
	record := func(name string, arguments map[string]any, execution tools.ExecutionContext) {
		encoded, err := json.Marshal(arguments)
		if err != nil {
			t.Error(err)
		}
		f.mu.Lock()
		f.calls = append(f.calls, dispatched{name: name, arguments: string(encoded), ignored: execution.IgnoredKeys})
		f.mu.Unlock()
	}
	extension := func(name, schema string, readOnly bool) tools.Tool {
		return tools.Tool{
			Definition: tools.Definition{ID: "extension." + name, Source: "extension", Name: name, Description: name + ".", InputSchema: json.RawMessage(schema)},
			Validator:  mustSchema(t, schema),
			ReadOnly:   readOnly,
			ExecuteResult: func(_ context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
				record(name, arguments, execution)
				return tools.Result{Body: "out-" + name, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
			},
		}
	}
	img := extension("img", `{"type":"object"}`, true)
	img.ExecuteResult = nil
	img.ExecuteOutput = func(_ context.Context, arguments map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
		record("img", arguments, execution)
		return json.RawMessage(`[{"type":"input_text","text":"pic"},{"type":"input_image","image_url":"data:image/png;base64,AAAA","detail":"auto"}]`), nil
	}
	lazy := []tools.Tool{
		extension("rd", `{"type":"object"}`, true),
		extension("wr", `{"type":"object"}`, false),
		extension("strict", `{"type":"object","properties":{"x":{"type":"integer"}},"additionalProperties":false}`, true),
		img,
	}
	hidden := extension("hidden", `{"type":"object"}`, true)
	set := tools.NewLazySet([]string{"rd", "wr", "strict", "img", "hidden"}, 256, nil)
	set.Bind(append(append([]tools.Tool(nil), lazy...), hidden))
	loadTool, err := NewLoadToolTool(set, loadMax)
	if err != nil {
		t.Fatal(err)
	}
	registered := []tools.Tool{WithToolEventHooks(loadTool, hooks, "")}
	for _, tool := range lazy {
		gated, ok := set.Gate(tool)
		if !ok {
			t.Fatalf("the set did not gate %s", tool.Definition.Name)
		}
		registered = append(registered, WithToolEventHooks(gated, hooks, ""))
	}
	catalog, err := tools.NewCatalog(registered)
	if err != nil {
		t.Fatal(err)
	}
	f.catalog = catalog
	return f
}

func (f *dispatchFixture) take() []dispatched {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

// loadToolFunctionCall is the provider function call of load_tool with these arguments.
func loadToolFunctionCall(t *testing.T, arguments string) json.RawMessage {
	t.Helper()
	call, err := json.Marshal(map[string]string{"type": "function_call", "call_id": "outer-1", "name": "load_tool", "arguments": arguments})
	if err != nil {
		t.Fatal(err)
	}
	return call
}

// resolvedTargets is what the judgments take a call for: each resolved call as name and canonical
// arguments, in order.
func resolvedTargets(t *testing.T, catalog *tools.Catalog, call json.RawMessage) ([]dispatched, bool) {
	t.Helper()
	calls, batch := catalog.ResolveCalls(call)
	resolved := make([]dispatched, 0, len(calls))
	for _, raw := range calls {
		var fields struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		var arguments map[string]any
		if err := json.Unmarshal([]byte(fields.Arguments), &arguments); err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(arguments)
		resolved = append(resolved, dispatched{name: fields.Name, arguments: string(encoded)})
	}
	return resolved, batch
}

func targetList(calls []dispatched) string {
	parts := make([]string, 0, len(calls))
	for _, call := range calls {
		parts = append(parts, call.name+" "+call.arguments)
	}
	return strings.Join(parts, " | ")
}

// The judgments and execution read the same call the same way: every call load_tool runs is judged
// as exactly the targets it runs, with the same arguments, in the order sent, and a call refused as
// a whole runs nothing (it is judged as load_tool itself).
func TestLoadToolJudgesExactlyWhatItRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		arguments string
		// want lists the targets that run, in order, with their canonical arguments; batch says
		// whether the call is a batch (headings and an aggregate) rather than a single run.
		want  []string
		batch bool
	}{
		"one name and one object":              {`{"run":"wr","argument":{"a":1}}`, []string{`wr {"a":1}`}, false},
		"one name and the old arguments":       {`{"run":"wr","arguments":{"a":1}}`, []string{`wr {"a":1}`}, false},
		"one name without inputs":              {`{"run":"wr"}`, []string{`wr {}`}, false},
		"a paired batch of one":                {`{"items":[{"run":"wr","argument":{"b":[1,{"c":null}]}}]}`, []string{`wr {"b":[1,{"c":null}]}`}, true},
		"a list of one":                        {`{"run":["wr"],"argument":[{"b":[1,{"c":null}]}]}`, nil, false},
		"a list of one without inputs":         {`{"run":["rd"]}`, nil, false},
		"a list of one with one object":        {`{"run":["wr"],"argument":{"a":1}}`, nil, false},
		"several, repeated, by position":       {`{"run":["rd","wr","rd"],"argument":[{"n":1},{"n":2},{"n":3}]}`, nil, false},
		"several with the old arguments":       {`{"run":["wr","rd"],"arguments":[{"n":1},{}]}`, nil, false},
		"several without inputs":               {`{"run":["wr","rd"]}`, nil, false},
		"one name and an argument list":        {`{"run":"wr","argument":[{"a":1}]}`, nil, false},
		"one name and an arguments list":       {`{"run":"wr","arguments":[{"a":1}]}`, nil, false},
		"one name and an empty argument list":  {`{"run":"wr","argument":[]}`, nil, false},
		"a list run beside items":              {`{"items":[{"run":"wr"}],"run":["wr"]}`, nil, false},
		"an old batch of one":                  {`{"items":[{"run":"wr","arguments":{"c":3}}]}`, []string{`wr {"c":3}`}, true},
		"an old runs batch":                    {`{"runs":[{"run":"rd"},{"run":"wr","arguments":{"d":4}}]}`, []string{`rd {}`, `wr {"d":4}`}, true},
		"an unknown top-level key":             {`{"run":"wr","argument":{"a":1},"bogus":1}`, []string{`wr {"a":1}`}, false},
		"an unknown lazy key":                  {`{"run":"wr","argument":{"a":1},"lazy":["rd"]}`, []string{`wr {"a":1}`}, false},
		"an unknown lazy key in a batch":       {`{"items":[{"run":"wr","argument":{"a":1}}],"lazy":["rd"]}`, []string{`wr {"a":1}`}, true},
		"an unknown key beside several":        {`{"run":["wr","rd"],"bogus":{"run":"rd"}}`, nil, false},
		"an unknown key beside a bad argument": {`{"run":"wr","argument":[{"a":1}],"bogus":1}`, nil, false},
		"unknown item keys beside argument":    {`{"items":[{"run":"wr","argument":{"kept":true,"note":"in"},"note":"x"}],"bogus":1}`, []string{`wr {"kept":true,"note":"in"}`}, true},
		"items repeating a target":             {`{"items":[{"run":"wr","argument":{"k":{"n":[1,"a"]}}},{"run":"rd","argument":{"q":"x"}},{"run":"wr","argument":{"k":{"n":[2]}}}]}`, []string{`wr {"k":{"n":[1,"a"]}}`, `rd {"q":"x"}`, `wr {"k":{"n":[2]}}`}, true},
		"items mixing argument spellings":      {`{"items":[{"run":"wr","argument":{"a":1}},{"run":"rd","arguments":{"b":2}},{"run":"wr"}]}`, []string{`wr {"a":1}`, `rd {"b":2}`, `wr {}`}, true},
		"items and runs in other spellings":    {`{"items":[{"run":"wr","argument":{"a":1}}],"runs":[{"run":"wr","arguments":{"a":1}}]}`, []string{`wr {"a":1}`}, true},
		"items and runs differ in argument":    {`{"items":[{"run":"wr","argument":{"a":1}}],"runs":[{"run":"wr","argument":{"a":2}}]}`, nil, false},
		"an item with argument and arguments":  {`{"items":[{"run":"rd"},{"run":"wr","argument":{"a":1},"arguments":{"a":1}}]}`, nil, false},
		"an item argument that is no object":   {`{"items":[{"run":"rd","argument":{}},{"run":"wr","argument":[{"a":1}]}]}`, nil, false},
		"items and runs alike":                 {`{"items":[{"run":"wr","arguments":{"a":1}},{"run":"rd"}],"runs":[{"run":"wr","arguments":{"a":1},"note":1},{"run":"rd"}]}`, []string{`wr {"a":1}`, `rd {}`}, true},
		"items and runs differ":                {`{"items":[{"run":"rd"}],"runs":[{"run":"wr"}]}`, nil, false},
		"items and runs differ in an input":    {`{"items":[{"run":"wr","arguments":{"a":1}}],"runs":[{"run":"wr","arguments":{"a":2}}]}`, nil, false},
		"inputs of another length":             {`{"run":["rd","wr"],"argument":[{}]}`, nil, false},
		"one object for several":               {`{"run":["rd","wr"],"argument":{}}`, nil, false},
		"argument and arguments":               {`{"run":"wr","argument":{"a":1},"arguments":{"a":1}}`, nil, false},
		"empty filter with run":                {`{"filter":[],"run":"wr"}`, nil, false},
		"names with run":                       {`{"names":["wr"],"run":"wr"}`, nil, false},
		"items with run":                       {`{"items":[{"run":"wr"}],"run":"wr"}`, nil, false},
		"argument alone":                       {`{"argument":{"a":1}}`, nil, false},
		"a blank name late in the list":        {`{"run":["wr",""]}`, nil, false},
		"an input that is no object":           {`{"run":["wr","rd"],"argument":[{},1]}`, nil, false},
		"a malformed item late in a batch":     {`{"items":[{"run":"wr"},{"arguments":{}}]}`, nil, false},
		"filter":                               {`{"filter":["wr"]}`, nil, false},
		"names":                                {`{"names":["wr"]}`, nil, false},
		"list":                                 {`{}`, nil, false},
		"name text":                            {`{"name":"wr"}`, nil, false},
		"name list":                            {`{"name":["wr","r*"]}`, nil, false},
		"name beside an unknown key":           {`{"name":["wr"],"bogus":{"run":"wr"}}`, nil, false},
		"filter beside an unknown key":         {`{"filter":["wr"],"bogus":{"run":"wr"}}`, nil, false},
		"filter with name":                     {`{"filter":["wr"],"name":["wr"]}`, nil, false},
		"name with run":                        {`{"name":["wr"],"run":"wr"}`, nil, false},
		"name text with run":                   {`{"name":"wr","run":"wr","argument":{"a":1}}`, nil, false},
		"name with items":                      {`{"name":"wr","items":[{"run":"wr"}]}`, nil, false},
		"name with names":                      {`{"name":["wr"],"names":["wr"]}`, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDispatchFixture(t, 16, sessionfs.HooksSettings{})
			call := loadToolFunctionCall(t, tc.arguments)
			resolved, batch := resolvedTargets(t, f.catalog, call)
			_, output := callEnvelope(t, f.catalog, "load_tool", tc.arguments, tools.ExecutionContext{})
			ran := f.take()
			if got := targetList(ran); got != strings.Join(tc.want, " | ") {
				t.Fatalf("ran %q, want %q; output %s", got, strings.Join(tc.want, " | "), output)
			}
			if len(tc.want) == 0 {
				// Nothing ran: the call is judged as load_tool itself, a read-only single call.
				if batch || len(resolved) != 1 || resolved[0].name != "load_tool" {
					t.Fatalf("a call that runs nothing was judged as %q (batch %v)", targetList(resolved), batch)
				}
				return
			}
			if got := targetList(resolved); got != targetList(ran) || batch != tc.batch {
				t.Fatalf("judged %q (batch %v), ran %q (batch %v)", got, batch, targetList(ran), tc.batch)
			}
			text := outputText(t, output)
			if hasHeading := strings.Contains(text, "== 1 "); hasHeading != tc.batch {
				t.Fatalf("batch %v but output %q", tc.batch, text)
			}
		})
	}
}

// A call whose only key is lazy has no selector and no run: lazy is ignored like any unknown key,
// not read as a filter, a name or a target. It is judged as load_tool itself, runs nothing and
// lists every visible lazy tool, exactly as a call with no keys does.
func TestLoadToolLazyKeyAloneListsLikeNoKeys(t *testing.T) {
	f := newDispatchFixture(t, 16, sessionfs.HooksSettings{})
	outputs := map[string]string{}
	for _, arguments := range []string{`{}`, `{"lazy":["rd","wr"]}`} {
		resolved, batch := resolvedTargets(t, f.catalog, loadToolFunctionCall(t, arguments))
		if batch || len(resolved) != 1 || resolved[0].name != "load_tool" {
			t.Fatalf("%s was judged as %q (batch %v), want load_tool itself", arguments, targetList(resolved), batch)
		}
		_, output := callEnvelope(t, f.catalog, "load_tool", arguments, tools.ExecutionContext{})
		if ran := f.take(); len(ran) != 0 {
			t.Fatalf("%s ran %q", arguments, targetList(ran))
		}
		outputs[arguments] = outputText(t, output)
	}
	list := outputs[`{}`]
	if got := outputs[`{"lazy":["rd","wr"]}`]; got != list {
		t.Fatalf("lazy alone = %q, want the same listing as no keys: %q", got, list)
	}
	for _, name := range []string{"rd", "wr", "strict", "img"} {
		if !strings.Contains(list, name+".") {
			t.Fatalf("listing %q is missing %s", list, name)
		}
	}
	if strings.Contains(list, "hidden") || strings.Contains(list, "error") {
		t.Fatalf("listing %q, want only the visible lazy tools", list)
	}
}

// A call refused as a whole names why and runs nothing; a type the runtime schema refuses fails
// validation first.
func TestLoadToolRefusesAMalformedCallAsAWhole(t *testing.T) {
	f := newDispatchFixture(t, 16, sessionfs.HooksSettings{})
	for arguments, want := range map[string]string{
		`{"items":[{"run":"rd"}],"runs":[{"run":"wr"}]}`:                     "items and runs list different tools",
		`{"run":["rd","wr"],"argument":[{}]}`:                                "validation_failed",
		`{"run":["wr"]}`:                                                     "validation_failed",
		`{"run":"wr","argument":[{}]}`:                                       "validation_failed",
		`{"run":"wr","arguments":[{}]}`:                                      "validation_failed",
		`{"names":["wr"],"run":"wr"}`:                                        "describe with name in one call; to run tools, send items",
		`{"run":"wr","argument":{},"arguments":{}}`:                          "argument and arguments cannot be combined",
		`{"filter":[],"run":"wr"}`:                                           "filter cannot be combined",
		`{"argument":{}}`:                                                    "argument outside items has no tool to run: to run tools, send items",
		`{"run":["wr",""]}`:                                                  "validation_failed",
		`{"items":[{"run":"wr"},{"arguments":{}}]}`:                          "validation_failed",
		`{"items":[{"run":"rd"},{"run":"wr","argument":{},"arguments":{}}]}`: "not both argument and arguments",
		`{"items":[{"run":"rd"},{"run":"wr","argument":null}]}`:              "validation_failed",
		`{"run":"wr","argument":"x"}`:                                        "validation_failed",
		`{"filter":"wr"}`:                                                    "validation_failed",
		`{"filter":["  "]}`:                                                  "non-blank patterns",
		`{"filter":["wr&"]}`:                                                 "filter is invalid",
		`{"filter":["rd","!"]}`:                                              "filter is invalid",
		`{"name":["wr"],"run":"wr"}`:                                         "name cannot be combined with run, argument or items",
		`{"filter":["wr"],"name":"wr"}`:                                      "filter and name cannot be combined",
		`{"name":"  "}`:                                                      "name must be a non-empty list of non-blank tool name patterns",
		`{"name":["wr"," "]}`:                                                "name must be a non-empty list of non-blank tool name patterns",
		`{"name":""}`:                                                        "validation_failed",
		`{"name":[]}`:                                                        "validation_failed",
		`{"name":["wr",""]}`:                                                 "validation_failed",
		`{"name":1}`:                                                         "validation_failed",
		`{"name":null}`:                                                      "validation_failed",
	} {
		_, output := callEnvelope(t, f.catalog, "load_tool", arguments, tools.ExecutionContext{})
		if text := outputText(t, output); !strings.Contains(text, want) {
			t.Errorf("%s = %s, want %q", arguments, text, want)
		}
	}
	if ran := f.take(); len(ran) != 0 {
		t.Fatalf("a refused call ran %q", targetList(ran))
	}
}

// A target the catalog does not hold, or no lazy tool at all, is refused as its own item and runs
// nothing; the judgments drop it too. The other items of the batch still run, in order.
func TestLoadToolUnavailableTargetsAreRefusedPerItem(t *testing.T) {
	f := newDispatchFixture(t, 16, sessionfs.HooksSettings{})
	arguments := `{"items":[{"run":"hidden"},{"run":"wr","argument":{"a":1}},{"run":"nothing","argument":{}},{"run":"rd","argument":{"b":2}}]}`
	resolved, batch := resolvedTargets(t, f.catalog, loadToolFunctionCall(t, arguments))
	_, output := callEnvelope(t, f.catalog, "load_tool", arguments, tools.ExecutionContext{})
	ran := f.take()
	if !batch || targetList(resolved) != targetList(ran) || targetList(ran) != `wr {"a":1} | rd {"b":2}` {
		t.Fatalf("judged %q (batch %v), ran %q", targetList(resolved), batch, targetList(ran))
	}
	requireInOrder(t, outputText(t, output), "== 1 hidden\n{\"error\":\"unknown_tool\"", "== 2 wr\n{}\nout-wr", "== 3 nothing\n{\"error\":\"unknown_lazy_tool\"", "== 4 rd\n{}\nout-rd")
	for _, single := range []string{`{"run":"hidden"}`, `{"run":"nothing","argument":{}}`} {
		resolved, batch := resolvedTargets(t, f.catalog, loadToolFunctionCall(t, single))
		_, output := callEnvelope(t, f.catalog, "load_tool", single, tools.ExecutionContext{})
		if ran := f.take(); len(ran) != 0 || batch || len(resolved) != 1 || resolved[0].name != "load_tool" || !strings.Contains(outputText(t, output), "unknown_") {
			t.Fatalf("%s: ran %q, judged %q, output %s", single, targetList(ran), targetList(resolved), output)
		}
	}
}

// Over lazy_load_max a run of several targets runs nothing, whatever the judgments took it for.
func TestLoadToolSeveralTargetsAreBoundedByLazyLoadMax(t *testing.T) {
	f := newDispatchFixture(t, 2, sessionfs.HooksSettings{})
	_, output := callEnvelope(t, f.catalog, "load_tool", `{"items":[{"run":"rd"},{"run":"rd"},{"run":"wr"}]}`, tools.ExecutionContext{})
	if code, _ := v2Error(t, outputText(t, output)); code != "batch_too_large" {
		t.Fatalf("over the cap = %s", outputText(t, output))
	}
	if ran := f.take(); len(ran) != 0 {
		t.Fatalf("over the cap ran %q", targetList(ran))
	}
	_, output = callEnvelope(t, f.catalog, "load_tool", `{"items":[{"run":"rd"},{"run":"wr"}]}`, tools.ExecutionContext{})
	if ran := f.take(); targetList(ran) != "rd {} | wr {}" {
		t.Fatalf("at the cap ran %q: %s", targetList(ran), output)
	}
}

// A key the catalog strips from the load_tool call is the call's own: the target is not told it
// ignored it. A key the target's own schema strips is the target's, and it reports it. The same
// holds for a single run and for each item of a batch.
func TestLoadToolKeepsItsIgnoredKeysFromTheTargets(t *testing.T) {
	for name, arguments := range map[string]string{
		"single":              `{"run":"strict","argument":{"x":1,"y":2},"bogus":1}`,
		"single, old input":   `{"run":"strict","arguments":{"x":1,"y":2},"bogus":1}`,
		"an old batch":        `{"items":[{"run":"strict","arguments":{"x":1,"y":2},"note":1},{"run":"rd"}],"bogus":1}`,
		"items with argument": `{"items":[{"run":"strict","argument":{"x":1,"y":2},"note":1},{"run":"rd","argument":{}}],"bogus":1}`,
		"single, lazy key":    `{"run":"strict","argument":{"x":1,"y":2},"lazy":["wr"]}`,
		"items, lazy key":     `{"items":[{"run":"strict","argument":{"x":1,"y":2}},{"run":"rd","argument":{}}],"lazy":["wr"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newDispatchFixture(t, 16, sessionfs.HooksSettings{})
			_, output := callEnvelope(t, f.catalog, "load_tool", arguments, tools.ExecutionContext{})
			text := outputText(t, output)
			ran := f.take()
			if len(ran) == 0 || ran[0].name != "strict" || strings.Join(ran[0].ignored, ",") != "y" {
				t.Fatalf("strict ran as %+v, want only y ignored", ran)
			}
			for _, call := range ran[1:] {
				if len(call.ignored) != 0 {
					t.Fatalf("%s was told it ignored %v", call.name, call.ignored)
				}
			}
			if !strings.Contains(text, `"ignored":["y"]`) || strings.Contains(text, "bogus") || strings.Contains(text, "note") || strings.Contains(text, "lazy") {
				t.Fatalf("output %q, want strict's own ignored y and nothing of the load_tool call", text)
			}
		})
	}
}

// A single run returns the target's own output as it is, a content array included, with either
// input spelling; a batch of one is a batch, its output under a heading.
func TestLoadToolSingleRunKeepsANonTextOutput(t *testing.T) {
	f := newDispatchFixture(t, 16, sessionfs.HooksSettings{})
	want := `[{"type":"input_text","text":"pic"},{"type":"input_image","image_url":"data:image/png;base64,AAAA","detail":"auto"}]`
	for _, arguments := range []string{`{"run":"img"}`, `{"run":"img","argument":{}}`, `{"run":"img","arguments":{}}`} {
		_, output := callEnvelope(t, f.catalog, "load_tool", arguments, tools.ExecutionContext{})
		if !bytes.Equal(output, []byte(want)) {
			t.Errorf("%s = %s, want the content array as it is", arguments, output)
		}
	}
	_, output := callEnvelope(t, f.catalog, "load_tool", `{"items":[{"run":"img","argument":{}}]}`, tools.ExecutionContext{})
	if bytes.Equal(output, []byte(want)) || !bytes.Contains(output, []byte("== 1 img")) {
		t.Errorf("a batch of one = %s, want the output under its heading", output)
	}
}

// A run of several targets is delegated: each target's hooks fire and load_tool's do not. A call
// refused as a whole is load_tool's own call, so its hooks fire.
func TestLoadToolSeveralTargetsFireTheTargetsHooks(t *testing.T) {
	dir := t.TempDir()
	loadMarker, rdMarker := filepath.Join(dir, "load"), filepath.Join(dir, "rd")
	pre := []sessionfs.ToolEventHook{eventHook("load", "load_tool", "echo x >> "+loadMarker), eventHook("rd", "rd", "echo x >> "+rdMarker)}
	f := newDispatchFixture(t, 16, eventSettings(pre, nil))
	callEnvelope(t, f.catalog, "load_tool", `{"items":[{"run":"rd"},{"run":"rd"}]}`, tools.ExecutionContext{})
	callEnvelope(t, f.catalog, "load_tool", `{"run":"rd","bogus":1}`, tools.ExecutionContext{})
	if got := countLines(t, loadMarker); got != 0 {
		t.Errorf("load_tool hooks fired %d times for delegated runs, want 0", got)
	}
	callEnvelope(t, f.catalog, "load_tool", `{"items":[{"run":"rd","argument":{"a":1}}]}`, tools.ExecutionContext{})
	if got := countLines(t, rdMarker); got != 4 {
		t.Errorf("rd hooks fired %d times, want once per run", got)
	}
	callEnvelope(t, f.catalog, "load_tool", `{"names":["rd"],"run":"rd"}`, tools.ExecutionContext{})
	callEnvelope(t, f.catalog, "load_tool", `{"items":[{"run":"rd","argument":{},"arguments":{}}]}`, tools.ExecutionContext{})
	if got := countLines(t, loadMarker); got != 2 {
		t.Errorf("load_tool hooks fired %d times for two refused calls, want its own pre_tool once each", got)
	}
	// A run list, or a list input, fails validation before any hook: neither load_tool's nor rd's.
	callEnvelope(t, f.catalog, "load_tool", `{"run":["rd","rd"],"argument":[{}]}`, tools.ExecutionContext{})
	callEnvelope(t, f.catalog, "load_tool", `{"run":["rd"],"bogus":1}`, tools.ExecutionContext{})
	callEnvelope(t, f.catalog, "load_tool", `{"run":"rd","arguments":[{}]}`, tools.ExecutionContext{})
	if got := countLines(t, loadMarker); got != 2 {
		t.Errorf("load_tool hooks fired %d times after calls validation refuses, want still 2", got)
	}
	if got := countLines(t, rdMarker); got != 4 {
		t.Errorf("rd hooks fired %d times in all, want none for the refused calls", got)
	}
}
