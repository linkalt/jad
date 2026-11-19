package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func decodeEnvelopeRawOutput(t *testing.T, raw json.RawMessage) (string, json.RawMessage) {
	t.Helper()
	var env struct {
		Type   string          `json:"type"`
		CallID string          `json:"call_id"`
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("Unmarshal(envelope) error = %v", err)
	}
	if env.Type != "function_call_output" {
		t.Fatalf("envelope type = %q, want function_call_output", env.Type)
	}
	return env.CallID, env.Output
}

func makeTwoKindTools(t *testing.T, base Tool, idPrefix, idSep, namePrefix string, buildResult func(args map[string]any, execution ExecutionContext) Result) (resultTool, outputTool Tool) {
	t.Helper()

	resultTool = namedTool(t, base, idPrefix+idSep+"result", namePrefix+"_result")
	resultTool.ExecuteResult = func(_ context.Context, args map[string]any, execution ExecutionContext) (Result, error) {
		if buildResult != nil {
			return buildResult(args, execution), nil
		}
		exit := 2
		return Result{
			Head: []Information{{Key: "exit", Value: exit}},
			Body: fmt.Sprintf("result:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded),
			Meta: ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: StatusError, ExitCode: &exit},
		}, nil
	}

	outputTool = namedTool(t, base, idPrefix+idSep+"output", namePrefix+"_output")
	outputTool.ExecuteResult = nil
	outputTool.ExecuteOutput = func(_ context.Context, args map[string]any, execution ExecutionContext) (json.RawMessage, error) {
		return MarshalJSON([]map[string]any{
			{"type": "input_text", "text": fmt.Sprintf("output:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded)},
		})
	}

	return resultTool, outputTool
}

func TestPlanModeCallsMarksExecuteResult(t *testing.T) {
	base := testTool(t)
	var seenPlanMode bool
	resTool := namedTool(t, base, "native.res", "res_tool")
	resTool.ReadOnly = true
	resTool.ExecuteResult = func(_ context.Context, _ map[string]any, execution ExecutionContext) (Result, error) {
		seenPlanMode = execution.PlanMode
		return Result{Body: "ok", Meta: ToolMeta{V: 1, OK: true, Status: StatusOK}}, nil
	}

	catalog := newTestCatalog(t, resTool)
	planned, err := catalog.PlanMode(nil)
	if err != nil {
		t.Fatalf("PlanMode() error = %v", err)
	}

	if _, err := planned.ExecuteFunctionCall(context.Background(), callJSON(t, "c-pm", "res_tool", `{"command":"look"}`), ExecutionContext{}); err != nil {
		t.Fatalf("ExecuteFunctionCall() error = %v", err)
	}
	if !seenPlanMode {
		t.Fatal("ExecuteResult tool did not see PlanMode == true under PlanMode")
	}
}

func TestPlanModeGuardRefusalAndPassThroughAcrossExecutors(t *testing.T) {
	base := testTool(t)
	resultTool, outputTool := makeTwoKindTools(t, base, "native.guard", ".", "guard", func(args map[string]any, execution ExecutionContext) Result {
		return Result{
			Body: fmt.Sprintf("result:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded),
			Meta: ToolMeta{V: 1, OK: true, Status: StatusOK},
		}
	})

	const customReason = "Plan mode: use a <read-only> command & inspect instead."
	configure := func(tool Tool) Tool {
		tool.ReadOnly = true
		tool.MayChangeFiles = func(args map[string]any) bool { return args["command"] == "write" }
		tool.PlanModeRefusal = func(args map[string]any, _ *ExecutionContext) string {
			if args["command"] == "write" {
				return customReason
			}
			return ""
		}
		return tool
	}

	cat := newTestCatalog(t, configure(resultTool), configure(outputTool))
	planned, err := cat.PlanMode(nil)
	if err != nil {
		t.Fatalf("PlanMode() error = %v", err)
	}

	wantMeta := ToolMeta{V: 1, OK: false, Code: PlanModeErrorCode, Status: StatusForbidden}
	wantHead, err := MarshalJSON(map[string]string{"error": PlanModeErrorCode, "msg": customReason})
	if err != nil {
		t.Fatalf("MarshalJSON() error = %v", err)
	}
	want := string(wantHead) + "\n"

	for _, kind := range []struct {
		name         string
		isOutputKind bool
	}{
		{name: "guard_result"},
		{name: "guard_output", isOutputKind: true},
	} {
		t.Run(kind.name+"/refused", func(t *testing.T) {
			callID := "c-ref-" + kind.name
			call := callJSON(t, callID, kind.name, `{"command":"write"}`)

			raw, meta, err := planned.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			_, got := decodeOutput(t, raw)
			if got != want {
				t.Fatalf("output = %q, want %q", got, want)
			}
			if kind.isOutputKind {
				_, rawOut := decodeEnvelopeRawOutput(t, raw)
				wantRaw, err := MarshalJSON(want)
				if err != nil {
					t.Fatalf("MarshalJSON(want) error = %v", err)
				}
				if !bytes.Equal(rawOut, wantRaw) {
					t.Fatalf("ExecuteOutput raw output = %s, want MarshalJSON %s", rawOut, wantRaw)
				}
			}
			if meta == nil || !reflect.DeepEqual(*meta, wantMeta) {
				t.Fatalf("meta = %+v, want %+v", meta, wantMeta)
			}
		})

		t.Run(kind.name+"/allowed", func(t *testing.T) {
			call := callJSON(t, "c-ok-"+kind.name, kind.name, `{"command":"read"}`)
			raw, meta, err := planned.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			if !strings.Contains(string(raw), "pm=true:pg=true") {
				t.Fatalf("output = %s, want pm=true:pg=true", raw)
			}
			if meta == nil || !meta.OK || meta.Status != StatusOK {
				t.Fatalf("meta = %+v, want OK", meta)
			}
		})
	}
}

func TestWithLazyGateDirectRefusalAcrossExecutors(t *testing.T) {
	base := testTool(t)
	resultTool, outputTool := makeTwoKindTools(t, base, "mcp:docs", ":", "docs&more", nil)
	for _, tool := range []*Tool{&resultTool, &outputTool} {
		tool.Definition.Source = "mcp"
	}

	set := NewLazySet([]string{"mcp:docs:*"}, 256, nil)
	set.Bind([]Tool{resultTool, outputTool})
	gatedResult, ok1 := set.Gate(resultTool)
	gatedOutput, ok2 := set.Gate(outputTool)
	if !ok1 || !ok2 {
		t.Fatal("expected both lazy tools to be gated")
	}
	if gatedResult.ExecuteResult != nil || gatedResult.ExecuteOutput == nil {
		t.Fatal("WithLazyGate must unify onto ExecuteOutput with ExecuteResult == nil")
	}

	cat := newTestCatalog(t, gatedResult, gatedOutput)

	wantMeta := ToolMeta{V: 1, OK: false, Code: "lazy_tool_not_loaded", Status: StatusError}
	want := `{"error":"lazy_tool_not_loaded","fix":{"use":"load_tool"}}` + "\n"

	for _, name := range []string{"docs&more_result", "docs&more_output"} {
		t.Run(name, func(t *testing.T) {
			callID := "c-lazy-" + name
			call := callJSON(t, callID, name, `{"command":"x"}`)

			raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			_, got := decodeOutput(t, raw)
			if got != want {
				t.Fatalf("output = %q, want %q", got, want)
			}
			if strings.Contains(got, name) || strings.Contains(got, `"run"`) {
				t.Fatalf("output leaked tool name or run field: %q", got)
			}
			_, rawOut := decodeEnvelopeRawOutput(t, raw)
			wantRaw, err := MarshalJSON(want)
			if err != nil {
				t.Fatalf("MarshalJSON(want) error = %v", err)
			}
			if !bytes.Equal(rawOut, wantRaw) {
				t.Fatalf("ExecuteOutput raw output = %s, want MarshalJSON %s", rawOut, wantRaw)
			}
			if meta == nil || !reflect.DeepEqual(*meta, wantMeta) {
				t.Fatalf("meta = %+v, want %+v", meta, wantMeta)
			}
		})
	}
}

func TestWithLazyGateViaRunnerParityAndMeta(t *testing.T) {
	base := testTool(t)
	resultTool, outputTool := makeTwoKindTools(t, base, "mcp:docs", ":", "docs", nil)
	for _, tool := range []*Tool{&resultTool, &outputTool} {
		tool.Definition.Source = "mcp"
	}

	set := NewLazySet([]string{"mcp:docs:*"}, 256, nil)
	set.Bind([]Tool{resultTool, outputTool})
	gatedResult, _ := set.Gate(resultTool)
	gatedOutput, _ := set.Gate(outputTool)

	eager := newTestCatalog(t, resultTool, outputTool)
	lazy := newTestCatalog(t, gatedResult, gatedOutput)

	t.Run("ExecuteResult matches eager output without double wrap and preserves meta", func(t *testing.T) {
		call := callJSON(t, "c-res-run", "docs_result", `{"command":"hi"}`)
		wantRaw, wantMeta, err := eager.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("eager error = %v", err)
		}
		gotRaw, gotMeta, err := lazy.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{ViaRunner: true})
		if err != nil {
			t.Fatalf("lazy error = %v", err)
		}
		_, wantText := decodeOutput(t, wantRaw)
		_, gotText := decodeOutput(t, gotRaw)
		if gotText != wantText {
			t.Fatalf("text mismatch:\ngot:\n%s\nwant:\n%s", gotText, wantText)
		}
		if gotMeta == nil || wantMeta == nil || !reflect.DeepEqual(gotMeta, wantMeta) {
			t.Fatalf("meta = %+v, want %+v", gotMeta, wantMeta)
		}
		if gotMeta.ExitCode == nil || *gotMeta.ExitCode != 2 || gotMeta.Code != "nonzero_exit" {
			t.Fatalf("unexpected inner meta = %+v", gotMeta)
		}
	})

	t.Run("ExecuteResult inner schema error propagates validation_failed meta", func(t *testing.T) {
		call := callJSON(t, "c-res-schema", "docs_result", `{}`)
		wantRaw, wantMeta, err := eager.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("eager error = %v", err)
		}
		gotRaw, gotMeta, err := lazy.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{ViaRunner: true})
		if err != nil {
			t.Fatalf("lazy error = %v", err)
		}
		_, wantText := decodeOutput(t, wantRaw)
		_, gotText := decodeOutput(t, gotRaw)
		if gotText != wantText {
			t.Fatalf("text mismatch:\ngot:\n%s\nwant:\n%s", gotText, wantText)
		}
		if gotMeta == nil || wantMeta == nil || !reflect.DeepEqual(gotMeta, wantMeta) {
			t.Fatalf("meta = %+v, want %+v", gotMeta, wantMeta)
		}
		if gotMeta.Code != "validation_failed" || gotMeta.Status != StatusInvalidInput || gotMeta.OK {
			t.Fatalf("meta = %+v, want validation_failed", gotMeta)
		}
	})

	t.Run("ExecuteOutput propagates inner meta", func(t *testing.T) {
		for _, tc := range []struct {
			label    string
			call     json.RawMessage
			wantCode string
		}{
			{
				label:    "ExecuteOutput ok",
				call:     callJSON(t, "c-out-ok", "docs_output", `{"command":"hi"}`),
				wantCode: "",
			},
			{
				label:    "ExecuteOutput schema error",
				call:     callJSON(t, "c-out-schema", "docs_output", `{}`),
				wantCode: "validation_failed",
			},
		} {
			wantRaw, wantMeta, err := eager.ExecuteFunctionCallWithMeta(context.Background(), tc.call, ExecutionContext{})
			if err != nil {
				t.Fatalf("%s eager error = %v", tc.label, err)
			}
			gotRaw, gotMeta, err := lazy.ExecuteFunctionCallWithMeta(context.Background(), tc.call, ExecutionContext{ViaRunner: true})
			if err != nil {
				t.Fatalf("%s lazy error = %v", tc.label, err)
			}
			if !bytes.Equal(gotRaw, wantRaw) {
				t.Fatalf("%s envelope = %s, want %s", tc.label, gotRaw, wantRaw)
			}
			if gotMeta == nil || wantMeta == nil || !reflect.DeepEqual(gotMeta, wantMeta) {
				t.Fatalf("%s meta = %+v, want %+v", tc.label, gotMeta, wantMeta)
			}
			if gotMeta.Code != tc.wantCode {
				t.Fatalf("%s meta.Code = %q, want %q", tc.label, gotMeta.Code, tc.wantCode)
			}
		}
	})
}

func TestDispatchCallWithMetaReturnsOutputAndMeta(t *testing.T) {
	base := testTool(t)
	resultTool, _ := makeTwoKindTools(t, base, "native.d", ".", "d", nil)
	cat := newTestCatalog(t, resultTool)
	exec := ExecutionContext{CallID: "c-dispatch"}
	args := map[string]any{"command": "check"}

	gotOut, err := DispatchCall(context.Background(), cat, "d_result", args, exec)
	if err != nil {
		t.Fatalf("DispatchCall() error = %v", err)
	}
	gotOutMeta, gotMeta, err := DispatchCallWithMeta(context.Background(), cat, "d_result", args, exec)
	if err != nil {
		t.Fatalf("DispatchCallWithMeta() error = %v", err)
	}
	if !bytes.Equal(gotOutMeta, gotOut) {
		t.Fatalf("output mismatch: %s vs %s", gotOutMeta, gotOut)
	}
	if gotMeta == nil || gotMeta.OK || gotMeta.Code != "nonzero_exit" || gotMeta.ExitCode == nil || *gotMeta.ExitCode != 2 {
		t.Fatalf("meta = %+v, want nonzero_exit with ExitCode 2", gotMeta)
	}
}
