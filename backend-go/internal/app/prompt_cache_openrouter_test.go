package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
)

func TestPromptCacheOptionsDetectsOpenRouter(t *testing.T) {
	for name, test := range map[string]struct {
		model sessionfs.Model
		want  bool
	}{
		"provider label": {sessionfs.Model{Provider: "openrouter"}, true},
		"base_url":       {sessionfs.Model{Provider: "openai", BaseURL: "https://openrouter.ai/api/v1"}, true},
		"direct openai":  {sessionfs.Model{Provider: "openai", BaseURL: "https://api.openai.com/v1"}, false},
		"default":        {sessionfs.Model{Provider: "openai"}, false},
	} {
		if got := promptCacheOptions(test.model).OpenRouter; got != test.want {
			t.Errorf("%s: OpenRouter = %v, want %v", name, got, test.want)
		}
	}
}

// openRouterBody ends in a user message that holds only an image after one with text, so a
// breakpoint on the last user message can only land on text on OpenRouter.
const openRouterBody = `{"model":"m","input":[
 {"role":"developer","content":"You are jad."},
 {"role":"user","content":[{"type":"input_text","text":"look"}]},
 {"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]}`

const advancedNoLastStepProfile = `{"schema_version":1,"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{
  "system":{"enabled":true,"ttl":"12h"},"last_step":{"enabled":false}}}`

func TestWithPromptCacheOpenRouterBodies(t *testing.T) {
	openRouter := promptCacheOptions(sessionfs.Model{Provider: "openrouter"})
	stream := func(t *testing.T, profile promptcache.Profile, opts promptcache.PrepareOptions) (string, error) {
		t.Helper()
		inner := &cacheRecorder{}
		err := withPromptCache(inner, sessionfs.APIResponses, profile, opts).Stream(context.Background(), json.RawMessage(openRouterBody), func(responses.Event) error { return nil })
		if len(inner.bodies) == 0 {
			return "", err
		}
		return inner.bodies[0], err
	}
	t.Run("standard passes the body through", func(t *testing.T) {
		sent, err := stream(t, builtinCacheProfile(t, promptcache.BuiltinStandard), openRouter)
		if err != nil || sent != openRouterBody {
			t.Fatalf("err %v, body %s", err, sent)
		}
		sent, err = stream(t, builtinCacheProfile(t, promptcache.BuiltinStandard), promptcache.PrepareOptions{})
		if err != nil || !strings.Contains(sent, `"prompt_cache_options":{"mode":"implicit"}`) {
			t.Fatalf("direct OpenAI standard changed: %v %s", err, sent)
		}
	})
	t.Run("standard with a ttl fails before the provider", func(t *testing.T) {
		sent, err := stream(t, parseCacheProfile(t, "slow", `{"mode":"standard","ttl":"12h"}`), openRouter)
		if err == nil || !strings.HasPrefix(err.Error(), "prompt cache: ") || !strings.Contains(err.Error(), `only accepts mode "explicit"`) || sent != "" {
			t.Fatalf("err %v, sent %q", err, sent)
		}
	})
	t.Run("advanced marks text and sends explicit options", func(t *testing.T) {
		marked := func(sent string, item int) bool {
			var request struct {
				Input []struct {
					Content json.RawMessage `json:"content"`
				} `json:"input"`
			}
			if err := json.Unmarshal([]byte(sent), &request); err != nil {
				t.Fatal(err)
			}
			return strings.Contains(string(request.Input[item].Content), "prompt_cache_breakpoint")
		}
		sent, err := stream(t, parseCacheProfile(t, "adv", openaiAdvancedProfile), openRouter)
		if err != nil || !strings.Contains(sent, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) {
			t.Fatalf("err %v, body %s", err, sent)
		}
		if marked(sent, 2) || !marked(sent, 1) {
			t.Fatalf("OpenRouter must mark the text part (input[1]) and not the image (input[2]): %s", sent)
		}
		direct, err := stream(t, parseCacheProfile(t, "adv", openaiAdvancedProfile), promptcache.PrepareOptions{})
		if err != nil || !marked(direct, 2) || marked(direct, 1) {
			t.Fatalf("direct OpenAI must keep marking the image (input[2]): %v %s", err, direct)
		}
	})
	t.Run("advanced with last_step disabled never sends implicit mode", func(t *testing.T) {
		sent, err := stream(t, parseCacheProfile(t, "bp4", advancedNoLastStepProfile), openRouter)
		if err != nil || strings.Contains(sent, "prompt_cache_options") || strings.Contains(sent, "implicit") || !strings.Contains(sent, "prompt_cache_breakpoint") {
			t.Fatalf("err %v, body %s", err, sent)
		}
		direct, err := stream(t, parseCacheProfile(t, "bp4", advancedNoLastStepProfile), promptcache.PrepareOptions{})
		if err != nil || !strings.Contains(direct, `"prompt_cache_options":{"mode":"implicit","ttl":"30m"}`) {
			t.Fatalf("direct OpenAI implicit options changed: %v %s", err, direct)
		}
	})
}

// The primary and every fallback target take the OpenRouter flag from their own model.
func TestRunStreamerWrapsEachTargetForItsOwnProvider(t *testing.T) {
	resolver := &Resolver{logger: slog.New(slog.DiscardHandler)}
	standard := builtinCacheProfile(t, promptcache.BuiltinStandard)
	target := func(provider, baseURL string) sessionfs.SessionConfig {
		return sessionfs.SessionConfig{ModelPath: "m.json", Model: sessionfs.Model{Name: "m", Provider: provider, BaseURL: baseURL, API: sessionfs.APIResponses, CacheProfile: standard}}
	}
	fallback := fallbackDefaults
	for name, test := range map[string]struct{ primary, fallback sessionfs.SessionConfig }{
		"direct primary, openrouter fallback": {target("openai", ""), target("openrouter", "")},
		"openrouter primary, direct fallback": {target("openrouter", ""), target("openai", "https://openrouter.ai/api/v1")},
	} {
		t.Run(name, func(t *testing.T) {
			test.primary.ModelFallback = &fallback
			streamer := resolver.buildRunStreamer(streamerPlan{config: test.primary, apiKey: "k", targets: []plannedFallback{{id: "fb/m", config: test.fallback, apiKey: "k"}}})
			chain, ok := streamer.(*fallbackStreamer)
			if !ok {
				t.Fatalf("streamer is %T", streamer)
			}
			for label, got := range map[string]responses.Streamer{"primary": chain.primary, "fallback": chain.targets[0].streamer} {
				wrapped, ok := got.(*promptCacheStreamer)
				if !ok {
					t.Fatalf("%s is %T", label, got)
				}
				want := promptCacheOptions(test.primary.Model)
				if label == "fallback" {
					want = promptCacheOptions(test.fallback.Model)
				}
				if wrapped.opts != want {
					t.Errorf("%s opts = %+v, want %+v", label, wrapped.opts, want)
				}
			}
		})
	}
}

// CompleteText runs through the same run streamer, so an OpenRouter model gets the same body.
func TestCompleteTextOnOpenRouterNeverSendsImplicitMode(t *testing.T) {
	resolver := &Resolver{logger: slog.New(slog.DiscardHandler)}
	twoTurns := []session.TextMessage{{Role: "user", Text: "q1"}, {Role: "assistant", Text: "a1"}, {Role: "user", Text: "hi"}}
	for name, test := range map[string]struct {
		profile string
		check   func(t *testing.T, sent string)
	}{
		"standard": {promptcache.BuiltinStandard, func(t *testing.T, sent string) {
			if strings.Contains(sent, "prompt_cache_options") {
				t.Fatalf("OpenRouter standard sent options: %s", sent)
			}
		}},
		"advanced": {openaiAdvancedProfile, func(t *testing.T, sent string) {
			if !strings.Contains(sent, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) || !strings.Contains(sent, `"prompt_cache_breakpoint"`) {
				t.Fatalf("OpenRouter advanced lost its explicit cache fields: %s", sent)
			}
		}},
		"advanced without last_step": {advancedNoLastStepProfile, func(t *testing.T, sent string) {
			if strings.Contains(sent, "prompt_cache_options") || !strings.Contains(sent, `"prompt_cache_breakpoint"`) {
				t.Fatalf("OpenRouter advanced without BP4 sent options: %s", sent)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			provider, requests := responsesToolProvider(t)
			profile := promptcache.Profile{}
			if test.profile == promptcache.BuiltinStandard {
				profile = builtinCacheProfile(t, test.profile)
			} else {
				profile = parseCacheProfile(t, "p", test.profile)
			}
			config := sessionfs.SessionConfig{ModelPath: "m.json", Model: sessionfs.Model{Name: "gpt-test", Provider: "openrouter", API: sessionfs.APIResponses, BaseURL: provider.URL + "/v1", CacheProfile: profile}}
			streamer, _ := resolver.runStreamer(config, "k")
			if _, err := session.CompleteText(context.Background(), streamer, runnerModelSettings(config), "Be brief.", twoTurns, 100, 0); err != nil {
				t.Fatalf("CompleteText: %v", err)
			}
			test.check(t, requests.bodies[0])
		})
	}
}
