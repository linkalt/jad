package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/promptcache"
)

const (
	kindUser   = promptcache.ItemUserMessage
	kindTool   = promptcache.ItemToolOutput
	kindOther  = promptcache.ItemOther
	userRecord = `{"type":"message","role":"user","content":[{"type":"input_text","text":"%s"}]}`
)

// referenceKind classifies an item with encoding/json, independently of classifyItem.
func referenceKind(t *testing.T, item []byte) promptcache.ItemKind {
	t.Helper()
	var head struct {
		Type *string `json:"type"`
		Role string  `json:"role"`
	}
	if err := json.Unmarshal(item, &head); err != nil {
		t.Fatalf("history item is not an object: %s", item)
	}
	itemType := ""
	if head.Type != nil {
		itemType = *head.Type
	}
	switch {
	case (itemType == "" || itemType == "message") && head.Role == "user":
		return kindUser
	case strings.HasSuffix(itemType, "_output"):
		return kindTool
	}
	return kindOther
}

// readLayout reads h with ReadWithLayout and checks it against Read, a fresh full read and
// a layout derived without the handle: the cache's item count, the continued flags the
// uncached reader computes and kinds classified with encoding/json.
func readLayout(t *testing.T, store *TurnStore, h *InputHistory) ([][]byte, HistoryLayout) {
	t.Helper()
	items, layout, err := h.ReadWithLayout()
	if err != nil {
		t.Fatalf("ReadWithLayout() error = %v", err)
	}
	read, err := h.Read()
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	full, err := store.ReadInputItems()
	if err != nil {
		t.Fatalf("ReadInputItems() error = %v", err)
	}
	if !equalJSONLines(items, read) || !equalJSONLines(items, full) {
		t.Fatalf("ReadWithLayout() items differ:\n layout %q\n read   %q\n full   %q", items, read, full)
	}
	if len(layout.Kinds) != len(items) || len(layout.Continued) != len(items) {
		t.Fatalf("layout has %d kinds and %d flags for %d items", len(layout.Kinds), len(layout.Continued), len(items))
	}
	for index, item := range items {
		if want := referenceKind(t, item); layout.Kinds[index] != want {
			t.Fatalf("Kinds[%d] = %d, want %d for %s", index, layout.Kinds[index], want, item)
		}
	}
	cache, err := store.readCompactionCache()
	if err != nil {
		t.Fatal(err)
	}
	wantCount := 0
	if cache != nil {
		wantCount = len(cache.Items)
	}
	if layout.CompactionItemCount != wantCount {
		t.Fatalf("CompactionItemCount = %d, want %d", layout.CompactionItemCount, wantCount)
	}
	sourceIsTranscript := false
	if cache != nil {
		if sourceIsTranscript, err = store.cacheSourceIsTranscript(cache); err != nil {
			t.Fatal(err)
		}
	}
	if !sourceIsTranscript {
		// The uncached reader marks active-tail records all false, so it is a reference
		// only when the tail comes from the transcript.
		var continued []bool
		if _, err := store.readInputItemsWithCache(nil, cache, nil, itemLayout{}, &continued, nil); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(layout.Continued, continued) {
			t.Fatalf("Continued = %v, want %v", layout.Continued, continued)
		}
	}
	return items, layout
}

func TestClassifyItem(t *testing.T) {
	for _, test := range []struct {
		item string
		want promptcache.ItemKind
	}{
		{`{"type":"message","role":"user","content":[]}`, kindUser},
		{`{"role":"user","content":"hi"}`, kindUser},
		{`{"type":"message","role":"assistant","content":[]}`, kindOther},
		{`{"type":"message","role":"developer","content":[]}`, kindOther},
		{`{"type":"function_call_output","call_id":"c","output":"ok"}`, kindTool},
		{`{"call_id":"c","output":[{"type":"input_text","text":"x"}],"type":"custom_tool_call_output"}`, kindTool},
		{`{"type":"function_call","call_id":"c","name":"n","arguments":"{}"}`, kindOther},
		{`{"type":"reasoning","summary":[]}`, kindOther},
		{`{"type":"user","role":"user"}`, kindOther},
		{`{"type":7,"role":"user"}`, kindOther},
		{`{"role":"us\u0065r"}`, kindUser},
		{`[]`, kindOther},
	} {
		if got := classifyItem([]byte(test.item)); got != test.want {
			t.Errorf("classifyItem(%s) = %d, want %d", test.item, got, test.want)
		}
	}
}

func TestReadWithLayoutWithoutACompactionCache(t *testing.T) {
	f := newSteeredFixture(t, true)
	_, layout := readLayout(t, f.store, f.store.NewInputHistory())
	want := HistoryLayout{
		Continued: []bool{false, false, false, false, false, true, false},
		Kinds:     []promptcache.ItemKind{kindUser, kindOther, kindUser, kindOther, kindTool, kindUser, kindOther},
	}
	if !reflect.DeepEqual(layout, want) {
		t.Fatalf("layout = %+v, want %+v", layout, want)
	}
}

func TestReadWithLayoutAfterACompactionAndGrowth(t *testing.T) {
	f := newSteeredFixture(t, true)
	if result := f.compact(t, 1); !result.Compacted {
		t.Fatalf("CompactHistory() = %+v", result)
	}
	h := f.store.NewInputHistory()
	_, layout := readLayout(t, f.store, h)
	if layout.CompactionItemCount == 0 {
		t.Fatal("no compaction prefix after a compaction")
	}
	f.user("next question")
	f.response("resp_next", `{"type":"function_call","call_id":"call_2","name":"tool","arguments":"{}"}`)
	if err := f.store.AppendInputItems([]byte(`{"type":"function_call_output","call_id":"call_2","output":"more"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.AppendSteerInputItemsAt([]byte(fmt.Sprintf(userRecord, "steer again"))); err != nil {
		t.Fatal(err)
	}
	items, grown := readLayout(t, f.store, h)
	n := len(items)
	if grown.CompactionItemCount != layout.CompactionItemCount {
		t.Fatalf("CompactionItemCount moved from %d to %d", layout.CompactionItemCount, grown.CompactionItemCount)
	}
	if got := grown.Kinds[n-4:]; !reflect.DeepEqual(got, []promptcache.ItemKind{kindUser, kindOther, kindTool, kindUser}) {
		t.Fatalf("new kinds = %v", got)
	}
	if got := grown.Continued[n-4:]; !reflect.DeepEqual(got, []bool{false, false, false, true}) {
		t.Fatalf("new continued flags = %v", got)
	}
}

// writeCompactionCache writes a compaction cache of items whose source is the transcript
// as it is now (sourceIsCurrent) or some other transcript.
func writeCompactionCache(t *testing.T, store *TurnStore, items []string, continuedItems []int, activeTail []string, sourceIsCurrent bool) {
	t.Helper()
	hash, size, err := hashTranscriptFile(store.journal.path)
	if err != nil {
		t.Fatal(err)
	}
	if !sourceIsCurrent {
		hash, size = strings.Repeat("ab", 32), size+1
	}
	cache := compactionCache{SchemaVersion: 1, SourceSHA256: hash, SourceBytes: size, AssistantFinalItems: []string{}, ContinuedItems: continuedItems}
	for _, item := range items {
		cache.Items = append(cache.Items, json.RawMessage(item))
	}
	cache.ActiveTail = []json.RawMessage{}
	for _, record := range activeTail {
		cache.ActiveTail = append(cache.ActiveTail, json.RawMessage(record))
	}
	encoded, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.options.CompactionCachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.options.CompactionCachePath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

var compactedPrefix = []string{
	fmt.Sprintf(userRecord, "old question"),
	`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old answer"}]}`,
	fmt.Sprintf(userRecord, "old steering"),
	`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old final"}]}`,
}

// While a compaction is being published the cache's source is still the transcript and
// the history is the cache's items and active tail.
func TestReadWithLayoutWithACacheAndItsActiveTail(t *testing.T) {
	f := newMemoFixture(t)
	f.addTurn(t, 0)
	tail := []string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"run"}]}`,
		`{"type":"response.completed","response":{"id":"resp_t","status":"completed","output":[{"type":"function_call","call_id":"c","name":"n","arguments":"{}"},{"type":"function_call","call_id":"d","name":"n","arguments":"{}"}]}}`,
		`{"type":"function_call_output","call_id":"c","output":"one"}`,
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"steer"}],"` + SessionInputSteerField + `":true}`,
	}
	writeCompactionCache(t, f.store, compactedPrefix, []int{2}, tail, true)
	h := f.store.NewInputHistory()
	for round := 0; round < 2; round++ {
		_, layout := readLayout(t, f.store, h)
		want := HistoryLayout{
			CompactionItemCount: 4,
			Continued:           []bool{false, false, true, false, false, false, false, false, true},
			Kinds:               []promptcache.ItemKind{kindUser, kindOther, kindUser, kindOther, kindUser, kindOther, kindOther, kindTool, kindUser},
		}
		if !reflect.DeepEqual(layout, want) {
			t.Fatalf("round %d: layout = %+v, want %+v", round, layout, want)
		}
	}
}

// A cache whose source is another transcript is the prefix of the transcript's items.
func TestReadWithLayoutWithACacheOfAChangedTranscript(t *testing.T) {
	f := newMemoFixture(t)
	f.addTurn(t, 0)
	writeCompactionCache(t, f.store, compactedPrefix, []int{2}, nil, false)
	h := f.store.NewInputHistory()
	_, layout := readLayout(t, f.store, h)
	want := HistoryLayout{
		CompactionItemCount: 4,
		Continued:           []bool{false, false, true, false, false, false},
		Kinds:               []promptcache.ItemKind{kindUser, kindOther, kindUser, kindOther, kindUser, kindOther},
	}
	if !reflect.DeepEqual(layout, want) {
		t.Fatalf("layout = %+v, want %+v", layout, want)
	}
}

// A cache whose backup cannot be stamped is never memoized; its layout still comes back.
func TestReadWithLayoutWithACacheThatCannotBeMemoized(t *testing.T) {
	f := newMemoFixture(t)
	// The backup's name is too long to stat while the cache's own name is not.
	f.store.options.CompactionCachePath = filepath.Join(f.dir, "staging", strings.Repeat("c", 250))
	f.addTurn(t, 0)
	writeCompactionCache(t, f.store, compactedPrefix, []int{2}, nil, false)
	if _, stampable := f.store.compactionCacheStamps(); stampable {
		t.Skip("the file system stats a 257-byte name")
	}
	h := f.store.NewInputHistory()
	for round := 0; round < 2; round++ {
		_, layout := readLayout(t, f.store, h)
		if layout.CompactionItemCount != 4 || !layout.Continued[2] || h.compaction.valid {
			t.Fatalf("round %d: layout = %+v, memo valid = %v", round, layout, h.compaction.valid)
		}
		f.addTurn(t, round+1)
	}
}

// Read and ReadWithLayout share one memo: a Read in between never leaves the layout behind.
func TestReadAndReadWithLayoutMixOnOneHandle(t *testing.T) {
	f := newMemoFixture(t)
	h := f.store.NewInputHistory()
	if _, _, err := h.ReadWithLayout(); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 6; index++ {
		f.addTurn(t, index)
		if index%2 == 0 {
			if _, err := h.Read(); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.AppendSteerInputItemsAt([]byte(fmt.Sprintf(userRecord, "steer"))); err != nil {
				t.Fatal(err)
			}
			continue
		}
		readLayout(t, f.store, h)
		if index == 3 {
			f.compact(t, 1)
		}
	}
	_, layout := readLayout(t, f.store, h)
	if layout.CompactionItemCount == 0 {
		t.Fatal("no compaction prefix after a compaction")
	}
}

func TestReadWithLayoutOnANilHandle(t *testing.T) {
	var h *InputHistory
	if _, _, err := h.ReadWithLayout(); err == nil {
		t.Fatal("ReadWithLayout() on a nil handle returned no error")
	}
}

// BenchmarkInputHistoryReadWithLayout compares Read and ReadWithLayout over a history of about
// 10k items with large tool outputs: the first read of a run expands everything, the
// rounds after it only what the run appended.
func BenchmarkInputHistoryReadWithLayout(b *testing.B) {
	const turns, toolRounds = 3400, 10
	output := strings.Repeat("y", 16<<10)
	for _, mode := range []string{"read", "layout"} {
		b.Run(mode, func(b *testing.B) {
			dir := b.TempDir()
			journal, err := NewJournal(filepath.Join(dir, "messages.jsonl"), DurabilityProcess)
			if err != nil {
				b.Fatal(err)
			}
			store, err := NewTurnStore(journal, filepath.Join(dir, "staging"), TurnStoreOptions{MaxItemBytes: 1 << 20, ResponseMetadata: ResponseMetadataMinimal})
			if err != nil {
				b.Fatal(err)
			}
			var records bytes.Buffer
			for turn := 0; turn < turns; turn++ {
				fmt.Fprintf(&records, userRecord+"\n", fmt.Sprint("question ", turn))
				fmt.Fprintf(&records, `{"type":"response.completed","response":{"id":"resp_%d","status":"completed","output":[{"type":"function_call","call_id":"call_%d","name":"tool","arguments":"{}"}]}}`+"\n", turn, turn)
				fmt.Fprintf(&records, `{"type":"function_call_output","call_id":"call_%d","output":"%s"}`+"\n", turn, output)
			}
			if err := os.WriteFile(journal.path, records.Bytes(), 0o600); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for iteration := 0; iteration < b.N; iteration++ {
				b.StopTimer()
				base, err := journal.size()
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				history := store.NewInputHistory()
				for round := 0; round < toolRounds; round++ {
					var items [][]byte
					if mode == "read" {
						items, err = history.Read()
					} else {
						items, _, err = history.ReadWithLayout()
					}
					if err != nil || len(items) < 3*turns {
						b.Fatalf("got %d items, %v", len(items), err)
					}
					if err := journal.Append([]byte(fmt.Sprintf(`{"type":"function_call_output","call_id":"call_%d","output":"%s"}`, round, output))); err != nil {
						b.Fatal(err)
					}
				}
				history.Release()
				b.StopTimer()
				if err := os.Truncate(journal.path, base); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}
