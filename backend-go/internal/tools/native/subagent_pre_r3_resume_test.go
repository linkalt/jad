package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AGENT-03 (design_unified_agent_runs.md §6, "Compatibility"): a run recorded before R3 and R4.
// Such a manifest is version 1 and holds none of what those steps added: session, root, depth,
// chain_depth, lineage, config, resumed_from, resumed_config, server, sandbox, tags and caller.
// The tests write it by hand, as an older server left it, and start a manager over the folder.

// preR3Manifest is a manifest of the shape before R3: only the keys the first persistent store wrote.
func preR3Manifest(t *testing.T, root, id, owner, state, dir string) {
	t.Helper()
	manifest := map[string]any{
		"version": 1, "id": id, "owner": owner, "agent": "explore", "task": "first", "timeout_ms": 60000, "state": state,
		"started_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano),
	}
	if state != "running" {
		manifest["ended_at"] = time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339Nano)
		manifest["rounds"] = 1
	}
	if dir != "" {
		manifest["dir"] = dir
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"session", "root", "depth", "chain_depth", "lineage", "config", "resumed_from", "resumed_config", "server", "sandbox", "tags", "caller"} {
		if strings.Contains(string(data), `"`+key+`"`) {
			t.Fatalf("the pre-R3 manifest holds %s: %s", key, data)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, subagentManifestDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, subagentManifestDir, id+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The manager loads the run, keeps it under its owner with every added field empty, reads its
// answer from the transcript, and a local resume by that owner continues it: the new run
// starts from the old transcript, names the source, and makes no config note.
func TestPreR3RunIsRecoveredAndResumedByItsOwner(t *testing.T) {
	root := t.TempDir()
	dir := writeTranscript(t, root, "call-old", "the pre-R3 answer")
	preR3Manifest(t, root, "sub_aaaa0001", testSessionKey, "done", dir)
	manifestPath := filepath.Join(root, subagentManifestDir, "sub_aaaa0001.json")
	before, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	launcher := transcribingLauncher(t, root)
	catalog, manager := persistedCatalogV2(t, root, launcher, 10)
	run := manager.byID("sub_aaaa0001")
	if run == nil {
		t.Fatal("the pre-R3 run was not loaded")
	}
	view := run.view()
	if view.state != subagentRunDone || run.owner != testSessionKey || run.session != "" || run.root != "" || run.depth != 0 || run.chainDepth != 0 ||
		run.config != "" || run.resumedFrom != "" || run.sandbox != "" || run.caller != "" || len(run.tags) != 0 || view.dir != dir {
		t.Fatalf("restored run = %+v, view %+v", run, view)
	}
	if out := restoredOutput(t, manager, testSessionKey, "sub_aaaa0001"); !strings.Contains(out, "the pre-R3 answer") {
		t.Fatalf("the answer is not read from the transcript:\n%s", out)
	}
	out := resumeCall(t, catalog, testSessionKey, `{"resume":"sub_aaaa0001","task":"more"}`)
	if head := v2HeadOf(t, out); head["resumed_from"] != "sub_aaaa0001" || head["error"] != nil {
		t.Fatalf("the resume of a pre-R3 run failed:\n%s", out)
	}
	resumed := ""
	for _, listed := range manager.list(testSessionKey) {
		if listed.id != "sub_aaaa0001" {
			resumed = listed.id
		}
	}
	if resumed == "" {
		t.Fatalf("the resume made no run:\n%s", out)
	}
	if note := manager.byID(resumed).view().configNote; note != "" {
		t.Fatalf("a pre-R3 source (no fingerprint) made a config note: %q", note)
	}
	// The run starts from the old transcript, which is not changed and is not the new run's folder.
	launcher.mu.Lock()
	requests := append([]SubagentRequest(nil), launcher.requests...)
	launcher.mu.Unlock()
	seedPath := filepath.Join(dir, subagentResumeFile)
	if len(requests) != 1 || requests[0].Seed != seedPath {
		t.Fatalf("the resumed run's seed = %+v, want the old transcript %s", requests, seedPath)
	}
	if seeded, err := os.ReadFile(seedPath); err != nil || !strings.Contains(string(seeded), "the pre-R3 answer") {
		t.Fatalf("the old transcript is not kept (%v):\n%s", err, seeded)
	}
	if manifestOf(t, root, resumed).Dir == dir {
		t.Fatal("the resumed run writes into the old run's folder")
	}
	if after, err := os.ReadFile(manifestPath); err != nil || string(after) != string(before) {
		t.Fatalf("the pre-R3 manifest changed (%v):\n before %s\n after  %s", err, before, after)
	}
}

// A pre-R3 run has no caller, so it is the session's own run only: another session and any
// remote caller are told the run does not exist.
func TestPreR3RunIsUnknownToAnotherOwnerAndToARemoteCaller(t *testing.T) {
	root := t.TempDir()
	dir := writeTranscript(t, root, "call-old", "the pre-R3 answer")
	preR3Manifest(t, root, "sub_aaaa0002", testSessionKey, "done", dir)
	catalog, manager := persistedCatalogV2(t, root, transcribingLauncher(t, root), 10)
	if got := resumeCall(t, catalog, "someone-else", `{"resume":"sub_aaaa0002","task":"more"}`); !strings.HasPrefix(got, `{"error":"unknown_run"`) {
		t.Fatalf("another owner: %s", got)
	}
	if got := remoteCallOf(t, catalog, testSessionKey, "remote:tok1", `{"task":"more","agent":"explore","resume":"sub_aaaa0002","wait_ms":5000}`); !strings.HasPrefix(got, `{"error":"unknown_run"`) {
		t.Fatalf("a remote caller: %s", got)
	}
	if n := len(manager.list(testSessionKey)); n != 1 {
		t.Fatalf("a refused resume made a run: %d runs", n)
	}
}

// A pre-R3 manifest still saying running was left by a server that stopped: the next one marks
// it lost, and a resume of it is refused as lost, not as unknown.
func TestPreR3RunThatWasRunningIsLostAndNotResumable(t *testing.T) {
	root := t.TempDir()
	dir := writeTranscript(t, root, "call-old", "partial work")
	preR3Manifest(t, root, "sub_aaaa0003", testSessionKey, "running", dir)
	catalog, manager := persistedCatalogV2(t, root, &fakeLauncher{}, 10)
	run := manager.byID("sub_aaaa0003")
	if run == nil || run.view().state != subagentRunLost {
		t.Fatalf("the running pre-R3 run was not recovered as lost: %+v", run)
	}
	if got := resumeCall(t, catalog, testSessionKey, `{"resume":"sub_aaaa0003","task":"more"}`); !strings.HasPrefix(got, `{"error":"resume_lost"`) {
		t.Fatalf("a lost pre-R3 run was not refused as lost:\n%s", got)
	}
	if manifest := manifestOf(t, root, "sub_aaaa0003"); manifest.State != subagentRunLost {
		t.Fatalf("the manifest was not rewritten as lost: %+v", manifest)
	}
}
