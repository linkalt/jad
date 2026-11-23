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

func TestCatalogPreDispatchHeads(t *testing.T) {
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
		ExecuteResult: func(context.Context, map[string]any, ExecutionContext) (Result, error) {
			return Result{Body: "ok", Meta: ToolMeta{OK: true, Status: StatusOK}}, nil
		},
	}

	cat := newTestCatalog(t, base, unlisted, panickingNorm, permissiveTool)

	t.Run("unknown tool with closest listed match", func(t *testing.T) {
		call := callJSON(t, "c-unk-1", "ech", `{"command":"x"}`)
		raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		_, got := decodeOutput(t, raw)
		want := `{"error":"unknown_tool","fix":{"one_of":["echo"]}}` + "\n"
		if got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
		if strings.Contains(got, `"tool"`) {
			t.Fatalf("unexpectedly echoed tool field: %q", got)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "unknown_tool", Status: StatusError}
		if meta == nil || !reflect.DeepEqual(*meta, wantMeta) {
			t.Fatalf("meta = %+v, want %+v", meta, wantMeta)
		}
	})

	t.Run("unknown tool without match and excludes unlisted", func(t *testing.T) {
		// "secret_hidde" is edit distance 1 from unlisted "secret_hidden", which must NOT be suggested.
		for _, call := range []json.RawMessage{
			callJSON(t, "c-unk-2", "completely_unrelated_tool", `{}`),
			callJSON(t, "c-unk-3", "secret_hidde", `{}`),
		} {
			raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			_, got := decodeOutput(t, raw)
			if got != `{"error":"unknown_tool"}`+"\n" {
				t.Fatalf("output = %q, want {\"error\":\"unknown_tool\"}\n", got)
			}
			if meta == nil || !reflect.DeepEqual(*meta, ToolMeta{V: 1, OK: false, Code: "unknown_tool", Status: StatusError}) {
				t.Fatalf("meta = %+v", meta)
			}
		}
	})

	t.Run("non-string arguments", func(t *testing.T) {
		call := callJSON(t, "c-nonstr", "echo", json.RawMessage(`{"command":"hi"}`))
		raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		_, got := decodeOutput(t, raw)
		want := `{"error":"validation_failed","msg":"function call arguments must be a JSON string"}` + "\n"
		if got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "validation_failed", Status: StatusInvalidInput}
		if meta == nil || !reflect.DeepEqual(*meta, wantMeta) {
			t.Fatalf("meta = %+v", meta)
		}
	})

	t.Run("invalid JSON arguments", func(t *testing.T) {
		badArg := `{"command":`
		call := callJSON(t, "c-badjson", "echo", badArg)

		var unused any
		decodeErr := json.Unmarshal([]byte(badArg), &unused)
		var synErr *json.SyntaxError
		if !errors.As(decodeErr, &synErr) {
			t.Fatalf("expected *json.SyntaxError, got %v", decodeErr)
		}

		raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		_, got := decodeOutput(t, raw)
		want := fmt.Sprintf(`{"error":"validation_failed","msg":"invalid JSON at byte %d"}`, synErr.Offset) + "\n"
		if got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
		if strings.Contains(got, "tool arguments must be valid JSON") || strings.Contains(got, "example_operation") {
			t.Fatalf("leaked forbidden prose/example: %q", got)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "validation_failed", Status: StatusInvalidInput}
		if meta == nil || !reflect.DeepEqual(*meta, wantMeta) {
			t.Fatalf("meta = %+v", meta)
		}
	})

	t.Run("schema issues ignore an unknown property", func(t *testing.T) {
		call := callJSON(t, "c-schema", "echo", `{"command":5,"legacy":true}`)
		// legacy is ignored, so the report holds the issue of command only, with no hint for legacy.
		issues, err := base.Validator.validateArguments([]byte(`{"command":5}`), []byte(`{"command":5,"legacy":true}`))
		if err != nil {
			t.Fatalf("ValidateArguments() error = %v", err)
		}
		issues = ApplyArgumentIssueHints(issues, base.RejectedProperties)

		raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		_, got := decodeOutput(t, raw)
		var head struct {
			Error string `json:"error"`
			Msg   string `json:"msg"`
			Fix   any    `json:"fix"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSuffix(got, "\n")), &head); err != nil {
			t.Fatalf("Unmarshal(head) error = %v", err)
		}
		wantMsg := strings.Join(DescribeBoundedArgumentIssues(issues, 20, 200), "; ")
		if head.Error != "validation_failed" || head.Msg != wantMsg || head.Fix != nil {
			t.Fatalf("head = %+v, want error=validation_failed msg=%q fix=nil", head, wantMsg)
		}
		if strings.Contains(got, "legacy") || strings.Contains(got, "example_operation") {
			t.Fatalf("unexpectedly included legacy or example_operation: %q", got)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "validation_failed", Status: StatusInvalidInput}
		if meta == nil || !reflect.DeepEqual(*meta, wantMeta) {
			t.Fatalf("meta = %+v", meta)
		}
	})

	t.Run("non-object JSON arguments", func(t *testing.T) {
		call := callJSON(t, "c-nonobj", "permissive", `[1,2,3]`)
		raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		_, got := decodeOutput(t, raw)
		want := `{"error":"validation_failed","msg":"arguments must be a JSON object"}` + "\n"
		if got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
		if meta == nil || meta.Status != StatusInvalidInput || meta.Code != "validation_failed" || meta.OK {
			t.Fatalf("meta = %+v", meta)
		}
	})

	t.Run("normalizer panic uses internalExecutionFailure", func(t *testing.T) {
		call := callJSON(t, "c-norm", "panicking_norm", `{"command":"x"}`)
		raw, meta, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("error = %v", err)
		}
		_, got := decodeOutput(t, raw)
		want := `{"error":"internal","retry":true,"cause":"panic"}` + "\n"
		if got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
		if strings.Contains(got, "panicking_norm") || strings.Contains(got, "norm boom") {
			t.Fatalf("leaked name or panic text: %q", got)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "tool_execution_failed", Status: StatusError}
		if meta == nil || !reflect.DeepEqual(*meta, wantMeta) {
			t.Fatalf("meta = %+v", meta)
		}
	})
}

func TestCatalogExecuteResultSuccessAndFailures(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"}},"additionalProperties":false}`)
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

	cat := newTestCatalog(t, tool)

	rawOK, metaOK, err := cat.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-ok", "res_tool", `{"mode":"ok"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("ok error = %v", err)
	}
	_, textOK := decodeOutput(t, rawOK)
	if textOK != `{"k":"v"}`+"\nhello" {
		t.Fatalf("ok = %q", textOK)
	}
	if metaOK == nil || metaOK.V != 1 || !metaOK.OK || metaOK.Status != StatusOK {
		t.Fatalf("ok meta = %+v", metaOK)
	}

	cases := []struct {
		mode     string
		wantHead string
	}{
		{mode: "err", wantHead: `{"error":"internal","retry":true}` + "\n"},
		{mode: "panic", wantHead: `{"error":"internal","retry":true,"cause":"panic"}` + "\n"},
		{mode: "cancel", wantHead: `{"error":"internal","retry":true,"cause":"cancelled"}` + "\n"},
		{mode: "deadline", wantHead: `{"error":"internal","retry":true,"cause":"cancelled"}` + "\n"},
	}
	wantH8Meta := ToolMeta{V: 1, OK: false, Code: "tool_execution_failed", Status: StatusError}

	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			call := callJSON(t, "c-fail", "res_tool", fmt.Sprintf(`{"mode":%q}`, tc.mode))
			out, m, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			_, s := decodeOutput(t, out)
			if s != tc.wantHead {
				t.Fatalf("output = %q, want %q", s, tc.wantHead)
			}
			if strings.Contains(s, "res_tool") || strings.Contains(s, "secret") {
				t.Fatalf("leaked name/secret: %q", s)
			}
			if m == nil || !reflect.DeepEqual(*m, wantH8Meta) {
				t.Fatalf("meta = %+v, want %+v", m, wantH8Meta)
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

	cat := newTestCatalog(t, tool)

	// Valid default meta
	rawValid, metaValid, err := cat.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-valid", "out_tool", `{"mode":"valid"}`), ExecutionContext{})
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
	_, metaSink, err := cat.ExecuteFunctionCallWithMeta(context.Background(), callJSON(t, "c-sink", "out_tool", `{"mode":"valid_sink"}`), ExecutionContext{})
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
		want string
	}{
		{mode: "bad_json", want: `{"error":"internal","retry":true}` + "\n"},
		{mode: "err", want: `{"error":"internal","retry":true}` + "\n"},
		{mode: "panic", want: `{"error":"internal","retry":true,"cause":"panic"}` + "\n"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			call := callJSON(t, "c-out-fail", "out_tool", fmt.Sprintf(`{"mode":%q}`, tc.mode))
			out, m, err := cat.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			_, s := decodeOutput(t, out)
			if s != tc.want {
				t.Fatalf("output = %q, want %q", s, tc.want)
			}
			if m == nil || !reflect.DeepEqual(*m, wantH8Meta) {
				t.Fatalf("meta = %+v", m)
			}
		})
	}
}

func TestNewCatalogExecutorCountErrors(t *testing.T) {
	base := testTool(t)

	noExec := base
	noExec.ExecuteResult = nil
	if _, err := NewCatalog([]Tool{noExec}); err == nil || !strings.Contains(err.Error(), "has no executor") {
		t.Fatalf("0 executors err = %v, want 'has no executor'", err)
	}

	resultAndOutput := base
	resultAndOutput.ExecuteOutput = func(context.Context, map[string]any, ExecutionContext) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}
	if _, err := NewCatalog([]Tool{resultAndOutput}); err == nil || !strings.Contains(err.Error(), "has multiple executors") {
		t.Fatalf("ExecuteResult+ExecuteOutput err = %v, want 'has multiple executors'", err)
	}
}

func TestForNestedClearsMetaSink(t *testing.T) {
	sink := &ToolMeta{V: 1, OK: true, Status: StatusOK}
	parent := ExecutionContext{
		SessionKey: "sess-1",
		MetaSink:   sink,
	}
	nested := parent.ForNested()
	if nested.SessionKey != "sess-1" {
		t.Fatalf("ForNested().SessionKey = %q, want sess-1", nested.SessionKey)
	}
	if nested.MetaSink != nil {
		t.Fatalf("ForNested().MetaSink = %+v, want nil", nested.MetaSink)
	}
}

func TestCatalogImplementsMetaDispatcherAndDelegatesExecuteFunctionCall(t *testing.T) {
	cat := newTestCatalog(t, testTool(t))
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
