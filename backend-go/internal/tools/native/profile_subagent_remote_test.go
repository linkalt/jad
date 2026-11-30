package native

import (
	"net/http"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/tools"
)

const (
	remoteRunProfile = "remote:peer/main/review/reviewer"
	remoteRunWire    = "local:w/main/review/reviewer"
)

// remoteRunTranscriptTool is profile_transcript over a real peer whose run read answers canned.
func remoteRunTranscriptTool(t *testing.T, f *ptFixture, p *peer) tools.Tool {
	t.Helper()
	hub := remote.NewHub(func(name string) string {
		if name == "JAD_REMOTE_PEER" {
			return remoteSecret
		}
		return ""
	})
	t.Cleanup(hub.Close)
	f.settings.Remotes = []string{"peer"}
	tool, err := newProfileTranscriptTool(f.settings, TranscriptFiles{}, nil, remoteReader{names: []string{"peer"}, directory: p.directory(hub)}, false)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

// remoteRunCursor is the cursor the peer's profile_transcript makes for the next page of a run.
func remoteRunCursor(profile, run string) string {
	return encodeProfileTranscriptCursor(profileTranscriptCursor{Version: 1, Profile: profile, Subagent: run, Mode: ptModeList, Identity: "x", BeforeTurn: 2, BeforePart: 1})
}

// A remote profile with subagent is read through the peer's run route with the same selectors: the
// peer's cursor comes back wrapped, and the wrapped cursor alone reads the next page of that run.
func TestProfileTranscriptRemoteSubagentReadsThroughTheRunRoute(t *testing.T) {
	f := newPTFixture(t)
	p := startPeer(t, peerGrant)
	inner := remoteRunCursor(remoteRunWire, "sub_0123abcd")
	p.backend.runTranscript = `{"profile":"` + remoteRunWire + `","subagent":"sub_0123abcd","next":{"cursor":"` + inner + `"}}` + "\n1.1 user | run text"
	tool := remoteRunTranscriptTool(t, f, p)

	out := f.callWith(tool, f.exec, map[string]any{"profile": remoteRunProfile, "subagent": "sub_0123abcd", "part": []any{"user"}, "source": "default"})
	if out.errorCode() != "" || !strings.Contains(out.body, "run text") {
		t.Fatalf("first page: %v %q", out.head, out.body)
	}
	next, _ := out.head["next"].(map[string]any)
	if next["cursor"] != "remote:peer/"+inner {
		t.Fatalf("the peer's cursor is wrapped: %v", out.head)
	}
	if out.head["profile"] != remoteRunProfile {
		t.Fatalf("the profile is the remote one: %v", out.head["profile"])
	}
	if len(p.backend.runTranscripts) != 1 {
		t.Fatalf("peer run reads %#v", p.backend.runTranscripts)
	}
	first := p.backend.runTranscripts[0]
	if first.ID != "sub_0123abcd" || first.Profile != "review/reviewer" || first.Session != "main" {
		t.Fatalf("first request %#v", first)
	}
	if _, has := first.Arguments["profile"]; has || first.Arguments["source"] != "default" || len(first.Arguments["part"].([]any)) != 1 {
		t.Fatalf("the selectors go over; the profile and run are in the path: %#v", first.Arguments)
	}
	if len(p.backend.infos) != 0 {
		t.Fatalf("a run read took the profile route: %#v", p.backend.infos)
	}

	// The wrapped cursor alone continues the run: its profile and run id come from the cursor.
	again := f.callWith(tool, f.exec, map[string]any{"cursor": "remote:peer/" + inner})
	if again.errorCode() != "" || len(p.backend.runTranscripts) != 2 {
		t.Fatalf("second page: %v %d", again.head, len(p.backend.runTranscripts))
	}
	second := p.backend.runTranscripts[1]
	if second.ID != "sub_0123abcd" || second.Profile != "review/reviewer" || second.Session != "main" || len(second.Arguments) != 1 || second.Arguments["cursor"] != inner {
		t.Fatalf("second request %#v", second)
	}
}

// The ref_transcript of a remote run, remote:<binding>/<session>/<profile>/subagent/<remote run id>,
// reads that run; naming a different run in subagent as well is a conflict.
func TestProfileTranscriptRemoteSubagentReadsTheRefTranscriptOfARun(t *testing.T) {
	f := newPTFixture(t)
	p := startPeer(t, peerGrant)
	p.backend.runTranscript = "1.1 user | from the ref"
	tool := remoteRunTranscriptTool(t, f, p)
	out := f.callWith(tool, f.exec, map[string]any{"profile": remoteRunProfile + "/subagent/rr_0123456789abcdef"})
	if out.errorCode() != "" || !strings.Contains(out.body, "from the ref") {
		t.Fatalf("ref read: %v %q", out.head, out.body)
	}
	if len(p.backend.runTranscripts) != 1 || p.backend.runTranscripts[0].ID != "rr_0123456789abcdef" || p.backend.runTranscripts[0].Profile != "review/reviewer" {
		t.Fatalf("peer requests %#v", p.backend.runTranscripts)
	}
	// The same run named twice is one read; two runs are a conflict that reaches no peer.
	if out := f.callWith(tool, f.exec, map[string]any{"profile": remoteRunProfile + "/subagent/rr_0123456789abcdef", "subagent": "rr_0123456789abcdef"}); out.errorCode() != "" {
		t.Fatalf("same run twice: %v", out.head)
	}
	if out := f.callWith(tool, f.exec, map[string]any{"profile": remoteRunProfile + "/subagent/rr_0123456789abcdef", "subagent": "sub_0123abcd"}); out.errorCode() != "conflicting_selectors" {
		t.Fatalf("two runs: %v", out.head)
	}
	if len(p.backend.runTranscripts) != 2 {
		t.Fatalf("a conflict reached the peer: %d reads", len(p.backend.runTranscripts))
	}
}

// A cursor is the peer's and may be edited: one for another workspace, a profile the binding does not
// allow, or something that is not a cursor never reaches the peer.
func TestProfileTranscriptRemoteSubagentCursorIsCheckedBeforeARequest(t *testing.T) {
	f := newPTFixture(t)
	p := startPeer(t, peerGrant)
	tool := remoteRunTranscriptTool(t, f, p)
	other := remoteRunCursor("local:elsewhere/main/review/reviewer", "sub_0123abcd")
	if out := f.callWith(tool, f.exec, map[string]any{"cursor": "remote:peer/" + other}); out.errorCode() != "invalid_cursor" {
		t.Fatalf("another workspace: %v", out.head)
	}
	if out := f.callWith(tool, f.exec, map[string]any{"cursor": "remote:another/" + remoteRunCursor(remoteRunWire, "sub_0123abcd")}); out.errorCode() != "invalid_cursor" && out.errorCode() != "unknown_remote" {
		t.Fatalf("another remote: %v", out.head)
	}
	if len(p.backend.runTranscripts) != 0 {
		t.Fatalf("a refused cursor reached the peer: %#v", p.backend.runTranscripts)
	}
	narrow := readerWithEntry(t, `"review/*"`)
	f.settings.Remotes = []string{"peer"}
	denied, err := newProfileTranscriptTool(f.settings, TranscriptFiles{}, nil, narrow, false)
	if err != nil {
		t.Fatal(err)
	}
	cursor := remoteRunCursor("local:proj/main/dev/coder", "sub_0123abcd")
	if out := f.callWith(denied, f.exec, map[string]any{"cursor": "remote:peer/" + cursor}); out.errorCode() != "remote_not_allowed" {
		t.Fatalf("a profile outside the binding: %v", out.head)
	}
}

// What the peer refuses on a run read is named by its class: no such run, a profile whose runs are
// not exposed, a token without the transcripts action, and a peer that has no run route.
func TestProfileTranscriptRemoteSubagentFailuresAreClasses(t *testing.T) {
	arguments := map[string]any{"profile": remoteRunProfile, "subagent": "sub_0123abcd"}
	for _, c := range []struct {
		name string
		err  error
		code string
	}{
		{"no such run", remoteapi.ErrNoRun, "no_such_run"},
		{"hidden", remoteapi.ErrEphemeralRunsHidden, "remote_ephemeral_runs_hidden"},
		{"policy", remoteapi.ErrForbidden, "remote_forbidden"},
		{"unknown profile", remoteapi.ErrUnknownTarget, "remote_failed"},
	} {
		f := newPTFixture(t)
		p := startPeer(t, peerGrant)
		p.backend.runErr = c.err
		out := f.callWith(remoteRunTranscriptTool(t, f, p), f.exec, arguments)
		if out.errorCode() != c.code {
			t.Fatalf("%s: %v", c.name, out.head)
		}
	}
	f := newPTFixture(t)
	p := startPeer(t, `"profiles":["*/*/*"],"actions":["message","profile"]`)
	if out := f.callWith(remoteRunTranscriptTool(t, f, p), f.exec, arguments); out.errorCode() != "remote_forbidden" {
		t.Fatalf("a token without transcripts: %v", out.head)
	}
	if len(p.backend.runTranscripts) != 0 {
		t.Fatalf("a denied token reached the backend: %#v", p.backend.runTranscripts)
	}
	f = newPTFixture(t)
	old := startPeer(t, peerGrant)
	old.handler.mu.Lock()
	old.handler.next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found","code":"not_found"}`))
	})
	old.handler.mu.Unlock()
	if out := f.callWith(remoteRunTranscriptTool(t, f, old), f.exec, arguments); out.errorCode() != "remote_unsupported" {
		t.Fatalf("an older peer: %v", out.head)
	}
}

// A peer's refusal of a run summary is named by its class, never by the peer's text.
func TestProfileInfoRemoteSubagentFailuresAreClasses(t *testing.T) {
	const arguments = `{"profile":"remote:peer/main/review/reviewer","subagent":"sub_0123abcd"}`
	for _, c := range []struct {
		name string
		err  error
		code string
	}{
		{"no such run", remoteapi.ErrNoRun, "remote_no_run"},
		{"hidden", remoteapi.ErrEphemeralRunsHidden, "remote_ephemeral_runs_hidden"},
		{"policy", remoteapi.ErrForbidden, "remote_forbidden"},
		{"unknown profile", remoteapi.ErrUnknownTarget, "remote_unknown_target"},
	} {
		p := startPeer(t, peerGrant)
		p.backend.runErr = c.err
		tool, _ := remoteInfoTool(t, p, []string{"peer"})
		v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{})
		requireProfileError(t, c.name, v2, meta, c.code)
	}
	p := startPeer(t, `"profiles":["*/*/*"],"actions":["message","transcripts"]`)
	tool, _ := remoteInfoTool(t, p, []string{"peer"})
	v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{})
	requireProfileError(t, "a token without the profile action", v2, meta, "remote_forbidden")
	if len(p.backend.runInfos) != 0 {
		t.Fatalf("a denied token reached the backend: %#v", p.backend.runInfos)
	}
	old := startPeer(t, peerGrant)
	old.handler.mu.Lock()
	old.handler.next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found","code":"not_found"}`))
	})
	old.handler.mu.Unlock()
	tool, _ = remoteInfoTool(t, old, []string{"peer"})
	v2, meta = profileV2(t, tool, arguments, tools.ExecutionContext{})
	requireProfileError(t, "an older peer", v2, meta, "remote_unsupported")
	// The profile read without subagent is unchanged for an older peer's neighbours.
	if _, meta := profileV2(t, mustRemoteInfo(t, startPeer(t, peerGrant)), remoteInfoProfile, tools.ExecutionContext{}); meta.Code != profileDetailUnavailableCode {
		t.Fatalf("profile read meta = %+v", meta)
	}
}

func mustRemoteInfo(t *testing.T, p *peer) tools.Tool {
	t.Helper()
	tool, _ := remoteInfoTool(t, p, []string{"peer"})
	return tool
}
