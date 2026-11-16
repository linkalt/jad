package sessionfs

import "encoding/json"

// toolSettingsInput holds what the early tool-settings loaders read, computed once just
// before the loop. All inputs are pure path/string copies or already-parsed values.
type toolSettingsInput struct {
	setting        map[string]json.RawMessage
	settingPath    string
	pathBase       string // location.Root.pathBase()
	workingDir     string // cwd
	stateDir       string // location.StateDir()
	toolStorageDir string // storagePaths.ToolStorage
	envFileBase    string
	filePolicy     NativePathPolicy // session_files.paths
	caller         MessageCaller    // messageCallerOf(location)
}

type toolSettingsLoader struct {
	namespace, name string                                        // "native"/"extension", accepted name
	load            func(toolSettingsInput, *SessionConfig) error // parse, then set exactly one field
	keep            func(dst, src *SessionConfig)                 // copy that same field
}

// toolSection binds load and keep to one field accessor, so they cannot drift apart.
func toolSection[T any](
	namespace, name string,
	field func(*SessionConfig) **T,
	parse func(toolSettingsInput) (*T, error),
) toolSettingsLoader {
	return toolSettingsLoader{
		namespace: namespace,
		name:      name,
		load: func(in toolSettingsInput, cfg *SessionConfig) error {
			value, err := parse(in)
			if err != nil {
				return err
			}
			*field(cfg) = value
			return nil
		},
		keep: func(dst, src *SessionConfig) {
			*field(dst) = *field(src)
		},
	}
}

// earlyToolSettings holds the 19 pre-sandbox tool-settings sections in their exact parse order.
var earlyToolSettings = []toolSettingsLoader{
	toolSection("native", "read_image",
		func(c *SessionConfig) **NativeReadImageSettings { return &c.NativeReadImage },
		func(in toolSettingsInput) (*NativeReadImageSettings, error) {
			return normalizeNativeReadImageSettings(in.setting, in.pathBase, in.settingPath)
		},
	),
	toolSection("native", "lsp",
		func(c *SessionConfig) **NativeLSPSettings { return &c.NativeLSP },
		func(in toolSettingsInput) (*NativeLSPSettings, error) {
			return normalizeNativeLSPSettings(in.setting, in.pathBase, in.settingPath)
		},
	),
	toolSection("extension", "web_search",
		func(c *SessionConfig) **ExtensionWebSearchSettings { return &c.ExtensionWebSearch },
		func(in toolSettingsInput) (*ExtensionWebSearchSettings, error) {
			return normalizeExtensionWebSearchSettings(in.setting, in.settingPath)
		},
	),
	toolSection("native", "exec",
		func(c *SessionConfig) **NativeExecSettings { return &c.NativeExec },
		func(in toolSettingsInput) (*NativeExecSettings, error) {
			return normalizeNativeExecSettings(in.setting, in.pathBase, in.settingPath, in.workingDir, in.stateDir, in.toolStorageDir, in.envFileBase)
		},
	),
	toolSection("native", "task",
		func(c *SessionConfig) **NativeTaskSettings { return &c.NativeTask },
		func(in toolSettingsInput) (*NativeTaskSettings, error) {
			return normalizeNativeTaskSettings(in.setting, in.settingPath, in.workingDir, in.toolStorageDir)
		},
	),
	toolSection("native", "code_context",
		func(c *SessionConfig) **NativeCodeContextSettings { return &c.NativeCodeContext },
		func(in toolSettingsInput) (*NativeCodeContextSettings, error) {
			return normalizeNativeCodeContextSettings(in.setting, in.pathBase, in.settingPath, in.workingDir, in.toolStorageDir)
		},
	),
	toolSection("native", "records",
		func(c *SessionConfig) **NativeRecordsSettings { return &c.NativeRecords },
		func(in toolSettingsInput) (*NativeRecordsSettings, error) {
			return normalizeNativeRecordsSettings(in.setting, in.settingPath, in.workingDir, in.toolStorageDir)
		},
	),
	toolSection("native", "request_draft",
		func(c *SessionConfig) **NativeRequestDraftSettings { return &c.NativeRequestDraft },
		func(in toolSettingsInput) (*NativeRequestDraftSettings, error) {
			return normalizeNativeRequestDraftSettings(in.setting, in.settingPath)
		},
	),
	toolSection("native", "skill",
		func(c *SessionConfig) **NativeSkillSettings { return &c.NativeSkill },
		func(in toolSettingsInput) (*NativeSkillSettings, error) {
			return normalizeNativeSkillSettings(in.setting, in.settingPath)
		},
	),
	toolSection("extension", "decide_systemone",
		func(c *SessionConfig) **ExtensionDecideSystemoneSettings { return &c.ExtensionDecideSystemone },
		func(in toolSettingsInput) (*ExtensionDecideSystemoneSettings, error) {
			return normalizeExtensionDecideSystemoneSettings(in.setting, in.settingPath)
		},
	),
	toolSection("native", "subagent",
		func(c *SessionConfig) **NativeSubagentSettings { return &c.NativeSubagent },
		func(in toolSettingsInput) (*NativeSubagentSettings, error) {
			return normalizeNativeSubagentSettings(in.setting, in.settingPath, in.workingDir, in.toolStorageDir)
		},
	),
	toolSection("native", "profile_message",
		func(c *SessionConfig) **NativeProfileMessageSettings { return &c.NativeProfileMessage },
		func(in toolSettingsInput) (*NativeProfileMessageSettings, error) {
			return normalizeNativeProfileMessageSettings(in.setting, in.settingPath, in.caller)
		},
	),
	toolSection("native", "tool_smith",
		func(c *SessionConfig) **NativeToolSmithSettings { return &c.NativeToolSmith },
		func(in toolSettingsInput) (*NativeToolSmithSettings, error) {
			return normalizeNativeToolSmithSettings(in.setting, in.pathBase, in.settingPath, in.workingDir, in.stateDir, in.toolStorageDir, in.envFileBase)
		},
	),
	toolSection("native", "transcript",
		func(c *SessionConfig) **NativeTranscriptSettings { return &c.NativeTranscript },
		func(in toolSettingsInput) (*NativeTranscriptSettings, error) {
			return normalizeNativeTranscriptSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("native", "transcripts",
		func(c *SessionConfig) **NativeTranscriptsSettings { return &c.NativeTranscripts },
		func(in toolSettingsInput) (*NativeTranscriptsSettings, error) {
			return normalizeNativeTranscriptsSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("extension", "transcript",
		func(c *SessionConfig) **NativeTranscriptSettings { return &c.ExtensionTranscript },
		func(in toolSettingsInput) (*NativeTranscriptSettings, error) {
			return normalizeExtensionTranscriptSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("extension", "transcripts",
		func(c *SessionConfig) **NativeTranscriptsSettings { return &c.ExtensionTranscripts },
		func(in toolSettingsInput) (*NativeTranscriptsSettings, error) {
			return normalizeExtensionTranscriptsSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("native", "profile",
		func(c *SessionConfig) **NativeProfileSettings { return &c.NativeProfile },
		func(in toolSettingsInput) (*NativeProfileSettings, error) {
			return normalizeNativeProfileSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("native", "load_tool",
		func(c *SessionConfig) **NativeLoadToolSettings { return &c.NativeLoadTool },
		func(in toolSettingsInput) (*NativeLoadToolSettings, error) {
			return normalizeNativeLoadToolSettings(in.setting, in.settingPath)
		},
	),
}

// loadEarlyToolSettings runs every entry in order into a provisional config and
// returns the first error unchanged (no wrapping, no extra text).
func loadEarlyToolSettings(in toolSettingsInput) (SessionConfig, error) {
	cfg, err := loadToolSettingsWith(in, earlyToolSettings)
	if err != nil {
		return SessionConfig{}, err
	}
	if err := rejectNativeAndExtensionForms(cfg, in.settingPath); err != nil {
		return SessionConfig{}, err
	}
	return cfg, nil
}

// rejectNativeAndExtensionForms refuses a tool configured both as tools.native.<name> and as
// tools.extension.<name>: both define the tool <name>, so the catalog could not hold both. It runs
// once, on the settings after the toolsets are composed, so two toolsets that each bring one
// form are caught here too.
func rejectNativeAndExtensionForms(cfg SessionConfig, settingPath string) error {
	for _, form := range []struct {
		name              string
		native, extension bool
	}{
		{"transcript", cfg.NativeTranscript != nil, cfg.ExtensionTranscript != nil},
		{"transcripts", cfg.NativeTranscripts != nil, cfg.ExtensionTranscripts != nil},
	} {
		if form.native && form.extension {
			return configError("%s: tools.native.%s and tools.extension.%s are both set; configure one of them (both define the tool %s)", settingPath, form.name, form.name, form.name)
		}
	}
	return nil
}

func loadToolSettingsWith(in toolSettingsInput, loaders []toolSettingsLoader) (SessionConfig, error) {
	var cfg SessionConfig
	for _, entry := range loaders {
		if err := entry.load(in, &cfg); err != nil {
			return SessionConfig{}, err
		}
	}
	return cfg, nil
}

// keepEarlyToolSettings copies the 19 fields from the provisional config into the result.
func keepEarlyToolSettings(dst, src *SessionConfig) {
	for _, entry := range earlyToolSettings {
		entry.keep(dst, src)
	}
}
