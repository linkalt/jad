package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/tools"
)

// uniqueProfiles lists each profile once, as the real source does; the fake keys every
// profile twice so that an empty session name resolves.
type uniqueProfiles struct{ *fakeTranscriptProfiles }

// fakeProfilesMu guards the fake's record of lookups, which concurrent calls append to.
var fakeProfilesMu sync.Mutex

// listFixtureWorkspace is the workspace of the fixture's sessions. The fake reads a session written
// <workspace>:<session> of that workspace as the bare session, as a host of one workspace does.
const listFixtureWorkspace = "main"

func bareListSession(session string) string {
	return strings.TrimPrefix(session, listFixtureWorkspace+":")
}

func (u uniqueProfiles) Profile(ctx context.Context, owner, session, profile string) (TranscriptTarget, error) {
	fakeProfilesMu.Lock()
	defer fakeProfilesMu.Unlock()
	return u.fakeTranscriptProfiles.Profile(ctx, owner, bareListSession(session), profile)
}

func (u uniqueProfiles) Candidates(ctx context.Context, owner, session string) ([]string, []string) {
	profiles, sessions := u.fakeTranscriptProfiles.Candidates(ctx, owner, bareListSession(session))
	seen := map[string]bool{}
	var unique []string
	for _, name := range profiles {
		if !seen[name] {
			seen[name] = true
			unique = append(unique, name)
		}
	}
	return unique, sessions
}

// listFixture is a session "demo" whose profiles have transcripts of known age and size.
type listFixture struct {
	dir      string
	profiles *fakeTranscriptProfiles
}

const listCaller = "demo\x00dev/coder"

func (f *listFixture) addProfile(t *testing.T, session, profile, content string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(f.dir, session, profile)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	messages := filepath.Join(dir, "messages.jsonl")
	if content != "" {
		if err := os.WriteFile(messages, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(messages, when, when); err != nil {
			t.Fatal(err)
		}
	}
	f.profiles.targets[session+"|"+profile] = TranscriptTarget{Session: session, Workspace: listFixtureWorkspace, Profile: profile, Files: TranscriptFiles{Messages: messages, Backup: filepath.Join(dir, "messages.backup.jsonl")}}
	if session == "demo" {
		f.profiles.targets["|"+profile] = f.profiles.targets[session+"|"+profile]
	}
	return messages
}

func newListFixture(t *testing.T) *listFixture {
	t.Helper()
	f := &listFixture{dir: t.TempDir(), profiles: &fakeTranscriptProfiles{targets: map[string]TranscriptTarget{}}}
	f.addProfile(t, "demo", "dev/coder", "{\"type\":\"message\"}\n", time.Minute)
	f.addProfile(t, "demo", "dev/reviewer", "{\"type\":\"message\"}\n{\"type\":\"message\"}\n", time.Hour)
	f.addProfile(t, "demo", "ops/never", "", 0)
	return f
}

// callToolArguments runs tool with the JSON object arguments and renders the result.
func callToolArguments(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) string {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
		t.Fatal(err)
	}
	if execution.CallID == "" {
		execution.CallID = "call_1"
	}
	res, err := tool.ExecuteResult(context.Background(), parsed, execution)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
