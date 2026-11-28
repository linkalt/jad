package webui

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	liveReasoningItem = `{"type":"reasoning","id":"rs-1","summary":[{"type":"summary_text","text":"weighing it"}]}`
	liveCallItem      = `{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{\"q\":1}"}`
	liveCall2Item     = `{"type":"function_call","call_id":"call-2","name":"lookup","arguments":"{\"q\":2}"}`
	liveResult1       = `{"type":"function_call_output","call_id":"call-1","output":"first result"}`
	liveResult2       = `{"type":"function_call_output","call_id":"call-2","output":"second result"}`
)

func itemDone(index int, item string) json.RawMessage {
	return json.RawMessage(`{"type":"response.output_item.done","output_index":` + strconv.Itoa(index) + `,"item":` + item + `}`)
}

func liveStepOf(t *testing.T, live *SubagentLiveStep) (*SubagentStep, string) {
	t.Helper()
	step, responseID := live.Snapshot()
	if step != nil && step.Status != SubagentStepRunning {
		t.Fatalf("live step status = %q, want %q", step.Status, SubagentStepRunning)
	}
	return step, responseID
}

// TestSubagentLiveStepShowsAPartOnlyOnceItsItemIsDone: deltas and added items never make a
// step; the reasoning item's done event makes a running step holding that reasoning whole.
func TestSubagentLiveStepShowsAPartOnlyOnceItsItemIsDone(t *testing.T) {
	live := NewSubagentLiveStep(SubagentLimits{})
	live.Event(json.RawMessage(`{"type":"response.created","response":{"id":"resp-1","status":"in_progress"}}`))
	for _, event := range []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs-1","summary":[]}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"weighing"}`,
		`{"type":"response.reasoning_summary_text.done","output_index":0,"text":"weighing it"}`,
		`{"type":"response.output_text.delta","output_index":1,"delta":"response.output_item.done is a phrase"}`,
		`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"{\"q\""}`,
	} {
		live.Event(json.RawMessage(event))
		if step, _ := liveStepOf(t, live); step != nil {
			t.Fatalf("after %s the live step is %+v, want none", event, step)
		}
	}
	live.Event(itemDone(0, liveReasoningItem))
	step, responseID := liveStepOf(t, live)
	want := []Part{{Type: "reasoning", Text: "weighing it"}}
	if step == nil || responseID != "resp-1" || step.ID != "resp-1" || !reflect.DeepEqual(step.Parts, want) {
		t.Fatalf("live step = %+v (response %q), want resp-1 with %+v", step, responseID, want)
	}
	// The copy is the caller's: editing it leaves the live step as it was.
	step.Parts[0].Text = "changed"
	if again, _ := live.Snapshot(); again.Parts[0].Text != "weighing it" {
		t.Fatalf("a snapshot shares its parts with the live step: %+v", again)
	}
}

// TestSubagentLiveStepKeepsAToolStepUntilTheTranscriptHasIt: a step with calls stays across
// its record's commit, gains each result as its call settles, and is still there after the
// last one (the transcript writes the results after the round); the next response starts
// over, and a step without a call is let go at its commit.
func TestSubagentLiveStepKeepsAToolStepUntilTheTranscriptHasIt(t *testing.T) {
	live := NewSubagentLiveStep(SubagentLimits{})
	live.Event(json.RawMessage(`{"type":"response.created","response":{"id":"resp-1"}}`))
	live.Event(itemDone(0, liveReasoningItem))
	live.Event(itemDone(1, liveCallItem))
	live.Event(itemDone(2, liveCall2Item))
	live.Committed(json.RawMessage(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp-1","status":"completed"}}`))
	step, _ := liveStepOf(t, live)
	if step == nil || step.ID != "1.1" || len(step.Parts) != 3 {
		t.Fatalf("committed step with open calls = %+v, want step 1.1 with reasoning and two calls", step)
	}
	live.ToolResult(json.RawMessage(liveResult2))
	live.ToolResult(json.RawMessage(`{"type":"function_call_output","call_id":"call-other","output":"not ours"}`))
	live.ToolResult(json.RawMessage(liveResult1))
	step, _ = liveStepOf(t, live)
	if step == nil || len(step.Parts) != 5 || step.Parts[3].Output != "second result" || step.Parts[4].Output != "first result" {
		t.Fatalf("step with its results = %+v, want both results in arrival order", step)
	}
	// The same response written to the transcript gives the same parts.
	builder := NewSubagentBuilder("", SubagentLimits{})
	builder.Add(0, []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp-1","status":"completed","output":[`+liveReasoningItem+`,`+liveCallItem+`,`+liveCall2Item+`]}}`))
	builder.Add(1, []byte(liveResult2))
	builder.Add(2, []byte(liveResult1))
	disk := builder.Snapshot()
	if disk == nil || len(disk.Steps) != 1 || !reflect.DeepEqual(disk.Steps[0].Parts, step.Parts) || disk.Steps[0].ID != step.ID {
		t.Fatalf("live step %+v differs from the transcript's %+v", step, disk)
	}
	if disk.LastClosedResponseID != "resp-1" {
		t.Fatalf("LastClosedResponseID = %q, want resp-1", disk.LastClosedResponseID)
	}
	// A provider without response.created starts its next response with an item.
	live.Event(itemDone(0, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done now"}]}`))
	step, responseID := liveStepOf(t, live)
	if step == nil || responseID != "" || step.ID != "live" || len(step.Parts) != 1 || step.Parts[0].Text != "done now" {
		t.Fatalf("next response's step = %+v (response %q), want a new step with the text alone", step, responseID)
	}
	live.Committed(json.RawMessage(`{"type":"response.completed","session_turn":1,"session_step":2,"response":{"id":"resp-2","status":"completed"}}`))
	if step, _ := live.Snapshot(); step != nil {
		t.Fatalf("a step without a call stays after its commit: %+v", step)
	}
}

// TestSubagentLiveStepIsShownWhenEveryResponseHasOneID: a provider that names every
// response alike (an adapter's fallback id) gives no response id to tell its steps by, so
// the transcript's step of the response before does not hide the one being written.
func TestSubagentLiveStepIsShownWhenEveryResponseHasOneID(t *testing.T) {
	live := NewSubagentLiveStep(SubagentLimits{})
	live.Event(json.RawMessage(`{"type":"response.created","response":{"id":"resp_chat"}}`))
	live.Event(itemDone(0, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"first"}]}`))
	live.Committed(json.RawMessage(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_chat","status":"completed"}}`))
	live.Event(json.RawMessage(`{"type":"response.created","response":{"id":"resp_chat"}}`))
	live.Event(itemDone(0, liveReasoningItem))
	step, responseID := liveStepOf(t, live)
	if step == nil || responseID != "" || step.ID != "live" {
		t.Fatalf("step of a reused response id = %+v (response %q), want step live and no response id", step, responseID)
	}
	base := &SubagentSnapshot{Steps: []SubagentStep{{ID: "1.1", Status: SubagentStepCompleted, Parts: []Part{{Type: "text", Text: "first"}}}}, LastClosedResponseID: "resp_chat"}
	if merged := MergeSubagentLiveStep(base, step, responseID, SubagentLimits{}); len(merged.Steps) != 2 || merged.Steps[1].ID != "live" {
		t.Fatalf("merged = %+v, want the transcript's step and the live one", merged)
	}
}

// TestSubagentLiveStepLetsGoOfAResponseThatIsNoStep: a failed stream and an incomplete
// response leave no live step.
func TestSubagentLiveStepLetsGoOfAResponseThatIsNoStep(t *testing.T) {
	live := NewSubagentLiveStep(SubagentLimits{})
	live.Event(itemDone(0, liveReasoningItem))
	live.Event(json.RawMessage(`{"type":"response.failed","response":{"id":"resp-1","status":"failed"}}`))
	if step, _ := live.Snapshot(); step != nil {
		t.Fatalf("a failed response keeps a step: %+v", step)
	}
	live.Event(itemDone(0, liveCallItem))
	live.Committed(json.RawMessage(`{"type":"response.completed","response":{"id":"resp-2","status":"incomplete"}}`))
	if step, _ := live.Snapshot(); step != nil {
		t.Fatalf("an incomplete response keeps a step: %+v", step)
	}
	var none *SubagentLiveStep
	none.Event(itemDone(0, liveReasoningItem))
	none.ToolResult(json.RawMessage(liveResult1))
	none.Committed(json.RawMessage(`{}`))
	if step, id := none.Snapshot(); step != nil || id != "" {
		t.Fatalf("a nil live step gave %+v %q", step, id)
	}
}

// TestSubagentLiveStepKeepsTheBuilderLimits: parts and results are cut as the builder cuts them.
func TestSubagentLiveStepKeepsTheBuilderLimits(t *testing.T) {
	limits := SubagentLimits{MaxPartsPerStep: 2, MaxPartBytes: 4, MaxResultBytes: 5}
	live := NewSubagentLiveStep(limits)
	live.Event(itemDone(0, liveReasoningItem))
	live.Event(itemDone(1, liveCallItem))
	live.Event(itemDone(2, liveCall2Item))
	live.ToolResult(json.RawMessage(liveResult1))
	step, _ := live.Snapshot()
	if step == nil || len(step.Parts) != 3 || step.Parts[0].Text != "weig" || step.Parts[2].Output != "first" || step.Parts[2].Truncated == nil || step.Parts[2].Truncated.Bytes != len("first result") {
		t.Fatalf("limited live step = %+v", step)
	}
}

// TestSubagentLiveStepIsSafeForConcurrentResults: parallel calls settle together.
func TestSubagentLiveStepIsSafeForConcurrentResults(t *testing.T) {
	live := NewSubagentLiveStep(SubagentLimits{})
	live.Event(itemDone(0, liveCallItem))
	live.Event(itemDone(1, liveCall2Item))
	var group sync.WaitGroup
	for _, result := range []string{liveResult1, liveResult2} {
		group.Add(2)
		go func() { defer group.Done(); live.ToolResult(json.RawMessage(result)) }()
		go func() { defer group.Done(); live.Snapshot() }()
	}
	group.Wait()
	if step, _ := live.Snapshot(); step == nil || len(step.Parts) != 4 {
		t.Fatalf("step after parallel results = %+v", step)
	}
}

// TestMergeSubagentLiveStepAddsTheNewestStepWithoutEditingTheBase: the live step joins as the
// newest, pushes the oldest step out at MaxSteps (EarlierOmitted), and the base, a cached
// snapshot, is left as it was; a step the base already closed is not shown twice.
func TestMergeSubagentLiveStepAddsTheNewestStepWithoutEditingTheBase(t *testing.T) {
	limits := SubagentLimits{MaxSteps: 2}
	live := &SubagentStep{ID: "resp-3", Status: SubagentStepRunning, Parts: []Part{{Type: "reasoning", Text: "next"}}}
	steps := make([]SubagentStep, 2, 3)
	steps[0] = SubagentStep{ID: "1.1", Status: SubagentStepCompleted, Parts: []Part{{Type: "text", Text: "one"}}}
	steps[1] = SubagentStep{ID: "1.2", Status: SubagentStepCompleted, Parts: []Part{{Type: "text", Text: "two"}}}
	base := &SubagentSnapshot{Agent: "explore", Steps: steps, MayHaveNewer: true, LastClosedResponseID: "resp-2"}
	before := *base
	beforeSteps := append([]SubagentStep(nil), base.Steps[:cap(base.Steps)]...)

	merged := MergeSubagentLiveStep(base, live, "resp-3", limits)
	if merged == base || merged.Agent != "explore" || !merged.EarlierOmitted || !merged.MayHaveNewer || len(merged.Steps) != 2 || merged.Steps[0].ID != "1.2" || merged.Steps[1].ID != "resp-3" {
		t.Fatalf("merged = %+v, want steps 1.2 and resp-3 with EarlierOmitted", merged)
	}
	if !reflect.DeepEqual(*base, before) || !reflect.DeepEqual(base.Steps[:cap(base.Steps)], beforeSteps) {
		t.Fatalf("the base was edited: %+v", base)
	}
	// Under the limit, the steps are only added to.
	if merged := MergeSubagentLiveStep(base, live, "resp-3", SubagentLimits{}); merged.EarlierOmitted || len(merged.Steps) != 3 {
		t.Fatalf("merge under the limit = %+v", merged)
	}
	// The base closed that response already, by its id or by its step's id.
	if got := MergeSubagentLiveStep(base, live, "resp-2", limits); got != base {
		t.Fatalf("a step the base closed is shown twice: %+v", got)
	}
	if got := MergeSubagentLiveStep(base, &SubagentStep{ID: "1.2", Status: SubagentStepRunning, Parts: live.Parts}, "", limits); got != base {
		t.Fatalf("a step with the id of the base's newest is shown twice: %+v", got)
	}
	if got := MergeSubagentLiveStep(base, nil, "", limits); got != base {
		t.Fatalf("no live step changed the base: %+v", got)
	}
	// No transcript step yet: the live step alone.
	if got := MergeSubagentLiveStep(nil, live, "resp-3", limits); got == nil || len(got.Steps) != 1 || got.EarlierOmitted {
		t.Fatalf("merge without a base = %+v", got)
	}
	// The route body never carries the server-only id.
	encoded, _ := json.Marshal(base)
	if strings.Contains(string(encoded), "resp-2") {
		t.Fatalf("LastClosedResponseID is on the wire: %s", encoded)
	}
}
