package sessionfs

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadModelAPIDefaultsAndValues(t *testing.T) {
	model, err := hostedToolsModel(t, ``)
	if err != nil || model.API != APIResponses || model.ProtocolSettings != nil {
		t.Fatalf("default: %+v %v", model, err)
	}
	model, err = hostedToolsModel(t, `,"api":"anthropic_messages","anthropic":{"default_max_tokens":4096}`)
	if err != nil || model.API != APIAnthropicMessages || string(model.ProtocolSettings) != `{"default_max_tokens":4096}` || model.APIKeyEnv != "ANTHROPIC_API_KEY" {
		t.Fatalf("anthropic: %+v %v", model, err)
	}
	model, err = hostedToolsModel(t, `,"api":"chat_completions","base_url":"http://localhost:11434/v1","chat_completions":{"max_tokens_field":"max_tokens"}`)
	if err != nil || model.API != APIChatCompletions || string(model.ProtocolSettings) != `{"max_tokens_field":"max_tokens"}` || model.APIKeyEnv != "OPENAI_API_KEY" {
		t.Fatalf("chat: %+v %v", model, err)
	}
	// Without its object a translated model uses the adapter's defaults.
	if _, err := hostedToolsModel(t, `,"api":"anthropic_messages"`); err != nil {
		t.Fatalf("anthropic defaults: %v", err)
	}
}

func TestLoadModelAPIRefusals(t *testing.T) {
	for name, test := range map[string]struct{ extra, want string }{
		"unknown api":         {`,"api":"messages"`, "api must be"},
		"api not a string":    {`,"api":1`, "api"},
		"object of other api": {`,"api":"chat_completions","anthropic":{}`, "anthropic needs api anthropic_messages"},
		"object without api":  {`,"chat_completions":{}`, "chat_completions needs api chat_completions"},
		"hosted tools":        {`,"api":"anthropic_messages","hosted_tools":[{"type":"web_search"}]`, "hosted_tools needs api responses"},
		"bad adapter key":     {`,"api":"anthropic_messages","anthropic":{"listen":"127.0.0.1:1"}`, "anthropic: listen is not used"},
		"bad adapter value":   {`,"api":"anthropic_messages","anthropic":{"default_max_tokens":0}`, "anthropic: config: default_max_tokens"},
		"moved adapter key":   {`,"api":"anthropic_messages","anthropic":{"cache":{"system":true}}`, "anthropic: cache was removed: anthropic.cache moved to cache profiles"},
		"bad chat key":        {`,"api":"chat_completions","chat_completions":{"usage":true}`, "chat_completions: parse"},
		"bad chat value":      {`,"api":"chat_completions","chat_completions":{"system_role":"user"}`, "chat_completions: system_role"},
	} {
		_, err := hostedToolsModel(t, test.extra)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", name, err, test.want)
		}
	}
}

// The sample model files load: the Claude model of sample/jad (with its cache profile from
// sample/jad/cache) and the Chat Completions example.
func TestSampleTranslatedModelsLoad(t *testing.T) {
	for path, api := range map[string]string{
		filepath.Join("..", "..", "..", "sample", "jad", "models", "cheap", "haiku.json"): APIAnthropicMessages,
		filepath.Join("..", "..", "..", "sample", "model-chat-completions.json"):          APIChatCompletions,
	} {
		model, err := loadModel(path, "", "", cacheEnv{Dir: filepath.Join("..", "..", "..", "sample", "jad", "cache")})
		if err != nil || model.API != api {
			t.Errorf("%s: api %q, err %v", path, model.API, err)
		}
	}
}

func TestLoadModelExtraHeaders(t *testing.T) {
	model, err := hostedToolsModel(t, `,"extra_headers":{"HTTP-Referer":"https://jad.example","X-Title":"jad","X-Empty":""}`)
	want := map[string]string{"HTTP-Referer": "https://jad.example", "X-Title": "jad", "X-Empty": ""}
	if err != nil || !maps.Equal(model.ExtraHeaders, want) {
		t.Fatalf("headers = %v, %v", model.ExtraHeaders, err)
	}
	for name, extra := range map[string]string{
		"absent":                  ``,
		"null":                    `,"extra_headers":null`,
		"empty":                   `,"extra_headers":{}`,
		"empty with anthropic":    `,"api":"anthropic_messages","extra_headers":{}`,
		"null with chat":          `,"api":"chat_completions","extra_headers":null`,
		"anthropic own headers":   `,"api":"anthropic_messages","anthropic":{"upstream":{"extra_headers":{"X-A":"b"}}}`,
		"chat own headers":        `,"api":"chat_completions","chat_completions":{"extra_headers":{"X-A":"b"}}`,
		"anthropic empty, spaced": `,"api":"anthropic_messages","extra_headers": { }`,
	} {
		model, err := hostedToolsModel(t, extra)
		if err != nil || model.ExtraHeaders != nil {
			t.Errorf("%s: headers = %v, err %v", name, model.ExtraHeaders, err)
		}
	}
}

func TestLoadModelExtraHeadersRefusals(t *testing.T) {
	for name, test := range map[string]struct{ extra, want string }{
		"not an object":    {`,"extra_headers":["a"]`, "extra_headers must be a JSON object"},
		"string":           {`,"extra_headers":"a"`, "extra_headers must be a JSON object"},
		"null value":       {`,"extra_headers":{"X-A":null}`, "extra_headers.X-A must be a string"},
		"number value":     {`,"extra_headers":{"X-A":1}`, "extra_headers.X-A must be a string"},
		"first bad value":  {`,"extra_headers":{"X-B":1,"X-A":2}`, "extra_headers.X-A must be a string"},
		"reserved":         {`,"extra_headers":{"authorization":"Bearer x"}`, "extra_headers: authorization is set by the Responses client"},
		"bad name":         {`,"extra_headers":{"X Bad":"a"}`, `is not an HTTP header name`},
		"line break":       {`,"extra_headers":{"X-A":"a\nb"}`, "the value of X-A has a line break"},
		"case duplicate":   {`,"extra_headers":{"X-A":"1","x-a":"2"}`, "x-a duplicates X-A"},
		"anthropic api":    {`,"api":"anthropic_messages","extra_headers":{"X-A":"b"}`, "extra_headers needs api responses: with api anthropic_messages the headers go in anthropic.upstream.extra_headers"},
		"chat api":         {`,"api":"chat_completions","extra_headers":{"X-A":"b"}`, "extra_headers needs api responses: with api chat_completions the headers go in chat_completions.extra_headers"},
		"non object, chat": {`,"api":"chat_completions","extra_headers":3`, "extra_headers must be a JSON object"},
	} {
		_, err := hostedToolsModel(t, test.extra)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", name, err, test.want)
		}
	}
}
