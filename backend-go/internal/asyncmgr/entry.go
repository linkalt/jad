package asyncmgr

import (
	"encoding/json"
	"slices"
)

// envelopeBytes is reserved in every response for the fields around the entries.
const envelopeBytes = 256

// shortSummaryBytes is the summary kept beside a detail in a record.
const shortSummaryBytes = 96

func entryOf(rec Record, summaryLimit, detailLimit int) Entry {
	e := Entry{ID: rec.ID, Kind: rec.Kind, State: rec.State, OK: rec.OK, Code: rec.Code, Reason: rec.Reason,
		Label: rec.Label, Tags: slices.Clone(rec.Tags), Cut: rec.Cut, Bytes: rec.Bytes, Ref: rec.Ref, RefError: rec.RefError, RefTranscript: rec.RefTranscript, ResumedFrom: rec.ResumedFrom, ConfigNote: rec.ConfigNote}
	e.Summary, e.Cut = cutUTF8(rec.Summary, summaryLimit)
	e.Cut = e.Cut || rec.Cut
	if rec.Detail != "" {
		// The record's result text is what the model gets; the summary is only a short form of
		// it, so its own cut says nothing about the result: the result is cut when the driver
		// shortened it or the record or this response could not hold it all.
		var cut bool
		e.Summary, cut = cutUTF8(rec.Detail, detailLimit)
		e.Cut = cut || rec.DetailCut || rec.SrcCut
	}
	if rec.State.Terminal() {
		e.T = formatTime(rec.EndedAt)
	} else {
		e.T = formatTime(rec.StartedAt)
	}
	return e
}

// detailLimit is the most result text a record keeps and an entry delivers: what is left of
// a response after the envelope and the fixed fields of one entry, the same for wait and status.
func (m *Manager) detailLimit() int {
	return int(m.cfg.ResponseMaxBytes) - envelopeBytes - EntryOverheadBytes
}

func encodedSize(v any) int {
	data, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(data)
}

// fitEntry makes an entry that alone exceeds budget fit it. The resume fields go first, the
// config note before the resumed_from reference, since they are informational; then the
// transcript reference, which is only a pointer to where the work can be read (ref, the saved
// result, and ref_error, a short code, stay); then tags are omitted as a whole; finally only
// the summary shrinks; a summary that cannot be made to fit is dropped, and then the label
// shrinks the same way. The id, kind, state, ok, code, reason, ref and ref_error fields are
// never cut (a cut ref would no longer name the result file), so an entry made of those
// alone can still exceed budget: the one place a response can overshoot, which the delivery
// of a signal allows (popLocked).
func fitEntry(e Entry, budget int) Entry {
	if encodedSize(e) <= budget {
		return e
	}
	if encodedSize(e) > budget && e.ConfigNote != "" {
		e.ConfigNote, e.Cut = "", true
	}
	if encodedSize(e) > budget && e.ResumedFrom != "" {
		e.ResumedFrom, e.Cut = "", true
	}
	if encodedSize(e) > budget && e.RefTranscript != "" {
		e.RefTranscript, e.Cut = "", true
	}
	if encodedSize(e) > budget && len(e.Tags) > 0 {
		e.Tags, e.Cut = nil, true
	}
	for encodedSize(e) > budget && e.Summary != "" {
		e.Summary = shrinkToFit(&e, e.Summary, budget)
	}
	for encodedSize(e) > budget && e.Label != "" {
		e.Label = shrinkToFit(&e, e.Label, budget)
	}
	return e
}

// shrinkToFit returns text (a field of e) cut by about the excess of e over budget, at a
// character boundary, and marks e cut. The caller repeats it until e fits or text is empty.
func shrinkToFit(e *Entry, text string, budget int) string {
	excess := encodedSize(*e) - budget
	keep := len(text) - excess - 1
	if keep < 0 {
		keep = 0
	}
	if keep >= len(text) {
		keep = len(text) - 1
	}
	text, _ = cutUTF8(text, keep)
	e.Cut = true
	return text
}
