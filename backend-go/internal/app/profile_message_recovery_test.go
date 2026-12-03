package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// CORE-11 Part 2: a server's start sends again, keeps or deletes the profile_message calls the
// last server kept queued, as each caller's queue_recovery says.

// awaitStartRecovery waits for the service's own start-time scan, so a test's direct recovery
// does not race it.
func awaitStartRecovery(t *testing.T, f *layoutFixture) {
	t.Helper()
	if f.service.recovering != nil {
		awaitSignal(t, f.service.recovering, "the start-time recovery scan")
	}
}

// restartCaller is dev/coder's own profile_message and async tools over the service's resolver,
// built from its settings, as its catalog builds them.
type restartCaller struct {
	message, async tools.Tool
	host           *native.AsyncHost
	asyncDir       string
	ctx            context.Context
	owner          string
}

func newRestartCaller(t *testing.T, f *layoutFixture) restartCaller {
	t.Helper()
	caller := boundRunnerOf(t, f, "dev/coder").config
	if caller.NativeProfileMessage == nil || caller.NativeAsync == nil {
		t.Fatal("dev/coder needs the profile_message and async tools")
	}
	asyncDir := native.AsyncDir(caller.StoragePaths.ToolStorage)
	host, err := f.service.resolver.AsyncHost(native.AsyncHostConfig{Dir: asyncDir, Config: caller.NativeAsync.Config})
	if err != nil {
		t.Fatal(err)
	}
	message, err := native.NewProfileMessageTool(*caller.NativeProfileMessage, []string{"review/reviewer", "dev/coder"}, profileMessenger{resolver: f.service.resolver}, host)
	if err != nil {
		t.Fatal(err)
	}
	async, err := native.NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	reference, err := f.service.resolver.CanonicalSessionReference("local:demo")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), callerMessagesPathKey{}, caller.MessagesPath)
	return restartCaller{message: message, async: async, host: host, asyncDir: asyncDir, ctx: ctx, owner: sessionKey(reference, "dev/coder")}
}

func (c restartCaller) send(t *testing.T, text string) string {
	t.Helper()
	res, err := c.message.ExecuteResult(c.ctx, map[string]any{"profile": "review/reviewer", "message": text, "wait_ms": json.Number("0")}, tools.ExecutionContext{CallID: "call", SessionKey: c.owner})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	id := pmHandle.FindString(out)
	if id == "" || !strings.Contains(out, `"state":"queued"`) {
		t.Fatalf("the message must queue under a handle:\n%s", out)
	}
	return id
}

func (c restartCaller) stop(t *testing.T, id string) {
	t.Helper()
	if _, err := c.async.ExecuteResult(context.Background(), map[string]any{"action": "stop", "id": id}, tools.ExecutionContext{CallID: "stop", SessionKey: c.owner}); err != nil {
		t.Fatal(err)
	}
}

func (c restartCaller) status(id string) asyncmgr.Entry {
	entry, _ := c.host.Manager().Status(c.owner, id)
	return entry
}

// queueStore is the durable queue of a profile of the demo session.
func queueStore(t *testing.T, f *layoutFixture, profile string) *profileMessageQueueStore {
	t.Helper()
	return newProfileMessageQueueStore(boundRunnerOf(t, f, profile).config.StoragePaths.ToolStorage)
}

// copyTree copies the files under src to dst.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A message queued under a handle when the server stops is sent again at the next start, under
// the same handle, which ends with the target's answer; a message its caller stopped before is
// not. A graceful close and a crash (the folders as they were before any close) end the same.
func TestQueuedProfileMessageIsSentAgainUnderItsHandleAfterARestart(t *testing.T) {
	for _, crash := range []bool{false, true} {
		name := "graceful close"
		if crash {
			name = "crash"
		}
		t.Run(name, func(t *testing.T) {
			f := newLayoutFixture(t)
			f.overwrite(t, "tools/coding/none.json", `{"native":{"profile_message":{},"async":{}},"mcp":{}}`)
			order := &orderLog{}
			f.script = func(_, body string) string {
				if marker := order.note(body); marker != "" {
					return `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer for ` + marker + `"}]}`
				}
				return ""
			}
			awaitStartRecovery(t, f)
			caller := newRestartCaller(t, f)
			store := queueStore(t, f, "review/reviewer")
			release, err := f.service.resolver.LockSession(context.Background(), "local:demo", "review/reviewer", "")
			if err != nil {
				t.Fatal(err)
			}
			kept := caller.send(t, "alpha-1 please")
			stopped := caller.send(t, "alpha-2 please")
			caller.stop(t, stopped)
			pollFor(t, "the stopped message to leave the durable queue", func() bool { return len(recordFiles(t, store.dir)) == 1 })
			snapshot := t.TempDir()
			if crash {
				copyTree(t, caller.asyncDir, filepath.Join(snapshot, "async"))
				copyTree(t, store.dir, filepath.Join(snapshot, "queue"))
			}
			f.service.Close()
			release()
			if files := recordFiles(t, store.dir); len(files) != 1 {
				t.Fatalf("the close must keep the queued message: %v", files)
			}
			if entry := caller.status(kept); entry.Reason != asyncmgr.ReasonShutdown {
				t.Fatalf("the close ended the handle as %+v", entry)
			}
			if crash {
				for _, dir := range []string{caller.asyncDir, store.dir} {
					if err := os.RemoveAll(dir); err != nil {
						t.Fatal(err)
					}
				}
				copyTree(t, filepath.Join(snapshot, "async"), caller.asyncDir)
				copyTree(t, filepath.Join(snapshot, "queue"), store.dir)
			}

			f.startService(t, nil)
			again := newRestartCaller(t, f)
			pollFor(t, "the kept message's handle to end with an answer or a failure", func() bool {
				state := again.status(kept).State
				return state == asyncmgr.StateDone || state == asyncmgr.StateFailed
			})
			if entry := again.status(kept); entry.State != asyncmgr.StateDone || !strings.Contains(entry.Summary, "answer for alpha-1") {
				t.Fatalf("the kept message's handle = %+v", entry)
			}
			if entry := again.status(stopped); entry.State != asyncmgr.StateStopped {
				t.Fatalf("the stopped message's handle = %+v", entry)
			}
			if served := order.served(); strings.Join(served, ",") != "alpha-1" {
				t.Fatalf("the target served %v; the stopped message must never run", served)
			}
			pollFor(t, "the durable queue to empty", func() bool { return len(recordFiles(t, store.dir)) == 0 })
		})
	}
}

// A start whose async folder has no free handle slot for a queued message's handle keeps the
// message, as it keeps one whose handle another server owns: the reopen's capacity refusal is
// not a lost handle, and the next start can retry it. The first message takes the one slot (its
// run is held in flight), so the second is refused, kept in the queue and left as the close did.
func TestQueuedProfileMessageIsKeptWhenItsHandleCannotBeReopenedForCapacity(t *testing.T) {
	f := newLayoutFixture(t)
	f.overwrite(t, "tools/coding/none.json", `{"native":{"profile_message":{},"async":{}},"mcp":{}}`)
	awaitStartRecovery(t, f)
	caller := newRestartCaller(t, f)
	store := queueStore(t, f, "review/reviewer")
	release, err := f.service.resolver.LockSession(context.Background(), "local:demo", "review/reviewer", "")
	if err != nil {
		t.Fatal(err)
	}
	handles := []string{caller.send(t, "alpha-1 please"), caller.send(t, "alpha-2 please")}
	f.service.Close()
	release()
	if files := recordFiles(t, store.dir); len(files) != 2 {
		t.Fatalf("the close must keep both queued messages: %v", files)
	}

	// One live handle at most from now on; the first run in flight holds it.
	f.overwrite(t, "tools/coding/none.json", `{"native":{"profile_message":{},"async":{"max_handles":1}},"mcp":{}}`)
	f.mu.Lock()
	f.hold, f.reached = true, make(chan struct{}, 8)
	reached := f.reached
	f.mu.Unlock()
	f.startService(t, nil)
	awaitStartRecovery(t, f)
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the reopened message never reached the target")
	}

	again := newRestartCaller(t, f)
	// The close stopped both handles (ReasonShutdown): the refused one is as the close left it.
	var refused []string
	for _, id := range handles {
		if entry := again.status(id); entry.State == asyncmgr.StateStopped && entry.Reason == asyncmgr.ReasonShutdown {
			refused = append(refused, id)
		}
	}
	if len(refused) != 1 {
		t.Fatalf("handles %v: want exactly one refused and still as the close left it, got %v", handles, refused)
	}
	// The sent message's run is in flight, so its record is gone; only the refused one is left.
	records, _, err := store.List()
	if err != nil || len(records) != 1 || records[0].HandleID != refused[0] {
		t.Fatalf("records = %+v, %v; want the refused message's record kept", records, err)
	}
	// A later scan, the next start's, refuses it again for the same reason and still keeps it.
	report, err := f.service.resolver.RecoverQueuedProfileMessages(context.Background())
	if err != nil || report.QueuedKept != 1 || report.QueuedDropped != 0 || report.QueuedRedispatched != 0 {
		t.Fatalf("report = %+v, %v; want the message kept and nothing dropped", report, err)
	}
	if n := len(recordFiles(t, store.dir)); n != 1 {
		t.Fatalf("%d records after the second scan, want 1", n)
	}
}

// saveQueued writes a record into the target's durable queue, as a server that stopped left it.
func saveQueued(t *testing.T, f *layoutFixture, caller, target, message string, depth int, mutate func(*persistedQueuedProfileMessage)) (*profileMessageQueueStore, persistedQueuedProfileMessage) {
	t.Helper()
	reference, err := f.service.resolver.CanonicalSessionReference("local:demo")
	if err != nil {
		t.Fatal(err)
	}
	id, err := newQueuedProfileMessageID()
	if err != nil {
		t.Fatal(err)
	}
	targetConfig := boundRunnerOf(t, f, target).config
	record := persistedQueuedProfileMessage{
		Version: persistedQueuedProfileMessageVersion, ID: id, TargetKey: reference + "\x00" + target,
		TargetStorage: targetConfig.StoragePaths.ToolStorage, Reference: reference, Target: target,
		Caller: caller, CallerRef: reference, Chain: []string{chainNode(reference, caller), chainNode(reference, target)},
		Message: message, QueuedAt: time.Now(), Depth: depth, MaxQueued: 4,
		TargetMessages: targetConfig.MessagesPath, CallerMessages: boundRunnerOf(t, f, caller).config.MessagesPath,
	}
	if mutate != nil {
		mutate(&record)
	}
	store := newProfileMessageQueueStore(record.TargetStorage)
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	return store, record
}

// A run sent again keeps the depth it had before the restart (ExecutionContext.ChainDepth), so
// max_depth holds: at the default max_depth 2, helper's run at depth 2 cannot message fourth,
// while at depth 1 it can.
func TestQueuedProfileMessageKeepsItsDepthAcrossARestart(t *testing.T) {
	for _, c := range []struct {
		depth   int
		refused bool
	}{{2, true}, {1, false}} {
		t.Run(map[bool]string{true: "at max_depth", false: "below max_depth"}[c.refused], func(t *testing.T) {
			f := profileDepthFixture(t, `{"native":{"profile_message":{"max_chain":8}},"mcp":{}}`, "")
			f.captureBodies = true
			f.script = profileHopScript(map[string]profileHop{"HOP-2": {"review/fourth", "HOP-3"}})
			awaitStartRecovery(t, f)
			store, _ := saveQueued(t, f, "review/reviewer", "review/helper", "HOP-2", c.depth, nil)
			report, err := f.service.resolver.RecoverQueuedProfileMessages(context.Background())
			if err != nil || report.QueuedRedispatched != 1 {
				t.Fatalf("report = %+v, %v", report, err)
			}
			helper := boundRunnerOf(t, f, "review/helper").config.MessagesPath
			fourth := boundRunnerOf(t, f, "review/fourth").config.MessagesPath
			if c.refused {
				pollFor(t, "helper's refused message", func() bool {
					data, _ := os.ReadFile(helper)
					return strings.Contains(string(data), "profile_depth_exceeded")
				})
				awaitEmptyRunTree(t, f.service.resolver)
				if n := countBodies(f, "HOP-3"); n != 1 {
					t.Fatalf("%d requests carry HOP-3, want only helper's follow-up (fourth must get none)", n)
				}
			} else {
				pollFor(t, "fourth's run", func() bool {
					data, _ := os.ReadFile(fourth)
					return strings.Contains(string(data), "HOP-3")
				})
			}
			pollFor(t, "the durable queue to empty", func() bool { return len(recordFiles(t, store.dir)) == 0 })
		})
	}
}

// queue_recovery: the caller's current setting wins over the one the record kept; the record's
// applies when the caller's settings have no profile_message section; expired, timed-out and
// unrebuildable records are dropped unsent.
func TestQueuedProfileMessageRecoveryFollowsQueueRecovery(t *testing.T) {
	past := time.Now().Add(-2 * time.Second)
	for _, c := range []struct {
		name    string
		toolset string
		mutate  func(*persistedQueuedProfileMessage)
		want    string // "sent", "kept" or "dropped"
	}{
		{name: "live off over a redispatch snapshot", toolset: `{"native":{"profile_message":{"queue_recovery":"off"}},"mcp":{}}`,
			mutate: func(r *persistedQueuedProfileMessage) {
				r.QueueRecovery = sessionfs.ProfileMessageQueueRecoveryRedispatch
			}, want: "dropped"},
		{name: "live mark_recoverable", toolset: `{"native":{"profile_message":{"queue_recovery":"mark_recoverable"}},"mcp":{}}`, want: "kept"},
		{name: "live redispatch over an off snapshot", toolset: `{"native":{"profile_message":{}},"mcp":{}}`,
			mutate: func(r *persistedQueuedProfileMessage) { r.QueueRecovery = sessionfs.ProfileMessageQueueRecoveryOff }, want: "sent"},
		{name: "snapshot off without a live section",
			mutate: func(r *persistedQueuedProfileMessage) { r.QueueRecovery = sessionfs.ProfileMessageQueueRecoveryOff }, want: "dropped"},
		{name: "snapshot mark_recoverable without a live section",
			mutate: func(r *persistedQueuedProfileMessage) {
				r.QueueRecovery = sessionfs.ProfileMessageQueueRecoveryMarkRecoverable
			}, want: "kept"},
		{name: "no snapshot is redispatch; a handle no settings open is left", mutate: func(r *persistedQueuedProfileMessage) {
			r.HandleID, r.AsyncDir, r.Owner = "pm_0000beef", filepath.Join(filepath.Dir(r.TargetStorage), "gone", ".async"), "x"
		}, want: "sent"},
		{name: "recoverable only is sent again under redispatch", mutate: func(r *persistedQueuedProfileMessage) { r.RecoverableOnly = true }, want: "sent"},
		{name: "deadline passed", mutate: func(r *persistedQueuedProfileMessage) { r.Deadline = past }, want: "dropped"},
		{name: "timeout passed", mutate: func(r *persistedQueuedProfileMessage) { r.QueuedAt, r.Timeout = past, time.Second }, want: "dropped"},
		{name: "queue wait passed", mutate: func(r *persistedQueuedProfileMessage) { r.QueuedAt, r.QueueWait = past, time.Second }, want: "dropped"},
		{name: "confinement lost", mutate: func(r *persistedQueuedProfileMessage) { r.Confined = true }, want: "dropped"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newLayoutFixture(t)
			if c.toolset != "" {
				f.overwrite(t, "tools/coding/none.json", c.toolset)
			}
			f.captureBodies = true
			awaitStartRecovery(t, f)
			store, record := saveQueued(t, f, "dev/coder", "review/reviewer", "RECOVER-ME", 1, c.mutate)
			report, err := f.service.resolver.RecoverQueuedProfileMessages(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			switch c.want {
			case "sent":
				if report.QueuedRedispatched != 1 {
					t.Fatalf("report = %+v, want it sent", report)
				}
				pollFor(t, "the target's request", func() bool { return countBodies(f, "RECOVER-ME") > 0 })
				pollFor(t, "the durable queue to empty", func() bool { return len(recordFiles(t, store.dir)) == 0 })
			case "kept":
				records, _, err := store.List()
				if err != nil || report.QueuedKept != 1 || len(records) != 1 || records[0].ID != record.ID || !records[0].RecoverableOnly {
					t.Fatalf("report = %+v, records = %+v, %v; want it kept, marked", report, records, err)
				}
			case "dropped":
				if files := recordFiles(t, store.dir); report.QueuedDropped != 1 || len(files) != 0 {
					t.Fatalf("report = %+v, files = %v; want it dropped", report, files)
				}
			}
			if c.want != "sent" {
				// Nothing more of the scan can send it now.
				if n := countBodies(f, "RECOVER-ME"); n != 0 {
					t.Fatalf("%d requests carry the message; it must not be sent", n)
				}
			}
		})
	}
}

// What is left of a kept message's limits is counted from when it was queued, never longer than
// the limits themselves; a passed deadline or limit drops it.
func TestQueuedRemainingCountsFromQueuedAt(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, c := range []struct {
		name          string
		record        persistedQueuedProfileMessage
		timeout, wait time.Duration
		ok            bool
	}{
		{"no limits", persistedQueuedProfileMessage{QueuedAt: ago(time.Hour)}, 0, 0, true},
		{"timeout left", persistedQueuedProfileMessage{QueuedAt: ago(20 * time.Second), Timeout: time.Minute, Deadline: now.Add(40 * time.Second)}, 40 * time.Second, 0, true},
		{"wait left", persistedQueuedProfileMessage{QueuedAt: ago(10 * time.Second), Timeout: time.Minute, QueueWait: 30 * time.Second, Deadline: now.Add(20 * time.Second)}, 50 * time.Second, 20 * time.Second, true},
		{"clock went back", persistedQueuedProfileMessage{QueuedAt: now.Add(time.Hour), Timeout: time.Minute, QueueWait: 30 * time.Second}, time.Minute, 30 * time.Second, true},
		{"deadline only", persistedQueuedProfileMessage{QueuedAt: ago(time.Second), Deadline: now.Add(5 * time.Second)}, 0, 5 * time.Second, true},
		{"deadline passed", persistedQueuedProfileMessage{QueuedAt: ago(time.Second), Timeout: time.Hour, Deadline: now}, 0, 0, false},
		{"timeout passed", persistedQueuedProfileMessage{QueuedAt: ago(time.Minute), Timeout: time.Minute}, 0, 0, false},
		{"wait passed", persistedQueuedProfileMessage{QueuedAt: ago(time.Minute), QueueWait: 30 * time.Second}, 0, 0, false},
	} {
		timeout, wait, ok := queuedRemaining(c.record, now)
		if timeout != c.timeout || wait != c.wait || ok != c.ok {
			t.Errorf("%s: = %v, %v, %v; want %v, %v, %v", c.name, timeout, wait, ok, c.timeout, c.wait, c.ok)
		}
	}
}

// The mode a start applies: the caller's live profile_message section first, else the record's,
// else redispatch.
func TestQueuedRecoveryModeIsTheLiveCallersFirst(t *testing.T) {
	off := persistedQueuedProfileMessage{QueueRecovery: sessionfs.ProfileMessageQueueRecoveryOff}
	live := &sessionfs.SessionConfig{NativeProfileMessage: &sessionfs.NativeProfileMessageSettings{QueueRecovery: sessionfs.ProfileMessageQueueRecoveryMarkRecoverable}}
	for _, c := range []struct {
		name   string
		record persistedQueuedProfileMessage
		caller *sessionfs.SessionConfig
		want   string
	}{
		{"live", off, live, sessionfs.ProfileMessageQueueRecoveryMarkRecoverable},
		{"no section", off, &sessionfs.SessionConfig{}, sessionfs.ProfileMessageQueueRecoveryOff},
		{"unreadable caller", off, nil, sessionfs.ProfileMessageQueueRecoveryOff},
		{"nothing", persistedQueuedProfileMessage{}, nil, sessionfs.ProfileMessageQueueRecoveryRedispatch},
	} {
		if got := queuedRecoveryMode(c.record, c.caller); got != c.want {
			t.Errorf("%s: mode = %q, want %q", c.name, got, c.want)
		}
	}
}

// The server's close stops a message queued without a handle (a call that waited for it) and
// keeps its record, so no queue watch outlives the close.
func TestServiceCloseStopsAndKeepsAQueuedMessageWithoutAHandle(t *testing.T) {
	p := newPMFixture(t, nil)
	release := p.holdTranscript(t)
	defer release()
	_, run, store := startQueued(t, p)
	p.f.service.Close()
	awaitSignal(t, run.Done(), "the queued message to end at the close")
	if files := recordFiles(t, store.dir); len(files) != 1 {
		t.Fatalf("the close must keep the queued message: %v", files)
	}
	if !p.f.service.resolver.profileQueues.isShuttingDown() {
		t.Fatal("the close did not begin the queue's shutdown")
	}
}

// A record this server writes while its start-time scan runs belongs to a live message: the scan
// leaves it alone.
func TestQueuedRecoveryLeavesTheRecordsOfLiveMessages(t *testing.T) {
	p := newPMFixture(t, nil)
	awaitStartRecovery(t, p.f)
	release := p.holdTranscript(t)
	defer release()
	resolver := p.f.service.resolver
	resolver.profileQueues.trackWritten(true)
	_, run, store := startQueued(t, p)
	report, err := resolver.RecoverQueuedProfileMessages(context.Background())
	if err != nil || report.QueuedRedispatched+report.QueuedKept+report.QueuedDropped != 0 {
		t.Fatalf("report = %+v, %v; the live message's record must be left alone", report, err)
	}
	if files := recordFiles(t, store.dir); len(files) != 1 {
		t.Fatalf("records = %v", files)
	}
	run.Stop("caller_cancelled")
	awaitSignal(t, run.Done(), "the message to end")
}

// A headless service (jad run) starts no scan: the queued messages are the long-running server's.
func TestHeadlessServiceLeavesTheQueuedMessages(t *testing.T) {
	f := newLayoutFixture(t)
	awaitStartRecovery(t, f)
	store, _ := saveQueued(t, f, "dev/coder", "review/reviewer", "HEADLESS-ME", 1, nil)
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: f.cwd, GlobalDir: f.global, Environment: map[string]string{"FIXTURE_KEY": "k"}})
	if err != nil {
		t.Fatal(err)
	}
	service, _, err := NewHeadless(config)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if service.recovering != nil {
		t.Fatal("a headless service started the start-time scan")
	}
	if files := recordFiles(t, store.dir); len(files) != 1 {
		t.Fatalf("records = %v", files)
	}
}

// A reopen refused for a reason that changed nothing keeps the queued record for the next start
// (a foreign handle, a closed manager, the caps, a stop still in flight); any other refusal drops
// it. The errors arrive wrapped as ResumeProfileMessage wraps them (AT-002 AF-8-1).
func TestAReopenRefusalThatChangedNothingKeepsTheQueuedRecord(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("%w: %w", native.ErrHandleNotResumed, err) }
	for _, tc := range []struct {
		name string
		err  error
		keep bool
	}{
		{"foreign handle", wrap(asyncmgr.ErrForeignHandle), true},
		{"closed manager", wrap(asyncmgr.ErrClosed), true},
		{"capacity", wrap(&asyncmgr.CapacityError{Scope: "owner", Limit: 1, Live: 1}), true},
		{"stop in flight", wrap(asyncmgr.ErrStopInFlight), true},
		{"not reopenable", wrap(asyncmgr.ErrNotReopenable), false},
		{"unknown handle", wrap(asyncmgr.ErrUnknownHandle), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why, keep := reopenRefusalKeeps(tc.err)
			if keep != tc.keep || (keep && why == "") {
				t.Fatalf("reopenRefusalKeeps(%v) = %q, %v, want keep=%v with a reason", tc.err, why, keep, tc.keep)
			}
		})
	}
}
