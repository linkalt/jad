package native

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/tools"
)

func assertAgentTranscriptsParityForArgs(t *testing.T, arguments string, execution tools.ExecutionContext, nativeOut, agentOut string) {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
		t.Fatal(err)
	}
	path, _ := parsed["path"].(string)
	cursor, _ := parsed["cursor"].(string)
	native := parseNativeResult(t, nativeOut)
	if native.status != "ok" && native.info["error_code"] == "profiles_moved" && path == "" && cursor == "" {
		// DD21: path:"" lists caller's own runs in agent mode rather than profiles_moved.
		headLine, head, _ := assertAgentEnvelopeValid(t, agentOut)
		if _, hasErr := head["error"]; hasErr {
			t.Fatalf("DD21 default own-runs failed in agent mode: %s", headLine)
		}
		return
	}
	assertAgentTranscriptsParity(t, execution, nativeOut, agentOut)
	if _, hasLimit := parsed["limit"]; native.status == "ok" && native.info["cursor"] != "" {
		_, head, _ := assertAgentEnvelopeValid(t, agentOut)
		nextMap := head["next"].(map[string]any)
		_, gotLimit := nextMap["limit"]
		if gotLimit != hasLimit {
			t.Fatalf("next.limit presence = %v, want %v (args: %s, head: %v)", gotLimit, hasLimit, arguments, head)
		}
	}
}

func assertAgentTranscriptsParity(t *testing.T, execution tools.ExecutionContext, nativeOut, agentOut string) {
	t.Helper()
	native := parseNativeResult(t, nativeOut)
	headLine, head, agentBody := assertAgentEnvelopeValid(t, agentOut)

	if native.status != "ok" {
		if agentBody != "" {
			t.Fatalf("agent transcripts error must have empty body, got %q (head: %s)", agentBody, headLine)
		}
		if got, _ := head["error"].(string); got != native.info["error_code"] {
			t.Fatalf("agent error = %q, want %q (head: %s)", got, native.info["error_code"], headLine)
		}
		if got, _ := head["msg"].(string); got != native.summary {
			t.Fatalf("agent msg = %q, want %q (head: %s)", got, native.summary, headLine)
		}
		for _, forbidden := range []string{"error_type", "error_code", "system_error"} {
			if _, exists := head[forbidden]; exists {
				t.Fatalf("agent error head must not contain %q: %s", forbidden, headLine)
			}
		}
		for key, want := range native.info {
			if !agentTranscriptsFailInfoAllowlist[key] || filepath.IsAbs(want) {
				continue
			}
			if got, _ := head[key].(string); got != want {
				t.Fatalf("agent error head[%q] = %q, want %q (head: %s)", key, got, want, headLine)
			}
		}
		if execution.WorkspaceRoot != "" && strings.Contains(headLine, execution.WorkspaceRoot) {
			t.Fatalf("agent error head leaked WorkspaceRoot %q: %s", execution.WorkspaceRoot, headLine)
		}
		return
	}

	if _, hasErr := head["error"]; hasErr {
		t.Fatalf("agent output failed when native succeeded: %s", headLine)
	}

	// Extract native item selectors/IDs in order from native content lines.
	var wantKeys []string
	var isSessions bool
	if native.body != "" {
		nativeLines := strings.Split(native.body, "\n")
		if nativeLines[0] != transcriptsLegend && nativeLines[0] != transcriptsLegendNoFile {
			t.Fatalf("unexpected native legend line: %q", nativeLines[0])
		}
		for _, line := range nativeLines[1:] {
			_, rest, ok := strings.Cut(line, "| path ")
			if !ok {
				t.Fatalf("native line missing '| path ': %q", line)
			}
			sel, _, _ := strings.Cut(rest, " ")
			if strings.HasPrefix(line, "session ") {
				isSessions = true
				wantKeys = append(wantKeys, strings.TrimPrefix(sel, "session:"))
			} else {
				wantKeys = append(wantKeys, sel)
			}
		}
	}

	var agentLines []string
	if agentBody != "" {
		agentLines = strings.Split(agentBody, "\n")
	}
	if len(agentLines) != len(wantKeys) {
		t.Fatalf("agent line count = %d, native item count = %d\nagent:\n%s\nnative:\n%s", len(agentLines), len(wantKeys), agentBody, native.body)
	}
	for i, want := range wantKeys {
		got := agentLines[i]
		if !isSessions {
			got, _, _ = strings.Cut(agentLines[i], " ")
		}
		if got != want {
			t.Fatalf("item[%d] key = %q, want %q (agent line: %q)", i, got, want, agentLines[i])
		}
	}

	// Check next / warn against native info.
	var warn []string
	if rawWarn, hasWarn := head["warn"].([]any); hasWarn {
		for _, item := range rawWarn {
			if code, ok := item.(string); ok {
				warn = append(warn, code)
			}
		}
	}
	if wantCursor := native.info["cursor"]; wantCursor != "" {
		nextMap, ok := head["next"].(map[string]any)
		if !ok || nextMap["cursor"] != wantCursor {
			t.Fatalf("agent head next = %#v, want cursor %q (head: %s)", head["next"], wantCursor, headLine)
		}
		if !slices.Contains(warn, "truncated") {
			t.Fatalf("agent head warn %v missing truncated (head: %s)", warn, headLine)
		}
	} else {
		if _, hasNext := head["next"]; hasNext {
			t.Fatalf("agent head unexpected next: %s", headLine)
		}
		if slices.Contains(warn, "truncated") {
			t.Fatalf("agent head unexpected truncated in warn: %s", headLine)
		}
	}
	if hiddenInfo := native.info["hidden"]; hiddenInfo != "" {
		countStr, _, _ := strings.Cut(hiddenInfo, " ")
		if !slices.Contains(warn, "hidden:"+countStr) {
			t.Fatalf("agent head warn %v missing hidden:%s", warn, countStr)
		}
	}
	if skippedInfo := native.info["skipped"]; skippedInfo != "" {
		countStr, _, _ := strings.Cut(skippedInfo, " ")
		if !slices.Contains(warn, "skipped:"+countStr) {
			t.Fatalf("agent head warn %v missing skipped:%s", warn, countStr)
		}
	}
	if strings.Contains(nativeOut, "note: persist_runs is off") {
		if !slices.Contains(warn, "nonpersistent_runs") {
			t.Fatalf("agent head warn %v missing nonpersistent_runs", warn)
		}
	}
}

func runAgentTranscripts(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) (string, map[string]any, string) {
	t.Helper()
	out := callTranscripts(t, tool, arguments, execution)
	return assertAgentEnvelopeValid(t, out)
}

func TestAgentTranscriptsRunColumnsAndAllSizeKinds(t *testing.T) {
	f := newRunsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	// 1. bytes (19B), agent with spaces, call set.
	f.addRun(t, "sub_11111111", runOwn, subagentRunDone, "my agent", "call_1", `{"type":"message"}`+"\n", 10*time.Minute)
	// 2. bytes (0B), empty agent -> "-".
	f.addRun(t, "sub_12121212", runOwn, subagentRunDone, "", "call_1b", "", 11*time.Minute)
	zeroDir := filepath.Join(f.storage, "call_1b-0a1b2c3d")
	if err := os.MkdirAll(zeroDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(zeroDir, "messages.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	zeroWhen := now.Add(-11 * time.Minute)
	_ = os.Chtimes(filepath.Join(zeroDir, "messages.jsonl"), zeroWhen, zeroWhen)
	if err := newSubagentStore(f.storage, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_12121212",
		Owner:     runOwn,
		Agent:     "",
		State:     subagentRunDone,
		StartedAt: zeroWhen.Add(-time.Minute),
		EndedAt:   zeroWhen,
		Dir:       zeroDir,
	}); err != nil {
		t.Fatal(err)
	}
	// 3. running without dir -> "-" size, "-" call.
	f.addRun(t, "sub_22222222", runOwn, subagentRunRunning, "planner", "", "", 5*time.Minute)
	// 4. queued with dir but no messages.jsonl -> "-" size.
	queuedDir := filepath.Join(f.storage, "call_3-0a1b2c3d")
	if err := os.MkdirAll(queuedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := newSubagentStore(f.storage, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_33333333",
		Owner:     runOwn,
		Agent:     "queued-agent",
		State:     subagentRunQueued,
		StartedAt: now.Add(-4 * time.Minute),
		Dir:       queuedDir,
	}); err != nil {
		t.Fatal(err)
	}
	// 5. finished without dir -> "missing", "-" call.
	f.addRun(t, "sub_44444444", runOwn, subagentRunFailed, "designer", "", "", 20*time.Minute)
	// 6. N26: finished WITH dir but no messages.jsonl -> "missing", call_4b.
	missingDir := filepath.Join(f.storage, "call_4b-0a1b2c3d")
	if err := os.MkdirAll(missingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := newSubagentStore(f.storage, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_4b4b4b4b",
		Owner:     runOwn,
		Agent:     "designer",
		State:     subagentRunDone,
		StartedAt: now.Add(-22 * time.Minute),
		EndedAt:   now.Add(-21 * time.Minute),
		Dir:       missingDir,
	}); err != nil {
		t.Fatal(err)
	}
	// 7. unreadable (messages.jsonl is a directory).
	badDir := filepath.Join(f.storage, "call_5-0a1b2c3d")
	if err := os.MkdirAll(filepath.Join(badDir, "messages.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := newSubagentStore(f.storage, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_55555555",
		Owner:     runOwn,
		Agent:     "reviewer",
		State:     subagentRunStopped,
		StartedAt: now.Add(-30 * time.Minute),
		EndedAt:   now.Add(-29 * time.Minute),
		Dir:       badDir,
	}); err != nil {
		t.Fatal(err)
	}

	tool, err := newAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	headLine, _, body := runAgentTranscripts(t, tool, `{"path":"profile:dev/coder"}`, tools.ExecutionContext{CallID: "c", SessionKey: runOwn})
	if headLine != "{}" {
		t.Fatalf("expected {} head, got %s", headLine)
	}
	lines := strings.Split(body, "\n")
	if len(lines) != 7 {
		t.Fatalf("expected 7 lines, got %d:\n%s", len(lines), body)
	}

	// Verify exact columns (<selector> <state> <size> <active> <call> <agent>) and newest-first order.
	wantOrder := []struct {
		selector string
		state    string
		size     string
		call     string
		agent    string
	}{
		{"subagent:sub_33333333", "queued", "-", "call_3", "queued-agent"},
		{"subagent:sub_22222222", "running", "-", "-", "planner"},
		{"subagent:sub_11111111", "done", "19B", "call_1", "my agent"},
		{"subagent:sub_12121212", "done", "0B", "call_1b", "-"},
		{"subagent:sub_44444444", "failed", "missing", "-", "designer"},
		{"subagent:sub_4b4b4b4b", "done", "missing", "call_4b", "designer"},
		{"subagent:sub_55555555", "stopped", "unreadable", "call_5", "reviewer"},
	}
	for i, w := range wantOrder {
		fields := strings.SplitN(lines[i], " ", 6)
		if len(fields) != 6 {
			t.Fatalf("line[%d] does not have 6 space-separated fields: %q", i, lines[i])
		}
		if fields[0] != w.selector || fields[1] != w.state || fields[2] != w.size || fields[4] != w.call || fields[5] != w.agent {
			t.Errorf("line[%d] = %q, want selector=%s state=%s size=%s call=%s agent=%s", i, lines[i], w.selector, w.state, w.size, w.call, w.agent)
		}
		if _, err := time.Parse(time.RFC3339, fields[3]); err != nil {
			t.Errorf("line[%d] active %q is not RFC3339: %v", i, fields[3], err)
		}
	}
}

func TestAgentTranscriptsSessionsLinesAndDroppedNotes(t *testing.T) {
	f := newListFixture(t)
	f.settings.AllowOtherSessions = false
	tool, err := newAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, fakeSessions{"demo", "elsewhere"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	headLine, _, body := runAgentTranscripts(t, tool, `{"path":"sessions"}`, tools.ExecutionContext{CallID: "c", SessionKey: listCaller})
	if headLine != "{}" || body != "demo" {
		t.Fatalf("sessions allow_other_sessions=false: head=%s body=%q", headLine, body)
	}

	f.settings.AllowOtherSessions = true
	f.settings.MaxEntries = 2
	tool, err = newAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, fakeSessions{"alpha", "beta", "gamma"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	headLine, head, body := runAgentTranscripts(t, tool, `{"path":"sessions","limit":2}`, tools.ExecutionContext{CallID: "c", SessionKey: listCaller})
	if body != "alpha\nbeta" {
		t.Fatalf("sessions page 1 body = %q", body)
	}
	nextMap := head["next"].(map[string]any)
	if nextMap["limit"] != float64(2) || nextMap["cursor"] == "" {
		t.Fatalf("sessions next = %#v, head=%s", nextMap, headLine)
	}
	nextJSON, _ := json.Marshal(nextMap)
	headLine2, head2, body2 := runAgentTranscripts(t, tool, string(nextJSON), tools.ExecutionContext{CallID: "c", SessionKey: listCaller})
	if headLine2 != "{}" || len(head2) != 0 || body2 != "gamma" {
		t.Fatalf("sessions page 2: head=%s body=%q", headLine2, body2)
	}
}

func TestAgentTranscriptsHeadNextAndWarnCodes(t *testing.T) {
	f := newRunsFixture(t)
	for i, id := range []string{"sub_00000001", "sub_00000002", "sub_00000003", "sub_00000004"} {
		f.addRun(t, id, runOwn, subagentRunDone, "alpha", "call_"+id, "x\n", time.Duration(i+1)*time.Minute)
	}
	f.addRun(t, "sub_00000005", runOther, subagentRunDone, "alpha", "call_5", "x\n", 5*time.Minute)
	f.addRun(t, "sub_00000006", runOwn, subagentRunFailed, "beta", "call_6", "x\n", 6*time.Minute)

	f.settings.AllowOtherSessions = false
	f.settings.MaxEntries = 2
	f.target.PersistRuns = false
	f.set()

	tool, err := newAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Page 1 without explicit limit: next has no limit key; warn has nonpersistent_runs, hidden:1, truncated.
	headLine, head, body := runAgentTranscripts(t, tool, `{"path":"profile:dev/coder","filters":["alp*"],"status":"done"}`, tools.ExecutionContext{CallID: "c", SessionKey: runOwn})
	nextMap := head["next"].(map[string]any)
	if _, hasLimit := nextMap["limit"]; hasLimit {
		t.Fatalf("next must omit limit when request gave none: %s", headLine)
	}
	wantWarn := []any{"nonpersistent_runs", "hidden:1", "truncated"}
	if fmt.Sprint(head["warn"]) != fmt.Sprint(wantWarn) {
		t.Fatalf("page 1 warn = %#v, want %#v", head["warn"], wantWarn)
	}
	var seen []string
	for _, line := range strings.Split(body, "\n") {
		sel, _, _ := strings.Cut(line, " ")
		seen = append(seen, sel)
	}

	// Page 2 with explicit limit: next not present (final page), truncated absent.
	nextArgs, _ := json.Marshal(map[string]any{"cursor": nextMap["cursor"], "limit": 2})
	headLine2, head2, body2 := runAgentTranscripts(t, tool, string(nextArgs), tools.ExecutionContext{CallID: "c", SessionKey: runOwn})
	if _, hasNext := head2["next"]; hasNext {
		t.Fatalf("final page should omit next: %s", headLine2)
	}
	wantWarn2 := []any{"nonpersistent_runs", "hidden:1"}
	if fmt.Sprint(head2["warn"]) != fmt.Sprint(wantWarn2) {
		t.Fatalf("page 2 warn = %#v, want %#v", head2["warn"], wantWarn2)
	}
	for _, line := range strings.Split(body2, "\n") {
		sel, _, _ := strings.Cut(line, " ")
		seen = append(seen, sel)
	}
	if len(seen) != 4 {
		t.Fatalf("filtered paginated selectors = %v, want 4", seen)
	}

	// Verify skipped:<n> unit rendering and dropped "no sub-agent storage" note.
	renderedRes := (agentTranscriptsOutput{}).render(tools.ExecutionContext{CallID: "c"}, transcriptsPage{
		levelKind: "runs",
		skipped:   3,
		notes:     []string{"this profile has no sub-agent storage"},
	})
	rendered, err := tools.Render(tools.ResultFormatV2, "c", renderedRes)
	if err != nil {
		t.Fatal(err)
	}
	hl, h, b := assertAgentEnvelopeValid(t, rendered)
	if b != "" || fmt.Sprint(h["warn"]) != "[skipped:3]" {
		t.Fatalf("skipped render = head %s body %q", hl, b)
	}
}

func TestAgentTranscriptsDefaultOwnRunsAndRoundTrip(t *testing.T) {
	f := newRunsFixture(t)
	f.addRun(t, "sub_aaaaaaaa", runOwn, subagentRunDone, "researcher", "call_1", userLine("own child")+"\n"+answerLine(1, 1, textItem("own answer"))+"\n", time.Minute)
	f.addRun(t, "sub_bbbbbbbb", runOwn, subagentRunFailed, "planner", "call_2", userLine("failed child")+"\n"+answerLine(1, 1, textItem("failed answer"))+"\n", 2*time.Minute)

	other := f.profiles.targets["demo|dev/reviewer"]
	other.SubagentDir = filepath.Join(f.dir, "storage-reviewer", ".subagents")
	other.PersistRuns = true
	f.profiles.targets["demo|dev/reviewer"] = other
	f.profiles.targets["|dev/reviewer"] = other
	otherDir := filepath.Join(other.SubagentDir, "call_rev-0a1b2c3d")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestTranscript(t, filepath.Join(otherDir, "messages.jsonl"), userLine("reviewer child"), answerLine(1, 1, textItem("reviewer answer")))
	if err := newSubagentStore(other.SubagentDir, nil).write(subagentManifest{
		Version:   subagentManifestVersion,
		ID:        "sub_cccccccc",
		Owner:     "demo\x00dev/reviewer",
		Agent:     "rev",
		State:     subagentRunDone,
		StartedAt: time.Now().UTC().Add(-time.Minute),
		EndedAt:   time.Now().UTC(),
		Dir:       otherDir,
	}); err != nil {
		t.Fatal(err)
	}

	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: f.storage, Keep: 10})
	profilesPort := uniqueProfiles{f.profiles}
	listTool, err := newAgentTranscriptsTool(f.settings, TranscriptFiles{}, profilesPort, nil, manager)
	if err != nil {
		t.Fatal(err)
	}
	readTool, err := newAgentTranscriptTool(transcriptTestSettings(), TranscriptFiles{}, profilesPort, manager)
	if err != nil {
		t.Fatal(err)
	}
	execCtx := tools.ExecutionContext{CallID: "c", SessionKey: runOwn}

	// DD21: {} and {"path":""} list own runs; {"status":"done"} filters own runs.
	_, _, bodyEmpty := runAgentTranscripts(t, listTool, `{}`, execCtx)
	_, _, bodyEmptyPath := runAgentTranscripts(t, listTool, `{"path":""}`, execCtx)
	if bodyEmpty != bodyEmptyPath || !strings.Contains(bodyEmpty, "subagent:sub_aaaaaaaa") || !strings.Contains(bodyEmpty, "subagent:sub_bbbbbbbb") {
		t.Fatalf("DD21 default own runs mismatch: empty=%q emptyPath=%q", bodyEmpty, bodyEmptyPath)
	}
	_, _, bodyFiltered := runAgentTranscripts(t, listTool, `{"status":"done"}`, execCtx)
	if !strings.Contains(bodyFiltered, "subagent:sub_aaaaaaaa") || strings.Contains(bodyFiltered, "subagent:sub_bbbbbbbb") {
		t.Fatalf("DD21 status filter on default own runs = %q", bodyFiltered)
	}

	// DD21: session:<id> still returns profiles_moved.
	_, headMoved, bodyMoved := runAgentTranscripts(t, listTool, `{"path":"session:demo"}`, execCtx)
	if bodyMoved != "" || headMoved["error"] != "profiles_moved" {
		t.Fatalf("session:demo expected profiles_moved, got %#v body=%q", headMoved, bodyMoved)
	}

	// N22 round-trip: every selector listed by agent transcripts (own runs AND another profile target)
	// is accepted and read by agent transcript over the same ports.
	_, _, bodyOther := runAgentTranscripts(t, listTool, `{"path":"profile:dev/reviewer"}`, execCtx)
	for _, listBody := range []string{bodyEmpty, bodyOther} {
		for _, line := range strings.Split(listBody, "\n") {
			selector, _, _ := strings.Cut(line, " ")
			hl, h, readBody := runAgentTranscript(t, readTool, map[string]any{"path": selector}, execCtx)
			if _, hasErr := h["error"]; hasErr || readBody == "" {
				t.Fatalf("round-trip read failed for %q: head=%s body=%q", selector, hl, readBody)
			}
		}
	}
}

func TestAgentTranscriptsRejectsRemoteBeforeExecuteRemote(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer server.Close()

	dir := t.TempDir()
	entry := fmt.Sprintf(`{"kind":"remote","remote":{"url":%q,"workspace":"proj"}}`, server.URL)
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := remote.NewHub(nil)
	defer hub.Close()

	settings := transcriptsTestSettings()
	settings.AllowRemote = true
	settings.Remotes = []string{"peer"}
	tool, err := newTranscriptsTool(settings, TranscriptFiles{}, nil, nil, nil,
		remoteReader{allow: true, names: []string{"peer"}, directory: hub.Directory(dir)},
		agentTranscriptsOutput{})
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range []string{
		`{"path":"remote:peer/profile:main/dev/coder"}`,
		`{"cursor":"remote:peer/abc123"}`,
	} {
		hl, h, body := runAgentTranscripts(t, tool, args, tools.ExecutionContext{CallID: "c"})
		if body != "" || h["error"] != "remote_unavailable_in_exec" || h["use"] != "extension.transcripts" {
			t.Fatalf("%s: got head=%s body=%q", args, hl, body)
		}
	}
	if hits != 0 {
		t.Fatalf("remote server was hit %d times, want 0", hits)
	}
}

func TestAgentTranscriptsErrorAllowlistAndStripsPaths(t *testing.T) {
	f := newRunsFixture(t)
	f.addRun(t, "sub_00000001", runOwn, subagentRunDone, "a", "call_1", "x\n", time.Minute)
	f.addRun(t, "sub_00000002", runOwn, subagentRunDone, "b", "call_2", "x\n", 2*time.Minute)

	execCtx := tools.ExecutionContext{CallID: "c", SessionKey: runOwn, WorkspaceRoot: f.dir}
	tool, err := newAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// invalid_path preserves valid.
	hl, h, body := runAgentTranscripts(t, tool, `{"path":"bad:path"}`, execCtx)
	if body != "" || h["error"] != "invalid_path" || h["valid"] != transcriptsKinds {
		t.Fatalf("invalid_path: head=%s body=%q", hl, body)
	}

	// no_such_profile preserves available without paths.
	hl, h, body = runAgentTranscripts(t, tool, `{"path":"profile:dev/nobody"}`, execCtx)
	if body != "" || h["error"] != "no_such_profile" || h["available"] == "" || strings.Contains(hl, f.dir) {
		t.Fatalf("no_such_profile: head=%s body=%q", hl, body)
	}

	// too_many preserves matched and scan_max_entries.
	smallScan := f.settings
	smallScan.ScanMaxEntries = 1
	smallTool, err := newAgentTranscriptsTool(smallScan, TranscriptFiles{}, uniqueProfiles{f.profiles}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	hl, h, body = runAgentTranscripts(t, smallTool, `{"path":"profile:dev/coder"}`, execCtx)
	if body != "" || h["error"] != "too_many" || h["matched"] != "2" || h["scan_max_entries"] != "1" {
		t.Fatalf("too_many: head=%s body=%q", hl, body)
	}

	// N23: system_error (list_failed) is excluded (even when non-absolute), and absolute paths on allowlisted keys are dropped.
	failRes := (agentTranscriptsOutput{}).fail(execCtx, tools.StatusError, "list_failed", "The result could not be rendered",
		tools.Information{Key: "system_error", Value: "encode failed: unsupported value"},
		tools.Information{Key: "available", Value: filepath.Join(f.dir, "leaked")},
		tools.Information{Key: "valid", Value: "sessions"},
	)
	out, err := tools.Render(tools.ResultFormatV2, execCtx.CallID, failRes)
	if err != nil {
		t.Fatal(err)
	}
	hl, h, body = assertAgentEnvelopeValid(t, out)
	if body != "" || h["error"] != "list_failed" || strings.Contains(hl, f.dir) {
		t.Fatalf("list_failed leaked path: %s", hl)
	}
	if _, hasSys := h["system_error"]; hasSys {
		t.Fatalf("system_error must be excluded: %s", hl)
	}
	if _, hasAvail := h["available"]; hasAvail {
		t.Fatalf("absolute path in available must be dropped: %s", hl)
	}
	if h["valid"] != "sessions" {
		t.Fatalf("valid should be preserved: %s", hl)
	}
}

func TestAgentTranscriptsFailSitesParity(t *testing.T) {
	settings := transcriptsTestSettings()
	settings.AllowOtherSessions, settings.AllowOtherProfiles = false, false
	nativeTool, err := NewTranscriptsTool(settings, TranscriptFiles{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	agentTool, err := newAgentTranscriptsTool(settings, TranscriptFiles{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	execution := tools.ExecutionContext{CallID: "c1", SessionKey: "demo\x00dev/coder"}
	cursor := encodeTranscriptsCursor(transcriptsCursor{Level: "sessions"})
	for _, args := range []string{
		`{"path":"subagent:sub_00000000"}`,
		`{"path":"sessions","status":"done"}`,
		`{"cursor":"!!"}`,
		`{"cursor":"` + cursor + `","path":"sessions"}`,
		`{"cursor":"` + cursor + `","filters":["a"]}`,
		`{"path":"session:elsewhere"}`,
		`{"path":"profile:elsewhere/dev/x"}`,
		`{"path":"profile:dev/other"}`,
	} {
		nativeOut := callTranscripts(t, nativeTool, args, execution)
		agentOut := callTranscripts(t, agentTool, args, execution)
		assertAgentTranscriptsParityForArgs(t, args, execution, nativeOut, agentOut)
	}

	settings.AllowChildren = false
	nativeChild, _ := NewTranscriptsTool(settings, TranscriptFiles{}, nil, nil, nil)
	agentChild, _ := newAgentTranscriptsTool(settings, TranscriptFiles{}, nil, nil, nil)
	childExec := tools.ExecutionContext{CallID: "c1", SessionKey: "demo\x00dev/coder", AgentDepth: 1}
	nativeOut := callTranscripts(t, nativeChild, `{}`, childExec)
	agentOut := callTranscripts(t, agentChild, `{}`, childExec)
	assertAgentTranscriptsParity(t, childExec, nativeOut, agentOut)
}
