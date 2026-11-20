package transcript

import "os"

// compactionMemo is the parsed compaction cache a history handle reuses until
// the cache files change. Re-parsing and re-validating every compacted item on
// each provider round costs time proportional to the compacted history, yet the
// files only change when a compaction or reset runs.
type compactionMemo struct {
	valid      bool
	generation uint64
	stamps     [2]os.FileInfo
	cache      *compactionCache
	// prefix is cache.Items as plain byte slices, shared read-only by readers.
	prefix [][]byte
	// prefixLayout holds the layout facts of prefix, index for index.
	prefixLayout itemLayout
	// tail is the expansion of cache.ActiveTail, computed on first use, and tailLayout
	// its layout facts.
	tail       [][]byte
	tailLayout itemLayout
	tailDone   bool
}

// activeTailItems returns the expanded active tail of cache and its layout facts (a
// steering record's items are continued), computing them once per memoized cache. The
// returned bytes and facts are shared and read-only.
func (m *compactionMemo) activeTailItems(cache *compactionCache) ([][]byte, itemLayout, error) {
	if m.valid && m.cache == cache && m.tailDone {
		return m.tail, m.tailLayout, nil
	}
	var tail [][]byte
	var layout itemLayout
	for _, record := range cache.ActiveTail {
		expanded, steered, err := expandTranscriptRecordSteered(record)
		if err != nil {
			return nil, itemLayout{}, err
		}
		tail = append(tail, expanded...)
		layout.add(expanded, steered)
	}
	if m.valid && m.cache == cache {
		m.tail, m.tailLayout, m.tailDone = tail, layout, true
	}
	return tail, layout, nil
}

// readCompactionCacheMemo returns the compaction cache, its items and their layout facts.
// The memo is reused only while the in-process compaction counter and the stamps of the
// primary and backup cache files are unchanged; any other state is re-read. The returned
// item bytes and facts are shared and must be treated as read-only.
func (s *TurnStore) readCompactionCacheMemo(memo *compactionMemo) (*compactionCache, [][]byte, itemLayout, error) {
	if s.options.CompactionCachePath == "" {
		return nil, nil, itemLayout{}, nil
	}
	// The counter and stamps are taken before the read, so a cache replaced
	// during the read leaves the memo looking stale and forces one more read.
	generation := s.compactionGeneration.Load()
	stamps, stampable := s.compactionCacheStamps()
	if stampable && memo.valid && memo.generation == generation && sameStamps(memo.stamps, stamps) {
		return memo.cache, memo.prefix, memo.prefixLayout, nil
	}
	cache, err := s.readCompactionCache()
	if err != nil {
		*memo = compactionMemo{}
		return nil, nil, itemLayout{}, err
	}
	var prefix [][]byte
	var layout itemLayout
	if cache != nil {
		prefix = make([][]byte, len(cache.Items))
		for index, item := range cache.Items {
			prefix[index] = item
		}
		layout = prefixItemLayout(cache, prefix)
	}
	if !stampable {
		*memo = compactionMemo{}
		return cache, prefix, layout, nil
	}
	*memo = compactionMemo{valid: true, generation: generation, stamps: stamps, cache: cache, prefix: prefix, prefixLayout: layout}
	return cache, prefix, layout, nil
}

// compactionCacheStamps stats the primary and backup cache files. A missing
// file is a nil stamp. Any other stat error makes the state unstampable.
func (s *TurnStore) compactionCacheStamps() ([2]os.FileInfo, bool) {
	var stamps [2]os.FileInfo
	for index, path := range []string{s.options.CompactionCachePath, s.options.CompactionCachePath + ".backup"} {
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return stamps, false
		}
		stamps[index] = info
	}
	return stamps, true
}

func sameStamps(left, right [2]os.FileInfo) bool {
	for index := range left {
		a, b := left[index], right[index]
		if a == nil || b == nil {
			if a != b {
				return false
			}
			continue
		}
		if !os.SameFile(a, b) || a.Size() != b.Size() || !a.ModTime().Equal(b.ModTime()) {
			return false
		}
	}
	return true
}
