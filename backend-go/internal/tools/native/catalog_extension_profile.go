package native

import (
	"fmt"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// The profile tools (tools.extension.profile_info|profile_action|profile_edit|profile_list): extension
// tools, so a profile can make them lazy through load_tool.
const (
	extensionProfileInfoToolID   = "extension.profile_info"
	extensionProfileActionToolID = "extension.profile_action"
	extensionProfileEditToolID   = "extension.profile_edit"
)

// buildExtensionProfiles builds the configured profile tools for the late section. Each tool is bound
// to the lazy set, gated and then hooked, the order buildExtensionTranscripts gives the transcript
// tools, so the copy appended to loaded (and from there to a child's pool) is already gated when the
// profile names it lazy.
func buildExtensionProfiles(config sessionfs.SessionConfig, definitions map[string]tools.Definition, messenger ProfileMessenger, lazy *tools.LazySet) ([]tools.Tool, error) {
	profiles, _ := messenger.(TranscriptProfiles)
	actions, _ := messenger.(ProfileActions)
	inspector, _ := messenger.(ProfileInspector)
	callers, _ := messenger.(ProfileCallerChecker)
	lister, _ := messenger.(ProfileLister)
	var built []tools.Tool
	if config.ExtensionProfileInfo != nil {
		definition, err := requireDefinition(config, definitions, "extension", "profile_info", extensionProfileInfoToolID, profileInfoInputSchema)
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
		settings := *config.ExtensionProfileInfo
		settings.Remotes = remoteNames
		tool, err := NewProfileInfoTool(settings, inspector, callers, remoteNames, remotes)
		if err != nil {
			return nil, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: tools.extension.profile_info: %v", config.SettingPath, err)}
		}
		tool.Definition = definition
		built = append(built, tool)
	}
	if config.ExtensionProfileAction != nil {
		definition, err := requireDefinition(config, definitions, "extension", "profile_action", extensionProfileActionToolID, profileActionInputSchema)
		if err != nil {
			return nil, err
		}
		definition, err = applyToolDescriptionParams(config, definition)
		if err != nil {
			return nil, err
		}
		tool, err := NewProfileActionTool(*config.ExtensionProfileAction, profiles, actions)
		if err != nil {
			return nil, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: tools.extension.profile_action: %v", config.SettingPath, err)}
		}
		tool.Definition = definition
		built = append(built, tool)
	}
	if config.ExtensionProfileEdit != nil {
		definition, err := requireDefinition(config, definitions, "extension", "profile_edit", extensionProfileEditToolID, profileEditInputSchema)
		if err != nil {
			return nil, err
		}
		definition, err = applyToolDescriptionParams(config, definition)
		if err != nil {
			return nil, err
		}
		tool, err := NewProfileEditTool(actions)
		if err != nil {
			return nil, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: tools.extension.profile_edit: %v", config.SettingPath, err)}
		}
		tool.Definition = definition
		built = append(built, tool)
	}
	if config.ExtensionProfileList != nil {
		definition, err := requireDefinition(config, definitions, "extension", "profile_list", extensionProfileListToolID, profileListInputSchema)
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
		tool, err := NewProfileListTool(lister, callers, remoteNames, remotes)
		if err != nil {
			return nil, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: tools.extension.profile_list: %v", config.SettingPath, err)}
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
