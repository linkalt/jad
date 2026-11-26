package native

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func TestCatalogRegistryUniqueAndPartitioned(t *testing.T) {
	wantEarlyOrder := []string{
		"exec", "lsp", "read_image", "async", "task", "code_context",
		"records", "turn_summary", "request_draft", "skill", "tool_smith", "decide_systemone", "web_search",
	}
	wantLateNames := []string{
		"profile_message", "subagent", "load_tool", "profile_transcript",
		"profile_info", "profile_action", "profile_edit", "profile_list",
	}

	type toolKey struct {
		source string
		name   string
	}
	seen := make(map[toolKey]string, len(earlyTools)+len(lateTools))
	bySource := map[string]map[string]struct{}{
		"native":    make(map[string]struct{}),
		"extension": make(map[string]struct{}),
	}

	gotEarlyOrder := make([]string, 0, len(earlyTools))
	for _, entry := range earlyTools {
		if entry.source != "native" && entry.source != "extension" {
			t.Fatalf("earlyTools entry %q has unexpected source %q", entry.name, entry.source)
		}
		if entry.name == "" {
			t.Fatalf("earlyTools contains empty name for source %q", entry.source)
		}
		if entry.configured == nil {
			t.Fatalf("earlyTools entry %s.%s has nil configured callback", entry.source, entry.name)
		}
		if entry.definition == nil {
			t.Fatalf("earlyTools entry %s.%s has nil definition callback", entry.source, entry.name)
		}
		if entry.build == nil {
			t.Fatalf("earlyTools entry %s.%s has nil build callback", entry.source, entry.name)
		}
		wantFinish := entry.source == "native" && (entry.name == "exec" || entry.name == "tool_smith")
		if (entry.finish != nil) != wantFinish {
			t.Fatalf("earlyTools entry %s.%s finish != nil is %t, want %t", entry.source, entry.name, entry.finish != nil, wantFinish)
		}

		key := toolKey{source: entry.source, name: entry.name}
		if prev, dup := seen[key]; dup {
			t.Fatalf("duplicate registry entry %s.%s (first in %s, again in earlyTools)", entry.source, entry.name, prev)
		}
		seen[key] = "earlyTools"
		bySource[entry.source][entry.name] = struct{}{}
		gotEarlyOrder = append(gotEarlyOrder, entry.name)
	}
	if !slices.Equal(gotEarlyOrder, wantEarlyOrder) {
		t.Fatalf("earlyTools order = %v, want %v", gotEarlyOrder, wantEarlyOrder)
	}

	gotLateNames := make([]string, 0, len(lateTools))
	for _, entry := range lateTools {
		if entry.source != "native" && entry.source != "extension" {
			t.Fatalf("lateTools entry %q has unexpected source %q", entry.name, entry.source)
		}
		if entry.name == "" {
			t.Fatalf("lateTools contains empty name for source %q", entry.source)
		}
		if entry.configured == nil {
			t.Fatalf("lateTools entry %s.%s has nil configured callback", entry.source, entry.name)
		}
		key := toolKey{source: entry.source, name: entry.name}
		if prev, dup := seen[key]; dup {
			t.Fatalf("duplicate registry entry %s.%s (first in %s, again in lateTools)", entry.source, entry.name, prev)
		}
		seen[key] = "lateTools"
		bySource[entry.source][entry.name] = struct{}{}
		gotLateNames = append(gotLateNames, entry.name)
	}
	if !slices.Equal(gotLateNames, wantLateNames) {
		t.Fatalf("lateTools names = %v, want %v", gotLateNames, wantLateNames)
	}

	wantNative := make(map[string]struct{})
	for _, name := range sessionfs.NativeToolNames() {
		wantNative[name] = struct{}{}
	}
	if !maps.Equal(bySource["native"], wantNative) {
		t.Fatalf("native registry set = %v, want %v", slices.Sorted(maps.Keys(bySource["native"])), sessionfs.NativeToolNames())
	}

	wantExtension := make(map[string]struct{})
	for _, name := range sessionfs.ExtensionToolNames() {
		wantExtension[name] = struct{}{}
	}
	if !maps.Equal(bySource["extension"], wantExtension) {
		t.Fatalf("extension registry set = %v, want %v", slices.Sorted(maps.Keys(bySource["extension"])), sessionfs.ExtensionToolNames())
	}
}

func TestCatalogRegistryEachTypedFieldEnablesExactlyOneEntry(t *testing.T) {
	if anyToolConfigured(sessionfs.SessionConfig{}) {
		t.Fatal("anyToolConfigured(empty) = true, want false")
	}

	var allEntries []configuredTool
	for _, entry := range earlyTools {
		allEntries = append(allEntries, entry.configuredTool)
	}
	allEntries = append(allEntries, lateTools...)

	for _, entry := range allEntries {
		if entry.configured(sessionfs.SessionConfig{}) {
			t.Fatalf("entry %s.%s reports configured on empty SessionConfig", entry.source, entry.name)
		}
	}

	configType := reflect.TypeOf(sessionfs.SessionConfig{})
	type fieldInfo struct {
		index  int
		name   string
		source string
	}
	var fields []fieldInfo
	for index := 0; index < configType.NumField(); index++ {
		field := configType.Field(index)
		if field.Type.Kind() != reflect.Pointer || !strings.HasSuffix(field.Type.Elem().Name(), "Settings") {
			continue
		}
		switch {
		case strings.HasPrefix(field.Name, "Native"):
			fields = append(fields, fieldInfo{index: index, name: field.Name, source: "native"})
		case strings.HasPrefix(field.Name, "Extension"):
			fields = append(fields, fieldInfo{index: index, name: field.Name, source: "extension"})
		}
	}
	if len(fields) != len(allEntries) {
		t.Fatalf("SessionConfig has %d Native/Extension settings fields, registry has %d entries", len(fields), len(allEntries))
	}

	matchedEntryToField := make(map[string]string, len(fields))
	for _, info := range fields {
		configValue := reflect.New(configType).Elem()
		field := configValue.Field(info.index)
		field.Set(reflect.New(field.Type().Elem()))
		settings := configValue.Interface().(sessionfs.SessionConfig)

		if !anyToolConfigured(settings) {
			t.Errorf("anyToolConfigured(%s) = false, want true", info.name)
		}

		var matches []configuredTool
		for _, entry := range allEntries {
			if entry.configured(settings) {
				matches = append(matches, entry)
			}
		}
		if len(matches) != 1 {
			t.Errorf("field %s enables %d entries (%+v), want exactly 1", info.name, len(matches), matches)
			continue
		}
		if matches[0].source != info.source {
			t.Errorf("field %s enabled entry source %q, want %q", info.name, matches[0].source, info.source)
		}
		key := matches[0].source + "." + matches[0].name
		if prev, dup := matchedEntryToField[key]; dup {
			t.Errorf("fields %s and %s both enable registry entry %s", prev, info.name, key)
		}
		matchedEntryToField[key] = info.name
	}
}

func TestBuildEarlyToolsInjectedCallbacksOrderAndErrorPrecedence(t *testing.T) {
	t.Run("disabled entries invoke no callbacks and finish runs after definition assignment", func(t *testing.T) {
		var events []string
		entries := []earlyTool{
			{
				configuredTool: configuredTool{
					source:     "native",
					name:       "disabled_first",
					configured: func(sessionfs.SessionConfig) bool { return false },
				},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "disabled_first.definition")
					return tools.Definition{}, nil
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "disabled_first.build")
					return tools.Tool{}, nil
				},
				finish: func(_ earlyBuildContext, tool tools.Tool) tools.Tool {
					events = append(events, "disabled_first.finish")
					return tool
				},
			},
			{
				configuredTool: configuredTool{
					source:     "native",
					name:       "first_enabled",
					configured: func(sessionfs.SessionConfig) bool { return true },
				},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "first.definition")
					return tools.Definition{ID: "native.first", Source: "native", Name: "first", Description: "base"}, nil
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "first.build")
					return tools.Tool{}, nil
				},
				finish: func(_ earlyBuildContext, tool tools.Tool) tools.Tool {
					events = append(events, "first.finish:"+tool.Definition.Description)
					tool.Definition.Description += "+finished"
					return tool
				},
			},
			{
				configuredTool: configuredTool{
					source:     "native",
					name:       "disabled_middle",
					configured: func(sessionfs.SessionConfig) bool { return false },
				},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "disabled_middle.definition")
					return tools.Definition{}, nil
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "disabled_middle.build")
					return tools.Tool{}, nil
				},
			},
			{
				configuredTool: configuredTool{
					source:     "extension",
					name:       "second_enabled",
					configured: func(sessionfs.SessionConfig) bool { return true },
				},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "second.definition")
					return tools.Definition{ID: "extension.second", Source: "extension", Name: "second", Description: "ext"}, nil
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "second.build")
					return tools.Tool{}, nil
				},
			},
		}

		built, err := buildEarlyTools(earlyBuildContext{config: sessionfs.SessionConfig{SettingPath: "setting.json"}}, entries, nil)
		if err != nil {
			t.Fatalf("buildEarlyTools() error = %v", err)
		}
		wantEvents := []string{
			"first.definition",
			"first.build",
			"first.finish:base",
			"second.definition",
			"second.build",
		}
		if !slices.Equal(events, wantEvents) {
			t.Fatalf("callback events = %v, want %v", events, wantEvents)
		}
		if len(built) != 2 {
			t.Fatalf("len(built) = %d, want 2", len(built))
		}
		if built[0].Definition.Name != "first" || built[0].Definition.Description != "base+finished" {
			t.Fatalf("built[0].Definition = %+v", built[0].Definition)
		}
		if built[1].Definition.Name != "second" || built[1].Definition.Description != "ext" {
			t.Fatalf("built[1].Definition = %+v", built[1].Definition)
		}
	})

	t.Run("definition error returns unwrapped and stops before build and later entries", func(t *testing.T) {
		var events []string
		defErr := errors.New("raw definition error")
		entries := []earlyTool{
			{
				configuredTool: configuredTool{source: "native", name: "failing_def", configured: func(sessionfs.SessionConfig) bool { return true }},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "failing_def.definition")
					return tools.Definition{}, defErr
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "failing_def.build")
					return tools.Tool{}, nil
				},
				finish: func(_ earlyBuildContext, tool tools.Tool) tools.Tool {
					events = append(events, "failing_def.finish")
					return tool
				},
			},
			{
				configuredTool: configuredTool{source: "native", name: "later", configured: func(sessionfs.SessionConfig) bool { return true }},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "later.definition")
					return tools.Definition{}, nil
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "later.build")
					return tools.Tool{}, nil
				},
			},
		}

		_, err := buildEarlyTools(earlyBuildContext{config: sessionfs.SessionConfig{SettingPath: "setting.json"}}, entries, nil)
		if !errors.Is(err, defErr) || err.Error() != defErr.Error() {
			t.Fatalf("err = %v, want exact unwrapped %v", err, defErr)
		}
		if !slices.Equal(events, []string{"failing_def.definition"}) {
			t.Fatalf("events = %v, want only failing_def.definition", events)
		}
	})

	t.Run("build error wraps once as ConfigError and skips finish and later entries", func(t *testing.T) {
		var events []string
		buildErr := errors.New("bad constructor state")
		entries := []earlyTool{
			{
				configuredTool: configuredTool{source: "native", name: "failing_build", configured: func(sessionfs.SessionConfig) bool { return true }},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "failing_build.definition")
					return tools.Definition{Name: "failing_build"}, nil
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "failing_build.build")
					return tools.Tool{}, buildErr
				},
				finish: func(_ earlyBuildContext, tool tools.Tool) tools.Tool {
					events = append(events, "failing_build.finish")
					return tool
				},
			},
			{
				configuredTool: configuredTool{source: "native", name: "later", configured: func(sessionfs.SessionConfig) bool { return true }},
				definition: func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
					events = append(events, "later.definition")
					return tools.Definition{}, errors.New("later definition error")
				},
				build: func(earlyBuildContext) (tools.Tool, error) {
					events = append(events, "later.build")
					return tools.Tool{}, nil
				},
			},
		}

		_, err := buildEarlyTools(earlyBuildContext{config: sessionfs.SessionConfig{SettingPath: "cfg/setting.json"}}, entries, nil)
		var cfgErr *sessionfs.ConfigError
		if !errors.As(err, &cfgErr) {
			t.Fatalf("err = %T (%v), want *sessionfs.ConfigError", err, err)
		}
		want := "cfg/setting.json: bad constructor state"
		if cfgErr.Error() != want || strings.Count(cfgErr.Error(), "cfg/setting.json:") != 1 {
			t.Fatalf("ConfigError = %q, want single wrap %q", cfgErr.Error(), want)
		}
		wantEvents := []string{"failing_build.definition", "failing_build.build"}
		if !slices.Equal(events, wantEvents) {
			t.Fatalf("events = %v, want %v", events, wantEvents)
		}
	})
}
