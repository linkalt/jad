package native

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/asyncmgr"
)

// boundPlan is a controlPlan that records the handle it is bound to.
type boundPlan struct {
	controlPlan
	id, dir, owner string
}

func (p *boundPlan) BindAsyncHandle(id, asyncDir, owner string) {
	p.id, p.dir, p.owner = id, asyncDir, owner
}

type bindingMessenger struct {
	*controlMessenger
	plan *boundPlan
}

func (m *bindingMessenger) Prepare(ctx context.Context, request ProfileMessageRequest) (ProfileMessagePlan, error) {
	if _, err := m.controlMessenger.Prepare(ctx, request); err != nil {
		return nil, err
	}
	m.plan = &boundPlan{controlPlan: controlPlan{m.controlMessenger}}
	return m.plan, nil
}

// A plan that takes its handle is told the handle's id, folder and owner before it starts.
func TestProfileMessageHandleIsBoundToItsPlanBeforeTheStart(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	messenger := &bindingMessenger{controlMessenger: &controlMessenger{queued: true}}
	tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, messenger, f.host)
	if err != nil {
		t.Fatal(err)
	}
	f.message = tool
	id := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	if id == "" || messenger.plan == nil || messenger.plan.id != id || messenger.plan.dir != f.host.dir || messenger.plan.owner != "s1:main" {
		t.Fatalf("handle %q, plan bound to %+v", id, messenger.plan)
	}
}

// A queued handle a restart lost is reopened under its id and follows the plan sent again to its
// answer; one that is not the owner's is refused and nothing starts; a start that fails ends the
// handle failed, unread.
func TestResumeProfileMessageReopensTheHandleAndFollowsItsRun(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	f.messenger.queued = true
	id := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	failing := handleIDPattern.FindString(f.send(t, sessionCaller, 0))
	second, err := NewAsyncHost(filepath.Join(f.dir, ".async"), asyncmgr.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	again := &controlMessenger{}
	if _, err := second.ResumeProfileMessage(context.Background(), id, "s2:other", "dev/reviewer", profileMessageSettings(), controlPlan{again}); !errors.Is(err, ErrHandleNotResumed) || !errors.Is(err, asyncmgr.ErrNotReopenable) {
		t.Fatalf("another owner: err = %v", err)
	}
	if again.started() != 0 {
		t.Fatal("a refused resume started the plan")
	}
	run, err := second.ResumeProfileMessage(context.Background(), id, "s1:main", "dev/reviewer", profileMessageSettings(), controlPlan{again})
	if err != nil {
		t.Fatal(err)
	}
	// The run began at once: its watch marks the handle running.
	eventually(t, "the resumed handle to run", func() bool {
		entry, _ := second.Manager().Status("s1:main", id)
		return entry.State == asyncmgr.StateRunning
	})
	if second.profileMessageRun(id) != run {
		t.Fatal("the resumed run is not bound to its handle")
	}
	again.run(t, 0).finish(ProfileMessageOutcome{Text: "fine after the restart"})
	eventually(t, "the resumed handle to end", func() bool {
		entry, _ := second.Manager().Status("s1:main", id)
		return entry.State == asyncmgr.StateDone
	})
	if entry, _ := second.Manager().Status("s1:main", id); !strings.Contains(entry.Summary, "fine after the restart") || !strings.HasSuffix(entry.RefTranscript, "reviewer/messages.jsonl") {
		t.Fatalf("the resumed handle's end = %+v", entry)
	}
	// The answered handle stays as it ended; a second resume of it is refused.
	if _, err := second.ResumeProfileMessage(context.Background(), id, "s1:main", "dev/reviewer", profileMessageSettings(), controlPlan{again}); !errors.Is(err, ErrHandleNotResumed) {
		t.Fatalf("a second resume: err = %v", err)
	}

	broken := &controlMessenger{startErr: errors.New("the target is gone")}
	if _, err := second.ResumeProfileMessage(context.Background(), failing, "s1:main", "dev/reviewer", profileMessageSettings(), controlPlan{broken}); err == nil || errors.Is(err, ErrHandleNotResumed) {
		t.Fatalf("a failed start: err = %v", err)
	}
	entry, err := second.Manager().Status("s1:main", failing)
	if err != nil || entry.State != asyncmgr.StateFailed || !strings.Contains(entry.Reason, "the target is gone") {
		t.Fatalf("the failed start's handle = %+v, %v", entry, err)
	}
	if counts := second.Manager().Counts("s1:main"); counts.Unread < 2 {
		t.Fatalf("counts = %+v: the answer and the failure must be unread", counts)
	}
}
