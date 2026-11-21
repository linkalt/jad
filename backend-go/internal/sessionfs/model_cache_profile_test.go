package sessionfs

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/sessionfs/layouttest"
)

// cacheModelSpec is a layout whose profile lists openai/cached (the default, naming cache
// profile name) and openai/default, with the cache profiles given.
func cacheModelSpec(name string, profiles map[string]map[string]any) layouttest.Spec {
	return layouttest.Spec{
		Models: map[string]map[string]any{
			"openai/cached":  {"provider": "openai", "model": "gpt-cached", "api_key_env": "FIXTURE_KEY", "cache_profile": name},
			"openai/default": {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY"},
		},
		ProfileModels: []string{"openai/cached", "openai/default"},
		CacheProfiles: profiles,
	}
}

// A model without cache_profile, and one naming a built-in, resolve with no folder at all:
// nothing is read, so a caller without a layout loads them.
func TestModelCacheProfileBuiltInsNeedNoFolder(t *testing.T) {
	model, err := hostedToolsModel(t, "")
	if err != nil || model.CacheProfileName != promptcache.BuiltinDisabled || model.CacheProfilePath != "" || model.CacheProfile != (promptcache.Profile{Name: "disabled", Mode: promptcache.ModeDisabled}) {
		t.Fatalf("default = %q %q %+v, %v", model.CacheProfileName, model.CacheProfilePath, model.CacheProfile, err)
	}
	for _, name := range []string{"standard", "disabled"} {
		model, err := hostedToolsModel(t, `,"cache_profile":"`+name+`"`)
		if err != nil || model.CacheProfileName != name || model.CacheProfilePath != "" || model.CacheProfile.Name != name {
			t.Fatalf("%s = %q %q %+v, %v", name, model.CacheProfileName, model.CacheProfilePath, model.CacheProfile, err)
		}
	}
	// A folder that cannot be read is never opened for a built-in.
	path := filepath.Join(t.TempDir(), "m.json")
	writeFileT(t, path, `{"provider":"openai","model":"gpt-test","cache_profile":"disabled"}`)
	if _, err := loadModel(path, "", "", cacheEnv{Dir: filepath.Join(t.TempDir(), "absent")}); err != nil {
		t.Fatal(err)
	}
	for extra, want := range map[string]string{
		`,"cache_profile":"fast"`: `cache profile "fast": no cache profile folder (catalogs.cache)`,
		`,"cache_profile":1`:      "cache_profile must be a non-empty string",
		`,"cache_profile":""`:     "cache_profile must be a non-empty string",
	} {
		if _, err := hostedToolsModel(t, extra); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", extra, err, want)
		}
	}
	// Omitting cache_profile (default disabled) and explicit disabled both keep a hand-written
	// request.prompt_cache_options; explicit standard refuses it.
	if _, err := hostedToolsModel(t, `,"request":{"prompt_cache_options":{"mode":"implicit"}}`); err != nil {
		t.Fatal(err)
	}
	if _, err := hostedToolsModel(t, `,"cache_profile":"disabled","request":{"prompt_cache_options":{"mode":"implicit"}}`); err != nil {
		t.Fatal(err)
	}
	_, err = hostedToolsModel(t, `,"cache_profile":"standard","request":{"prompt_cache_options":{"mode":"implicit"}}`)
	var configErr *ConfigError
	if !errors.As(err, &configErr) || !strings.Contains(err.Error(), "model.json: request.prompt_cache_options is set") {
		t.Fatalf("standard with request.prompt_cache_options = %v", err)
	}
}

// disabled works in a layout without a cache folder.
func TestModelCacheProfileDisabledWithoutACacheFolder(t *testing.T) {
	fixture := layouttest.Write(t, cacheModelSpec("disabled", nil))
	backdateTree(t, fixture.Root, fixture.GlobalDir)
	if _, err := os.Stat(fixture.CacheDir); !os.IsNotExist(err) {
		t.Fatalf("the fixture has a cache folder: %v", err)
	}
	config, _ := stampedLoad(t, fixture)
	if len(config.ModelCachePaths) != 0 {
		t.Fatalf("ModelCachePaths = %v for built-ins", config.ModelCachePaths)
	}
	loaded, err := config.WithModel()
	if err != nil || loaded.Model.CacheProfileName != "disabled" || loaded.Model.CacheProfile.Mode != promptcache.ModeDisabled {
		t.Fatalf("model = %+v, %v", loaded.Model, err)
	}
}

// A custom profile resolves from the cache folder, and its file is stamped: an edit or a delete
// makes the session's stamp stale.
func TestModelCacheProfileResolvesAndIsStamped(t *testing.T) {
	fixture := layouttest.Write(t, cacheModelSpec("fast", map[string]map[string]any{"fast": {"mode": "standard", "provider": "openai", "ttl": "12h"}}))
	backdateTree(t, fixture.Root, fixture.GlobalDir)
	profile := filepath.Join(fixture.CacheDir, "fast.json")

	config, stamp := stampedLoad(t, fixture)
	if config.CacheDir != fixture.CacheDir || config.ModelCachePaths[config.ModelPath] != profile || len(config.ModelCachePaths) != 1 {
		t.Fatalf("CacheDir %q ModelCachePaths %v", config.CacheDir, config.ModelCachePaths)
	}
	loaded, err := config.WithModel()
	if err != nil {
		t.Fatal(err)
	}
	if model := loaded.Model; model.CacheProfileName != "fast" || model.CacheProfilePath != profile || model.CacheProfile.Name != "fast" || model.CacheProfile.TTL != "12h" {
		t.Fatalf("model cache = %q %q %+v", model.CacheProfileName, model.CacheProfilePath, model.CacheProfile)
	}
	if files := config.ModelETagFiles(config.ModelPath); !slices.Equal(files, []string{config.ModelPath, profile}) {
		t.Fatalf("ModelETagFiles = %v", files)
	}
	// V5: the files a model is read from are only the model files; the profile is not one.
	if files := config.ModelSourceFiles(config.ModelPath); !slices.Equal(files, []string{config.ModelPath}) {
		t.Fatalf("ModelSourceFiles = %v", files)
	}
	other := config.ModelPaths["openai/default"]
	if files := config.ModelETagFiles(other); !slices.Equal(files, []string{other}) {
		t.Fatalf("ModelETagFiles of a built-in model = %v", files)
	}

	writeFileT(t, profile, `{"mode":"standard","provider":"openai","ttl":"30m"}`)
	if stamp.Current() {
		t.Error("stamp is current after the cache profile was edited")
	}
	backdateTree(t, fixture.GlobalDir)
	_, stamp = stampedLoad(t, fixture)
	if err := os.Remove(profile); err != nil {
		t.Fatal(err)
	}
	if stamp.Current() {
		t.Error("stamp is current after the cache profile was deleted")
	}
}

// A missing profile leaves the model out with a suggestion; its file is stamped all the same,
// so making it reloads the session, which then offers the model.
func TestModelCacheProfileMissingLeavesTheModelOutUntilItIsMade(t *testing.T) {
	fixture := layouttest.Write(t, cacheModelSpec("fats", map[string]map[string]any{"fast": {"mode": "standard"}}))
	backdateTree(t, fixture.Root, fixture.GlobalDir)
	missing := filepath.Join(fixture.CacheDir, "fats.json")

	config, stamp := stampedLoad(t, fixture)
	if slices.Contains(config.Models, "openai/cached") {
		t.Fatalf("a model whose cache profile is missing is offered: %v", config.Models)
	}
	warned := false
	for _, warning := range config.Warnings {
		warned = warned || strings.Contains(warning, `cache profile "fats" is not in `+fixture.CacheDir+"; did you mean fast?")
	}
	if !warned {
		t.Fatalf("no warning with the suggestion: %q", config.Warnings)
	}
	// A model left out is not one of the session's models, so its profile is not in
	// ModelCachePaths; the model's check stamped the missing file all the same.
	if len(config.ModelCachePaths) != 0 {
		t.Fatalf("ModelCachePaths = %v", config.ModelCachePaths)
	}
	writeFileT(t, missing, `{"mode":"standard"}`)
	if stamp.Current() {
		t.Fatal("stamp is current after the missing cache profile was made")
	}
	backdateTree(t, fixture.GlobalDir)
	config, _ = stampedLoad(t, fixture)
	if !slices.Contains(config.Models, "openai/cached") {
		t.Fatalf("the model is not offered once its profile exists: %v %q", config.Models, config.Warnings)
	}
}

// A profile that does not fit the model is refused when the session loads and by jad check:
// another provider's profile, or a hand-written cache setting the profile would manage.
func TestModelCacheProfileConflictsAreRefusedAtLoadAndInCheck(t *testing.T) {
	rawControl := map[string]any{"models": []any{map[string]any{"match": "^claude-raw", "extra_body": map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}}}}
	for name, test := range map[string]struct {
		model map[string]any
		want  string
	}{
		"provider": {map[string]any{"provider": "openai", "model": "gpt-cached", "api_key_env": "FIXTURE_KEY", "cache_profile": "anthro"}, "anthropic"},
		"prompt_cache_options": {map[string]any{"provider": "openai", "model": "gpt-cached", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast",
			"request": map[string]any{"prompt_cache_options": map[string]any{"mode": "implicit"}}}, "request.prompt_cache_options is set"},
		"extra_body.cache_control": {map[string]any{"api": "anthropic_messages", "model": "claude-raw-1", "cache_profile": "fast", "anthropic": rawControl}, "extra_body.cache_control is set"},
		"responses request.cache_control": {map[string]any{"provider": "openrouter", "model": "gpt-cached", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast",
			"request": map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}}, "request.cache_control is set"},
		"openrouter provider standard ttl": {map[string]any{"provider": "openrouter", "model": "gpt-cached", "api_key_env": "FIXTURE_KEY", "cache_profile": "slow"}, `only accepts mode "explicit"`},
		"openrouter base_url standard ttl": {map[string]any{"provider": "openai", "model": "gpt-cached", "api_key_env": "FIXTURE_KEY", "base_url": "https://openrouter.ai/api/v1", "cache_profile": "slow"}, `only accepts mode "explicit"`},
	} {
		t.Run(name, func(t *testing.T) {
			spec := cacheModelSpec("fast", map[string]map[string]any{"fast": {"mode": "standard"}, "slow": {"mode": "standard", "ttl": "12h"}, "anthro": {"mode": "standard", "provider": "anthropic"}})
			spec.Models["openai/cached"] = test.model
			fixture := layouttest.Write(t, spec)
			backdateTree(t, fixture.Root, fixture.GlobalDir)
			config, _ := stampedLoad(t, fixture)
			if slices.Contains(config.Models, "openai/cached") {
				t.Fatalf("the model is offered: %v", config.Models)
			}
			if !strings.Contains(strings.Join(config.Warnings, "\n"), test.want) {
				t.Fatalf("warnings lack %q: %q", test.want, config.Warnings)
			}
			_, roots, _ := cacheFixture(t, spec)
			report, err := CheckLayout(roots, nil)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, problem := range report.Problems {
				found = found || (problem.Kind == "model" && strings.Contains(problem.Message, test.want))
			}
			if !found {
				t.Fatalf("jad check does not report %q: %+v", test.want, report.Problems)
			}
		})
	}
}

// An own model inherits its base's cache_profile and cannot change it.
func TestOwnModelInheritsTheBaseCacheProfile(t *testing.T) {
	o := newOwnModelFixture(t, `{"models":["openai/default","profile:openai/fast"],"model_default":"profile:openai/fast"}`)
	profile := filepath.Join(o.f.global, "cache", "fast.json")
	wsPut(t, profile, `{"mode":"standard","provider":"openai"}`)
	wsPut(t, o.base, `{"provider":"openai","model":"gpt-test","api_key_env":"FIXTURE_KEY","cache_profile":"fast"}`)
	config := o.mustLoad(t, "dev/coder")
	if config.ModelCachePaths[o.own] != profile || config.ModelCachePaths[o.base] != profile {
		t.Fatalf("ModelCachePaths = %v", config.ModelCachePaths)
	}
	loaded, err := config.WithModel()
	if err != nil || loaded.Model.CacheProfileName != "fast" || loaded.Model.CacheProfilePath != profile {
		t.Fatalf("own model cache = %+v, %v", loaded.Model, err)
	}
	// V5: the own model's source files stay the own file and its base.
	if files := config.ModelSourceFiles(o.own); !slices.Equal(files, []string{o.own, o.base}) {
		t.Fatalf("ModelSourceFiles = %v", files)
	}
	if files := config.ModelETagFiles(o.own); !slices.Equal(files, []string{o.own, o.base, profile}) {
		t.Fatalf("ModelETagFiles = %v", files)
	}

	for set, at := range map[string]string{
		`{"cache_profile":"disabled"}`:                             "set.cache_profile cannot be changed by a profile's own model",
		`{"request":{"prompt_cache_options":{"mode":"implicit"}}}`: "set.request.prompt_cache_options cannot be changed by a profile's own model",
		`{"anthropic":{"cache":{"system":true}}}`:                  "set.anthropic.cache cannot be changed by a profile's own model: moved to cache profiles",
	} {
		_, warning := ownComposed(t, `{"provider":"openai","model":"gpt-test","api_key_env":"FIXTURE_KEY"}`, `{"based_on":"global:openai/default","set":`+set+`}`)
		if !strings.Contains(warning, at) {
			t.Errorf("%s: warning %q, want %q", set, warning, at)
		}
	}
}

// An effort check reads only the efforts: a model naming a custom profile passes it with no
// layout (a sub-agent's model, CheckModelEffort).
func TestModelEffortCheckIgnoresTheCacheProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	writeFileT(t, path, `{"provider":"openai","model":"gpt-test","efforts":["low","high"],"cache_profile":"fast"}`)
	if err := CheckModelEffort(path, "high"); err != nil {
		t.Fatal(err)
	}
	if err := CheckModelEffort(path, "max"); err == nil || !strings.Contains(err.Error(), "max") {
		t.Fatalf("an effort the model does not offer = %v", err)
	}
	if err := checkModelEffortOnly(path, "high"); err != nil {
		t.Fatal(err)
	}
	// The name's syntax is still checked.
	writeFileT(t, path, `{"provider":"openai","model":"gpt-test","efforts":["low"],"cache_profile":"a/b"}`)
	if err := CheckModelEffort(path, "low"); err == nil || !strings.Contains(err.Error(), "sub-folder") {
		t.Fatalf("a nested cache profile name = %v", err)
	}
}

// The loader trims the name (stringField), so the in-use guard counts a padded name as well.
func TestCacheProfileUsersCountAPaddedName(t *testing.T) {
	models := map[string]map[string]any{"openai/default": {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "cache_profile": " fast "}}
	layout, roots, _ := cacheFixture(t, layouttest.Spec{Models: models, CacheProfiles: map[string]map[string]any{"fast": {"mode": "standard"}}})
	users, err := cacheProfileUsers(layout, roots, "fast")
	if err != nil || !slices.Equal(users, []string{"model openai/default"}) {
		t.Fatalf("users = %v, %v", users, err)
	}
}

// What the OpenRouter and cache_control checks leave alone still loads: a TTL standard profile
// on a direct OpenAI model, a TTL-less one on OpenRouter, and cache_control under a disabled
// profile.
func TestModelCacheProfileOpenRouterChecksLeaveOtherModelsAlone(t *testing.T) {
	spec := cacheModelSpec("fast", map[string]map[string]any{"fast": {"mode": "standard"}, "slow": {"mode": "standard", "ttl": "12h"}})
	spec.Models["openai/direct"] = map[string]any{"provider": "openai", "model": "gpt-direct", "api_key_env": "FIXTURE_KEY", "base_url": "https://api.openai.com/v1", "cache_profile": "slow"}
	spec.Models["openai/router"] = map[string]any{"provider": "openrouter", "model": "gpt-router", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast"}
	spec.Models["openai/off"] = map[string]any{"provider": "openrouter", "model": "gpt-off", "api_key_env": "FIXTURE_KEY", "cache_profile": "disabled",
		"request": map[string]any{"cache_control": map[string]any{"type": "ephemeral"}, "prompt_cache_options": map[string]any{"mode": "explicit"}}}
	spec.ProfileModels = append(spec.ProfileModels, "openai/direct", "openai/router", "openai/off")
	fixture := layouttest.Write(t, spec)
	backdateTree(t, fixture.Root, fixture.GlobalDir)
	config, _ := stampedLoad(t, fixture)
	for _, id := range []string{"openai/direct", "openai/router", "openai/off"} {
		if !slices.Contains(config.Models, id) {
			t.Errorf("%s is not offered: %v / warnings %q", id, config.Models, config.Warnings)
		}
	}
}
