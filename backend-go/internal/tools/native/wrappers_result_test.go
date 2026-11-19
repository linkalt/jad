package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var hookTimingRE = regexp.MustCompile(`\b\d+ ms\b`)

func decodeResultOutput(t *testing.T, raw json.RawMessage) (string, string, json.RawMessage) {
	t.Helper()
	var env struct {
		Type   string          `json:"type"`
		CallID string          `json:"call_id"`
		Output json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("Unmarshal(envelope) error = %v; raw=%s", err, raw)
	}
	if env.Type != "function_call_output" {
		t.Fatalf("envelope type = %q, want function_call_output", env.Type)
	}
	var text string
	_ = json.Unmarshal(env.Output, &text)
	return env.CallID, text, env.Output
}

func makeCallJSON(t *testing.T, callID, name, arguments string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{
		"type":      "function_call",
		"call_id":   callID,
		"name":      name,
		"arguments": arguments,
	})
	if err != nil {
		t.Fatalf("Marshal(call) error = %v", err)
	}
	return raw
}

func compileTestValidator(t *testing.T) *tools.SchemaValidator {
	t.Helper()
	v, err := tools.CompileSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	return v
}

func TestWithShellChangeScanExecuteResult(t *testing.T) {
	validator := compileTestValidator(t)

	buildPair := func(hooks sessionfs.HooksSettings) (execTool, resultTool tools.Tool) {
		bodyFn := func(execution tools.ExecutionContext) (string, error) {
			if err := os.WriteFile(filepath.Join(execution.WorkspaceRoot, "a.txt"), []byte("1"), 0o644); err != nil {
				return "", err
			}
			if err := os.WriteFile(filepath.Join(execution.WorkspaceRoot, "b.txt"), []byte("2"), 0o644); err != nil {
				return "", err
			}
			return "ran", nil
		}
		execTool = tools.Tool{
			Definition: tools.Definition{ID: "shell_exec", Source: "native", Name: "shell_exec", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			Execute: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (string, error) {
				body, err := bodyFn(execution)
				if err != nil {
					return "", err
				}
				return tools.RenderToolResult(tools.ResultOptions{
					ID:      execution.CallID,
					Status:  tools.StatusOK,
					Summary: "ran",
					Content: &tools.Content{Text: body},
				})
			},
		}
		resultTool = tools.Tool{
			Definition: tools.Definition{ID: "shell_result", Source: "native", Name: "shell_result", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ExecuteResult: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
				body, err := bodyFn(execution)
				if err != nil {
					return tools.Result{}, err
				}
				return tools.Result{
					Body: body,
					Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
					V1: &tools.ResultOptions{
						Status:  tools.StatusOK,
						Summary: "ran",
						Content: &tools.Content{Text: body},
					},
				}, nil
			},
		}
		wrappedExec := WithShellChangeScan(execTool, hooks)
		wrappedResult := WithShellChangeScan(resultTool, hooks)
		if wrappedResult.Execute != nil || wrappedResult.ExecuteOutput != nil || wrappedResult.ExecuteResult == nil {
			t.Fatalf("WithShellChangeScan must preserve single ExecuteResult executor; got Execute=%v ExecuteResult=%v ExecuteOutput=%v",
				wrappedResult.Execute != nil, wrappedResult.ExecuteResult != nil, wrappedResult.ExecuteOutput != nil)
		}
		return wrappedExec, wrappedResult
	}

	t.Run("overflow note in v1 and v2", func(t *testing.T) {
		settings := hookTestSettings()
		settings.ShellChanges = sessionfs.HookShellChangesScan
		settings.ShellScanMaxFiles = 100
		settings.ShellMaxChangedFiles = 1

		wrappedExec, wrappedResult := buildPair(settings)
		catV1, err := tools.NewCatalog([]tools.Tool{wrappedExec, wrappedResult})
		if err != nil {
			t.Fatalf("NewCatalog() error = %v", err)
		}
		// The v1 half is an explicit v1-envelope case: pinned to v1 until P5 retires it.
		catV1 = catV1.WithResultFormat(tools.ResultFormatV1)
		catV2 := catV1.WithResultFormat(tools.ResultFormatV2)

		rootExec := t.TempDir()
		rawLegacyV1, err := catV1.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-scan", "shell_exec", `{}`), tools.ExecutionContext{
			WorkspaceRoot: rootExec,
			OnFileChange:  func(string, string) {},
		})
		if err != nil {
			t.Fatalf("legacy v1 error = %v", err)
		}
		rootResV1 := t.TempDir()
		rawResV1, err := catV1.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-scan", "shell_result", `{}`), tools.ExecutionContext{
			WorkspaceRoot: rootResV1,
			OnFileChange:  func(string, string) {},
		})
		if err != nil {
			t.Fatalf("result v1 error = %v", err)
		}
		wantV1 := functionCallOutput(t, string(rawLegacyV1))
		gotV1 := functionCallOutput(t, string(rawResV1))
		if gotV1 != wantV1 {
			t.Fatalf("v1 masked output mismatch:\ngot:\n%s\nwant:\n%s", gotV1, wantV1)
		}

		rootResV2 := t.TempDir()
		var reported []string
		rawResV2, err := catV2.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-scan-v2", "shell_result", `{}`), tools.ExecutionContext{
			WorkspaceRoot: rootResV2,
			OnFileChange: func(path, action string) {
				reported = append(reported, action+":"+path)
			},
		})
		if err != nil {
			t.Fatalf("result v2 error = %v", err)
		}
		_, gotV2, _ := decodeResultOutput(t, rawResV2)
		wantV2 := "{}\nran\n\nThe call changed 2 files; only the first 1 were reported (hooks.shell_max_changed_files)."
		if gotV2 != wantV2 {
			t.Fatalf("v2 = %q, want %q", gotV2, wantV2)
		}
		if len(reported) != 1 || reported[0] != "created:a.txt" {
			t.Fatalf("reported = %v, want [created:a.txt]", reported)
		}
	})

	t.Run("max files limit note in v1 and v2", func(t *testing.T) {
		settings := hookTestSettings()
		settings.ShellChanges = sessionfs.HookShellChangesScan
		settings.ShellScanMaxFiles = 1
		settings.ShellMaxChangedFiles = 10

		wrappedExec, wrappedResult := buildPair(settings)
		catV1, err := tools.NewCatalog([]tools.Tool{wrappedExec, wrappedResult})
		if err != nil {
			t.Fatalf("NewCatalog() error = %v", err)
		}
		// The v1 half is an explicit v1-envelope case: pinned to v1 until P5 retires it.
		catV1 = catV1.WithResultFormat(tools.ResultFormatV1)
		catV2 := catV1.WithResultFormat(tools.ResultFormatV2)

		seed := func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, "pre1.txt"), []byte("1"), 0o644)
			_ = os.WriteFile(filepath.Join(dir, "pre2.txt"), []byte("2"), 0o644)
		}
		rootExec := t.TempDir()
		seed(rootExec)
		rawLegacyV1, err := catV1.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-limit", "shell_exec", `{}`), tools.ExecutionContext{
			WorkspaceRoot: rootExec,
			OnFileChange:  func(string, string) {},
		})
		if err != nil {
			t.Fatalf("legacy v1 error = %v", err)
		}
		rootResV1 := t.TempDir()
		seed(rootResV1)
		rawResV1, err := catV1.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-limit", "shell_result", `{}`), tools.ExecutionContext{
			WorkspaceRoot: rootResV1,
			OnFileChange:  func(string, string) {},
		})
		if err != nil {
			t.Fatalf("result v1 error = %v", err)
		}
		if got, want := functionCallOutput(t, string(rawResV1)), functionCallOutput(t, string(rawLegacyV1)); got != want {
			t.Fatalf("v1 limit masked mismatch:\ngot:\n%s\nwant:\n%s", got, want)
		}

		rootResV2 := t.TempDir()
		seed(rootResV2)
		rawResV2, err := catV2.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-limit-v2", "shell_result", `{}`), tools.ExecutionContext{
			WorkspaceRoot: rootResV2,
			OnFileChange:  func(string, string) {},
		})
		if err != nil {
			t.Fatalf("result v2 error = %v", err)
		}
		_, gotV2, _ := decodeResultOutput(t, rawResV2)
		wantV2 := "{}\nran\n\nChanged files were not looked for: the workspace holds more than 1 files (hooks.shell_scan_max_files)."
		if gotV2 != wantV2 {
			t.Fatalf("v2 limit = %q, want %q", gotV2, wantV2)
		}
	})

	t.Run("error passes through without scan note", func(t *testing.T) {
		settings := hookTestSettings()
		settings.ShellChanges = sessionfs.HookShellChangesScan
		settings.ShellScanMaxFiles = 1
		settings.ShellMaxChangedFiles = 1
		errTool := tools.Tool{
			Definition: tools.Definition{ID: "shell_err", Source: "native", Name: "shell_err"},
			ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
				return tools.Result{}, errors.New("boom")
			},
		}
		wrapped := WithShellChangeScan(errTool, settings)
		_, err := wrapped.ExecuteResult(context.Background(), nil, tools.ExecutionContext{
			WorkspaceRoot: t.TempDir(),
			OnFileChange:  func(string, string) {},
		})
		if err == nil || err.Error() != "boom" {
			t.Fatalf("err = %v, want boom", err)
		}
	})
}

func TestWithPostEditHooksExecuteResult(t *testing.T) {
	validator := compileTestValidator(t)
	settings := hookTestSettings(shHook("lint", `echo "bad: $0"; exit 3`, ".go"))

	// E-D33: ExecuteOutput-only tool must not gain Execute or ExecuteResult.
	outputOnly := tools.Tool{
		Definition: tools.Definition{ID: "out_only", Source: "native", Name: "out_only"},
		ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			return json.RawMessage(`"ok"`), nil
		},
	}
	wrappedOut := WithPostEditHooks(outputOnly, settings, "")
	if wrappedOut.Execute != nil || wrappedOut.ExecuteResult != nil || wrappedOut.ExecuteOutput == nil {
		t.Fatalf("WithPostEditHooks added executor to ExecuteOutput-only tool")
	}

	makeChangeExec := func(fail bool, change bool) tools.Tool {
		return tools.Tool{
			Definition: tools.Definition{ID: "pe_exec", Source: "native", Name: "pe_exec", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			Execute: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (string, error) {
				if fail {
					return "", errors.New("write failed")
				}
				if change {
					_ = os.WriteFile(filepath.Join(execution.WorkspaceRoot, "a.go"), []byte("package a\n"), 0o644)
					if execution.OnFileChange != nil {
						execution.OnFileChange("a.go", "created")
					}
				}
				return tools.RenderToolResult(tools.ResultOptions{
					ID:      execution.CallID,
					Status:  tools.StatusOK,
					Summary: "wrote",
				})
			},
		}
	}
	makeChangeResult := func(fail bool, change bool) tools.Tool {
		return tools.Tool{
			Definition: tools.Definition{ID: "pe_result", Source: "native", Name: "pe_result", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ExecuteResult: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
				if fail {
					return tools.Result{}, errors.New("write failed")
				}
				if change {
					_ = os.WriteFile(filepath.Join(execution.WorkspaceRoot, "a.go"), []byte("package a\n"), 0o644)
					if execution.OnFileChange != nil {
						execution.OnFileChange("a.go", "created")
					}
				}
				return tools.Result{
					Body: "wrote",
					Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
					V1:   &tools.ResultOptions{Status: tools.StatusOK, Summary: "wrote"},
				}, nil
			},
		}
	}

	wrappedExec := WithPostEditHooks(makeChangeExec(false, true), settings, "")
	wrappedRes := WithPostEditHooks(makeChangeResult(false, true), settings, "")
	if wrappedRes.Execute != nil || wrappedRes.ExecuteOutput != nil || wrappedRes.ExecuteResult == nil {
		t.Fatalf("WithPostEditHooks must keep Execute == nil on ExecuteResult-only tool")
	}

	catV1, err := tools.NewCatalog([]tools.Tool{wrappedExec, wrappedRes})
	if err != nil {
		t.Fatalf("NewCatalog() error = %v", err)
	}
	// The v1 half is an explicit v1-envelope case: pinned to v1 until P5 retires it.
	catV1 = catV1.WithResultFormat(tools.ResultFormatV1)
	catV2 := catV1.WithResultFormat(tools.ResultFormatV2)

	rawLegacyV1, err := catV1.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-pe", "pe_exec", `{}`), tools.ExecutionContext{WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("legacy v1 error = %v", err)
	}
	rawResV1, err := catV1.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-pe", "pe_result", `{}`), tools.ExecutionContext{WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("result v1 error = %v", err)
	}
	wantV1 := hookTimingRE.ReplaceAllString(functionCallOutput(t, string(rawLegacyV1)), "* ms")
	gotV1 := hookTimingRE.ReplaceAllString(functionCallOutput(t, string(rawResV1)), "* ms")
	if gotV1 != wantV1 {
		t.Fatalf("v1 post-edit mismatch:\ngot:\n%s\nwant:\n%s", gotV1, wantV1)
	}

	rawResV2, err := catV2.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-pe-v2", "pe_result", `{}`), tools.ExecutionContext{WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("result v2 error = %v", err)
	}
	_, gotV2, _ := decodeResultOutput(t, rawResV2)
	for _, want := range []string{"{}\nwrote\n\npost-edit checks for a.go\n", "[lint] failed, exit 3", "bad: a.go"} {
		if !strings.Contains(gotV2, want) {
			t.Fatalf("v2 output lacks %q:\n%s", want, gotV2)
		}
	}

	// No report when unchanged.
	unchangedRes := WithPostEditHooks(makeChangeResult(false, false), settings, "")
	catUnchanged, err := tools.NewCatalog([]tools.Tool{unchangedRes})
	if err != nil {
		t.Fatalf("NewCatalog() error = %v", err)
	}
	rawUnchanged, err := catUnchanged.WithResultFormat(tools.ResultFormatV2).ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-unchanged", "pe_result", `{}`), tools.ExecutionContext{WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("unchanged v2 error = %v", err)
	}
	_, gotUnchanged, _ := decodeResultOutput(t, rawUnchanged)
	if gotUnchanged != "{}\nwrote" {
		t.Fatalf("unchanged v2 = %q, want %q", gotUnchanged, "{}\nwrote")
	}

	// No report when call fails.
	failedRes := WithPostEditHooks(makeChangeResult(true, true), settings, "")
	if _, err := failedRes.ExecuteResult(context.Background(), nil, tools.ExecutionContext{WorkspaceRoot: t.TempDir()}); err == nil || err.Error() != "write failed" {
		t.Fatalf("failed ExecuteResult err = %v, want write failed", err)
	}
}

func TestWithToolEventHooksBlockingPreToolAllExecutors(t *testing.T) {
	validator := compileTestValidator(t)
	postMark := filepath.Join(t.TempDir(), "post-ran")
	settings := eventSettings(
		[]sessionfs.ToolEventHook{blockingHook("gate", "*", `echo "stop<now>"; exit 3`)},
		[]sessionfs.ToolEventHook{eventHook("after", "*", `touch `+postMark)},
	)

	var execRan, resultRan, outputRan int
	execTool := tools.Tool{
		Definition: tools.Definition{ID: "blk_exec", Source: "native", Name: "blk_exec", InputSchema: json.RawMessage(`{"type":"object"}`)},
		Validator:  validator,
		Execute: func(context.Context, map[string]any, tools.ExecutionContext) (string, error) {
			execRan++
			return "ok", nil
		},
	}
	resultTool := tools.Tool{
		Definition: tools.Definition{ID: "blk_result", Source: "native", Name: "blk_result", InputSchema: json.RawMessage(`{"type":"object"}`)},
		Validator:  validator,
		ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			resultRan++
			return tools.Result{Body: "ok"}, nil
		},
	}
	outputTool := tools.Tool{
		Definition: tools.Definition{ID: "blk_output", Source: "native", Name: "blk_output", InputSchema: json.RawMessage(`{"type":"object"}`)},
		Validator:  validator,
		ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			outputRan++
			return json.RawMessage(`[{"type":"input_text","text":"ok"}]`), nil
		},
	}

	hooked := WithToolEventHooksAll([]tools.Tool{execTool, resultTool, outputTool}, settings, "")
	if hooked[1].Execute != nil || hooked[1].ExecuteOutput != nil || hooked[1].ExecuteResult == nil {
		t.Fatalf("WithToolEventHooks added executor to ExecuteResult-only tool")
	}

	catV1, err := tools.NewCatalog(hooked)
	if err != nil {
		t.Fatalf("NewCatalog() error = %v", err)
	}
	// The v1 half is an explicit v1-envelope case: pinned to v1 until P5 retires it.
	catV1 = catV1.WithResultFormat(tools.ResultFormatV1)
	catV2 := catV1.WithResultFormat(tools.ResultFormatV2)

	wantMeta := tools.ToolMeta{V: 1, OK: false, Code: "blocked_by_hook", Status: tools.StatusBlocked}

	for _, tc := range []struct {
		name         string
		isOutputKind bool
	}{
		{name: "blk_exec"},
		{name: "blk_result"},
		{name: "blk_output", isOutputKind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			callID := "c-blk-" + tc.name
			call := makeCallJSON(t, callID, tc.name, `{}`)

			rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, tools.ExecutionContext{WorkspaceRoot: root})
			if err != nil {
				t.Fatalf("v1 error = %v", err)
			}
			_, gotV1, rawOutV1 := decodeResultOutput(t, rawV1)
			report := "pre-tool hooks for " + tc.name + "\n[gate] failed, exit 3 (0 ms, in .)\nstop<now>"
			// Timing may be 0 ms or a few ms; build legacy expectation by masking timing.
			wantV1, err := tools.RenderToolResult(tools.ResultOptions{
				ID:      callID,
				Status:  tools.StatusBlocked,
				Summary: "Not run: pre_tool hook gate blocked this call.",
				Information: []tools.Information{
					{Key: "error_type", Value: "execution"},
					{Key: "error_code", Value: "blocked_by_hook"},
					{Key: "tool", Value: tc.name},
					{Key: "hook", Value: "gate"},
				},
				Content: &tools.Content{Text: report},
			})
			if err != nil {
				t.Fatalf("RenderToolResult() error = %v", err)
			}
			maskedGotV1 := hookTimingRE.ReplaceAllString(contentTokens.ReplaceAllString(gotV1, "token=*"), "* ms")
			maskedWantV1 := hookTimingRE.ReplaceAllString(contentTokens.ReplaceAllString(wantV1, "token=*"), "* ms")
			if maskedGotV1 != maskedWantV1 {
				t.Fatalf("v1 blocked mismatch:\ngot:\n%s\nwant:\n%s", maskedGotV1, maskedWantV1)
			}
			if tc.isOutputKind {
				wantRawV1, err := json.Marshal(gotV1)
				if err != nil {
					t.Fatalf("json.Marshal() error = %v", err)
				}
				if !bytes.Equal(rawOutV1, wantRawV1) {
					t.Fatalf("v1 ExecuteOutput must use json.Marshal: got %s, want %s", rawOutV1, wantRawV1)
				}
			}
			if metaV1 == nil || !reflect.DeepEqual(*metaV1, wantMeta) {
				t.Fatalf("v1 meta = %+v, want %+v", metaV1, wantMeta)
			}

			rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, tools.ExecutionContext{WorkspaceRoot: root})
			if err != nil {
				t.Fatalf("v2 error = %v", err)
			}
			_, gotV2, rawOutV2 := decodeResultOutput(t, rawV2)
			headLine, bodyPart, hasNL := strings.Cut(gotV2, "\n")
			if !hasNL {
				t.Fatalf("v2 blocked output missing newline: %q", gotV2)
			}
			if headLine != `{"error":"blocked_by_hook","hook":"gate"}` {
				t.Fatalf("v2 head = %q, want %q", headLine, `{"error":"blocked_by_hook","hook":"gate"}`)
			}
			if strings.Contains(headLine, tc.name) || strings.Contains(headLine, `"tool"`) || strings.Contains(gotV2, "Not run") {
				t.Fatalf("v2 leaked tool or Not run: %q", gotV2)
			}
			maskedBody := hookTimingRE.ReplaceAllString(bodyPart, "* ms")
			wantBody := "pre-tool hooks for " + tc.name + "\n[gate] failed, exit 3 (* ms, in .)\nstop<now>"
			if maskedBody != wantBody {
				t.Fatalf("v2 body = %q, want %q", maskedBody, wantBody)
			}
			if tc.isOutputKind {
				wantRawV2, err := tools.MarshalJSON(gotV2)
				if err != nil {
					t.Fatalf("tools.MarshalJSON() error = %v", err)
				}
				if !bytes.Equal(rawOutV2, wantRawV2) {
					t.Fatalf("v2 ExecuteOutput must use tools.MarshalJSON: got %s, want %s", rawOutV2, wantRawV2)
				}
				if bytes.Contains(rawOutV2, []byte(`\u003c`)) {
					t.Fatalf("v2 ExecuteOutput HTML-escaped '<': %s", rawOutV2)
				}
			}
			if metaV2 == nil || !reflect.DeepEqual(*metaV2, wantMeta) {
				t.Fatalf("v2 meta = %+v, want %+v", metaV2, wantMeta)
			}
		})
	}

	if execRan != 0 || resultRan != 0 || outputRan != 0 {
		t.Fatalf("inner tools ran despite block: exec=%d result=%d output=%d", execRan, resultRan, outputRan)
	}
	if _, err := os.Stat(postMark); err == nil {
		t.Fatal("post_tool ran after blocking pre_tool hook")
	}
}

func TestWithToolEventHooksPostToolAndReports(t *testing.T) {
	validator := compileTestValidator(t)

	t.Run("ExecuteResult report and stdin payload in v1 and v2", func(t *testing.T) {
		root := t.TempDir()
		postPayloadPath := filepath.Join(root, "post-payload.json")
		settings := eventSettings(
			[]sessionfs.ToolEventHook{eventHook("before", "*", `echo pre-note`)},
			[]sessionfs.ToolEventHook{eventHook("after", "*", `cat > `+postPayloadPath+`; echo post-note`)},
		)

		exit := 2
		resTool := tools.Tool{
			Definition: tools.Definition{ID: "res_post", Source: "native", Name: "res_post", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ExecuteResult: func(_ context.Context, args map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
				return tools.Result{
					Head: []tools.Information{{Key: "exit", Value: exit}},
					Body: "tool-body",
					Meta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: &exit},
					V1: &tools.ResultOptions{
						Status:  tools.StatusError,
						Summary: "non-zero",
						Content: &tools.Content{Text: "tool-body"},
					},
				}, nil
			},
		}
		catV1, err := tools.NewCatalog([]tools.Tool{WithToolEventHooks(resTool, settings, "")})
		if err != nil {
			t.Fatalf("NewCatalog() error = %v", err)
		}
		// The v1 half is an explicit v1-envelope case: pinned to v1 until P5 retires it.
		catV1 = catV1.WithResultFormat(tools.ResultFormatV1)
		catV2 := catV1.WithResultFormat(tools.ResultFormatV2)

		// v2
		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-er-v2", "res_post", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2, _ := decodeResultOutput(t, rawV2)
		var payloadV2 toolEventPayload
		rawPayloadV2, err := os.ReadFile(postPayloadPath)
		if err != nil || json.Unmarshal(rawPayloadV2, &payloadV2) != nil {
			t.Fatalf("read v2 payload = %q, err=%v", rawPayloadV2, err)
		}
		wantRenderedBeforeNotesV2 := "{\"exit\":2}\ntool-body"
		if payloadV2.Result != wantRenderedBeforeNotesV2 {
			t.Fatalf("post_tool stdin result under v2 = %q, want %q", payloadV2.Result, wantRenderedBeforeNotesV2)
		}
		if !strings.HasPrefix(gotV2, wantRenderedBeforeNotesV2+"\n\npre-tool hooks for res_post") || !strings.Contains(gotV2, "post-note") {
			t.Fatalf("v2 output missing rendered body or notes:\n%s", gotV2)
		}
		if metaV2 == nil || metaV2.OK || metaV2.Code != "nonzero_exit" || metaV2.ExitCode == nil || *metaV2.ExitCode != 2 {
			t.Fatalf("v2 meta = %+v, want nonzero_exit with ExitCode 2", metaV2)
		}

		// v1
		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-er-v1", "res_post", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1, _ := decodeResultOutput(t, rawV1)
		var payloadV1 toolEventPayload
		rawPayloadV1, err := os.ReadFile(postPayloadPath)
		if err != nil || json.Unmarshal(rawPayloadV1, &payloadV1) != nil {
			t.Fatalf("read v1 payload = %q, err=%v", rawPayloadV1, err)
		}
		if !strings.Contains(payloadV1.Result, `"status":"error"`) || !strings.Contains(payloadV1.Result, "tool-body") || strings.Contains(payloadV1.Result, "post-note") {
			t.Fatalf("post_tool stdin result under v1 unexpected:\n%s", payloadV1.Result)
		}
		if !strings.HasPrefix(gotV1, payloadV1.Result) {
			t.Fatalf("v1 output must start with the post_tool payload result:\npayload=%s\noutput=%s", payloadV1.Result, gotV1)
		}
		if strings.Count(gotV1, "--- CONTENT token=") != 2 || !strings.Contains(gotV1, "pre-note") || !strings.Contains(gotV1, "post-note") {
			t.Fatalf("v1 output expected inner CONTENT + extra CONTENT report:\n%s", gotV1)
		}
		if metaV1 == nil || metaV1.Code != "nonzero_exit" || metaV1.ExitCode == nil || *metaV1.ExitCode != 2 {
			t.Fatalf("v1 meta = %+v, want nonzero_exit with ExitCode 2", metaV1)
		}
	})

	t.Run("Execute under v2 with inner v2 text vs inner v1-status text", func(t *testing.T) {
		root := t.TempDir()
		settings := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("audit", "*", `echo seen`)})

		// Real WithLazyGate refusal on legacy Execute under v2 -> inner v2 text -> E-D31 plain join.
		lazyReal := tools.Tool{
			Definition: tools.Definition{ID: "mcp:docs:search", Source: "mcp", Name: "docs_search", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			Execute: func(context.Context, map[string]any, tools.ExecutionContext) (string, error) {
				return "never", nil
			},
		}
		set := tools.NewLazySet([]string{"mcp:docs:*"}, 256, nil)
		set.Bind([]tools.Tool{lazyReal})
		gated, ok := set.Gate(lazyReal)
		if !ok {
			t.Fatal("expected lazy gate")
		}

		// Legacy Execute returning v1-status text under v2 -> AppendContent.
		v1StatusTool := tools.Tool{
			Definition: tools.Definition{ID: "legacy_v1", Source: "native", Name: "legacy_v1", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			Execute: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (string, error) {
				return tools.RenderToolResult(tools.ResultOptions{
					ID:      execution.CallID,
					Status:  tools.StatusOK,
					Summary: "legacy",
				})
			},
		}

		catV2, err := tools.NewCatalog(WithToolEventHooksAll([]tools.Tool{gated, v1StatusTool}, settings, ""))
		if err != nil {
			t.Fatalf("NewCatalog() error = %v", err)
		}
		catV2 = catV2.WithResultFormat(tools.ResultFormatV2)

		rawLazy, metaLazy, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-lazy-v2", "docs_search", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil {
			t.Fatalf("lazy v2 error = %v", err)
		}
		_, gotLazy, _ := decodeResultOutput(t, rawLazy)
		if strings.Contains(gotLazy, "--- CONTENT") {
			t.Fatalf("v2 lazy refusal with hook report must not wrap in CONTENT block:\n%s", gotLazy)
		}
		wantPrefix := `{"error":"lazy_tool_not_loaded","fix":{"use":"load_tool"}}` + "\n\npost-tool hooks for docs_search\n"
		if !strings.HasPrefix(gotLazy, wantPrefix) || !strings.Contains(gotLazy, "seen") {
			t.Fatalf("v2 lazy refusal + report = %q, want prefix %q", gotLazy, wantPrefix)
		}
		if metaLazy == nil || metaLazy.Code != "lazy_tool_not_loaded" {
			t.Fatalf("meta = %+v", metaLazy)
		}

		rawLegacy, _, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-leg-v2", "legacy_v1", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil {
			t.Fatalf("legacy under v2 error = %v", err)
		}
		_, gotLegacy, _ := decodeResultOutput(t, rawLegacy)
		if !strings.Contains(gotLegacy, "--- CONTENT token=") || !strings.Contains(gotLegacy, "seen") {
			t.Fatalf("v1-status text under v2 must keep AppendContent:\n%s", gotLegacy)
		}
	})

	t.Run("ExecuteOutput v2 string vs v1 string vs []part", func(t *testing.T) {
		root := t.TempDir()
		settings := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("audit", "*", `echo "seen<tag>"`)})

		outV2Str := tools.Tool{
			Definition: tools.Definition{ID: "out_v2str", Source: "native", Name: "out_v2str", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
				return tools.MarshalJSON("{\"ok\":true}\n")
			},
		}
		outV1Str := tools.Tool{
			Definition: tools.Definition{ID: "out_v1str", Source: "native", Name: "out_v1str", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ExecuteOutput: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
				text, err := tools.RenderToolResult(tools.ResultOptions{ID: execution.CallID, Status: tools.StatusOK, Summary: "ok"})
				if err != nil {
					return nil, err
				}
				return json.Marshal(text)
			},
		}
		outParts := tools.Tool{
			Definition: tools.Definition{ID: "out_parts", Source: "mcp", Name: "out_parts", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
				return json.RawMessage(`[{"type":"input_text","text":"hit"}]`), nil
			},
		}

		catV2, err := tools.NewCatalog(WithToolEventHooksAll([]tools.Tool{outV2Str, outV1Str, outParts}, settings, ""))
		if err != nil {
			t.Fatalf("NewCatalog() error = %v", err)
		}
		catV2 = catV2.WithResultFormat(tools.ResultFormatV2)

		// v2 string -> E-D31 join + MarshalJSON (no \u003c).
		rawV2Str, err := catV2.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-ov2", "out_v2str", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil {
			t.Fatalf("out_v2str error = %v", err)
		}
		_, gotV2Str, rawOutV2Str := decodeResultOutput(t, rawV2Str)
		if strings.Contains(gotV2Str, "--- CONTENT") || !strings.HasPrefix(gotV2Str, "{\"ok\":true}\n\npost-tool hooks for out_v2str\n") || !strings.Contains(gotV2Str, "seen<tag>") {
			t.Fatalf("out_v2str = %q", gotV2Str)
		}
		if bytes.Contains(rawOutV2Str, []byte(`\u003c`)) {
			t.Fatalf("out_v2str HTML-escaped '<': %s", rawOutV2Str)
		}

		// v1-status string under v2 -> AppendContent.
		rawV1Str, err := catV2.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-ov1", "out_v1str", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil {
			t.Fatalf("out_v1str error = %v", err)
		}
		_, gotV1Str, _ := decodeResultOutput(t, rawV1Str)
		if !strings.Contains(gotV1Str, "--- CONTENT token=") || !strings.Contains(gotV1Str, "seen<tag>") {
			t.Fatalf("out_v1str must use AppendContent: %s", gotV1Str)
		}

		// []part -> appends input_text part.
		rawParts, err := catV2.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "c-oparts", "out_parts", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil {
			t.Fatalf("out_parts error = %v", err)
		}
		_, _, rawOutParts := decodeResultOutput(t, rawParts)
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(rawOutParts, &parts); err != nil || len(parts) != 2 || parts[0].Text != "hit" || parts[1].Type != "input_text" || !strings.Contains(parts[1].Text, "seen<tag>") {
			t.Fatalf("out_parts = %s, err=%v", rawOutParts, err)
		}
	})

	t.Run("ExecuteResult delegating, rewrite, and error skip post_tool", func(t *testing.T) {
		root := t.TempDir()
		postMark := filepath.Join(root, "post-mark")
		settings := eventSettings(
			[]sessionfs.ToolEventHook{{
				Name:    "rewriter",
				Match:   "*",
				Rewrite: true,
				Argv:    []string{"sh", "-c", `echo '{"arguments":{"val":"rewritten"}}'`},
			}},
			[]sessionfs.ToolEventHook{eventHook("after", "*", `touch `+postMark)},
		)

		delegatingTool := tools.Tool{
			Definition: tools.Definition{ID: "del_res", Source: "native", Name: "del_res"},
			Delegate: func(args map[string]any) (string, map[string]any, bool) {
				if args["delegate"] == true {
					return "other", nil, true
				}
				return "", nil, false
			},
			ExecuteResult: func(_ context.Context, args map[string]any, _ tools.ExecutionContext) (tools.Result, error) {
				if args["fail"] == true {
					return tools.Result{}, errors.New("inner err")
				}
				val, _ := args["val"].(string)
				return tools.Result{Body: val}, nil
			},
		}
		wrapped := WithToolEventHooks(delegatingTool, settings, "")

		// Delegating skips both pre and post hooks.
		resDel, err := wrapped.ExecuteResult(context.Background(), map[string]any{"delegate": true, "val": "orig"}, tools.ExecutionContext{WorkspaceRoot: root})
		if err != nil || resDel.Body != "orig" || len(resDel.Notes) != 0 {
			t.Fatalf("delegating res=%+v err=%v", resDel, err)
		}
		if _, err := os.Stat(postMark); err == nil {
			t.Fatal("post_tool ran on delegated call")
		}

		// Inner error skips post_tool.
		errSettings := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("after", "*", `touch `+postMark)})
		wrappedErr := WithToolEventHooks(delegatingTool, errSettings, "")
		if _, err := wrappedErr.ExecuteResult(context.Background(), map[string]any{"fail": true}, tools.ExecutionContext{WorkspaceRoot: root}); err == nil {
			t.Fatal("expected inner error")
		}
		if _, err := os.Stat(postMark); err == nil {
			t.Fatal("post_tool ran on errored call")
		}

		// Rewrite updates arguments and post_tool runs.
		resOk, err := wrapped.ExecuteResult(context.Background(), map[string]any{"val": "orig"}, tools.ExecutionContext{WorkspaceRoot: root, ResultFormat: tools.ResultFormatV2})
		if err != nil {
			t.Fatalf("rewrite ExecuteResult error = %v", err)
		}
		if resOk.Body != "rewritten" {
			t.Fatalf("Body = %q, want rewritten", resOk.Body)
		}
		if len(resOk.Notes) != 1 || !strings.Contains(resOk.Notes[0], "[rewriter] rewrote the arguments") {
			t.Fatalf("Notes = %v, want rewrite note", resOk.Notes)
		}
		if _, err := os.Stat(postMark); err != nil {
			t.Fatal("post_tool did not run on successful ExecuteResult call")
		}
	})
}
