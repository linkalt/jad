package native

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// Scopes of a pattern-list cursor: one record type, or every type the policy allows. The
// overview scope belongs to the no-parameter listing only and is never read by ListPatterns.
const (
	recordsScopeType     = "type"
	recordsScopeAll      = "all"
	recordsScopeOverview = "overview"
)

// What ListDefault uses when a caller builds settings without the matching limits; settings
// from configuration always carry them (see sessionfs.NativeRecordsSettings).
const (
	recordsFallbackListPerType int64 = 3
	recordsFallbackListLimit   int64 = 20
)

// recordsPatternCursor is the stored cursor (v 2) of the records tool list. Unlike the typed
// v 1 cursor it names its scope, so an all-types listing has an empty Type only in scope
// "all", and it binds the original pattern array rather than an object filter. Patterns is
// always present: an empty array means unrestricted and is not the same as omitted.
type recordsPatternCursor struct {
	V                 int      `json:"v"`
	Scope             string   `json:"scope"`
	Type              string   `json:"type,omitempty"`
	Order             string   `json:"order"`
	Patterns          []string `json:"patterns"`
	FilterFingerprint string   `json:"filterFingerprint"`
	Last              string   `json:"last"`
	// The overview orders by update moment, not by name, so its cursor also keeps the update
	// stamp and sequence of Last, which lets it resume when that record is gone or has moved.
	LastHasStamp bool   `json:"lastHasStamp,omitempty"`
	LastStamp    string `json:"lastStamp,omitempty"`
	LastHasSeq   bool   `json:"lastHasSeq,omitempty"`
	LastSeq      uint64 `json:"lastSeq,omitempty"`
}

// recordsPatternsFingerprint hashes the JSON form of a pattern array, which keeps element
// boundaries, order and case, so two different arrays never share a fingerprint by joining.
func recordsPatternsFingerprint(patterns []string) (string, error) {
	encoded, err := json.Marshal(patterns)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// recordsPositionIsWellFormed checks a v 2 cursor position without touching the disk: it
// must be "<type>/<name>" where the name is a record file name of exactly that type, and
// with a typed scope that type is the scope's.
func recordsPositionIsWellFormed(scopeType, last string) bool {
	recordType, name, ok := strings.Cut(last, "/")
	if !ok || !recordsTypePattern.MatchString(recordType) || (scopeType != "" && recordType != scopeType) {
		return false
	}
	return recordsFilenamePattern.MatchString(name) && strings.HasPrefix(name, recordType+"-")
}

// parsePatternCursor decodes and checks a v 2 cursor. The position is checked structurally
// only: the record it names may be gone by now.
func parsePatternCursor(data []byte) (*recordsPatternCursor, error) {
	invalid := &RecordsStoreError{Message: "record cursor is invalid"}
	var cursor recordsPatternCursor
	if err := json.Unmarshal(data, &cursor); err != nil || cursor.V != 2 || (cursor.Order != "newest" && cursor.Order != "oldest") || cursor.Patterns == nil || cursor.FilterFingerprint == "" {
		return nil, invalid
	}
	switch cursor.Scope {
	case recordsScopeType:
		if !recordsTypePattern.MatchString(cursor.Type) || !recordsPositionIsWellFormed(cursor.Type, cursor.Last) {
			return nil, invalid
		}
	case recordsScopeAll:
		if cursor.Type != "" || !recordsPositionIsWellFormed("", cursor.Last) {
			return nil, invalid
		}
	case recordsScopeOverview:
		if cursor.Type != "" || cursor.Order != "newest" || len(cursor.Patterns) != 0 || !recordsPositionIsWellFormed("", cursor.Last) ||
			(cursor.LastHasStamp != recordsStampPattern.MatchString(cursor.LastStamp)) ||
			(cursor.LastHasSeq != (cursor.LastSeq >= 1 && cursor.LastSeq <= recordsMaxSequence)) || (!cursor.LastHasSeq && cursor.LastSeq != 0) {
			return nil, invalid
		}
	default:
		return nil, invalid
	}
	fingerprint, err := recordsPatternsFingerprint(cursor.Patterns)
	if err != nil || fingerprint != cursor.FilterFingerprint {
		return nil, invalid
	}
	return &cursor, nil
}

// readToolCursor reads a stored cursor for the records tool list, which accepts the v 2
// format and the original v 1 format. Exactly one of the two results is set on success.
func (s *RecordsStore) readToolCursor(value any, policy sessionfs.NativeRecordsSettings) (*recordsStoredCursor, *recordsPatternCursor, error) {
	data, err := s.readCursorFile(value, policy)
	if err != nil {
		return nil, nil, err
	}
	var head struct {
		V int `json:"v"`
	}
	if json.Unmarshal(data, &head) == nil && head.V == 2 {
		tool, err := parsePatternCursor(data)
		return nil, tool, err
	}
	stored, err := parseStoredCursor(data)
	return stored, nil, err
}

func (s *RecordsStore) createPatternCursor(recordType, order string, patterns []string, fingerprint, last string, policy sessionfs.NativeRecordsSettings) (string, error) {
	cursor := recordsPatternCursor{V: 2, Scope: recordsScopeAll, Type: recordType, Order: order, Patterns: patterns, FilterFingerprint: fingerprint, Last: last}
	if recordType != "" {
		cursor.Scope = recordsScopeType
	}
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return s.writeCursor(data, policy)
}

// ListPatterns is the records tool's list. recordType "" lists every type the policy allows,
// and a type lists only that type; patterns match keys and values (see recordsValuePatterns),
// where nil means "not given" (a cursor's patterns apply, else none) and an empty slice
// means no restriction. It is one locked scan in creation order across the scope, with one
// set of scan and page budgets, and its cursor records the scope, order, patterns and the
// last record handled. A typed cursor of the original format without a filter, query or
// exclusions also continues here; any other old cursor is refused, as is a cursor whose
// scope, order or patterns differ from the request.
func (s *RecordsStore) ListPatterns(recordType string, patterns []string, limit int64, requestedOrder, token any, policy sessionfs.NativeRecordsSettings) (RecordsListResult, error) {
	var result RecordsListResult
	err := s.withLock(func() error {
		invalid := &RecordsStoreError{Message: "record cursor is invalid"}
		if recordType != "" {
			if err := s.checkType(recordType, policy); err != nil {
				return err
			}
		}
		legacy := parseRecordsLegacyCursor(token)
		var stored *recordsStoredCursor
		var tool *recordsPatternCursor
		if token != nil && legacy == nil {
			var err error
			if stored, tool, err = s.readToolCursor(token, policy); err != nil {
				return err
			}
			// An overview cursor orders by update moment and is not a position in this list.
			if tool != nil && tool.Scope == recordsScopeOverview {
				return invalid
			}
		}
		effective := patterns
		if effective == nil {
			effective = []string{}
			if tool != nil {
				effective = tool.Patterns
			}
		}
		// The patterns are bounded before anything is discovered or read, including the ones
		// a cursor brings back, as the limits may be tighter now than when it was made.
		prepared, err := newRecordsValuePatterns(effective, policy)
		if err != nil {
			return err
		}
		order, err := recordsOrder(requestedOrder, legacy, stored)
		if err != nil {
			return err
		}
		if requestedOrder == nil && tool != nil {
			order = tool.Order
		}
		fingerprint, err := recordsPatternsFingerprint(effective)
		if err != nil {
			return err
		}
		last := ""
		switch {
		case legacy != nil || stored != nil:
			// Only an unfiltered typed list of the original format continues here.
			unfiltered, err := recordsFilterFingerprint(map[string]any{}, nil)
			if err != nil {
				return err
			}
			cursorType, cursorOrder, cursorFilter := "", "", ""
			if legacy != nil {
				cursorType, cursorOrder, cursorFilter, last = legacy.Type, legacy.Order, legacy.Filter, legacy.Last
			} else {
				cursorType, cursorOrder, cursorFilter, last = stored.Type, stored.Order, stored.FilterFingerprint, stored.Last
			}
			if cursorType != recordType || cursorOrder != order || cursorFilter != unfiltered || len(effective) != 0 {
				return invalid
			}
		case tool != nil:
			if tool.Type != recordType || tool.Order != order || tool.FilterFingerprint != fingerprint {
				return invalid
			}
			last = tool.Last
		}
		if limit < 1 {
			limit = policy.ListLimit
		}
		if limit > policy.MaxListLimit {
			limit = policy.MaxListLimit
		}
		candidates, err := s.orderedRecordCandidates(recordType, order, policy)
		if err != nil {
			return err
		}
		positionIndex, positionFound := recordsPosition(candidates, recordType, last, order)
		start := positionIndex
		if legacy != nil && legacy.V == 1 && positionFound {
			start--
		}
		scan, err := s.scanRecords(candidates[max(0, start+1):], limit, policy, func(_ map[string]any, value *recordsJSONValue) bool {
			return prepared.matches(value)
		})
		if err != nil {
			return err
		}
		nextCursor := ""
		if scan.stopped && scan.position != "" {
			nextCursor, err = s.createPatternCursor(recordType, order, effective, fingerprint, scan.position, policy)
			if err != nil {
				return err
			}
		}
		result = RecordsListResult{Items: scan.items, NextCursor: nextCursor, Warnings: scan.warnings, HasMore: scan.stopped}
		return nil
	})
	return result, err
}

// ListDefault is the records tool's no-parameter listing: every policy-permitted type in
// ascending order, each with at most policy.DefaultListPerType of its most recently updated
// records, most recently updated first. It is one locked scan with the page, scan and byte
// budgets of every list; when they end the page early, the cursor continues in the same
// order. token is nil or the cursor of an earlier ListDefault page: any other cursor, of the
// typed or all-types lists, is refused.
func (s *RecordsStore) ListDefault(token any, policy sessionfs.NativeRecordsSettings) (RecordsListResult, error) {
	var result RecordsListResult
	err := s.withLock(func() error {
		var boundary *recordsPatternCursor
		if token != nil {
			stored, tool, err := s.readToolCursor(token, policy)
			if err != nil {
				return err
			}
			if stored != nil || tool == nil || tool.Scope != recordsScopeOverview {
				return &RecordsStoreError{Message: "record cursor is invalid"}
			}
			boundary = tool
		}
		perTypeCap := policy.DefaultListPerType
		if perTypeCap < 1 {
			perTypeCap = recordsFallbackListPerType
		}
		limit := policy.ListLimit
		if limit < 1 {
			limit = recordsFallbackListLimit
		}
		if policy.MaxListLimit > 0 && limit > policy.MaxListLimit {
			limit = policy.MaxListLimit
		}
		overview, totals, err := s.overviewRecordCandidates(perTypeCap, policy, boundary == nil)
		if err != nil {
			return err
		}
		if boundary != nil {
			recordType, name, _ := strings.Cut(boundary.Last, "/")
			overview = overview[recordsOverviewPosition(overview, recordsOverviewCandidate{
				recordsCandidate: recordsCandidate{Type: recordType, Name: name},
				HasStamp:         boundary.LastHasStamp, Stamp: boundary.LastStamp,
				HasSeq: boundary.LastHasSeq, Seq: boundary.LastSeq,
			}):]
		}
		candidates := make([]recordsCandidate, len(overview))
		for index, candidate := range overview {
			candidates[index] = candidate.recordsCandidate
		}
		scan, err := s.scanRecords(candidates, limit, policy, func(map[string]any, *recordsJSONValue) bool { return true })
		if err != nil {
			return err
		}
		nextCursor := ""
		if scan.stopped && scan.position != "" {
			for _, candidate := range overview {
				if candidate.ref() == scan.position {
					if nextCursor, err = s.createOverviewCursor(candidate, policy); err != nil {
						return err
					}
					break
				}
			}
		}
		result = RecordsListResult{Items: scan.items, NextCursor: nextCursor, Warnings: scan.warnings, HasMore: scan.stopped}
		if boundary == nil {
			// Only the initial overview reports the per-type totals; a resumed page is unchanged.
			result.Totals = totals
		}
		return nil
	})
	return result, err
}

// createOverviewCursor stores the position of the last record handled by an overview page,
// with its update moment, as an unrestricted cursor of the overview scope.
func (s *RecordsStore) createOverviewCursor(last recordsOverviewCandidate, policy sessionfs.NativeRecordsSettings) (string, error) {
	patterns := []string{}
	fingerprint, err := recordsPatternsFingerprint(patterns)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(recordsPatternCursor{
		V: 2, Scope: recordsScopeOverview, Order: "newest", Patterns: patterns, FilterFingerprint: fingerprint, Last: last.ref(),
		LastHasStamp: last.HasStamp, LastStamp: last.Stamp, LastHasSeq: last.HasSeq, LastSeq: last.Seq,
	})
	if err != nil {
		return "", err
	}
	return s.writeCursor(data, policy)
}
