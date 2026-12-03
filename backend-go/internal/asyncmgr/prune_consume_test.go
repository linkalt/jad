package asyncmgr

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// blockRecord makes the removal of id's record fail with an error other than not-exist: the
// record file becomes a folder with something in it.
func blockRecord(t *testing.T, m *Manager, id string) {
	t.Helper()
	path := m.recordPath(id)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) rowCount() int {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	return len(f.m.rows)
}

// A result file is retired with its record. When the record cannot be removed, it still names
// the file, so the file stays: a prune retires only the files of the records it removed.
func TestPruneDoesNotRetireTheResultOfARecordItCouldNotRemove(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.RetentionDays = 1 })
	var got retired
	f.m.SetOnRetire(got.hook(t, f.m))
	for _, id := range []string{"a", "b"} {
		f.start(t, "s1", id)
		f.finish(t, id, Result{Summary: id, Ref: "/r/" + id + ".txt"})
		f.m.MarkRead("s1", id)
	}
	blockRecord(t, f.m, "a")
	f.clock.Advance(2 * 24 * time.Hour)
	f.m.Prune()
	if f.rowCount() != 0 {
		t.Fatalf("rows = %d, want both pruned from memory", f.rowCount())
	}
	if want := []string{"/r/b.txt"}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired = %v, want %v: the record of a is still on disk", got.got(), want)
	}
}

// A handle deleted while it runs is removed when it ends; if its record cannot be removed, the
// result file it names is not retired.
func TestCompleteDoesNotRetireTheResultOfADeletedRecordItCouldNotRemove(t *testing.T) {
	f := newFixture(t, nil)
	var got retired
	f.m.SetOnRetire(got.hook(t, f.m))
	f.start(t, "s1:a", "live")
	f.start(t, "s1:a", "other")
	if n := f.m.DeleteOwnersWithPrefix("s1:", "session_deleted"); n != 2 {
		t.Fatalf("cancelled = %d, want both", n)
	}
	blockRecord(t, f.m, "live")
	f.finish(t, "other", Result{State: StateStopped, Reason: "session_deleted", Ref: "/r/other.txt"})
	f.finish(t, "live", Result{State: StateStopped, Reason: "session_deleted", Ref: "/r/live.txt"})
	if want := []string{"/r/other.txt"}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired = %v, want %v", got.got(), want)
	}
}

func finishUnread(t *testing.T, f *fixture, ids ...string) {
	t.Helper()
	for _, id := range ids {
		f.start(t, "s1", id)
		f.finish(t, id, Result{Summary: id, Ref: "/r/" + id + ".txt"})
		f.clock.Advance(time.Second)
	}
}

// Reading unread signals makes them finished rows: the count rule applies in the same call,
// when MarkRead or a reset read them (a call that returns the entries keeps their rows: the
// tests below), and the files of the removed rows are retired.
func TestConsumingSignalsAppliesKeepFinishedAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		read func(*testing.T, *fixture)
	}{
		{"mark read", func(t *testing.T, f *fixture) {
			for _, id := range []string{"a", "b", "c"} {
				f.m.MarkRead("s1", id)
			}
		}},
		{"reset", func(t *testing.T, f *fixture) { f.m.ResetOwner("s1", "session_reset") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(c *Config) { c.KeepFinished = 1 })
			var got retired
			f.m.SetOnRetire(got.hook(t, f.m))
			finishUnread(t, f, "a", "b", "c")
			tc.read(t, f)
			if n := f.rowCount(); n != 1 {
				t.Fatalf("rows = %d right after the read, want keep_finished (1)", n)
			}
			if want := []string{"/r/a.txt", "/r/b.txt"}; !slices.Equal(got.got(), want) {
				t.Fatalf("retired = %v, want %v", got.got(), want)
			}
			for _, id := range []string{"a", "b"} {
				if _, err := os.Stat(f.m.recordPath(id)); !os.IsNotExist(err) {
					t.Fatalf("record %s is still on disk (%v)", id, err)
				}
			}
			if cnt := f.m.Counts("s1"); cnt.Total != 1 || cnt.Unread != 0 {
				t.Fatalf("counts = %+v, want one read row", cnt)
			}
		})
	}
}

// A pass that flips a row read (its unread signal expired) and removes it (over keep_finished)
// does not rewrite its record first.
func TestPruneDoesNotRewriteARecordItRemoves(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.KeepFinished = 1; c.UnreadTTLDays = 1 })
	f.start(t, "s1", "a")
	f.finish(t, "a", Result{Summary: "a"}) // unread
	f.clock.Advance(time.Hour)
	f.start(t, "s1", "b")
	f.finish(t, "b", Result{Summary: "b"})
	f.m.MarkRead("s1", "b")
	if f.rowCount() != 2 {
		t.Fatalf("rows = %d, want a and b", f.rowCount())
	}
	var rewritten []string
	f.m.beforeRecordRewrite = func(id string) { rewritten = append(rewritten, id) }
	f.clock.Advance(2 * 24 * time.Hour)
	f.m.Prune()
	if _, err := os.Stat(f.m.recordPath("a")); !os.IsNotExist(err) {
		t.Fatalf("record a is still on disk (%v)", err)
	}
	if len(rewritten) != 0 {
		t.Fatalf("records rewritten = %v, want none: a was removed in the same pass", rewritten)
	}
}

// resultFile writes a real result file for a handle and returns its path.
func resultFile(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".txt")
	if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// retireFiles is a retire callback that records the refs like retired.hook and removes the
// files, as the tools host does.
func retireFiles(t *testing.T, f *fixture) *retired {
	t.Helper()
	got := &retired{}
	record := got.hook(t, f.m)
	f.m.SetOnRetire(func(refs []string) {
		record(refs)
		for _, ref := range refs {
			_ = os.Remove(ref)
		}
	})
	return got
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// The count rule applies to the signals a wait just read, but never removes a row (and
// retires its result file) that the same wait returns to its caller: older unprotected rows go
// in their place, and the delivered rows go at the next prune.
func TestWaitKeepsTheRowsItDeliversThroughItsOwnPrune(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.KeepFinished = 1 })
	got := retireFiles(t, f)
	refs := map[string]string{}
	for _, id := range []string{"old", "a", "b"} {
		refs[id] = resultFile(t, id)
		f.start(t, "s1", id)
		f.finish(t, id, Result{Summary: id, Ref: refs[id]})
		f.clock.Advance(time.Second)
	}
	f.m.MarkRead("s1", "old") // finished and read; keep_finished 1 still holds with it alone
	res, err := f.m.Wait(background, "s1", nil, 0)
	if err != nil || !slices.Equal(ids(res.Signals), []string{"a", "b"}) {
		t.Fatalf("Wait = %v, %v; want a, b", ids(res.Signals), err)
	}
	for _, s := range res.Signals {
		if s.Ref != refs[s.ID] || !fileExists(s.Ref) {
			t.Fatalf("delivered %s: ref %q, file present %v; want its result file kept", s.ID, s.Ref, fileExists(s.Ref))
		}
	}
	if want := []string{refs["old"]}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired by the wait = %v, want only the older read row %v", got.got(), want)
	}
	if n := f.rowCount(); n != 2 {
		t.Fatalf("rows = %d after the wait, want the two delivered", n)
	}
	if again, _ := f.m.Wait(background, "s1", nil, 0); len(again.Signals) != 0 {
		t.Fatalf("second Wait = %v, want no repeat", ids(again.Signals))
	}
	f.m.Prune()
	if want := []string{refs["old"], refs["a"]}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired after Prune = %v, want %v", got.got(), want)
	}
	if !fileExists(refs["b"]) || fileExists(refs["a"]) || f.rowCount() != 1 {
		t.Fatalf("after Prune: b file %v, a file %v, rows %d; want b only", fileExists(refs["b"]), fileExists(refs["a"]), f.rowCount())
	}
}

// Stop returns the entry of a handle it consumes: the count rule must not retire that
// entry's result file in the same call, even when its row is the oldest finished one (the
// newer read row goes in its place), and does at the next prune.
func TestStopKeepsTheResultOfTheEntryItReturns(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.KeepFinished = 1 })
	got := retireFiles(t, f)
	refA, refB := resultFile(t, "a"), resultFile(t, "b")
	f.start(t, "s1", "a")
	f.finish(t, "a", Result{Summary: "a", Ref: refA})
	f.clock.Advance(time.Second)
	f.start(t, "s1", "b")
	f.finish(t, "b", Result{Summary: "b", Ref: refB})
	f.m.MarkRead("s1", "b")
	entry, err := f.m.Stop(background, "s1", "a", "model")
	if err != nil || entry.State != StateDone || entry.Ref != refA {
		t.Fatalf("Stop = %+v, %v; want a's terminal entry with its ref", entry, err)
	}
	if want := []string{refB}; !slices.Equal(got.got(), want) || !fileExists(refA) || f.rowCount() != 1 {
		t.Fatalf("Stop retired %v, a file %v, rows %d; want b only and a kept", got.got(), fileExists(refA), f.rowCount())
	}
	f.clock.Advance(time.Second)
	f.start(t, "s1", "c")
	f.finish(t, "c", Result{Summary: "c", Ref: resultFile(t, "c")})
	f.m.MarkRead("s1", "c")
	if want := slices.Sorted(slices.Values([]string{refA, refB})); !slices.Equal(got.got(), want) {
		t.Fatalf("retired after the next consume = %v, want %v", got.got(), want)
	}
}

// StopMany consumes every requested signal before it prunes, and the prune keeps every
// requested row: the consume of the newer unread A cannot remove the older read B, which the
// same call returns as its second result.
func TestStopManyKeepsEveryRequestedRowThroughItsOwnPrune(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.KeepFinished = 1 })
	got := retireFiles(t, f)
	refA, refB := resultFile(t, "a"), resultFile(t, "b")
	f.start(t, "s1", "b")
	f.finish(t, "b", Result{Summary: "b", Ref: refB})
	f.m.MarkRead("s1", "b")
	f.clock.Advance(time.Second)
	f.start(t, "s1", "a")
	f.finish(t, "a", Result{Summary: "a", Ref: refA})
	res := f.m.StopMany(background, "s1", []string{"a", "b"}, "model")
	if len(res) != 2 {
		t.Fatalf("StopMany returned %d results, want 2", len(res))
	}
	for i, want := range []struct{ id, ref string }{{"a", refA}, {"b", refB}} {
		if res[i].Err != nil || res[i].ID != want.id || res[i].Entry.State != StateDone || res[i].Entry.Ref != want.ref {
			t.Fatalf("result %d = %+v, want %s done with its ref", i, res[i], want.id)
		}
	}
	if len(got.got()) != 0 || !fileExists(refA) || !fileExists(refB) || f.rowCount() != 2 {
		t.Fatalf("StopMany retired %v, files a %v b %v, rows %d; want nothing removed", got.got(), fileExists(refA), fileExists(refB), f.rowCount())
	}
	f.m.Prune()
	if want := []string{refB}; !slices.Equal(got.got(), want) || f.rowCount() != 1 {
		t.Fatalf("after Prune retired %v, rows %d; want the older b only", got.got(), f.rowCount())
	}
}
