package native

import (
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/tools"
)

// AGENT-06: a top-level run waits for its slot at most max_queue_wait_ms. Past it the run ends
// as timed_out without having started; a stop during the wait is a stop, not a timeout; zero
// waits without a limit (TestSubagentSlotWaitIsNotBoundedByTheAgentsTimeout pins that too).

// queueWaitFixture has one slot held by a blocked "holder" run and a queue wait of waitMS.
func queueWaitFixture(t *testing.T, waitMS int64) (catalog *tools.Catalog, manager *SubagentManager, release chan struct{}) {
	t.Helper()
	release = make(chan struct{})
	settings := subagentSettings(agentNamed("holder"), agentNamed("waiter"))
	settings.MaxConcurrent = 1
	settings.MaxQueueWaitMS = waitMS
	built, manager, host := backgroundCatalog(t, settings, blockedLauncher(release, nil), readOnlyTool("read"))
	t.Cleanup(host.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	if out, meta := subagentCallMeta(t, built, `{"agent":"holder","task":"hold","wait_ms":0}`); meta.State != subagentRunRunning {
		t.Fatalf("holder:\n%s", out)
	}
	return built, manager, release
}

func TestSubagentQueuedRunTimesOutWhenTheQueueWaitExpires(t *testing.T) {
	catalog, manager, release := queueWaitFixture(t, 150)
	queued := runIDOf(t, subagentCall(t, catalog, `{"agent":"waiter","task":"wait","wait_ms":0}`))
	eventually(t, "the queued run to time out", func() bool {
		return strings.Contains(asyncCall(t, catalog, `{"action":"status","id":"`+queued+`"}`), "timed_out")
	})
	status := asyncCall(t, catalog, `{"action":"status","id":"`+queued+`"}`)
	for _, want := range []string{"timed_out", "max_queue_wait_ms", "150 ms", "did not start"} {
		if !strings.Contains(status, want) {
			t.Errorf("the async status of the expired run lacks %q:\n%s", want, status)
		}
	}
	if strings.Contains(status, "late answer") {
		t.Errorf("the expired run ran:\n%s", status)
	}
	manager.mu.Lock()
	queuedCount, running := manager.queued, manager.running
	manager.mu.Unlock()
	if queuedCount != 0 || running != 1 {
		t.Errorf("after the expiry queued = %d, running = %d; want 0 and the holder's 1", queuedCount, running)
	}
	if nodes := manager.tree.Nodes(); len(nodes) != 1 {
		t.Errorf("run tree after the expiry = %+v, want only the holder's node", nodes)
	}

	// The slot is the holder's still, and the queue place is free: the next run is admitted,
	// and starts when the holder ends.
	next := runIDOf(t, subagentCall(t, catalog, `{"agent":"waiter","task":"again","wait_ms":0}`))
	close(release)
	eventually(t, "the next run to finish", func() bool {
		return strings.Contains(asyncCall(t, catalog, `{"action":"status","id":"`+next+`"}`), "late answer")
	})
	manager.mu.Lock()
	queuedCount, running = manager.queued, manager.running
	manager.mu.Unlock()
	if queuedCount != 0 || running != 0 {
		t.Errorf("after every run ended queued = %d, running = %d; want 0 and 0", queuedCount, running)
	}
}

func TestSubagentQueueWaitExpiryIsReportedToTheCallThatWaits(t *testing.T) {
	catalog, _, _ := queueWaitFixture(t, 100)
	out, meta := subagentCallMeta(t, catalog, `{"agent":"waiter","task":"wait","wait_ms":3000}`)
	if meta.State != subagentRunTimedOut || meta.Code != "subagent_timeout" {
		t.Fatalf("meta = %+v:\n%s", meta, out)
	}
	if !strings.Contains(out, "max_queue_wait_ms") || !strings.Contains(out, "did not start") || strings.Contains(out, "did not finish within") {
		t.Errorf("the call does not say the run never started because of the queue wait:\n%s", out)
	}
}

func TestSubagentAsyncHandleOfAnExpiredQueuedRunIsTimedOut(t *testing.T) {
	catalog, _, _ := queueWaitFixture(t, 100)
	queued := runIDOf(t, subagentCall(t, catalog, `{"agent":"waiter","task":"wait","wait_ms":0}`))
	got := asyncCall(t, catalog, `{"action":"wait","wait_ms":3000}`)
	for _, want := range []string{queued, "timed_out", "max_queue_wait_ms"} {
		if !strings.Contains(got, want) {
			t.Errorf("the async wait lacks %q:\n%s", want, got)
		}
	}
}

func TestSubagentStopDuringTheQueueWaitIsAStopNotATimeout(t *testing.T) {
	catalog, manager, _ := queueWaitFixture(t, 60_000)
	queued := runIDOf(t, subagentCall(t, catalog, `{"agent":"waiter","task":"wait","wait_ms":0}`))
	asyncCall(t, catalog, `{"action":"stop","id":"`+queued+`"}`)
	eventually(t, "the queued run to stop", func() bool {
		return strings.Contains(asyncCall(t, catalog, `{"action":"status","id":"`+queued+`"}`), "stopped")
	})
	if status := asyncCall(t, catalog, `{"action":"status","id":"`+queued+`"}`); strings.Contains(status, "timed_out") || strings.Contains(status, "max_queue_wait_ms") {
		t.Errorf("a stopped run reads as a queue timeout:\n%s", status)
	}
	manager.mu.Lock()
	queuedCount, running := manager.queued, manager.running
	manager.mu.Unlock()
	if queuedCount != 0 || running != 1 {
		t.Errorf("after the stop queued = %d, running = %d; want 0 and the holder's 1", queuedCount, running)
	}
	if nodes := manager.tree.Nodes(); len(nodes) != 1 {
		t.Errorf("run tree after the stop = %+v, want only the holder's node", nodes)
	}
}

func TestSubagentZeroQueueWaitIsUnbounded(t *testing.T) {
	catalog, _, release := queueWaitFixture(t, 0)
	queued := runIDOf(t, subagentCall(t, catalog, `{"agent":"waiter","task":"wait","wait_ms":0}`))
	time.Sleep(400 * time.Millisecond)
	if out := asyncCall(t, catalog, `{"action":"status","id":"`+queued+`"}`); !strings.Contains(out, "queued") || strings.Contains(out, "timed_out") {
		t.Fatalf("with max_queue_wait_ms 0 the run must go on waiting:\n%s", out)
	}
	close(release)
	eventually(t, "the queued run to finish with its answer", func() bool {
		return strings.Contains(asyncCall(t, catalog, `{"action":"status","id":"`+queued+`"}`), "late answer")
	})
}

func TestSubagentQueueWaitDoesNotBoundARunThatHoldsItsSlot(t *testing.T) {
	// The holder runs far longer than the queue wait: the wait bounds only the queue.
	catalog, _, release := queueWaitFixture(t, 100)
	time.Sleep(300 * time.Millisecond)
	if out := asyncCall(t, catalog, `{"action":"list"}`); strings.Contains(out, "timed_out") {
		t.Fatalf("the running holder timed out:\n%s", out)
	}
	close(release)
}
