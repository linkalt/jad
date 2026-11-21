package app

import (
	"context"
	"encoding/json"
	"fmt"

	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/sessionfs"
)

// promptCacheStreamer applies one model target's cache profile to every request it streams:
// the cache manager rewrites a Responses body or attaches the plan an in-process translator
// places. It holds no state, so fallbacks and sub-agents can share it.
type promptCacheStreamer struct {
	inner   responses.Streamer
	api     string
	profile promptcache.Profile
	opts    promptcache.PrepareOptions
}

// promptCacheOptions describes model's target to the cache manager (OpenRouter or not).
func promptCacheOptions(model sessionfs.Model) promptcache.PrepareOptions {
	return promptcache.PrepareOptions{OpenRouter: promptcache.IsOpenRouterTarget(model.Provider, model.BaseURL)}
}

// withPromptCache wraps inner with the cache manager. Disabled and zero profiles and
// chat_completions models change nothing, so they get inner itself.
func withPromptCache(inner responses.Streamer, api string, profile promptcache.Profile, opts promptcache.PrepareOptions) responses.Streamer {
	if profile.Mode == "" || profile.Mode == promptcache.ModeDisabled || api == sessionfs.APIChatCompletions {
		return inner
	}
	return &promptCacheStreamer{inner: inner, api: api, profile: profile, opts: opts}
}

func (s *promptCacheStreamer) Stream(ctx context.Context, body json.RawMessage, handle responses.EventHandler) error {
	ctx, body, err := promptcache.PrepareWithOptions(ctx, s.api, s.profile, body, s.opts)
	if err != nil {
		return fmt.Errorf("prompt cache: %w", err)
	}
	return s.inner.Stream(ctx, body, handle)
}
