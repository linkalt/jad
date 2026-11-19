package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func mustCompileTestSchema(t *testing.T, raw string) *SchemaValidator {
	t.Helper()
	v, err := CompileSchema(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	return v
}

func TestCatalogPreDispatchV1ByteIdentityAndV2Heads(t *testing.T) {
	base := testTool(t)
	base.RejectedProperties = map[string]string{"legacy": "legacy was removed; use command"}

	unlisted := namedTool(t, base, "native.hidden", "secret_hidden")
	unlisted.Listed = func() bool { return false }

	panickingNorm := namedTool(t, base, "native.panicking_norm", "panicking_norm")
	panickingNorm.NormalizeArguments = func(map[string]any) map[string]any {
		panic("norm boom")
	}

	permissiveSchema := `{}`
	permissiveTool := Tool{
		Definition: Definition{
			ID:          "native.permissive",
			Source:      "native",
			Name:        "permissive",
			Description: "Permissive schema.",
			InputSchema: json.RawMessage(permissiveSchema),
		},
		Validator:        mustCompileTestSchema(t, permissiveSchema),
		ExampleOperation: json.RawMessage(`{"a":1}`),
		Execute: func(context.Context, map[string]any, ExecutionContext) (string, error) {
			return "ok", nil
		},
	}

	catV1 := newV1TestCatalog(t, base, unlisted, panickingNorm, permissiveTool)
	catV2 := catV1.WithResultFormat(ResultFormatV2)

	t.Run("unknown tool with closest listed match", func(t *testing.T) {
		call := callJSON(t, "c-unk-1", "ech", `{"command":"x"}`)
		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1 := decodeOutput(t, rawV1)
		wantV1 := UnknownToolError("c-unk-1", "ech")
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}
		if metaV1 == nil || !reflect.DeepEqual(*metaV1, ToolMeta{V: 1, OK: false, Code: "unknown_tool", Status: StatusError}) {
			t.Fatalf("v1 meta = %+v", metaV1)
		}

		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2 := decodeOutput(t, rawV2)
		wantV2 := `{"error":"unknown_tool","fix":{"one_of":["echo"]}}` + "\n"
		if gotV2 != wantV2 {
			t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
		}
		if strings.Contains(gotV2, `"tool"`) {
			t.Fatalf("v2 unexpectedly echoed tool field: %q", gotV2)
		}
		if metaV2 == nil || !reflect.DeepEqual(*metaV2, *metaV1) {
			t.Fatalf("v2 meta = %+v, want %+v", metaV2, metaV1)
		}
	})

	t.Run("unknown tool without match and excludes unlisted", func(t *testing.T) {
		// "secret_hidde" is edit distance 1 from unlisted "secret_hidden", which must NOT be suggested.
		for _, call := range []json.RawMessage{
			callJSON(t, "c-unk-2", "completely_unrelated_tool", `{}`),
			callJSON(t, "c-unk-3", "secret_hidde", `{}`),
		} {
			rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v2 error = %v", err)
			}
			_, gotV2 := decodeOutput(t, rawV2)
			if gotV2 != `{"error":"unknown_tool"}`+"\n" {
				t.Fatalf("v2 = %q, want {\"error\":\"unknown_tool\"}\\n", gotV2)
			}
			if metaV2 == nil || !reflect.DeepEqual(*metaV2, ToolMeta{V: 1, OK: false, Code: "unknown_tool", Status: StatusError}) {
				t.Fatalf("v2 meta = %+v", metaV2)
			}
		}
	})

	t.Run("non-string arguments", func(t *testing.T) {
		call := callJSON(t, "c-nonstr", "echo", json.RawMessage(`{"command":"hi"}`))
		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1 := decodeOutput(t, rawV1)
		wantV1 := SchemaError("c-nonstr", "Invalid arguments for echo", []ArgumentIssue{
			literalArgumentIssue("", "function call arguments must be a JSON string"),
		}, base.ExampleOperation)
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "validation_failed", Status: StatusInvalidInput}
		if metaV1 == nil || !reflect.DeepEqual(*metaV1, wantMeta) {
			t.Fatalf("v1 meta = %+v", metaV1)
		}

		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2 := decodeOutput(t, rawV2)
		wantV2 := `{"error":"validation_failed","msg":"function call arguments must be a JSON string"}` + "\n"
		if gotV2 != wantV2 {
			t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
		}
		if metaV2 == nil || !reflect.DeepEqual(*metaV2, wantMeta) {
			t.Fatalf("v2 meta = %+v", metaV2)
		}
	})

	t.Run("invalid JSON arguments", func(t *testing.T) {
		badArg := `{"command":`
		call := callJSON(t, "c-badjson", "echo", badArg)
		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1 := decodeOutput(t, rawV1)
		wantV1 := InvalidArgumentsJSONError("c-badjson", "echo", base.ExampleOperation)
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "validation_failed", Status: StatusInvalidInput}
		if metaV1 == nil || !reflect.DeepEqual(*metaV1, wantMeta) {
			t.Fatalf("v1 meta = %+v", metaV1)
		}

		var unused any
		decodeErr := json.Unmarshal([]byte(badArg), &unused)
		var synErr *json.SyntaxError
		if !errors.As(decodeErr, &synErr) {
			t.Fatalf("expected *json.SyntaxError, got %v", decodeErr)
		}

		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2 := decodeOutput(t, rawV2)
		wantV2 := fmt.Sprintf(`{"error":"validation_failed","msg":"invalid JSON at byte %d"}`, synErr.Offset) + "\n"
		if gotV2 != wantV2 {
			t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
		}
		if strings.Contains(gotV2, "tool arguments must be valid JSON") || strings.Contains(gotV2, "example_operation") {
			t.Fatalf("v2 leaked forbidden prose/example: %q", gotV2)
		}
		if metaV2 == nil || !reflect.DeepEqual(*metaV2, wantMeta) {
			t.Fatalf("v2 meta = %+v", metaV2)
		}
	})

	t.Run("schema issues with rejected property hint", func(t *testing.T) {
		call := callJSON(t, "c-schema", "echo", `{"command":5,"legacy":true}`)
		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1 := decodeOutput(t, rawV1)

		issues, err := base.Validator.validateArguments([]byte(`{"command":5,"legacy":true}`), []byte(`{"command":5,"legacy":true}`))
		if err != nil {
			t.Fatalf("ValidateArguments() error = %v", err)
		}
		issues = ApplyArgumentIssueHints(issues, base.RejectedProperties)
		wantV1 := SchemaError("c-schema", "Invalid arguments for echo", issues, base.ExampleOperation)
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "validation_failed", Status: StatusInvalidInput}
		if metaV1 == nil || !reflect.DeepEqual(*metaV1, wantMeta) {
			t.Fatalf("v1 meta = %+v", metaV1)
		}

		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2 := decodeOutput(t, rawV2)
		var head struct {
			Error string `json:"error"`
			Msg   string `json:"msg"`
			Fix   any    `json:"fix"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSuffix(gotV2, "\n")), &head); err != nil {
			t.Fatalf("Unmarshal(v2 head) error = %v", err)
		}
		wantMsg := strings.Join(DescribeBoundedArgumentIssues(issues, 20, 200), "; ")
		if head.Error != "validation_failed" || head.Msg != wantMsg || head.Fix != nil {
			t.Fatalf("v2 head = %+v, want error=validation_failed msg=%q fix=nil", head, wantMsg)
		}
		if strings.Contains(gotV2, "example_operation") {
			t.Fatalf("v2 unexpectedly included example_operation: %q", gotV2)
		}
		if metaV2 == nil || !reflect.DeepEqual(*metaV2, wantMeta) {
			t.Fatalf("v2 meta = %+v", metaV2)
		}
	})

	t.Run("non-object JSON arguments", func(t *testing.T) {
		call := callJSON(t, "c-nonobj", "permissive", `[1,2,3]`)
		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1 := decodeOutput(t, rawV1)
		wantV1 := SchemaError("c-nonobj", "Invalid arguments for permissive", []ArgumentIssue{
			literalArgumentIssue("", "arguments must be a JSON object"),
		}, permissiveTool.ExampleOperation)
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}

		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2 := decodeOutput(t, rawV2)
		wantV2 := `{"error":"validation_failed","msg":"arguments must be a JSON object"}` + "\n"
		if gotV2 != wantV2 {
			t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
		}
		if metaV1 == nil || metaV2 == nil || !reflect.DeepEqual(*metaV1, *metaV2) || metaV1.Status != StatusInvalidInput {
			t.Fatalf("meta mismatch: v1=%+v v2=%+v", metaV1, metaV2)
		}
	})

	t.Run("normalizer panic uses internalExecutionFailure", func(t *testing.T) {
		call := callJSON(t, "c-norm", "panicking_norm", `{"command":"x"}`)
		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1 := decodeOutput(t, rawV1)
		wantV1 := ExecutionError("c-norm", StatusError, "tool_execution_failed", "Tool panicking_norm failed during execution")
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}

		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2 := decodeOutput(t, rawV2)
		wantV2 := `{"error":"internal","retry":true,"cause":"panic"}` + "\n"
		if gotV2 != wantV2 {
			t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
		}
		if strings.Contains(gotV2, "panicking_norm") || strings.Contains(gotV2, "norm boom") {
			t.Fatalf("v2 leaked name or panic text: %q", gotV2)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "tool_execution_failed", Status: StatusError}
		if metaV1 == nil || metaV2 == nil || !reflect.DeepEqual(*metaV1, wantMeta) || !reflect.DeepEqual(*metaV2, wantMeta) {
			t.Fatalf("meta mismatch: v1=%+v v2=%+v", metaV1, metaV2)
		}
	})
}

func TestCatalogFormatPrecedenceAndStamping(t *testing.T) {
	var seen []ResultFormat
	makeProbe := func(name string, mode string, refused bool) Tool {
		schema := json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
		tool := Tool{
			Definition: Definition{
				ID:          "native." + name,
				Source:      "native",
				Name:        name,
				Description: "Probe format.",
				InputSchema: schema,
			},
			Validator: mustCompileTestSchema(t, string(schema)),
		}
		if refused {
			tool.Refused = func(ExecutionContext) bool { return true }
		}
		switch mode {
		case "execute":
			tool.Execute = func(_ context.Context, _ map[string]any, execution ExecutionContext) (string, error) {
				seen = append(seen, execution.ResultFormat)
				return "ok", nil
			}
		case "result":
			tool.ExecuteResult = func(_ context.Context, _ map[string]any, execution ExecutionContext) (Result, error) {
				seen = append(seen, execution.ResultFormat)
				return Result{Body: "ok", Meta: ToolMeta{OK: true, Status: StatusOK}}, nil
			}
		case "output":
			tool.ExecuteOutput = func(_ context.Context, _ map[string]any, execution ExecutionContext) (json.RawMessage, error) {
				seen = append(seen, execution.ResultFormat)
				return json.RawMessage(`[{"type":"input_text","text":"ok"}]`), nil
			}
		}
		return tool
	}

	catDefault := newTestCatalog(t,
		makeProbe("p_exec", "execute", false),
		makeProbe("p_res", "result", false),
		makeProbe("p_out", "output", false),
		makeProbe("p_refused", "result", true),
	)
	if (*Catalog)(nil).ResultFormat() != DefaultResultFormat {
		t.Fatalf("nil Catalog.ResultFormat() = %q, want %q", (*Catalog)(nil).ResultFormat(), DefaultResultFormat)
	}
	if catDefault.ResultFormat() != DefaultResultFormat {
		t.Fatalf("default Catalog.ResultFormat() = %q, want %q", catDefault.ResultFormat(), DefaultResultFormat)
	}
	catV2 := catDefault.WithResultFormat(ResultFormatV2)
	if catV2.ResultFormat() != ResultFormatV2 || catDefault.ResultFormat() != DefaultResultFormat {
		t.Fatalf("WithResultFormat mutated receiver or failed to set: v2=%q orig=%q", catV2.ResultFormat(), catDefault.ResultFormat())
	}

	// Default -> DefaultResultFormat
	for _, name := range []string{"p_exec", "p_res", "p_out", "p_refused"} {
		if _, _, err := catDefault.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c1", name, `{}`), ExecutionContext{}); err != nil {
			t.Fatalf("%s error = %v", name, err)
		}
	}
	for i, got := range seen {
		if got != DefaultResultFormat {
			t.Fatalf("default seen[%d] = %q, want %q", i, got, DefaultResultFormat)
		}
	}

	// Catalog V2 overrides default
	seen = nil
	for _, name := range []string{"p_exec", "p_res", "p_out", "p_refused"} {
		if _, _, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c2", name, `{}`), ExecutionContext{}); err != nil {
			t.Fatalf("%s error = %v", name, err)
		}
	}
	for i, got := range seen {
		if got != ResultFormatV2 {
			t.Fatalf("catV2 seen[%d] = %q, want %q", i, got, ResultFormatV2)
		}
	}

	// ExecutionContext.ResultFormat overrides catalog
	seen = nil
	if _, _, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c3", "p_res", `{}`), ExecutionContext{ResultFormat: ResultFormatV1}); err != nil {
		t.Fatalf("override v1 error = %v", err)
	}
	if len(seen) != 1 || seen[0] != ResultFormatV1 {
		t.Fatalf("override seen = %v, want [v1]", seen)
	}
}

func TestCatalogExecuteResultSuccessAndFailures(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}},"additionalProperties":false}`)
	v1Opts := ResultOptions{Status: StatusOK, Summary: "done", Information: []Information{{Key: "k", Value: "v"}}}
	tool := Tool{
		Definition: Definition{
			ID:          "native.res",
			Source:      "native",
			Name:        "res_tool",
			Description: "ExecuteResult test tool.",
			InputSchema: schema,
		},
		Validator: mustCompileTestSchema(t, string(schema)),
		ExecuteResult: func(ctx context.Context, args map[string]any, _ ExecutionContext) (Result, error) {
			switch args["mode"] {
			case "ok":
				return Result{
					Head: []Information{{Key: "k", Value: "v"}},
					Body: "hello",
					Meta: ToolMeta{OK: true, Status: StatusOK}, // V intentionally 0 to verify catalog sets V=1
					V1:   &v1Opts,
				}, nil
			case "err":
				return Result{}, errors.New("secret failure")
			case "panic":
				panic("secret panic")
			case "cancel":
				return Result{}, fmt.Errorf("wrapped: %w", context.Canceled)
			case "deadline":
				return Result{}, fmt.Errorf("wrapped: %w", context.DeadlineExceeded)
			default:
				return Result{}, nil
			}
		},
	}

	catV1 := newV1TestCatalog(t, tool)
	catV2 := catV1.WithResultFormat(ResultFormatV2)

	// Success under v1 and v2
	rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-ok", "res_tool", `{"mode":"ok"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("v1 ok error = %v", err)
	}
	_, textV1 := decodeOutput(t, rawV1)
	wantOpts := v1Opts
	wantOpts.ID = "c-ok"
	wantV1, _ := RenderToolResult(wantOpts)
	if textV1 != wantV1 {
		t.Fatalf("v1 ok =\n%s\nwant:\n%s", textV1, wantV1)
	}
	if metaV1 == nil || metaV1.V != 1 || !metaV1.OK || metaV1.Status != StatusOK {
		t.Fatalf("v1 ok meta = %+v", metaV1)
	}

	rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-ok", "res_tool", `{"mode":"ok"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("v2 ok error = %v", err)
	}
	_, textV2 := decodeOutput(t, rawV2)
	if textV2 != `{"k":"v"}`+"\nhello" {
		t.Fatalf("v2 ok = %q", textV2)
	}
	if metaV2 == nil || metaV2.V != 1 || !metaV2.OK || metaV2.Status != StatusOK {
		t.Fatalf("v2 ok meta = %+v", metaV2)
	}

	// Error, panic, cancel, deadline
	cases := []struct {
		mode     string
		wantHead string
	}{
		{mode: "err", wantHead: `{"error":"internal","retry":true}` + "\n"},
		{mode: "panic", wantHead: `{"error":"internal","retry":true,"cause":"panic"}` + "\n"},
		{mode: "cancel", wantHead: `{"error":"internal","retry":true,"cause":"cancelled"}` + "\n"},
		{mode: "deadline", wantHead: `{"error":"internal","retry":true,"cause":"cancelled"}` + "\n"},
	}
	wantH8V1 := ExecutionError("c-fail", StatusError, "tool_execution_failed", "Tool res_tool failed during execution")
	wantH8Meta := ToolMeta{V: 1, OK: false, Code: "tool_execution_failed", Status: StatusError}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			call := callJSON(t, "c-fail", "res_tool", fmt.Sprintf(`{"mode":%q}`, tc.mode))
			out1, m1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v1 error = %v", err)
			}
			_, s1 := decodeOutput(t, out1)
			if s1 != wantH8V1 {
				t.Fatalf("v1 =\n%s\nwant:\n%s", s1, wantH8V1)
			}
			if m1 == nil || !reflect.DeepEqual(*m1, wantH8Meta) {
				t.Fatalf("v1 meta = %+v, want %+v", m1, wantH8Meta)
			}

			out2, m2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v2 error = %v", err)
			}
			_, s2 := decodeOutput(t, out2)
			if s2 != tc.wantHead {
				t.Fatalf("v2 = %q, want %q", s2, tc.wantHead)
			}
			if strings.Contains(s2, "res_tool") || strings.Contains(s2, "secret") {
				t.Fatalf("v2 leaked name/secret: %q", s2)
			}
			if m2 == nil || !reflect.DeepEqual(*m2, wantH8Meta) {
				t.Fatalf("v2 meta = %+v, want %+v", m2, wantH8Meta)
			}
		})
	}
}

func TestCatalogLegacyExecuteFailureAndMetaSynthesis(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}},"additionalProperties":false}`)
	tool := Tool{
		Definition: Definition{
			ID:          "native.leg",
			Source:      "native",
			Name:        "leg_tool",
			Description: "Legacy Execute test tool.",
			InputSchema: schema,
		},
		Validator: mustCompileTestSchema(t, string(schema)),
		Execute: func(_ context.Context, args map[string]any, execution ExecutionContext) (string, error) {
			switch args["mode"] {
			case "v1_err":
				return ExecutionError(execution.CallID, StatusNotFound, "missing_item", "Item missing"), nil
			case "v1_ok":
				out, _ := RenderToolResult(ResultOptions{
					ID:          execution.CallID,
					Status:      StatusOK,
					Summary:     "done",
					Information: []Information{{Key: "k", Value: "v"}},
					Content:     &Content{Text: "error_code: spoofed_in_body"},
				})
				return out, nil
			case "plain":
				return "plain text result", nil
			case "plain_json":
				return `{"hello":"world"}`, nil
			case "sink":
				*execution.MetaSink = ToolMeta{V: 1, OK: false, Code: "blocked_by_hook", Status: StatusBlocked}
				return "wrapper text", nil
			case "go_err":
				return "", errors.New("boom")
			case "panic":
				panic("kaboom")
			case "cancel":
				return "", context.Canceled
			default:
				return "ok", nil
			}
		},
	}

	catV1 := newV1TestCatalog(t, tool)
	catV2 := catV1.WithResultFormat(ResultFormatV2)

	// Legacy success passes text through unchanged and synthesizes meta (or keeps pre-filled MetaSink)
	successCases := []struct {
		mode     string
		wantMeta ToolMeta
		wantText string
	}{
		{
			mode:     "v1_err",
			wantMeta: ToolMeta{V: 1, OK: false, Code: "missing_item", Status: StatusNotFound},
		},
		{
			mode:     "v1_ok",
			wantMeta: ToolMeta{V: 1, OK: true, Status: StatusOK},
		},
		{
			mode:     "plain",
			wantMeta: ToolMeta{V: 1, OK: true, Status: StatusOK},
			wantText: "plain text result",
		},
		{
			mode:     "plain_json",
			wantMeta: ToolMeta{V: 1, OK: true, Status: StatusOK},
			wantText: `{"hello":"world"}`,
		},
		{
			mode:     "sink",
			wantMeta: ToolMeta{V: 1, OK: false, Code: "blocked_by_hook", Status: StatusBlocked},
			wantText: "wrapper text",
		},
	}
	for _, tc := range successCases {
		t.Run("success_"+tc.mode, func(t *testing.T) {
			call := callJSON(t, "c-"+tc.mode, "leg_tool", fmt.Sprintf(`{"mode":%q}`, tc.mode))
			out, meta, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			_, text := decodeOutput(t, out)
			if tc.wantText != "" && text != tc.wantText {
				t.Fatalf("text = %q, want %q", text, tc.wantText)
			}
			if meta == nil || !reflect.DeepEqual(*meta, tc.wantMeta) {
				t.Fatalf("meta = %+v, want %+v", meta, tc.wantMeta)
			}
		})
	}

	// Legacy Go error / panic / cancel uses format-aware H8
	wantV1H8 := ExecutionError("c-h8", StatusError, "tool_execution_failed", "Tool leg_tool failed during execution")
	wantH8Meta := ToolMeta{V: 1, OK: false, Code: "tool_execution_failed", Status: StatusError}
	for _, tc := range []struct {
		mode string
		v2   string
	}{
		{mode: "go_err", v2: `{"error":"internal","retry":true}` + "\n"},
		{mode: "panic", v2: `{"error":"internal","retry":true,"cause":"panic"}` + "\n"},
		{mode: "cancel", v2: `{"error":"internal","retry":true,"cause":"cancelled"}` + "\n"},
	} {
		t.Run("fail_"+tc.mode, func(t *testing.T) {
			call := callJSON(t, "c-h8", "leg_tool", fmt.Sprintf(`{"mode":%q}`, tc.mode))
			out1, m1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v1 error = %v", err)
			}
			_, s1 := decodeOutput(t, out1)
			if s1 != wantV1H8 {
				t.Fatalf("v1 =\n%s\nwant:\n%s", s1, wantV1H8)
			}
			if m1 == nil || !reflect.DeepEqual(*m1, wantH8Meta) {
				t.Fatalf("v1 meta = %+v", m1)
			}

			out2, m2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v2 error = %v", err)
			}
			_, s2 := decodeOutput(t, out2)
			if s2 != tc.v2 {
				t.Fatalf("v2 = %q, want %q", s2, tc.v2)
			}
			if m2 == nil || !reflect.DeepEqual(*m2, wantH8Meta) {
				t.Fatalf("v2 meta = %+v", m2)
			}
		})
	}
}

func TestCatalogExecuteOutputValidInvalidAndError(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}},"additionalProperties":false}`)
	tool := Tool{
		Definition: Definition{
			ID:          "mcp:test:out",
			Source:      "mcp",
			Name:        "out_tool",
			Description: "ExecuteOutput test tool.",
			InputSchema: schema,
		},
		Validator: mustCompileTestSchema(t, string(schema)),
		ExecuteOutput: func(_ context.Context, args map[string]any, execution ExecutionContext) (json.RawMessage, error) {
			switch args["mode"] {
			case "valid":
				return json.RawMessage(`[{"type":"input_text","text":"hi"}]`), nil
			case "valid_sink":
				*execution.MetaSink = ToolMeta{V: 1, OK: false, Code: "custom_err", Status: StatusError}
				return json.RawMessage(`"custom"`), nil
			case "bad_json":
				return json.RawMessage(`{broken`), nil
			case "err":
				return nil, errors.New("mcp error")
			case "panic":
				panic("mcp panic")
			default:
				return nil, nil
			}
		},
	}

	// Also verify v1 json.Marshal escaping on tool name with '<'
	ltTool := tool
	ltTool.Definition.ID = "mcp:test:lt"
	ltTool.Definition.Name = "out<tool"
	catV1 := newV1TestCatalog(t, tool, ltTool)
	catV2 := catV1.WithResultFormat(ResultFormatV2)

	// Valid default meta
	rawValid, metaValid, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-valid", "out_tool", `{"mode":"valid"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("valid error = %v", err)
	}
	var env struct {
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(rawValid, &env); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if string(env.Output) != `[{"type":"input_text","text":"hi"}]` {
		t.Fatalf("valid output = %s", env.Output)
	}
	if metaValid == nil || !reflect.DeepEqual(*metaValid, ToolMeta{V: 1, OK: true, Status: StatusOK}) {
		t.Fatalf("valid meta = %+v", metaValid)
	}

	// Valid with custom MetaSink
	_, metaSink, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-sink", "out_tool", `{"mode":"valid_sink"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("valid_sink error = %v", err)
	}
	if metaSink == nil || !reflect.DeepEqual(*metaSink, ToolMeta{V: 1, OK: false, Code: "custom_err", Status: StatusError}) {
		t.Fatalf("valid_sink meta = %+v", metaSink)
	}

	// Invalid JSON, Go error, panic
	wantH8Meta := ToolMeta{V: 1, OK: false, Code: "tool_execution_failed", Status: StatusError}
	for _, tc := range []struct {
		mode string
		v2   string
	}{
		{mode: "bad_json", v2: `{"error":"internal","retry":true}` + "\n"},
		{mode: "err", v2: `{"error":"internal","retry":true}` + "\n"},
		{mode: "panic", v2: `{"error":"internal","retry":true,"cause":"panic"}` + "\n"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			call := callJSON(t, "c-out-fail", "out_tool", fmt.Sprintf(`{"mode":%q}`, tc.mode))
			out1, m1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v1 error = %v", err)
			}
			_, s1 := decodeOutput(t, out1)
			want1 := ExecutionError("c-out-fail", StatusError, "tool_execution_failed", "Tool out_tool failed during execution")
			if s1 != want1 {
				t.Fatalf("v1 =\n%s\nwant:\n%s", s1, want1)
			}
			if m1 == nil || !reflect.DeepEqual(*m1, wantH8Meta) {
				t.Fatalf("v1 meta = %+v", m1)
			}

			out2, m2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("v2 error = %v", err)
			}
			_, s2 := decodeOutput(t, out2)
			if s2 != tc.v2 {
				t.Fatalf("v2 = %q, want %q", s2, tc.v2)
			}
			if m2 == nil || !reflect.DeepEqual(*m2, wantH8Meta) {
				t.Fatalf("v2 meta = %+v", m2)
			}
		})
	}

	// Verify v1 ExecuteOutput error keeps json.Marshal escaping (`\u003c`) while v2 keeps raw
	outLT, _, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-lt", "out<tool", `{"mode":"err"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("v1 lt error = %v", err)
	}
	if !strings.Contains(string(outLT), `\u003c`) {
		t.Fatalf("v1 ExecuteOutput failure did not preserve json.Marshal escaping: %s", outLT)
	}
}

func TestNewCatalogExecutorCountErrors(t *testing.T) {
	base := testTool(t)

	noExec := base
	noExec.Execute = nil
	if _, err := NewCatalog([]Tool{noExec}); err == nil || !strings.Contains(err.Error(), "has no executor") {
		t.Fatalf("0 executors err = %v, want 'has no executor'", err)
	}

	execAndResult := base
	execAndResult.ExecuteResult = func(context.Context, map[string]any, ExecutionContext) (Result, error) {
		return Result{}, nil
	}
	if _, err := NewCatalog([]Tool{execAndResult}); err == nil || !strings.Contains(err.Error(), "has multiple executors") {
		t.Fatalf("Execute+ExecuteResult err = %v, want 'has multiple executors'", err)
	}

	resultAndOutput := base
	resultAndOutput.Execute = nil
	resultAndOutput.ExecuteResult = func(context.Context, map[string]any, ExecutionContext) (Result, error) {
		return Result{}, nil
	}
	resultAndOutput.ExecuteOutput = func(context.Context, map[string]any, ExecutionContext) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}
	if _, err := NewCatalog([]Tool{resultAndOutput}); err == nil || !strings.Contains(err.Error(), "has multiple executors") {
		t.Fatalf("ExecuteResult+ExecuteOutput err = %v, want 'has multiple executors'", err)
	}
}

func TestCatalogResultFormatPreservationAcrossDerivations(t *testing.T) {
	base := testTool(t)
	t1 := namedTool(t, base, "native.a", "a")
	t1.ReadOnly = true
	t2 := namedTool(t, base, "native.b", "b")

	cat := newTestCatalog(t, t1, t2)
	if cat.resultFormat != "" {
		t.Fatalf("NewCatalog resultFormat = %q, want empty", cat.resultFormat)
	}
	if (*Catalog)(nil).WithResultFormat(ResultFormatV2) != nil {
		t.Fatal("nil WithResultFormat should return nil")
	}

	catV2 := cat.WithResultFormat(ResultFormatV2)
	if cat.resultFormat != "" {
		t.Fatal("WithResultFormat mutated receiver")
	}

	// WithDescription (both unchanged and changed)
	sameDesc, err := catV2.WithDescription("native.missing", "x")
	if err != nil || sameDesc.ResultFormat() != ResultFormatV2 {
		t.Fatalf("WithDescription unchanged = %q, err=%v", sameDesc.ResultFormat(), err)
	}
	diffDesc, err := catV2.WithDescription("native.a", "Updated.")
	if err != nil || diffDesc.ResultFormat() != ResultFormatV2 {
		t.Fatalf("WithDescription changed = %q, err=%v", diffDesc.ResultFormat(), err)
	}

	// Filter
	filtered, _, err := catV2.Filter(func(d Definition) bool { return d.Name == "a" })
	if err != nil || filtered.ResultFormat() != ResultFormatV2 {
		t.Fatalf("Filter = %q, err=%v", filtered.ResultFormat(), err)
	}

	// PlanMode
	planned, err := catV2.PlanMode(nil)
	if err != nil || planned.ResultFormat() != ResultFormatV2 {
		t.Fatalf("PlanMode = %q, err=%v", planned.ResultFormat(), err)
	}

	// Only
	only, err := catV2.Only([]string{"b"})
	if err != nil || only.ResultFormat() != ResultFormatV2 {
		t.Fatalf("Only = %q, err=%v", only.ResultFormat(), err)
	}

	// WithoutDenied
	denied, err := catV2.WithoutDenied([]string{"b"})
	if err != nil || denied.ResultFormat() != ResultFormatV2 {
		t.Fatalf("WithoutDenied = %q, err=%v", denied.ResultFormat(), err)
	}

	// MergeCatalogs: single non-empty format wins, matching formats succeed, conflict errors
	other := newTestCatalog(t, namedTool(t, base, "native.c", "c"))
	mergedSingle, err := MergeCatalogs(nil, filtered, other)
	if err != nil || mergedSingle.ResultFormat() != ResultFormatV2 {
		t.Fatalf("MergeCatalogs(v2, unset) = %q, err=%v", mergedSingle.ResultFormat(), err)
	}
	otherV2 := other.WithResultFormat(ResultFormatV2)
	mergedSame, err := MergeCatalogs(filtered, otherV2)
	if err != nil || mergedSame.ResultFormat() != ResultFormatV2 {
		t.Fatalf("MergeCatalogs(v2, v2) = %q, err=%v", mergedSame.ResultFormat(), err)
	}
	otherV1 := other.WithResultFormat(ResultFormatV1)
	if _, err := MergeCatalogs(filtered, otherV1); err == nil {
		t.Fatal("MergeCatalogs(v2, v1) expected error, got nil")
	}
}

func TestForNestedKeepsResultFormatAndClearsMetaSink(t *testing.T) {
	sink := &ToolMeta{V: 1, OK: true, Status: StatusOK}
	parent := ExecutionContext{
		ResultFormat: ResultFormatV2,
		MetaSink:     sink,
	}
	nested := parent.ForNested()
	if nested.ResultFormat != ResultFormatV2 {
		t.Fatalf("ForNested().ResultFormat = %q, want %q", nested.ResultFormat, ResultFormatV2)
	}
	if nested.MetaSink != nil {
		t.Fatalf("ForNested().MetaSink = %+v, want nil", nested.MetaSink)
	}
}

func TestCatalogImplementsMetaDispatcherAndDelegatesExecuteFunctionCall(t *testing.T) {
	cat := newTestCatalog(t, testTool(t)).WithResultFormat(ResultFormatV2)
	var md MetaDispatcher = cat
	call := callJSON(t, "c-md", "echo", `{"command":"hi"}`)
	out1, err1 := md.ExecuteFunctionCall(context.Background(), call, ExecutionContext{})
	out2, meta2, err2 := md.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
	if err1 != nil || err2 != nil {
		t.Fatalf("errors = %v, %v", err1, err2)
	}
	if string(out1) != string(out2) {
		t.Fatalf("ExecuteFunctionCall != ExecuteFunctionCallWithMeta: %s vs %s", out1, out2)
	}
	if meta2 == nil || meta2.V != 1 || !meta2.OK || meta2.Status != StatusOK {
		t.Fatalf("meta2 = %+v", meta2)
	}
}
