package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

func testQueuedRecord(id string, queuedAt time.Time, seq uint64) persistedQueuedProfileMessage {
	return persistedQueuedProfileMessage{
		ID: id, Seq: seq, TargetKey: "local:demo\x00review/reviewer", Reference: "local:demo", Target: "review/reviewer",
		Caller: "dev/coder", CallerRef: "local:demo", Chain: []string{"a", "b"}, Message: "hello", QueuedAt: queuedAt, Depth: 1,
	}
}

func recordFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	return names
}

// The durable queue keeps one whole record per message, lists them in queue order, deletes and
// marks them, and keeps out what it cannot read or name.
func TestProfileMessageQueueStoreSavesListsDeletesAndMarks(t *testing.T) {
	storage := t.TempDir()
	store := newProfileMessageQueueStore(storage)
	if newProfileMessageQueueStore("") != nil {
		t.Fatal("a target without tool storage must have no durable queue")
	}
	if records, corrupt, err := store.List(); err != nil || records != nil || corrupt != nil {
		t.Fatalf("a missing folder lists %v %v %v, want nothing", records, corrupt, err)
	}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	// Saved out of order: queue order is QueuedAt, then Seq, then ID.
	for _, record := range []persistedQueuedProfileMessage{
		testQueuedRecord("pmq_000000000000000c", base.Add(time.Second), 1),
		testQueuedRecord("pmq_000000000000000b", base, 2),
		testQueuedRecord("pmq_000000000000000d", base, 1),
		testQueuedRecord("pmq_000000000000000a", base, 1),
	} {
		if err := store.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	records, corrupt, err := store.List()
	if err != nil || len(corrupt) != 0 {
		t.Fatalf("List: %v, corrupt %v", err, corrupt)
	}
	var order []string
	for _, record := range records {
		order = append(order, record.ID)
		if record.Version != persistedQueuedProfileMessageVersion {
			t.Fatalf("record %s has version %d", record.ID, record.Version)
		}
	}
	if want := "pmq_000000000000000a pmq_000000000000000d pmq_000000000000000b pmq_000000000000000c"; strings.Join(order, " ") != want {
		t.Fatalf("order = %v, want %s", order, want)
	}

	if err := store.MarkRecoverable("pmq_000000000000000b"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRecoverable("pmq_00000000000000ff"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marking a missing record = %v, want not exist", err)
	}
	if err := store.Delete("pmq_000000000000000a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("pmq_000000000000000a"); err != nil {
		t.Fatalf("deleting a deleted record = %v, want nil", err)
	}
	records, _, _ = store.List()
	if len(records) != 3 || records[1].ID != "pmq_000000000000000b" || !records[1].RecoverableOnly || records[0].RecoverableOnly {
		t.Fatalf("after delete and mark: %+v", records)
	}

	// An id that is not one names no file: no write or removal outside the folder.
	for _, id := range []string{"", "../escape", "pmq_../../x", "pmq_ABCDEF0123456789", "other"} {
		if err := store.Save(testQueuedRecord(id, base, 1)); err == nil {
			t.Errorf("Save accepted id %q", id)
		}
		if err := store.Delete(id); err == nil {
			t.Errorf("Delete accepted id %q", id)
		}
	}
}

// What the folder cannot read is reported, left in place and never listed; a temporary file a
// crash left mid-write is removed.
func TestProfileMessageQueueStoreSkipsCorruptRecordsAndClearsTemporaryFiles(t *testing.T) {
	storage := t.TempDir()
	store := newProfileMessageQueueStore(storage)
	good := testQueuedRecord("pmq_0000000000000001", time.Now(), 1)
	if err := store.Save(good); err != nil {
		t.Fatal(err)
	}
	other := testQueuedRecord("pmq_0000000000000003", time.Now(), 1)
	other.Version = persistedQueuedProfileMessageVersion + 1
	otherJSON, _ := json.Marshal(other)
	noTarget := testQueuedRecord("pmq_0000000000000004", time.Now(), 1)
	noTarget.Version, noTarget.TargetKey = persistedQueuedProfileMessageVersion, ""
	noTargetJSON, _ := json.Marshal(noTarget)
	files := map[string]string{
		"pmq_0000000000000002.json": "{not json",
		"pmq_0000000000000003.json": string(otherJSON),
		"pmq_0000000000000004.json": string(noTargetJSON),
		// The id inside is not the file's name.
		"pmq_0000000000000005.json": strings.Replace(mustReadFile(t, filepath.Join(store.dir, good.ID+".json")), good.ID, "pmq_0000000000000006", 1),
		"pmq-123.tmp":               "{half",
		"notes.txt":                 "ignored",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(store.dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	records, corrupt, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].ID != good.ID {
		t.Fatalf("records = %+v, want only %s", records, good.ID)
	}
	if want := "pmq_0000000000000002.json pmq_0000000000000003.json pmq_0000000000000004.json pmq_0000000000000005.json"; strings.Join(corrupt, " ") != want {
		t.Fatalf("corrupt = %v, want %s", corrupt, want)
	}
	if _, err := os.Stat(filepath.Join(store.dir, "pmq-123.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the crash's temporary file is still there: %v", err)
	}
	for _, name := range corrupt {
		if _, err := os.Stat(filepath.Join(store.dir, name)); err != nil {
			t.Fatalf("corrupt record %s was removed: %v", name, err)
		}
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Writers of one folder, in this process or others, take its flock in turn: every record of
// concurrent saves and deletes is whole, and a save waits while the lock is held.
func TestProfileMessageQueueStoreConcurrentWritersKeepWholeRecords(t *testing.T) {
	storage := t.TempDir()
	store := newProfileMessageQueueStore(storage)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("pmq_%016x", i)
			record := testQueuedRecord(id, time.Now(), uint64(i))
			record.Message = strings.Repeat("x", 64*1024)
			if err := store.Save(record); err != nil {
				t.Error(err)
			}
			if i%2 == 0 {
				if err := store.Delete(id); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	records, corrupt, err := store.List()
	if err != nil || len(corrupt) != 0 || len(records) != 16 {
		t.Fatalf("records %d, corrupt %v, err %v; want 16 whole records", len(records), corrupt, err)
	}
	for _, record := range records {
		if len(record.Message) != 64*1024 {
			t.Fatalf("record %s is not whole", record.ID)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(store.dir, "*.tmp")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
}

// A confinement snapshot survives the record exactly: every field of the caller's sandbox, its
// place and the sandbox choice comes back equal, so the rebuilt run is narrowed as the first.
func TestProfileMessageQueuedConfinementRoundTripsExactly(t *testing.T) {
	sandbox := &sessionfs.SandboxSettings{
		Template: "tight", Tools: []string{"exec"}, Backend: "bwrap", Executable: "/usr/bin/bwrap", Network: false,
		NetworkAllow: []string{"example.com"}, ProxyPort: 8123, ReadPaths: []string{"/"}, WritablePaths: []string{"/w"},
		PlanWritablePaths: []string{"/w/plan"}, HidePaths: []string{"/secret"}, Command: []string{"x", "y"}, CheckTimeoutMs: 1500,
		ReadOnlyPaths: []string{"/cfg"}, SealedPaths: []string{"/g"}, SealedInner: []string{"/g/exec"},
		ProfileHidden: []string{"/w/.jad/profile-own"}, ProfileShown: []string{"/w/.jad/profile-own/me"}, ProfileData: "/w/.jad/data/profiles/me",
		Isolation:   sessionfs.SandboxIsolation{Mode: "worktree", Base: "working", Materialize: "overlay", SharePaths: []string{"node_modules"}},
		WorktreeDir: "/trees",
	}
	choice := &sessionfs.SandboxChoice{Name: "narrow", Description: "only reads", Sandbox: &sessionfs.SandboxSettings{Backend: "bwrap", ReadPaths: []string{"/w"}}, Isolation: sessionfs.SandboxIsolation{Mode: "none"}}
	place := sessionfs.SandboxPlace{Workspace: "/w", CWD: "/w/sub", SessionDir: "/s", ProfileData: "/d", WorkspaceDir: "/W", ProfileState: "/state"}
	confinement := &persistedSandboxConfinement{CallerSandbox: sandbox, CallerPlace: place, Choice: choice, OtherWorkspace: true}
	// Every field set: a field added to these types without a value here fails the test, so it
	// is looked at for the record too.
	for _, value := range []any{*sandbox, place, *choice} {
		v := reflect.ValueOf(value)
		for i := range v.NumField() {
			if v.Field(i).IsZero() && v.Type().Field(i).Name != "Network" {
				t.Fatalf("%s.%s is not set in the test", v.Type().Name(), v.Type().Field(i).Name)
			}
		}
	}
	store := newProfileMessageQueueStore(t.TempDir())
	record := testQueuedRecord("pmq_00000000000000aa", time.Now(), 1)
	record.Confined, record.Confinement = true, confinement
	record.ContextTrigger = sessionfs.ProfileMessageContextTrigger{Action: sessionfs.ProfileMessageContextReset, After: 77}
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	records, _, err := store.List()
	if err != nil || len(records) != 1 {
		t.Fatalf("List: %v %v", records, err)
	}
	if !reflect.DeepEqual(records[0].Confinement, confinement) {
		t.Fatalf("confinement changed on disk:\n got %+v\nwant %+v", records[0].Confinement, confinement)
	}
	if records[0].ContextTrigger != record.ContextTrigger {
		t.Fatalf("context trigger = %+v, want %+v", records[0].ContextTrigger, record.ContextTrigger)
	}
}

// A record rebuilds the plan it was written from: the queue key, depth and caps it held, its
// closures built again; a confined message whose confinement is missing or does not confine is
// refused, and one that names a confinement it was not confined by too.
func TestProfileMessagePlanFromRecordRebuildsAndFailsClosed(t *testing.T) {
	resolver := &Resolver{}
	messenger := profileMessenger{resolver: resolver}
	record := testQueuedRecord("pmq_00000000000000bb", time.Now(), 1)
	record.Version = persistedQueuedProfileMessageVersion
	record.Depth, record.MaxPerRoot, record.MaxPerSession, record.Hops = 2, 3, 4, 1
	record.Lineage = []string{"outer"}
	record.TargetStorage = t.TempDir()
	record.ContextTrigger = sessionfs.ProfileMessageContextTrigger{Action: sessionfs.ProfileMessageContextCompact}
	sandbox := &sessionfs.SandboxSettings{Backend: "bwrap", ReadPaths: []string{"/"}, WritablePaths: []string{"/w"}}
	record.Confined = true
	record.Confinement = &persistedSandboxConfinement{CallerSandbox: sandbox, CallerPlace: sessionfs.SandboxPlace{Workspace: "/w"}}

	plan, err := messenger.planFromRecord(nil, record)
	if err != nil {
		t.Fatal(err)
	}
	if plan.key != record.TargetKey || plan.depth != 2 || plan.maxPerRoot != 3 || plan.maxPerSession != 4 || plan.hops != 1 || plan.parentNode != "" ||
		plan.recordID != record.ID || plan.targetStorage != record.TargetStorage || plan.beforeRun == nil || plan.confine == nil || plan.blocking {
		t.Fatalf("plan = %+v", plan)
	}
	if request := plan.request(&profileMessageRun{plan: plan}, false); request.Depth != 2 {
		t.Fatalf("request depth = %d, want the record's 2", request.Depth)
	}
	// The rebuilt confine narrows exactly as the hook Prepare built over the same values.
	target := sessionfs.SessionConfig{Sandbox: &sessionfs.SandboxSettings{Backend: "bwrap", ReadPaths: []string{"/"}, WritablePaths: []string{"/w", "/other"}}}
	want, wantErr := targetConfiner(sandbox, sessionfs.SandboxPlace{Workspace: "/w"}, nil, false)(boundRunner{config: target})
	got, gotErr := plan.confine(boundRunner{config: target})
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("confine error = %v, want %v", gotErr, wantErr)
	}
	if wantErr == nil && !reflect.DeepEqual(got.(boundRunner).config, want.(boundRunner).config) {
		t.Fatalf("confine config differs:\n got %+v\nwant %+v", got.(boundRunner).config, want.(boundRunner).config)
	}

	// The rebuilt message is a new root of the run tree, under the record's caps and depth.
	run := newProfileMessageRun(plan)
	if !run.recordSaved || run.recordID != record.ID {
		t.Fatalf("the rebuilt run does not own its record: %q %v", run.recordID, run.recordSaved)
	}
	if err := run.reserveNode(); err != nil {
		t.Fatal(err)
	}
	defer run.releaseNode()
	nodes := resolver.runTree.Nodes()
	if len(nodes) != 1 || nodes[0].Parent != "" || nodes[0].Root != nodes[0].ID || nodes[0].RootCap != 3 || nodes[0].Depth != 2 || !reflect.DeepEqual(nodes[0].Lineage, []string{"outer"}) {
		t.Fatalf("nodes = %+v", nodes)
	}

	for name, mutate := range map[string]func(*persistedQueuedProfileMessage){
		"confined without confinement": func(r *persistedQueuedProfileMessage) { r.Confinement = nil },
		"confined by an empty confinement": func(r *persistedQueuedProfileMessage) {
			r.Confinement = &persistedSandboxConfinement{CallerPlace: sessionfs.SandboxPlace{Workspace: "/w"}}
		},
		"confinement on an unconfined record": func(r *persistedQueuedProfileMessage) { r.Confined = false },
	} {
		broken := record
		mutate(&broken)
		if _, err := messenger.planFromRecord(nil, broken); !errors.Is(err, errQueuedConfinementLost) {
			t.Errorf("%s: err = %v, want errQueuedConfinementLost", name, err)
		}
	}
	for name, mutate := range map[string]func(*persistedQueuedProfileMessage){
		"other version": func(r *persistedQueuedProfileMessage) { r.Version++ },
		"key mismatch":  func(r *persistedQueuedProfileMessage) { r.TargetKey = "local:demo\x00dev/coder" },
		"no target key": func(r *persistedQueuedProfileMessage) { r.TargetKey = "" },
		"no depth":      func(r *persistedQueuedProfileMessage) { r.Depth = 0 },
	} {
		broken := record
		mutate(&broken)
		if _, err := messenger.planFromRecord(nil, broken); err == nil {
			t.Errorf("%s: rebuilt", name)
		}
	}
	// A record never confined rebuilds without a confine hook.
	plain := record
	plain.Confined, plain.Confinement = false, nil
	if rebuilt, err := messenger.planFromRecord(nil, plain); err != nil || rebuilt.confine != nil {
		t.Fatalf("plain record: %v, confine set %v", err, rebuilt != nil && rebuilt.confine != nil)
	}
}

// startQueued queues a message behind the held target and returns its plan, run and the
// target's queue folder.
func startQueued(t *testing.T, p *pmFixture) (*profileMessagePlan, *profileMessageRun, *profileMessageQueueStore) {
	t.Helper()
	plan, run, err := p.startPlan(t, native.ProfileMessageRequest{Message: "alpha-1", MaxQueued: 4, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if !run.Queued() {
		t.Fatal("the message must queue behind the held transcript")
	}
	pl := plan.(*profileMessagePlan)
	store := newProfileMessageQueueStore(pl.targetStorage)
	if store == nil {
		t.Fatal("the target has no tool storage for its durable queue")
	}
	return pl, run.(*profileMessageRun), store
}

// A queued message is on disk in its target's queue while it waits, with what a restart needs,
// and leaves it when its run starts.
func TestProfileMessageQueuedRecordIsKeptWhileQueuedAndDeletedWhenItStarts(t *testing.T) {
	p := newPMFixture(t, nil)
	release := p.holdTranscript(t)
	plan, run, store := startQueued(t, p)
	records, _, err := store.List()
	if err != nil || len(records) != 1 {
		release()
		t.Fatalf("records = %+v, %v; want the queued message", records, err)
	}
	got := records[0]
	if got.TargetKey != plan.key || got.Message != "alpha-1" || got.Depth != plan.depth || got.Depth < 1 || got.TargetStorage != plan.targetStorage ||
		got.Caller != "dev/coder" || len(got.Chain) != 2 || got.LineageKey != run.lineageKey || got.Deadline.IsZero() || got.Confined {
		release()
		t.Fatalf("record = %+v", got)
	}
	release()
	awaitSignal(t, run.Started(), "the queued message to start")
	if files := recordFiles(t, store.dir); len(files) != 0 {
		t.Fatalf("the started message is still queued on disk: %v", files)
	}
	awaitSignal(t, run.Done(), "the message to end")
	if files := recordFiles(t, store.dir); len(files) != 0 {
		t.Fatalf("records after the end: %v", files)
	}
}

// A queued message its caller stops, or whose queue wait passes, loses its record; one the
// server's close stops keeps it for the next start.
func TestProfileMessageQueuedRecordShutdownKeepsItCancelDeletesIt(t *testing.T) {
	t.Run("caller cancel", func(t *testing.T) {
		p := newPMFixture(t, nil)
		release := p.holdTranscript(t)
		defer release()
		_, run, store := startQueued(t, p)
		run.Stop("caller_cancelled")
		awaitSignal(t, run.Done(), "the stopped message to end")
		if files := recordFiles(t, store.dir); len(files) != 0 {
			t.Fatalf("a cancelled message is kept: %v", files)
		}
	})
	t.Run("queue wait", func(t *testing.T) {
		p := newPMFixture(t, func(s *sessionfs.NativeProfileMessageSettings) { s.BusyWaitMs = 50 })
		release := p.holdTranscript(t)
		defer release()
		plan, run, err := p.startPlan(t, native.ProfileMessageRequest{Message: "alpha-1", MaxQueued: 4, QueueWait: 50 * time.Millisecond})
		if err != nil || !run.Queued() {
			t.Fatalf("queue: %v", err)
		}
		awaitSignal(t, run.Done(), "the expired message to end")
		if files := recordFiles(t, newProfileMessageQueueStore(plan.(*profileMessagePlan).targetStorage).dir); len(files) != 0 {
			t.Fatalf("an expired message is kept: %v", files)
		}
	})
	t.Run("server shutdown reason", func(t *testing.T) {
		p := newPMFixture(t, nil)
		release := p.holdTranscript(t)
		defer release()
		_, run, store := startQueued(t, p)
		run.Stop(asyncmgr.ReasonShutdown)
		awaitSignal(t, run.Done(), "the stopped message to end")
		if files := recordFiles(t, store.dir); len(files) != 1 {
			t.Fatalf("a message the server's close stopped lost its record: %v", files)
		}
	})
	t.Run("shutting down", func(t *testing.T) {
		p := newPMFixture(t, nil)
		release := p.holdTranscript(t)
		defer release()
		_, run, store := startQueued(t, p)
		p.f.service.resolver.profileQueues.BeginShutdown()
		run.Stop("caller_cancelled")
		awaitSignal(t, run.Done(), "the stopped message to end")
		if files := recordFiles(t, store.dir); len(files) != 1 {
			t.Fatalf("a message stopped while the server closes lost its record: %v", files)
		}
	})
}

// A message that ends before its record was written leaves none: the record is never written
// after the message left its queue.
func TestProfileMessageQueuedRecordIsNotWrittenAfterTheMessageLeft(t *testing.T) {
	storage := t.TempDir()
	plan := &profileMessagePlan{resolver: &Resolver{}, key: "local:demo\x00review/reviewer", reference: "local:demo", target: "review/reviewer", targetStorage: storage}
	run := newProfileMessageRun(plan)
	run.forgetQueued(false)
	run.persistQueued()
	if files := recordFiles(t, newProfileMessageQueueStore(storage).dir); len(files) != 0 {
		t.Fatalf("a record was written after the message left: %v", files)
	}
	run.discard()
}

// Messages queued for one target list on disk in the order of its line.
func TestProfileMessageQueuedRecordsListInTheLinesOrder(t *testing.T) {
	p := newPMFixture(t, nil)
	release := p.holdTranscript(t)
	defer release()
	var runs []*profileMessageRun
	var store *profileMessageQueueStore
	for range 3 {
		var run *profileMessageRun
		_, run, store = startQueued(t, p)
		runs = append(runs, run)
	}
	records, _, err := store.List()
	if err != nil || len(records) != len(runs) {
		t.Fatalf("records = %d, %v", len(records), err)
	}
	for i, record := range records {
		if record.ID != runs[i].recordID {
			t.Fatalf("record %d is %s, want %s of the line's place %d", i, record.ID, runs[i].recordID, i+1)
		}
		if i > 0 && record.Seq <= records[i-1].Seq {
			t.Fatalf("seq %d after %d", record.Seq, records[i-1].Seq)
		}
	}
	for _, run := range runs {
		run.Stop("caller_cancelled")
		awaitSignal(t, run.Done(), "the stopped message to end")
	}
}
