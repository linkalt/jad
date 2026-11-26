package sessionfs

import (
	"encoding/json"
)

const defaultNativeReadImageMaxBytes int64 = 5 * 1024 * 1024

var nativeReadImageKeys = []string{"max_image_bytes", "paths"}

// NativeReadImageSettings holds the limit of extension.read_image. The path policy is not
// a key of this tool: it is the read tool's policy, so one setting governs both.
type NativeReadImageSettings struct {
	Policy        NativePathPolicy
	MaxImageBytes int64
}

func normalizeExtensionReadImageSettings(setting map[string]json.RawMessage, globalJadRoot, settingPath string) (*NativeReadImageSettings, error) {
	raw, exists, err := extensionProfileSection(setting, settingPath, "read_image")
	if err != nil || !exists {
		return nil, err
	}
	const section = "tools.extension.read_image"
	fields, err := decodeConfigObject(raw, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	for _, key := range keys {
		if !containsString(nativeReadImageKeys, key) {
			return nil, unsupportedToolKey(settingPath+": "+section, key, nativeReadImageKeys, "")
		}
	}
	settings := &NativeReadImageSettings{Policy: NativePathPolicy{Paths: []NativePathRule{}}}
	if rawPaths, exists := fields["paths"]; exists {
		if settings.Policy, err = normalizeNativePathPolicy(rawPaths, globalJadRoot, settingPath+": "+section+".paths"); err != nil {
			return nil, err
		}
	}
	if settings.MaxImageBytes, err = configuredInteger(fields, "max_image_bytes", defaultNativeReadImageMaxBytes, 1, maxNativeToolBytes, settingPath, section); err != nil {
		return nil, err
	}
	return settings, nil
}
