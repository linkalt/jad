package transcript

import (
	"encoding/json"
	"time"
	"unicode/utf8"
)

const (
	// MetaSettings is the MetaField sub-key holding a SettingsMeta: the settings that were
	// requested (or, for a historical prepared_primary scope, prepared) for the turn an
	// initiating user batch started. A hint for display and diagnosis only.
	MetaSettings = "settings"
	// MetaUI is the MetaField sub-key holding a UIMeta: correlation hints for the web UI.
	MetaUI = "ui"
	// MetaEnvelopeMaxBytes is the protocol ceiling of an encoded MetaField value: ReadMeta and
	// DecodeMeta read a longer value as absent whatever cap the current writer uses, and the
	// writer never produces a longer one (persistence.meta.max_bytes is at most this).
	MetaEnvelopeMaxBytes = 65536
	// MetaVersion is the only version of the settings and ui sub-objects this build reads and
	// writes; another version reads as absent.
	MetaVersion = 1
	// ClientMessageIDMaxBytes bounds a client correlation token (ValidClientMessageID).
	ClientMessageIDMaxBytes = 128

	metaVersionKey       = "version"
	metaScopeKey         = "scope"
	metaModelRefKey      = "model_ref"
	metaProviderKey      = "provider"
	metaModelKey         = "model"
	metaReasoningKey     = "reasoning"
	metaEffortKey        = "effort"
	metaModeKey          = "mode"
	metaTurnIDKey        = "turn_id"
	metaClientMessageKey = "client_message_id"
	metaKindKey          = "kind"
)

// MetaScope says what the values of a SettingsMeta describe. Neither scope means the model
// that actually answered.
type MetaScope string

const (
	MetaScopeRequested       MetaScope = "requested"
	MetaScopePreparedPrimary MetaScope = "prepared_primary"
)

// MetaMode is the run mode of a SettingsMeta.
type MetaMode string

const (
	MetaModeNormal MetaMode = "normal"
	MetaModePlan   MetaMode = "plan"
)

// MetaKind is the descriptive origin of a user input record in a UIMeta.
type MetaKind string

const (
	MetaKindUser        MetaKind = "user"
	MetaKindPlanExecute MetaKind = "plan_execute"
	MetaKindSteer       MetaKind = "steer"
	MetaKindStopHook    MetaKind = "stop_hook"
)

// SettingsMeta is version 1 of MetaSettings. An empty string is a value that is not known
// and is neither written nor read: ReasoningEffort "" means the effort was not explicitly
// selected (a provider default), which is different from an explicit "none".
type SettingsMeta struct {
	Scope           MetaScope
	ModelRef        string
	ReasoningEffort string
	Mode            MetaMode
}

// UIMeta is version 1 of MetaUI. An empty field is not known and is neither written nor read.
type UIMeta struct {
	TurnID          string
	ClientMessageID string
	Kind            MetaKind
}

// RecordMeta is what ReadMeta and DecodeMeta found in a MetaField. Every part is independent:
// a missing, malformed or unsupported part is empty (StoredAt "") or nil and does not affect
// the others.
type RecordMeta struct {
	// StoredAt is MetaStoredAt as written, when it is an RFC 3339 time.
	StoredAt string
	Settings *SettingsMeta
	UI       *UIMeta
	// AnsweringModel is the observation a committed response record carries: nil when absent,
	// of another version or without a valid provider and model.
	AnsweringModel *AnsweringModelMeta
}

// ValidClientMessageID reports whether value may be stored as a client correlation token:
// 1 to ClientMessageIDMaxBytes bytes of printable ASCII. A token is a hint, never a key for
// authorization, deduplication or replay; a caller drops an invalid one silently.
func ValidClientMessageID(value string) bool {
	if value == "" || len(value) > ClientMessageIDMaxBytes {
		return false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < 0x20 || value[index] > 0x7e {
			return false
		}
	}
	return true
}

// ReadMeta returns the typed MetaField of a messages.jsonl record. It never fails: a record
// that is not an object, or a MetaField that is missing, not an object or longer than
// MetaEnvelopeMaxBytes (checked before the value is split), reads as an empty RecordMeta.
func ReadMeta(record []byte) RecordMeta {
	fields, err := objectFields(record)
	if err != nil {
		return RecordMeta{}
	}
	raw, exists := fieldValue(fields, MetaField)
	if !exists {
		return RecordMeta{}
	}
	// objectFields validated the whole record, so the value is valid JSON.
	return decodeMeta(raw, false)
}

// DecodeMeta is ReadMeta for a MetaField value the caller already took out of its record.
// The value is validated here, so it need not have been.
func DecodeMeta(raw json.RawMessage) RecordMeta {
	return decodeMeta(raw, true)
}

func decodeMeta(raw []byte, validate bool) RecordMeta {
	if len(raw) > MetaEnvelopeMaxBytes {
		return RecordMeta{}
	}
	var (
		fields []jsonField
		err    error
	)
	if validate {
		fields, err = objectFields(raw)
	} else {
		fields, err = objectFieldsValid(raw)
	}
	if err != nil {
		return RecordMeta{}
	}
	var meta RecordMeta
	if value, exists := fieldValue(fields, MetaStoredAt); exists {
		if storedAt, ok := metaString(value); ok {
			if _, err := time.Parse(time.RFC3339, storedAt); err == nil {
				meta.StoredAt = storedAt
			}
		}
	}
	if value, exists := fieldValue(fields, MetaSettings); exists {
		meta.Settings = decodeSettingsMeta(value)
	}
	if value, exists := fieldValue(fields, MetaUI); exists {
		meta.UI = decodeUIMeta(value)
	}
	if value, exists := fieldValue(fields, MetaAnsweringModel); exists {
		meta.AnsweringModel = decodeAnsweringModelMeta(value)
	}
	return meta
}

// versionedFields splits a settings or ui sub-object of a validated MetaField: nil when it is
// not an object or not MetaVersion.
func versionedFields(raw []byte) []jsonField {
	fields, err := objectFieldsValid(raw)
	if err != nil {
		return nil
	}
	version, exists := fieldValue(fields, metaVersionKey)
	if !exists {
		return nil
	}
	if number, ok := safeInteger(version, true); !ok || number != MetaVersion {
		return nil
	}
	return fields
}

// decodeSettingsMeta reads a settings sub-object: absent without a supported version and a
// known scope. Any other known field with a wrong type or value is left out on its own;
// unknown fields are ignored.
func decodeSettingsMeta(raw []byte) *SettingsMeta {
	fields := versionedFields(raw)
	if fields == nil {
		return nil
	}
	scopeRaw, _ := fieldValue(fields, metaScopeKey)
	scope, _ := metaString(scopeRaw)
	settings := SettingsMeta{Scope: MetaScope(scope)}
	if settings.Scope != MetaScopeRequested && settings.Scope != MetaScopePreparedPrimary {
		return nil
	}
	if value, exists := fieldValue(fields, metaModelRefKey); exists {
		settings.ModelRef, _ = metaString(value)
	}
	if value, exists := fieldValue(fields, metaReasoningKey); exists {
		if reasoning, err := objectFieldsValid(value); err == nil {
			if effort, exists := fieldValue(reasoning, metaEffortKey); exists {
				settings.ReasoningEffort, _ = metaString(effort)
			}
		}
	}
	if value, exists := fieldValue(fields, metaModeKey); exists {
		if mode, _ := metaString(value); validMetaMode(MetaMode(mode)) {
			settings.Mode = MetaMode(mode)
		}
	}
	return &settings
}

// decodeUIMeta reads a ui sub-object: absent without a supported version. Each known field
// with a wrong type or value (an invalid client token too) is left out on its own.
func decodeUIMeta(raw []byte) *UIMeta {
	fields := versionedFields(raw)
	if fields == nil {
		return nil
	}
	var ui UIMeta
	if value, exists := fieldValue(fields, metaTurnIDKey); exists {
		ui.TurnID, _ = metaString(value)
	}
	if value, exists := fieldValue(fields, metaClientMessageKey); exists {
		if token, _ := metaString(value); ValidClientMessageID(token) {
			ui.ClientMessageID = token
		}
	}
	if value, exists := fieldValue(fields, metaKindKey); exists {
		if kind, _ := metaString(value); validMetaKind(MetaKind(kind)) {
			ui.Kind = MetaKind(kind)
		}
	}
	return &ui
}

// metaString reads a non-empty JSON string of valid UTF-8 from a validated value.
func metaString(raw []byte) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	value, ok := stringValue(raw)
	if !ok || value == "" || !utf8.ValidString(value) {
		return "", false
	}
	return value, true
}

func validMetaMode(mode MetaMode) bool { return mode == MetaModeNormal || mode == MetaModePlan }

func validMetaKind(kind MetaKind) bool {
	switch kind {
	case MetaKindUser, MetaKindPlanExecute, MetaKindSteer, MetaKindStopHook:
		return true
	}
	return false
}

// metaParts are the facts one MetaField value is made of; a nil or empty one is not offered.
type metaParts struct {
	storedAt  string
	ui        *UIMeta
	settings  *SettingsMeta
	answering *AnsweringModelMeta // normalized by the caller
}

// encodeRecordMeta returns the MetaField value holding storedAt (when not empty), ui and
// settings (when not nil), or nil when none of them fits in maxBytes. See encodeMetaParts.
func encodeRecordMeta(storedAt string, ui *UIMeta, settings *SettingsMeta, maxBytes int) []byte {
	value, _ := encodeMetaParts(metaParts{storedAt: storedAt, ui: ui, settings: settings}, maxBytes)
	return value
}

// encodeMetaParts returns the MetaField value holding the parts, or nil when none of them fits
// in maxBytes, and whether the answering model was admitted. The parts are admitted whole,
// never shortened, in the order of priority stored_at, ui, settings, answering_model: a part
// that does not fit with the ones before it is left out, and a later part that still fits is
// kept. A known value that cannot be stored truthfully (empty, not UTF-8, longer than the cap
// before encoding, an unknown enum or an invalid client token) is left out on its own;
// settings without a known scope, and ui with no known field, are left out whole. It never
// fails: metadata is optional. maxBytes of zero or less means DefaultMetaMaxBytes, and it is
// never above MetaEnvelopeMaxBytes. With only storedAt and a positive maxBytes it writes what
// encodeMeta writes.
func encodeMetaParts(meta metaParts, maxBytes int) ([]byte, bool) {
	if maxBytes <= 0 {
		maxBytes = DefaultMetaMaxBytes
	}
	if maxBytes > MetaEnvelopeMaxBytes {
		maxBytes = MetaEnvelopeMaxBytes
	}
	var parts [4]jsonField
	if value, ok := encodableMetaString(meta.storedAt, maxBytes); ok {
		parts[0] = jsonField{key: MetaStoredAt, value: appendJSONString(nil, value)}
	}
	parts[1] = jsonField{key: MetaUI, value: encodeUIMeta(meta.ui, maxBytes)}
	parts[2] = jsonField{key: MetaSettings, value: encodeSettingsMeta(meta.settings, maxBytes)}
	parts[3] = jsonField{key: MetaAnsweringModel, value: encodeAnsweringModelMeta(meta.answering)}

	// Admit the parts by priority while the object, braces and commas included, fits.
	admitted, size := [4]bool{}, len("{}")
	for index, part := range parts {
		if part.value == nil {
			continue
		}
		cost := len(part.key) + len(`"":`) + len(part.value)
		if size > len("{}") {
			cost++ // the comma
		}
		if size+cost <= maxBytes {
			admitted[index], size = true, size+cost
		}
	}
	// Written in the order stored_at, settings, ui, answering_model.
	fields := make([]jsonField, 0, 4)
	for _, index := range [4]int{0, 2, 1, 3} {
		if admitted[index] {
			fields = append(fields, parts[index])
		}
	}
	if len(fields) == 0 {
		return nil, false
	}
	return encodeJSONObject(fields), admitted[3]
}

func encodeSettingsMeta(settings *SettingsMeta, maxBytes int) []byte {
	if settings == nil || (settings.Scope != MetaScopeRequested && settings.Scope != MetaScopePreparedPrimary) {
		return nil
	}
	fields := []jsonField{
		{key: metaVersionKey, value: []byte("1")},
		{key: metaScopeKey, value: appendJSONString(nil, string(settings.Scope))},
	}
	if value, ok := encodableMetaString(settings.ModelRef, maxBytes); ok {
		fields = append(fields, jsonField{key: metaModelRefKey, value: appendJSONString(nil, value)})
	}
	if value, ok := encodableMetaString(settings.ReasoningEffort, maxBytes); ok {
		fields = append(fields, jsonField{key: metaReasoningKey, value: encodeJSONObject([]jsonField{{key: metaEffortKey, value: appendJSONString(nil, value)}})})
	}
	if validMetaMode(settings.Mode) {
		fields = append(fields, jsonField{key: metaModeKey, value: appendJSONString(nil, string(settings.Mode))})
	}
	return encodeJSONObject(fields)
}

func encodeUIMeta(ui *UIMeta, maxBytes int) []byte {
	if ui == nil {
		return nil
	}
	fields := []jsonField{{key: metaVersionKey, value: []byte("1")}}
	if value, ok := encodableMetaString(ui.TurnID, maxBytes); ok {
		fields = append(fields, jsonField{key: metaTurnIDKey, value: appendJSONString(nil, value)})
	}
	if ValidClientMessageID(ui.ClientMessageID) {
		fields = append(fields, jsonField{key: metaClientMessageKey, value: appendJSONString(nil, ui.ClientMessageID)})
	}
	if validMetaKind(ui.Kind) {
		fields = append(fields, jsonField{key: metaKindKey, value: appendJSONString(nil, string(ui.Kind))})
	}
	if len(fields) == 1 {
		return nil // a version alone says nothing
	}
	return encodeJSONObject(fields)
}

// encodableMetaString reports whether value can be written as it is: not empty, valid UTF-8
// (appendJSONString would replace invalid bytes) and, checked before it is scanned or
// encoded, no longer than maxBytes, which its encoding could never fit in.
func encodableMetaString(value string, maxBytes int) (string, bool) {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return "", false
	}
	return value, true
}
