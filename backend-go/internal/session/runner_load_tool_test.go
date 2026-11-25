package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"math/rand"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/checkpoint"
	"jad/backend-go/internal/imageresize"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
	"jad/backend-go/internal/tools/native"
)

// loadToolCatalog holds the real load_tool and these lazy tools, gated by one set: exec (native), a
// MCP write, a plan-guarded read and the leaf tool of the budget tests.
func loadToolCatalog(t *testing.T, release <-chan struct{}, executed chan<- string) *tools.Catalog {
	t.Helper()
	schema := json.RawMessage(`{"type":"object"}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	execute := func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
		return okResult("ran"), nil
	}
	leaf := leafTool(t, release, executed)
	leaf.Definition.ID, leaf.Definition.Source = "extension.leaf", "extension"
	lazy := []tools.Tool{
		{Definition: tools.Definition{ID: "mcp:docs:write", Source: "mcp", Server: "docs", Name: "mcp_docs_write_0123456789", Description: "Write.", InputSchema: schema}, Validator: validator, ExecuteResult: execute},
		{Definition: tools.Definition{ID: "extension.peek", Source: "extension", Name: "peek", Description: "Peek.", InputSchema: schema}, Validator: validator, ReadOnly: true, PlanGuarded: true, ExecuteResult: execute},
		leaf,
	}
	set := tools.NewLazySet([]string{"mcp:docs:write", "peek", "leaf"}, 256, nil)
	set.Bind(lazy)
	loadTool, err := native.NewLoadToolTool(set, 16)
	if err != nil {
		t.Fatal(err)
	}
	// exec is a native tool: always listed, never lazy, so it is registered as it is.
	registered := []tools.Tool{loadTool, {Definition: tools.Definition{ID: "native.exec", Source: "native", Name: "exec", Description: "Run.", InputSchema: schema}, Validator: validator, ReadOnly: true, ExecuteResult: execute}}
	for _, tool := range lazy {
		gated, ok := set.GateFor(tool)
		if !ok {
			t.Fatalf("the set did not gate %s", tool.Definition.Name)
		}
		registered = append(registered, gated)
	}
	catalog, err := tools.NewCatalog(registered)
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func loadToolCall(id, arguments string) json.RawMessage {
	encoded, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": id, "name": "load_tool", "arguments": arguments})
	return encoded
}

// A load_tool run is judged as the tool it runs: a run of an MCP tool by its source under
// checkpoint.include_mcp_tools, and a list, a describe, a pattern or a plan-guarded target does not.
// A native tool such as exec is never lazy, so it is called directly and judged by its own name; a
// run that names it runs nothing (the runner refuses it) and takes no checkpoint.
func TestRoundChangesWorkspaceJudgesALoadToolRunByItsTarget(t *testing.T) {
	catalog := loadToolCatalog(t, nil, nil)
	for _, includeMCP := range []bool{true, false} {
		run := checkpoint.NewRun(checkpoint.NewService(checkpoint.Options{Settings: sessionfs.CheckpointSettings{Enabled: true, SnapshotOn: "first_mutation", IncludeMCPTools: includeMCP}}), "turn", 1)
		if run == nil {
			t.Fatal("no checkpoint run")
		}
		for name, tc := range map[string]struct {
			call json.RawMessage
			want bool
		}{
			"run mcp write":      {loadToolCall("c2", `{"run":"mcp:docs:write"}`), includeMCP},
			"run mcp by name":    {loadToolCall("c3", `{"run":"mcp_docs_write_0123456789"}`), includeMCP},
			"list":               {loadToolCall("c4", `{}`), false},
			"describe":           {loadToolCall("c5", `{"names":["peek"]}`), false},
			"describe by name":   {loadToolCall("c5n", `{"name":["peek"]}`), false},
			"describe a write":   {loadToolCall("c5g", `{"name":"mcp:docs:write"}`), false},
			"filter a write":     {loadToolCall("c5w", `{"filter":["mcp_docs_write*"]}`), false},
			"filter":             {loadToolCall("c5f", `{"filter":["peek"]}`), false},
			"run a pattern":      {loadToolCall("c6", `{"run":"*"}`), false},
			"run a server glob":  {loadToolCall("c7", `{"run":"mcp:docs:*"}`), false},
			"run a plain target": {loadToolCall("c8", `{"run":"peek"}`), false},
			"run a native tool":  {loadToolCall("c9", `{"run":"exec"}`), false},
			"run a native ID":    {loadToolCall("c10", `{"run":"native.exec"}`), false},
		} {
			if got := roundChangesWorkspace(catalog, []json.RawMessage{tc.call}, run); got != tc.want {
				t.Errorf("include_mcp_tools=%v, %s: roundChangesWorkspace = %v, want %v", includeMCP, name, got, tc.want)
			}
		}
		// A direct call of the lazy tool is judged by its own name as before.
		if got := roundChangesWorkspace(catalog, []json.RawMessage{call("exec", `{}`)}, run); !got {
			t.Errorf("include_mcp_tools=%v: a direct exec call must still take the checkpoint", includeMCP)
		}
	}
}

// A run of a tool a plan-mode catalog guards is not a change: the guard refuses it first.
func TestRoundChangesWorkspaceSkipsAPlanGuardedLoadToolRun(t *testing.T) {
	catalog := loadToolCatalog(t, nil, nil)
	if !catalog.IsPlanGuardedCall(loadToolCall("c1", `{"run":"peek"}`)) || catalog.IsPlanGuardedCall(loadToolCall("c2", `{"run":"exec"}`)) {
		t.Fatal("IsPlanGuardedCall must follow the target of a load_tool run")
	}
}

// A load_tool run of a leaf tool takes one token of the leaf budget for the whole call and runs the
// leaf inline: the runner itself is no leaf, so no nested wait on the budget can form, and a batch of
// such runs finishes with a budget of one.
func TestLoadToolRunOfALeafTakesOneTokenAndRunsInline(t *testing.T) {
	budget := tools.NewLeafBudget(1)
	release := make(chan struct{})
	close(release)
	executed := make(chan string, 4)
	catalog := loadToolCatalog(t, release, executed)
	runCall := func(id string) json.RawMessage { return loadToolCall(id, `{"run":"leaf"}`) }
	if !catalog.IsLeafCall(runCall("a")) || catalog.IsLeafCall(loadToolCall("l", `{}`)) {
		t.Fatal("IsLeafCall must follow the target of a run, and a list is no leaf")
	}
	runWithin(t, "load_tool leaf batch", func() {
		round, err := executeToolRound(context.Background(), catalog, []json.RawMessage{runCall("a"), runCall("b")}, tools.ExecutionContext{}, 8, "", budget, nil)
		if err != nil {
			t.Error(err)
		}
		if len(round.Completed) != 2 {
			t.Errorf("completed = %d, want 2", len(round.Completed))
		}
		for _, output := range round.Completed {
			if !strings.Contains(string(output), "done") {
				t.Errorf("output = %s, want the leaf's own result", output)
			}
		}
	})
	if len(executed) != 2 {
		t.Fatalf("executed %d leaf calls, want 2", len(executed))
	}
}

// An image a load_tool run of an MCP tool returns is resized as an MCP result: the resizer
// finds the source of the call through the run's catalog, and a run of a native tool or a list is
// not an MCP call.
func TestImageResizeSeesTheSourceOfALoadToolRunTarget(t *testing.T) {
	catalog := loadToolCatalog(t, nil, nil)
	random := rand.New(rand.NewSource(1))
	picture := image.NewNRGBA(image.Rect(0, 0, 300, 300))
	for index := range picture.Pix {
		picture.Pix[index] = uint8(random.Intn(256))
	}
	for index := 3; index < len(picture.Pix); index += 4 {
		picture.Pix[index] = 255
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes())
	output := func(callID string) []byte {
		item, _ := json.Marshal(map[string]any{"type": "function_call_output", "call_id": callID, "output": []any{map[string]any{"type": "input_image", "image_url": url, "detail": "auto"}}})
		return item
	}
	history := [][]byte{
		loadToolCall("m", `{"run":"mcp:docs:write"}`), output("m"),
		loadToolCall("n", `{"run":"exec"}`), output("n"),
		loadToolCall("l", `{}`), output("l"),
	}
	resizer := imageresize.New(imageresize.Options{MaxEdgePx: 100, MaxBytes: 1 << 20, MaxPixels: 4_000_000, JPEGQuality: 85, CacheEntries: 8}, []string{"mcp"})
	sent, stats := resizer.Apply(history, catalog.SourceOf)
	if stats.Resized != 1 || bytes.Equal(sent[1], history[1]) || !bytes.Equal(sent[3], history[3]) || !bytes.Equal(sent[5], history[5]) {
		t.Fatalf("resized %d images; the run of the MCP tool must be the only one changed", stats.Resized)
	}
}

// asyncLoadToolCatalog holds the real load_tool, a lazy extension tool that starts an async handle
// through the extension API (ext_search; query "fast" ends within the call, any other query runs
// until the host closes) and a lazy synchronous one (peek), gated by one set on a shared AsyncHost.
// executions reports the context each ext_search query was run with.
func asyncLoadToolCatalog(t *testing.T) (catalog *tools.Catalog, executions func(query string) tools.ExecutionContext) {
	t.Helper()
	cfg := asyncmgr.DefaultConfig()
	cfg.DefaultWaitMs, cfg.MinWaitMs = 20, 0
	host, err := native.NewAsyncHost(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	spec := extension.AsyncSpec{Kind: "ext_search", IDPrefix: "xs_", Noun: "Search", DefaultWaitMs: 60_000}
	runner, err := extension.BindAsync(host.ExtensionAsyncHost(), spec)
	if err != nil {
		t.Fatal(err)
	}
	const schema = `{"type":"object","properties":{"query":{"type":"string"},"wait_ms":{"type":"integer"}},"additionalProperties":false}`
	validator, err := tools.CompileSchema(json.RawMessage(schema))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[string]tools.ExecutionContext{}
	okMeta := tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}
	lazy := []tools.Tool{
		{
			Definition:         tools.Definition{ID: "extension.ext_search", Source: "extension", Name: "ext_search", Description: "Searches in the background.", InputSchema: json.RawMessage(schema)},
			Validator:          validator,
			ReadOnly:           true,
			NormalizeArguments: extension.NormalizeAsyncWaitArguments,
			ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
				query, _ := arguments["query"].(string)
				mu.Lock()
				seen[query] = execution
				mu.Unlock()
				return runner.Start(ctx, extension.AsyncRequest{
					Execution: execution,
					Label:     extension.FormatAsyncLabel(spec, query),
					WaitMs:    extension.WaitArgument(arguments),
					Run: func(runCtx context.Context, report *extension.AsyncReporter) extension.AsyncOutcome {
						report.Progress("working on " + query)
						if query != "fast" {
							<-runCtx.Done()
						}
						return extension.AsyncOutcome{Result: tools.Result{Body: "result for " + query, Meta: okMeta}}
					},
				})
			},
		},
		{
			Definition: tools.Definition{ID: "extension.peek", Source: "extension", Name: "peek", Description: "Peek.", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ReadOnly:   true,
			ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
				return okResult("peeked"), nil
			},
		},
	}
	set := tools.NewLazySet([]string{"ext_search", "peek"}, 256, nil)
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
	catalog, err = tools.NewCatalog(registered)
	if err != nil {
		t.Fatal(err)
	}
	return catalog, func(query string) tools.ExecutionContext {
		mu.Lock()
		defer mu.Unlock()
		return seen[query]
	}
}

// A load_tool run, single or in a batch, of a lazy extension tool that starts an async handle
// reaches the round as a running call: the handle state and reference are in the call's meta, in the
// meta the round publishes and in the transcript meta that is stored.
func TestRoundCarriesTheRunningStateOfALazyExtensionAsyncRun(t *testing.T) {
	catalog, executions := asyncLoadToolCatalog(t)
	var mu sync.Mutex
	published := map[string]*tools.ToolMeta{}
	publish := func(output json.RawMessage, meta *tools.ToolMeta) {
		mu.Lock()
		defer mu.Unlock()
		published[functionCallID(output)] = meta
	}
	calls := []json.RawMessage{
		loadToolCall("c1", `{"run":"ext_search","arguments":{"query":"single","wait_ms":0}}`),
		loadToolCall("c2", `{"items":[{"run":"ext_search","arguments":{"query":"batched","wait_ms":0}},{"run":"peek"}]}`),
		loadToolCall("c3", `{"items":[{"run":"peek"}]}`),
	}
	execution := tools.ExecutionContext{SessionKey: "s1"}
	round, err := executeToolRound(context.Background(), catalog, calls, execution, 8, "", tools.NewLeafBudget(8), publish)
	if err != nil {
		t.Fatal(err)
	}
	if len(round.Completed) != 3 {
		t.Fatalf("completed = %d, want 3", len(round.Completed))
	}
	single, batch, done := round.MetaByCallID["c1"], round.MetaByCallID["c2"], round.MetaByCallID["c3"]
	if single == nil || single.State != "running" || !strings.HasPrefix(single.Ref, "xs_") || !single.OK {
		t.Fatalf("single run meta = %+v", single)
	}
	if batch == nil || batch.State != "running" || !batch.OK || batch.Ref != "" {
		t.Fatalf("batch meta = %+v", batch)
	}
	if done == nil || done.State != "" || !done.OK {
		t.Fatalf("a batch with no handle must carry no state: %+v", done)
	}
	if !strings.Contains(string(round.Completed[0]), single.Ref) {
		t.Errorf("the output of c1 does not name its handle %s: %s", single.Ref, round.Completed[0])
	}
	mu.Lock()
	defer mu.Unlock()
	for id, want := range map[string]*tools.ToolMeta{"c1": single, "c2": batch, "c3": done} {
		got := published[id]
		if got == nil || got.State != want.State || got.Ref != want.Ref {
			t.Errorf("published meta of %s = %+v, want state %q ref %q", id, got, want.State, want.Ref)
		}
		stored := toTranscriptToolMeta(round.MetaByCallID[id])
		if stored == nil || stored.State != want.State || stored.Ref != want.Ref {
			t.Errorf("transcript meta of %s = %+v, want state %q ref %q", id, stored, want.State, want.Ref)
		}
	}
	if seen := executions("single"); !seen.ViaRunner || seen.SessionKey != "s1" || seen.CallID != "c1" {
		t.Errorf("the tool saw %+v", seen)
	}
}

// With fewer slots than calls, the calls that hold a later one back are held (BatchWaiting) and, as
// the items of a held load_tool batch are, return their handle after the async default block; the
// last call and a call with a slot for each are not.
func TestRoundHoldsLazyExtensionAsyncRunsLikeAnyOtherCall(t *testing.T) {
	catalog, executions := asyncLoadToolCatalog(t)
	calls := []json.RawMessage{
		loadToolCall("c1", `{"run":"ext_search","arguments":{"query":"held"}}`),
		loadToolCall("c2", `{"items":[{"run":"ext_search","arguments":{"query":"in-held-batch"}}]}`),
		loadToolCall("c3", `{"run":"ext_search","arguments":{"query":"fast"}}`),
	}
	round, err := executeToolRound(context.Background(), catalog, calls, tools.ExecutionContext{SessionKey: "s1"}, 1, "", tools.NewLeafBudget(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c1", "c2"} {
		if meta := round.MetaByCallID[id]; meta == nil || meta.State != "running" {
			t.Errorf("held call %s meta = %+v, want running", id, meta)
		}
	}
	if meta := round.MetaByCallID["c3"]; meta == nil || meta.State != "" || !meta.OK {
		t.Errorf("the last call ends within its block: %+v", meta)
	}
	for query, want := range map[string]bool{"held": true, "in-held-batch": true, "fast": false} {
		if got := executions(query).BatchWaiting; got != want {
			t.Errorf("%s saw BatchWaiting %v, want %v", query, got, want)
		}
	}
}
