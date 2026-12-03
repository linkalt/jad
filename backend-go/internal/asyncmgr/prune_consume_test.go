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
// whatever read them (a wait, MarkRead or a reset), and the files of the removed rows are retired.
func TestConsumingSignalsAppliesKeepFinishedAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		read func(*testing.T, *fixture)
	}{
		{"wait", func(t *testing.T, f *fixture) {
			res, err := f.m.Wait(background, "s1", nil, 0)
			if err != nil || len(res.Signals) != 3 {
				t.Fatalf("Wait = %d signals, %v; want 3", len(res.Signals), err)
			}
		}},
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
