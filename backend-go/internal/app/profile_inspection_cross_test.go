package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// crossInspect is inspect with allow_cross_profile_detail and hidden paths as given.
func crossInspect(m profileMessenger, owner, address string, guard *inspectionGuard, allow, hide bool) (native.ProfileInspection, error) {
	return m.InspectProfile(context.Background(), native.ProfileInspectionRequest{
		Execution:               tools.ExecutionContext{SessionKey: owner},
		Address:                 address,
		HidePaths:               hide,
		AllowCrossProfileDetail: allow,
		TranscriptDenied:        guard.denied,
	})
}

// With allow_cross_profile_detail another reachable profile shows its detail, read from its own
// configuration and transcript; without it the same call is the summary. The caller's own
// profile is the same either way, and neither shows a path when paths are hidden.
func TestInspectProfileCrossProfileDetail(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	other := boundConfig(t, m, ownerA, "local:b/s1/dev/base")
	writeTranscript(t, other, usageReaderUser+"\n"+usageReaderFirst+"\n"+usageReaderSecond+"\n")
	stored, err := os.ReadFile(other.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}

	for _, address := range []string{"local:b/s1/dev/base", "b/s1/dev/base"} {
		restricted, err := crossInspect(m, ownerA, address, &inspectionGuard{}, false, false)
		if err != nil || restricted.Detail != nil || restricted.ContextTokens == nil || *restricted.ContextTokens != 250 {
			t.Fatalf("%s without the setting: %+v, %v", address, restricted, err)
		}
		guard := &inspectionGuard{}
		got, err := crossInspect(m, ownerA, address, guard, true, false)
		if err != nil || got.Detail == nil {
			t.Fatalf("%s with the setting: %+v, %v", address, got, err)
		}
		d := got.Detail
		if got.Workspace != "b" || got.Session != "s1" || got.Profile != "dev/base" || d.ProfilePath != other.ProfilePath || d.StateDir != other.ProfileStateDir || d.Messages != other.MessagesPath || d.CWD != other.WorkingDir {
			t.Errorf("%s: identity or paths = %+v", address, got)
		}
		if string(d.Config) != strings.TrimSpace(string(stored)) || d.ConfigRevision != sessionfs.CatalogETag(stored) {
			t.Errorf("%s: config %q revision %q", address, d.Config, d.ConfigRevision)
		}
		if d.CurrentUsage == nil || *d.CurrentUsage.InputTokens != 250 || d.TotalUsage == nil || *d.TotalUsage.InputTokens != 350 {
			t.Errorf("%s: usage = %+v / %+v", address, d.CurrentUsage, d.TotalUsage)
		}
		if len(guard.judged) != 1 || guard.judged[0] != other.MessagesPath {
			t.Errorf("%s: the guard judged %v", address, guard.judged)
		}
	}
	// The caller's own profile does not change with the setting.
	for _, allow := range []bool{false, true} {
		if got, err := crossInspect(m, ownerA, "", &inspectionGuard{}, allow, false); err != nil || got.Detail == nil || got.Profile != "dev/base" || got.Workspace != "a" {
			t.Errorf("own, allow %v: %+v, %v", allow, got, err)
		}
	}
}

// The setting grants no more than the target's access, the caller's transcript rules and
// hide-paths: each still refuses, before any usage is read, and with the same class as without
// the setting.
func TestInspectProfileCrossProfileDetailKeepsTheGates(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"none"`)})
	m := w.messenger()
	other := boundConfig(t, m, ownerA, "local:b/s1/dev/base")
	writeTranscript(t, other, usageReaderUser+"\n"+usageReaderFirst+"\n")
	refuseUsageReads(t)

	// Access: a profile that refuses the caller's read is refused as it is without the setting.
	for _, allow := range []bool{false, true} {
		guard := &inspectionGuard{}
		if _, err := crossInspect(m, accessNeighbour, "s1/review/reviewer", guard, allow, false); err == nil || len(guard.judged) != 0 {
			t.Errorf("allow %v: a refusing target: %v (judged %v)", allow, err, guard.judged)
		} else if by, denied := deniedBy(err); !denied || by != "profile" {
			t.Errorf("allow %v: a refusing target: %v", allow, err)
		}
	}
	// A transcript the caller's read rules deny.
	guard := &inspectionGuard{deny: map[string]bool{other.MessagesPath: true}}
	if got, err := crossInspect(m, ownerA, "local:b/s1/dev/base", guard, true, false); !hasClass(err, native.ProfileInspectionTranscriptDenied) || got.Detail != nil || !reflect.DeepEqual(guard.judged, []string{other.MessagesPath}) {
		t.Errorf("a denied transcript: %+v, %v (judged %v)", got, err, guard.judged)
	}
	// Hidden paths: the detail carries host paths, so it is refused, naming none; without the
	// setting the same call is the summary.
	if got, err := crossInspect(m, ownerA, "local:b/s1/dev/base", &inspectionGuard{}, true, true); !hasClass(err, native.ProfileInspectionPathsHidden) || got.Detail != nil {
		t.Errorf("hidden paths with the setting: %+v, %v", got, err)
	} else {
		requireNoMarker(t, "hidden paths", err.Error(), w.a, w.b, "/")
	}
}

// Another profile's configuration is read without the caller's plan mode and environment; the
// caller's own profile is read with them.
func TestInspectionProfileRunIsTheCallersForItsOwnProfileOnly(t *testing.T) {
	sandbox := &sessionfs.SandboxSettings{}
	execution := tools.ExecutionContext{PlanMode: true, Environment: &tools.Environment{Sandbox: sandbox}}
	if got := inspectionProfileRun(false, execution); !reflect.DeepEqual(got, sessionfs.ProfileRun{}) {
		t.Errorf("another profile's run = %+v", got)
	}
	if got := inspectionProfileRun(true, execution); !got.PlanMode || !got.HasEnvironment || got.Sandbox != sandbox {
		t.Errorf("the caller's own run = %+v", got)
	}
	if got := inspectionProfileRun(true, tools.ExecutionContext{}); got.PlanMode || got.HasEnvironment || got.Sandbox != nil {
		t.Errorf("a run without either = %+v", got)
	}
}

// runStateFixture serves the registry reads of profileRunWithTimes: the status and the state
// (status and times) are set separately, as the real registry's two reads are.
type runStateFixture struct {
	mu     sync.Mutex
	status string
	state  httpapi.RunState
	asked  []string
}

func (f *runStateFixture) install(m profileMessenger) {
	m.resolver.SetRunStatus(func(string, string) string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.status
	})
	m.resolver.SetRunState(func(reference, profile string) httpapi.RunState {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.asked = append(f.asked, reference+"\x00"+profile)
		return f.state
	})
}

func (f *runStateFixture) set(status string, state httpapi.RunState) {
	f.mu.Lock()
	f.status, f.state = status, state
	f.mu.Unlock()
}

// A profile's inspection carries when the run its status describes started and ended: in UTC with
// milliseconds, for the own profile and another's, started only while it runs, and neither when
// the profile is queued, untracked, or the registry's state is not of the run the status named.
func TestInspectProfileStatusTimes(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	f := &runStateFixture{}
	f.install(m)
	zone := time.FixedZone("plus2", 2*3600)
	started := time.Date(2026, 2, 19, 12, 0, 0, 250_000_000, zone) // 10:00:00.250Z
	finished := time.Date(2026, 2, 19, 10, 0, 7, 999_999_999, time.UTC)
	const wantStarted, wantFinished = "2026-02-19T10:00:00.250Z", "2026-02-19T10:00:07.999Z"

	for _, c := range []struct {
		name       string
		status     string
		state      httpapi.RunState
		waiting    bool
		want       string
		start, end string
	}{
		{"completed", "completed", httpapi.RunState{Status: "completed", StartedAt: started, FinishedAt: finished}, false, native.ProfileStatusDone, wantStarted, wantFinished},
		{"aborted", "aborted", httpapi.RunState{Status: "aborted", StartedAt: started, FinishedAt: finished}, false, native.ProfileStatusStopped, wantStarted, wantFinished},
		{"failed", "failed", httpapi.RunState{Status: "failed", StartedAt: started, FinishedAt: finished}, false, native.ProfileStatusFailed, wantStarted, wantFinished},
		{"running has no end", "running", httpapi.RunState{Status: "running", StartedAt: started}, false, native.ProfileStatusRunning, wantStarted, ""},
		{"queued has none", "completed", httpapi.RunState{Status: "completed", StartedAt: started, FinishedAt: finished}, true, native.ProfileStatusQueued, "", ""},
		{"a state of another status has none", "completed", httpapi.RunState{Status: "failed", StartedAt: started, FinishedAt: finished}, false, native.ProfileStatusDone, "", ""},
		{"retained run gone", "", httpapi.RunState{}, false, "", "", ""},
		{"no start time", "completed", httpapi.RunState{Status: "completed", FinishedAt: finished}, false, native.ProfileStatusDone, "", wantFinished},
	} {
		f.set(c.status, c.state)
		m.resolver.profileQueues.mu.Lock()
		m.resolver.profileQueues.queues = map[string]*targetQueue{}
		if c.waiting {
			m.resolver.profileQueues.queues["a:s1\x00dev/base"] = &targetQueue{waiting: []*profileMessageRun{{}}}
			m.resolver.profileQueues.queues["b:s1\x00dev/base"] = &targetQueue{waiting: []*profileMessageRun{{}}}
		}
		m.resolver.profileQueues.mu.Unlock()
		for _, address := range []string{"", "local:b/s1/dev/base"} {
			got, err := inspect(m, ownerA, address, &inspectionGuard{})
			if err != nil {
				t.Fatalf("%s %q: %v", c.name, address, err)
			}
			if got.Status != c.want || got.StatusStartedAt != c.start || got.StatusFinishedAt != c.end {
				t.Errorf("%s %q: status %q, started %q, finished %q; want %q, %q, %q", c.name, address, got.Status, got.StatusStartedAt, got.StatusFinishedAt, c.want, c.start, c.end)
			}
		}
	}
	// Without a registry state reader (no service) the status stands and has no times.
	bare := profileMessenger{resolver: &Resolver{}}
	bare.resolver.SetRunStatus(func(string, string) string { return "completed" })
	if status, start, end := bare.profileRunWithTimes("ref", "dev/base"); status != native.ProfileStatusDone || start != "" || end != "" {
		t.Errorf("no state reader: %q %q %q", status, start, end)
	}
	// A list of profiles asks only for the status: the times are read for an inspection alone.
	f.mu.Lock()
	f.asked = nil
	f.mu.Unlock()
	f.set("completed", httpapi.RunState{Status: "completed", StartedAt: started, FinishedAt: finished})
	if got := m.profileRunStatus("ref", "dev/base"); got != native.ProfileStatusDone || len(f.asked) != 0 {
		t.Errorf("profileRunStatus = %q after reading %v", got, f.asked)
	}
}

// The rendered profile_info of a profile shows its status times and, for another profile, its
// detail only with allow_cross_profile_detail, in a real service built from the settings; the
// session's toolset does the setting, a profile's own toolset cannot (a sessionfs test).
func TestProfileInfoToolCrossProfileDetailFromSettings(t *testing.T) {
	for _, allow := range []bool{false, true} {
		section := map[string]any{}
		if allow {
			section["allow_cross_profile_detail"] = true
		}
		f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Alpha explores.", "__profile_tools": true, "__profile_info": section})
		addOtherProfile(t, f, otherProfile{})
		service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
		out := profileCall(t, service, "dev/coder", "profile_info", map[string]any{"profile": "dev/other"}, nil)
		full := strings.Contains(out, "profile config path:") && strings.Contains(out, "```json")
		if full != allow || (!allow && !strings.Contains(out, "profile_detail_unavailable")) {
			t.Errorf("allow %v: dev/other as dev/coder sees it:\n%s", allow, out)
		}
		if allow && (!strings.Contains(out, `profile: "dev/other"`) || !strings.Contains(out, filepath.Join("profiles", "dev", "other.json"))) {
			t.Errorf("allow: the detail is not dev/other's:\n%s", out)
		}
		own := profileCall(t, service, "dev/coder", "profile_info", map[string]any{}, nil)
		if !strings.Contains(own, `profile: "dev/coder"`) || !strings.Contains(own, "profile config path:") {
			t.Errorf("allow %v: own detail:\n%s", allow, own)
		}
	}
}

// crossInspectSubagent is the fixture's inspect with allow_cross_profile_detail as given.
func (f *inspectSubagentFixture) crossInspect(execution tools.ExecutionContext, address, subagent string, guard *inspectionGuard, allow, hide bool) (native.SubagentInspection, error) {
	return f.m.InspectSubagent(context.Background(), native.SubagentInspectionRequest{Execution: execution, Profile: address, Subagent: subagent, HidePaths: hide, AllowCrossProfileDetail: allow, TranscriptDenied: guard.denied})
}

// With allow_cross_profile_detail a run of another profile that the caller did not start shows in
// full, with its starter's profile (empty when the run records none, never the caller's); without
// it the same run is the summary. The transcript rules and hidden paths still refuse it.
func TestInspectSubagentCrossProfileDetail(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storage := f.storage(t, ownerA, "local:b/s1/dev/base")
	dir := f.run(t, storage, inspectOtherRunID, ownerB, "explore", inspectTranscript)
	const unrecorded = "sub_00000fff"
	f.run(t, storage, unrecorded, "", "explore", inspectTranscript)
	caller := tools.ExecutionContext{SessionKey: ownerA}
	messages := filepath.Join(dir, "messages.jsonl")

	for _, address := range []string{"local:b/s1/dev/base", "b/s1/dev/base"} {
		restricted, err := f.crossInspect(caller, address, inspectOtherRunID, &inspectionGuard{}, false, false)
		if err != nil || restricted.Detail != nil || restricted.ContextTokens == nil || *restricted.ContextTokens != 250 {
			t.Fatalf("%s without the setting: %+v, %v", address, restricted, err)
		}
		guard := &inspectionGuard{}
		got, err := f.crossInspect(caller, address, inspectOtherRunID, guard, true, false)
		if err != nil || got.Detail == nil || got.ID != inspectOtherRunID || got.Workspace != "b" || got.Profile != "explore" || got.Status != "done" {
			t.Fatalf("%s with the setting: %+v, %v", address, got, err)
		}
		d := got.Detail
		if d.CallerProfile != "dev/base" || d.StateDir != dir || d.Messages != messages || d.ConfigPath == "" || d.TotalUsage == nil || *d.TotalUsage.InputTokens != 350 {
			t.Errorf("%s: detail = %+v", address, d)
		}
		if !reflect.DeepEqual(guard.judged, []string{messages}) {
			t.Errorf("%s: the guard judged %v", address, guard.judged)
		}
	}
	// A run that records no starter does not name the caller as one on another profile.
	if got, err := f.crossInspect(caller, "local:b/s1/dev/base", unrecorded, &inspectionGuard{}, true, false); err != nil || got.Detail == nil || got.Detail.CallerProfile != "" {
		t.Errorf("an unrecorded starter on another profile: %+v, %v", got, err)
	}
	// On the caller's own profile an unrecorded starter is the profile's own, as before.
	own := f.storage(t, ownerA, "")
	f.run(t, own, unrecorded, "", "explore", inspectTranscript)
	for _, allow := range []bool{false, true} {
		if got, err := f.crossInspect(caller, "", unrecorded, &inspectionGuard{}, allow, false); err != nil || got.Detail == nil || got.Detail.CallerProfile != "dev/base" {
			t.Errorf("allow %v: an unrecorded starter on the own profile: %+v, %v", allow, got, err)
		}
	}
	// The gates still refuse.
	refuseUsageReads(t)
	guard := &inspectionGuard{deny: map[string]bool{messages: true}}
	if got, err := f.crossInspect(caller, "local:b/s1/dev/base", inspectOtherRunID, guard, true, false); !hasClass(err, native.ProfileInspectionTranscriptDenied) || got.Detail != nil || !reflect.DeepEqual(guard.judged, []string{messages}) {
		t.Errorf("a denied transcript: %+v, %v (judged %v)", got, err, guard.judged)
	}
	if got, err := f.crossInspect(caller, "local:b/s1/dev/base", inspectOtherRunID, &inspectionGuard{}, true, true); !hasClass(err, native.ProfileInspectionPathsHidden) || got.Detail != nil {
		t.Errorf("hidden paths: %+v, %v", got, err)
	} else {
		requireNoMarker(t, "hidden paths", err.Error(), f.w.a, f.w.b, "/")
	}
}

// The service wires the registry's state read beside its status read, so profile_info has the
// times of the run it names: both readers are set, and with no run held both answer empty.
func TestServiceWiresTheRunStateRead(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "__profile_tools": true})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	status, state := service.resolver.runStatus.Load(), service.resolver.runState.Load()
	if status == nil || state == nil {
		t.Fatalf("readers set: status %v, state %v", status != nil, state != nil)
	}
	if got, run := (*status)("demo", "dev/coder"), (*state)("demo", "dev/coder"); got != "" || run != (httpapi.RunState{}) {
		t.Errorf("no run held: %q, %+v", got, run)
	}
}
