package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// workspaceProfiles is a source of one workspace "main" with several sessions that lists a
// workspace, as the host does: a session is asked as <workspace>:<session>, and a workspace
// other than "main" is not found (the one error for a missing and an unlisted workspace).
type workspaceProfiles struct {
	targets  map[string]TranscriptTarget // "<session>|<profile>"
	sessions []string
	// asked records the session of every Profile and Candidates call.
	asked []string
}

func (w *workspaceProfiles) Candidates(_ context.Context, _, session string) ([]string, []string) {
	w.asked = append(w.asked, "candidates "+session)
	bare := strings.TrimPrefix(session, "main:")
	var names []string
	for key := range w.targets {
		if name, found := strings.CutPrefix(key, bare+"|"); found {
			names = append(names, name)
		}
	}
	if names == nil {
		return nil, w.sessions
	}
	return names, nil
}

func (w *workspaceProfiles) Profile(_ context.Context, _, session, profile string) (TranscriptTarget, error) {
	w.asked = append(w.asked, "profile "+session+" "+profile)
	target, ok := w.targets[strings.TrimPrefix(session, "main:")+"|"+profile]
	if !ok {
		return TranscriptTarget{}, errors.New("no such profile")
	}
	return target, nil
}

func (w *workspaceProfiles) WorkspaceSessions(_ context.Context, _, workspace string) ([]string, error) {
	if workspace != "main" {
		return nil, errors.New("workspace not found")
	}
	paths := make([]string, 0, len(w.sessions))
	for _, session := range w.sessions {
		paths = append(paths, "local:main/"+session)
	}
	return paths, nil
}

// newWorkspaceInfoFixture is a profile_info over the sessions demo (dev/coder, dev/reviewer) and
// other (dev/reviewer, ops/never) of the workspace main, newest transcript first in this order.
func newWorkspaceInfoFixture(t *testing.T, settings sessionfs.ExtensionProfileInfoSettings) (*profileInfoFixture, *workspaceProfiles) {
	t.Helper()
	f := newProfileInfoFixture(t, settings)
	w := &workspaceProfiles{targets: map[string]TranscriptTarget{}, sessions: []string{"demo", "other"}}
	dir := t.TempDir()
	for index, key := range []string{"demo|dev/coder", "demo|dev/reviewer", "other|dev/reviewer", "other|ops/never"} {
		session, profile, _ := strings.Cut(key, "|")
		folder := filepath.Join(dir, session, profile)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		messages := filepath.Join(folder, "messages.jsonl")
		if err := os.WriteFile(messages, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-time.Duration(index+1) * time.Hour)
		if err := os.Chtimes(messages, when, when); err != nil {
			t.Fatal(err)
		}
		w.targets[key] = TranscriptTarget{Session: session, Workspace: "main", Profile: profile, Files: TranscriptFiles{Messages: messages}}
	}
	f.profiles = w
	f.tool = f.build(t, settings)
	return f, w
}

// local:<workspace> lists the profiles of every session of the workspace, newest first, with the
// canonical path of each; local:<workspace>/<session> lists one session.
func TestProfileInfoListsAWorkspaceAndASession(t *testing.T) {
	f, w := newWorkspaceInfoFixture(t, profileInfoTestSettings())
	want := "local:main/demo/dev/coder,local:main/demo/dev/reviewer,local:main/other/dev/reviewer,local:main/other/ops/never"
	if got := strings.Join(infoPaths(f.page(t, `{"path":"local:main"}`, tools.ExecutionContext{})), ","); got != want {
		t.Fatalf("workspace listing = %s", got)
	}
	for _, path := range []string{"local:main/other", "local:main/demo"} {
		wantSession := "local:main/other/dev/reviewer,local:main/other/ops/never"
		if path == "local:main/demo" {
			wantSession = "local:main/demo/dev/coder,local:main/demo/dev/reviewer"
		}
		if got := strings.Join(infoPaths(f.page(t, `{"path":"`+path+`"}`, tools.ExecutionContext{})), ","); got != wantSession {
			t.Fatalf("%s = %s, want %s", path, got, wantSession)
		}
	}
	// The session is asked of the source as <workspace>:<session>.
	if !strings.Contains(strings.Join(w.asked, "|"), "candidates main:other") {
		t.Fatalf("asked %v", w.asked)
	}
	// A listing takes no section; a filter applies to the profile name in every session.
	if out := f.call(t, `{"path":"local:main","section":"config"}`, tools.ExecutionContext{}); !strings.Contains(out, `"error":"invalid_input"`) {
		t.Fatalf("section on a workspace listing = %s", out)
	}
	got := infoPaths(f.page(t, `{"path":"local:main","filters":["reviewer"]}`, tools.ExecutionContext{}))
	if strings.Join(got, ",") != "local:main/demo/dev/reviewer,local:main/other/dev/reviewer" {
		t.Fatalf("filtered workspace listing = %v", got)
	}
}

// The same profile name in two sessions is two items: the cursor continues after the item's path,
// not its name, and carries the workspace.
func TestProfileInfoWorkspaceListingPagesAcrossSessions(t *testing.T) {
	f, _ := newWorkspaceInfoFixture(t, profileInfoTestSettings())
	var got []string
	arguments := `{"path":"local:main","limit":1}`
	for pages := 0; pages < 6; pages++ {
		page := f.page(t, arguments, tools.ExecutionContext{})
		if len(page.Items) != 1 {
			t.Fatalf("page %d = %+v", pages, page)
		}
		got = append(got, page.Items[0].Path)
		if page.Cursor == "" {
			break
		}
		cursor, ok := decodeProfileInfoCursor[profileInfoListCursor](page.Cursor)
		if !ok || cursor.Workspace != "main" || cursor.Session != "" || !strings.HasPrefix(cursor.Name, "local:main/") {
			t.Fatalf("cursor = %+v", cursor)
		}
		arguments = `{"cursor":"` + page.Cursor + `","limit":1}`
	}
	want := "local:main/demo/dev/coder,local:main/demo/dev/reviewer,local:main/other/dev/reviewer,local:main/other/ops/never"
	if strings.Join(got, ",") != want {
		t.Fatalf("pages = %v", got)
	}
}

// The scan limit counts the profiles of every session of the workspace.
func TestProfileInfoWorkspaceListingHonoursTheScanLimit(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.ScanMaxEntries = 3
	f, _ := newWorkspaceInfoFixture(t, settings)
	if out := f.call(t, `{"path":"local:main"}`, tools.ExecutionContext{}); !strings.Contains(out, `"error":"too_many"`) {
		t.Fatalf("workspace listing over the scan limit = %s", out)
	}
	if out := f.call(t, `{"path":"local:main","filters":["coder","never"]}`, tools.ExecutionContext{}); strings.Contains(out, `"error"`) {
		t.Fatalf("a filtered workspace listing = %s", out)
	}
	if out := f.call(t, `{"path":"local:main/demo"}`, tools.ExecutionContext{}); strings.Contains(out, `"error"`) {
		t.Fatalf("one session under the limit = %s", out)
	}
}

// A workspace that cannot be listed (missing, unlisted, or a source that lists none) and a session
// that does not exist are not found, and the answers of a missing and a refused workspace are the same.
func TestProfileInfoUnknownWorkspaceAndSessionAreNotFound(t *testing.T) {
	f, _ := newWorkspaceInfoFixture(t, profileInfoTestSettings())
	missing := f.call(t, `{"path":"local:nowhere"}`, tools.ExecutionContext{})
	refused := f.call(t, `{"path":"local:locked"}`, tools.ExecutionContext{})
	if !strings.Contains(missing, `"error":"no_such_workspace"`) || strings.ReplaceAll(missing, "nowhere", "x") != strings.ReplaceAll(refused, "locked", "x") {
		t.Fatalf("missing = %s, refused = %s", missing, refused)
	}
	if out := f.call(t, `{"path":"local:main/nobody"}`, tools.ExecutionContext{}); !strings.Contains(out, `"error":"no_such_session"`) {
		t.Fatalf("unknown session = %s", out)
	}
	// A source without a workspace listing answers as for a workspace that does not exist.
	plain := newProfileInfoFixture(t, profileInfoTestSettings())
	if out := plain.call(t, `{"path":"local:main"}`, tools.ExecutionContext{}); !strings.Contains(out, `"error":"no_such_workspace"`) {
		t.Fatalf("source without a workspace listing = %s", out)
	}
}

// A profile of another session or workspace is read by every address form of the grammar, and its
// summary names it by the canonical path.
func TestProfileInfoSummaryReadsEveryLocalForm(t *testing.T) {
	f, w := newWorkspaceInfoFixture(t, profileInfoTestSettings())
	tokens := int64(5)
	f.actions.tokens = &tokens
	for path, session := range map[string]string{
		"other/dev/reviewer":                  "other",
		"main/other/dev/reviewer":             "main:other",
		"local:main/other/dev/reviewer":       "main:other",
		"local:main/demo/dev/reviewer":        "main:demo",
		"demo/dev/reviewer":                   "demo",
		"dev/reviewer":                        "demo",
		"local:other-workspace/x/dev/coder":   "other-workspace:x",
		"other-workspace/x/dev/coder/extra/y": "",
	} {
		w.asked, f.actions.calls = nil, nil
		out := f.call(t, `{"path":"`+path+`"}`, tools.ExecutionContext{})
		if session == "" {
			if !strings.Contains(out, `"error":"invalid_path"`) {
				t.Errorf("%s = %s, want invalid_path", path, out)
			}
			continue
		}
		if len(f.actions.calls) != 1 || !strings.HasPrefix(f.actions.calls[0], "info "+session+" ") {
			t.Errorf("%s: calls %v, want the session %s", path, f.actions.calls, session)
		}
	}
	out := f.call(t, `{"path":"main/other/dev/reviewer"}`, tools.ExecutionContext{})
	if !strings.Contains(out, `"path":"local:main/other/dev/reviewer"`) {
		t.Fatalf("summary = %s", out)
	}
}

// The profile: prefix and the session:<id> form are no addresses any more, nor is a bare name or a
// path of three segments after local:.
func TestProfileInfoRefusesTheRetiredAndMalformedForms(t *testing.T) {
	f, _ := newWorkspaceInfoFixture(t, profileInfoTestSettings())
	for _, path := range []string{"profile:dev/reviewer", "profile:demo/dev/reviewer", "profile:", "session:demo", "session:", "reviewer", "local:a/b/c", "local:", "local:main/demo/dev/reviewer/extra", "a/b/c/d/e", "local:main/../x"} {
		encoded, _ := json.Marshal(path)
		out := f.call(t, `{"path":`+string(encoded)+`}`, tools.ExecutionContext{})
		if !strings.Contains(out, `"error":"invalid_path"`) || strings.Contains(out, "profile:") || strings.Contains(out, "session:<id>") {
			t.Errorf("path %q = %s", path, out)
		}
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a refused path reached the port: %v", f.actions.calls)
	}
}

// The own profile is the same profile whichever form names it: its config is shown.
func TestProfileInfoOwnProfileInEveryFormIsSelf(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.actions.config = sessionfs.ProfileConfig{Revision: "r1", Contents: json.RawMessage(`{}`)}
	for _, path := range []string{"dev/coder", "demo/dev/coder", "main/demo/dev/coder", "local:main/demo/dev/coder"} {
		if out := f.call(t, `{"path":"`+path+`","section":"config"}`, tools.ExecutionContext{}); strings.Contains(out, "profile_config_self_only") || !strings.Contains(out, `"revision"`) {
			t.Errorf("config of own profile %s = %s", path, out)
		}
	}
	for _, path := range []string{"other/dev/coder", "main/other/dev/coder", "local:main/other/dev/coder", "dev/reviewer"} {
		if out := f.call(t, `{"path":"`+path+`","section":"config"}`, tools.ExecutionContext{}); !strings.Contains(out, "profile_config_self_only") {
			t.Errorf("config of %s = %s", path, out)
		}
	}
}
