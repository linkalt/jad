package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// A run started by a profile of one session on a profile of another (a cross-profile run) reads
// itself where its run info says it lives, not in the starter's session. The same run id and the
// same profile name in the starter's session is another run and never answers: the starter's
// workspace a also has dev/base with a run of this id.
func TestInspectSubagentSelfOnAProfileOfAnotherWorkspace(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storageA := f.storage(t, ownerA, "")
	storageB := f.storage(t, ownerA, "local:b/s1/dev/base")
	f.run(t, storageA, inspectRunID, ownerA, "explore", "")
	dirB := f.run(t, storageB, inspectRunID, ownerA, "explore", inspectTranscript)
	roots := f.m.resolver.currentRoots()
	target, err := sessionfs.Resolve(roots, "b:s1")
	if err != nil {
		t.Fatal(err)
	}
	execution := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1, ProcessOwner: inspectRunID, WorkspaceRoot: "/tree", Run: &tools.RunInfo{ProfileKey: "dev/base", SessionRef: target.Reference}}
	guard := &inspectionGuard{}
	got, err := f.inspect(execution, "", "", guard, false)
	if err != nil || got.Detail == nil {
		t.Fatalf("%+v, %v", got, err)
	}
	if got.Workspace != "b" || got.Session != "s1" || got.Profile != "explore" || got.ID != inspectRunID {
		t.Errorf("identity = %+v", got)
	}
	d := got.Detail
	if d.StateDir != dirB || d.CallerProfile != "dev/base" || d.CurrentUsage == nil || !reflect.DeepEqual(guard.judged, []string{filepath.Join(dirB, "messages.jsonl")}) {
		t.Errorf("detail = %+v (judged %v)", d, guard.judged)
	}
	// Without the session in its run info the run is searched where the caller is, and that run
	// is another one (workspace a's), which has no transcript.
	execution.Run = &tools.RunInfo{ProfileKey: "dev/base"}
	if own, err := f.inspect(execution, "", "", &inspectionGuard{}, false); err != nil || own.Workspace != "a" || own.Detail == nil || own.Detail.CurrentUsage != nil {
		t.Errorf("a run info without a session: %+v, %v", own, err)
	}
	// A session reference that no longer resolves is refused.
	execution.Run = &tools.RunInfo{ProfileKey: "dev/base", SessionRef: "b:ghost"}
	if _, err := f.inspect(execution, "", "", &inspectionGuard{}, false); err == nil {
		t.Error("a run on a session that is gone was inspected")
	}
}

// A run on another session of the starter's workspace is found there, and its caller profile is
// written as that session reads it.
func TestInspectSubagentSelfOnAnotherSessionOfTheWorkspace(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storageB := f.storage(t, ownerB, "")
	f.run(t, storageB, inspectRunID, "b:only-b\x00dev/base", "explore", "")
	// The caller key names b's session only-b; the run lives on b's s1.
	execution := tools.ExecutionContext{SessionKey: "b:only-b\x00dev/base", AgentDepth: 1, ProcessOwner: inspectRunID, Run: &tools.RunInfo{ProfileKey: "dev/base", SessionRef: "b:s1"}}
	got, err := f.inspect(execution, "", "", &inspectionGuard{}, false)
	if err != nil || got.Detail == nil || got.Session != "s1" || got.Workspace != "b" {
		t.Fatalf("%+v, %v", got, err)
	}
	if got.Detail.CallerProfile != "dev/base" {
		t.Errorf("caller profile = %q", got.Detail.CallerProfile)
	}
}

// A grandchild's own id is the call's ProcessOwner while its run info still names the outer
// child (buildChildRunInfo copies the parent's SubagentRunInfo): the grandchild reads its own
// folder, transcript and agent, not the outer child's.
func TestInspectSubagentSelfAtDepthTwoIsTheGrandchild(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storage := f.storage(t, ownerA, "")
	outerDir := f.run(t, storage, inspectRunID, ownerA, "explore", inspectTranscript)
	innerDir := f.run(t, storage, inspectOtherRunID, ownerA, "scout", "")
	execution := tools.ExecutionContext{
		SessionKey: ownerA, AgentDepth: 2, ProcessOwner: inspectOtherRunID, WorkspaceRoot: "/tree",
		Run: &tools.RunInfo{ProfileKey: "dev/base", Subagent: &tools.SubagentRunInfo{RunID: inspectRunID, Depth: 1, RunDir: func() string { return outerDir }}},
	}
	got, err := f.inspect(execution, "", "", &inspectionGuard{}, false)
	if err != nil || got.Detail == nil {
		t.Fatalf("%+v, %v", got, err)
	}
	d := got.Detail
	if got.ID != inspectOtherRunID || d.StateDir != innerDir || d.Messages != filepath.Join(innerDir, "messages.jsonl") || d.CurrentUsage != nil || got.Profile != "scout" || d.CallerProfile != "dev/base" {
		t.Errorf("the outer child answered: %+v %+v", got, d)
	}
	// Only its own agent's entry, with no sibling agent.
	if string(d.Config) != `{"description":"Scouts"}` || strings.Contains(string(d.Config), "Explores") {
		t.Errorf("config = %s", d.Config)
	}
}

// A run the profile's live manager holds is inspected from the manager, with no manifest on disk.
func TestInspectSubagentFindsALiveManagerRun(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	started := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "review it"}, nil)
	id := subagentRunID.FindString(started)
	if v2ResultError(started) != "" || id == "" {
		t.Fatalf("start:\n%s", started)
	}
	_, execution := profileRun(t, service, "dev/coder")
	resolved, err := service.resolver.Resolve(context.Background(), "local:demo", "dev/other", "")
	if err != nil {
		t.Fatal(err)
	}
	storage := resolved.Runner.(boundRunner).config.NativeSubagent.StorageDir
	if service.resolver.existingSubagentManager(storage) == nil {
		t.Fatal("dev/other has no live manager")
	}
	m := profileMessenger{resolver: service.resolver}
	request := native.SubagentInspectionRequest{Execution: execution, Profile: "dev/other", Subagent: id, TranscriptDenied: (&inspectionGuard{}).denied}
	manifest, err := m.InspectSubagent(context.Background(), request)
	if err != nil || manifest.ID != id || manifest.Profile != "beta" || manifest.Detail == nil || manifest.Detail.CallerProfile != "dev/coder" {
		t.Fatalf("with the manifest: %+v, %v", manifest, err)
	}
	// Without its manifest only the live manager knows the run.
	removed := 0
	for _, name := range []string{id + ".json"} {
		if err := os.Remove(filepath.Join(storage, ".runs", name)); err == nil {
			removed++
		}
	}
	live, err := m.InspectSubagent(context.Background(), request)
	if err != nil || live.ID != id || live.Detail == nil || live.Detail.StateDir == "" || !reflect.DeepEqual(live, manifest) {
		t.Fatalf("live (manifest removed %d): %+v, %v\nmanifest %+v", removed, live, err, manifest)
	}
}

// A run's info names the session it executes on: a profile run's is its own, and a child keeps its
// parent's (for a cross-profile run, the target profile's).
func TestRunInfoCarriesTheSessionReference(t *testing.T) {
	profile := buildProfileRunInfo(sessionfs.SessionConfig{Profile: "dev/base"}, nil, "", "b:s1")
	if profile.SessionRef != "b:s1" {
		t.Fatalf("profile run SessionRef = %q", profile.SessionRef)
	}
	execution := tools.ExecutionContext{Run: profile}
	child := buildChildRunInfo(sessionfs.SessionConfig{Profile: "dev/base"}, sessionfs.SessionConfig{}, sessionfs.NativeSubagentAgent{Name: "explore"}, "", execution)
	if child.SessionRef != "b:s1" {
		t.Fatalf("child SessionRef = %q", child.SessionRef)
	}
	grand := buildChildRunInfo(sessionfs.SessionConfig{Profile: "dev/base"}, sessionfs.SessionConfig{}, sessionfs.NativeSubagentAgent{Name: "scout"}, "", tools.ExecutionContext{Run: child})
	if grand.SessionRef != "b:s1" {
		t.Fatalf("grandchild SessionRef = %q", grand.SessionRef)
	}
	if orphan := buildChildRunInfo(sessionfs.SessionConfig{}, sessionfs.SessionConfig{}, sessionfs.NativeSubagentAgent{}, "", tools.ExecutionContext{}); orphan.SessionRef != "" {
		t.Fatalf("a child without a parent run has SessionRef %q", orphan.SessionRef)
	}
}
