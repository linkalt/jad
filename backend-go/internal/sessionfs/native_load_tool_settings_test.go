package sessionfs

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// loadLazyTools loads the profile "lean" with the given tools block and a toolset whose
// native.load_tool is loadTool (nil leaves load_tool out).
func loadLazyTools(t *testing.T, profileTools map[string]any, loadTool any) (SessionConfig, error) {
	t.Helper()
	profile := map[string]any{}
	if profileTools != nil {
		profile["tools"] = profileTools
	}
	var native map[string]any
	if loadTool != nil {
		native = map[string]any{"load_tool": loadTool}
	}
	return loadProfileToolsWithNative(t, "lean", profile, native)
}

var allowReadImage = map[string]any{"allow": []any{"read_image", "exec"}}

// tools.native.load_tool owns the two lazy bounds; {} enables the tool with no lazy tools and the
// default bounds.
func TestNativeLoadToolOwnsTheLazyKeys(t *testing.T) {
	config, err := loadLazyTools(t, allowReadImage, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	want := &NativeLoadToolSettings{SummaryBytes: defaultLazySummaryBytes, LoadMax: defaultLazyLoadMax}
	if !reflect.DeepEqual(config.NativeLoadTool, want) {
		t.Fatalf("NativeLoadTool = %+v, want the defaults %+v", config.NativeLoadTool, want)
	}
	if defaultLazySummaryBytes != 256 || defaultLazyLoadMax != 16 {
		t.Errorf("defaults %d and %d, want 256 and 16", defaultLazySummaryBytes, defaultLazyLoadMax)
	}
	if got := config.LazyTools(); got != nil {
		t.Errorf("LazyTools() = %v with no list, want nil", got)
	}
	if _, hasLazy := reflect.TypeFor[ProfileToolSettings]().FieldByName("Lazy"); hasLazy {
		t.Fatal("ProfileToolSettings must not carry a Lazy field")
	}

	config, err = loadLazyTools(t, map[string]any{"allow": []any{"read_image", "exec", "mcp:docs:search"}},
		map[string]any{"lazy_summary_bytes": 64, "lazy_load_max": 3})
	if err != nil {
		t.Fatal(err)
	}
	want = &NativeLoadToolSettings{SummaryBytes: 64, LoadMax: 3}
	if !reflect.DeepEqual(config.NativeLoadTool, want) {
		t.Fatalf("NativeLoadTool = %+v, want %+v", config.NativeLoadTool, want)
	}
	// ProfileTools carries only allow/deny; with no load_tool toolset there is no lazy tool.
	wantProfile := ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"read_image", "exec", "mcp:docs:search"}}
	if !reflect.DeepEqual(config.ProfileTools, wantProfile) {
		t.Fatalf("ProfileTools = %+v, want %+v", config.ProfileTools, wantProfile)
	}
	if got := config.LazyTools(); got != nil {
		t.Fatalf("LazyTools() = %v with only the bounds, want nil", got)
	}
}

// A profile with no tools block can have lazy tools: they belong to load_tool, whose toolsets bring
// them in, so the block is not needed to carry them. LazyTools() returns the derived entries
// whatever the block says, a deny-only block included, while ProfileTools holds only allow/deny.
func TestLazyToolsFillTheViewWithoutAToolsBlock(t *testing.T) {
	load := func(profile map[string]any) (SessionConfig, error) {
		t.Helper()
		profile["toolset"] = []any{"coding/default"}
		fixture := layouttest.Write(t, layouttest.Spec{
			Native:   map[string]any{"load_tool": map[string]any{"toolset": []any{"extra/payload"}}},
			Profiles: map[string]map[string]any{"dev/lean": profile},
		})
		writeToolsetFile(t, fixture, "extra/payload", `{"extension":{"decide_systemone":{}}}`)
		cfg, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
		if err != nil {
			t.Fatal(err)
		}
		location, err := Resolve(cfg.Roots, fixture.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		return LoadSessionSettings(location, "dev/lean", "")
	}
	config, err := load(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.ProfileTools, ProfileToolSettings{}) {
		t.Fatalf("ProfileTools = %+v, want zero value (not restricted)", config.ProfileTools)
	}
	if !reflect.DeepEqual(config.LazyTools(), []string{"decide_systemone"}) {
		t.Fatalf("LazyTools() = %v, want [decide_systemone]", config.LazyTools())
	}
	config, err = load(map[string]any{"tools": map[string]any{"deny": []any{"exec"}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := (ProfileToolSettings{Restricted: true, Deny: []string{"exec"}}); !reflect.DeepEqual(config.ProfileTools, want) {
		t.Fatalf("ProfileTools = %+v, want %+v", config.ProfileTools, want)
	}
	if !reflect.DeepEqual(config.LazyTools(), []string{"decide_systemone"}) {
		t.Fatalf("LazyTools() = %v, want [decide_systemone]", config.LazyTools())
	}
	// Without load_tool there is no lazy tool, so LazyTools() is nil.
	if config, err = loadLazyTools(t, allowReadImage, nil); err != nil || config.NativeLoadTool != nil || config.LazyTools() != nil {
		t.Fatalf("no load_tool: %+v, lazy=%v, %v", config.ProfileTools, config.LazyTools(), err)
	}
}

// The coupling check is gone: a profile that has lazy tools always has load_tool, because they are
// load_tool's. A profile with no lazy tool and no load_tool loads as before.
func TestNativeLoadToolIsEnabledOnlyByItsKey(t *testing.T) {
	config, err := loadLazyTools(t, map[string]any{"allow": []any{"read_image", "load_tool"}}, nil)
	if err != nil || config.NativeLoadTool != nil {
		t.Fatalf("NativeLoadTool = %+v (%v) without tools.native.load_tool, want nil", config.NativeLoadTool, err)
	}
	config, err = loadLazyTools(t, map[string]any{"allow": []any{"read_image", "load_tool"}}, map[string]any{"lazy_load_max": 3})
	if err != nil || config.NativeLoadTool == nil {
		t.Fatalf("one bound alone did not enable load_tool: %+v, %v", config.NativeLoadTool, err)
	}
}

// The bounds are the ones the profile keys had: 1 to 4096 for lazy_summary_bytes and 1 to 100 for
// lazy_load_max, a wrong type or a fraction refused, null the default; each error names the key.
func TestNativeLoadToolBounds(t *testing.T) {
	for key, tc := range map[string]struct {
		min, max, fallback int64
		get                func(*NativeLoadToolSettings) int64
	}{
		"lazy_summary_bytes": {1, 4096, 256, func(s *NativeLoadToolSettings) int64 { return s.SummaryBytes }},
		"lazy_load_max":      {1, 100, 16, func(s *NativeLoadToolSettings) int64 { return s.LoadMax }},
	} {
		want := "tools.native.load_tool." + key + " must be a safe integer between " + itoa(tc.min) + " and " + itoa(tc.max)
		for _, value := range []any{0, tc.max + 1, itoa(tc.fallback), 1.5, true, []any{}, map[string]any{}} {
			if _, err := loadLazyTools(t, allowReadImage, map[string]any{key: value}); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %v: err = %v, want %q", key, value, err, want)
			}
		}
		for _, value := range []int64{tc.min, tc.max} {
			config, err := loadLazyTools(t, allowReadImage, map[string]any{key: value})
			if err != nil || tc.get(config.NativeLoadTool) != value {
				t.Errorf("%s %d: %+v, %v, want it accepted", key, value, config.NativeLoadTool, err)
			}
		}
		config, err := loadLazyTools(t, allowReadImage, map[string]any{key: nil})
		if err != nil || tc.get(config.NativeLoadTool) != tc.fallback {
			t.Errorf("%s null: %+v, %v, want the default %d", key, config.NativeLoadTool, err, tc.fallback)
		}
	}
}

func itoa(value int64) string {
	text, _ := json.Marshal(value)
	return string(text)
}

// tools.native.load_tool.lazy was removed (T-097): the winning toolset that still sets it fails the
// profile by the key's presence, whatever the value (null and an empty list included) and next to a
// valid toolset or bound, with a message that names the toolset and the key and says that lazy tools
// come from payload toolsets named by tools.native.load_tool.toolset. The refusal comes from the
// selected files (addToolsets), so it names the toolset file the key is in.
func TestNativeLoadToolRefusesTheRetiredLazyKey(t *testing.T) {
	for name, loadTool := range map[string]map[string]any{
		"populated":        {"lazy": []any{"web_search", "mcp:docs:*"}},
		"null":             {"lazy": nil},
		"empty":            {"lazy": []any{}},
		"not a list":       {"lazy": "web_search"},
		"next to toolset":  {"toolset": []any{}, "lazy": []any{"web_search"}},
		"next to a bound":  {"lazy_load_max": 3, "lazy": []any{}},
		"next to bad keys": {"lazy": []any{}, "lazy_load_max": 0, "nope": 1},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadLazyTools(t, allowReadImage, loadTool)
			if err == nil || !strings.Contains(err.Error(), "toolset coding/default: tools.native.load_tool.lazy was removed") {
				t.Fatalf("err = %v, want the retired key refused by name with its toolset", err)
			}
			for _, want := range []string{"payload toolset", "list the ID of that toolset (not the tool names) in tools.native.load_tool.toolset", "the shared toolset that carries load_tool"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to say %q", err, want)
				}
			}
		})
	}
}

// The settings normalizer refuses the retired key on its own too, for a load_tool object that
// reaches it without a toolset (a toolset file checked alone), before any other key's rule.
func TestNormalizeNativeLoadToolRefusesTheRetiredLazyKey(t *testing.T) {
	for _, loadTool := range []string{`{"lazy":["web_search"]}`, `{"lazy":null}`, `{"lazy":[],"toolset":["extra/payload"]}`, `{"nope":1,"lazy":[]}`} {
		setting := map[string]json.RawMessage{"tools": json.RawMessage(`{"native":{"load_tool":` + loadTool + `}}`)}
		settings, err := normalizeNativeLoadToolSettings(setting, "s.json")
		if err == nil || settings != nil || !strings.HasPrefix(err.Error(), "s.json: tools.native.load_tool.lazy was removed; lazy tools now come only from payload toolsets") {
			t.Errorf("%s: %+v, %v, want the retired key refused", loadTool, settings, err)
		}
	}
	setting := map[string]json.RawMessage{"tools": json.RawMessage(`{"native":{"load_tool":{"toolset":["extra/payload"],"lazy_load_max":3}}}`)}
	if settings, err := normalizeNativeLoadToolSettings(setting, "s.json"); err != nil || settings == nil || !slices.Equal(settings.Toolset, []string{"extra/payload"}) || settings.LoadMax != 3 {
		t.Errorf("valid load_tool: %+v, %v", settings, err)
	}
}

// An unknown key under load_tool is refused by name with the supported keys, a near miss with a
// suggestion; the value must be an object.
func TestNativeLoadToolRefusesUnknownKeysAndNonObjects(t *testing.T) {
	_, err := loadLazyTools(t, allowReadImage, map[string]any{"max": 1})
	if err == nil || !strings.Contains(err.Error(), "tools.native.load_tool.max is not supported") || !strings.Contains(err.Error(), "supported keys are lazy_load_max, lazy_summary_bytes, toolset") {
		t.Fatalf("err = %v, want the unknown key refused with the three supported keys", err)
	}
	if _, err = loadLazyTools(t, allowReadImage, map[string]any{"lazy_load_mx": 1}); err == nil || !strings.Contains(err.Error(), "did you mean lazy_load_max?") {
		t.Fatalf("err = %v, want the suggestion", err)
	}
	for _, value := range []any{[]any{}, "x", 3, true} {
		if _, err := loadLazyTools(t, allowReadImage, value); err == nil || !strings.Contains(err.Error(), "tools.native.load_tool must be an object") {
			t.Errorf("load_tool %v: err = %v, want it must be an object", value, err)
		}
	}
}

// The three keys left a profile's tools block: each is refused by name, whatever its value (null
// included), and the message says where it went: the two bounds to load_tool, lazy nowhere, since
// load_tool lost it too and lazy tools come from payload toolsets. Several keys give one error,
// naming the first in sorted order.
func TestProfileToolsRefusesTheMovedLazyKeys(t *testing.T) {
	for _, key := range []string{"lazy", "lazy_summary_bytes", "lazy_load_max"} {
		for _, value := range []any{[]any{"web_search"}, 64, nil} {
			_, err := loadLazyTools(t, map[string]any{"allow": []any{"read_image"}, key: value}, map[string]any{})
			want := "tools." + key + " is not a key of a tools block any more"
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), movedLazyKeyPlace(key)) {
				t.Errorf("%s=%v: err = %v, want %q and where it moved", key, value, err, want)
			}
		}
	}
	// Refused before the block's other rules: a lazy-only block names the key, not "needs allow or deny".
	if _, err := loadLazyTools(t, map[string]any{"lazy": []any{"web_search"}}, map[string]any{}); err == nil || !strings.Contains(err.Error(), "tools.lazy is not a key of a tools block") {
		t.Errorf("lazy-only block: err = %v", err)
	}
	for range 20 {
		_, err := loadLazyTools(t, map[string]any{"allow": []any{}, "lazy_summary_bytes": 1, "lazy_load_max": 2, "lazy": []any{}}, nil)
		if err == nil || !strings.Contains(err.Error(), "tools.lazy is not a key") {
			t.Fatalf("several keys: err = %v, want the first in sorted order, lazy", err)
		}
	}
	// The generic list of supported keys no longer carries them.
	_, err := loadLazyTools(t, map[string]any{"allow": []any{}, "block": []any{}}, nil)
	if err == nil || !strings.Contains(err.Error(), "supported keys are allow, deny") {
		t.Errorf("unknown key: err = %v, want the supported keys allow, deny", err)
	}
}

// An agent's tools object is written like a profile's tools block, so it refuses the moved keys by
// name too (it used to parse and drop them).
func TestAgentToolsObjectRefusesTheMovedLazyKeys(t *testing.T) {
	for _, key := range []string{"lazy", "lazy_summary_bytes", "lazy_load_max"} {
		_, err := loadToolsetSession(t, toolsetSpec(map[string]any{"tools": map[string]any{"deny": []any{"exec"}, key: []any{}}}), nil)
		if err == nil || !strings.Contains(err.Error(), "tools."+key+" is not a key of a tools block any more") || !strings.Contains(err.Error(), "finder") {
			t.Errorf("%s in an agent's tools object: err = %v, want it refused by name", key, err)
		}
	}
	if _, err := loadToolsetSession(t, toolsetSpec(map[string]any{"tools": map[string]any{"deny": []any{"exec"}}}), nil); err != nil {
		t.Errorf("an agent tools object with deny only: %v", err)
	}
}

// The refusal of an agent's tools object says where the key went, as a profile's does: the migration
// message is the whole help the author gets.
func TestAgentToolsObjectRefusalNamesTheNewLocation(t *testing.T) {
	for _, key := range []string{"lazy", "lazy_summary_bytes", "lazy_load_max"} {
		_, err := loadToolsetSession(t, toolsetSpec(map[string]any{"tools": map[string]any{"deny": []any{"exec"}, key: []any{}}}), nil)
		if err == nil || !strings.Contains(err.Error(), movedLazyKeyPlace(key)) {
			t.Errorf("%s in an agent's tools object: err = %v, want the new location named", key, err)
		}
	}
}

// movedLazyKeyPlace is the part of a moved tools-block key's refusal that says where it went: a
// bound to load_tool in a toolset, lazy to the payload toolsets of load_tool.toolset, never to the
// removed tools.native.load_tool.lazy.
func movedLazyKeyPlace(key string) string {
	if key == "lazy" {
		return "and tools.native.load_tool.lazy was removed; lazy tools now come only from payload toolsets: remove the key, declare the tools in a toolset file that has only extension tools and MCP servers, and list the ID of that toolset (not the tool names) in tools.native.load_tool.toolset"
	}
	return "set tools.native.load_tool." + key + " in a toolset file the profile names"
}

// The schemas say what the loader does: the profile's tools block has allow and deny only, and the
// setting schema's load_tool has the loader's keys with its bounds and refuses the retired lazy.
func TestLoadToolSchemaMatchesTheLoader(t *testing.T) {
	var profile struct {
		Properties struct {
			Tools struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"tools"`
		} `json:"properties"`
	}
	readJSONFile(t, filepath.Join("..", "..", "..", "sample", "schemes", "profiles", "profile.schema.json"), &profile)
	for _, key := range []string{"lazy", "lazy_summary_bytes", "lazy_load_max"} {
		if _, found := profile.Properties.Tools.Properties[key]; found {
			t.Errorf("profile.schema.json tools has %s, which the loader refuses by name", key)
		}
	}
	var setting struct {
		Properties struct {
			Tools struct {
				Properties struct {
					Native struct {
						Properties struct {
							LoadTool struct {
								Properties           map[string]json.RawMessage `json:"properties"`
								AdditionalProperties bool                       `json:"additionalProperties"`
							} `json:"load_tool"`
						} `json:"properties"`
					} `json:"native"`
				} `json:"properties"`
			} `json:"tools"`
		} `json:"properties"`
	}
	readJSONFile(t, filepath.Join("..", "..", "..", "sample", "schemes", "settings", "setting.schema.json"), &setting)
	node := setting.Properties.Tools.Properties.Native.Properties.LoadTool
	if got := slices.Sorted(maps.Keys(node.Properties)); !slices.Equal(got, slices.Sorted(slices.Values(nativeLoadToolKeys))) || node.AdditionalProperties {
		t.Fatalf("setting.schema.json load_tool keys %v (additionalProperties %v), loader accepts %v and refuses others", got, node.AdditionalProperties, nativeLoadToolKeys)
	}
	for key, want := range map[string][3]int64{
		"lazy_summary_bytes": {minLazySummaryBytes, maxLazySummaryBytes, defaultLazySummaryBytes},
		"lazy_load_max":      {minLazyLoadMax, maxLazyLoadMax, defaultLazyLoadMax},
	} {
		var bounds struct {
			Type    string `json:"type"`
			Minimum int64  `json:"minimum"`
			Maximum int64  `json:"maximum"`
			Default int64  `json:"default"`
		}
		if err := json.Unmarshal(node.Properties[key], &bounds); err != nil {
			t.Fatal(err)
		}
		if bounds.Type != "integer" || [3]int64{bounds.Minimum, bounds.Maximum, bounds.Default} != want {
			t.Errorf("%s: schema %+v, loader min/max/default %v", key, bounds, want)
		}
	}
	for _, key := range nativeLoadToolRetiredKeys {
		if _, found := node.Properties[key]; found {
			t.Errorf("setting.schema.json load_tool has %s, which the loader refuses by name", key)
		}
	}
	var toolset struct {
		Type        string `json:"type"`
		UniqueItems bool   `json:"uniqueItems"`
		Items       struct {
			Type string `json:"type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(node.Properties["toolset"], &toolset); err != nil {
		t.Fatal(err)
	}
	if toolset.Type != "array" || !toolset.UniqueItems || toolset.Items.Type != "string" {
		t.Errorf("toolset schema %+v, want unique array of strings", toolset)
	}
	settingCompiled := compileSchema(t, "settings/setting.schema.json")
	if !schemaAccepts(t, settingCompiled, `{"tools":{"native":{"load_tool":{"toolset":["extra/search","global:extra/docs"]}}}}`) {
		t.Error("setting.schema.json rejected non-empty load_tool.toolset")
	}
	toolsetCompiled := compileSchema(t, "tools/toolset.schema.json")
	for _, loadTool := range []string{`{"lazy":["web_search"]}`, `{"lazy":[]}`, `{"lazy":null}`, `{"toolset":["extra/search"],"lazy":[]}`} {
		if schemaAccepts(t, settingCompiled, `{"tools":{"native":{"load_tool":`+loadTool+`}}}`) {
			t.Errorf("setting.schema.json accepts the retired key in %s", loadTool)
		}
		if schemaAccepts(t, toolsetCompiled, `{"schema_version":1,"native":{"load_tool":`+loadTool+`}}`) {
			t.Errorf("toolset.schema.json accepts the retired key in %s", loadTool)
		}
	}
}

// Two toolsets that both name load_tool: the first one in the profile's list wins as a whole object
// (no key-by-key merge across toolsets), and the second is reported with a warning.
func TestFirstToolsetsLoadToolWinsAsAWholeObject(t *testing.T) {
	spec := layouttest.Spec{
		Native:   map[string]any{"load_tool": map[string]any{"lazy_summary_bytes": 100}},
		Profiles: map[string]map[string]any{"dev/lean": {"toolset": []any{"coding/default", "extra/second"}}, "dev/other": {"toolset": []any{"extra/second", "coding/default"}}},
	}
	extra := map[string]string{"extra/second": `{"native":{"load_tool":{"lazy_load_max":5}}}`}
	fixture := layouttest.Write(t, spec)
	for id, text := range extra {
		writeToolsetFile(t, fixture, id, text)
	}
	cfg, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := Resolve(cfg.Roots, fixture.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	first, err := LoadSessionSettings(location, "dev/lean", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := (&NativeLoadToolSettings{SummaryBytes: 100, LoadMax: defaultLazyLoadMax}); !reflect.DeepEqual(first.NativeLoadTool, want) {
		t.Errorf("first toolset coding/default: %+v, want %+v (the second's lazy_load_max 5 is not merged in)", first.NativeLoadTool, want)
	}
	if !slices.ContainsFunc(first.Warnings, func(w string) bool {
		return strings.Contains(w, "native tool load_tool is in toolsets coding/default and extra/second; using the one from coding/default")
	}) {
		t.Errorf("warnings %q, want the second load_tool reported", first.Warnings)
	}
	second, err := LoadSessionSettings(location, "dev/other", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := (&NativeLoadToolSettings{SummaryBytes: defaultLazySummaryBytes, LoadMax: 5}); !reflect.DeepEqual(second.NativeLoadTool, want) {
		t.Errorf("first toolset extra/second: %+v, want %+v (the first's lazy_summary_bytes 100 is not merged in)", second.NativeLoadTool, want)
	}
}

// The retired lazy key fails the profile that selects it even in a load_tool that loses to an
// earlier toolset's (first wins drops a loser unchecked). The refusal stays with the profiles
// whose composition has it: the default profile without it loads, a profile naming the stale
// loser is left out and fails when named, and a stale file no profile selects is never read.
func TestRetiredLazyKeyInALosingLoadToolFailsOnlyItsProfile(t *testing.T) {
	spec := layouttest.Spec{
		Native: map[string]any{"load_tool": map[string]any{"lazy_summary_bytes": 100}},
		Profiles: map[string]map[string]any{
			"dev/aaa": {"toolset": []any{"coding/default"}},
			"dev/bbb": {"toolset": []any{"coding/default", "extra/stale"}},
		},
	}
	fixture := layouttest.Write(t, spec)
	writeToolsetFile(t, fixture, "extra/stale", `{"native":{"load_tool":{"lazy":["mcp:docs:*"],"lazy_load_max":5}}}`)
	writeToolsetFile(t, fixture, "extra/unused", `{"native":{"load_tool":{"lazy":null}}}`)
	cfg, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := Resolve(cfg.Roots, fixture.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	config, err := LoadSessionSettings(location, "", "")
	if err != nil {
		t.Fatalf("a stale loser in another profile failed the session: %v", err)
	}
	if config.Profile != "dev/aaa" || !reflect.DeepEqual(config.Profiles, []string{"dev/aaa"}) {
		t.Errorf("Profile %q Profiles %v, want dev/aaa alone (dev/bbb left out)", config.Profile, config.Profiles)
	}
	if want := (&NativeLoadToolSettings{SummaryBytes: 100, LoadMax: defaultLazyLoadMax}); !reflect.DeepEqual(config.NativeLoadTool, want) {
		t.Errorf("dev/aaa load_tool = %+v, want %+v", config.NativeLoadTool, want)
	}
	_, err = LoadSessionSettings(location, "dev/bbb", "")
	if err == nil || !strings.Contains(err.Error(), "toolset extra/stale: tools.native.load_tool.lazy was removed") || !strings.Contains(err.Error(), "tools.native.load_tool.toolset of the shared toolset that carries load_tool") {
		t.Fatalf("dev/bbb with a stale losing load_tool: %v, want the retired key refused naming extra/stale", err)
	}
	// The same winner and a valid loser: first wins with the warning, as before.
	writeToolsetFile(t, fixture, "extra/stale", `{"native":{"load_tool":{"lazy_load_max":5}}}`)
	config, err = LoadSessionSettings(location, "dev/bbb", "")
	if err != nil || config.NativeLoadTool == nil || config.NativeLoadTool.SummaryBytes != 100 || config.NativeLoadTool.LoadMax != defaultLazyLoadMax {
		t.Fatalf("dev/bbb with a valid loser: %+v, %v", config.NativeLoadTool, err)
	}
	if !slices.ContainsFunc(config.Warnings, func(w string) bool {
		return strings.Contains(w, "native tool load_tool is in toolsets coding/default and extra/stale; using the one from coding/default")
	}) {
		t.Errorf("warnings %q, want the losing load_tool reported", config.Warnings)
	}
}

// A profile's own toolset may tune the two bounds of load_tool and never its toolsets: toolset is
// refused by name with the reach reason, the retired lazy by name as removed (any value), a base
// that still has lazy fails the profile naming the base, and omit.native load_tool leaves the tool
// out of that profile.
func TestOwnToolsetTunesLoadToolBoundsButNotItsList(t *testing.T) {
	const base = `{"schema_version":1,"native":{"load_tool":{"lazy_summary_bytes":100,"lazy_load_max":9}}}`
	loadOn := func(base, own string) (SessionConfig, error) {
		o := newOwnToolsetFixture(t, leanCoder)
		wsPut(t, o.base, base)
		wsPut(t, o.own, own)
		return o.load(t, "dev/coder")
	}
	load := func(own string) (SessionConfig, error) { return loadOn(base, own) }
	config, err := load(`{"based_on":"global:coding/full","set":{"native":{"load_tool":{"lazy_summary_bytes":50,"lazy_load_max":3}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if want := (&NativeLoadToolSettings{SummaryBytes: 50, LoadMax: 3}); !reflect.DeepEqual(config.NativeLoadTool, want) {
		t.Fatalf("composed load_tool = %+v, want the tuned bounds %+v", config.NativeLoadTool, want)
	}
	for _, value := range []string{`["mcp:docs:*"]`, `[]`, `null`} {
		_, err = load(`{"based_on":"global:coding/full","set":{"native":{"load_tool":{"lazy":` + value + `}}}}`)
		if err == nil || !strings.Contains(err.Error(), "set.native.load_tool.lazy cannot be changed by a profile's own toolset: it was removed from load_tool: lazy tools come only from the payload toolsets that the shared toolset carrying load_tool names") || !IsOwnToolsetError(err) {
			t.Fatalf("lazy %s in an own toolset: %v, want it refused by name as removed", value, err)
		}
	}
	if schemaAccepts(t, compileSchema(t, "profiles/profile-toolset.schema.json"), `{"schema_version":1,"based_on":"global:coding/full","set":{"native":{"load_tool":{"lazy":[]}}}}`) {
		t.Error("profile-toolset.schema.json accepts the retired set.native.load_tool.lazy")
	}
	_, err = loadOn(`{"schema_version":1,"native":{"load_tool":{"lazy":["web_search"],"lazy_summary_bytes":100}}}`, `{"based_on":"global:coding/full","set":{"native":{"load_tool":{"lazy_load_max":3}}}}`)
	if err == nil || !strings.Contains(err.Error(), "(its base global:coding/full): tools.native.load_tool.lazy was removed") || !IsOwnToolsetError(err) {
		t.Fatalf("lazy in the base of an own toolset: %v, want the retired key refused naming the base, marked as an own toolset error", err)
	}
	_, err = load(`{"based_on":"global:coding/full","set":{"native":{"load_tool":{"toolset":["extra/one"]}}}}`)
	if err == nil || !strings.Contains(err.Error(), "set.native.load_tool.toolset cannot be changed by a profile's own toolset: it changes what the tool can reach") || !IsOwnToolsetError(err) {
		t.Fatalf("toolset in an own toolset: %v, want it refused by name with the reach reason", err)
	}
	if _, err = load(`{"based_on":"global:coding/full","set":{"native":{"load_tool":{"nope":1}}}}`); err == nil || !strings.Contains(err.Error(), "set.native.load_tool.nope is not one a profile's own toolset may change (allowed: lazy_load_max, lazy_summary_bytes)") {
		t.Fatalf("unknown key in an own toolset: %v", err)
	}
	if config, err = load(`{"based_on":"global:coding/full","omit":{"native":["load_tool"]}}`); err != nil || config.NativeLoadTool != nil || config.LazyTools() != nil {
		t.Fatalf("omit load_tool: %+v %v, want the tool gone", config.NativeLoadTool, err)
	}
}

// A toolset used by an agent follows the owner: the retired lazy key in its load_tool is refused by
// name (any value, through the agent's own composition), its toolset list is refused (the children
// use the owner's lazy tools, so it would do nothing), an agent toolset with no load_tool loads while
// the owner has lazy tools, and the derived config carries the owner's tools view wholesale.
func TestAgentToolsetFollowsTheOwnersLazyList(t *testing.T) {
	spec := func() layouttest.Spec {
		spec := toolsetSpec(map[string]any{"toolset": "extra/search"})
		spec.Native["load_tool"] = map[string]any{"toolset": []any{"extra/payload"}, "lazy_summary_bytes": 77, "lazy_load_max": 7}
		spec.ProfileExtra = map[string]any{"tools": map[string]any{"allow": []any{"read_image"}, "deny": []any{"exec"}}}
		return spec
	}
	// files are the agent's toolset search and the owner's payload toolset.
	files := func(search string) map[string]string {
		return map[string]string{"extra/payload": `{"extension":{"decide_systemone":{}}}`, "extra/search": search}
	}
	for _, value := range []string{`["web_search"]`, `[]`, `null`} {
		_, err := loadToolsetSession(t, spec(), files(`{"extension":{"read_image":{}},"native":{"load_tool":{"lazy":`+value+`}}}`))
		if err == nil || !strings.Contains(err.Error(), "agent finder uses toolset extra/search") || !strings.Contains(err.Error(), "toolset extra/search: tools.native.load_tool.lazy was removed") || !strings.Contains(err.Error(), "a sub-agent uses the lazy tools of the profile that owns it") {
			t.Fatalf("lazy %s in an agent toolset: %v, want the retired key refused naming the agent and the toolset", value, err)
		}
	}
	_, err := loadToolsetSession(t, spec(), map[string]string{
		"extra/payload": `{"extension":{"decide_systemone":{}}}`,
		"extra/ext":     `{"extension":{"web_search":{}}}`,
		"extra/search":  `{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":["extra/ext"]}}}`,
	})
	if err == nil || !strings.Contains(err.Error(), "agent finder uses toolset extra/search") || !strings.Contains(err.Error(), "tools.native.load_tool.toolset lists 1 toolset(s)") || !strings.Contains(err.Error(), "uses the lazy tools of the profile that owns it") {
		t.Fatalf("toolset in an agent toolset: %v, want the refusal naming the agent, the toolset and the rule", err)
	}
	// An agent toolset referencing even an unknown load_tool.toolset is refused by the agent rule, not lookup.
	_, err = loadToolsetSession(t, spec(), files(`{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":["extra/nonexistent"]}}}`))
	if err == nil || !strings.Contains(err.Error(), "agent finder uses toolset extra/search") || !strings.Contains(err.Error(), "tools.native.load_tool.toolset lists 1 toolset(s)") {
		t.Fatalf("unknown toolset in an agent toolset: %v, want the agent rule refusal", err)
	}
	// An empty toolset list and the tuning keys are not a list.
	if _, err := loadToolsetSession(t, spec(), files(`{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":[]}}}`)); err != nil {
		t.Errorf("an empty toolset list in an agent toolset: %v", err)
	}
	// The owner has lazy tools and the agent toolset has no load_tool: it loads (the old coupling
	// check refused it), and its config carries the owner's view.
	config, err := loadToolsetSession(t, spec(), files(`{"extension":{"read_image":{}}}`))
	if err != nil {
		t.Fatalf("an agent toolset with no load_tool while the owner has lazy tools: %v", err)
	}
	derived, ok := config.AgentToolsets["extra/search"]
	if !ok {
		t.Fatalf("AgentToolsets = %v", slices.Collect(maps.Keys(config.AgentToolsets)))
	}
	if !reflect.DeepEqual(derived.ProfileTools, config.ProfileTools) {
		t.Errorf("derived ProfileTools = %+v, want the owner's %+v", derived.ProfileTools, config.ProfileTools)
	}
	if derived.NativeLoadTool != nil || derived.LazyTools() != nil {
		t.Errorf("derived load_tool = %+v, LazyTools = %v, want nil (owner has %v)", derived.NativeLoadTool, derived.LazyTools(), config.LazyTools())
	}
	if want := []string{"decide_systemone"}; !reflect.DeepEqual(config.LazyTools(), want) {
		t.Errorf("owner LazyTools = %v, want %v", config.LazyTools(), want)
	}
	// An agent toolset that has load_tool with no list keeps the owner's allow/deny too, and its own empty load_tool.
	config, err = loadToolsetSession(t, spec(), files(`{"extension":{"read_image":{}},"native":{"load_tool":{"lazy_load_max":2}}}`))
	if err != nil {
		t.Fatal(err)
	}
	derived = config.AgentToolsets["extra/search"]
	if !reflect.DeepEqual(derived.ProfileTools, config.ProfileTools) || derived.NativeLoadTool == nil || derived.NativeLoadTool.LoadMax != 2 || len(derived.LazyTools()) != 0 {
		t.Errorf("derived ProfileTools %+v load_tool %+v, want the owner's allow/deny and its own empty load_tool", derived.ProfileTools, derived.NativeLoadTool)
	}
}

// The Go-only field validator that the session loader runs over every paths.profiles entry
// (profile_fields.go) refuses the moved keys by name too.
func TestProfileFieldValidatorRefusesTheMovedLazyKeys(t *testing.T) {
	for _, key := range []string{"lazy", "lazy_summary_bytes", "lazy_load_max"} {
		raw := json.RawMessage(`{"tools":{"allow":[],"` + key + `":1}}`)
		err := validateProfileFields("a", raw, "setting.json: paths.profiles.a")
		if err == nil || !strings.Contains(err.Error(), "paths.profiles.a.tools."+key+" is not a key of a tools block any more") {
			t.Errorf("%s: err = %v, want it refused by name", key, err)
		}
	}
	if err := validateProfileFields("a", json.RawMessage(`{"tools":{"allow":[],"deny":["exec"]}}`), "setting.json: paths.profiles.a"); err != nil {
		t.Errorf("allow and deny: %v", err)
	}
}

// load_tool.toolset composes extension and MCP toolsets into the session without listing them in
// the profile's toolset, derives lazy entries (extension names and mcp:<srv>:*) in list order,
// deduplicates them, and cannot be written directly as a JSON key.
func TestLoadToolToolsetComposesAndDerivesLazyEntries(t *testing.T) {
	spec := layouttest.Spec{
		Extension: map[string]any{"read_image": map[string]any{}},
		Native: map[string]any{
			"load_tool": map[string]any{
				"toolset": []any{"extra/search", "extra/mcp"},
			},
		},
		MCP: map[string]map[string]any{
			"srv/docs":   {},
			"srv/github": {},
		},
		Profiles: map[string]map[string]any{
			"dev/lean": {"toolset": []any{"coding/default"}},
		},
	}
	extra := map[string]string{
		"extra/search": `{"extension":{"web_search":{"provider":"tavily","timeout_ms":4321},"decide_systemone":{}}}`,
		"extra/mcp":    `{"mcp":{"srv/docs":{},"srv/github":{}},"extension":{"web_search":{"provider":"tavily"}}}`,
	}
	fixture := layouttest.Write(t, spec)
	for id, text := range extra {
		writeToolsetFile(t, fixture, id, text)
	}
	cfg, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := Resolve(cfg.Roots, fixture.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSessionSettings(location, "dev/lean", "")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ExtensionWebSearch == nil || loaded.ExtensionWebSearch.TimeoutMS != 4321 {
		t.Fatalf("ExtensionWebSearch = %+v, want timeout_ms 4321 from extra/search", loaded.ExtensionWebSearch)
	}
	if loaded.ExtensionDecideSystemone == nil {
		t.Fatal("ExtensionDecideSystemone is nil, want composed from extra/search")
	}
	if len(loaded.MCPServers) != 2 || loaded.MCPServers[0].ID != "docs" || loaded.MCPServers[1].ID != "github" {
		t.Fatalf("MCPServers = %+v, want [docs github]", loaded.MCPServers)
	}
	wantToolset := []string{"extra/search", "extra/mcp"}
	wantDerived := []string{"decide_systemone", "web_search", "mcp:docs:*", "mcp:github:*"}
	if !reflect.DeepEqual(loaded.NativeLoadTool.Toolset, wantToolset) {
		t.Errorf("Toolset = %v, want %v", loaded.NativeLoadTool.Toolset, wantToolset)
	}
	if !reflect.DeepEqual(loaded.NativeLoadTool.ToolsetLazy, wantDerived) {
		t.Errorf("ToolsetLazy = %v, want %v", loaded.NativeLoadTool.ToolsetLazy, wantDerived)
	}
	wantSources := map[string]string{
		"decide_systemone": "extra/search",
		"web_search":       "extra/search",
		"mcp:docs:*":       "extra/mcp",
		"mcp:github:*":     "extra/mcp",
	}
	if !reflect.DeepEqual(loaded.NativeLoadTool.ToolsetLazySources, wantSources) {
		t.Errorf("ToolsetLazySources = %v, want %v", loaded.NativeLoadTool.ToolsetLazySources, wantSources)
	}
	if !reflect.DeepEqual(loaded.LazyTools(), wantDerived) {
		t.Errorf("LazyTools() = %v, want %v", loaded.LazyTools(), wantDerived)
	}
	// Derived entries cannot be set directly in JSON (strict key check).
	if _, err := loadLazyTools(t, allowReadImage, map[string]any{"toolset_lazy": []any{"web_search"}}); err == nil || !strings.Contains(err.Error(), "tools.native.load_tool.toolset_lazy is not supported") {
		t.Errorf("toolset_lazy key in JSON: err = %v, want unsupported key refusal", err)
	}
}

// Validation of tools.native.load_tool.toolset array syntax in normalizeNativeLoadToolSettings.
func TestNativeLoadToolToolsetSyntax(t *testing.T) {
	for name, tc := range map[string]struct {
		toolset any
		want    string
	}{
		"not an array":     {"extra/a", "tools.native.load_tool.toolset must be an array of toolset IDs"},
		"null":             {nil, "tools.native.load_tool.toolset must be an array of toolset IDs"},
		"object":           {map[string]any{}, "tools.native.load_tool.toolset must be an array of toolset IDs"},
		"entry not string": {[]any{3}, "tools.native.load_tool.toolset[0] must be a non-empty string"},
		"entry blank":      {[]any{"extra/a", " "}, "tools.native.load_tool.toolset[1] must be a non-empty string"},
		"duplicate":        {[]any{"extra/a", "extra/b", "extra/a"}, `tools.native.load_tool.toolset[2] repeats "extra/a"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadLazyTools(t, allowReadImage, map[string]any{"toolset": tc.toolset})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if config, err := loadLazyTools(t, allowReadImage, map[string]any{"toolset": []any{}}); err != nil || config.NativeLoadTool == nil || len(config.NativeLoadTool.Toolset) != 0 || len(config.LazyTools()) != 0 {
		t.Errorf("empty toolset list: %+v, %v", config.NativeLoadTool, err)
	}
}

// Profile toolsets win every extension and MCP clash against load_tool toolsets, emitting the
// existing clash warnings, while derived lazy entries still record the declared names. And the
// first toolset carrying native.load_tool supplies the whole object (including toolset).
func TestLoadToolToolsetPrecedenceAndFirstWinner(t *testing.T) {
	spec := layouttest.Spec{
		Native: map[string]any{
			"load_tool": map[string]any{"toolset": []any{"extra/lazy"}},
		},
		Extension: map[string]any{
			"web_search": map[string]any{"provider": "tavily", "timeout_ms": 9999},
		},
		Profiles: map[string]map[string]any{
			"dev/lean":  {"toolset": []any{"coding/default", "extra/profile_mcp", "extra/second_lt"}},
			"dev/other": {"toolset": []any{"extra/second_lt", "coding/default"}},
		},
	}
	extra := map[string]string{
		"extra/profile_mcp": `{"mcp":{"srv/docs":{"deny_tools":["secret"]}}}`,
		"extra/lazy":        `{"extension":{"web_search":{"provider":"tavily","timeout_ms":1111}},"mcp":{"srv/docs":{}}}`,
		"extra/second_lt":   `{"native":{"load_tool":{"toolset":["extra/other_lazy"]}}}`,
		"extra/other_lazy":  `{"extension":{"decide_systemone":{}}}`,
	}
	fixture := layouttest.Write(t, spec)
	wsPut(t, filepath.Join(fixture.GlobalDir, "mcp", "srv", "docs.json"), `{"command":"true"}`)
	for id, text := range extra {
		writeToolsetFile(t, fixture, id, text)
	}
	cfg, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := Resolve(cfg.Roots, fixture.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	lean, err := LoadSessionSettings(location, "dev/lean", "")
	if err != nil {
		t.Fatal(err)
	}
	if lean.ExtensionWebSearch == nil || lean.ExtensionWebSearch.TimeoutMS != 9999 {
		t.Fatalf("ExtensionWebSearch = %+v, want profile's 9999 winning over extra/lazy", lean.ExtensionWebSearch)
	}
	if lean.ExtensionDecideSystemone != nil {
		t.Fatal("ExtensionDecideSystemone should not be composed because extra/second_lt lost load_tool")
	}
	if len(lean.MCPServers) != 1 || !reflect.DeepEqual(lean.MCPServers[0].DenyTools, []string{"secret"}) {
		t.Fatalf("MCPServers = %+v, want extra/profile_mcp's docs winning", lean.MCPServers)
	}
	if !reflect.DeepEqual(lean.LazyTools(), []string{"web_search", "mcp:docs:*"}) {
		t.Fatalf("LazyTools() = %v, want declared entries from extra/lazy even on clash", lean.LazyTools())
	}
	for _, wantWarn := range []string{
		"extension tool web_search is in toolsets coding/default and extra/lazy; using the one from coding/default",
		"MCP server docs is in toolsets extra/profile_mcp and extra/lazy; using the one from extra/profile_mcp",
		"native tool load_tool is in toolsets coding/default and extra/second_lt; using the one from coding/default",
	} {
		if !slices.Contains(lean.Warnings, wantWarn) {
			t.Errorf("Warnings = %q, missing %q", lean.Warnings, wantWarn)
		}
	}
	other, err := LoadSessionSettings(location, "dev/other", "")
	if err != nil {
		t.Fatal(err)
	}
	if other.ExtensionDecideSystemone == nil || !reflect.DeepEqual(other.LazyTools(), []string{"decide_systemone"}) {
		t.Fatalf("dev/other: decide=%v lazy=%v, want extra/second_lt winning load_tool", other.ExtensionDecideSystemone != nil, other.LazyTools())
	}
}

// A load_tool toolset may carry only extension and mcp: native entries (including nested load_tool)
// and hooks are refused with an error naming the load_tool toolset, the offending toolset, and the
// reason. Duplicate IDs across profile.toolset and load_tool.toolset and unknown IDs are refused.
func TestLoadToolToolsetRefusals(t *testing.T) {
	baseSpec := func(toolsets []any) layouttest.Spec {
		return layouttest.Spec{
			Native: map[string]any{
				"load_tool": map[string]any{"toolset": []any{"extra/bad"}},
			},
			Profiles: map[string]map[string]any{
				"dev/lean": {"toolset": toolsets},
			},
		}
	}
	load := func(toolsets []any, extra map[string]string) error {
		fixture := layouttest.Write(t, baseSpec(toolsets))
		for id, text := range extra {
			writeToolsetFile(t, fixture, id, text)
		}
		cfg, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
		if err != nil {
			return err
		}
		location, err := Resolve(cfg.Roots, fixture.SessionID)
		if err != nil {
			return err
		}
		_, err = LoadSessionSettings(location, "dev/lean", "")
		return err
	}

	// Native entries refused (including nested load_tool).
	for name, content := range map[string]string{
		"native tool":      `{"native":{"async":{}}}`,
		"nested load_tool": `{"native":{"load_tool":{"toolset":["extra/ok"]}},"extension":{"web_search":{}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			err := load([]any{"coding/default"}, map[string]string{
				"extra/ok":  `{"extension":{"web_search":{}}}`,
				"extra/bad": content,
			})
			if err == nil || !strings.Contains(err.Error(), "coding/default") || !strings.Contains(err.Error(), "extra/bad") || !strings.Contains(err.Error(), "native tools are never lazy") {
				t.Fatalf("err = %v, want coding/default, extra/bad, and reason", err)
			}
		})
	}

	// Hooks refused.
	err := load([]any{"coding/default"}, map[string]string{
		"extra/bad": `{"hooks":{"enabled":true}}`,
	})
	if err == nil || !strings.Contains(err.Error(), "coding/default") || !strings.Contains(err.Error(), "extra/bad") || !strings.Contains(err.Error(), "hooks are session-wide") {
		t.Fatalf("hooks err = %v, want coding/default, extra/bad, and reason", err)
	}

	// Same ID in both profile.toolset and load_tool.toolset refused ("list it in one place").
	err = load([]any{"coding/default", "extra/bad"}, map[string]string{
		"extra/bad": `{"extension":{"web_search":{}}}`,
	})
	if err == nil || !strings.Contains(err.Error(), "tools.native.load_tool.toolset[0]") || !strings.Contains(err.Error(), "extra/bad") || !strings.Contains(err.Error(), "list it in one place") {
		t.Fatalf("duplicate across lists err = %v, want list it in one place", err)
	}

	// Same file via global: prefix in profile.toolset and bare ID in load_tool.toolset refused.
	err = load([]any{"coding/default", "global:extra/bad"}, map[string]string{
		"extra/bad": `{"extension":{"web_search":{}}}`,
	})
	if err == nil || !strings.Contains(err.Error(), "list it in one place") {
		t.Fatalf("scope-aliased duplicate err = %v, want list it in one place", err)
	}

	// Unknown ID refused with index.
	err = load([]any{"coding/default"}, map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "tools.native.load_tool.toolset[0]") || !strings.Contains(err.Error(), "extra/bad") {
		t.Fatalf("unknown ID err = %v, want tools.native.load_tool.toolset[0] and extra/bad", err)
	}
}

// Own toolsets: a profile's own toolset based on a shared toolset with load_tool.toolset inherits
// it, and load_tool.toolset may name an own toolset (profile:<id>) with owner scoping and error
// attribution.
func TestLoadToolToolsetWithOwnToolsets(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	wsPut(t, o.base, `{"schema_version":1,"native":{"load_tool":{"toolset":["profile:extra/own_ext"]}}}`)
	wsPut(t, o.own, `{"schema_version":1,"based_on":"global:coding/full","set":{"native":{"load_tool":{"lazy_load_max":4}}}}`)
	wsPut(t, filepath.Join(o.f.global, "tools", "extra", "ext.json"), `{"schema_version":1,"extension":{"web_search":{"provider":"tavily"},"decide_systemone":{}}}`)
	wsPut(t, filepath.Join(o.w, ".jad", "profile-own", "dev", "coder", "tools", "extra", "own_ext.json"),
		`{"schema_version":1,"based_on":"global:extra/ext","omit":{"extension":["decide_systemone"]}}`)

	loaded, err := o.load(t, "dev/coder")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NativeLoadTool == nil || loaded.NativeLoadTool.LoadMax != 4 {
		t.Fatalf("NativeLoadTool = %+v, want LoadMax 4", loaded.NativeLoadTool)
	}
	if loaded.ExtensionWebSearch == nil || loaded.ExtensionDecideSystemone != nil {
		t.Fatalf("extensions: web_search=%v decide_systemone=%v, want web_search only", loaded.ExtensionWebSearch != nil, loaded.ExtensionDecideSystemone != nil)
	}
	if !reflect.DeepEqual(loaded.LazyTools(), []string{"web_search"}) {
		t.Fatalf("LazyTools() = %v, want [web_search]", loaded.LazyTools())
	}

	// A malformed own toolset named by load_tool.toolset carries the own-toolset error mark.
	wsPut(t, filepath.Join(o.w, ".jad", "profile-own", "dev", "coder", "tools", "extra", "own_ext.json"),
		`{"schema_version":1,"based_on":"global:extra/gone"}`)
	if _, err := o.load(t, "dev/coder"); err == nil || !IsOwnToolsetError(err) {
		t.Fatalf("broken own toolset in load_tool.toolset: %v (marked %v), want own toolset error", err, IsOwnToolsetError(err))
	}
}

// loadLeanWithLoadTool loads dev/lean with the profile toolset list, a coding/default whose
// load_tool.toolset is loadTool, and the extra global toolsets.
func loadLeanWithLoadTool(t *testing.T, profile, loadTool []any, extra map[string]string) (SessionConfig, error) {
	t.Helper()
	fixture := layouttest.Write(t, layouttest.Spec{
		Native:   map[string]any{"load_tool": map[string]any{"toolset": loadTool}},
		Profiles: map[string]map[string]any{"dev/lean": {"toolset": profile}},
	})
	for id, text := range extra {
		writeToolsetFile(t, fixture, id, text)
	}
	cfg, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := Resolve(cfg.Roots, fixture.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	return LoadSessionSettings(location, "dev/lean", "")
}

func TestLoadToolToolsetPatterns(t *testing.T) {
	extra := map[string]string{
		"extra/a": `{"extension":{"web_search":{"provider":"tavily"}}}`,
		"extra/b": `{"extension":{"decide_systemone":{}}}`,
	}
	t.Run("pattern takes every match lazily", func(t *testing.T) {
		loaded, err := loadLeanWithLoadTool(t, []any{"coding/default"}, []any{"extra/*"}, extra)
		if err != nil {
			t.Fatal(err)
		}
		wantSources := map[string]string{"web_search": "extra/a", "decide_systemone": "extra/b"}
		if !reflect.DeepEqual(loaded.NativeLoadTool.ToolsetLazySources, wantSources) {
			t.Fatalf("ToolsetLazySources = %v, want %v", loaded.NativeLoadTool.ToolsetLazySources, wantSources)
		}
	})
	t.Run("an ID in the profile beats a load_tool pattern", func(t *testing.T) {
		loaded, err := loadLeanWithLoadTool(t, []any{"coding/default", "extra/a"}, []any{"extra/*"}, extra)
		if err != nil {
			t.Fatal(err)
		}
		wantSources := map[string]string{"decide_systemone": "extra/b"}
		if !reflect.DeepEqual(loaded.NativeLoadTool.ToolsetLazySources, wantSources) {
			t.Fatalf("ToolsetLazySources = %v, want %v (extra/a stays eager)", loaded.NativeLoadTool.ToolsetLazySources, wantSources)
		}
		if loaded.ExtensionWebSearch == nil {
			t.Fatal("ExtensionWebSearch is nil, want extra/a loaded by the profile")
		}
	})
	t.Run("a load_tool ID beats a profile pattern", func(t *testing.T) {
		loaded, err := loadLeanWithLoadTool(t, []any{"coding/default", "extra/*"}, []any{"extra/b"}, extra)
		if err != nil {
			t.Fatal(err)
		}
		wantSources := map[string]string{"decide_systemone": "extra/b"}
		if !reflect.DeepEqual(loaded.NativeLoadTool.ToolsetLazySources, wantSources) {
			t.Fatalf("ToolsetLazySources = %v, want %v", loaded.NativeLoadTool.ToolsetLazySources, wantSources)
		}
		for _, warning := range loaded.Warnings {
			if strings.Contains(warning, "extra/b and extra/b") {
				t.Fatalf("Warnings = %q, extra/b must leave the profile's loaded set", loaded.Warnings)
			}
		}
		if loaded.ExtensionWebSearch == nil || loaded.ExtensionDecideSystemone == nil {
			t.Fatal("want extra/a eager and extra/b lazy, both composed")
		}
	})
	t.Run("an ID anywhere in the profile list names the file", func(t *testing.T) {
		loaded, err := loadLeanWithLoadTool(t, []any{"coding/default", "extra/*", "extra/a"}, []any{"e*/a", "extra/b"}, extra)
		if err != nil {
			t.Fatal(err)
		}
		wantSources := map[string]string{"decide_systemone": "extra/b"}
		if !reflect.DeepEqual(loaded.NativeLoadTool.ToolsetLazySources, wantSources) {
			t.Fatalf("ToolsetLazySources = %v, want %v", loaded.NativeLoadTool.ToolsetLazySources, wantSources)
		}
	})
	t.Run("a file two load_tool entries select loads once", func(t *testing.T) {
		loaded, err := loadLeanWithLoadTool(t, []any{"coding/default"}, []any{"extra/*", "extra/a"}, extra)
		if err != nil {
			t.Fatal(err)
		}
		for _, warning := range loaded.Warnings {
			if strings.Contains(warning, "extra/a and extra/a") {
				t.Fatalf("Warnings = %q, extra/a must load once", loaded.Warnings)
			}
		}
	})
	t.Run("a pattern in both lists is refused", func(t *testing.T) {
		_, err := loadLeanWithLoadTool(t, []any{"coding/default", "extra/*"}, []any{"e*/b"}, extra)
		want := `toolset extra/b is matched by both lists, toolset[1] "extra/*" and tools.native.load_tool.toolset[0] "e*/b" (in coding/default); name it explicitly in one`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("a load_tool pattern match cannot set native tools", func(t *testing.T) {
		files := map[string]string{"extra/a": extra["extra/a"], "extra/n": `{"native":{"async":{}}}`}
		_, err := loadLeanWithLoadTool(t, []any{"coding/default"}, []any{"extra/*"}, files)
		want := `toolset extra/n (matched by tools.native.load_tool.toolset[0] "extra/*" in coding/default) cannot set native tools: native tools are never lazy`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("a load_tool pattern match cannot set hooks", func(t *testing.T) {
		files := map[string]string{"extra/h": `{"hooks":{"enabled":true}}`}
		_, err := loadLeanWithLoadTool(t, []any{"coding/default"}, []any{"extra/?"}, files)
		want := `toolset extra/h (matched by tools.native.load_tool.toolset[0] "extra/?" in coding/default) cannot set hooks: hooks are session-wide`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("a load_tool pattern that matches nothing is refused", func(t *testing.T) {
		_, err := loadLeanWithLoadTool(t, []any{"coding/default"}, []any{"zz/*"}, extra)
		want := `tools.native.load_tool.toolset[0]: toolset pattern "zz/*" matches nothing here`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
}

func TestLoadToolProviderIsTheFirstOfAnExpandedProfileList(t *testing.T) {
	extra := map[string]string{
		"lt/b":     `{"native":{"load_tool":{"toolset":["lazy/two"]}}}`,
		"lt/a":     `{"native":{"load_tool":{"toolset":["lazy/one"]}}}`,
		"lazy/one": `{"extension":{"web_search":{"provider":"tavily"}}}`,
		"lazy/two": `{"extension":{"decide_systemone":{}}}`,
	}
	loaded, err := loadLeanWithLoadTool(t, []any{"lt/*"}, []any{"lazy/two"}, extra)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.LazyTools(), []string{"web_search"}) {
		t.Fatalf("LazyTools() = %v, want lt/a (first in catalog order) to provide load_tool", loaded.LazyTools())
	}
	want := "native tool load_tool is in toolsets lt/a and lt/b; using the one from lt/a"
	if !slices.Contains(loaded.Warnings, want) {
		t.Fatalf("Warnings = %q, want %q", loaded.Warnings, want)
	}
}

// The lazy tools of a session are the entries derived from load_tool's toolsets, in their order; a
// configuration without load_tool, or whose load_tool derives none, has none, and neither reads a nil
// load_tool.
func TestLazyToolsAreTheEntriesDerivedFromLoadToolToolsets(t *testing.T) {
	if got := (SessionConfig{}).LazyTools(); got != nil {
		t.Errorf("no load_tool: lazy = %v, want none", got)
	}
	if got := (SessionConfig{NativeLoadTool: &NativeLoadToolSettings{}}).LazyTools(); len(got) != 0 {
		t.Errorf("load_tool without toolsets: lazy = %v, want none", got)
	}
	derived := []string{"web_search", "mcp:fixture:*"}
	if got := (SessionConfig{NativeLoadTool: &NativeLoadToolSettings{ToolsetLazy: derived}}).LazyTools(); !reflect.DeepEqual(got, derived) {
		t.Errorf("lazy = %v, want %v", got, derived)
	}
}
