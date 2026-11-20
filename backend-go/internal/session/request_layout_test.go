package session

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/transcript"
)

const (
	layoutUser   = promptcache.ItemUserMessage
	layoutTool   = promptcache.ItemToolOutput
	layoutOther  = promptcache.ItemOther
	userItemJSON = `{"type":"message","role":"user","content":[{"type":"input_text","text":"`
)

func userItem(text string) []byte { return []byte(userItemJSON + text + `"}]}`) }

func assistantItem(text string) []byte {
	return []byte(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}`)
}

var (
	layoutCallItem   = []byte(`{"type":"function_call","call_id":"c","name":"lookup","arguments":"{}"}`)
	layoutOutputItem = []byte(`{"type":"function_call_output","call_id":"c","output":"ok"}`)
)

// layoutHistory is two compacted items, then a turn with a tool step and a message
// stored as steering (continued) or as ordinary input.
func layoutHistory(continued bool) ([][]byte, transcript.HistoryLayout) {
	history := [][]byte{userItem("c0"), assistantItem("c1"), userItem("q"), layoutCallItem, layoutOutputItem, userItem("steer"), assistantItem("done")}
	return history, transcript.HistoryLayout{
		CompactionItemCount: 2,
		Continued:           []bool{false, false, false, false, false, continued, false},
		Kinds:               []promptcache.ItemKind{layoutUser, layoutOther, layoutUser, layoutOther, layoutTool, layoutUser, layoutOther},
	}
}

// Blocks inline in the compaction prefix and before the steering message, and two trailing
// blocks (as Notes and the plan prompt are sent).
var layoutBlocks = []StateContextPrompt{
	{Role: "developer", Text: "A", After: 1},
	{Role: "user", Text: "B", After: 5},
	{Role: "developer", Text: "N", After: 7},
	{Role: "system", Text: "P", After: 7},
}

func TestBuildRequestWithLayoutKeepsTheRequestBytes(t *testing.T) {
	history, historyLayout := layoutHistory(true)
	for _, settings := range []ModelSettings{
		{Model: "gpt-test"},
		{Model: "gpt-test", Request: json.RawMessage(`{"store":false,"prompt_cache_options":{"mode":"implicit"}}`), PromptRole: "developer", PromptText: "sys", PromptCacheKey: "k", HostedTools: []json.RawMessage{json.RawMessage(`{"type":"web_search"}`)}},
	} {
		for _, blocks := range [][]StateContextPrompt{nil, layoutBlocks} {
			tools := []json.RawMessage{json.RawMessage(`{"type":"function","name":"lookup"}`)}
			want, err := BuildRequestWithStateContext(settings, history, tools, blocks)
			if err != nil {
				t.Fatal(err)
			}
			for _, given := range []transcript.HistoryLayout{historyLayout, {}} {
				got, layout, err := BuildRequestWithLayout(settings, history, given, tools, blocks)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("request bytes changed:\n got %s\nwant %s", got, want)
				}
				if len(given.Kinds) == 0 && !reflect.DeepEqual(layout, unknownRequestLayout) {
					t.Fatalf("a request without a history layout has layout %+v", layout)
				}
			}
		}
	}
}

func TestBuildRequestWithLayoutPlacesTheTurnsAroundStateBlocks(t *testing.T) {
	settings := ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "sys"}
	// input[]: 0 sys | 1 c0 | 2 A | 3 c1 | 4 q | 5 call | 6 output | 7 B | 8 steer | 9 done | 10 N | 11 P
	for _, test := range []struct {
		name      string
		continued bool
		want      promptcache.RequestLayout
	}{
		{"steering message", true, promptcache.RequestLayout{
			SystemInputIndex: 0, CompactionEndInputIndex: 3, HistoryEndInputIndex: 9,
			Turns:              []promptcache.TurnSpan{{StartInputIndex: 4, EndInputIndex: 9}},
			ActiveTurnStepEnds: []int{8, 9},
			AllStepEnds:        []int{4, 8, 9},
		}},
		{"new turn", false, promptcache.RequestLayout{
			SystemInputIndex: 0, CompactionEndInputIndex: 3, HistoryEndInputIndex: 9,
			Turns:              []promptcache.TurnSpan{{StartInputIndex: 4, EndInputIndex: 6}, {StartInputIndex: 8, EndInputIndex: 9}},
			ActiveTurnStepEnds: []int{9},
			AllStepEnds:        []int{4, 6, 8, 9},
		}},
	} {
		history, historyLayout := layoutHistory(test.continued)
		request, layout, err := BuildRequestWithLayout(settings, history, historyLayout, nil, layoutBlocks)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(inputRoles(t, request), " | "), "developer:sys | user:c0 | developer:A | assistant:c1 | user:q |  |  | user:B | user:steer | assistant:done | developer:N | system:P"; got != want {
			t.Fatalf("%s: input order\n got: %s\nwant: %s", test.name, got, want)
		}
		if !reflect.DeepEqual(layout, test.want) {
			t.Fatalf("%s: layout = %+v, want %+v", test.name, layout, test.want)
		}
	}
}

func TestBuildRequestWithLayoutOfAHeadlessTurnAndOfACompactedHistory(t *testing.T) {
	settings := ModelSettings{Model: "gpt-test"}
	history := [][]byte{userItem("c0"), layoutOutputItem, assistantItem("done")}
	kinds := []promptcache.ItemKind{layoutUser, layoutTool, layoutOther}
	_, layout, err := BuildRequestWithLayout(settings, history, transcript.HistoryLayout{CompactionItemCount: 1, Continued: make([]bool, 3), Kinds: kinds}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := promptcache.RequestLayout{
		SystemInputIndex: -1, CompactionEndInputIndex: 0, HistoryEndInputIndex: 2,
		Turns:              []promptcache.TurnSpan{{StartInputIndex: 1, EndInputIndex: 2}},
		ActiveTurnStepEnds: []int{1, 2},
		AllStepEnds:        []int{1, 2},
	}
	if !reflect.DeepEqual(layout, want) {
		t.Fatalf("headless layout = %+v, want %+v", layout, want)
	}

	// Everything compacted: the compaction prefix ends where the history does, with no turn.
	_, layout, err = BuildRequestWithLayout(settings, history, transcript.HistoryLayout{CompactionItemCount: 3, Continued: make([]bool, 3), Kinds: kinds}, nil, []StateContextPrompt{{Role: "developer", Text: "N", After: 3}})
	if err != nil {
		t.Fatal(err)
	}
	want = promptcache.RequestLayout{SystemInputIndex: -1, CompactionEndInputIndex: 2, HistoryEndInputIndex: 2}
	if !reflect.DeepEqual(layout, want) {
		t.Fatalf("compacted layout = %+v, want %+v", layout, want)
	}

	// A layout that does not describe the history places nothing.
	_, layout, err = BuildRequestWithLayout(settings, history, transcript.HistoryLayout{Continued: make([]bool, 2), Kinds: kinds[:2]}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(layout, unknownRequestLayout) {
		t.Fatalf("mismatched layout = %+v", layout)
	}
}

// layoutRecorder records the layout each provider request's context carries.
type layoutRecorder struct {
	inner   responses.Streamer
	layouts []promptcache.RequestLayout
	missing int
}

func (r *layoutRecorder) Stream(ctx context.Context, request json.RawMessage, handle responses.EventHandler) error {
	layout, ok := promptcache.RequestLayoutFrom(ctx)
	if !ok {
		r.missing++
	}
	r.layouts = append(r.layouts, layout)
	return r.inner.Stream(ctx, request, handle)
}

// checkRoundLayout fails unless layout describes request as a Runner round: the last
// history item is the last input item that is not a state block (stateTexts), every turn
// opens at a user message, and the last step ends the history.
func checkRoundLayout(t *testing.T, request string, layout promptcache.RequestLayout, stateTexts ...string) {
	t.Helper()
	var body struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal([]byte(request), &body); err != nil {
		t.Fatal(err)
	}
	historyEnd := len(body.Input) - 1
	for historyEnd >= 0 && isStateBlock(body.Input[historyEnd], stateTexts) {
		historyEnd--
	}
	if !layout.ActiveRun || layout.HistoryEndInputIndex != historyEnd {
		t.Fatalf("layout %+v does not end at input %d of %s", layout, historyEnd, request)
	}
	if len(layout.Turns) == 0 {
		// A compaction keeps the run's turn in the compaction prefix: no turn follows it.
		if layout.CompactionEndInputIndex != historyEnd || len(layout.ActiveTurnStepEnds) != 0 {
			t.Fatalf("layout %+v has no turn after the compaction prefix of %s", layout, request)
		}
		return
	}
	for index, turn := range layout.Turns {
		if index == 0 && turn.StartInputIndex == layout.CompactionEndInputIndex+1 {
			continue // possibly headless
		}
		if !strings.HasPrefix(string(body.Input[turn.StartInputIndex]), userItemJSON) {
			t.Fatalf("turn %d opens at %s", index, body.Input[turn.StartInputIndex])
		}
	}
	lastTurn := layout.Turns[len(layout.Turns)-1]
	onlyOpener := true
	for i := lastTurn.StartInputIndex; i <= historyEnd; i++ {
		if isStateBlock(body.Input[i], stateTexts) {
			continue
		}
		if !strings.HasPrefix(string(body.Input[i]), userItemJSON) {
			onlyOpener = false
			break
		}
	}
	if onlyOpener {
		if len(layout.ActiveTurnStepEnds) != 0 {
			t.Fatalf("round with only opening user message has step ends %v", layout.ActiveTurnStepEnds)
		}
		return
	}
	if steps := layout.ActiveTurnStepEnds; len(steps) == 0 || steps[len(steps)-1] != historyEnd {
		t.Fatalf("step ends %v do not end the history at %d", steps, historyEnd)
	}
}

func isStateBlock(item json.RawMessage, texts []string) bool {
	for _, text := range texts {
		if strings.Contains(string(item), `"text":"`+text+`"`) {
			return true
		}
	}
	return false
}

func TestRunAttachesTheLayoutOfEachRoundRequest(t *testing.T) {
	store, journal, _ := newAutomaticCompactionStore(t, "")
	appendOlderCompactionTurn(t, store, journal)
	recorder := &layoutRecorder{inner: &scriptedStreamer{rounds: [][]responses.Event{tokenRound(0, 1, ""), tokenRound(1, 0, "")}}}
	runner, err := NewRunner(store, recorder, ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{
		ToolCatalog: newLookupCatalog(t), MaxToolRounds: 8,
		StateContext: []StateContextPrompt{{Role: "developer", Text: "STATE", After: 1}},
		Notes:        []StateContextPrompt{{Role: "developer", Text: "NOTE"}},
		PlanPrompt:   StateContextPrompt{Role: "system", Text: "PLAN"},
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	requests := recorder.inner.(*scriptedStreamer).requests
	if len(requests) != 2 || recorder.missing != 0 {
		t.Fatalf("requests = %d, without a layout = %d", len(requests), recorder.missing)
	}
	for index, request := range requests {
		checkRoundLayout(t, request, recorder.layouts[index], "NOTE", "PLAN")
	}
	// Round 1 has only the opening user message of turn 2: ActiveTurnStepEnds is empty, while AllStepEnds includes both turn openers.
	if len(recorder.layouts[0].ActiveTurnStepEnds) != 0 || !reflect.DeepEqual(recorder.layouts[0].AllStepEnds, []int{1, 4}) {
		t.Fatalf("first round step ends = %v / all = %v", recorder.layouts[0].ActiveTurnStepEnds, recorder.layouts[0].AllStepEnds)
	}
	// input[]: 0 sys | 1 older | 2 STATE | 3 older answer | 4 new request | 5 call | 6 output | 7 NOTE | 8 PLAN
	want := promptcache.RequestLayout{
		SystemInputIndex: 0, CompactionEndInputIndex: -1, HistoryEndInputIndex: 6,
		Turns:              []promptcache.TurnSpan{{StartInputIndex: 1, EndInputIndex: 3}, {StartInputIndex: 4, EndInputIndex: 6}},
		ActiveTurnStepEnds: []int{6},
		AllStepEnds:        []int{1, 4, 6},
		ActiveRun:          true,
	}
	if !reflect.DeepEqual(recorder.layouts[1], want) {
		t.Fatalf("second round layout = %+v, want %+v", recorder.layouts[1], want)
	}
}

func TestRunAttachesTheLayoutOfTheOverflowCompactionRetry(t *testing.T) {
	store, journal, _ := newAutomaticCompactionStore(t, "")
	appendOlderCompactionTurn(t, store, journal)
	streamer := &scriptedStreamer{errs: []error{errOverflow}, rounds: [][]responses.Event{nil, finalAnswerRound("recovered", 10)}}
	recorder := &layoutRecorder{inner: streamer}
	runner, err := NewRunner(store, recorder, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	var calls []overflowCall
	if _, err := runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{
		AutomaticCompaction: overflowCompaction(true, 1, &calls),
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(streamer.requests) != 2 || recorder.missing != 0 || len(calls) != 1 || !calls[0].compacted {
		t.Fatalf("requests = %d, without a layout = %d, overflow calls = %+v", len(streamer.requests), recorder.missing, calls)
	}
	for index, request := range streamer.requests {
		checkRoundLayout(t, request, recorder.layouts[index])
	}
	// Before: two turns and no compaction. After: the overflow compaction kept the run's turn
	// in the compaction prefix, so the retry's history is the prefix alone.
	if len(recorder.layouts[0].Turns) != 2 || recorder.layouts[0].CompactionEndInputIndex != -1 ||
		len(recorder.layouts[1].Turns) != 0 || recorder.layouts[1].CompactionEndInputIndex != 0 {
		t.Fatalf("layouts before and after the compaction = %+v, %+v", recorder.layouts[0], recorder.layouts[1])
	}
}

func TestRunAttachesTheLayoutOfTheToolOutputCutRetry(t *testing.T) {
	store, _, _ := newAutomaticCompactionStore(t, "")
	streamer := &scriptedStreamer{
		errs:   []error{nil, errOverflow},
		rounds: [][]responses.Event{tokenRound(0, 1, ""), nil, tokenRound(1, 1, ""), finalAnswerRound("recovered", 10)},
	}
	recorder := &layoutRecorder{inner: streamer}
	runner, err := NewRunner(store, recorder, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	var compactions []overflowCall
	var cuts []cutCall
	if _, err := runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{
		ToolCatalog: bigOutputCatalog(t), MaxToolRounds: 8, AutomaticCompaction: cutOverflowSettings(1, 1000, &compactions, &cuts),
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(streamer.requests) != 4 || recorder.missing != 0 || len(cuts) != 1 {
		t.Fatalf("requests = %d, without a layout = %d, cuts = %+v", len(streamer.requests), recorder.missing, cuts)
	}
	for index, request := range streamer.requests {
		checkRoundLayout(t, request, recorder.layouts[index])
	}
	// The cut retry is the refused request with its outputs cut: the same places.
	if !reflect.DeepEqual(recorder.layouts[1], recorder.layouts[2]) || !strings.Contains(streamer.requests[2], "left out of the request") {
		t.Fatalf("cut retry layout = %+v, refused request layout = %+v", recorder.layouts[2], recorder.layouts[1])
	}
}

// BenchmarkBuildRequestWithLayout is BenchmarkBuildRequestWithLargeHistory with and without
// the history layout: the layout is the only difference.
func BenchmarkBuildRequestWithLayout(b *testing.B) {
	text := strings.Repeat("x", 1500)
	history := make([][]byte, 2000)
	historyLayout := transcript.HistoryLayout{Continued: make([]bool, len(history)), Kinds: make([]promptcache.ItemKind, len(history))}
	for index := range history {
		if index%2 == 0 {
			history[index] = userItem(text)
			historyLayout.Kinds[index] = layoutUser
		} else {
			history[index] = assistantItem(text)
		}
	}
	settings := ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "benchmark prompt"}
	for _, mode := range []string{"state-context", "layout"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				var err error
				if mode == "layout" {
					_, _, err = BuildRequestWithLayout(settings, history, historyLayout, nil, nil)
				} else {
					_, err = BuildRequestWithStateContext(settings, history, nil, nil)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
