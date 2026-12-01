package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

const runsRoute = remoteapi.Prefix + "/subagent_runs"

// startSubagentRun starts the explore sub-agent of demo/dev/coder through the remote API and
// returns its remote run id once it is done.
func startSubagentRun(t *testing.T, server *remoteServer, request string) string {
	t.Helper()
	status, body := server.call(t, http.MethodPost, remoteapi.Prefix+"/subagents", remoteTestSecret, map[string]any{
		"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "find the answer", "request_id": request})
	if status != http.StatusAccepted {
		t.Fatalf("start: %d %v", status, body)
	}
	id := body["id"].(string)
	if done := server.waitDone(t, id); done["state"] != "done" {
		t.Fatalf("outcome: %v", done)
	}
	return id
}

// runsQuery is the target of a run route: session demo, profile dev/coder.
const runsQuery = "session=demo&profile=dev/coder"

func listRuns(t *testing.T, server *remoteServer) (int, map[string]any) {
	t.Helper()
	return server.call(t, http.MethodGet, runsRoute+"?"+runsQuery, remoteTestSecret, nil)
}

// noHostPaths fails when text names a folder of this machine or a transcript file.
func noHostPaths(t *testing.T, what, text string, hosts ...string) {
	t.Helper()
	for _, host := range append([]string{"messages.jsonl", ".runs", "worktree_dir", "storage_dir", `"dir"`}, hosts...) {
		if host != "" && strings.Contains(text, host) {
			t.Fatalf("%s names %q:\n%s", what, host, text)
		}
	}
}

func runsOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	list, ok := body["runs"].([]any)
	if !ok {
		t.Fatalf("runs is %#v, want an array", body["runs"])
	}
	runs := make([]map[string]any, len(list))
	for i, item := range list {
		runs[i] = item.(map[string]any)
	}
	return runs
}

// A profile that keeps its runs (persist_runs, the default) lists them with their native id and the
// remote id this server minted, shows a summary and the transcript by either id, and names no folder
// of this machine anywhere.
func TestRemoteSubagentRunsOfAPersistingProfile(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	remoteID := startSubagentRun(t, server, "req-runs-00001")

	status, body := listRuns(t, server)
	if status != http.StatusOK || body["persisted"] != true || body["ephemeral_exposed"] != false {
		t.Fatalf("list: %d %v", status, body)
	}
	runs := runsOf(t, body)
	if len(runs) != 1 || runs[0]["remote_run_id"] != remoteID || runs[0]["agent"] != "explore" || runs[0]["status"] != "done" || runs[0]["started_at"] == nil || runs[0]["ended_at"] == nil {
		t.Fatalf("runs: %v", runs)
	}
	nativeID := runs[0]["id"].(string)
	if !strings.HasPrefix(nativeID, "sub_") {
		t.Fatalf("native id %q", nativeID)
	}
	raw, _ := json.Marshal(body)
	noHostPaths(t, "the list", string(raw), f.workspace)

	for _, id := range []string{nativeID, remoteID} {
		status, info := server.call(t, http.MethodGet, runsRoute+"/"+id+"?"+runsQuery, remoteTestSecret, nil)
		output, _ := info["output"].(string)
		if status != http.StatusOK || !strings.Contains(output, `"`+nativeID+`"`) || !strings.Contains(output, `status: "done"`) || !strings.Contains(output, `subagent profile: "explore"`) {
			t.Fatalf("inspect by %s: %d %v", id, status, info)
		}
		noHostPaths(t, "the summary", output, f.workspace)

		status, transcript := server.call(t, http.MethodGet, runsRoute+"/"+id+"/transcript?"+runsQuery, remoteTestSecret, nil)
		text, _ := transcript["output"].(string)
		if status != http.StatusOK || !strings.Contains(text, "find the answer") || !strings.Contains(text, "the answer is 42") {
			t.Fatalf("transcript by %s: %d %v", id, status, transcript)
		}
		noHostPaths(t, "the transcript", text, f.workspace)
	}

	// An id of no run, and a remote id of no run, are 404 no_run; the profile route is unchanged.
	for _, id := range []string{"sub_00000000", "rr_0000000000000000"} {
		if status, body := server.call(t, http.MethodGet, runsRoute+"/"+id+"?"+runsQuery, remoteTestSecret, nil); status != http.StatusNotFound || body["code"] != "no_run" {
			t.Fatalf("%s: %d %v", id, status, body)
		}
	}
	if status, body := server.call(t, http.MethodGet, remoteapi.Prefix+"/profile?"+runsQuery+"&subagent="+nativeID, remoteTestSecret, nil); status != http.StatusBadRequest {
		t.Fatalf("the profile route takes no run: %d %v", status, body)
	}
}

// A cursor continues one read of its own run only: another run's cursor, or one made for another
// profile, is refused before the tool is run, while a cursor of this run reaches the tool.
func TestRemoteSubagentRunTranscriptCursorMustBelongToTheRun(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	startSubagentRun(t, server, "req-runs-00002")
	_, runs := listRuns(t, server)
	nativeID := runsOf(t, runs)[0]["id"].(string)
	cursor := func(profile, run string) string {
		raw, _ := json.Marshal(map[string]any{"v": 1, "p": profile, "sa": run, "m": "list", "i": "stale", "bt": 2, "bp": 1})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	path := runsRoute + "/" + nativeID + "/transcript?" + runsQuery + "&cursor="
	for name, c := range map[string]string{
		"another run":     cursor("local:local/demo/dev/coder", "sub_00000042"),
		"another profile": cursor("local:local/demo/ops/other", nativeID),
		"another session": cursor("local:local/other/dev/coder", nativeID),
		"no run":          cursor("local:local/demo/dev/coder", ""),
		"not a cursor":    "not-a-cursor",
	} {
		status, body := server.call(t, http.MethodGet, path+url.QueryEscape(c), remoteTestSecret, nil)
		if status != http.StatusBadRequest || body["code"] != "invalid_cursor" {
			t.Fatalf("%s: %d %v", name, status, body)
		}
	}
	// The run's own cursor passes the check and reaches the tool, which finds the transcript changed.
	status, body := server.call(t, http.MethodGet, path+url.QueryEscape(cursor("local:local/demo/dev/coder", nativeID)), remoteTestSecret, nil)
	if output, _ := body["output"].(string); status != http.StatusOK || !strings.Contains(output, "cursor_stale") {
		t.Fatalf("own cursor: %d %v", status, body)
	}
}

// A profile that keeps no run on disk shows none while expose_ephemeral_runs is off (an empty list
// that says so, and 403 on a run), and shows them, summary and transcript included, after a reload
// that turns it on, and hides them again after one that turns it off, with the server running.
func TestRemoteSubagentRunsOfAnEphemeralProfileFollowTheLiveSetting(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts.", "__subagent_settings": map[string]any{"persist_runs": false}})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	remoteID := startSubagentRun(t, server, "req-runs-00003")

	hidden := func() {
		t.Helper()
		status, body := listRuns(t, server)
		if status != http.StatusOK || body["persisted"] != false || body["ephemeral_exposed"] != false || len(runsOf(t, body)) != 0 {
			t.Fatalf("hidden list: %d %v", status, body)
		}
		for _, path := range []string{runsRoute + "/" + remoteID + "?" + runsQuery, runsRoute + "/" + remoteID + "/transcript?" + runsQuery} {
			if status, body := server.call(t, http.MethodGet, path, remoteTestSecret, nil); status != http.StatusForbidden || body["code"] != "ephemeral_runs_hidden" {
				t.Fatalf("%s: %d %v", path, status, body)
			}
		}
	}
	hidden()

	settings := server.config.RemoteAPI
	settings.ExposeEphemeralRuns = true
	if err := server.service.ReconfigureRemoteAPI(settings); err != nil {
		t.Fatal(err)
	}
	status, body := listRuns(t, server)
	runs := runsOf(t, body)
	if status != http.StatusOK || body["persisted"] != false || body["ephemeral_exposed"] != true || len(runs) != 1 || runs[0]["remote_run_id"] != remoteID || runs[0]["status"] != "done" {
		t.Fatalf("exposed list: %d %v", status, body)
	}
	nativeID := runs[0]["id"].(string)
	for _, id := range []string{nativeID, remoteID} {
		if status, info := server.call(t, http.MethodGet, runsRoute+"/"+id+"?"+runsQuery, remoteTestSecret, nil); status != http.StatusOK || !strings.Contains(info["output"].(string), nativeID) {
			t.Fatalf("exposed inspect by %s: %d %v", id, status, info)
		}
		if status, transcript := server.call(t, http.MethodGet, runsRoute+"/"+id+"/transcript?"+runsQuery, remoteTestSecret, nil); status != http.StatusOK || !strings.Contains(transcript["output"].(string), "the answer is 42") {
			t.Fatalf("exposed transcript by %s: %d %v", id, status, transcript)
		}
	}

	settings.ExposeEphemeralRuns = false
	if err := server.service.ReconfigureRemoteAPI(settings); err != nil {
		t.Fatal(err)
	}
	hidden()
}

// The runs a shared storage directory holds are one profile's own: after a restart, the run of
// another session and the run of another profile that share the directory are neither listed nor
// found by id, summary or transcript, while the profile's own persisted run survives by its native
// id and by the remote id its manifest keeps.
func TestRemoteSubagentRunsSurviveARestartAndStayWithTheirProfile(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	first := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	remoteID := startSubagentRun(t, first, "req-runs-00004")
	_, listed := listRuns(t, first)
	nativeID := runsOf(t, listed)[0]["id"].(string)
	location, err := sessionfs.Resolve(f.config.Roots, "demo")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := sessionfs.LoadSessionSettings(location, "dev/coder", "")
	if err != nil || settings.NativeSubagent == nil {
		t.Fatalf("settings: %v", err)
	}
	storage, reference := settings.NativeSubagent.StorageDir, location.Reference
	first.service.Close()

	// Two foreign runs share the directory: another session's, and another profile's.
	foreign := map[string]string{"sub_0000f001": "other-session\x00dev/coder", "sub_0000f002": reference + "\x00ops/other"}
	for id, who := range foreign {
		dir := filepath.Join(storage, "run-"+id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		line := `{"type":"message","role":"user","content":"foreign secret of ` + id + `"}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "messages.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		manifest, _ := json.Marshal(map[string]any{"version": 1, "id": id, "owner": who, "agent": "explore", "state": "done", "started_at": "2026-02-19T10:00:00Z", "dir": dir})
		if err := os.WriteFile(filepath.Join(storage, ".runs", id+".json"), manifest, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	second := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	status, body := listRuns(t, second)
	runs := runsOf(t, body)
	if status != http.StatusOK || body["persisted"] != true || len(runs) != 1 || runs[0]["id"] != nativeID || runs[0]["status"] != "done" {
		t.Fatalf("list after the restart: %d %v", status, body)
	}
	if runs[0]["remote_run_id"] != remoteID {
		t.Fatalf("the remote id %s of the earlier process is not kept: %v", remoteID, runs[0])
	}
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), "sub_0000f00") {
		t.Fatalf("the list names a foreign run: %s", raw)
	}
	if status, info := second.call(t, http.MethodGet, runsRoute+"/"+nativeID+"?"+runsQuery, remoteTestSecret, nil); status != http.StatusOK || !strings.Contains(info["output"].(string), nativeID) {
		t.Fatalf("inspect after the restart: %d %v", status, info)
	}
	if status, transcript := second.call(t, http.MethodGet, runsRoute+"/"+nativeID+"/transcript?"+runsQuery, remoteTestSecret, nil); status != http.StatusOK || !strings.Contains(transcript["output"].(string), "the answer is 42") {
		t.Fatalf("transcript after the restart: %d %v", status, transcript)
	}
	if status, info := second.call(t, http.MethodGet, runsRoute+"/"+remoteID+"?"+runsQuery, remoteTestSecret, nil); status != http.StatusOK || !strings.Contains(info["output"].(string), nativeID) {
		t.Fatalf("the earlier remote id: %d %v", status, info)
	}
	for id := range foreign {
		for _, path := range []string{runsRoute + "/" + id + "?" + runsQuery, runsRoute + "/" + id + "/transcript?" + runsQuery} {
			status, body := second.call(t, http.MethodGet, path, remoteTestSecret, nil)
			raw, _ := json.Marshal(body)
			if status != http.StatusNotFound || body["code"] != "no_run" || strings.Contains(string(raw), "foreign secret") {
				t.Fatalf("%s: %d %s", path, status, raw)
			}
		}
	}
}

// What a token may not reach is told before anything of the runs is: a profile outside its globs, a
// session of another workspace and a profile that does not exist answer alike for every route, and a
// token without the action is refused.
func TestRemoteSubagentRunsAuthorizationComesBeforeAnythingOfTheRuns(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts.", "__subagent_settings": map[string]any{"persist_runs": false}})
	narrow := tokenRow("narrow", "narrow_SECRET_0123456789abcdef0123456789", `"profiles":["demo/review/*"],"actions":["profile","transcripts"]`)
	profileOnly := tokenRow("profile", "profile_SECRET_0123456789abcdef0123456789", `"profiles":["*/*/*"],"actions":["profile"]`)
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant), narrow, profileOnly))
	startSubagentRun(t, server, "req-runs-00005")
	tail := []string{"", "/sub_00000001", "/sub_00000001/transcript"}
	answer := func(secret, query, suffix string) (int, string, string) {
		status, body := server.call(t, http.MethodGet, runsRoute+suffix+"?"+query, secret, nil)
		code, _ := body["code"].(string)
		raw, _ := json.Marshal(body)
		return status, code, string(raw)
	}
	for _, suffix := range tail {
		// The profile exists, its runs are hidden, but this token does not reach it: the same as a profile that is not there.
		status, code, raw := answer("narrow_SECRET_0123456789abcdef0123456789", "session=demo&profile=dev/coder", suffix)
		missingStatus, missingCode, missingRaw := answer("narrow_SECRET_0123456789abcdef0123456789", "session=demo&profile=ops/never", suffix)
		if status != http.StatusNotFound || code != "unknown_target" || status != missingStatus || code != missingCode || raw != missingRaw {
			t.Fatalf("%q outside the globs: %d %s, a missing profile: %d %s", suffix, status, raw, missingStatus, missingRaw)
		}
		if status, code, _ := answer(remoteTestSecret, "session=other:demo&profile=dev/coder", suffix); status != http.StatusNotFound || code != "no_session" {
			t.Fatalf("%q another workspace: %d %s", suffix, status, code)
		}
	}
	// A token that reaches the profile gets the hidden answer; the one without the action is refused.
	if status, code, _ := answer("narrow_SECRET_0123456789abcdef0123456789", "session=demo&profile=review/a", ""); status != http.StatusNotFound || code != "unknown_target" {
		t.Fatalf("a profile of the session the token reaches but that does not exist: %d %s", status, code)
	}
	if status, code, _ := answer("profile_SECRET_0123456789abcdef0123456789", runsQuery, "/sub_00000001/transcript"); status != http.StatusForbidden || code != "forbidden" {
		t.Fatalf("a token without the transcripts action: %d %s", status, code)
	}
	if status, code, _ := answer("profile_SECRET_0123456789abcdef0123456789", runsQuery, "/sub_00000001"); status != http.StatusForbidden || code != "ephemeral_runs_hidden" {
		t.Fatalf("a token that reaches the profile: %d %s", status, code)
	}
}

// expose_ephemeral_runs reaches the server through remoteRuntime.options, so a reload moves it with
// the other limits.
func TestRemoteRuntimeOptionsCarryExposeEphemeralRuns(t *testing.T) {
	rt := &remoteRuntime{}
	for _, expose := range []bool{true, false} {
		options := rt.options(sessionfs.RemoteAPISettings{ExposeEphemeralRuns: expose}, nil)
		if options.ExposeEphemeralRuns != expose {
			t.Fatalf("expose_ephemeral_runs %v became %v", expose, options.ExposeEphemeralRuns)
		}
	}
}

// allowCaller admits every caller of profile_info: the test is about what crosses the wire.
type allowCaller struct{}

func (allowCaller) CheckProfileCaller(context.Context, tools.ExecutionContext) error { return nil }

// Two servers: a client JAD reads a sub-agent run of the server's profile through profile_info and
// profile_transcript, by the native id and by the remote id (and by the ref_transcript the start
// gave), pages through the run's transcript with the wrapped cursor, and sees no path of the server.
func TestRemoteClientReadsASubagentRunOfAPeerProfile(t *testing.T) {
	server, f := e2eServer(t)
	status, started := server.call(t, http.MethodPost, remoteapi.Prefix+"/subagents", e2eToken, map[string]any{
		"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "find the answer", "request_id": "req-runs-00006"})
	if status != http.StatusAccepted {
		t.Fatalf("start: %d %v", status, started)
	}
	remoteID := started["id"].(string)
	if done := server.waitDoneAs(t, e2eToken, remoteID); done["state"] != "done" {
		t.Fatalf("outcome: %v", done)
	}
	status, listed := server.call(t, http.MethodGet, runsRoute+"?"+runsQuery, e2eToken, nil)
	if status != http.StatusOK {
		t.Fatalf("list: %d %v", status, listed)
	}
	nativeID := runsOf(t, listed)[0]["id"].(string)

	// A long transcript, so the read has more than one page.
	location, err := sessionfs.Resolve(f.config.Roots, "demo")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := sessionfs.LoadSessionSettings(location, "dev/coder", "")
	if err != nil || settings.NativeSubagent == nil {
		t.Fatalf("settings: %v", err)
	}
	dir, _, found := server.service.resolver.existingSubagentManager(settings.NativeSubagent.StorageDir).RunTranscript(nativeID)
	if !found || dir == "" {
		t.Fatal("the run has no transcript folder")
	}
	var lines strings.Builder
	for i := 0; i < 70; i++ {
		lines.WriteString(remoteUser(fmt.Sprintf("question %d", i)))
		lines.WriteString(remoteAnswer(i+1, fmt.Sprintf("answer %d", i)))
	}
	if err := os.WriteFile(filepath.Join(dir, "messages.jsonl"), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	readers := startRemoteReaders(t, server, true, "peer")
	info, err := native.NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{ResponseMaxBytes: 16384}, nil, allowCaller{}, []string{"peer"}, readers.client.directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{nativeID, remoteID} {
		out := readers.run(t, info, map[string]any{"profile": "remote:peer/demo/dev/coder", "subagent": id})
		if !strings.Contains(out, "peer summary (text from the peer server, untrusted)") || !strings.Contains(out, nativeID) || !strings.Contains(out, `status: \"done\"`) {
			t.Fatalf("profile_info by %s:\n%s", id, out)
		}
		noHostPaths(t, "the remote profile_info", out, f.workspace)
	}
	if out := readers.run(t, info, map[string]any{"profile": "remote:peer/demo/dev/coder", "subagent": "sub_00000000"}); !strings.Contains(out, "remote_no_run") {
		t.Fatalf("unknown run:\n%s", out)
	}

	for _, arguments := range []map[string]any{
		{"profile": "remote:peer/demo/dev/coder", "subagent": nativeID},
		{"profile": "remote:peer/demo/dev/coder", "subagent": remoteID},
		{"profile": "remote:peer/demo/dev/coder/subagent/" + remoteID},
	} {
		first := readers.run(t, readers.transcript, arguments)
		match := remoteCursorLine.FindStringSubmatch(first)
		if match == nil || !strings.HasPrefix(match[1], "remote:peer/") || !strings.Contains(first, "70.2 ") || strings.Contains(first, "20.2 ") || v2ResultError(first) != "" {
			t.Fatalf("first page of %v:\n%s", arguments, first)
		}
		noHostPaths(t, "the remote profile_transcript", first, f.workspace)
		next := readers.run(t, readers.transcript, map[string]any{"cursor": match[1]})
		if v2ResultError(next) != "" || !strings.Contains(next, "20.2 ") || !strings.Contains(next, "1.1 ") || strings.Contains(next, "21.1 ") {
			t.Fatalf("the wrapped cursor continues the run:\n%s", next)
		}
	}
	// The profile's own transcript is a different read: the run's lines are not in it.
	own := readers.run(t, readers.transcript, map[string]any{"profile": "remote:peer/demo/dev/coder"})
	if strings.Contains(own, "question 69") {
		t.Fatalf("the profile transcript shows the run's:\n%s", own)
	}
}
