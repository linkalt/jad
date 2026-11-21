package sessionfs

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/chatadapter"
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
		filepath.Join("..", "..", "..", "sample", "jad", "models", "cheap", "haiku.json"):   APIAnthropicMessages,
		filepath.Join("..", "..", "..", "sample", "model-chat-completions.json"):            APIChatCompletions,
		filepath.Join("..", "..", "..", "sample", "model-chat-completions-deepseek.json"):   APIChatCompletions,
		filepath.Join("..", "..", "..", "sample", "model-chat-completions-openrouter.json"): APIChatCompletions,
	} {
		model, err := loadModel(path, "", "", cacheEnv{Dir: filepath.Join("..", "..", "..", "sample", "jad", "cache")})
		if err != nil || model.API != api {
			t.Errorf("%s: api %q, err %v", path, model.API, err)
		}
	}
}

// The DeepSeek and OpenRouter examples load through the real loader and chat parser: the
// credential name, endpoint, token field and reasoning echo are the documented ones (echo
// is on for DeepSeek only, by explicit opt-in).
func TestSampleChatProviderExamples(t *testing.T) {
	for file, want := range map[string]struct{ keyEnv, baseURL, tokens, echo string }{
		"model-chat-completions-deepseek.json":   {"DEEPSEEK_API_KEY", "https://api.deepseek.com", "max_tokens", "reasoning_content"},
		"model-chat-completions-openrouter.json": {"OPENROUTER_API_KEY", "https://openrouter.ai/api/v1", "max_completion_tokens", ""},
	} {
		model, err := loadModel(filepath.Join("..", "..", "..", "sample", file), "", "", cacheEnv{})
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		config, err := chatadapter.ParseConfig(model.ProtocolSettings, model.BaseURL)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if model.APIKeyEnv != want.keyEnv || model.BaseURL != want.baseURL || config.MaxTokensField != want.tokens || config.EchoReasoningField != want.echo {
			t.Errorf("%s: key %q url %q tokens %q echo %q, want %+v", file, model.APIKeyEnv, model.BaseURL, config.MaxTokensField, config.EchoReasoningField, want)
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

// api_key_env defaults to DEEPSEEK_API_KEY for a chat_completions model on DeepSeek's
// official API only, whatever its provider label; the handler reads the same base_url and
// picks max_tokens. Other origins, protocols and explicit values are unchanged.
func TestLoadModelDeepSeekDefaults(t *testing.T) {
	for name, test := range map[string]struct{ fields, keyEnv, tokens string }{
		"official v1":           {`"provider":"openai","api":"chat_completions","base_url":"https://api.deepseek.com/v1"`, "DEEPSEEK_API_KEY", "max_tokens"},
		"official beta":         {`"provider":"deepseek","api":"chat_completions","base_url":"https://API.DEEPSEEK.com:443/beta/"`, "DEEPSEEK_API_KEY", "max_tokens"},
		"official openrouter":   {`"provider":"openrouter","api":"chat_completions","base_url":"https://api.deepseek.com"`, "DEEPSEEK_API_KEY", "max_tokens"},
		"official query text":   {`"api":"chat_completions","base_url":"https://api.deepseek.com/v1?x=openrouter.ai"`, "DEEPSEEK_API_KEY", "max_tokens"},
		"explicit key":          {`"api":"chat_completions","base_url":"https://api.deepseek.com","api_key_env":"MY_KEY","chat_completions":{"max_tokens_field":"max_completion_tokens"}`, "MY_KEY", "max_completion_tokens"},
		"other port":            {`"api":"chat_completions","base_url":"https://api.deepseek.com:8443/v1"`, "OPENAI_API_KEY", "max_completion_tokens"},
		"http":                  {`"api":"chat_completions","base_url":"http://api.deepseek.com/v1"`, "OPENAI_API_KEY", "max_completion_tokens"},
		"userinfo":              {`"api":"chat_completions","base_url":"https://u:p@api.deepseek.com/v1"`, "OPENAI_API_KEY", "max_completion_tokens"},
		"lookalike":             {`"api":"chat_completions","base_url":"https://api.deepseek.com.example.net/v1"`, "OPENAI_API_KEY", "max_completion_tokens"},
		"proxy path":            {`"api":"chat_completions","base_url":"https://proxy.example/api.deepseek.com/v1"`, "OPENAI_API_KEY", "max_completion_tokens"},
		"label only":            {`"provider":"deepseek","api":"chat_completions","base_url":"https://proxy.example/v1"`, "OPENAI_API_KEY", "max_completion_tokens"},
		"openrouter host":       {`"api":"chat_completions","base_url":"https://openrouter.ai/api/v1"`, "OPENROUTER_API_KEY", "max_completion_tokens"},
		"openrouter label":      {`"provider":"openrouter","api":"chat_completions"`, "OPENROUTER_API_KEY", "max_completion_tokens"},
		"responses on deepseek": {`"api":"responses","base_url":"https://api.deepseek.com/v1"`, "OPENAI_API_KEY", ""},
		"anthropic on deepseek": {`"api":"anthropic_messages","base_url":"https://api.deepseek.com/anthropic"`, "ANTHROPIC_API_KEY", ""},
	} {
		path := filepath.Join(t.TempDir(), "model.json")
		if err := os.WriteFile(path, []byte(`{"schema_version":1,"model":"m",`+test.fields+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		model, err := loadModel(path, "", "", cacheEnv{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if model.APIKeyEnv != test.keyEnv {
			t.Errorf("%s: api_key_env = %q, want %q", name, model.APIKeyEnv, test.keyEnv)
		}
		if test.tokens == "" {
			continue
		}
		config, err := chatadapter.ParseConfig(model.ProtocolSettings, model.BaseURL)
		if err != nil || config.MaxTokensField != test.tokens {
			t.Errorf("%s: handler max_tokens_field = %v (err %v), want %q", name, config, err, test.tokens)
		}
	}
}
