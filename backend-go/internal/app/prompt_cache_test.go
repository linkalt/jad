package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/headless"
	"jad/backend-go/internal/imagestore"
	"jad/backend-go/internal/openaiapi"
	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/transcript"
)

// openaiAdvancedProfile is an OpenAI four-breakpoint profile: a long-lived stable prefix and a
// short-lived active turn.
const openaiAdvancedProfile = `{"schema_version":1,"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{
  "system":{"enabled":true,"ttl":"12h"},"compaction_cache":{"enabled":true,"ttl":"12h"},
  "last_turn":{"enabled":true,"every":1,"ttl":"30m"},"last_step":{"enabled":true,"every":1,"ttl":"30m"}}}`

// sampleCacheProfile returns the text of sample/jad/cache/<name>.json.
func sampleCacheProfile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "jad", "cache", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func parseCacheProfile(t *testing.T, name, text string) promptcache.Profile {
	t.Helper()
	profile, err := promptcache.ParseProfile(name+".json", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func builtinCacheProfile(t *testing.T, name string) promptcache.Profile {
	t.Helper()
	profile, ok := promptcache.Builtin(name)
	if !ok {
		t.Fatalf("no built-in cache profile %q", name)
	}
	return profile
}

// writeCacheProfile writes G/cache/<name>.json of a layout fixture.
func writeCacheProfile(t *testing.T, f *layoutFixture, name, text string) {
	t.Helper()
	path := f.path("cache/" + name + ".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// cacheRecorder records the body and the cache plan on the context of every request it streams.
type cacheRecorder struct {
	mu     sync.Mutex
	bodies []string
	plans  []*promptcache.Plan
	err    error
}

func (c *cacheRecorder) Stream(ctx context.Context, body json.RawMessage, _ responses.EventHandler) error {
	plan, _ := promptcache.PlanFrom(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, string(body))
	c.plans = append(c.plans, plan)
	return c.err
}

// The cache manager names the api values the protocol registry and the model loader use.
func TestPromptCacheAPINamesMatchTheProtocols(t *testing.T) {
	if promptcache.APIResponses != sessionfs.APIResponses || promptcache.APIAnthropicMessages != sessionfs.APIAnthropicMessages || promptcache.APIChatCompletions != sessionfs.APIChatCompletions ||
		promptcache.APIGeminiInteractions != sessionfs.APIGeminiInteractions {
		t.Fatalf("promptcache api names differ from sessionfs: %q %q %q %q", promptcache.APIResponses, promptcache.APIAnthropicMessages, promptcache.APIChatCompletions, promptcache.APIGeminiInteractions)
	}
}

// A profile that changes nothing costs nothing: the wrapper returns the client itself.
func TestWithPromptCacheIsAPassthroughWhenItChangesNothing(t *testing.T) {
	inner := &cacheRecorder{}
	standard, disabled := builtinCacheProfile(t, promptcache.BuiltinStandard), builtinCacheProfile(t, promptcache.BuiltinDisabled)
	for name, test := range map[string]struct {
		api     string
		profile promptcache.Profile
	}{
		"zero profile":         {sessionfs.APIResponses, promptcache.Profile{}},
		"disabled":             {sessionfs.APIResponses, disabled},
		"disabled anthropic":   {sessionfs.APIAnthropicMessages, disabled},
		"chat_completions":     {sessionfs.APIChatCompletions, standard},
		"chat_completions off": {sessionfs.APIChatCompletions, disabled},
	} {
		if got := withPromptCache(inner, test.api, test.profile, promptcache.PrepareOptions{}); got != responses.Streamer(inner) {
			t.Errorf("%s: wrapped as %T", name, got)
		}
	}
	for _, api := range []string{sessionfs.APIResponses, sessionfs.APIAnthropicMessages} {
		if _, ok := withPromptCache(inner, api, standard, promptcache.PrepareOptions{}).(*promptCacheStreamer); !ok {
			t.Errorf("%s standard: not wrapped", api)
		}
	}
}

// A body the cache manager cannot rewrite fails before the provider is asked, named as a cache
// error (not a provider status, so no fallback masks it).
func TestPromptCacheStreamerFailsBeforeTheProvider(t *testing.T) {
	inner := &cacheRecorder{}
	streamer := withPromptCache(inner, sessionfs.APIResponses, parseCacheProfile(t, "openai-advanced", openaiAdvancedProfile), promptcache.PrepareOptions{})
	err := streamer.Stream(context.Background(), json.RawMessage(`[]`), func(responses.Event) error { return nil })
	if err == nil || !strings.HasPrefix(err.Error(), "prompt cache: ") || providerStatus(err) != 0 {
		t.Fatalf("error %v", err)
	}
	if len(inner.bodies) != 0 {
		t.Fatalf("the provider was asked: %v", inner.bodies)
	}
}

// fallbackBody is a conversation with a finished turn and an open step: input[] 0 developer,
// 1 user, 2 call, 3 result, 4 assistant, 5 user, 6 call, 7 result.
const fallbackBody = `{"model":"primary","input":[
 {"role":"developer","content":"You are jad."},
 {"role":"user","content":"Q1"},
 {"type":"function_call","call_id":"c1","name":"exec","arguments":"{}"},
 {"type":"function_call_output","call_id":"c1","output":"one"},
 {"role":"assistant","content":[{"type":"output_text","text":"A1"}]},
 {"role":"user","content":"Q2"},
 {"type":"function_call","call_id":"c2","name":"exec","arguments":"{}"},
 {"type":"function_call_output","call_id":"c2","output":"two"}]}`

// Each model_fallback target applies its own profile to the body rewriteForModel built for it,
// with the one layout of the round: the primary's OpenAI rewrite never reaches the Anthropic
// target (which gets a plan on its context instead) or the disabled one.
func TestFallbackTargetsApplyTheirOwnCacheProfiles(t *testing.T) {
	overloaded := statusError(t, 503)
	primary, claude, plain := &cacheRecorder{err: overloaded}, &cacheRecorder{err: overloaded}, &cacheRecorder{}
	streamer := &fallbackStreamer{
		primary: withPromptCache(primary, sessionfs.APIResponses, parseCacheProfile(t, "openai-advanced", openaiAdvancedProfile), promptcache.PrepareOptions{}),
		shape:   modelShape{name: "primary"}, settings: fallbackDefaults, logger: slog.New(slog.DiscardHandler), now: time.Now,
		targets: []fallbackTarget{
			{id: "fb/claude", shape: modelShape{name: "claude"}, streamer: withPromptCache(claude, sessionfs.APIAnthropicMessages, parseCacheProfile(t, "anthropic-5m", sampleCacheProfile(t, "anthropic-5m")), promptcache.PrepareOptions{})},
			{id: "fb/plain", shape: modelShape{name: "plain"}, streamer: withPromptCache(plain, sessionfs.APIResponses, builtinCacheProfile(t, promptcache.BuiltinDisabled), promptcache.PrepareOptions{})},
		},
	}
	body := json.RawMessage(fallbackBody)
	ctx := promptcache.WithRequestLayout(context.Background(), promptcache.DeriveLayoutFromBody(body))
	if err := streamer.Stream(ctx, body, func(responses.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(primary.bodies) != 1 || len(claude.bodies) != 1 || len(plain.bodies) != 1 {
		t.Fatalf("calls %d %d %d", len(primary.bodies), len(claude.bodies), len(plain.bodies))
	}
	if sent := primary.bodies[0]; !strings.Contains(sent, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) || !strings.Contains(sent, `"prompt_cache_breakpoint"`) || primary.plans[0] != nil {
		t.Errorf("primary: plan %v, body %s", primary.plans[0], sent)
	}
	if sent := claude.bodies[0]; strings.Contains(sent, "prompt_cache") || !strings.Contains(sent, `"model":"claude"`) {
		t.Errorf("the anthropic target got the primary's rewrite: %s", sent)
	}
	if plan := claude.plans[0]; plan == nil || plan.Mode != promptcache.ModeAdvanced || plan.Provider != "anthropic" || len(plan.Anchors) == 0 {
		t.Errorf("anthropic target plan = %+v", plan)
	}
	if sent := plain.bodies[0]; strings.Contains(sent, "prompt_cache") || plain.plans[0] != nil || !strings.Contains(sent, `"output":"two"`) {
		t.Errorf("disabled target: plan %v, body %s", plain.plans[0], sent)
	}
}

// The runner's identity holds the cache profile, so an edited profile file builds a new
// runner (and its cache manager wrapper) instead of reusing the old one.
func TestFingerprintRunnerFollowsTheCacheProfile(t *testing.T) {
	config := func(profile promptcache.Profile) sessionfs.SessionConfig {
		return sessionfs.SessionConfig{ModelPath: "m.json", Model: sessionfs.Model{Name: "m", API: sessionfs.APIResponses, CacheProfile: profile}}
	}
	advanced := parseCacheProfile(t, "openai-advanced", openaiAdvancedProfile)
	shorter := parseCacheProfile(t, "openai-advanced", strings.Replace(openaiAdvancedProfile, `"every":1,"ttl":"30m"}}}`, `"every":2,"ttl":"30m"}}}`, 1))
	seen := map[string]string{}
	for name, profile := range map[string]promptcache.Profile{
		"standard": builtinCacheProfile(t, promptcache.BuiltinStandard), "disabled": builtinCacheProfile(t, promptcache.BuiltinDisabled),
		"advanced": advanced, "advanced, last_step every 2": shorter,
	} {
		key := fingerprintRunner(config(profile), "k")
		if other, ok := seen[key]; ok {
			t.Errorf("%s and %s share a runner fingerprint", name, other)
		}
		seen[key] = name
	}
	if fingerprintRunner(config(advanced), "k") != fingerprintRunner(config(parseCacheProfile(t, "openai-advanced", openaiAdvancedProfile)), "k") {
		t.Error("the same profile read again changed the fingerprint")
	}
}

// responsesToolProvider is a fake Responses server: the first request is answered with a skill
// call, a request that carries its output with the text "It says 42.".
func responsesToolProvider(t *testing.T) (*httptest.Server, *recorded) {
	t.Helper()
	requests := &recorded{}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := requests.add(r)
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		item := `{"type":"function_call","call_id":"call_r","name":"skill","arguments":"{\"name\":\"hello\"}"}`
		if strings.Contains(body, `"function_call_output"`) {
			item = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"It says 42."}]}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
			`{"type":"response.completed","response":{"id":"r","status":"completed","model":"gpt-test","output":[]}}`,
			"[DONE]",
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(provider.Close)
	return provider, requests
}

// markedOutputs returns the call IDs of the function_call_output items of a Responses body that
// carry a prompt_cache_breakpoint on one of their parts.
func markedOutputs(t *testing.T, body string) []string {
	t.Helper()
	var request struct {
		Input []struct {
			Type   string          `json:"type"`
			CallID string          `json:"call_id"`
			Output json.RawMessage `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	var marked []string
	for _, item := range request.Input {
		if item.Type == "function_call_output" && strings.Contains(string(item.Output), `"prompt_cache_breakpoint"`) {
			marked = append(marked, item.CallID)
		}
	}
	return marked
}

// A Responses model sends what its cache profile asks for, end to end: core → cache manager →
// HTTP. No cache_profile is the built-in disabled (no cache fields), standard sends implicit
// caching, an advanced profile places explicit breakpoints (the open step's tool output among
// them), disabled sends neither.
func TestResponsesModelSendsItsCacheProfile(t *testing.T) {
	for name, test := range map[string]struct {
		profile string
		check   func(t *testing.T, second string)
	}{
		"omitted (disabled)": {"", func(t *testing.T, second string) {
			if strings.Contains(second, "prompt_cache_options") || strings.Contains(second, "prompt_cache_breakpoint") {
				t.Fatalf("omitted cache_profile sent cache fields: %s", second)
			}
		}},
		"standard": {promptcache.BuiltinStandard, func(t *testing.T, second string) {
			if !strings.Contains(second, `"prompt_cache_options":{"mode":"implicit"}`) || strings.Contains(second, `"prompt_cache_breakpoint"`) {
				t.Fatalf("want implicit caching only: %s", second)
			}
		}},
		"advanced": {"openai-advanced", func(t *testing.T, second string) {
			count := strings.Count(second, `"prompt_cache_breakpoint"`)
			if !strings.Contains(second, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) || count < 1 || count > 4 {
				t.Fatalf("want explicit options and 1..4 breakpoints, got %d: %s", count, second)
			}
			if marked := markedOutputs(t, second); len(marked) != 1 || marked[0] != "call_r" {
				t.Fatalf("the open step's tool output must carry the breakpoint, marked %v: %s", marked, second)
			}
		}},
		"disabled": {promptcache.BuiltinDisabled, func(t *testing.T, second string) {
			if strings.Contains(second, "prompt_cache_options") || strings.Contains(second, "prompt_cache_breakpoint") {
				t.Fatalf("disabled sent cache fields: %s", second)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			provider, requests := responsesToolProvider(t)
			model := map[string]any{"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"}
			if test.profile != "" {
				model["cache_profile"] = test.profile
			}
			f := translatorFixture(t, model)
			writeCacheProfile(t, f, "openai-advanced", openaiAdvancedProfile)
			if result := runCoder(t, f); result.Status != headless.StatusCompleted || result.Text != "It says 42." {
				t.Fatalf("result = %+v", result)
			}
			if len(requests.bodies) != 2 {
				t.Fatalf("requests = %d", len(requests.bodies))
			}
			test.check(t, requests.bodies[1])
		})
	}
}

// anthropicMarks is the cache_control placement of an Anthropic Messages body.
type anthropicMarks struct {
	CacheControl json.RawMessage `json:"cache_control"`
	System       []struct {
		CacheControl json.RawMessage `json:"cache_control"`
	} `json:"system"`
	Tools []struct {
		CacheControl json.RawMessage `json:"cache_control"`
	} `json:"tools"`
	Messages []struct {
		Role    string `json:"role"`
		Content []struct {
			Type         string          `json:"type"`
			CacheControl json.RawMessage `json:"cache_control"`
		} `json:"content"`
	} `json:"messages"`
}

func readAnthropicMarks(t *testing.T, body string) anthropicMarks {
	t.Helper()
	var marks anthropicMarks
	if err := json.Unmarshal([]byte(body), &marks); err != nil {
		t.Fatal(err)
	}
	return marks
}

// An Anthropic model served in process gets its profile as a plan the adapter places: advanced
// marks the system slot (the last tool, as the fixture's request has no system prompt) and the
// open step's tool result, never the top level; disabled sends no
// cache_control, but keeps a raw extra_body.cache_control as written (settled decision Q2).
func TestAnthropicModelSendsItsCacheProfile(t *testing.T) {
	for name, test := range map[string]struct {
		profile string
		adapter map[string]any
		check   func(t *testing.T, second string)
	}{
		"advanced": {"anthropic-5m", nil, func(t *testing.T, second string) {
			marks := readAnthropicMarks(t, second)
			last := marks.Messages[len(marks.Messages)-1]
			count := strings.Count(second, `"cache_control"`)
			if marks.CacheControl != nil || len(marks.System) != 0 || len(marks.Tools) == 0 || string(marks.Tools[len(marks.Tools)-1].CacheControl) != `{"type":"ephemeral"}` ||
				last.Content[0].Type != "tool_result" || last.Content[0].CacheControl == nil || count != 2 {
				t.Fatalf("want the last tool and tool_result markers, no top-level one (%d markers): %s", count, second)
			}
		}},
		"omitted (disabled)": {"", nil, func(t *testing.T, second string) {
			if strings.Contains(second, "cache_control") {
				t.Fatalf("omitted cache_profile sent cache_control: %s", second)
			}
		}},
		"standard": {promptcache.BuiltinStandard, nil, func(t *testing.T, second string) {
			marks := readAnthropicMarks(t, second)
			var top map[string]string
			if json.Unmarshal(marks.CacheControl, &top) != nil || top["type"] != "ephemeral" || strings.Count(second, `"cache_control"`) != 1 {
				t.Fatalf("want only top-level cache_control: %s", second)
			}
		}},
		"disabled": {promptcache.BuiltinDisabled, nil, func(t *testing.T, second string) {
			if strings.Contains(second, "cache_control") {
				t.Fatalf("disabled sent cache_control: %s", second)
			}
		}},
		"disabled keeps the raw extra_body": {promptcache.BuiltinDisabled, map[string]any{"default_profile": map[string]any{"extra_body": map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}}}, func(t *testing.T, second string) {
			var raw map[string]string
			if marks := readAnthropicMarks(t, second); json.Unmarshal(marks.CacheControl, &raw) != nil || raw["type"] != "ephemeral" || raw["ttl"] != "1h" || len(raw) != 2 || strings.Count(second, `"cache_control"`) != 1 {
				t.Fatalf("want only the extra_body cache_control: %s", second)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			provider, requests := anthropicToolProvider(t)
			adapter := map[string]any{"default_max_tokens": 2048, "upstream": map[string]any{"auth_header": "x-api-key"}}
			for key, value := range test.adapter {
				adapter[key] = value
			}
			model := map[string]any{
				"api": "anthropic_messages", "model": "claude-test", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL,
				"anthropic": adapter,
			}
			if test.profile != "" {
				model["cache_profile"] = test.profile
			}
			f := translatorFixture(t, model)
			writeCacheProfile(t, f, "anthropic-5m", sampleCacheProfile(t, "anthropic-5m"))
			if result := runCoder(t, f); result.Status != headless.StatusCompleted || result.Text != "It says 42." {
				t.Fatalf("result = %+v", result)
			}
			if len(requests.bodies) != 2 {
				t.Fatalf("requests = %d", len(requests.bodies))
			}
			test.check(t, requests.bodies[1])
		})
	}
}

// MCP sampling (and every CompleteText caller) streams through the run streamer without a
// request layout: the cache manager derives one from the body, so the profile still applies.
func TestCompleteTextThroughTheRunStreamerAppliesTheCacheProfile(t *testing.T) {
	resolver := &Resolver{logger: slog.New(slog.DiscardHandler)}
	complete := func(t *testing.T, model sessionfs.Model, msgs []session.TextMessage) {
		t.Helper()
		config := sessionfs.SessionConfig{ModelPath: "m.json", Model: model}
		streamer, _ := resolver.runStreamer(config, "k")
		// The fake providers answer with a tool call, so the text is empty; the request is what counts.
		if _, err := session.CompleteText(context.Background(), streamer, runnerModelSettings(config), "Be brief.", msgs, 100, 0); err != nil {
			t.Fatalf("CompleteText: %v", err)
		}
	}
	twoTurns := []session.TextMessage{{Role: "user", Text: "q1"}, {Role: "assistant", Text: "a1"}, {Role: "user", Text: "hi"}}
	t.Run("responses", func(t *testing.T) {
		provider, requests := responsesToolProvider(t)
		complete(t, sessionfs.Model{Name: "gpt-test", API: sessionfs.APIResponses, BaseURL: provider.URL + "/v1", CacheProfile: parseCacheProfile(t, "openai-advanced", openaiAdvancedProfile)}, twoTurns)
		if sent := requests.bodies[0]; !strings.Contains(sent, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) || !strings.Contains(sent, `"prompt_cache_breakpoint"`) {
			t.Fatalf("no derived breakpoints: %s", sent)
		}
	})
	t.Run("anthropic_messages", func(t *testing.T) {
		provider, requests := anthropicToolProvider(t)
		model := sessionfs.Model{Name: "claude-test", API: sessionfs.APIAnthropicMessages, BaseURL: provider.URL, CacheProfile: parseCacheProfile(t, "anthropic-5m", sampleCacheProfile(t, "anthropic-5m"))}
		// 1-turn: only system gets BP1 (no BP4 before a step).
		complete(t, model, []session.TextMessage{{Role: "user", Text: "hi"}})
		marks := readAnthropicMarks(t, requests.bodies[0])
		if marks.CacheControl != nil || len(marks.System) == 0 || marks.System[len(marks.System)-1].CacheControl == nil || marks.Messages[0].Content[0].CacheControl != nil {
			t.Fatalf("1-turn want system marker only and no BP4 on user: %s", requests.bodies[0])
		}
		// 2-turn: system (BP1) and finished turn 1 assistant (BP3), no BP4 on turn 2 user.
		complete(t, model, twoTurns)
		marks = readAnthropicMarks(t, requests.bodies[1])
		if marks.CacheControl != nil || len(marks.System) == 0 || marks.System[len(marks.System)-1].CacheControl == nil || marks.Messages[1].Content[0].CacheControl == nil || marks.Messages[2].Content[0].CacheControl != nil {
			t.Fatalf("2-turn want system and turn-1 assistant markers only: %s", requests.bodies[1])
		}
	})
}

// A sub-agent runs its own runner and run streamer, so its model's cache profile applies to its
// requests and the parent's to the parent's.
func TestSubagentAppliesItsOwnModelsCacheProfile(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "__child_model": map[string]any{"cache_profile": promptcache.BuiltinStandard}})
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	children, parents := f.provider.forModel("child-model"), f.provider.forModel("parent-model")
	if len(children) == 0 || len(parents) == 0 {
		t.Fatalf("requests: %d child, %d parent", len(children), len(parents))
	}
	for _, child := range children {
		if child.PromptCacheOptions != `{"mode":"implicit"}` {
			t.Errorf("the child, on the standard profile, sent prompt_cache_options %q", child.PromptCacheOptions)
		}
	}
	for _, parent := range parents {
		if parent.PromptCacheOptions != "" {
			t.Errorf("the parent, whose model omits cache_profile (disabled), sent prompt_cache_options %s", parent.PromptCacheOptions)
		}
	}
}

// imageRejection is an OpenRouter answer for a model endpoint without image input.
const imageRejection = `{"message":"No endpoints found that support image input","code":404,"metadata":{"provider_name":null,"failed_routing_step":"Filter by Image Support"}}`

// The runner omits tool-output images before it calls the streamer, so the cache manager marks
// the body that is actually resent: the omitted request still carries its breakpoints.
func TestPromptCacheMarksTheRequestResentWithoutToolImages(t *testing.T) {
	imageURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG(t))
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(data))
		count := len(bodies)
		mu.Unlock()
		switch count {
		case 1:
			item := `{"type":"function_call","call_id":"call_shot","name":"shot","arguments":"{}"}`
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"output\":[%s]}}\n\ndata: [DONE]\n\n", item, item)
		case 2:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, imageRejection)
		default:
			item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}`
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r2\",\"status\":\"completed\",\"output\":[%s]}}\n\ndata: [DONE]\n\n", item, item)
		}
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	journal, err := transcript.NewJournal(filepath.Join(dir, "messages.jsonl"), transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	schema := json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{{
		Definition: tools.Definition{ID: "mcp:cam:shot", Source: "mcp", Server: "cam", Name: "shot", Description: "Capture a screenshot.", InputSchema: schema},
		Validator:  validator,
		ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
			return json.Marshal([]map[string]any{{"type": "input_text", "text": "screenshot captured"}, {"type": "input_image", "image_url": imageURL, "detail": "auto"}})
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	client := openaiapi.NewClient(openaiapi.Config{APIKey: "k", BaseURL: server.URL + "/v1", Retry: &openaiapi.RetryConfig{MaxRetries: 0}})
	runner, err := session.NewRunner(store, withPromptCache(client, sessionfs.APIResponses, parseCacheProfile(t, "openai-advanced", openaiAdvancedProfile), promptcache.PrepareOptions{}), session.ModelSettings{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	images := imagestore.New(imagestore.Options{Dir: filepath.Join(dir, "images"), MinBytes: 1, MaxFileBytes: 1 << 20, MaxTotalBytes: 4 << 20})
	if _, err := runner.Run(context.Background(), json.RawMessage(`"take a screenshot"`), session.RunOptions{ToolCatalog: catalog, MaxToolRounds: 4, ImageStore: images}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("requests = %d", len(bodies))
	}
	if !strings.Contains(bodies[1], imageURL) || !shotOutputMarked(t, bodies[1]) {
		t.Fatalf("the first send of the tool round: %s", bodies[1])
	}
	resent := bodies[2]
	if strings.Contains(resent, `"input_image"`) || !strings.Contains(resent, "Tool image omitted") || !shotOutputMarked(t, resent) {
		t.Fatalf("the resend must be without the image and still marked: %s", resent)
	}
}

// tinyPNG is a 16x16 PNG.
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.Set(x, y, color.NRGBA{R: uint8(x * 15), G: uint8(y * 15), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// shotOutputMarked reports whether a Responses body has explicit options and the tool output of
// call_shot carries a breakpoint.
func shotOutputMarked(t *testing.T, body string) bool {
	t.Helper()
	marked := markedOutputs(t, body)
	return strings.Contains(body, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) && len(marked) == 1 && marked[0] == "call_shot"
}

// buildRunStreamer wraps each model_fallback target with its own model's cache profile: the
// primary (standard) fails, and the fallback sends its advanced profile's explicit breakpoints.
func TestModelFallbackTargetSendsItsOwnCacheProfile(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"overloaded"}}`)
	}))
	t.Cleanup(primary.Close)
	spare, requests := responsesToolProvider(t)
	f := translatorFixture(t, map[string]any{"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "base_url": primary.URL + "/v1"})
	writeCacheProfile(t, f, "openai-advanced", openaiAdvancedProfile)
	for rel, value := range map[string]any{
		"models/spare/one.json": map[string]any{"provider": "openai", "model": "spare", "api_key_env": "FIXTURE_KEY", "base_url": spare.URL + "/v1", "cache_profile": "openai-advanced"},
		"profiles/dev/coder.json": map[string]any{"models": []string{"openai/small", "openai/large"}, "model_default": "openai/small", "toolset": "coding/none",
			"settings": map[string]any{"provider_retry": map[string]any{"max_retries": 0}, "model_fallback": map[string]any{"models": []string{"spare/one"}}}},
	} {
		data, _ := json.Marshal(value)
		if err := os.MkdirAll(filepath.Dir(f.path(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path(rel), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if result := runCoder(t, f); result.Status != headless.StatusCompleted || result.Text != "It says 42." {
		t.Fatalf("result = %+v", result)
	}
	if len(requests.bodies) != 2 {
		t.Fatalf("fallback requests = %d", len(requests.bodies))
	}
	for index, sent := range requests.bodies {
		if !strings.Contains(sent, `"model":"spare"`) || !strings.Contains(sent, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) {
			t.Fatalf("request %d: the fallback did not send its own profile: %s", index, sent)
		}
	}
	// Round 0 has only the opening user message (no system prompt, no step): no breakpoint yet.
	if strings.Contains(requests.bodies[0], `"prompt_cache_breakpoint"`) {
		t.Fatalf("round 0 should not carry BP4 before a step: %s", requests.bodies[0])
	}
	// Round 1 has the tool output step: BP4 lands on call_r's output.
	if marked := markedOutputs(t, requests.bodies[1]); len(marked) != 1 || marked[0] != "call_r" {
		t.Fatalf("round 1 want BP4 on call_r, got %v: %s", marked, requests.bodies[1])
	}
}

// BP3-disabled and BP4-disabled advanced profiles end to end for both OpenAI Responses and
// Anthropic Messages.
func TestResponsesAndAnthropicBP3AndBP4DisabledE2E(t *testing.T) {
	t.Run("responses bp3 disabled", func(t *testing.T) {
		provider, requests := responsesToolProvider(t)
		f := translatorFixture(t, map[string]any{
			"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY",
			"base_url": provider.URL + "/v1", "cache_profile": "openai-no-bp3",
		})
		writeCacheProfile(t, f, "openai-no-bp3", `{"schema_version":1,"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{"last_turn":{"enabled":false}}}`)
		if result := runCoder(t, f); result.Status != headless.StatusCompleted || result.Text != "It says 42." {
			t.Fatalf("result = %+v", result)
		}
		if len(requests.bodies) != 2 {
			t.Fatalf("requests = %d", len(requests.bodies))
		}
		// Round 0 has only the opening user message: with BP3 disabled, BP4 marks it immediately.
		if !strings.Contains(requests.bodies[0], `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) ||
			strings.Count(requests.bodies[0], `"prompt_cache_breakpoint"`) != 1 {
			t.Fatalf("round 0 want explicit options and 1 breakpoint (BP4 on opener): %s", requests.bodies[0])
		}
		// Round 1 marks call_r output with BP4.
		if marked := markedOutputs(t, requests.bodies[1]); len(marked) != 1 || marked[0] != "call_r" {
			t.Fatalf("round 1 want BP4 on call_r, got %v: %s", marked, requests.bodies[1])
		}
	})

	t.Run("responses bp4 disabled", func(t *testing.T) {
		provider, requests := responsesToolProvider(t)
		f := translatorFixture(t, map[string]any{
			"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY",
			"base_url": provider.URL + "/v1", "cache_profile": "openai-no-bp4",
		})
		writeCacheProfile(t, f, "openai-no-bp4", `{"schema_version":1,"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{"system":{"ttl":"12h"},"last_step":{"enabled":false}}}`)
		if result := runCoder(t, f); result.Status != headless.StatusCompleted || result.Text != "It says 42." {
			t.Fatalf("result = %+v", result)
		}
		if len(requests.bodies) != 2 {
			t.Fatalf("requests = %d", len(requests.bodies))
		}
		for i, body := range requests.bodies {
			if !strings.Contains(body, `"prompt_cache_options":{"mode":"implicit","ttl":"30m"}`) {
				t.Fatalf("round %d want implicit prompt_cache_options: %s", i, body)
			}
			if strings.Contains(body, `"prompt_cache_breakpoint"`) {
				t.Fatalf("round %d (no system prompt, no compaction) must not mark user/tool_output: %s", i, body)
			}
		}
	})

	t.Run("anthropic bp3 disabled", func(t *testing.T) {
		provider, requests := anthropicToolProvider(t)
		f := translatorFixture(t, map[string]any{
			"api": "anthropic_messages", "model": "claude-test", "api_key_env": "FIXTURE_KEY",
			"base_url": provider.URL, "cache_profile": "anthropic-no-bp3",
			"anthropic": map[string]any{"default_max_tokens": 2048, "upstream": map[string]any{"auth_header": "x-api-key"}},
		})
		writeCacheProfile(t, f, "anthropic-no-bp3", `{"schema_version":1,"mode":"advanced","provider":"anthropic","ttl":"5m","breakpoints":{"system":{"ttl":"1h"},"last_turn":{"enabled":false}}}`)
		if result := runCoder(t, f); result.Status != headless.StatusCompleted || result.Text != "It says 42." {
			t.Fatalf("result = %+v", result)
		}
		if len(requests.bodies) != 2 {
			t.Fatalf("requests = %d", len(requests.bodies))
		}
		// Round 0 marks last tool (BP1) AND opening user message (BP4), no top-level cache_control.
		m0 := readAnthropicMarks(t, requests.bodies[0])
		if m0.CacheControl != nil || m0.Tools[len(m0.Tools)-1].CacheControl == nil || m0.Messages[0].Content[0].CacheControl == nil {
			t.Fatalf("round 0 want BP1 tool + BP4 user, no top-level: %s", requests.bodies[0])
		}
		// Round 1 marks last tool (BP1) AND tool_result (BP4), no top-level cache_control.
		m1 := readAnthropicMarks(t, requests.bodies[1])
		last := m1.Messages[len(m1.Messages)-1]
		if m1.CacheControl != nil || m1.Tools[len(m1.Tools)-1].CacheControl == nil || last.Content[0].Type != "tool_result" || last.Content[0].CacheControl == nil {
			t.Fatalf("round 1 want BP1 tool + BP4 tool_result, no top-level: %s", requests.bodies[1])
		}
	})

	t.Run("anthropic bp4 disabled", func(t *testing.T) {
		provider, requests := anthropicToolProvider(t)
		f := translatorFixture(t, map[string]any{
			"api": "anthropic_messages", "model": "claude-test", "api_key_env": "FIXTURE_KEY",
			"base_url": provider.URL, "cache_profile": "anthropic-no-bp4",
			"anthropic": map[string]any{"default_max_tokens": 2048, "upstream": map[string]any{"auth_header": "x-api-key"}},
		})
		writeCacheProfile(t, f, "anthropic-no-bp4", `{"schema_version":1,"mode":"advanced","provider":"anthropic","ttl":"5m","breakpoints":{"system":{"ttl":"1h"},"last_step":{"enabled":false}}}`)
		if result := runCoder(t, f); result.Status != headless.StatusCompleted || result.Text != "It says 42." {
			t.Fatalf("result = %+v", result)
		}
		if len(requests.bodies) != 2 {
			t.Fatalf("requests = %d", len(requests.bodies))
		}
		// Both rounds emit top-level cache_control (5m) AND explicit BP1 on the last tool, with no message markers.
		for i, body := range requests.bodies {
			marks := readAnthropicMarks(t, body)
			if string(marks.CacheControl) != `{"type":"ephemeral"}` ||
				string(marks.Tools[len(marks.Tools)-1].CacheControl) != `{"type":"ephemeral","ttl":"1h"}` ||
				strings.Count(body, `"cache_control"`) != 2 {
				t.Fatalf("round %d want top-level 5m + BP1 1h tool only: %s", i, body)
			}
		}
	})
}
