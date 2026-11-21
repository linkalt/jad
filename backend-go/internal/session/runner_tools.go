package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"jad/backend-go/internal/checkpoint"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tracing"
	"jad/backend-go/internal/transcript"
)

// repairPendingToolCalls gives every tool call without a result a failure
// result. It reads the history through the caller's handle, so the run that
// follows expands only what the repair and the new input append.
func repairPendingToolCalls(store *transcript.TurnStore, reader *transcript.InputHistory) error {
	history, err := reader.Read()
	if err != nil {
		return fmt.Errorf("read session history before repairing pending tool calls: %w", err)
	}
	calls := pendingToolCalls(history)
	if len(calls) == 0 {
		return nil
	}
	// A repair writes no tool metadata: it has no run owner whose persistence.meta applies.
	_, _, err = appendToolOutputs(store, calls, nil, nil, nil, "tool_result_missing", "A previous tool call has no persisted result and was not rerun automatically.")
	return err
}

func pendingToolCalls(history [][]byte) []json.RawMessage {
	pending := make(map[string]int)
	order := make([]string, 0)
	for position, item := range history {
		var fields map[string]json.RawMessage
		if json.Unmarshal(item, &fields) != nil {
			continue
		}
		var itemType string
		if json.Unmarshal(fields["type"], &itemType) != nil {
			continue
		}
		switch itemType {
		case "function_call":
			callID := callIDField(fields)
			if callID == "" {
				continue
			}
			if _, exists := pending[callID]; !exists {
				order = append(order, callID)
			}
			pending[callID] = position
		case "function_call_output":
			callID := callIDField(fields)
			if callID != "" {
				delete(pending, callID)
			}
		}
	}
	if len(pending) == 0 {
		return nil
	}
	calls := make([]json.RawMessage, 0, len(pending))
	for _, callID := range order {
		if position, exists := pending[callID]; exists {
			calls = append(calls, cloneRaw(json.RawMessage(history[position])))
		}
	}
	return calls
}

func responseFunctionCalls(event json.RawMessage) ([]json.RawMessage, error) {
	var envelope struct {
		Response struct {
			Status string            `json:"status"`
			Output []json.RawMessage `json:"output"`
		} `json:"response"`
	}
	if err := json.Unmarshal(event, &envelope); err != nil {
		return nil, fmt.Errorf("decode committed response for tool calls: %w", err)
	}
	if envelope.Response.Status != "" && envelope.Response.Status != "completed" {
		// Same guard as responseTokensAndCalls: no call of an incomplete response runs.
		return nil, nil
	}
	return outputFunctionCalls(envelope.Response.Output), nil
}

// responseTokensAndCalls is responseTokens and responseFunctionCalls with one decode of the
// committed event instead of two. If the shared decode fails (one of the two fields has an
// unexpected shape), each is decoded on its own as before, so a malformed field affects only
// the answer it always affected.
func responseTokensAndCalls(event json.RawMessage) (int64, []json.RawMessage, error) {
	var envelope struct {
		Response struct {
			Status string                     `json:"status"`
			Output []json.RawMessage          `json:"output"`
			Usage  map[string]json.RawMessage `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(event, &envelope) != nil {
		calls, err := responseFunctionCalls(event)
		return responseTokens(event), calls, err
	}
	tokens := usageTokens(envelope.Response.Usage)
	if envelope.Response.Status != "" && envelope.Response.Status != "completed" {
		// A truncated or filtered response (incomplete) carries partial tool arguments: its
		// tokens count, but none of its calls run.
		return tokens, nil, nil
	}
	return tokens, outputFunctionCalls(envelope.Response.Output), nil
}

// outputFunctionCalls copies the function_call items of a response output, in order.
func outputFunctionCalls(output []json.RawMessage) []json.RawMessage {
	calls := make([]json.RawMessage, 0)
	for _, item := range output {
		var header struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(item, &header); err != nil {
			continue
		}
		if header.Type == "function_call" && header.Status != "incomplete" {
			calls = append(calls, cloneRaw(item))
		}
	}
	return calls
}

func functionCallID(item json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(item, &fields) != nil {
		return ""
	}
	return callIDField(fields)
}

func callIDField(fields map[string]json.RawMessage) string {
	var callID string
	if json.Unmarshal(fields["call_id"], &callID) != nil {
		return ""
	}
	return callID
}

// appendToolOutputs persists one result per distinct call id, in call order: the completed
// output of the call, or a failure built from errorCode and summary. It returns the persisted
// items (without metadata) and the tool metadata of each call id. With metaPrefs set, each
// function_call_output record carries its tool metadata as __agent_meta.tool when
// metaPrefs.ToolResults allows it; with metaPrefs nil no metadata is written.
func appendToolOutputs(store *transcript.TurnStore, calls, completed []json.RawMessage, metaByCallID map[string]*tools.ToolMeta, metaPrefs *transcript.MetadataPreferences, errorCode, summary string) ([]json.RawMessage, map[string]*transcript.ToolMeta, error) {
	completedByCallID := make(map[string]json.RawMessage, len(completed))
	for _, output := range completed {
		if callID := functionCallID(output); callID != "" {
			if _, exists := completedByCallID[callID]; !exists {
				completedByCallID[callID] = cloneRaw(output)
			}
		}
	}
	ordered := make([]json.RawMessage, 0, len(calls))
	toolMeta := make(map[string]*transcript.ToolMeta, len(calls))
	seen := make(map[string]struct{}, len(calls))
	for _, call := range calls {
		callID := functionCallID(call)
		if callID == "" {
			continue
		}
		if _, repeated := seen[callID]; repeated {
			continue
		}
		seen[callID] = struct{}{}
		if output, ok := completedByCallID[callID]; ok {
			ordered = append(ordered, output)
			if meta := metaByCallID[callID]; meta != nil {
				toolMeta[callID] = toTranscriptToolMeta(meta)
			}
			continue
		}
		output, meta, err := missingToolOutput(callID, errorCode, summary)
		if err != nil {
			return nil, nil, err
		}
		ordered = append(ordered, output)
		toolMeta[callID] = toTranscriptToolMeta(meta)
	}
	if len(ordered) == 0 {
		return ordered, toolMeta, nil
	}
	items := make([][]byte, len(ordered))
	for index, output := range ordered {
		items[index] = output
	}
	var err error
	if metaPrefs != nil {
		_, err = store.AppendInputItemsWithMeta(*metaPrefs, transcript.InputMeta{ToolByCallID: toolMeta}, items...)
	} else {
		err = store.AppendInputItems(items...)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("persist native tool outputs: %w", err)
	}
	return ordered, toolMeta, nil
}

// missingToolOutput is the failure result of a call that has no output of its own, with the
// tool metadata of that failure.
func missingToolOutput(callID, errorCode, summary string) (json.RawMessage, *tools.ToolMeta, error) {
	result, err := tools.Render(tools.ExecutionErrorResult(callID, tools.StatusError, errorCode, summary))
	if err != nil {
		return nil, nil, fmt.Errorf("render missing native tool output: %w", err)
	}
	encoded, err := tools.MarshalJSON(struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Output string `json:"output"`
	}{Type: "function_call_output", CallID: callID, Output: result})
	if err != nil {
		return nil, nil, fmt.Errorf("encode missing native tool output: %w", err)
	}
	return encoded, &tools.ToolMeta{V: 1, OK: false, Code: errorCode, Status: tools.StatusError, Summary: summary}, nil
}

// toTranscriptToolMeta is the persisted form of a tool's metadata (nil for none). The copy
// shares nothing with m, and a zero version becomes transcript.MetaVersion.
func toTranscriptToolMeta(m *tools.ToolMeta) *transcript.ToolMeta {
	if m == nil {
		return nil
	}
	c := m.Clone()
	meta := &transcript.ToolMeta{
		V: c.V, OK: c.OK, Code: c.Code, Status: string(c.Status), ExitCode: c.ExitCode,
		Signal: c.Signal, State: c.State, Summary: c.Summary, MS: c.MS, Agent: c.Agent,
		Transcript: c.Transcript, CallerTranscript: c.CallerTranscript, Model: c.Model,
		Truncated: c.Truncated, Tags: c.Tags, Ref: c.Ref, RefTranscript: c.RefTranscript,
	}
	if meta.V == 0 {
		meta.V = transcript.MetaVersion
	}
	if c.Conversation != nil {
		meta.Conversation = &transcript.AsyncConversation{
			Reason: c.Conversation.Reason, Message: c.Conversation.Message,
			ElapsedMS: c.Conversation.ElapsedMS, RemainingMS: c.Conversation.RemainingMS,
		}
	}
	return meta
}

// cloneToolsMeta is a deep copy of m (nil for nil).
func cloneToolsMeta(m *tools.ToolMeta) *tools.ToolMeta {
	if m == nil {
		return nil
	}
	c := m.Clone()
	return &c
}

// cloneTranscriptToolMeta is a deep copy of m (nil for nil).
func cloneTranscriptToolMeta(m *transcript.ToolMeta) *transcript.ToolMeta {
	if m == nil {
		return nil
	}
	c := m.Clone()
	return &c
}

// roundChangesWorkspace reports whether any call that will actually run in this
// round can change files. When the response holds a user-decision tool only that
// call runs, so only it counts; the rest get a placeholder output.
func roundChangesWorkspace(catalog *tools.Catalog, calls []json.RawMessage, run *checkpoint.Run) bool {
	if run == nil || catalog == nil {
		return false
	}
	toRun := calls
	for _, call := range calls {
		if catalog.IsUserDecisionCall(call) {
			toRun = []json.RawMessage{call}
			break
		}
	}
	for _, outer := range toRun {
		// A call a runner tool (load_tool run) makes is judged as the lazy tool it runs: a run of
		// an MCP tool is judged by its source. A run that names a native tool runs nothing (no
		// native tool is lazy), so it stays load_tool's own read-only call. A batch (runs) is
		// judged target by target: one target that changes the workspace takes the checkpoint.
		resolved, _ := catalog.ResolveCalls(outer)
		for _, call := range resolved {
			// A plan-mode guarded tool runs only its calls that change no file; the others are
			// refused before they start, so neither kind needs a checkpoint. A tool an allow
			// entry keeps whole is not guarded and still counts.
			if catalog.IsPlanGuardedCall(call) {
				continue
			}
			if checkpoint.CallChangesWorkspace(call, catalog.SourceOf(call), run.IncludeMCPTools()) || catalog.CallMayChangeFiles(call) {
				return true
			}
		}
	}
	return false
}

// executedCall is what one executed call returned: its output item and its tool metadata.
type executedCall struct {
	output json.RawMessage
	meta   *tools.ToolMeta
}

// toolRound is what one batch of tool calls produced.
type toolRound struct {
	// Completed holds the output of every call that settled, in call order. Calls
	// deferred behind a user-decision tool appear here with their placeholder
	// output; calls that never ran or failed are absent.
	Completed []json.RawMessage
	// Published is the set of call ids whose output was already handed to the
	// publish callback while the batch was running.
	Published map[string]struct{}
	// MetaByCallID holds the tool metadata of the calls in Completed that have any (executed
	// calls and placeholders behind a user-decision tool), by call id.
	MetaByCallID map[string]*tools.ToolMeta
}

// executeToolRound runs the calls of one provider response with at most limit
// of them in flight at once, or one at a time in call order when scheduling is
// "ordered" and any call that will run can change state. When the response contains a user-decision tool
// only that call runs and every other call gets a placeholder output.
//
// publish, when set, receives each executed call's output and tool metadata the moment the call
// settles, so completion order (not call order) is what a client sees. Calls
// to publish are serialized. Placeholder outputs are not published here: the
// caller publishes them after the round is persisted, together with anything
// else that is still unpublished.
func executeToolRound(ctx context.Context, catalog *tools.Catalog, calls []json.RawMessage, execution tools.ExecutionContext, limit int, scheduling string, budget *tools.LeafBudget, publish func(json.RawMessage, *tools.ToolMeta)) (toolRound, error) {
	round := toolRound{Published: make(map[string]struct{}, len(calls)), MetaByCallID: make(map[string]*tools.ToolMeta, len(calls))}
	decisionIndex := -1
	for index, call := range calls {
		if catalog.IsUserDecisionCall(call) {
			decisionIndex = index
			break
		}
	}

	byCallID := make(map[string]json.RawMessage, len(calls))
	toExecute := make([]json.RawMessage, 0, len(calls))
	seen := make(map[string]struct{}, len(calls))
	repeats := make(map[int]json.RawMessage)
	for index, call := range calls {
		callID := functionCallID(call)
		if callID == "" {
			return round, errors.New("function call is missing call_id")
		}
		if _, repeated := seen[callID]; repeated {
			output, _, err := missingToolOutput(callID, "duplicate_call_id", "This call was not executed because its call_id repeats an earlier call in the same response; only the first call with an id runs.")
			if err != nil {
				return round, err
			}
			repeats[index] = output
			continue
		}
		seen[callID] = struct{}{}
		if decisionIndex >= 0 && index != decisionIndex {
			output, meta, err := missingToolOutput(callID, "user_decision_required", "This call was not executed because a user-decision tool in the same response must be resolved first; re-plan after its result.")
			if err != nil {
				return round, err
			}
			byCallID[callID] = output
			round.MetaByCallID[callID] = meta
			continue
		}
		toExecute = append(toExecute, call)
	}

	var mu sync.Mutex
	concurrency := toolBatchConcurrency(toExecute, limit, scheduling, catalog.ChangesState)
	// A call that runs several tools itself (load_tool runs) shares the round's bound with the
	// calls it runs beside: its share is the limit divided among the calls that run together, so
	// the tools of a round in flight stay within max_parallel_tool_calls.
	nestedParallel := max(1, limit/max(1, min(concurrency, len(toExecute))))
	// With fewer slots than calls, a call that is not the last may hold a later one back
	// until it returns; it is told so (BatchWaiting) and does not block long by default.
	held := make(map[string]bool, len(toExecute))
	if concurrency < len(toExecute) {
		for _, call := range toExecute[:len(toExecute)-1] {
			held[functionCallID(call)] = true
		}
	}
	batchErr := runToolBatchLeaves(budget, toExecute, concurrency, catalog.IsLeafCall,
		func(call json.RawMessage) (executedCall, error) {
			if err := ctx.Err(); err != nil {
				return executedCall{}, err
			}
			callExecution := execution
			callExecution.BatchWaiting = held[functionCallID(call)]
			callExecution.LeafBudget = budget
			callExecution.NestedParallel = nestedParallel
			callExecution.NestedOrdered = scheduling == "ordered"
			callCtx, span := tracing.StartToolCall(ctx, call)
			output, meta, err := catalog.ExecuteFunctionCallWithMeta(callCtx, call, callExecution)
			tracing.EndToolCallWithMeta(span, output, meta, err)
			return executedCall{output: output, meta: meta}, err
		},
		func(_ json.RawMessage, executed executedCall) error {
			output := executed.output
			outputID := functionCallID(output)
			if outputID == "" {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			byCallID[outputID] = output
			if executed.meta != nil {
				round.MetaByCallID[outputID] = executed.meta
			}
			round.Published[outputID] = struct{}{}
			if publish != nil {
				publish(cloneRaw(output), cloneToolsMeta(executed.meta))
			}
			return nil
		},
		func() bool { return ctx.Err() != nil },
	)

	round.Completed = make([]json.RawMessage, 0, len(byCallID))
	for index, call := range calls {
		if output, ok := repeats[index]; ok {
			round.Completed = append(round.Completed, output)
			continue
		}
		if output, ok := byCallID[functionCallID(call)]; ok {
			round.Completed = append(round.Completed, output)
		}
	}
	return round, batchErr
}
