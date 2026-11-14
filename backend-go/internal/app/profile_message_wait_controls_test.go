package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// A local message hands the caller's wait_controls to the target run's request (T-014 D5), with
// the target's depth at 1 or more: from a user's run, from a delegated run, and from a sub-agent of
// the session's profile, whose tool is built from that profile's settings (D11).
func TestProfileMessageHandsTheCallersWaitControlsToTheTargetRun(t *testing.T) {
	f := newLayoutFixture(t)
	messenger := profileMessenger{resolver: f.service.resolver}
	for _, tc := range []struct {
		name      string
		caller    tools.CallerContext
		child     bool
		on        bool
		wantDepth int
	}{
		{name: "user run, off", on: false, wantDepth: 1},
		{name: "user run, on", on: true, wantDepth: 1},
		{name: "delegated run, on", caller: tools.CallerContext{ChainDepth: 1}, on: true, wantDepth: 2},
		{name: "sub-agent, on", caller: tools.CallerContext{Depth: 1}, child: true, on: true, wantDepth: 2},
		{name: "sub-agent, off", caller: tools.CallerContext{Depth: 1}, child: true, on: false, wantDepth: 2},
	} {
		ctx := context.Background()
		if tc.child {
			ctx = native.WithChildCall(ctx)
		}
		request := native.ProfileMessageRequest{
			OwnerKey:     profileMessageOwner,
			Target:       "review/reviewer",
			Message:      "hi",
			Caller:       tc.caller,
			WaitControls: tc.on,
		}
		plan, err := messenger.Prepare(callerContext(t, f, ctx), request)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := plan.(*profileMessagePlan).request(&profileMessageRun{}, false)
		if got.WaitControl != tc.on || got.Depth != tc.wantDepth {
			t.Errorf("%s: target run request WaitControl %v, Depth %d; want %v, %d", tc.name, got.WaitControl, got.Depth, tc.on, tc.wantDepth)
		}
	}
}

// A message the remote API brings has no local caller and no caller settings: its run never asks
// for wait controls, and its depth stays 0 (T-014 D4/D5).
func TestRemoteMessageRunNeverAsksForWaitControls(t *testing.T) {
	f := newLayoutFixture(t)
	registry := &recordingProfileRuns{err: httpapi.ErrSessionBusy}
	f.service.resolver.SetProfileRuns(registry)
	backend := remoteBackend{resolver: f.service.resolver, runTimeout: time.Minute, runs: newRemoteRunIndex()}
	_, err := backend.SendMessage(context.Background(), remoteapi.MessageRequest{Session: "demo", Profile: "review/reviewer", Message: "hi", Caller: "remote:peer"})
	if !errors.Is(err, remoteapi.ErrBusy) {
		t.Fatalf("SendMessage err = %v, want the registry's busy answer", err)
	}
	if len(registry.got) != 1 {
		t.Fatalf("the registry got %d starts, want 1", len(registry.got))
	}
	if got := registry.got[0]; got.WaitControl || got.Depth != 0 {
		t.Fatalf("remote run request WaitControl %v, Depth %d; want false, 0", got.WaitControl, got.Depth)
	}
}
