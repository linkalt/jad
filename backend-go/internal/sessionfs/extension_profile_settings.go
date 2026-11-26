package sessionfs

import (
	"encoding/json"
	"strings"
)

const (
	defaultExtensionProfileInfoResponseBytes int64 = 16_384
	minExtensionProfileInfoResponseBytes     int64 = 1_024
	maxExtensionProfileInfoResponseBytes     int64 = maxInternalJSONFileBytes
)

// The keys of the three profile tools under tools.extension. profile_action and profile_edit have
// none: an empty section turns them on. Who may be reached is the target's access, not a tool key.
var (
	extensionProfileInfoKeys = []string{"response_max_bytes"}
	// extensionProfileInfoRetiredKeys are the keys profile_info lost: the listings are gone and a
	// sub-agent never uses the tool. A file that still sets one is refused by name (removedReachKeys,
	// the own-toolset rule); none is ever read or ignored.
	extensionProfileInfoRetiredKeys = []string{"max_entries", "scan_max_entries", "allow_children"}
	extensionProfileActionKeys      = []string{}
	extensionProfileEditKeys        = []string{}
	extensionProfileListKeys        = []string{}
)

// ExtensionProfileInfoSettings holds the settings of extension.profile_info, the read-only
// inspection of one profile. Its one key is the response size limit.
// A nil pointer in SessionConfig means the tool is not configured.
type ExtensionProfileInfoSettings struct {
	// Policy is the read path rules (session_files.paths): a listed transcript they deny is
	// left out.
	Policy NativePathPolicy
	// ResponseMaxBytes is the largest result: a larger one is refused with too_large and never cut.
	ResponseMaxBytes int64
	// Remotes: see NativeTranscriptSettings. The summary of a remote profile is read through
	// the remote API.
	Remotes []string `json:"-"`
	// HidePaths leaves file paths out of every result; the remote API sets it. It is not a key.
	HidePaths bool
}

// ExtensionProfileActionSettings holds the settings of extension.profile_action (compact and reset
// of another local profile; the target's access decides who may). A nil pointer in SessionConfig means the tool is not configured.
type ExtensionProfileActionSettings struct {
	// Policy is the read path rules (session_files.paths): the target's transcript must pass them.
	Policy NativePathPolicy
}

// ExtensionProfileEditSettings holds the settings of extension.profile_edit. It has no keys yet; a
// non-nil pointer means the tool is on.
type ExtensionProfileEditSettings struct{}

// ExtensionProfileListSettings holds the settings of extension.profile_list, the status listing of
// the profiles of a session. It has no keys: a non-nil pointer means the tool is on. Who may be
// listed is each profile's access, not a tool key.
type ExtensionProfileListSettings struct{}

// extensionProfileSection returns the raw tools.extension.<name> value and whether it exists.
func extensionProfileSection(setting map[string]json.RawMessage, settingPath, name string) (json.RawMessage, bool, error) {
	extensionRaw, exists, err := extensionEnvelope(setting, settingPath)
	if err != nil || !exists {
		return nil, false, err
	}
	extensionFields, err := decodeConfigObject(extensionRaw, settingPath+": tools.extension")
	if err != nil {
		return nil, false, err
	}
	raw, exists := extensionFields[name]
	return raw, exists, nil
}

// checkExtensionSectionKeys refuses every key of the section that is not one of allowed.
func checkExtensionSectionKeys(raw json.RawMessage, section, settingPath string, allowed []string) (map[string]json.RawMessage, error) {
	fields, err := decodeConfigObject(raw, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	for _, key := range keys {
		if err := rejectRemovedReachKey(settingPath, section, key); err != nil {
			return nil, err
		}
		if !containsString(allowed, key) {
			if len(allowed) == 0 {
				return nil, configError("%s: %s.%s is not supported; the section takes no keys, write {}", settingPath, section, key)
			}
			return nil, unsupportedToolKey(settingPath+": "+section, key, allowed, "")
		}
	}
	return fields, nil
}

// configuredBoolean is one boolean key of a section and where its value goes.
type configuredBoolean struct {
	name   string
	target *bool
}

// configuredBooleans reads the booleans of a section; an absent or null key keeps the value the
// target holds.
func configuredBooleans(fields map[string]json.RawMessage, settingPath, section string, booleans ...configuredBoolean) error {
	for _, boolean := range booleans {
		if value, has := fields[boolean.name]; has && strings.TrimSpace(string(value)) != "null" {
			if json.Unmarshal(value, boolean.target) != nil {
				return configError("%s: %s.%s must be a boolean", settingPath, section, boolean.name)
			}
		}
	}
	return nil
}

// normalizeExtensionProfileInfoSettings reads tools.extension.profile_info. It is nil when the key is absent.
func normalizeExtensionProfileInfoSettings(setting map[string]json.RawMessage, settingPath string, readPolicy NativePathPolicy) (*ExtensionProfileInfoSettings, error) {
	raw, exists, err := extensionProfileSection(setting, settingPath, "profile_info")
	if err != nil || !exists {
		return nil, err
	}
	const section = "tools.extension.profile_info"
	if err := rejectRetiredProfileInfoKeys(raw, section, settingPath); err != nil {
		return nil, err
	}
	fields, err := checkExtensionSectionKeys(raw, section, settingPath, extensionProfileInfoKeys)
	if err != nil {
		return nil, err
	}
	settings := &ExtensionProfileInfoSettings{Policy: readPolicy}
	if settings.ResponseMaxBytes, err = configuredInteger(fields, "response_max_bytes", defaultExtensionProfileInfoResponseBytes, minExtensionProfileInfoResponseBytes, maxExtensionProfileInfoResponseBytes, settingPath, section); err != nil {
		return nil, err
	}
	return settings, nil
}

// normalizeExtensionProfileActionSettings reads tools.extension.profile_action. It is nil when the key is absent.
func normalizeExtensionProfileActionSettings(setting map[string]json.RawMessage, settingPath string, readPolicy NativePathPolicy) (*ExtensionProfileActionSettings, error) {
	raw, exists, err := extensionProfileSection(setting, settingPath, "profile_action")
	if err != nil || !exists {
		return nil, err
	}
	const section = "tools.extension.profile_action"
	if _, err := checkExtensionSectionKeys(raw, section, settingPath, extensionProfileActionKeys); err != nil {
		return nil, err
	}
	return &ExtensionProfileActionSettings{Policy: readPolicy}, nil
}

// normalizeExtensionProfileEditSettings reads tools.extension.profile_edit. It is nil when the key is
// absent; the section takes no keys, so {} turns the tool on and any key is refused.
func normalizeExtensionProfileEditSettings(setting map[string]json.RawMessage, settingPath string) (*ExtensionProfileEditSettings, error) {
	raw, exists, err := extensionProfileSection(setting, settingPath, "profile_edit")
	if err != nil || !exists {
		return nil, err
	}
	if _, err := checkExtensionSectionKeys(raw, "tools.extension.profile_edit", settingPath, extensionProfileEditKeys); err != nil {
		return nil, err
	}
	return &ExtensionProfileEditSettings{}, nil
}

// normalizeExtensionProfileListSettings reads tools.extension.profile_list. It is nil when the key is
// absent; the section takes no keys, so {} turns the tool on and any key is refused.
func normalizeExtensionProfileListSettings(setting map[string]json.RawMessage, settingPath string) (*ExtensionProfileListSettings, error) {
	raw, exists, err := extensionProfileSection(setting, settingPath, "profile_list")
	if err != nil || !exists {
		return nil, err
	}
	if _, err := checkExtensionSectionKeys(raw, "tools.extension.profile_list", settingPath, extensionProfileListKeys); err != nil {
		return nil, err
	}
	return &ExtensionProfileListSettings{}, nil
}
