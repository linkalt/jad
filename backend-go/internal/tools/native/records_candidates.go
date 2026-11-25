package native

import (
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// recordsCandidate names one stored record file: its type directory and its file name.
// Candidates carry names only; the record body is read by the scan that walks them.
type recordsCandidate struct {
	Type string
	Name string
}

func (c recordsCandidate) ref() string {
	return c.Type + "/" + c.Name
}

// recordsCandidateKey is the part of the file name that orders records across types: the
// name after its exact "type-" prefix (stamp, global sequence when present, then uuid).
// A name without that prefix, which no stored record has, keeps its whole name.
func recordsCandidateKey(c recordsCandidate) string {
	if prefix := c.Type + "-"; strings.HasPrefix(c.Name, prefix) {
		return c.Name[len(prefix):]
	}
	return c.Name
}

// compareRecordsCandidates orders candidates by their name key and breaks ties by full ref,
// so it is a strict total order over distinct records. Inside one type it equals comparing
// the file names. Names are never parsed as numbers or times, so legacy names without the
// sequence group are compared as plain text.
func compareRecordsCandidates(a, b recordsCandidate) int {
	if c := strings.Compare(recordsCandidateKey(a), recordsCandidateKey(b)); c != 0 {
		return c
	}
	if a.Type == b.Type {
		return strings.Compare(a.Name, b.Name)
	}
	return strings.Compare(a.ref(), b.ref())
}

// recordsOrderSign is +1 for oldest (ascending) and -1 for newest, which reverses the whole
// comparison.
func recordsOrderSign(order string) int {
	if order == "newest" {
		return -1
	}
	return 1
}

// permittedRecordTypes lists the type directories that exist under the records root and that
// the policy allows. Only real, type-shaped directories count: hidden entries, files and
// symlinks are skipped. It creates nothing and runs inside the store lock.
func (s *RecordsStore) permittedRecordTypes(policy sessionfs.NativeRecordsSettings) ([]string, error) {
	if err := s.ensureRoot(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	types := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || s.checkType(entry.Name(), policy) != nil {
			continue
		}
		types = append(types, entry.Name())
	}
	return types, nil
}

// orderedRecordCandidates returns the record names of one type, or of every policy-permitted
// type when scopeType is empty, sorted in the given order. It reads directory listings only.
// The caller holds the store lock.
func (s *RecordsStore) orderedRecordCandidates(scopeType, order string, policy sessionfs.NativeRecordsSettings) ([]recordsCandidate, error) {
	types := []string{scopeType}
	if scopeType == "" {
		var err error
		if types, err = s.permittedRecordTypes(policy); err != nil {
			return nil, err
		}
	}
	candidates := make([]recordsCandidate, 0)
	for _, recordType := range types {
		names, err := s.files(recordType)
		if err != nil {
			return nil, err
		}
		candidates = slices.Grow(candidates, len(names))
		for _, name := range names {
			candidates = append(candidates, recordsCandidate{Type: recordType, Name: name})
		}
	}
	sign := recordsOrderSign(order)
	sort.Slice(candidates, func(i, j int) bool {
		return sign*compareRecordsCandidates(candidates[i], candidates[j]) < 0
	})
	return candidates, nil
}

// recordsBoundary turns a cursor position (a full ref) into the candidate it names. With a
// typed scope the scope's "type/" prefix is stripped, as a position of another type is not
// a ref of this scope; without one the ref is split at its first slash.
func recordsBoundary(scopeType, last string) recordsCandidate {
	if scopeType != "" {
		return recordsCandidate{Type: scopeType, Name: strings.TrimPrefix(last, scopeType+"/")}
	}
	if recordType, name, ok := strings.Cut(last, "/"); ok {
		return recordsCandidate{Type: recordType, Name: name}
	}
	return recordsCandidate{Name: last}
}

// recordsPosition finds where a cursor position sits in sorted candidates: the index of the
// candidate it names, or, when that record is gone, of the last candidate that sorts before
// it. The boundary is compared, never opened. It is -1 when nothing sorts before it or last
// is empty. found tells an exact hit from a deleted position.
func recordsPosition(candidates []recordsCandidate, scopeType, last, order string) (index int, found bool) {
	if last == "" {
		return -1, false
	}
	boundary := recordsBoundary(scopeType, last)
	// A position that is not shaped like a name of its type, which only a hand-made cursor
	// holds, is compared by whole name as the typed scan always did.
	compare := compareRecordsCandidates
	if recordsCandidateKey(boundary) == boundary.Name {
		compare = func(c, b recordsCandidate) int { return strings.Compare(c.Name, b.Name) }
	}
	sign := recordsOrderSign(order)
	first := sort.Search(len(candidates), func(i int) bool {
		return sign*compare(candidates[i], boundary) >= 0
	})
	if first < len(candidates) && compare(candidates[first], boundary) == 0 {
		return first, true
	}
	return first - 1, false
}

// recordsOverviewCandidate is a candidate with the moment it was last updated: the stamp and
// global sequence of its update entry, else those of its own file name. HasStamp and HasSeq
// are false for what a name does not carry (a legacy name has no sequence).
type recordsOverviewCandidate struct {
	recordsCandidate
	HasStamp bool
	Stamp    string
	HasSeq   bool
	Seq      uint64
}

// recordsNameStampAndSequence reads the creation stamp and global sequence out of a record
// file name "<type>-<stamp>-[<sequence>-]<uuid>.json". A part the name does not carry, or a
// name of another shape, gives false for it.
func recordsNameStampAndSequence(c recordsCandidate) (stamp string, hasStamp bool, sequence uint64, hasSequence bool) {
	prefix := c.Type + "-"
	if !strings.HasPrefix(c.Name, prefix) || !recordsFilenamePattern.MatchString(c.Name) {
		return "", false, 0, false
	}
	key := c.Name[len(prefix):]
	// A name of a longer, hyphenated type that merely starts with this type has no stamp here.
	if len(key) <= len(recordsStampLayout) || key[len(recordsStampLayout)] != '-' || !recordsStampPattern.MatchString(key[:len(recordsStampLayout)]) {
		return "", false, 0, false
	}
	stamp, rest := key[:len(recordsStampLayout)], key[len(recordsStampLayout)+1:]
	// A uuid and ".json" take 41 bytes; a sequence group "<16 digits>-" in front makes 58.
	if len(rest) == 41+17 {
		if value, err := strconv.ParseUint(rest[:16], 10, 64); err == nil {
			return stamp, true, value, true
		}
	}
	return stamp, true, 0, false
}

// newOverviewCandidate gives a candidate its update moment: the entry of its ref when it was
// updated, else what its file name says.
func newOverviewCandidate(c recordsCandidate, updates map[string]recordsUpdateEntry) recordsOverviewCandidate {
	if entry, updated := updates[c.ref()]; updated {
		return recordsOverviewCandidate{recordsCandidate: c, HasStamp: true, Stamp: entry.Stamp, HasSeq: true, Seq: entry.Seq}
	}
	stamp, hasStamp, sequence, hasSequence := recordsNameStampAndSequence(c)
	return recordsOverviewCandidate{recordsCandidate: c, HasStamp: hasStamp, Stamp: stamp, HasSeq: hasSequence, Seq: sequence}
}

// compareRecordsByUpdatedDesc orders the most recently updated first: a known stamp before
// none, a later stamp first, then a known sequence before none and a higher one first, and
// finally the reverse of compareRecordsCandidates, so it is a strict total order.
func compareRecordsByUpdatedDesc(a, b recordsOverviewCandidate) int {
	if a.HasStamp != b.HasStamp {
		if a.HasStamp {
			return -1
		}
		return 1
	}
	if c := strings.Compare(b.Stamp, a.Stamp); c != 0 {
		return c
	}
	if a.HasSeq != b.HasSeq {
		if a.HasSeq {
			return -1
		}
		return 1
	}
	if a.Seq != b.Seq {
		if a.Seq > b.Seq {
			return -1
		}
		return 1
	}
	return -compareRecordsCandidates(a.recordsCandidate, b.recordsCandidate)
}

// compareOverviewCandidates is the order of the overview: type ascending, then most recently
// updated first. It is a strict total order over distinct records.
func compareOverviewCandidates(a, b recordsOverviewCandidate) int {
	if c := strings.Compare(a.Type, b.Type); c != 0 {
		return c
	}
	return compareRecordsByUpdatedDesc(a, b)
}

// overviewRecordCandidates returns, for every policy-permitted type in ascending order, at
// most perTypeCap of its most recently updated records, each type capped on its own. It
// reads directory listings and the update index only. When collectTotals is set it also
// returns the live record count of every permitted type; otherwise the counts are nil and
// nothing is allocated for them. The caller holds the store lock.
func (s *RecordsStore) overviewRecordCandidates(perTypeCap int64, policy sessionfs.NativeRecordsSettings, collectTotals bool) ([]recordsOverviewCandidate, map[string]int64, error) {
	types, err := s.permittedRecordTypes(policy)
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(types)
	updates, err := s.readUpdateIndex()
	if err != nil {
		return nil, nil, err
	}
	candidates := make([]recordsOverviewCandidate, 0)
	// totals is the live record count of every permitted type, taken from the same
	// directory listing the sample is cut from (no extra filesystem access). A type the
	// policy names but that has no directory is zero; an unrestricted store invents none.
	var totals map[string]int64
	if collectTotals {
		totals = make(map[string]int64, len(types))
		for _, allowed := range policy.AllowedTypes {
			totals[allowed] = 0
		}
	}
	for _, recordType := range types {
		names, err := s.files(recordType)
		if err != nil {
			return nil, nil, err
		}
		if collectTotals {
			totals[recordType] = int64(len(names))
		}
		typed := make([]recordsOverviewCandidate, 0, len(names))
		for _, name := range names {
			typed = append(typed, newOverviewCandidate(recordsCandidate{Type: recordType, Name: name}, updates))
		}
		sort.Slice(typed, func(i, j int) bool { return compareRecordsByUpdatedDesc(typed[i], typed[j]) < 0 })
		candidates = append(candidates, typed[:min(int64(len(typed)), perTypeCap)]...)
	}
	return candidates, totals, nil
}

// recordsOverviewPosition returns the index of the first candidate after boundary in the
// overview order. The boundary is only compared, never opened, so it may be gone or moved.
func recordsOverviewPosition(candidates []recordsOverviewCandidate, boundary recordsOverviewCandidate) int {
	return sort.Search(len(candidates), func(i int) bool {
		return compareOverviewCandidates(candidates[i], boundary) > 0
	})
}
