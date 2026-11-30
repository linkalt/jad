package sessionfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkKeys(t *testing.T, k keysFixture) CheckReport {
	t.Helper()
	config, err := k.f.load(k.w)
	if err != nil {
		t.Fatal(err)
	}
	report, err := CheckLayout(config.Roots, nil)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func problemText(report CheckReport) string {
	var all []string
	for _, problem := range report.Problems {
		all = append(all, problem.Kind+" "+problem.ID+": "+problem.Message)
	}
	return strings.Join(all, "\n")
}

// jad check reads the bindings and the key files of the workspace layout: a binding that does not
// parse, a key file that is open or names a binding that is not valid, and a session whose
// remote_keys cannot be used are problems; none of them repeats the secret.
func TestCheckReportsBrokenBindingsAndKeys(t *testing.T) {
	k := newKeysFixture(t, `{"remote_keys":["ka"]}`, "", "")
	if report := checkKeys(t, k); len(report.Problems) != 0 {
		t.Fatalf("a valid layout: %s", problemText(report))
	}
	wsPut(t, filepath.Join(k.f.global, "remotes", "boxb.json"), `{"kind":"remote","remote":{"url":"http://10.0.0.2:8787","allow_insecure_tcp":true,"workspace":"proj","token_env":"JAD_REMOTE_X"}}`)
	_ = os.Chmod(filepath.Join(k.f.global, "auth", "keys", "ka.json"), 0o644)
	wsPut(t, filepath.Join(k.f.global, "auth", "keys", "orphan.json"), `{"kind":"remote_key","binding":"gone","token":"`+keySecret+`"}`)
	report := checkKeys(t, k)
	text := problemText(report)
	for _, want := range []string{
		"remote.token_env was removed with workspace layout v1",
		"key ka: the key file must not be readable by group or others",
		"key orphan is for binding gone, which has no valid file",
		"remote_keys",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, keySecret) {
		t.Fatalf("the secret is in the report:\n%s", text)
	}
}

// A keyed binding that remote.access closes is a note, not a problem: no tool of this server uses
// it. A keyed binding that stays open gets no note.
func TestCheckNotesAKeyedBindingClosedByRemoteAccess(t *testing.T) {
	k := newKeysFixture(t, `{"remote_keys":["ka","kb"]}`, "", "")
	wsPut(t, filepath.Join(k.f.global, "remotes", "boxb.json"), `{"kind":"remote","remote":{"url":"http://10.0.0.2:8787","allow_insecure_tcp":true,"workspace":"proj","access":"none"}}`)
	report := checkKeys(t, k)
	if len(report.Problems) != 0 {
		t.Fatalf("problems: %s", problemText(report))
	}
	if len(report.Notes) != 1 || !strings.Contains(report.Notes[0], "key for binding boxb, but its remote.access is \"none\"") || strings.Contains(report.Notes[0], "boxa") {
		t.Fatalf("notes: %q", report.Notes)
	}
}

// A session file that still sets the removed category (T-041) is a note, not a problem, once per
// file; a file without it gets none. jad check never rewrites the file.
func TestCheckNotesASessionThatStillSetsTheRemovedCategory(t *testing.T) {
	k := newKeysFixture(t, `{}`, `{"schema_version":1,"category":"work"}`, "")
	wsPut(t, filepath.Join(k.w, ".jad", "sessions", "clean.json"), `{"schema_version":1}`)
	path := filepath.Join(k.w, ".jad", "sessions", "s1.json")
	before, _ := os.ReadFile(path)
	report := checkKeys(t, k)
	if len(report.Problems) != 0 {
		t.Fatalf("problems: %s", problemText(report))
	}
	var notes []string
	for _, note := range report.Notes {
		if strings.Contains(note, "category") {
			notes = append(notes, note)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "s1.json") || !strings.Contains(notes[0], "delete the line") {
		t.Fatalf("category notes = %q, want one for s1.json only", notes)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("jad check rewrote the session file")
	}
}
