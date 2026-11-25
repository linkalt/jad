package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// transcript and transcripts read the local address grammar over the real source: a profile of a
// listed workspace by <workspace>/<session>/<category>/<name> or its local: form, the sessions of a
// workspace by local:<workspace>, and every path they give reads again. An unlisted workspace
// answers like a missing one, and a bare session stays in the caller's workspace.
func TestTranscriptToolsReadTheLocalAddressesOfListedWorkspaces(t *testing.T) {
	ctx := context.Background()
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	target, err := m.Profile(ctx, ownerA, "b:s1", "review/reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(target.Files.Messages), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target.Files.Messages, []byte(remoteTranscriptJSONL), 0o600); err != nil {
		t.Fatal(err)
	}
	_, transcriptsSettings, err := sessionfs.RemoteAPITranscriptSettings()
	if err != nil {
		t.Fatal(err)
	}
	profileSettings, err := sessionfs.RemoteAPIProfileTranscriptSettings()
	if err != nil {
		t.Fatal(err)
	}
	build := func(m profileMessenger) (tools.Tool, tools.Tool) {
		transcript, err := native.NewProfileTranscriptTool(profileSettings, native.TranscriptFiles{}, m)
		if err != nil {
			t.Fatal(err)
		}
		transcripts, err := native.NewTranscriptsTool(transcriptsSettings, native.TranscriptFiles{}, m, m, nil)
		if err != nil {
			t.Fatal(err)
		}
		return transcript, transcripts
	}
	run := func(tool tools.Tool, arguments map[string]any) string {
		t.Helper()
		res, err := tool.ExecuteResult(ctx, arguments, tools.ExecutionContext{CallID: "c1", SessionKey: ownerA})
		if err != nil {
			t.Fatal(err)
		}
		out, err := tools.Render(res)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	transcript, transcripts := build(m)
	for _, path := range []string{"b/s1/review/reviewer", "local:b/s1/review/reviewer"} {
		if out := run(transcript, map[string]any{"profile": path}); !strings.Contains(out, "forty-two") {
			t.Errorf("profile_transcript %s:\n%s", path, out)
		}
	}
	listed := run(transcripts, map[string]any{"path": "local:b"})
	if !strings.Contains(listed, "local:b/only-b") || !strings.Contains(listed, "local:b/s1") || strings.Contains(listed, "local:a/") {
		t.Fatalf("sessions of b:\n%s", listed)
	}
	if own := run(transcripts, map[string]any{"path": "sessions"}); !strings.Contains(own, "local:a/s1") || strings.Contains(own, "local:b/") {
		t.Fatalf("own sessions:\n%s", own)
	}
	if moved := run(transcripts, map[string]any{"path": "local:b/s1"}); !strings.Contains(moved, "profiles_moved") {
		t.Fatalf("a session path:\n%s", moved)
	}
	// A bare session is one of the caller's workspace: s1 of a has no review/reviewer.
	if out := run(transcript, map[string]any{"profile": "s1/review/reviewer"}); strings.Contains(out, "forty-two") {
		t.Fatalf("a bare session crossed into b:\n%s", out)
	}
	for _, retired := range []string{"profile:b:s1/review/reviewer", "profile:s1/review/reviewer", "session:b:s1"} {
		if out := run(transcript, map[string]any{"profile": retired}); !strings.Contains(out, "invalid_profile") {
			t.Errorf("profile_transcript %s:\n%s", retired, out)
		}
		if out := run(transcripts, map[string]any{"path": retired}); !strings.Contains(out, "invalid_path") {
			t.Errorf("transcripts %s:\n%s", retired, out)
		}
	}
	unlisted := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	transcript, transcripts = build(unlisted.messenger())
	refused, missing := run(transcripts, map[string]any{"path": "local:b"}), run(transcripts, map[string]any{"path": "local:nowhere"})
	if !strings.Contains(refused, "no_such_workspace") || strings.ReplaceAll(refused, "No workspace b", "No workspace nowhere") != missing {
		t.Fatalf("an unlisted workspace:\n%s\na missing one:\n%s", refused, missing)
	}
	if out := run(transcript, map[string]any{"profile": "local:b/s1/review/reviewer"}); strings.Contains(out, "forty-two") || !strings.Contains(out, "no_such_profile") {
		t.Fatalf("a profile of an unlisted workspace:\n%s", out)
	}
}

// The remote API serves only paths that name the workspace, the session and the profile (or, for
// transcripts, a session): the wire forms qualifyPath writes. The retired forms are refused.
func TestRemoteTranscriptPathAcceptsOnlyTheWireForms(t *testing.T) {
	for _, c := range []struct {
		tool, path string
		ok         bool
	}{
		{"profile_transcript", "local:a/s1/dev/base", true},
		{"transcripts", "local:a/s1/dev/base", true},
		{"transcripts", "local:a/s1", true},
		{"profile_transcript", "local:a/s1", false},
		{"profile_transcript", "subagent:a/s1/dev/base/sub_00000001", false},
		{"transcripts", "subagent:a/s1/dev/base/sub_00000001", false},
		{"profile_transcript", "local:a", false},
		{"transcripts", "local:a", false},
		{"profile_transcript", "s1/dev/base", false},
		{"profile_transcript", "a/s1/dev/base", false},
		{"profile_transcript", "local:a/s1/../base", false},
		{"profile_transcript", "profile:a:s1/dev/base", false},
		{"profile_transcript", "profile:s1/dev/base", false},
		{"transcripts", "session:a:s1", false},
		{"profile_transcript", "path:/etc/passwd", false},
		{"profile_transcript", "file:///etc/passwd", false},
		{"profile_transcript", "", false},
	} {
		if got := remoteTranscriptPath(c.tool, c.path); got != c.ok {
			t.Errorf("%s %q: %v, want %v", c.tool, c.path, got, c.ok)
		}
	}
}
