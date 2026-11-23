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

// profile_info over the real source: local:<workspace> lists the reachable profiles of another
// listed workspace by canonical path, a workspace that admits no one lists nothing, and an
// unlisted workspace answers as one that does not exist.
func TestProfileInfoListsAnotherWorkspace(t *testing.T) {
	run := func(w *messageWorkspaces, path string) string {
		t.Helper()
		m := w.messenger()
		info, err := native.NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{MaxEntries: 50, ScanMaxEntries: 2000, ResponseMaxBytes: 1 << 20}, m, m, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := info.ExecuteResult(context.Background(), map[string]any{"path": path}, tools.ExecutionContext{CallID: "c1", SessionKey: ownerA})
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
	out := run(open, "local:b")
	for _, want := range []string{"local:b/s1/dev/base", "local:b/s1/review/reviewer", "local:b/only-b/dev/base"} {
		if !strings.Contains(out, want) {
			t.Errorf("workspace listing lacks %s:\n%s", want, out)
		}
	}
	if single := run(open, "local:b/only-b"); strings.Contains(single, "local:b/s1/") || !strings.Contains(single, "local:b/only-b/review/reviewer") {
		t.Errorf("session listing:\n%s", single)
	}
	if summary := run(open, "b/s1/review/reviewer"); !strings.Contains(summary, `"path":"local:b/s1/review/reviewer"`) {
		t.Errorf("summary of a profile of b:\n%s", summary)
	}
	closed := startMessageWorkspaces(t, messageWorkspaceOptions{bWorkspace: `{"access":"workspace"}`})
	if out := run(closed, "local:b"); strings.Contains(out, "local:b/") {
		t.Errorf("a workspace that admits no one lists:\n%s", out)
	}
	unlisted := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	refused, missing := run(unlisted, "local:b"), run(unlisted, "local:zz")
	if !strings.Contains(refused, "no_such_workspace") || !strings.Contains(missing, "no_such_workspace") {
		t.Errorf("unlisted: %s\nmissing: %s", refused, missing)
	}
}
