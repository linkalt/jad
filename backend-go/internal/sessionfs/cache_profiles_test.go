package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/sessionfs/layouttest"
)

const (
	standardCacheProfile  = `{"mode":"standard"}`
	anthropicCacheProfile = `{"mode":"standard","provider":"anthropic","ttl":"1h"}`
)

// cacheFixture loads the layout of a fixture and returns it with its roots.
func cacheFixture(t *testing.T, spec layouttest.Spec) (Layout, []Root, layouttest.Fixture) {
	t.Helper()
	fixture := layouttest.Write(t, spec)
	config, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return *config.Roots[0].Layout, config.Roots, fixture
}

func globalCacheLayout(t *testing.T, roots []Root, kind CatalogKind) Layout {
	t.Helper()
	layout, _, err := ScopedCatalogLayout(roots, CatalogScopeGlobal, kind)
	if err != nil {
		t.Fatal(err)
	}
	return layout
}

func mustCatalogErrorKind(t *testing.T, err error) CatalogErrorKind {
	t.Helper()
	var catalogErr *CatalogError
	if !errors.As(err, &catalogErr) {
		t.Fatalf("error %v is not a CatalogError", err)
	}
	return catalogErr.Kind
}

func TestCacheProfileCatalogFilesCRUD(t *testing.T) {
	layout, roots, fixture := cacheFixture(t, layouttest.Spec{})
	layout = globalCacheLayout(t, roots, CatalogCache)
	// A folder that does not exist lists nothing and is no error.
	if listed, err := ListCatalogFiles(layout, CatalogCache); err != nil || len(listed) != 0 {
		t.Fatalf("missing folder: %+v %v", listed, err)
	}
	if _, err := ReadCatalogFile(layout, CatalogCache, "fast"); mustCatalogErrorKind(t, err) != CatalogNotFound {
		t.Fatalf("read of a missing profile: %v", err)
	}
	info, created, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(anthropicCacheProfile), WriteCondition{IfNoneMatch: "*"}, false, nil)
	if err != nil || !created || info.ID != "fast" {
		t.Fatalf("create: %+v %v %v", info, created, err)
	}
	if _, err := os.Stat(filepath.Join(fixture.CacheDir, "fast.json")); err != nil {
		t.Fatalf("the file is not at <cache>/fast.json: %v", err)
	}
	// A second create is refused; a replace needs the version.
	if _, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(standardCacheProfile), WriteCondition{IfNoneMatch: "*"}, false, nil); mustCatalogErrorKind(t, err) != CatalogPreconditionFailed {
		t.Fatalf("create over an existing file: %v", err)
	}
	if _, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(standardCacheProfile), WriteCondition{IfMatch: `"stale"`}, false, nil); mustCatalogErrorKind(t, err) != CatalogPreconditionFailed {
		t.Fatalf("replace with a stale If-Match: %v", err)
	}
	replaced, created, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(standardCacheProfile), WriteCondition{IfMatch: info.ETag}, false, nil)
	if err != nil || created || replaced.ETag == info.ETag {
		t.Fatalf("replace: %+v %v %v", replaced, created, err)
	}
	read, err := ReadCatalogFile(layout, CatalogCache, "fast")
	if err != nil || string(read.Data) != standardCacheProfile || read.ETag != replaced.ETag {
		t.Fatalf("read: %+v %v", read, err)
	}
	listed, err := ListCatalogFiles(layout, CatalogCache)
	if err != nil || len(listed) != 1 || listed[0].ID != "fast" || listed[0].ETag != replaced.ETag {
		t.Fatalf("list: %+v %v", listed, err)
	}
	if err := DeleteCatalogFile(layout, roots, CatalogCache, "fast", ""); mustCatalogErrorKind(t, err) != CatalogPreconditionRequired {
		t.Fatalf("delete without If-Match: %v", err)
	}
	if err := DeleteCatalogFile(layout, roots, CatalogCache, "fast", replaced.ETag); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fixture.CacheDir, "fast.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file is still there: %v", err)
	}
	// The folder is not a category folder, so deleting the last file keeps it.
	if _, err := os.Stat(fixture.CacheDir); err != nil {
		t.Fatalf("the folder was removed with its last file: %v", err)
	}
}

func TestCacheProfileCatalogIDs(t *testing.T) {
	layout, roots, _ := cacheFixture(t, layouttest.Spec{})
	layout = globalCacheLayout(t, roots, CatalogCache)
	for id, want := range map[string]string{
		"standard":     "built in",
		"disabled":     "built in",
		"team/fast":    "flat",
		"fast (1)":     "flat",
		"":             "flat",
		".hidden":      "flat",
		"with space":   "flat",
		"../escape":    "flat",
		"fast\\nested": "flat",
	} {
		_, _, err := WriteCatalogFile(layout, roots, CatalogCache, id, []byte(standardCacheProfile), WriteCondition{IfNoneMatch: "*"}, false, nil)
		if err == nil || mustCatalogErrorKind(t, err) != CatalogBadID || !strings.Contains(err.Error(), want) {
			t.Errorf("id %q: %v, want a bad id error with %q", id, err, want)
		}
		if _, err := ReadCatalogFile(layout, CatalogCache, id); err == nil || mustCatalogErrorKind(t, err) != CatalogBadID {
			t.Errorf("read id %q: %v", id, err)
		}
	}
	// The file's own content must parse: a typo is refused before anything is written.
	if _, _, err := WriteCatalogFile(layout, roots, CatalogCache, "typo", []byte(`{"mode":"standard","tll":"5m"}`), WriteCondition{IfNoneMatch: "*"}, false, nil); err == nil || !strings.Contains(err.Error(), `unknown field "tll"`) {
		t.Fatalf("typo: %v", err)
	}
	if listed, _ := ListCatalogFiles(layout, CatalogCache); len(listed) != 0 {
		t.Fatalf("a refused write left %+v", listed)
	}
}

func TestCacheProfileListSkipsReservedAndMisnamedFiles(t *testing.T) {
	_, roots, fixture := cacheFixture(t, layouttest.Spec{CacheProfiles: map[string]map[string]any{
		"good": {"mode": "standard"}, "standard": {"mode": "standard"}, "disabled": {"mode": "disabled"}, "fast (1)": {"mode": "standard"},
	}})
	layout := globalCacheLayout(t, roots, CatalogCache)
	listed, err := ListCatalogFiles(layout, CatalogCache)
	if err != nil || len(listed) != 1 || listed[0].ID != "good" {
		t.Fatalf("list: %+v %v", listed, err)
	}
	names, skipped := scanCacheProfiles(fixture.CacheDir)
	if len(names) != 1 || len(skipped) != 3 {
		t.Fatalf("scan: names %v skipped %+v", names, skipped)
	}
	reasons := map[string]string{}
	for _, item := range skipped {
		reasons[filepath.Base(item.Path)] = item.Reason
	}
	if reasons["standard.json"] != "name is built in" || reasons["disabled.json"] != "name is built in" || !strings.HasPrefix(reasons["fast (1).json"], "name ") {
		t.Fatalf("reasons %v", reasons)
	}
}

func TestCacheProfileScopeIsGlobalOnly(t *testing.T) {
	_, roots, _ := cacheFixture(t, layouttest.Spec{})
	layout, _, err := ScopedCatalogLayout(roots, CatalogScopeWorkspacePrefix+roots[0].ID, CatalogCache)
	if err != nil {
		t.Fatal(err)
	}
	for name, op := range map[string]func() error{
		"list": func() error { _, err := ListCatalogFiles(layout, CatalogCache); return err },
		"read": func() error { _, err := ReadCatalogFile(layout, CatalogCache, "fast"); return err },
		"write": func() error {
			_, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(standardCacheProfile), WriteCondition{IfNoneMatch: "*"}, false, nil)
			return err
		},
		"delete": func() error { return DeleteCatalogFile(layout, roots, CatalogCache, "fast", `"x"`) },
	} {
		err := op()
		if err == nil || mustCatalogErrorKind(t, err) != CatalogNotFound || !strings.Contains(err.Error(), "global") {
			t.Errorf("workspace scope %s: %v", name, err)
		}
	}
	// A layout without a cache folder (a caller that never set one) is not found either.
	if _, err := ListCatalogFiles(Layout{}, CatalogCache); err == nil || mustCatalogErrorKind(t, err) != CatalogNotFound || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("no folder: %v", err)
	}
}

func TestCacheProfileInUseGuardAndWriteCrossCheck(t *testing.T) {
	models := map[string]map[string]any{
		"openai/default":   {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast"},
		"anthropic/sonnet": {"api": "anthropic_messages", "model": "claude-test", "cache_profile": "fast"},
		"openai/other":     {"provider": "openai", "model": "gpt-other", "api_key_env": "FIXTURE_KEY"},
	}
	_, roots, _ := cacheFixture(t, layouttest.Spec{Models: models, CacheProfiles: map[string]map[string]any{"fast": {"mode": "standard"}}})
	layout := globalCacheLayout(t, roots, CatalogCache)
	current, err := ReadCatalogFile(layout, CatalogCache, "fast")
	if err != nil {
		t.Fatal(err)
	}
	// Every model naming the profile is listed, in the message of the refusal.
	err = DeleteCatalogFile(layout, roots, CatalogCache, "fast", current.ETag)
	if err == nil || mustCatalogErrorKind(t, err) != CatalogInUse {
		t.Fatalf("delete of a named profile: %v", err)
	}
	if want := `cache profile "fast" is named by model anthropic/sonnet, model openai/default`; err.Error() != want {
		t.Fatalf("message %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "MCP") {
		t.Fatalf("the message has the MCP wording: %v", err)
	}
	// An edit that one of them could not load with is refused, naming the model.
	for name, test := range map[string]struct{ content, want string }{
		"openai provider on an anthropic model":   {`{"mode":"standard","provider":"openai"}`, "model anthropic/sonnet would stop loading"},
		"anthropic provider on a responses model": {anthropicCacheProfile, "model openai/default would stop loading"},
		"advanced on an anthropic-only ttl":       {`{"mode":"advanced","provider":"anthropic"}`, "model openai/default would stop loading"},
	} {
		_, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(test.content), WriteCondition{IfMatch: current.ETag}, false, nil)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
	if after, _ := ReadCatalogFile(layout, CatalogCache, "fast"); after.ETag != current.ETag {
		t.Fatal("a refused edit changed the file")
	}
	// A compatible edit is accepted; a profile no model names is deleted.
	if _, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(`{"mode":"standard","description":"x"}`), WriteCondition{IfMatch: current.ETag}, false, nil); err != nil {
		t.Fatalf("a compatible edit: %v", err)
	}
	other, _, err := WriteCatalogFile(layout, roots, CatalogCache, "unused", []byte(anthropicCacheProfile), WriteCondition{IfNoneMatch: "*"}, false, nil)
	if err != nil {
		t.Fatalf("a profile no model names: %v", err)
	}
	if err := DeleteCatalogFile(layout, roots, CatalogCache, "unused", other.ETag); err != nil {
		t.Fatalf("delete of an unused profile: %v", err)
	}
}

func TestCacheProfileCrossCheckRefusesHandWrittenCacheSettings(t *testing.T) {
	for name, test := range map[string]struct {
		model map[string]any
		want  string
	}{
		"prompt_cache_options": {map[string]any{"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast",
			"request": map[string]any{"prompt_cache_options": map[string]any{"mode": "implicit"}}}, "request.prompt_cache_options is set"},
		"request.cache_control": {map[string]any{"provider": "openrouter", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast",
			"request": map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}}, "request.cache_control is set"},
		"extra_body.cache_control": {map[string]any{"api": "anthropic_messages", "model": "claude-raw-1", "cache_profile": "fast",
			"anthropic": map[string]any{"models": []any{map[string]any{"match": "^claude-raw", "extra_body": map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}}}}}, "extra_body.cache_control is set"},
	} {
		t.Run(name, func(t *testing.T) {
			_, roots, _ := cacheFixture(t, layouttest.Spec{Models: map[string]map[string]any{"vendor/model": test.model}})
			layout := globalCacheLayout(t, roots, CatalogCache)
			_, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(standardCacheProfile), WriteCondition{IfNoneMatch: "*"}, false, nil)
			if err == nil || !strings.Contains(err.Error(), "model vendor/model would stop loading") || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("standard over hand-written settings: %v", err)
			}
			// A disabled profile leaves hand-written settings alone.
			if _, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(`{"mode":"disabled"}`), WriteCondition{IfNoneMatch: "*"}, false, nil); err != nil {
				t.Fatalf("disabled over hand-written settings: %v", err)
			}
		})
	}
}

func TestCacheProfileCrossCheckCoversWorkspaceModels(t *testing.T) {
	_, roots, fixture := cacheFixture(t, layouttest.Spec{CacheProfiles: map[string]map[string]any{"fast": {"mode": "standard"}}})
	// A workspace's own model folder (W/.jad/models) names the profile too, and a model of the
	// shared folder with the same id does not hide it.
	own := filepath.Join(fixture.Root, "models", "work", "claude.json")
	if err := os.MkdirAll(filepath.Dir(own), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(own, []byte(`{"api":"anthropic_messages","model":"claude-test","cache_profile":"fast"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	layout := globalCacheLayout(t, roots, CatalogCache)
	current, err := ReadCatalogFile(layout, CatalogCache, "fast")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(`{"mode":"standard","provider":"openai"}`), WriteCondition{IfMatch: current.ETag}, false, nil); err == nil || !strings.Contains(err.Error(), "model work/claude would stop loading") {
		t.Fatalf("an edit that breaks a workspace model: %v", err)
	}
	if err := DeleteCatalogFile(layout, roots, CatalogCache, "fast", current.ETag); err == nil || mustCatalogErrorKind(t, err) != CatalogInUse || !strings.Contains(err.Error(), "model work/claude") {
		t.Fatalf("delete while a workspace model names it: %v", err)
	}
}

func TestCatalogsCacheFolderResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	absolute := t.TempDir()
	for name, test := range map[string]struct {
		catalog string
		want    func(fixture layouttest.Fixture) string
	}{
		"default":  {"", func(f layouttest.Fixture) string { return filepath.Join(f.GlobalDir, "cache") }},
		"relative": {"profiles-cache", func(f layouttest.Fixture) string { return filepath.Join(f.GlobalDir, "profiles-cache") }},
		"absolute": {absolute, func(layouttest.Fixture) string { return absolute }},
		"home":     {"~/cache-profiles", func(layouttest.Fixture) string { return filepath.Join(home, "cache-profiles") }},
	} {
		t.Run(name, func(t *testing.T) {
			layout, _, fixture := cacheFixture(t, layouttest.Spec{CacheCatalog: test.catalog})
			if layout.Cache != test.want(fixture) {
				t.Fatalf("Cache = %q, want %q", layout.Cache, test.want(fixture))
			}
		})
	}
	// The workspace layout inherits the folder, and the plain read-only list names it.
	layout, roots, _ := cacheFixture(t, layouttest.Spec{})
	if layout.Cache == "" || roots[0].Layout.Cache != layout.Cache {
		t.Fatalf("workspace layout cache %q", roots[0].Layout.Cache)
	}
	compose := &layoutCompose{layout: layout}
	if !containsString(compose.sessionConfigPaths(&SessionConfig{}), layout.Cache) {
		t.Fatalf("%v lacks the cache folder", compose.sessionConfigPaths(&SessionConfig{}))
	}
}

func TestResolveCacheProfile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("fast.json", anthropicCacheProfile)
	write("broken.json", `{"mode":"nope"}`)
	write("fast (1).json", standardCacheProfile)
	// The built-ins read nothing, folder or not.
	for name, want := range map[string]string{"": "disabled", "standard": "standard", "disabled": "disabled"} {
		profile, path, err := resolveCacheProfile(name, cacheEnv{}, "m.json")
		if err != nil || path != "" || profile.Name != want {
			t.Errorf("built-in %q: %+v %q %v", name, profile, path, err)
		}
	}
	profile, path, err := resolveCacheProfile("fast", cacheEnv{Dir: dir}, "m.json")
	if err != nil || path != filepath.Join(dir, "fast.json") || profile.Provider != "anthropic" || profile.TTL != "1h" || profile.Name != "fast" {
		t.Fatalf("custom: %+v %q %v", profile, path, err)
	}
	for name, test := range map[string]struct {
		env  cacheEnv
		name string
		want string
		path string
	}{
		"no folder":    {cacheEnv{}, "fast", `m.json: cache profile "fast": no cache profile folder (catalogs.cache)`, ""},
		"missing":      {cacheEnv{Dir: dir}, "fats", `cache profile "fats" is not in ` + dir + "; did you mean fast?", filepath.Join(dir, "fats.json")},
		"far name":     {cacheEnv{Dir: dir}, "zzzzzzzz", "(profiles: broken, fast)", filepath.Join(dir, "zzzzzzzz.json")},
		"left out":     {cacheEnv{Dir: dir}, "other-name", "files left out for their names (rename them): fast (1).json", filepath.Join(dir, "other-name.json")},
		"empty folder": {cacheEnv{Dir: t.TempDir()}, "fast", "(the folder holds no profile)", ""},
		"sub-folder":   {cacheEnv{Dir: dir}, "a/b", "a sub-folder is not allowed", ""},
		"backslash":    {cacheEnv{Dir: dir}, `a\b`, "a sub-folder is not allowed", ""},
		"bad name":     {cacheEnv{Dir: dir}, "bad name", "cache profile name", ""},
		"invalid file": {cacheEnv{Dir: dir}, "broken", `mode "nope" is not valid`, filepath.Join(dir, "broken.json")},
	} {
		_, path, err := resolveCacheProfile(test.name, test.env, "m.json")
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", name, err, test.want)
		}
		if test.path != "" && path != test.path {
			t.Errorf("%s: path %q, want %q (returned even on error)", name, path, test.path)
		}
	}
	// Skip checks the syntax of the name and reads nothing.
	if profile, path, err := resolveCacheProfile("not-there", cacheEnv{Skip: true}, "m.json"); err != nil || path != "" || profile != (promptcache.Profile{}) {
		t.Fatalf("skip: %+v %q %v", profile, path, err)
	}
	if _, _, err := resolveCacheProfile("a/b", cacheEnv{Skip: true}, "m.json"); err == nil {
		t.Fatal("skip accepted a bad name")
	}
}

func TestCheckCacheForModel(t *testing.T) {
	fast := promptcache.Profile{Name: "fast", Mode: promptcache.ModeStandard}
	disabled := promptcache.Profile{Name: "off", Mode: promptcache.ModeDisabled}
	anthropic := promptcache.Profile{Name: "a", Mode: promptcache.ModeStandard, Provider: "anthropic"}
	raw := json.RawMessage(`{"models":[{"match":"^claude-raw","extra_body":{"cache_control":{"type":"ephemeral"}}}]}`)
	options := json.RawMessage(`{"prompt_cache_options":{"mode":"implicit"}}`)
	for name, test := range map[string]struct {
		profile  promptcache.Profile
		api      string
		request  json.RawMessage
		settings json.RawMessage
		model    string
		want     string
	}{
		"fine":                    {fast, "responses", json.RawMessage(`{}`), nil, "gpt", ""},
		"nil request":             {fast, "responses", nil, nil, "gpt", ""},
		"null options":            {fast, "responses", json.RawMessage(`{"prompt_cache_options":null}`), nil, "gpt", ""},
		"options managed":         {fast, "responses", options, nil, "gpt", "request.prompt_cache_options is set"},
		"options when disabled":   {disabled, "responses", options, nil, "gpt", ""},
		"raw cache_control":       {fast, "anthropic_messages", json.RawMessage(`{}`), raw, "claude-raw-1", "extra_body.cache_control is set"},
		"other model of the same": {fast, "anthropic_messages", json.RawMessage(`{}`), raw, "claude-plain", ""},
		"raw when disabled":       {disabled, "anthropic_messages", json.RawMessage(`{}`), raw, "claude-raw-1", ""},
		"provider mismatch":       {anthropic, "responses", json.RawMessage(`{}`), nil, "gpt", "does not serve api responses"},
		"responses cache_control": {fast, "responses", json.RawMessage(`{"cache_control":{"type":"ephemeral"}}`), nil, "gpt", "request.cache_control is set"},
		"null cache_control":      {fast, "responses", json.RawMessage(`{"cache_control":null}`), nil, "gpt", ""},
		"cache_control disabled":  {disabled, "responses", json.RawMessage(`{"cache_control":{"type":"ephemeral"}}`), nil, "gpt", ""},
		"anthropic request cache_control is not checked": {fast, "anthropic_messages", json.RawMessage(`{"cache_control":{"type":"ephemeral"}}`), nil, "claude", ""},
	} {
		err := checkCacheForModel(test.profile, test.api, test.request, test.settings, "", "", test.model)
		if (test.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
}

func TestCheckLayoutReportsCacheProfileFiles(t *testing.T) {
	models := map[string]map[string]any{
		"openai/default": {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast"},
	}
	_, roots, fixture := cacheFixture(t, layouttest.Spec{Models: models, CacheProfiles: map[string]map[string]any{
		"good":     {"mode": "standard"},
		"fast":     {"mode": "standard", "provider": "anthropic"},
		"typo":     {"mode": "standard", "tll": "5m"},
		"standard": {"mode": "standard"},
		"fast (1)": {"mode": "standard"},
	}})
	report, err := CheckLayout(roots, nil)
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, problem := range report.Problems {
		if problem.Kind == "cache" {
			messages = append(messages, problem.ID+" | "+problem.Message)
		}
	}
	joined := strings.Join(messages, "\n")
	for _, want := range []string{
		filepath.Join(fixture.CacheDir, "standard.json") + " left out: name is built in",
		filepath.Join(fixture.CacheDir, "fast (1).json") + " left out: name ",
		`unknown field "tll"`,
		"model openai/default would stop loading",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the report lacks %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "good") {
		t.Errorf("a valid profile is reported:\n%s", joined)
	}
	if len(messages) != 4 {
		t.Errorf("%d cache problems, want 4:\n%s", len(messages), joined)
	}
	// A missing folder is fine.
	_, roots, _ = cacheFixture(t, layouttest.Spec{})
	report, err = CheckLayout(roots, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range report.Problems {
		if problem.Kind == "cache" {
			t.Errorf("a missing cache folder is reported: %+v", problem)
		}
	}
}

func TestCheckCacheForModelOpenRouterTarget(t *testing.T) {
	ttl := promptcache.Profile{Name: "slow", Mode: promptcache.ModeStandard, TTL: "12h"}
	plain := promptcache.Profile{Name: "fast", Mode: promptcache.ModeStandard}
	for name, test := range map[string]struct {
		profile           promptcache.Profile
		provider, baseURL string
		want              string
	}{
		"provider label":       {ttl, "openrouter", "", `only accepts mode "explicit"`},
		"base_url host":        {ttl, "openai", "https://openrouter.ai/api/v1", `only accepts mode "explicit"`},
		"direct openai":        {ttl, "openai", "https://api.openai.com/v1", ""},
		"openrouter no ttl":    {plain, "openrouter", "", ""},
		"lookalike host":       {ttl, "openai", "https://proxy.example/openrouter.ai", ""},
		"anthropic ignores it": {ttl, "openrouter", "", "does not serve"},
	} {
		api := "responses"
		profile := test.profile
		if name == "anthropic ignores it" {
			api, profile = "anthropic_messages", promptcache.Profile{Name: "a", Mode: promptcache.ModeStandard, Provider: "openai"}
		}
		err := checkCacheForModel(profile, api, json.RawMessage(`{}`), nil, test.provider, test.baseURL, "m")
		if (test.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
}

// The write-time cross-check reads each model's provider label (default openai) and base_url.
func TestCacheProfileCrossCheckRefusesTTLOnOpenRouterModels(t *testing.T) {
	for name, model := range map[string]map[string]any{
		"provider label": {"provider": "openrouter", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "cache_profile": "fast"},
		"base_url":       {"model": "gpt-test", "api_key_env": "FIXTURE_KEY", "base_url": "https://openrouter.ai/api/v1", "cache_profile": "fast"},
	} {
		t.Run(name, func(t *testing.T) {
			_, roots, _ := cacheFixture(t, layouttest.Spec{Models: map[string]map[string]any{"vendor/model": model}})
			layout := globalCacheLayout(t, roots, CatalogCache)
			_, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(`{"mode":"standard","ttl":"12h"}`), WriteCondition{IfNoneMatch: "*"}, false, nil)
			if err == nil || !strings.Contains(err.Error(), "model vendor/model would stop loading") || !strings.Contains(err.Error(), `only accepts mode "explicit"`) {
				t.Fatalf("ttl profile over an OpenRouter model: %v", err)
			}
			if _, _, err := WriteCatalogFile(layout, roots, CatalogCache, "fast", []byte(`{"mode":"standard"}`), WriteCondition{IfNoneMatch: "*"}, false, nil); err != nil {
				t.Fatalf("ttl-less profile over an OpenRouter model: %v", err)
			}
		})
	}
}
