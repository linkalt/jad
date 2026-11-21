package chatadapter

import "testing"

func translatedMessages(t *testing.T, config *Config, input string) string {
	t.Helper()
	return compact(t, translate(t, config, `{"model":"m","stream":true,"input":`+input+`}`)["messages"])
}

// Reasoning that comes after an assistant message and before a call joins that message,
// after the reasoning it already carries, and is not carried to the next message.
func TestReasoningAttachesToMergedAssistantMessage(t *testing.T) {
	config := mustConfig(t, `{"echo_reasoning_field":"reasoning_content"}`, "")
	got := translatedMessages(t, config, `[
		{"type":"reasoning","content":[{"type":"reasoning_text","text":"first"}]},
		{"type":"message","role":"assistant","content":"hi"},
		{"type":"reasoning","content":[{"type":"reasoning_text","text":"second"}]},
		{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
		{"type":"function_call","call_id":"c2","name":"f","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"a"},
		{"type":"function_call_output","call_id":"c2","output":"b"},
		{"type":"message","role":"assistant","content":"done"}]`)
	want := `[{"content":"hi","reasoning_content":"first\n\nsecond","role":"assistant","tool_calls":[` +
		`{"function":{"arguments":"{}","name":"f"},"id":"c1","type":"function"},` +
		`{"function":{"arguments":"{}","name":"f"},"id":"c2","type":"function"}]},` +
		`{"content":"a","role":"tool","tool_call_id":"c1"},` +
		`{"content":"b","role":"tool","tool_call_id":"c2"},` +
		`{"content":"done","role":"assistant"}]`
	if got != want {
		t.Fatalf("messages =\n%s\nwant\n%s", got, want)
	}
}

func TestReasoningMergedWithoutPriorReasoning(t *testing.T) {
	config := mustConfig(t, `{"echo_reasoning_field":"reasoning_content"}`, "")
	got := translatedMessages(t, config, `[
		{"type":"message","role":"assistant","content":"hi"},
		{"type":"reasoning","content":[{"type":"reasoning_text","text":"why"}]},
		{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"a"}]`)
	want := `[{"content":"hi","reasoning_content":"why","role":"assistant","tool_calls":[` +
		`{"function":{"arguments":"{}","name":"f"},"id":"c1","type":"function"}]},` +
		`{"content":"a","role":"tool","tool_call_id":"c1"}]`
	if got != want {
		t.Fatalf("messages =\n%s\nwant\n%s", got, want)
	}
}

func TestReasoningNotEchoedByDefault(t *testing.T) {
	got := translatedMessages(t, mustConfig(t, "", ""), `[
		{"type":"message","role":"assistant","content":"hi"},
		{"type":"reasoning","content":[{"type":"reasoning_text","text":"why"}]},
		{"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":"a"}]`)
	want := `[{"content":"hi","role":"assistant","tool_calls":[` +
		`{"function":{"arguments":"{}","name":"f"},"id":"c1","type":"function"}]},` +
		`{"content":"a","role":"tool","tool_call_id":"c1"}]`
	if got != want {
		t.Fatalf("messages =\n%s\nwant\n%s", got, want)
	}
}

// A user message without text is a string, never an empty array.
func TestEmptyUserContentIsString(t *testing.T) {
	config := mustConfig(t, "", "")
	for name, content := range map[string]string{
		"null":      `null`,
		"empty":     `[]`,
		"blank":     `[{"type":"input_text","text":""}]`,
		"all blank": `[{"type":"input_text","text":""},{"type":"input_text","text":""}]`,
		"string":    `""`,
	} {
		got := translatedMessages(t, config, `[{"type":"message","role":"user","content":`+content+`}]`)
		if want := `[{"content":"","role":"user"}]`; got != want {
			t.Errorf("%s: messages = %s, want %s", name, got, want)
		}
	}
	got := translatedMessages(t, config, `[{"type":"message","role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_text","text":""},{"type":"input_image","image_url":"data:image/png;base64,AA"}]}]`)
	want := `[{"content":[{"text":"a","type":"text"},{"image_url":{"url":"data:image/png;base64,AA"},"type":"image_url"}],"role":"user"}]`
	if got != want {
		t.Errorf("mixed: %s want %s", got, want)
	}
	if _, _, apiErr := translateRequest(config, []byte(`{"model":"m","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":""},{"type":"input_audio"}]}]}`)); apiErr == nil {
		t.Error("unsupported part accepted")
	}
}
