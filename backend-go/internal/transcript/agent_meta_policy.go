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
	// TurnSettings writes the MetaSettings of InputMeta, when it has one.
	TurnSettings bool
	// UIHints writes the MetaUI of InputMeta, when it has one.
	UIHints bool
	// ToolResults writes the MetaTool of a function_call_output record, when InputMeta has one
	// for its call_id (ToolByCallID). User records never get it, nor tool records user data.
	ToolResults bool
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
	// ToolByCallID holds the tool result metadata of the batch's function_call_output records
	// by their call_id; a record without an entry (or with a nil one) gets no MetaField.
	ToolByCallID map[string]*ToolMeta
}

// AppendInputItemsWithMeta is AppendInputItemsAt with the caller's own MetadataPreferences and
// facts instead of the store's legacy options. All the user message records of the batch get
// the same MetaField value (one time, one set of facts).
func (s *TurnStore) AppendInputItemsWithMeta(preferences MetadataPreferences, meta InputMeta, items ...[]byte) (InputAppendResult, error) {
	return s.appendInputItems(inputAppend{items: items, preferences: preferences, meta: meta.Clone()})
}

// AppendSteerInputItemsWithMeta is AppendSteerInputItemsAt with the caller's own
// MetadataPreferences and facts.
func (s *TurnStore) AppendSteerInputItemsWithMeta(preferences MetadataPreferences, meta InputMeta, items ...[]byte) (InputAppendResult, error) {
	return s.appendInputItems(inputAppend{steer: true, items: items, preferences: preferences, meta: meta.Clone()})
}

// AppendInitiatingInputItemsWithMeta is AppendInputItemsWithMeta for the initiating input of a
// run, where the settings belong to one record only: the first user message of the batch that
// the web-ui projection shows (the same visibility rule as InputAppendResult.MessageOffset).
// That record alone carries the settings; every other user record of the batch carries the
// same stored time and ui hint and no settings, and records that are not user messages carry
// nothing. MessageOffset is the offset of that same record, not of the last visible one.
//
// prepared, when not nil, is offered instead of meta.Settings: it is written only when its
// complete provider and model pair is admitted (a valid pair, under prepared_primary, that
// fits the cap with the parts before it). Otherwise meta.Settings is written as in every other
// append, and when that is not available or does not fit no settings are written. Settings in
// the result is the value actually written, as it reads back; an empty Scope means none. A batch
// with no visible user message writes no settings and reports no offset and no settings. Both
// facts are copied when the append starts, as in AppendInputItemsWithMeta.
func (s *TurnStore) AppendInitiatingInputItemsWithMeta(preferences MetadataPreferences, meta InputMeta, prepared *SettingsMeta, items ...[]byte) (InputAppendResult, error) {
	offer := &initiatingOffer{}
	if prepared != nil {
		copied := *prepared
		offer.prepared = &copied
	}
	return s.appendInputItems(inputAppend{items: items, preferences: preferences, meta: meta.Clone(), initiating: offer})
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
	storedAt, ui := s.batchStoredAtAndUI(preferences, meta)
	var settings *SettingsMeta
	if preferences.TurnSettings {
		settings = meta.Settings
	}
	return encodeRecordMeta(storedAt, ui, settings, preferences.MaxBytes)
}

// batchStoredAtAndUI is the part of a batch's MetaField that every user record shares: the
// stored time, read once, and the ui hint, each only when its preference is set.
func (s *TurnStore) batchStoredAtAndUI(preferences MetadataPreferences, meta InputMeta) (string, *UIMeta) {
	var (
		storedAt string
		ui       *UIMeta
	)
	if preferences.UserTimestamp {
		storedAt = s.now().UTC().Format(metaStoredAtLayout)
	}
	if preferences.UIHints {
		ui = meta.UI
	}
	return storedAt, ui
}

// initiatingMeta returns the MetaField value of the user records of an initiating batch that
// carry no settings, the value of its representative record, and the settings that value
// admitted. Both values share one stored time and ui hint. The caller uses the representative
// value for one record only, so a batch with no visible user message carries no settings. The
// prepared offer is used only when it was admitted whole with its provider and model pair (read
// back from the value, so a selector normalization or a cap drop is what is reported);
// otherwise the requested settings are written as any append writes them, and what they
// admitted is reported. Like batchMeta it runs once per batch under the store lock and never
// fails.
func (s *TurnStore) initiatingMeta(preferences MetadataPreferences, meta InputMeta, prepared *SettingsMeta) (others, representative []byte, admitted SettingsMeta) {
	storedAt, ui := s.batchStoredAtAndUI(preferences, meta)
	others = encodeRecordMeta(storedAt, ui, nil, preferences.MaxBytes)
	if !preferences.TurnSettings {
		return others, others, SettingsMeta{}
	}
	if prepared != nil {
		value := encodeRecordMeta(storedAt, ui, prepared, preferences.MaxBytes)
		// The codec reads the pair whole and only under prepared_primary, so a provider is a lock.
		if got := admittedSettings(value); got.Provider != "" {
			return others, value, got
		}
	}
	value := encodeRecordMeta(storedAt, ui, meta.Settings, preferences.MaxBytes)
	return others, value, admittedSettings(value)
}

// admittedSettings reads the settings part back from an encoded MetaField value; the zero
// value when there is none.
func admittedSettings(value []byte) SettingsMeta {
	if value == nil {
		return SettingsMeta{}
	}
	if settings := decodeMeta(value, true).Settings; settings != nil {
		return *settings
	}
	return SettingsMeta{}
}

// ResponseCommitOptions holds a caller's complete optional metadata choice and run identity for
// one committed response record. It is a value owned by the caller: only Metadata.UIHints and
// Metadata.MaxBytes affect the response, and only RunTurnID is written (as a trailing
// __agent_meta.ui object with version and turn_id). The zero value writes nothing, never
// inheriting store-level UserTimestamp or MetaMaxBytes defaults.
type ResponseCommitOptions struct {
	Metadata  MetadataPreferences
	RunTurnID string
}

func responseMetaValue(options ResponseCommitOptions) []byte {
	if !options.Metadata.UIHints || options.RunTurnID == "" {
		return nil
	}
	return encodeRecordMeta("", &UIMeta{TurnID: options.RunTurnID}, nil, options.Metadata.MaxBytes)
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
// values, the ToolByCallID map and every ToolMeta in it (ToolMeta.Clone) are copied, nil stays
// nil, and the strings are shared because they are immutable.
func (m InputMeta) Clone() InputMeta {
	if m.Settings != nil {
		copied := *m.Settings
		m.Settings = &copied
	}
	if m.UI != nil {
		copied := *m.UI
		m.UI = &copied
	}
	if m.ToolByCallID != nil {
		tools := make(map[string]*ToolMeta, len(m.ToolByCallID))
		for callID, tool := range m.ToolByCallID {
			if tool != nil {
				copied := tool.Clone()
				tool = &copied
			}
			tools[callID] = tool
		}
		m.ToolByCallID = tools
	}
	return m
}
