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
	// defaultAgentDirs are the default tools.native.subagent agent directories,
	// defaultSubagentAgentDirs(location.Root).
	defaultAgentDirs []string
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
	toolSection("extension", "lsp",
		func(c *SessionConfig) **NativeLSPSettings { return &c.ExtensionLSP },
		func(in toolSettingsInput) (*NativeLSPSettings, error) {
			return normalizeExtensionLSPSettings(in.setting, in.pathBase, in.settingPath)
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
			return normalizeNativeSubagentSettingsWithDefaults(in.setting, in.settingPath, in.workingDir, in.toolStorageDir, in.defaultAgentDirs)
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
	toolSection("extension", "profile_transcript",
		func(c *SessionConfig) **ExtensionProfileTranscriptSettings { return &c.ExtensionProfileTranscript },
		func(in toolSettingsInput) (*ExtensionProfileTranscriptSettings, error) {
			return normalizeExtensionProfileTranscriptSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("extension", "profile_info",
		func(c *SessionConfig) **ExtensionProfileInfoSettings { return &c.ExtensionProfileInfo },
		func(in toolSettingsInput) (*ExtensionProfileInfoSettings, error) {
			return normalizeExtensionProfileInfoSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("extension", "profile_action",
		func(c *SessionConfig) **ExtensionProfileActionSettings { return &c.ExtensionProfileAction },
		func(in toolSettingsInput) (*ExtensionProfileActionSettings, error) {
			return normalizeExtensionProfileActionSettings(in.setting, in.settingPath, in.filePolicy)
		},
	),
	toolSection("extension", "profile_edit",
		func(c *SessionConfig) **ExtensionProfileEditSettings { return &c.ExtensionProfileEdit },
		func(in toolSettingsInput) (*ExtensionProfileEditSettings, error) {
			return normalizeExtensionProfileEditSettings(in.setting, in.settingPath)
		},
	),
	toolSection("native", "load_tool",
		func(c *SessionConfig) **NativeLoadToolSettings { return &c.NativeLoadTool },
		func(in toolSettingsInput) (*NativeLoadToolSettings, error) {
			return normalizeNativeLoadToolSettings(in.setting, in.settingPath)
		},
	),
	toolSection("native", "turn_summary",
		func(c *SessionConfig) **NativeTurnSummarySettings { return &c.NativeTurnSummary },
		func(in toolSettingsInput) (*NativeTurnSummarySettings, error) {
			return normalizeNativeTurnSummarySettings(in.setting, in.settingPath)
		},
	),
}

// loadEarlyToolSettings runs every entry in order into a provisional config and
// returns the first error unchanged (no wrapping, no extra text).
func loadEarlyToolSettings(in toolSettingsInput) (SessionConfig, error) {
	return loadToolSettingsWith(in, earlyToolSettings)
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
