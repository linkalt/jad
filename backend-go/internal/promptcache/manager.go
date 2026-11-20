package promptcache

import (
	"context"
	"encoding/json"
	"fmt"
)

// Prepare applies profile to one provider request of the given api. It returns the context to
// stream with (carrying a Plan for anthropic_messages) and the body to send. Disabled and
// zero profiles, and api chat_completions, return their inputs unchanged. Advanced profiles
// use the RequestLayout on ctx, or one derived from body when there is none.
func Prepare(ctx context.Context, api string, profile Profile, body json.RawMessage) (context.Context, json.RawMessage, error) {
	if profile.Mode == "" || profile.Mode == ModeDisabled || api == APIChatCompletions {
		return ctx, body, nil
	}
	if profile.Mode != ModeStandard && profile.Mode != ModeAdvanced {
		return nil, nil, fmt.Errorf("cache profile %q: mode %q is not valid", profile.Name, profile.Mode)
	}
	switch api {
	case APIResponses:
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
		out, err := rewriter.Rebuild(body, PlanFor(api, profile, layoutFor(ctx, body)))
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
