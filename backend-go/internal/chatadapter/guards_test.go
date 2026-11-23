package chatadapter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	deepSeekURL   = "https://api.deepseek.com"
	openRouterURL = "https://openrouter.ai/api/v1"
)

// refused runs body through translateRequest and returns the 400 (nil when it passes).
func refused(t *testing.T, baseURL, configRaw, body string) *apiError {
	t.Helper()
	_, _, apiErr := translateRequest(mustConfig(t, configRaw, baseURL), []byte(body))
	if apiErr != nil && apiErr.Status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %+v", apiErr.Status, apiErr)
	}
	return apiErr
}

type guardCase struct {
	name, baseURL, config, body string
	param                       string // wanted apiError.Param; empty means the request passes
}

func runGuardCases(t *testing.T, cases []guardCase) {
	t.Helper()
	for _, one := range cases {
		apiErr := refused(t, one.baseURL, one.config, one.body)
		switch {
		case one.param == "" && apiErr != nil:
			t.Errorf("%s: refused: %+v", one.name, apiErr)
		case one.param != "" && (apiErr == nil || apiErr.Param != one.param):
			t.Errorf("%s: got %+v, want a 400 on %q", one.name, apiErr, one.param)
		}
	}
}

func request(extra string) string {
	return `{"model":"m","stream":true,"input":"hi"` + extra + `}`
}

const oneTool = `,"tools":[{"type":"function","name":"read","parameters":{"type":"object"}}]`

func TestDeepSeekUserBecomesUserID(t *testing.T) {
	got := translate(t, mustConfig(t, "", deepSeekURL), request(`,"user":"Ab_9-z"`))
	if got["user_id"] != "Ab_9-z" || got["user"] != nil {
		t.Fatalf("body = %v, want user_id and no user", got)
	}
	got = translate(t, mustConfig(t, `{"extra_body":{"user_id":"fixed"}}`, deepSeekURL), request(``))
	if got["user_id"] != "fixed" || got["user"] != nil {
		t.Fatalf("static-only body = %v", got)
	}
	for _, baseURL := range []string{"https://api.deepseek.com.evil.example", "https://proxy.example/v1", openRouterURL} {
		if got := translate(t, mustConfig(t, "", baseURL), request(`,"user":"a b@c"`)); got["user"] != "a b@c" || got["user_id"] != nil {
			t.Errorf("%s: body = %v, want the generic user", baseURL, got)
		}
	}
	runGuardCases(t, []guardCase{
		{"space", deepSeekURL, ``, request(`,"user":"a b"`), "user"},
		{"at sign", deepSeekURL, ``, request(`,"user":"a@b"`), "user"},
		{"non-ASCII", deepSeekURL, ``, request(`,"user":"caf\u00e9"`), "user"},
		{"512 bytes", deepSeekURL, ``, request(`,"user":"` + strings.Repeat("a", 512) + `"`), ""},
		{"513 bytes", deepSeekURL, ``, request(`,"user":"` + strings.Repeat("a", 513) + `"`), "user"},
		{"empty user", deepSeekURL, ``, request(`,"user":""`), ""},
		{"equal static", deepSeekURL, `{"extra_body":{"user_id":"u1"}}`, request(`,"user":"u1"`), ""},
		{"different static", deepSeekURL, `{"extra_body":{"user_id":"u2"}}`, request(`,"user":"u1"`), "user"},
		{"null static", deepSeekURL, `{"extra_body":{"user_id":null}}`, request(`,"user":"u1"`), "user"},
		{"non-string static", deepSeekURL, `{"extra_body":{"user_id":7}}`, request(`,"user":"u1"`), "user"},
		{"other origin ignores static user_id", "https://api.deepseek.com.evil.example", `{"extra_body":{"user_id":"u2"}}`, request(`,"user":"u1"`), ""},
	})
}

func TestDeepSeekRefusesUnsupportedControls(t *testing.T) {
	runGuardCases(t, []guardCase{
		{"parallel false with tools", deepSeekURL, ``, request(oneTool + `,"parallel_tool_calls":false`), "parallel_tool_calls"},
		{"parallel true with tools", deepSeekURL, ``, request(oneTool + `,"parallel_tool_calls":true`), "parallel_tool_calls"},
		{"parallel absent with tools", deepSeekURL, ``, request(oneTool), ""},
		{"parallel without tools is dropped", deepSeekURL, ``, request(`,"parallel_tool_calls":false`), ""},
		// An explicit control with tools is refused whatever extra_body sets for that key.
		{"parallel true, static true", deepSeekURL, `{"extra_body":{"parallel_tool_calls":true}}`, request(oneTool + `,"parallel_tool_calls":true`), "parallel_tool_calls"},
		{"parallel true, static false", deepSeekURL, `{"extra_body":{"parallel_tool_calls":false}}`, request(oneTool + `,"parallel_tool_calls":true`), "parallel_tool_calls"},
		{"parallel false, static null", deepSeekURL, `{"extra_body":{"parallel_tool_calls":null}}`, request(oneTool + `,"parallel_tool_calls":false`), "parallel_tool_calls"},
		{"static parallel only, with tools", deepSeekURL, `{"extra_body":{"parallel_tool_calls":false}}`, request(oneTool), ""},
		{"static parallel, explicit control without tools", deepSeekURL, `{"extra_body":{"parallel_tool_calls":true}}`, request(`,"parallel_tool_calls":false`), ""},
		{"other origin, explicit and static parallel", "https://proxy.example/v1", `{"extra_body":{"parallel_tool_calls":true}}`, request(oneTool + `,"parallel_tool_calls":false`), ""},
		{"other origin forwards parallel", "https://proxy.example/v1", ``, request(oneTool + `,"parallel_tool_calls":false`), ""},
		{"json_schema", deepSeekURL, ``, request(`,"text":{"format":{"type":"json_schema","name":"a","schema":{"type":"object"}}}`), "text.format"},
		{"json_schema with an equal static format", deepSeekURL, `{"extra_body":{"response_format":{"type":"json_schema","json_schema":{"name":"a","schema":{"type":"object"}}}}}`, request(`,"text":{"format":{"type":"json_schema","name":"a","schema":{"type":"object"}}}`), "text.format"},
		{"json_object", deepSeekURL, ``, request(`,"text":{"format":{"type":"json_object"}}`), ""},
		{"text format", deepSeekURL, ``, request(`,"text":{"format":{"type":"text"}}`), ""},
		{"other origin json_schema", "https://proxy.example/v1", ``, request(`,"text":{"format":{"type":"json_schema","name":"a","schema":{"type":"object"}}}`), ""},
	})
}

func TestDeepSeekForcedToolChoiceNeedsThinkingOff(t *testing.T) {
	const required, named = `,"tool_choice":"required"`, `,"tool_choice":{"type":"function","name":"read"}`
	thinking := func(kind string) string { return `{"extra_body":{"thinking":{"type":"` + kind + `"}}}` }
	runGuardCases(t, []guardCase{
		{"required, thinking by default", deepSeekURL, ``, request(oneTool + required), "tool_choice"},
		{"named, thinking by default", deepSeekURL, ``, request(oneTool + named), "tool_choice"},
		{"auto", deepSeekURL, ``, request(oneTool + `,"tool_choice":"auto"`), ""},
		{"none", deepSeekURL, ``, request(oneTool + `,"tool_choice":"none"`), ""},
		{"required without tools is dropped", deepSeekURL, ``, request(required), ""},
		{"required with effort high", deepSeekURL, ``, request(oneTool + required + `,"reasoning":{"effort":"high"}`), "tool_choice"},
		{"required with effort none", deepSeekURL, ``, request(oneTool + required + `,"reasoning":{"effort":"none"}`), ""},
		{"named with effort none", deepSeekURL, ``, request(oneTool + named + `,"reasoning":{"effort":"none"}`), ""},
		{"effort none but thinking enabled", deepSeekURL, thinking("enabled"), request(oneTool + required + `,"reasoning":{"effort":"none"}`), "tool_choice"},
		{"thinking disabled", deepSeekURL, thinking("disabled"), request(oneTool + required), ""},
		{"disabled wins over effort high", deepSeekURL, thinking("disabled"), request(oneTool + required + `,"reasoning":{"effort":"high"}`), ""},
		{"thinking null follows the default", deepSeekURL, `{"extra_body":{"thinking":null}}`, request(oneTool + required), "tool_choice"},
		{"static effort none replaces a request effort", deepSeekURL, `{"extra_body":{"reasoning_effort":"none"}}`, request(oneTool + required + `,"reasoning":{"effort":"high"}`), ""},
		{"static effort null replaces effort none", deepSeekURL, `{"extra_body":{"reasoning_effort":null}}`, request(oneTool + required + `,"reasoning":{"effort":"none"}`), "tool_choice"},
		{"other origin allows required", "https://proxy.example/v1", ``, request(oneTool + required), ""},
	})
}

func TestDeepSeekChecksFilesAndImages(t *testing.T) {
	user := func(part string) string {
		return request(`,"input":[{"type":"message","role":"user","content":[` + part + `]}]`)
	}
	toolResult := func(callID, part string) string {
		return request(`,"input":[{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"},{"type":"function_call_output","call_id":"` + callID + `","output":[` + part + `]}]`)
	}
	file := func(fields string) string { return `{"type":"input_file",` + fields + `}` }
	image := func(url string) string { return `{"type":"input_image","image_url":"` + url + `"}` }
	const dataURL = "data:application/pdf;base64,AAAA"
	webURL := func(length int) string {
		return "https://x.example/" + strings.Repeat("a", length-len("https://x.example/"))
	}
	var cases []guardCase
	for _, path := range []struct {
		name string
		wrap func(part string) string
	}{
		{"user", user},
		{"tool result", func(part string) string { return toolResult("c1", part) }},
		{"orphan tool result", func(part string) string { return toolResult("lost", part) }},
	} {
		cases = append(cases, []guardCase{
			{path.name + ": file_id", deepSeekURL, ``, path.wrap(file(`"file_id":"file-api-1"`)), ""},
			{path.name + ": data URL", deepSeekURL, ``, path.wrap(file(`"file_data":"` + dataURL + `"`)), ""},
			{path.name + ": data URL and filename", deepSeekURL, ``, path.wrap(file(`"file_data":"` + dataURL + `","filename":"a.pdf"`)), ""},
			{path.name + ": both", deepSeekURL, ``, path.wrap(file(`"file_id":"file-api-1","file_data":"` + dataURL + `"`)), "input[1]"},
			{path.name + ": file_id with filename", deepSeekURL, ``, path.wrap(file(`"file_id":"file-api-1","filename":"a.pdf"`)), "input[1]"},
			{path.name + ": raw base64", deepSeekURL, ``, path.wrap(file(`"file_data":"AAAA"`)), "input[1]"},
			{path.name + ": data URL without base64", deepSeekURL, ``, path.wrap(file(`"file_data":"data:text/plain,hello"`)), "input[1]"},
			{path.name + ": data URL, bad alphabet", deepSeekURL, ``, path.wrap(file(`"file_data":"data:application/pdf;base64,!!!!"`)), "input[1]"},
			{path.name + ": data URL, unfinished", deepSeekURL, ``, path.wrap(file(`"file_data":"data:application/pdf;base64,AAA"`)), "input[1]"},
			{path.name + ": data URL, short padding", deepSeekURL, ``, path.wrap(file(`"file_data":"data:application/pdf;base64,AA="`)), "input[1]"},
			{path.name + ": data URL, data after padding", deepSeekURL, ``, path.wrap(file(`"file_data":"data:application/pdf;base64,AA==AA=="`)), "input[1]"},
			{path.name + ": data URL, padded", deepSeekURL, ``, path.wrap(file(`"file_data":"DATA:application/pdf;BASE64,aGk+Pz8/+/8="`)), ""},
			{path.name + ": other origin, bad base64", "https://proxy.example/v1", ``, path.wrap(file(`"file_data":"data:application/pdf;base64,!!!!"`)), ""},
			{path.name + ": image URL of 8192", deepSeekURL, ``, path.wrap(image(webURL(8192))), ""},
			{path.name + ": image URL of 8193", deepSeekURL, ``, path.wrap(image(webURL(8193))), "input[1]"},
			{path.name + ": long data image", deepSeekURL, ``, path.wrap(image("data:image/png;base64," + strings.Repeat("A", 20000))), ""},
			{path.name + ": other origin, both", "https://proxy.example/v1", ``, path.wrap(file(`"file_id":"f","file_data":"AAAA","filename":"a"`)), ""},
			{path.name + ": other origin, long image", "https://proxy.example/v1", ``, path.wrap(image(webURL(9000))), ""},
		}...)
	}
	// 8192 characters, not bytes: 4096 two-byte runes is fine, 8193 is not.
	multibyte := func(count int) string {
		return "https://x.example/" + strings.Repeat("\u00e9", count-len("https://x.example/"))
	}
	cases = append(cases,
		guardCase{"multibyte 8192 characters", deepSeekURL, ``, user(image(multibyte(8192))), ""},
		guardCase{"multibyte 8193 characters", deepSeekURL, ``, user(image(multibyte(8193))), "input[0].content[0]"},
	)
	// The params differ per path: the user path names the content part.
	for index := range cases {
		if cases[index].param == "input[1]" && strings.HasPrefix(cases[index].name, "user") {
			cases[index].param = "input[0].content[0]"
		} else if cases[index].param == "input[1]" {
			cases[index].param = "input[1].output[0]"
		}
	}
	runGuardCases(t, cases)
}

func TestOpenRouterRefusesReasoningEffortWithReasoningObject(t *testing.T) {
	effort := `,"reasoning":{"effort":"high"}`
	runGuardCases(t, []guardCase{
		{"effort with reasoning.effort", openRouterURL, `{"extra_body":{"reasoning":{"effort":"low"}}}`, request(effort), "reasoning"},
		{"effort with reasoning.max_tokens", openRouterURL, `{"extra_body":{"reasoning":{"max_tokens":2000}}}`, request(effort), "reasoning"},
		{"effort with unrelated reasoning options", openRouterURL, `{"extra_body":{"reasoning":{"exclude":true,"enabled":true,"summary":"auto"}}}`, request(effort), ""},
		{"no effort, reasoning.effort", openRouterURL, `{"extra_body":{"reasoning":{"effort":"low"}}}`, request(``), ""},
		{"reasoning.effort null", openRouterURL, `{"extra_body":{"reasoning":{"effort":null,"max_tokens":null}}}`, request(effort), ""},
		{"static reasoning_effort null removes the adapter's", openRouterURL, `{"extra_body":{"reasoning_effort":null,"reasoning":{"effort":"low"}}}`, request(effort), ""},
		{"static reasoning_effort with static reasoning.effort", openRouterURL, `{"extra_body":{"reasoning_effort":"high","reasoning":{"effort":"low"}}}`, request(``), "reasoning"},
		{"non-object reasoning", openRouterURL, `{"extra_body":{"reasoning":"x"}}`, request(effort), ""},
		{"subdomain", "https://eu.openrouter.ai/api/v1", `{"extra_body":{"reasoning":{"max_tokens":9}}}`, request(effort), "reasoning"},
		{"other host", "https://proxy.example/v1", `{"extra_body":{"reasoning":{"effort":"low"}}}`, request(effort), ""},
		{"lookalike host", "https://openrouter.ai.evil.example/v1", `{"extra_body":{"reasoning":{"effort":"low"}}}`, request(effort), ""},
		{"DeepSeek is not OpenRouter", deepSeekURL, `{"extra_body":{"reasoning":{"effort":"low"}}}`, request(effort), ""},
	})
}

func TestStaticResponseFormatMustNotContradictTextFormat(t *testing.T) {
	withFormat := func(format string) string { return request(`,"text":{"format":` + format + `}`) }
	schema := `{"type":"json_schema","name":"a","schema":{"type":"object","properties":{"x":{"type":"string"}}},"strict":true}`
	static := func(value string) string { return `{"extra_body":{"response_format":` + value + `}}` }
	for _, baseURL := range []string{"https://api.openai.com/v1", openRouterURL, "https://proxy.example/v1"} {
		runGuardCases(t, []guardCase{
			{"json_object vs static json_schema", baseURL, static(`{"type":"json_schema","json_schema":{"name":"a","schema":{}}}`), withFormat(`{"type":"json_object"}`), "text.format"},
			{"json_schema vs static json_object", baseURL, static(`{"type":"json_object"}`), withFormat(schema), "text.format"},
			{"json_schema vs a different static schema", baseURL, static(`{"type":"json_schema","json_schema":{"name":"b","schema":{}}}`), withFormat(schema), "text.format"},
			{"explicit text vs static json_object", baseURL, static(`{"type":"json_object"}`), withFormat(`{"type":"text"}`), "text.format"},
			{"explicit text vs static grammar", baseURL, static(`{"type":"grammar","grammar":"root ::= x"}`), withFormat(`{"type":"text"}`), "text.format"},
			{"json_object vs static null", baseURL, static(`null`), withFormat(`{"type":"json_object"}`), "text.format"},
			{"json_object vs static json_object", baseURL, static(`{"type":"json_object"}`), withFormat(`{"type":"json_object"}`), ""},
			{"equal schema, other key order", baseURL, static(`{"json_schema":{"strict":true,"schema":{"properties":{"x":{"type":"string"}},"type":"object"},"name":"a"},"type":"json_schema"}`), withFormat(schema), ""},
			{"explicit text vs static text", baseURL, static(`{"type":"text"}`), withFormat(`{"type":"text"}`), ""},
			{"explicit text vs static null", baseURL, static(`null`), withFormat(`{"type":"text"}`), ""},
			{"static only", baseURL, static(`{"type":"grammar","grammar":"root ::= x"}`), request(``), ""},
			{"static only, empty text", baseURL, static(`{"type":"json_object"}`), request(`,"text":{}`), ""},
			{"static only, null format", baseURL, static(`{"type":"json_object"}`), request(`,"text":{"format":null}`), ""},
			{"static only, text without format", baseURL, static(`{"type":"json_object"}`), request(`,"text":{"verbosity":"low"}`), ""},
			{"dynamic only", baseURL, ``, withFormat(schema), ""},
			// Integers beyond 2^53 compare exactly; equal numbers in another notation agree.
			{"adjacent large consts differ", baseURL, static(`{"type":"json_schema","json_schema":{"name":"a","schema":{"const":9007199254740992}}}`), withFormat(`{"type":"json_schema","name":"a","schema":{"const":9007199254740993}}`), "text.format"},
			{"equal large consts", baseURL, static(`{"type":"json_schema","json_schema":{"name":"a","schema":{"const":9007199254740993}}}`), withFormat(`{"type":"json_schema","name":"a","schema":{"const":9007199254740993}}`), ""},
			{"equal numbers beyond float64", baseURL, static(`{"type":"json_schema","json_schema":{"name":"a","schema":{"maximum":1e400,"minimum":-12345678901234567890123}}}`), withFormat(`{"type":"json_schema","name":"a","schema":{"minimum":-1.2345678901234567890123e22,"maximum":10e399}}`), ""},
			{"equivalent literals", baseURL, static(`{"json_schema":{"schema":{"maximum":1.0,"minimum":0,"multipleOf":0.50},"name":"a"},"type":"json_schema"}`), withFormat(`{"type":"json_schema","name":"a","schema":{"maximum":1,"minimum":-0.0e5,"multipleOf":5e-1}}`), ""},
			{"huge exponents differ", baseURL, static(`{"type":"json_schema","json_schema":{"name":"a","schema":{"maximum":1e999999999999999999999}}}`), withFormat(`{"type":"json_schema","name":"a","schema":{"maximum":1e999999999999999999998}}`), "text.format"},
			{"array order matters", baseURL, static(`{"type":"json_schema","json_schema":{"name":"a","schema":{"enum":[1,2]}}}`), withFormat(`{"type":"json_schema","name":"a","schema":{"enum":[2,1]}}`), "text.format"},
			{"number vs string", baseURL, static(`{"type":"json_schema","json_schema":{"name":"a","schema":{"const":"1"}}}`), withFormat(`{"type":"json_schema","name":"a","schema":{"const":1}}`), "text.format"},
		})
	}
	// Equal and static-only formats reach the wire as written.
	got := translate(t, mustConfig(t, static(`{"type":"grammar","grammar":"g"}`), "https://proxy.example/v1"), request(``))
	if compact(t, got["response_format"]) != `{"grammar":"g","type":"grammar"}` {
		t.Fatalf("response_format = %s", compact(t, got["response_format"]))
	}
}

// A guard answers 400 on the handler before the upstream is called.
func TestGuardRefusalNeverReachesTheUpstream(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(upstream.Close)
	// 127.0.0.1 is not DeepSeek's origin, so use the format guard that applies everywhere.
	for _, one := range []struct{ static, format string }{
		{`{"type":"json_object"}`, `{"type":"text"}`},
		{`{"type":"json_schema","json_schema":{"name":"a","schema":{"const":9007199254740992}}}`, `{"type":"json_schema","name":"a","schema":{"const":9007199254740993}}`},
	} {
		handler := NewHandler(mustConfig(t, `{"extra_body":{"response_format":`+one.static+`}}`, upstream.URL+"/v1"), nil, nil)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(request(`,"text":{"format":`+one.format+`}`))))
		if recorder.Code != http.StatusBadRequest || called || !strings.Contains(recorder.Body.String(), `"param":"text.format"`) {
			t.Fatalf("%s: status %d, upstream called %v, body %s", one.format, recorder.Code, called, recorder.Body.String())
		}
	}
}

// A static response_format is merged into the translated text.format, so the guard
// compares the merged result: repeating or adding nothing passes, changing, adding or
// removing a key is refused.
func TestStaticResponseFormatIsComparedAfterTheMerge(t *testing.T) {
	withFormat := func(format string) string { return request(`,"text":{"format":` + format + `}`) }
	strict := `{"type":"json_schema","name":"a","schema":{"type":"object"},"strict":true}`
	plain := `{"type":"json_schema","name":"a","schema":{"type":"object"}}`
	static := func(value string) string { return `{"extra_body":{"response_format":` + value + `}}` }
	runGuardCases(t, []guardCase{
		{"partial static type", "https://proxy.example/v1", static(`{"type":"json_schema"}`), withFormat(strict), ""},
		{"partial static strict repeats", "https://proxy.example/v1", static(`{"json_schema":{"strict":true}}`), withFormat(strict), ""},
		{"static adds strict", "https://proxy.example/v1", static(`{"json_schema":{"strict":true}}`), withFormat(plain), "text.format"},
		{"static adds a vendor key", "https://proxy.example/v1", static(`{"vendor":1}`), withFormat(plain), "text.format"},
		{"static removes strict", "https://proxy.example/v1", static(`{"json_schema":{"strict":null}}`), withFormat(strict), "text.format"},
		{"static removes an unset key", "https://proxy.example/v1", static(`{"json_schema":{"description":null}}`), withFormat(plain), ""},
		{"static null removes the format", "https://proxy.example/v1", static(`null`), withFormat(plain), "text.format"},
		{"explicit text, static text with a null key", "https://proxy.example/v1", static(`{"type":"text","extra":null}`), withFormat(`{"type":"text"}`), ""},
		{"explicit text, static adds a key", "https://proxy.example/v1", static(`{"type":"text","extra":1}`), withFormat(`{"type":"text"}`), "text.format"},
	})
}
