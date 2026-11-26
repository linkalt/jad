package sessionfs

import (
	"encoding/json"
)

const (
	// defaultNativeSkillMaxBytes is large enough for the biggest skills in use
	// (about 21 KiB) with room to grow.
	defaultNativeSkillMaxBytes int64 = 128 * 1024
)

var nativeSkillKeys = []string{"max_bytes"}

// NativeSkillSettings contains the normalized limits for extension.skill.
type NativeSkillSettings struct {
	// MaxBytes is the skill instruction bytes returned per call; a longer skill
	// is cut and the result says so.
	MaxBytes int64
}

func normalizeExtensionSkillSettings(setting map[string]json.RawMessage, settingPath string) (*NativeSkillSettings, error) {
	raw, exists, err := extensionProfileSection(setting, settingPath, "skill")
	if err != nil || !exists {
		return nil, err
	}
	const section = "tools.extension.skill"
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	for _, key := range keys {
		if !containsString(nativeSkillKeys, key) {
			return nil, unsupportedToolKey(settingPath+": "+section, key, nativeSkillKeys, "")
		}
	}
	maxBytes, err := configuredInteger(fields, "max_bytes", defaultNativeSkillMaxBytes, 1, maxNativeToolBytes, settingPath, section)
	if err != nil {
		return nil, err
	}
	return &NativeSkillSettings{MaxBytes: maxBytes}, nil
}
