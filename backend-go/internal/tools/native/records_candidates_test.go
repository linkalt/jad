package native

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func candidateRefs(candidates []recordsCandidate) []string {
	refs := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		refs = append(refs, candidate.ref())
	}
	return refs
}

func reversedStrings(values []string) []string {
	out := make([]string, len(values))
	for index, value := range values {
		out[len(values)-1-index] = value
	}
	return out
}

// writeCandidateFile stores a bare record file under root/<type>/<name> and returns its ref.
func writeCandidateFile(t *testing.T, root, recordType, name string) string {
	t.Helper()
	directory := filepath.Join(root, recordType)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, name), []byte(`{"x":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return recordType + "/" + name
}

func candidateUUID(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

func TestRecordsCandidatesInterleavedAndHyphenatedTypesFollowCreationOrder(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := recordsTestSettings(root)
	settings.MaxTypes = 8
	settings.MaxRecordsPerType = 8
	settings.MaxTotalRecords = 32
	// One fixed clock stamp: the global sequence alone orders these records. "task" is a prefix
	// of "task-old" and "zeta" would sort after both by raw file name, so a type-major or a
	// first-hyphen split order shows up.
	types := []string{"zeta", "task-old", "task", "task-old", "alpha", "zeta", "task"}
	created := make([]string, 0, len(types))
	for index, recordType := range types {
		item, err := store.Create(recordType, map[string]any{"i": index}, settings)
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, item.Ref)
	}
	oldest, err := store.orderedRecordCandidates("", "oldest", settings)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateRefs(oldest); !reflect.DeepEqual(got, created) {
		t.Fatalf("oldest order = %v, want creation order %v", got, created)
	}
	newest, err := store.orderedRecordCandidates("", "newest", settings)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateRefs(newest); !reflect.DeepEqual(got, reversedStrings(created)) {
		t.Fatalf("newest order = %v, want %v", got, reversedStrings(created))
	}
	// A typed scope sees only its own names, in the same order direction.
	typed, err := store.orderedRecordCandidates("task", "oldest", settings)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := candidateRefs(typed), []string{created[2], created[6]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("typed task candidates = %v, want %v", got, want)
	}
}

func TestRecordsCandidatesStampBeforeSequenceAcrossTypes(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := recordsTestSettings(root)
	clock := time.Date(2026, 1, 1, 0, 0, 5, 0, time.UTC)
	store.now = func() time.Time { return clock }
	late, err := store.Create("aaa", map[string]any{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	// An earlier stamp created afterwards (clock moved back) has the higher sequence but the
	// earlier stamp, which comes first.
	clock = time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	early, err := store.Create("zzz", map[string]any{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	oldest, err := store.orderedRecordCandidates("", "oldest", settings)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := candidateRefs(oldest), []string{early.Ref, late.Ref}; !reflect.DeepEqual(got, want) {
		t.Fatalf("oldest order = %v, want %v", got, want)
	}
}

func TestRecordsCandidatesLegacyNamesAndFullRefTies(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := recordsTestSettings(root)
	const stamp = "20260101T000000.000Z"
	// Legacy names without the sequence group compare as plain text after the type prefix.
	legacy := writeCandidateFile(t, root, "old", fmt.Sprintf("old-%s-%s.json", "20251231T235959.000Z", candidateUUID(1)))
	sequenced := writeCandidateFile(t, root, "new", fmt.Sprintf("new-%s-%016d-%s.json", stamp, 7, candidateUUID(2)))
	sameStampLegacy := writeCandidateFile(t, root, "old", fmt.Sprintf("old-%s-%s.json", stamp, candidateUUID(3)))
	// Identical suffix in "a" and "a-b": ties break by full ref, and "a-b/..." sorts before
	// "a/..." because '-' is below '/', which comparing type and name separately would invert.
	tieShort := writeCandidateFile(t, root, "a", fmt.Sprintf("a-%s-%016d-%s.json", stamp, 9, candidateUUID(4)))
	tieLong := writeCandidateFile(t, root, "a-b", fmt.Sprintf("a-b-%s-%016d-%s.json", stamp, 9, candidateUUID(4)))
	oldest, err := store.orderedRecordCandidates("", "oldest", settings)
	if err != nil {
		t.Fatal(err)
	}
	// Texts after the stamp: "0000000000000007-..." < "0000000000000009-..." < "00000000-0000-4000-...";
	// hex digits compare below the '-' that follows the shorter sequence-less group.
	got := candidateRefs(oldest)
	if got[0] != legacy {
		t.Fatalf("earliest stamp must come first: %v", got)
	}
	var texts []string
	for _, ref := range got[1:] {
		texts = append(texts, recordsCandidateKey(recordsBoundary("", ref)))
	}
	for index := 1; index < len(texts); index++ {
		if texts[index-1] > texts[index] {
			t.Fatalf("keys are not ascending: %v (refs %v)", texts, got)
		}
	}
	if !contains(got, sequenced) || !contains(got, sameStampLegacy) {
		t.Fatalf("missing candidate in %v", got)
	}
	tieIndexLong, tieIndexShort := indexOf(got, tieLong), indexOf(got, tieShort)
	if tieIndexLong < 0 || tieIndexShort < 0 || tieIndexLong+1 != tieIndexShort {
		t.Fatalf("tie of equal suffixes must be adjacent with %s first: %v", tieLong, got)
	}
	newest, err := store.orderedRecordCandidates("", "newest", settings)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(candidateRefs(newest), reversedStrings(got)) {
		t.Fatalf("newest must reverse the whole comparison: %v vs %v", candidateRefs(newest), got)
	}
}

func contains(values []string, want string) bool { return indexOf(values, want) >= 0 }

func indexOf(values []string, want string) int {
	for index, value := range values {
		if value == want {
			return index
		}
	}
	return -1
}

func TestRecordsCandidatesSkipDisallowedTypesAndNonRecords(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := recordsTestSettings(root)
	const stamp = "20260101T000000.000Z"
	keep := writeCandidateFile(t, root, "note", fmt.Sprintf("note-%s-%016d-%s.json", stamp, 1, candidateUUID(1)))
	secret := writeCandidateFile(t, root, "secret", fmt.Sprintf("secret-%s-%016d-%s.json", stamp, 2, candidateUUID(2)))
	writeCandidateFile(t, root, "Bad", fmt.Sprintf("Bad-%s-%016d-%s.json", stamp, 3, candidateUUID(3)))
	writeCandidateFile(t, root, "note", "junk.json")
	writeCandidateFile(t, root, "note", fmt.Sprintf("other-%s-%016d-%s.json", stamp, 4, candidateUUID(4)))
	if err := os.Mkdir(filepath.Join(root, "note", fmt.Sprintf("note-%s-%016d-%s.json", stamp, 5, candidateUUID(5))), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	writeCandidateFile(t, outside, "note", fmt.Sprintf("note-%s-%016d-%s.json", stamp, 6, candidateUUID(6)))
	if err := os.Symlink(filepath.Join(outside, "note", fmt.Sprintf("note-%s-%016d-%s.json", stamp, 6, candidateUUID(6))), filepath.Join(root, "note", fmt.Sprintf("note-%s-%016d-%s.json", stamp, 6, candidateUUID(6)))); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "note"), filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "plain"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".memory-cursors"), 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}

	// Without an allow-list every real type directory counts, but never a symlink, a plain
	// file, a hidden entry or a name that is not type-shaped.
	got, err := store.orderedRecordCandidates("", "oldest", settings)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{keep, secret}; !reflect.DeepEqual(candidateRefs(got), want) {
		t.Fatalf("unrestricted candidates = %v, want %v", candidateRefs(got), want)
	}
	settings.AllowedTypes = []string{"note", "missing"}
	got, err = store.orderedRecordCandidates("", "oldest", settings)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{keep}; !reflect.DeepEqual(candidateRefs(got), want) {
		t.Fatalf("candidates = %v, want %v", candidateRefs(got), want)
	}
	settings.AllowedTypes = []string{}
	if got, err = store.orderedRecordCandidates("", "oldest", settings); err != nil || len(got) != 0 {
		t.Fatalf("empty allow-list candidates = %v, %v", candidateRefs(got), err)
	}
	// Discovery leaves the root as it was: no directory for a permitted but absent type.
	after, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("root entries changed: %d -> %d", len(before), len(after))
	}
	if _, err := os.Lstat(filepath.Join(root, "missing")); !os.IsNotExist(err) {
		t.Fatalf("directory for an absent permitted type was created: %v", err)
	}
	// A typed scope on a symlinked type directory keeps the existing unsafe-path error.
	if _, err := store.orderedRecordCandidates("linked", "oldest", settings); err == nil || !strings.Contains(err.Error(), "not a safe directory") {
		t.Fatalf("typed scope on a symlinked directory: %v", err)
	}
}

func TestRecordsPositionFoundAndDeletedBoundaryBothOrders(t *testing.T) {
	for _, order := range []string{"oldest", "newest"} {
		store, root := newSearchTestStore(t)
		settings := recordsTestSettings(root)
		settings.MaxTypes = 8
		types := []string{"beta", "alpha-x", "beta", "alpha-x", "beta"}
		created := make([]RecordsItem, 0, len(types))
		for index, recordType := range types {
			item, err := store.Create(recordType, map[string]any{"i": index}, settings)
			if err != nil {
				t.Fatal(err)
			}
			created = append(created, item)
		}
		candidates, err := store.orderedRecordCandidates("", order, settings)
		if err != nil {
			t.Fatal(err)
		}
		index := indexOf(candidateRefs(candidates), created[2].Ref)
		if got, found := recordsPosition(candidates, "", created[2].Ref, order); got != index || !found {
			t.Fatalf("%s found position = %d,%v, want %d,true", order, got, found, index)
		}
		if got, found := recordsPosition(candidates, "", "", order); got != -1 || found {
			t.Fatalf("%s empty position = %d,%v", order, got, found)
		}
		// A deleted record keeps its place: the position is the candidate before it in order.
		if _, err := store.Delete(recordTypeOf(created[2].Ref), created[2].Ref, "", settings); err != nil {
			t.Fatal(err)
		}
		remaining, err := store.orderedRecordCandidates("", order, settings)
		if err != nil {
			t.Fatal(err)
		}
		if got, found := recordsPosition(remaining, "", created[2].Ref, order); found || got != index-1 {
			t.Fatalf("%s deleted position = %d,%v, want %d,false", order, got, found, index-1)
		}
	}
}

func recordTypeOf(ref string) string {
	return ref[:strings.Index(ref, "/")]
}

func TestRecordsPositionBeyondBothEnds(t *testing.T) {
	candidates := []recordsCandidate{
		{Type: "a", Name: "a-20260101T000000.000Z-0000000000000001-" + candidateUUID(1) + ".json"},
		{Type: "b", Name: "b-20260101T000000.000Z-0000000000000002-" + candidateUUID(2) + ".json"},
	}
	before := "c/c-20250101T000000.000Z-0000000000000001-" + candidateUUID(3) + ".json"
	after := "c/c-20270101T000000.000Z-0000000000000001-" + candidateUUID(3) + ".json"
	if got, found := recordsPosition(candidates, "", before, "oldest"); got != -1 || found {
		t.Fatalf("oldest before all = %d,%v", got, found)
	}
	if got, found := recordsPosition(candidates, "", after, "oldest"); got != 1 || found {
		t.Fatalf("oldest after all = %d,%v", got, found)
	}
	newest := []recordsCandidate{candidates[1], candidates[0]}
	if got, found := recordsPosition(newest, "", after, "newest"); got != -1 || found {
		t.Fatalf("newest after all = %d,%v", got, found)
	}
	if got, found := recordsPosition(newest, "", before, "newest"); got != 1 || found {
		t.Fatalf("newest before all = %d,%v", got, found)
	}
}

func TestRecordsLegacyV1HitIsInclusiveButDeletedHitIsNot(t *testing.T) {
	store, root := newSearchTestStore(t)
	settings := recordsTestSettings(root)
	settings.MaxListLimit = 10
	settings.ListLimit = 10
	created := make([]RecordsItem, 0, 3)
	for id := 1; id <= 3; id++ {
		item, err := store.Create("notes", map[string]any{"id": id}, settings)
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, item)
	}
	fingerprint, err := recordsFilterFingerprint(map[string]any{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cursor := func(last string) string {
		data, _ := json.Marshal(recordsLegacyCursor{V: 1, Type: "notes", Order: "newest", Filter: fingerprint, Last: last})
		return base64.RawURLEncoding.EncodeToString(data)
	}
	refsOf := func(items []RecordsItem) []string {
		refs := make([]string, 0, len(items))
		for _, item := range items {
			refs = append(refs, item.Ref)
		}
		return refs
	}
	// The record the V1 cursor names is returned again.
	listed, err := store.List("notes", map[string]any{}, 10, "newest", cursor(created[1].Ref), settings)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{created[1].Ref, created[0].Ref}; !reflect.DeepEqual(refsOf(listed.Items), want) {
		t.Fatalf("V1 exact hit page = %v, want %v", refsOf(listed.Items), want)
	}
	// Once that record is deleted there is no hit to step back over: the page starts after it.
	if _, err := store.Delete("notes", created[1].Ref, "", settings); err != nil {
		t.Fatal(err)
	}
	listed, err = store.List("notes", map[string]any{}, 10, "newest", cursor(created[1].Ref), settings)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{created[0].Ref}; !reflect.DeepEqual(refsOf(listed.Items), want) {
		t.Fatalf("V1 deleted hit page = %v, want %v", refsOf(listed.Items), want)
	}
}

func TestRecordsPositionMalformedBoundaryComparesWholeName(t *testing.T) {
	candidates := []recordsCandidate{
		{Type: "n", Name: "n-20260101T000000.000Z-0000000000000001-" + candidateUUID(1) + ".json"},
		{Type: "n", Name: "n-20260101T000000.000Z-0000000000000002-" + candidateUUID(2) + ".json"},
	}
	// Both whole names ("n-...") sort above "5", while their keys ("2026...") sort below it:
	// the whole-name comparison of the typed scan decides.
	if got, found := recordsPosition(candidates, "n", "n/5", "oldest"); got != -1 || found {
		t.Fatalf("malformed oldest position = %d,%v, want -1,false", got, found)
	}
	reversed := []recordsCandidate{candidates[1], candidates[0]}
	if got, found := recordsPosition(reversed, "n", "n/5", "newest"); got != 1 || found {
		t.Fatalf("malformed newest position = %d,%v, want 1,false", got, found)
	}
}
