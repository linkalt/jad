package transcript

import "strings"

const (
	// MetaAnsweringModel is the MetaField sub-key of a committed response record holding an
	// AnsweringModelMeta: the execution identity the application observed for the attempt that
	// produced that response. It is the response's own snapshot, written once with the record: a
	// reader never resolves it against a catalog, model file or the requested settings, and a
	// record without it simply has no recorded answering model.
	MetaAnsweringModel = "answering_model"
	// AnsweringProviderMaxBytes, AnsweringModelMaxBytes and AnsweringEffortMaxBytes bound the
	// display identifiers of an AnsweringModelMeta (their longest legitimate shapes, such as a
	// namespaced or fine-tuned model ID, fit well inside).
	AnsweringProviderMaxBytes = 64
	AnsweringModelMaxBytes    = 256
	AnsweringEffortMaxBytes   = 32
)

// AnsweringModelMeta is version 1 of MetaAnsweringModel. Provider is the serving provider
// identifier known to the application and Model the model identifier sent to that provider;
// both are required for an identity to be known. ReasoningEffort is the explicit supported
// effort observed on that request: "" means not observed (a provider default is not "none"),
// and an explicit "none" is a value. It carries no path, alias, requested selector, endpoint,
// credential or request field.
type AnsweringModelMeta struct {
	Provider        string
	Model           string
	ReasoningEffort string
}

// Clone returns a copy sharing no memory with m; nil stays nil.
func (m *AnsweringModelMeta) Clone() *AnsweringModelMeta {
	if m == nil {
		return nil
	}
	copied := *m
	return &copied
}

// AdmitAnsweringModel returns the observation exactly as a response committed with options
// would store and ReadMeta would read it back, or nil when that commit would not store one:
// the run owner's Metadata.TurnSettings is off, the identity is not known or not storable, or
// the part does not fit Metadata.MaxBytes after ui (which keeps priority). A caller outside the
// writer, such as a live view, claims an observation only through this result. It is
// independent of Metadata.UIHints and never fails. The result is a copy.
func AdmitAnsweringModel(options ResponseCommitOptions) *AnsweringModelMeta {
	_, admitted := responseMeta(options)
	return admitted
}

// normalizeAnsweringModel returns a copy holding only what can be stored truthfully, or nil
// when the identity is not known: provider and model must both be valid, while an effort that
// is not valid is left out on its own.
func normalizeAnsweringModel(m *AnsweringModelMeta) *AnsweringModelMeta {
	if m == nil || !validAnsweringIdentifier(m.Provider, AnsweringProviderMaxBytes, false) ||
		!validAnsweringIdentifier(m.Model, AnsweringModelMaxBytes, true) {
		return nil
	}
	normalized := AnsweringModelMeta{Provider: m.Provider, Model: m.Model}
	if validAnsweringEffort(m.ReasoningEffort) {
		normalized.ReasoningEffort = m.ReasoningEffort
	}
	return &normalized
}

func validAnsweringEffort(effort string) bool {
	if effort == "" || len(effort) > AnsweringEffortMaxBytes {
		return false
	}
	for index := 0; index < len(effort); index++ {
		if !answeringIdentifierByte(effort[index], false) {
			return false
		}
	}
	return true
}

// validAnsweringIdentifier accepts a non-empty ASCII identifier of at most maxBytes made of
// letters, digits and . _ -, plus / : @ + ~ when namespaced (a model identifier such as
// "org/name:tag"). It refuses whitespace, control, quote and non-ASCII bytes and anything that
// looks like a URL, so a path, endpoint or free text cannot pass as an identifier.
func validAnsweringIdentifier(value string, maxBytes int, namespaced bool) bool {
	if value == "" || len(value) > maxBytes || strings.Contains(value, "://") {
		return false
	}
	for index := 0; index < len(value); index++ {
		if !answeringIdentifierByte(value[index], namespaced) {
			return false
		}
	}
	return true
}

func answeringIdentifierByte(b byte, namespaced bool) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '.', b == '_', b == '-':
		return true
	case namespaced && (b == '/' || b == ':' || b == '@' || b == '+' || b == '~'):
		return true
	}
	return false
}

// encodeAnsweringModelMeta returns the sub-object of a normalized observation, or nil.
func encodeAnsweringModelMeta(m *AnsweringModelMeta) []byte {
	if m == nil {
		return nil
	}
	fields := []jsonField{
		{key: metaVersionKey, value: []byte("1")},
		{key: metaProviderKey, value: appendJSONString(nil, m.Provider)},
		{key: metaModelKey, value: appendJSONString(nil, m.Model)},
	}
	if m.ReasoningEffort != "" {
		fields = append(fields, jsonField{key: metaReasoningKey, value: encodeJSONObject([]jsonField{{key: metaEffortKey, value: appendJSONString(nil, m.ReasoningEffort)}})})
	}
	return encodeJSONObject(fields)
}

// decodeAnsweringModelMeta reads an answering_model sub-object: absent without a supported
// version or without a valid provider and model; an effort that is not valid is left out on its
// own and unknown fields are ignored.
func decodeAnsweringModelMeta(raw []byte) *AnsweringModelMeta {
	fields := versionedFields(raw)
	if fields == nil {
		return nil
	}
	var observed AnsweringModelMeta
	if value, exists := fieldValue(fields, metaProviderKey); exists {
		observed.Provider, _ = metaString(value)
	}
	if value, exists := fieldValue(fields, metaModelKey); exists {
		observed.Model, _ = metaString(value)
	}
	if value, exists := fieldValue(fields, metaReasoningKey); exists {
		if reasoning, err := objectFieldsValid(value); err == nil {
			if effort, exists := fieldValue(reasoning, metaEffortKey); exists {
				observed.ReasoningEffort, _ = metaString(effort)
			}
		}
	}
	return normalizeAnsweringModel(&observed)
}
