package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/transcript"
)

type roundInfoStreamer struct {
	rounds []func(ctx context.Context) ([]responses.Event, error)
	calls  int
}

func (s *roundInfoStreamer) Stream(ctx context.Context, _ json.RawMessage, handle responses.EventHandler) error {
	index := s.calls
	s.calls++
	if index >= len(s.rounds) {
		return errors.New("unexpected round")
	}
	events, err := s.rounds[index](ctx)
	if err != nil {
		return err
	}
	for _, event := range events {
		if err := handle(event); err != nil {
			return err
		}
	}
	return nil
}

type observedToolCall struct {
	execution        tools.ExecutionContext
	hasCostMeter     bool
	routesBeforeCall int
	routesAfterCall  int
	routes           []tools.RouteDefinition
}

func TestRunnerPopulatesRoundInfoAndIsolatesRounds(t *testing.T) {
	store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)

	validator, err := tools.CompileSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	hiddenListedCalls := 0
	var observations []observedToolCall

	probeTool := tools.Tool{
		Definition: tools.Definition{
			ID:          "probe",
			Source:      "native",
			Name:        "probe",
			Description: "probe execution context",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		Validator: validator,
		ExecuteResult: func(ctx context.Context, _ map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			mu.Lock()
			before := hiddenListedCalls
			mu.Unlock()
			routes := execution.Round.Routes()
			mu.Lock()
			after := hiddenListedCalls
			observations = append(observations, observedToolCall{
				execution:        execution,
				hasCostMeter:     CostMeterFrom(ctx) != nil,
				routesBeforeCall: before,
				routesAfterCall:  after,
				routes:           routes,
			})
			mu.Unlock()
			return okResult("ok"), nil
		},
	}
	lazyTool := tools.Tool{
		Definition: tools.Definition{
			ID:          "lazy_tool",
			Source:      "mcp",
			Server:      "srv",
			Name:        "lazy_tool",
			Description: "lazy",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		Validator: validator,
		Lazy:      true,
		Listed:    func() bool { return false },
		ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return okResult("lazy"), nil
		},
	}
	hiddenTool := tools.Tool{
		Definition: tools.Definition{
			ID:          "hidden_tool",
			Source:      "native",
			Name:        "hidden_tool",
			Description: "hidden",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		Validator: validator,
		Listed: func() bool {
			mu.Lock()
			hiddenListedCalls++
			mu.Unlock()
			return false
		},
		ExecuteResult: func(context.Context, map[string]any, tools.ExecutionContext) (tools.Result, error) {
			return okResult("hidden"), nil
		},
	}

	catalog, err := tools.NewCatalog([]tools.Tool{probeTool, lazyTool, hiddenTool})
	if err != nil {
		t.Fatal(err)
	}
	wantResponseTools, err := catalog.ResponseTools()
	if err != nil {
		t.Fatal(err)
	}

	primaryHosted := []json.RawMessage{json.RawMessage(`{"type":"web_search"}`)}
	fallbackHosted := []json.RawMessage{json.RawMessage(`{"type":"code_interpreter"}`)}
	fallbackModel := tools.ModelInfo{
		Alias:    "fb/one@high",
		File:     "/models/fb.json",
		BaseFile: "/models/base.json",
		Effort:   "high",
		Resolved: sessionfs.Model{
			Name:        "fallback-model",
			HostedTools: fallbackHosted,
		},
	}

	var holder0, holder1 *AnsweringModel
	streamer := &roundInfoStreamer{
		rounds: []func(context.Context) ([]responses.Event, error){
			func(ctx context.Context) ([]responses.Event, error) {
				holder0 = AnsweringModelFrom(ctx)
				if holder0 == nil || holder0.Fallback() != nil {
					t.Fatalf("round 0 initial holder = %+v", holder0)
				}
				holder0.Record(&fallbackModel)
				call := json.RawMessage(`{"type":"function_call","call_id":"call-0","name":"probe","arguments":"{}"}`)
				return goldenResponseEvents("resp-0", call), nil
			},
			func(ctx context.Context) ([]responses.Event, error) {
				holder1 = AnsweringModelFrom(ctx)
				if holder1 == nil || holder1 == holder0 {
					t.Fatalf("round 1 did not get a fresh holder: holder0=%p holder1=%p", holder0, holder1)
				}
				if holder1.Fallback() != nil {
					t.Fatalf("round 1 holder already populated: %+v", holder1.Fallback())
				}
				holder1.Record(nil)
				call := json.RawMessage(`{"type":"function_call","call_id":"call-1","name":"probe","arguments":"{}"}`)
				return goldenResponseEvents("resp-1", call), nil
			},
			func(ctx context.Context) ([]responses.Event, error) {
				return finalAnswerRound("done", 5), nil
			},
		},
	}

	runner, err := NewRunner(store, streamer, ModelSettings{
		Model:       "primary-model",
		HostedTools: primaryHosted,
		PromptRole:  "system",
		PromptText:  "system prompt text",
	})
	if err != nil {
		t.Fatal(err)
	}

	runInfo := &tools.RunInfo{SessionName: "s1", ProfileKey: "dev/coder"}
	options := RunOptions{
		ToolCatalog:   catalog,
		MaxToolRounds: 4,
		ToolExecution: tools.ExecutionContext{
			WorkspaceRoot: "/work",
			Run:           runInfo,
		},
	}
	if _, err := runner.Run(context.Background(), json.RawMessage(`"go"`), options); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if options.ToolExecution.Round != nil {
		t.Fatalf("caller RunOptions.ToolExecution.Round mutated: %+v", options.ToolExecution.Round)
	}
	if len(observations) != 2 {
		t.Fatalf("observations = %d, want 2", len(observations))
	}

	// Round 0: answered by fallback.
	o0 := observations[0]
	if !o0.hasCostMeter {
		t.Fatal("round 0 tool ctx missing CostMeter")
	}
	if o0.execution.Run != runInfo {
		t.Fatalf("round 0 Run = %p, want %p", o0.execution.Run, runInfo)
	}
	if o0.execution.Round == nil {
		t.Fatal("round 0 Round is nil")
	}
	if !reflect.DeepEqual(o0.execution.Round.Answer, &fallbackModel) {
		t.Fatalf("round 0 Answer = %+v, want %+v", o0.execution.Round.Answer, &fallbackModel)
	}
	if o0.execution.Round.PromptText != "system prompt text" {
		t.Fatalf("round 0 PromptText = %q", o0.execution.Round.PromptText)
	}
	if !reflect.DeepEqual(o0.execution.Round.Tools, wantResponseTools) {
		t.Fatalf("round 0 Tools = %v, want %v", o0.execution.Round.Tools, wantResponseTools)
	}
	if len(o0.execution.Round.HostedTools) != 1 || !bytes.Equal(o0.execution.Round.HostedTools[0], fallbackHosted[0]) {
		t.Fatalf("round 0 HostedTools = %s, want %s", o0.execution.Round.HostedTools, fallbackHosted)
	}
	// ToolRoutes must be lazy until Routes() is called.
	if o0.routesAfterCall != o0.routesBeforeCall+1 {
		t.Fatalf("ToolRoutes was not lazy: hiddenListed before=%d after=%d", o0.routesBeforeCall, o0.routesAfterCall)
	}
	if len(o0.routes) != 2 || o0.routes[0].Name != "probe" || o0.routes[0].Lazy || o0.routes[1].Name != "lazy_tool" || !o0.routes[1].Lazy {
		t.Fatalf("round 0 Routes = %+v", o0.routes)
	}

	// Round 1: answered by primary, isolated from Round 0.
	o1 := observations[1]
	if o1.execution.Run != runInfo {
		t.Fatalf("round 1 Run = %p, want %p", o1.execution.Run, runInfo)
	}
	if o1.execution.Round == nil || o1.execution.Round.Answer != nil {
		t.Fatalf("round 1 Answer = %+v, want nil (primary)", o1.execution.Round)
	}
	if len(o1.execution.Round.HostedTools) != 1 || !bytes.Equal(o1.execution.Round.HostedTools[0], primaryHosted[0]) {
		t.Fatalf("round 1 HostedTools = %s, want %s", o1.execution.Round.HostedTools, primaryHosted)
	}
}

func TestRunnerOverflowRetryReusesAnsweringModelHolder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		retryModel *tools.ModelInfo
	}{
		{name: "primary clears prior attempt", retryModel: nil},
		{name: "fallback replaces prior attempt", retryModel: &tools.ModelInfo{Alias: "fb/retry", File: "/models/retry.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, journal, _ := newAutomaticCompactionStore(t, "")
			appendOlderCompactionTurn(t, store, journal)

			validator, err := tools.CompileSchema([]byte(`{"type":"object"}`))
			if err != nil {
				t.Fatal(err)
			}
			var gotAnswer *tools.ModelInfo
			probe := tools.Tool{
				Definition: tools.Definition{
					ID:          "probe",
					Source:      "native",
					Name:        "probe",
					Description: "probe",
					InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
				},
				Validator: validator,
				ExecuteResult: func(_ context.Context, _ map[string]any, exec tools.ExecutionContext) (tools.Result, error) {
					gotAnswer = exec.Round.Answer
					return okResult("ok"), nil
				},
			}
			catalog, err := tools.NewCatalog([]tools.Tool{probe})
			if err != nil {
				t.Fatal(err)
			}

			var firstHolder *AnsweringModel
			streamer := &roundInfoStreamer{
				rounds: []func(context.Context) ([]responses.Event, error){
					func(ctx context.Context) ([]responses.Event, error) {
						firstHolder = AnsweringModelFrom(ctx)
						firstHolder.Record(&tools.ModelInfo{Alias: "fb/stale", File: "/models/stale.json"})
						return nil, errOverflow
					},
					func(ctx context.Context) ([]responses.Event, error) {
						retryHolder := AnsweringModelFrom(ctx)
						if retryHolder != firstHolder {
							t.Fatalf("overflow retry did not reuse round holder: %p vs %p", retryHolder, firstHolder)
						}
						retryHolder.Record(tc.retryModel)
						call := json.RawMessage(`{"type":"function_call","call_id":"call-retry","name":"probe","arguments":"{}"}`)
						return goldenResponseEvents("resp-retry", call), nil
					},
					func(context.Context) ([]responses.Event, error) {
						return finalAnswerRound("done", 10), nil
					},
				},
			}
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
			if err != nil {
				t.Fatal(err)
			}
			var compactions []overflowCall
			_, err = runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{
				ToolCatalog:         catalog,
				MaxToolRounds:       2,
				AutomaticCompaction: overflowCompaction(true, 1, &compactions),
			})
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if !reflect.DeepEqual(gotAnswer, tc.retryModel) {
				t.Fatalf("gotAnswer = %+v, want %+v", gotAnswer, tc.retryModel)
			}
		})
	}
}

func TestRunToolPassesContextAndExecutionToExecuteOutputAndRefused(t *testing.T) {
	type ctxKey struct{}
	wantRound := &tools.RoundInfo{PromptText: "p"}
	wantRun := &tools.RunInfo{SessionName: "s"}

	validator, err := tools.CompileSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	var sawOutCtx any
	var sawOutExec tools.ExecutionContext
	outTool := tools.Tool{
		Definition: tools.Definition{
			ID:          "out_tool",
			Source:      "native",
			Name:        "out_tool",
			Description: "out",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		Validator: validator,
		ExecuteOutput: func(ctx context.Context, _ map[string]any, execution tools.ExecutionContext) (json.RawMessage, error) {
			sawOutCtx = ctx.Value(ctxKey{})
			sawOutExec = execution
			return json.RawMessage(`"ok"`), nil
		},
	}

	var sawRefusedCtx any
	var sawRefusedExec tools.ExecutionContext
	refusedTool := tools.Tool{
		Definition: tools.Definition{
			ID:          "refused_tool",
			Source:      "native",
			Name:        "refused_tool",
			Description: "refused",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		Validator: validator,
		Refused:   func(tools.ExecutionContext) bool { return true },
		ExecuteResult: func(ctx context.Context, _ map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			sawRefusedCtx = ctx.Value(ctxKey{})
			sawRefusedExec = execution
			return okResult("refused"), nil
		},
	}

	catalog, err := tools.NewCatalog([]tools.Tool{outTool, refusedTool})
	if err != nil {
		t.Fatal(err)
	}
	baseCtx := context.WithValue(context.Background(), ctxKey{}, "round-val")
	baseExec := tools.ExecutionContext{Run: wantRun, Round: wantRound}

	if _, err := catalog.ExecuteFunctionCall(baseCtx, json.RawMessage(`{"type":"function_call","call_id":"c1","name":"out_tool","arguments":"{}"}`), baseExec); err != nil {
		t.Fatal(err)
	}
	if sawOutCtx != "round-val" || sawOutExec.Run != wantRun || sawOutExec.Round != wantRound {
		t.Fatalf("ExecuteOutput got ctx=%v Run=%p Round=%p", sawOutCtx, sawOutExec.Run, sawOutExec.Round)
	}

	if _, err := catalog.ExecuteFunctionCall(baseCtx, json.RawMessage(`{"type":"function_call","call_id":"c2","name":"refused_tool","arguments":"{}"}`), baseExec); err != nil {
		t.Fatal(err)
	}
	if sawRefusedCtx != "round-val" || sawRefusedExec.Run != wantRun || sawRefusedExec.Round != wantRound {
		t.Fatalf("Refused Execute got ctx=%v Run=%p Round=%p", sawRefusedCtx, sawRefusedExec.Run, sawRefusedExec.Round)
	}
}
