package app

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// disabledKeepbatchSettings turns compaction.keepbatch off beside non-zero tools and turn.keep,
// which are then ignored: nothing is kept.
func disabledKeepbatchSettings(compaction map[string]any) map[string]any {
	compaction["keepbatch"] = map[string]any{"enabled": false, "tools": 2, "turn": map[string]any{"type": "assistant_final", "keep": 3}}
	return map[string]any{"max_tool_rounds": 1, "compaction": compaction}
}

func assertNoCompactionCacheFiles(t *testing.T, messagesPath string) {
	t.Helper()
	cache := filepath.Join(filepath.Dir(messagesPath), "staging", "compaction-cache.json")
	for _, path := range []string{cache, cache + ".backup"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: err=%v, want it absent", filepath.Base(path), err)
		}
	}
}

// A manual compaction with keepbatch disabled keeps no turn and writes no compaction cache; a
// cache a compaction before left is removed, the backup and the usage totals are kept, and
// the next run starts from an empty history.
func TestManualCompactionWithKeepbatchDisabledWritesNoCompactionCache(t *testing.T) {
	provider := &recordingProvider{}
	api, messagesPath := startHookRunService(t, disabledKeepbatchSettings(map[string]any{"backup_mode": "replace"}), nil, provider, &lockedBuffer{})
	staging := filepath.Join(filepath.Dir(messagesPath), "staging")
	cache := filepath.Join(staging, "compaction-cache.json")
	stale := `{"schema_version":1,"source_sha256":"` + strings.Repeat("0", 64) + `","items":[{"type":"message","role":"user","content":[{"type":"input_text","text":"stale retained turn"}]}],"assistant_final_items":[],"active_tail":[],"reset_latest_response_usage":true}`
	for _, path := range []string{cache, cache + ".backup"} {
		if err := os.MkdirAll(staging, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(stale), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := hookSessionUsage(t, api.URL)

	response := postEmptyMutation(t, api.URL+"/api/sessions/local:one/compact", integrationAPIToken)
	body := readMutationResponse(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, `"compacted":true`) || !strings.Contains(body, `"retained_items":0`) {
		t.Fatalf("compact status=%d body=%s", response.StatusCode, body)
	}
	assertNoCompactionCacheFiles(t, messagesPath)
	if got := readTranscript(t, messagesPath); got != "" {
		t.Fatalf("transcript after compaction = %q, want empty", got)
	}
	backup := readTranscript(t, filepath.Join(filepath.Dir(messagesPath), "messages.backup.jsonl"))
	if backup != preCompactTranscript {
		t.Fatalf("backup = %q, want the transcript before compaction", backup)
	}
	if _, err := os.Stat(filepath.Join(staging, "usage-cache.json.baseline")); err != nil {
		t.Fatalf("usage baseline: %v", err)
	}
	after := hookSessionUsage(t, api.URL)
	if after.CompletedResponses != before.CompletedResponses || inputOf(after) != inputOf(before) {
		t.Fatalf("usage after compaction = %+v, want the totals before: %+v", after, before)
	}

	if body := postHookRun(t, api.URL, "next question"); !strings.Contains(body, "event: completed") {
		t.Fatalf("the run after compaction did not complete:\n%s", body)
	}
	requests := provider.requests()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	sent := string(requests[0]["input"])
	if strings.Contains(sent, "old context") || strings.Contains(sent, "latest context") || strings.Contains(sent, "stale retained turn") || !strings.Contains(sent, "next question") {
		t.Fatalf("the run after compaction sent %s, want only the new question", sent)
	}
	assertNoCompactionCacheFiles(t, messagesPath)
	if final := hookSessionUsage(t, api.URL); final.CompletedResponses != after.CompletedResponses+1 {
		t.Fatalf("usage after the next run = %+v, want one more response than %+v", final, after)
	}
}

// The run's automatic compaction takes keepbatch.enabled from the session too: it keeps no
// turn, so no compaction cache is written.
func TestAutomaticCompactionWithKeepbatchDisabledWritesNoCompactionCache(t *testing.T) {
	provider := &recordingProvider{}
	settings := disabledKeepbatchSettings(map[string]any{"auto_enabled": true, "trigger_tokens": 1, "backup_mode": "replace"})
	api, messagesPath := startHookRunService(t, settings, nil, provider, &lockedBuffer{})

	if body := postHookRun(t, api.URL, "continue"); !strings.Contains(body, "event: completed") {
		t.Fatalf("the run did not complete:\n%s", body)
	}
	if got := readTranscript(t, messagesPath); got != "" {
		t.Fatalf("transcript after the automatic compaction = %q, want empty", got)
	}
	assertNoCompactionCacheFiles(t, messagesPath)
	if _, err := os.Stat(filepath.Join(filepath.Dir(messagesPath), "messages.backup.jsonl")); err != nil {
		t.Fatalf("compaction backup: %v", err)
	}
}
