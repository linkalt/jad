package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/headless"
	"jad/backend-go/internal/sessionfs"
)

// translatorFixture is the layout fixture with dev/coder's model served by a fake
// provider of another protocol, and the skill tool on (its hello skill says "file body 42").
func translatorFixture(t *testing.T, model map[string]any) *layoutFixture {
	t.Helper()
	f := newLayoutFixture(t)
	for rel, value := range map[string]any{"models/openai/small.json": model, "tools/coding/none.json": map[string]any{"extension": map[string]any{"skill": map[string]any{}}, "mcp": map[string]any{}}} {
		data, _ := json.Marshal(value)
		if err := os.WriteFile(f.path(rel), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill(t, f.global, "hello", "file body 42")
	return f
}

// recorded keeps the requests a fake provider received.
type recorded struct {
	mu      sync.Mutex
	bodies  []string
	headers []http.Header
}

func (r *recorded) add(request *http.Request) string {
	data, _ := io.ReadAll(request.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies = append(r.bodies, string(data))
	r.headers = append(r.headers, request.Header.Clone())
	return string(data)
}

func runCoder(t *testing.T, f *layoutFixture) headless.Result {
	t.Helper()
	result, err := headlessFor(t, f).Run(context.Background(), headless.Request{Session: "local:demo", Profile: "dev/coder", Input: "read hello.txt"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return result
}

func TestChatCompletionsModelRunsAToolRoundInProcess(t *testing.T) {
	requests := &recorded{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := requests.add(r)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"id":"chatcmpl-1","model":"local-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_r","type":"function","function":{"name":"skill","arguments":"{\"name\":\"hello\"}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"id":"chatcmpl-1","choices":[],"usage":{"prompt_tokens":20,"completion_tokens":5,"total_tokens":25}}`,
		}
		if strings.Contains(body, `"role":"tool"`) {
			events = []string{
				`{"id":"chatcmpl-2","model":"local-model","choices":[{"index":0,"delta":{"reasoning_content":"The file says 42."}}]}`,
				`{"id":"chatcmpl-2","choices":[{"index":0,"delta":{"content":"It says 42."},"finish_reason":"stop"}]}`,
				`{"id":"chatcmpl-2","choices":[],"usage":{"prompt_tokens":40,"completion_tokens":6,"total_tokens":46}}`,
			}
		}
		for _, event := range append(events, "[DONE]") {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(provider.Close)
	f := translatorFixture(t, map[string]any{"api": "chat_completions", "model": "local-model", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"})

	result := runCoder(t, f)
	if result.Status != headless.StatusCompleted || result.Text != "It says 42." {
		t.Fatalf("result = %+v", result)
	}
	if len(requests.bodies) != 2 || requests.headers[0].Get("Authorization") != "Bearer k" {
		t.Fatalf("requests = %d, auth %q", len(requests.bodies), requests.headers[0].Get("Authorization"))
	}
	var second struct {
		Model    string           `json:"model"`
		Messages []map[string]any `json:"messages"`
		Tools    []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal([]byte(requests.bodies[1]), &second); err != nil {
		t.Fatal(err)
	}
	last := second.Messages[len(second.Messages)-1]
	if second.Model != "local-model" || len(second.Tools) == 0 || last["role"] != "tool" || last["tool_call_id"] != "call_r" || !strings.Contains(fmt.Sprint(last["content"]), "file body 42") {
		t.Fatalf("second request: model %q, %d tools, last message %v", second.Model, len(second.Tools), last)
	}
	if !strings.Contains(string(result.Usage), `"input_tokens":`) {
		t.Fatalf("usage = %s", result.Usage)
	}
	transcript, err := os.ReadFile(filepath.Join(f.cwd, ".jad", "state", "demo", "dev", "coder", "messages.jsonl"))
	if err != nil || !strings.Contains(string(transcript), `"call_id":"call_r"`) || !strings.Contains(string(transcript), "It says 42.") {
		t.Fatalf("transcript: %v\n%s", err, transcript)
	}
}

// A refusal next to text and a call is committed as a refusal part and replayed as the
// assistant refusal field of the next request, not as content.
func TestChatCompletionsRefusalIsCommittedAndReplayed(t *testing.T) {
	requests := &recorded{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := requests.add(r)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"id":"chatcmpl-1","model":"local-model","choices":[{"index":0,"delta":{"content":"Part."}}]}`,
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"refusal":"No."}}]}`,
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_r","type":"function","function":{"name":"skill","arguments":"{\"name\":\"hello\"}"}}]},"finish_reason":"tool_calls"}]}`,
		}
		if strings.Contains(body, `"role":"tool"`) {
			events = []string{`{"id":"chatcmpl-2","model":"local-model","choices":[{"index":0,"delta":{"content":"Done."},"finish_reason":"stop"}]}`}
		}
		for _, event := range append(events, "[DONE]") {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(provider.Close)
	f := translatorFixture(t, map[string]any{"api": "chat_completions", "model": "local-model", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"})

	result := runCoder(t, f)
	if result.Status != headless.StatusCompleted || result.Text != "Part.No.Done." || len(requests.bodies) != 2 {
		t.Fatalf("result = %+v, %d requests", result, len(requests.bodies))
	}
	var second struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(requests.bodies[1]), &second); err != nil {
		t.Fatal(err)
	}
	var assistant map[string]any
	for _, message := range second.Messages {
		if message["role"] == "assistant" {
			assistant = message
		}
	}
	calls, _ := assistant["tool_calls"].([]any)
	if assistant["content"] != "Part." || assistant["refusal"] != "No." || len(calls) != 1 || calls[0].(map[string]any)["id"] != "call_r" {
		t.Fatalf("replayed assistant message = %v", assistant)
	}
	transcript, err := os.ReadFile(filepath.Join(f.cwd, ".jad", "state", "demo", "dev", "coder", "messages.jsonl"))
	if err != nil || !strings.Contains(string(transcript), `{"refusal":"No.","type":"refusal"}`) {
		t.Fatalf("transcript: %v\n%s", err, transcript)
	}
}

// A generation the provider aborts mid tool call fails the run: the partial call is never
// executed and nothing of the turn reaches messages.jsonl.
func TestChatCompletionsAbortedToolCallIsNotExecutedOrCommitted(t *testing.T) {
	requests := &recorded{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.add(r)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"id":"chatcmpl-1","model":"local-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_partial","type":"function","function":{"name":"skill","arguments":"{\"name\":\"hel"}}]},"finish_reason":"aborted"}]}`,
			"[DONE]",
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(provider.Close)
	f := translatorFixture(t, map[string]any{"api": "chat_completions", "model": "local-model", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"})

	result := runCoder(t, f)
	if result.Status != headless.StatusFailed {
		t.Fatalf("result = %+v", result)
	}
	if len(requests.bodies) != 1 {
		t.Fatalf("a failed answer was followed by %d requests", len(requests.bodies))
	}
	transcript, err := os.ReadFile(filepath.Join(f.cwd, ".jad", "state", "demo", "dev", "coder", "messages.jsonl"))
	if err != nil {
		t.Fatalf("the transcript must be readable for the negative check to mean anything: %v", err)
	}
	if strings.Contains(string(transcript), "call_partial") || strings.Contains(string(transcript), "function_call") {
		t.Fatalf("the aborted call was committed:\n%s", transcript)
	}
}

// anthropicToolProvider is a fake Anthropic Messages server: the first request is answered
// with a skill call, a request that carries its tool_result with the text "It says 42.".
func anthropicToolProvider(t *testing.T) (*httptest.Server, *recorded) {
	t.Helper()
	requests := &recorded{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := requests.add(r)
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"message_start","message":{"id":"msg_1","model":"claude-test","usage":{"input_tokens":30,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_r","name":"skill","input":{}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"name\":\"hello\"}"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":8}}`,
			`{"type":"message_stop"}`,
		}
		if strings.Contains(body, `"tool_result"`) {
			events = []string{
				`{"type":"message_start","message":{"id":"msg_2","model":"claude-test","usage":{"input_tokens":50,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"It says 42."}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
				`{"type":"message_stop"}`,
			}
		}
		for _, event := range events {
			var kind struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(event), &kind)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind.Type, event)
		}
	}))
	t.Cleanup(provider.Close)
	return provider, requests
}

func TestAnthropicModelRunsAToolRoundInProcess(t *testing.T) {
	provider, requests := anthropicToolProvider(t)
	f := translatorFixture(t, map[string]any{
		"api": "anthropic_messages", "model": "claude-test", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL,
		"cache_profile": "standard",
		"anthropic":     map[string]any{"default_max_tokens": 2048, "upstream": map[string]any{"auth_header": "x-api-key"}},
	})

	result := runCoder(t, f)
	if result.Status != headless.StatusCompleted || result.Text != "It says 42." {
		t.Fatalf("result = %+v", result)
	}
	if len(requests.bodies) != 2 || requests.headers[0].Get("X-Api-Key") != "k" || requests.headers[0].Get("Anthropic-Version") == "" {
		t.Fatalf("requests = %d, headers %v", len(requests.bodies), requests.headers)
	}
	var second struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Messages  []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(requests.bodies[1]), &second); err != nil {
		t.Fatal(err)
	}
	last := second.Messages[len(second.Messages)-1]
	if second.Model != "claude-test" || second.MaxTokens != 2048 || last.Role != "user" || last.Content[0]["type"] != "tool_result" || last.Content[0]["tool_use_id"] != "toolu_r" || !strings.Contains(fmt.Sprint(last.Content[0]["content"]), "file body 42") {
		t.Fatalf("second request = %s", requests.bodies[1])
	}
	// With cache_profile "standard", the built-in standard profile sends Anthropic's
	// top-level automatic cache_control and no block marker (settled decision Q1).
	var marks struct {
		CacheControl map[string]any `json:"cache_control"`
	}
	_ = json.Unmarshal([]byte(requests.bodies[1]), &marks)
	if marks.CacheControl["type"] != "ephemeral" || strings.Count(requests.bodies[1], `"cache_control"`) != 1 {
		t.Fatalf("want only the top-level cache_control: %s", requests.bodies[1])
	}
}

// An HTTP error from the provider reaches the run with its status, through the
// translator: the Responses client sees the status the provider answered.
func TestTranslatedProviderErrorFailsTheRun(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"context length exceeded","type":"invalid_request_error","code":"context_length_exceeded"}}`)
	}))
	t.Cleanup(provider.Close)
	f := translatorFixture(t, map[string]any{"api": "chat_completions", "model": "m", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"})
	result := runCoder(t, f)
	// The run error names the status; jad withholds provider response bodies from it.
	if result.Status != headless.StatusFailed || !strings.Contains(result.Error, "HTTP 400") {
		t.Fatalf("result = %+v", result)
	}
}

// An Anthropic model always needs its API key in the environment: the adapter holds no
// credential of its own (the credential-file sign-in was removed), so a leftover
// credential_file in its settings must not stand in for the key.
func TestAnthropicModelNeedsItsEnvironmentKey(t *testing.T) {
	config := sessionfs.SessionConfig{Model: sessionfs.Model{API: sessionfs.APIAnthropicMessages, APIKeyEnv: "ANTHROPIC_API_KEY"}}
	for _, settings := range []string{``, `{"upstream":{"credential_file":"/tmp/none.json"}}`} {
		config.Model.ProtocolSettings = json.RawMessage(settings)
		resolver := &Resolver{environment: map[string]string{}}
		if _, err := resolver.providerAPIKey(config); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
			t.Fatalf("settings %q without the key: %v", settings, err)
		}
		resolver = &Resolver{environment: map[string]string{"ANTHROPIC_API_KEY": " sk-ant-api03-x "}}
		if key, err := resolver.providerAPIKey(config); err != nil || key != "sk-ant-api03-x" {
			t.Fatalf("settings %q with the key: %q %v", settings, key, err)
		}
	}
}

// Usage the chat translation reports is priced by the model's own pricing: cache hits (nested
// or DeepSeek's name) and cache writes at their prices. messages.jsonl keeps only the token
// totals and the cache hits of that usage (never the cache writes). (A failed response's usage
// is priced by TestPricedStreamerBillsFailedResponseUsage.)
func TestChatCompletionsUsageIsPriced(t *testing.T) {
	pricing := map[string]any{"input_per_mtok": 3, "cached_input_per_mtok": 0.3, "cache_write_per_mtok": 3.75, "output_per_mtok": 15}
	for name, test := range map[string]struct {
		finish, usage string
		status        string
		want          float64
		committedHit  float64
	}{
		"nested hit and write": {"stop", `{"prompt_tokens":1000000,"completion_tokens":100000,"prompt_tokens_details":{"cached_tokens":500000,"cache_write_tokens":200000}}`,
			headless.StatusCompleted, 0.3*3 + 0.5*0.3 + 0.2*3.75 + 0.1*15, 500000},
		"deepseek hit, miss not added": {"stop", `{"prompt_tokens":1000000,"completion_tokens":100000,"prompt_cache_hit_tokens":600000,"prompt_cache_miss_tokens":400000}`,
			headless.StatusCompleted, 0.4*3 + 0.6*0.3 + 0.1*15, 600000},
	} {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, event := range []string{
				`{"id":"chatcmpl-1","model":"local-model","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"` + test.finish + `"}],"usage":` + test.usage + `}`,
				"[DONE]",
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			}
		}))
		f := translatorFixture(t, map[string]any{"api": "chat_completions", "model": "local-model", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1", "pricing": pricing})
		result := runCoder(t, f)
		provider.Close()
		if result.Status != test.status || result.CostUSD == nil || math.Abs(*result.CostUSD-test.want) > 1e-9 {
			t.Errorf("%s: result %+v cost %v, want %v", name, result, result.CostUSD, test.want)
		}
		// The committed response record carries the normalized usage the run was billed on.
		transcript, err := os.ReadFile(filepath.Join(f.cwd, ".jad", "state", "demo", "dev", "coder", "messages.jsonl"))
		if err != nil {
			t.Errorf("%s: transcript: %v", name, err)
			continue
		}
		var committed []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(transcript)), "\n") {
			var record struct {
				Type     string `json:"type"`
				Response struct {
					Usage map[string]any `json:"usage"`
				} `json:"response"`
			}
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Errorf("%s: malformed transcript record %q: %v", name, line, err)
				continue
			}
			if record.Type == "response.completed" {
				committed = append(committed, record.Response.Usage)
			}
		}
		wantUsage := map[string]any{"input_tokens": 1000000.0, "output_tokens": 100000.0, "total_tokens": 1100000.0,
			"input_tokens_details": map[string]any{"cached_tokens": test.committedHit}}
		if len(committed) != 1 || !reflect.DeepEqual(committed[0], wantUsage) {
			t.Errorf("%s: committed usage %v, want one record %v", name, committed, wantUsage)
		}
	}
}
