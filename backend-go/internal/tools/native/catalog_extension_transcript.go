package native

import (
	"fmt"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// The profile_transcript and transcripts tools (tools.extension.profile_transcript|transcripts):
// extension tools built on the transcript implementation of this package (its settings, constructors
// and input schemas), so a profile can make them lazy through load_tool.
const extensionTranscriptsToolID = "extension.transcripts"

// buildExtensionTranscripts builds the configured profile_transcript and transcripts tools for the late
// section, with the messenger, sub-agent and own-transcript dependencies. Each tool is bound to the
// lazy set, gated and then hooked, the order buildNativeTools gives the early tools, so the copy
// appended to loaded (and from there to a child's pool) is already gated when the profile names it lazy.
func buildExtensionTranscripts(config sessionfs.SessionConfig, definitions map[string]tools.Definition, messenger ProfileMessenger, runs *SubagentManager, lazy *tools.LazySet) ([]tools.Tool, error) {
	own := TranscriptFiles{Messages: config.StoragePaths.Messages, Backup: config.StoragePaths.MessagesBackup}
	profiles, _ := messenger.(TranscriptProfiles)
	var built []tools.Tool
	if config.ExtensionProfileTranscript != nil {
		definition, err := requireDefinition(config, definitions, "extension", "profile_transcript", extensionProfileTranscriptToolID, profileTranscriptInputSchema)
		if err != nil {
			return nil, err
		}
		definition, err = applyToolDescriptionParams(config, definition)
		if err != nil {
			return nil, err
		}
		remotes, remoteNames, err := remoteDirectory(config, messenger)
		if err != nil {
			return nil, err
		}
		settings := *config.ExtensionProfileTranscript
		settings.Remotes = remoteNames
		subagentDir := ""
		if config.NativeSubagent != nil {
			subagentDir = config.NativeSubagent.StorageDir
		}
		tool, err := newProfileTranscriptToolWithRuns(settings, own, profiles, remoteReader{names: settings.Remotes, directory: remotes}, false, subagentDir, runs)
		if err != nil {
			return nil, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: tools.extension.profile_transcript: %v", config.SettingPath, err)}
		}
		tool.Definition = definition
		built = append(built, tool)
	}
	if config.ExtensionTranscripts != nil {
		definition, err := requireDefinition(config, definitions, "extension", "transcripts", extensionTranscriptsToolID, transcriptsInputSchema)
		if err != nil {
			return nil, err
		}
		definition, err = applyToolDescriptionParams(config, definition)
		if err != nil {
			return nil, err
		}
		sessions, _ := messenger.(TranscriptSessions)
		remotes, remoteNames, err := remoteDirectory(config, messenger)
		if err != nil {
			return nil, err
		}
		settings := *config.ExtensionTranscripts
		settings.Remotes = remoteNames
		tool, err := NewTranscriptsToolWithRemotes(settings, own, profiles, sessions, runs, remotes)
		if err != nil {
			return nil, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: tools.extension.transcripts: %v", config.SettingPath, err)}
		}
		tool.Definition = definition
		built = append(built, tool)
	}
	for index, tool := range built {
		lazy.Bind([]tools.Tool{tool})
		tool = gateLazy(tool, lazy)
		built[index] = WithToolEventHooks(tool, config.Hooks, config.Model.APIKeyEnv)
	}
	return built, nil
}
