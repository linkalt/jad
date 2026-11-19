package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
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

func makeThreeKindTools(t *testing.T, base Tool, idPrefix, idSep, namePrefix string, buildResult func(args map[string]any, execution ExecutionContext) Result) (execTool, resultTool, outputTool Tool) {
	t.Helper()

	execTool = namedTool(t, base, idPrefix+idSep+"exec", namePrefix+"_exec")
	execTool.Execute = func(_ context.Context, args map[string]any, execution ExecutionContext) (string, error) {
		return fmt.Sprintf("exec:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded), nil
	}

	resultTool = namedTool(t, base, idPrefix+idSep+"result", namePrefix+"_result")
	resultTool.Execute = nil
	resultTool.ExecuteResult = func(_ context.Context, args map[string]any, execution ExecutionContext) (Result, error) {
		if buildResult != nil {
			return buildResult(args, execution), nil
		}
		exit := 2
		return Result{
			Head: []Information{{Key: "exit", Value: exit}},
			Body: fmt.Sprintf("result:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded),
			Meta: ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: StatusError, ExitCode: &exit},
			V1: &ResultOptions{
				Status:      StatusError,
				Summary:     "non-zero exit",
				Information: []Information{{Key: "error_type", Value: "execution"}, {Key: "error_code", Value: "nonzero_exit"}},
				Content:     &Content{Text: fmt.Sprintf("result:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded)},
			},
		}, nil
	}

	outputTool = namedTool(t, base, idPrefix+idSep+"output", namePrefix+"_output")
	outputTool.Execute = nil
	outputTool.ExecuteOutput = func(_ context.Context, args map[string]any, execution ExecutionContext) (json.RawMessage, error) {
		return MarshalJSON([]map[string]any{
			{"type": "input_text", "text": fmt.Sprintf("output:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded)},
		})
	}

	return execTool, resultTool, outputTool
}

func TestPlanModeCallsMarksExecuteResult(t *testing.T) {
	base := testTool(t)
	var seenPlanMode bool
	resTool := namedTool(t, base, "native.res", "res_tool")
	resTool.ReadOnly = true
	resTool.Execute = nil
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

func TestPlanModeGuardRefusalAndPassThroughAcrossAllExecutors(t *testing.T) {
	base := testTool(t)
	execTool, resultTool, outputTool := makeThreeKindTools(t, base, "native.guard", ".", "guard", func(args map[string]any, execution ExecutionContext) Result {
		return Result{
			Body: fmt.Sprintf("result:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded),
			Meta: ToolMeta{V: 1, OK: true, Status: StatusOK},
			V1: &ResultOptions{
				Status:  StatusOK,
				Summary: "ok",
				Content: &Content{Text: fmt.Sprintf("result:%v:pm=%v:pg=%v", args["command"], execution.PlanMode, execution.PlanGuarded)},
			},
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

	cat := newTestCatalog(t, configure(execTool), configure(resultTool), configure(outputTool))
	plannedV1, err := cat.PlanMode(nil)
	if err != nil {
		t.Fatalf("PlanMode() error = %v", err)
	}
	plannedV1 = plannedV1.WithResultFormat(ResultFormatV1)
	plannedV2 := plannedV1.WithResultFormat(ResultFormatV2)

	wantMeta := ToolMeta{V: 1, OK: false, Code: PlanModeErrorCode, Status: StatusForbidden}
	wantV2Head, err := MarshalJSON(map[string]string{"error": PlanModeErrorCode, "msg": customReason})
	if err != nil {
		t.Fatalf("MarshalJSON() error = %v", err)
	}
	wantV2 := string(wantV2Head) + "\n"

	for _, kind := range []struct {
		name         string
		isOutputKind bool
	}{
		{name: "guard_exec"},
		{name: "guard_result"},
		{name: "guard_output", isOutputKind: true},
	} {
		t.Run(kind.name+"/refused", func(t *testing.T) {
			callID := "c-ref-" + kind.name
			call := callJSON(t, callID, kind.name, `{"command":"write"}`)

			rawV1, metaV1, err := plannedV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v1 error = %v", err)
			}
			_, gotV1 := decodeOutput(t, rawV1)
			wantV1 := ExecutionError(callID, StatusForbidden, PlanModeErrorCode, customReason)
			if gotV1 != wantV1 {
				t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
			}
			if kind.isOutputKind {
				_, rawOutV1 := decodeEnvelopeRawOutput(t, rawV1)
				wantRawV1, err := MarshalJSON(wantV1)
				if err != nil {
					t.Fatalf("MarshalJSON(wantV1) error = %v", err)
				}
				if !bytes.Equal(rawOutV1, wantRawV1) {
					t.Fatalf("v1 ExecuteOutput raw output = %s, want MarshalJSON %s", rawOutV1, wantRawV1)
				}
			}
			if metaV1 == nil || !reflect.DeepEqual(*metaV1, wantMeta) {
				t.Fatalf("v1 meta = %+v, want %+v", metaV1, wantMeta)
			}

			rawV2, metaV2, err := plannedV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v2 error = %v", err)
			}
			_, gotV2 := decodeOutput(t, rawV2)
			if gotV2 != wantV2 {
				t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
			}
			if kind.isOutputKind {
				_, rawOutV2 := decodeEnvelopeRawOutput(t, rawV2)
				wantRawV2, err := MarshalJSON(wantV2)
				if err != nil {
					t.Fatalf("MarshalJSON(wantV2) error = %v", err)
				}
				if !bytes.Equal(rawOutV2, wantRawV2) {
					t.Fatalf("v2 ExecuteOutput raw output = %s, want MarshalJSON %s", rawOutV2, wantRawV2)
				}
			}
			if metaV2 == nil || !reflect.DeepEqual(*metaV2, wantMeta) {
				t.Fatalf("v2 meta = %+v, want %+v", metaV2, wantMeta)
			}
		})

		t.Run(kind.name+"/allowed", func(t *testing.T) {
			call := callJSON(t, "c-ok-"+kind.name, kind.name, `{"command":"read"}`)
			for _, tc := range []struct {
				label string
				cat   *Catalog
			}{{"v1", plannedV1}, {"v2", plannedV2}} {
				raw, meta, err := tc.cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
				if err != nil {
					t.Fatalf("%s error = %v", tc.label, err)
				}
				if !strings.Contains(string(raw), "pm=true:pg=true") {
					t.Fatalf("%s output = %s, want pm=true:pg=true", tc.label, raw)
				}
				if meta == nil || !meta.OK || meta.Status != StatusOK {
					t.Fatalf("%s meta = %+v, want OK", tc.label, meta)
				}
			}
		})
	}
}

func TestWithLazyGateDirectRefusalAcrossAllExecutors(t *testing.T) {
	base := testTool(t)
	execTool, resultTool, outputTool := makeThreeKindTools(t, base, "mcp:docs", ":", "docs&more", nil)
	for _, tool := range []*Tool{&execTool, &resultTool, &outputTool} {
		tool.Definition.Source = "mcp"
	}

	set := NewLazySet([]string{"mcp:docs:*"}, 256, nil)
	set.Bind([]Tool{execTool, resultTool, outputTool})
	gatedExec, ok1 := set.Gate(execTool)
	gatedResult, ok2 := set.Gate(resultTool)
	gatedOutput, ok3 := set.Gate(outputTool)
	if !ok1 || !ok2 || !ok3 {
		t.Fatal("expected all three lazy tools to be gated")
	}

	catV1 := newV1TestCatalog(t, gatedExec, gatedResult, gatedOutput)
	catV2 := catV1.WithResultFormat(ResultFormatV2)

	wantMeta := ToolMeta{V: 1, OK: false, Code: "lazy_tool_not_loaded", Status: StatusError}
	wantV2 := `{"error":"lazy_tool_not_loaded","fix":{"use":"load_tool"}}` + "\n"

	for _, tc := range []struct {
		name         string
		isOutputKind bool
	}{
		{name: "docs&more_exec"},
		{name: "docs&more_result"},
		{name: "docs&more_output", isOutputKind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callID := "c-lazy-" + tc.name
			call := callJSON(t, callID, tc.name, `{"command":"x"}`)

			wantSummary := fmt.Sprintf(
				"Tool %s is lazy: it is not called directly. Call %s with run %q and the tool's arguments in arguments; describe it first with %s names [%q]",
				tc.name, sessionfs.LoadToolName, tc.name, sessionfs.LoadToolName, tc.name,
			)
			wantV1 := ExecutionError(callID, StatusError, "lazy_tool_not_loaded", wantSummary,
				Information{Key: "tool", Value: tc.name},
				Information{Key: "run", Value: sessionfs.LoadToolName},
			)

			rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v1 error = %v", err)
			}
			_, gotV1 := decodeOutput(t, rawV1)
			if gotV1 != wantV1 {
				t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
			}
			if tc.isOutputKind {
				_, rawOutV1 := decodeEnvelopeRawOutput(t, rawV1)
				wantRawV1, err := json.Marshal(wantV1)
				if err != nil {
					t.Fatalf("json.Marshal(wantV1) error = %v", err)
				}
				if !bytes.Equal(rawOutV1, wantRawV1) {
					t.Fatalf("v1 ExecuteOutput raw output = %s, want json.Marshal %s", rawOutV1, wantRawV1)
				}
			}
			if metaV1 == nil || !reflect.DeepEqual(*metaV1, wantMeta) {
				t.Fatalf("v1 meta = %+v, want %+v", metaV1, wantMeta)
			}

			rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v2 error = %v", err)
			}
			_, gotV2 := decodeOutput(t, rawV2)
			if gotV2 != wantV2 {
				t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
			}
			if strings.Contains(gotV2, tc.name) || strings.Contains(gotV2, `"run"`) {
				t.Fatalf("v2 leaked tool name or run field: %q", gotV2)
			}
			if tc.isOutputKind {
				_, rawOutV2 := decodeEnvelopeRawOutput(t, rawV2)
				wantRawV2, err := MarshalJSON(wantV2)
				if err != nil {
					t.Fatalf("MarshalJSON(wantV2) error = %v", err)
				}
				if !bytes.Equal(rawOutV2, wantRawV2) {
					t.Fatalf("v2 ExecuteOutput raw output = %s, want MarshalJSON %s", rawOutV2, wantRawV2)
				}
			}
			if metaV2 == nil || !reflect.DeepEqual(*metaV2, wantMeta) {
				t.Fatalf("v2 meta = %+v, want %+v", metaV2, wantMeta)
			}
		})
	}
}

func TestWithLazyGateViaRunnerParityAndMeta(t *testing.T) {
	base := testTool(t)
	execTool, resultTool, outputTool := makeThreeKindTools(t, base, "mcp:docs", ":", "docs", nil)
	execTool.Execute = func(_ context.Context, args map[string]any, execution ExecutionContext) (string, error) {
		if args["command"] == "fail" {
			return ExecutionError(execution.CallID, StatusForbidden, "custom_denied", "Denied"), nil
		}
		return "ok:" + args["command"].(string), nil
	}
	for _, tool := range []*Tool{&execTool, &resultTool, &outputTool} {
		tool.Definition.Source = "mcp"
	}

	set := NewLazySet([]string{"mcp:docs:*"}, 256, nil)
	set.Bind([]Tool{execTool, resultTool, outputTool})
	gatedExec, _ := set.Gate(execTool)
	gatedResult, _ := set.Gate(resultTool)
	gatedOutput, _ := set.Gate(outputTool)

	eagerV1 := newTestCatalog(t, execTool, resultTool, outputTool)
	eagerV2 := eagerV1.WithResultFormat(ResultFormatV2)
	lazyV1 := newTestCatalog(t, gatedExec, gatedResult, gatedOutput)
	lazyV2 := lazyV1.WithResultFormat(ResultFormatV2)

	t.Run("ExecuteResult matches eager output without double wrap and preserves meta", func(t *testing.T) {
		call := callJSON(t, "c-res-run", "docs_result", `{"command":"hi"}`)
		for _, pair := range []struct {
			label string
			eager *Catalog
			lazy  *Catalog
		}{
			{"v1", eagerV1, lazyV1},
			{"v2", eagerV2, lazyV2},
		} {
			wantRaw, wantMeta, err := pair.eager.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("%s eager error = %v", pair.label, err)
			}
			gotRaw, gotMeta, err := pair.lazy.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{ViaRunner: true})
			if err != nil {
				t.Fatalf("%s lazy error = %v", pair.label, err)
			}
			_, wantText := decodeOutput(t, wantRaw)
			_, gotText := decodeOutput(t, gotRaw)
			if pair.label == "v1" {
				wantText = maskContentTokens(wantText)
				gotText = maskContentTokens(gotText)
			}
			if gotText != wantText {
				t.Fatalf("%s text mismatch:\ngot:\n%s\nwant:\n%s", pair.label, gotText, wantText)
			}
			if gotMeta == nil || wantMeta == nil || !reflect.DeepEqual(gotMeta, wantMeta) {
				t.Fatalf("%s meta = %+v, want %+v", pair.label, gotMeta, wantMeta)
			}
			if gotMeta.ExitCode == nil || *gotMeta.ExitCode != 2 || gotMeta.Code != "nonzero_exit" {
				t.Fatalf("%s unexpected inner meta = %+v", pair.label, gotMeta)
			}
		}
	})

	t.Run("ExecuteResult inner schema error propagates validation_failed meta", func(t *testing.T) {
		call := callJSON(t, "c-res-schema", "docs_result", `{}`)
		for _, pair := range []struct {
			label string
			eager *Catalog
			lazy  *Catalog
		}{
			{"v1", eagerV1, lazyV1},
			{"v2", eagerV2, lazyV2},
		} {
			wantRaw, wantMeta, err := pair.eager.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("%s eager error = %v", pair.label, err)
			}
			gotRaw, gotMeta, err := pair.lazy.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{ViaRunner: true})
			if err != nil {
				t.Fatalf("%s lazy error = %v", pair.label, err)
			}
			_, wantText := decodeOutput(t, wantRaw)
			_, gotText := decodeOutput(t, gotRaw)
			if gotText != wantText {
				t.Fatalf("%s text mismatch:\ngot:\n%s\nwant:\n%s", pair.label, gotText, wantText)
			}
			if gotMeta == nil || wantMeta == nil || !reflect.DeepEqual(gotMeta, wantMeta) {
				t.Fatalf("%s meta = %+v, want %+v", pair.label, gotMeta, wantMeta)
			}
			if gotMeta.Code != "validation_failed" || gotMeta.Status != StatusInvalidInput || gotMeta.OK {
				t.Fatalf("%s meta = %+v, want validation_failed", pair.label, gotMeta)
			}
		}
	})

	t.Run("legacy Execute and ExecuteOutput propagate inner meta", func(t *testing.T) {
		for _, tc := range []struct {
			label    string
			call     json.RawMessage
			wantCode string
		}{
			{
				label:    "legacy Execute custom error",
				call:     callJSON(t, "c-exec-fail", "docs_exec", `{"command":"fail"}`),
				wantCode: "custom_denied",
			},
			{
				label:    "legacy Execute schema error",
				call:     callJSON(t, "c-exec-schema", "docs_exec", `{}`),
				wantCode: "validation_failed",
			},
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
			wantRaw, wantMeta, err := eagerV2.ExecuteFunctionCallWithMeta(context.Background(), tc.call, ExecutionContext{})
			if err != nil {
				t.Fatalf("%s eager error = %v", tc.label, err)
			}
			gotRaw, gotMeta, err := lazyV2.ExecuteFunctionCallWithMeta(context.Background(), tc.call, ExecutionContext{ViaRunner: true})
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
	_, resultTool, _ := makeThreeKindTools(t, base, "native.d", ".", "d", nil)
	cat := newTestCatalog(t, resultTool).WithResultFormat(ResultFormatV2)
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
