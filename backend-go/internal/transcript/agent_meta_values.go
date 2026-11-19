package transcript

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MetaSettings is the MetaField sub-key holding a SettingsMeta: the settings that were
	// requested, or the primary selection locked (prepared_primary scope) for the turn an
	// initiating user batch started. A hint for display and diagnosis only.
	MetaSettings = "settings"
	// MetaUI is the MetaField sub-key holding a UIMeta: correlation hints for the web UI.
	MetaUI = "ui"
	// MetaTool is the MetaField sub-key of a function_call_output record holding a ToolMeta:
	// the tool result's status and display facts for the web UI and hooks.
	MetaTool = "tool"
	// MetaEnvelopeMaxBytes is the protocol ceiling of an encoded MetaField value: ReadMeta and
	// DecodeMeta read a longer value as absent whatever cap the current writer uses, and the
	// writer never produces a longer one (persistence.meta.max_bytes is at most this).
	MetaEnvelopeMaxBytes = 65536
	// MetaVersion is the only version of the settings and ui sub-objects this build reads and
	// writes; another version reads as absent.
	MetaVersion = 1
	// ClientMessageIDMaxBytes bounds a client correlation token (ValidClientMessageID).
	ClientMessageIDMaxBytes = 128
	// MetaProviderMaxBytes and MetaModelMaxBytes bound the provider and model identifiers of
	// a locked primary selection (validMetaProvider, validMetaModel).
	MetaProviderMaxBytes = 64
	MetaModelMaxBytes    = 256

	metaVersionKey       = "version"
	metaScopeKey         = "scope"
	metaModelRefKey      = "model_ref"
	metaReasoningKey     = "reasoning"
	metaEffortKey        = "effort"
	metaModeKey          = "mode"
	metaProviderKey      = "provider"
	metaModelKey         = "model"
	metaTurnIDKey        = "turn_id"
	metaClientMessageKey = "client_message_id"
	metaKindKey          = "kind"
)

// MetaScope says what the values of a SettingsMeta describe. Neither scope means the model
// that actually answered: requested is what the caller asked for, prepared_primary is the
// primary selection of the turn (the model tried first, before any fallback).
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
//
// Provider and Model are the locked primary selection: the provider and the resolved model
// ID the turn selected first. They are an additive pair under MetaScopePreparedPrimary only
// and are written and read both or neither, each as a bounded identifier (validMetaProvider,
// validMetaModel). A pair does not prove which model answered, since a fallback may. They are
// never inferred from ModelRef, from the scope alone or from historical provider, modelid
// or path fields; a pair that is partial, invalid or outside that scope is empty here. When
// the pair is valid and ModelRef equals Model, the writer omits model_ref and the reader
// leaves ModelRef empty (a selector is a distinct diagnostic, not a copy of the identity).
type SettingsMeta struct {
	Scope           MetaScope
	ModelRef        string
	ReasoningEffort string
	Mode            MetaMode
	Provider        string
	Model           string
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
	// Tool is the MetaTool part of a function_call_output record.
	Tool *ToolMeta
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
	if value, exists := fieldValue(fields, MetaTool); exists {
		meta.Tool = decodeToolMeta(value)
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
// unknown fields are ignored. The locked provider and model pair is read only under
// prepared_primary and only whole (decodePreparedIdentity).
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
	if settings.Scope == MetaScopePreparedPrimary {
		settings.Provider, settings.Model = decodePreparedIdentity(fields)
	}
	return &settings
}

// decodePreparedIdentity reads the locked primary pair of a prepared_primary settings
// object: both a valid provider and a valid model, or neither.
func decodePreparedIdentity(fields []jsonField) (provider, model string) {
	providerRaw, _ := fieldValue(fields, metaProviderKey)
	modelRaw, _ := fieldValue(fields, metaModelKey)
	provider, providerOK := metaString(providerRaw)
	model, modelOK := metaString(modelRaw)
	if !providerOK || !modelOK || !validMetaProvider(provider) || !validMetaModel(model) {
		return "", ""
	}
	return provider, model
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

// validMetaProvider reports whether value is a conventional provider token: 1 to
// MetaProviderMaxBytes bytes of ASCII letters and digits, starting with one, with only '.',
// '_' and '-' besides. A URL, path, whitespace and control byte is not one.
func validMetaProvider(value string) bool {
	if value == "" || len(value) > MetaProviderMaxBytes || !metaAlnum(value[0]) {
		return false
	}
	for index := 1; index < len(value); index++ {
		if c := value[index]; !metaAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// validMetaModel reports whether value is a model ID, namespaced ones included: 1 to
// MetaModelMaxBytes bytes of ASCII letters and digits, starting with one, with only '.', '_',
// '-', '+', ':' and '/' besides. '/' separates non-empty segments, none of them "." or "..",
// so an absolute or traversal path, a URL ("//") and a Windows drive path never qualify. Neither
// does anything with ":/" in it, nor a "file:", "http:" or "https:" prefix in any letter case, so
// a single-slash or opaque URI is out too. A tag such as "qwen3:30b-a3b" is no scheme and stays.
// This is a lexical guard, not proof of provenance: the value must still come from the loaded model.
func validMetaModel(value string) bool {
	if value == "" || len(value) > MetaModelMaxBytes || !metaAlnum(value[0]) {
		return false
	}
	for index := 1; index < len(value); index++ {
		switch c := value[index]; {
		case metaAlnum(c), c == '.', c == '_', c == '-', c == '+', c == ':', c == '/':
		default:
			return false
		}
	}
	if len(value) >= 3 && value[1] == ':' && value[2] == '/' {
		return false // a drive path
	}
	if strings.Contains(value, ":/") || metaURIScheme(value) {
		return false // a URI or path
	}
	for start := 0; start <= len(value); {
		end := strings.IndexByte(value[start:], '/')
		if end < 0 {
			end = len(value) - start
		}
		if segment := value[start : start+end]; segment == "" || segment == "." || segment == ".." {
			return false
		}
		start += end + 1
	}
	return true
}

// metaURIScheme reports whether value starts with "file:", "http:" or "https:" in any letter case.
func metaURIScheme(value string) bool {
	for _, scheme := range [...]string{"file:", "http:", "https:"} {
		if len(value) >= len(scheme) && strings.EqualFold(value[:len(scheme)], scheme) {
			return true
		}
	}
	return false
}

func metaAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func validMetaMode(mode MetaMode) bool { return mode == MetaModeNormal || mode == MetaModePlan }

func validMetaKind(kind MetaKind) bool {
	switch kind {
	case MetaKindUser, MetaKindPlanExecute, MetaKindSteer, MetaKindStopHook:
		return true
	}
	return false
}

// encodeRecordMeta returns the MetaField value holding storedAt (when not empty), ui and
// settings (when not nil), or nil when none of them fits in maxBytes. The parts are admitted
// whole, never shortened, in the order of priority stored_at, ui, settings: a part that does
// not fit with the ones before it is left out, and a later part that still fits is kept. A
// known value that cannot be stored truthfully (empty, not UTF-8, longer than the cap before
// encoding, an unknown enum or an invalid client token) is left out on its own, and a
// provider and model pair that is partial, invalid or not under prepared_primary is left
// out as a pair without touching the rest of the settings; settings without a known scope,
// and ui with no known field, are left out whole. It never fails: metadata is optional.
// maxBytes of zero or less means DefaultMetaMaxBytes, and it is never
// above MetaEnvelopeMaxBytes. With only storedAt and a positive maxBytes it writes what
// encodeMeta writes.
func encodeRecordMeta(storedAt string, ui *UIMeta, settings *SettingsMeta, maxBytes int) []byte {
	if maxBytes <= 0 {
		maxBytes = DefaultMetaMaxBytes
	}
	if maxBytes > MetaEnvelopeMaxBytes {
		maxBytes = MetaEnvelopeMaxBytes
	}
	var parts [3]jsonField
	if value, ok := encodableMetaString(storedAt, maxBytes); ok {
		parts[0] = jsonField{key: MetaStoredAt, value: appendJSONString(nil, value)}
	}
	parts[1] = jsonField{key: MetaUI, value: encodeUIMeta(ui, maxBytes)}
	parts[2] = jsonField{key: MetaSettings, value: encodeSettingsMeta(settings, maxBytes)}

	// Admit the parts by priority while the object, braces and commas included, fits.
	admitted, size := [3]bool{}, len("{}")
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
	// Written in the order stored_at, settings, ui.
	fields := make([]jsonField, 0, 3)
	for _, index := range [3]int{0, 2, 1} {
		if admitted[index] {
			fields = append(fields, parts[index])
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return encodeJSONObject(fields)
}

func encodeSettingsMeta(settings *SettingsMeta, maxBytes int) []byte {
	if settings == nil || (settings.Scope != MetaScopeRequested && settings.Scope != MetaScopePreparedPrimary) {
		return nil
	}
	fields := []jsonField{
		{key: metaVersionKey, value: []byte("1")},
		{key: metaScopeKey, value: appendJSONString(nil, string(settings.Scope))},
	}
	// A valid locked pair is written whole, after mode; model_ref then keeps only a selector
	// that differs from the model ID.
	locked := settings.Scope == MetaScopePreparedPrimary && validMetaProvider(settings.Provider) && validMetaModel(settings.Model)
	if value, ok := encodableMetaString(settings.ModelRef, maxBytes); ok && !(locked && value == settings.Model) {
		fields = append(fields, jsonField{key: metaModelRefKey, value: appendJSONString(nil, value)})
	}
	if value, ok := encodableMetaString(settings.ReasoningEffort, maxBytes); ok {
		fields = append(fields, jsonField{key: metaReasoningKey, value: encodeJSONObject([]jsonField{{key: metaEffortKey, value: appendJSONString(nil, value)}})})
	}
	if validMetaMode(settings.Mode) {
		fields = append(fields, jsonField{key: metaModeKey, value: appendJSONString(nil, string(settings.Mode))})
	}
	if locked {
		fields = append(fields,
			jsonField{key: metaProviderKey, value: appendJSONString(nil, settings.Provider)},
			jsonField{key: metaModelKey, value: appendJSONString(nil, settings.Model)})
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

// ToolMeta is version 1 of MetaTool: the metadata of one tool result, written on its
// function_call_output record. It mirrors tools.ToolMeta (the session runner maps one to the
// other) so this package does not depend on the tools package. An empty, zero or nil field is
// not known and is neither written nor read; ExitCode and the AsyncConversation times are
// pointers so that 0 stays distinct from unknown. V is MetaVersion (0 is taken as it).
type ToolMeta struct {
	V                int                `json:"v"`
	OK               bool               `json:"ok"`
	Code             string             `json:"code,omitempty"`
	Status           string             `json:"status,omitempty"`
	ExitCode         *int               `json:"exit_code,omitempty"`
	Signal           string             `json:"signal,omitempty"`
	State            string             `json:"state,omitempty"`
	Summary          string             `json:"summary,omitempty"`
	MS               int64              `json:"ms,omitempty"`
	Agent            string             `json:"agent,omitempty"`
	Transcript       string             `json:"transcript,omitempty"`
	CallerTranscript string             `json:"caller_transcript,omitempty"`
	Model            string             `json:"model,omitempty"`
	Truncated        bool               `json:"truncated,omitempty"`
	Tags             []string           `json:"tags,omitempty"`
	Ref              string             `json:"ref,omitempty"`
	RefTranscript    string             `json:"ref_transcript,omitempty"`
	Conversation     *AsyncConversation `json:"conversation,omitempty"`
}

// AsyncConversation is why an async wait released the conversation (ToolMeta.Conversation).
type AsyncConversation struct {
	Reason      string `json:"reason"`
	Message     string `json:"message,omitempty"`
	ElapsedMS   *int64 `json:"elapsed_ms,omitempty"`
	RemainingMS *int64 `json:"remaining_ms,omitempty"`
}

// Clone returns a copy that shares no memory with m: ExitCode, Tags and Conversation (with
// its times) are copied; the strings are shared because they are immutable.
func (m ToolMeta) Clone() ToolMeta {
	if m.ExitCode != nil {
		code := *m.ExitCode
		m.ExitCode = &code
	}
	if m.Tags != nil {
		m.Tags = append([]string(nil), m.Tags...)
	}
	if m.Conversation != nil {
		conversation := *m.Conversation
		if conversation.ElapsedMS != nil {
			elapsed := *conversation.ElapsedMS
			conversation.ElapsedMS = &elapsed
		}
		if conversation.RemainingMS != nil {
			remaining := *conversation.RemainingMS
			conversation.RemainingMS = &remaining
		}
		m.Conversation = &conversation
	}
	return m
}

const (
	toolVersionKey          = "v"
	toolOKKey               = "ok"
	toolCodeKey             = "code"
	toolStatusKey           = "status"
	toolConversationKey     = "conversation"
	toolStateKey            = "state"
	toolExitCodeKey         = "exit_code"
	toolSignalKey           = "signal"
	toolTruncatedKey        = "truncated"
	toolMSKey               = "ms"
	toolAgentKey            = "agent"
	toolTranscriptKey       = "transcript"
	toolCallerTranscriptKey = "caller_transcript"
	toolModelKey            = "model"
	toolTagsKey             = "tags"
	toolSummaryKey          = "summary"
	toolRefKey              = "ref"
	toolRefTranscriptKey    = "ref_transcript"
	conversationReasonKey   = "reason"
	conversationMessageKey  = "message"
	conversationElapsedKey  = "elapsed_ms"
	conversationRemainKey   = "remaining_ms"

	// metaCutMarker ends a string value the codec shortened to fit the cap.
	metaCutMarker = "..."
	// toolSummaryMinCutBytes is the least room, quotes included, a shortened summary is
	// written in; with less it is left out.
	toolSummaryMinCutBytes = 16
)

// encodeToolRecordMeta returns the MetaField value {"tool":{...}} of a function_call_output
// record, never longer than maxBytes (zero or less means DefaultMetaMaxBytes, at most
// MetaEnvelopeMaxBytes), or nil when tool is nil, of another version, or when even its core
// (v, ok and a valid code) does not fit. The core always survives a cap it fits in; the other
// fields are admitted by priority, each only when it still fits: status; conversation (its
// message shortened to fit, or left out); state, exit_code, signal, truncated, ms; agent,
// transcript, caller_transcript, model; tags (the longest prefix that fits); summary
// (shortened when at least toolSummaryMinCutBytes are left); ref, ref_transcript. A value
// that cannot be stored truthfully (empty or not UTF-8) is left out on its own. It never
// fails: metadata is optional.
func encodeToolRecordMeta(tool *ToolMeta, maxBytes int) []byte {
	if tool == nil || (tool.V != 0 && tool.V != MetaVersion) {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMetaMaxBytes
	}
	if maxBytes > MetaEnvelopeMaxBytes {
		maxBytes = MetaEnvelopeMaxBytes
	}
	writer := toolMetaWriter{limit: maxBytes - len("}}"), maxBytes: maxBytes}
	writer.buffer = append(make([]byte, 0, 256), `{"`+MetaTool+`":{"`+toolVersionKey+`":1,"`+toolOKKey+`":`...)
	writer.buffer = strconv.AppendBool(writer.buffer, tool.OK)
	// A code is part of the core: one that cannot fit makes the whole value absent rather than
	// an ok:false without its code. One that is not UTF-8 cannot be stored truthfully and is
	// left out.
	if tool.Code != "" && utf8.ValidString(tool.Code) {
		if len(tool.Code) > maxBytes {
			return nil
		}
		writer.buffer = appendJSONString(append(writer.buffer, `,"`+toolCodeKey+`":`...), tool.Code)
	}
	if len(writer.buffer) > writer.limit {
		return nil
	}

	writer.addString(toolStatusKey, tool.Status)
	if tool.Conversation != nil {
		writer.add(toolConversationKey, encodeToolConversation(tool.Conversation, writer.room(toolConversationKey)))
	}
	writer.addString(toolStateKey, tool.State)
	if tool.ExitCode != nil {
		writer.add(toolExitCodeKey, strconv.AppendInt(nil, int64(*tool.ExitCode), 10))
	}
	writer.addString(toolSignalKey, tool.Signal)
	if tool.Truncated {
		writer.add(toolTruncatedKey, []byte("true"))
	}
	if tool.MS > 0 {
		writer.add(toolMSKey, strconv.AppendInt(nil, tool.MS, 10))
	}
	writer.addString(toolAgentKey, tool.Agent)
	writer.addString(toolTranscriptKey, tool.Transcript)
	writer.addString(toolCallerTranscriptKey, tool.CallerTranscript)
	writer.addString(toolModelKey, tool.Model)
	writer.add(toolTagsKey, encodeToolTags(tool.Tags, writer.room(toolTagsKey), maxBytes))
	if tool.Summary != "" && utf8.ValidString(tool.Summary) {
		room := writer.room(toolSummaryKey)
		if value, cut := cutMetaString(tool.Summary, room); !cut || room >= toolSummaryMinCutBytes {
			writer.add(toolSummaryKey, value)
		}
	}
	writer.addString(toolRefKey, tool.Ref)
	writer.addString(toolRefTranscriptKey, tool.RefTranscript)
	return append(writer.buffer, "}}"...)
}

// toolMetaWriter appends the optional members of a tool object while the whole value, the
// closing braces included, stays within the cap: limit is the cap less those two braces.
type toolMetaWriter struct {
	buffer   []byte
	limit    int
	maxBytes int
}

// room is how many bytes the value of one more member named key may take.
func (w *toolMetaWriter) room(key string) int {
	return w.limit - len(w.buffer) - len(`,"":`) - len(key)
}

// add appends the member when its value is not nil and fits, and reports whether it did.
func (w *toolMetaWriter) add(key string, value []byte) bool {
	if value == nil || len(value) > w.room(key) {
		return false
	}
	w.buffer = append(w.buffer, `,"`...)
	w.buffer = append(w.buffer, key...)
	w.buffer = append(w.buffer, `":`...)
	w.buffer = append(w.buffer, value...)
	return true
}

func (w *toolMetaWriter) addString(key, value string) {
	if value, ok := encodableMetaString(value, w.maxBytes); ok && len(value)+len(`""`) <= w.room(key) {
		w.add(key, appendJSONString(nil, value))
	}
}

// encodeToolConversation returns the conversation object in at most room bytes: whole, with
// its message shortened (cutMetaString), without its message, or nil when not even its reason
// and times fit or the reason cannot be stored.
func encodeToolConversation(conversation *AsyncConversation, room int) []byte {
	reason, ok := encodableMetaString(conversation.Reason, room)
	if !ok {
		return nil
	}
	fields := make([]jsonField, 0, 4)
	fields = append(fields, jsonField{key: conversationReasonKey, value: appendJSONString(nil, reason)})
	messageAt := len(fields)
	if conversation.ElapsedMS != nil && *conversation.ElapsedMS >= 0 {
		fields = append(fields, jsonField{key: conversationElapsedKey, value: strconv.AppendInt(nil, *conversation.ElapsedMS, 10)})
	}
	if conversation.RemainingMS != nil && *conversation.RemainingMS >= 0 {
		fields = append(fields, jsonField{key: conversationRemainKey, value: strconv.AppendInt(nil, *conversation.RemainingMS, 10)})
	}
	without := encodeJSONObject(fields)
	if len(without) > room {
		return nil
	}
	message := conversation.Message
	if message == "" || !utf8.ValidString(message) {
		return without
	}
	value, _ := cutMetaString(message, room-len(without)-len(`,"":`)-len(conversationMessageKey))
	if value == nil {
		return without
	}
	fields = append(fields[:messageAt], append([]jsonField{{key: conversationMessageKey, value: value}}, fields[messageAt:]...)...)
	return encodeJSONObject(fields)
}

// encodeToolTags returns the JSON array of the longest prefix of the storable tags (each
// non-empty UTF-8; others are skipped) that fits in room bytes, or nil when none fits.
func encodeToolTags(tags []string, room, maxBytes int) []byte {
	if len(tags) == 0 || room < len(`[""]`) {
		return nil
	}
	array := append(make([]byte, 0, min(room, 256)), '[')
	admitted := 0
	for _, tag := range tags {
		tag, ok := encodableMetaString(tag, maxBytes)
		if !ok {
			continue
		}
		size := len(array) + len(tag) + len(`""`) + len("]")
		if admitted > 0 {
			size++ // the comma
		}
		if size > room {
			break // a quick bound: the encoding is never shorter than the string and quotes
		}
		start := len(array)
		if admitted > 0 {
			array = append(array, ',')
		}
		array = appendJSONString(array, tag)
		if len(array)+len("]") > room {
			array = array[:start]
			break
		}
		admitted++
	}
	if admitted == 0 {
		return nil
	}
	return append(array, ']')
}

// cutMetaString returns the JSON string encoding of value (valid UTF-8) when it takes at most
// limit bytes, quotes included; otherwise the encoding of its longest rune prefix followed by
// metaCutMarker that does, with cut true, or nil when not even one rune and the marker fit.
// Each rune is escaped exactly as appendJSONString escapes it.
func cutMetaString(value string, limit int) (encoded []byte, cut bool) {
	if limit < len(`""`) {
		return nil, len(value) > 0
	}
	encoded = make([]byte, 0, min(limit, len(value)+len(`""`)))
	encoded = append(encoded, '"')
	cutAt := -1 // the length of the longest prefix encoding that still leaves room for the marker
	var scratch [16]byte
	for offset := 0; offset < len(value); {
		_, size := utf8.DecodeRuneInString(value[offset:])
		character := appendJSONString(scratch[:0], value[offset:offset+size])
		character = character[1 : len(character)-1]
		if len(encoded)+len(character)+len(`"`) > limit {
			if cutAt < 0 {
				return nil, true
			}
			encoded = append(encoded[:cutAt], metaCutMarker...)
			return append(encoded, '"'), true
		}
		encoded = append(encoded, character...)
		if len(encoded)+len(metaCutMarker)+len(`"`) <= limit {
			cutAt = len(encoded)
		}
		offset += size
	}
	return append(encoded, '"'), false
}

// decodeToolMeta reads a tool sub-object: absent unless it is an object of version
// MetaVersion with a boolean ok. Every other known field with a wrong type or value is left
// out on its own; unknown fields are ignored.
func decodeToolMeta(raw []byte) *ToolMeta {
	fields, err := objectFieldsValid(raw)
	if err != nil {
		return nil
	}
	version, exists := fieldValue(fields, toolVersionKey)
	if !exists {
		return nil
	}
	if number, ok := safeInteger(version, true); !ok || number != MetaVersion {
		return nil
	}
	okRaw, exists := fieldValue(fields, toolOKKey)
	if !exists || (string(okRaw) != "true" && string(okRaw) != "false") {
		return nil
	}
	tool := ToolMeta{V: MetaVersion, OK: string(okRaw) == "true"}
	for _, field := range [...]struct {
		key   string
		value *string
	}{
		{toolCodeKey, &tool.Code},
		{toolStatusKey, &tool.Status},
		{toolStateKey, &tool.State},
		{toolSignalKey, &tool.Signal},
		{toolAgentKey, &tool.Agent},
		{toolTranscriptKey, &tool.Transcript},
		{toolCallerTranscriptKey, &tool.CallerTranscript},
		{toolModelKey, &tool.Model},
		{toolSummaryKey, &tool.Summary},
		{toolRefKey, &tool.Ref},
		{toolRefTranscriptKey, &tool.RefTranscript},
	} {
		if value, exists := fieldValue(fields, field.key); exists {
			*field.value, _ = metaString(value)
		}
	}
	if value, exists := fieldValue(fields, toolExitCodeKey); exists {
		if code, ok := metaSignedInteger(value); ok {
			exitCode := int(code)
			tool.ExitCode = &exitCode
		}
	}
	if value, exists := fieldValue(fields, toolTruncatedKey); exists {
		tool.Truncated = string(value) == "true"
	}
	if value, exists := fieldValue(fields, toolMSKey); exists {
		tool.MS, _ = safeInteger(value, true)
	}
	if value, exists := fieldValue(fields, toolTagsKey); exists {
		tool.Tags = decodeToolTags(value)
	}
	if value, exists := fieldValue(fields, toolConversationKey); exists {
		tool.Conversation = decodeToolConversation(value)
	}
	return &tool
}

// decodeToolTags reads a non-empty array of UTF-8 strings; anything else is nil.
func decodeToolTags(raw []byte) []string {
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var tags []string
	err := arrayValuesValid(raw, func(value []byte) error {
		tag, ok := metaString(value)
		if !ok {
			return errNotJSONObject // any error stops the walk; the tags are dropped
		}
		tags = append(tags, tag)
		return nil
	})
	if err != nil {
		return nil
	}
	return tags
}

// decodeToolConversation reads a conversation object: absent without a non-empty reason; a
// message or time with a wrong type or value is left out on its own.
func decodeToolConversation(raw []byte) *AsyncConversation {
	fields, err := objectFieldsValid(raw)
	if err != nil {
		return nil
	}
	reasonRaw, _ := fieldValue(fields, conversationReasonKey)
	reason, ok := metaString(reasonRaw)
	if !ok {
		return nil
	}
	conversation := AsyncConversation{Reason: reason}
	if value, exists := fieldValue(fields, conversationMessageKey); exists {
		conversation.Message, _ = metaString(value)
	}
	for _, field := range [...]struct {
		key   string
		value **int64
	}{
		{conversationElapsedKey, &conversation.ElapsedMS},
		{conversationRemainKey, &conversation.RemainingMS},
	} {
		if value, exists := fieldValue(fields, field.key); exists {
			if number, ok := safeInteger(value, false); ok {
				*field.value = &number
			}
		}
	}
	return &conversation
}

// metaSignedInteger reads a JSON integer within the JavaScript safe range that an int holds.
func metaSignedInteger(raw []byte) (int64, bool) {
	value, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || value > maxJavaScriptSafeInteger || value < -maxJavaScriptSafeInteger || int64(int(value)) != value {
		return 0, false
	}
	return value, true
}
