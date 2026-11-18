package transcript

// MetadataPreferences is the complete, explicit choice of one caller about the optional
// MetaField data of the user records one append writes. It is a value the caller owns: every
// flag is its own, false means off (never "inherit the store's setting"), and nothing here is
// shared with other callers of the same TurnStore. The zero value writes nothing.
//
// The legacy appends (AppendInputItems, AppendInputItemsAt, AppendSteerInputItemsAt) do not
// take one: they write the stored time only, from TurnStoreOptions.UserTimestamp and MetaMaxBytes.
type MetadataPreferences struct {
	// UserTimestamp writes MetaStoredAt.
	UserTimestamp bool
	// TurnSettings writes the MetaSettings of InputMeta, when it has one, and the
	// MetaAnsweringModel of a committed response (ResponseCommitOptions.AnsweringModel).
	TurnSettings bool
	// UIHints writes the MetaUI of InputMeta, when it has one.
	UIHints bool
	// MaxBytes caps the encoded MetaField value; zero or less means DefaultMetaMaxBytes, and it
	// is never above MetaEnvelopeMaxBytes (the codec admits parts whole by priority).
	MaxBytes int
}

// InputMeta holds the typed facts a caller offers for the user records of one append. A nil
// part is not offered. A part is written only when the matching MetadataPreferences flag is
// set, and a fact that cannot be stored truthfully is left out (see encodeRecordMeta): metadata
// never makes an append fail. The appends copy the facts when they start (Clone); a caller that
// owns them for longer, such as a session operation, takes its own copy with Clone first.
type InputMeta struct {
	Settings *SettingsMeta
	UI       *UIMeta
}

// AppendInputItemsWithMeta is AppendInputItemsAt with the caller's own MetadataPreferences and
// facts instead of the store's legacy options. All the user message records of the batch get
// the same MetaField value (one time, one set of facts).
func (s *TurnStore) AppendInputItemsWithMeta(preferences MetadataPreferences, meta InputMeta, items ...[]byte) (InputAppendResult, error) {
	return s.appendInputItems(false, items, preferences, meta.Clone())
}

// AppendSteerInputItemsWithMeta is AppendSteerInputItemsAt with the caller's own
// MetadataPreferences and facts.
func (s *TurnStore) AppendSteerInputItemsWithMeta(preferences MetadataPreferences, meta InputMeta, items ...[]byte) (InputAppendResult, error) {
	return s.appendInputItems(true, items, preferences, meta.Clone())
}

// legacyMetadataPreferences is what the appends without preferences write: the stored time
// only, as the store's options say.
func (s *TurnStore) legacyMetadataPreferences() MetadataPreferences {
	if s == nil {
		return MetadataPreferences{} // appendInputItems reports the uninitialized store
	}
	return MetadataPreferences{UserTimestamp: s.options.UserTimestamp, MaxBytes: s.options.MetaMaxBytes}
}

// batchMeta returns the MetaField value of one input batch, or nil when the preferences select
// nothing that is available or fits. It is called once per batch under the store lock, before the
// append, so a record is never written with another value than the rest of its batch. The facts
// were copied when the append was called (InputMeta.Clone), so a caller that reuses its structs
// while the append waits for the store lock cannot change the value.
func (s *TurnStore) batchMeta(preferences MetadataPreferences, meta InputMeta) []byte {
	var (
		storedAt string
		ui       *UIMeta
		settings *SettingsMeta
	)
	if preferences.UserTimestamp {
		storedAt = s.now().UTC().Format(metaStoredAtLayout)
	}
	if preferences.UIHints {
		ui = meta.UI
	}
	if preferences.TurnSettings {
		settings = meta.Settings
	}
	return encodeRecordMeta(storedAt, ui, settings, preferences.MaxBytes)
}

// ResponseCommitOptions holds a caller's complete optional metadata choice and run identity for
// one committed response record. It is a value owned by the caller: Metadata.UIHints writes the
// RunTurnID as a trailing __agent_meta.ui object (version and turn_id), Metadata.TurnSettings
// writes AnsweringModel as __agent_meta.answering_model (the two are independent), and
// Metadata.MaxBytes caps the value, admitting ui before answering_model. The zero value writes
// nothing, never inheriting store-level UserTimestamp or MetaMaxBytes defaults.
type ResponseCommitOptions struct {
	Metadata  MetadataPreferences
	RunTurnID string
	// AnsweringModel is the execution identity the application observed for the attempt that
	// produced this response; nil is not observed. An observation that is not storable is left
	// out without failing the commit (see AdmitAnsweringModel).
	AnsweringModel *AnsweringModelMeta
}

// responseMeta returns the MetaField value of one response record and the observation it
// holds, which is the single calculation behind the writer and AdmitAnsweringModel.
func responseMeta(options ResponseCommitOptions) ([]byte, *AnsweringModelMeta) {
	var parts metaParts
	if options.Metadata.UIHints && options.RunTurnID != "" {
		parts.ui = &UIMeta{TurnID: options.RunTurnID}
	}
	if options.Metadata.TurnSettings {
		parts.answering = normalizeAnsweringModel(options.AnsweringModel)
	}
	value, admitted := encodeMetaParts(parts, options.Metadata.MaxBytes)
	if !admitted {
		return value, nil
	}
	return value, parts.answering
}

func responseMetaValue(options ResponseCommitOptions) []byte {
	value, _ := responseMeta(options)
	return value
}

func completionSuffix(options ResponseCommitOptions) []byte {
	meta := responseMetaValue(options)
	if meta == nil {
		return []byte("]}}\n")
	}
	suffix := make([]byte, 0, len("]},\""+MetaField+"\":")+len(meta)+len("}\n"))
	suffix = append(suffix, "]},\""...)
	suffix = append(suffix, MetaField...)
	suffix = append(suffix, "\":"...)
	suffix = append(suffix, meta...)
	suffix = append(suffix, "}\n"...)
	return suffix
}

// Clone returns a copy that shares no memory with the caller's structs: the Settings and UI
// values are copied, nil stays nil, and the strings are shared because they are immutable.
func (m InputMeta) Clone() InputMeta {
	if m.Settings != nil {
		copied := *m.Settings
		m.Settings = &copied
	}
	if m.UI != nil {
		copied := *m.UI
		m.UI = &copied
	}
	return m
}
