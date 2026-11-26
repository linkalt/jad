package session

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/transcript"
)

func TestMissingToolOutputIsV2(t *testing.T) {
	const (
		callID  = "call-missing-1"
		code    = "tool_result_missing"
		summary = "Summary prose that must not leak into v2."
	)
	got, meta, err := missingToolOutput(callID, code, summary)
	if err != nil {
		t.Fatalf("missingToolOutput() error = %v", err)
	}
	var env struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Output string `json:"output"`
	}
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if env.Type != "function_call_output" || env.CallID != callID {
		t.Fatalf("missingToolOutput(): unexpected envelope = %+v", env)
	}
	wantOut := `{"error":"tool_result_missing"}` + "\n"
	if env.Output != wantOut {
		t.Fatalf("missingToolOutput() output = %q, want %q", env.Output, wantOut)
	}
	if strings.Contains(env.Output, "Summary prose") {
		t.Fatalf("missingToolOutput() leaked summary prose: %q", env.Output)
	}
	if meta == nil || meta.OK || meta.Code != code || meta.Status != tools.StatusError || meta.Summary != summary {
		t.Fatalf("missingToolOutput() meta = %+v", meta)
	}
}

func TestExecuteToolRoundPlaceholderFormats(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","additionalProperties":false}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	baseCatalog, err := tools.NewCatalog([]tools.Tool{
		{
			Definition: tools.Definition{ID: "native.lookup", Source: "native", Name: "lookup", InputSchema: schema},
			Validator:  validator,
			ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
				return tools.Result{Body: "ok", Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
			},
		},
		{
			Definition:           tools.Definition{ID: "extension.request_draft", Source: "extension", Name: "request_draft", InputSchema: schema},
			Validator:            validator,
			RequiresUserDecision: true,
			ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
				return tools.Result{Body: `{"decision":"accept"}`, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	calls := []json.RawMessage{
		json.RawMessage(`{"type":"function_call","call_id":"call-dup","name":"lookup","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call","call_id":"call-dup","name":"lookup","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call","call_id":"call-decision","name":"request_draft","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call","call_id":"call-after","name":"lookup","arguments":"{}"}`),
	}

	decodeOut := func(t *testing.T, raw json.RawMessage) string {
		t.Helper()
		var item struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatalf("Unmarshal(item) error = %v", err)
		}
		return item.Output
	}

	round, err := executeToolRound(context.Background(), baseCatalog, calls, tools.ExecutionContext{}, 4, "", nil, nil)
	if err != nil {
		t.Fatalf("executeToolRound() error = %v", err)
	}
	if len(round.Completed) != 4 {
		t.Fatalf("completed len = %d, want 4", len(round.Completed))
	}
	// Index 0 and 3: deferred behind the user decision; index 1: duplicate_call_id.
	if got := decodeOut(t, round.Completed[0]); got != `{"error":"user_decision_required"}`+"\n" {
		t.Fatalf("completed[0] output = %q", got)
	}
	if got := decodeOut(t, round.Completed[1]); got != `{"error":"duplicate_call_id"}`+"\n" {
		t.Fatalf("completed[1] output = %q", got)
	}
	if got := decodeOut(t, round.Completed[3]); got != `{"error":"user_decision_required"}`+"\n" {
		t.Fatalf("completed[3] output = %q", got)
	}
	wantDup, _, _ := missingToolOutput("call-dup", "duplicate_call_id", "This call was not executed because its call_id repeats an earlier call in the same response; only the first call with an id runs.")
	if !bytes.Equal(round.Completed[1], wantDup) {
		t.Fatalf("duplicate placeholder =\n%s\nwant:\n%s", round.Completed[1], wantDup)
	}
}

func TestAppendToolOutputsV2PlaceholderAndPassthrough(t *testing.T) {
	store, _, _ := newTestStore(t, transcript.ResponseMetadataMode(""))
	calls := []json.RawMessage{
		json.RawMessage(`{"type":"function_call","call_id":"call-ok","name":"lookup","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call","call_id":"call-missing","name":"lookup","arguments":"{}"}`),
	}
	completed := []json.RawMessage{
		json.RawMessage(`{"type":"function_call_output","call_id":"call-ok","output":"{\"custom\":true}\npayload"}`),
	}
	persisted, _, err := appendToolOutputs(store, calls, completed, nil, nil, "tool_execution_failed", "Execution stopped early.")
	if err != nil {
		t.Fatalf("appendToolOutputs() error = %v", err)
	}
	if len(persisted) != 2 {
		t.Fatalf("persisted len = %d, want 2", len(persisted))
	}
	if !bytes.Equal(persisted[0], completed[0]) {
		t.Fatalf("completed output modified:\ngot:  %s\nwant: %s", persisted[0], completed[0])
	}
	var missingEnv struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Output string `json:"output"`
	}
	if err := json.Unmarshal(persisted[1], &missingEnv); err != nil {
		t.Fatalf("Unmarshal(missing) error = %v", err)
	}
	if missingEnv.CallID != "call-missing" || missingEnv.Output != `{"error":"tool_execution_failed"}`+"\n" {
		t.Fatalf("missing placeholder = %+v", missingEnv)
	}

	items, err := store.NewInputHistory().Read()
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if len(items) != 2 || !bytes.Equal(items[0], completed[0]) || !bytes.Equal(items[1], persisted[1]) {
		t.Fatalf("stored items mismatch: len=%d", len(items))
	}
}
