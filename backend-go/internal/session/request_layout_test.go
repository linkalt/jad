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

// Trailing blocks as a run sends them: a note, an empty note (not sent) and the plan prompt.
var layoutBlocks = []PromptBlock{
	{Role: "developer", Text: "N"},
	{Role: "developer"},
	{Role: "system", Text: "P"},
}

func TestBuildRequestWithLayoutKeepsTheRequestBytes(t *testing.T) {
	history, historyLayout := layoutHistory(true)
	for _, settings := range []ModelSettings{
		{Model: "gpt-test"},
		{Model: "gpt-test", Request: json.RawMessage(`{"store":false,"prompt_cache_options":{"mode":"implicit"}}`), PromptRole: "developer", PromptText: "sys", PromptCacheKey: "k", HostedTools: []json.RawMessage{json.RawMessage(`{"type":"web_search"}`)}},
	} {
		tools := []json.RawMessage{json.RawMessage(`{"type":"function","name":"lookup"}`)}
		withoutBlocks, err := BuildRequestWithTools(settings, history, tools)
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			blocks []PromptBlock
			sent   bool
		}{{nil, false}, {[]PromptBlock{}, false}, {[]PromptBlock{{Role: "developer"}}, false}, {layoutBlocks, true}} {
			blocks := test.blocks
			want, _, err := BuildRequestWithLayout(settings, history, transcript.HistoryLayout{}, tools, blocks)
			if err != nil {
				t.Fatal(err)
			}
			// Without a block to send, the request is the one BuildRequestWithTools builds.
			if test.sent == bytes.Equal(want, withoutBlocks) {
				t.Fatalf("blocks %+v: request\n%s\nwithout blocks\n%s", blocks, want, withoutBlocks)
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

func TestBuildRequestWithLayoutPlacesTheTurnsBeforeTheTrailingBlocks(t *testing.T) {
	settings := ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "sys"}
	// input[]: 0 sys | 1 c0 | 2 c1 | 3 q | 4 call | 5 output | 6 steer | 7 done | 8 N | 9 P
	for _, test := range []struct {
		name      string
		continued bool
		want      promptcache.RequestLayout
	}{
		{"steering message", true, promptcache.RequestLayout{
			SystemInputIndex: 0, CompactionEndInputIndex: 2, HistoryEndInputIndex: 7,
			Turns:              []promptcache.TurnSpan{{StartInputIndex: 3, EndInputIndex: 7}},
			ActiveTurnStepEnds: []int{6, 7},
			AllStepEnds:        []int{3, 6, 7},
		}},
		{"new turn", false, promptcache.RequestLayout{
			SystemInputIndex: 0, CompactionEndInputIndex: 2, HistoryEndInputIndex: 7,
			Turns:              []promptcache.TurnSpan{{StartInputIndex: 3, EndInputIndex: 5}, {StartInputIndex: 6, EndInputIndex: 7}},
			ActiveTurnStepEnds: []int{7},
			AllStepEnds:        []int{3, 5, 6, 7},
		}},
	} {
		history, historyLayout := layoutHistory(test.continued)
		request, layout, err := BuildRequestWithLayout(settings, history, historyLayout, nil, layoutBlocks)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(inputRoles(t, request), " | "), "developer:sys | user:c0 | assistant:c1 | user:q |  |  | user:steer | assistant:done | developer:N | system:P"; got != want {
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
	_, layout, err = BuildRequestWithLayout(settings, history, transcript.HistoryLayout{CompactionItemCount: 3, Continued: make([]bool, 3), Kinds: kinds}, nil, []PromptBlock{{Role: "developer", Text: "N"}})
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

// Trailing blocks follow the history in order, one input_text message each (an empty one is
// skipped), with or without a history; the history items are sent as they are.
func TestBuildRequestWithLayoutSendsTrailingBlocksAfterTheHistory(t *testing.T) {
	settings := ModelSettings{Model: "gpt-test", PromptRole: "developer", PromptText: "sys"}
	blocks := []PromptBlock{{Role: "developer", Text: "N"}, {Role: "user"}, {Role: "system", Text: "P\nplan"}}
	const sys = `{"role":"developer","content":[{"type":"input_text","text":"sys"}]}`
	const trailing = `{"role":"developer","content":[{"type":"input_text","text":"N"}]},{"role":"system","content":[{"type":"input_text","text":"P\nplan"}]}`
	item := userItem("q")
	for _, test := range []struct {
		name    string
		history [][]byte
		input   string
		layout  promptcache.RequestLayout
	}{
		{"no history", nil, "[" + sys + "," + trailing + "]", promptcache.RequestLayout{SystemInputIndex: 0, CompactionEndInputIndex: -1, HistoryEndInputIndex: -1}},
		{"one turn", [][]byte{item}, "[" + sys + "," + string(item) + "," + trailing + "]", promptcache.RequestLayout{
			SystemInputIndex: 0, CompactionEndInputIndex: -1, HistoryEndInputIndex: 1,
			Turns:       []promptcache.TurnSpan{{StartInputIndex: 1, EndInputIndex: 1}},
			AllStepEnds: []int{1},
		}},
	} {
		historyLayout := transcript.HistoryLayout{Continued: make([]bool, len(test.history)), Kinds: make([]promptcache.ItemKind, len(test.history))}
		for index := range historyLayout.Kinds {
			historyLayout.Kinds[index] = layoutUser
		}
		request, layout, err := BuildRequestWithLayout(settings, test.history, historyLayout, nil, blocks)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(request, &body); err != nil {
			t.Fatal(err)
		}
		if string(body.Input) != test.input {
			t.Fatalf("%s: input\n got %s\nwant %s", test.name, body.Input, test.input)
		}
		if !reflect.DeepEqual(layout, test.layout) {
			t.Fatalf("%s: layout = %+v, want %+v", test.name, layout, test.layout)
		}
	}
}

func inputRoles(t *testing.T, requestBytes []byte) []string {
	t.Helper()
	var request struct {
		Input []struct {
			Role    string `json:"role"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"input"`
	}
	if err := json.Unmarshal(requestBytes, &request); err != nil {
		t.Fatal(err)
	}
	labels := make([]string, 0, len(request.Input))
	for _, item := range request.Input {
		label := item.Role
		if len(item.Content) > 0 {
			label += ":" + item.Content[0].Text
		}
		labels = append(labels, label)
	}
	return labels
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
// history item is the last input item that is not a trailing block (trailingTexts), every
// turn opens at a user message, and the last step ends the history.
func checkRoundLayout(t *testing.T, request string, layout promptcache.RequestLayout, trailingTexts ...string) {
	t.Helper()
	var body struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal([]byte(request), &body); err != nil {
		t.Fatal(err)
	}
	historyEnd := len(body.Input) - 1
	for historyEnd >= 0 && isTrailingBlock(body.Input[historyEnd], trailingTexts) {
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
		if isTrailingBlock(body.Input[i], trailingTexts) {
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

func isTrailingBlock(item json.RawMessage, texts []string) bool {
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
		Notes:      []PromptBlock{{Role: "developer", Text: "NOTE"}},
		PlanPrompt: PromptBlock{Role: "system", Text: "PLAN"},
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
	if len(recorder.layouts[0].ActiveTurnStepEnds) != 0 || !reflect.DeepEqual(recorder.layouts[0].AllStepEnds, []int{1, 3}) {
		t.Fatalf("first round step ends = %v / all = %v", recorder.layouts[0].ActiveTurnStepEnds, recorder.layouts[0].AllStepEnds)
	}
	// input[]: 0 sys | 1 older | 2 older answer | 3 new request | 4 call | 5 output | 6 NOTE | 7 PLAN
	want := promptcache.RequestLayout{
		SystemInputIndex: 0, CompactionEndInputIndex: -1, HistoryEndInputIndex: 5,
		Turns:              []promptcache.TurnSpan{{StartInputIndex: 1, EndInputIndex: 2}, {StartInputIndex: 3, EndInputIndex: 5}},
		ActiveTurnStepEnds: []int{5},
		AllStepEnds:        []int{1, 3, 5},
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
	for _, mode := range []string{"no-layout", "layout"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				var err error
				if mode == "layout" {
					_, _, err = BuildRequestWithLayout(settings, history, historyLayout, nil, nil)
				} else {
					_, err = BuildRequestWithTools(settings, history, nil)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
