package promptcache

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// item is one history item for building layouts in tests.
type item struct {
	kind      ItemKind
	continued bool
}

const (
	u = ItemUserMessage
	o = ItemOther
	r = ItemToolOutput
)

// buildLayout adds post-compaction items starting at input[start] (system prompt at 0).
func buildLayout(start int, items ...item) RequestLayout {
	builder := NewLayoutBuilder(0)
	for index, it := range items {
		builder.Add(start+index, it.kind, it.continued, true)
	}
	layout := builder.Layout()
	layout.ActiveRun = true
	return layout
}

func TestLayoutBuilderWorkedExample(t *testing.T) {
	// §4.1.2 round 2: 0 developer, 1 U1, 2 call, 3 output, 4 A1, 5 U2, 6 call, 7 output.
	got := buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{o, false}, item{u, false}, item{o, false}, item{r, false})
	want := RequestLayout{SystemInputIndex: 0, CompactionEndInputIndex: -1, HistoryEndInputIndex: 7,
		Turns: []TurnSpan{{1, 4}, {5, 7}}, ActiveTurnStepEnds: []int{7}, AllStepEnds: []int{1, 3, 5, 7}, ActiveRun: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLayoutBuilderSteeringAndRuns(t *testing.T) {
	// U, call, output, output, steered U, call: the opening U is not a step end; the
	// steered message extends the tool-output step run and opens no turn; the final call
	// ends the last step.
	got := buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{r, false}, item{u, true}, item{o, false})
	if !reflect.DeepEqual(got.Turns, []TurnSpan{{1, 6}}) || !reflect.DeepEqual(got.ActiveTurnStepEnds, []int{5, 6}) || !reflect.DeepEqual(got.AllStepEnds, []int{1, 5, 6}) || got.HistoryEndInputIndex != 6 {
		t.Errorf("got %+v", got)
	}

	// Steered message after an assistant item, and after a tool output.
	steeredAfterAsst := buildLayout(1, item{u, false}, item{o, false}, item{u, true})
	if !reflect.DeepEqual(steeredAfterAsst.Turns, []TurnSpan{{1, 3}}) || !reflect.DeepEqual(steeredAfterAsst.ActiveTurnStepEnds, []int{3}) || !reflect.DeepEqual(steeredAfterAsst.AllStepEnds, []int{1, 3}) {
		t.Errorf("steered after assistant: %+v", steeredAfterAsst)
	}
	steeredAfterOut := buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{u, true})
	if !reflect.DeepEqual(steeredAfterOut.Turns, []TurnSpan{{1, 4}}) || !reflect.DeepEqual(steeredAfterOut.ActiveTurnStepEnds, []int{4}) || !reflect.DeepEqual(steeredAfterOut.AllStepEnds, []int{1, 4}) {
		t.Errorf("steered after output: %+v", steeredAfterOut)
	}

	// Opening user message(s) only: no completed step yet.
	openerOnly := buildLayout(1, item{u, false}, item{u, true})
	if !reflect.DeepEqual(openerOnly.Turns, []TurnSpan{{1, 2}}) || len(openerOnly.ActiveTurnStepEnds) != 0 || !reflect.DeepEqual(openerOnly.AllStepEnds, []int{2}) {
		t.Errorf("opener only: %+v", openerOnly)
	}
	// Opening user followed directly by tool output (no panic on empty step ends).
	openerThenOut := buildLayout(1, item{u, false}, item{r, false})
	if !reflect.DeepEqual(openerThenOut.Turns, []TurnSpan{{1, 2}}) || !reflect.DeepEqual(openerThenOut.ActiveTurnStepEnds, []int{2}) || !reflect.DeepEqual(openerThenOut.AllStepEnds, []int{2}) {
		t.Errorf("opener then out: %+v", openerThenOut)
	}
}

func TestLayoutBuilderHeadlessTurnAndCompaction(t *testing.T) {
	builder := NewLayoutBuilder(0)
	builder.Add(1, u, false, false)
	builder.Add(2, o, false, false)
	builder.Add(3, r, false, true) // the compaction prefix ended mid-turn
	builder.Add(4, o, false, true)
	builder.Add(5, u, false, true) // Turn 2 opening user message: no step in Turn 2 yet
	got := builder.Layout()
	want := RequestLayout{SystemInputIndex: 0, CompactionEndInputIndex: 2, HistoryEndInputIndex: 5,
		Turns: []TurnSpan{{3, 4}, {5, 5}}, AllStepEnds: []int{3, 5}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	builder.Add(6, o, false, true)
	builder.Add(7, r, false, true)
	got2 := builder.Layout()
	want2 := RequestLayout{SystemInputIndex: 0, CompactionEndInputIndex: 2, HistoryEndInputIndex: 7,
		Turns: []TurnSpan{{3, 4}, {5, 7}}, ActiveTurnStepEnds: []int{7}, AllStepEnds: []int{3, 5, 7}}
	if !reflect.DeepEqual(got2, want2) {
		t.Errorf("after step: got %+v, want %+v", got2, want2)
	}

	builder = NewLayoutBuilder(-1)
	builder.Add(0, u, true, true) // a steered first item opens a headless turn too
	builder.Add(1, o, false, true)
	if got := builder.Layout(); !reflect.DeepEqual(got.Turns, []TurnSpan{{0, 1}}) || !reflect.DeepEqual(got.ActiveTurnStepEnds, []int{0, 1}) || !reflect.DeepEqual(got.AllStepEnds, []int{0, 1}) {
		t.Errorf("steered first item: got %+v", got)
	}
}

func TestLayoutBuilderEmptyAndCompactionOnly(t *testing.T) {
	if got := NewLayoutBuilder(-1).Layout(); got.HistoryEndInputIndex != -1 || got.CompactionEndInputIndex != -1 || got.Turns != nil || got.ActiveTurnStepEnds != nil || got.AllStepEnds != nil {
		t.Errorf("empty: %+v", got)
	}
	builder := NewLayoutBuilder(0)
	builder.Add(1, u, false, false)
	builder.Add(2, o, false, false)
	if got := builder.Layout(); got.HistoryEndInputIndex != 2 || got.CompactionEndInputIndex != 2 || len(got.Turns) != 0 || len(got.ActiveTurnStepEnds) != 0 || len(got.AllStepEnds) != 0 {
		t.Errorf("compaction only: %+v", got)
	}
}

func TestLayoutBuilderLayoutIsACopy(t *testing.T) {
	builder := NewLayoutBuilder(0)
	builder.Add(1, u, false, true)
	builder.Add(2, o, false, true)
	builder.Add(3, r, false, true)
	first := builder.Layout()
	builder.Add(4, o, false, true)
	builder.Add(5, u, false, true)
	builder.Add(6, o, false, true)
	if !reflect.DeepEqual(first.Turns, []TurnSpan{{1, 3}}) || !reflect.DeepEqual(first.ActiveTurnStepEnds, []int{3}) || !reflect.DeepEqual(first.AllStepEnds, []int{1, 3}) {
		t.Errorf("earlier layout changed: %+v", first)
	}
	second := builder.Layout()
	second.Turns[0].EndInputIndex = 99
	second.ActiveTurnStepEnds[0] = 99
	second.AllStepEnds[0] = 99
	if third := builder.Layout(); third.Turns[0].EndInputIndex != 4 || third.ActiveTurnStepEnds[0] != 6 || third.AllStepEnds[0] != 1 {
		t.Errorf("builder shares memory with a layout: %+v", third)
	}
}

func TestDeriveLayoutFromBody(t *testing.T) {
	body := json.RawMessage(`{"input":[
{"role":"developer","content":[{"type":"input_text","text":"sys"}]},
{"type":"message","role":"user","content":"Q1"},
{"type":"function_call","call_id":"c1"},
{"type":"function_call_output","call_id":"c1","output":"x"},
{"role":"system","content":"state"},
{"type":"message","role":"assistant","content":[]},
{"role":"user","content":"Q2"},
{"type":"custom_tool_call_output","call_id":"c2"},
{"role":"developer","content":"notes"}
],"model":"m"}`)
	want := RequestLayout{SystemInputIndex: 0, CompactionEndInputIndex: -1, HistoryEndInputIndex: 7,
		Turns: []TurnSpan{{1, 5}, {6, 7}}, ActiveTurnStepEnds: []int{7}, AllStepEnds: []int{1, 3, 7}, ActiveRun: true}
	if got := DeriveLayoutFromBody(body); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	if got := DeriveLayoutFromBody(json.RawMessage(`{"input":[{"role":"user","content":"Q"}]}`)); got.SystemInputIndex != -1 ||
		!reflect.DeepEqual(got.Turns, []TurnSpan{{0, 0}}) || got.HistoryEndInputIndex != 0 {
		t.Errorf("no system prompt: %+v", got)
	}
	for _, body := range []string{`[]`, `{"input":"text"}`, `{}`, `not json`} {
		got := DeriveLayoutFromBody(json.RawMessage(body))
		want := RequestLayout{SystemInputIndex: -1, CompactionEndInputIndex: -1, HistoryEndInputIndex: -1, ActiveRun: true}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v", body, got)
		}
	}
}

func TestContextCarriers(t *testing.T) {
	ctx := context.Background()
	if _, ok := RequestLayoutFrom(ctx); ok {
		t.Error("layout found on an empty context")
	}
	if _, ok := PlanFrom(ctx); ok {
		t.Error("plan found on an empty context")
	}
	layout := RequestLayout{SystemInputIndex: 0, HistoryEndInputIndex: 3, Turns: []TurnSpan{{1, 3}}}
	if got, ok := RequestLayoutFrom(WithRequestLayout(ctx, layout)); !ok || !reflect.DeepEqual(got, layout) {
		t.Errorf("layout round trip: %+v %v", got, ok)
	}
	plan := Plan{Mode: ModeStandard, TTL: "1h"}
	withPlan := WithPlan(ctx, plan)
	plan.TTL = "5m"
	got, ok := PlanFrom(withPlan)
	if !ok || got.Mode != ModeStandard || got.TTL != "1h" {
		t.Errorf("plan round trip: %+v %v", got, ok)
	}
}

func TestLayoutBuilderAllStepEndsAcrossTurns(t *testing.T) {
	// Pure chat across three turns: [u1, a1, u2, a2, u3] -> AllStepEnds marks every opener.
	chat := buildLayout(1, item{u, false}, item{o, false}, item{u, false}, item{o, false}, item{u, false})
	if !reflect.DeepEqual(chat.AllStepEnds, []int{1, 3, 5}) || len(chat.ActiveTurnStepEnds) != 0 {
		t.Errorf("pure chat: %+v", chat)
	}
	// Interrupted tool output followed by a new turn opener: opener starts a new step rather than
	// overwriting the prior turn's tool output.
	interrupted := buildLayout(1, item{u, false}, item{o, false}, item{r, false}, item{u, false})
	if !reflect.DeepEqual(interrupted.AllStepEnds, []int{1, 3, 4}) || len(interrupted.ActiveTurnStepEnds) != 0 {
		t.Errorf("interrupted tool output: %+v", interrupted)
	}
	// Two consecutive non-steered user messages open separate turns and separate steps.
	twoOpeners := buildLayout(1, item{u, false}, item{u, false})
	if !reflect.DeepEqual(twoOpeners.AllStepEnds, []int{1, 2}) || len(twoOpeners.ActiveTurnStepEnds) != 0 {
		t.Errorf("two non-steered openers: %+v", twoOpeners)
	}
}
