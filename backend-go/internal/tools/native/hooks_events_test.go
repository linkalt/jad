package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func eventSettings(pre, post []sessionfs.ToolEventHook) sessionfs.HooksSettings {
	settings := hookTestSettings()
	settings.PreTool, settings.PostTool = pre, post
	settings.MaxPayloadBytes = 4096
	return settings
}

func eventHook(name, match, script string) sessionfs.ToolEventHook {
	return sessionfs.ToolEventHook{Name: name, Match: match, Argv: []string{"sh", "-c", script}}
}

func quietEventHook(name, match, script string) sessionfs.ToolEventHook {
	hook := eventHook(name, match, script)
	hook.OnFailureOnly = true
	return hook
}

func recordingTool(name, id, source string) (tools.Tool, *int) {
	calls := 0
	tool := tools.Tool{
		Definition: tools.Definition{ID: id, Source: source, Name: name},
		Execute: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (string, error) {
			calls++
			return `{"id":"c","status":"ok","summary":"done"}` + "\n", nil
		},
	}
	return tool, &calls
}

func runEventTool(t *testing.T, tool tools.Tool, root string, arguments map[string]any) string {
	t.Helper()
	output, err := tool.Execute(context.Background(), arguments, tools.ExecutionContext{CallID: "c1", WorkspaceRoot: root, AgentName: "scout"})
	if err != nil {
		t.Fatal(err)
	}
	return output
}

func TestToolEventHooksFireOncePerCallAndSeeThePayload(t *testing.T) {
	root := t.TempDir()
	pre := filepath.Join(root, "pre.json")
	post := filepath.Join(root, "post.json")
	counter := filepath.Join(root, "count")
	settings := eventSettings(
		[]sessionfs.ToolEventHook{quietEventHook("before", "*", `cat > `+pre+`; echo x >> `+counter)},
		[]sessionfs.ToolEventHook{quietEventHook("after", "grep", `cat > `+post+`; echo x >> `+counter)},
	)
	tool, calls := recordingTool("grep", "grep", "native")
	output := runEventTool(t, WithToolEventHooks(tool, settings, ""), root, map[string]any{"pattern": "needle"})
	if *calls != 1 {
		t.Fatalf("tool ran %d times", *calls)
	}
	data, _ := os.ReadFile(counter)
	if strings.Count(string(data), "x") != 2 {
		t.Fatalf("each event must fire once per call, counter = %q", data)
	}
	var before, after toolEventPayload
	for path, into := range map[string]*toolEventPayload{pre: &before, post: &after} {
		raw, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(raw, into) != nil {
			t.Fatalf("payload %s = %q, %v", path, raw, err)
		}
	}
	if before.Event != "pre_tool" || before.Tool != "grep" || before.CallID != "c1" || before.Agent != "scout" || string(before.Arguments) != `{"pattern":"needle"}` || before.Result != "" {
		t.Errorf("pre payload = %+v", before)
	}
	if after.Event != "post_tool" || after.Status != "ok" || !strings.Contains(after.Result, `"summary":"done"`) {
		t.Errorf("post payload = %+v", after)
	}
	if strings.Contains(output, "hooks for") {
		t.Errorf("a passing on_failure_only command must add no report:\n%s", output)
	}
}

func TestToolEventHooksAppendTheReportAndKeepTheStatus(t *testing.T) {
	root := t.TempDir()
	settings := eventSettings(
		[]sessionfs.ToolEventHook{eventHook("gate", "*", `echo before-note; exit 3`)},
		[]sessionfs.ToolEventHook{eventHook("audit", "*", `echo after-note`)},
	)
	tool, calls := recordingTool("read", "read", "native")
	output := runEventTool(t, WithToolEventHooks(tool, settings, ""), root, map[string]any{})
	if *calls != 1 {
		t.Fatalf("a failing pre_tool command must not block the call, calls = %d", *calls)
	}
	for _, want := range []string{`"status":"ok"`, "pre-tool hooks for read", "[gate] failed, exit 3", "before-note", "post-tool hooks for read", "[audit] passed", "after-note"} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
}

func TestToolEventHooksMatchLikeToolsAllow(t *testing.T) {
	root := t.TempDir()
	mark := filepath.Join(root, "ran")
	script := `echo "$0" >> ` + mark
	cases := []struct {
		match, id, name, source string
		want                    bool
	}{
		{"*", "x", "anything", "native", true},
		{"read", "read", "read", "native", true},
		{"read", "grep", "grep", "native", false},
		{"mcp:docs:*", "mcp:docs:search", "docs_search", "mcp", true},
		{"mcp:docs:*", "mcp:docsx:search", "docsx_search", "mcp", false},
		{"mcp:docs:search", "mcp:docs:search", "docs_search", "mcp", true},
		{"mcp:docs:search", "mcp:docs:other", "docs_other", "mcp", false},
		{"read", "mcp:read:read", "read", "mcp", false},
	}
	for _, c := range cases {
		_ = os.Remove(mark)
		tool, _ := recordingTool(c.name, c.id, c.source)
		settings := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("m", c.match, script)})
		runEventTool(t, WithToolEventHooks(tool, settings, ""), root, map[string]any{})
		_, err := os.Stat(mark)
		if ran := err == nil; ran != c.want {
			t.Errorf("match %q on %s (%s): ran = %v, want %v", c.match, c.id, c.source, ran, c.want)
		}
	}
}

func TestToolEventHooksAddNothingWhenOffOrUncovered(t *testing.T) {
	root := t.TempDir()
	tool, _ := recordingTool("read", "read", "native")
	hook := []sessionfs.ToolEventHook{eventHook("n", "*", `echo never`)}
	off := eventSettings(hook, hook)
	off.Enabled = false
	if wrapped := WithToolEventHooks(tool, off, ""); runEventTool(t, wrapped, root, nil) != runEventTool(t, tool, root, nil) {
		t.Error("a disabled hook changed the output")
	}
	other := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("n", "grep", `echo never`)})
	if wrapped := WithToolEventHooks(tool, other, ""); wrapped.Execute == nil || strings.Contains(runEventTool(t, wrapped, root, nil), "hooks for") {
		t.Error("an uncovered tool changed")
	}
}

func TestToolEventHooksSkipPostToolForAFailedCall(t *testing.T) {
	root := t.TempDir()
	mark := filepath.Join(root, "ran")
	tool := tools.Tool{
		Definition: tools.Definition{ID: "boom", Source: "native", Name: "boom"},
		Execute: func(context.Context, map[string]any, tools.ExecutionContext) (string, error) {
			return "", errors.New("exploded")
		},
	}
	settings := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("a", "*", `echo > `+mark)})
	if _, err := WithToolEventHooks(tool, settings, "").Execute(context.Background(), nil, tools.ExecutionContext{WorkspaceRoot: root}); err == nil {
		t.Fatal("the error must pass through")
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("post_tool ran after an error")
	}
}

func TestToolEventHooksWrapExecuteOutputToolsAndKeepTheirShape(t *testing.T) {
	root := t.TempDir()
	tool := tools.Tool{
		Definition: tools.Definition{ID: "mcp:docs:search", Source: "mcp", Server: "docs", Name: "docs_search"},
		ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			return json.RawMessage(`[{"type":"input_text","text":"hit"}]`), nil
		},
	}
	settings := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("audit", "mcp:docs:*", `echo seen`)})
	wrapped := WithToolEventHooks(tool, settings, "")
	if wrapped.Execute != nil || wrapped.ExecuteOutput == nil {
		t.Fatal("a tool must keep exactly one executor")
	}
	output, err := wrapped.ExecuteOutput(context.Background(), nil, tools.ExecutionContext{CallID: "c", WorkspaceRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	var parts []struct{ Type, Text string }
	if json.Unmarshal(output, &parts) != nil || len(parts) != 2 || parts[0].Text != "hit" || parts[1].Type != "input_text" || !strings.Contains(parts[1].Text, "post-tool hooks for docs_search") || !strings.Contains(parts[1].Text, "seen") {
		t.Fatalf("output = %s", output)
	}

	image := tools.Tool{
		Definition: tool.Definition,
		ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			return json.RawMessage(`{"odd":true}`), nil
		},
	}
	odd, _ := WithToolEventHooks(image, settings, "").ExecuteOutput(context.Background(), nil, tools.ExecutionContext{WorkspaceRoot: root})
	if string(odd) != `{"odd":true}` {
		t.Errorf("an output that is not a part list must stay as it was, got %s", odd)
	}
}

func TestToolEventPayloadStaysWithinItsBudgetWhenJSONEscapesGrowIt(t *testing.T) {
	settings := eventSettings(nil, nil)
	settings.MaxPayloadBytes = 2048
	text := strings.Repeat("<a href=\"x\">&\n", 2000)
	payload := buildToolEventPayload(settings, "post_tool", tools.Definition{ID: "read", Name: "read"}, map[string]any{"q": "<"}, tools.ExecutionContext{}, text, nil)
	if len(payload) > 2048 {
		t.Fatalf("payload is %d bytes for a 2048-byte budget", len(payload))
	}
	var decoded toolEventPayload
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil || !decoded.ResultCut || decoded.Result == "" || !strings.HasPrefix(text, decoded.Result) {
		t.Fatalf("payload = %s, %v", payload, err)
	}
	escaped := strings.Repeat("<", 400)
	settings.MaxPayloadBytes = 1024
	payload = buildToolEventPayload(settings, "pre_tool", tools.Definition{ID: "read", Name: "read"}, map[string]any{"q": escaped}, tools.ExecutionContext{}, "", nil)
	if len(payload) > 1024 || !strings.Contains(payload, `"arguments_omitted":true`) {
		t.Fatalf("escaped arguments must be left out when they overflow, got %d bytes: %s", len(payload), payload)
	}
}

func TestOnlyToolEventsLeaveWriteAndEditUnwrapped(t *testing.T) {
	settings := eventSettings(nil, []sessionfs.ToolEventHook{eventHook("n", "grep", `echo never`)})
	plain, _ := recordingTool("write", "write", "native")
	wrapped := WithPostEditHooks(plain, settings, "")
	if reflect.ValueOf(wrapped.Execute).Pointer() != reflect.ValueOf(plain.Execute).Pointer() {
		t.Error("post_edit wrapped a tool though no post_edit check is configured")
	}
}

func TestToolEventPayloadStaysWithinItsBudget(t *testing.T) {
	settings := eventSettings(nil, nil)
	settings.MaxPayloadBytes = 1024
	definition := tools.Definition{ID: "read", Name: "read"}
	huge := strings.Repeat("é", 4000)
	payload := buildToolEventPayload(settings, "post_tool", definition, map[string]any{"text": huge}, tools.ExecutionContext{}, huge, nil)
	if len(payload) > 1024+256 {
		t.Fatalf("payload is %d bytes for a 1024-byte budget", len(payload))
	}
	var decoded toolEventPayload
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		t.Fatalf("payload is not valid JSON: %v", err)
	}
	if !decoded.ArgumentsOmitted || !decoded.ResultCut || decoded.Result == "" {
		t.Errorf("payload = %+v", decoded)
	}
}

func TestToolEventHooksPostToolResultMetaAndFormatAwareStatus(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","additionalProperties":true}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}

	readStdinJSON := func(t *testing.T, path string) (toolEventPayload, map[string]any) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var payload toolEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal payload %q: %v", raw, err)
		}
		var rawMap map[string]any
		if err := json.Unmarshal(raw, &rawMap); err != nil {
			t.Fatalf("unmarshal map %q: %v", raw, err)
		}
		return payload, rawMap
	}

	t.Run("ExecuteResult under v1 and v2", func(t *testing.T) {
		root := t.TempDir()
		postPath := filepath.Join(root, "post.json")
		settings := eventSettings(nil, []sessionfs.ToolEventHook{quietEventHook("audit", "*", `cat > `+postPath)})

		resTool := tools.Tool{
			Definition: tools.Definition{ID: "res_ok", Source: "native", Name: "res_ok"},
			Validator:  validator,
			ExecuteResult: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
				opts := tools.ResultOptions{
					ID:      execution.CallID,
					Status:  tools.StatusForbidden,
					Summary: "denied",
					Content: &tools.Content{Text: "body-text"},
				}
				return tools.Result{
					Error: "forbidden",
					Body:  "body-text",
					Meta: tools.ToolMeta{
						V:      1,
						OK:     false,
						Code:   "forbidden",
						Status: tools.StatusError,
					},
					V1: &opts,
				}, nil
			},
		}
		catV1, err := tools.NewCatalog([]tools.Tool{WithToolEventHooks(resTool, settings, "")})
		if err != nil {
			t.Fatal(err)
		}
		// An explicit v1-envelope case: pinned to v1 until P5 retires the v1 header status.
		catV1 = catV1.WithResultFormat(tools.ResultFormatV1)
		catV2 := catV1.WithResultFormat(tools.ResultFormatV2)

		// v1: status equals v1 header ("forbidden"), result_meta present.
		if _, _, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c1", "res_ok", `{}`), tools.ExecutionContext{WorkspaceRoot: root}); err != nil {
			t.Fatal(err)
		}
		pV1, _ := readStdinJSON(t, postPath)
		if pV1.Status != "forbidden" {
			t.Fatalf("v1 post_tool status = %q, want forbidden (v1 header)", pV1.Status)
		}
		if pV1.ResultMeta == nil || pV1.ResultMeta.V != 1 || pV1.ResultMeta.OK || pV1.ResultMeta.Code != "forbidden" || pV1.ResultMeta.Status != tools.StatusError {
			t.Fatalf("v1 result_meta = %+v", pV1.ResultMeta)
		}

		// v2: status comes from meta ("error"), result_meta present.
		if _, _, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c2", "res_ok", `{}`), tools.ExecutionContext{WorkspaceRoot: root}); err != nil {
			t.Fatal(err)
		}
		pV2, _ := readStdinJSON(t, postPath)
		if pV2.Status != "error" {
			t.Fatalf("v2 post_tool status = %q, want error (from meta)", pV2.Status)
		}
		if pV2.ResultMeta == nil || pV2.ResultMeta.V != 1 || pV2.ResultMeta.OK || pV2.ResultMeta.Code != "forbidden" || pV2.ResultMeta.Status != tools.StatusError {
			t.Fatalf("v2 result_meta = %+v", pV2.ResultMeta)
		}
	})

	t.Run("v2 exec nonzero exit D8 gate", func(t *testing.T) {
		root := t.TempDir()
		postPath := filepath.Join(root, "post.json")
		settings := eventSettings(nil, []sessionfs.ToolEventHook{quietEventHook("audit", "*", `cat > `+postPath)})

		exit1 := 1
		execFake := tools.Tool{
			Definition: tools.Definition{ID: "exec", Source: "native", Name: "exec"},
			Validator:  validator,
			ExecuteResult: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
				opts := tools.ResultOptions{
					ID:      execution.CallID,
					Status:  tools.StatusError,
					Summary: "exit 1",
					Content: &tools.Content{Text: "stderr line"},
				}
				return tools.Result{
					Head: []tools.Information{{Key: "exit", Value: 1}},
					Body: "stderr line",
					Meta: tools.ToolMeta{
						V:        1,
						OK:       false,
						Code:     "nonzero_exit",
						Status:   tools.StatusError,
						ExitCode: &exit1,
					},
					V1: &opts,
				}, nil
			},
		}
		catV2, err := tools.NewCatalog([]tools.Tool{WithToolEventHooks(execFake, settings, "")})
		if err != nil {
			t.Fatal(err)
		}
		catV2 = catV2.WithResultFormat(tools.ResultFormatV2)

		if _, _, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-exec", "exec", `{}`), tools.ExecutionContext{WorkspaceRoot: root}); err != nil {
			t.Fatal(err)
		}
		p, _ := readStdinJSON(t, postPath)
		if p.Status != "error" {
			t.Fatalf("status = %q, want error", p.Status)
		}
		if !strings.HasPrefix(p.Result, `{"exit":1}`+"\n") {
			t.Fatalf(`result = %q, want v2 {"exit":1} head`, p.Result)
		}
		if p.ResultMeta == nil || p.ResultMeta.OK || p.ResultMeta.Code != "nonzero_exit" || p.ResultMeta.ExitCode == nil || *p.ResultMeta.ExitCode != 1 {
			t.Fatalf("result_meta = %+v", p.ResultMeta)
		}
	})

	t.Run("ExecuteOutput with and without MetaSink writes", func(t *testing.T) {
		root := t.TempDir()
		postPath := filepath.Join(root, "post.json")
		settings := eventSettings(nil, []sessionfs.ToolEventHook{quietEventHook("audit", "*", `cat > `+postPath)})

		writingTool := tools.Tool{
			Definition: tools.Definition{ID: "mcp:s:write_meta", Source: "mcp", Name: "write_meta"},
			Validator:  validator,
			ExecuteOutput: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
				if execution.MetaSink != nil {
					*execution.MetaSink = tools.ToolMeta{
						V:      1,
						OK:     false,
						Code:   "mcp_error",
						Status: tools.StatusError,
					}
				}
				return json.RawMessage(`[{"type":"input_text","text":"oops"}]`), nil
			},
		}
		silentTool := tools.Tool{
			Definition: tools.Definition{ID: "mcp:s:silent", Source: "mcp", Name: "silent"},
			Validator:  validator,
			ExecuteOutput: func(_ context.Context, _ map[string]any, _ tools.ExecutionContext) (json.RawMessage, error) {
				return json.RawMessage(`[{"type":"input_text","text":"hit"}]`), nil
			},
		}

		catV1, err := tools.NewCatalog(WithToolEventHooksAll([]tools.Tool{writingTool, silentTool}, settings, ""))
		if err != nil {
			t.Fatal(err)
		}
		// An explicit v1-envelope case: pinned to v1 until P5 retires the v1 header status.
		catV1 = catV1.WithResultFormat(tools.ResultFormatV1)
		catV2 := catV1.WithResultFormat(tools.ResultFormatV2)

		// 1) Writing tool: reaches result_meta and copies to outer sink.
		outerMeta, err := func() (*tools.ToolMeta, error) {
			_, meta, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-w", "write_meta", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
			return meta, err
		}()
		if err != nil {
			t.Fatal(err)
		}
		if outerMeta == nil || outerMeta.OK || outerMeta.Code != "mcp_error" || outerMeta.Status != tools.StatusError {
			t.Fatalf("outerMeta = %+v, want mcp_error copy", outerMeta)
		}
		pWrite, _ := readStdinJSON(t, postPath)
		if pWrite.Status != "error" || pWrite.ResultMeta == nil || pWrite.ResultMeta.Code != "mcp_error" || pWrite.ResultMeta.OK {
			t.Fatalf("writing ExecuteOutput payload = %+v", pWrite)
		}

		// 2) Silent tool under v1 and v2: no result_meta, status absent, outer sink holds catalog default.
		for _, tc := range []struct {
			name string
			cat  *tools.Catalog
		}{
			{"v1", catV1},
			{"v2", catV2},
		} {
			_ = os.Remove(postPath)
			_, meta, err := tc.cat.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-s-"+tc.name, "silent", `{}`), tools.ExecutionContext{WorkspaceRoot: root})
			if err != nil {
				t.Fatalf("%s error = %v", tc.name, err)
			}
			if meta == nil || meta.V != 1 || !meta.OK || meta.Status != tools.StatusOK {
				t.Fatalf("%s outer meta = %+v, want catalog default OK", tc.name, meta)
			}
			_, rawMap := readStdinJSON(t, postPath)
			if _, has := rawMap["result_meta"]; has {
				t.Fatalf("%s unexpected result_meta in %v", tc.name, rawMap)
			}
			if _, has := rawMap["status"]; has {
				t.Fatalf("%s unexpected status in %v", tc.name, rawMap)
			}
		}
	})

	t.Run("legacy Execute with no meta", func(t *testing.T) {
		root := t.TempDir()
		postPath := filepath.Join(root, "post.json")
		settings := eventSettings(nil, []sessionfs.ToolEventHook{quietEventHook("audit", "*", `cat > `+postPath)})

		legacy := tools.Tool{
			Definition: tools.Definition{ID: "legacy_exec", Source: "native", Name: "legacy_exec"},
			Validator:  validator,
			Execute: func(_ context.Context, _ map[string]any, execution tools.ExecutionContext) (string, error) {
				return tools.RenderToolResult(tools.ResultOptions{
					ID:      execution.CallID,
					Status:  tools.StatusOK,
					Summary: "done",
				})
			},
		}
		catV1, err := tools.NewCatalog([]tools.Tool{WithToolEventHooks(legacy, settings, "")})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), makeCallJSON(t, "c-leg", "legacy_exec", `{}`), tools.ExecutionContext{WorkspaceRoot: root}); err != nil {
			t.Fatal(err)
		}
		p, rawMap := readStdinJSON(t, postPath)
		if p.Status != "ok" {
			t.Fatalf("legacy status = %q, want ok", p.Status)
		}
		if _, has := rawMap["result_meta"]; has {
			t.Fatalf("legacy unexpected result_meta in %v", rawMap)
		}
	})

	t.Run("MaxPayloadBytes 1024 keeps result_meta while cutting result", func(t *testing.T) {
		settings := eventSettings(nil, nil)
		settings.MaxPayloadBytes = 1024
		exit1 := 1
		meta := &tools.ToolMeta{
			V:        1,
			OK:       false,
			Code:     "nonzero_exit",
			Status:   tools.StatusError,
			ExitCode: &exit1,
		}
		huge := strings.Repeat("x<", 2000)
		payload := buildToolEventPayload(settings, hookEventPostTool, tools.Definition{ID: "exec", Name: "exec"}, map[string]any{"cmd": "false"}, tools.ExecutionContext{CallID: "c-b", ResultFormat: tools.ResultFormatV2}, huge, meta)
		if len(payload) > 1024 {
			t.Fatalf("payload len = %d > 1024", len(payload))
		}
		var decoded toolEventPayload
		if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !decoded.ResultCut || decoded.Result == "" {
			t.Fatalf("expected cut non-empty result: %+v", decoded)
		}
		if decoded.ResultMeta == nil || decoded.ResultMeta.Code != "nonzero_exit" || decoded.ResultMeta.ExitCode == nil || *decoded.ResultMeta.ExitCode != 1 || decoded.Status != "error" {
			t.Fatalf("result_meta not preserved: %+v", decoded)
		}
	})
}
