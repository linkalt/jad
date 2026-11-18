package webui

import (
	"encoding/json"

	"jad/backend-go/internal/transcript"
)

func decodeRecordMeta(fields map[string]json.RawMessage) transcript.RecordMeta {
	raw, exists := fields[transcript.MetaField]
	if !exists || len(raw) == 0 {
		return transcript.RecordMeta{}
	}
	return transcript.DecodeMeta(raw)
}

func projectUserUI(ui *transcript.UIMeta) *MessageUI {
	if ui == nil {
		return nil
	}
	projected := MessageUI{
		TurnID:          ui.TurnID,
		ClientMessageID: ui.ClientMessageID,
		Kind:            string(ui.Kind),
	}
	if projected == (MessageUI{}) {
		return nil
	}
	return &projected
}

func projectAssistantUI(ui *transcript.UIMeta) *MessageUI {
	if ui == nil || ui.TurnID == "" {
		return nil
	}
	return &MessageUI{TurnID: ui.TurnID}
}

func projectSettings(settings *transcript.SettingsMeta) *MessageSettings {
	if settings == nil {
		return nil
	}
	if settings.Scope != transcript.MetaScopeRequested && settings.Scope != transcript.MetaScopePreparedPrimary {
		return nil
	}
	projected := &MessageSettings{
		Version: transcript.MetaVersion,
		Scope:   string(settings.Scope),
		Mode:    string(settings.Mode),
	}
	if settings.ReasoningEffort != "" {
		projected.Reasoning = &MessageSettingsReasoning{Effort: settings.ReasoningEffort}
	}
	return projected
}

// MaxUserEffortBytes bounds the reasoning effort that travels with a locked provider and model
// on a user row, so the live input marker stays small beside the run summary even at the
// minimum SSE buffer. It is a display bound only: the selection itself is stored and used whole.
const MaxUserEffortBytes = 64

// ProjectUserSettings is projectSettings plus the locked primary provider and model of a
// decoded or admitted prepared_primary record. The codec admits the pair whole or not at
// all; a pair under any other scope, or one half, is not a selection and is withheld. With a
// pair, an effort that is not a token of at most MaxUserEffortBytes bytes over
// [A-Za-z0-9._-] (the model effort alphabet) is left out and the rest is kept. Rows without a
// pair project exactly as projectSettings does. It is the one projector of canonical user
// rows and of the live input acceptance marker.
func ProjectUserSettings(settings *transcript.SettingsMeta) *MessageSettings {
	projected := projectSettings(settings)
	if projected == nil || settings.Scope != transcript.MetaScopePreparedPrimary || settings.Provider == "" || settings.Model == "" {
		return projected
	}
	projected.Provider = settings.Provider
	projected.Model = settings.Model
	if !wireEffort(settings.ReasoningEffort) {
		projected.Reasoning = nil
	}
	return projected
}

func wireEffort(effort string) bool {
	if effort == "" || len(effort) > MaxUserEffortBytes {
		return false
	}
	for index := 0; index < len(effort); index++ {
		switch c := effort[index]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}
