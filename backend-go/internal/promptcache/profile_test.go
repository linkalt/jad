package promptcache

import (
	"strings"
	"testing"
)

func mustParse(t *testing.T, name, data string) Profile {
	t.Helper()
	profile, err := ParseProfile("/g/cache/"+name+".json", []byte(data))
	if err != nil {
		t.Fatalf("ParseProfile(%s): %v", name, err)
	}
	return profile
}

func TestBuiltin(t *testing.T) {
	for _, test := range []struct {
		name string
		want Profile
		ok   bool
	}{
		{"", Profile{Name: "disabled", Mode: ModeDisabled}, true},
		{"standard", Profile{Name: "standard", Mode: ModeStandard}, true},
		{"disabled", Profile{Name: "disabled", Mode: ModeDisabled}, true},
		{"openai-advanced", Profile{}, false},
	} {
		got, ok := Builtin(test.name)
		if got != test.want || ok != test.ok {
			t.Errorf("Builtin(%q) = %+v, %v; want %+v, %v", test.name, got, ok, test.want, test.ok)
		}
	}
	if !ReservedName("standard") || !ReservedName("disabled") || ReservedName("") || ReservedName("Standard") {
		t.Error("ReservedName reports the wrong names")
	}
}

func TestParseProfileAdvancedDefaults(t *testing.T) {
	for _, test := range []struct {
		provider, ttl string
	}{{"openai", "30m"}, {"anthropic", "5m"}} {
		got := mustParse(t, "p", `{"mode":"advanced","provider":"`+test.provider+`"}`)
		slot := Breakpoint{Enabled: true, TTL: test.ttl}
		stride := Breakpoint{Enabled: true, TTL: test.ttl, Every: 1}
		want := Profile{Name: "p", Mode: ModeAdvanced, Provider: test.provider, TTL: test.ttl,
			Breakpoints: Breakpoints{System: slot, Compaction: slot, LastTurn: stride, LastStep: stride}}
		if got != want {
			t.Errorf("%s: got %+v, want %+v", test.provider, got, want)
		}
	}
}

func TestParseProfileExamples(t *testing.T) {
	got := mustParse(t, "openai-advanced", `{
  "schema_version": 1,
  "description": "OpenAI gpt-5.6+ 4-breakpoint explicit caching",
  "mode": "advanced",
  "provider": "openai",
  "ttl": "30m",
  "breakpoints": {
    "system":           { "enabled": true, "ttl": "12h" },
    "compaction_cache": { "enabled": true, "ttl": "12h" },
    "last_turn":        { "enabled": true, "every": 2, "ttl": "30m" },
    "last_step":        { "enabled": true, "every": 1, "ttl": "30m" }
  }
}`)
	want := Profile{Name: "openai-advanced", Mode: ModeAdvanced, Provider: "openai", TTL: "30m", Breakpoints: Breakpoints{
		System:     Breakpoint{Enabled: true, TTL: "12h"},
		Compaction: Breakpoint{Enabled: true, TTL: "12h"},
		LastTurn:   Breakpoint{Enabled: true, TTL: "30m", Every: 2},
		LastStep:   Breakpoint{Enabled: true, TTL: "30m", Every: 1},
	}}
	if got != want {
		t.Errorf("openai-advanced: got %+v, want %+v", got, want)
	}

	got = mustParse(t, "openai-no-compaction", `{"schema_version":1,"mode":"advanced","provider":"openai","ttl":"30m",
"breakpoints":{"compaction_cache":{"enabled":false,"ttl":"12h"},"last_turn":{"every":2}}}`)
	want = Profile{Name: "openai-no-compaction", Mode: ModeAdvanced, Provider: "openai", TTL: "30m", Breakpoints: Breakpoints{
		System:   Breakpoint{Enabled: true, TTL: "30m"},
		LastTurn: Breakpoint{Enabled: true, TTL: "30m", Every: 2},
		LastStep: Breakpoint{Enabled: true, TTL: "30m", Every: 1},
	}}
	if got != want {
		t.Errorf("openai-no-compaction: got %+v, want %+v", got, want)
	}

	if got := mustParse(t, "std", `{"mode":"standard","provider":"openai","ttl":"12h"}`); got != (Profile{Name: "std", Mode: ModeStandard, Provider: "openai", TTL: "12h"}) {
		t.Errorf("standard: got %+v", got)
	}
	if got := mustParse(t, "std", `{"mode":"standard","ttl":"1h"}`); got != (Profile{Name: "std", Mode: ModeStandard, TTL: "1h"}) {
		t.Errorf("standard without provider: got %+v", got)
	}
	if got := mustParse(t, "off", `{"mode":"disabled","description":"x"}`); got != (Profile{Name: "off", Mode: ModeDisabled}) {
		t.Errorf("disabled: got %+v", got)
	}
}

func TestParseProfileErrors(t *testing.T) {
	for _, test := range []struct {
		name, file, data, want string
	}{
		{"reserved standard", "standard", `{"mode":"standard"}`, "built-in cache profile name"},
		{"reserved disabled", "disabled", `{"mode":"disabled"}`, "built-in cache profile name"},
		{"invalid json", "p", `{"mode":`, "not valid JSON"},
		{"not object", "p", `[]`, "must be a JSON object"},
		{"null", "p", `null`, "must be a JSON object"},
		{"unknown key", "p", `{"mode":"standard","tll":"5m"}`, `unknown field "tll"`},
		{"schema version", "p", `{"schema_version":2,"mode":"standard"}`, "schema_version must be 1"},
		{"schema version string", "p", `{"schema_version":"1","mode":"standard"}`, "schema_version must be 1"},
		{"description type", "p", `{"description":1,"mode":"standard"}`, "description must be a string"},
		{"mode missing", "p", `{}`, "mode is required"},
		{"mode null", "p", `{"mode":null}`, "mode must be a string"},
		{"mode unknown", "p", `{"mode":"auto"}`, `mode "auto" is not valid`},
		{"disabled provider", "p", `{"mode":"disabled","provider":"openai"}`, "provider is not valid in mode disabled"},
		{"disabled ttl", "p", `{"mode":"disabled","ttl":"5m"}`, "ttl is not valid in mode disabled"},
		{"disabled breakpoints", "p", `{"mode":"disabled","breakpoints":{}}`, "breakpoints is not valid in mode disabled"},
		{"standard breakpoints", "p", `{"mode":"standard","breakpoints":{}}`, "breakpoints is only valid in mode advanced"},
		{"standard provider unknown", "p", `{"mode":"standard","provider":"gemini"}`, `provider "gemini" is not known`},
		{"standard ttl for provider", "p", `{"mode":"standard","provider":"anthropic","ttl":"12h"}`, `ttl "12h" is not valid for provider anthropic`},
		{"standard ttl unknown", "p", `{"mode":"standard","ttl":"2h"}`, `ttl "2h" is not valid for any provider`},
		{"advanced no provider", "p", `{"mode":"advanced"}`, "provider is required in mode advanced"},
		{"advanced ttl", "p", `{"mode":"advanced","provider":"openai","ttl":"5m"}`, `ttl "5m" is not valid for provider openai`},
		{"breakpoints not object", "p", `{"mode":"advanced","provider":"openai","breakpoints":[]}`, "breakpoints must be a JSON object"},
		{"breakpoints unknown slot", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"tools":{}}}`, `breakpoints has unknown field "tools"`},
		{"slot unknown key", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"enable":true}}}`, `breakpoints.system: breakpoint has unknown field "enable"`},
		{"every on system", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"every":2}}}`, `breakpoints.system: breakpoint has unknown field "every"`},
		{"every on compaction", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"compaction_cache":{"every":2}}}`, `unknown field "every"`},
		{"every zero", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"every":0}}}`, "breakpoints.last_turn: every must be an integer 1..100"},
		{"every too large", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_step":{"every":101}}}`, "breakpoints.last_step: every must be an integer 1..100"},
		{"every fraction", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_step":{"every":1.5}}}`, "every must be an integer"},
		{"every null", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"every":null}}}`, "every must be an integer"},
		{"enabled null", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"enabled":null}}}`, "enabled must be a boolean"},
		{"breakpoints null", "p", `{"mode":"advanced","provider":"openai","breakpoints":null}`, "breakpoints must be a JSON object"},
		{"enabled type", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"enabled":"yes"}}}`, "enabled must be a boolean"},
		{"slot ttl", "p", `{"mode":"advanced","provider":"anthropic","breakpoints":{"system":{"ttl":"12h"}}}`, `breakpoints.system: ttl "12h" is not valid for provider anthropic`},
		{"all disabled", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"enabled":false},"compaction_cache":{"enabled":false},"last_turn":{"enabled":false},"last_step":{"enabled":false}}}`, "all breakpoints are disabled"},
		{"monotonic", "p", `{"mode":"advanced","provider":"anthropic","breakpoints":{"system":{"ttl":"5m"},"compaction_cache":{"ttl":"1h"}}}`, `breakpoints.compaction_cache.ttl "1h" is longer than breakpoints.system.ttl "5m"`},
		{"monotonic later slot", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_step":{"ttl":"12h"}}}`, `breakpoints.last_step.ttl "12h" is longer than breakpoints.last_turn.ttl "30m"`},
		{"bp3 bp4 mismatch openai", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"ttl":"12h"},"compaction_cache":{"ttl":"12h"},"last_turn":{"ttl":"12h"},"last_step":{"ttl":"30m"}}}`, `breakpoints.last_turn.ttl "12h" and breakpoints.last_step.ttl "30m" must match`},
		{"bp3 bp4 mismatch openai inherited", "p", `{"mode":"advanced","provider":"openai","ttl":"12h","breakpoints":{"last_step":{"ttl":"30m"}}}`, `breakpoints.last_turn.ttl "12h" and breakpoints.last_step.ttl "30m" must match`},
		{"bp3 bp4 mismatch anthropic", "p", `{"mode":"advanced","provider":"anthropic","breakpoints":{"system":{"ttl":"1h"},"compaction_cache":{"ttl":"1h"},"last_turn":{"ttl":"1h"},"last_step":{"ttl":"5m"}}}`, `breakpoints.last_turn.ttl "1h" and breakpoints.last_step.ttl "5m" must match`},
		{"bp3 bp4 mismatch anthropic inherited", "p", `{"mode":"advanced","provider":"anthropic","ttl":"1h","breakpoints":{"last_step":{"ttl":"5m"}}}`, `breakpoints.last_turn.ttl "1h" and breakpoints.last_step.ttl "5m" must match`},
		{"bp4 disabled leaves only implicit", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"enabled":false},"compaction_cache":{"enabled":false},"last_step":{"enabled":false}}}`, "all breakpoints are disabled"},
		{"bp4 disabled ignores last_turn enabled", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"enabled":false},"compaction_cache":{"enabled":false},"last_turn":{"enabled":true},"last_step":{"enabled":false}}}`, "all breakpoints are disabled"},
		{"bp4 disabled still validates last_turn fields", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"every":0},"last_step":{"enabled":false}}}`, "breakpoints.last_turn: every must be an integer 1..100"},
		{"bp4 disabled still validates last_turn ttl", "p", `{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"ttl":"bogus"},"last_step":{"enabled":false}}}`, `breakpoints.last_turn: ttl "bogus" is not valid`},
		{"bp4 disabled non-monotonic profile ttl openai", "p", `{"mode":"advanced","provider":"openai","ttl":"12h","breakpoints":{"system":{"ttl":"30m"},"compaction_cache":{"enabled":false},"last_step":{"enabled":false}}}`, `ttl "12h" (used by global implicit caching when last_step is disabled) is longer than breakpoints.system.ttl "30m"`},
		{"bp4 disabled non-monotonic profile ttl anthropic", "p", `{"mode":"advanced","provider":"anthropic","ttl":"1h","breakpoints":{"system":{"ttl":"5m"},"compaction_cache":{"ttl":"5m"},"last_step":{"enabled":false}}}`, `ttl "1h" (used by global implicit caching when last_step is disabled) is longer than breakpoints.compaction_cache.ttl "5m"`},
	} {
		path := "/g/cache/" + test.file + ".json"
		_, err := ParseProfile(path, []byte(test.data))
		if err == nil || !strings.Contains(err.Error(), test.want) || !strings.HasPrefix(err.Error(), path+": ") {
			t.Errorf("%s: err = %v, want %q prefixed by the path", test.name, err, test.want)
		}
	}
}

func TestParseProfileMonotonicSkipsDisabledSlots(t *testing.T) {
	// A disabled slot with a short TTL does not constrain later enabled slots, and disabling
	// either last_turn or last_step lifts the equal-TTL requirement between them.
	got := mustParse(t, "p", `{"mode":"advanced","provider":"anthropic","ttl":"1h","breakpoints":{"compaction_cache":{"enabled":false,"ttl":"5m"}}}`)
	if got.Breakpoints.Compaction != (Breakpoint{}) || got.Breakpoints.LastTurn.TTL != "1h" || got.Breakpoints.LastStep.TTL != "1h" {
		t.Errorf("disabled compaction: got %+v", got.Breakpoints)
	}
	// Disabling last_step automatically disables last_turn as well (both omitted and explicit).
	for _, data := range []string{
		`{"mode":"advanced","provider":"openai","breakpoints":{"system":{"ttl":"12h"},"compaction_cache":{"ttl":"12h"},"last_turn":{"ttl":"12h"},"last_step":{"enabled":false}}}`,
		`{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{"system":{"ttl":"12h"},"compaction_cache":{"ttl":"12h"},"last_step":{"enabled":false}}}`,
	} {
		got = mustParse(t, "p", data)
		if got.Breakpoints.LastTurn != (Breakpoint{}) || got.Breakpoints.LastStep != (Breakpoint{}) || got.Breakpoints.System.TTL != "12h" || got.Breakpoints.Compaction.TTL != "12h" {
			t.Errorf("last_step disabled (%s): got %+v", data, got.Breakpoints)
		}
	}
	got = mustParse(t, "p", `{"mode":"advanced","provider":"anthropic","ttl":"5m","breakpoints":{"system":{"ttl":"1h"},"compaction_cache":{"ttl":"1h"},"last_step":{"enabled":false}}}`)
	if got.Breakpoints.LastTurn != (Breakpoint{}) || got.Breakpoints.LastStep != (Breakpoint{}) || got.TTL != "5m" {
		t.Errorf("anthropic last_step disabled: got %+v", got)
	}
	got = mustParse(t, "p", `{"mode":"advanced","provider":"openai","breakpoints":{"system":{"ttl":"12h"},"compaction_cache":{"ttl":"12h"},"last_turn":{"enabled":false},"last_step":{"ttl":"30m"}}}`)
	if got.Breakpoints.LastTurn != (Breakpoint{}) || got.Breakpoints.LastStep.TTL != "30m" {
		t.Errorf("last_turn disabled: got %+v", got.Breakpoints)
	}
	// Matching BP3/BP4 TTLs at both short and long lifetimes are accepted.
	for _, data := range []string{
		`{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"ttl":"30m"},"last_step":{"ttl":"30m"}}}`,
		`{"mode":"advanced","provider":"openai","ttl":"12h","breakpoints":{"last_turn":{"ttl":"12h"},"last_step":{"ttl":"12h"}}}`,
		`{"mode":"advanced","provider":"anthropic","breakpoints":{"last_turn":{"ttl":"5m"},"last_step":{"ttl":"5m"}}}`,
		`{"mode":"advanced","provider":"anthropic","ttl":"1h","breakpoints":{"last_turn":{"ttl":"1h"},"last_step":{"ttl":"1h"}}}`,
	} {
		mustParse(t, "match", data)
	}
}

func TestProfileIsComparable(t *testing.T) {
	data := `{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"every":3}}}`
	a, b := mustParse(t, "p", data), mustParse(t, "p", data)
	if a != b {
		t.Error("equal profiles compare unequal")
	}
	b.Breakpoints.LastTurn.Every = 2
	if a == b {
		t.Error("different profiles compare equal")
	}
	var zero Profile
	if zero.Mode != "" || zero == a {
		t.Error("zero profile")
	}
}

func TestValidateForModel(t *testing.T) {
	standard, _ := Builtin("standard")
	disabled, _ := Builtin("disabled")
	openaiAdvanced := mustParse(t, "oa", `{"mode":"advanced","provider":"openai"}`)
	anthropicAdvanced := mustParse(t, "aa", `{"mode":"advanced","provider":"anthropic"}`)
	openaiStandard := mustParse(t, "os", `{"mode":"standard","provider":"openai","ttl":"12h"}`)
	ttl12h := mustParse(t, "t12", `{"mode":"standard","ttl":"12h"}`)
	ttl1h := mustParse(t, "t1", `{"mode":"standard","ttl":"1h"}`)
	for _, test := range []struct {
		name            string
		profile         Profile
		api             string
		rawOptions, raw bool
		want            string // "" = valid
	}{
		{"zero with raw keys", Profile{}, APIResponses, true, true, ""},
		{"disabled with raw keys", disabled, APIAnthropicMessages, true, true, ""},
		{"standard raw options", standard, APIResponses, true, false, `set "cache_profile": "disabled" to manage it by hand`},
		{"standard raw cache_control", standard, APIAnthropicMessages, false, true, `set "cache_profile": "disabled" to keep it`},
		{"advanced raw options", openaiAdvanced, APIResponses, true, false, "request.prompt_cache_options is set"},
		{"standard responses", standard, APIResponses, false, false, ""},
		{"standard anthropic", standard, APIAnthropicMessages, false, false, ""},
		{"standard chat", standard, APIChatCompletions, false, false, ""},
		{"openai advanced responses", openaiAdvanced, APIResponses, false, false, ""},
		{"openai advanced anthropic", openaiAdvanced, APIAnthropicMessages, false, false, "provider openai, which does not serve api anthropic_messages"},
		{"openai advanced chat", openaiAdvanced, APIChatCompletions, false, false, "does not serve api chat_completions"},
		{"anthropic advanced anthropic", anthropicAdvanced, APIAnthropicMessages, false, false, ""},
		{"anthropic advanced responses", anthropicAdvanced, APIResponses, false, false, "provider anthropic, which does not serve api responses"},
		{"openai standard anthropic", openaiStandard, APIAnthropicMessages, false, false, "does not serve api anthropic_messages"},
		{"providerless advanced chat", Profile{Name: "x", Mode: ModeAdvanced}, APIChatCompletions, false, false, "mode advanced is not supported for api chat_completions"},
		{"standard ttl 12h responses", ttl12h, APIResponses, false, false, ""},
		{"standard ttl 12h anthropic", ttl12h, APIAnthropicMessages, false, false, `ttl "12h" is not valid for provider anthropic`},
		{"standard ttl 1h anthropic", ttl1h, APIAnthropicMessages, false, false, ""},
		{"standard ttl 1h responses", ttl1h, APIResponses, false, false, `ttl "1h" is not valid for provider openai`},
		{"standard ttl chat", ttl1h, APIChatCompletions, false, false, "ttl has no meaning for api chat_completions"},
		{"standard gemini", standard, APIGeminiInteractions, false, false, ""},
		{"zero gemini raw keys", Profile{}, APIGeminiInteractions, true, true, ""},
		{"standard gemini raw options", standard, APIGeminiInteractions, true, false, "request.prompt_cache_options is set"},
		{"standard gemini raw cache_control", standard, APIGeminiInteractions, false, true, "cache_control is set"},
		{"advanced gemini", openaiAdvanced, APIGeminiInteractions, false, false, "mode advanced is not supported for api gemini_interactions"},
		{"standard ttl gemini", ttl1h, APIGeminiInteractions, false, false, "ttl has no meaning for api gemini_interactions"},
		{"standard provider gemini", openaiStandard, APIGeminiInteractions, false, false, `provider "openai" is not supported for api gemini_interactions`},
		{"unknown mode gemini", Profile{Name: "x", Mode: "auto"}, APIGeminiInteractions, false, false, "not supported for api gemini_interactions"},
		{"unknown api", standard, "gemini", false, false, `api "gemini" is not known`},
		{"unknown mode", Profile{Name: "x", Mode: "auto"}, APIResponses, false, false, `mode "auto" is not valid`},
	} {
		err := ValidateForModel(test.profile, test.api, test.rawOptions, test.raw)
		if test.want == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", test.name, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err = %v, want %q", test.name, err, test.want)
		}
	}
}

func TestPluginRegistry(t *testing.T) {
	plugins := Plugins()
	if len(plugins) != 2 || plugins[0].Name() != "openai" || plugins[1].Name() != "anthropic" {
		t.Fatalf("Plugins() = %v", plugins)
	}
	plugins[0] = nil
	if Plugins()[0] == nil {
		t.Error("Plugins() exposes the registry")
	}
	for _, test := range []struct {
		name, api, defaultTTL, short, long string
	}{{"openai", APIResponses, "30m", "30m", "12h"}, {"anthropic", APIAnthropicMessages, "5m", "5m", "1h"}} {
		plugin, ok := LookupPlugin(test.name)
		if !ok || plugin.MaxBreakpoints() != 4 || !plugin.SupportsAPI(test.api) || plugin.SupportsAPI(APIChatCompletions) ||
			plugin.DefaultTTL() != test.defaultTTL || plugin.TTLOrder(test.short) != 1 || plugin.TTLOrder(test.long) != 2 ||
			plugin.TTLOrder("1d") != 0 || plugin.ValidateTTL(test.long) != nil || plugin.ValidateTTL("1d") == nil {
			t.Errorf("plugin %s does not match its contract", test.name)
		}
	}
	if _, ok := LookupPlugin("gemini"); ok {
		t.Error("unknown plugin found")
	}
	if _, ok := LookupPlugin("openai"); !ok {
		t.Fatal("openai missing")
	}
	plugin, _ := LookupPlugin("openai")
	if _, ok := plugin.(ResponsesRewriter); !ok {
		t.Error("openai is not a ResponsesRewriter")
	}
	plugin, _ = LookupPlugin("anthropic")
	if _, ok := plugin.(ResponsesRewriter); ok {
		t.Error("anthropic rewrites Responses bodies")
	}
}
