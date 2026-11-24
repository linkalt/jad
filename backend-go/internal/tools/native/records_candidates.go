package native

import (
	"os"
	"slices"
	"sort"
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
