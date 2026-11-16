package sessionfs

import (
	"encoding/json"
	"strings"
)

const (
	defaultExtensionProfileInfoMaxEntries     int64 = 50
	maxExtensionProfileInfoMaxEntries         int64 = 500
	defaultExtensionProfileInfoScanMaxEntries int64 = 2000
	maxExtensionProfileInfoScanMaxEntries     int64 = 50_000
	defaultExtensionProfileInfoResponseBytes  int64 = 16_384
	minExtensionProfileInfoResponseBytes      int64 = 1_024
	maxExtensionProfileInfoResponseBytes      int64 = maxInternalJSONFileBytes
)

// The keys of the three profile tools under tools.extension. profile_edit has none yet: an empty
// section turns it on.
var (
	extensionProfileInfoKeys   = []string{"max_entries", "scan_max_entries", "response_max_bytes", "allow_other_sessions", "allow_other_profiles", "allow_children", "allow_remote", "remotes"}
	extensionProfileActionKeys = []string{"allow_other_sessions", "allow_other_profiles"}
	extensionProfileEditKeys   = []string{}
)

// ExtensionProfileInfoSettings holds the settings of extension.profile_info, the read-only
// inspection of profiles, sessions and agent definitions. The listing limits and the switches
// mean what they mean for the transcripts tool, with the same defaults, but are their own keys.
// A nil pointer in SessionConfig means the tool is not configured.
type ExtensionProfileInfoSettings struct {
	// Policy is the read path rules (session_files.paths): a listed transcript they deny is
	// left out.
	Policy         NativePathPolicy
	MaxEntries     int64
	ScanMaxEntries int64
	// ResponseMaxBytes is the largest result: a larger one is refused with too_large and never cut.
	ResponseMaxBytes   int64
	AllowOtherSessions bool
	AllowOtherProfiles bool
	// AllowChildren lets a sub-agent use the tool; false refuses it to every sub-agent.
	AllowChildren bool
	// AllowRemote and Remotes: see NativeTranscriptsSettings. The summary of a remote profile is
	// read through the remote API.
	AllowRemote bool
	Remotes     []string
	// HidePaths leaves file paths out of every result; the remote API sets it. It is not a key.
	HidePaths bool
}

// ExtensionProfileActionSettings holds the settings of extension.profile_action (compact and reset
// of another local profile). A nil pointer in SessionConfig means the tool is not configured.
type ExtensionProfileActionSettings struct {
	// Policy is the read path rules (session_files.paths): the target's transcript must pass them.
	Policy             NativePathPolicy
	AllowOtherSessions bool
	AllowOtherProfiles bool
}

// ExtensionProfileEditSettings holds the settings of extension.profile_edit. It has no keys yet; a
// non-nil pointer means the tool is on.
type ExtensionProfileEditSettings struct{}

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
	fields, err := checkExtensionSectionKeys(raw, section, settingPath, extensionProfileInfoKeys)
	if err != nil {
		return nil, err
	}
	settings := &ExtensionProfileInfoSettings{Policy: readPolicy, AllowOtherSessions: true, AllowOtherProfiles: true, AllowChildren: true}
	for _, field := range []struct {
		target             *int64
		name               string
		fallback, min, max int64
	}{
		{&settings.MaxEntries, "max_entries", defaultExtensionProfileInfoMaxEntries, 1, maxExtensionProfileInfoMaxEntries},
		{&settings.ScanMaxEntries, "scan_max_entries", defaultExtensionProfileInfoScanMaxEntries, 1, maxExtensionProfileInfoScanMaxEntries},
		{&settings.ResponseMaxBytes, "response_max_bytes", defaultExtensionProfileInfoResponseBytes, minExtensionProfileInfoResponseBytes, maxExtensionProfileInfoResponseBytes},
	} {
		if *field.target, err = configuredInteger(fields, field.name, field.fallback, field.min, field.max, settingPath, section); err != nil {
			return nil, err
		}
	}
	if err := configuredBooleans(fields, settingPath, section,
		configuredBoolean{"allow_other_sessions", &settings.AllowOtherSessions},
		configuredBoolean{"allow_other_profiles", &settings.AllowOtherProfiles},
		configuredBoolean{"allow_children", &settings.AllowChildren},
		configuredBoolean{"allow_remote", &settings.AllowRemote},
	); err != nil {
		return nil, err
	}
	if settings.Remotes, err = normalizeRemoteNames(fields["remotes"], settingPath, section); err != nil {
		return nil, err
	}
	if settings.AllowRemote && len(settings.Remotes) == 0 {
		return nil, configError("%s: %s.allow_remote needs remotes: the names of the remote entries to read", settingPath, section)
	}
	if !settings.AllowRemote && len(settings.Remotes) > 0 {
		return nil, configError("%s: %s.remotes is set but allow_remote is not true", settingPath, section)
	}
	if settings.MaxEntries > settings.ScanMaxEntries {
		return nil, configError("%s: %s.max_entries must not exceed scan_max_entries", settingPath, section)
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
	fields, err := checkExtensionSectionKeys(raw, section, settingPath, extensionProfileActionKeys)
	if err != nil {
		return nil, err
	}
	settings := &ExtensionProfileActionSettings{Policy: readPolicy, AllowOtherSessions: true, AllowOtherProfiles: true}
	if err := configuredBooleans(fields, settingPath, section,
		configuredBoolean{"allow_other_sessions", &settings.AllowOtherSessions},
		configuredBoolean{"allow_other_profiles", &settings.AllowOtherProfiles},
	); err != nil {
		return nil, err
	}
	return settings, nil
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
