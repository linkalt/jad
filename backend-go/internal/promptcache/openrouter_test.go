package promptcache

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestIsOpenRouterTarget(t *testing.T) {
	for _, test := range []struct {
		provider, baseURL string
		want              bool
	}{
		{"openrouter", "", true},
		{"OpenRouter", "https://api.openai.com/v1", true},
		{" openrouter ", "", true},
		{"openai", "https://openrouter.ai/api/v1", true},
		{"openai", "https://OPENROUTER.AI/api/v1", true},
		{"openai", "https://eu.openrouter.ai/api/v1", true},
		{"openai", "https://openrouter.ai:8443/api/v1", true},
		{"openai", "", false},
		{"openai", "https://api.openai.com/v1", false},
		{"openai", "https://notopenrouter.ai/v1", false},
		{"openai", "https://openrouter.ai.evil.example/v1", false},
		{"openai", "https://proxy.example/openrouter.ai/v1", false},
		{"openai", "http://localhost:8080/v1", false},
		{"openai", "::not a url", false},
	} {
		if got := IsOpenRouterTarget(test.provider, test.baseURL); got != test.want {
			t.Errorf("IsOpenRouterTarget(%q, %q) = %v, want %v", test.provider, test.baseURL, got, test.want)
		}
	}
}

const (
	imageOnlyUser = `{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`
	textImageUser = `{"type":"message","role":"user","content":[{"type":"input_text","text":"look"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`
	fileOnlyUser  = `{"type":"message","role":"user","content":[{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,AA=="}]}`
	mixedOutput   = `{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"shot"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`
)

// rebuildFor applies one BP4-style anchor on input[index] (backward scan down to 0) with the
// given plan flags.
func rebuildFor(t *testing.T, openRouter, implicit bool, index, forward int, items ...string) string {
	t.Helper()
	plan := Plan{Mode: ModeAdvanced, Provider: "openai", TTL: "30m", OpenRouter: openRouter, Implicit: implicit,
		Anchors: []Anchor{{Slot: SlotLastStep, Index: index, Floor: 0, Forward: forward, TTL: "30m"}}}
	out, err := rebuildResponses(requestBody(items...), plan, openaiTTLs.order)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(out) {
		t.Fatalf("invalid JSON: %s", out)
	}
	return string(out)
}

const explicitMark = `"prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"}`

// marked lists the parts of the rebuilt body that carry a breakpoint as "item.part:type".
func marked(t *testing.T, body string) []string {
	t.Helper()
	var request struct {
		Input []struct {
			Content []map[string]any `json:"content"`
			Output  json.RawMessage  `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	var found []string
	for item, entry := range request.Input {
		parts := entry.Content
		if len(entry.Output) > 0 && entry.Output[0] == '[' {
			if err := json.Unmarshal(entry.Output, &parts); err != nil {
				t.Fatal(err)
			}
		}
		for part, fields := range parts {
			if _, ok := fields[breakpointKey]; ok {
				found = append(found, fmt.Sprintf("%d.%d:%v", item, part, fields["type"]))
			}
		}
	}
	return found
}

func TestRebuildOpenRouterMarksTextPartsOnly(t *testing.T) {
	// The newest item has no text part: OpenRouter falls back to the text of the item before
	// it, direct OpenAI stamps the image/file part itself.
	for name, test := range map[string]struct {
		items          []string
		index, forward int
		openRouter     string // the part that carries the breakpoint on OpenRouter
		direct         string // ... on direct OpenAI
	}{
		"image only item falls back to prior text":        {[]string{textImageUser, imageOnlyUser}, 1, -1, "0.0:input_text", "1.0:input_image"},
		"file only item falls back to prior text":         {[]string{textImageUser, fileOnlyUser}, 1, -1, "0.0:input_text", "1.0:input_file"},
		"text then image marks the text on OpenRouter":    {[]string{textImageUser}, 0, -1, "0.0:input_text", "0.1:input_image"},
		"forward anchor without text falls back backward": {[]string{textImageUser, imageOnlyUser}, 0, 1, "0.0:input_text", "1.0:input_image"},
		"tool output with image marks its text":           {[]string{userQ1, mixedOutput}, 1, -1, "1.0:input_text", "1.1:input_image"},
	} {
		t.Run(name, func(t *testing.T) {
			got := rebuildFor(t, true, false, test.index, test.forward, test.items...)
			if marks := marked(t, got); len(marks) != 1 || marks[0] != test.openRouter {
				t.Errorf("OpenRouter marked %v, want [%s]: %s", marks, test.openRouter, got)
			}
			if !strings.Contains(got, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) {
				t.Errorf("OpenRouter lost its explicit options: %s", got)
			}
			direct := rebuildFor(t, false, false, test.index, test.forward, test.items...)
			if marks := marked(t, direct); len(marks) != 1 || marks[0] != test.direct {
				t.Errorf("direct marked %v, want [%s]: %s", marks, test.direct, direct)
			}
		})
	}
}

func TestRebuildOpenRouterWithoutAnyTextDropsTheAnchor(t *testing.T) {
	got := rebuildFor(t, true, false, 1, -1, imageOnlyUser, fileOnlyUser)
	if strings.Contains(got, breakpointKey) {
		t.Errorf("a breakpoint was stamped with no text part: %s", got)
	}
	if !strings.Contains(got, `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) {
		t.Errorf("options missing: %s", got)
	}
}

func TestRebuildOpenRouterNeverSendsImplicitMode(t *testing.T) {
	got := rebuildFor(t, true, true, 0, -1, textImageUser)
	if strings.Contains(got, cacheOptionsKey) || strings.Contains(got, "implicit") {
		t.Errorf("OpenRouter body carries prompt_cache_options/implicit: %s", got)
	}
	if !strings.Contains(got, explicitMark) {
		t.Errorf("explicit breakpoint lost: %s", got)
	}
	direct := rebuildFor(t, false, true, 0, -1, textImageUser)
	if !strings.Contains(direct, `"prompt_cache_options":{"mode":"implicit","ttl":"30m"}`) {
		t.Errorf("direct OpenAI no longer sends implicit options: %s", direct)
	}
}

func TestPrepareWithOptionsOpenRouter(t *testing.T) {
	body := requestBody(devPrompt, userQ1)
	noTTL := mustParse(t, "std", `{"mode":"standard"}`)
	withTTL := mustParse(t, "std12", `{"mode":"standard","ttl":"12h"}`)
	noBP4 := mustParse(t, "o4", `{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{"system":{"ttl":"12h"},"last_step":{"enabled":false}}}`)
	advanced := mustParse(t, "adv", openaiAdvancedJSON)
	or := PrepareOptions{OpenRouter: true}

	t.Run("standard without ttl passes through", func(t *testing.T) {
		ctx := context.Background()
		gotCtx, got, err := PrepareWithOptions(ctx, APIResponses, noTTL, body, or)
		if err != nil || gotCtx != ctx || string(got) != string(body) {
			t.Fatalf("err %v, body %s", err, got)
		}
		_, got, err = PrepareWithOptions(ctx, APIResponses, noTTL, body, PrepareOptions{})
		if err != nil || !strings.Contains(string(got), `"prompt_cache_options":{"mode":"implicit"}`) {
			t.Fatalf("direct OpenAI standard changed: %v %s", err, got)
		}
	})
	t.Run("standard with ttl is refused", func(t *testing.T) {
		_, _, err := PrepareWithOptions(context.Background(), APIResponses, withTTL, body, or)
		if err == nil || !strings.Contains(err.Error(), `only accepts mode "explicit"`) {
			t.Fatalf("err = %v", err)
		}
		_, got, err := PrepareWithOptions(context.Background(), APIResponses, withTTL, body, PrepareOptions{})
		if err != nil || !strings.Contains(string(got), `"prompt_cache_options":{"mode":"implicit","ttl":"12h"}`) {
			t.Fatalf("direct OpenAI standard ttl changed: %v %s", err, got)
		}
	})
	t.Run("advanced with last_step disabled omits the options", func(t *testing.T) {
		_, got, err := PrepareWithOptions(context.Background(), APIResponses, noBP4, body, or)
		if err != nil || strings.Contains(string(got), cacheOptionsKey) || !strings.Contains(string(got), breakpointKey) {
			t.Fatalf("err %v, body %s", err, got)
		}
	})
	t.Run("advanced stays explicit", func(t *testing.T) {
		_, got, err := PrepareWithOptions(context.Background(), APIResponses, advanced, body, or)
		if err != nil || !strings.Contains(string(got), `"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`) {
			t.Fatalf("err %v, body %s", err, got)
		}
	})
	t.Run("direct options equal Prepare", func(t *testing.T) {
		_, want, err := Prepare(context.Background(), APIResponses, advanced, body)
		_, got, err2 := PrepareWithOptions(context.Background(), APIResponses, advanced, body, PrepareOptions{})
		if err != nil || err2 != nil || string(got) != string(want) {
			t.Fatalf("PrepareWithOptions{} differs from Prepare: %v %v\n%s\n%s", err, err2, got, want)
		}
	})
	t.Run("other apis ignore the flag", func(t *testing.T) {
		anthropic := mustParse(t, "a", `{"mode":"standard","provider":"anthropic","ttl":"1h"}`)
		ctx, got, err := PrepareWithOptions(context.Background(), APIAnthropicMessages, anthropic, body, or)
		if _, ok := PlanFrom(ctx); err != nil || !ok || string(got) != string(body) {
			t.Fatalf("anthropic plan missing or body changed: %v %s", err, got)
		}
		if _, got, err := PrepareWithOptions(context.Background(), APIChatCompletions, withTTL, body, or); err != nil || string(got) != string(body) {
			t.Fatalf("chat completions changed: %v %s", err, got)
		}
	})
}

func TestValidateModelOpenRouterAndCacheControl(t *testing.T) {
	standard, _ := Builtin("standard")
	disabled, _ := Builtin("disabled")
	ttl12h := mustParse(t, "t12", `{"mode":"standard","ttl":"12h"}`)
	openaiTTL := mustParse(t, "ot", `{"mode":"standard","provider":"openai","ttl":"30m"}`)
	advanced := mustParse(t, "adv", openaiAdvancedJSON)
	for _, test := range []struct {
		name    string
		profile Profile
		check   ModelCheck
		want    string // "" = valid
	}{
		{"cache_control with standard", standard, ModelCheck{API: APIResponses, RawResponsesCacheControl: true}, `request.cache_control is set`},
		{"cache_control with advanced", advanced, ModelCheck{API: APIResponses, RawResponsesCacheControl: true, OpenRouter: true}, `"cache_profile": "disabled"`},
		{"cache_control with disabled", disabled, ModelCheck{API: APIResponses, RawResponsesCacheControl: true}, ""},
		{"cache_control with zero", Profile{}, ModelCheck{API: APIResponses, RawResponsesCacheControl: true}, ""},
		{"cache_control without one", standard, ModelCheck{API: APIResponses}, ""},
		{"options win over cache_control", standard, ModelCheck{API: APIResponses, RawPromptCacheOptions: true, RawResponsesCacheControl: true}, "request.prompt_cache_options is set"},
		{"openrouter standard no ttl", standard, ModelCheck{API: APIResponses, OpenRouter: true}, ""},
		{"openrouter standard ttl", ttl12h, ModelCheck{API: APIResponses, OpenRouter: true}, `only accepts mode "explicit"`},
		{"openrouter standard ttl with provider", openaiTTL, ModelCheck{API: APIResponses, OpenRouter: true}, `only accepts mode "explicit"`},
		{"direct standard ttl", ttl12h, ModelCheck{API: APIResponses}, ""},
		{"direct standard ttl with provider", openaiTTL, ModelCheck{API: APIResponses}, ""},
		{"openrouter advanced", advanced, ModelCheck{API: APIResponses, OpenRouter: true}, ""},
		{"openrouter flag on anthropic", ttl12h, ModelCheck{API: APIAnthropicMessages, OpenRouter: true}, `ttl "12h" is not valid for provider anthropic`},
	} {
		err := ValidateModel(test.profile, test.check)
		if test.want == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", test.name, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err = %v, want %q", test.name, err, test.want)
		}
	}
}
