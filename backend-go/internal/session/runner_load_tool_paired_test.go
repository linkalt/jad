package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/checkpoint"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// pairedFixture is the real load_tool over four lazy tools, gated by one set. scribe decides per
// call whether it changes files (its input write: true; it then writes the file name in dir) and
// is read-only otherwise, as exec or a writer sub-agent is, so plan mode guards it. docs_write is
// an MCP tool, never read-only. peek reads. leaf takes the leaf budget. Every call a tool receives
// is recorded as "tool:input" before it acts, so a refused call leaves no entry.
type pairedFixture struct {
	dir      string
	catalog  *tools.Catalog
	mu       sync.Mutex
	ran      []string
	executed chan string
}

func newPairedFixture(t *testing.T, planAllow []string, plan bool) *pairedFixture {
	t.Helper()
	f := &pairedFixture{dir: t.TempDir(), executed: make(chan string, 16)}
	record := func(entry string) {
		f.mu.Lock()
		f.ran = append(f.ran, entry)
		f.mu.Unlock()
	}
	schema := json.RawMessage(`{"type":"object"}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	close(release)
	leaf := leafTool(t, release, f.executed)
	leaf.Definition.ID, leaf.Definition.Source = "extension.leaf", "extension"
	scribe := tools.Tool{
		Definition: tools.Definition{ID: "extension.scribe", Source: "extension", Name: "scribe", Description: "Scribe.", InputSchema: schema},
		Validator:  validator,
		ReadOnly:   true,
		MayChangeFiles: func(arguments map[string]any) bool {
			write, _ := arguments["write"].(bool)
			return write
		},
		ExecuteResult: func(_ context.Context, arguments map[string]any, _ tools.ExecutionContext) (tools.Result, error) {
			name, _ := arguments["name"].(string)
			if write, _ := arguments["write"].(bool); write {
				record("scribe:" + name + ":write")
				if err := os.WriteFile(filepath.Join(f.dir, name), []byte(name), 0o600); err != nil {
					t.Error(err)
				}
				return okResult("wrote " + name), nil
			}
			record("scribe:" + name + ":read")
			return okResult("read " + name), nil
		},
	}
	docsWrite := tools.Tool{
		Definition: tools.Definition{ID: "mcp:docs:write", Source: "mcp", Server: "docs", Name: "mcp_docs_write_0123456789", Description: "Write.", InputSchema: schema},
		Validator:  validator,
		ExecuteResult: func(_ context.Context, arguments map[string]any, _ tools.ExecutionContext) (tools.Result, error) {
			name, _ := arguments["name"].(string)
			record("docs_write:" + name)
			return okResult("docs wrote " + name), nil
		},
	}
	peek := tools.Tool{
		Definition: tools.Definition{ID: "extension.peek", Source: "extension", Name: "peek", Description: "Peek.", InputSchema: schema},
		Validator:  validator,
		ReadOnly:   true,
		ExecuteResult: func(_ context.Context, arguments map[string]any, _ tools.ExecutionContext) (tools.Result, error) {
			name, _ := arguments["name"].(string)
			record("peek:" + name)
			return okResult("peeked " + name), nil
		},
	}
	lazy := []tools.Tool{scribe, docsWrite, peek, leaf}
	set := tools.NewLazySet([]string{"scribe", "mcp:docs:write", "peek", "leaf"}, 256, nil)
	set.Bind(lazy)
	loadTool, err := native.NewLoadToolTool(set, 16)
	if err != nil {
		t.Fatal(err)
	}
	registered := []tools.Tool{loadTool}
	for _, tool := range lazy {
		gated, ok := set.GateFor(tool)
		if !ok {
			t.Fatalf("the set did not gate %s", tool.Definition.Name)
		}
		registered = append(registered, gated)
	}
	f.catalog, err = tools.NewCatalog(registered)
	if err != nil {
		t.Fatal(err)
	}
	if plan {
		if f.catalog, err = f.catalog.PlanMode(planAllow); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// calls is what the lazy tools received, in the order they started.
func (f *pairedFixture) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ran)
}

// files is the sorted names of the files the scribe tool wrote.
func (f *pairedFixture) files(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

// execute runs one raw call through the round the session runs it with (ordered scheduling, a
// leaf budget of one) and returns the text of its output.
func (f *pairedFixture) execute(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var text string
	runWithin(t, "paired load_tool round", func() {
		round, err := executeToolRound(context.Background(), f.catalog, []json.RawMessage{raw}, tools.ExecutionContext{}, 8, "ordered", tools.NewLeafBudget(1), nil)
		if err != nil {
			t.Error(err)
			return
		}
		if len(round.Completed) != 1 {
			t.Errorf("completed = %d, want 1", len(round.Completed))
			return
		}
		var item struct {
			Output json.RawMessage `json:"output"`
		}
		if err := json.Unmarshal(round.Completed[0], &item); err != nil {
			t.Error(err)
			return
		}
		if json.Unmarshal(item.Output, &text) != nil {
			text = string(item.Output)
		}
	})
	return text
}

func checkpointRun(t *testing.T, includeMCP bool) *checkpoint.Run {
	t.Helper()
	run := checkpoint.NewRun(checkpoint.NewService(checkpoint.Options{Settings: sessionfs.CheckpointSettings{Enabled: true, SnapshotOn: "first_mutation", IncludeMCPTools: includeMCP}}), "turn", 1)
	if run == nil {
		t.Fatal("no checkpoint run")
	}
	return run
}

// requireOrdered fails unless every want appears in text, each after the one before it.
func requireOrdered(t *testing.T, text string, wants ...string) {
	t.Helper()
	at := 0
	for _, want := range wants {
		found := strings.Index(text[at:], want)
		if found < 0 {
			t.Fatalf("%q is missing, or out of order, in:\n%s", want, text)
		}
		at += found + len(want)
	}
}

// A paired call is judged for the checkpoint as the tools it runs with the inputs it runs them
// with. Each case is raw model input; the same call is judged and then run, and the checkpoint
// decision must agree with what actually ran and wrote: a writer's input makes it take the
// checkpoint and write, the same tool with a reader's input does not, a wrapper key nobody reads
// loses no input, and a call refused as a whole is judged as the read-only load_tool and runs
// nothing.
func TestPairedLoadToolCallsAreJudgedByTheToolsAndInputsTheyRun(t *testing.T) {
	scribe := func(name string, write bool) string {
		encoded, _ := json.Marshal(map[string]any{"name": name, "write": write})
		return string(encoded)
	}
	for name, tc := range map[string]struct {
		arguments  string
		checkpoint bool     // roundChangesWorkspace, with MCP tools not counted
		mcpCounts  bool     // the call also takes the checkpoint when include_mcp_tools is on
		ran        []string // the tool calls that started, sorted
		files      []string
	}{
		"one item with a writer's input":        {`{"items":[{"run":"scribe","argument":` + scribe("a", true) + `}]}`, true, true, []string{"scribe:a:write"}, []string{"a"}},
		"one item with a reader's input":        {`{"items":[{"run":"scribe","argument":` + scribe("a", false) + `}]}`, false, false, []string{"scribe:a:read"}, nil},
		"one item without input":                {`{"items":[{"run":"scribe"}]}`, false, false, []string{"scribe::read"}, nil},
		"readers only":                          {`{"items":[{"run":"peek","argument":{"name":"p"}},{"run":"scribe","argument":` + scribe("r", false) + `}]}`, false, false, []string{"peek:p", "scribe:r:read"}, nil},
		"the same tool, a reader then a writer": {`{"items":[{"run":"scribe","argument":` + scribe("r", false) + `},{"run":"scribe","argument":` + scribe("w", true) + `}]}`, true, true, []string{"scribe:r:read", "scribe:w:write"}, []string{"w"}},
		"a writer among readers":                {`{"items":[{"run":"peek","argument":{"name":"p"}},{"run":"scribe","argument":` + scribe("w", true) + `},{"run":"scribe","argument":` + scribe("r", false) + `}]}`, true, true, []string{"peek:p", "scribe:r:read", "scribe:w:write"}, []string{"w"}},
		"noise on the call and the item":        {`{"items":[{"run":"scribe","argument":` + scribe("n", true) + `,"note":"x"}],"bogus":1}`, true, true, []string{"scribe:n:write"}, []string{"n"}},
		"the old arguments spelling":            {`{"items":[{"run":"scribe","arguments":` + scribe("o", true) + `}]}`, true, true, []string{"scribe:o:write"}, []string{"o"}},
		"the old runs batch":                    {`{"runs":[{"run":"scribe","arguments":` + scribe("o", true) + `}]}`, true, true, []string{"scribe:o:write"}, []string{"o"}},
		"a single run, as before":               {`{"run":"scribe","argument":` + scribe("s", true) + `}`, true, true, []string{"scribe:s:write"}, []string{"s"}},
		"a single run, the old arguments":       {`{"run":"scribe","arguments":` + scribe("s", true) + `}`, true, true, []string{"scribe:s:write"}, []string{"s"}},
		"an MCP item":                           {`{"items":[{"run":"mcp:docs:write","argument":{"name":"m"}}]}`, false, true, []string{"docs_write:m"}, nil},
		"an MCP item by provider name":          {`{"items":[{"run":"mcp_docs_write_0123456789","argument":{"name":"m"}}]}`, false, true, []string{"docs_write:m"}, nil},
		"a writer beside an unknown target":     {`{"items":[{"run":"nothing"},{"run":"scribe","argument":` + scribe("w", true) + `}]}`, true, true, []string{"scribe:w:write"}, []string{"w"}},
		"only unknown targets":                  {`{"items":[{"run":"nothing"},{"run":"exec"}]}`, false, false, nil, nil},
		"an item with both input spellings":     {`{"items":[{"run":"peek"},{"run":"scribe","argument":` + scribe("w", true) + `,"arguments":` + scribe("w", true) + `}]}`, false, false, nil, nil},
		"a list of one run":                     {`{"run":["scribe"],"argument":[` + scribe("z", true) + `]}`, false, false, nil, nil},
		"a run list beside items":               {`{"items":[{"run":"scribe","argument":` + scribe("z", true) + `}],"run":["scribe"]}`, false, false, nil, nil},
		"items and runs that differ":            {`{"items":[{"run":"peek"}],"runs":[{"run":"scribe","argument":` + scribe("z", true) + `}]}`, false, false, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			for _, includeMCP := range []bool{false, true} {
				f := newPairedFixture(t, nil, false)
				raw := loadToolCall("c1", tc.arguments)
				want := tc.checkpoint || (includeMCP && tc.mcpCounts)
				if got := roundChangesWorkspace(f.catalog, []json.RawMessage{raw}, checkpointRun(t, includeMCP)); got != want {
					t.Errorf("include_mcp_tools=%v: roundChangesWorkspace = %v, want %v", includeMCP, got, want)
				}
				if len(f.calls()) != 0 || len(f.files(t)) != 0 {
					t.Fatal("judging a call ran a tool")
				}
				f.execute(t, raw)
				ran := f.calls()
				slices.Sort(ran)
				if !slices.Equal(ran, tc.ran) || !slices.Equal(f.files(t), tc.files) {
					t.Errorf("ran %q and wrote %q, want %q and %q", ran, f.files(t), tc.ran, tc.files)
				}
				// Judged and run agree: without include_mcp_tools the checkpoint is taken exactly when a
				// tool that writes files ran.
				if !includeMCP && (len(f.files(t)) > 0) != want {
					t.Errorf("checkpoint %v, but %d files were written", want, len(f.files(t)))
				}
			}
		})
	}
}

// Plan mode refuses a guarded tool's call that could change files, before the tool starts. A paired
// item refused that way reaches no writer and takes no checkpoint, and it does not stop the
// checkpoint judgment of another item that is admitted: a reader, a writer the allow entry keeps
// whole, or an MCP tool where include_mcp_tools counts it.
func TestPairedLoadToolPlanGuardedItemsAreRefusedBeforeTheWriterAndOthersStillCount(t *testing.T) {
	write := `{"run":"scribe","argument":{"name":"w","write":true}}`
	read := `{"run":"scribe","argument":{"name":"r"}}`
	docs := `{"run":"mcp:docs:write","argument":{"name":"m"}}`
	peek := `{"run":"peek","argument":{"name":"p"}}`
	for name, tc := range map[string]struct {
		allow      []string
		arguments  string
		checkpoint bool // with MCP tools counted
		mcpOff     bool // with MCP tools not counted
		ran        []string
		files      []string
		refused    bool // the output carries the plan-mode refusal
	}{
		"a refused writer":                               {nil, `{"items":[` + write + `]}`, false, false, nil, nil, true},
		"a refused writer beside a read":                 {nil, `{"items":[` + write + `,` + peek + `]}`, false, false, []string{"peek:p"}, nil, true},
		"a guarded read still runs":                      {nil, `{"items":[` + read + `]}`, false, false, []string{"scribe:r:read"}, nil, false},
		"a refused writer, a guarded read":               {nil, `{"items":[` + write + `,` + read + `]}`, false, false, []string{"scribe:r:read"}, nil, true},
		"a refused single run":                           {nil, `{"run":"scribe","argument":{"name":"w","write":true}}`, false, false, nil, nil, true},
		"an MCP tool the plan catalog drops":             {nil, `{"items":[` + docs + `]}`, false, false, nil, nil, false},
		"a refused writer beside an admitted MCP writer": {[]string{"mcp:docs:write"}, `{"items":[` + write + `,` + docs + `]}`, true, false, []string{"docs_write:m"}, nil, true},
		"an admitted MCP writer first":                   {[]string{"mcp:docs:write"}, `{"items":[` + docs + `,` + write + `]}`, true, false, []string{"docs_write:m"}, nil, true},
		"a writer the allow entry keeps":                 {[]string{"scribe"}, `{"items":[` + write + `]}`, true, true, []string{"scribe:w:write"}, []string{"w"}, false},
		"a kept writer beside a read":                    {[]string{"scribe"}, `{"items":[` + peek + `,` + write + `]}`, true, true, []string{"peek:p", "scribe:w:write"}, []string{"w"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, includeMCP := range []bool{true, false} {
				f := newPairedFixture(t, tc.allow, true)
				raw := loadToolCall("c1", tc.arguments)
				want := tc.checkpoint
				if !includeMCP {
					want = tc.mcpOff
				}
				if got := roundChangesWorkspace(f.catalog, []json.RawMessage{raw}, checkpointRun(t, includeMCP)); got != want {
					t.Errorf("include_mcp_tools=%v: roundChangesWorkspace = %v, want %v", includeMCP, got, want)
				}
				text := f.execute(t, raw)
				ran := f.calls()
				slices.Sort(ran)
				if !slices.Equal(ran, tc.ran) || !slices.Equal(f.files(t), tc.files) {
					t.Errorf("ran %q and wrote %q, want %q and %q", ran, f.files(t), tc.ran, tc.files)
				}
				if refused := strings.Contains(text, tools.PlanModeErrorCode); refused != tc.refused {
					t.Errorf("plan-mode refusal in the output = %v, want %v:\n%s", refused, tc.refused, text)
				}
			}
		})
	}
}

// A batch of one leaf is a batch, not a leaf: the call itself takes no token and the inner leaf
// takes the only one there is. A leaf budget of one deadlocks if both layers took it. The scalar
// run of the same leaf is the leaf, and returns the tool's own output; the batch of one returns
// its envelope.
func TestPairedLoadToolBatchOfALeafTakesOneToken(t *testing.T) {
	f := newPairedFixture(t, nil, false)
	scalar, one, two := loadToolCall("s", `{"run":"leaf"}`), loadToolCall("b", `{"items":[{"run":"leaf","argument":{}}]}`), loadToolCall("t", `{"items":[{"run":"leaf"},{"run":"leaf"}]}`)
	if !f.catalog.IsLeafCall(scalar) || f.catalog.IsLeafCall(one) || f.catalog.IsLeafCall(two) {
		t.Fatal("a scalar run of a leaf is a leaf; a batch of one or two is not")
	}
	budget := tools.NewLeafBudget(1)
	round := func(calls ...json.RawMessage) []json.RawMessage {
		var completed []json.RawMessage
		runWithin(t, "leaf round", func() {
			got, err := executeToolRound(context.Background(), f.catalog, calls, tools.ExecutionContext{}, 8, "", budget, nil)
			if err != nil {
				t.Error(err)
			}
			completed = got.Completed
		})
		return completed
	}
	textOf := func(output json.RawMessage) string {
		var item struct {
			Output string `json:"output"`
		}
		_ = json.Unmarshal(output, &item)
		return item.Output
	}
	out := round(scalar)
	if len(out) != 1 || textOf(out[0]) != "{}\ndone" {
		t.Fatalf("a scalar run = %q, want the leaf's own output", out)
	}
	out = round(one)
	if len(out) != 1 || !strings.Contains(textOf(out[0]), "== 1 leaf\n{}\ndone") {
		t.Fatalf("a batch of one = %q, want the envelope with the leaf's output", out)
	}
	if out = round(two); len(out) != 1 || strings.Count(textOf(out[0]), "done") != 2 {
		t.Fatalf("a batch of two leaves = %q", out)
	}
	// Two batches and a scalar leaf in one round still share the one token without a wait for each other.
	out = round(one, scalar, two)
	if len(out) != 3 {
		t.Fatalf("a round of two batches and a leaf completed %d calls", len(out))
	}
	if len(f.executed) != 1+1+2+1+1+2 {
		t.Fatalf("%d leaf calls ran, want 8", len(f.executed))
	}
	// Every token is back: another leaf can still take it.
	runWithin(t, "taking the only token", func() {
		budget.Acquire()
		budget.Release()
	})
}

// A batch that holds a writer runs its items one at a time in the order sent (ordered scheduling),
// each with its own input, and answers in that order, so a read after a write sees the write.
func TestPairedLoadToolBatchWithAWriterRunsItemsInOrderWithTheirOwnInputs(t *testing.T) {
	f := newPairedFixture(t, nil, false)
	arguments := `{"items":[` +
		`{"run":"scribe","argument":{"name":"one","write":true}},` +
		`{"run":"peek","argument":{"name":"two"}},` +
		`{"run":"scribe","argument":{"name":"three"},"note":"x"},` +
		`{"run":"scribe","argument":{"name":"four","write":true}}],"bogus":1}`
	if !roundChangesWorkspace(f.catalog, []json.RawMessage{loadToolCall("c1", arguments)}, checkpointRun(t, false)) {
		t.Fatal("a batch holding a writer must take the checkpoint")
	}
	text := f.execute(t, loadToolCall("c1", arguments))
	if got, want := strings.Join(f.calls(), ","), "scribe:one:write,peek:two,scribe:three:read,scribe:four:write"; got != want {
		t.Errorf("ran %s, want %s", got, want)
	}
	requireOrdered(t, text, "== 1 scribe\n{}\nwrote one", "== 2 peek\n{}\npeeked two", "== 3 scribe\n{}\nread three", "== 4 scribe\n{}\nwrote four")
	if got := f.files(t); !slices.Equal(got, []string{"four", "one"}) {
		t.Errorf("files = %q, want the two writers' own", got)
	}
}
