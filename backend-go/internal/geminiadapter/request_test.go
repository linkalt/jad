package geminiadapter

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func defaultConfig() *Config {
	config := DefaultConfig()
	return &config
}

func translate(t *testing.T, config *Config, body string) *Request {
	t.Helper()
	got, err := TranslateRequest(config, []byte(body))
	if err != nil {
		t.Fatalf("TranslateRequest(%s): %v", body, err)
	}
	return got
}

// refused runs a request that must fail and returns its *InputError.
func refused(t *testing.T, config *Config, body string) *InputError {
	t.Helper()
	got, err := TranslateRequest(config, []byte(body))
	if err == nil {
		t.Fatalf("TranslateRequest(%s) = %s, want an error", body, got.Body)
	}
	var inputErr *InputError
	if !errors.As(err, &inputErr) {
		t.Fatalf("TranslateRequest(%s) error %T %v, want *InputError", body, err, err)
	}
	return inputErr
}

func TestTranslateRequestMinimal(t *testing.T) {
	got := translate(t, defaultConfig(), `{"model":"gemini-2.5-pro","input":"hi"}`)
	want := `{"input":[{"type":"user_input","content":[{"type":"text","text":"hi"}]}],"model":"gemini-2.5-pro","store":false,"stream":false}`
	if string(got.Body) != want {
		t.Errorf("body =\n%s\nwant\n%s", got.Body, want)
	}
	if got.Model != "gemini-2.5-pro" || got.Stream || len(got.Steps) != 1 || got.Steps[0].Type != "user_input" {
		t.Errorf("request context = %q %v %+v", got.Model, got.Stream, got.Steps)
	}
}

func TestTranslateRequestStreamFlag(t *testing.T) {
	for body, want := range map[string]bool{
		`{"model":"m","input":"x","stream":true}`:  true,
		`{"model":"m","input":"x","stream":false}`: false,
		`{"model":"m","input":"x","stream":null}`:  false,
		`{"model":"m","input":"x"}`:                false,
	} {
		got := translate(t, defaultConfig(), body)
		if got.Stream != want || !strings.Contains(string(got.Body), `"stream":`+boolJSON(want)) {
			t.Errorf("%s: Stream = %v, body %s", body, got.Stream, got.Body)
		}
	}
}

// The request the session runner builds for a model: a role-tagged prompt message, a tool
// round with a replayed signed thought, function tools plus its passthrough settings.
func TestTranslateRequestRunnerShape(t *testing.T) {
	signed := EncodeThoughts([]Thought{{Signature: "sig-1", Summary: []Content{{Type: "text", Text: "plan"}}}})
	body := `{
	 "model":"gemini-3.1-pro-preview",
	 "stream":true,
	 "prompt_cache_key":"session-1",
	 "reasoning":{"effort":"high","summary":"auto"},
	 "max_output_tokens":8192,
	 "temperature":0.2,
	 "text":{"format":{"type":"json_object"}},
	 "input":[
	  {"role":"developer","content":[{"type":"input_text","text":"You are JAD."}]},
	  {"type":"message","role":"user","content":[{"type":"input_text","text":"weather?"}]},
	  {"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":` + string(mustJSON(t, signed)) + `},
	  {"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Oslo\"}"},
	  {"type":"function_call_output","call_id":"call_1","output":"sunny"}],
	 "tools":[{"type":"function","name":"get_weather","description":"Weather","strict":false,"parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}]}`
	got := translate(t, defaultConfig(), body)
	want := `{"generation_config":{"max_output_tokens":8192,"temperature":0.2,"thinking_level":"high","thinking_summaries":"auto"},` +
		`"input":[{"type":"user_input","content":[{"type":"text","text":"weather?"}]},` +
		`{"type":"thought","signature":"sig-1","summary":[{"type":"text","text":"plan"}]},` +
		`{"type":"function_call","id":"call_1","name":"get_weather","arguments":{"city":"Oslo"}},` +
		`{"type":"function_result","name":"get_weather","call_id":"call_1","result":"sunny"}],` +
		`"model":"gemini-3.1-pro-preview",` +
		`"response_format":{"mime_type":"application/json","type":"text"},` +
		`"store":false,"stream":true,"system_instruction":"You are JAD.",` +
		`"tools":[{"type":"function","name":"get_weather","description":"Weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}]}`
	if string(got.Body) != want {
		t.Errorf("body =\n%s\nwant\n%s", got.Body, want)
	}
	if !got.Stream || len(got.Steps) != 4 {
		t.Errorf("Stream = %v, %d steps", got.Stream, len(got.Steps))
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// A request that uses every control at once, with the static extras.
func TestTranslateRequestAllControlsAndExtras(t *testing.T) {
	config := defaultConfig()
	config.ExtraBody = map[string]json.RawMessage{"safety_settings": json.RawMessage(` [ {"category":"x"} ] `), "service_tier": json.RawMessage(`"flex"`)}
	body := `{"model":"m","instructions":"top","input":"hi","tools":[{"type":"function","name":"a"},{"type":"function","name":"b","parameters":{"type":"object"}}],
	 "tool_choice":{"type":"function","name":"b"},"max_output_tokens":1,"temperature":0,"top_p":0,
	 "reasoning":{"effort":"minimal","summary":"none"},
	 "text":{"format":{"type":"json_schema","name":"n","strict":true,"schema":{"type":"object"}}}}`
	got := translate(t, config, body)
	want := `{"generation_config":{"max_output_tokens":1,"temperature":0,"thinking_level":"minimal","thinking_summaries":"none","tool_choice":{"allowed_tools":{"mode":"any","tools":["b"]}},"top_p":0},` +
		`"input":[{"type":"user_input","content":[{"type":"text","text":"hi"}]}],"model":"m",` +
		`"response_format":{"mime_type":"application/json","schema":{"type":"object"},"type":"text"},` +
		`"safety_settings":[{"category":"x"}],"service_tier":"flex","store":false,"stream":false,"system_instruction":"top",` +
		`"tools":[{"type":"function","name":"a"},{"type":"function","name":"b","parameters":{"type":"object"}}]}`
	if string(got.Body) != want {
		t.Errorf("body =\n%s\nwant\n%s", got.Body, want)
	}
	// Every field the adapter writes is one extra_body may not set.
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(got.Body, &wire); err != nil {
		t.Fatal(err)
	}
	for name := range wire {
		if _, extra := config.ExtraBody[name]; !extra && !isReservedBodyField(name) {
			t.Errorf("the adapter writes %s but extra_body may set it", name)
		}
	}
}

func TestTranslateRequestExtrasAreMergedOnceIntoFreshState(t *testing.T) {
	config := defaultConfig()
	config.ExtraBody = map[string]json.RawMessage{"labels": json.RawMessage(`{"team": "a<b"}`)}
	before := mustJSON(t, config)
	first := translate(t, config, `{"model":"m","input":"one"}`)
	second := translate(t, config, `{"model":"m","input":"two","temperature":1}`)
	if !strings.Contains(string(first.Body), `"labels":{"team":"a<b"}`) || strings.Count(string(second.Body), `"labels"`) != 1 {
		t.Errorf("extras: %s / %s", first.Body, second.Body)
	}
	if strings.Contains(string(first.Body), "temperature") || strings.Contains(string(first.Body), "two") {
		t.Errorf("state leaked from the second call into the first: %s", first.Body)
	}
	if string(mustJSON(t, config)) != string(before) {
		t.Error("TranslateRequest changed the config")
	}
	first.Body[0] = 'X'
	if third := translate(t, config, `{"model":"m","input":"one"}`); third.Body[0] != '{' {
		t.Error("two requests share a body buffer")
	}
}

func TestTranslateRequestRefusesExtrasThatBypassValidation(t *testing.T) {
	for _, name := range []string{"model", "tools", "generation_config", "store", "stream", "input"} {
		config := defaultConfig()
		config.ExtraBody = map[string]json.RawMessage{name: json.RawMessage(`1`)}
		_, err := TranslateRequest(config, []byte(`{"model":"m","input":"x"}`))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: error = %v", name, err)
		}
		var inputErr *InputError
		if errors.As(err, &inputErr) {
			t.Errorf("%s: a settings error is reported as the caller's", name)
		}
	}
}

func TestTranslateRequestBodyAndRequiredFields(t *testing.T) {
	for name, tc := range map[string]struct{ body, param string }{
		"not json":      {`nope`, ""},
		"array":         {`[]`, ""},
		"duplicate":     {`{"model":"m","model":"n","input":"x"}`, ""},
		"trailing":      {`{"model":"m","input":"x"} {}`, ""},
		"no model":      {`{"input":"x"}`, "model"},
		"blank model":   {`{"model":"  ","input":"x"}`, "model"},
		"number model":  {`{"model":3,"input":"x"}`, "model"},
		"null model":    {`{"model":null,"input":"x"}`, "model"},
		"bad stream":    {`{"model":"m","input":"x","stream":"yes"}`, "stream"},
		"bad instr":     {`{"model":"m","input":"x","instructions":[]}`, "instructions"},
		"no input":      {`{"model":"m"}`, "input"},
		"input error":   {`{"model":"m","input":[{"type":"web_search_call"}]}`, "input[0]"},
		"input message": {`{"model":"m","input":[{"role":"user","content":[{"type":"input_file"}]}]}`, "input[0].content[0]"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, defaultConfig(), tc.body); got.Param != tc.param {
				t.Errorf("Param = %q (%v), want %q", got.Param, got, tc.param)
			}
		})
	}
	if err := (&InputError{Message: "no param"}); err.Error() != "no param" {
		t.Errorf("Error() = %q", err.Error())
	}
}

func TestTranslateRequestIgnoresBookkeeping(t *testing.T) {
	want := string(translate(t, defaultConfig(), `{"model":"m","input":"x"}`).Body)
	for _, extra := range []string{
		`"metadata":{"a":"b"}`, `"prompt_cache_key":"k"`, `"prompt_cache_retention":null`, `"safety_identifier":"u"`,
		`"user":"u"`, `"stream_options":{"include_obfuscation":false}`, `"stream_options":null`, `"stream_options":{}`,
		`"stream_options":{"include_obfuscation":null}`, `"stream_options":{"other":null}`, `"store":false`, `"background":false`,
		`"truncation":"disabled"`, `"service_tier":"auto"`, `"service_tier":"default"`, `"parallel_tool_calls":true`,
		`"include":[]`, `"include":["reasoning.encrypted_content"]`, `"previous_response_id":null`, `"conversation":null`,
		`"anything":null`, `"tools":[]`, `"tools":null`, `"reasoning":null`, `"text":null`, `"text":{"format":null}`,
		`"tool_choice":null`, `"temperature":null`, `"max_output_tokens":null`, `"instructions":null`, `"reasoning":{}`,
		`"tool_choice":"auto"`, `"tool_choice":"none"`,
	} {
		if got := string(translate(t, defaultConfig(), `{"model":"m","input":"x",`+extra+`}`).Body); got != want {
			t.Errorf("%s changed the request:\n%s", extra, got)
		}
	}
}

func TestTranslateRequestRefusesUnsupportedFields(t *testing.T) {
	for name, tc := range map[string]struct{ extra, param string }{
		"previous":      {`"previous_response_id":"resp_1"`, "previous_response_id"},
		"conversation":  {`"conversation":"conv_1"`, "conversation"},
		"store true":    {`"store":true`, "store"},
		"background":    {`"background":true`, "background"},
		"truncation":    {`"truncation":"auto"`, "truncation"},
		"service tier":  {`"service_tier":"priority"`, "service_tier"},
		"serial calls":  {`"parallel_tool_calls":false`, "parallel_tool_calls"},
		"include other": {`"include":["message.output_text.logprobs"]`, "include"},
		"include text":  {`"include":"reasoning.encrypted_content"`, "include"},
		"logprobs":      {`"top_logprobs":2`, "top_logprobs"},
		"max calls":     {`"max_tool_calls":1`, "max_tool_calls"},
		"prompt":        {`"prompt":{"id":"p"}`, "prompt"},
		"unknown":       {`"frobnicate":1`, "frobnicate"},
		"odd name":      {`"a b\u0000c":1`, ""},
		"retention 24h": {`"prompt_cache_retention":"24h"`, "prompt_cache_retention"},
		"retention mem": {`"prompt_cache_retention":"in_memory"`, "prompt_cache_retention"},
		"retention odd": {`"prompt_cache_retention":1`, "prompt_cache_retention"},
		"obfuscation":   {`"stream_options":{"include_obfuscation":true}`, "stream_options.include_obfuscation"},
		"stream other":  {`"stream_options":{"include_usage":true}`, "stream_options.include_usage"},
	} {
		t.Run(name, func(t *testing.T) {
			got := refused(t, defaultConfig(), `{"model":"m","input":"x",`+tc.extra+`}`)
			if !got.Unsupported || got.Param != tc.param {
				t.Errorf("got %+v, want unsupported at %q", got, tc.param)
			}
		})
	}
}

func TestTranslateRequestRefusesMalformedStreamOptions(t *testing.T) {
	for name, tc := range map[string]struct{ extra, param string }{
		"string":      {`"stream_options":"x"`, "stream_options"},
		"array":       {`"stream_options":[]`, "stream_options"},
		"bool":        {`"stream_options":true`, "stream_options"},
		"duplicate":   {`"stream_options":{"include_obfuscation":false,"include_obfuscation":false}`, "stream_options"},
		"obfus text":  {`"stream_options":{"include_obfuscation":"true"}`, "stream_options.include_obfuscation"},
		"obfus empty": {`"stream_options":{"include_obfuscation":{}}`, "stream_options.include_obfuscation"},
	} {
		t.Run(name, func(t *testing.T) {
			got := refused(t, defaultConfig(), `{"model":"m","input":"x",`+tc.extra+`}`)
			if got.Unsupported || got.Param != tc.param {
				t.Errorf("got %+v, want malformed at %q", got, tc.param)
			}
		})
	}
}

func TestTranslateRequestFieldErrorsAreOrdered(t *testing.T) {
	for i := 0; i < 20; i++ {
		got := refused(t, defaultConfig(), `{"zeta":1,"model":"m","input":"x","alpha":1,"previous_response_id":"p"}`)
		if got.Param != "alpha" {
			t.Fatalf("run %d: Param = %q, want alpha", i, got.Param)
		}
	}
}

func TestTranslateRequestErrorsDoNotEchoTheRequest(t *testing.T) {
	const secret = "SECRET-PAYLOAD-7"
	for name, body := range map[string]string{
		"tool desc":     `{"model":"m","input":"x","tools":[{"type":"function","name":"f","description":"` + secret + `","parameters":[1]}]}`,
		"hosted tool":   `{"model":"m","input":"x","instructions":"` + secret + `","tools":[{"type":"web_search","description":"` + secret + `"}]}`,
		"schema":        `{"model":"m","input":"x","text":{"format":{"type":"json_schema","schema":"` + secret + `"}}}`,
		"unknown field": `{"model":"m","input":"` + secret + `","something":"` + secret + `"}`,
		"bad choice":    `{"model":"m","input":"x","tools":[{"type":"function","name":"f"}],"tool_choice":{"type":"function","name":"g","note":"` + secret + `"}}`,
		"effort":        `{"model":"m","input":"` + secret + `","reasoning":{"effort":"none"}}`,
		"numbers":       `{"model":"m","input":"` + secret + `","temperature":"` + secret + `"}`,
		"toolchoice":    `{"model":"m","input":"x","tool_choice":"` + secret + `"}`,
		"verbosity":     `{"model":"m","input":"x","text":{"verbosity":"` + secret + `"}}`,
		"storetrue":     `{"model":"m","input":"x","store":"` + secret + `"}`,
		"retention":     `{"model":"m","input":"x","prompt_cache_retention":"` + secret + `"}`,
		"obfuscation":   `{"model":"m","input":"x","stream_options":{"include_obfuscation":"` + secret + `"}}`,
	} {
		got, err := TranslateRequest(defaultConfig(), []byte(body))
		if err == nil {
			t.Errorf("%s: accepted: %s", name, got.Body)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error repeats the request: %v", name, err)
		}
	}
}

func TestTranslateRequestKeepsRawValuesAsWritten(t *testing.T) {
	schema := `{"type":"object","description":"a<b>&c \u00e9","properties":{"n":{"type":"integer","maximum":12345678901234567890,"minimum":-0.50}}}`
	got := translate(t, defaultConfig(), `{"model":"m","input":"x","temperature":0.10,"top_p":1e-1,"tools":[{"type":"function","name":"f","parameters":`+schema+`}],`+
		`"text":{"format":{"type":"json_schema","schema":`+schema+`}}}`)
	for _, want := range []string{`"temperature":0.10`, `"top_p":1e-1`, `"parameters":` + schema, `"schema":` + schema} {
		if !strings.Contains(string(got.Body), want) {
			t.Errorf("body lost %s:\n%s", want, got.Body)
		}
	}
	if strings.Contains(string(got.Body), `\u003c`) || strings.Contains(string(got.Body), `\u0026`) {
		t.Errorf("HTML characters were escaped: %s", got.Body)
	}
	if text := translate(t, defaultConfig(), `{"model":"m","input":"a<b & c"}`); !strings.Contains(string(text.Body), `"text":"a<b & c"`) {
		t.Errorf("message text was escaped: %s", text.Body)
	}
}

func TestTranslateRequestStepsMatchTheSentInput(t *testing.T) {
	got := translate(t, defaultConfig(), `{"model":"m","input":[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`)
	var wire struct {
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(got.Body, &wire); err != nil {
		t.Fatal(err)
	}
	if string(wire.Input) != stepsJSON(t, got.Steps) || len(got.Steps) != 3 {
		t.Errorf("input %s differs from Steps %s", wire.Input, stepsJSON(t, got.Steps))
	}
	if !reflect.DeepEqual(got.Steps[1], Step{Type: "model_output", Content: []Content{{Type: "text", Text: "b"}}}) {
		t.Errorf("Steps[1] = %+v", got.Steps[1])
	}
}

func TestTranslateRequestExtrasNullRemovesAndNestedMerges(t *testing.T) {
	config := defaultConfig()
	config.ExtraBody = map[string]json.RawMessage{
		"gone":   json.RawMessage(`null`),
		"labels": json.RawMessage(`{"a":{"b":null,"c":1.50},"keep":[null]}`),
	}
	got := translate(t, config, `{"model":"m","input":"x"}`)
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(got.Body, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["gone"]; ok {
		t.Errorf("a top-level null must not be sent: %s", got.Body)
	}
	if string(wire["labels"]) != `{"a":{"c":1.50},"keep":[null]}` {
		t.Errorf("labels = %s", wire["labels"])
	}
}
