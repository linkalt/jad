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
