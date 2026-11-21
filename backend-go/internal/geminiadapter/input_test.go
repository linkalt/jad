package geminiadapter

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func mustConvert(t *testing.T, instructions, input string) *Input {
	t.Helper()
	got, err := ConvertInput(instructions, json.RawMessage(input))
	if err != nil {
		t.Fatalf("ConvertInput(%s): %v", input, err)
	}
	return got
}

// stepsJSON is the steps as they go on the wire.
func stepsJSON(t *testing.T, steps []Step) string {
	t.Helper()
	encoded, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestConvertInputString(t *testing.T) {
	got := mustConvert(t, "be brief", `"hello"`)
	if got.SystemInstruction != "be brief" {
		t.Errorf("SystemInstruction = %q", got.SystemInstruction)
	}
	if want := `[{"type":"user_input","content":[{"type":"text","text":"hello"}]}]`; stepsJSON(t, got.Steps) != want {
		t.Errorf("steps = %s", stepsJSON(t, got.Steps))
	}
}

// The shape the runner sends: a role-tagged prompt message first, then history.
func TestConvertInputRunnerHistory(t *testing.T) {
	input := `[
	 {"role":"developer","content":[{"type":"input_text","text":"You are JAD."}]},
	 {"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
	 {"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"hello","annotations":[]}]},
	 {"role":"system","content":"second rule"},
	 {"type":"message","role":"user","content":"again"}]`
	got := mustConvert(t, "top", input)
	if want := "top\n\nYou are JAD.\n\nsecond rule"; got.SystemInstruction != want {
		t.Errorf("SystemInstruction = %q, want %q", got.SystemInstruction, want)
	}
	want := `[{"type":"user_input","content":[{"type":"text","text":"hi"}]},` +
		`{"type":"model_output","content":[{"type":"text","text":"hello"}]},` +
		`{"type":"user_input","content":[{"type":"text","text":"again"}]}]`
	if stepsJSON(t, got.Steps) != want {
		t.Errorf("steps = %s", stepsJSON(t, got.Steps))
	}
}

func TestConvertInputKeepsAdjacentUserMessagesApart(t *testing.T) {
	got := mustConvert(t, "", `[{"role":"user","content":"a"},{"role":"user","content":[{"type":"input_text","text":"b"},{"type":"input_text","text":""},{"type":"input_text","text":"c"}]},{"role":"user","content":""}]`)
	want := `[{"type":"user_input","content":[{"type":"text","text":"a"}]},` +
		`{"type":"user_input","content":[{"type":"text","text":"b"},{"type":"text","text":"c"}]}]`
	if stepsJSON(t, got.Steps) != want {
		t.Errorf("steps = %s", stepsJSON(t, got.Steps))
	}
	if got.SystemInstruction != "" {
		t.Errorf("SystemInstruction = %q", got.SystemInstruction)
	}
}

func TestConvertInputRefusalIsText(t *testing.T) {
	got := mustConvert(t, "", `[{"role":"assistant","content":[{"type":"refusal","refusal":"no"}]},{"role":"user","content":"x"}]`)
	if want := `[{"type":"model_output","content":[{"type":"text","text":"no"}]},{"type":"user_input","content":[{"type":"text","text":"x"}]}]`; stepsJSON(t, got.Steps) != want {
		t.Errorf("steps = %s", stepsJSON(t, got.Steps))
	}
}

const sig = "c2lnbmF0dXJl"

func geminiReasoning(t *testing.T, thoughts ...Thought) string {
	t.Helper()
	encoded := EncodeThoughts(thoughts)
	if encoded == "" {
		t.Fatal("nothing encoded")
	}
	item, err := json.Marshal(map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": encoded})
	if err != nil {
		t.Fatal(err)
	}
	return string(item)
}

// A multi-call round with thought, interleaved results and matching ids; the Responses item
// ids (fc_*) never reach Gemini, the call ids do.
func TestConvertInputToolRound(t *testing.T) {
	reasoning := geminiReasoning(t, Thought{Signature: sig, Summary: []Content{{Type: "text", Text: "plan"}}})
	input := `[
	 {"role":"user","content":"weather in Paris and Rome?"},
	 ` + reasoning + `,
	 {"type":"function_call","id":"fc_1","call_id":"call-A","name":"weather","arguments":"{\"city\": \"Paris\", \"n\": 12345678901234567890, \"x\": 1.50e2}","status":"completed"},
	 {"type":"function_call","id":"fc_2","call_id":"call-B","name":"weather","arguments":"{\"city\":\"Rome\"}"},
	 {"type":"function_call_output","call_id":"call-B","output":"{\"temp\": 31}"},
	 {"type":"function_call_output","call_id":"call-A","output":[{"type":"input_text","text":"sunny"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]},
	 {"role":"assistant","content":[{"type":"output_text","text":"done"}]}]`
	got := mustConvert(t, "", input)
	want := `[{"type":"user_input","content":[{"type":"text","text":"weather in Paris and Rome?"}]},` +
		`{"type":"thought","signature":"` + sig + `","summary":[{"type":"text","text":"plan"}]},` +
		`{"type":"function_call","id":"call-A","name":"weather","arguments":{"city":"Paris","n":12345678901234567890,"x":1.50e2}},` +
		`{"type":"function_call","id":"call-B","name":"weather","arguments":{"city":"Rome"}},` +
		`{"type":"function_result","name":"weather","call_id":"call-B","result":"{\"temp\": 31}"},` +
		`{"type":"function_result","name":"weather","call_id":"call-A","result":[{"type":"text","text":"sunny"},{"type":"image","data":"AAAA","mime_type":"image/png"}]},` +
		`{"type":"model_output","content":[{"type":"text","text":"done"}]}]`
	if stepsJSON(t, got.Steps) != want {
		t.Errorf("steps =\n%s\nwant\n%s", stepsJSON(t, got.Steps), want)
	}
}

func TestConvertInputCallArguments(t *testing.T) {
	for raw, want := range map[string]string{
		`"{}"`:                           `{}`,
		`" { } "`:                        `{}`,
		`"{\"n\":12345678901234567890}"`: `{"n":12345678901234567890}`,
		`" {\"a\":1} "`:                  `{"a":1}`,
	} {
		input := `[{"type":"function_call","call_id":"c","name":"f","arguments":` + raw + `},{"type":"function_call_output","call_id":"c","output":"ok"}]`
		got := mustConvert(t, "", input)
		if string(got.Steps[0].Arguments) != want {
			t.Errorf("arguments %s -> %s, want %s", raw, got.Steps[0].Arguments, want)
		}
	}
}

func TestConvertInputResultForms(t *testing.T) {
	call := `{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},`
	for output, want := range map[string]string{
		`"plain"`:                `"plain"`,
		`"{\"looks\":\"json\"}"`: `"{\"looks\":\"json\"}"`,
		`""`:                     `""`,
		`[]`:                     `""`,
		`{"temp": 31, "big": 12345678901234567890}`: `{"temp":31,"big":12345678901234567890}`,
		`[{"type":"output_text","text":"a"}]`:       `[{"type":"text","text":"a"}]`,
	} {
		got := mustConvert(t, "", `[`+call+`{"type":"function_call_output","call_id":"c","output":`+output+`}]`)
		if string(got.Steps[1].Result) != want {
			t.Errorf("output %s -> %s, want %s", output, got.Steps[1].Result, want)
		}
	}
}

func TestConvertInputOrphanResultBecomesUserText(t *testing.T) {
	input := `[{"role":"user","content":"q"},
	 {"type":"function_call_output","call_id":"gone","output":"42"},
	 {"type":"function_call_output","call_id":"obj","output":{"a":1}},
	 {"type":"function_call","call_id":"c","name":"f","arguments":"{}"},
	 {"type":"function_call_output","call_id":"c","output":"ok"}]`
	got := mustConvert(t, "", input)
	want := `[{"type":"user_input","content":[{"type":"text","text":"q"}]},` +
		`{"type":"user_input","content":[{"type":"text","text":"Result of tool call gone:"},{"type":"text","text":"42"}]},` +
		`{"type":"user_input","content":[{"type":"text","text":"Result of tool call obj:"},{"type":"text","text":"{\"a\":1}"}]},` +
		`{"type":"function_call","id":"c","name":"f","arguments":{}},` +
		`{"type":"function_result","name":"f","call_id":"c","result":"ok"}]`
	if stepsJSON(t, got.Steps) != want {
		t.Errorf("steps =\n%s\nwant\n%s", stepsJSON(t, got.Steps), want)
	}
}

func TestConvertInputImages(t *testing.T) {
	got := mustConvert(t, "", `[{"role":"user","content":[
	 {"type":"input_image","image_url":"data:IMAGE/JPEG;base64,/9j/4AAQ","detail":"high"},
	 {"type":"input_image","image_url":"https://example.com/a.png"}]}]`)
	want := `[{"type":"user_input","content":[{"type":"image","data":"/9j/4AAQ","mime_type":"image/jpeg"},{"type":"image","uri":"https://example.com/a.png"}]}]`
	if stepsJSON(t, got.Steps) != want {
		t.Errorf("steps = %s", stepsJSON(t, got.Steps))
	}
}

func TestConvertInputReasoningReplay(t *testing.T) {
	signed := geminiReasoning(t, Thought{Signature: sig, Summary: []Content{{Type: "text", Text: "one"}}}, Thought{Summary: []Content{{Type: "text", Text: "unsigned"}}}, Thought{Signature: "c2ln2"})
	unsigned, err := json.Marshal(map[string]any{"type": "reasoning", "encrypted_content": ThoughtTag + `{"thoughts":[{"summary":[{"type":"text","text":"x"}]}]}`})
	if err != nil {
		t.Fatal(err)
	}
	foreign := `{"type":"reasoning","encrypted_content":"[{\"type\":\"thinking\",\"thinking\":\"t\",\"signature\":\"anthropic-sig\"}]"}`
	cases := map[string]string{
		"signed and unsigned thoughts": signed,
		"unsigned only":                string(unsigned),
		"foreign provider":             foreign,
		"openai opaque blob":           `{"type":"reasoning","encrypted_content":"gAAAAABopaque"}`,
		"visible text only":            `{"type":"reasoning","summary":[{"type":"summary_text","text":"visible"}],"content":[{"type":"reasoning_text","text":"raw"}]}`,
		"non-string content":           `{"type":"reasoning","encrypted_content":12}`,
		"null content":                 `{"type":"reasoning","encrypted_content":null}`,
		"damaged tag":                  `{"type":"reasoning","encrypted_content":"` + ThoughtTag + `{\"thoughts\":[{\"signature\":\"s\""}`,
	}
	want := map[string]string{
		"signed and unsigned thoughts": `{"type":"thought","signature":"` + sig + `","summary":[{"type":"text","text":"one"}]},{"type":"thought","signature":"c2ln2"},`,
	}
	for name, item := range cases {
		got := mustConvert(t, "", `[{"role":"user","content":"a"},`+item+`,{"role":"user","content":"b"}]`)
		wantMid := want[name]
		expected := `[{"type":"user_input","content":[{"type":"text","text":"a"}]},` + wantMid +
			`{"type":"user_input","content":[{"type":"text","text":"b"}]}]`
		if stepsJSON(t, got.Steps) != expected {
			t.Errorf("%s: steps =\n%s\nwant\n%s", name, stepsJSON(t, got.Steps), expected)
		}
		if strings.Contains(stepsJSON(t, got.Steps), "anthropic-sig") {
			t.Errorf("%s: foreign signature reached the request", name)
		}
	}
}

func TestConvertInputErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		input       string
		param       string
		unsupported bool
		contains    string
	}{
		"missing":              {input: ``, param: "input"},
		"null":                 {input: `null`, param: "input"},
		"number":               {input: `3`, param: "input"},
		"object":               {input: `{"role":"user"}`, param: "input"},
		"empty string":         {input: `""`, param: "input"},
		"empty list":           {input: `[]`, param: "input"},
		"only system":          {input: `[{"role":"system","content":"x"}]`, param: "input"},
		"item not object":      {input: `["x"]`, param: "input[0]"},
		"item mistyped":        {input: `[{"role":5}]`, param: "input[0]"},
		"unknown item":         {input: `[{"role":"user","content":"a"},{"type":"web_search_call","id":"ws"}]`, param: "input[1]", unsupported: true},
		"unknown role":         {input: `[{"role":"tool","content":"a"}]`, param: "input[0].role"},
		"no role":              {input: `[{"content":"a"}]`, param: "input[0].role"},
		"no content":           {input: `[{"role":"user"}]`, param: "input[0].content"},
		"content number":       {input: `[{"role":"user","content":4}]`, param: "input[0].content"},
		"unknown part":         {input: `[{"role":"user","content":[{"type":"input_audio"}]}]`, param: "input[0].content[0]", unsupported: true},
		"file part":            {input: `[{"role":"user","content":[{"type":"input_file","file_data":"AAAA"}]}]`, param: "input[0].content[0]", unsupported: true},
		"text part no text":    {input: `[{"role":"user","content":[{"type":"input_text"}]}]`, param: "input[0].content[0]"},
		"text part mistyped":   {input: `[{"role":"user","content":[{"type":"input_text","text":5}]}]`, param: "input[0].content"},
		"image file id":        {input: `[{"role":"user","content":[{"type":"input_image","file_id":"file-1"}]}]`, param: "input[0].content[0]", unsupported: true},
		"image no url":         {input: `[{"role":"user","content":[{"type":"input_image"}]}]`, param: "input[0].content[0]"},
		"image gopher":         {input: `[{"role":"user","content":[{"type":"input_image","image_url":"file:///etc/passwd"}]}]`, param: "input[0].content[0]"},
		"image creds":          {input: `[{"role":"user","content":[{"type":"input_image","image_url":"https://u:p@example.com/a.png"}]}]`, param: "input[0].content[0]"},
		"image no host":        {input: `[{"role":"user","content":[{"type":"input_image","image_url":"https:///a.png"}]}]`, param: "input[0].content[0]"},
		"image svg":            {input: `[{"role":"user","content":[{"type":"input_image","image_url":"data:image/svg+xml;base64,AAAA"}]}]`, param: "input[0].content[0]", unsupported: true},
		"image not base64":     {input: `[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png,AAAA"}]}]`, param: "input[0].content[0]"},
		"image bad data":       {input: `[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,@@@"}]}]`, param: "input[0].content[0]"},
		"image line breaks":    {input: `[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AAAA\nAAAA"}]}]`, param: "input[0].content[0]"},
		"image empty data":     {input: `[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,"}]}]`, param: "input[0].content[0]"},
		"assistant image":      {input: `[{"role":"assistant","content":[{"type":"input_image","image_url":"https://example.com/a.png"}]}]`, param: "input[0].content[0]", unsupported: true},
		"system image":         {input: `[{"role":"system","content":[{"type":"input_image","image_url":"https://example.com/a.png"}]}]`, param: "input[0].content[0]", unsupported: true},
		"call no id":           {input: `[{"type":"function_call","name":"f","arguments":"{}"}]`, param: "input[0]"},
		"call no name":         {input: `[{"type":"function_call","call_id":"c","arguments":"{}"}]`, param: "input[0]"},
		"call id is item id":   {input: `[{"type":"function_call","id":"fc_1","name":"f","arguments":"{}"}]`, param: "input[0]"},
		"call no arguments":    {input: `[{"type":"function_call","call_id":"c","name":"f"}]`, param: "input[0].arguments"},
		"call object args":     {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":{"a":1}}]`, param: "input[0].arguments"},
		"call array args":      {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"[1]"}]`, param: "input[0].arguments"},
		"call string args":     {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"\"x\""}]`, param: "input[0].arguments"},
		"call broken args":     {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"{\"a\":"}]`, param: "input[0].arguments"},
		"call empty args":      {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":""}]`, param: "input[0].arguments"},
		"call blank args":      {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"  "}]`, param: "input[0].arguments"},
		"call trailing args":   {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"{} {}"}]`, param: "input[0].arguments"},
		"call repeated":        {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"}]`, param: "input[1]"},
		"call without result":  {input: `[{"role":"user","content":"a"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"}]`, param: "input[1]", contains: `"c"`},
		"first of open calls":  {input: `[{"role":"user","content":"a"},{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"function_call","call_id":"b","name":"f","arguments":"{}"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call","call_id":"d","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"d","output":"x"},{"type":"function_call_output","call_id":"a","output":"x"}]`, param: "input[2]", contains: `"b"`},
		"result repeated":      {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"ok"},{"type":"function_call_output","call_id":"c","output":"again"}]`, param: "input[2]", contains: `"c"`},
		"result before repeat": {input: `[{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call","call_id":"d","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"ok"},{"type":"function_call_output","call_id":"c","output":"again"},{"type":"function_call_output","call_id":"d","output":"ok"}]`, param: "input[3]", contains: `"c"`},
		"result no id":         {input: `[{"type":"function_call_output","output":"x"}]`, param: "input[0]"},
		"result no output":     {input: `[{"type":"function_call_output","call_id":"c"}]`, param: "input[0].output"},
		"result null":          {input: `[{"type":"function_call_output","call_id":"c","output":null}]`, param: "input[0].output"},
		"result number":        {input: `[{"type":"function_call_output","call_id":"c","output":5}]`, param: "input[0].output"},
		"result file part":     {input: `[{"type":"function_call_output","call_id":"c","output":[{"type":"input_file","file_data":"A"}]}]`, param: "input[0].output[0]", unsupported: true},
	} {
		_, err := ConvertInput("", json.RawMessage(tc.input))
		var inputErr *InputError
		if !errors.As(err, &inputErr) {
			t.Errorf("%s: err = %v, want *InputError", name, err)
			continue
		}
		if inputErr.Param != tc.param || inputErr.Unsupported != tc.unsupported {
			t.Errorf("%s: got param %q unsupported %v (%s), want %q %v", name, inputErr.Param, inputErr.Unsupported, inputErr.Message, tc.param, tc.unsupported)
		}
		if tc.contains != "" && !strings.Contains(inputErr.Message, tc.contains) {
			t.Errorf("%s: message %q lacks %s", name, inputErr.Message, tc.contains)
		}
	}
}

// Errors name positions and types, never the user's data.
func TestConvertInputErrorsDoNotEchoData(t *testing.T) {
	secret := "SECRET-DATA-1234"
	for _, input := range []string{
		`[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + secret + `@@"}]}]`,
		`[{"role":"user","content":[{"type":"input_image","image_url":"https://user:` + secret + `@example.com/a.png"}]}]`,
		`[{"type":"function_call","call_id":"c","name":"f","arguments":"{\"k\":\"` + secret + `\""}]`,
		`[{"type":"function_call_output","call_id":"c","output":{"k":"` + secret + `",}}]`,
	} {
		_, err := ConvertInput("", json.RawMessage(input))
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("err = %v for %s", err, input)
		}
	}
}

func TestConvertInputLongNamesAreCut(t *testing.T) {
	_, err := ConvertInput("", json.RawMessage(`[{"type":"`+strings.Repeat("x", 500)+`"}]`))
	if err == nil || len(err.Error()) > 200 {
		t.Errorf("err = %v", err)
	}
}

func TestConvertInputDoesNotReadImagesFromNetwork(t *testing.T) {
	// A reference stays a reference: the URL is passed on untouched (no fetch happens in a
	// pure conversion; there is no HTTP client to fetch with).
	got := mustConvert(t, "", `[{"role":"user","content":[{"type":"input_image","image_url":"http://127.0.0.1:1/x?a=b&c=d"}]}]`)
	if got.Steps[0].Content[0].URI != "http://127.0.0.1:1/x?a=b&c=d" || got.Steps[0].Content[0].Data != "" {
		t.Errorf("content = %+v", got.Steps[0].Content[0])
	}
}
