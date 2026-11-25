package native

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func execResultAndRender(t *testing.T, tool tools.Tool, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, string) {
	t.Helper()
	if execution.CallID == "" {
		execution.CallID = "call_1"
	}
	res, err := tool.ExecuteResult(t.Context(), arguments, execution)
	if err != nil {
		t.Fatalf("ExecuteResult: %v", err)
	}
	out, err := tools.Render(res)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	return res, out
}

func TestTranscriptsResultV1AndV2(t *testing.T) {
	f := newRunsFixture(t)
	for i, id := range []string{"sub_00000001", "sub_00000002", "sub_00000003"} {
		f.addRun(t, id, runOwn, subagentRunDone, "alpha", "call_"+id, "x\n", time.Duration(i+1)*time.Minute)
	}
	f.addRun(t, "sub_00000004", runOther, subagentRunDone, "alpha", "call_4", "x\n", 4*time.Minute)
	// Add a corrupt manifest directory to trigger skipped:1.
	runsManifestDir := filepath.Join(f.storage, subagentManifestDir)
	if err := os.MkdirAll(runsManifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runsManifestDir, "sub_deadbeef.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The run another session's profile started is hidden: that profile's access refuses the caller.
	f.profiles.denied = map[string]bool{"other|dev/x": true}
	f.settings.MaxEntries = 2
	f.target.PersistRuns = false
	f.set()

	sessions := fakeSessions{"demo", "other"}

	nativeTool, err := NewTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	agentTool, err := NewAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tool := range map[string]tools.Tool{"NewTranscriptsTool": nativeTool, "NewAgentTranscriptsTool": agentTool} {
		if tool.ExecuteResult == nil {
			t.Fatalf("%s: ExecuteResult must be non-nil", name)
		}
	}

	execCtx := tools.ExecutionContext{CallID: "call_ts", SessionKey: runOwn, WorkspaceRoot: f.dir}

	// 1. Sessions listing under v1 and v2.
	sessNative, err := NewTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessAgent, err := NewAgentTranscriptsTool(f.settings, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	resV2, outV2 := execResultAndRender(t, sessNative, map[string]any{"path": "sessions"}, execCtx)
	_, outAgent := execResultAndRender(t, sessAgent, map[string]any{"path": "sessions"}, execCtx)
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("sessions v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, _, bodyV2 := assertAgentEnvelopeValid(t, outV2)
	if strings.Contains(hlV2, "summary") || strings.Contains(bodyV2, transcriptsLegendNoFile) || bodyV2 != "demo\nother" {
		t.Fatalf("sessions v2 = head %s body %q", hlV2, bodyV2)
	}

	// 2. Sub-agent runs with pagination next.limit and warn (nonpersistent_runs, hidden:1, skipped:1, truncated).
	args := map[string]any{"path": "dev/coder", "limit": float64(2)}
	resV2, outV2 = execResultAndRender(t, nativeTool, args, execCtx)
	_, outAgent = execResultAndRender(t, agentTool, args, execCtx)
	if !reflect.DeepEqual(resV2.Meta, tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}) || outV2 != outAgent {
		t.Fatalf("runs v2 mismatch: meta=%+v\nv2:\n%s\nagent:\n%s", resV2.Meta, outV2, outAgent)
	}
	hlV2, headV2, bodyV2 := assertAgentEnvelopeValid(t, outV2)
	nextMap, ok := headV2["next"].(map[string]any)
	if !ok || nextMap["cursor"] == "" || nextMap["limit"] != float64(2) {
		t.Fatalf("runs v2 next = %#v", headV2["next"])
	}
	wantWarn := []any{"nonpersistent_runs", "hidden:1", "truncated"}
	if fmt.Sprint(headV2["warn"]) != fmt.Sprint(wantWarn) {
		t.Fatalf("runs v2 warn = %#v, want %#v (head=%s)", headV2["warn"], wantWarn, hlV2)
	}

	// skipped:1 rendering parity between nativeTranscriptsOutput and agentTranscriptsOutput.
	skipPage := transcriptsPage{levelKind: "runs", skipped: 1, notes: []string{"this profile has no sub-agent storage"}}
	skipRes := (nativeTranscriptsOutput{}).render(execCtx, skipPage)
	skipV2Out, err := tools.Render(skipRes)
	if err != nil {
		t.Fatal(err)
	}
	skipAgentOut, err := tools.Render((agentTranscriptsOutput{}).render(execCtx, skipPage))
	if err != nil {
		t.Fatal(err)
	}
	if skipV2Out != skipAgentOut {
		t.Fatalf("skipped v2 vs agent mismatch:\nv2:\n%s\nagent:\n%s", skipV2Out, skipAgentOut)
	}
	_, skipHeadV2, _ := assertAgentEnvelopeValid(t, skipV2Out)
	if fmt.Sprint(skipHeadV2["warn"]) != "[skipped:1]" {
		t.Fatalf("skipped v2 warn = %#v", skipHeadV2["warn"])
	}
	if strings.Contains(bodyV2, transcriptsLegendNoFile) || strings.Contains(hlV2, "summary") {
		t.Fatalf("runs v2 should drop legend and summary: head=%s body=%q", hlV2, bodyV2)
	}

	// 3. Errors: invalid_path, too_many, profile_denied.
	smallScan := f.settings
	smallScan.ScanMaxEntries = 1
	smallScanNative, err := NewTranscriptsTool(smallScan, TranscriptFiles{}, uniqueProfiles{f.profiles}, sessions, nil)
	if err != nil {
		t.Fatal(err)
	}

	errCases := []struct {
		name     string
		tool     tools.Tool
		args     map[string]any
		wantCode string
		wantStat tools.Status
	}{
		{"invalid_path", nativeTool, map[string]any{"path": "bad:path"}, "invalid_path", tools.StatusInvalidInput},
		{"too_many", smallScanNative, map[string]any{"path": "dev/coder"}, "too_many", tools.StatusInvalidInput},
		{"profile_denied", nativeTool, map[string]any{"path": "other/dev/x"}, "profile_denied", tools.StatusForbidden},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			r2, o2 := execResultAndRender(t, tc.tool, tc.args, execCtx)
			wantMeta := tools.ToolMeta{V: 1, OK: false, Code: tc.wantCode, Status: tc.wantStat}
			if !reflect.DeepEqual(r2.Meta, wantMeta) {
				t.Fatalf("meta v2=%+v, want %+v", r2.Meta, wantMeta)
			}
			hl, h, b := assertAgentEnvelopeValid(t, o2)
			if b != "" || h["error"] != tc.wantCode || h["msg"] == "" {
				t.Fatalf("v2 = head %s body %q", hl, b)
			}
		})
	}

	// system_error path-leak exclusion on nativeTranscriptsOutput.fail under v2.
	leakFail := (nativeTranscriptsOutput{}).fail(execCtx, tools.StatusError, "list_failed", "The result could not be rendered",
		tools.Information{Key: "system_error", Value: filepath.Join(f.dir, "secret.json")},
		tools.Information{Key: "valid", Value: "sessions"},
	)
	leakV2, err := tools.Render(leakFail)
	if err != nil {
		t.Fatal(err)
	}
	hlLeak, hLeak, _ := assertAgentEnvelopeValid(t, leakV2)
	if _, hasSys := hLeak["system_error"]; hasSys || strings.Contains(hlLeak, f.dir) || hLeak["valid"] != "sessions" {
		t.Fatalf("system_error leaked or valid missing: %s", hlLeak)
	}

	// 4. NewAgentTranscriptsTool: defaultOwnRuns() == true, rejectRemote() == true, renders v2.
	if !(agentTranscriptsOutput{}).defaultOwnRuns() || !(agentTranscriptsOutput{}).rejectRemote() {
		t.Fatal("agentTranscriptsOutput must defaultOwnRuns and rejectRemote")
	}
	// Empty path on NewAgentTranscriptsTool lists caller's own runs instead of profiles_moved.
	resOwn, err := agentTool.ExecuteResult(t.Context(), map[string]any{}, tools.ExecutionContext{CallID: "ca", SessionKey: runOwn})
	if err != nil {
		t.Fatal(err)
	}
	if !resOwn.Meta.OK || resOwn.Meta.Status != tools.StatusOK {
		t.Fatalf("agent transcripts own runs = %+v", resOwn)
	}
	ownOut, err := tools.Render(resOwn)
	if err != nil {
		t.Fatal(err)
	}
	assertAgentEnvelopeValid(t, ownOut)
}

func TestDetectRemoteWireFormatAndRewriteRemoteV2(t *testing.T) {
	// 1. detectRemoteWireFormat cases.
	v1Standard := "{\"id\":\"r1\",\"status\":\"ok\",\"summary\":\"ok\"}\n\n--- INFORMATION ---\ncursor: c1\n\n--- CONTENT token=t1 encoding=utf8 ---\nhi\n--- END CONTENT token=t1 ---\n"
	if k, _, _ := detectRemoteWireFormat(v1Standard); k != wireV1 {
		t.Fatalf("standard v1 detected as %v, want wireV1", k)
	}

	v1EmptyID := "{\"id\":\"\",\"status\":\"ok\",\"summary\":\"ok\"}\n\n--- INFORMATION ---\ncursor: c1\n"
	if k, _, _ := detectRemoteWireFormat(v1EmptyID); k != wireV1 {
		t.Fatalf("empty-id v1 with INFORMATION detected as %v, want wireV1", k)
	}

	v2Simple := "{\"holds\":\"1-2\"}\n1.0 user | hi"
	if k, _, _ := detectRemoteWireFormat(v2Simple); k != wireV2 {
		t.Fatalf("v2 simple detected as %v, want wireV2", k)
	}

	// Historical v1 envelope quoted inside a v2 transcript detail body must classify as wireV2!
	v2QuotingV1 := "{\"span\":\"0-120/120\"}\n{\"id\":\"old_1\",\"status\":\"ok\",\"summary\":\"read\"}\n\n--- INFORMATION ---\nfile: x.go\n\n--- CONTENT token=t9 encoding=utf8 ---\npackage main\n--- END CONTENT token=t9 ---\n"
	if k, head, rest := detectRemoteWireFormat(v2QuotingV1); k != wireV2 || head["span"] == nil || !strings.Contains(rest, "--- INFORMATION ---") {
		t.Fatalf("v2 quoting historical v1 detected as %v (head=%v), want wireV2", k, head)
	}

	if k, _, _ := detectRemoteWireFormat("just plain text\n--- nothing ---"); k != wirePlain {
		t.Fatalf("plain text detected as %v, want wirePlain", k)
	}

	// 2. rewriteRemoteOutputForTool / rewriteRemoteV2 for transcripts v2.
	tsV2 := `{"next":{"cursor":"abc123","limit":25},"warn":["hidden:1"]}` + "\n" +
		"local:proj/main/dev/coder active - - - -\n" +
		"subagent:proj/main/dev/coder/sub_12345678 done 10B - c1 coder\n" +
		"local:proj/other\n" +
		"local:elsewhere/other stays verbatim\n" +
		"item | path local:proj/main/review/a | extra\n" +
		"/etc/passwd untouched\n" +
		"item | path /etc/passwd | ok"
	rewrittenTS := rewriteRemoteOutputForTool(tsV2, "peer", "proj", "transcripts", 0)
	hlTS, headTS, bodyTS := assertAgentEnvelopeValid(t, rewrittenTS)
	nextTS := headTS["next"].(map[string]any)
	if nextTS["cursor"] != "remote:peer/abc123" || nextTS["limit"] != float64(25) {
		t.Fatalf("transcripts v2 next = %s", hlTS)
	}
	for _, want := range []string{
		"remote:peer/main/dev/coder active",
		"remote:peer/subagent:main/dev/coder/sub_12345678 done",
		"remote:peer/other\n",
		"local:elsewhere/other stays verbatim",
		" | path remote:peer/main/review/a | extra",
		"/etc/passwd untouched",
		" | path /etc/passwd | ok",
	} {
		if !strings.Contains(bodyTS, want) {
			t.Fatalf("transcripts v2 rewrite missing %q in:\n%s", want, bodyTS)
		}
	}
	if strings.Contains(bodyTS, "remote:peer//etc") {
		t.Fatalf("non-selector path must not be prefixed:\n%s", bodyTS)
	}

	// contentMax on transcripts v2 sets cut:true and midCuts body.
	cutTS := rewriteRemoteOutputForTool(tsV2, "peer", "proj", "transcripts", 40)
	_, cutHeadTS, cutBodyTS := assertAgentEnvelopeValid(t, cutTS)
	if cutHeadTS["cut"] != true || !strings.Contains(cutBodyTS, "…+") || len(cutBodyTS) > 40 {
		t.Fatalf("transcripts v2 contentMax cut failed: head=%v body=%q", cutHeadTS, cutBodyTS)
	}

	// 3. rewriteRemoteOutputForTool / rewriteRemoteV2 for profile_transcript v2 (body untouched, the
	// head's profile address and cursor are made usable here).
	txV2 := `{"profile":"local:proj/main/dev/coder","holds":"1-5","next":{"cursor":"cur_9","role":"assistant","tool":"exec","search":"foo","context":2}}` + "\n" +
		"local:proj/main/dev/coder should stay verbatim\n" +
		"line | path local:proj/main/dev/coder | stay verbatim"
	rewrittenTX := rewriteRemoteOutputForTool(txV2, "peer", "proj", "profile_transcript", 0)
	hlTX, headTX, bodyTX := assertAgentEnvelopeValid(t, rewrittenTX)
	nextTX := headTX["next"].(map[string]any)
	if nextTX["cursor"] != "remote:peer/cur_9" || nextTX["role"] != "assistant" || nextTX["tool"] != "exec" || nextTX["search"] != "foo" || nextTX["context"] != float64(2) {
		t.Fatalf("transcript v2 next = %s", hlTX)
	}
	if headTX["profile"] != "remote:peer/main/dev/coder" {
		t.Fatalf("profile_transcript v2 profile = %s", hlTX)
	}
	if strings.Contains(bodyTX, "remote:peer/") {
		t.Fatalf("transcript v2 body must stay untouched:\n%s", bodyTX)
	}
	cutTX := rewriteRemoteOutputForTool(txV2, "peer", "proj", "profile_transcript", 35)
	_, cutHeadTX, cutBodyTX := assertAgentEnvelopeValid(t, cutTX)
	if cutHeadTX["cut"] != true || !strings.Contains(cutBodyTX, "…+") || len(cutBodyTX) > 35 {
		t.Fatalf("transcript v2 contentMax cut failed: head=%v body=%q", cutHeadTX, cutBodyTX)
	}
}

func TestRemoteReaderCrossVersionMatrixAndHooks(t *testing.T) {
	var handler func(w http.ResponseWriter, r *http.Request)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	entry := fmt.Sprintf(`{"kind":"remote","remote":{"url":%q,"workspace":"proj"}}`, server.URL)
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "peer.key.json")
	if err := os.WriteFile(keyPath, []byte(`{"kind":"remote_key","binding":"peer","token_env":"JAD_REMOTE_PEER"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAD_REMOTE_PEER", "test-remote-secret-0123456789abcdef")
	hub := remote.NewHub(nil)
	t.Cleanup(hub.Close)

	reader := remoteReader{
		names:     []string{"peer"},
		directory: hub.Directory(dir).Scoped(remote.Scope{Keys: map[string]remote.Key{"peer": {Name: "k", File: keyPath}}}),
	}

	serveOutput := func(out string) {
		handler = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"output": out})
		}
	}

	txSettings := ptTestSettings()
	txSettings.Remotes = []string{"peer"}
	txSettings.ResponseMaxBytes = 4096
	txTool, err := newProfileTranscriptTool(txSettings, TranscriptFiles{}, nil, reader, false)
	if err != nil {
		t.Fatal(err)
	}

	tsSettings := transcriptsTestSettings()
	tsSettings.Remotes = []string{"peer"}
	tsTool, err := newTranscriptsTool(tsSettings, TranscriptFiles{}, nil, nil, nil, reader, nativeTranscriptsOutput{})
	if err != nil {
		t.Fatal(err)
	}

	txArgs := map[string]any{"profile": "remote:peer/main/dev/coder"}
	tsArgs := map[string]any{"path": "remote:peer/main"}

	v1TSOK := "{\"id\":\"r2\",\"status\":\"ok\",\"summary\":\"1 run\"}\n\n--- INFORMATION ---\nhidden: 2 not readable\nskipped: 1 could not be read\ntruncated: true\ncursor: ts_v1\n\n--- CONTENT token=t2 encoding=utf8 ---\n" + transcriptsLegend + "\nrun sub_1 | done | path subagent:proj/main/dev/coder/sub_1\n--- END CONTENT token=t2 ---\n"
	v1Err := "{\"id\":\"re\",\"status\":\"not_found\",\"summary\":\"no such profile\"}\n\n--- INFORMATION ---\nerror_type: execution\nerror_code: no_such_profile\navailable: main\npath: /secret/host/path\n"

	// §8.3 fallback: Remote wireV1 -> Local v2
	v1TXCut := "{\"id\":\"r1c\",\"status\":\"ok\",\"summary\":\"step 1.1\"}\n\n--- INFORMATION ---\ntruncated: true\n\n--- CONTENT token=t1 encoding=utf8 ---\nhello…+10B…world\n--- END CONTENT token=t1 ---\n"
	serveOutput(v1TXCut)
	res, out := execResultAndRender(t, txTool, txArgs, tools.ExecutionContext{CallID: "c4"})
	hl, h, b := assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["cut"] != true || b != "hello…+10B…world" {
		t.Fatalf("v1->v2 tx cut: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	serveOutput(v1TSOK)
	res, out = execResultAndRender(t, tsTool, tsArgs, tools.ExecutionContext{CallID: "c5"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || strings.Contains(b, transcriptsLegend) || !strings.Contains(b, "remote:peer/subagent:main/dev/coder/sub_1") {
		t.Fatalf("v1->v2 ts: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}
	if nextMap, ok := h["next"].(map[string]any); !ok || nextMap["cursor"] != "remote:peer/ts_v1" {
		t.Fatalf("v1->v2 ts next = %s", hl)
	}
	if fmt.Sprint(h["warn"]) != "[hidden:2 skipped:1 truncated]" {
		t.Fatalf("v1->v2 ts warn = %#v", h["warn"])
	}

	serveOutput(v1Err)
	res, out = execResultAndRender(t, txTool, txArgs, tools.ExecutionContext{CallID: "c6"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !reflect.DeepEqual(res.Meta, tools.ToolMeta{V: 1, OK: false, Code: "no_such_profile", Status: tools.StatusNotFound}) || b != "" {
		t.Fatalf("v1->v2 err meta=%+v head=%s body=%q", res.Meta, hl, b)
	}
	if h["error"] != "no_such_profile" || h["available"] != "main" {
		t.Fatalf("v1->v2 err head=%s", hl)
	}
	if _, hasPath := h["path"]; hasPath || strings.Contains(hl, "/secret/host/path") {
		t.Fatalf("v1->v2 err leaked path: %s", hl)
	}

	// Case 3: Remote wireV2 + Local v2
	v2TXOK := "{\"holds\":\"1-3\",\"next\":{\"cursor\":\"c_v2\"}}\nlocal:proj/main/stay_verbatim"
	serveOutput(v2TXOK)
	res, out = execResultAndRender(t, txTool, txArgs, tools.ExecutionContext{CallID: "c7"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["next"].(map[string]any)["cursor"] != "remote:peer/c_v2" || b != "local:proj/main/stay_verbatim" {
		t.Fatalf("v2+v2 tx OK: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	// contentMax cut on v2+v2 transcript
	tinyTXSettings := txSettings
	tinyTXSettings.ResponseMaxBytes = 20
	tinyTXTool, err := newProfileTranscriptTool(tinyTXSettings, TranscriptFiles{}, nil, reader, false)
	if err != nil {
		t.Fatal(err)
	}
	v2TXLong := "{\"holds\":\"1-3\"}\n" + strings.Repeat("Z", 60)
	serveOutput(v2TXLong)
	res, out = execResultAndRender(t, tinyTXTool, txArgs, tools.ExecutionContext{CallID: "c7b"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["cut"] != true || !strings.Contains(b, "…+") || len(b) > 20 {
		t.Fatalf("v2+v2 tx cut: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	v2TSOK := "{\"next\":{\"cursor\":\"ts_v2\"}}\nlocal:proj/main/dev/coder done 5B - c1 coder"
	serveOutput(v2TSOK)
	res, out = execResultAndRender(t, tsTool, tsArgs, tools.ExecutionContext{CallID: "c8"})
	hl, h, b = assertAgentEnvelopeValid(t, out)
	if !res.Meta.OK || h["next"].(map[string]any)["cursor"] != "remote:peer/ts_v2" || !strings.HasPrefix(b, "remote:peer/main/dev/coder ") {
		t.Fatalf("v2+v2 ts OK: meta=%+v head=%s body=%q", res.Meta, hl, b)
	}

	v2Err := `{"error":"no_such_session","msg":"Remote session missing"}` + "\n"
	serveOutput(v2Err)
	res, out = execResultAndRender(t, txTool, txArgs, tools.ExecutionContext{CallID: "c9"})
	hl, h, _ = assertAgentEnvelopeValid(t, out)
	if !reflect.DeepEqual(res.Meta, tools.ToolMeta{V: 1, OK: false, Code: "no_such_session", Status: tools.StatusNotFound}) || h["error"] != "no_such_session" {
		t.Fatalf("v2+v2 err: res=%+v head=%s", res, hl)
	}

	// Remote wirePlain under local v2
	serveOutput("plain remote text")
	res, out = execResultAndRender(t, txTool, txArgs, tools.ExecutionContext{CallID: "cp"})
	if !res.Meta.OK || res.Meta.Status != tools.StatusOK || out != "{}\nplain remote text" {
		t.Fatalf("wirePlain: meta=%+v out=%q", res.Meta, out)
	}

	// Remote refusal and HTTP/transport error cases under both v1 and v2.
	disabledReader := reader
	disabledReader.names = nil
	disabledTool, err := newProfileTranscriptTool(txSettings, TranscriptFiles{}, nil, disabledReader, false)
	if err != nil {
		t.Fatal(err)
	}
	unknownReader := reader
	unknownReader.names = []string{"other"}
	unknownTool, err := newProfileTranscriptTool(txSettings, TranscriptFiles{}, nil, unknownReader, false)
	if err != nil {
		t.Fatal(err)
	}
	rDis, _ := execResultAndRender(t, disabledTool, txArgs, tools.ExecutionContext{CallID: "cd"})
	if rDis.Meta.OK || rDis.Meta.Code != "remote_disabled" || rDis.Meta.Status != tools.StatusForbidden {
		t.Fatalf("remote_disabled meta = %+v", rDis.Meta)
	}
	rUnk, _ := execResultAndRender(t, unknownTool, txArgs, tools.ExecutionContext{CallID: "cu"})
	if rUnk.Meta.OK || rUnk.Meta.Code != "unknown_remote" || rUnk.Meta.Status != tools.StatusInvalidInput {
		t.Fatalf("unknown_remote meta = %+v", rUnk.Meta)
	}
	handler = func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}
	rForb, _ := execResultAndRender(t, txTool, txArgs, tools.ExecutionContext{CallID: "cf"})
	if rForb.Meta.OK || rForb.Meta.Code != "remote_forbidden" || rForb.Meta.Status != tools.StatusForbidden {
		t.Fatalf("remote_forbidden meta = %+v", rForb.Meta)
	}

	server.Close()
	rUnreach, _ := execResultAndRender(t, txTool, txArgs, tools.ExecutionContext{CallID: "cur"})
	if rUnreach.Meta.OK || rUnreach.Meta.Code != "remote_unreachable" || rUnreach.Meta.Status != tools.StatusError {
		t.Fatalf("remote_unreachable meta = %+v", rUnreach.Meta)
	}

	// Catalog.DispatchCallWithMeta + WithToolEventHooks on transcript and transcripts under v1 and v2.
	hookDir := t.TempDir()
	hookScript := filepath.Join(hookDir, "post.sh")
	hookLog := filepath.Join(hookDir, "payload.json")
	if err := os.WriteFile(hookScript, []byte("#!/bin/sh\ncat > "+hookLog+"\nprintf 'hook-note\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hookSettings := sessionfs.HooksSettings{
		Enabled:        true,
		TimeoutMS:      5000,
		MaxOutputBytes: 4096,
		PostTool: []sessionfs.ToolEventHook{{
			Name:  "tx-post",
			Match: "*",
			Argv:  []string{hookScript},
		}},
	}
	localPath := filepath.Join(dir, "local.jsonl")
	writeTestTranscript(t, localPath, userLine("hello"), answerLine(1, 1, textItem("world")))
	localTX, err := NewProfileTranscriptTool(ptTestSettings(), TranscriptFiles{Messages: localPath}, nil)
	if err != nil {
		t.Fatal(err)
	}
	localTS, err := NewTranscriptsTool(transcriptsTestSettings(), TranscriptFiles{}, nil, fakeSessions{"demo"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		tool tools.Tool
		args string
	}{
		{"profile_transcript", localTX, `{}`},
		{"transcripts", localTS, `{"path":"sessions"}`},
	} {
		wrapped := WithToolEventHooks(tc.tool, hookSettings, dir)
		cat, err := tools.NewCatalog([]tools.Tool{wrapped})
		if err != nil {
			t.Fatal(err)
		}
		var argsMap map[string]any
		if err := json.Unmarshal([]byte(tc.args), &argsMap); err != nil {
			t.Fatal(err)
		}
		out, meta, err := tools.DispatchCallWithMeta(context.Background(), cat, tc.tool.Definition.Name, argsMap, tools.ExecutionContext{CallID: "hook_1", WorkspaceRoot: dir})
		if err != nil {
			t.Fatalf("%s DispatchCallWithMeta: %v", tc.name, err)
		}
		if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
			t.Fatalf("%s meta = %+v", tc.name, meta)
		}
		if !strings.Contains(string(out), "hook-note") {
			t.Fatalf("%s missing hook-note:\n%s", tc.name, out)
		}
		rawPayload, err := os.ReadFile(hookLog)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(rawPayload, &payload); err != nil {
			t.Fatal(err)
		}
		rm, ok := payload["result_meta"].(map[string]any)
		if !ok || rm["ok"] != true || rm["status"] != "ok" {
			t.Fatalf("%s hook result_meta = %#v", tc.name, payload["result_meta"])
		}
	}
}
