package geminiadapter

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var testNow = time.Unix(1_700_000_000, 0)

// firstTurn is a translated request with one user message.
func firstTurn(t *testing.T) *Request {
	t.Helper()
	return translate(t, defaultConfig(), `{"model":"gemini-2.5-pro","input":"weather?","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}},{"type":"function","name":"get_time","parameters":{"type":"object"}}]}`)
}

func convertJSON(t *testing.T, request *Request, body string) *Response {
	t.Helper()
	got, err := ConvertInteraction(request, []byte(body), testNow)
	if err != nil {
		t.Fatalf("ConvertInteraction(%s): %v", body, err)
	}
	return got
}

func convertRefused(t *testing.T, request *Request, body string) *OutputError {
	t.Helper()
	got, err := ConvertInteraction(request, []byte(body), testNow)
	if err == nil || got != nil {
		t.Fatalf("ConvertInteraction(%s) = %+v, %v; want only an error", body, got, err)
	}
	var outputErr *OutputError
	if !errors.As(err, &outputErr) {
		t.Fatalf("ConvertInteraction(%s) error %T %v, want *OutputError", body, err, err)
	}
	return outputErr
}

// sameJSON compares two JSON documents by value, numbers by their exact literal.
func sameJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	gotValue, ok := decodeValue(got)
	wantValue, ok2 := decodeValue([]byte(want))
	if !ok || !ok2 || !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

const mixedSteps = `[
	{"type":"thought","signature":"c2lnLTE=","summary":[{"type":"text","text":"check both"}]},
	{"type":"model_output","content":[{"type":"text","text":"Looking up.","annotations":[{"type":"url_citation"}]}]},
	{"type":"function_call","id":"call_a","name":"get_weather","arguments":{ "city" : "Paris", "n": 12345678901234567890123, "f": 0.1000000000000000055511151231257827 }},
	{"type":"thought","summary":[{"type":"text","text":"unsigned"}]},
	{"type":"function_call","id":"call_b","name":"get_time","arguments":{}}
]`

func TestConvertInteractionMixedOutput(t *testing.T) {
	body := `{"id":"int_1","status":"requires_action","model":"gemini-2.5-pro","created":"2025-01-02T03:04:05Z","steps":` + mixedSteps + `,
		"usage":{"total_input_tokens":100,"total_cached_tokens":40,"total_output_tokens":30,"total_thought_tokens":12,"total_tool_use_tokens":7,"total_tokens":142}}`
	got := convertJSON(t, firstTurn(t), body)
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	signed := EncodeThoughts([]Thought{{Signature: "c2lnLTE=", Summary: []Content{{Type: "text", Text: "check both"}}}})
	signedJSON, _ := json.Marshal(signed)
	sameJSON(t, encoded, `{"id":"resp_int_1","object":"response","created_at":1735787045,"status":"completed","model":"gemini-2.5-pro",
		"output":[
			{"type":"reasoning","id":"rs_int_1_0","summary":[{"type":"summary_text","text":"check both"}],"encrypted_content":`+string(signedJSON)+`},
			{"type":"message","id":"msg_int_1_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Looking up.","annotations":[]}]},
			{"type":"function_call","id":"fc_int_1_2","status":"completed","call_id":"call_a","name":"get_weather","arguments":"{\"city\":\"Paris\",\"n\":12345678901234567890123,\"f\":0.1000000000000000055511151231257827}"},
			{"type":"reasoning","id":"rs_int_1_3","summary":[{"type":"summary_text","text":"unsigned"}]},
			{"type":"function_call","id":"fc_int_1_4","status":"completed","call_id":"call_b","name":"get_time","arguments":"{}"}
		],
		"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":40},"output_tokens":30,"output_tokens_details":{"reasoning_tokens":12},"total_tokens":142},
		"incomplete_details":null,"error":null}`)
}

// TestConvertInteractionOutputReplays sends a converted output back as the next request's
// history: the signed thought, both calls with exact arguments and their pairing survive.
func TestConvertInteractionOutputReplays(t *testing.T) {
	got := convertJSON(t, firstTurn(t), `{"id":"int_1","status":"requires_action","steps":`+mixedSteps+`}`)
	history := []any{map[string]any{"role": "user", "content": "weather?"}}
	for _, item := range got.Output {
		history = append(history, item)
	}
	history = append(history,
		map[string]any{"type": "function_call_output", "call_id": "call_a", "output": "sunny"},
		map[string]any{"type": "function_call_output", "call_id": "call_b", "output": "noon"})
	next := translate(t, defaultConfig(), `{"model":"gemini-2.5-pro","input":`+string(mustJSON(t, history))+`}`)
	want := `[{"type":"user_input","content":[{"type":"text","text":"weather?"}]},` +
		`{"type":"thought","signature":"c2lnLTE=","summary":[{"type":"text","text":"check both"}]},` +
		`{"type":"model_output","content":[{"type":"text","text":"Looking up."}]},` +
		`{"type":"function_call","id":"call_a","name":"get_weather","arguments":{"city":"Paris","n":12345678901234567890123,"f":0.1000000000000000055511151231257827}},` +
		`{"type":"function_call","id":"call_b","name":"get_time","arguments":{}},` +
		`{"type":"function_result","name":"get_weather","call_id":"call_a","result":"sunny"},` +
		`{"type":"function_result","name":"get_time","call_id":"call_b","result":"noon"}]`
	if stepsJSON(t, next.Steps) != want {
		t.Errorf("replayed steps\n got %s\nwant %s", stepsJSON(t, next.Steps), want)
	}
}

func TestConvertInteractionSkipsEchoedHistory(t *testing.T) {
	request := translate(t, defaultConfig(), `{"model":"m","input":[
		{"role":"user","content":"weather?"},
		{"type":"reasoning","encrypted_content":`+string(mustJSON(t, EncodeThoughts([]Thought{{Signature: "s1"}})))+`},
		{"role":"assistant","content":"Looking up."},
		{"type":"function_call","call_id":"call_a","name":"get_weather","arguments":"{\"t\":1.0,\"big\":12345678901234567890123}"},
		{"type":"function_call_output","call_id":"call_a","output":"sunny"},
		{"role":"user","content":"thanks"}]}`)
	// The echo reorders keys, adds fields and writes 1.0 as 10e-1: still the sent input.
	body := `{"id":"int_2","status":"completed","steps":[
		{"content":[{"text":"weather?","type":"text"}],"type":"user_input"},
		{"type":"thought","signature":"s1"},
		{"type":"model_output","content":[{"type":"text","text":"Looking up.","annotations":[]}]},
		{"type":"function_call","name":"get_weather","id":"call_a","arguments":{"big":12345678901234567890123,"t":10e-1}},
		{"type":"function_result","call_id":"call_a","name":"get_weather","result":"sunny","is_error":false},
		{"type":"user_input","content":[{"type":"text","text":"thanks"}]},
		{"type":"model_output","content":[{"type":"text","text":"You are welcome."}]}]}`
	got := convertJSON(t, request, body)
	if len(got.Output) != 1 || got.Output[0].ID != "msg_int_2_0" || got.Output[0].Content[0].Text != "You are welcome." {
		t.Errorf("output = %+v, want only the new message", got.Output)
	}

	// Output-only reply to the same long input.
	got = convertJSON(t, request, `{"id":"int_3","status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"Bye."}]}]}`)
	if len(got.Output) != 1 || got.Output[0].Content[0].Text != "Bye." {
		t.Errorf("output-only = %+v", got.Output)
	}

	// An echo that repeats only part of the input, or whose numbers differ in value, is
	// not taken for model output.
	for name, steps := range map[string]string{
		"partial":       `[{"type":"user_input","content":[{"type":"text","text":"weather?"}]},{"type":"model_output","content":[{"type":"text","text":"x"}]}]`,
		"number":        strings.Replace(body[strings.Index(body, "["):len(body)-1], "10e-1", "1.0000000000000001", 1),
		"changed input": `[{"type":"user_input","content":[{"type":"text","text":"weather!"}]},{"type":"model_output","content":[{"type":"text","text":"x"}]}]`,
	} {
		err := convertRefused(t, request, `{"id":"i","status":"completed","steps":`+steps+`}`)
		if strings.Contains(err.Message, "weather") || strings.Contains(err.Message, "sunny") {
			t.Errorf("%s: error repeats content: %s", name, err.Message)
		}
	}
}

func TestConvertInteractionRefusesMalformedOutput(t *testing.T) {
	cases := map[string][2]string{
		"repeated call id":        {`[{"type":"function_call","id":"c","name":"get_weather","arguments":{}},{"type":"function_call","id":"c","name":"get_time","arguments":{}}]`, "steps[1]: function_call id is not unique"},
		"call id from history":    {`[{"type":"function_call","id":"old","name":"get_weather","arguments":{}}]`, "steps[0]: function_call id is not unique"},
		"call without id":         {`[{"type":"function_call","name":"get_weather","arguments":{}}]`, "needs a string id"},
		"call without name":       {`[{"type":"function_call","id":"c","arguments":{}}]`, "needs a string name"},
		"call without arguments":  {`[{"type":"function_call","id":"c","name":"get_weather"}]`, "needs an arguments object"},
		"string arguments":        {`[{"type":"function_call","id":"c","name":"get_weather","arguments":"{\"secret\":1}"}]`, "needs an arguments object"},
		"array arguments":         {`[{"type":"function_call","id":"c","name":"get_weather","arguments":[1]}]`, "needs an arguments object"},
		"duplicate argument":      {`[{"type":"function_call","id":"c","name":"get_weather","arguments":{"secret":1,"secret":2}}]`, "without duplicate fields"},
		"nested duplicate":        {`[{"type":"function_call","id":"c","name":"get_weather","arguments":{"a":{"b":{"secret":1,"secret":2}}}}]`, "without duplicate fields"},
		"duplicate in array":      {`[{"type":"function_call","id":"c","name":"get_weather","arguments":{"a":[1,{"secret":1,"secret":2}]}}]`, "without duplicate fields"},
		"duplicate field":         {`[{"type":"function_call","id":"c","id":"d","name":"get_weather","arguments":{}}]`, "steps[0] is not a valid step object"},
		"hosted tool step":        {`[{"type":"google_search_call","id":"g"}]`, "steps[0]: step type is not supported"},
		"missing type":            {`[{"content":[]}]`, "has no step type"},
		"image output":            {`[{"type":"model_output","content":[{"type":"image","data":"AAAA","mime_type":"image/png"}]}]`, "steps[0].content[0]: content type is not supported"},
		"text without text":       {`[{"type":"model_output","content":[{"type":"text"}]}]`, "needs a string text"},
		"image summary":           {`[{"type":"thought","signature":"secret-sig","summary":[{"type":"image","uri":"https://x"}]}]`, "steps[0].summary[0]: content type"},
		"numeric signature":       {`[{"type":"thought","signature":5}]`, "signature is not a string"},
		"input step after output": {`[{"type":"model_output","content":[]},{"type":"function_result","call_id":"c","result":"r"}]`, "steps[1] is a function_result step"},
		"step not an object":      {`["text"]`, "steps[0] is not a valid step object"},
	}
	request := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"q"},{"type":"function_call","call_id":"old","name":"get_weather","arguments":"{}"},{"type":"function_call_output","call_id":"old","output":"r"}]}`)
	for name, tc := range cases {
		err := convertRefused(t, request, `{"id":"i","status":"completed","steps":`+tc[0]+`}`)
		if strings.Contains(err.Message, "secret") || !strings.Contains(err.Message, tc[1]) {
			t.Errorf("%s: message %q, want %q", name, err.Message, tc[1])
		}
	}
	for name, tc := range map[string][2]string{
		"not an object":   {`[]`, "not a valid JSON object"},
		"duplicate field": {`{"id":"i","status":"completed","status":"failed"}`, "not a valid JSON object"},
		"steps not array": {`{"id":"i","status":"completed","steps":{}}`, "not a list"},
		"no steps":        {`{"id":"i","status":"completed"}`, "has no steps"},
		"null steps":      {`{"id":"i","status":"requires_action","steps":null}`, "not a list"},
		"negative usage":  {`{"id":"i","status":"completed","steps":[],"usage":{"total_input_tokens":-1}}`, "negative"},
		"string usage":    {`{"id":"i","status":"completed","steps":[],"usage":{"total_input_tokens":"5"}}`, "usage is not"},
	} {
		if err := convertRefused(t, request, tc[0]); !strings.Contains(err.Message, tc[1]) {
			t.Errorf("%s: %s, want %q", name, err.Message, tc[1])
		}
	}
}

func TestConvertInteractionStatuses(t *testing.T) {
	call := `{"type":"function_call","id":"c1","name":"get_weather","arguments":{"x":1}}`
	text := `{"type":"model_output","content":[{"type":"text","text":"partial"}]}`
	type want struct {
		status, code string
		output       int
		itemStatus   string
	}
	cases := map[string]struct {
		status, steps string
		want          want
	}{
		"completed text":              {"completed", "[" + text + "]", want{"completed", "", 1, "completed"}},
		"completed with call":         {"completed", "[" + call + "]", want{"completed", "", 1, "completed"}},
		"completed empty":             {"completed", "[]", want{"completed", "", 0, ""}},
		"requires_action with call":   {"requires_action", "[" + text + "," + call + "]", want{"completed", "", 2, "completed"}},
		"requires_action without":     {"requires_action", "[" + text + "]", want{"failed", "interaction_requires_action", 1, "completed"}},
		"incomplete call":             {"incomplete", "[" + text + "," + call + "]", want{"incomplete", "", 2, "incomplete"}},
		"budget_exceeded":             {"budget_exceeded", "[" + text + "]", want{"incomplete", "", 1, "incomplete"}},
		"failed":                      {"failed", "[" + call + "]", want{"failed", "interaction_failed", 0, ""}},
		"cancelled":                   {"cancelled", "[" + call + "]", want{"failed", "interaction_cancelled", 0, ""}},
		"requires_continuation":       {"requires_continuation", "[" + text + "]", want{"failed", "interaction_requires_continuation", 0, ""}},
		"failed with malformed steps": {"failed", `[{"type":"google_search_call"}]`, want{"failed", "interaction_failed", 0, ""}},
		"failed with null steps":      {"failed", `null`, want{"failed", "interaction_failed", 0, ""}},
		"failed with steps not array": {"failed", `{}`, want{"failed", "interaction_failed", 0, ""}},
	}
	for name, tc := range cases {
		got := convertJSON(t, firstTurn(t), `{"id":"i","status":"`+tc.status+`","steps":`+tc.steps+`}`)
		code := ""
		if got.Error != nil {
			code = got.Error.Code
			if got.Error.Message == "" {
				t.Errorf("%s: empty error message", name)
			}
		}
		if got.Status != tc.want.status || code != tc.want.code || len(got.Output) != tc.want.output || got.IncompleteDetails != nil {
			t.Errorf("%s: status %s code %q output %d details %v, want %+v", name, got.Status, code, len(got.Output), got.IncompleteDetails, tc.want)
		}
		for _, item := range got.Output {
			if item.Status != tc.want.itemStatus {
				t.Errorf("%s: item %s status %q, want %q", name, item.ID, item.Status, tc.want.itemStatus)
			}
		}
	}
	for _, status := range []string{"in_progress", "", "paused"} {
		err := convertRefused(t, firstTurn(t), `{"id":"i","status":"`+status+`","steps":[`+text+`]}`)
		if !strings.Contains(err.Message, "not a final status") {
			t.Errorf("%q: %s", status, err.Message)
		}
	}
}

func TestConvertInteractionFailureKeepsDiagnostics(t *testing.T) {
	got := convertJSON(t, firstTurn(t), `{"id":"i","status":"failed","errors":[{"code":"https://g/errors/INVALID_ARGUMENT","message":" The input token count exceeds the maximum "},{"message":"second"}],"usage":{"total_input_tokens":5}}`)
	want := &ResponseError{Code: "interaction_failed", Message: "Gemini interaction failed: https://g/errors/INVALID_ARGUMENT The input token count exceeds the maximum; second"}
	if !reflect.DeepEqual(got.Error, want) || got.Usage == nil || got.Usage.InputTokens != 5 {
		t.Errorf("error %+v usage %+v", got.Error, got.Usage)
	}
}

func TestConvertInteractionUsage(t *testing.T) {
	cases := map[string]struct {
		usage string
		want  *Usage
	}{
		"missing":  {``, nil},
		"null":     {`,"usage":null`, nil},
		"no count": {`,"usage":{"input_tokens_by_modality":[]}`, nil},
		"explicit zero": {`,"usage":{"total_input_tokens":0,"total_output_tokens":0,"total_tokens":0}`,
			&Usage{}},
		"no total": {`,"usage":{"total_input_tokens":10,"total_cached_tokens":4,"total_output_tokens":3,"total_thought_tokens":2,"total_tool_use_tokens":9}`,
			&Usage{InputTokens: 10, InputTokensDetails: InputTokensDetails{CachedTokens: 4}, OutputTokens: 3, OutputTokensDetails: OutputTokensDetails{ReasoningTokens: 2}, TotalTokens: 13}},
		"input only":           {`,"usage":{"total_input_tokens":10}`, &Usage{InputTokens: 10, TotalTokens: 10}},
		"authoritative total":  {`,"usage":{"total_input_tokens":10,"total_output_tokens":3,"total_tokens":20}`, &Usage{InputTokens: 10, OutputTokens: 3, TotalTokens: 20}},
		"total only":           {`,"usage":{"total_tokens":7}`, &Usage{TotalTokens: 7}},
		"large cached details": {`,"usage":{"total_input_tokens":2000000,"total_cached_tokens":1500000,"total_output_tokens":1000,"total_tokens":2001000}`, &Usage{InputTokens: 2_000_000, InputTokensDetails: InputTokensDetails{CachedTokens: 1_500_000}, OutputTokens: 1000, TotalTokens: 2_001_000}},
	}
	for name, tc := range cases {
		got := convertJSON(t, firstTurn(t), `{"id":"i","status":"completed","steps":[]`+tc.usage+`}`)
		if !reflect.DeepEqual(got.Usage, tc.want) {
			t.Errorf("%s: usage %+v, want %+v", name, got.Usage, tc.want)
		}
		encoded, _ := json.Marshal(got)
		if hasUsage := strings.Contains(string(encoded), `"usage"`); hasUsage != (tc.want != nil) {
			t.Errorf("%s: usage in JSON = %v: %s", name, hasUsage, encoded)
		}
	}
}

// TestConvertInteractionUsageIsWhatPricingReads checks the fields the pricing wrapper
// reads: cached tokens are part of input_tokens and nothing is added for thoughts or tools.
func TestConvertInteractionUsageIsWhatPricingReads(t *testing.T) {
	got := convertJSON(t, firstTurn(t), `{"id":"i","status":"completed","steps":[],"usage":{"total_input_tokens":1000,"total_cached_tokens":600,"total_output_tokens":50,"total_thought_tokens":20,"total_tool_use_tokens":30,"total_tokens":1080}}`)
	encoded, _ := json.Marshal(map[string]any{"response": got})
	var priced struct {
		Response struct {
			Usage struct {
				InputTokens        int64 `json:"input_tokens"`
				OutputTokens       int64 `json:"output_tokens"`
				InputTokensDetails struct {
					CachedTokens int64 `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal(encoded, &priced); err != nil {
		t.Fatal(err)
	}
	usage := priced.Response.Usage
	if usage.InputTokens != 1000 || usage.InputTokensDetails.CachedTokens != 600 || usage.OutputTokens != 50 {
		t.Errorf("priced usage %+v", usage)
	}
}

func TestConvertInteractionIdentityAndDefaults(t *testing.T) {
	for _, status := range []string{"completed", "failed"} {
		if err := convertRefused(t, firstTurn(t), `{"status":"`+status+`","steps":[]}`); err.Message != "interaction has no id" {
			t.Errorf("%s without id: %s", status, err.Message)
		}
	}
	got := convertJSON(t, firstTurn(t), `{"id":"g","status":"completed","created":"yesterday","steps":[
		{"type":"model_output","content":[{"type":"text","text":""},{"type":"text","text":"a"},{"type":"text","text":"b"}]},
		{"type":"thought"},
		{"type":"function_call","id":"fc_gemini_0","name":"get_weather","arguments":{}}]}`)
	if got.ID != "resp_g" || got.Model != "gemini-2.5-pro" || got.CreatedAt != testNow.Unix() {
		t.Errorf("id %q model %q created %d", got.ID, got.Model, got.CreatedAt)
	}
	ids := map[string]bool{}
	for _, item := range got.Output {
		if ids[item.ID] {
			t.Errorf("duplicate item id %s", item.ID)
		}
		ids[item.ID] = true
	}
	if !reflect.DeepEqual(got.Output[0].Content, []OutputText{{Text: "a"}, {Text: "b"}}) {
		t.Errorf("message content %+v", got.Output[0].Content)
	}
	encoded, _ := json.Marshal(got.Output[1])
	sameJSON(t, encoded, `{"type":"reasoning","id":"rs_g_1","summary":[]}`)
	if call := got.Output[2]; call.ID != "fc_g_2" || call.CallID != "fc_gemini_0" {
		t.Errorf("call item %+v", call)
	}
	encoded, _ = json.Marshal(OutputItem{Type: itemMessage, ID: "msg_x_0", Status: statusCompleted, Role: "assistant"})
	sameJSON(t, encoded, `{"type":"message","id":"msg_x_0","status":"completed","role":"assistant","content":[]}`)
}

func TestCanonicalNumber(t *testing.T) {
	equal := [][2]string{{"1", "1.0"}, {"1", "10e-1"}, {"100", "1e2"}, {"0", "-0.0"}, {"0.1", "1E-1"}, {"-12.50", "-125e-1"}}
	for _, pair := range equal {
		if !sameNumber(pair[0], pair[1]) {
			t.Errorf("%s != %s", pair[0], pair[1])
		}
	}
	different := [][2]string{{"1", "-1"}, {"0.1", "0.10000000000000001"}, {"12345678901234567890123", "12345678901234567890124"}, {"1e99999999999", "1e99999999998"}}
	for _, pair := range different {
		if sameNumber(pair[0], pair[1]) {
			t.Errorf("%s == %s", pair[0], pair[1])
		}
	}
}

// offerRequest is a request declaring get_weather and get_time, with the given extra
// request fields (such as tool_choice).
func offerRequest(t *testing.T, extra string) *Request {
	t.Helper()
	return translate(t, defaultConfig(), `{"model":"m","input":"q"`+extra+`}`)
}

const offeredTools = `,"tools":[{"type":"function","name":"get_weather"},{"type":"function","name":"get_time"}]`

func TestConvertInteractionChecksOfferedFunctions(t *testing.T) {
	weather := `{"type":"function_call","id":"c1","name":"get_weather","arguments":{}}`
	clock := `{"type":"function_call","id":"c2","name":"get_time","arguments":{}}`
	cases := map[string]struct {
		extra, steps string
		allowed      bool
	}{
		"no tools":                    {``, weather, false},
		"no tools, choice none":       {`,"tool_choice":"none"`, weather, false},
		"choice none":                 {offeredTools + `,"tool_choice":"none"`, weather, false},
		"undeclared":                  {offeredTools, `{"type":"function_call","id":"c3","name":"rm_rf","arguments":{}}`, false},
		"named other":                 {offeredTools + `,"tool_choice":{"type":"function","name":"get_time"}`, weather, false},
		"named":                       {offeredTools + `,"tool_choice":{"type":"function","name":"get_time"}`, clock, true},
		"allowed subset other":        {offeredTools + `,"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"get_weather"}]}`, clock, false},
		"allowed subset":              {offeredTools + `,"tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"get_weather"}]}`, weather, true},
		"mixed valid and invalid":     {offeredTools + `,"tool_choice":{"type":"function","name":"get_time"}`, clock + "," + weather, false},
		"invalid after valid message": {offeredTools + `,"tool_choice":"none"`, `{"type":"model_output","content":[{"type":"text","text":"x"}]},` + clock, false},
		"declared, no choice":         {offeredTools, weather + "," + clock, true},
		"auto":                        {offeredTools + `,"tool_choice":"auto"`, clock, true},
		"required":                    {offeredTools + `,"tool_choice":"required"`, weather, true},
	}
	for name, tc := range cases {
		request := offerRequest(t, tc.extra)
		for _, status := range []string{"completed", "requires_action"} {
			body := `{"id":"i","status":"` + status + `","steps":[` + tc.steps + `]}`
			if !tc.allowed {
				err := convertRefused(t, request, body)
				if !strings.Contains(err.Message, "which the request does not offer") {
					t.Errorf("%s/%s: %s", name, status, err.Message)
				}
				continue
			}
			got := convertJSON(t, request, body)
			if got.Status != "completed" {
				t.Errorf("%s/%s: status %s", name, status, got.Status)
			}
		}
	}

	// An incomplete reply runs no call, so a call outside the offer is kept, marked incomplete.
	got := convertJSON(t, offerRequest(t, ""), `{"id":"i","status":"incomplete","steps":[`+weather+`]}`)
	if got.Status != "incomplete" || got.Output[0].Status != "incomplete" {
		t.Errorf("incomplete: %+v", got)
	}

	// Calls in the history are not checked against this request's tools.
	request := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"q"},
		{"type":"function_call","call_id":"old","name":"retired_tool","arguments":"{}"},
		{"type":"function_call_output","call_id":"old","output":"r"}]}`)
	echo := `{"id":"i","status":"completed","steps":[{"type":"user_input","content":[{"type":"text","text":"q"}]},
		{"type":"function_call","id":"old","name":"retired_tool","arguments":{}},
		{"type":"function_result","call_id":"old","name":"retired_tool","result":"r"},
		{"type":"model_output","content":[{"type":"text","text":"done"}]}]}`
	if got := convertJSON(t, request, echo); len(got.Output) != 1 || got.Output[0].Type != itemMessage {
		t.Errorf("history call: %+v", got.Output)
	}
}

func TestConvertInteractionKeepsNestedArguments(t *testing.T) {
	got := convertJSON(t, offerRequest(t, offeredTools), `{"id":"i","status":"completed","steps":[
		{"type":"function_call","id":"c","name":"get_weather","arguments":{"a":[{"k":1},{"k":2.50}],"b":{"k":{"k":1e400}}}}]}`)
	if want := `{"a":[{"k":1},{"k":2.50}],"b":{"k":{"k":1e400}}}`; got.Output[0].Arguments != want {
		t.Errorf("arguments %s, want %s", got.Output[0].Arguments, want)
	}
}

func TestUniqueFields(t *testing.T) {
	for raw, want := range map[string]bool{
		`{}`:                                  true,
		`{"a":{"a":1},"b":[{"a":1},{"a":2}]}`: true,
		`{"a":"a","b":["a","a"]}`:             true,
		`{"a":1,"a":1}`:                       false,
		`{"a":[[{"x":1,"y":{},"x":2}]]}`:      false,
		`{"a":1} {"b":2}`:                     false,
		`{"a":1`:                              false,
		`{"a":}`:                              false,
	} {
		if got := uniqueFields([]byte(raw)); got != want {
			t.Errorf("uniqueFields(%s) = %v, want %v", raw, got, want)
		}
	}
}

func TestConvertInteractionModelOnlyInput(t *testing.T) {
	request := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"assistant","content":"yes"}]}`)
	for name, steps := range map[string]string{
		"same text":      `[{"type":"model_output","content":[{"type":"text","text":"yes"}]}]`,
		"same then more": `[{"type":"model_output","content":[{"type":"text","text":"yes"}]},{"type":"model_output","content":[{"type":"text","text":"more"}]}]`,
	} {
		if err := convertRefused(t, request, `{"id":"i","status":"completed","steps":`+steps+`}`); !strings.Contains(err.Message, "cannot be told from new output") {
			t.Errorf("%s: %s", name, err.Message)
		}
	}
	got := convertJSON(t, request, `{"id":"i","status":"completed","steps":[{"type":"model_output","content":[{"type":"text","text":"no"}]}]}`)
	if len(got.Output) != 1 || got.Output[0].Content[0].Text != "no" {
		t.Errorf("distinct output: %+v", got.Output)
	}
}

func TestConvertInteractionEchoPayloadIsExact(t *testing.T) {
	request := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"q"},
		{"type":"function_call","call_id":"c","name":"f","arguments":"{\"t\":1,\"o\":{\"k\":2}}"},
		{"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":"r"}]}]}`)
	echo := func(arguments, result string) string {
		return `{"id":"i","status":"completed","steps":[{"type":"user_input","content":[{"type":"text","text":"q","annotations":[]}],"meta":1},
			{"type":"function_call","id":"c","name":"f","arguments":` + arguments + `,"signature":"x"},
			{"type":"function_result","call_id":"c","name":"f","result":` + result + `,"is_error":false},
			{"type":"model_output","content":[{"type":"text","text":"new"}]}]}`
	}
	sentResult := stepsJSON(t, request.Steps[2:])
	sentResult = sentResult[strings.Index(sentResult, `"result":`)+len(`"result":`) : len(sentResult)-2]
	got := convertJSON(t, request, echo(`{"o":{"k":2.0},"t":1}`, sentResult))
	if len(got.Output) != 1 || got.Output[0].Content[0].Text != "new" {
		t.Errorf("harmless metadata: %+v", got.Output)
	}
	for name, body := range map[string]string{
		"extra argument":        echo(`{"t":1,"o":{"k":2},"x":true}`, sentResult),
		"nested extra argument": echo(`{"t":1,"o":{"k":2,"x":true}}`, sentResult),
		"extra result key":      echo(`{"t":1,"o":{"k":2}}`, strings.Replace(sentResult, `"text":"r"`, `"text":"r","x":1`, 1)),
		"duplicate in echo":     echo(`{"t":1,"o":{"k":2},"t":1}`, sentResult),
	} {
		if err := convertRefused(t, request, body); !strings.Contains(err.Message, "input steps sent") {
			t.Errorf("%s: %s", name, err.Message)
		}
	}

	objectRequest := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"q"},
		{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},
		{"type":"function_call_output","call_id":"c","output":{"ok":true,"n":{"m":1}}}]}`)
	objectResult := stepsJSON(t, objectRequest.Steps[2:])
	objectResult = objectResult[strings.Index(objectResult, `"result":`)+len(`"result":`) : len(objectResult)-2]
	objectEcho := func(result string) string {
		return `{"id":"i","status":"completed","steps":[{"type":"user_input","content":[{"type":"text","text":"q"}]},
			{"type":"function_call","id":"c","name":"f","arguments":{}},
			{"type":"function_result","call_id":"c","name":"f","result":` + result + `},
			{"type":"model_output","content":[{"type":"text","text":"new"}]}]}`
	}
	if objectResult != `{"ok":true,"n":{"m":1}}` {
		t.Fatalf("object result sent as %s", objectResult)
	}
	convertJSON(t, objectRequest, objectEcho(`{"n":{"m":1.0},"ok":true}`))
	for name, result := range map[string]string{
		"extra key":        `{"ok":true,"n":{"m":1},"injected":1}`,
		"nested extra key": `{"ok":true,"n":{"m":1,"injected":1}}`,
	} {
		if err := convertRefused(t, objectRequest, objectEcho(result)); !strings.Contains(err.Message, "input steps sent") {
			t.Errorf("object result %s: %s", name, err.Message)
		}
	}
}

func TestConvertInteractionMatchesFieldNamesExactly(t *testing.T) {
	call := `{"type":"function_call","id":"c1","name":"get_weather","arguments":{}}`
	got := convertJSON(t, firstTurn(t), `{"id":"i","status":"incomplete","STATUS":"completed","Status":"completed","steps":[`+call+`]}`)
	if got.Status != "incomplete" || got.Output[0].Status != "incomplete" {
		t.Errorf("case alias changed the status: %s / %s", got.Status, got.Output[0].Status)
	}
	if err := convertRefused(t, firstTurn(t), `{"id":"i","Status":"completed","steps":[]}`); !strings.Contains(err.Message, "not a final status") {
		t.Errorf("alias alone: %s", err.Message)
	}
	if err := convertRefused(t, firstTurn(t), `{"id":"i","status":"completed","Steps":[`+call+`]}`); !strings.Contains(err.Message, "has no steps") {
		t.Errorf("steps alias: %s", err.Message)
	}
	got = convertJSON(t, firstTurn(t), `{"id":"i","ID":"other","status":"completed","steps":[],"usage":{"total_tokens":5,"TOTAL_TOKENS":9,"Total_Input_Tokens":3}}`)
	if got.ID != "resp_i" || !reflect.DeepEqual(got.Usage, &Usage{TotalTokens: 5}) {
		t.Errorf("id %s usage %+v", got.ID, got.Usage)
	}
	if err := convertRefused(t, firstTurn(t), `{"id":"i","status":"completed","steps":[],"usage":{"total_tokens":5,"total_tokens":9}}`); !strings.Contains(err.Message, "usage is not") {
		t.Errorf("duplicate usage count: %s", err.Message)
	}
}

// A diagnostic field that contains the key, however often and wherever, even past the cut,
// is replaced whole; clean fields next to it keep their detail, an empty key withholds
// nothing, and input too long is still told from the field as received.
func TestInteractionFailureWithholdsKeyFields(t *testing.T) {
	const key = "AIzaSyntheticKey0123456789"
	diagnostics := []InteractionError{
		{Code: "PERMISSION_DENIED", Message: strings.Repeat("key "+key+" ", 200)},
		{Code: "x/" + key, Message: "clean companion"},
		{Code: "late", Message: strings.Repeat("a", 2*maxDiagnosticBytes) + key},
	}
	got := interactionFailure("interaction_failed", "failed", diagnostics, key).Message
	want := "failed: PERMISSION_DENIED " + withheldKey + "; " + withheldKey + " clean companion; late " + withheldKey
	if got != want {
		t.Errorf("message %q, want %q", got, want)
	}
	if got := interactionFailure("c", "m", diagnostics[1:2], "").Message; got != "m: x/"+key+" clean companion" {
		t.Errorf("empty key: %q", got)
	}
	overflow := []InteractionError{{Message: "The input token count (5) exceeds the maximum number of tokens allowed (4) for " + key + "."}}
	if failure, _ := failureFor(interactionFailed, overflow, key); failure.Code != codeContextOverflow || failure.Message != inputTooLongMessage+": "+withheldKey {
		t.Errorf("overflow: %+v", failure)
	}
}

func TestConvertInteractionUsageOverflow(t *testing.T) {
	counts := `"total_input_tokens":9223372036854775807,"total_output_tokens":1`
	if err := convertRefused(t, firstTurn(t), `{"id":"i","status":"completed","steps":[],"usage":{`+counts+`}}`); !strings.Contains(err.Message, "past the largest total") {
		t.Errorf("overflow: %s", err.Message)
	}
	got := convertJSON(t, firstTurn(t), `{"id":"i","status":"completed","steps":[],"usage":{`+counts+`,"total_tokens":12}}`)
	if got.Usage.TotalTokens != 12 || got.Usage.InputTokens != 9223372036854775807 {
		t.Errorf("authoritative total: %+v", got.Usage)
	}
}

func TestConvertInteractionBoundsDiagnostics(t *testing.T) {
	long := strings.Repeat("é", 700) // 1400 bytes
	got := convertJSON(t, firstTurn(t), `{"id":"i","status":"failed","errors":[{"message":"short"},{"code":"c","message":"`+long+`"},{"message":"never read"}]}`)
	prefix := "Gemini interaction failed: "
	excerpt, found := strings.CutPrefix(got.Error.Message, prefix)
	if !found || len(excerpt) > maxDiagnosticBytes || !utf8.ValidString(excerpt) ||
		!strings.HasPrefix(excerpt, "short; c é") || !strings.HasSuffix(excerpt, "...") || strings.Contains(excerpt, "never") {
		t.Errorf("excerpt (%d bytes) %q", len(excerpt), excerpt)
	}
	if got.Status != "failed" || len(got.Output) != 0 {
		t.Errorf("status %s output %d", got.Status, len(got.Output))
	}
	// A diagnostic that ends just short of the limit leaves no room for the next one.
	got = convertJSON(t, firstTurn(t), `{"id":"i","status":"failed","errors":[{"message":"`+strings.Repeat("a", maxDiagnosticBytes-1)+`"},{"message":"bc"}]}`)
	if excerpt := strings.TrimPrefix(got.Error.Message, prefix); len(excerpt) != maxDiagnosticBytes || !strings.HasSuffix(excerpt, "a...") {
		t.Errorf("edge excerpt %d bytes, ends %q", len(excerpt), excerpt[len(excerpt)-5:])
	}
	for limit, want := range map[int]string{0: "", 1: "a", 2: "a", 3: "aé", 10: "aéb"} {
		if got := utf8Prefix("aéb", limit); got != want {
			t.Errorf("utf8Prefix(%d) = %q, want %q", limit, got, want)
		}
	}
}
