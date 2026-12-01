package native

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// runOwned runs one fast child of owner in the run tree of session, with its transcript folder
// name under root, and returns the run's id and folder.
func runOwned(t *testing.T, root, name, owner, session string, manager *SubagentManager) (string, string) {
	t.Helper()
	dir := writeTranscript(t, root, name, "answer "+name)
	launcher := &fakeLauncher{run: func(_ context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(dir)
		return SubagentResult{Text: "answer " + name, Rounds: 1, Tokens: 1}, nil
	}}
	run, err := manager.start(subagentStart{
		launcher: launcher, owner: owner, request: SubagentRequest{Agent: agentNamed("explore"), Task: "t " + name},
		admission: runAdmission{session: session, limit: 4, maxQueued: 4}, keep: 10, resultMax: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-run.done
	return run.id, dir
}

func manifestPath(root, id string) string {
	return filepath.Join(root, subagentManifestDir, id+".json")
}

const (
	deletedSession = "local:s1\x00dev/coder"
	otherSession   = "local:s10\x00dev/coder"
	deletedPrefix  = "local:s1\x00"
)

// A session delete forgets the session's runs, the nested ones whose owner is a parent run
// included, with their manifests and transcript folders; the runs of another session (whose
// reference only starts with the same text) keep theirs.
func TestSubagentDeleteOwnersWithPrefixForgetsOnlyTheDeletedSessionsRuns(t *testing.T) {
	root := t.TempDir()
	manager := deletingManager(t, root, 10, true)
	var told atomic.Int32
	manager.SetOnDropped(func(any) { told.Add(1) })
	top, topDir := runOwned(t, root, "call-top", deletedSession, deletedSession, manager)
	nested, nestedDir := runOwned(t, root, "call-nested", top, deletedSession, manager)
	other, otherDir := runOwned(t, root, "call-other", otherSession, otherSession, manager)

	if got := manager.DeleteOwnersWithPrefix(deletedPrefix, "session_delete"); got != 2 {
		t.Fatalf("DeleteOwnersWithPrefix = %d, want 2", got)
	}
	for _, path := range []string{manifestPath(root, top), manifestPath(root, nested), topDir, nestedDir} {
		if exists(path) {
			t.Errorf("%s of the deleted session was kept", path)
		}
	}
	for _, id := range []string{top, nested} {
		if _, _, found := manager.RunTranscript(id); found {
			t.Errorf("run %s of the deleted session is still retained", id)
		}
	}
	if !exists(manifestPath(root, other)) || !exists(otherDir) {
		t.Error("the other session's manifest or transcript folder was removed")
	}
	if _, _, found := manager.RunTranscript(other); !found {
		t.Error("the other session's run was forgotten")
	}
	if told.Load() != 2 {
		t.Errorf("onDropped told %d runs, want 2", told.Load())
	}
	if !exists(root) {
		t.Error("the storage directory itself was removed")
	}
}

// Without delete_transcripts the manifests go and the transcript folders stay.
func TestSubagentDeleteOwnersWithPrefixKeepsTranscriptsWithoutDeleteTranscripts(t *testing.T) {
	root := t.TempDir()
	manager := deletingManager(t, root, 10, false)
	id, dir := runOwned(t, root, "call-a", deletedSession, deletedSession, manager)
	if got := manager.DeleteOwnersWithPrefix(deletedPrefix, "session_delete"); got != 1 {
		t.Fatalf("DeleteOwnersWithPrefix = %d, want 1", got)
	}
	if exists(manifestPath(root, id)) {
		t.Error("the manifest was kept")
	}
	if !exists(dir) {
		t.Error("a transcript folder was deleted with delete_transcripts off")
	}
}

// A transcript folder outside the storage directory is never deleted, and an empty prefix
// reaches nothing.
func TestSubagentDeleteOwnersWithPrefixNeverDeletesOutsideTheStorageDirectory(t *testing.T) {
	root := t.TempDir()
	outside := writeTranscript(t, t.TempDir(), "elsewhere", "keep me")
	manager := deletingManager(t, root, 10, true)
	launcher := &fakeLauncher{run: func(_ context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(outside)
		return SubagentResult{Text: "x"}, nil
	}}
	run, err := manager.start(subagentStart{
		launcher: launcher, owner: deletedSession, request: SubagentRequest{Agent: agentNamed("explore"), Task: "t"},
		admission: runAdmission{session: deletedSession, limit: 4, maxQueued: 4}, keep: 10, resultMax: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-run.done
	if got := manager.DeleteOwnersWithPrefix("", "session_delete"); got != 0 || !exists(manifestPath(root, run.id)) {
		t.Fatalf("an empty prefix reached %d runs", got)
	}
	if got := manager.DeleteOwnersWithPrefix(deletedPrefix, "session_delete"); got != 1 {
		t.Fatalf("DeleteOwnersWithPrefix = %d, want 1", got)
	}
	if !exists(outside) {
		t.Error("a folder outside the storage directory was deleted")
	}
}

// A run still going is stopped with the reason and forgotten when it ends: its manifest,
// written at the end, and its folder go then.
func TestSubagentDeleteOwnersWithPrefixForgetsARunThatWasGoingWhenItEnds(t *testing.T) {
	root := t.TempDir()
	manager := deletingManager(t, root, 10, true)
	dir := writeTranscript(t, root, "call-slow", "partial")
	started := make(chan struct{})
	slow := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(dir)
		close(started)
		<-ctx.Done()
		return SubagentResult{Text: "late"}, ctx.Err()
	}}
	run, err := manager.start(subagentStart{
		launcher: slow, owner: deletedSession, request: SubagentRequest{Agent: agentNamed("explore"), Task: "slow"},
		admission: runAdmission{session: deletedSession, limit: 4, maxQueued: 4}, keep: 10, resultMax: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if got := manager.DeleteOwnersWithPrefix(deletedPrefix, "session_delete"); got != 1 {
		t.Fatalf("DeleteOwnersWithPrefix = %d, want 1", got)
	}
	<-run.done
	if run.view().reason != "session_delete" {
		t.Errorf("stop reason = %q, want session_delete", run.view().reason)
	}
	if exists(manifestPath(root, run.id)) || exists(dir) {
		t.Error("the ended run's manifest or folder was kept")
	}
	if _, _, found := manager.RunTranscript(run.id); found {
		t.Error("the ended run is still retained")
	}
}

// A storage directory no manager has open loses the deleted session's manifests and, with
// deleteTranscripts, their folders; the other session's stay, and so does the directory.
func TestDeleteSubagentManifestsPurgesAStorageDirectoryNoManagerHasOpen(t *testing.T) {
	for _, deleteTranscripts := range []bool{true, false} {
		root := t.TempDir()
		manager := deletingManager(t, root, 10, false)
		top, topDir := runOwned(t, root, "call-top", deletedSession, deletedSession, manager)
		nested, nestedDir := runOwned(t, root, "call-nested", top, deletedSession, manager)
		other, otherDir := runOwned(t, root, "call-other", otherSession, otherSession, manager)
		_ = manager.Close()

		if got := DeleteSubagentManifests(root, "", deleteTranscripts, nil); got != 0 {
			t.Fatalf("an empty prefix removed %d manifests", got)
		}
		if got := DeleteSubagentManifests(root, deletedPrefix, deleteTranscripts, nil); got != 2 {
			t.Fatalf("DeleteSubagentManifests = %d, want 2", got)
		}
		if exists(manifestPath(root, top)) || exists(manifestPath(root, nested)) {
			t.Error("a manifest of the deleted session was kept")
		}
		if exists(topDir) == deleteTranscripts || exists(nestedDir) == deleteTranscripts {
			t.Errorf("deleteTranscripts %v: transcript folders top %v nested %v", deleteTranscripts, exists(topDir), exists(nestedDir))
		}
		if !exists(manifestPath(root, other)) || !exists(otherDir) || !exists(root) {
			t.Error("the other session's run or the storage directory was removed")
		}
	}
}
