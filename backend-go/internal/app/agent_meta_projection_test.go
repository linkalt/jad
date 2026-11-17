package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
	"jad/backend-go/internal/webui"
)

func TestAppNormalizationConsumersShareAllowlistedProjectionWithoutLeaks(t *testing.T) {
	const storedAt = "2026-11-13T07:01:02.345Z"
	parsedTime, err := time.Parse(time.RFC3339Nano, storedAt)
	if err != nil {
		t.Fatal(err)
	}
	wantTime := parsedTime.Local().Format("3:04 PM")

	spec := catalogSpec()
	spec.ToolDefinitionPaths = []string{subagentSampleTool(t, "subagent.json")}
	spec.Native = map[string]any{
		"subagent": map[string]any{
			"agents": map[string]any{
				"explore": map[string]any{
					"instructions": "Explore child.",
					"description":  "Finds facts.",
				},
			},
		},
	}
	spec.Settings["persistence"] = map[string]any{
		"durability":        "process",
		"max_item_bytes":    1048576,
		"response_metadata": "full",
		"backup_turns":      5,
	}
	loaded, _ := layoutConfig(t, spec, map[string]string{})
	location, err := sessionfs.Resolve(loaded.Roots, "session-1")
	if err != nil {
		t.Fatal(err)
	}
	config, err := sessionfs.LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(config.MessagesPath), 0o755); err != nil {
		t.Fatal(err)
	}

	if config.NativeSubagent == nil || config.NativeSubagent.StorageDir == "" {
		t.Fatal("expected NativeSubagent StorageDir to be configured")
	}
	subagentDir := filepath.Join(config.NativeSubagent.StorageDir, "call-sub-1-01234567")
	if err := os.MkdirAll(subagentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	childTranscript := strings.Join([]string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"child task"}],"__agent_meta":{"stored_at":"` + storedAt + `","settings":{"version":1,"scope":"requested","model_ref":"SECRET_CHILD_REF","profile":"SECRET_CHILD_PROF","model_path":"/secret/child.json","modelid":"SECRET_CHILD_ID","provider":"SECRET_CHILD_PROV","app_version":"SECRET_CHILD_VER"},"ui":{"version":1,"turn_id":"turn-child","client_message_id":"cid-child","kind":"user"}}}`,
		`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp-child-1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"child answer"}]}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn-child"}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(subagentDir, "messages.jsonl"), []byte(childTranscript), 0o600); err != nil {
		t.Fatal(err)
	}

	backupUser := `{"type":"message","role":"user","content":[{"type":"input_text","text":"archived prompt"}],"__agent_meta":{"stored_at":"` + storedAt + `","settings":{"version":1,"scope":"requested","model_ref":"SECRET_HIST_REF","reasoning":{"effort":"none"},"mode":"plan","profile":"SECRET_HIST_PROF","model_path":"/secret/hist.json","modelid":"SECRET_HIST_ID","provider":"SECRET_HIST_PROV","app_version":"SECRET_HIST_VER","unknown_key":"SECRET_HIST_UNKNOWN"},"ui":{"version":1,"turn_id":"turn-hist","client_message_id":"cid-hist","kind":"user","extra":"SECRET_HIST_UI"}}}`
	backupResp := `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp-hist-1","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"archived reply"}]}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn-hist","client_message_id":"leak-cid","kind":"steer"}}}`
	if err := os.WriteFile(config.MessagesBackupPath, []byte(backupUser+"\n"+backupResp+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	liveUser := `{"type":"message","role":"user","content":[{"type":"input_text","text":"live prompt"}],"__agent_meta":{"stored_at":"` + storedAt + `","settings":{"version":1,"scope":"requested","model_ref":"SECRET_LIVE_REF","reasoning":{"effort":"high"},"mode":"normal","profile":"SECRET_LIVE_PROF","model_path":"/secret/live.json","modelid":"SECRET_LIVE_ID","provider":"SECRET_LIVE_PROV","app_version":"SECRET_LIVE_VER","unknown_key":"SECRET_LIVE_UNKNOWN"},"ui":{"version":1,"turn_id":"turn-live","client_message_id":"cid-live","kind":"plan_execute"}}}`
	liveSubResp := `{"type":"response.completed","session_turn":2,"session_step":1,"response":{"id":"resp-live-1","status":"completed","output":[{"type":"function_call","call_id":"call-sub-1","name":"subagent","arguments":"{\"agent\":\"explore\",\"task\":\"check\"}"}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn-live"}}}`
	liveSubOut := `{"type":"function_call_output","call_id":"call-sub-1","output":"{\"id\":\"call-sub-1\",\"status\":\"ok\",\"summary\":\"Agent explore finished\"}\n\n--- INFORMATION ---\nagent: explore\nrounds: 1\n\n--- CONTENT token=t encoding=utf8 ---\ndone\n--- END CONTENT token=t ---\n","__agent_meta":{"ui":{"version":1,"turn_id":"turn-tool-ignored"}}}`
	liveFinalResp := `{"type":"response.completed","session_turn":2,"session_step":2,"response":{"id":"resp-live-2","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"final answer"}]}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn-live"}}}`
	if err := os.WriteFile(config.MessagesPath, []byte(strings.Join([]string{liveUser, liveSubResp, liveSubOut, liveFinalResp}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	resolver, err := NewResolver(loaded.Roots, map[string]string{}, CatalogConfig{SnapshotTurns: 24, MaxPageTurns: 50})
	if err != nil {
		t.Fatal(err)
	}

	checkNoSecrets := func(label string, data []byte) {
		t.Helper()
		raw := string(data)
		for _, secret := range []string{
			"__agent_meta", "stored_at", "model_ref", "model_path", "modelid",
			"app_version", "unknown_key", "SECRET_", "leak-cid", "turn-tool-ignored",
		} {
			if strings.Contains(raw, secret) {
				t.Fatalf("%s leaked %q in %s", label, secret, raw)
			}
		}
	}

	// 1. Snapshot consumer (app/catalog.go -> readMessagePage -> NormalizeTranscript -> CapMessages/attachSubagentSnapshots)
	snapResp, err := resolver.ReadSessionSnapshot(context.Background(), "session-1", "", httpapi.SnapshotOptions{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	checkNoSecrets("snapshot", snapResp.Body)
	var snapshot struct {
		Messages []webui.Message `json:"messages"`
	}
	if err := json.Unmarshal(snapResp.Body, &snapshot); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Messages) != 2 {
		t.Fatalf("snapshot message count = %d, want 2", len(snapshot.Messages))
	}
	if snapMsgsJSON, err := json.Marshal(snapshot.Messages); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(snapMsgsJSON), "profile") || strings.Contains(string(snapMsgsJSON), "provider") {
		t.Fatalf("snapshot messages leaked profile/provider: %s", snapMsgsJSON)
	}
	if snapshot.Messages[0].Timestamp != wantTime ||
		snapshot.Messages[0].UI == nil || snapshot.Messages[0].UI.TurnID != "turn-live" || snapshot.Messages[0].UI.ClientMessageID != "cid-live" || snapshot.Messages[0].UI.Kind != "plan_execute" ||
		snapshot.Messages[0].Settings == nil || snapshot.Messages[0].Settings.Reasoning == nil || snapshot.Messages[0].Settings.Reasoning.Effort != "high" || snapshot.Messages[0].Settings.Mode != "normal" {
		t.Fatalf("snapshot user message = %+v", snapshot.Messages[0])
	}
	if snapshot.Messages[1].UI == nil || snapshot.Messages[1].UI.TurnID != "turn-live" || snapshot.Messages[1].UI.ClientMessageID != "" || snapshot.Messages[1].UI.Kind != "" {
		t.Fatalf("snapshot assistant message UI = %+v", snapshot.Messages[1].UI)
	}
	if len(snapshot.Messages[1].Parts) < 2 || snapshot.Messages[1].Parts[1].Subagent == nil || snapshot.Messages[1].Parts[1].Subagent.Steps != 1 {
		t.Fatalf("snapshot assistant subagent summary missing: %+v", snapshot.Messages[1].Parts)
	}

	// 2. History consumer (app/history.go -> ReadSessionHistory)
	histResp, err := resolver.ReadSessionHistory(context.Background(), "session-1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	checkNoSecrets("history", histResp.Body)
	var history struct {
		Messages []webui.Message `json:"messages"`
	}
	if err := json.Unmarshal(histResp.Body, &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Messages) != 2 {
		t.Fatalf("history message count = %d, want 2", len(history.Messages))
	}
	if histMsgsJSON, err := json.Marshal(history.Messages); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(histMsgsJSON), "profile") || strings.Contains(string(histMsgsJSON), "provider") {
		t.Fatalf("history messages leaked profile/provider: %s", histMsgsJSON)
	}
	if history.Messages[0].Timestamp != wantTime ||
		history.Messages[0].UI == nil || history.Messages[0].UI.TurnID != "turn-hist" || history.Messages[0].UI.ClientMessageID != "cid-hist" || history.Messages[0].UI.Kind != "user" ||
		history.Messages[0].Settings == nil || history.Messages[0].Settings.Reasoning == nil || history.Messages[0].Settings.Reasoning.Effort != "none" || history.Messages[0].Settings.Mode != "plan" {
		t.Fatalf("history user message = %+v", history.Messages[0])
	}
	if history.Messages[1].UI == nil || history.Messages[1].UI.TurnID != "turn-hist" || history.Messages[1].UI.ClientMessageID != "" || history.Messages[1].UI.Kind != "" {
		t.Fatalf("history assistant message UI = %+v", history.Messages[1].UI)
	}

	// 3. Single-message consumer (app/history.go -> ReadSessionMessage, both backup and live cursor paths)
	histMsgRaw, err := resolver.ReadSessionMessage(context.Background(), "session-1", "", history.Messages[0].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkNoSecrets("history single message", histMsgRaw)
	var histMsg webui.Message
	if err := json.Unmarshal(histMsgRaw, &histMsg); err != nil {
		t.Fatal(err)
	}
	if histMsg.UI == nil || histMsg.UI.TurnID != "turn-hist" || histMsg.Settings == nil || histMsg.Settings.Mode != "plan" {
		t.Fatalf("ReadSessionMessage(backup) = %+v", histMsg)
	}

	cursor := int64(0)
	liveMsgRaw, err := resolver.ReadSessionMessage(context.Background(), "session-1", "", snapshot.Messages[1].ID, &cursor)
	if err != nil {
		t.Fatal(err)
	}
	checkNoSecrets("live single message", liveMsgRaw)
	var liveMsg webui.Message
	if err := json.Unmarshal(liveMsgRaw, &liveMsg); err != nil {
		t.Fatal(err)
	}
	if liveMsg.UI == nil || liveMsg.UI.TurnID != "turn-live" {
		t.Fatalf("ReadSessionMessage(cursor) = %+v", liveMsg)
	}

	// 4. Subagent consumer (app/subagent_snapshot.go -> SubagentBuilder -> NormalizeTranscript)
	subJSON, err := resolver.ReadSubagentSnapshot(context.Background(), "session-1", "", "call-sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(subJSON), "child answer") {
		t.Fatalf("subagent snapshot missing child answer: %s", subJSON)
	}
	checkNoSecrets("subagent route", subJSON)

	// 5. Fork consumer (app/session_fork.go -> messageTurnCursor -> NormalizeTranscript)
	forked, err := resolver.ForkProfile(context.Background(), "session-1", "", httpapi.ForkRequest{
		Session:   "session-forked",
		MessageID: snapshot.Messages[0].ID,
		KeepTurn:  true,
	})
	if err != nil {
		t.Fatalf("ForkProfile error = %v", err)
	}
	if forked.Turns != 1 {
		t.Fatalf("forked turns = %d, want 1", forked.Turns)
	}
	// Ensure layouttest import isn't unused if unused; spec uses layouttest.Spec via layoutConfig.
	_ = layouttest.Spec{}
}
