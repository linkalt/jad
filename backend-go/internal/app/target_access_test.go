package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// The callers of the target-access tests (design §30, T-071), each one boundary further from
// review/reviewer of b:s1: a peer of the session, a profile of another session of b, a profile of
// workspace a (profile_message alone crosses workspaces) and the remote API's reader.
const (
	accessPeer      = "b:s1\x00dev/base"
	accessNeighbour = "b:only-b\x00dev/base"
)

// reviewerWith is b's review/reviewer profile file with extra top-level keys (a leading comma).
func reviewerWith(extra string) string {
	return `{"models":["openai/default"],"model_default":"openai/default"` + extra + `}`
}

func deniedBy(err error) (string, bool) {
	var denied *native.ProfileDeniedError
	if errors.As(err, &denied) {
		return denied.By, true
	}
	return "", false
}

// Each level admits exactly the boundaries it names, on every local and remote path: a refusal is
// a *ProfileDeniedError naming the profile layer, and the target's own profile is always admitted.
func TestTargetAccessLevelsAdmitTheBoundariesTheyName(t *testing.T) {
	ctx := context.Background()
	for rank, level := range []string{"none", "session", "workspace", "local", "open"} {
		t.Run(level, func(t *testing.T) {
			w := startMessageWorkspaces(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"` + level + `"`)})
			m := w.messenger()
			check := func(what string, need int, err error) {
				t.Helper()
				by, denied := deniedBy(err)
				if want := rank < need; denied != want || denied && by != "profile" {
					t.Errorf("%s: denied %v by %q (%v), want denied %v", what, denied, by, err, want)
				}
				if !denied && err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			if _, err := m.Profile(ctx, "b:s1\x00review/reviewer", "", ""); err != nil {
				t.Errorf("own transcript: %v", err)
			}
			_, err := m.Profile(ctx, accessPeer, "b:s1", "review/reviewer")
			check("transcript of a peer", 1, err)
			_, err = m.ProfileInfo(ctx, accessPeer, "b:s1", "review/reviewer")
			check("profile info of a peer", 1, err)
			_, err = m.Profile(ctx, accessNeighbour, "b:s1", "review/reviewer")
			check("transcript from another session", 2, err)
			check("compact from another session", 2, m.CompactProfile(ctx, accessNeighbour, "b:s1", "review/reviewer"))
			check("reset from another session", 2, m.ResetProfile(ctx, accessNeighbour, "b:s1", "review/reviewer"))
			_, err = w.prepare(t, ownerA, "b:s1", "review/reviewer")
			check("profile_message from another workspace", 3, err)
			_, err = m.Profile(ctx, remoteTranscriptCaller, "b:s1", "review/reviewer")
			check("remote transcript", 4, err)

			backend := remoteBackend{resolver: w.service.resolver}
			all := func(string) bool { return true }
			_, err = backend.ProfileInfo(ctx, remoteapi.ProfileRequest{Session: "b:s1", Profile: "review/reviewer", MayProfile: all})
			if forbidden := errors.Is(err, remoteapi.ErrForbidden); forbidden != (rank < 4) || !forbidden && err != nil {
				t.Errorf("remote profile info: %v", err)
			}
			profiles, err := backend.Profiles(ctx, "b:s1")
			if err != nil || slices.Contains(profiles, "review/reviewer") != (rank == 4) || slices.Contains(profiles, "dev/base") {
				t.Errorf("remote profiles = %q, %v", profiles, err)
			}
			_, err = backend.resolveProfile(ctx, "b:s1", "review/reviewer")
			if forbidden := errors.Is(err, remoteapi.ErrForbidden); forbidden != (rank < 4) || !forbidden && err != nil {
				t.Errorf("remote message or sub-agent target: %v", err)
			}
		})
	}
}

// The nearest layer that sets access wins (profile, session, workspace, global, default local),
// and a refusal names that layer, never a path.
func TestTargetAccessNearestLayerWinsAndIsNamed(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]struct {
		options messageWorkspaceOptions
		session string // the access of b's s1 session file, none by default
		// neighbour and remote: the layer that refuses that caller, "" when it is admitted.
		neighbour, remote string
	}{
		"default":                   {neighbour: "", remote: "default"},
		"global":                    {options: messageWorkspaceOptions{globalAccess: "session"}, neighbour: "global", remote: "global"},
		"workspace over global":     {options: messageWorkspaceOptions{globalAccess: "open", bWorkspace: `{"access":"none"}`}, neighbour: "workspace:b", remote: "workspace:b"},
		"session over workspace":    {options: messageWorkspaceOptions{bWorkspace: `{"access":"none"}`}, session: "workspace", neighbour: "", remote: "session"},
		"profile over session":      {options: messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"open"`)}, session: "none", neighbour: "", remote: ""},
		"profile closes the others": {options: messageWorkspaceOptions{globalAccess: "open", bReviewer: reviewerWith(`,"access":"session"`)}, session: "open", neighbour: "profile", remote: "profile"},
	} {
		t.Run(name, func(t *testing.T) {
			w := startMessageWorkspaces(t, test.options)
			if test.session != "" {
				setJSONKey(t, filepath.Join(w.b, ".jad", "sessions", "s1.json"), "access", test.session)
			}
			m := w.messenger()
			for caller, want := range map[string]string{accessNeighbour: test.neighbour, remoteTranscriptCaller: test.remote} {
				_, err := m.Profile(ctx, caller, "b:s1", "review/reviewer")
				by, denied := deniedBy(err)
				if by != want || !denied && err != nil {
					t.Errorf("caller %q: denied by %q (%v), want %q", caller, by, err, want)
				}
				if strings.Contains(fmt.Sprint(err), w.b) {
					t.Errorf("the refusal names a path: %v", err)
				}
			}
		})
	}
}

// A profile that does not exist answers as before, never as a refusal, whatever the access; and a
// profile or a session the caller may not reach is not offered as a candidate or listed.
func TestTargetAccessTellsNothingOfMissingOrRefusedTargets(t *testing.T) {
	ctx := context.Background()
	open := startMessageWorkspaces(t, messageWorkspaceOptions{})
	_, missing := open.messenger().Profile(ctx, accessNeighbour, "b:s1", "review/ghost")
	w := startMessageWorkspaces(t, messageWorkspaceOptions{bWorkspace: `{"access":"none"}`})
	m := w.messenger()
	_, err := m.Profile(ctx, accessNeighbour, "b:s1", "review/ghost")
	if _, denied := deniedBy(err); denied || err == nil || missing == nil || err.Error() != missing.Error() {
		t.Errorf("transcript of a missing profile: %v, want %v", err, missing)
	}
	if _, err := m.ProfileInfo(ctx, accessNeighbour, "b:s1", "review/ghost"); !errors.Is(err, native.ErrProfileUnknown) {
		t.Errorf("profile info of a missing profile: %v", err)
	}
	if err := m.CompactProfile(ctx, accessNeighbour, "b:s1", "review/ghost"); !errors.Is(err, native.ErrProfileUnknown) {
		t.Errorf("compact of a missing profile: %v", err)
	}
	if _, err := w.prepare(t, ownerA, "b:s1", "review/ghost"); !errors.Is(err, native.ErrProfileUnknown) {
		t.Errorf("message to a missing profile of another workspace: %v", err)
	}
	if _, err := w.prepare(t, accessPeer, "", "review/ghost"); !errors.Is(err, native.ErrProfileUnknown) {
		t.Errorf("message to a missing profile of the own session: %v", err)
	}
	// b:s1 admits nobody else: no candidate, and it is not among the sessions.
	if profiles, sessions := m.Candidates(ctx, accessNeighbour, "b:s1"); profiles != nil || slices.Contains(sessions, "local:b/s1") {
		t.Errorf("candidates of b:s1 = %q %q", profiles, sessions)
	}
	if sessions := m.Sessions(ctx, accessNeighbour); !slices.Equal(sessions, []string{"local:b/only-b"}) {
		t.Errorf("sessions = %q", sessions)
	}
	// The peer's own session is listed and offers the peer itself.
	if profiles, _ := m.Candidates(ctx, accessPeer, "b:s1"); !slices.Equal(profiles, []string{"dev/base"}) {
		t.Errorf("own candidates = %q", profiles)
	}
	if profiles, _ := m.Candidates(ctx, remoteTranscriptCaller, "b:s1"); profiles != nil {
		t.Errorf("remote candidates = %q", profiles)
	}
	// A profile file the session does not use is unknown, never refused, and its not-found answer
	// lists no profile of the session.
	for _, level := range []string{"none", "local"} {
		scoped := startMessageWorkspaces(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"` + level + `"`)})
		setJSONKey(t, filepath.Join(scoped.b, ".jad", "sessions", "s1.json"), "scope", map[string]any{"profiles": []string{"dev"}})
		_, err := scoped.messenger().Profile(ctx, accessNeighbour, "b:s1", "review/reviewer")
		if _, denied := deniedBy(err); denied || err == nil || strings.Contains(err.Error(), "dev/base") || strings.Contains(err.Error(), scoped.b) {
			t.Errorf("%s: transcript of a profile out of the scope: %v", level, err)
		}
		if _, err := scoped.messenger().ProfileInfo(ctx, accessNeighbour, "b:s1", "review/reviewer"); !errors.Is(err, native.ErrProfileUnknown) {
			t.Errorf("%s: profile info of a profile out of the scope: %v", level, err)
		}
	}
	// One refused profile is left out, the others stay.
	one := startMessageWorkspaces(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"session"`)})
	if profiles, _ := one.messenger().Candidates(ctx, accessNeighbour, "b:s1"); !slices.Equal(profiles, []string{"dev/base"}) {
		t.Errorf("candidates with one refused profile = %q", profiles)
	}
	if sessions := one.messenger().Sessions(ctx, accessNeighbour); !slices.Equal(sessions, []string{"local:b/only-b", "local:b/s1"}) {
		t.Errorf("sessions with one refused profile = %q", sessions)
	}
}

// The target's access is judged first and the profile_message rules after it, for a call it
// admits: a deny rule, and a reset across workspaces without allow_reset, still refuse.
func TestTargetAccessComposesWithTheProfileMessagePolicy(t *testing.T) {
	reset := withTrigger(sessionfs.ProfileMessageContextReset, 0)
	for name, test := range map[string]struct {
		options messageWorkspaceOptions
		reset   bool
		by      string // "" when the call is admitted
		action  string
	}{
		"admitted":              {},
		"deny rule":             {options: messageWorkspaceOptions{bWorkspace: `{"profile_message":{"deny":[{"to":"local:b/*/review/*"}]}}`}, by: "workspace:b", action: "message"},
		"access before deny":    {options: messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"workspace"`), global: `{"deny":[{"to":"local:b/*/review/*"}]}`}, by: "profile", action: "message"},
		"reset needs allow":     {options: messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"open"`)}, reset: true, by: "workspace:b", action: "reset"},
		"reset allowed":         {options: messageWorkspaceOptions{bWorkspace: `{"profile_message":{"allow_reset":[{}]}}`}, reset: true},
		"access before allow":   {options: messageWorkspaceOptions{bWorkspace: `{"access":"workspace","profile_message":{"allow_reset":[{}]}}`}, reset: true, by: "workspace:b", action: "message"},
		"global access is used": {options: messageWorkspaceOptions{globalAccess: "workspace"}, by: "global", action: "message"},
	} {
		t.Run(name, func(t *testing.T) {
			w := startMessageWorkspaces(t, test.options)
			var changes []func(*native.ProfileMessageRequest)
			if test.reset {
				changes = append(changes, reset)
			}
			_, err := w.prepare(t, ownerA, "b:s1", "review/reviewer", changes...)
			if test.by == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !isDenied(err, test.by, test.action) {
				t.Fatalf("err = %v, want denied by %s (%s)", err, test.by, test.action)
			}
		})
	}
}

// The local read and action tools answer a refusal of the target's access as profile_denied,
// naming the layer and no path, and list only what the caller may reach.
func TestLocalReadToolsAnswerTheTargetsAccess(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"session"`)})
	m := w.messenger()
	transcriptSettings, transcriptsSettings, err := sessionfs.RemoteAPITranscriptSettings()
	if err != nil {
		t.Fatal(err)
	}
	transcript, err := native.NewTranscriptTool(transcriptSettings, native.TranscriptFiles{}, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	transcripts, err := native.NewTranscriptsTool(transcriptsSettings, native.TranscriptFiles{}, m, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	info, err := native.NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{MaxEntries: 50, ScanMaxEntries: 2000, ResponseMaxBytes: 1 << 20}, m, m, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	action, err := native.NewProfileActionTool(sessionfs.ExtensionProfileActionSettings{}, m, m)
	if err != nil {
		t.Fatal(err)
	}
	run := func(tool tools.Tool, caller string, arguments map[string]any) string {
		t.Helper()
		res, err := tool.ExecuteResult(context.Background(), arguments, tools.ExecutionContext{CallID: "c1", SessionKey: caller})
		if err != nil {
			t.Fatal(err)
		}
		out, err := tools.Render(res)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, w.b) {
			t.Errorf("the answer names a path:\n%s", out)
		}
		return out
	}
	// The quiet tools (profile_info, profile_action) answer the code alone.
	denied := func(what, out string, quiet bool) {
		t.Helper()
		if !strings.Contains(out, `"error":"profile_denied"`) || !quiet && !strings.Contains(out, "denied by profile") {
			t.Errorf("%s is not refused by the profile's access:\n%s", what, out)
		}
	}
	target := "s1/review/reviewer"
	denied("transcript", run(transcript, accessNeighbour, map[string]any{"path": target}), false)
	denied("transcript by its canonical path", run(transcript, accessNeighbour, map[string]any{"path": "local:b/s1/review/reviewer"}), false)
	denied("profile_info", run(info, accessNeighbour, map[string]any{"path": target}), true)
	denied("profile_info by its canonical path", run(info, accessNeighbour, map[string]any{"path": "local:b/s1/review/reviewer"}), true)
	denied("profile_action compact", run(action, accessNeighbour, map[string]any{"action": "compact", "path": target}), true)
	denied("profile_action reset", run(action, accessNeighbour, map[string]any{"action": "reset", "path": target}), true)
	denied("transcripts", run(transcripts, accessNeighbour, map[string]any{"path": target}), false)
	denied("transcripts by its canonical path", run(transcripts, accessNeighbour, map[string]any{"path": "b/s1/review/reviewer"}), false)
	if out := run(transcript, accessPeer, map[string]any{"path": target}); strings.Contains(out, "profile_denied") {
		t.Errorf("a peer is refused:\n%s", out)
	}
	// The profile listing of s1 offers dev/base, not the refused reviewer; the peer sees both.
	if out := run(info, accessNeighbour, map[string]any{"path": "local:b/s1"}); strings.Contains(out, "review/reviewer") || !strings.Contains(out, "dev/base") {
		t.Errorf("profile_info listing of s1 from another session:\n%s", out)
	}
	if out := run(info, accessPeer, map[string]any{"path": "local:b/s1"}); !strings.Contains(out, "review/reviewer") {
		t.Errorf("profile_info listing of s1 from a peer:\n%s", out)
	}
	// A missing profile is not found and its answer names no profile the caller may not reach.
	if out := run(transcript, accessNeighbour, map[string]any{"path": "s1/review/ghost"}); strings.Contains(out, "profile_denied") || strings.Contains(out, "review/reviewer") {
		t.Errorf("transcript of a missing profile:\n%s", out)
	}
	// A session none of whose profiles admits the caller is not listed.
	closed := startMessageWorkspaces(t, messageWorkspaceOptions{bWorkspace: `{"access":"none"}`})
	closedTranscripts, err := native.NewTranscriptsTool(transcriptsSettings, native.TranscriptFiles{}, closed.messenger(), closed.messenger(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := run(closedTranscripts, accessNeighbour, map[string]any{"path": "sessions"}); strings.Contains(out, "local:b/s1") || !strings.Contains(out, "local:b/only-b") {
		t.Errorf("sessions listing:\n%s", out)
	}
}

// Every inbound remote route fails closed while the target's access is the default local, as a
// token that does not reach the target answers, and nothing runs; access open lets it through.
func TestRemoteAPIFailsClosedUntilTheTargetIsOpen(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)
	setSessionsAccess(t, server.config.Roots, sessionfs.AccessLocal)
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/profiles?session=demo", remoteTestSecret, nil); status != 404 || body["code"] != "no_session" {
		t.Errorf("profiles: %d %v", status, body)
	}
	if status, body := server.call(t, "POST", remoteapi.Prefix+"/messages", remoteTestSecret, map[string]any{
		"session": "demo", "profile": "dev/coder", "message": "hello", "request_id": "req-acc-00001"}); status != 403 || body["code"] != "forbidden" {
		t.Errorf("message: %d %v", status, body)
	}
	if status, body := server.call(t, "POST", remoteapi.Prefix+"/subagents", remoteTestSecret, map[string]any{
		"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "find", "request_id": "req-acc-00002"}); status != 403 || body["code"] != "forbidden" {
		t.Errorf("subagent: %d %v", status, body)
	}
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/profile?session=demo&profile=dev/coder", remoteTestSecret, nil); status != 403 || body["code"] != "forbidden" {
		t.Errorf("profile info: %d %v", status, body)
	}
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/transcript?path=demo/dev/coder", remoteTestSecret, nil); !strings.Contains(fmt.Sprint(body), "no_such_profile") {
		t.Errorf("transcript: %d %v", status, body)
	}
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/transcripts?path=local:local/demo", remoteTestSecret, nil); strings.Contains(fmt.Sprint(body), "dev/coder") {
		t.Errorf("transcripts: %d %v", status, body)
	}
	if got := f.provider.forModel("parent-model"); len(got) != 0 {
		t.Fatalf("a refused request ran the profile: %v", got)
	}
	setSessionsAccess(t, server.config.Roots, sessionfs.AccessOpen)
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/profiles?session=demo", remoteTestSecret, nil); status != 200 {
		t.Errorf("open profiles: %d %v", status, body)
	}
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/profile?session=demo&profile=dev/coder", remoteTestSecret, nil); status != 200 {
		t.Errorf("open profile info: %d %v", status, body)
	}
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/transcript?path=demo/dev/coder", remoteTestSecret, nil); status != 200 || strings.Contains(fmt.Sprint(body), "no_such_profile") {
		t.Errorf("open transcript: %d %v", status, body)
	}
}

// A keyed binding that its remote.access closes is not offered to the model and never reached.
func TestBindingClosedByRemoteAccessIsNotOfferedAndNotReached(t *testing.T) {
	loop := &remoteLoop{bindingAccess: `,"access":"none"`}
	w := startRemoteWorkspacesWith(t, loopRows(), loop)
	startLoop(t, loop, w)
	if n := loop.requests("model-p2"); n != 0 {
		t.Fatalf("p2 was reached %d times through a closed binding", n)
	}
	first := loopTranscript(w, w.a, "p1")
	if !strings.Contains(first, "unknown_remote") && !strings.Contains(first, `\"error\":\"remote_unavailable\"`) {
		t.Fatalf("p1 was not told the binding is unusable:\n%s", first)
	}
	loop.mu.Lock()
	body := loop.first
	loop.mu.Unlock()
	if strings.Contains(body, "self-a") || strings.Contains(body, "self-b") {
		t.Fatalf("a closed binding is offered to the model:\n%s", body)
	}
}
