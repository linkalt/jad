package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// profileToolFixture is a workspace with one session and the profile dev/coder, and the real
// profile_info and profile_edit tools over the resolver's port: what a run of that profile calls.
type profileToolFixture struct {
	t     *testing.T
	file  string
	own   string
	info  tools.Tool
	edit  tools.Tool
	calls int
}

const profileToolOwner = "s1\x00dev/coder"

func newProfileToolFixture(t *testing.T, profileText string) *profileToolFixture {
	t.Helper()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	w := filepath.Join(base, "w")
	writeWorkspaceTestFile(t, filepath.Join(home, ".jad", "models", "openai", "default.json"), `{"provider":"openai","model":"gpt-test","api_key_env":"FIXTURE_KEY"}`)
	writeWorkspaceTestFile(t, filepath.Join(w, ".jad", "workspace.json"), `{}`)
	writeWorkspaceTestFile(t, filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1}`)
	file := filepath.Join(w, ".jad", "profiles", "dev", "coder.json")
	writeWorkspaceTestFile(t, file, profileText)
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: w, Environment: map[string]string{"HOME": home}})
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver(loaded.Roots, map[string]string{}, CatalogConfig{SnapshotTurns: 24, MaxPageTurns: 50})
	if err != nil {
		t.Fatal(err)
	}
	actions := profileMessenger{resolver: resolver}
	info, err := native.NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{MaxEntries: 50, ScanMaxEntries: 2000, ResponseMaxBytes: 1 << 20, AllowChildren: true}, actions, actions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := native.NewProfileEditTool(actions)
	if err != nil {
		t.Fatal(err)
	}
	return &profileToolFixture{t: t, file: file, own: filepath.Join(w, ".jad", "profile-own", "dev", "coder"), info: info, edit: edit}
}

// call runs a tool as a run of the profile does, counting the call; it returns the result text.
func (f *profileToolFixture) call(tool tools.Tool, arguments string) string {
	f.t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
		f.t.Fatal(err)
	}
	if issues, err := tool.Validator.Validate([]byte(arguments)); err != nil || len(issues) != 0 {
		f.t.Fatalf("%s: schema: %v %v", arguments, issues, err)
	}
	f.calls++
	result, err := tool.ExecuteResult(context.Background(), parsed, tools.ExecutionContext{SessionKey: profileToolOwner, CallID: "call", RawArguments: []byte(arguments)})
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := tools.Render(result)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// config is the config revision, the own documents' revisions and the stored profile that one
// profile_info call of the caller's own profile shows.
func (f *profileToolFixture) config() (revision string, documents map[string]string, contents map[string]any) {
	f.t.Helper()
	out := f.call(f.info, `{}`)
	body := v2ResultBody(out)
	lines := map[string]string{}
	head, block, found := strings.Cut(body, "```json\n")
	for _, line := range strings.Split(head, "\n") {
		if label, value, ok := strings.Cut(line, ": "); ok {
			lines[label] = value
		}
	}
	var files struct {
		Documents map[string]string `json:"documents"`
	}
	if text, ok := lines["file revisions"]; ok {
		if err := json.Unmarshal([]byte(text), &files); err != nil {
			f.t.Fatalf("file revisions = %s (%v)", text, err)
		}
	}
	if err := json.Unmarshal([]byte(lines["config revision"]), &revision); !found || err != nil || revision == "" || !strings.HasSuffix(block, "\n```") {
		f.t.Fatalf("own profile = %s (%v)", out, err)
	}
	if err := json.Unmarshal([]byte(strings.TrimSuffix(block, "\n```")), &contents); err != nil {
		f.t.Fatalf("config block = %s (%v)", block, err)
	}
	return revision, files.Documents, contents
}

func (f *profileToolFixture) read(path string) string {
	f.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

type editAnswer struct {
	Changed   *bool              `json:"changed"`
	Revision  string             `json:"revision"`
	HistoryID string             `json:"history_id"`
	Files     map[string]*string `json:"files"`
	Code      string             `json:"code"`
}

func (f *profileToolFixture) answer(out string) editAnswer {
	f.t.Helper()
	var answer editAnswer
	if code := v2ResultError(out); code != "" {
		answer.Code = code
		return answer
	}
	if err := json.Unmarshal([]byte(v2ResultBody(out)), &answer); err != nil {
		f.t.Fatalf("not JSON: %s", out)
	}
	return answer
}

func jsonString(text string) string {
	encoded, _ := json.Marshal(text)
	return string(encoded)
}

// "Change the description" is two calls: profile_info, then profile_edit with the revision
// it showed. The answer's revision is the next if_match, with no config call between.
func TestProfileEditRoundTripChangeADescription(t *testing.T) {
	f := newProfileToolFixture(t, "{\n  \"description\": \"old\",\n  \"models\": [\"openai/default\"]\n}\n")
	revision, _, contents := f.config()
	if contents["description"] != "old" {
		t.Fatalf("contents = %v", contents)
	}
	answer := f.answer(f.call(f.edit, `{"if_match":`+jsonString(revision)+`,"set":{"description":"new"}}`))
	if f.calls != 2 || answer.Revision == "" || answer.Revision == revision || answer.HistoryID == "" || answer.Files != nil {
		t.Fatalf("calls %d, answer %+v", f.calls, answer)
	}
	if got := f.read(f.file); strings.TrimSuffix(got, "\n") != "{\n  \"description\": \"new\",\n  \"models\": [\n    \"openai/default\"\n  ]\n}" {
		t.Fatalf("the file = %q", got)
	}
	// The returned revision is the next if_match: a second change needs no config call.
	next := f.answer(f.call(f.edit, `{"if_match":`+jsonString(answer.Revision)+`,"unset":["description"]}`))
	if f.calls != 3 || next.Revision == "" || next.Changed != nil {
		t.Fatalf("calls %d, answer %+v", f.calls, next)
	}
	if got := f.read(f.file); strings.Contains(got, "description") {
		t.Fatalf("the file = %q", got)
	}
	// The old revision is stale now: refused, and not retried.
	stale := f.answer(f.call(f.edit, `{"if_match":`+jsonString(revision)+`,"set":{"description":"x"}}`))
	if stale.Code != "profile_revision_changed" {
		t.Fatalf("a stale revision = %+v", stale)
	}
}

// "Edit a document" is two calls too, and the file revision an edit returns is the if_match of
// the next edit of that document, again with no config call.
func TestProfileEditRoundTripEditADocument(t *testing.T) {
	f := newProfileToolFixture(t, `{"models":["openai/default"]}`)
	revision, documents, _ := f.config()
	if len(documents) != 0 {
		t.Fatalf("documents = %v", documents)
	}
	created := f.answer(f.call(f.edit, `{"if_match":`+jsonString(revision)+`,"documents":[{"path":"notes.md","content":"one"}]}`))
	first := created.Files["documents/notes.md"]
	if f.calls != 2 || first == nil || created.HistoryID == "" || f.read(filepath.Join(f.own, "documents", "notes.md")) != "one" {
		t.Fatalf("calls %d, answer %+v", f.calls, created)
	}
	// The profile file did not change, so its revision still holds.
	if created.Revision != revision {
		t.Fatalf("revision %s, was %s", created.Revision, revision)
	}
	replaced := f.answer(f.call(f.edit, `{"if_match":`+jsonString(created.Revision)+`,"documents":[{"path":"notes.md","content":"two","if_match":`+jsonString(*first)+`}]}`))
	second := replaced.Files["documents/notes.md"]
	if second == nil || *second == *first || f.read(filepath.Join(f.own, "documents", "notes.md")) != "two" {
		t.Fatalf("replace = %+v", replaced)
	}
	// A stale file revision is refused and the document is as it was.
	refused := f.answer(f.call(f.edit, `{"if_match":`+jsonString(replaced.Revision)+`,"documents":[{"path":"notes.md","content":"three","if_match":`+jsonString(*first)+`}]}`))
	if refused.Code == "" || f.read(filepath.Join(f.own, "documents", "notes.md")) != "two" {
		t.Fatalf("a stale file revision = %+v", refused)
	}
	deleted := f.answer(f.call(f.edit, `{"if_match":`+jsonString(replaced.Revision)+`,"documents":[{"path":"notes.md","delete":true,"if_match":`+jsonString(*second)+`}]}`))
	if revision, listed := deleted.Files["documents/notes.md"]; !listed || revision != nil {
		t.Fatalf("delete = %+v", deleted)
	}
	if _, err := os.Stat(filepath.Join(f.own, "documents", "notes.md")); !os.IsNotExist(err) {
		t.Fatalf("the document is still there (%v)", err)
	}
}

// A set or unset that changes the profile writes the whole file again with the indentation it had;
// a patch that changes nothing leaves the file byte for byte, makes no history entry and answers
// with the no-op shape (N1).
func TestProfileEditPatchRendersOnChangeAndLeavesTheFileOnNoop(t *testing.T) {
	text := "{\n    \"description\": \"old\",\n    \"models\": [\"openai/default\"],\n    \"settings\": {\"max_tool_rounds\": 3}\n}\n"
	f := newProfileToolFixture(t, text)
	revision, _, _ := f.config()
	// Nothing differs: the same value, and a key that is not there.
	noop := f.answer(f.call(f.edit, `{"if_match":`+jsonString(revision)+`,"set":{"description":"old"},"unset":["absent"]}`))
	if noop.Changed == nil || *noop.Changed || noop.Revision != revision || noop.HistoryID != "" {
		t.Fatalf("no-op = %+v", noop)
	}
	if f.read(f.file) != text {
		t.Fatalf("a no-op changed the file: %q", f.read(f.file))
	}
	if _, err := os.Stat(filepath.Join(f.own, "history")); !os.IsNotExist(err) {
		t.Fatalf("a no-op made a history entry (%v)", err)
	}
	// A change writes the whole file again, indented as it was (four spaces), keys in their order.
	changed := f.answer(f.call(f.edit, `{"if_match":`+jsonString(revision)+`,"set":{"description":"new"}}`))
	want := "{\n    \"description\": \"new\",\n    \"models\": [\n        \"openai/default\"\n    ],\n    \"settings\": {\n        \"max_tool_rounds\": 3\n    }\n}"
	if got := strings.TrimSuffix(f.read(f.file), "\n"); got != want || changed.HistoryID == "" || changed.Revision == revision {
		t.Fatalf("file %q (want %q), answer %+v", got, want, changed)
	}
}

// A change of the file and of a document is one change: when the profile does not load with it,
// neither is made and no history entry is kept.
func TestProfileEditMixedChangeIsAtomic(t *testing.T) {
	text := `{"models":["openai/default"]}`
	f := newProfileToolFixture(t, text)
	revision, _, _ := f.config()
	out := f.answer(f.call(f.edit, `{"if_match":`+jsonString(revision)+`,"set":{"models":["openai/missing"]},"documents":[{"path":"notes.md","content":"one"}]}`))
	if out.Code != "profile_edit_refused" {
		t.Fatalf("answer = %+v", out)
	}
	if f.read(f.file) != text {
		t.Fatalf("the file changed: %q", f.read(f.file))
	}
	if _, err := os.Stat(filepath.Join(f.own, "documents", "notes.md")); !os.IsNotExist(err) {
		t.Fatalf("the document was made (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(f.own, "history")); !os.IsNotExist(err) {
		t.Fatalf("a refused change made a history entry (%v)", err)
	}
	// With a valid change the two are made together, in one history entry.
	made := f.answer(f.call(f.edit, `{"if_match":`+jsonString(revision)+`,"set":{"description":"d"},"documents":[{"path":"notes.md","content":"one"}]}`))
	if made.HistoryID == "" || made.Files["documents/notes.md"] == nil || !strings.Contains(f.read(f.file), `"description"`) {
		t.Fatalf("answer = %+v", made)
	}
	// And a revert restores both.
	reverted := f.answer(f.call(f.edit, `{"if_match":`+jsonString(made.Revision)+`,"revert":`+jsonString(made.HistoryID)+`}`))
	if reverted.Code != "" || strings.Contains(f.read(f.file), "description") {
		t.Fatalf("revert = %+v, file %q", reverted, f.read(f.file))
	}
	if _, err := os.Stat(filepath.Join(f.own, "documents", "notes.md")); !os.IsNotExist(err) {
		t.Fatalf("the document survived the revert (%v)", err)
	}
}
