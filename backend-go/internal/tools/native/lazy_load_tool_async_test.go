package native

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

var (
	lazySearchSpec = extension.AsyncSpec{Kind: "ext_search", IDPrefix: "xs_", Noun: "Search", LabelPrefix: "search: ", DefaultWaitMs: 60_000}
	lazyCrawlSpec  = extension.AsyncSpec{Kind: "ext_crawl", IDPrefix: "xc_", Noun: "Crawl", LabelPrefix: "crawl: ", DefaultWaitMs: 60_000}
)

const lazyAsyncSchema = `{"type":"object","properties":{"query":{"type":"string"},"queued":{"type":"boolean"},"wait_ms":{"type":"integer"}},"required":["query"],"additionalProperties":false}`

// asyncLoadFixture is a catalog of load_tool, the async tool and lazy tools gated by one set: two
// extension tools that start async handles (ext_search, ext_crawl), a synchronous extension tool
// (peek) and an MCP tool (lookup), all on one shared AsyncHost. A run waits for the gate of its
// query (release) or its context, so a test decides which runs are still going.
type asyncLoadFixture struct {
	catalog   *tools.Catalog
	host      *AsyncHost
	asyncTool tools.Tool

	mu    sync.Mutex
	gates map[string]chan struct{}
	begun map[string]chan struct{}
	seen  map[string]tools.ExecutionContext
}

func newAsyncLoadFixture(t *testing.T) *asyncLoadFixture {
	t.Helper()
	cfg := asyncmgr.DefaultConfig()
	cfg.DefaultWaitMs, cfg.MinWaitMs = 20, 0
	host, err := NewAsyncHost(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	f := &asyncLoadFixture{host: host, gates: map[string]chan struct{}{}, begun: map[string]chan struct{}{}, seen: map[string]tools.ExecutionContext{}}
	asyncTool, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	f.asyncTool = asyncTool
	text := func(body string) func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
		return func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			return json.RawMessage(fmt.Sprintf("%q", body)), nil
		}
	}
	plain := `{"type":"object"}`
	lazy := []tools.Tool{
		f.asyncExtensionTool(t, "ext_search", lazySearchSpec),
		f.asyncExtensionTool(t, "ext_crawl", lazyCrawlSpec),
		{Definition: tools.Definition{ID: "extension.peek", Source: "extension", Name: "peek", Description: "peeks.", InputSchema: json.RawMessage(plain)}, Validator: mustSchema(t, plain), ReadOnly: true, ExecuteOutput: text("peeked")},
		{Definition: tools.Definition{ID: "mcp:docs:lookup", Source: "mcp", Server: "docs", Name: lookupName, Description: "looks up.", InputSchema: json.RawMessage(plain)}, Validator: mustSchema(t, plain), ReadOnly: true, ExecuteOutput: text("found")},
	}
	set := tools.NewLazySet([]string{"ext_search", "ext_crawl", "peek", "mcp:docs:lookup"}, 256, nil)
	set.Bind(lazy)
	loadTool, err := NewLoadToolTool(set, 16)
	if err != nil {
		t.Fatal(err)
	}
	registered := []tools.Tool{WithToolEventHooks(loadTool, sessionfs.HooksSettings{}, ""), asyncTool}
	for _, tool := range lazy {
		gated, ok := set.Gate(tool)
		if !ok {
			t.Fatalf("the set did not gate %s", tool.Definition.Name)
		}
		registered = append(registered, WithToolEventHooks(gated, sessionfs.HooksSettings{}, ""))
	}
	f.catalog, err = tools.NewCatalog(registered)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// asyncExtensionTool is a lazy extension tool that starts an async handle through the extension API.
func (f *asyncLoadFixture) asyncExtensionTool(t *testing.T, name string, spec extension.AsyncSpec) tools.Tool {
	t.Helper()
	runner, err := extension.BindAsync(f.host.ExtensionAsyncHost(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return tools.Tool{
		Definition:         tools.Definition{ID: "extension." + name, Source: "extension", Name: name, Description: name + " runs in the background.", InputSchema: json.RawMessage(lazyAsyncSchema)},
		Validator:          mustSchema(t, lazyAsyncSchema),
		ReadOnly:           true,
		NormalizeArguments: extension.NormalizeAsyncWaitArguments,
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			query, _ := arguments["query"].(string)
			queued, _ := arguments["queued"].(bool)
			f.mu.Lock()
			f.seen[query] = execution
			f.mu.Unlock()
			gate := f.gate(query)
			return runner.Start(ctx, extension.AsyncRequest{
				Execution: execution,
				Label:     extension.FormatAsyncLabel(spec, query),
				WaitMs:    extension.WaitArgument(arguments),
				Queued:    queued,
				Run: func(runCtx context.Context, report *extension.AsyncReporter) extension.AsyncOutcome {
					report.Progress("working on " + query)
					f.began(query)
					select {
					case <-gate:
						return extension.AsyncOutcome{Result: tools.Result{Body: "result for " + query, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}}
					case <-runCtx.Done():
						return extension.AsyncOutcome{Result: tools.ExecutionErrorResult("", tools.StatusError, "search_stopped", "")}
					}
				},
			})
		},
	}
}

// began marks that a run of query reported its progress; started waits for it.
func (f *asyncLoadFixture) began(query string) {
	f.mu.Lock()
	begun, ok := f.begun[query]
	if !ok {
		begun = make(chan struct{})
		f.begun[query] = begun
	}
	f.mu.Unlock()
	select {
	case <-begun:
	default:
		close(begun)
	}
}

func (f *asyncLoadFixture) started(t *testing.T, query string) {
	t.Helper()
	f.mu.Lock()
	begun, ok := f.begun[query]
	if !ok {
		begun = make(chan struct{})
		f.begun[query] = begun
	}
	f.mu.Unlock()
	select {
	case <-begun:
	case <-time.After(10 * time.Second):
		t.Fatalf("the run of %q never started", query)
	}
}

func (f *asyncLoadFixture) gate(query string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	gate, ok := f.gates[query]
	if !ok {
		gate = make(chan struct{})
		f.gates[query] = gate
	}
	return gate
}

// release lets the runs of query end with their result.
func (f *asyncLoadFixture) release(query string) {
	f.mu.Lock()
	gate, ok := f.gates[query]
	if !ok {
		gate = make(chan struct{})
		f.gates[query] = gate
	}
	f.mu.Unlock()
	select {
	case <-gate:
	default:
		close(gate)
	}
}

func (f *asyncLoadFixture) executionOf(t *testing.T, query string) tools.ExecutionContext {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	execution, ok := f.seen[query]
	if !ok {
		t.Fatalf("the tool never saw query %q", query)
	}
	return execution
}

// call runs one call of tool name through the catalog, as a round does, and returns the output
// text and the call's meta.
func (f *asyncLoadFixture) call(t *testing.T, name, arguments string, execution tools.ExecutionContext) (string, *tools.ToolMeta) {
	t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "outer-1", "name": name, "arguments": arguments})
	raw, meta, err := f.catalog.ExecuteFunctionCallWithMeta(context.Background(), call, execution)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if meta == nil {
		t.Fatalf("no meta for %s %s", name, arguments)
	}
	return outputText(t, envelope.Output), meta
}

func (f *asyncLoadFixture) runLoad(t *testing.T, arguments string, execution tools.ExecutionContext) (string, *tools.ToolMeta) {
	t.Helper()
	return f.call(t, "load_tool", arguments, execution)
}

func (f *asyncLoadFixture) asyncCall(t *testing.T, owner string, arguments map[string]any) string {
	t.Helper()
	return callAsyncV2(t, f.asyncTool, owner, arguments)
}

func (f *asyncLoadFixture) listed(owner string) []asyncmgr.ListItem {
	listed, _ := f.host.Manager().List(asyncmgr.ListQuery{Owner: owner, State: "all"})
	return listed.Items
}

func lazyItems(items ...string) string {
	return `{"items":[` + strings.Join(items, ",") + `]}`
}

func lazyItem(name, arguments string) string {
	return fmt.Sprintf(`{"run":%q,"arguments":%s}`, name, arguments)
}

var lazyOwner = tools.ExecutionContext{SessionKey: "s1"}

func TestLazyExtensionAsyncToolIsListedDescribedAndRefusedDirectly(t *testing.T) {
	f := newAsyncLoadFixture(t)
	list, _ := f.runLoad(t, `{}`, lazyOwner)
	if !strings.Contains(list, "ext_search") || !strings.Contains(list, "ext_crawl") {
		t.Fatalf("list lacks the async extension tools:\n%s", list)
	}
	described, _ := f.runLoad(t, `{"names":["ext_search"]}`, lazyOwner)
	if !strings.Contains(described, "ext_search") || !strings.Contains(described, "wait_ms") || strings.Contains(described, "block_ms") {
		t.Fatalf("describe lacks the tool and its wait arguments:\n%s", described)
	}
	direct, meta := f.call(t, "ext_search", `{"query":"x"}`, lazyOwner)
	if !strings.Contains(direct, "lazy_tool_not_loaded") || meta.OK || len(f.listed("s1")) != 0 {
		t.Fatalf("a direct call must be refused and start nothing: %s (meta %+v, handles %d)", direct, meta, len(f.listed("s1")))
	}
}

func TestLazyExtensionAsyncRunStartsABackgroundHandle(t *testing.T) {
	f := newAsyncLoadFixture(t)
	execution := tools.ExecutionContext{SessionKey: "s1", WorkspaceRoot: "/work"}
	out, meta := f.runLoad(t, `{"run":"ext_search","arguments":{"query":"slow","wait_ms":0}}`, execution)
	if meta.State != "running" || !meta.OK || !strings.HasPrefix(meta.Ref, "xs_") || !strings.Contains(out, meta.Ref) {
		t.Fatalf("start = %q meta %+v", out, meta)
	}
	id := meta.Ref
	seen := f.executionOf(t, "slow")
	if !seen.ViaRunner || seen.CallID != "outer-1" || seen.SessionKey != "s1" || seen.WorkspaceRoot != "/work" || seen.ToolName != "ext_search" {
		t.Fatalf("the tool saw %+v, want the run's context passed through", seen)
	}

	f.started(t, "slow")
	if list := f.asyncCall(t, "s1", map[string]any{"action": "list"}); !strings.Contains(list, id) || !strings.Contains(list, "ext_search") {
		t.Errorf("list = %s", list)
	}
	if status := f.asyncCall(t, "s1", map[string]any{"action": "status", "id": id}); !strings.Contains(status, id+" running") || !strings.Contains(status, "working on slow") {
		t.Errorf("status = %s", status)
	}

	f.release("slow")
	waited := f.asyncCall(t, "s1", map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, id) || !strings.Contains(waited, "result for slow") {
		t.Fatalf("wait = %s", waited)
	}

	// A second run is stopped through the async tool.
	_, second := f.runLoad(t, `{"run":"ext_search","arguments":{"query":"doomed","wait_ms":0}}`, execution)
	if second.State != "running" {
		t.Fatalf("second start meta %+v", second)
	}
	if stopped := f.asyncCall(t, "s1", map[string]any{"action": "stop", "id": second.Ref}); !strings.Contains(stopped, `"state":"stopped"`) {
		t.Fatalf("stop = %s", stopped)
	}
}

func TestLazyExtensionAsyncRunThatFinishesInTimeReturnsItsResult(t *testing.T) {
	f := newAsyncLoadFixture(t)
	f.release("fast")
	out, meta := f.runLoad(t, `{"run":"ext_search","arguments":{"query":"fast"}}`, lazyOwner)
	if !strings.Contains(out, "result for fast") || meta.State != "" || !meta.OK || strings.Contains(out, "run=") {
		t.Fatalf("fast = %q meta %+v", out, meta)
	}
	waited, err := f.host.Manager().Wait(context.Background(), "s1", nil, 0)
	if err != nil || len(waited.Signals) != 0 {
		t.Fatalf("a result the call returned must be read: %+v err %v", waited, err)
	}
	if items := f.listed("s1"); len(items) != 1 || items[0].State != asyncmgr.StateDone {
		t.Fatalf("handles = %+v", items)
	}
}

// wait_ms given as a decimal string is read by the tool's own catalog normalizer: it reaches the
// tool through load_tool, so the call returns the handle at once instead of waiting the tool's
// default. block_ms, the removed old name, is no alias: the tool's schema refuses it.
func TestLazyExtensionAsyncRunNormalizesWaitMsAndIgnoresTheRemovedBlockArgument(t *testing.T) {
	f := newAsyncLoadFixture(t)
	begun := time.Now()
	out, meta := f.runLoad(t, `{"run":"ext_search","arguments":{"query":"normalized","wait_ms":"0"}}`, lazyOwner)
	if meta.State != "running" || !strings.HasPrefix(meta.Ref, "xs_") || time.Since(begun) > 10*time.Second {
		t.Fatalf("wait_ms \"0\" = %q meta %+v after %v", out, meta, time.Since(begun))
	}
	// block_ms is no property of the tool: it is ignored and named, and the default wait rules.
	f.release("aliased")
	out, meta = f.runLoad(t, `{"run":"ext_search","arguments":{"query":"aliased","block_ms":0}}`, lazyOwner)
	if meta.State == "running" || meta.Ref != "" || !strings.Contains(out, `"ignored":["block_ms"]`) || !strings.Contains(out, "result for aliased") {
		t.Fatalf("block_ms 0 must be ignored, got %q meta %+v", out, meta)
	}
}

func TestLazyExtensionAsyncRunOwnership(t *testing.T) {
	t.Run("sub-agent owner that can hold handles", func(t *testing.T) {
		f := newAsyncLoadFixture(t)
		execution := tools.ExecutionContext{SessionKey: "s1", ProcessOwner: "sub_1", ProcessAsync: true}
		_, meta := f.runLoad(t, `{"run":"ext_search","arguments":{"query":"owned","wait_ms":0}}`, execution)
		if meta.State != "running" {
			t.Fatalf("meta %+v", meta)
		}
		if mine, session := f.listed("sub_1"), f.listed("s1"); len(mine) != 1 || mine[0].ID != meta.Ref || len(session) != 0 {
			t.Fatalf("the handle belongs to the sub-agent: sub_1 %+v, s1 %+v", mine, session)
		}
		seen := f.executionOf(t, "owned")
		if seen.ProcessOwner != "sub_1" || !seen.ProcessAsync {
			t.Fatalf("the tool saw %+v", seen)
		}
	})
	t.Run("sub-agent owner that cannot hold handles", func(t *testing.T) {
		f := newAsyncLoadFixture(t)
		f.release("inline")
		execution := tools.ExecutionContext{SessionKey: "s1", ProcessOwner: "sub_1"}
		out, meta := f.runLoad(t, `{"run":"ext_search","arguments":{"query":"inline","wait_ms":0}}`, execution)
		if meta.State != "" || meta.Ref != "" || !strings.Contains(out, "result for inline") {
			t.Fatalf("a call that cannot own a handle runs in the call: %q meta %+v", out, meta)
		}
		if len(f.listed("sub_1")) != 0 || len(f.listed("s1")) != 0 {
			t.Fatal("no handle may exist")
		}
	})
}

func TestLazyExtensionAsyncBatchMixesAsyncSyncAndMCPItems(t *testing.T) {
	f := newAsyncLoadFixture(t)
	f.release("fast")
	execution := tools.ExecutionContext{SessionKey: "s1", NestedParallel: 4}
	out, meta := f.runLoad(t, lazyItems(
		lazyItem("ext_search", `{"query":"fast"}`),
		lazyItem("peek", `{}`),
		lazyItem("mcp:docs:lookup", `{}`),
		lazyItem("ext_crawl", `{"query":"pages","wait_ms":0}`),
		lazyItem("ext_search", `{"query":"slow","wait_ms":0}`),
	), execution)
	for _, want := range []string{"== 1 ext_search", "result for fast", "== 2 peek", "peeked", "== 3 mcp:docs:lookup", "found", "== 4 ext_crawl", "== 5 ext_search"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if meta.State != "running" || !meta.OK {
		t.Fatalf("batch meta %+v, want OK and running", meta)
	}
	items := f.listed("s1")
	kinds := map[asyncmgr.Kind]int{}
	for _, item := range items {
		kinds[item.Kind]++
	}
	if len(items) != 3 || kinds["ext_search"] != 2 || kinds["ext_crawl"] != 1 {
		t.Fatalf("handles = %+v", items)
	}
	for _, id := range []string{"xc_", "xs_"} {
		if !strings.Contains(out, id) {
			t.Errorf("output lacks a %s handle:\n%s", id, out)
		}
	}
}

func TestLazyExtensionAsyncBatchMetaCarriesTheLiveState(t *testing.T) {
	f := newAsyncLoadFixture(t)
	f.release("fast")
	for _, tc := range []struct {
		name      string
		items     []string
		wantState string
		wantOK    bool
		wantCode  string
	}{
		{"running", []string{lazyItem("ext_search", `{"query":"a","wait_ms":0}`), lazyItem("peek", `{}`)}, "running", true, ""},
		{"queued", []string{lazyItem("ext_search", `{"query":"b","wait_ms":0,"queued":true}`), lazyItem("peek", `{}`)}, "queued", true, ""},
		{"running beats queued", []string{lazyItem("ext_search", `{"query":"c","wait_ms":0,"queued":true}`), lazyItem("ext_crawl", `{"query":"d","wait_ms":0}`)}, "running", true, ""},
		{"finished items carry no state", []string{lazyItem("ext_search", `{"query":"fast"}`), lazyItem("peek", `{}`)}, "", true, ""},
		{"failed item beside a running one", []string{lazyItem("ext_search", `{"query":"e","wait_ms":0}`), lazyItem("ext_search", `{}`)}, "running", false, "validation_failed"},
		{"failed item alone", []string{lazyItem("peek", `{}`), lazyItem("ext_search", `{}`)}, "", false, "validation_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, meta := f.runLoad(t, lazyItems(tc.items...), tools.ExecutionContext{SessionKey: "s1", NestedParallel: 4})
			if meta.State != tc.wantState || meta.OK != tc.wantOK || meta.Code != tc.wantCode {
				t.Fatalf("meta %+v, want state %q ok %v code %q\n%s", meta, tc.wantState, tc.wantOK, tc.wantCode, out)
			}
			if meta.Ref != "" {
				t.Fatalf("a batch has no single handle to reference: %+v", meta)
			}
		})
	}
}

func TestAggregateLazyMetaStates(t *testing.T) {
	item := func(ok bool, state, code string) lazyRun {
		return lazyRun{meta: &tools.ToolMeta{V: 1, OK: ok, State: state, Code: code, Status: tools.StatusOK}}
	}
	for _, tc := range []struct {
		name string
		runs []lazyRun
		want tools.ToolMeta
		ok   bool
	}{
		{"none", nil, tools.ToolMeta{}, false},
		{"all done", []lazyRun{item(true, "", ""), item(true, "done", "")}, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}, true},
		{"running", []lazyRun{item(true, "", ""), item(true, "running", "")}, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: "running"}, true},
		{"queued", []lazyRun{item(true, "queued", ""), item(true, "", "")}, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: "queued"}, true},
		{"queued then running", []lazyRun{item(true, "queued", ""), item(true, "running", "")}, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: "running"}, true},
		{"running then queued", []lazyRun{item(true, "running", ""), item(true, "queued", "")}, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, State: "running"}, true},
		{"failed and running", []lazyRun{item(false, "", "boom"), item(true, "running", "")}, tools.ToolMeta{V: 1, Code: "boom", Status: tools.StatusError, State: "running"}, true},
		{"failed without code", []lazyRun{item(false, "", "")}, tools.ToolMeta{V: 1, Code: "tool_execution_failed", Status: tools.StatusError}, true},
		{"an item without meta", []lazyRun{item(true, "running", ""), {}}, tools.ToolMeta{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := aggregateLazyMeta(tc.runs)
			if ok != tc.ok || got.V != tc.want.V || got.OK != tc.want.OK || got.State != tc.want.State || got.Code != tc.want.Code || got.Status != tc.want.Status {
				t.Fatalf("aggregateLazyMeta = %+v, %v; want %+v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// An item of a batch that has to wait for a slot may hold a later one back, so it is told
// (BatchWaiting) and returns its handle after the async default block, not the tool's long
// default. The last runnable item, an item of a batch with a slot for each, and an item that was
// refused before it started hold nobody back; a batch that is itself held keeps every item held.
func TestLazyExtensionAsyncBatchWaitingOfHeldItems(t *testing.T) {
	type item struct {
		query string
		fast  bool // released before the run: it ends within the block
	}
	for _, tc := range []struct {
		name      string
		items     []any // item, or the string "nope" for an item refused before it starts
		limit     int
		outerHeld bool
		want      map[string]bool
	}{
		{"fewer slots than items", []any{item{"a", false}, item{"b", true}}, 1, false, map[string]bool{"a": true, "b": false}},
		{"a slot for each item", []any{item{"a", true}, item{"b", true}}, 2, false, map[string]bool{"a": false, "b": false}},
		{"more slots than items", []any{item{"a", true}, item{"b", true}}, 8, false, map[string]bool{"a": false, "b": false}},
		{"refused item between", []any{item{"a", false}, "nope", item{"b", true}}, 1, false, map[string]bool{"a": true, "b": false}},
		{"refused item after the last runnable", []any{item{"a", true}, "nope"}, 1, false, map[string]bool{"a": false}},
		{"three items one slot", []any{item{"a", false}, item{"b", false}, item{"c", true}}, 1, false, map[string]bool{"a": true, "b": true, "c": false}},
		{"the batch is held", []any{item{"a", false}, item{"b", false}}, 1, true, map[string]bool{"a": true, "b": true}},
		{"the batch is held with a slot for each", []any{item{"a", false}, item{"b", false}}, 2, true, map[string]bool{"a": true, "b": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAsyncLoadFixture(t)
			var entries []string
			for _, value := range tc.items {
				switch it := value.(type) {
				case item:
					if it.fast {
						f.release(it.query)
					}
					entries = append(entries, lazyItem("ext_search", fmt.Sprintf(`{"query":%q}`, it.query)))
				default:
					entries = append(entries, lazyItem("no_such_tool", `{}`))
				}
			}
			execution := tools.ExecutionContext{SessionKey: "s1", NestedParallel: tc.limit, BatchWaiting: tc.outerHeld}
			begun := time.Now()
			out, _ := f.runLoad(t, lazyItems(entries...), execution)
			if time.Since(begun) > 20*time.Second {
				t.Fatalf("the batch waited the tool's default block: %v\n%s", time.Since(begun), out)
			}
			for query, want := range tc.want {
				if got := f.executionOf(t, query).BatchWaiting; got != want {
					t.Errorf("item %s saw BatchWaiting %v, want %v", query, got, want)
				}
			}
		})
	}
}
