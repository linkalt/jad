package asyncmgr

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRegistrationTagsLifecycle(t *testing.T) {
	for _, end := range []string{"complete", "stop"} {
		t.Run(end, func(t *testing.T) {
			f := newFixture(t, nil)
			want := []string{"Task", "quoted\"\n", "日本語"}
			input := slices.Clone(want)
			if err := f.m.Register(Registration{ID: "a", Owner: "s1", Kind: "fake", Tags: input, Queued: true}); err != nil {
				t.Fatal(err)
			}
			input[0] = "caller mutation"
			for _, state := range []State{StateQueued, StateRunning} {
				if state == StateRunning {
					f.m.MarkRunning("a")
				}
				status, err := f.m.Status("s1", "a")
				if err != nil || status.State != state || !slices.Equal(status.Tags, want) {
					t.Fatalf("status = %+v, %v", status, err)
				}
				status.Tags[0] = "status mutation"
				list, err := f.m.List(ListQuery{Owner: "s1"})
				if err != nil || len(list.Items) != 1 || !slices.Equal(list.Items[0].Tags, want) {
					t.Fatalf("list = %+v, %v", list, err)
				}
				list.Items[0].Tags[0] = "list mutation"
			}
			if end == "stop" {
				f.driver.autoComplete = true
				stopped, err := f.m.Stop(background, "s1", "a", "test")
				if err != nil || stopped.State != StateStopped || !slices.Equal(stopped.Tags, want) {
					t.Fatalf("stop = %+v, %v", stopped, err)
				}
				stopped.Tags[0] = "stop mutation"
			} else {
				f.finish(t, "a", Result{Summary: "done"})
				waited, err := f.m.Wait(background, "s1", nil, 0)
				if err != nil || len(waited.Signals) != 1 || !slices.Equal(waited.Signals[0].Tags, want) {
					t.Fatalf("wait = %+v, %v", waited, err)
				}
				waited.Signals[0].Tags[0] = "wait mutation"
			}
			status, err := f.m.Status("s1", "a")
			if err != nil || !slices.Equal(status.Tags, want) {
				t.Fatalf("terminal status = %+v, %v", status, err)
			}
			rec, err := f.m.readRecord("a")
			if err != nil || !slices.Equal(rec.Tags, want) {
				t.Fatalf("record = %+v, %v", rec, err)
			}
			// Index snapshots must not share the live row's slice after releasing mu.
			f.m.mu.Lock()
			snapshot := rowIndex(f.m.rows["a"])
			f.m.mu.Unlock()
			snapshot.Tags[0] = "snapshot mutation"
			list, err := f.m.List(ListQuery{Owner: "s1", State: "all"})
			if err != nil || len(list.Items) != 1 || !slices.Equal(list.Items[0].Tags, want) {
				t.Fatalf("terminal list = %+v, %v", list, err)
			}
		})
	}
}

func TestTagsRecovery(t *testing.T) {
	for _, mode := range []string{"unread", "read", "orphan", "rebuild", "stale", "stale_clear", "old"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, nil)
			want := []string{"task", "日本語"}
			initial := want
			if mode == "old" || mode == "stale" {
				initial = nil
			}
			if err := f.m.Register(Registration{ID: "a", Owner: "s1", Kind: "fake", Tags: initial}); err != nil {
				t.Fatal(err)
			}
			if mode != "stale" && mode != "stale_clear" {
				f.finish(t, "a", Result{})
			}
			if mode == "read" {
				if _, err := f.m.Wait(background, "s1", nil, 0); err != nil {
					t.Fatal(err)
				}
			}
			f.abandon()
			switch mode {
			case "read":
				// Terminal read rows are index-only; even an unreadable record must retain tags.
				if err := os.WriteFile(f.m.recordPath("a"), []byte("unreadable"), 0600); err != nil {
					t.Fatal(err)
				}
			case "orphan":
				// A new complete record was written after the index, with no index row at all.
				rec, err := f.m.readRecord("a")
				if err != nil {
					t.Fatal(err)
				}
				rec.ID = "orphan"
				data, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				if err := writeFileAtomic(f.m.recordPath(rec.ID), data); err != nil {
					t.Fatal(err)
				}
			case "rebuild":
				if err := os.Remove(filepath.Join(f.dir, indexFile)); err != nil {
					t.Fatal(err)
				}
			case "stale", "stale_clear":
				rec, err := f.m.readRecord("a")
				if err != nil {
					t.Fatal(err)
				}
				if mode == "stale_clear" {
					want = nil
				}
				rec.Tags, rec.State, rec.Unread, rec.OK, rec.EndedAt = slices.Clone(want), StateDone, true, true, f.clock.Now()
				data, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				if err := writeFileAtomic(f.m.recordPath(rec.ID), data); err != nil {
					t.Fatal(err)
				}
			case "old":
				want = nil
				data, err := os.ReadFile(f.m.recordPath("a"))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(data), `"tags"`) {
					t.Fatalf("old record unexpectedly has tags: %s", data)
				}
			}
			f.open(t)
			list, err := f.m.List(ListQuery{Owner: "s1", State: "all"})
			expected := 1
			if mode == "orphan" {
				expected = 2
			}
			if err != nil || len(list.Items) != expected {
				t.Fatalf("list = %+v, %v", list, err)
			}
			for _, item := range list.Items {
				if item.State != StateDone || !slices.Equal(item.Tags, want) {
					t.Fatalf("recovered item = %+v, want tags %q", item, want)
				}
				status, err := f.m.Status("s1", item.ID)
				if err != nil || !slices.Equal(status.Tags, want) {
					t.Fatalf("recovered status = %+v, %v", status, err)
				}
				if len(status.Tags) > 0 {
					status.Tags[0] = "status mutation"
				}
				if len(item.Tags) > 0 {
					item.Tags[0] = "list mutation"
				}
			}
			if mode != "read" {
				wait, err := f.m.Wait(background, "s1", nil, 0)
				if err != nil || len(wait.Signals) != expected {
					t.Fatalf("recovered wait = %+v, %v", wait, err)
				}
				for _, item := range wait.Signals {
					if !slices.Equal(item.Tags, want) {
						t.Fatalf("wait tags = %q, want %q", item.Tags, want)
					}
				}
			}
			f.m.Close()
			f.open(t)
			list, err = f.m.List(ListQuery{Owner: "s1", State: "all"})
			if err != nil || len(list.Items) != expected {
				t.Fatalf("second restart = %+v, %v", list, err)
			}
			for _, item := range list.Items {
				if !slices.Equal(item.Tags, want) {
					t.Fatalf("index round-trip tags = %q, want %q", item.Tags, want)
				}
			}
		})
	}
}

func TestTagsForeignRefresh(t *testing.T) {
	for _, unread := range []bool{false, true} {
		t.Run(map[bool]string{false: "read", true: "unread"}[unread], func(t *testing.T) {
			f := newFixture(t, nil)
			f.start(t, "s1", "a")
			f.abandon()
			f.opts.Server = ServerID{PID: 200, Start: 2}
			f.opts.ServerAlive = func(ServerID) bool { return true }
			f.open(t)
			rec, err := f.m.readRecord("a")
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"from-full-record"}
			rec.Tags, rec.State, rec.Unread, rec.EndedAt = want, StateDone, unread, f.clock.Now()
			if err := f.m.writeRecord(rec); err != nil {
				t.Fatal(err)
			}
			f.m.checkForeign(true)
			list, err := f.m.List(ListQuery{Owner: "s1", State: "all"})
			if err != nil || len(list.Items) != 1 || !slices.Equal(list.Items[0].Tags, want) {
				t.Fatalf("refreshed list = %+v, %v", list, err)
			}
			status, err := f.m.Status("s1", "a")
			if err != nil || !slices.Equal(status.Tags, want) {
				t.Fatalf("refreshed status = %+v, %v", status, err)
			}
		})
	}
}

func TestTagsBudgets(t *testing.T) {
	for _, value := range []string{strings.Repeat("a", 1600), strings.Repeat("\"\\\n\t\x00<>&", 80), strings.Repeat("日本語😀", 160)} {
		t.Run(value[:1], func(t *testing.T) {
			f := newFixture(t, func(c *Config) {
				c.SummaryMaxBytes = 512
				c.ResponseMaxBytes = 512 + envelopeBytes + EntryOverheadBytes
			})
			want := []string{value}
			if err := f.m.Register(Registration{ID: "a", Owner: "s1", Kind: "fake", Tags: want}); err != nil {
				t.Fatal(err)
			}
			budget := int(f.m.cfg.ResponseMaxBytes) - envelopeBytes
			for _, terminal := range []bool{false, true} {
				if terminal {
					f.finish(t, "a", Result{Summary: "keep summary", ConfigNote: "note", ResumedFrom: "from", RefTranscript: "transcript"})
				}
				status, err := f.m.Status("s1", "a")
				if err != nil || len(status.Tags) != 0 || !status.Cut || encodedSize(status) > budget {
					t.Fatalf("bounded status = %+v, %v", status, err)
				}
				if terminal && (status.Summary != "keep summary" || status.ConfigNote != "" || status.ResumedFrom != "" || status.RefTranscript != "") {
					t.Fatalf("drop order = %+v", status)
				}
				list, err := f.m.List(ListQuery{Owner: "s1", State: "all"})
				if err != nil || len(list.Items) != 1 || !list.Items[0].Cut || len(list.Items[0].Tags) != 0 || encodedSize(list.Items[0])+1 > budget {
					t.Fatalf("bounded list = %+v, %v", list, err)
				}
			}
			wait, err := f.m.Wait(background, "s1", nil, 0)
			if err != nil || len(wait.Signals) != 1 || !wait.Signals[0].Cut || len(wait.Signals[0].Tags) != 0 || encodedSize(wait.Signals[0])+1 > budget {
				t.Fatalf("bounded wait = %+v, %v", wait, err)
			}
			rec, err := f.m.readRecord("a")
			if err != nil || !slices.Equal(rec.Tags, want) {
				t.Fatalf("persisted tags were cut: %+v, %v", rec, err)
			}
			// Unreadable-record fallback also has to fit, including on Stop of a read row.
			if err := os.WriteFile(f.m.recordPath("a"), []byte("unreadable"), 0600); err != nil {
				t.Fatal(err)
			}
			fallback, err := f.m.Stop(background, "s1", "a", "test")
			if err != nil || !fallback.Cut || len(fallback.Tags) != 0 || encodedSize(fallback) > budget {
				t.Fatalf("bounded fallback = %+v, %v", fallback, err)
			}
		})
	}
}

func TestTagsPagination(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.SummaryMaxBytes = 256
		c.ResponseMaxBytes = 256 + envelopeBytes + EntryOverheadBytes
	})
	want := []string{strings.Repeat("\"日本\n", 65)}
	for _, id := range []string{"a", "b", "c"} {
		if err := f.m.Register(Registration{ID: id, Owner: "s1", Kind: "fake", Tags: want}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		list, err := f.m.List(ListQuery{Owner: "s1", Cursor: cursor})
		if err != nil || len(list.Items) != 1 {
			t.Fatalf("page = %+v, %v", list, err)
		}
		item := list.Items[0]
		if item.Cut || !slices.Equal(item.Tags, want) || seen[item.ID] {
			t.Fatalf("pagination discarded tags or repeated item: %+v", item)
		}
		seen[item.ID] = true
		if list.Next == "" {
			break
		}
		cursor = list.Next
	}
	if len(seen) != 3 {
		t.Fatalf("got %d items, want 3", len(seen))
	}
}

func TestTagsRegistrationWriteFailure(t *testing.T) {
	f := newFixture(t, nil)
	// A directory in place of the destination makes the atomic rename fail.
	if err := os.Mkdir(f.m.recordPath("a"), 0700); err != nil {
		t.Fatal(err)
	}
	tags := []string{strings.Repeat("complete metadata", 10000)}
	reg := Registration{ID: "a", Owner: "s1", Kind: "fake", Tags: tags}
	if err := f.m.Register(reg); err == nil {
		t.Fatal("registration unexpectedly succeeded")
	}
	if counts := f.m.Counts("s1"); counts.Total != 0 || counts.Active != 0 {
		t.Fatalf("partial registration: %+v", counts)
	}
	if _, err := f.m.Status("s1", "a"); !errors.Is(err, ErrUnknownHandle) {
		t.Fatalf("failed handle exists: %v", err)
	}
	if err := os.Remove(f.m.recordPath("a")); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Register(reg); err != nil {
		t.Fatal(err)
	}
	rec, err := f.m.readRecord("a")
	if err != nil || !slices.Equal(rec.Tags, tags) {
		t.Fatalf("large metadata truncated: %+v, %v", rec, err)
	}
}

func TestTagsEntryFitOrderAndCopies(t *testing.T) {
	rec := Record{ID: "a", Kind: "fake", State: StateDone, Summary: "summary", Tags: []string{"task"}}
	entry := entryOf(rec, 100, 100)
	entry.Tags[0] = "projection mutation"
	if rec.Tags[0] != "task" {
		t.Fatal("entry aliases record")
	}
	entry.Tags = slices.Clone(rec.Tags)
	// Each optional field is dropped before tags, and tags before summary.
	entry.ConfigNote, entry.ResumedFrom, entry.RefTranscript = "note", "from", "transcript"
	for _, field := range []string{"config", "resume", "transcript", "tags"} {
		budget := encodedSize(entry) - 1
		got := fitEntry(entry, budget)
		if !got.Cut || got.Summary != "summary" {
			t.Fatalf("fit %s = %+v", field, got)
		}
		switch field {
		case "config":
			if got.ConfigNote != "" || got.ResumedFrom == "" || got.RefTranscript == "" || len(got.Tags) == 0 {
				t.Fatalf("config order: %+v", got)
			}
		case "resume":
			if got.ResumedFrom != "" || got.RefTranscript == "" || len(got.Tags) == 0 {
				t.Fatalf("resume order: %+v", got)
			}
		case "transcript":
			if got.RefTranscript != "" || len(got.Tags) == 0 {
				t.Fatalf("transcript order: %+v", got)
			}
		case "tags":
			if len(got.Tags) != 0 {
				t.Fatalf("tags order: %+v", got)
			}
		}
		entry = got
	}
	if rec.Tags[0] != "task" {
		t.Fatal("fit mutated stored tags")
	}
}

func TestWaitEntryIncludesSeparator(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.SummaryMaxBytes = 512
		c.ResponseMaxBytes = 512 + envelopeBytes + EntryOverheadBytes
	})
	// Tags can use all fixed-field allowance, leaving an entry that fits exactly but
	// still needs its separator. It must be cut and delivered, never deferred forever.
	budget := int(f.m.cfg.ResponseMaxBytes) - envelopeBytes
	f.start(t, "s1", "a")
	f.finish(t, "a", Result{Summary: "summary"})
	f.m.mu.Lock()
	rec := f.m.rows["a"].rec
	rec.Tags = []string{""}
	size := encodedSize(entryOf(*rec, int(f.m.cfg.SummaryMaxBytes), f.m.detailLimit()))
	rec.Tags[0] = strings.Repeat("x", budget-size)
	f.m.mu.Unlock()
	wait, err := f.m.Wait(background, "s1", nil, 0)
	if err != nil || len(wait.Signals) != 1 || !wait.Signals[0].Cut || len(wait.Signals[0].Tags) != 0 {
		t.Fatalf("boundary wait = %+v, %v", wait, err)
	}
}

func TestListTagsIncludeSeparator(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		c.SummaryMaxBytes = 512
		c.ResponseMaxBytes = 512 + envelopeBytes + EntryOverheadBytes
	})
	budget := int(f.m.cfg.ResponseMaxBytes) - envelopeBytes
	f.start(t, "s1", "a")
	f.m.mu.Lock()
	r := f.m.rows["a"]
	item := ListItem{ID: r.id, Kind: r.kind, State: r.state, Label: r.label, T: formatTime(r.changed), Tags: []string{""}}
	r.tags = []string{strings.Repeat("x", budget-encodedSize(item))}
	f.m.mu.Unlock()
	list, err := f.m.List(ListQuery{Owner: "s1"})
	if err != nil || len(list.Items) != 1 || !list.Items[0].Cut || len(list.Items[0].Tags) != 0 || encodedSize(list.Items[0])+1 > budget {
		t.Fatalf("boundary list = %+v, %v", list, err)
	}
}

func TestEmptyTagsPreserveJSONShapes(t *testing.T) {
	for _, tags := range [][]string{nil, {}} {
		for _, value := range []any{
			Entry{ID: "a", Kind: "fake", State: StateRunning, Tags: tags},
			ListItem{ID: "a", Kind: "fake", State: StateRunning, Tags: tags},
			Record{Tags: tags}, indexRow{Tags: tags},
		} {
			data, err := json.Marshal(value)
			if err != nil || strings.Contains(string(data), `"tags"`) || strings.Contains(string(data), `"cut"`) {
				t.Fatalf("empty metadata changed shape: %s, %v", data, err)
			}
		}
	}
}
