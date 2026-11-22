package promptcache

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Prepare applies profile to one provider request of the given api. It returns the context to
// stream with (carrying a Plan for anthropic_messages) and the body to send. Disabled and
// zero profiles, and api chat_completions, return their inputs unchanged. Advanced profiles
// use the RequestLayout on ctx, or one derived from body when there is none.
func Prepare(ctx context.Context, api string, profile Profile, body json.RawMessage) (context.Context, json.RawMessage, error) {
	return PrepareWithOptions(ctx, api, profile, body, PrepareOptions{})
}

// PrepareOptions describes the request target to Prepare. The zero value is a direct OpenAI
// (or other non-OpenRouter) target.
type PrepareOptions struct {
	// OpenRouter marks a Responses request bound for OpenRouter (see IsOpenRouterTarget). Its
	// prompt_cache_options only accepts mode "explicit" and its prompt_cache_breakpoint is
	// defined on input_text parts only, so the manager never sends implicit mode there and
	// marks text parts only.
	OpenRouter bool
}

// IsOpenRouterTarget reports whether a model with the given provider label and base_url
// talks to OpenRouter: the provider is "openrouter" (any case), or the base_url host is
// openrouter.ai or one of its subdomains.
func IsOpenRouterTarget(provider, baseURL string) bool {
	if strings.EqualFold(strings.TrimSpace(provider), "openrouter") {
		return true
	}
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai")
}

// PrepareWithOptions is Prepare for a known target: see PrepareOptions.
func PrepareWithOptions(ctx context.Context, api string, profile Profile, body json.RawMessage, opts PrepareOptions) (context.Context, json.RawMessage, error) {
	if profile.Mode == "" || profile.Mode == ModeDisabled || api == APIChatCompletions {
		return ctx, body, nil
	}
	if profile.Mode != ModeStandard && profile.Mode != ModeAdvanced {
		return nil, nil, fmt.Errorf("cache profile %q: mode %q is not valid", profile.Name, profile.Mode)
	}
	switch api {
	case APIGeminiInteractions:
		// Implicit caching: the request is sent as is.
		if err := implicitOnlyError(profile, api); err != nil {
			return nil, nil, err
		}
		return ctx, body, nil
	case APIResponses:
		openRouter := opts.OpenRouter && api == APIResponses
		if profile.Mode == ModeStandard && openRouter {
			// OpenRouter has no implicit mode: without a TTL there is nothing to send.
			if profile.TTL != "" {
				return nil, nil, errOpenRouterStandardTTL(profile.Name)
			}
			return ctx, body, nil
		}
		if profile.Mode == ModeStandard {
			out, err := setImplicitOptions(body, profile.TTL)
			if err != nil {
				return nil, nil, err
			}
			return ctx, out, nil
		}
		plugin, _ := LookupPlugin(profile.Provider)
		rewriter, ok := plugin.(ResponsesRewriter)
		if !ok {
			return nil, nil, fmt.Errorf("cache profile %q: provider %q cannot rewrite api %s requests", profile.Name, profile.Provider, api)
		}
		plan := PlanFor(api, profile, layoutFor(ctx, body))
		plan.OpenRouter = openRouter
		out, err := rewriter.Rebuild(body, plan)
		if err != nil {
			return nil, nil, err
		}
		return ctx, out, nil
	case APIAnthropicMessages:
		var plan Plan
		if profile.Mode == ModeStandard {
			plan = PlanFor(api, profile, RequestLayout{})
		} else {
			plan = PlanFor(api, profile, layoutFor(ctx, body))
		}
		return WithPlan(ctx, plan), body, nil
	}
	return nil, nil, fmt.Errorf("cache profile %q: api %q is not known", profile.Name, api)
}

// layoutFor returns the layout on ctx, or one derived from body.
func layoutFor(ctx context.Context, body json.RawMessage) RequestLayout {
	if layout, ok := RequestLayoutFrom(ctx); ok {
		return layout
	}
	return DeriveLayoutFromBody(body)
}

// setImplicitOptions sets prompt_cache_options to {"mode":"implicit"[,"ttl":ttl]}; the other
// top-level values keep their bytes and keys are written sorted.
func setImplicitOptions(body json.RawMessage, ttl string) (json.RawMessage, error) {
	fields, err := decodeBody(body)
	if err != nil {
		return nil, err
	}
	if fields[cacheOptionsKey], err = modeTTL("implicit", ttl); err != nil {
		return nil, err
	}
	return encodeObject(fields), nil
}

// errOpenRouterStandardTTL is the refusal of a standard profile with a TTL on OpenRouter: its
// standard form can only be implicit mode, which OpenRouter's prompt_cache_options lacks.
func errOpenRouterStandardTTL(name string) error {
	return fmt.Errorf(`cache profile %q: ttl is not supported for a standard profile on OpenRouter: its prompt_cache_options only accepts mode "explicit", so use an advanced profile or drop the ttl`, name)
}
