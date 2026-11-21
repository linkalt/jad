package sessionfs

import (
	"encoding/json"
)

// nativeTurnSummaryKeys are the keys tools.native.turn_summary accepts.
var nativeTurnSummaryKeys = []string{"default_turns", "max_turns", "max_output_bytes"}

// Defaults and bounds of tools.native.turn_summary.
const (
	defaultNativeTurnSummaryDefaultTurns   int64 = 3
	defaultNativeTurnSummaryMaxTurns       int64 = 20
	maxNativeTurnSummaryTurns              int64 = 1_000
	defaultNativeTurnSummaryMaxOutputBytes int64 = 64 * 1024
	minNativeTurnSummaryMaxOutputBytes     int64 = 1_024
)

// NativeTurnSummarySettings configure native.turn_summary: the latest completed turns, each a
// user message and its final assistant summary, read from the profile's messages backup or, in
// a subagent, from the latest runs of the same subagent profile.
type NativeTurnSummarySettings struct {
	// DefaultTurns is how many turns a call without turns returns; never above MaxTurns.
	DefaultTurns int64
	// MaxTurns bounds the turns of one call; a larger request is clamped to it.
	MaxTurns int64
	// MaxOutputBytes bounds the text of one call.
	MaxOutputBytes int64
}

// normalizeNativeTurnSummarySettings reads tools.native.turn_summary. The value must be an
// object; {} enables the tool with the defaults. An omitted default_turns is capped to max_turns;
// one configured above max_turns is refused.
func normalizeNativeTurnSummarySettings(setting map[string]json.RawMessage, settingPath string) (*NativeTurnSummarySettings, error) {
	nativeRaw, exists, err := nativeEnvelope(setting, settingPath)
	if err != nil || !exists {
		return nil, err
	}
	nativeFields, err := decodeConfigObject(nativeRaw, settingPath+": tools.native")
	if err != nil {
		return nil, err
	}
	raw, exists := nativeFields["turn_summary"]
	if !exists {
		return nil, nil
	}
	const section = "tools.native.turn_summary"
	fields, err := decodeConfigObject(raw, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	for _, key := range keys {
		if !containsString(nativeTurnSummaryKeys, key) {
			return nil, unsupportedToolKey(settingPath+": "+section, key, nativeTurnSummaryKeys, "")
		}
	}
	settings := &NativeTurnSummarySettings{}
	if settings.MaxTurns, err = configuredInteger(fields, "max_turns", defaultNativeTurnSummaryMaxTurns, 1, maxNativeTurnSummaryTurns, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxOutputBytes, err = configuredInteger(fields, "max_output_bytes", defaultNativeTurnSummaryMaxOutputBytes, minNativeTurnSummaryMaxOutputBytes, maxNativeToolBytes, settingPath, section); err != nil {
		return nil, err
	}
	fallback := min(defaultNativeTurnSummaryDefaultTurns, settings.MaxTurns)
	if settings.DefaultTurns, err = configuredInteger(fields, "default_turns", fallback, 1, maxNativeTurnSummaryTurns, settingPath, section); err != nil {
		return nil, err
	}
	if settings.DefaultTurns > settings.MaxTurns {
		return nil, configError("%s: %s.default_turns (%d) must not exceed %s.max_turns (%d)", settingPath, section, settings.DefaultTurns, section, settings.MaxTurns)
	}
	return settings, nil
}
