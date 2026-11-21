package chatadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

// partEvents lists the message events with their indexes and payload, for comparing
// the content-part sequence of a stream.
func partEvents(t *testing.T, events []event) string {
	t.Helper()
	var lines []string
	for _, one := range events {
		switch one.Type {
		case "response.content_part.added", "response.content_part.done":
			lines = append(lines, strings.TrimPrefix(one.Type, "response.")+" "+one.Data["item_id"].(string)+" "+compact(t, one.Data["output_index"])+" "+compact(t, one.Data["content_index"])+" "+compact(t, one.Data["part"]))
		case "response.output_text.delta", "response.refusal.delta":
			lines = append(lines, strings.TrimPrefix(one.Type, "response.")+" "+one.Data["item_id"].(string)+" "+compact(t, one.Data["output_index"])+" "+compact(t, one.Data["content_index"])+" "+compact(t, one.Data["delta"]))
		case "response.output_text.done":
			lines = append(lines, "output_text.done "+one.Data["item_id"].(string)+" "+compact(t, one.Data["output_index"])+" "+compact(t, one.Data["content_index"])+" "+compact(t, one.Data["text"]))
		case "response.refusal.done":
			lines = append(lines, "refusal.done "+one.Data["item_id"].(string)+" "+compact(t, one.Data["output_index"])+" "+compact(t, one.Data["content_index"])+" "+compact(t, one.Data["refusal"]))
		}
	}
	return strings.Join(lines, "\n")
}

func TestStreamRefusalOnlyIsARefusalPart(t *testing.T) {
	upstream := &fakeUpstream{events: []string{
		`{"id":"chatcmpl-r","choices":[{"index":0,"delta":{"role":"assistant","refusal":"I can"}}]}`,
		`{"id":"chatcmpl-r","choices":[{"index":0,"delta":{"refusal":"'t help."},"finish_reason":"stop"}]}`,
		`[DONE]`,
	}}
	_, _, events, _ := serve(t, upstream, "", `{"model":"m","stream":true,"input":"go"}`)
	want := "created,in_progress,output_item.added,content_part.added,refusal.delta,refusal.delta,refusal.done,content_part.done,output_item.done,completed"
	if got := names(events); got != want {
		t.Fatalf("events =\n%s\nwant\n%s", got, want)
	}
	wantParts := `content_part.added msg_r_0 0 0 {"refusal":"","type":"refusal"}
refusal.delta msg_r_0 0 0 "I can"
refusal.delta msg_r_0 0 0 "'t help."
refusal.done msg_r_0 0 0 "I can't help."
content_part.done msg_r_0 0 0 {"refusal":"I can't help.","type":"refusal"}`
	if got := partEvents(t, events); got != wantParts {
		t.Fatalf("parts =\n%s\nwant\n%s", got, wantParts)
	}
	item := `{"content":[{"refusal":"I can't help.","type":"refusal"}],"id":"msg_r_0","role":"assistant","status":"completed","type":"message"}`
	if got := compact(t, events[len(events)-2].Data["item"]); got != item {
		t.Fatalf("item done = %s", got)
	}
	completed := events[len(events)-1].Data["response"].(map[string]any)
	if got := compact(t, completed["output"]); got != "["+item+"]" || completed["status"] != "completed" {
		t.Fatalf("completed = %v", completed)
	}
}

// Text and refusal fragments are parts of one message in arrival order; the completed
// output, replayed as the next input, sends text as content and the refusal as refusal.
func TestStreamMixedTextAndRefusalReplays(t *testing.T) {
	upstream := &fakeUpstream{events: []string{
		`{"id":"chatcmpl-m","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"hm"}}]}`,
		`{"id":"chatcmpl-m","choices":[{"index":0,"delta":{"content":"A"}}]}`,
		`{"id":"chatcmpl-m","choices":[{"index":0,"delta":{"content":"a","refusal":"B"}}]}`,
		`{"id":"chatcmpl-m","choices":[{"index":0,"delta":{"refusal":"b"}}]}`,
		`{"id":"chatcmpl-m","choices":[{"index":0,"delta":{"content":"C"}}]}`,
		`{"id":"chatcmpl-m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_x","type":"function","function":{"name":"read","arguments":"{}"}}]}}]}`,
		`{"id":"chatcmpl-m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	}}
	_, _, events, _ := serve(t, upstream, "", `{"model":"m","stream":true,"input":"go"}`)
	want := "created,in_progress,output_item.added,reasoning_text.delta,reasoning_text.done,output_item.done," +
		"output_item.added,content_part.added,output_text.delta,output_text.delta,output_text.done,content_part.done," +
		"content_part.added,refusal.delta,refusal.delta,refusal.done,content_part.done," +
		"content_part.added,output_text.delta,output_text.done,content_part.done,output_item.done," +
		"output_item.added,function_call_arguments.delta,function_call_arguments.done,output_item.done,completed"
	if got := names(events); got != want {
		t.Fatalf("events =\n%s\nwant\n%s", got, want)
	}
	wantParts := `content_part.added msg_m_1 1 0 {"annotations":[],"text":"","type":"output_text"}
output_text.delta msg_m_1 1 0 "A"
output_text.delta msg_m_1 1 0 "a"
output_text.done msg_m_1 1 0 "Aa"
content_part.done msg_m_1 1 0 {"annotations":[],"text":"Aa","type":"output_text"}
content_part.added msg_m_1 1 1 {"refusal":"","type":"refusal"}
refusal.delta msg_m_1 1 1 "B"
refusal.delta msg_m_1 1 1 "b"
refusal.done msg_m_1 1 1 "Bb"
content_part.done msg_m_1 1 1 {"refusal":"Bb","type":"refusal"}
content_part.added msg_m_1 1 2 {"annotations":[],"text":"","type":"output_text"}
output_text.delta msg_m_1 1 2 "C"
output_text.done msg_m_1 1 2 "C"
content_part.done msg_m_1 1 2 {"annotations":[],"text":"C","type":"output_text"}`
	if got := partEvents(t, events); got != wantParts {
		t.Fatalf("parts =\n%s\nwant\n%s", got, wantParts)
	}
	message := `{"content":[{"annotations":[],"text":"Aa","type":"output_text"},{"refusal":"Bb","type":"refusal"},{"annotations":[],"text":"C","type":"output_text"}],"id":"msg_m_1","role":"assistant","status":"completed","type":"message"}`
	var itemDone string
	for _, one := range events {
		if one.Type == "response.output_item.done" && one.Data["output_index"] == float64(1) {
			itemDone = compact(t, one.Data["item"])
		}
	}
	if itemDone != message {
		t.Fatalf("item done = %s", itemDone)
	}
	output := events[len(events)-1].Data["response"].(map[string]any)["output"].([]any)
	if len(output) != 3 || compact(t, output[1]) != message {
		t.Fatalf("completed output = %s", compact(t, output))
	}

	// The completed output as the history of the next request.
	history := []any{map[string]any{"type": "message", "role": "user", "content": "go"}}
	history = append(history, output...)
	history = append(history, map[string]any{"type": "function_call_output", "call_id": "call_x", "output": "ok"})
	input, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	config := mustConfig(t, `{"echo_reasoning_field":"reasoning_content"}`, "")
	got := translatedMessages(t, config, string(input))
	wantMessages := `[{"content":"go","role":"user"},` +
		`{"content":"AaC","reasoning_content":"hm","refusal":"Bb","role":"assistant","tool_calls":[{"function":{"arguments":"{}","name":"read"},"id":"call_x","type":"function"}]},` +
		`{"content":"ok","role":"tool","tool_call_id":"call_x"}]`
	if got != wantMessages {
		t.Fatalf("messages =\n%s\nwant\n%s", got, wantMessages)
	}
}

func TestJSONCompletionRefusalIsARefusalPart(t *testing.T) {
	upstream := &fakeUpstream{contentType: "application/json", body: `{"id":"chatcmpl-j","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"No."},"finish_reason":"stop"}]}`}
	_, _, events, _ := serve(t, upstream, "", `{"model":"m","stream":true,"input":"go"}`)
	completed := events[len(events)-1].Data["response"].(map[string]any)
	want := `[{"content":[{"refusal":"No.","type":"refusal"}],"id":"msg_j_0","role":"assistant","status":"completed","type":"message"}]`
	if got := compact(t, completed["output"]); got != want || events[len(events)-1].Type != "response.completed" {
		t.Fatalf("output = %s (%s)", got, events[len(events)-1].Type)
	}
	if !strings.Contains(names(events), "refusal.delta,refusal.done,content_part.done,output_item.done,completed") {
		t.Fatalf("events = %s", names(events))
	}
}

// A failed generation does not finish an open refusal part.
func TestFailedStreamLeavesRefusalOpen(t *testing.T) {
	upstream := &fakeUpstream{events: []string{
		`{"id":"chatcmpl-f","choices":[{"index":0,"delta":{"refusal":"No"}}]}`,
		`{"id":"chatcmpl-f","choices":[{"index":0,"delta":{},"finish_reason":"error"}]}`,
		`[DONE]`,
	}}
	_, _, events, _ := serve(t, upstream, "", `{"model":"m","stream":true,"input":"go"}`)
	want := "created,in_progress,output_item.added,content_part.added,refusal.delta,failed"
	if got := names(events); got != want {
		t.Fatalf("events =\n%s\nwant\n%s", got, want)
	}
}

func TestAssistantRefusalHistory(t *testing.T) {
	config := mustConfig(t, "", "")
	for name, test := range map[string]struct{ input, want string }{
		"refusal only": {
			`[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"No."}]}]`,
			`[{"content":"","refusal":"No.","role":"assistant"}]`,
		},
		"parts in order, no delimiter": {
			`[{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"R1"},{"type":"output_text","text":"T1"},{"type":"refusal","refusal":"R2"},{"type":"output_text","text":"T2"}]}]`,
			`[{"content":"T1T2","refusal":"R1R2","role":"assistant"}]`,
		},
		"text only has no refusal": {
			`[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"T"}]}]`,
			`[{"content":"T","role":"assistant"}]`,
		},
		"empty refusal part sends no refusal": {
			`[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"T"},{"type":"refusal","refusal":""}]}]`,
			`[{"content":"T","role":"assistant"}]`,
		},
	} {
		if got := translatedMessages(t, config, test.input); got != test.want {
			t.Errorf("%s: messages =\n%s\nwant\n%s", name, got, test.want)
		}
	}
	_, _, apiErr := translateRequest(config, []byte(`{"model":"m","input":[{"type":"message","role":"system","content":[{"type":"refusal","refusal":"x"}]}]}`))
	if apiErr == nil || apiErr.Status != 400 {
		t.Fatalf("a system refusal part: %+v", apiErr)
	}
}

// refusal is a structural field of the assistant message, so a configuration that reads
// reasoning from it or echoes reasoning into it is refused.
func TestRefusalIsNotAReasoningField(t *testing.T) {
	for name, raw := range map[string]string{
		"reasoning field": `{"reasoning_fields":["reasoning_content","refusal"]}`,
		"echo field":      `{"echo_reasoning_field":"refusal"}`,
	} {
		_, err := ParseConfig(json.RawMessage(raw), "")
		if err == nil || !strings.Contains(err.Error(), "refusal") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := ParseConfig(json.RawMessage(`{"reasoning_fields":["refusals"],"echo_reasoning_field":"refusal_text"}`), ""); err != nil {
		t.Fatalf("other names: %v", err)
	}
}
