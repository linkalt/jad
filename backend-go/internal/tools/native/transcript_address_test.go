package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// The session references the profile tools compare: a bare session, <workspace>:<session> and the
// session path local:<workspace>/<session> the sessions listings give name one session.
func TestSameSessionRefReadsTheSessionPath(t *testing.T) {
	for _, pair := range [][2]string{
		{"local:main/demo", "main:demo"}, {"local:main/demo", "demo"}, {"local:main/demo", "local:main/demo"}, {"main:demo", "demo"},
		// local:<session> with no slash is the <workspace>:<session> form of a workspace named local.
		{"local:demo", "local:local/demo"},
	} {
		if !sameSessionRef(pair[0], pair[1]) || !sameSessionRef(pair[1], pair[0]) {
			t.Errorf("%s and %s are one session", pair[0], pair[1])
		}
	}
	for _, pair := range [][2]string{{"local:main/demo", "other:demo"}, {"local:main/demo", "local:other/demo"}, {"local:main/demo", "main:other"}, {"local:main/demo", "demo2"}} {
		if sameSessionRef(pair[0], pair[1]) {
			t.Errorf("%s and %s are not one session", pair[0], pair[1])
		}
	}
}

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

// addressFixture is the workspace main with the sessions demo (the caller's, dev/coder) and other
// (dev/reviewer, which has a sub-agent run), for the address forms of transcript and transcripts.
type addressFixture struct {
	profiles *workspaceProfiles
	runs     *SubagentManager
}

const addressRun = "sub_0000abcd"

func newAddressFixture(t *testing.T) *addressFixture {
	t.Helper()
	dir := t.TempDir()
	f := &addressFixture{profiles: &workspaceProfiles{targets: map[string]TranscriptTarget{}, sessions: []string{"demo", "other"}}, runs: NewSubagentManager()}
	runDir := filepath.Join(dir, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestTranscript(t, filepath.Join(runDir, "messages.jsonl"), userLine("run task"), answerLine(1, 1, textItem("run answer")))
	f.runs.runs[addressRun] = &subagentRun{id: addressRun, owner: "other\x00dev/reviewer", dir: runDir, done: make(chan struct{})}
	for _, key := range []string{"demo|dev/coder", "other|dev/reviewer"} {
		session, profile, _ := strings.Cut(key, "|")
		messages := filepath.Join(dir, session, profile, "messages.jsonl")
		if err := os.MkdirAll(filepath.Dir(messages), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestTranscript(t, messages, userLine(session+" question"), answerLine(1, 1, textItem(session+" answer")))
		target := TranscriptTarget{Session: session, Workspace: "main", Profile: profile, Files: TranscriptFiles{Messages: messages}}
		if session == "other" {
			target.Runs = f.runs
		}
		f.profiles.targets[key] = target
		if session == "demo" {
			f.profiles.targets["|"+profile] = target
		}
	}
	return f
}

func (f *addressFixture) resolve(t *testing.T, selector string) (string, string) {
	t.Helper()
	tool := &transcriptTool{settings: transcriptTestSettings(), profiles: f.profiles, runs: NewSubagentManager()}
	_, canonical, failure, ok := tool.resolve(context.Background(), selector, "messages", tools.ExecutionContext{CallID: "c", SessionKey: "demo\x00dev/coder"})
	if !ok {
		return "", failure.Error
	}
	return canonical, ""
}

// transcript reads a profile in each local form and a sub-agent run after the profile in each of
// them (and after its local: form), and gives the canonical path back: local:<workspace>/... and
// subagent:<workspace>/<session>/<category>/<name>/<run id>, which read the same again.
func TestTranscriptReadsEveryLocalFormAndGivesTheCanonicalPath(t *testing.T) {
	f := newAddressFixture(t)
	for selector, want := range map[string]string{
		"dev/coder":                                            "local:main/demo/dev/coder",
		"demo/dev/coder":                                       "local:main/demo/dev/coder",
		"other/dev/reviewer":                                   "local:main/other/dev/reviewer",
		"main/other/dev/reviewer":                              "local:main/other/dev/reviewer",
		"local:main/other/dev/reviewer":                        "local:main/other/dev/reviewer",
		"subagent:other/dev/reviewer/" + addressRun:            "subagent:main/other/dev/reviewer/" + addressRun,
		"subagent:main/other/dev/reviewer/" + addressRun:       "subagent:main/other/dev/reviewer/" + addressRun,
		"subagent:local:main/other/dev/reviewer/" + addressRun: "subagent:main/other/dev/reviewer/" + addressRun,
	} {
		canonical, failure := f.resolve(t, selector)
		if failure != "" || canonical != want {
			t.Errorf("%s: %q %s, want %q", selector, canonical, failure, want)
			continue
		}
		if again, failure := f.resolve(t, canonical); failure != "" || again != canonical {
			t.Errorf("%s does not read again: %q %s", canonical, again, failure)
		}
	}
	// The workspace and session reach the source as the reference it resolves.
	f.profiles.asked = nil
	f.resolve(t, "local:main/other/dev/reviewer")
	if len(f.profiles.asked) == 0 || f.profiles.asked[0] != "profile main:other dev/reviewer" {
		t.Fatalf("asked %v", f.profiles.asked)
	}
	// A cursor carries the canonical path and continues with it.
	settings := transcriptTestSettings()
	tool, err := NewTranscriptTool(settings, TranscriptFiles{}, f.profiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	cursor := encodeTranscriptCursor(transcriptCursor{Selector: "local:main/other/dev/reviewer", Source: "messages"})
	if out := callTranscripts(t, tool, `{"cursor":"`+cursor+`"}`, tools.ExecutionContext{SessionKey: "demo\x00dev/coder"}); strings.Contains(out, "invalid_path") || strings.Contains(out, "no_such_profile") || strings.Contains(out, "invalid_cursor") {
		t.Fatalf("a cursor with the canonical path: %s", out)
	}
	for _, retired := range []string{"profile:other/dev/reviewer", "session:other", "local:main", "local:main/other", "reviewer", "subagent:dev/" + addressRun} {
		if _, failure := f.resolve(t, retired); failure != "invalid_path" {
			t.Errorf("%s: %q, want invalid_path", retired, failure)
		}
	}
}

func (f *addressFixture) transcripts(t *testing.T, profiles TranscriptProfiles, arguments string) (*recordingTranscriptsOutput, string) {
	t.Helper()
	rec := &recordingTranscriptsOutput{}
	tool, err := newTranscriptsTool(transcriptsTestSettings(), TranscriptFiles{}, profiles, fakeSessions{"local:main/demo", "local:main/other"}, nil, remoteReader{}, rec)
	if err != nil {
		t.Fatal(err)
	}
	return rec, callTranscripts(t, tool, arguments, tools.ExecutionContext{SessionKey: "demo\x00dev/coder"})
}

// transcripts lists the sessions of the own workspace (sessions) or of a workspace it names
// (local:<workspace>), paged by a cursor that names the same listing; a workspace that does not
// exist, one the caller may not reach and a source that lists no workspace answer alike.
func TestTranscriptsListsTheSessionsOfAWorkspace(t *testing.T) {
	f := newAddressFixture(t)
	for _, path := range []string{"sessions", "local:main"} {
		rec, out := f.transcripts(t, f.profiles, `{"path":"`+path+`"}`)
		if len(rec.pages) != 1 || len(rec.pages[0].items) != 2 || rec.pages[0].items[0].selector != "local:main/demo" || rec.pages[0].items[1].selector != "local:main/other" {
			t.Fatalf("%s: %s", path, out)
		}
		for _, item := range rec.pages[0].items {
			if item.line != "session "+item.selector+" | path "+item.selector {
				t.Errorf("%s item line %q", path, item.line)
			}
		}
	}
	rec, _ := f.transcripts(t, f.profiles, `{"path":"local:main","limit":1}`)
	if len(rec.pages) != 1 || !rec.pages[0].more {
		t.Fatalf("one of two: %+v", rec.pages)
	}
	if level, ok := TranscriptsCursorPath(rec.pages[0].cursor); !ok || level != "local:main" {
		t.Fatalf("cursor level %q %v", level, ok)
	}
	next, out := f.transcripts(t, f.profiles, `{"cursor":"`+rec.pages[0].cursor+`"}`)
	if len(next.pages) != 1 || len(next.pages[0].items) != 1 || next.pages[0].items[0].selector != "local:main/other" {
		t.Fatalf("the next page: %s", out)
	}
	_, missing := f.transcripts(t, f.profiles, `{"path":"local:nowhere"}`)
	_, unsupported := f.transcripts(t, uniqueProfiles{&fakeTranscriptProfiles{targets: map[string]TranscriptTarget{}}}, `{"path":"local:nowhere"}`)
	if !strings.Contains(missing, "no_such_workspace") || missing != unsupported {
		t.Fatalf("missing and unsupported differ:\n%s\n%s", missing, unsupported)
	}
	if _, moved := f.transcripts(t, f.profiles, `{"path":"local:main/other"}`); !strings.Contains(moved, "profiles_moved") || !strings.Contains(moved, "local:<workspace>/<session>") {
		t.Fatalf("a session path: %s", moved)
	}
	for _, retired := range []string{"profile:dev/coder", "session:other", "local:main/other/dev", "coder"} {
		if _, out := f.transcripts(t, f.profiles, `{"path":"`+retired+`"}`); !strings.Contains(out, "invalid_path") {
			t.Errorf("%s: %s", retired, out)
		}
	}
}

// The runs of another profile are listed under its canonical path, each with the subagent: path
// transcript reads, and a cursor of the listing names the profile by its canonical path.
func TestTranscriptsRunsOfAProfileGiveCanonicalPaths(t *testing.T) {
	f := newAddressFixture(t)
	for _, path := range []string{"other/dev/reviewer", "main/other/dev/reviewer", "local:main/other/dev/reviewer"} {
		rec, out := f.transcripts(t, f.profiles, `{"path":"`+path+`"}`)
		if len(rec.pages) != 1 || rec.pages[0].what != "sub-agent runs of local:main/other/dev/reviewer" || len(rec.pages[0].items) != 1 {
			t.Fatalf("%s: %+v\n%s", path, rec.pages, out)
		}
		selector := rec.pages[0].items[0].selector
		if selector != "subagent:main/other/dev/reviewer/"+addressRun {
			t.Fatalf("%s: run path %q", path, selector)
		}
		if canonical, failure := f.resolve(t, selector); failure != "" || canonical != selector {
			t.Fatalf("the listed run path does not read: %q %s", canonical, failure)
		}
	}
	level, ok := parseTranscriptsPath("main/other/dev/reviewer")
	if !ok || level.text() != "local:main/other/dev/reviewer" || level.sessionRef() != "main:other" {
		t.Fatalf("level %+v text %q", level, level.text())
	}
	if again, ok := parseTranscriptsPath(level.text()); !ok || again != level {
		t.Fatalf("the cursor level does not read again: %+v", again)
	}
}
