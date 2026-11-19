package sessionfs

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	defaultMetaUserTimestamp = true
	defaultMetaTurnSettings  = true
	defaultMetaUIHints       = true
	defaultMetaToolResults   = true
	defaultMetaMaxBytes      = 4096
	minMetaMaxBytes          = 64
	maxMetaMaxBytes          = 65536
)

// PersistenceMeta configures the optional "__agent_meta" data JAD writes into messages.jsonl
// for itself (persistence.meta). It is never sent to a provider; see transcript.MetaField.
type PersistenceMeta struct {
	// UserTimestamp writes "stored_at" (the time JAD stored the record) on every user message.
	UserTimestamp bool
	// TurnSettings writes "settings" (what the turn asked for and the primary model it started
	// with) on the first visible user message of the input that starts it.
	TurnSettings bool
	// UIHints writes "ui" (display hints such as the message kind and run) on user messages
	// and responses.
	UIHints bool
	// ToolResults writes "tool" (the tool result's status and display facts) on
	// function_call_output records.
	ToolResults bool
	// MaxBytes caps the encoded "__agent_meta" value of one record, for writing and reading.
	MaxBytes int
}

var persistenceMetaKeys = []string{"user_timestamp", "turn_settings", "ui_hints", "tool_results", "max_bytes"}

func defaultPersistenceMeta() PersistenceMeta {
	return PersistenceMeta{
		UserTimestamp: defaultMetaUserTimestamp,
		TurnSettings:  defaultMetaTurnSettings,
		UIHints:       defaultMetaUIHints,
		ToolResults:   defaultMetaToolResults,
		MaxBytes:      defaultMetaMaxBytes,
	}
}

// normalizePersistenceMeta reads persistence.meta. The data is optional, so a mistake in it
// never refuses the session: it falls back to a safe value and is reported in the returned
// warning ("" when there is none). Null, a missing value or a missing key means the default.
// A value that is not an object turns every producer off; a flag that is not a boolean turns
// only its own producer off; an invalid max_bytes uses the default; an unknown key is ignored.
// The warning names only the known keys and counts the unknown ones: it never echoes a
// configured name or value.
func normalizePersistenceMeta(raw json.RawMessage, path string) (PersistenceMeta, string) {
	settings := defaultPersistenceMeta()
	if len(raw) == 0 {
		return settings, ""
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return PersistenceMeta{MaxBytes: defaultMetaMaxBytes}, metaWarning(path, "it is not an object, so every flag is off")
	}
	if fields == nil { // null
		return settings, ""
	}
	var problems []string
	for _, flag := range []struct {
		key   string
		value *bool
	}{
		{"user_timestamp", &settings.UserTimestamp},
		{"turn_settings", &settings.TurnSettings},
		{"ui_hints", &settings.UIHints},
		{"tool_results", &settings.ToolResults},
	} {
		value, ok := fields[flag.key]
		if !ok || string(value) == "null" {
			continue
		}
		if err := json.Unmarshal(value, flag.value); err != nil {
			*flag.value = false
			problems = append(problems, flag.key+" is not a boolean, so it is off")
		}
	}
	if value, ok := fields["max_bytes"]; ok && string(value) != "null" {
		configured, valid := configSafeInteger(value)
		if valid && configured >= minMetaMaxBytes && configured <= maxMetaMaxBytes {
			settings.MaxBytes = int(configured)
		} else {
			problems = append(problems, fmt.Sprintf("max_bytes is not a safe integer between %d and %d, so %d is used", minMetaMaxBytes, maxMetaMaxBytes, defaultMetaMaxBytes))
		}
	}
	unknown := 0
	for key := range fields {
		if !slices.Contains(persistenceMetaKeys, key) {
			unknown++
		}
	}
	if unknown > 0 {
		problems = append(problems, fmt.Sprintf("%d unknown key(s) ignored (the keys are %s)", unknown, strings.Join(persistenceMetaKeys, ", ")))
	}
	if len(problems) == 0 {
		return settings, ""
	}
	return settings, metaWarning(path, strings.Join(problems, "; "))
}

// metaWarning is the one load-time notice of a persistence.meta mistake; the session runs.
func metaWarning(path, problem string) string {
	return fmt.Sprintf("%s: persistence.meta: %s; this only affects optional message metadata", path, problem)
}
