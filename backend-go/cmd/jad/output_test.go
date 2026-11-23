package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// outputModels maps each protocol to a model file that sets what the tests look for.
var outputModels = map[string]string{
	"responses": `{"model":"m-resp","api_key_env":"RESP_KEY","base_url":"https://resp.example/v1",
		"request":{"max_output_tokens":99},
		"extra_headers":{"X-Team":"core"},
		"hosted_tools":[{"type":"web_search"}]}`,
	"chat_completions": `{"model":"m-chat","provider":"x","api":"chat_completions","api_key_env":"CHAT_KEY",
		"base_url":"https://chat.example/v1",
		"chat_completions":{"max_tokens_field":"max_tokens","extra_headers":{"X-Team":"chat"},
			"extra_body":{"top_k":5,"chat_template_kwargs":{"enable_thinking":false}}}}`,
	"anthropic_messages": `{"model":"m-claude","provider":"anthropic","api":"anthropic_messages","api_key_env":"CLAUDE_KEY",
		"base_url":"https://claude.example",
		"anthropic":{"upstream":{"extra_headers":{"X-Team":"claude"}}}}`,
	"gemini_interactions": `{"model":"m-gemini","provider":"google","api":"gemini_interactions","api_key_env":"GEM_KEY",
		"base_url":"https://gemini.example/v1beta",
		"gemini_interactions":{"extra_headers":{"X-Team":"gemini"},"extra_body":{"labels":{"app":"jad"}}}}`,
}

func writeOutputFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func outputModelFile(t *testing.T, api string) string {
	t.Helper()
	return writeOutputFile(t, filepath.Join(t.TempDir(), api+".json"), outputModels[api])
}

// runOutput runs "jad output" with the given standard input and returns what it printed.
func runOutput(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	streams := commandStreams{stdin: strings.NewReader(stdin), stdout: &out, stderr: &bytes.Buffer{}}
	err := dispatchCommand(append([]string{"output"}, args...), streams)
	return out.String(), err
}

// outputJSON runs "jad output" and decodes its JSON object plus the body's fields.
func outputJSON(t *testing.T, stdin string, args ...string) (outputRequest, map[string]any) {
	t.Helper()
	out, err := runOutput(t, stdin, args...)
	if err != nil {
		t.Fatalf("jad output %v: %v", args, err)
	}
	var shown outputRequest
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	var body map[string]any
	if err := json.Unmarshal(shown.Body, &body); err != nil {
		t.Fatalf("body is not a JSON object: %v\n%s", err, shown.Body)
	}
	return shown, body
}

func exitCodeOf(err error) int {
	var exit *exitError
	if errors.As(err, &exit) {
		return exit.code
	}
	if err != nil {
		return exitFailed
	}
	return 0
}

func TestOutputShowsEachProtocolsRealRequest(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-must-not-appear")
	cases := []struct {
		api, url, credential, credentialHeader, team string
		bodyKeys                                     []string
	}{
		{"responses", "https://resp.example/v1/responses", "Bearer <REDACTED:RESP_KEY>", "Authorization", "core", []string{"input", "hosted_tools_checked"}},
		{"chat_completions", "https://chat.example/v1/chat/completions", "Bearer <REDACTED:CHAT_KEY>", "Authorization", "chat", []string{"messages", "top_k", "chat_template_kwargs"}},
		{"anthropic_messages", "https://claude.example/v1/messages", "Bearer <REDACTED:CLAUDE_KEY>", "Authorization", "claude", []string{"messages", "max_tokens"}},
		{"gemini_interactions", "https://gemini.example/v1beta/interactions", "<REDACTED:GEM_KEY>", "X-Goog-Api-Key", "gemini", []string{"input", "labels", "store"}},
	}
	for _, c := range cases {
		t.Run(c.api, func(t *testing.T) {
			out, err := runOutput(t, "", outputModelFile(t, c.api))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "sk-must-not-appear") || strings.Contains(out, outputPlaceholderKey) || strings.Contains(out, `\u003c`) {
				t.Fatalf("credential leaked or HTML escaped:\n%s", out)
			}
			var shown outputRequest
			if err := json.Unmarshal([]byte(out), &shown); err != nil {
				t.Fatal(err)
			}
			if shown.Method != "POST" || shown.URL != c.url || shown.API != c.api {
				t.Fatalf("request = %s %s (%s)", shown.Method, shown.URL, shown.API)
			}
			if shown.Headers[c.credentialHeader] != c.credential {
				t.Fatalf("%s = %q, headers %v", c.credentialHeader, shown.Headers[c.credentialHeader], shown.Headers)
			}
			if shown.Headers["X-Team"] != c.team {
				t.Fatalf("X-Team = %q, headers %v", shown.Headers["X-Team"], shown.Headers)
			}
			var body map[string]any
			if err := json.Unmarshal(shown.Body, &body); err != nil {
				t.Fatal(err)
			}
			if body["stream"] != true {
				t.Fatalf("stream = %v", body["stream"])
			}
			for _, key := range c.bodyKeys {
				if key == "hosted_tools_checked" {
					if !strings.Contains(string(shown.Body), `"web_search"`) {
						t.Fatalf("hosted tool missing: %s", shown.Body)
					}
					continue
				}
				if _, ok := body[key]; !ok {
					t.Fatalf("body has no %q: %s", key, shown.Body)
				}
			}
			if !strings.Contains(string(shown.Body), "Hello") {
				t.Fatalf("default prompt missing: %s", shown.Body)
			}
		})
	}
}

func TestOutputMakesOneAttemptAndNoNetworkCall(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()
	for api, model := range outputModels {
		model = strings.NewReplacer("https://resp.example/v1", server.URL+"/v1", "https://chat.example/v1", server.URL+"/v1",
			"https://claude.example", server.URL, "https://gemini.example/v1beta", server.URL+"/v1beta").Replace(model)
		path := writeOutputFile(t, filepath.Join(t.TempDir(), api+".json"), model)
		model2, err := sessionfs.LoadModelFile(path, sessionfs.LoadModelOptions{})
		if err != nil {
			t.Fatal(err)
		}
		body, err := outputBody(model2, outputInputs{prompt: "x"})
		if err != nil {
			t.Fatal(err)
		}
		shown, err := captureRequest(t.Context(), model2, body)
		if err != nil {
			t.Fatalf("%s: %v", api, err)
		}
		if shown.attempts != 1 {
			t.Fatalf("%s: %d attempts, want 1", api, shown.attempts)
		}
		if !strings.HasPrefix(shown.URL, server.URL) {
			t.Fatalf("%s: url %s", api, shown.URL)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests reached the server", hits.Load())
	}
}

func TestOutputAppliesExtraBodyMergeAndNullRemoval(t *testing.T) {
	chat := writeOutputFile(t, filepath.Join(t.TempDir(), "chat.json"),
		`{"model":"m","api":"chat_completions","base_url":"https://c.example/v1","request":{"temperature":0.5,"reasoning":{"effort":"low"}},
		"chat_completions":{"extra_body":{"temperature":null,"custom":{"a":1}}}}`)
	_, body := outputJSON(t, "", chat)
	if _, ok := body["temperature"]; ok {
		t.Fatalf("null did not remove temperature: %v", body)
	}
	if _, ok := body["reasoning_effort"]; !ok || body["custom"] == nil {
		t.Fatalf("body = %v", body)
	}

	claude := writeOutputFile(t, filepath.Join(t.TempDir(), "claude.json"),
		`{"model":"m","api":"anthropic_messages","anthropic":{"default_profile":{"thinking":"adaptive",
		"extra_body":{"metadata":{"tag":"t"},"top_k":3}}}}`)
	_, body = outputJSON(t, "", "--request", `{"input":"x","user":"u1"}`, claude)
	metadata, _ := body["metadata"].(map[string]any)
	if metadata["user_id"] != "u1" || metadata["tag"] != "t" {
		t.Fatalf("metadata was not merged recursively: %v", body)
	}
	if _, ok := body["top_k"]; ok {
		t.Fatalf("top_k was sent with thinking on: %v", body)
	}
}

func TestOutputFormats(t *testing.T) {
	path := outputModelFile(t, "chat_completions")
	body, err := runOutput(t, "", "--format", "body", "--prompt", "a <b> & c", outputModelFile(t, "responses"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil || decoded["model"] != "m-resp" {
		t.Fatalf("body format = %v: %s", err, body)
	}
	if !strings.Contains(body, "a <b> & c") {
		t.Fatalf("prompt was HTML-escaped:\n%s", body)
	}
	if strings.Contains(body, `"url"`) {
		t.Fatalf("body format has the envelope:\n%s", body)
	}

	text, err := runOutput(t, "", "--format", "text", "--canonical", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"POST https://chat.example/v1/chat/completions\n", "Authorization: Bearer <REDACTED:CHAT_KEY>\n", "canonical Responses request (before translation):", `"input_text"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("text output lacks %q:\n%s", want, text)
		}
	}

	shown, _ := outputJSON(t, "", "--canonical", path)
	if !strings.Contains(string(shown.CanonicalBody), `"input_text"`) {
		t.Fatalf("canonical_body = %s", shown.CanonicalBody)
	}
	shown, _ = outputJSON(t, "", path)
	if len(shown.CanonicalBody) != 0 {
		t.Fatalf("canonical_body without --canonical: %s", shown.CanonicalBody)
	}
}

func TestOutputIgnoredFields(t *testing.T) {
	path := outputModelFile(t, "anthropic_messages")
	shown, _ := outputJSON(t, "", "--request", `{"input":"x","top_logprobs":3}`, path)
	if len(shown.IgnoredFields) != 1 || shown.IgnoredFields[0] != "top_logprobs" {
		t.Fatalf("ignored_fields = %v", shown.IgnoredFields)
	}
	text, err := runOutput(t, "", "--format", "text", "--request", `{"input":"x","top_logprobs":3}`, path)
	if err != nil || !strings.Contains(text, "ignored request fields (not sent): top_logprobs") {
		t.Fatalf("text = %v\n%s", err, text)
	}
}

func TestOutputInputModes(t *testing.T) {
	path := outputModelFile(t, "chat_completions")
	dir := t.TempDir()
	items := writeOutputFile(t, filepath.Join(dir, "items.json"), `[{"role":"user","content":"first"},{"role":"assistant","content":"second"}]`)
	toolFile := writeOutputFile(t, filepath.Join(dir, "tools.json"), `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`)

	t.Run("piped prompt", func(t *testing.T) {
		shown, _ := outputJSON(t, "piped words\n", path)
		if !strings.Contains(string(shown.Body), "piped words") || strings.Contains(string(shown.Body), "Hello") {
			t.Fatalf("body = %s", shown.Body)
		}
	})
	t.Run("blank pipe falls back to the default prompt", func(t *testing.T) {
		shown, _ := outputJSON(t, " \n", path)
		if !strings.Contains(string(shown.Body), "Hello") {
			t.Fatalf("body = %s", shown.Body)
		}
	})
	t.Run("prompt flag beats a pipe", func(t *testing.T) {
		shown, _ := outputJSON(t, "ignored pipe", "--prompt", "flag text", path)
		if !strings.Contains(string(shown.Body), "flag text") || strings.Contains(string(shown.Body), "ignored pipe") {
			t.Fatalf("body = %s", shown.Body)
		}
	})
	t.Run("input file and system prompt", func(t *testing.T) {
		shown, _ := outputJSON(t, "", "--input", "@"+items, "--system", "rules", "--canonical", path)
		body := string(shown.Body)
		for _, want := range []string{"first", "second", "rules"} {
			if !strings.Contains(body, want) {
				t.Fatalf("body lacks %q: %s", want, body)
			}
		}
		if !strings.Contains(string(shown.CanonicalBody), `"role": "system"`) {
			t.Fatalf("canonical = %s", shown.CanonicalBody)
		}
		shown, _ = outputJSON(t, "", "--system", "rules", "--system-role", "developer", "--canonical", outputModelFile(t, "responses"))
		if !strings.Contains(string(shown.Body), `"role": "developer"`) {
			t.Fatalf("body = %s", shown.Body)
		}
	})
	t.Run("input and tools", func(t *testing.T) {
		shown, _ := outputJSON(t, `"from stdin"`, "--input", "-", "--tools", "@"+toolFile, path)
		if !strings.Contains(string(shown.Body), "from stdin") || !strings.Contains(string(shown.Body), `"lookup"`) {
			t.Fatalf("body = %s", shown.Body)
		}
	})
	t.Run("request injects the model name", func(t *testing.T) {
		shown, body := outputJSON(t, `{"input":"raw","max_output_tokens":7}`, "--request", "-", path)
		if body["model"] != "m-chat" || !strings.Contains(string(shown.Body), "raw") {
			t.Fatalf("body = %s", shown.Body)
		}
	})
	t.Run("request keeps its model", func(t *testing.T) {
		_, body := outputJSON(t, "", "--request", `{"model":"other","input":"raw"}`, path)
		if body["model"] != "other" {
			t.Fatalf("model = %v", body["model"])
		}
	})
}

func TestOutputEffortAndPromptCacheKey(t *testing.T) {
	dir := t.TempDir()
	path := writeOutputFile(t, filepath.Join(dir, "m.json"),
		`{"model":"m","efforts":["low","high"],"prompt_cache_key":"session","request":{"reasoning":{"summary":"auto"}}}`)
	shown, body := outputJSON(t, "", "--effort", "high", path)
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" || reasoning["summary"] != "auto" {
		t.Fatalf("reasoning = %v (%s)", reasoning, shown.Body)
	}
	if body["prompt_cache_key"] != "jad-output" {
		t.Fatalf("default key = %v", body["prompt_cache_key"])
	}
	_, body = outputJSON(t, "", "--prompt-cache-key", "mine", path)
	if body["prompt_cache_key"] != "mine" {
		t.Fatalf("explicit key = %v", body["prompt_cache_key"])
	}
	_, body = outputJSON(t, "", "--prompt-cache-key", "", path)
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("explicit empty key was sent: %v", body)
	}
	plain := writeOutputFile(t, filepath.Join(dir, "plain.json"), `{"model":"m"}`)
	_, body = outputJSON(t, "", plain)
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("a model without prompt_cache_key sent one: %v", body)
	}
	if _, err := runOutput(t, "", "--effort", "max", path); err == nil || !strings.Contains(err.Error(), "low, high") {
		t.Fatalf("unlisted effort err = %v", err)
	}
}

func TestOutputCacheProfiles(t *testing.T) {
	root := t.TempDir()
	model := writeOutputFile(t, filepath.Join(root, "models", "cat", "claude.json"),
		`{"model":"c","api":"anthropic_messages","cache_profile":"adv"}`)
	profile := `{"schema_version":1,"mode":"advanced","provider":"anthropic","ttl":"5m","breakpoints":{
		"system":{"enabled":true,"ttl":"5m"},"compaction_cache":{"enabled":false},
		"last_turn":{"enabled":false},"last_step":{"enabled":false}}}`
	t.Setenv("JAD_GLOBAL_DIR", t.TempDir())

	if _, err := runOutput(t, "", model); err == nil || !strings.Contains(err.Error(), "adv") {
		t.Fatalf("a missing profile folder err = %v", err)
	}
	writeOutputFile(t, filepath.Join(root, "cache", "adv.json"), profile)
	args := []string{"--system", "sys", model}
	shown, _ := outputJSON(t, "", args...)
	if !strings.Contains(string(shown.Body), `"cache_control"`) {
		t.Fatalf("the sibling cache folder was not used: %s", shown.Body)
	}

	elsewhere := writeOutputFile(t, filepath.Join(t.TempDir(), "plain.json"), `{"model":"c","api":"anthropic_messages","cache_profile":"adv"}`)
	cache := filepath.Dir(writeOutputFile(t, filepath.Join(t.TempDir(), "profiles", "adv.json"), profile))
	shown, _ = outputJSON(t, "", "--system", "sys", "--cache-dir", cache, elsewhere)
	if !strings.Contains(string(shown.Body), `"cache_control"`) {
		t.Fatalf("--cache-dir was not used: %s", shown.Body)
	}

	global := t.TempDir()
	t.Setenv("JAD_GLOBAL_DIR", global)
	writeOutputFile(t, filepath.Join(global, "cache", "adv.json"), profile)
	shown, _ = outputJSON(t, "", "--system", "sys", elsewhere)
	if !strings.Contains(string(shown.Body), `"cache_control"`) {
		t.Fatalf("the global cache folder was not used: %s", shown.Body)
	}
}

func TestOutputRefusals(t *testing.T) {
	chat := outputModelFile(t, "chat_completions")
	anthropic := outputModelFile(t, "anthropic_messages")
	bad := writeOutputFile(t, filepath.Join(t.TempDir(), "bad.json"), `{"model":"m","api":"nope"}`)

	t.Run("the adapter refuses the request", func(t *testing.T) {
		_, err := runOutput(t, "", "--request", `{"input":"x","tools":[{"type":"web_search"}]}`, chat)
		if err == nil || exitCodeOf(err) != exitFailed || !strings.Contains(err.Error(), "web_search") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a bad model file", func(t *testing.T) {
		if _, err := runOutput(t, "", bad); err == nil || exitCodeOf(err) != exitFailed {
			t.Fatalf("err = %v", err)
		}
		if _, err := runOutput(t, "", filepath.Join(t.TempDir(), "missing.json")); err == nil || exitCodeOf(err) != exitFailed {
			t.Fatalf("missing file err = %v", err)
		}
	})
	t.Run("invalid adapter settings", func(t *testing.T) {
		path := writeOutputFile(t, filepath.Join(t.TempDir(), "m.json"), `{"model":"m","api":"anthropic_messages","anthropic":{"nonsense":1}}`)
		if _, err := runOutput(t, "", path); err == nil {
			t.Fatal("expected a refusal")
		}
	})

	usage := [][]string{
		{},
		{chat, "extra"},
		{"--format", "yaml", chat},
		{"--format", "body", "--canonical", chat},
		{"--request", "{}", "--prompt", "x", chat},
		{"--request", "{}", "--system", "x", chat},
		{"--request", "{}", "--tools", "[]", chat},
		{"--request", "{}", "--prompt-cache-key", "k", chat},
		{"--prompt", "x", "--input", `"y"`, chat},
		{"--prompt", " ", chat},
		{"--system-role", "user", chat},
		{"--input", "-", "--tools", "-", chat},
		{"--request", "[]", chat},
		{"--request", "null", chat},
		{"--input", "42", chat},
		{"--input", "", chat},
		{"--tools", `{"type":"function"}`, chat},
		{"--tools", `[1]`, chat},
		{"--input", "@" + filepath.Join(t.TempDir(), "absent.json"), chat},
		{"--unknown", chat},
		{anthropic, "--prompt", "late flag"},
	}
	for _, args := range usage {
		_, err := runOutput(t, "", args...)
		if err == nil || exitCodeOf(err) != exitUsage {
			t.Errorf("jad output %q: err = %v (exit %d), want a usage error", args, err, exitCodeOf(err))
		}
	}
}

func TestOutputHelp(t *testing.T) {
	for _, flagName := range []string{"-h", "--help"} {
		out, err := runOutput(t, "", flagName)
		var exit *exitError
		if !errors.As(err, &exit) || exit.code != 0 || exit.err != nil {
			t.Fatalf("%s: err = %v", flagName, err)
		}
		if !strings.Contains(out, "usage: jad output") || !strings.Contains(out, "--prompt-cache-key") {
			t.Fatalf("%s: usage = %q", flagName, out)
		}
	}
}

func TestOutputShowsTheSampleModelFiles(t *testing.T) {
	t.Setenv("JAD_GLOBAL_DIR", t.TempDir())
	samples := []string{
		"model-chat-completions.json",
		"model-chat-completions-deepseek.json",
		"model-chat-completions-openrouter.json",
		"model-gemini-interactions.json",
		"jad/models/cheap/haiku.json",
		"jad/models/openai/gpt-fast.json",
		"jad/models/openai/gpt-deep.json",
	}
	for _, sample := range samples {
		t.Run(sample, func(t *testing.T) {
			path := filepath.Join("..", "..", "..", "sample", filepath.FromSlash(sample))
			shown, _ := outputJSON(t, "", path)
			if shown.URL == "" || shown.Method != "POST" || strings.Contains(string(shown.Body), outputPlaceholderKey) {
				t.Fatalf("shown = %+v", shown)
			}
			for name, value := range shown.Headers {
				if strings.Contains(value, outputPlaceholderKey) {
					t.Fatalf("header %s leaks the placeholder: %s", name, value)
				}
			}
		})
	}
}

func TestOutputRedactionLabelWithoutAPIKeyEnv(t *testing.T) {
	headers := redactedHeaders(http.Header{"Authorization": {"Bearer " + outputPlaceholderKey}}, "")
	if headers["Authorization"] != "Bearer <REDACTED>" {
		t.Fatalf("headers = %v", headers)
	}
}

func TestUnescapeHTMLOnlyTouchesStringEscapes(t *testing.T) {
	cases := map[string]string{
		`{"a":"x\u003cy\u003E\u0026"}`:        `{"a":"x<y>&"}`,
		`{"a":"back\\u003c"}`:                 `{"a":"back\\u003c"}`,
		`{"a":"quote\" \u003c","b":"\u00e9"}`: `{"a":"quote\" <","b":"\u00e9"}`,
		`{"a":1}`:                             `{"a":1}`,
	}
	for in, want := range cases {
		got := string(unescapeHTML([]byte(in)))
		if got != want || !json.Valid([]byte(got)) {
			t.Errorf("unescapeHTML(%s) = %s, want %s", in, got, want)
		}
	}
}
