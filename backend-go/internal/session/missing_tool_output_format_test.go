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

func TestMissingToolOutputFormat(t *testing.T) {
	const (
		callID  = "call-missing-1"
		code    = "tool_result_missing"
		summary = "Summary prose that must not leak into v2."
	)

	wantLegacy, err := tools.MarshalJSON(struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Output string `json:"output"`
	}{
		Type:   "function_call_output",
		CallID: callID,
		Output: tools.ExecutionError(callID, tools.StatusError, code, summary),
	})
	if err != nil {
		t.Fatalf("tools.MarshalJSON(legacy) error = %v", err)
	}

	got, _, err := missingToolOutput(tools.ResultFormatV1, callID, code, summary)
	if err != nil {
		t.Fatalf("missingToolOutput(v1) error = %v", err)
	}
	if !bytes.Equal(got, wantLegacy) {
		t.Fatalf("missingToolOutput(v1) =\n%s\nwant:\n%s", got, wantLegacy)
	}

	// The empty format follows tools.DefaultResultFormat, which is v2.
	for _, format := range []tools.ResultFormat{"", tools.ResultFormatV2} {
		gotV2, _, err := missingToolOutput(format, callID, code, summary)
		if err != nil {
			t.Fatalf("missingToolOutput(%q) error = %v", format, err)
		}
		var env struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		}
		if err := json.Unmarshal(gotV2, &env); err != nil {
			t.Fatalf("Unmarshal(%q) error = %v", format, err)
		}
		if env.Type != "function_call_output" || env.CallID != callID {
			t.Fatalf("missingToolOutput(%q): unexpected envelope = %+v", format, env)
		}
		wantOut := `{"error":"tool_result_missing"}` + "\n"
		if env.Output != wantOut {
			t.Fatalf("missingToolOutput(%q) output = %q, want %q", format, env.Output, wantOut)
		}
		if strings.Contains(env.Output, "Summary prose") {
			t.Fatalf("missingToolOutput(%q) leaked summary prose: %q", format, env.Output)
		}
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
			Definition:           tools.Definition{ID: "native.request_draft", Source: "native", Name: "request_draft", InputSchema: schema},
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

	for _, tc := range []struct {
		name    string
		catalog *tools.Catalog
		format  tools.ResultFormat
	}{
		{name: "default unbound catalog uses v2 placeholders", catalog: baseCatalog, format: tools.ResultFormatV2},
		{name: "catalog bound to v1 gives v1 placeholders", catalog: baseCatalog.WithResultFormat(tools.ResultFormatV1), format: tools.ResultFormatV1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			round, err := executeToolRound(context.Background(), tc.catalog, calls, tools.ExecutionContext{}, 4, "", nil, nil)
			if err != nil {
				t.Fatalf("executeToolRound() error = %v", err)
			}
			if len(round.Completed) != 4 {
				t.Fatalf("completed len = %d, want 4", len(round.Completed))
			}
			// Index 0: deferred behind user decision; Index 1: duplicate_call_id; Index 3: deferred behind user decision.
			wantDup, _, _ := missingToolOutput(tc.format, "call-dup", "duplicate_call_id", "This call was not executed because its call_id repeats an earlier call in the same response; only the first call with an id runs.")
			if !bytes.Equal(round.Completed[1], wantDup) {
				t.Fatalf("%s duplicate placeholder =\n%s\nwant:\n%s", tc.format, round.Completed[1], wantDup)
			}
			wantDef, _, _ := missingToolOutput(tc.format, "call-after", "user_decision_required", "This call was not executed because a user-decision tool in the same response must be resolved first; re-plan after its result.")
			if !bytes.Equal(round.Completed[3], wantDef) {
				t.Fatalf("%s decision placeholder =\n%s\nwant:\n%s", tc.format, round.Completed[3], wantDef)
			}
		})
	}

	t.Run("catalog bound to v2 gives v2 placeholders", func(t *testing.T) {
		catV2 := baseCatalog.WithResultFormat(tools.ResultFormatV2)
		round, err := executeToolRound(context.Background(), catV2, calls, tools.ExecutionContext{}, 4, "", nil, nil)
		if err != nil {
			t.Fatalf("executeToolRound() error = %v", err)
		}
		if len(round.Completed) != 4 {
			t.Fatalf("completed len = %d, want 4", len(round.Completed))
		}
		if got := decodeOut(t, round.Completed[0]); got != `{"error":"user_decision_required"}`+"\n" {
			t.Fatalf("completed[0] output = %q", got)
		}
		if got := decodeOut(t, round.Completed[1]); got != `{"error":"duplicate_call_id"}`+"\n" {
			t.Fatalf("completed[1] output = %q", got)
		}
		if got := decodeOut(t, round.Completed[3]); got != `{"error":"user_decision_required"}`+"\n" {
			t.Fatalf("completed[3] output = %q", got)
		}
	})

	t.Run("execution ResultFormat overrides unbound catalog", func(t *testing.T) {
		round, err := executeToolRound(context.Background(), baseCatalog, calls, tools.ExecutionContext{ResultFormat: tools.ResultFormatV2}, 4, "", nil, nil)
		if err != nil {
			t.Fatalf("executeToolRound() error = %v", err)
		}
		if got := decodeOut(t, round.Completed[1]); got != `{"error":"duplicate_call_id"}`+"\n" {
			t.Fatalf("completed[1] output = %q", got)
		}
		if got := decodeOut(t, round.Completed[3]); got != `{"error":"user_decision_required"}`+"\n" {
			t.Fatalf("completed[3] output = %q", got)
		}
	})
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
	persisted, _, err := appendToolOutputs(store, tools.ResultFormatV2, calls, completed, nil, nil, "tool_execution_failed", "Execution stopped early.")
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
