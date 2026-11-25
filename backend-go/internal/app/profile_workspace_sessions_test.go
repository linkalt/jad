package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// WorkspaceSessions lists the sessions of the caller's workspace, or of another workspace both
// are listed in, as local:<workspace>/<session>; a workspace that does not exist and one the
// caller may not reach give the same error.
func TestWorkspaceSessionsListsTheReachableWorkspaces(t *testing.T) {
	m := twoWorkspaces(t)
	ctx := context.Background()
	owner := "a:s1\x00dev/coder"
	for workspace, want := range map[string][]string{
		"a": {"local:a/s1"},
		"b": {"local:b/only-b", "local:b/s1"},
	} {
		if got, err := m.WorkspaceSessions(ctx, owner, workspace); err != nil || !slices.Equal(got, want) {
			t.Errorf("workspace %s: %q, %v, want %q", workspace, got, err, want)
		}
	}
	if got, err := m.WorkspaceSessions(ctx, "b:s1\x00dev/coder", "a"); err != nil || !slices.Equal(got, []string{"local:a/s1"}) {
		t.Errorf("b lists a: %q, %v", got, err)
	}
	_, missing := m.WorkspaceSessions(ctx, owner, "nowhere")
	if !errors.Is(missing, errWorkspaceNotFound) {
		t.Fatalf("a workspace that does not exist: %v", missing)
	}
	// The remote API's reader and a caller that does not resolve list no workspace.
	for _, key := range []string{remoteTranscriptCaller, "zzz:s1\x00dev/coder"} {
		if got, err := m.WorkspaceSessions(ctx, key, "a"); err == nil || got != nil {
			t.Errorf("caller %q listed a workspace: %q, %v", key, got, err)
		}
	}
}

// A workspace whose access does not admit a caller of another workspace lists no session, and the
// profiles of its sessions answer as unknown; an unlisted workspace is not found at all.
func TestWorkspaceSessionsHonourTheTargetsAccessAndListing(t *testing.T) {
	ctx := context.Background()
	closed := startMessageWorkspaces(t, messageWorkspaceOptions{bWorkspace: `{"access":"workspace"}`})
	m := closed.messenger()
	if got, err := m.WorkspaceSessions(ctx, ownerA, "b"); err != nil || len(got) != 0 {
		t.Errorf("a workspace that admits only its own: %q, %v", got, err)
	}
	if got, err := m.WorkspaceSessions(ctx, ownerB, "b"); err != nil || !slices.Equal(got, []string{"local:b/only-b", "local:b/s1"}) {
		t.Errorf("b lists itself: %q, %v", got, err)
	}
	if _, err := m.Profile(ctx, ownerA, "b:s1", "review/reviewer"); err == nil {
		t.Error("a profile of a workspace that does not admit the caller was found")
	}
	open := startMessageWorkspaces(t, messageWorkspaceOptions{})
	if got, err := open.messenger().WorkspaceSessions(ctx, ownerA, "b"); err != nil || !slices.Equal(got, []string{"local:b/only-b", "local:b/s1"}) {
		t.Errorf("a listed workspace: %q, %v", got, err)
	}
	target, err := open.messenger().Profile(ctx, ownerA, "b:s1", "review/reviewer")
	if err != nil || target.Workspace != "b" || target.Session != "b:s1" {
		t.Errorf("profile of a listed workspace: %+v, %v", target, err)
	}
	unlisted := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	_, refused := unlisted.messenger().WorkspaceSessions(ctx, ownerA, "b")
	_, missing := unlisted.messenger().WorkspaceSessions(ctx, ownerA, "nowhere")
	if refused == nil || !errors.Is(refused, errWorkspaceNotFound) || refused.Error() != missing.Error() {
		t.Errorf("an unlisted workspace: %v, a missing one: %v", refused, missing)
	}
	if _, err := unlisted.messenger().Profile(ctx, ownerA, "b:s1", "review/reviewer"); err == nil {
		t.Error("a profile of an unlisted workspace was found")
	}
}

// profile_info over the real source: a profile of another listed workspace is its restricted
// summary under its canonical identity; a session or workspace form is no profile address; and a
// profile of an unlisted workspace answers as one that does not exist.
func TestProfileInfoReadsAProfileOfAnotherWorkspace(t *testing.T) {
	run := func(w *messageWorkspaces, profile string) string {
		t.Helper()
		m := w.messenger()
		info, err := native.NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{MaxEntries: 50, ScanMaxEntries: 2000, ResponseMaxBytes: 1 << 20}, m, m, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := info.ExecuteResult(context.Background(), map[string]any{"profile": profile}, tools.ExecutionContext{CallID: "c1", SessionKey: ownerA})
		if err != nil {
			t.Fatal(err)
		}
		out, err := tools.Render(res)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	open := startMessageWorkspaces(t, messageWorkspaceOptions{})
	for _, address := range []string{"b/s1/review/reviewer", "local:b/s1/review/reviewer"} {
		out := run(open, address)
		if !strings.Contains(out, `"error":"profile_detail_unavailable"`) || !strings.Contains(out, "profile: \"review/reviewer\"\nsession: \"s1\"\nworkspace: \"b\"\n") || strings.Contains(out, open.b) {
			t.Errorf("%s:\n%s", address, out)
		}
	}
	for _, listing := range []string{"local:b", "local:b/s1", "session"} {
		if out := run(open, listing); !strings.Contains(out, `"error":"invalid_profile_ref"`) {
			t.Errorf("%s is no profile address:\n%s", listing, out)
		}
	}
	unlisted := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	refused, missing := run(unlisted, "b/s1/review/reviewer"), run(unlisted, "zz/s1/review/reviewer")
	if !strings.Contains(refused, `"error":"unknown_profile"`) || refused != missing {
		t.Errorf("unlisted: %s\nmissing: %s", refused, missing)
	}
}
