package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// reviewerKey is the session key of the reviewer of the pmFixture's session.
func (p *pmFixture) reviewerKey() string { return sessionKey("local:demo", "review/reviewer") }

// A blocking profile_message and an async wait close a loop together: the coder blocks on its
// message to the reviewer, and the reviewer's async wait on its own message to the coder would block
// the reviewer on the coder. The wait is refused with profile_cycle and leaves no wait behind.
func TestAsyncWaitClosingALoopWithABlockingMessageIsRefused(t *testing.T) {
	p := newPMFixture(t, nil)
	releaseReviewer := p.holdTranscript(t)
	releaseCoder := p.lockCoder(t)
	reviewerHandle := p.handle(t, p.reviewerMessagesCoder(t, "alpha-1", 0))

	done := make(chan string, 1)
	go func() {
		done <- p.sendTo(t, p.callerCtx(t, "dev/coder"), tools.ExecutionContext{SessionKey: p.owner}, "review/reviewer", "alpha-2", 30000)
	}()
	p.waitEdges(t, 1)
	if out := p.asyncAs(t, p.reviewerKey(), map[string]any{"action": "wait", "ids": []any{reviewerHandle}, "wait_ms": json.Number("30000")}); !strings.Contains(out, "profile_cycle") {
		t.Fatalf("the reviewer's async wait on the coder, who blocks on the reviewer, must be refused:\n%s", out)
	}
	p.waitEdges(t, 1)
	// A poll waits for nothing, so it closes no loop.
	if out := p.asyncAs(t, p.reviewerKey(), map[string]any{"action": "wait", "ids": []any{reviewerHandle}, "wait_ms": json.Number("0")}); strings.Contains(out, "profile_cycle") {
		t.Fatalf("a poll was refused as a loop:\n%s", out)
	}
	releaseReviewer()
	if out := <-done; !strings.Contains(out, "answer for alpha-2") {
		t.Fatalf("the coder's own call:\n%s", out)
	}
	releaseCoder()
	p.asyncAs(t, p.reviewerKey(), map[string]any{"action": "stop", "id": reviewerHandle})
	p.waitEdges(t, 0)
}

// Two async waits close a loop together: the coder waits on its message to the reviewer, and the
// reviewer's wait on its message to the coder is refused with profile_cycle. A poll is not.
func TestAsyncWaitClosingALoopWithAnotherAsyncWaitIsRefused(t *testing.T) {
	p := newPMFixture(t, nil)
	releaseReviewer := p.holdTranscript(t)
	releaseCoder := p.lockCoder(t)
	coderHandle := p.handle(t, p.send(t, "alpha-1"))
	reviewerHandle := p.handle(t, p.reviewerMessagesCoder(t, "alpha-2", 0))
	p.waitEdges(t, 0)

	waited := make(chan string, 1)
	go func() { waited <- p.wait(t, coderHandle) }()
	p.waitEdges(t, 1)
	if out := p.asyncAs(t, p.reviewerKey(), map[string]any{"action": "wait", "ids": []any{reviewerHandle}, "wait_ms": json.Number("30000")}); !strings.Contains(out, "profile_cycle") {
		t.Fatalf("the reviewer's async wait on the coder, who waits on the reviewer, must be refused:\n%s", out)
	}
	// With no ids the wait is on every live handle of the reviewer: the same loop.
	if out := p.asyncAs(t, p.reviewerKey(), map[string]any{"action": "wait", "wait_ms": json.Number("30000")}); !strings.Contains(out, "profile_cycle") {
		t.Fatalf("the reviewer's async wait on all its handles must be refused:\n%s", out)
	}
	p.waitEdges(t, 1)
	if out := p.asyncAs(t, p.reviewerKey(), map[string]any{"action": "wait", "ids": []any{reviewerHandle}, "wait_ms": json.Number("0")}); strings.Contains(out, "profile_cycle") {
		t.Fatalf("a poll was refused as a loop:\n%s", out)
	}
	releaseReviewer()
	if got := <-waited; !strings.Contains(got, "answer for alpha-1") {
		t.Fatalf("the awaited answer:\n%s", got)
	}
	p.waitEdges(t, 0)
	releaseCoder()
	p.asyncAs(t, p.reviewerKey(), map[string]any{"action": "stop", "id": reviewerHandle})
}

// Wait loops are found across sessions: a node is the session and the profile. The coder of demo
// blocks on the reviewer of another session, and that reviewer's blocking message to the coder,
// and its async wait on a message to the coder, are refused as cycles. Once the coder's message has
// ended, the same wait is allowed.
func TestWaitLoopAcrossSessionsIsRefused(t *testing.T) {
	f := newLayoutFixture(t)
	addOtherSession(t, f, "other", "review")
	messenger := profileMessenger{resolver: f.service.resolver}
	ctx := context.Background()
	releaseCoder, err := f.service.resolver.LockSession(ctx, "local:demo", "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseCoder()
	releaseOther, err := f.service.resolver.LockSession(ctx, "local:other", "review/reviewer", "")
	if err != nil {
		t.Fatal(err)
	}
	releasedOther := false
	defer func() {
		if !releasedOther {
			releaseOther()
		}
	}()
	resolved, err := f.service.resolver.Resolve(ctx, "local:other", "review/reviewer", "")
	if err != nil {
		t.Fatal(err)
	}
	otherCtx := context.WithValue(ctx, callerMessagesPathKey{}, resolved.Runner.(boundRunner).config.MessagesPath)
	otherOwner := "local:other\x00review/reviewer"
	start := func(ctx context.Context, owner, session, target string, blocking bool) (native.ProfileMessageRun, error) {
		t.Helper()
		plan, err := messenger.Prepare(ctx, native.ProfileMessageRequest{OwnerKey: owner, Session: session, Target: target, Message: "hi", Timeout: time.Minute, MaxQueued: 4, Blocking: blocking})
		if err != nil {
			t.Fatalf("prepare %s -> %s/%s: %v", owner, session, target, err)
		}
		return plan.Start(ctx)
	}

	// demo/dev/coder blocks on other/review/reviewer.
	coderRun, err := start(callerContext(t, f, ctx), profileMessageOwner, "other", "review/reviewer", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(otherCtx, otherOwner, "demo", "dev/coder", true); !errors.Is(err, native.ErrProfileCycle) {
		t.Fatalf("the other session's blocking message back: error = %v, want ErrProfileCycle", err)
	}
	reviewerRun, err := start(otherCtx, otherOwner, "demo", "dev/coder", false)
	if err != nil {
		t.Fatalf("a message nobody blocks on is no wait: %v", err)
	}
	blocker := reviewerRun.(native.ProfileMessageBlocker)
	if end, err := blocker.BeginWait(); !errors.Is(err, native.ErrProfileCycle) || end != nil {
		t.Fatalf("the other session's async wait back: error = %v, want ErrProfileCycle and no wait", err)
	}

	// The coder's message ends: its wait goes, and the reviewer may wait on the coder.
	releaseOther()
	releasedOther = true
	<-coderRun.Done()
	coderRun.(native.ProfileMessageBlocker).EndStartWait()
	end, err := blocker.BeginWait()
	if err != nil {
		t.Fatalf("a wait with no loop: %v", err)
	}
	end()
	reviewerRun.Stop("test")
	<-reviewerRun.Done()
}
