package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

func writeWorkspaceTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// twoWorkspaces loads workspaces a and b, each with session s1 and profile dev/coder; b also
// has session only-b.
func twoWorkspaces(t *testing.T) profileMessenger {
	t.Helper()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	global := filepath.Join(home, ".jad")
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	writeWorkspaceTestFile(t, filepath.Join(global, "models", "openai", "default.json"), `{"provider":"openai","model":"gpt-test","api_key_env":"FIXTURE_KEY"}`)
	writeWorkspaceTestFile(t, filepath.Join(global, "global.json"), `{"workspaces":[{"id":"a","path":"`+a+`"},{"id":"b","path":"`+b+`"}]}`)
	for _, dir := range []string{a, b} {
		writeWorkspaceTestFile(t, filepath.Join(dir, ".jad", "workspace.json"), `{}`)
		writeWorkspaceTestFile(t, filepath.Join(dir, ".jad", "sessions", "s1.json"), `{"schema_version":1}`)
		writeWorkspaceTestFile(t, filepath.Join(dir, ".jad", "profiles", "dev", "coder.json"), `{"models":["openai/default"]}`)
	}
	writeWorkspaceTestFile(t, filepath.Join(b, ".jad", "sessions", "only-b.json"), `{"schema_version":1}`)
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: a, Environment: map[string]string{"HOME": home}})
	if err != nil {
		t.Fatal(err)
	}
	return profileMessenger{resolver: &Resolver{roots: loaded.Roots}}
}

// A tool of a session in workspace a reaches a and, by its workspace, another workspace both are
// listed in (design §30, T-073), judged by the target's access. A bare id stays in a: a session
// of b written without its workspace answers like a session that does not exist.
func TestWorkspaceToolsReachOwnAndListedWorkspaces(t *testing.T) {
	m := twoWorkspaces(t)
	ctx := context.Background()
	owner := "a:s1\x00dev/coder"
	own, err := m.Profile(ctx, owner, "", "")
	if err != nil || own.Session != "a:s1" || own.Workspace != "a" {
		t.Fatalf("own transcript: %+v, %v", own, err)
	}
	_, missing := m.Profile(ctx, owner, "a:nope", "dev/coder")
	for _, listed := range []string{"b:s1", "b:only-b"} {
		// transcript, transcripts and profile_info reach a listed workspace by its name
		target, err := m.Profile(ctx, owner, listed, "dev/coder")
		if err != nil || target.Session != listed || target.Workspace != "b" {
			t.Errorf("transcript of %s: %+v, %v", listed, target, err)
		}
		if profiles, _ := m.Candidates(ctx, owner, listed); !slices.Equal(profiles, []string{"dev/coder"}) {
			t.Errorf("candidates of %s: %q", listed, profiles)
		}
		// profile info, compact and reset
		reference, name, _, err := m.profileTarget(owner, listed, "dev/coder", accessActionRead)
		if err != nil || reference != listed || name != "dev/coder" {
			t.Errorf("profile action on %s: %q %q %v", listed, reference, name, err)
		}
		// a session that does not exist in b is not found, as in a
		_, err = m.Profile(ctx, owner, listed+"-nope", "dev/coder")
		if err == nil || missing == nil || err.Error() != missing.Error() {
			t.Errorf("transcript of %s-nope: %v, want %v", listed, err, missing)
		}
	}
	for _, foreign := range []string{"only-b", "c:s1"} {
		_, err := m.Profile(ctx, owner, foreign, "dev/coder")
		if err == nil || missing == nil || err.Error() != missing.Error() {
			t.Errorf("transcript of %s: %v, want the error of a missing session %v", foreign, err, missing)
		}
		if profiles, sessions := m.Candidates(ctx, owner, foreign); profiles != nil || slices.ContainsFunc(sessions, func(s string) bool { return s[0] == 'b' }) {
			t.Errorf("candidates of %s: %q %q", foreign, profiles, sessions)
		}
		_, _, _, err = m.profileTarget(owner, foreign, "dev/coder", accessActionRead)
		_, _, _, missingTarget := m.profileTarget(owner, "a:nope", "dev/coder", accessActionRead)
		if err == nil || missingTarget == nil || err.Error() != missingTarget.Error() {
			t.Errorf("profile action on %s: %v, want %v", foreign, err, missingTarget)
		}
	}
	for _, foreign := range []string{"b:s1", "b:only-b", "only-b"} {
		// profile_message reaches another listed workspace, and only by its workspace
		// (design §30, profile_message_workspace_test.go): a bare id stays in a.
		_, crossed, err := m.otherSession("a:s1", foreign, "dev/coder")
		if foreign == "only-b" {
			if !errors.Is(err, native.ErrProfileUnknown) {
				t.Errorf("profile_message to bare %s: %v", foreign, err)
			}
		} else if err != nil || !crossed {
			t.Errorf("profile_message to %s: crossed %v, %v", foreign, crossed, err)
		}
	}
	if sessions := m.Sessions(ctx, owner); !slices.Equal(sessions, []string{"local:a/s1"}) {
		t.Fatalf("sessions listed = %q", sessions)
	}
	// The other workspace sees its own, both of them.
	if sessions := m.Sessions(ctx, "b:s1\x00dev/coder"); !slices.Equal(sessions, []string{"local:b/only-b", "local:b/s1"}) {
		t.Fatalf("b's sessions = %q", sessions)
	}
	if reference, foreign, err := m.otherSession("b:s1", "only-b", "dev/coder"); err != nil || reference != "b:only-b" || foreign {
		t.Fatalf("b to its own session: %q, %v", reference, err)
	}
}
