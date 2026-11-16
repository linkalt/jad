package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

const patchProfile = `{
  "models": ["openai/default"],
  "model_default": "openai/default",
  "description": "old",
  "settings": {"max_tool_rounds": 7, "compaction": {"trigger_tokens": 5000, "keep_recent": 3}},
  "instructions": "be brief"
}
`

func (e editFixture) patch(t *testing.T, set string, unset ...string) (ProfileEditResult, error) {
	t.Helper()
	return e.patchAt(t, e.revision(t), set, unset...)
}

func (e editFixture) patchAt(t *testing.T, revision, set string, unset ...string) (ProfileEditResult, error) {
	t.Helper()
	request := ProfileEditRequest{Action: ProfileEditActionEdit, IfMatch: revision, Unset: unset, Audit: ProfileEditAudit{Session: "s1", CallID: "call_1", Origin: "test"}}
	if set != "" {
		request.Set = json.RawMessage(set)
	}
	return EditProfile(e.location, "dev/coder", request)
}

func (e editFixture) fileText(t *testing.T) string {
	t.Helper()
	contents, err := os.ReadFile(e.file)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

// set replaces a key in place and unset removes one; kept keys keep their order and the indent,
// a new key follows in the order given, and the history keeps the file as it was.
func TestProfileEditPatchSetAndUnsetKeepOrderAndIndent(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	before := e.fileText(t)
	result, err := e.patch(t, `{"description":"new","prompt_role":"developer"}`, "instructions")
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "models": [
    "openai/default"
  ],
  "model_default": "openai/default",
  "description": "new",
  "settings": {
    "max_tool_rounds": 7,
    "compaction": {
      "trigger_tokens": 5000,
      "keep_recent": 3
    }
  },
  "prompt_role": "developer"
}
`
	if got := e.fileText(t); got != want {
		t.Fatalf("file:\n%s\nwant:\n%s", got, want)
	}
	if !result.Changed || result.Revision != e.revision(t) || result.HistoryID == "" {
		t.Fatalf("result = %+v", result)
	}
	entry, err := readHistoryEntry(e.w, "dev/coder", result.HistoryID)
	if err != nil || entry.Previous != before {
		t.Fatalf("history entry = %+v, %v", entry, err)
	}
	if _, err := LoadSessionSettings(e.location, "dev/coder", ""); err != nil {
		t.Fatal(err)
	}
}

// A set value replaces the whole value of its key: nothing is merged into an object.
func TestProfileEditPatchReplacesNestedValuesWhole(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	if _, err := e.patch(t, `{"settings":{"max_tool_rounds":9}}`); err != nil {
		t.Fatal(err)
	}
	var file struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal([]byte(e.fileText(t)), &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Settings) != 1 || string(file.Settings["max_tool_rounds"]) != "9" {
		t.Fatalf("settings = %v: compaction must be gone, not merged", file.Settings)
	}
}

// Unsetting a missing key and setting what is already there change nothing and keep no entry.
func TestProfileEditPatchNoOpKeepsNoHistory(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	before := e.fileText(t)
	for name, run := range map[string]func() (ProfileEditResult, error){
		"missing unset": func() (ProfileEditResult, error) { return e.patch(t, "", "colour") },
		"same value":    func() (ProfileEditResult, error) { return e.patch(t, `{"description":"old"}`) },
		"both":          func() (ProfileEditResult, error) { return e.patch(t, `{"description":"old"}`, "colour") },
	} {
		result, err := run()
		if err != nil || result.Changed || result.Note != "nothing changed" || result.Revision != result.OldRevision {
			t.Fatalf("%s: %+v, %v", name, result, err)
		}
	}
	if e.fileText(t) != before || e.historyCount(t) != 0 {
		t.Fatal("a no-op patch changed the file or kept history")
	}
}

// The patch is applied to the file as it is at the matched revision: a stale if_match is a
// conflict and nothing is written.
func TestProfileEditPatchConflictsOnAStaleRevision(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	stale := e.revision(t)
	if _, err := e.patch(t, `{"description":"first"}`); err != nil {
		t.Fatal(err)
	}
	after := e.fileText(t)
	var catalogErr *CatalogError
	if _, err := e.patchAt(t, stale, `{"instructions":"x"}`); !errors.As(err, &catalogErr) || catalogErr.Kind != CatalogPreconditionFailed {
		t.Fatalf("stale patch: %v", err)
	}
	if e.fileText(t) != after || e.historyCount(t) != 1 {
		t.Fatal("a conflicting patch wrote")
	}
	// The returned revision is the next if_match.
	if _, err := e.patchAt(t, e.revision(t), `{"instructions":"x"}`); err != nil {
		t.Fatal(err)
	}
}

// The shape is checked before anything: a contradiction, a non-object set, set with contents,
// an empty patch and a patch on a revert are refused as client errors and nothing is written.
func TestProfileEditPatchShapeErrors(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	before := e.fileText(t)
	revision := e.revision(t)
	cases := map[string]ProfileEditRequest{
		"both":           {Action: ProfileEditActionEdit, IfMatch: revision, Set: json.RawMessage(`{"description":"x"}`), Unset: []string{"description"}},
		"not an object":  {Action: ProfileEditActionEdit, IfMatch: revision, Set: json.RawMessage(`[1]`)},
		"null":           {Action: ProfileEditActionEdit, IfMatch: revision, Set: json.RawMessage(`null`)},
		"with contents":  {Action: ProfileEditActionEdit, IfMatch: revision, Set: json.RawMessage(`{"description":"x"}`), Contents: json.RawMessage(patchProfile)},
		"empty set":      {Action: ProfileEditActionEdit, IfMatch: revision, Set: json.RawMessage(`{}`)},
		"nothing":        {Action: ProfileEditActionEdit, IfMatch: revision},
		"unset+contents": {Action: ProfileEditActionEdit, IfMatch: revision, Unset: []string{"description"}, Contents: json.RawMessage(patchProfile)},
		"on a revert":    {Action: ProfileEditActionRevert, IfMatch: revision, HistoryID: "000001-aaaaaaaaaaaa", Set: json.RawMessage(`{"description":"x"}`)},
	}
	for name, request := range cases {
		_, err := EditProfile(e.location, "dev/coder", request)
		var clientErr *ClientError
		if !errors.As(err, &clientErr) {
			t.Errorf("%s: %v, want a client error", name, err)
		}
	}
	if e.fileText(t) != before || e.historyCount(t) != 0 {
		t.Fatal("a refused patch wrote")
	}
}

// A patch goes through the self-edit policy and the trial load like any edit.
func TestProfileEditPatchKeepsThePolicyAndTheTrialLoad(t *testing.T) {
	e := newEditFixture(t, "", `{"profile_self_edit":"on"}`, patchProfile)
	before := e.fileText(t)
	if _, err := e.patch(t, `{"settings":{"max_run_tokens":500}}`); err == nil || !strings.Contains(err.Error(), "max_run_tokens") {
		t.Fatalf("a ceiling under on: %v", err)
	}
	if _, err := e.patch(t, `{"colour":"red"}`); err == nil {
		t.Fatal("an unknown key loaded")
	}
	if _, err := e.patch(t, `{"model_default":"openai/missing"}`); err == nil {
		t.Fatal("a missing default model loaded")
	}
	if e.fileText(t) != before || e.historyCount(t) != 0 {
		t.Fatal("a refused patch wrote")
	}
}

// A patch with documents is one change: it publishes together, and a failed trial load leaves
// both the file and the document as they were.
func TestProfileEditPatchWithDocumentsIsAtomic(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	notes := ProfileDocumentChange{Path: "notes.md", Content: text("notes")}
	own := "{profile_own}/documents/notes.md"
	request := ProfileEditRequest{Action: ProfileEditActionEdit, IfMatch: e.revision(t), Set: json.RawMessage(`{"prompt_documents":["` + own + `"]}`), Documents: []ProfileDocumentChange{notes}}
	before := e.fileText(t)
	bad := request
	bad.Set = json.RawMessage(`{"colour":"red"}`)
	if _, err := EditProfile(e.location, "dev/coder", bad); err == nil {
		t.Fatal("a bad patch loaded")
	}
	if _, err := os.Stat(e.document("notes.md")); err == nil || e.fileText(t) != before || e.historyCount(t) != 0 {
		t.Fatal("a failed trial load left the document or the file changed")
	}
	result, err := EditProfile(e.location, "dev/coder", request)
	if err != nil || !result.Changed || len(result.Documents) != 1 {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if got, _ := os.ReadFile(e.document("notes.md")); string(got) != "notes" || !strings.Contains(e.fileText(t), "prompt_documents") {
		t.Fatalf("document %q, file:\n%s", got, e.fileText(t))
	}
}

// History pages by id: before lists strictly older entries, newest first, across pages.
func TestProfileHistoryPagesByBefore(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	var ids []string
	for index := range 4 {
		result, err := e.patch(t, `{"description":"v`+strconv.Itoa(index)+`"}`)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, result.HistoryID)
	}
	page := func(limit int, before string) ProfileHistory {
		t.Helper()
		history, err := ReadProfileHistory(e.location, "dev/coder", limit, before)
		if err != nil {
			t.Fatal(err)
		}
		return history
	}
	first := page(2, "")
	if len(first.Entries) != 2 || first.Entries[0].ID != ids[3] || first.Entries[1].ID != ids[2] || !first.More {
		t.Fatalf("first page = %+v", first)
	}
	second := page(2, first.Entries[1].ID)
	if len(second.Entries) != 2 || second.Entries[0].ID != ids[1] || second.Entries[1].ID != ids[0] || second.More {
		t.Fatalf("second page = %+v", second)
	}
	if rest := page(0, ids[0]); len(rest.Entries) != 0 || rest.More {
		t.Fatalf("before the oldest = %+v", rest)
	}
	if all := page(0, ids[3]); len(all.Entries) != 3 || all.Entries[0].ID != ids[2] {
		t.Fatalf("before the newest = %+v", all)
	}
	// An id that no longer exists still splits the list by sequence.
	if gap := page(0, strings.Replace(ids[2], ids[2][strings.IndexByte(ids[2], '-')+1:], "000000000000", 1)); len(gap.Entries) != 2 || gap.Entries[0].ID != ids[1] {
		t.Fatalf("before an absent id = %+v", gap)
	}
	if _, err := ReadProfileHistory(e.location, "dev/coder", 0, "nope"); err == nil {
		t.Fatal("a malformed before was accepted")
	}
}

// An unset alone changes the file when the key is there.
func TestProfileEditPatchUnsetAlone(t *testing.T) {
	e := newEditFixture(t, "", "", patchProfile)
	result, err := e.patch(t, "", "instructions")
	if err != nil || !result.Changed || strings.Contains(e.fileText(t), "instructions") {
		t.Fatalf("%+v, %v\n%s", result, err, e.fileText(t))
	}
}
