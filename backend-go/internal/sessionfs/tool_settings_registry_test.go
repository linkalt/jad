package sessionfs

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// registryExpectedEntry is one early tool-settings section with the SessionConfig field its
// entry must set. The order is the parse order (and so the error precedence): it is written
// out literally and must not be derived from the table.
type registryExpectedEntry struct {
	namespace, name, field string
}

var registryExpectedEntries = []registryExpectedEntry{
	{"native", "read_image", "NativeReadImage"},
	{"extension", "lsp", "ExtensionLSP"},
	{"extension", "web_search", "ExtensionWebSearch"},
	{"native", "exec", "NativeExec"},
	{"native", "task", "NativeTask"},
	{"native", "code_context", "NativeCodeContext"},
	{"native", "records", "NativeRecords"},
	{"native", "request_draft", "NativeRequestDraft"},
	{"native", "skill", "NativeSkill"},
	{"extension", "decide_systemone", "ExtensionDecideSystemone"},
	{"native", "subagent", "NativeSubagent"},
	{"native", "profile_message", "NativeProfileMessage"},
	{"native", "tool_smith", "NativeToolSmith"},
	{"extension", "transcript", "ExtensionTranscript"},
	{"extension", "transcripts", "ExtensionTranscripts"},
	{"extension", "profile_transcript", "ExtensionProfileTranscript"},
	{"extension", "profile_info", "ExtensionProfileInfo"},
	{"extension", "profile_action", "ExtensionProfileAction"},
	{"extension", "profile_edit", "ExtensionProfileEdit"},
	{"native", "load_tool", "NativeLoadTool"},
	{"native", "turn_summary", "NativeTurnSummary"},
}

// isToolSettingsPointer reports whether a SessionConfig field is a pointer to one tool's
// settings struct: *Native…Settings or *Extension…Settings.
func isToolSettingsPointer(field reflect.StructField) bool {
	if field.Type.Kind() != reflect.Pointer || field.Type.Elem().Kind() != reflect.Struct {
		return false
	}
	name := field.Type.Elem().Name()
	return strings.HasSuffix(name, "Settings") &&
		(strings.HasPrefix(name, "Native") || strings.HasPrefix(name, "Extension"))
}

// toolSettingsPointerFields lists the tool-settings pointer fields of SessionConfig that the
// early table must cover: all of them except NativeAsync, which stays an explicit stage.
func toolSettingsPointerFields() []string {
	var fields []string
	configType := reflect.TypeOf(SessionConfig{})
	for i := range configType.NumField() {
		field := configType.Field(i)
		if isToolSettingsPointer(field) && field.Name != "NativeAsync" {
			fields = append(fields, field.Name)
		}
	}
	return fields
}

// setToolSettingsPointers returns a config whose every tool-settings pointer field is set
// to a distinct non-nil value.
func setToolSettingsPointers() SessionConfig {
	var cfg SessionConfig
	value := reflect.ValueOf(&cfg).Elem()
	for i := range value.NumField() {
		if isToolSettingsPointer(value.Type().Field(i)) {
			value.Field(i).Set(reflect.New(value.Type().Field(i).Type.Elem()))
		}
	}
	return cfg
}

// nonNilToolSettingsFields lists the tool-settings pointer fields of cfg that are set.
func nonNilToolSettingsFields(cfg SessionConfig) []string {
	var fields []string
	value := reflect.ValueOf(cfg)
	for i := range value.NumField() {
		if isToolSettingsPointer(value.Type().Field(i)) && !value.Field(i).IsNil() {
			fields = append(fields, value.Type().Field(i).Name)
		}
	}
	return fields
}

// requireExpectedEntryCount stops a test early, instead of indexing past the literal list,
// when the table gained or lost an entry.
func requireExpectedEntryCount(t *testing.T) {
	t.Helper()
	if len(earlyToolSettings) != len(registryExpectedEntries) {
		t.Fatalf("len(earlyToolSettings) = %d, want %d", len(earlyToolSettings), len(registryExpectedEntries))
	}
}

func TestEarlyToolSettingsOrderAndUniqueness(t *testing.T) {
	t.Parallel()
	requireExpectedEntryCount(t)
	seen := make(map[string]bool, len(earlyToolSettings))
	for i, entry := range earlyToolSettings {
		want := registryExpectedEntries[i]
		if entry.namespace != want.namespace || entry.name != want.name {
			t.Errorf("entry %d = %s.%s, want %s.%s", i, entry.namespace, entry.name, want.namespace, want.name)
		}
		key := entry.namespace + "." + entry.name
		if seen[key] {
			t.Errorf("entry %s appears more than once", key)
		}
		seen[key] = true
		if entry.load == nil || entry.keep == nil {
			t.Errorf("entry %s has a nil load or keep", key)
		}
	}
}

func TestEarlyToolSettingsCoverAcceptedToolNames(t *testing.T) {
	t.Parallel()
	// The public name lists keep their own order on purpose, so they are compared as sets.
	// async is the one accepted tool that stays an explicit stage after applySandbox.
	native := map[string]bool{"async": true}
	extension := map[string]bool{}
	for _, entry := range earlyToolSettings {
		var names map[string]bool
		switch entry.namespace {
		case "native":
			names = native
		case "extension":
			names = extension
		default:
			t.Fatalf("entry %s has unknown namespace %q", entry.name, entry.namespace)
		}
		names[entry.name] = true
	}
	assertNameSet(t, "native", native, NativeToolNames())
	assertNameSet(t, "extension", extension, ExtensionToolNames())
}

func assertNameSet(t *testing.T, namespace string, got map[string]bool, want []string) {
	t.Helper()
	wantSet := make(map[string]bool, len(want))
	for _, name := range want {
		wantSet[name] = true
		if !got[name] {
			t.Errorf("%s tool %q is accepted by tool_shape.go but has no early table entry (and is not async)", namespace, name)
		}
	}
	for name := range got {
		if !wantSet[name] {
			t.Errorf("%s table entry %q is not an accepted tool name", namespace, name)
		}
	}
}

func TestEarlyToolSettingsKeepSetsExactlyOneField(t *testing.T) {
	t.Parallel()
	requireExpectedEntryCount(t)
	src := setToolSettingsPointers()
	covered := map[string]int{}
	for i, entry := range earlyToolSettings {
		var dst SessionConfig
		entry.keep(&dst, &src)
		got := nonNilToolSettingsFields(dst)
		want := registryExpectedEntries[i].field
		if !slices.Equal(got, []string{want}) {
			t.Errorf("%s.%s keep set %v, want exactly [%s]", entry.namespace, entry.name, got, want)
			continue
		}
		if reflect.ValueOf(dst).FieldByName(want).Pointer() != reflect.ValueOf(src).FieldByName(want).Pointer() {
			t.Errorf("%s.%s keep did not copy the source pointer of %s", entry.namespace, entry.name, want)
		}
		covered[want]++
	}
	configFields := toolSettingsPointerFields()
	for _, field := range configFields {
		if covered[field] != 1 {
			t.Errorf("SessionConfig.%s is covered by %d early table entries, want exactly 1 (add or fix a toolSection entry in earlyToolSettings)", field, covered[field])
		}
	}
	for field, count := range covered {
		if !slices.Contains(configFields, field) {
			t.Errorf("table covers %s (%d times), which is not a tool-settings pointer field of SessionConfig", field, count)
		}
	}
}

func TestEarlyToolSettingsLoadSetsExactlyOneField(t *testing.T) {
	t.Parallel()
	requireExpectedEntryCount(t)
	native, extension := minimalValidEarlySections()
	// Each entry loads alone here, so the extension transcript forms can sit beside the native ones;
	// minimalValidEarlySections leaves them out because a whole load refuses both forms of one tool.
	extension["transcript"] = json.RawMessage(`{}`)
	extension["transcripts"] = json.RawMessage(`{}`)
	extension["profile_info"] = json.RawMessage(`{}`)
	extension["profile_action"] = json.RawMessage(`{}`)
	extension["profile_edit"] = json.RawMessage(`{}`)
	raw := marshalToolsetSections(t, native, extension)
	dir := t.TempDir()
	in := toolSettingsInput{
		setting:        map[string]json.RawMessage{"tools": json.RawMessage(raw)},
		settingPath:    "registry_test.json",
		pathBase:       dir,
		workingDir:     dir,
		stateDir:       dir + "/state",
		toolStorageDir: dir + "/storage",
	}
	for i, entry := range earlyToolSettings {
		var cfg SessionConfig
		if err := entry.load(in, &cfg); err != nil {
			t.Fatalf("%s.%s load: %v", entry.namespace, entry.name, err)
		}
		want := registryExpectedEntries[i].field
		if got := nonNilToolSettingsFields(cfg); !slices.Equal(got, []string{want}) {
			t.Errorf("%s.%s load set %v, want exactly [%s]", entry.namespace, entry.name, got, want)
		}
	}
}

func TestLoadToolSettingsWithInjectedLoaders(t *testing.T) {
	t.Parallel()
	errBoom := errors.New("boom from the second loader")
	newLoader := func(calls *[]string, name string, err error, set func(*SessionConfig)) toolSettingsLoader {
		return toolSettingsLoader{
			namespace: "native",
			name:      name,
			load: func(_ toolSettingsInput, cfg *SessionConfig) error {
				*calls = append(*calls, name)
				if err != nil {
					return err
				}
				set(cfg)
				return nil
			},
			keep: func(_, _ *SessionConfig) {},
		}
	}

	t.Run("calls every loader in order and returns the filled config", func(t *testing.T) {
		t.Parallel()
		var calls []string
		loaders := []toolSettingsLoader{
			newLoader(&calls, "first", nil, func(c *SessionConfig) { c.NativeExec = &NativeExecSettings{} }),
			newLoader(&calls, "second", nil, func(c *SessionConfig) { c.NativeTask = &NativeTaskSettings{} }),
			newLoader(&calls, "third", nil, func(c *SessionConfig) { c.NativeRecords = &NativeRecordsSettings{} }),
		}
		cfg, err := loadToolSettingsWith(toolSettingsInput{}, loaders)
		if err != nil {
			t.Fatalf("loadToolSettingsWith: %v", err)
		}
		if want := []string{"first", "second", "third"}; !slices.Equal(calls, want) {
			t.Errorf("calls = %v, want %v", calls, want)
		}
		if got, want := nonNilToolSettingsFields(cfg), []string{"NativeExec", "NativeTask", "NativeRecords"}; !slices.Equal(got, want) {
			t.Errorf("set fields = %v, want %v", got, want)
		}
	})

	t.Run("stops at the first error, returns it unchanged and never calls later loaders", func(t *testing.T) {
		t.Parallel()
		var calls []string
		loaders := []toolSettingsLoader{
			newLoader(&calls, "first", nil, func(c *SessionConfig) { c.NativeExec = &NativeExecSettings{} }),
			newLoader(&calls, "second", errBoom, nil),
			newLoader(&calls, "third", errors.New("must not run"), nil),
		}
		cfg, err := loadToolSettingsWith(toolSettingsInput{}, loaders)
		if err != errBoom {
			t.Fatalf("error = %v (%p), want the same value %v (%p)", err, err, errBoom, errBoom)
		}
		if !errors.Is(err, errBoom) || err.Error() != "boom from the second loader" {
			t.Errorf("error = %q, want the unchanged text", err.Error())
		}
		if want := []string{"first", "second"}; !slices.Equal(calls, want) {
			t.Errorf("calls = %v, want %v (the third loader must not run)", calls, want)
		}
		if !reflect.DeepEqual(cfg, SessionConfig{}) {
			t.Errorf("config on error = %+v, want the zero SessionConfig", cfg)
		}
	})

	t.Run("an empty loader list gives the zero config", func(t *testing.T) {
		t.Parallel()
		cfg, err := loadToolSettingsWith(toolSettingsInput{}, nil)
		if err != nil || !reflect.DeepEqual(cfg, SessionConfig{}) {
			t.Errorf("got (%+v, %v), want the zero config and no error", cfg, err)
		}
	})
}
