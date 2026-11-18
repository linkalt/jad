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

// projectUserSettings is projectSettings plus the locked primary provider and model of a
// decoded or admitted prepared_primary record. The codec admits the pair whole or not at
// all; a pair under any other scope, or one half, is not a selection and is withheld.
func projectUserSettings(settings *transcript.SettingsMeta) *MessageSettings {
	projected := projectSettings(settings)
	if projected == nil || settings.Scope != transcript.MetaScopePreparedPrimary || settings.Provider == "" || settings.Model == "" {
		return projected
	}
	projected.Provider = settings.Provider
	projected.Model = settings.Model
	return projected
}
