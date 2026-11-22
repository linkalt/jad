package geminiadapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// streamEvent is one event the assembler sent, as JSON.
type streamEvent struct {
	kind   string
	fields map[string]any
}

// streamRecorder records the events of a streamItems; failAt > 0 makes that event (by
// number, from 1) fail with errSink.
type streamRecorder struct {
	events []streamEvent
	calls  int
	failAt int
}

var errSink = errors.New("sink failed")

func (r *streamRecorder) sink(kind string, fields map[string]any) error {
	r.calls++
	if r.failAt > 0 && r.calls >= r.failAt {
		return errSink
	}
	encoded, err := marshalJSON(fields)
	if err != nil {
		return err
	}
	value, _ := decodeValue(encoded)
	r.events = append(r.events, streamEvent{kind: kind, fields: value.(map[string]any)})
	return nil
}

func (r *streamRecorder) kinds() []string {
	var kinds []string
	for _, event := range r.events {
		kinds = append(kinds, event.kind)
	}
	return kinds
}

// newRecorded is a streamItems for request whose events go to a new recorder.
func newRecorded(request *Request) (*streamItems, *streamRecorder) {
	recorder := &streamRecorder{}
	return newStreamItems(request, "resp_int_1", recorder.sink), recorder
}

// feed passes events (JSON objects with event_type) to items and returns the first error.
func feed(t *testing.T, items *streamItems, events ...string) error {
	t.Helper()
	for _, event := range events {
		fields, err := decodeObject([]byte(event))
		if err != nil {
			t.Fatalf("bad test event %s: %v", event, err)
		}
		var kind string
		_ = json.Unmarshal(fields["event_type"], &kind)
		switch kind {
		case "step.start":
			err = items.start(fields)
		case "step.delta":
			err = items.delta(fields)
		case "step.stop":
			err = items.stop(fields)
		default:
			t.Fatalf("bad test event type %q", kind)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func mustFeed(t *testing.T, items *streamItems, events ...string) {
	t.Helper()
	if err := feed(t, items, events...); err != nil {
		t.Fatalf("feed: %v", err)
	}
}

func startEvent(index int, step string) string {
	return fmt.Sprintf(`{"event_type":"step.start","index":%d,"step":%s}`, index, step)
}

func deltaEvent(index int, delta string) string {
	return fmt.Sprintf(`{"event_type":"step.delta","index":%d,"delta":%s}`, index, delta)
}

func stopEvent(index int) string {
	return fmt.Sprintf(`{"event_type":"step.stop","index":%d,"usage":{"total_tokens":5}}`, index)
}

func textDelta(index int, text string) string {
	return deltaEvent(index, `{"type":"text","text":`+string(mustJSONString(text))+`}`)
}

func argumentsDelta(index int, fragment string) string {
	return deltaEvent(index, `{"type":"arguments_delta","arguments":`+string(mustJSONString(fragment))+`}`)
}

func mustJSONString(text string) []byte {
	encoded, _ := marshalJSON(text)
	return encoded
}

// finished runs finish and fails the test on an error.
func finished(t *testing.T, items *streamItems) []OutputItem {
	t.Helper()
	output, _, err := items.finish()
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	return output
}

// checkLifecycle checks the events of every output item: output_item.added first, with
// the item id of the snapshot; parts and summaries opened before their text and closed
// once; deltas that add up to the text and arguments of the one output_item.done, which
// is the item's last event and equals the finished item.
func checkLifecycle(t *testing.T, events []streamEvent, items []OutputItem) {
	t.Helper()
	type state struct {
		added, done bool
		text        map[int]string
		openParts   map[int]bool
		arguments   string
		argsDone    bool
		summaries   int
	}
	states := map[int]*state{}
	for position, event := range events {
		index := int(numberField(t, event.fields["output_index"]))
		current := states[index]
		if event.kind == "response.output_item.added" {
			if current != nil {
				t.Fatalf("event %d: item %d added twice", position, index)
			}
			states[index] = &state{added: true, text: map[int]string{}, openParts: map[int]bool{}}
			item := event.fields["item"].(map[string]any)
			if index >= len(items) || item["id"] != items[index].ID {
				t.Fatalf("event %d: added item %v, want id of output %d", position, item, index)
			}
			continue
		}
		if current == nil || current.done {
			t.Fatalf("event %d %s for item %d outside its lifecycle", position, event.kind, index)
		}
		if id, ok := event.fields["item_id"]; ok && id != items[index].ID {
			t.Fatalf("event %d: item_id %v, want %s", position, id, items[index].ID)
		}
		part := int(numberField(t, event.fields["content_index"]))
		switch event.kind {
		case "response.content_part.added":
			if current.openParts[part] || part != len(current.text) {
				t.Fatalf("event %d: part %d added out of order", position, part)
			}
			current.openParts[part], current.text[part] = true, ""
		case "response.output_text.delta":
			if !current.openParts[part] {
				t.Fatalf("event %d: delta for part %d that is not open", position, part)
			}
			current.text[part] += event.fields["delta"].(string)
		case "response.output_text.done":
			if event.fields["text"] != current.text[part] {
				t.Fatalf("event %d: text done %q, deltas %q", position, event.fields["text"], current.text[part])
			}
		case "response.content_part.done":
			if !current.openParts[part] {
				t.Fatalf("event %d: part %d done twice", position, part)
			}
			current.openParts[part] = false
		case "response.function_call_arguments.delta":
			current.arguments += event.fields["delta"].(string)
		case "response.function_call_arguments.done":
			if current.argsDone {
				t.Fatalf("event %d: arguments done twice", position)
			}
			current.argsDone = true
			if want := event.fields["arguments"].(string); want != "{}" || current.arguments != "" {
				sameJSON(t, []byte(current.arguments), want)
			}
		case "response.reasoning_summary_part.added":
			if int(numberField(t, event.fields["summary_index"])) != current.summaries {
				t.Fatalf("event %d: summary part out of order", position)
			}
			current.summaries++
		case "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_summary_part.done":
		case "response.output_item.done":
			current.done = true
			for part, open := range current.openParts {
				if open {
					t.Fatalf("event %d: item %d done with part %d open", position, index, part)
				}
			}
			encoded, _ := json.Marshal(items[index])
			got, _ := json.Marshal(event.fields["item"])
			sameJSON(t, got, string(encoded))
			if items[index].Type == itemFunctionCall && !current.argsDone {
				t.Fatalf("event %d: call done without arguments done", position)
			}
		default:
			t.Fatalf("event %d: unexpected %s", position, event.kind)
		}
	}
	for index := range items {
		if states[index] == nil || !states[index].done {
			t.Errorf("item %d has no output_item.done", index)
		}
	}
}

func numberField(t *testing.T, value any) int64 {
	t.Helper()
	if value == nil {
		return -1
	}
	number, err := value.(json.Number).Int64()
	if err != nil {
		t.Fatal(err)
	}
	return number
}

// sameAsJSON checks that the streamed items equal the items convertOutput makes of the
// same steps given whole.
func sameAsJSON(t *testing.T, request *Request, got []OutputItem, steps string) {
	t.Helper()
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(steps), &raw); err != nil {
		t.Fatal(err)
	}
	want, _, err := convertOutput("resp_int_1", request.Steps, raw)
	if err != nil {
		t.Fatalf("convertOutput: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stream items\n%+v\nJSON items\n%+v", got, want)
	}
}

func TestStreamItemsInterleavedSteps(t *testing.T) {
	request := firstTurn(t)
	items, recorder := newRecorded(request)
	mustFeed(t, items,
		startEvent(0, `{"type":"thought"}`),
		startEvent(1, `{"type":"model_output"}`),
		startEvent(2, `{"type":"function_call","id":"call_a","name":"get_weather","arguments":{}}`),
		startEvent(3, `{"type":"function_call","id":"call_b","name":"get_time"}`),
		textDelta(1, "Hel"),
		argumentsDelta(2, `{"city":`),
		deltaEvent(0, `{"type":"thought_summary","content":{"type":"text","text":"check both"}}`),
		argumentsDelta(3, `{}`),
		textDelta(1, "lo"),
		deltaEvent(1, `{"type":"text_annotation_delta","annotations":[{"type":"url_citation"}]}`),
		argumentsDelta(2, ` "Paris"}`),
		deltaEvent(0, `{"type":"thought_signature","signature":"c2lnLTE="}`),
	)
	// Text is out before any step stops.
	if kinds := strings.Join(recorder.kinds(), " "); !strings.Contains(kinds, "response.output_text.delta") || strings.Contains(kinds, "output_item.done") {
		t.Fatalf("before the stops: %s", kinds)
	}
	mustFeed(t, items, stopEvent(3), stopEvent(2), stopEvent(1), stopEvent(0))
	output := finished(t, items)
	checkLifecycle(t, recorder.events, output)
	sameAsJSON(t, request, output, `[
		{"type":"thought","signature":"c2lnLTE=","summary":[{"type":"text","text":"check both"}]},
		{"type":"model_output","content":[{"type":"text","text":"Hello"}]},
		{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"city":"Paris"}},
		{"type":"function_call","id":"call_b","name":"get_time","arguments":{}}]`)
	// The done events come in stop order, each item at its own output index.
	var doneOrder []int64
	for _, event := range recorder.events {
		if event.kind == "response.output_item.done" {
			doneOrder = append(doneOrder, numberField(t, event.fields["output_index"]))
		}
	}
	if !reflect.DeepEqual(doneOrder, []int64{3, 2, 1, 0}) {
		t.Errorf("done order %v", doneOrder)
	}
	if output[2].ID != "fc_int_1_2" || output[2].CallID != "call_a" || output[3].Arguments != "{}" {
		t.Errorf("calls %+v %+v", output[2], output[3])
	}
	// The signature that came after the summary is replayed with it.
	if steps := replayThoughtSteps(output[0].EncryptedContent); len(steps) != 1 || steps[0].Signature != "c2lnLTE=" || steps[0].Summary[0].Text != "check both" {
		t.Errorf("replay %+v", steps)
	}
}

func TestStreamItemsArguments(t *testing.T) {
	big := `{"n":12345678901234567890123,"f":0.1000000000000000055511151231257827,"s":"` + strings.Repeat("x", 70000) + `"}`
	for name, test := range map[string]struct {
		events []string
		want   string
		deltas []string
	}{
		"whole start": {
			events: []string{startEvent(0, `{"type":"function_call","id":"c","name":"get_time","arguments":`+big+`}`), stopEvent(0)},
			want:   big, deltas: []string{mustCompact(big)},
		},
		"fragments after {}": {
			events: []string{startEvent(0, `{"type":"function_call","id":"c","name":"get_time","arguments":{}}`),
				argumentsDelta(0, big[:20]), argumentsDelta(0, ""), argumentsDelta(0, big[20:]), stopEvent(0)},
			want: big, deltas: []string{big[:20], big[20:]},
		},
		"fragments equal to the start": {
			events: []string{startEvent(0, `{"type":"function_call","id":"c","name":"get_time","arguments":{"a":1}}`),
				argumentsDelta(0, `{"a":1.0}`), stopEvent(0)},
			want: `{"a":1.0}`, deltas: []string{`{"a":1.0}`},
		},
		"whole start, empty fragment": {
			events: []string{startEvent(0, `{"type":"function_call","id":"c","name":"get_time","arguments":{"a":1}}`),
				argumentsDelta(0, ""), stopEvent(0)},
			want: `{"a":1}`, deltas: []string{`{"a":1}`},
		},
		"empty start": {
			events: []string{startEvent(0, `{"type":"function_call","id":"c","name":"get_time","arguments":{}}`), stopEvent(0)},
			want:   `{}`,
		},
	} {
		items, recorder := newRecorded(firstTurn(t))
		mustFeed(t, items, test.events...)
		output := finished(t, items)
		checkLifecycle(t, recorder.events, output)
		if output[0].Arguments != mustCompact(test.want) {
			t.Errorf("%s: arguments %.80s", name, output[0].Arguments)
		}
		var deltas []string
		for _, event := range recorder.events {
			if event.kind == "response.function_call_arguments.delta" {
				deltas = append(deltas, event.fields["delta"].(string))
			}
		}
		if !reflect.DeepEqual(deltas, test.deltas) {
			t.Errorf("%s: %d deltas, want %d", name, len(deltas), len(test.deltas))
		}
	}
}

func mustCompact(raw string) string {
	compact, err := compactJSON([]byte(raw))
	if err != nil {
		panic(err)
	}
	return string(compact)
}

func TestStreamItemsSummaryParts(t *testing.T) {
	items, recorder := newRecorded(firstTurn(t))
	mustFeed(t, items,
		startEvent(0, `{"type":"thought","summary":[{"type":"text","text":"first"},{"type":"text","text":""}]}`),
		deltaEvent(0, `{"type":"thought_summary","content":{"type":"text","text":"second"}}`),
		deltaEvent(0, `{"type":"thought_summary","content":{"type":"text","text":""}}`),
		deltaEvent(0, `{"type":"thought_signature","signature":"sig"}`),
		deltaEvent(0, `{"type":"thought_signature","signature":"sig"}`),
		stopEvent(0),
		startEvent(1, `{"type":"thought","summary":[{"type":"text","text":"unsigned"}]}`),
		stopEvent(1),
	)
	output := finished(t, items)
	checkLifecycle(t, recorder.events, output)
	if len(output[0].Summary) != 2 || output[0].Summary[1].Text != "second" {
		t.Errorf("summary %+v", output[0].Summary)
	}
	thoughts, ok := DecodeThoughts(output[0].EncryptedContent)
	if !ok || thoughts[0].Signature != "sig" || len(thoughts[0].Summary) != 2 {
		t.Errorf("thoughts %+v", thoughts)
	}
	if output[1].EncryptedContent != "" {
		t.Errorf("unsigned thought has encrypted content")
	}
}

// historyRequest has a whole tool round as its input.
func historyRequest(t *testing.T) *Request {
	return translate(t, defaultConfig(), `{"model":"m","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}],"input":[
		{"role":"user","content":"weather?"},
		{"type":"reasoning","encrypted_content":`+string(mustJSON(t, EncodeThoughts([]Thought{{Signature: "s1"}})))+`},
		{"type":"function_call","call_id":"call_a","name":"get_weather","arguments":"{\"t\":1.0}"},
		{"type":"function_call_output","call_id":"call_a","output":"sunny"}]}`)
}

var historyEcho = []string{
	startEvent(0, `{"type":"user_input","content":[{"type":"text","text":"weather"}]}`),
	textDelta(0, "?"),
	startEvent(1, `{"type":"thought","signature":"s1"}`),
	stopEvent(0),
	stopEvent(1),
	startEvent(2, `{"type":"function_call","id":"call_a","name":"get_weather","arguments":{}}`),
	argumentsDelta(2, `{"t":10e-1}`),
	stopEvent(2),
	startEvent(3, `{"type":"function_result","call_id":"call_a"}`),
	deltaEvent(3, `{"type":"function_result","name":"get_weather","result":"sunny"}`),
	stopEvent(3),
}

func TestStreamItemsSkipsEcho(t *testing.T) {
	request := historyRequest(t)
	items, recorder := newRecorded(request)
	mustFeed(t, items, historyEcho...)
	if len(recorder.events) != 0 {
		t.Fatalf("echo sent %v", recorder.kinds())
	}
	mustFeed(t, items, startEvent(4, `{"type":"model_output"}`), textDelta(4, "Sunny."))
	if len(recorder.events) != 3 {
		t.Fatalf("new output before its stop: %v", recorder.kinds())
	}
	mustFeed(t, items, stopEvent(4))
	output := finished(t, items)
	checkLifecycle(t, recorder.events, output)
	if len(output) != 1 || output[0].ID != "msg_int_1_0" || output[0].Content[0].Text != "Sunny." {
		t.Errorf("output %+v", output)
	}
	sameAsJSON(t, request, output, `[
		{"type":"user_input","content":[{"type":"text","text":"weather?"}]},
		{"type":"thought","signature":"s1"},
		{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"t":10e-1}},
		{"type":"function_result","call_id":"call_a","name":"get_weather","result":"sunny"},
		{"type":"model_output","content":[{"type":"text","text":"Sunny."}]}]`)

	// Output alone to the same input is sent at once, step by step.
	items, recorder = newRecorded(request)
	mustFeed(t, items, startEvent(7, `{"type":"model_output","content":[{"type":"text","text":"Hi"}]}`))
	if got := recorder.kinds(); len(got) != 3 || got[2] != "response.output_text.delta" {
		t.Errorf("output-only start: %v", got)
	}

	// The echo of only part of the input, or of a changed input, is refused.
	for name, events := range map[string][]string{
		"partial":       append(append([]string{}, historyEcho[:5]...), startEvent(2, `{"type":"model_output"}`)),
		"partial end":   historyEcho[:5],
		"changed input": {startEvent(0, `{"type":"user_input","content":[{"type":"text","text":"weather!"}]}`), stopEvent(0)},
		"changed call":  append(append([]string{}, historyEcho[:6]...), argumentsDelta(2, `{"t":2}`), stopEvent(2), startEvent(3, `{"type":"model_output"}`)),
		"extra result":  append(append([]string{}, historyEcho[:9]...), deltaEvent(3, `{"type":"function_result","result":"sunny","name":"x"}`), stopEvent(3), startEvent(4, `{"type":"model_output"}`)),
	} {
		items, recorder := newRecorded(request)
		err := feed(t, items, events...)
		if err == nil {
			_, _, err = items.finish()
		}
		var outputErr *OutputError
		if !errors.As(err, &outputErr) || strings.Contains(err.Error(), "weather") || strings.Contains(err.Error(), "sunny") {
			t.Errorf("%s: error %v", name, err)
		}
		if name != "changed input" && len(recorder.events) != 0 {
			t.Errorf("%s: sent %v", name, recorder.kinds())
		}
	}
}

func TestStreamItemsHoldsPossibleEcho(t *testing.T) {
	// The input starts with an assistant message, so model output may be its echo.
	request := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"assistant","content":"Hi"},{"role":"user","content":"q"}]}`)
	items, recorder := newRecorded(request)
	mustFeed(t, items,
		startEvent(0, `{"type":"model_output","content":[{"type":"text","text":"Hel"}]}`),
		startEvent(1, `{"type":"thought","summary":[{"type":"text","text":"s"}]}`),
		textDelta(0, "lo"),
	)
	if len(recorder.events) != 0 {
		t.Fatalf("held steps sent %v", recorder.kinds())
	}
	mustFeed(t, items, stopEvent(0), deltaEvent(1, `{"type":"thought_signature","signature":"g"}`), stopEvent(1))
	output := finished(t, items)
	checkLifecycle(t, recorder.events, output)
	sameAsJSON(t, request, output, `[{"type":"model_output","content":[{"type":"text","text":"Hello"}]},{"type":"thought","signature":"g","summary":[{"type":"text","text":"s"}]}]`)

	// An echo of model steps alone cannot be told from output.
	items, _ = newRecorded(translate(t, defaultConfig(), `{"model":"m","input":[{"role":"assistant","content":"Hi"}]}`))
	mustFeed(t, items, startEvent(0, `{"type":"model_output","content":[{"type":"text","text":"Hi"}]}`), stopEvent(0))
	if _, _, err := items.finish(); err == nil || !strings.Contains(err.Error(), "echo cannot be told") {
		t.Errorf("model-only echo: %v", err)
	}
}

func TestStreamItemsRefusesBadSequences(t *testing.T) {
	text := startEvent(0, `{"type":"model_output"}`)
	call := startEvent(0, `{"type":"function_call","id":"c","name":"get_time","arguments":{}}`)
	for name, test := range map[string]struct {
		events []string
		want   string
	}{
		"missing index":    {[]string{`{"event_type":"step.start","step":{"type":"model_output"}}`}, "no valid step index"},
		"negative index":   {[]string{startEvent(-1, `{"type":"model_output"}`)}, "no valid step index"},
		"huge index":       {[]string{`{"event_type":"step.start","index":2147483648,"step":{"type":"model_output"}}`}, "no valid step index"},
		"fraction index":   {[]string{`{"event_type":"step.start","index":1.5,"step":{"type":"model_output"}}`}, "no valid step index"},
		"string index":     {[]string{`{"event_type":"step.start","index":"1","step":{"type":"model_output"}}`}, "no valid step index"},
		"duplicate start":  {[]string{text, text}, "started twice"},
		"earlier start":    {[]string{startEvent(5, `{"type":"model_output"}`), text}, "started after step index 5"},
		"orphan delta":     {[]string{textDelta(0, "x")}, "not an open step"},
		"orphan stop":      {[]string{stopEvent(0)}, "not an open step"},
		"delta after stop": {[]string{text, stopEvent(0), textDelta(0, "x")}, "not an open step"},
		"stop twice":       {[]string{text, stopEvent(0), stopEvent(0)}, "not an open step"},
		"wrong delta":      {[]string{text, argumentsDelta(0, "{}")}, "does not belong"},
		"unknown delta":    {[]string{text, deltaEvent(0, `{"type":"image","data":"AAAA"}`)}, "does not belong"},
		"no delta":         {[]string{text, `{"event_type":"step.delta","index":0}`}, "no valid delta object"},
		"bad text":         {[]string{text, deltaEvent(0, `{"type":"text","text":1}`)}, "needs a string text"},
		"no step":          {[]string{`{"event_type":"step.start","index":0}`}, "no valid step object"},
		"hosted step":      {[]string{startEvent(0, `{"type":"google_search_call"}`)}, "is not supported"},
		"media output":     {[]string{startEvent(0, `{"type":"model_output","content":[{"type":"image","data":"AAAA"}]}`)}, "is not supported"},
		"input as output":  {[]string{startEvent(0, `{"type":"model_output"}`), stopEvent(0), startEvent(1, `{"type":"user_input"}`)}, "input, not model output"},
		"call without id":  {[]string{startEvent(0, `{"type":"function_call","name":"get_time","arguments":{}}`)}, "needs a string id"},
		"incomplete args":  {[]string{call, argumentsDelta(0, `{"a":`), stopEvent(0)}, "not a valid JSON object"},
		"array args":       {[]string{call, argumentsDelta(0, `[1]`), stopEvent(0)}, "needs an arguments object"},
		"nested duplicate": {[]string{call, argumentsDelta(0, `{"a":{"b":1,"b":2}}`), stopEvent(0)}, "without duplicate fields"},
		"conflicting args": {[]string{startEvent(0, `{"type":"function_call","id":"c","name":"get_time","arguments":{"a":1}}`), argumentsDelta(0, `{"a":2}`), stopEvent(0)}, "differ"},
		"no args":          {[]string{startEvent(0, `{"type":"function_call","id":"c","name":"get_time"}`), stopEvent(0)}, "needs an arguments object"},
		"repeated call":    {[]string{call, stopEvent(0), startEvent(1, `{"type":"function_call","id":"c","name":"get_time","arguments":{}}`)}, "not unique"},
		"two signatures":   {[]string{startEvent(0, `{"type":"thought","signature":"a"}`), deltaEvent(0, `{"type":"thought_signature","signature":"b"}`)}, "two different signatures"},
		"summary media":    {[]string{startEvent(0, `{"type":"thought"}`), deltaEvent(0, `{"type":"thought_summary","content":{"type":"image","data":"AAAA"}}`)}, "is not supported"},
		"not stopped":      {[]string{text, textDelta(0, "secret")}, "did not stop"},
	} {
		items, recorder := newRecorded(firstTurn(t))
		err := feed(t, items, test.events...)
		if err == nil {
			_, _, err = items.finish()
		}
		var outputErr *OutputError
		if !errors.As(err, &outputErr) || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %T %v, want *OutputError with %q", name, err, err, test.want)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "AAAA") {
			t.Errorf("%s: error repeats content: %v", name, err)
		}
		// The error stays; nothing more is sent.
		sent := len(recorder.events)
		if again := feed(t, items, startEvent(100, `{"type":"model_output","content":[{"type":"text","text":"x"}]}`)); again != err {
			t.Errorf("%s: after the error %v", name, again)
		}
		if _, _, again := items.finish(); again != err || len(recorder.events) != sent {
			t.Errorf("%s: finish after the error %v, %d events", name, again, len(recorder.events)-sent)
		}
		for _, event := range recorder.events {
			if event.kind == "response.output_item.done" && event.fields["item"].(map[string]any)["type"] == itemFunctionCall && strings.Contains(name, "args") {
				t.Errorf("%s: a call was finished", name)
			}
		}
	}

	// A call id of the request input is not a new call.
	items, _ := newRecorded(historyRequest(t))
	err := feed(t, items, startEvent(0, `{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"t":2}}`))
	if err == nil || !strings.Contains(err.Error(), "not unique") {
		t.Errorf("historical call id: %v", err)
	}
}

func TestStreamItemsLargestIndex(t *testing.T) {
	items, recorder := newRecorded(firstTurn(t))
	mustFeed(t, items, startEvent(2147483647, `{"type":"model_output","content":[{"type":"text","text":"x"}]}`), stopEvent(2147483647))
	output := finished(t, items)
	checkLifecycle(t, recorder.events, output)
	if len(output) != 1 || output[0].ID != "msg_int_1_0" {
		t.Errorf("output %+v", output)
	}
	if err := feed(t, items, startEvent(0, `{"type":"model_output"}`)); err == nil {
		t.Errorf("event after finish accepted")
	}
}

func TestStreamItemsSinkError(t *testing.T) {
	for failAt := 1; failAt <= 3; failAt++ {
		recorder := &streamRecorder{failAt: failAt}
		items := newStreamItems(firstTurn(t), "resp_int_1", recorder.sink)
		err := feed(t, items, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"), textDelta(0, "b"), stopEvent(0))
		if !errors.Is(err, errSink) {
			t.Fatalf("failAt %d: error %v", failAt, err)
		}
		calls := recorder.calls
		if again := feed(t, items, textDelta(0, "c")); !errors.Is(again, errSink) || recorder.calls != calls {
			t.Errorf("failAt %d: after the sink error %v, %d more calls", failAt, again, recorder.calls-calls)
		}
		if _, _, again := items.finish(); !errors.Is(again, errSink) {
			t.Errorf("failAt %d: finish %v", failAt, again)
		}
	}
}

// partEvents lists the content_part.added and output_text.delta events as
// "added:index" and "delta:index:text".
func partEvents(t *testing.T, events []streamEvent) []string {
	t.Helper()
	var got []string
	for _, event := range events {
		index := numberField(t, event.fields["content_index"])
		switch event.kind {
		case "response.content_part.added":
			got = append(got, fmt.Sprintf("added:%d", index))
		case "response.output_text.delta":
			got = append(got, fmt.Sprintf("delta:%d:%s", index, event.fields["delta"]))
		}
	}
	return got
}

func TestStreamItemsTextBlocks(t *testing.T) {
	for name, test := range map[string]struct {
		start  string
		deltas []string
		// before are the part events before the stop, held those of the step held back (its
		// text so far in one delta per part) when it differs; steps the same step whole.
		before, held []string
		steps        string
	}{
		"empty last block": {
			start: `[{"type":"text","text":"A"},{"type":"text","text":""}]`, deltas: []string{"B"},
			before: []string{"added:0", "delta:0:A", "added:1", "delta:1:B"},
			steps:  `[{"type":"text","text":"A"},{"type":"text","text":"B"}]`,
		},
		"empty blocks between": {
			start: `[{"type":"text","text":""},{"type":"text","text":"A"},{"type":"text","text":""},{"type":"text","text":""}]`, deltas: []string{"B", "C"},
			before: []string{"added:0", "delta:0:A", "added:1", "delta:1:B", "delta:1:C"},
			held:   []string{"added:0", "delta:0:A", "added:1", "delta:1:BC"},
			steps:  `[{"type":"text","text":""},{"type":"text","text":"A"},{"type":"text","text":""},{"type":"text","text":"BC"}]`,
		},
		"empty blocks only": {
			start: `[{"type":"text","text":""},{"type":"text","text":""}]`,
			steps: `[{"type":"text","text":""},{"type":"text","text":""}]`,
		},
		"last block extended": {
			start: `[{"type":"text","text":""},{"type":"text","text":"A"}]`, deltas: []string{"B"},
			before: []string{"added:0", "delta:0:A", "delta:0:B"},
			held:   []string{"added:0", "delta:0:AB"},
			steps:  `[{"type":"text","text":""},{"type":"text","text":"AB"}]`,
		},
		"no blocks": {
			deltas: []string{"A", "B"},
			before: []string{"added:0", "delta:0:A", "delta:0:B"},
			held:   []string{"added:0", "delta:0:AB"},
			steps:  `[{"type":"text","text":"AB"}]`,
		},
	} {
		start := `{"type":"model_output"}`
		if test.start != "" {
			start = `{"type":"model_output","content":` + test.start + `}`
		}
		events := []string{startEvent(0, start)}
		for _, text := range test.deltas {
			events = append(events, textDelta(0, text))
		}
		steps := `[{"type":"model_output","content":` + test.steps + `}]`

		// Live: every part is announced once, when its first text comes.
		request := firstTurn(t)
		items, recorder := newRecorded(request)
		mustFeed(t, items, events...)
		if got := partEvents(t, recorder.events); !reflect.DeepEqual(got, test.before) {
			t.Errorf("%s: before the stop %v, want %v", name, got, test.before)
		}
		mustFeed(t, items, stopEvent(0))
		output := finished(t, items)
		checkLifecycle(t, recorder.events, output)
		sameAsJSON(t, request, output, steps)

		// Held as a possible echo, then sent on as output: the same parts.
		request = translate(t, defaultConfig(), `{"model":"m","input":[{"role":"assistant","content":"Z"},{"role":"user","content":"q"}]}`)
		items, recorder = newRecorded(request)
		mustFeed(t, items, events...)
		if len(recorder.events) != 0 {
			t.Fatalf("%s: held step sent %v", name, recorder.kinds())
		}
		mustFeed(t, items, stopEvent(0))
		if test.held == nil {
			test.held = test.before
		}
		if got := partEvents(t, recorder.events); !reflect.DeepEqual(got, test.held) {
			t.Errorf("%s: held step parts %v, want %v", name, got, test.held)
		}
		output = finished(t, items)
		checkLifecycle(t, recorder.events, output)
		sameAsJSON(t, request, output, steps)
	}
}

// TestStreamItemsEchoAsSent compares a possible echo with the input as the API sends it,
// empty blocks included, as convertOutput does.
func TestStreamItemsEchoAsSent(t *testing.T) {
	signed := string(mustJSON(t, EncodeThoughts([]Thought{{Signature: "s1", Summary: []Content{{Type: "text", Text: "X"}}}})))
	withText := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"q"},{"role":"assistant","content":"A"}]}`)
	withThought := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"q"},{"type":"reasoning","encrypted_content":`+signed+`}]}`)
	withUserText := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"qx"},{"role":"assistant","content":"A"}]}`)
	user := startEvent(0, `{"type":"user_input","content":[{"type":"text","text":"q"}]}`)
	for name, test := range map[string]struct {
		request *Request
		events  []string
		steps   string // the same steps whole
	}{
		"text with an empty block": {
			request: withText,
			events:  []string{user, stopEvent(0), startEvent(1, `{"type":"model_output","content":[{"type":"text","text":"A"},{"type":"text","text":""}]}`), stopEvent(1)},
			steps:   `[{"type":"user_input","content":[{"type":"text","text":"q"}]},{"type":"model_output","content":[{"type":"text","text":"A"},{"type":"text","text":""}]}]`,
		},
		"text in two blocks": {
			request: withText,
			events: []string{user, stopEvent(0), startEvent(1, `{"type":"model_output","content":[{"type":"text","text":""},{"type":"text","text":""}]}`),
				textDelta(1, "A"), deltaEvent(1, `{"type":"text","text":""}`), stopEvent(1)},
			steps: `[{"type":"user_input","content":[{"type":"text","text":"q"}]},{"type":"model_output","content":[{"type":"text","text":""},{"type":"text","text":"A"}]}]`,
		},
		"summary with an empty block": {
			request: withThought,
			events:  []string{user, stopEvent(0), startEvent(1, `{"type":"thought","signature":"s1","summary":[{"type":"text","text":"X"},{"type":"text","text":""}]}`), stopEvent(1)},
			steps:   `[{"type":"user_input","content":[{"type":"text","text":"q"}]},{"type":"thought","signature":"s1","summary":[{"type":"text","text":"X"},{"type":"text","text":""}]}]`,
		},
		"summary delta with an empty block": {
			request: withThought,
			events: []string{user, stopEvent(0), startEvent(1, `{"type":"thought","signature":"s1"}`),
				deltaEvent(1, `{"type":"thought_summary","content":{"type":"text","text":"X"}}`),
				deltaEvent(1, `{"type":"thought_summary","content":{"type":"text","text":""}}`), stopEvent(1)},
			steps: `[{"type":"user_input","content":[{"type":"text","text":"q"}]},{"type":"thought","signature":"s1","summary":[{"type":"text","text":"X"},{"type":"text","text":""}]}]`,
		},
		"user text in two blocks": {
			request: withUserText,
			events: []string{startEvent(0, `{"type":"user_input","content":[{"type":"text","text":"q"},{"type":"text","text":""}]}`), textDelta(0, "x"), stopEvent(0),
				startEvent(1, `{"type":"model_output","content":[{"type":"text","text":"A"}]}`), stopEvent(1)},
			steps: `[{"type":"user_input","content":[{"type":"text","text":"q"},{"type":"text","text":"x"}]},{"type":"model_output","content":[{"type":"text","text":"A"}]}]`,
		},
	} {
		var raw []json.RawMessage
		if err := json.Unmarshal([]byte(test.steps), &raw); err != nil {
			t.Fatal(err)
		}
		if _, _, err := convertOutput("resp_int_1", test.request.Steps, raw); err == nil {
			t.Fatalf("%s: JSON accepts the steps", name)
		}
		items, recorder := newRecorded(test.request)
		err := feed(t, items, test.events...)
		if err == nil {
			_, _, err = items.finish()
		}
		var outputErr *OutputError
		if !errors.As(err, &outputErr) {
			t.Errorf("%s: error %v, events %v", name, err, recorder.kinds())
		}
	}

	// A true echo, also one rebuilt from deltas, is still skipped.
	for name, test := range map[string]struct {
		request *Request
		events  []string
	}{
		"text": {withText, []string{user, stopEvent(0), startEvent(1, `{"type":"model_output","content":[{"type":"text","text":""}]}`), textDelta(1, "A"), stopEvent(1)}},
		"summary": {withThought, []string{user, stopEvent(0), startEvent(1, `{"type":"thought","signature":"s1"}`),
			deltaEvent(1, `{"type":"thought_summary","content":{"type":"text","text":"X"}}`), stopEvent(1)}},
		"user text": {withUserText, []string{startEvent(0, `{"type":"user_input"}`), textDelta(0, "q"), textDelta(0, "x"), stopEvent(0),
			startEvent(1, `{"type":"model_output","content":[{"type":"text","text":"A","annotations":[]}]}`), stopEvent(1)}},
	} {
		items, recorder := newRecorded(test.request)
		mustFeed(t, items, append(test.events, startEvent(5, `{"type":"model_output","content":[{"type":"text","text":"new"}]}`), stopEvent(5))...)
		output := finished(t, items)
		checkLifecycle(t, recorder.events, output)
		if len(output) != 1 || output[0].Content[0].Text != "new" {
			t.Errorf("%s: output %+v", name, output)
		}
	}
}

func TestStreamItemsSinkErrorOnLaterPart(t *testing.T) {
	// The part that a text delta makes visible fails to be announced: nothing more is sent.
	recorder := &streamRecorder{failAt: 4}
	items := newStreamItems(firstTurn(t), "resp_int_1", recorder.sink)
	err := feed(t, items, startEvent(0, `{"type":"model_output","content":[{"type":"text","text":"A"},{"type":"text","text":""}]}`), textDelta(0, "B"))
	if !errors.Is(err, errSink) || recorder.calls != 4 || recorder.events[2].kind != "response.output_text.delta" {
		t.Fatalf("error %v after %d calls: %v", err, recorder.calls, recorder.kinds())
	}
	if again := feed(t, items, textDelta(0, "C"), stopEvent(0)); !errors.Is(again, errSink) || recorder.calls != 4 {
		t.Errorf("after the sink error %v, %d calls", again, recorder.calls)
	}
}
