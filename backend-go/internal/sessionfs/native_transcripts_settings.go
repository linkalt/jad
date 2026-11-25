package sessionfs

import (
	"encoding/json"
	"strings"
)

const (
	defaultNativeTranscriptsMaxEntries     int64 = 50
	maxNativeTranscriptsMaxEntries         int64 = 500
	defaultNativeTranscriptsScanMaxEntries int64 = 2000
	maxNativeTranscriptsScanMaxEntries     int64 = 50_000
	defaultNativeTranscriptsTimeoutMs      int64 = 30_000
)

var nativeTranscriptsKeys = []string{
	"max_entries", "scan_max_entries", "timeout_ms", "allow_children",
}

// NativeTranscriptsSettings holds the limits and switches of the transcripts tool
// (tools.extension.transcripts). The switches mean what they mean for transcript; the read path
// policy is the read tool's.
type NativeTranscriptsSettings struct {
	Policy         NativePathPolicy
	MaxEntries     int64
	ScanMaxEntries int64
	TimeoutMs      int64
	AllowChildren  bool
	// Remotes: see NativeTranscriptSettings. Listing a remote reads its profiles and runs
	// through the remote API.
	Remotes []string `json:"-"`
	// HidePaths leaves file paths out of every line; the remote API sets it.
	HidePaths bool
}

// normalizeExtensionTranscriptsSettings reads tools.extension.transcripts. An absent section is
// nil (the tool is off).
func normalizeExtensionTranscriptsSettings(setting map[string]json.RawMessage, settingPath string, readPolicy NativePathPolicy) (*NativeTranscriptsSettings, error) {
	extensionRaw, exists, err := extensionEnvelope(setting, settingPath)
	if err != nil || !exists {
		return nil, err
	}
	extensionFields, err := decodeConfigObject(extensionRaw, settingPath+": tools.extension")
	if err != nil {
		return nil, err
	}
	raw, exists := extensionFields["transcripts"]
	if !exists {
		return nil, nil
	}
	return normalizeTranscriptsSection(raw, "tools.extension.transcripts", settingPath, readPolicy)
}

// normalizeTranscriptsSection validates one transcripts section; section names it in messages
// ("tools.extension.transcripts").
func normalizeTranscriptsSection(raw json.RawMessage, section, settingPath string, readPolicy NativePathPolicy) (*NativeTranscriptsSettings, error) {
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
		if !containsString(nativeTranscriptsKeys, key) {
			return nil, unsupportedToolKey(settingPath+": "+section, key, nativeTranscriptsKeys, "")
		}
	}
	settings := &NativeTranscriptsSettings{Policy: readPolicy, AllowChildren: true}
	for _, field := range []struct {
		target             *int64
		name               string
		fallback, min, max int64
	}{
		{&settings.MaxEntries, "max_entries", defaultNativeTranscriptsMaxEntries, 1, maxNativeTranscriptsMaxEntries},
		{&settings.ScanMaxEntries, "scan_max_entries", defaultNativeTranscriptsScanMaxEntries, 1, maxNativeTranscriptsScanMaxEntries},
		{&settings.TimeoutMs, "timeout_ms", defaultNativeTranscriptsTimeoutMs, 1, maxToolTimeoutMs},
	} {
		if *field.target, err = configuredInteger(fields, field.name, field.fallback, field.min, field.max, settingPath, section); err != nil {
			return nil, err
		}
	}
	for _, field := range []struct {
		target *bool
		name   string
	}{
		{&settings.AllowChildren, "allow_children"},
	} {
		if value, has := fields[field.name]; has && strings.TrimSpace(string(value)) != "null" {
			if json.Unmarshal(value, field.target) != nil {
				return nil, configError("%s: %s.%s must be a boolean", settingPath, section, field.name)
			}
		}
	}
	if settings.MaxEntries > settings.ScanMaxEntries {
		return nil, configError("%s: %s.max_entries must not exceed scan_max_entries", settingPath, section)
	}
	return settings, nil
}

// RemoteAPITranscriptsSettings are the settings of the transcripts tool the remote API runs
// for a token: every profile the token's globs reach is listable, no other remote, and no file
// path in a result.
func RemoteAPITranscriptsSettings() (NativeTranscriptsSettings, error) {
	// The defaults of an empty section, the same as an empty tools.extension.transcripts.
	transcripts, err := normalizeTranscriptsSection(json.RawMessage("{}"), "tools.extension.transcripts", "remote api", NativePathPolicy{})
	if err != nil {
		return NativeTranscriptsSettings{}, err
	}
	transcripts.HidePaths = true
	return *transcripts, nil
}
