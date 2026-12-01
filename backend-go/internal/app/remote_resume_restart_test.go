package app

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
)

// remoteResume resumes run through server for the token secret and returns the status and body.
func remoteResume(t *testing.T, server *remoteServer, secret, run, request string) (int, map[string]any) {
	t.Helper()
	return server.call(t, http.MethodPost, remoteapi.Prefix+"/subagents", secret, map[string]any{
		"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "more", "resume": run, "request_id": request})
}

// requireUnknownRun fails unless the reply is the 409 unknown_run refusal.
func requireUnknownRun(t *testing.T, what string, status int, body map[string]any) {
	t.Helper()
	if code, _ := body["code"].(string); status != http.StatusConflict || code != "unknown_run" {
		t.Fatalf("%s: %d %v, want 409 unknown_run", what, status, body)
	}
}

// A profile that keeps its runs (persist_runs, the default) keeps their remote ids too: after a
// restart the first request resumes the earlier process's run by its rr_ id, and the result names
// that id as its source. The chain goes on across a second restart, from the run the first resume
// started. Another token is refused as unknown_run, as before a restart.
func TestRemoteResumeByAnEarlierRemoteIDAcrossRestarts(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	tokens := tokenTable(tokenRow("peer", remoteTestSecret, fullGrant), tokenRow("other", remoteTestSecret+"-other", fullGrant))
	first := startRemoteServer(t, f, tokens)
	source := startSubagentRun(t, first, "req-restart-01")
	first.service.Close()

	second := startRemoteServer(t, f, tokens)
	status, body := remoteResume(t, second, remoteTestSecret+"-other", source, "req-restart-02")
	requireUnknownRun(t, "another token's resume after a restart", status, body)
	status, body = remoteResume(t, second, remoteTestSecret, source, "req-restart-03")
	if status != http.StatusAccepted {
		t.Fatalf("the first resume after a restart: %d %v", status, body)
	}
	middle := body["id"].(string)
	if done := second.waitDone(t, middle); done["state"] != "done" || done["resumed_from"] != source {
		t.Fatalf("the resume after a restart is not done or does not name its remote source %s: %v", source, done)
	}
	second.service.Close()

	third := startRemoteServer(t, f, tokens)
	status, body = remoteResume(t, third, remoteTestSecret, middle, "req-restart-04")
	if status != http.StatusAccepted {
		t.Fatalf("the chained resume after a second restart: %d %v", status, body)
	}
	if done := third.waitDone(t, body["id"].(string)); done["state"] != "done" || done["resumed_from"] != middle {
		t.Fatalf("the chained resume is not done or does not name its remote source %s: %v", middle, done)
	}
	// The first run is still kept, and still known by its id.
	status, body = remoteResume(t, third, remoteTestSecret, source, "req-restart-05")
	if status != http.StatusAccepted {
		t.Fatalf("the first run after a second restart: %d %v", status, body)
	}
	third.waitDone(t, body["id"].(string))
}

// A restored run is found by its remote id only in the session and profile that started it: a
// manifest of another session in the shared storage directory, with this token as its caller and an
// rr_ id, is unknown_run through this profile.
func TestRemoteResumeAfterARestartStaysInItsSession(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	tokens := tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))
	first := startRemoteServer(t, f, tokens)
	startSubagentRun(t, first, "req-restart-11")
	location, err := sessionfs.Resolve(f.config.Roots, "demo")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := sessionfs.LoadSessionSettings(location, "dev/coder", "")
	if err != nil || settings.NativeSubagent == nil {
		t.Fatalf("settings: %v", err)
	}
	first.service.Close()

	storage := settings.NativeSubagent.StorageDir
	const foreign, foreignRemote = "sub_0000f011", "rr_00000000000000f1"
	dir := filepath.Join(storage, "run-"+foreign)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "messages.jsonl"), []byte(`{"type":"message","role":"user","content":"foreign"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]any{"version": 1, "id": foreign, "owner": "other-session\x00dev/coder", "agent": "explore", "state": "done",
		"started_at": "2026-02-19T10:00:00Z", "dir": dir, "caller": "remote:peer", "remote_id": foreignRemote})
	if err := os.WriteFile(filepath.Join(storage, ".runs", foreign+".json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}

	second := startRemoteServer(t, f, tokens)
	status, body := remoteResume(t, second, remoteTestSecret, foreignRemote, "req-restart-12")
	requireUnknownRun(t, "another session's restored run", status, body)
	if ref, ok := second.service.resolver.remoteRuns.entry(foreignRemote); !ok || ref.session != "other-session\x00dev/coder" || ref.local != foreign {
		t.Fatalf("the other session's restored run is not recorded under its own session: %+v %v", ref, ok)
	}
}
