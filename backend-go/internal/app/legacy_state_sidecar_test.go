package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// A session written before the state-context feature was removed can still hold its sidecar,
// staging/statecontext.jsonl, beside messages.jsonl. These tests put a valid old block there
// and check that a resumed run never sends it, and that runs, compaction, reset and front
// compaction leave its bytes as they were.

const legacySidecarMarker = "LEGACY-SIDECAR-MARKER-7f3c"

// legacySidecarLine is one valid version-1 block of the removed sidecar format, placed after
// the given number of history items.
func legacySidecarLine(after int) []byte {
	return []byte(fmt.Sprintf(`{"schema_version":1,"generated_at":"2026-10-03T07:17:47.793Z","trigger":"session_start","text":"STATE CONTEXT SNAPSHOT %s","role":"developer","after":%d}`+"\n", legacySidecarMarker, after))
}

// writeLegacySidecar puts the block at the former default path in the staging directory and
// returns that path and the bytes written.
func writeLegacySidecar(t *testing.T, stagingDir string, after int) (string, []byte) {
	t.Helper()
	path := filepath.Join(stagingDir, "statecontext.jsonl")
	data := legacySidecarLine(after)
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data
}

func requireLegacySidecar(t *testing.T, path string, want []byte, after string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("legacy sidecar after %s = %q, %v; want it unchanged", after, got, err)
	}
}

func runFixtureSession(t *testing.T, f *runFixture) sessionfs.SessionConfig {
	t.Helper()
	location, err := sessionfs.Resolve(f.config.Roots, "local:one")
	if err != nil {
		t.Fatal(err)
	}
	sessionConfig, err := sessionfs.LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return sessionConfig
}

func TestResumeIgnoresALegacyStateSidecar(t *testing.T) {
	f := newRunFixture(t, nil, nil)
	var mu sync.Mutex
	var bodies []string
	f.onProviderBody = func(body []byte) {
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
	}
	session := runFixtureSession(t, f)
	history := strings.Join([]string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"prior question 41"}]}`,
		`{"type":"response.completed","response":{"id":"resp_prior","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"prior answer 42"}]}]}}`,
	}, "\n") + "\n"
	if err := os.MkdirAll(filepath.Dir(session.MessagesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session.MessagesPath, []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar, sidecarBytes := writeLegacySidecar(t, session.StagingDir, 2)

	f.run("next question 43")

	mu.Lock()
	sent := append([]string(nil), bodies...)
	mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(sent))
	}
	for _, want := range []string{"prior question 41", "prior answer 42", "next question 43"} {
		if !strings.Contains(sent[0], want) {
			t.Fatalf("the resumed request lacks %q: %s", want, sent[0])
		}
	}
	if strings.Contains(sent[0], legacySidecarMarker) || strings.Contains(sent[0], "STATE CONTEXT SNAPSHOT") {
		t.Fatalf("the resumed request carries the legacy sidecar: %s", sent[0])
	}
	transcript, err := os.ReadFile(session.MessagesPath)
	if err != nil || !strings.HasPrefix(string(transcript), history) || len(transcript) == len(history) ||
		!strings.Contains(string(transcript), "next question 43") {
		t.Fatalf("messages.jsonl after the resumed run = %q, %v; want the old history as an unchanged prefix of the new turn", transcript, err)
	}
	if strings.Contains(string(transcript), legacySidecarMarker) {
		t.Fatalf("messages.jsonl took in the legacy sidecar: %s", transcript)
	}
	requireLegacySidecar(t, sidecar, sidecarBytes, "a resumed run")
}

func TestFreshRunWritesNoStateSidecar(t *testing.T) {
	f := newRunFixture(t, nil, nil)
	f.run("hello")
	session := runFixtureSession(t, f)
	if transcript, err := os.ReadFile(session.MessagesPath); err != nil || !strings.Contains(string(transcript), "hello") {
		t.Fatalf("messages.jsonl after the run = %q, %v", transcript, err)
	}
	if _, err := os.Stat(filepath.Join(session.StagingDir, "statecontext.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("a fresh run wrote a state sidecar: %v", err)
	}
}

func TestCompactAndResetLeaveALegacyStateSidecarAlone(t *testing.T) {
	config, _ := layoutConfig(t, maintenanceSpec(map[string]any{
		"compaction":  map[string]any{"keepbatch": map[string]any{"turn": map[string]any{"type": "assistant_final", "keep": 1}}},
		"persistence": map[string]any{"durability": "process", "max_item_bytes": 1048576, "response_metadata": "full"},
	}, ""), map[string]string{"JAD_API_TOKEN": integrationAPIToken})
	location, err := sessionfs.Resolve(config.Roots, "local:one")
	if err != nil {
		t.Fatal(err)
	}
	session, err := sessionfs.LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(session.MessagesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := strings.Join([]string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"old context"}]}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"old answer"}]}]}}`,
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"latest context"}]}`,
		`{"type":"response.completed","response":{"id":"resp_2","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"latest answer"}]}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(session.MessagesPath, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar, sidecarBytes := writeLegacySidecar(t, session.StagingDir, 4)
	cursorCache := filepath.Join(session.StagingDir, "cursor-cache.json")
	if err := os.WriteFile(cursorCache, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	api := httptest.NewServer(service.Handler)
	defer api.Close()

	compact := postEmptyMutation(t, api.URL+"/api/sessions/local:one/compact", integrationAPIToken)
	if body := readMutationResponse(t, compact); compact.StatusCode != http.StatusOK || !strings.Contains(body, `"compacted":true`) {
		t.Fatalf("compact status=%d body=%s", compact.StatusCode, body)
	}
	compactionCache := filepath.Join(session.StagingDir, "compaction-cache.json")
	if _, err := os.Stat(compactionCache); err != nil {
		t.Fatalf("compaction cache missing: %v", err)
	}
	if got, err := os.ReadFile(cursorCache); err == nil && string(got) == "stale" {
		t.Fatalf("compaction left the stale cursor cache")
	}
	requireLegacySidecar(t, sidecar, sidecarBytes, "compaction")

	reset := postEmptyMutation(t, api.URL+"/api/sessions/local:one/reset", integrationAPIToken)
	if body := readMutationResponse(t, reset); reset.StatusCode != http.StatusOK || !strings.Contains(body, `"reset":true`) {
		t.Fatalf("reset status=%d body=%s", reset.StatusCode, body)
	}
	if _, err := os.Stat(compactionCache); !os.IsNotExist(err) {
		t.Fatalf("reset left the compaction cache: %v", err)
	}
	if contents, err := os.ReadFile(session.MessagesPath); err != nil || len(contents) != 0 {
		t.Fatalf("messages after reset = %q, err=%v", contents, err)
	}
	requireLegacySidecar(t, sidecar, sidecarBytes, "reset")
}

// The removed front-compaction clamp rewrote a block placed after history it cut away; the
// block here sits after all three items, so that clamp would have moved it to after 1.
func TestFrontCompactLeavesALegacyStateSidecarAlone(t *testing.T) {
	service, sessionDir := newFrontCompactService(t, `{"enabled":true,"delete_mode":"permanent"}`)
	defer service.Close()
	api := httptest.NewServer(service.Handler)
	defer api.Close()

	keep := `{"type":"message","role":"user","content":[{"type":"input_text","text":"keep"}]}`
	target := `{"type":"message","role":"user","content":[{"type":"input_text","text":"trim from here"}]}`
	tail := `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"removed answer"}]}]}}`
	messagesPath := filepath.Join(sessionDir, "messages.jsonl")
	if err := os.WriteFile(messagesPath, []byte(keep+"\n"+target+"\n"+tail+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(sessionDir, "staging")
	sidecar, sidecarBytes := writeLegacySidecar(t, staging, 3)
	cursorCache := filepath.Join(staging, "cursor-cache.json")
	if err := os.WriteFile(cursorCache, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	response, err := http.DefaultClient.Do(frontCompactRequest(t, api.URL, integrationAPIToken, "session-user-o"+fmt.Sprint(len(keep)+1)))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("front-compact status=%d body=%s", response.StatusCode, body)
	}
	var result struct {
		FrontCompaction struct {
			DeleteMode string `json:"delete_mode"`
		} `json:"front_compaction"`
	}
	if err := json.Unmarshal(body, &result); err != nil || result.FrontCompaction.DeleteMode != "permanent" {
		t.Fatalf("front-compaction response = %s, %v", body, err)
	}
	if current, err := os.ReadFile(messagesPath); err != nil || string(current) != keep+"\n" {
		t.Fatalf("active transcript = %q err=%v", current, err)
	}
	if _, err := os.Stat(cursorCache); !os.IsNotExist(err) {
		t.Fatalf("front compaction left the cursor cache: %v", err)
	}
	requireLegacySidecar(t, sidecar, sidecarBytes, "front compaction")
}
