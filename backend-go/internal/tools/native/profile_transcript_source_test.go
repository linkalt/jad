package native

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

func TestParseProfileTranscriptSource(t *testing.T) {
	cases := []struct {
		text string
		kind ptSourceKind
		tag  string
		path string
		ok   bool
	}{
		{"", ptSourceCombined, "", "", true},
		{"  ", ptSourceCombined, "", "", true},
		{"default", ptSourceDefault, "", "", true},
		{"Messages", ptSourceDefault, "", "", true},
		{"messages.jsonl", ptSourceDefault, "", "", true},
		{"backup", ptSourceBackup, "", "", true},
		{"BACKUP", ptSourceBackup, "", "", true},
		{"messages.backup.jsonl", ptSourceBackup, "", "", true},
		{"test", ptSourceTag, "test", "", true},
		{"messages.test.jsonl", ptSourceTag, "test", "", true},
		{"a.b-c_d", ptSourceTag, "a.b-c_d", "", true},
		{"file://messages.jsonl", ptSourceFile, "", "messages.jsonl", true},
		{"FILE:///tmp/x/messages.jsonl", ptSourceFile, "", "/tmp/x/messages.jsonl", true},
		{"file://", 0, "", "", false},
		{"../x", 0, "", "", false},
		{"a/b", 0, "", "", false},
		{"-x", 0, "", "", false},
		{"messages.default.jsonl", 0, "", "", false},
		{"messages..jsonl", 0, "", "", false},
		{"/etc/passwd", 0, "", "", false},
	}
	for _, tc := range cases {
		spec, ok := parseProfileTranscriptSource(tc.text)
		if ok != tc.ok || ok && (spec.kind != tc.kind || spec.tag != tc.tag || spec.path != tc.path) {
			t.Errorf("%q: %+v %v, want kind %d tag %q path %q ok %v", tc.text, spec, ok, tc.kind, tc.tag, tc.path, tc.ok)
		}
	}
}

// Each source reads its own file: the default and the backup alone are read as they are (no
// dedup), a tag is a file of the profile state folder.
func TestProfileTranscriptSources(t *testing.T) {
	f := newPTFixture(t)
	ptTestWrite(t, f.dir+"/messages.test.jsonl", ptTestUser("test question"), ptTestResponse(1, 1, ptTestMessage("test answer")))
	for _, source := range []string{"default", "messages", "messages.jsonl", "DEFAULT"} {
		if out := f.call(map[string]any{"source": source}); !strings.HasPrefix(out.body, "3.1 user: third question\n") || strings.Contains(out.body, "backup") {
			t.Errorf("source %q: %q", source, out.body)
		}
	}
	backup := f.call(map[string]any{"source": "messages.backup.jsonl"})
	if lines := backup.lines(); len(lines) != 11 || lines[0] != "1.1 user: first question about alpha" || lines[len(lines)-1] != "4.1 user: fourth only user [backup]" {
		t.Fatalf("backup = %q", backup.body)
	}
	for _, source := range []string{"test", "messages.test.jsonl"} {
		if out := f.call(map[string]any{"source": source}); out.body != "1.1 user: test question\n1.2 assistant: test answer" {
			t.Errorf("source %q: %q", source, out.body)
		}
	}
	if out := f.call(map[string]any{"source": "../messages.jsonl"}); out.errorCode() != "invalid_source" {
		t.Fatalf("traversal: %v", out.head)
	}
}

// file:// is off unless allow_file; it ignores profile (and says so), reads a path by the read
// path rules, and takes an empty file as an empty transcript.
func TestProfileTranscriptFileSource(t *testing.T) {
	f := newPTFixture(t)
	other := filepath.Join(f.dir, "elsewhere.jsonl")
	ptTestWrite(t, other, ptTestUser("from a file"), ptTestResponse(1, 1, ptTestMessage("file answer")))
	if out := f.call(map[string]any{"source": "file://elsewhere.jsonl"}); out.errorCode() != "transcript_file_disabled" {
		t.Fatalf("off: %v", out.head)
	}
	f.settings.AllowFile = true
	out := f.call(map[string]any{"source": "file://elsewhere.jsonl", "profile": "dev/nobody"})
	if out.body != "1.1 user: from a file\n1.2 assistant: file answer" {
		t.Fatalf("body = %q", out.body)
	}
	if ignored, _ := out.head["ignored"].([]any); len(ignored) != 1 || ignored[0] != "profile" {
		t.Fatalf("head = %v", out.head)
	}
	if len(f.profiles.asked) != 0 {
		t.Fatalf("profile was looked up: %v", f.profiles.asked)
	}
	if got := f.call(map[string]any{"source": "file://" + other, "get_part": []any{"1.2"}}).body; got != "== 1.2 assistant\nfile answer" {
		t.Fatalf("absolute path: %q", got)
	}
	// The cursor of a file read reads the file again.
	f.settings.MaxListEntries = 1
	page := f.call(map[string]any{"source": "file://elsewhere.jsonl"})
	if page.cursor() == "" || f.call(map[string]any{"cursor": page.cursor()}).body != "1.1 user: from a file" {
		t.Fatalf("page = %q", page.text)
	}
	f.settings.AllowFile = false
	if out := f.call(map[string]any{"cursor": page.cursor()}); out.errorCode() != "transcript_file_disabled" {
		t.Fatalf("cursor after the switch went off: %v", out.head)
	}
	f.settings.AllowFile = true
	empty := filepath.Join(f.dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out := f.call(map[string]any{"source": "file://empty.jsonl"}); out.errorCode() != "no_matching_parts" {
		t.Fatalf("empty file: %v", out.head)
	}
	notes := filepath.Join(f.dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := f.call(map[string]any{"source": "file://notes.txt"}); out.errorCode() != "not_a_transcript" {
		t.Fatalf("text file: %v", out.head)
	}
	if out := f.call(map[string]any{"source": "file://" + f.dir}); out.errorCode() != "not_a_transcript" {
		t.Fatalf("directory: %v", out.head)
	}
	if out := f.call(map[string]any{"source": "file://missing.jsonl"}); out.errorCode() != "not_found" {
		t.Fatalf("missing: %v", out.head)
	}
}

// file:// goes through the read path rules: a denied or hidden path, and a link to one.
func TestProfileTranscriptFileSourceHonoursPathRules(t *testing.T) {
	f := newPTFixture(t)
	f.settings.AllowFile = true
	secret := filepath.Join(f.dir, "secret")
	if err := os.MkdirAll(secret, 0o755); err != nil {
		t.Fatal(err)
	}
	ptTestWrite(t, filepath.Join(secret, "messages.jsonl"), ptTestUser("secret"))
	if err := os.Symlink(secret, filepath.Join(f.dir, "link")); err != nil {
		t.Fatal(err)
	}
	f.settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: secret}}}
	for _, source := range []string{"file://secret/messages.jsonl", "file://link/messages.jsonl"} {
		if out := f.call(map[string]any{"source": source}); out.errorCode() != "path_denied" || strings.Contains(out.text, "secret\"") {
			t.Errorf("%s: %v", source, out.head)
		}
	}
	f.settings.Policy = sessionfs.NativePathPolicy{Hidden: []string{secret}}
	if out := f.call(map[string]any{"source": "file://secret/messages.jsonl"}); out.errorCode() != "not_found" {
		t.Fatalf("hidden: %v", out.head)
	}
	// The path rules also bind the profile's own files.
	f.settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: f.backup}}}
	if out := f.call(map[string]any{}); out.errorCode() != "path_denied" {
		t.Fatalf("own backup denied: %v", out.head)
	}
	if out := f.call(map[string]any{"source": "default"}); out.errorCode() != "" {
		t.Fatalf("own default: %v", out.head)
	}
}
