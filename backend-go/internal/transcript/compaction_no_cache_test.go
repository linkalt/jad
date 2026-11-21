package transcript

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func noCacheOptions() CompactionOptions {
	return CompactionOptions{TurnType: "assistant_final", KeepTurns: 0, BackupMode: "replace"}
}

func assertNoCompactionCache(t *testing.T, f memoFixture) {
	t.Helper()
	for _, path := range []string{f.compactionCachePath(), f.compactionCachePath() + ".backup"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: err=%v, want it absent", filepath.Base(path), err)
		}
	}
}

func assertCompactionCache(t *testing.T, f memoFixture) {
	t.Helper()
	for _, path := range []string{f.compactionCachePath(), f.compactionCachePath() + ".backup"} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s: %v, want it present", filepath.Base(path), err)
		}
	}
}

func TestCompactHistoryKeepingNothingWritesNoCompactionCache(t *testing.T) {
	f := newMemoFixture(t)
	for index := 0; index < 3; index++ {
		f.addTurn(t, index)
	}
	before := readTestFile(t, filepath.Join(f.dir, "messages.jsonl"))
	result, err := f.store.CompactHistory(noCacheOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Compacted || result.RetainedItems != 0 || result.CompactedItems != 6 {
		t.Fatalf("result = %+v, want compacted with nothing retained out of 6 items", result)
	}
	if got := readTestFile(t, filepath.Join(f.dir, "messages.jsonl")); got != "" {
		t.Fatalf("messages.jsonl = %q, want empty", got)
	}
	if got := readTestFile(t, result.BackupPath); got != before {
		t.Fatalf("backup = %q, want the transcript before compaction %q", got, before)
	}
	assertNoCompactionCache(t, f)

	again, err := f.store.CompactHistory(noCacheOptions())
	if err != nil || again.Compacted {
		t.Fatalf("second CompactHistory() = %+v, %v, want not compacted", again, err)
	}
	assertNoCompactionCache(t, f)

	f.addTurn(t, 3)
	items := mustReadInputItems(t, f.store)
	if len(items) != 2 || !strings.Contains(string(items[0]), "question 3") || !strings.Contains(string(items[1]), "answer 3") {
		t.Fatalf("history after the next turn = %q, want only that turn", items)
	}
	history := f.store.NewInputHistory()
	assertSameAsUncached(t, f.store, history)
	f.addTurn(t, 4)
	if got := assertSameAsUncached(t, f.store, history); len(got) != 4 {
		t.Fatalf("history = %d items, want 4", len(got))
	}
}

func TestCompactHistoryKeepingNothingDropsThePreviousCompactionCache(t *testing.T) {
	f := newMemoFixture(t)
	for index := 0; index < 3; index++ {
		f.addTurn(t, index)
	}
	f.compact(t, 1)
	assertCompactionCache(t, f)
	history := f.store.NewInputHistory()
	if items := assertSameAsUncached(t, f.store, history); len(items) != 2 || !strings.Contains(string(items[0]), "question 2") {
		t.Fatalf("history after the first compaction = %q, want turn 2", items)
	}

	result, err := f.store.CompactHistory(noCacheOptions())
	if err != nil || !result.Compacted || result.RetainedItems != 0 {
		t.Fatalf("CompactHistory() = %+v, %v, want compacted with nothing retained", result, err)
	}
	assertNoCompactionCache(t, f)
	if items := assertSameAsUncached(t, f.store, history); len(items) != 0 {
		t.Fatalf("history after keeping nothing has %d items, want none (the old cache resurfaced)", len(items))
	}
	f.addTurn(t, 3)
	if items := assertSameAsUncached(t, f.store, history); len(items) != 2 || !strings.Contains(string(items[0]), "question 3") {
		t.Fatalf("history after the next turn = %q, want only that turn", items)
	}
}

func TestCompactHistoryKeepingNothingKeepsOnlyThePreservedActiveTail(t *testing.T) {
	f := newMemoFixture(t)
	f.addTurn(t, 0)
	if err := f.store.AppendInputItems([]byte(`{"type":"message","role":"user","content":[{"type":"input_text","text":"current request"}]}`)); err != nil {
		t.Fatal(err)
	}
	current := `{"type":"response.completed","response":{"id":"resp-active","status":"completed","output":[{"type":"function_call","call_id":"call-active","name":"lookup","arguments":"{}"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"temporary assistant text"}]}]}}`
	if err := f.journal.Append([]byte(current)); err != nil {
		t.Fatal(err)
	}
	options := noCacheOptions()
	options.PreserveResponseID = "resp-active"
	result, err := f.store.CompactHistory(options)
	if err != nil || !result.Compacted || result.RetainedItems != 1 {
		t.Fatalf("CompactHistory() = %+v, %v, want compacted with the one active-tail item", result, err)
	}
	assertNoCompactionCache(t, f)
	wantActiveTail := `{"type":"response.completed","response":{"id":"resp-active","status":"completed","output":[{"type":"function_call","call_id":"call-active","name":"lookup","arguments":"{}"}]}}` + "\n"
	if got := readTestFile(t, filepath.Join(f.dir, "messages.jsonl")); got != wantActiveTail {
		t.Fatalf("messages.jsonl = %q, want %q", got, wantActiveTail)
	}
	items := mustReadInputItems(t, f.store)
	if len(items) != 1 || !strings.Contains(string(items[0]), "call-active") {
		t.Fatalf("history = %q, want the preserved tool call only", items)
	}
	assertSameAsUncached(t, f.store, f.store.NewInputHistory())
}

func TestCompactHistoryKeepingTheLatestTurnStillWritesACompactionCache(t *testing.T) {
	f := newMemoFixture(t)
	for index := 0; index < 3; index++ {
		f.addTurn(t, index)
	}
	options := noCacheOptions()
	options.KeepLatestTurn = true
	result, err := f.store.CompactHistory(options)
	if err != nil || !result.Compacted || result.RetainedItems != 2 {
		t.Fatalf("CompactHistory() = %+v, %v, want compacted with the latest turn retained", result, err)
	}
	assertCompactionCache(t, f)
	items := mustReadInputItems(t, f.store)
	if len(items) != 2 || !strings.Contains(string(items[0]), "question 2") || !strings.Contains(string(items[1]), "answer 2") {
		t.Fatalf("history = %q, want the latest turn", items)
	}
	assertSameAsUncached(t, f.store, f.store.NewInputHistory())
}

func TestCompactHistoryKeepingNothingLeavesThePreviousCacheWhenBeforePublishRefuses(t *testing.T) {
	f := newMemoFixture(t)
	for index := 0; index < 3; index++ {
		f.addTurn(t, index)
	}
	f.compact(t, 1)
	f.addTurn(t, 3)
	cacheBefore := readTestFile(t, f.compactionCachePath())
	transcriptBefore := readTestFile(t, filepath.Join(f.dir, "messages.jsonl"))
	itemsBefore := mustReadInputItems(t, f.store)

	refused := errors.New("refused")
	options := noCacheOptions()
	options.BeforePublish = func(Replacement) error { return refused }
	if _, err := f.store.CompactHistory(options); !errors.Is(err, refused) {
		t.Fatalf("CompactHistory() error = %v, want the hook's error", err)
	}
	if got := readTestFile(t, f.compactionCachePath()); got != cacheBefore {
		t.Fatalf("compaction cache changed: %q", got)
	}
	assertCompactionCache(t, f)
	if got := readTestFile(t, filepath.Join(f.dir, "messages.jsonl")); got != transcriptBefore {
		t.Fatalf("transcript changed: %q", got)
	}
	if got := mustReadInputItems(t, f.store); joinItems(got) != joinItems(itemsBefore) {
		t.Fatalf("history changed: %q, want %q", got, itemsBefore)
	}
}

func TestCompactHistoryKeepingNothingNeedsNoCompactionCachePath(t *testing.T) {
	dir := t.TempDir()
	journal, err := NewJournal(filepath.Join(dir, "messages.jsonl"), DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewTurnStore(journal, filepath.Join(dir, "staging"), TurnStoreOptions{
		MaxItemBytes:       1 << 20,
		ResponseMetadata:   ResponseMetadataMinimal,
		MessagesBackupPath: filepath.Join(dir, "messages.backup.jsonl"),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := memoFixture{dir: dir, journal: journal, store: store}
	for index := 0; index < 3; index++ {
		f.addTurn(t, index)
	}
	result, err := store.CompactHistory(noCacheOptions())
	if err != nil || !result.Compacted || result.RetainedItems != 0 {
		t.Fatalf("CompactHistory() = %+v, %v, want compacted without a cache path", result, err)
	}
	if got := mustReadInputItems(t, store); len(got) != 0 {
		t.Fatalf("history = %q, want none", got)
	}
	// Keeping a turn still needs somewhere to put it.
	f.addTurn(t, 3)
	f.addTurn(t, 4)
	keep := noCacheOptions()
	keep.KeepTurns = 1
	if _, err := store.CompactHistory(keep); err == nil || !strings.Contains(err.Error(), "compaction cache path is required") {
		t.Fatalf("CompactHistory(KeepTurns 1) error = %v, want the missing cache path error", err)
	}
}
