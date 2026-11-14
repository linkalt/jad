package sessionfs

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

func profileSpec(toolset any) layouttest.Spec {
	return layouttest.Spec{Profiles: map[string]map[string]any{"dev/coder": {
		"models": []string{"openai/default"}, "model_default": "openai/default", "toolset": toolset,
	}}}
}

const (
	grepToolsetText = `{"native":{"read_image":{}}}`
	globToolsetText = `{"native":{"skill":{}}}`
)

func TestProfileToolsetAcceptsAStringOrAnArray(t *testing.T) {
	files := map[string]string{"a/one": grepToolsetText, "b/two": globToolsetText}
	for name, tc := range map[string]struct {
		toolset  any
		wantGrep bool
		wantGlob bool
	}{
		"string":       {toolset: "a/one", wantGrep: true},
		"one element":  {toolset: []string{"a/one"}, wantGrep: true},
		"two":          {toolset: []string{"a/one", "b/two"}, wantGrep: true, wantGlob: true},
		"empty string": {toolset: ""},
	} {
		t.Run(name, func(t *testing.T) {
			config, err := loadToolsetSession(t, profileSpec(tc.toolset), files)
			if err != nil {
				t.Fatalf("LoadSessionSettings: %v", err)
			}
			if (config.NativeReadImage != nil) != tc.wantGrep || (config.NativeSkill != nil) != tc.wantGlob {
				t.Errorf("read_image %v skill %v, want read_image %v skill %v", config.NativeReadImage != nil, config.NativeSkill != nil, tc.wantGrep, tc.wantGlob)
			}
		})
	}
}

func TestProfileToolsetRefusesABadList(t *testing.T) {
	files := map[string]string{"a/one": grepToolsetText, "b/two": globToolsetText}
	for name, tc := range map[string]struct {
		toolset any
		want    string
	}{
		"empty array":      {toolset: []string{}, want: "toolset must be a non-empty string or an array"},
		"blank element":    {toolset: []string{"a/one", " "}, want: "toolset must be a non-empty string or an array"},
		"duplicate id":     {toolset: []string{"a/one", "a/one"}, want: "toolset lists a/one twice"},
		"number":           {toolset: 3, want: "toolset must be a non-empty string or an array"},
		"object":           {toolset: map[string]any{"a": 1}, want: "toolset must be a non-empty string or an array"},
		"number in array":  {toolset: []any{"a/one", 2}, want: "toolset must be a non-empty string or an array"},
		"unknown id":       {toolset: []string{"a/one", "b/missing"}, want: "b/missing"},
		"bare id in array": {toolset: []string{"a/one", "two"}, want: `toolset "two" must be written <category>/<name>`},
		"padded id":        {toolset: " a/one ", want: "a/one"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadToolsetSession(t, profileSpec(tc.toolset), files)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestSubagentToolsetAcceptsAStringOrAnArrayAndBuildsItsKey(t *testing.T) {
	files := map[string]string{"a/one": grepToolsetText, "b/two": globToolsetText}
	for name, tc := range map[string]struct {
		toolset any
		want    []string
		key     string
	}{
		"string":      {toolset: "a/one", want: []string{"a/one"}, key: "a/one"},
		"one element": {toolset: []string{"a/one"}, want: []string{"a/one"}, key: "a/one"},
		"two":         {toolset: []string{"a/one", "b/two"}, want: []string{"a/one", "b/two"}, key: "a/one+b/two"},
		"padded":      {toolset: []string{" a/one ", "b/two"}, want: []string{"a/one", "b/two"}, key: "a/one+b/two"},
	} {
		t.Run(name, func(t *testing.T) {
			config, err := loadToolsetSession(t, toolsetSpec(map[string]any{"toolset": tc.toolset}), files)
			if err != nil {
				t.Fatalf("LoadSessionSettings: %v", err)
			}
			agent, ok := config.NativeSubagent.Agent("finder")
			if !ok || !reflect.DeepEqual(agent.Toolset, tc.want) || agent.ToolsetKey() != tc.key {
				t.Fatalf("agent toolset = %v key %q, want %v key %q", agent.Toolset, agent.ToolsetKey(), tc.want, tc.key)
			}
		})
	}
}

func TestSubagentToolsetRefusesABadList(t *testing.T) {
	files := map[string]string{"a/one": grepToolsetText}
	for name, tc := range map[string]struct {
		toolset any
		want    string
	}{
		"empty array":   {toolset: []string{}, want: "toolset must be a non-empty string or an array"},
		"blank element": {toolset: []string{"a/one", ""}, want: "toolset must be a non-empty string or an array"},
		"duplicate id":  {toolset: []string{"a/one", "a/one"}, want: "toolset lists a/one twice"},
		"number":        {toolset: 3, want: "toolset must be a non-empty string or an array"},
		"object":        {toolset: map[string]any{}, want: "toolset must be a non-empty string or an array"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadToolsetSession(t, toolsetSpec(map[string]any{"toolset": tc.toolset}), files)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestValidateProfileFileChecksEveryToolsetOfTheList(t *testing.T) {
	fixture := layouttest.Write(t, layouttest.Spec{})
	writeToolsetFile(t, fixture, "a/one", grepToolsetText)
	layout := Layout{Models: fixture.ModelsDir, Tools: filepath.Join(fixture.GlobalDir, "tools")}
	path := filepath.Join(fixture.Root, "profiles", "dev", "coder.json")
	body := func(toolset string) []byte {
		return []byte(`{"models":["openai/default"],"model_default":"openai/default","toolset":` + toolset + `}`)
	}
	if err := validateProfileFile(layout, path, body(`["a/one"]`)); err != nil {
		t.Fatalf("known toolset: %v", err)
	}
	err := validateProfileFile(layout, path, body(`["a/one","b/missing"]`))
	if err == nil || !strings.Contains(err.Error(), "b/missing") {
		t.Fatalf("error = %v, want it to name b/missing", err)
	}
}

func TestToolsetUsersCountsEveryToolsetOfAProfileList(t *testing.T) {
	fixture := layouttest.Write(t, profileSpec([]string{"a/one", "b/two"}))
	layout := Layout{Profiles: filepath.Join(fixture.Root, "profiles")}
	for id, want := range map[string]int{"a/one": 1, "b/two": 1, "c/none": 0} {
		users, err := toolsetUsers(layout, id, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(users) != want {
			t.Errorf("toolsetUsers(%s) = %v, want %d", id, users, want)
		}
	}
}

func TestDeleteToolsetRefusedWhenListedInLoadToolToolset(t *testing.T) {
	fixture := layouttest.Write(t, layouttest.Spec{
		Profiles: map[string]map[string]any{
			"dev/coder": {
				"models":        []string{"openai/default"},
				"model_default": "openai/default",
				"toolset":       []string{"jad/load_tool", "a/profile_only"},
			},
		},
	})
	writeToolsetFile(t, fixture, "jad/load_tool", `{"native":{"load_tool":{"toolset":["jad/decide_systemone","global:jad/scoped_target","profile:jad/own_only"]}}}`)
	writeToolsetFile(t, fixture, "jad/decide_systemone", `{"extension":{"decide_systemone":{}}}`)
	writeToolsetFile(t, fixture, "jad/scoped_target", `{"extension":{"web_search":{}}}`)
	writeToolsetFile(t, fixture, "jad/own_only", `{"extension":{"web_search":{}}}`)
	writeToolsetFile(t, fixture, "a/profile_only", grepToolsetText)
	writeToolsetFile(t, fixture, "jad/unrelated", globToolsetText)
	// A malformed toolset file must be skipped without blocking or failing checks.
	writeToolsetFile(t, fixture, "bad/malformed", `{not json`)
	writeToolsetFile(t, fixture, "bad/load_tool_shape", `{"native":{"load_tool":{"toolset":123}}}`)

	layout := Layout{
		Profiles: filepath.Join(fixture.Root, "profiles"),
		Tools:    filepath.Join(fixture.GlobalDir, "tools"),
	}
	deleteByID := func(id string) error {
		t.Helper()
		file, err := ReadCatalogFile(layout, CatalogToolsets, id)
		if err != nil {
			t.Fatalf("ReadCatalogFile(%s): %v", id, err)
		}
		return DeleteCatalogFile(layout, nil, CatalogToolsets, id, file.ETag)
	}

	// (a) Deleting a toolset named only in another toolset's load_tool.toolset is refused and names that toolset.
	err := deleteByID("jad/decide_systemone")
	var refused *CatalogError
	if !errors.As(err, &refused) || refused.Kind != CatalogInUse {
		t.Fatalf("delete jad/decide_systemone = %v, want CatalogInUse", err)
	}
	wantA := `toolset "jad/decide_systemone" is needed by toolset jad/load_tool (its load_tool.toolset lists it)`
	if refused.Message != wantA {
		t.Fatalf("message = %q, want %q", refused.Message, wantA)
	}

	// (b) A scope-prefixed reference counts; a profile: reference does not.
	err = deleteByID("jad/scoped_target")
	refused = nil
	if !errors.As(err, &refused) || refused.Kind != CatalogInUse {
		t.Fatalf("delete jad/scoped_target = %v, want CatalogInUse", err)
	}
	wantB := `toolset "jad/scoped_target" is needed by toolset jad/load_tool (its load_tool.toolset lists it)`
	if refused.Message != wantB {
		t.Fatalf("message = %q, want %q", refused.Message, wantB)
	}
	if err := deleteByID("jad/own_only"); err != nil {
		t.Fatalf("delete toolset only referenced via profile: prefix = %v", err)
	}

	// (c) A profile-only user keeps the exact existing message text.
	err = deleteByID("a/profile_only")
	refused = nil
	if !errors.As(err, &refused) || refused.Kind != CatalogInUse {
		t.Fatalf("delete a/profile_only = %v, want CatalogInUse", err)
	}
	wantC := `toolset "a/profile_only" is needed by profile dev/coder`
	if refused.Message != wantC {
		t.Fatalf("message = %q, want %q", refused.Message, wantC)
	}

	// Mixed profile and load_tool.toolset users both read clearly.
	writeToolsetFile(t, fixture, "jad/mixed_lt", `{"native":{"load_tool":{"toolset":["a/profile_only"]}}}`)
	err = deleteByID("a/profile_only")
	refused = nil
	if !errors.As(err, &refused) || refused.Kind != CatalogInUse {
		t.Fatalf("delete a/profile_only (mixed) = %v, want CatalogInUse", err)
	}
	wantMixed := `toolset "a/profile_only" is needed by profile dev/coder, toolset jad/mixed_lt (its load_tool.toolset lists it)`
	if refused.Message != wantMixed {
		t.Fatalf("mixed message = %q, want %q", refused.Message, wantMixed)
	}

	// (d) An unrelated toolset is still deletable.
	if err := deleteByID("jad/unrelated"); err != nil {
		t.Fatalf("delete unrelated toolset = %v", err)
	}
}

// loadPatternSession loads the profile dev/coder with the toolset list, global toolsets and
// workspace toolsets (W/.jad/tools) given.
func loadPatternSession(t *testing.T, toolset any, global, workspace map[string]string) (SessionConfig, error) {
	t.Helper()
	fixture := layouttest.Write(t, profileSpec(toolset))
	for id, text := range global {
		writeToolsetFile(t, fixture, id, text)
	}
	for id, text := range workspace {
		wsPut(t, filepath.Join(fixture.Root, "tools", filepath.FromSlash(id)+".json"), text)
	}
	config, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	location, err := Resolve(config.Roots, fixture.SessionID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return LoadSessionSettings(location, "", "")
}

func TestProfileToolsetPatternLoadsEveryMatchInCatalogOrder(t *testing.T) {
	files := map[string]string{
		"a/two":   `{"native":{"read_image":{"max_image_bytes":2000}}}`,
		"a/one":   `{"native":{"read_image":{"max_image_bytes":1000}}}`,
		"a/three": globToolsetText,
		"b/four":  `{"native":{"request_draft":{}}}`,
	}
	config, err := loadPatternSession(t, []string{"a/*"}, files, nil)
	if err != nil {
		t.Fatalf("LoadSessionSettings: %v", err)
	}
	if config.NativeReadImage == nil || config.NativeSkill == nil || config.NativeRequestDraft != nil {
		t.Fatalf("read_image %v skill %v request_draft %v, want a/* only", config.NativeReadImage != nil, config.NativeSkill != nil, config.NativeRequestDraft != nil)
	}
	// Catalog order: a/one, a/three, a/two, so a/one's read_image wins.
	want := "native tool read_image is in toolsets a/one and a/two; using the one from a/one"
	if !slices.Contains(config.Warnings, want) {
		t.Fatalf("Warnings = %q, want %q", config.Warnings, want)
	}
}

func TestProfileToolsetPatternKeepsAFileOnceAtItsFirstPosition(t *testing.T) {
	files := map[string]string{"a/one": grepToolsetText, "a/two": globToolsetText, "b/x": `{"native":{"read_image":{"max_image_bytes":5}}}`}
	config, err := loadPatternSession(t, []string{"a/*", "b/x", "a/one"}, files, nil)
	if err != nil {
		t.Fatalf("LoadSessionSettings: %v", err)
	}
	want := "native tool read_image is in toolsets a/one and b/x; using the one from a/one"
	if !slices.Contains(config.Warnings, want) {
		t.Fatalf("Warnings = %q, want %q", config.Warnings, want)
	}
	for _, warning := range config.Warnings {
		if strings.Contains(warning, "a/one and a/one") || strings.Contains(warning, "b/x and a/one") {
			t.Fatalf("Warnings = %q, a/one must load once, at its first position", config.Warnings)
		}
	}
}

func TestProfileToolsetPatternScopes(t *testing.T) {
	global := map[string]string{"a/one": grepToolsetText, "a/two": `{"native":{"request_draft":{}}}`, "a/three": `{"native":{"read_image":{"max_image_bytes":5}}}`}
	workspace := map[string]string{"a/one": globToolsetText}
	config, err := loadPatternSession(t, []string{"workspace:a/*"}, global, workspace)
	if err != nil {
		t.Fatalf("workspace:a/*: %v", err)
	}
	if config.NativeSkill == nil || config.NativeReadImage != nil || config.NativeRequestDraft != nil {
		t.Fatalf("workspace:a/*: skill %v read_image %v request_draft %v, want the workspace a/one only", config.NativeSkill != nil, config.NativeReadImage != nil, config.NativeRequestDraft != nil)
	}
	config, err = loadPatternSession(t, []string{"global:a/*"}, global, workspace)
	if err != nil {
		t.Fatalf("global:a/*: %v", err)
	}
	if config.NativeSkill != nil || config.NativeReadImage == nil || config.NativeRequestDraft == nil {
		t.Fatalf("global:a/*: skill %v read_image %v request_draft %v, want the global a/one and a/two", config.NativeSkill != nil, config.NativeReadImage != nil, config.NativeRequestDraft != nil)
	}
	// A scoped pattern names its matches with its scope.
	if want := "native tool read_image is in toolsets global:a/one and global:a/three; using the one from global:a/one"; !slices.Contains(config.Warnings, want) {
		t.Fatalf("global:a/*: Warnings = %q, want %q", config.Warnings, want)
	}
	_, err = loadPatternSession(t, []string{"a/*"}, global, workspace)
	if err == nil || !strings.Contains(err.Error(), `toolset[0]: toolset "a/one" is in more than one scope`) {
		t.Fatalf("a/* over an ambiguous ID: err = %v, want the ambiguity error at toolset[0]", err)
	}
}

func TestProfileToolsetPatternRefusals(t *testing.T) {
	files := map[string]string{"a/one": grepToolsetText}
	for name, tc := range map[string]struct {
		toolset any
		want    string
	}{
		"matches nothing": {toolset: []string{"a/one", "z/*"}, want: `toolset[1]: toolset pattern "z/*" matches nothing here (available: `},
		"malformed":       {toolset: []string{"a/["}, want: `toolset[0]: toolset pattern "a/[" is malformed`},
		"no slash":        {toolset: "a*", want: `toolset[0]: toolset pattern "a*" must be written <category>/<name> with one '/'`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadPatternSession(t, tc.toolset, files, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestValidateProfileFileAcceptsAToolsetPattern(t *testing.T) {
	fixture := layouttest.Write(t, layouttest.Spec{})
	writeToolsetFile(t, fixture, "a/one", grepToolsetText)
	layout := Layout{Models: fixture.ModelsDir, Tools: filepath.Join(fixture.GlobalDir, "tools")}
	path := filepath.Join(fixture.Root, "profiles", "dev", "coder.json")
	body := func(toolset string) []byte {
		return []byte(`{"models":["openai/default"],"model_default":"openai/default","toolset":` + toolset + `}`)
	}
	if err := validateProfileFile(layout, path, body(`["a/*"]`)); err != nil {
		t.Fatalf("pattern: %v", err)
	}
	err := validateProfileFile(layout, path, body(`["a/one","b/*"]`))
	if err == nil || !strings.Contains(err.Error(), `toolset[1]: toolset pattern "b/*" matches nothing here`) {
		t.Fatalf("error = %v, want it to name toolset[1] and b/*", err)
	}
}
