package asyncmgr

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// retired records what an onRetire callback was given, and fails the test when the callback runs
// while the manager's lock is held (a call that takes it would block).
type retired struct {
	mu   sync.Mutex
	refs []string
}

func (r *retired) hook(t *testing.T, m *Manager) func([]string) {
	return func(refs []string) {
		done := make(chan struct{})
		go func() {
			m.ActiveRefs()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("onRetire runs while the manager's lock is held")
		}
		r.mu.Lock()
		r.refs = append(r.refs, refs...)
		r.mu.Unlock()
	}
}

func (r *retired) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(slices.Values(r.refs))
}

func TestResultMaxTotalBytesDefaultsTo128MiBAndRefusesANegativeValue(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.ResultMaxTotalBytes != 128<<20 {
		t.Fatalf("default = %d, want 128 MiB", cfg.ResultMaxTotalBytes)
	}
	cfg.ResultMaxTotalBytes = 0
	if err := cfg.Validate(); err != nil {
		t.Fatalf("0 (no cap): %v", err)
	}
	cfg.ResultMaxTotalBytes = -1
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "result_max_total_bytes") {
		t.Fatalf("-1: %v, want refused", err)
	}
}

// ref_error is kept in the record, cut at the ref cap, and shown by status and wait, also after a
// restart; it follows ref in the entry.
func TestRefErrorReachesWaitStatusAndTheRecord(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "s1", "a")
	f.finish(t, "a", Result{Summary: "ok", Cut: true, RefError: "result_fetch_failed"})
	f.start(t, "s1", "b")
	f.finish(t, "b", Result{Summary: "ok", RefError: strings.Repeat("e", 2*refMaxBytes)})
	status, err := f.m.Status("s1", "a")
	if err != nil || status.RefError != "result_fetch_failed" || status.Ref != "" || !status.Cut {
		t.Fatalf("status = %+v, %v", status, err)
	}
	wait, err := f.m.Wait(background, "s1", []string{"a"}, 0)
	if err != nil || len(wait.Signals) != 1 || !reflect.DeepEqual(wait.Signals[0], status) {
		t.Fatalf("wait = %+v, %v; want the status entry", wait, err)
	}
	if long, err := f.m.Status("s1", "b"); err != nil || len(long.RefError) != refMaxBytes {
		t.Fatalf("long ref_error = %d bytes, %v; want cut at %d", len(long.RefError), err, refMaxBytes)
	}
	full := Entry{ID: "a", Kind: "k", State: StateDone, Ref: "/r.txt", RefError: "result_file_missing", RefTranscript: "/t"}
	if raw, _ := json.Marshal(full); !strings.Contains(string(raw), `"ref":"/r.txt","ref_error":"result_file_missing","ref_transcript":"/t"`) {
		t.Fatalf("entry field order: %s", raw)
	}
	if got := fitEntry(full, encodedSize(full)-10); got.RefError != full.RefError {
		t.Fatalf("fitEntry dropped ref_error: %+v", got)
	}
	f.m.Close()
	f.open(t)
	if again, err := f.m.Status("s1", "a"); err != nil || again.RefError != "result_fetch_failed" {
		t.Fatalf("after a restart status = %+v, %v", again, err)
	}
}

// keep_finished retires the result file of every record it removes, outside the lock; a retained
// record's file is still active.
func TestPruneByKeepFinishedRetiresTheResultFiles(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.KeepFinished = 1 })
	var got retired
	f.m.SetOnRetire(got.hook(t, f.m))
	for _, id := range []string{"a", "b", "c"} {
		f.start(t, "s1", id)
		f.finish(t, id, Result{Summary: id, Ref: "/r/" + id + ".txt"})
		f.m.MarkRead("s1", id)
	}
	f.m.Prune()
	if want := []string{"/r/a.txt", "/r/b.txt"}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired = %v, want %v", got.got(), want)
	}
	if active := f.m.ActiveRefs(); len(active) != 1 {
		t.Fatalf("active = %v, want only c's", active)
	} else if _, ok := active["/r/c.txt"]; !ok {
		t.Fatalf("active = %v, want c's", active)
	}
}

// retention_days retires the files of the records it removes for age.
func TestPruneByRetentionDaysRetiresTheResultFiles(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.RetentionDays = 1 })
	var got retired
	f.m.SetOnRetire(got.hook(t, f.m))
	f.start(t, "s1", "old")
	f.finish(t, "old", Result{Summary: "old", Ref: "/r/old.txt"})
	f.m.MarkRead("s1", "old")
	f.clock.Advance(2 * 24 * time.Hour)
	f.start(t, "s1", "new")
	f.finish(t, "new", Result{Summary: "new", Ref: "/r/new.txt"})
	f.m.MarkRead("s1", "new")
	f.m.Prune()
	if want := []string{"/r/old.txt"}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired = %v, want %v", got.got(), want)
	}
}

// A session delete retires the files of its finished handles now and of a live one when it ends
// (endRemove); another session's file stays.
func TestDeleteOwnersWithPrefixRetiresTheResultFiles(t *testing.T) {
	f := newFixture(t, nil)
	var got retired
	f.m.SetOnRetire(got.hook(t, f.m))
	f.start(t, "s1:a", "done")
	f.finish(t, "done", Result{Summary: "done", Ref: "/r/done.txt"})
	f.start(t, "s1:a", "live")
	f.start(t, "s2:a", "other")
	f.finish(t, "other", Result{Summary: "other", Ref: "/r/other.txt"})
	if n := f.m.DeleteOwnersWithPrefix("s1:", "session_deleted"); n != 1 {
		t.Fatalf("cancelled = %d, want the live handle", n)
	}
	if want := []string{"/r/done.txt"}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired = %v, want %v", got.got(), want)
	}
	f.finish(t, "live", Result{State: StateStopped, Reason: "session_deleted", Ref: "/r/live.txt"})
	if want := []string{"/r/done.txt", "/r/live.txt"}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired = %v, want %v", got.got(), want)
	}
	if _, err := f.m.Status("s1:a", "live"); err == nil {
		t.Fatal("the deleted session's live handle is still there")
	}
	if active := f.m.ActiveRefs(); len(active) != 1 {
		t.Fatalf("active = %v, want only the other session's", active)
	}
}

// The index keeps a read handle's ref, so after a restart its file is still active and retired
// with its record; files retired by the prune of Open wait for the callback.
func TestRefsSurviveARestartAndOpenRetiresBeforeTheCallback(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.KeepFinished = 5 })
	for _, id := range []string{"a", "b"} {
		f.start(t, "s1", id)
		f.finish(t, id, Result{Summary: id, Ref: "/r/" + id + ".txt"})
		f.m.MarkRead("s1", id)
	}
	f.m.Close()
	f.open(t)
	if active := f.m.ActiveRefs(); len(active) != 2 {
		t.Fatalf("active after a restart = %v, want both refs", active)
	}
	f.m.Close()
	f.opts.Config.KeepFinished = 1
	f.open(t)
	var got retired
	f.m.SetOnRetire(got.hook(t, f.m))
	if want := []string{"/r/a.txt"}; !slices.Equal(got.got(), want) {
		t.Fatalf("retired at Open = %v, want %v", got.got(), want)
	}
}
