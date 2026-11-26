package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// statusFixture drives the registry reads of profileRunStatus: the status the registry holds and
// whether a run is going are set per test, and the reference the inspection asks for is kept.
type statusFixture struct {
	mu        sync.Mutex
	status    string
	active    bool
	reference string
}

func (f *statusFixture) install(m profileMessenger) {
	m.resolver.SetRunStatus(func(reference, profile string) string {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reference = reference + "\x00" + profile
		return f.status
	})
	m.resolver.SetRunActive(func(string, string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.active
	})
}

func (f *statusFixture) set(status string, active bool) {
	f.mu.Lock()
	f.status, f.active = status, active
	f.mu.Unlock()
}

// The own profile and another profile both carry the status: running over queued over the newest
// retained run (completed done, aborted stopped, failed failed), "" when none is tracked.
func TestInspectProfileStatus(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	f := &statusFixture{}
	f.install(m)
	own := func() string {
		got, err := inspect(m, ownerA, "", &inspectionGuard{})
		if err != nil || got.Detail == nil {
			t.Fatalf("own: %+v, %v", got, err)
		}
		return got.Status
	}
	other := func() string {
		got, err := inspect(m, ownerA, "local:b/s1/dev/base", &inspectionGuard{})
		if err != nil || got.Detail != nil {
			t.Fatalf("other: %+v, %v", got, err)
		}
		return got.Status
	}
	if got := own(); got != "" {
		t.Fatalf("no run: %q", got)
	}
	key := f.reference // the key the registry and the queue share: reference NUL profile
	waiting := func(on bool) {
		m.resolver.profileQueues.mu.Lock()
		defer m.resolver.profileQueues.mu.Unlock()
		m.resolver.profileQueues.queues = map[string]*targetQueue{}
		if on {
			m.resolver.profileQueues.queues[key] = &targetQueue{waiting: []*profileMessageRun{{}}}
		}
	}
	for _, c := range []struct {
		name    string
		status  string
		active  bool
		waiting bool
		want    string
	}{
		{"none", "", false, false, ""},
		{"running", "running", true, false, native.ProfileStatusRunning},
		{"running over queued", "running", true, true, native.ProfileStatusRunning},
		{"queued", "", false, true, native.ProfileStatusQueued},
		{"queued over retained completed", "completed", false, true, native.ProfileStatusQueued},
		{"completed", "completed", false, false, native.ProfileStatusDone},
		{"aborted", "aborted", false, false, native.ProfileStatusStopped},
		{"failed", "failed", false, false, native.ProfileStatusFailed},
		{"unknown registry word", "weird", false, false, ""},
		{"active without a status", "", true, false, native.ProfileStatusRunning},
	} {
		f.set(c.status, c.active)
		waiting(c.waiting)
		if got := own(); got != c.want {
			t.Errorf("%s: own %q, want %q", c.name, got, c.want)
		}
	}
	// Another profile asks the registry for its own key, and its status is shown in the summary.
	f.set("aborted", false)
	waiting(false)
	if got := other(); got != native.ProfileStatusStopped {
		t.Errorf("other: %q", got)
	}
	// Without a registry (no service), the status is empty.
	bare := profileMessenger{resolver: &Resolver{}}
	if got := bare.profileRunStatus("ref", "dev/base"); got != "" {
		t.Errorf("no registry: %q", got)
	}
}

// A profile that has no registry entry of its own is not given another's status: the key is the
// session reference and the profile.
func TestProfileRunStatusKey(t *testing.T) {
	m := profileMessenger{resolver: &Resolver{}}
	var asked []string
	m.resolver.SetRunStatus(func(reference, profile string) string {
		asked = append(asked, reference+"\x00"+profile)
		return "failed"
	})
	m.resolver.profileQueues.queues = map[string]*targetQueue{"ref\x00dev/base": {waiting: []*profileMessageRun{{}}}}
	if got := m.profileRunStatus("ref", "dev/base"); got != native.ProfileStatusQueued {
		t.Errorf("queued: %q", got)
	}
	if got := m.profileRunStatus("ref", "dev/other"); got != native.ProfileStatusFailed {
		t.Errorf("not queued: %q", got)
	}
	if len(asked) != 2 || asked[0] != "ref\x00dev/base" || asked[1] != "ref\x00dev/other" {
		t.Errorf("asked %q", asked)
	}
}

// setRunState rewrites the state of a stored run's manifest.
func setRunState(t *testing.T, storage, id, state string) {
	t.Helper()
	path := filepath.Join(storage, ".runs", id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["state"] = state
	data, _ = json.Marshal(manifest)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A sub-agent run shows its stored state, each of the seven, in the full result (a run the caller
// started) and in the restricted one (another's run). The state is the manifest's when the
// manager holds no such run; a live run's own state is the native InspectRun's, tested there.
func TestInspectSubagentStatus(t *testing.T) {
	for state, want := range map[string]string{"queued": "queued", "running": "running", "done": "done", "failed": "failed", "timed_out": "timed_out", "stopped": "stopped", "lost": "lost"} {
		f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
		storage := f.storage(t, ownerA, "local:b/s1/dev/base")
		f.run(t, storage, inspectRunID, ownerA, "explore", inspectTranscript)
		f.run(t, storage, inspectOtherRunID, ownerB, "explore", inspectTranscript)
		setRunState(t, storage, inspectRunID, state)
		setRunState(t, storage, inspectOtherRunID, state)
		full, err := f.inspect(tools.ExecutionContext{SessionKey: ownerA}, "local:b/s1/dev/base", inspectRunID, &inspectionGuard{}, false)
		if err != nil || full.Detail == nil || full.Status != want {
			t.Errorf("%s: full %+v, %v", state, full, err)
		}
		restricted, err := f.inspect(tools.ExecutionContext{SessionKey: ownerA}, "local:b/s1/dev/base", inspectOtherRunID, &inspectionGuard{}, false)
		if err != nil || restricted.Detail != nil || restricted.Status != want {
			t.Errorf("%s: restricted %+v, %v", state, restricted, err)
		}
	}
	// The run itself, as a sub-agent caller.
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	own := f.storage(t, ownerA, "")
	f.run(t, own, inspectRunID, ownerA, "explore", inspectTranscript)
	setRunState(t, own, inspectRunID, "failed")
	execution := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1, ProcessOwner: inspectRunID, Run: &tools.RunInfo{ProfileKey: "dev/base"}}
	self, err := f.m.InspectSubagent(context.Background(), native.SubagentInspectionRequest{Execution: execution, TranscriptDenied: (&inspectionGuard{}).denied})
	if err != nil || self.Detail == nil || self.Status != "failed" {
		t.Errorf("self: %+v, %v", self, err)
	}
}
