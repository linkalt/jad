package webui

import (
	"encoding/json"
	"reflect"
	"testing"
)

func rewindEvents(t *testing.T, run *StreamingRun, raws ...string) {
	t.Helper()
	for _, raw := range raws {
		run.Update(json.RawMessage(raw))
	}
}

// Rewind returns the run to its Mark: a tool call and text of the broken attempt go, the
// earlier response's text and call stay, and the retry's text starts where the mark was.
func TestStreamingRunRewindReturnsToTheMark(t *testing.T) {
	run := NewStreamingRun("turn-1", "now")
	if run.Rewind() {
		t.Fatal("a run with no mark cannot rewind")
	}
	rewindEvents(t, run,
		`{"type":"response.created","response":{"id":"r1"}}`,
		`{"type":"response.output_text.delta","delta":"Looking. "}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc1","call_id":"call-1","name":"lookup","arguments":""}}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc1","call_id":"call-1","name":"lookup","arguments":"{}"}}`,
		`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
	)
	before := run.Message("streaming")

	run.Mark()
	rewindEvents(t, run,
		`{"type":"response.created","response":{"id":"r2"}}`,
		`{"type":"response.output_text.delta","delta":"lost "}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc2","call_id":"call-2","name":"lookup","arguments":""}}`,
	)
	if !run.Rewind() {
		t.Fatal("Rewind() = false after a Mark")
	}
	if after := run.Message("streaming"); !reflect.DeepEqual(after, before) {
		t.Fatalf("after Rewind:\n%+v\nwant the message at the Mark:\n%+v", after, before)
	}
	if _, ok := run.ToolCall("call-2"); ok {
		t.Fatal("the broken attempt's call is still shown")
	}

	// A second rewind to the same mark works too, and the retry streams on from the mark.
	rewindEvents(t, run, `{"type":"response.output_text.delta","delta":"again lost"}`)
	run.Rewind()
	rewindEvents(t, run,
		`{"type":"response.created","response":{"id":"r2b"}}`,
		`{"type":"response.output_text.delta","delta":"Found "}`,
		`{"type":"response.output_text.delta","delta":"it."}`,
	)
	message := run.Message("streaming")
	if message.Text != "Looking. Found it." {
		t.Fatalf("text = %q", message.Text)
	}
	if _, ok := run.ToolCall("call-1"); !ok {
		t.Fatal("the earlier response's call must stay")
	}
}

// Text streamed after a Rewind keeps appending to the part the mark was in.
func TestStreamingRunRewindKeepsAppendingToTheMarkedPart(t *testing.T) {
	run := NewStreamingRun("turn-1", "now")
	rewindEvents(t, run, `{"type":"response.output_text.delta","delta":"Hello "}`)
	run.Mark()
	rewindEvents(t, run, `{"type":"response.output_text.delta","delta":"lost"}`)
	run.Rewind()
	rewindEvents(t, run, `{"type":"response.output_text.delta","delta":"world"}`)
	message := run.Message("streaming")
	if len(message.Parts) != 1 || message.Parts[0].Text != "Hello world" || message.Text != "Hello world" {
		t.Fatalf("message = %+v", message)
	}
}

// copyState must copy every field of StreamingRun (delta, deltaPart and summary are caches
// it leaves empty, mark is Rewind's); this fails when a field is added, so the copy is
// checked again.
func TestStreamingRunCopyStateCoversEveryField(t *testing.T) {
	fields := map[string]bool{}
	kind := reflect.TypeFor[StreamingRun]()
	for index := range kind.NumField() {
		fields[kind.Field(index).Name] = true
	}
	want := []string{
		"id", "timestamp", "parts", "steps", "currentStepIsFallback", "callIDsByItemID", "callIDsByOutputIndex",
		"hostedRawLimit", "responseIDs", "responseIDsInvalid", "hasCurrentResponse", "currentResponseID",
		"currentResponseVisible", "currentResponseClosed", "currentCompletedSawEmptyID", "currentResponseCalls",
		"callResponseIDs", "delta", "deltaPart", "summary", "mark",
	}
	if len(fields) != len(want) {
		t.Fatalf("StreamingRun has %d fields, copyState knows %d: update copyState and this list", len(fields), len(want))
	}
	for _, name := range want {
		if !fields[name] {
			t.Fatalf("StreamingRun has no field %s: update copyState and this list", name)
		}
	}
}
