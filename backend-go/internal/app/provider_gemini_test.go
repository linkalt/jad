package app

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/geminiadapter"
	"jad/backend-go/internal/headless"
	"jad/backend-go/internal/sessionfs/layouttest"
)

// The tests here run a gemini_interactions model end to end through the real consumers
// (the Responses client, the in-process translator, the session runner, the tools, the
// cost meter and the transcript) against a local fake of the Interactions API. They prove
// the adapter's wire fixtures; they say nothing about which models a live account offers.

// geminiUpstream is a fake Interactions API: it keeps every request and answers each with
// what answer returns for the request number (from 0) and body.
type geminiUpstream struct {
	*httptest.Server
	mu       sync.Mutex
	paths    []string
	bodies   []string
	headers  []http.Header
	answerAs func(n int, body string, w http.ResponseWriter)
}

func newGeminiUpstream(t *testing.T, answer func(n int, body string, w http.ResponseWriter)) *geminiUpstream {
	t.Helper()
	u := &geminiUpstream{answerAs: answer}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		n := len(u.bodies)
		u.paths = append(u.paths, r.Method+" "+r.URL.Path)
		u.bodies = append(u.bodies, string(data))
		u.headers = append(u.headers, r.Header.Clone())
		u.mu.Unlock()
		u.answerAs(n, string(data), w)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *geminiUpstream) baseURL() string { return u.URL + "/v1beta" }

func (u *geminiUpstream) requests() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies...)
}

// sse writes server-sent events and ends with [DONE], as the API does.
func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

func apiError(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

const (
	geminiOverflowBody = `{"error":{"code":"invalid_argument","message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576)."}}`
	geminiQuotaBody    = `{"error":{"code":"resource_exhausted","message":"Quota exceeded for metric: generate_content_free_tier_requests, limit: 2"}}`
	geminiCreated      = `{"event_type":"interaction.created","interaction":{"id":"int_1","status":"in_progress"}}`
	geminiTextStart    = `{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`
	geminiTextDelta    = `{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"partial answer"}}`
	geminiSkillCall    = `{"event_type":"step.start","index":0,"step":{"type":"function_call","id":"call_g1","name":"skill","arguments":{}}}`
	geminiSkillArgs    = `{"event_type":"step.delta","index":0,"delta":{"type":"arguments_delta","arguments":"{\"name\":\"hello\"}"}}`
	geminiStepStop     = `{"event_type":"step.stop","index":0}`
)

// geminiToolRounds answers the first request with a signed thought and a skill call, and
// the request that carries the call's result with the final text. Each round reports its
// usage as growing cumulative snapshots; only the last of a round is its usage.
func geminiToolRounds(n int, body string, w http.ResponseWriter) {
	if !strings.Contains(body, `"function_result"`) {
		sse(w,
			`{"event_type":"interaction.created","interaction":{"id":"int_1","status":"in_progress","usage":{"total_input_tokens":9000}}}`,
			`{"event_type":"step.start","index":0,"step":{"type":"thought"}}`,
			`{"event_type":"step.delta","index":0,"delta":{"type":"thought_summary","content":{"type":"text","text":"need the skill"}}}`,
			`{"event_type":"step.delta","index":0,"delta":{"type":"thought_signature","signature":"c2lnLTE="}}`,
			`{"event_type":"step.stop","index":0}`,
			`{"event_type":"step.start","index":1,"step":{"type":"function_call","id":"call_g1","name":"skill","arguments":{}}}`,
			`{"event_type":"step.delta","index":1,"delta":{"type":"arguments_delta","arguments":"{\"name\":"}}`,
			`{"event_type":"step.delta","index":1,"delta":{"type":"arguments_delta","arguments":"\"hello\"}"},"metadata":{"total_usage":{"total_input_tokens":10000,"total_output_tokens":1200}}}`,
			`{"event_type":"step.stop","index":1}`,
			`{"event_type":"interaction.completed","interaction":{"id":"int_1","status":"requires_action","usage":{"total_input_tokens":10000,"total_output_tokens":2000,"total_thought_tokens":500,"total_tokens":12000}}}`,
			"[DONE]")
		return
	}
	sse(w,
		`{"event_type":"interaction.created","interaction":{"id":"int_2","status":"in_progress","usage":{"total_input_tokens":25000}}}`,
		`{"event_type":"step.start","index":0,"step":{"type":"model_output"}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"It says "}}`,
		`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"42."}}`,
		`{"event_type":"step.stop","index":0}`,
		`{"event_type":"interaction.completed","interaction":{"id":"int_2","status":"completed","usage":{"total_input_tokens":30000,"total_cached_tokens":20000,"total_output_tokens":4000,"total_thought_tokens":1000}}}`,
		"[DONE]")
}

func geminiModel(upstream *geminiUpstream, extra map[string]any) map[string]any {
	model := map[string]any{"api": "gemini_interactions", "model": "gemini-test", "api_key_env": "FIXTURE_KEY", "base_url": upstream.baseURL(), "cache_profile": "standard"}
	for key, value := range extra {
		model[key] = value
	}
	return model
}

// transcriptRecords reads the profile's messages.jsonl, one decoded record per line.
func transcriptRecords(t *testing.T, f *layoutFixture) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.cwd, ".jad", "state", "demo", "dev", "coder", "messages.jsonl"))
	if err != nil {
		t.Fatalf("the transcript must be readable: %v", err)
	}
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("malformed transcript record %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// A gemini_interactions model runs a tool round through the real consumers: the model's
// call runs once, its result and the signed thought are replayed in the next request in
// order, the answer is committed, and the run's usage and cost are those of each round's
// last usage snapshot.
func TestGeminiModelRunsAToolRoundInProcess(t *testing.T) {
	upstream := newGeminiUpstream(t, geminiToolRounds)
	pricing := map[string]any{"input_per_mtok": 200, "cached_input_per_mtok": 50, "output_per_mtok": 1000}
	f := translatorFixture(t, geminiModel(upstream, map[string]any{
		"pricing": pricing, "request": map[string]any{"reasoning": map[string]any{"effort": "medium", "summary": "auto"}},
	}))

	result := runCoder(t, f)
	if result.Status != headless.StatusCompleted || result.Text != "It says 42." || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}

	// Two requests, to the model-interaction endpoint, with the key in x-goog-api-key only.
	bodies := upstream.requests()
	if len(bodies) != 2 || !reflect.DeepEqual(upstream.paths, []string{"POST /v1beta/interactions", "POST /v1beta/interactions"}) {
		t.Fatalf("%d requests: %v", len(bodies), upstream.paths)
	}
	for n, header := range upstream.headers {
		if header.Get("X-Goog-Api-Key") != "k" || header.Get("Authorization") != "" || header.Get("Accept") != "text/event-stream" {
			t.Errorf("request %d headers: %v", n, header)
		}
	}
	type step struct {
		Type      string           `json:"type"`
		Signature string           `json:"signature"`
		Summary   []map[string]any `json:"summary"`
		ID        string           `json:"id"`
		CallID    string           `json:"call_id"`
		Name      string           `json:"name"`
		Arguments json.RawMessage  `json:"arguments"`
		Result    string           `json:"result"`
	}
	decode := func(n int) (fields map[string]json.RawMessage, input []step) {
		if err := json.Unmarshal([]byte(bodies[n]), &fields); err != nil {
			t.Fatalf("request %d: %v", n, err)
		}
		if err := json.Unmarshal(fields["input"], &input); err != nil {
			t.Fatalf("request %d input: %v", n, err)
		}
		return fields, input
	}
	for n := range bodies {
		fields, _ := decode(n)
		keys := make(map[string]bool, len(fields))
		for key := range fields {
			keys[key] = true
		}
		// Exactly these fields: the standard cache profile adds nothing (no cache directive,
		// no stored state) and none of them is left out.
		want := map[string]bool{"generation_config": true, "input": true, "model": true, "store": true, "stream": true, "tools": true}
		if !reflect.DeepEqual(keys, want) {
			t.Errorf("request %d fields = %v, want %v", n, keys, want)
		}
		// Gemini is offered the skill function with its name argument, on the wire and not
		// only in the adapter's local allow-list.
		var tools []struct {
			Type       string `json:"type"`
			Name       string `json:"name"`
			Parameters struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"parameters"`
		}
		if err := json.Unmarshal(fields["tools"], &tools); err != nil {
			t.Fatalf("request %d tools: %v", n, err)
		}
		offered := false
		for _, tool := range tools {
			if tool.Type == "function" && tool.Name == "skill" && tool.Parameters.Properties["name"] != nil {
				offered = true
			}
		}
		if !offered {
			t.Errorf("request %d does not offer the skill function with a name argument: %s", n, fields["tools"])
		}
		if string(fields["model"]) != `"gemini-test"` || string(fields["store"]) != "false" || string(fields["stream"]) != "true" ||
			string(fields["generation_config"]) != `{"thinking_level":"medium","thinking_summaries":"auto"}` {
			t.Errorf("request %d fields: %s", n, bodies[n])
		}
	}
	_, first := decode(0)
	if len(first) != 1 || first[0].Type != "user_input" {
		t.Fatalf("first request input = %+v", first)
	}
	_, second := decode(1)
	if len(second) != 4 || second[0].Type != "user_input" {
		t.Fatalf("second request input = %+v", second)
	}
	thought, call, answer := second[1], second[2], second[3]
	if thought.Type != "thought" || thought.Signature != "c2lnLTE=" || len(thought.Summary) != 1 || thought.Summary[0]["text"] != "need the skill" {
		t.Errorf("thought step = %+v", thought)
	}
	if call.Type != "function_call" || call.ID != "call_g1" || call.Name != "skill" || string(call.Arguments) != `{"name":"hello"}` {
		t.Errorf("call step = %+v", call)
	}
	if answer.Type != "function_result" || answer.CallID != "call_g1" || answer.Name != "skill" || !strings.Contains(answer.Result, "file body 42") {
		t.Errorf("result step = %+v", answer)
	}
	if n := strings.Count(bodies[1], "call_g1"); n != 2 {
		t.Errorf("the call id appears %d times in the second request, want the call and its result", n)
	}

	// The committed transcript: one call, one result with its call id, signed thought kept
	// in encrypted_content, the final text, and each round's last usage.
	var calls, outputs int
	var usages []map[string]any
	var finalText string
	for _, record := range transcriptRecords(t, f) {
		switch record["type"] {
		case "function_call_output":
			outputs++
			if record["call_id"] != "call_g1" || !strings.Contains(fmt.Sprint(record["output"]), "file body 42") {
				t.Errorf("tool output record = %v", record)
			}
		case "response.completed":
			response := record["response"].(map[string]any)
			usages = append(usages, response["usage"].(map[string]any))
			for _, raw := range response["output"].([]any) {
				item := raw.(map[string]any)
				switch item["type"] {
				case "function_call":
					calls++
					if item["call_id"] != "call_g1" || item["name"] != "skill" || item["arguments"] != `{"name":"hello"}` {
						t.Errorf("committed call = %v", item)
					}
				case "reasoning":
					if !strings.HasPrefix(fmt.Sprint(item["encrypted_content"]), geminiadapter.ThoughtTag) {
						t.Errorf("committed reasoning = %v", item)
					}
				case "message":
					finalText = fmt.Sprint(item["content"].([]any)[0].(map[string]any)["text"])
				}
			}
		}
	}
	if calls != 1 || outputs != 1 || finalText != "It says 42." {
		t.Errorf("committed %d calls, %d results, text %q", calls, outputs, finalText)
	}
	wantUsages := []map[string]any{
		{"input_tokens": 10000.0, "output_tokens": 2000.0, "total_tokens": 12000.0, "input_tokens_details": map[string]any{"cached_tokens": 0.0}},
		{"input_tokens": 30000.0, "output_tokens": 4000.0, "total_tokens": 34000.0, "input_tokens_details": map[string]any{"cached_tokens": 20000.0}},
	}
	if !reflect.DeepEqual(usages, wantUsages) {
		t.Errorf("committed usage\n%v\nwant\n%v", usages, wantUsages)
	}

	// The run's usage is the two rounds' totals (not an intermediate snapshot), and the
	// cost is each round's last snapshot at the model's prices: round 1 is 10k input at 200
	// per million and 2k output at 1000, round 2 is 10k uncached at 200, 20k cached at 50 and 4k at 1000.
	var usage struct {
		InputTokens        int64 `json:"input_tokens"`
		OutputTokens       int64 `json:"output_tokens"`
		CachedInputTokens  int64 `json:"cached_input_tokens"`
		CompletedResponses int64 `json:"completed_responses"`
		Current            struct {
			InputTokens int64 `json:"input_tokens"`
		} `json:"current"`
	}
	if err := json.Unmarshal(result.Usage, &usage); err != nil {
		t.Fatal(err)
	}
	if usage.InputTokens != 40000 || usage.OutputTokens != 6000 || usage.CachedInputTokens != 20000 || usage.CompletedResponses != 2 || usage.Current.InputTokens != 30000 {
		t.Errorf("usage = %s", result.Usage)
	}
	if want := (2.0 + 2.0) + (2.0 + 1.0 + 4.0); result.CostUSD == nil || math.Abs(*result.CostUSD-want) > 1e-9 {
		t.Errorf("cost = %v, want %v", result.CostUSD, want)
	}
}

// geminiService is a service whose profile runs a gemini_interactions model against
// upstream, with a transcript that has history to compact. settings are the profile's
// settings (automatic compaction on overflow is among them).
func geminiService(t *testing.T, upstream *geminiUpstream, settings map[string]any, logs *lockedBuffer) (*httptest.Server, string) {
	t.Helper()
	spec := layouttest.Spec{
		SessionID: "one",
		Settings:  settings,
		Server:    map[string]any{"max_body_bytes": 4096, "sse_max_buffered_bytes": 4096},
		Models: map[string]map[string]any{"openai/default": {
			"api": "gemini_interactions", "provider": "google", "model": "gemini-test", "api_key_env": "FIXTURE_OPENAI_KEY", "base_url": upstream.baseURL(),
		}},
	}
	config, fixture := layoutConfig(t, spec, map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_OPENAI_KEY": "local-provider-key"})
	config.HTTP.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	messagesPath := filepath.Join(profileState(fixture), "messages.jsonl")
	if err := os.MkdirAll(filepath.Dir(messagesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(messagesPath, []byte(preCompactTranscript), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(service.Handler)
	t.Cleanup(func() { service.Close(); api.Close() })
	return api, messagesPath
}

// geminiAnswer is a successful one-text-step interaction.
func geminiAnswer(w http.ResponseWriter, text string) {
	sse(w,
		`{"event_type":"interaction.created","interaction":{"id":"int_ok","status":"in_progress"}}`,
		geminiTextStart,
		`{"event_type":"step.delta","index":0,"delta":{"type":"text","text":"`+text+`"}}`,
		geminiStepStop,
		`{"event_type":"interaction.completed","interaction":{"id":"int_ok","status":"completed","usage":{"total_input_tokens":10,"total_output_tokens":2}}}`,
		"[DONE]")
}

// The provider's own refusal of a too long input reaches the runner as the context
// overflow it recovers from, whether Gemini refuses the request itself (an HTTP error) or
// fails the interaction after text was streamed; a quota or rate limit error that names
// input tokens does not: the run fails with history intact and the provider is asked once.
func TestGeminiInputTooLongStartsOverflowCompactionAndQuotaDoesNot(t *testing.T) {
	failures := map[string]func(w http.ResponseWriter){
		"HTTP error": func(w http.ResponseWriter) { apiError(w, http.StatusBadRequest, geminiOverflowBody) },
		"error event after output": func(w http.ResponseWriter) {
			sse(w, geminiCreated, geminiTextStart, geminiTextDelta,
				`{"event_type":"error","error":{"code":"invalid_argument","message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576)."}}`)
		},
		"failed interaction after output": func(w http.ResponseWriter) {
			sse(w, geminiCreated, geminiTextStart, geminiTextDelta,
				`{"event_type":"interaction.completed","interaction":{"id":"int_1","status":"failed","errors":[{"code":"invalid_argument","message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576)."}]}}`)
		},
	}
	quotas := map[string]func(w http.ResponseWriter){
		"HTTP quota wording": func(w http.ResponseWriter) { apiError(w, http.StatusBadRequest, geminiQuotaBody) },
		"input token rate limit after output": func(w http.ResponseWriter) {
			sse(w, geminiCreated, geminiTextStart, geminiTextDelta,
				`{"event_type":"error","error":{"code":"resource_exhausted","message":"The input token count (300000) exceeds the maximum number of tokens allowed per minute (250000)."}}`)
		},
	}
	for name, fail := range failures {
		t.Run("overflow/"+name, func(t *testing.T) {
			logs := &lockedBuffer{}
			upstream := newGeminiUpstream(t, func(n int, _ string, w http.ResponseWriter) {
				if n == 0 {
					fail(w)
					return
				}
				geminiAnswer(w, "recovered")
			})
			api, messagesPath := geminiService(t, upstream, runCompactionSettings(true, nil), logs)
			body := postHookRun(t, api.URL, "continue")
			if !strings.Contains(body, "event: completed") || strings.Contains(body, "event: error") {
				t.Fatalf("the run did not recover:\n%s", body)
			}
			bodies := upstream.requests()
			if len(bodies) != 2 {
				t.Fatalf("%d provider requests, want the refused one and the retry", len(bodies))
			}
			// The retry is the compacted history: the old context is gone, and the partial
			// text of the failed attempt was never committed.
			transcript := readTranscript(t, messagesPath)
			if strings.Contains(bodies[1], "old context") || strings.Contains(transcript, "old context") || strings.Contains(transcript, "partial answer") || !strings.Contains(transcript, "recovered") {
				t.Errorf("retry request:\n%s\ntranscript:\n%s", bodies[1], transcript)
			}
			if !strings.Contains(logs.String(), "context overflow compaction") {
				t.Errorf("no overflow compaction was logged:\n%s", logs.String())
			}
		})
	}
	for name, fail := range quotas {
		t.Run("quota/"+name, func(t *testing.T) {
			logs := &lockedBuffer{}
			upstream := newGeminiUpstream(t, func(_ int, _ string, w http.ResponseWriter) { fail(w) })
			api, messagesPath := geminiService(t, upstream, runCompactionSettings(true, nil), logs)
			body := postHookRun(t, api.URL, "continue")
			if !strings.Contains(body, "event: error") || strings.Contains(body, "event: completed") {
				t.Fatalf("the run did not fail:\n%s", body)
			}
			if n := len(upstream.requests()); n != 1 {
				t.Errorf("%d provider requests, want 1: a quota error is not an overflow", n)
			}
			if transcript := readTranscript(t, messagesPath); !strings.HasPrefix(transcript, preCompactTranscript) || strings.Contains(transcript, "partial answer") {
				t.Errorf("the failed run changed the history:\n%s", transcript)
			}
			if strings.Contains(logs.String(), "context overflow compaction") {
				t.Errorf("a quota error started an overflow compaction:\n%s", logs.String())
			}
		})
	}
}

// A call the provider never finished (the stream ends, or an error event comes, after the
// whole function_call step) is not run and not committed: the run fails after one request.
func TestGeminiFailureAfterAToolCallRunsNoTool(t *testing.T) {
	for name, tail := range map[string][]string{
		"stream ends": nil,
		"error event": {`{"event_type":"error","error":{"code":"internal","message":"model overloaded"}}`},
		"failed":      {`{"event_type":"interaction.completed","interaction":{"id":"int_1","status":"failed"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := newGeminiUpstream(t, func(_ int, _ string, w http.ResponseWriter) {
				events := append([]string{geminiCreated, geminiSkillCall, geminiSkillArgs, geminiStepStop}, tail...)
				sse(w, events...)
			})
			f := translatorFixture(t, geminiModel(upstream, nil))
			result := runCoder(t, f)
			if result.Status != headless.StatusFailed {
				t.Fatalf("result = %+v", result)
			}
			if n := len(upstream.requests()); n != 1 {
				t.Errorf("a failed answer was followed by %d requests", n)
			}
			for _, record := range transcriptRecords(t, f) {
				data, _ := json.Marshal(record)
				if record["type"] == "function_call_output" || strings.Contains(string(data), "call_g1") || strings.Contains(string(data), `"function_call"`) {
					t.Errorf("failed output reached the transcript: %s", data)
				}
			}
		})
	}
}

// An HTTP error before any stream byte fails the run with the status the provider
// answered, not a gateway status and not the provider's body.
func TestGeminiHTTPErrorFailsTheRunWithItsStatus(t *testing.T) {
	upstream := newGeminiUpstream(t, func(_ int, _ string, w http.ResponseWriter) {
		apiError(w, http.StatusForbidden, `{"error":{"code":403,"message":"API key not valid.","status":"PERMISSION_DENIED"}}`)
	})
	f := translatorFixture(t, geminiModel(upstream, nil))
	result := runCoder(t, f)
	if result.Status != headless.StatusFailed || !strings.Contains(result.Error, "HTTP 403") || strings.Contains(result.Error, "PERMISSION_DENIED") {
		t.Fatalf("result = %+v", result)
	}
	if n := len(upstream.requests()); n != 1 {
		t.Errorf("%d requests", n)
	}
}
