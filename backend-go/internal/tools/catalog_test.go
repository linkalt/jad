package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"testing"
)

func testTool(t *testing.T) Tool {
	t.Helper()
	schema := json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","minLength":1}},"required":["command"],"additionalProperties":false}`)
	validator, err := CompileSchema(schema)
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	return Tool{
		Definition: Definition{
			ID:          "native.echo",
			Source:      "native",
			Name:        "echo",
			Description: "Echo one string.",
			InputSchema: schema,
		},
		Validator:        validator,
		ExampleOperation: json.RawMessage(`{"command":"hello"}`),
		NormalizeArguments: func(args map[string]any) map[string]any {
			if command, ok := args["command"].(string); ok {
				args["command"] = strings.TrimSpace(command)
			}
			return args
		},
		Execute: func(_ context.Context, args map[string]any, execution ExecutionContext) (string, error) {
			if execution.CallID == "execution-error" {
				return "", errors.New("private error details")
			}
			return "echo:" + args["command"].(string), nil
		},
	}
}

func newTestCatalog(t *testing.T, tools ...Tool) *Catalog {
	t.Helper()
	catalog, err := NewCatalog(tools)
	if err != nil {
		t.Fatalf("NewCatalog() error = %v", err)
	}
	return catalog
}

// newV1TestCatalog binds the catalog to the v1 result format explicitly: the tests that use it
// assert the v1 envelope text and must not depend on the default format.
func newV1TestCatalog(t *testing.T, tools ...Tool) *Catalog {
	t.Helper()
	return newTestCatalog(t, tools...).WithResultFormat(ResultFormatV1)
}

func callJSON(t *testing.T, callID, name string, arguments any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(struct {
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments any    `json:"arguments"`
	}{Type: "function_call", CallID: callID, Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("Marshal(function call) error = %v", err)
	}
	return encoded
}

func decodeOutput(t *testing.T, raw json.RawMessage) (string, string) {
	t.Helper()
	var output struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatalf("Unmarshal(function call output) error = %v", err)
	}
	if output.Type != "function_call_output" {
		t.Fatalf("output type = %q, want function_call_output", output.Type)
	}
	return output.CallID, output.Output
}

func TestCatalogBuildsNonStrictResponsesFunctionDefinitions(t *testing.T) {
	catalog := newV1TestCatalog(t, testTool(t))
	definitions, err := catalog.ResponseTools()
	if err != nil {
		t.Fatalf("ResponseTools() error = %v", err)
	}
	if len(definitions) != 1 {
		t.Fatalf("ResponseTools() count = %d, want 1", len(definitions))
	}
	var got struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
		Strict      bool            `json:"strict"`
	}
	if err := json.Unmarshal(definitions[0], &got); err != nil {
		t.Fatalf("Unmarshal(response tool) error = %v", err)
	}
	if got.Type != "function" || got.Name != "echo" || got.Description != "Echo one string." || got.Strict {
		t.Fatalf("response tool metadata = %+v", got)
	}
	if string(got.Parameters) != string(testTool(t).Definition.InputSchema) {
		t.Fatalf("parameters = %s, want original schema %s", got.Parameters, testTool(t).Definition.InputSchema)
	}
}

func TestCatalogValidatesNormalizesAndExecutesWithoutCoercion(t *testing.T) {
	catalog := newV1TestCatalog(t, testTool(t))
	output, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "call-1", "echo", `{"command":"  hello  "}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall() error = %v", err)
	}
	callID, text := decodeOutput(t, output)
	if callID != "call-1" || !strings.Contains(text, "echo:hello") {
		t.Fatalf("function output = (%q, %q)", callID, text)
	}

	invalid, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "call-2", "echo", `{"command":5}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall(invalid) error = %v", err)
	}
	_, invalidText := decodeOutput(t, invalid)
	if !strings.Contains(invalidText, `"status":"invalid_input"`) {
		t.Fatalf("invalid output = %s", invalidText)
	}
	if strings.Contains(invalidText, `"command":"5"`) {
		t.Fatalf("schema validation coerced a number to a string: %s", invalidText)
	}

	extra, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "call-3", "echo", `{"command":"hello","extra":true}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall(extra property) error = %v", err)
	}
	_, extraText := decodeOutput(t, extra)
	if !strings.Contains(extraText, "Invalid arguments for echo: 1 issue") ||
		!strings.Contains(extraText, "issue_1: extra: unknown property; allowed: command") ||
		strings.Contains(extraText, "ajv_errors") {
		t.Fatalf("extra-property validation output = %s", extraText)
	}
}

func TestCatalogConvertsBadCallsAndExecutionFailuresToToolOutputs(t *testing.T) {
	catalog := newV1TestCatalog(t, testTool(t))
	cases := []struct {
		name     string
		call     json.RawMessage
		wantText string
	}{
		{name: "invalid JSON arguments", call: callJSON(t, "bad-json", "echo", `{"command":`), wantText: `"summary":"Invalid JSON arguments for echo: 1 issue"}` + "\n\n--- INFORMATION ---\nerror_type: schema\nerror_code: validation_failed\nissue_1: tool arguments must be valid JSON\nexample_operation:"},
		{name: "non-string arguments", call: callJSON(t, "bad-type", "echo", json.RawMessage(`{"command":"hello"}`)), wantText: `"summary":"Invalid arguments for echo: 1 issue"}` + "\n\n--- INFORMATION ---\nerror_type: schema\nerror_code: validation_failed\nissue_1: function call arguments must be a JSON string\nexample_operation:"},
		{name: "unknown tool", call: callJSON(t, "unknown", "missing", `{"command":"x"}`), wantText: "unknown_tool"},
		{name: "executor error", call: callJSON(t, "execution-error", "echo", `{"command":"x"}`), wantText: "tool_execution_failed"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			output, err := catalog.ExecuteFunctionCall(context.Background(), test.call, ExecutionContext{})
			if err != nil {
				t.Fatalf("ExecuteFunctionCall() error = %v", err)
			}
			_, text := decodeOutput(t, output)
			if !strings.Contains(text, test.wantText) {
				t.Fatalf("tool output = %s, want substring %q", text, test.wantText)
			}
			if strings.Contains(text, "private error details") {
				t.Fatalf("executor error leaked: %s", text)
			}
		})
	}
}

// A tool runs on a batch worker goroutine, where an unrecovered panic ends the
// whole process. It must come back as the same output a returned error gives.
func TestCatalogConvertsToolPanicsToToolOutputs(t *testing.T) {
	panicking := testTool(t)
	panicking.Execute = func(context.Context, map[string]any, ExecutionContext) (string, error) {
		panic("private panic details")
	}
	panickingOutput := testTool(t)
	panickingOutput.Definition.ID = "native.echo_output"
	panickingOutput.Definition.Name = "echo_output"
	panickingOutput.Execute = nil
	panickingOutput.ExecuteOutput = func(context.Context, map[string]any, ExecutionContext) (json.RawMessage, error) {
		var values map[string]int
		values["boom"] = 1
		return nil, nil
	}
	catalog := newV1TestCatalog(t, panicking, panickingOutput)
	for _, name := range []string{"echo", "echo_output"} {
		t.Run(name, func(t *testing.T) {
			output, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "call-panic", name, `{"command":"x"}`), ExecutionContext{})
			if err != nil {
				t.Fatalf("ExecuteFunctionCall() error = %v", err)
			}
			callID, text := decodeOutput(t, output)
			if callID != "call-panic" || !strings.Contains(text, "tool_execution_failed") {
				t.Fatalf("tool output = (%q, %s)", callID, text)
			}
			if strings.Contains(text, "private panic details") || strings.Contains(text, "nil map") {
				t.Fatalf("panic value leaked: %s", text)
			}
		})
	}
}

// The example the model sees after a rejected call must keep the key order the
// tool declared, not the alphabetical order a Go map would produce.
func TestSchemaErrorKeepsExampleKeyOrder(t *testing.T) {
	tool := testTool(t)
	tool.ExampleOperation = json.RawMessage(`{"path":"example.txt","content":"...","contentEncoding":"utf8"}`)
	rendered := SchemaError("call", "Invalid arguments for echo", []ArgumentIssue{literalArgumentIssue("command", "got 5; want string")}, tool.ExampleOperation)
	issueIdx := strings.Index(rendered, "issue_1: command: got 5; want string")
	exampleIdx := strings.Index(rendered, `example_operation: {"path":"example.txt","content":"...","contentEncoding":"utf8"}`)
	if issueIdx < 0 || exampleIdx < 0 || issueIdx > exampleIdx {
		t.Fatalf("expected issue_1 before ordered example_operation:\n%s", rendered)
	}
	if !strings.Contains(rendered, "Invalid arguments for echo: 1 issue") {
		t.Fatalf("expected singular issue count in summary:\n%s", rendered)
	}
	if without := SchemaError("call", "s", nil, nil); strings.Contains(without, "example_operation") {
		t.Fatalf("a missing example must be omitted:\n%s", without)
	}
}

func TestCatalogRejectsDuplicateNamesAndIdentifiesUserDecisionTools(t *testing.T) {
	first := testTool(t)
	second := testTool(t)
	second.Definition.ID = "native.other"
	if _, err := NewCatalog([]Tool{first, second}); err == nil {
		t.Fatal("NewCatalog() accepted duplicate names")
	}

	first.RequiresUserDecision = true
	catalog := newV1TestCatalog(t, first)
	if !catalog.IsUserDecisionCall(callJSON(t, "call-1", "echo", `{"command":"x"}`)) {
		t.Fatal("IsUserDecisionCall() = false, want true")
	}
}

func TestCatalogChangesStateTreatsOnlyReadOnlyToolsAsSafe(t *testing.T) {
	build := func(name string, readOnly bool) Tool {
		validator, err := CompileSchema([]byte(`{"type":"object"}`))
		if err != nil {
			t.Fatal(err)
		}
		return Tool{
			Definition: Definition{ID: "test:" + name, Source: "native", Name: name, InputSchema: json.RawMessage(`{"type":"object"}`)},
			Validator:  validator,
			ReadOnly:   readOnly,
			Execute: func(context.Context, map[string]any, ExecutionContext) (string, error) {
				return "", nil
			},
		}
	}
	catalog, err := NewCatalog([]Tool{build("lookup", true), build("mutate", false)})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		call string
		want bool
	}{
		{`{"name":"lookup"}`, false},
		{`{"name":"mutate"}`, true},
		{`{"name":"no_such_tool"}`, false},
		{`{}`, false},
		{`not json`, false},
	} {
		if got := catalog.ChangesState(json.RawMessage(tc.call)); got != tc.want {
			t.Errorf("ChangesState(%s) = %v, want %v", tc.call, got, tc.want)
		}
	}
	var none *Catalog
	if none.ChangesState(json.RawMessage(`{"name":"mutate"}`)) {
		t.Error("a nil catalog reports a state change")
	}
}

// A ReadOnly tool can still decide per call that a call changes files: the subagent
// tool does, for an agent that may write. That call must order like a write.
func TestCatalogChangesStateFollowsAPerCallHookOfAReadOnlyTool(t *testing.T) {
	validator, err := CompileSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	hooked := Tool{
		Definition: Definition{ID: "test:hooked", Source: "native", Name: "hooked", InputSchema: json.RawMessage(`{"type":"object"}`)},
		Validator:  validator,
		ReadOnly:   true,
		MayChangeFiles: func(arguments map[string]any) bool {
			mode, _ := arguments["mode"].(string)
			return mode == "write"
		},
		Execute: func(context.Context, map[string]any, ExecutionContext) (string, error) { return "", nil },
	}
	plain := hooked
	plain.Definition.ID, plain.Definition.Name, plain.MayChangeFiles = "test:plain", "plain", nil
	catalog, err := NewCatalog([]Tool{hooked, plain})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		call            string
		changes, hooked bool
	}{
		{`{"name":"hooked","arguments":"{\"mode\":\"write\"}"}`, true, true},
		{`{"name":"hooked","arguments":"{\"mode\":\"read\"}"}`, false, false},
		{`{"name":"hooked","arguments":"{}"}`, false, false},
		{`{"name":"hooked","arguments":"not json"}`, false, false},
		{`{"name":"hooked"}`, false, false},
		{`{"name":"plain","arguments":"{\"mode\":\"write\"}"}`, false, false},
		{`{"name":"missing","arguments":"{\"mode\":\"write\"}"}`, false, false},
	} {
		if got := catalog.ChangesState(json.RawMessage(tc.call)); got != tc.changes {
			t.Errorf("ChangesState(%s) = %v, want %v", tc.call, got, tc.changes)
		}
		if got := catalog.CallMayChangeFiles(json.RawMessage(tc.call)); got != tc.hooked {
			t.Errorf("CallMayChangeFiles(%s) = %v, want %v", tc.call, got, tc.hooked)
		}
	}
	var none *Catalog
	if none.CallMayChangeFiles(json.RawMessage(`{"name":"hooked"}`)) {
		t.Error("a nil catalog reported a change")
	}
}

// captureToolLog points the package logger at a buffer for one test.
func captureToolLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logged
}

// The model only ever reads the canned result, so the cause of a failed call has
// to reach the server log; before this line a recovered panic left no trace.
func TestCatalogLogsTheRecoveredFailure(t *testing.T) {
	logged := captureToolLog(t)
	panickingOutput := testTool(t)
	panickingOutput.Definition.ID = "native.echo_output"
	panickingOutput.Definition.Name = "echo_output"
	panickingOutput.Execute = nil
	panickingOutput.ExecuteOutput = func(context.Context, map[string]any, ExecutionContext) (json.RawMessage, error) {
		var values map[string]int
		values["boom"] = 1
		return nil, nil
	}
	catalog := newV1TestCatalog(t, testTool(t), panickingOutput)
	for _, tc := range []struct{ name, callID, want string }{
		{name: "echo", callID: "execution-error", want: "private error details"},
		{name: "echo_output", callID: "call-panic", want: "nil map"},
	} {
		logged.Reset()
		output, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, tc.callID, tc.name, `{"command":"x"}`), ExecutionContext{})
		if err != nil {
			t.Fatalf("%s: ExecuteFunctionCall() error = %v", tc.name, err)
		}
		if _, text := decodeOutput(t, output); strings.Contains(text, tc.want) {
			t.Fatalf("%s: the cause leaked to the model: %s", tc.name, text)
		}
		line := logged.String()
		if !strings.Contains(line, tc.want) || !strings.Contains(line, "tool="+tc.name) || !strings.Contains(line, "call_id="+tc.callID) {
			t.Fatalf("%s: the server log does not record the failure:\n%s", tc.name, line)
		}
	}
}

// D-1 asked for this case: a tool whose normalizer panics must come back as a
// function_call_output, not crash the caller that has no recover of its own.
func TestCatalogContainsAPanickingNormalizer(t *testing.T) {
	logged := captureToolLog(t)
	panicking := testTool(t)
	panicking.NormalizeArguments = func(map[string]any) map[string]any { panic("normalizer panic details") }
	catalog := newV1TestCatalog(t, panicking)
	output, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "call-normalize", "echo", `{"command":"x"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall() error = %v", err)
	}
	callID, text := decodeOutput(t, output)
	if callID != "call-normalize" || !strings.Contains(text, "tool_execution_failed") {
		t.Fatalf("tool output = (%q, %s)", callID, text)
	}
	if strings.Contains(text, "normalizer panic details") {
		t.Fatalf("panic value leaked: %s", text)
	}
	if line := logged.String(); !strings.Contains(line, "normalizer panic details") || !strings.Contains(line, "tool=echo") {
		t.Fatalf("the server log does not record the panic:\n%s", line)
	}
}

func TestCatalogWithDescriptionReplacesOnlyThatToolsDescription(t *testing.T) {
	first := lazyTool(t, "native.first", "native", "first")
	second := lazyTool(t, "native.second", "native", "second")
	catalog, err := NewCatalog([]Tool{first, second})
	if err != nil {
		t.Fatal(err)
	}
	described, err := catalog.WithDescription("native.second", "new text")
	if err != nil {
		t.Fatal(err)
	}
	if described == catalog {
		t.Fatal("a changed catalog must be a new one")
	}
	got := map[string]string{}
	for _, definition := range described.Definitions() {
		got[definition.Name] = definition.Description
	}
	if got["second"] != "new text" || got["first"] != first.Definition.Description {
		t.Fatalf("descriptions = %v", got)
	}
	// The receiver keeps its own, and the order is the same.
	for _, definition := range catalog.Definitions() {
		if definition.Name == "second" && definition.Description != second.Definition.Description {
			t.Fatal("WithDescription changed the receiver")
		}
	}
	if defs := described.Definitions(); defs[0].Name != "first" || defs[1].Name != "second" {
		t.Fatalf("order changed: %v", defs)
	}
	if same, err := catalog.WithDescription("native.absent", "x"); err != nil || same != catalog {
		t.Fatalf("a catalog without the tool is returned as it is: %v", err)
	}
	var none *Catalog
	if same, err := none.WithDescription("x", "y"); err != nil || same != nil {
		t.Fatalf("a nil catalog stays nil: %v", err)
	}
}

func TestCatalogPermissiveSchemaNonObjectFallbackAndDedupedSummaryCount(t *testing.T) {
	permissiveSchema := json.RawMessage(`{}`)
	permissiveValidator, err := CompileSchema(permissiveSchema)
	if err != nil {
		t.Fatalf("CompileSchema(permissive) error = %v", err)
	}
	permissive := Tool{
		Definition: Definition{
			ID:          "native.permissive",
			Source:      "native",
			Name:        "permissive",
			Description: "Permissive schema tool.",
			InputSchema: permissiveSchema,
		},
		Validator:        permissiveValidator,
		ExampleOperation: json.RawMessage(`{"ok":true}`),
		Execute:          func(context.Context, map[string]any, ExecutionContext) (string, error) { return "ok", nil },
	}

	dedupeSchema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"code": {
				"allOf": [
					{"type": "string", "minLength": 5},
					{"type": "string", "pattern": "^[a-z]+$"}
				]
			}
		},
		"required": ["code"]
	}`)
	dedupeValidator, err := CompileSchema(dedupeSchema)
	if err != nil {
		t.Fatalf("CompileSchema(dedupe) error = %v", err)
	}
	dedupe := Tool{
		Definition: Definition{
			ID:          "native.dedupe",
			Source:      "native",
			Name:        "dedupe",
			Description: "Dedupe test tool.",
			InputSchema: dedupeSchema,
		},
		Validator: dedupeValidator,
		Execute:   func(context.Context, map[string]any, ExecutionContext) (string, error) { return "ok", nil },
	}

	catalog := newV1TestCatalog(t, permissive, dedupe)

	// Non-object JSON with a schema that permits non-objects reaches the !isObject fallback.
	nonObjOut, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "non-obj", "permissive", `[1,2]`), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall(non-obj) error = %v", err)
	}
	_, nonObjText := decodeOutput(t, nonObjOut)
	if !strings.Contains(nonObjText, "Invalid arguments for permissive: 1 issue") ||
		!strings.Contains(nonObjText, "issue_1: arguments must be a JSON object") ||
		strings.Contains(nonObjText, "ajv_errors") {
		t.Fatalf("non-object fallback output:\n%s", nonObjText)
	}
	if strings.Index(nonObjText, "issue_1:") > strings.Index(nonObjText, `example_operation: {"ok":true}`) {
		t.Fatalf("example_operation must appear after issue_1:\n%s", nonObjText)
	}

	// Overlapping allOf errors on the same path dedupe to 1 issue in the summary.
	dedupeOut, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "dedupe-1", "dedupe", `{"code":"1"}`), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall(dedupe) error = %v", err)
	}
	_, dedupeText := decodeOutput(t, dedupeOut)
	if !strings.Contains(dedupeText, "Invalid arguments for dedupe: 1 issue") ||
		!strings.Contains(dedupeText, "issue_1: code:") ||
		strings.Contains(dedupeText, "issue_2:") ||
		strings.Contains(dedupeText, "ajv_errors") {
		t.Fatalf("dedupe summary output:\n%s", dedupeText)
	}
}

// ignoredKeysTool reports extra as ignored whenever it is sent. mode picks the result: ok, fail,
// or own (a head that already names ignored, as a tool that stores its result reports it itself).
func ignoredKeysTool(t *testing.T, seen *ExecutionContext) Tool {
	t.Helper()
	schema := json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string"},"extra":{"type":"string"}},"additionalProperties":false}`)
	validator, err := CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	return Tool{
		Definition: Definition{ID: "native.ignore", Source: "native", Name: "ignore", Description: "Ignore.", InputSchema: schema},
		Validator:  validator,
		IgnoredArguments: func(arguments map[string]any) []string {
			if _, has := arguments["extra"]; has {
				return []string{"extra"}
			}
			return nil
		},
		ExecuteResult: func(_ context.Context, arguments map[string]any, execution ExecutionContext) (Result, error) {
			*seen = execution
			switch arguments["mode"] {
			case "fail":
				return Fail("bad_mode", "mode is bad"), nil
			case "own":
				return Result{Head: []Information{{Key: "ignored", Value: []string{"extra"}}}, Body: "done", Meta: ToolMeta{OK: true, Status: StatusOK}}, nil
			}
			return Result{Body: "done", Meta: ToolMeta{OK: true, Status: StatusOK}}, nil
		},
	}
}

func TestCatalogReportsIgnoredArgumentsUnderV2Only(t *testing.T) {
	var seen ExecutionContext
	v1 := newV1TestCatalog(t, ignoredKeysTool(t, &seen))
	v2 := v1.WithResultFormat(ResultFormatV2)
	run := func(catalog *Catalog, arguments string) string {
		t.Helper()
		raw, err := catalog.ExecuteFunctionCall(context.Background(), callJSON(t, "c1", "ignore", arguments), ExecutionContext{})
		if err != nil {
			t.Fatal(err)
		}
		_, output := decodeOutput(t, raw)
		return output
	}
	if out := run(v2, `{"mode":"ok","extra":"x"}`); out != "{\"ignored\":[\"extra\"]}\ndone" {
		t.Fatalf("v2 with an ignored key = %q", out)
	}
	if strings.Join(seen.IgnoredKeys, ",") != "extra" || seen.ForNested().IgnoredKeys != nil {
		t.Fatalf("execution IgnoredKeys = %v, nested %v", seen.IgnoredKeys, seen.ForNested().IgnoredKeys)
	}
	if out := run(v2, `{"mode":"ok"}`); out != "{}\ndone" {
		t.Fatalf("v2 without an ignored key = %q", out)
	}
	if out := run(v2, `{"mode":"own","extra":"x"}`); out != "{\"ignored\":[\"extra\"]}\ndone" {
		t.Fatalf("v2 with ignored already in the head = %q", out)
	}
	if out := run(v2, `{"mode":"fail","extra":"x"}`); strings.Contains(out, "ignored") || !strings.Contains(out, "bad_mode") {
		t.Fatalf("v2 error with an ignored key = %q", out)
	}
	token := regexp.MustCompile(`r_[A-Za-z0-9_-]+`)
	plain, ignored := run(v1, `{"mode":"ok"}`), run(v1, `{"mode":"ok","extra":"x"}`)
	if token.ReplaceAllString(plain, "r_") != token.ReplaceAllString(ignored, "r_") || strings.Contains(ignored, "ignored") {
		t.Fatalf("v1 with an ignored key = %q, without %q", ignored, plain)
	}
}
