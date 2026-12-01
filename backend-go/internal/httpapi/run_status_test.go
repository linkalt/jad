package httpapi

import (
	"testing"
	"time"
)

// RunStatus reads the newest run the registry holds for the session profile: its status, or ""
// for none; a running run wins over a finished one.
func TestRunStatusReadsTheRegistry(t *testing.T) {
	handler := testHandler(t, &fakeResolver{}, Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute})
	defer handler.Close()
	if got := handler.RunStatus("ref", "dev/base"); got != "" {
		t.Fatalf("no run: %q, want empty", got)
	}
	for _, status := range []string{"completed", "aborted", "failed"} {
		key := "ref\x00" + status
		run, err := handler.runs.begin(key, "turn")
		if err != nil {
			t.Fatal(err)
		}
		if got := handler.RunStatus("ref", status); got != "running" {
			t.Errorf("%s: before it ended %q, want running", status, got)
		}
		run.finish(status, nil)
		if got := handler.RunStatus("ref", status); got != status {
			t.Errorf("%s: after it ended %q", status, got)
		}
	}
	if got := handler.RunStatus("ref", "other"); got != "" {
		t.Errorf("another profile: %q, want empty", got)
	}
	// A retired run is gone: no status, not a stale one.
	run, _ := handler.runs.begin("ref\x00retired", "turn")
	run.finish("completed", nil)
	handler.runs.retire(run)
	if got := handler.RunStatus("ref", "retired"); got != "" {
		t.Errorf("retired: %q, want empty", got)
	}
}

// RunState is RunStatus with the run's times, read together: a running run has its start and no
// end, a finished one both (UTC, the end not before the start), the run RunStatus picks is the one
// RunState describes, and a retired run or an unknown profile is the zero state.
func TestRunStateCarriesTheRunsTimes(t *testing.T) {
	handler := testHandler(t, &fakeResolver{}, Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute})
	defer handler.Close()
	if got := handler.RunState("ref", "dev/base"); got != (RunState{}) {
		t.Fatalf("no run: %+v", got)
	}
	before := time.Now().UTC().Add(-time.Millisecond)
	run, err := handler.runs.begin("ref\x00dev/base", "turn")
	if err != nil {
		t.Fatal(err)
	}
	running := handler.RunState("ref", "dev/base")
	if running.Status != "running" || running.StartedAt.Before(before) || running.StartedAt.Location() != time.UTC || !running.FinishedAt.IsZero() {
		t.Fatalf("running: %+v", running)
	}
	if want := run.summary().StartedAt; running.StartedAt.Format("2006-01-02T15:04:05.000Z") != want {
		t.Errorf("the start %s is not the run summary's %s", running.StartedAt.Format(time.RFC3339Nano), want)
	}
	time.Sleep(2 * time.Millisecond)
	run.finish("completed", nil)
	done := handler.RunState("ref", "dev/base")
	if done.Status != "completed" || !done.StartedAt.Equal(running.StartedAt) || done.FinishedAt.IsZero() || done.FinishedAt.Before(done.StartedAt) || done.FinishedAt.Location() != time.UTC {
		t.Fatalf("finished: %+v (started %+v)", done, running)
	}
	if status := handler.RunStatus("ref", "dev/base"); status != done.Status {
		t.Errorf("RunStatus %q, RunState %q", status, done.Status)
	}
	// A new run of the profile is the one both describe, as running wins over a finished one.
	next, err := handler.runs.begin("ref\x00dev/base", "turn2")
	if err != nil {
		t.Fatal(err)
	}
	if got := handler.RunState("ref", "dev/base"); got.Status != "running" || !got.FinishedAt.IsZero() || got.StartedAt.Before(done.StartedAt) {
		t.Errorf("a second run: %+v", got)
	}
	next.finish("failed", nil)
	if got := handler.RunState("ref", "other"); got != (RunState{}) {
		t.Errorf("another profile: %+v", got)
	}
	// A retired run is gone: the zero state, not a stale one.
	handler.runs.retire(run)
	handler.runs.retire(next)
	if got := handler.RunState("ref", "dev/base"); got != (RunState{}) {
		t.Errorf("retired: %+v", got)
	}
}

// The configured retention is what drops a finished run: the state is held until it ends, then
// the registry retires the run itself and the state is the zero one, with no call to retire.
func TestRunStateIsDroppedWhenTheRetentionEnds(t *testing.T) {
	handler := testHandler(t, &fakeResolver{}, Config{APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: 60 * time.Millisecond})
	defer handler.Close()
	run, err := handler.runs.begin("ref\x00dev/base", "turn")
	if err != nil {
		t.Fatal(err)
	}
	run.finish("completed", nil)
	if got := handler.RunState("ref", "dev/base"); got.Status != "completed" || got.FinishedAt.IsZero() {
		t.Fatalf("right after the run ended: %+v", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for handler.RunState("ref", "dev/base") != (RunState{}) {
		if time.Now().After(deadline) {
			t.Fatalf("the finished run is still held: %+v", handler.RunState("ref", "dev/base"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := handler.RunStatus("ref", "dev/base"); got != "" {
		t.Errorf("RunStatus after the retention: %q", got)
	}
}
