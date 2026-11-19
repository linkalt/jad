package native

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callWithMeta(t *testing.T, catalog *tools.Catalog, name, arguments string, execution tools.ExecutionContext) (json.RawMessage, *tools.ToolMeta) {
	t.Helper()
	call, err := json.Marshal(map[string]string{
		"type":      "function_call",
		"call_id":   "outer-meta-1",
		"name":      name,
		"arguments": arguments,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, execution)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Output, meta
}

func newMetaTestCatalog(t *testing.T, loadMax int, hooks sessionfs.HooksSettings, extra ...tools.Tool) (*tools.Catalog, *tools.LazySet) {
	t.Helper()
	schema := json.RawMessage(`{"type":"object"}`)
	validator := mustSchema(t, `{"type":"object"}`)
	okTool := func(name string, readOnly bool) tools.Tool {
		return tools.Tool{
			Definition: tools.Definition{ID: "extension." + name, Source: "extension", Name: name, Description: name + ".", InputSchema: schema},
			Validator:  validator,
			ReadOnly:   readOnly,
			Execute: func(context.Context, map[string]any, tools.ExecutionContext) (string, error) {
				return "ok-" + name, nil
			},
		}
	}
	failResultTool := tools.Tool{
		Definition: tools.Definition{ID: "extension.failx", Source: "extension", Name: "failx", Description: "fails with x.", InputSchema: schema},
		Validator:  validator,
		ReadOnly:   true,
		ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return tools.Result{
				Error: "x",
				Body:  "failed x",
				Meta:  tools.ToolMeta{V: 1, OK: false, Code: "x", Status: tools.StatusError},
			}, nil
		},
	}
	boomTool := tools.Tool{
		Definition: tools.Definition{ID: "extension.boom", Source: "extension", Name: "boom", Description: "panics.", InputSchema: schema},
		Validator:  validator,
		ReadOnly:   true,
		Execute:    func(context.Context, map[string]any, tools.ExecutionContext) (string, error) { panic("boom") },
	}
	lazy := append([]tools.Tool{okTool("peek", true), okTool("peek2", true), failResultTool, boomTool}, extra...)
	patterns := make([]string, 0, len(lazy))
	for _, tool := range lazy {
		patterns = append(patterns, tool.Definition.Name)
	}
	set := tools.NewLazySet(patterns, 256, nil)
	set.Bind(lazy)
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
	return catalog, set
}

func TestLoadToolMetaSingleRun(t *testing.T) {
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		t.Run(string(format), func(t *testing.T) {
			cat, _ := newMetaTestCatalog(t, 16, sessionfs.HooksSettings{})
			cat = cat.WithResultFormat(format)

			_, meta := callWithMeta(t, cat, "load_tool", `{"run":"peek","arguments":{}}`, tools.ExecutionContext{})
			if meta == nil || meta.V != 1 || !meta.OK || meta.Status != tools.StatusOK {
				t.Fatalf("succeeding target meta = %+v, want V:1 OK:true Status:ok", meta)
			}

			_, failMeta := callWithMeta(t, cat, "load_tool", `{"run":"failx","arguments":{}}`, tools.ExecutionContext{})
			if failMeta == nil || failMeta.V != 1 || failMeta.OK || failMeta.Code != "x" || failMeta.Status != tools.StatusError {
				t.Fatalf("failing ExecuteResult target meta = %+v, want V:1 OK:false Code:x Status:error", failMeta)
			}
		})
	}
}

func TestLoadToolMetaSingleRunRefusals(t *testing.T) {
	cat, _ := newMetaTestCatalog(t, 1, sessionfs.HooksSettings{})

	cases := []struct {
		name       string
		args       string
		wantStatus tools.Status
		wantCode   string
	}{
		{
			name:       "unknown_lazy_tool",
			args:       `{"run":"missing"}`,
			wantStatus: tools.StatusInvalidInput,
			wantCode:   "unknown_lazy_tool",
		},
		{
			name:       "pattern_in_run",
			args:       `{"run":"mcp:docs:*"}`,
			wantStatus: tools.StatusInvalidInput,
			wantCode:   "invalid_input",
		},
		{
			name:       "names_and_run_combined",
			args:       `{"names":["peek"],"run":"peek"}`,
			wantStatus: tools.StatusInvalidInput,
			wantCode:   "invalid_input",
		},
		{
			name:       "names_over_limit",
			args:       `{"names":["*"]}`,
			wantStatus: tools.StatusError,
			wantCode:   "batch_too_large",
		},
		{
			name:       "runs_over_limit",
			args:       runsArguments(runItem("peek"), runItem("peek2")),
			wantStatus: tools.StatusError,
			wantCode:   "batch_too_large",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, meta := callWithMeta(t, cat, "load_tool", tc.args, tools.ExecutionContext{})
			if meta == nil || meta.V != 1 || meta.OK || meta.Status != tc.wantStatus || meta.Code != tc.wantCode {
				t.Fatalf("meta = %+v, want OK:false Status:%s Code:%s", meta, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestLoadToolMetaBatch(t *testing.T) {
	cat, _ := newMetaTestCatalog(t, 16, sessionfs.HooksSettings{})

	t.Run("all_succeed", func(t *testing.T) {
		_, meta := callWithMeta(t, cat, "load_tool", runsArguments(runItem("peek"), runItem("peek2")), tools.ExecutionContext{NestedParallel: 4})
		if meta == nil || meta.V != 1 || !meta.OK || meta.Status != tools.StatusOK || meta.Code != "" {
			t.Fatalf("meta = %+v, want OK:true Status:ok", meta)
		}
	})

	t.Run("mixed_first_refused", func(t *testing.T) {
		_, meta := callWithMeta(t, cat, "load_tool", runsArguments(runItem("peek"), runItem("missing"), runItem("failx")), tools.ExecutionContext{NestedParallel: 4})
		if meta == nil || meta.V != 1 || meta.OK || meta.Status != tools.StatusError || meta.Code != "unknown_lazy_tool" {
			t.Fatalf("meta = %+v, want OK:false Status:error Code:unknown_lazy_tool", meta)
		}
	})

	t.Run("mixed_first_failed_target", func(t *testing.T) {
		_, meta := callWithMeta(t, cat, "load_tool", runsArguments(runItem("peek"), runItem("failx"), runItem("missing")), tools.ExecutionContext{NestedParallel: 4})
		if meta == nil || meta.V != 1 || meta.OK || meta.Status != tools.StatusError || meta.Code != "x" {
			t.Fatalf("meta = %+v, want OK:false Status:error Code:x", meta)
		}
	})
}

func TestLoadToolMetaBatchOnlyBlockedOrInvalidInput(t *testing.T) {
	t.Run("only_invalid_input", func(t *testing.T) {
		cat, _ := newMetaTestCatalog(t, 16, sessionfs.HooksSettings{})
		_, meta := callWithMeta(t, cat, "load_tool", runsArguments(runItem("missing")), tools.ExecutionContext{})
		if meta == nil || meta.V != 1 || meta.OK || meta.Status != tools.StatusError || meta.Code != "unknown_lazy_tool" {
			t.Fatalf("meta = %+v, want aggregate Status:error (not invalid_input) Code:unknown_lazy_tool", meta)
		}
	})

	t.Run("only_hook_blocked", func(t *testing.T) {
		hooks := eventSettings([]sessionfs.ToolEventHook{blockingHook("blocker", "peek", "exit 2")}, nil)
		cat, _ := newMetaTestCatalog(t, 16, hooks)
		_, meta := callWithMeta(t, cat, "load_tool", runsArguments(runItem("peek")), tools.ExecutionContext{})
		if meta == nil || meta.V != 1 || meta.OK || meta.Status != tools.StatusError || meta.Code != "blocked_by_hook" {
			t.Fatalf("meta = %+v, want aggregate Status:error (not blocked) Code:blocked_by_hook", meta)
		}
	})
}

func TestLoadToolMetaStoppedAndPanickingBatch(t *testing.T) {
	t.Run("stopped_run", func(t *testing.T) {
		f := newBatchFixture(t, 0, 16, sessionfs.HooksSettings{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		call, _ := json.Marshal(map[string]string{
			"type":      "function_call",
			"call_id":   "outer-stop-1",
			"name":      "load_tool",
			"arguments": runsArguments(runItem("peek"), runItem("nothing"), runItem("peek2")),
		})
		_, meta, err := f.catalog.ExecuteFunctionCallWithMeta(ctx, call, tools.ExecutionContext{NestedParallel: 4})
		if err != nil {
			t.Fatal(err)
		}
		if meta == nil || meta.V != 1 || meta.OK || meta.Status != tools.StatusError || meta.Code != "not_run" {
			t.Fatalf("meta = %+v, want OK:false Status:error Code:not_run", meta)
		}
	})

	t.Run("panicking_target", func(t *testing.T) {
		cat, _ := newMetaTestCatalog(t, 16, sessionfs.HooksSettings{})
		_, meta := callWithMeta(t, cat, "load_tool", runsArguments(runItem("boom")), tools.ExecutionContext{})
		if meta == nil || meta.V != 1 || meta.OK || meta.Status != tools.StatusError || meta.Code != "tool_execution_failed" {
			t.Fatalf("meta = %+v, want OK:false Status:error Code:tool_execution_failed", meta)
		}
	})
}

func TestLoadToolMetaDispatcherOnlyFakeLeavesSinkUntouched(t *testing.T) {
	cat, set := newMetaTestCatalog(t, 16, sessionfs.HooksSettings{})
	loadTool, err := NewLoadToolTool(set, 16)
	if err != nil {
		t.Fatal(err)
	}
	bare := struct{ tools.Dispatcher }{cat}
	defaultMeta := tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}

	singleSink := defaultMeta
	singleArgs, _ := tools.DecodeArguments([]byte(`{"run":"failx","arguments":{}}`))
	if _, err := loadTool.ExecuteOutput(context.Background(), singleArgs, tools.ExecutionContext{CallID: "c1", Dispatcher: bare, MetaSink: &singleSink}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(singleSink, defaultMeta) {
		t.Fatalf("single run with Dispatcher-only fake: sink = %+v, want untouched %+v", singleSink, defaultMeta)
	}

	batchSink := defaultMeta
	batchArgs, _ := tools.DecodeArguments([]byte(runsArguments(runItem("failx"))))
	if _, err := loadTool.ExecuteOutput(context.Background(), batchArgs, tools.ExecutionContext{CallID: "c2", Dispatcher: bare, MetaSink: &batchSink}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(batchSink, defaultMeta) {
		t.Fatalf("batch with Dispatcher-only fake: sink = %+v, want untouched %+v", batchSink, defaultMeta)
	}
}

func TestLoadToolMetaParallelFiftyItems(t *testing.T) {
	f := newBatchFixture(t, 0, 100, sessionfs.HooksSettings{})
	items := make([]string, 0, 50)
	for index := 0; index < 50; index++ {
		items = append(items, `{"run":"`+[]string{"peek", "peek2", "peek3"}[index%3]+`","arguments":{"n":`+strconv.Itoa(index)+`}}`)
	}
	_, meta := callWithMeta(t, f.catalog, "load_tool", runsArguments(items...), tools.ExecutionContext{NestedParallel: 8, NestedOrdered: true})
	if meta == nil || meta.V != 1 || !meta.OK || meta.Status != tools.StatusOK {
		t.Fatalf("50-item parallel batch meta = %+v, want OK:true Status:ok", meta)
	}
}
