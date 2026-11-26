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
