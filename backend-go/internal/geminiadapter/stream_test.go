package geminiadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// frame is one upstream SSE event carrying event as data only.
func frame(event string) string { return "data: " + event + "\n\n" }

func frames(events ...string) string {
	var out strings.Builder
	for _, event := range events {
		out.WriteString(frame(event))
	}
	return out.String()
}

const createdEvent = `{"event_type":"interaction.created","interaction":{"id":"int_1","status":"in_progress","model":"gemini-2.5-pro","created":"2023-11-14T22:13:20Z"}}`

func completedEvent(interaction string) string {
	return `{"event_type":"interaction.completed","interaction":` + interaction + `}`
}

// downstream is the Responses stream a driver wrote: its events and whether it ended
// with [DONE] as the last frame.
type downstream struct {
	events []streamEvent
	done   bool
}

func parseDownstream(t *testing.T, body string) downstream {
	t.Helper()
	var out downstream
	for _, block := range strings.Split(body, "\n\n") {
		if block == "" {
			continue
		}
		if out.done {
			t.Fatalf("frame after [DONE]: %q", block)
		}
		if block == "data: [DONE]" {
			out.done = true
			continue
		}
		kind, data, ok := strings.Cut(block, "\ndata: ")
		kind, ok2 := strings.CutPrefix(kind, "event: ")
		if !ok || !ok2 {
			t.Fatalf("bad frame %q", block)
		}
		value, valid := decodeValue([]byte(data))
		fields, isObject := value.(map[string]any)
		if !valid || !isObject || fields["type"] != kind {
			t.Fatalf("bad event data %q", block)
		}
		if number := numberField(t, fields["sequence_number"]); number != int64(len(out.events)) {
			t.Fatalf("sequence_number %d at event %d", number, len(out.events))
		}
		delete(fields, "type")
		delete(fields, "sequence_number")
		out.events = append(out.events, streamEvent{kind: kind, fields: fields})
	}
	return out
}

func (d downstream) kinds() []string {
	var kinds []string
	for _, event := range d.events {
		kinds = append(kinds, event.kind)
	}
	return kinds
}

// terminals are the terminal events.
func (d downstream) terminals() []streamEvent {
	var found []streamEvent
	for _, event := range d.events {
		switch event.kind {
		case "response.completed", "response.incomplete", "response.failed":
			found = append(found, event)
		}
	}
	return found
}

// itemEvents are the events of the output items, for checkLifecycle.
func (d downstream) itemEvents() []streamEvent {
	var found []streamEvent
	for _, event := range d.events {
		if _, ok := event.fields["output_index"]; ok {
			found = append(found, event)
		}
	}
	return found
}

func runDriver(t *testing.T, request *Request, config *Config, body string) (streamOutcome, *httptest.ResponseRecorder, *streamDriver) {
	t.Helper()
	recorder := httptest.NewRecorder()
	driver := newStreamDriver(request, config, recorder, func() time.Time { return testNow })
	outcome := driver.run(context.Background(), strings.NewReader(body))
	return outcome, recorder, driver
}

// streamed runs a stream that must end with one terminal success event and returns it.
func streamed(t *testing.T, request *Request, body string) (downstream, map[string]any) {
	t.Helper()
	outcome, recorder, _ := runDriver(t, request, defaultConfig(), body)
	if !outcome.Committed || outcome.Failure != nil || outcome.Err != nil {
		t.Fatalf("outcome %+v (failure %+v)", outcome, outcome.Failure)
	}
	if recorder.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", recorder.Header().Get("Content-Type"))
	}
	out := parseDownstream(t, recorder.Body.String())
	terminals := out.terminals()
	kinds := out.kinds()
	if len(terminals) != 1 || !out.done || kinds[0] != "response.created" || kinds[1] != "response.in_progress" ||
		out.events[len(out.events)-1].kind != terminals[0].kind {
		t.Fatalf("events %v, done %v", kinds, out.done)
	}
	return out, terminals[0].fields["response"].(map[string]any)
}

// sameResponseOutput checks a terminal response against the JSON conversion of the same
// final interaction: id, status, output, usage and error alike.
func sameResponseOutput(t *testing.T, request *Request, got map[string]any, interaction string) {
	t.Helper()
	encoded, _ := json.Marshal(convertJSON(t, request, interaction))
	value, _ := decodeValue(encoded)
	want := value.(map[string]any)
	for _, name := range []string{"id", "status", "output", "usage", "error"} {
		gotJSON, _ := marshalJSON(got[name])
		wantJSON, _ := marshalJSON(want[name])
		sameJSON(t, gotJSON, string(wantJSON))
	}
}

// terminalItems are the output items of a terminal response, as OutputItems.
func terminalItems(t *testing.T, response map[string]any) []OutputItem {
	t.Helper()
	var items []OutputItem
	for _, raw := range response["output"].([]any) {
		item := raw.(map[string]any)
		output := OutputItem{Type: item["type"].(string), ID: item["id"].(string)}
		output.Status, _ = item["status"].(string)
		output.Role, _ = item["role"].(string)
		output.CallID, _ = item["call_id"].(string)
		output.Name, _ = item["name"].(string)
		output.Arguments, _ = item["arguments"].(string)
		output.EncryptedContent, _ = item["encrypted_content"].(string)
		for _, part := range asList(item["content"]) {
			output.Content = append(output.Content, OutputText{Text: part.(map[string]any)["text"].(string)})
		}
		for _, part := range asList(item["summary"]) {
			output.Summary = append(output.Summary, SummaryText{Text: part.(map[string]any)["text"].(string)})
		}
		// The done events carry the items as finished, before the status of the reply.
		if output.Type != itemReasoning {
			output.Status = statusCompleted
		}
		items = append(items, output)
	}
	return items
}

func asList(value any) []any {
	list, _ := value.([]any)
	return list
}

const interleaved = `[` +
	`{"type":"thought","signature":"c2lnLTE=","summary":[{"type":"text","text":"check both"}]},` +
	`{"type":"model_output","content":[{"type":"text","text":"Hello"}]},` +
	`{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"city":"Paris"}}]`

var interleavedEvents = []string{
	createdEvent,
	startEvent(0, `{"type":"thought"}`),
	startEvent(1, `{"type":"model_output"}`),
	startEvent(2, `{"type":"function_call","id":"call_a","name":"get_weather","arguments":{}}`),
	textDelta(1, "Hel"),
	argumentsDelta(2, `{"city":`),
	deltaEvent(0, `{"type":"thought_summary","content":{"type":"text","text":"check both"}}`),
	textDelta(1, "lo"),
	argumentsDelta(2, ` "Paris"}`),
	deltaEvent(0, `{"type":"thought_signature","signature":"c2lnLTE="}`),
	stopEvent(2), stopEvent(1), stopEvent(0),
}

func TestStreamSucceeds(t *testing.T) {
	usage := `"usage":{"total_input_tokens":10,"total_cached_tokens":4,"total_output_tokens":6,"total_thought_tokens":2,"total_tokens":16}`
	for name, test := range map[string]struct {
		events []string
		// interaction is the equivalent final interaction of a JSON reply.
		interaction string
	}{
		"steps omitted": {
			events:      append(append([]string{}, interleavedEvents...), completedEvent(`{"id":"int_1","status":"completed",`+usage+`}`)),
			interaction: `{"id":"int_1","status":"completed",` + usage + `,"steps":` + interleaved + `}`,
		},
		"same steps listed": {
			events:      append(append([]string{}, interleavedEvents...), completedEvent(`{"id":"int_1","status":"completed",`+usage+`,"steps":`+interleaved+`}`)),
			interaction: `{"id":"int_1","status":"completed",` + usage + `,"steps":` + interleaved + `}`,
		},
		"terminal only": {
			events:      []string{createdEvent, completedEvent(`{"id":"int_1","status":"completed","steps":` + interleaved + `}`)},
			interaction: `{"id":"int_1","status":"completed","steps":` + interleaved + `}`,
		},
		"echo and missing suffix": {
			events: []string{createdEvent,
				startEvent(0, `{"type":"thought","signature":"c2lnLTE=","summary":[{"type":"text","text":"check both"}]}`), stopEvent(0),
				completedEvent(`{"id":"int_1","status":"requires_action","steps":[{"type":"user_input","content":[{"type":"text","text":"weather?"}]},` +
					strings.TrimPrefix(interleaved, "[") + `}`)},
			interaction: `{"id":"int_1","status":"requires_action","usage":{"total_tokens":5},"steps":` + interleaved + `}`,
		},
		"equivalent arguments": {
			events: []string{createdEvent,
				startEvent(0, `{"type":"function_call","id":"call_a","name":"get_weather","arguments":{}}`),
				argumentsDelta(0, `{"n": 1.0, "city":"Paris"}`), stopEvent(0),
				completedEvent(`{"id":"int_1","status":"completed","steps":[{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"city":"Paris","n":10e-1}}]}`)},
			interaction: `{"id":"int_1","status":"completed","usage":{"total_tokens":5},"steps":[{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"n":1.0,"city":"Paris"}}]}`,
		},
		"incomplete": {
			events:      append(append([]string{}, interleavedEvents...), completedEvent(`{"id":"int_1","status":"incomplete"}`)),
			interaction: `{"id":"int_1","status":"incomplete","usage":{"total_tokens":5},"steps":` + interleaved + `}`,
		},
		"empty": {
			events:      []string{createdEvent, completedEvent(`{"id":"int_1","status":"completed","steps":[]}`)},
			interaction: `{"id":"int_1","status":"completed","steps":[]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			request := firstTurn(t)
			out, response := streamed(t, request, frames(test.events...))
			sameResponseOutput(t, request, response, test.interaction)
			checkLifecycle(t, out.itemEvents(), terminalItems(t, response))
			if name == "incomplete" && out.terminals()[0].kind != "response.incomplete" {
				t.Errorf("terminal %s", out.terminals()[0].kind)
			}
		})
	}
}

func TestStreamKeepsPublishedArguments(t *testing.T) {
	request := firstTurn(t)
	_, response := streamed(t, request, frames(createdEvent,
		startEvent(0, `{"type":"function_call","id":"call_a","name":"get_weather","arguments":{}}`),
		argumentsDelta(0, `{"n": 1.0, "city":"Paris"}`), stopEvent(0),
		completedEvent(`{"id":"int_1","status":"completed","steps":[{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"city":"Paris","n":10e-1}}]}`)))
	if got := response["output"].([]any)[0].(map[string]any)["arguments"]; got != `{"n":1.0,"city":"Paris"}` {
		t.Errorf("arguments %v, want the representation streamed", got)
	}
}

// pipeWriter is a ResponseWriter whose writes a test can wait for.
type pipeWriter struct {
	header http.Header
	writes chan string
}

func (w *pipeWriter) Header() http.Header         { return w.header }
func (w *pipeWriter) WriteHeader(int)             {}
func (w *pipeWriter) Write(p []byte) (int, error) { w.writes <- string(p); return len(p), nil }

func TestStreamSendsTextBeforeTheEnd(t *testing.T) {
	upstream, feedUpstream := io.Pipe()
	writer := &pipeWriter{header: http.Header{}, writes: make(chan string, 64)}
	driver := newStreamDriver(firstTurn(t), defaultConfig(), writer, func() time.Time { return testNow })
	result := make(chan streamOutcome, 1)
	go func() { result <- driver.run(context.Background(), upstream) }()
	go func() {
		_, _ = io.WriteString(feedUpstream, frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "Hel")))
	}()
	for written := ""; !strings.Contains(written, `"delta":"Hel"`); {
		written = <-writer.writes
	}
	// The rest of the stream comes only now; the stream ends at the terminal event even
	// though the upstream body stays open.
	go func() {
		_, _ = io.WriteString(feedUpstream, frames(textDelta(0, "lo"), stopEvent(0), completedEvent(`{"id":"int_1","status":"completed"}`)))
	}()
	outcome := <-result
	if outcome.Failure != nil || outcome.Err != nil || !outcome.Committed {
		t.Fatalf("outcome %+v", outcome)
	}
	_ = feedUpstream.Close()
}

func TestStreamUsageSnapshots(t *testing.T) {
	usage := func(total int) string {
		return `{"total_input_tokens":` + itoa(total-1) + `,"total_output_tokens":1,"total_tokens":` + itoa(total) + `}`
	}
	created := `{"event_type":"interaction.created","interaction":{"id":"int_1","status":"in_progress","usage":` + usage(3) + `}}`
	for name, test := range map[string]struct {
		events []string
		want   int64
	}{
		"created": {[]string{created, completedEvent(`{"id":"int_1","status":"completed"}`)}, 3},
		"status update": {[]string{created, `{"event_type":"interaction.status_update","interaction_id":"int_1","status":"in_progress","usage":` + usage(5) + `}`,
			completedEvent(`{"id":"int_1","status":"completed"}`)}, 5},
		"delta metadata, empty snapshots after": {[]string{created, startEvent(0, `{"type":"model_output"}`),
			`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"a"},"metadata":{"total_usage":` + usage(7) + `}}`,
			`{"event_type":"step.stop","index":0,"usage":{},"step_usage":` + usage(100) + `}`,
			`{"event_type":"interaction.status_update","interaction_id":"int_1","status":"in_progress"}`,
			completedEvent(`{"id":"int_1","status":"completed","usage":{}}`)}, 7},
		// Snapshots are cumulative: each replaces the one before, none is added.
		"stops": {[]string{created, startEvent(0, `{"type":"model_output"}`), `{"event_type":"step.stop","index":0,"usage":` + usage(8) + `}`,
			startEvent(1, `{"type":"model_output"}`), `{"event_type":"step.stop","index":1,"usage":` + usage(9) + `,"step_usage":` + usage(2) + `}`,
			completedEvent(`{"id":"int_1","status":"completed"}`)}, 9},
		"final": {[]string{created, completedEvent(`{"id":"int_1","status":"completed","usage":` + usage(11) + `}`)}, 11},
	} {
		t.Run(name, func(t *testing.T) {
			_, response := streamed(t, firstTurn(t), frames(test.events...))
			got := response["usage"].(map[string]any)
			if total := numberField(t, got["total_tokens"]); total != test.want {
				t.Errorf("total_tokens %d, want %d", total, test.want)
			}
		})
	}
	// A failed interaction keeps the usage known, a bad snapshot fails the stream.
	outcome, recorder, _ := runDriver(t, firstTurn(t), defaultConfig(), frames(created, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"),
		completedEvent(`{"id":"int_1","status":"failed","errors":[{"code":"c","message":"boom"}]}`)))
	failed := parseDownstream(t, recorder.Body.String()).terminals()
	if outcome.Failure == nil || outcome.Failure.Code != "interaction_failed" || len(failed) != 1 ||
		numberField(t, failed[0].fields["response"].(map[string]any)["usage"].(map[string]any)["total_tokens"]) != 3 {
		t.Errorf("failed: %+v %v", outcome, failed)
	}
	outcome, _, _ = runDriver(t, firstTurn(t), defaultConfig(), frames(created,
		`{"event_type":"interaction.status_update","interaction_id":"int_1","status":"in_progress","usage":{"total_tokens":-1}}`))
	if outcome.Failure == nil || outcome.Failure.Code != codeInvalidStream {
		t.Errorf("bad usage: %+v", outcome.Failure)
	}
}

func itoa(value int) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestStreamFails(t *testing.T) {
	text := []string{createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "partial")}
	withText := func(events ...string) []string { return append(append([]string{}, text...), events...) }
	call := func(name, arguments string) string {
		return `{"type":"function_call","id":"call_a","name":"` + name + `","arguments":` + arguments + `}`
	}
	streamedCall := []string{createdEvent, startEvent(0, call("get_weather", `{"city":"Paris"}`)), stopEvent(0)}
	for name, test := range map[string]struct {
		body      string
		code      string
		committed bool
	}{
		"status update then end": {frames(withText(`{"event_type":"interaction.status_update","interaction_id":"int_1","status":"completed"}`)...), codeStreamEnded, true},
		"status update then sentinel": {frames(createdEvent, `{"event_type":"interaction.status_update","interaction_id":"int_1","status":"completed"}`, "[DONE]",
			completedEvent(`{"id":"int_1","status":"completed"}`)), codeStreamEnded, false},
		"sentinel after text":    {frames(withText("[DONE]")...), codeStreamEnded, true},
		"error before output":    {frames(createdEvent, `{"event_type":"error","error":{"code":"429","message":"quota"}}`), codeUpstreamError, false},
		"error before created":   {frames(`{"event_type":"error","error":{"code":"500","message":"internal"}}`), codeUpstreamError, false},
		"error after text":       {frames(withText(`{"event_type":"error","error":{"code":"500","message":"internal"}}`)...), codeUpstreamError, true},
		"input too long":         {frames(createdEvent, `{"event_type":"error","error":{"code":"400","message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576)."}}`), codeContextOverflow, false},
		"failed":                 {frames(withText(completedEvent(`{"id":"int_1","status":"failed"}`))...), "interaction_failed", true},
		"cancelled before items": {frames(createdEvent, completedEvent(`{"id":"int_1","status":"cancelled"}`)), "interaction_cancelled", false},
		"requires action without calls": {frames(withText(stopEvent(0), completedEvent(`{"id":"int_1","status":"requires_action"}`))...),
			"interaction_requires_action", true},
		"not final":           {frames(withText(stopEvent(0), completedEvent(`{"id":"int_1","status":"in_progress"}`))...), codeInvalidStream, true},
		"open step":           {frames(withText(completedEvent(`{"id":"int_1","status":"completed"}`))...), codeInvalidStream, true},
		"other interaction":   {frames(withText(stopEvent(0), completedEvent(`{"id":"int_2","status":"completed"}`))...), codeInvalidStream, true},
		"other status update": {frames(createdEvent, `{"event_type":"interaction.status_update","interaction_id":"int_2","status":"in_progress"}`), codeInvalidStream, false},
		"created twice":       {frames(createdEvent, createdEvent), codeInvalidStream, false},
		"step before created": {frames(startEvent(0, `{"type":"model_output"}`)), codeInvalidStream, false},
		"unknown event":       {frames(withText(`{"event_type":"interaction.paused"}`)...), codeInvalidStream, true},
		"no event type":       {frames(createdEvent, `{"index":0}`), codeInvalidStream, false},
		"malformed":           {frames(createdEvent, `{"event_type":"step.start",`), codeInvalidStream, false},
		"duplicate field":     {frames(createdEvent, `{"event_type":"step.start","event_type":"error"}`), codeInvalidStream, false},
		"forbidden call": {frames(createdEvent, startEvent(0, call("rm_rf", `{}`)), stopEvent(0), completedEvent(`{"id":"int_1","status":"completed"}`)),
			codeInvalidStream, true},
		"forbidden call in final steps": {frames(createdEvent, completedEvent(`{"id":"int_1","status":"requires_action","steps":[`+call("rm_rf", `{}`)+`]}`)),
			codeInvalidStream, false},
		"conflicting call": {frames(append(streamedCall, completedEvent(`{"id":"int_1","status":"completed","steps":[`+call("get_weather", `{"city":"Rome"}`)+`]}`))...),
			codeInvalidStream, true},
		"call replaced": {frames(append(streamedCall, completedEvent(`{"id":"int_1","status":"completed","steps":[`+call("get_time", `{"city":"Paris"}`)+`]}`))...),
			codeInvalidStream, true},
		"call with duplicate final arguments": {frames(append(streamedCall, completedEvent(`{"id":"int_1","status":"completed","steps":[`+call("get_weather", `{"city":"Paris","city":"Rome"}`)+`]}`))...),
			codeInvalidStream, true},
		"final steps empty": {frames(append(streamedCall, completedEvent(`{"id":"int_1","status":"completed","steps":[]}`))...), codeInvalidStream, true},
		"final steps shorter": {frames(append(streamedCall[:2], stopEvent(0), startEvent(1, call("get_time", `{}`)), stopEvent(1),
			completedEvent(`{"id":"int_1","status":"completed","steps":[`+call("get_weather", `{"city":"Paris"}`)+`]}`))...), codeInvalidStream, true},
		"final steps out of order": {frames(createdEvent, startEvent(0, `{"type":"model_output","content":[{"type":"text","text":"a"}]}`), stopEvent(0),
			completedEvent(`{"id":"int_1","status":"completed","steps":[`+call("get_weather", `{}`)+`,{"type":"model_output","content":[{"type":"text","text":"a"}]}]}`)),
			codeInvalidStream, true},
	} {
		t.Run(name, func(t *testing.T) {
			outcome, recorder, _ := runDriver(t, firstTurn(t), defaultConfig(), test.body)
			if outcome.Err != nil || outcome.Failure == nil || outcome.Failure.Code != test.code || outcome.Committed != test.committed {
				t.Fatalf("outcome %+v, failure %+v; want code %s committed %v", outcome, outcome.Failure, test.code, test.committed)
			}
			if !test.committed {
				if recorder.Body.Len() != 0 || len(recorder.Header()) != 0 {
					t.Fatalf("wrote %q with headers %v before failing", recorder.Body.String(), recorder.Header())
				}
				return
			}
			out := parseDownstream(t, recorder.Body.String())
			terminals := out.terminals()
			if len(terminals) != 1 || terminals[0].kind != "response.failed" || !out.done || out.events[len(out.events)-1].kind != "response.failed" {
				t.Fatalf("events %v done %v", out.kinds(), out.done)
			}
			response := terminals[0].fields["response"].(map[string]any)
			if failure := response["error"].(map[string]any); failure["code"] != test.code || len(response["output"].([]any)) != 0 || response["status"] != "failed" {
				t.Errorf("failed response %v", response)
			}
		})
	}
}

func TestStreamFailureMessages(t *testing.T) {
	outcome, _, _ := runDriver(t, firstTurn(t), defaultConfig(), frames(createdEvent,
		`{"event_type":"error","error":{"code":"RESOURCE_EXHAUSTED","message":"`+strings.Repeat("q", 5000)+`"}}`))
	if failure := outcome.Failure; failure.Code != codeUpstreamError || len(failure.Message) > 1200 || !strings.Contains(failure.Message, "RESOURCE_EXHAUSTED") {
		t.Errorf("provider error %+v", failure)
	}
	// A refused step names no text.
	outcome, _, _ = runDriver(t, firstTurn(t), defaultConfig(), frames(createdEvent, startEvent(0, `{"type":"model_output","content":[{"type":"image","data":"secret-text"}]}`)))
	if failure := outcome.Failure; failure.Code != codeInvalidStream || strings.Contains(failure.Message, "secret") {
		t.Errorf("invalid step %+v", failure)
	}
}

func TestStreamFraming(t *testing.T) {
	body := ": keep-alive\r\n\r\n" +
		"event: message\r\nid: 1\r\ndata: " + createdEvent + "\r\n\r\n" +
		": comment only\n\n" +
		"data: {\"event_type\":\"step.start\",\n" +
		"data:\"index\":0,\"step\":{\"type\":\"model_output\"}}\n\n" +
		"retry: 10\n\n" +
		"data:" + textDelta(0, "Hi") + "\n: inside\n\n" +
		frames(stopEvent(0), completedEvent(`{"id":"int_1","status":"completed"}`))
	out, response := streamed(t, firstTurn(t), body)
	if got := response["output"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]; got != "Hi" {
		t.Errorf("text %v", got)
	}
	if count := strings.Count(strings.Join(out.kinds(), " "), "output_item.added"); count != 1 {
		t.Errorf("%d items", count)
	}
	// The JSON event_type decides, not the SSE event name.
	outcome, _, _ := runDriver(t, firstTurn(t), defaultConfig(), frame(createdEvent)+
		"event: step.delta\ndata: {\"event_type\":\"error\",\"error\":{\"code\":\"500\",\"message\":\"x\"}}\n\n")
	if outcome.Failure == nil || outcome.Failure.Code != codeUpstreamError {
		t.Errorf("error named step.delta: %+v", outcome.Failure)
	}
	// An event the stream ends inside is not dispatched.
	outcome, _, _ = runDriver(t, firstTurn(t), defaultConfig(), frame(createdEvent)+"data: "+completedEvent(`{"id":"int_1","status":"completed"}`)+"\n")
	if outcome.Failure == nil || outcome.Failure.Code != codeStreamEnded {
		t.Errorf("unterminated event: %+v", outcome.Failure)
	}
}

// countingReader yields an endless line of x and counts what was read.
type countingReader struct{ read int64 }

func (r *countingReader) Read(p []byte) (int, error) {
	for index := range p {
		p[index] = 'x'
	}
	r.read += int64(len(p))
	return len(p), nil
}

func TestStreamLimits(t *testing.T) {
	config := defaultConfig()
	config.MaxEventBytes, config.MaxResponseBytes = 4096, 64<<10
	// One frame over max_event_bytes, after text: the read stops there.
	outcome, recorder, _ := runDriver(t, firstTurn(t), config, frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"),
		textDelta(0, strings.Repeat("b", 5000))))
	if outcome.Failure == nil || outcome.Failure.Code != codeEventTooLarge || !outcome.Committed {
		t.Fatalf("large frame: %+v %+v", outcome, outcome.Failure)
	}
	if strings.Contains(recorder.Body.String(), "bbbb") || len(parseDownstream(t, recorder.Body.String()).terminals()) != 1 {
		t.Errorf("large frame sent on")
	}
	// Many small frames, comments and skipped fields over max_response_bytes.
	var padding strings.Builder
	padding.WriteString(frame(createdEvent))
	for padding.Len() <= int(config.MaxResponseBytes) {
		padding.WriteString(": ping\nid: 7\n\n")
	}
	outcome, _, _ = runDriver(t, firstTurn(t), config, padding.String()+frame(completedEvent(`{"id":"int_1","status":"completed"}`)))
	if outcome.Failure == nil || outcome.Failure.Code != codeStreamTooLarge {
		t.Errorf("total: %+v", outcome.Failure)
	}
	// An endless line is read only up to the cap, never held whole.
	for name, limits := range map[string][2]int64{"frame": {4096, 1 << 20}, "total": {1 << 20, 8192}} {
		config.MaxEventBytes, config.MaxResponseBytes = limits[0], limits[1]
		reader := &countingReader{}
		driver := newStreamDriver(firstTurn(t), config, httptest.NewRecorder(), func() time.Time { return testNow })
		outcome := driver.run(context.Background(), io.MultiReader(strings.NewReader(frame(createdEvent)), reader))
		want := map[string]string{"frame": codeEventTooLarge, "total": codeStreamTooLarge}[name]
		if outcome.Failure == nil || outcome.Failure.Code != want || reader.read > min(limits[0], limits[1])+8192 {
			t.Errorf("%s: %+v, read %d", name, outcome.Failure, reader.read)
		}
		// Neither cap is an input-too-long error.
		if isInputTooLong([]InteractionError{{Code: outcome.Failure.Code, Message: outcome.Failure.Message}}) {
			t.Errorf("%s: %s reads as a context overflow", name, outcome.Failure.Message)
		}
	}
}

// failingWriter fails its write or flush number failAt (from 1) and counts the calls.
type failingWriter struct {
	header  http.Header
	body    bytes.Buffer
	writes  int
	flushes int
	failAt  int
	flush   bool
}

var errClientGone = errors.New("client gone")

func (w *failingWriter) Header() http.Header { return w.header }
func (w *failingWriter) WriteHeader(int)     {}
func (w *failingWriter) Write(p []byte) (int, error) {
	w.writes++
	if !w.flush && w.writes >= w.failAt {
		return 0, errClientGone
	}
	return w.body.Write(p)
}
func (w *failingWriter) FlushError() error {
	w.flushes++
	if w.flush && w.flushes >= w.failAt {
		return errClientGone
	}
	return nil
}

func TestStreamWriteFailure(t *testing.T) {
	body := frames(append(append([]string{}, interleavedEvents...), completedEvent(`{"id":"int_1","status":"completed"}`))...)
	for _, flush := range []bool{false, true} {
		for failAt := 1; failAt < 40; failAt++ {
			writer := &failingWriter{header: http.Header{}, failAt: failAt, flush: flush}
			driver := newStreamDriver(firstTurn(t), defaultConfig(), writer, func() time.Time { return testNow })
			outcome := driver.run(context.Background(), strings.NewReader(body))
			if outcome.Err == nil {
				// Every call before failAt succeeded: the stream had fewer, and was complete.
				if failAt < 10 || outcome.Failure != nil {
					t.Fatalf("failAt %d flush %v: outcome %+v", failAt, flush, outcome)
				}
				break
			}
			calls := map[bool]int{false: writer.writes, true: writer.flushes}[flush]
			if !errors.Is(outcome.Err, errClientGone) || !outcome.Committed || calls != failAt {
				t.Fatalf("failAt %d flush %v: outcome %+v after %d calls", failAt, flush, outcome, calls)
			}
			// No failure is written to a client that is gone.
			if strings.Contains(writer.body.String(), "response.failed") {
				t.Fatalf("failAt %d flush %v: response.failed after the failure", failAt, flush)
			}
		}
	}
}

// cancelReader cancels a context when read past its data.
type cancelReader struct {
	data   *strings.Reader
	cancel context.CancelFunc
}

func (r *cancelReader) Read(p []byte) (int, error) {
	if r.data.Len() == 0 {
		r.cancel()
		return 0, context.Canceled
	}
	return r.data.Read(p)
}

func TestStreamCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	recorder := httptest.NewRecorder()
	driver := newStreamDriver(firstTurn(t), defaultConfig(), recorder, func() time.Time { return testNow })
	outcome := driver.run(ctx, &cancelReader{data: strings.NewReader(frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"))), cancel: cancel})
	if !errors.Is(outcome.Err, context.Canceled) || outcome.Failure == nil || outcome.Failure.Code != codeRequestCancelled {
		t.Fatalf("outcome %+v", outcome)
	}
	if out := parseDownstream(t, recorder.Body.String()); len(out.terminals()) != 0 || out.done {
		t.Errorf("wrote %v after the cancellation", out.kinds())
	}
	// request_timeout_ms is a timeout failure, sent while the client still reads.
	recorder = httptest.NewRecorder()
	driver = newStreamDriver(firstTurn(t), defaultConfig(), recorder, func() time.Time { return testNow })
	reader := &deadlineReader{data: strings.NewReader(frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a")))}
	outcome = driver.run(&expiredContext{Context: requestTimeoutEnded(), expired: &reader.expired}, reader)
	if outcome.Err != nil || outcome.Failure == nil || outcome.Failure.Code != codeUpstreamTimeout {
		t.Fatalf("deadline outcome %+v", outcome)
	}
	if terminals := parseDownstream(t, recorder.Body.String()).terminals(); len(terminals) != 1 || terminals[0].kind != "response.failed" {
		t.Errorf("deadline events %v", terminals)
	}
	// The caller's own deadline, after output was sent, is the caller gone: nothing more.
	recorder = httptest.NewRecorder()
	driver = newStreamDriver(firstTurn(t), defaultConfig(), recorder, func() time.Time { return testNow })
	reader = &deadlineReader{data: strings.NewReader(frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a")))}
	outcome = driver.run(&expiredContext{Context: context.Background(), expired: &reader.expired}, reader)
	out := parseDownstream(t, recorder.Body.String())
	if !errors.Is(outcome.Err, context.DeadlineExceeded) || !outcome.Committed || len(out.terminals()) != 0 || out.done ||
		!strings.Contains(recorder.Body.String(), "response.output_text.delta") {
		t.Errorf("caller deadline: %+v, events %v", outcome, out.kinds())
	}
}

// requestTimeoutEnded is a context ended by request_timeout_ms, as the handler ends it:
// expiredContext over it is the adapter's timeout; over context.Background, whose cause is
// its error, it is the caller's own deadline.
func requestTimeoutEnded() context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errRequestTimeout)
	return ctx
}

// deadlineReader reports a deadline once its data is read; expiredContext then says so.
type deadlineReader struct {
	data    *strings.Reader
	expired bool
}

func (r *deadlineReader) Read(p []byte) (int, error) {
	if r.data.Len() == 0 {
		r.expired = true
		return 0, context.DeadlineExceeded
	}
	return r.data.Read(p)
}

type expiredContext struct {
	context.Context
	expired *bool
}

func (c *expiredContext) Err() error {
	if *c.expired {
		return context.DeadlineExceeded
	}
	return nil
}

func TestStreamHandlerWritesEarlyFailure(t *testing.T) {
	// Before any output the handler may still stream the failure itself, once.
	outcome, recorder, driver := runDriver(t, firstTurn(t), defaultConfig(), frames(createdEvent, `{"event_type":"error","error":{"code":"500","message":"x"}}`))
	if outcome.Committed {
		t.Fatal("committed")
	}
	if err := driver.writeFailure(outcome.Failure); err != nil {
		t.Fatal(err)
	}
	out := parseDownstream(t, recorder.Body.String())
	if !reflect.DeepEqual(out.kinds(), []string{"response.created", "response.in_progress", "response.failed"}) || !out.done {
		t.Errorf("events %v", out.kinds())
	}
	if id := out.terminals()[0].fields["response"].(map[string]any)["id"]; id != "resp_int_1" {
		t.Errorf("id %v", id)
	}
	// Never a second terminal event.
	if err := driver.writeFailure(outcome.Failure); err == nil || strings.Count(recorder.Body.String(), "event: response.failed") != 1 {
		t.Errorf("second failure: %v", err)
	}
	outcome, recorder, driver = runDriver(t, firstTurn(t), defaultConfig(), frames(createdEvent, completedEvent(`{"id":"int_1","status":"completed"}`)))
	if outcome.Failure != nil || driver.writeFailure(&ResponseError{Code: "late"}) == nil || strings.Contains(recorder.Body.String(), "late") {
		t.Errorf("failure after completed: %s", recorder.Body.String())
	}
}

// TestStreamInputTooLong checks the one overflow classification of an error event, a
// failed interaction streamed and the same interaction as a JSON reply.
func TestStreamInputTooLong(t *testing.T) {
	realistic := "The input token count (2000000) exceeds the maximum number of tokens allowed (1048576)."
	for name, test := range map[string]struct {
		code, message string
		overflow      bool
	}{
		"length code":            {"context_length_exceeded", "too long", true},
		"length code URI":        {"https://g/errors/CONTEXT_LENGTH_EXCEEDED", "", true},
		"realistic wording":      {"INVALID_ARGUMENT", realistic, true},
		"wording past excerpt":   {"400", strings.Repeat("x", 3000) + " " + realistic, true},
		"input token quota":      {"RESOURCE_EXHAUSTED", "per-minute input token count quota exceeded", false},
		"quota worded alike":     {"429", "The input token count (9) exceeds the maximum number of tokens allowed (5) per minute.", false},
		"invalid count":          {"INVALID_ARGUMENT", "invalid input token count", false},
		"context window mention": {"INVALID_ARGUMENT", "the context window parameter is not supported", false},
		"rate limit":             {"429", "rate limit exceeded", false},
		"ordinary":               {"500", "internal", false},
	} {
		t.Run(name, func(t *testing.T) {
			want := map[bool]string{true: codeContextOverflow, false: "interaction_failed"}[test.overflow]
			diagnostic := `{"code":` + jsonString(test.code) + `,"message":` + jsonString(test.message) + `}`
			interaction := `{"id":"int_1","status":"failed","errors":[` + diagnostic + `]}`
			got := convertJSON(t, firstTurn(t), interaction)
			if got.Error.Code != want || len(got.Error.Message) > 1200 {
				t.Errorf("JSON failure %+v, want %s", got.Error, want)
			}
			outcome, _, _ := runDriver(t, firstTurn(t), defaultConfig(), frames(createdEvent, completedEvent(interaction)))
			if outcome.Failure == nil || !reflect.DeepEqual(outcome.Failure, got.Error) {
				t.Errorf("stream failure %+v, want %+v", outcome.Failure, got.Error)
			}
			want = map[bool]string{true: codeContextOverflow, false: codeUpstreamError}[test.overflow]
			outcome, _, _ = runDriver(t, firstTurn(t), defaultConfig(), frames(createdEvent, `{"event_type":"error","error":`+diagnostic+`}`))
			if outcome.Failure == nil || outcome.Failure.Code != want {
				t.Errorf("error event failure %+v, want %s", outcome.Failure, want)
			}
			// The provider's own words stay in the message, within the bound.
			if detail := utf8Prefix(test.code, 20); !strings.Contains(outcome.Failure.Message, detail) || len(outcome.Failure.Message) > 1200 {
				t.Errorf("error event message %q", outcome.Failure.Message)
			}
		})
	}
	// Statuses other than failed keep their meaning, whatever the diagnostics say.
	errors := `,"errors":[{"code":"context_length_exceeded","message":"` + realistic + `"}]`
	for status, want := range map[string]string{"cancelled": "interaction_cancelled", "requires_continuation": "interaction_requires_continuation"} {
		interaction := `{"id":"int_1","status":"` + status + `"` + errors + `}`
		outcome, _, _ := runDriver(t, firstTurn(t), defaultConfig(), frames(createdEvent, completedEvent(interaction)))
		if got := convertJSON(t, firstTurn(t), interaction); got.Error.Code != want || outcome.Failure == nil || outcome.Failure.Code != want {
			t.Errorf("%s: JSON %+v stream %+v", status, got.Error, outcome.Failure)
		}
	}
	out, _ := streamed(t, firstTurn(t), frames(createdEvent, completedEvent(`{"id":"int_1","status":"budget_exceeded","steps":[]`+errors+`}`)))
	if kind := out.terminals()[0].kind; kind != "response.incomplete" {
		t.Errorf("budget_exceeded ended %s", kind)
	}
}

func jsonString(text string) string {
	encoded, _ := json.Marshal(text)
	return string(encoded)
}

// endReader yields data, then calls atEnd and returns endErr at every later read; reads
// counts the calls.
type endReader struct {
	data   *strings.Reader
	atEnd  func()
	endErr error
	reads  int
}

func (r *endReader) Read(p []byte) (int, error) {
	r.reads++
	if r.data.Len() == 0 {
		r.atEnd()
		return 0, r.endErr
	}
	return r.data.Read(p)
}

func TestStreamContextWinsOverRead(t *testing.T) {
	output := frames(createdEvent, startEvent(0, `{"type":"model_output"}`), textDelta(0, "a"))
	run := func(ctx context.Context, reader *endReader) (streamOutcome, *httptest.ResponseRecorder) {
		recorder := httptest.NewRecorder()
		driver := newStreamDriver(firstTurn(t), defaultConfig(), recorder, func() time.Time { return testNow })
		return driver.run(ctx, reader), recorder
	}
	// A request cancelled before the stream is read reads nothing and writes nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := &endReader{data: strings.NewReader(output), atEnd: func() {}, endErr: io.EOF}
	outcome, recorder := run(ctx, reader)
	if !errors.Is(outcome.Err, context.Canceled) || outcome.Committed || reader.reads != 0 || recorder.Body.Len() != 0 {
		t.Errorf("pre-cancelled: %+v after %d reads, wrote %q", outcome, reader.reads, recorder.Body.String())
	}
	// A cancellation that comes with the end of the stream, after output: no more writes.
	for _, endErr := range []error{io.EOF, errors.New("connection reset")} {
		ctx, cancel = context.WithCancel(context.Background())
		outcome, recorder = run(ctx, &endReader{data: strings.NewReader(output), atEnd: cancel, endErr: endErr})
		out := parseDownstream(t, recorder.Body.String())
		if !errors.Is(outcome.Err, context.Canceled) || outcome.Failure == nil || outcome.Failure.Code != codeRequestCancelled ||
			!outcome.Committed || len(out.terminals()) != 0 || out.done {
			t.Errorf("cancel at %v: %+v, events %v", endErr, outcome, out.kinds())
		}
	}
	// The caller's deadline that comes with the end of the stream: no more writes either.
	expired := false
	reader = &endReader{data: strings.NewReader(output), atEnd: func() { expired = true }, endErr: io.EOF}
	outcome, recorder = run(&expiredContext{Context: context.Background(), expired: &expired}, reader)
	if out := parseDownstream(t, recorder.Body.String()); !errors.Is(outcome.Err, context.DeadlineExceeded) || len(out.terminals()) != 0 || out.done {
		t.Errorf("caller deadline at EOF: %+v, events %v", outcome, out.kinds())
	}
	// request_timeout_ms that comes with the end of the stream is a timeout, sent to the
	// client.
	expired = false
	reader = &endReader{data: strings.NewReader(output), atEnd: func() { expired = true }, endErr: io.EOF}
	outcome, recorder = run(&expiredContext{Context: requestTimeoutEnded(), expired: &expired}, reader)
	terminals := parseDownstream(t, recorder.Body.String()).terminals()
	if outcome.Err != nil || outcome.Failure == nil || outcome.Failure.Code != codeUpstreamTimeout || len(terminals) != 1 ||
		terminals[0].fields["response"].(map[string]any)["error"].(map[string]any)["code"] != codeUpstreamTimeout {
		t.Errorf("deadline at EOF: %+v, terminals %v", outcome, terminals)
	}
	// request_timeout_ms before the stream is read: no read, nothing written, for the
	// handler.
	expired = true
	reader = &endReader{data: strings.NewReader(output), atEnd: func() {}, endErr: io.EOF}
	outcome, recorder = run(&expiredContext{Context: requestTimeoutEnded(), expired: &expired}, reader)
	if outcome.Err != nil || outcome.Committed || outcome.Failure == nil || outcome.Failure.Code != codeUpstreamTimeout || reader.reads != 0 || recorder.Body.Len() != 0 {
		t.Errorf("pre-expired: %+v after %d reads", outcome, reader.reads)
	}
}

// TestStreamMalformedLifecycle checks that a malformed lifecycle event fails the stream
// once and never ends it completed, even when valid events follow.
func TestStreamMalformedLifecycle(t *testing.T) {
	call := `{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"city":"Paris"}}`
	stoppedCall := []string{createdEvent, startEvent(0, call), stopEvent(0)}
	withCall := func(events ...string) []string { return append(append([]string{}, stoppedCall...), events...) }
	for name, test := range map[string]struct {
		body      string
		code      string
		committed bool
	}{
		"created without status": {frames(`{"event_type":"interaction.created","interaction":{"id":"int_1"}}`,
			completedEvent(`{"id":"int_1","status":"completed","steps":[]}`)), codeInvalidStream, false},
		"created with null status": {frames(`{"event_type":"interaction.created","interaction":{"id":"int_1","status":null}}`,
			completedEvent(`{"id":"int_1","status":"completed","steps":[]}`)), codeInvalidStream, false},
		"status update without status": {frames(withCall(`{"event_type":"interaction.status_update","interaction_id":"int_1"}`,
			completedEvent(`{"id":"int_1","status":"completed"}`))...), codeInvalidStream, true},
		"status update with null status": {frames(withCall(`{"event_type":"interaction.status_update","interaction_id":"int_1","status":null}`,
			completedEvent(`{"id":"int_1","status":"completed"}`))...), codeInvalidStream, true},
		"status update with empty status": {frames(createdEvent, `{"event_type":"interaction.status_update","interaction_id":"int_1","status":""}`,
			completedEvent(`{"id":"int_1","status":"completed","steps":[]}`)), codeInvalidStream, false},
		"empty data": {frame(createdEvent) + "data:\n\n" + frames(withCall(completedEvent(`{"id":"int_1","status":"completed"}`))[1:]...),
			codeInvalidStream, false},
		"null final steps after call": {frames(withCall(completedEvent(`{"id":"int_1","status":"completed","steps":null}`))...), codeInvalidStream, true},
		"final steps not a list":      {frames(withCall(completedEvent(`{"id":"int_1","status":"requires_action","steps":{}}`))...), codeInvalidStream, true},
		// A provider failure is reported as such, however its steps look.
		"failed with null steps": {frames(withCall(completedEvent(`{"id":"int_1","status":"failed","steps":null}`))...), "interaction_failed", true},
		"failed with open step": {frames(createdEvent, startEvent(0, call),
			completedEvent(`{"id":"int_1","status":"failed","steps":"x"}`)), "interaction_failed", true},
	} {
		t.Run(name, func(t *testing.T) {
			outcome, recorder, _ := runDriver(t, firstTurn(t), defaultConfig(), test.body)
			if outcome.Err != nil || outcome.Failure == nil || outcome.Failure.Code != test.code || outcome.Committed != test.committed {
				t.Fatalf("outcome %+v, failure %+v; want %s committed %v", outcome, outcome.Failure, test.code, test.committed)
			}
			out := parseDownstream(t, recorder.Body.String())
			if test.committed && (len(out.terminals()) != 1 || out.terminals()[0].kind != "response.failed" || !out.done) {
				t.Errorf("events %v", out.kinds())
			}
			if !test.committed && recorder.Body.Len() != 0 {
				t.Errorf("wrote %q", recorder.Body.String())
			}
		})
	}
}
