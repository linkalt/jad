package native

import (
	"encoding/json"
	"strings"
	"testing"
)

// An async wait that blocks records a wait on each live profile_message handle it waits for. When
// a later handle's wait would close a loop of blocked profiles, the wait is refused with
// profile_cycle before it waits, and the wait already recorded on an earlier handle is ended. A
// poll (wait_ms 0) records no wait at all, so it is never refused as a loop.
func TestAsyncWaitRefusedOnALaterHandleEndsTheEarlierWaits(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	first := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	second := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	if first == "" || second == "" || first == second {
		t.Fatalf("two handles were not started: %q %q", first, second)
	}
	free := &blockerRun{controlRun: f.messenger.run(t, 0)}
	looping := &blockerRun{controlRun: f.messenger.run(t, 1), refuse: true}
	f.host.mu.Lock()
	f.host.profileMessages[first], f.host.profileMessages[second] = free, looping
	f.host.mu.Unlock()
	defer free.finish(ProfileMessageOutcome{Text: "done"})
	defer looping.finish(ProfileMessageOutcome{Text: "done"})

	poll := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "ids": []any{first, second}, "wait_ms": json.Number("0")})
	if strings.Contains(poll, "profile_cycle") || free.begun.Load() != 0 || looping.begun.Load() != 0 {
		t.Fatalf("a poll recorded waits (%d, %d) or was refused:\n%s", free.begun.Load(), looping.begun.Load(), poll)
	}

	out := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "ids": []any{first, second}, "wait_ms": json.Number("5000")})
	if !strings.Contains(out, "profile_cycle") {
		t.Fatalf("a wait that closes a loop on its second handle was not refused:\n%s", out)
	}
	if free.begun.Load() != 1 || free.waitEnd.Load() != 1 || looping.begun.Load() != 1 || looping.waitEnd.Load() != 0 {
		t.Fatalf("waits: first begun %d ended %d, second begun %d ended %d; want the first's recorded wait ended and the second never recorded",
			free.begun.Load(), free.waitEnd.Load(), looping.begun.Load(), looping.waitEnd.Load())
	}

	// A handle whose message has ended blocks nobody: a wait on it alone records no wait.
	looping.finish(ProfileMessageOutcome{Text: "looked"})
	if out := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "ids": []any{second}, "wait_ms": json.Number("5000")}); strings.Contains(out, "profile_cycle") || looping.begun.Load() != 1 {
		t.Fatalf("a wait on an ended message recorded a wait (%d) or was refused:\n%s", looping.begun.Load(), out)
	}
}
