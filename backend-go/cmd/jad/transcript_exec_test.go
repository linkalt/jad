package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/tools/native"
)

// These tests run "jad transcript read" and "jad transcript list" in process, through
// dispatchCommand, with the JAD_* variables an exec run has.

const execSecret = "sk-test-secret"

func execUserLine(text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": text}}, "__agent_session_input_batch_id": "b", "__agent_session_input_batch_index": 0})
	return string(raw)
}

func execAnswerLine(turn int, text string) string {
	item := map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}
	raw, _ := json.Marshal(map[string]any{"type": "response.completed", "session_turn": turn, "session_step": 1, "response": map[string]any{"id": "r", "output": []any{item}}})
	return string(raw)
}

func execWriteFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// execFixture is the files of an exec run: a transcript, its backup, and sub-agent storage
// with two finished runs. Every JAD_* variable it needs is set; the others are cleared.
type execFixture struct {
	root, messages, backup, storage string
	runs                            []string
}

func newExecFixture(t *testing.T) execFixture {
	t.Helper()
	root := t.TempDir()
	f := execFixture{
		root:     root,
		messages: filepath.Join(root, "state", "messages.jsonl"),
		backup:   filepath.Join(root, "state", "messages.backup.jsonl"),
		storage:  filepath.Join(root, "state", "subagents"),
		runs:     []string{"sub_aaaaaaaa", "sub_bbbbbbbb"},
	}
	// The own transcript carries the marker "strip-local" blanks, to show read never changes it.
	execWriteFile(t, f.messages, execUserLine("hello one"), execAnswerLine(1, "answer one"), execUserLine("hello two"), execAnswerLine(2, "answer two"))
	execWriteFile(t, f.backup, execUserLine("old question"), execAnswerLine(1, "old answer"))
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for index, id := range f.runs {
		dir := filepath.Join(f.storage, fmt.Sprintf("call_%d-0a1b2c3d", index))
		execWriteFile(t, filepath.Join(dir, "messages.jsonl"), execUserLine("task of "+id), execAnswerLine(1, "child answer of "+id))
		manifest, _ := json.Marshal(map[string]any{
			"version": 1, "id": id, "owner": "real-session\x00real/profile", "agent": "explorer", "task": "t", "state": "done",
			"started_at": started.Add(time.Duration(index) * time.Minute), "ended_at": started.Add(time.Duration(index)*time.Minute + time.Second), "dir": dir,
		})
		execWriteFile(t, filepath.Join(f.storage, ".runs", id+".json"), string(manifest))
	}
	f.env(t, map[string]string{"JAD_MESSAGES_FILE": f.messages, "JAD_MESSAGES_BACKUP_FILE": f.backup, "JAD_SUBAGENTS_STATE_DIR": f.storage, "JAD_WORKSPACE_DIR": root})
	return f
}

// env sets the variables a command reads; one not given is empty, which is unset.
func (f execFixture) env(t *testing.T, values map[string]string) {
	t.Helper()
	for _, name := range []string{"JAD_MESSAGES_FILE", "JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_STATE_DIR", "JAD_WORKSPACE_DIR"} {
		t.Setenv(name, values[name])
	}
}

type execResult struct {
	stdout, stderr string
	code           int
}

func (r execResult) head(t *testing.T) map[string]any {
	t.Helper()
	line, _, _ := strings.Cut(r.stdout, "\n")
	var head map[string]any
	if err := json.Unmarshal([]byte(line), &head); err != nil {
		t.Fatalf("the first line is not a JSON head: %q", r.stdout)
	}
	return head
}

func (r execResult) body() string {
	_, body, _ := strings.Cut(r.stdout, "\n")
	return body
}

func execCode(err error) int {
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exitError); ok {
		return exit.code
	}
	return -1
}

func runExec(t *testing.T, stdin string, args ...string) execResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	streams := commandStreams{stdin: strings.NewReader(stdin), stdout: &stdout, stderr: &stderr}
	err := dispatchCommand(append([]string{"transcript"}, args...), streams)
	return execResult{stdout: stdout.String(), stderr: stderr.String(), code: execCode(err)}
}

func (r execResult) wantError(t *testing.T, code int, errorCode string) map[string]any {
	t.Helper()
	head := r.head(t)
	if r.code != code || head["error"] != errorCode {
		t.Fatalf("exit %d head %v, want exit %d error %q (stdout %q, stderr %q)", r.code, head, code, errorCode, r.stdout, r.stderr)
	}
	return head
}

func (r execResult) wantOK(t *testing.T) {
	t.Helper()
	if _, failed := r.head(t)["error"]; failed || r.code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestTranscriptExecReadsOwnBackupFileAndParts(t *testing.T) {
	f := newExecFixture(t)

	// No source: backup and default together; the backup turns the default file holds again are
	// shown once, from the default file.
	own := runExec(t, "", "read")
	own.wantOK(t)
	if !strings.Contains(own.body(), "1.1 user: hello one") || !strings.Contains(own.body(), "2.2 assistant: answer two") || strings.Contains(own.body(), "old question") {
		t.Fatalf("own transcript:\n%s", own.stdout)
	}
	backup := runExec(t, "", "read", `{"source":"backup"}`)
	backup.wantOK(t)
	if !strings.Contains(backup.body(), "1.1 user: old question") || strings.Contains(backup.body(), "hello one") {
		t.Fatalf("backup:\n%s", backup.stdout)
	}
	byFile := runExec(t, "", "read", `{"source":"file://`+f.backup+`"}`)
	byFile.wantOK(t)
	if !strings.Contains(byFile.body(), "old answer") {
		t.Fatalf("file://:\n%s", byFile.stdout)
	}
	// The messages file of a sub-agent run is a transcript like any other file.
	child := runExec(t, "", "read", `{"source":"file://`+filepath.Join(f.storage, "call_1-0a1b2c3d", "messages.jsonl")+`"}`)
	child.wantOK(t)
	if !strings.Contains(child.body(), "task of sub_bbbbbbbb") {
		t.Fatalf("a run's file:\n%s", child.stdout)
	}
	// Part reads and filters, and a tool error: the exit code comes from the head's error key.
	detail := runExec(t, "", "read", `{"get_part":["1.2"]}`)
	detail.wantOK(t)
	if !strings.Contains(detail.body(), "answer one") {
		t.Fatalf("get_part:\n%s", detail.stdout)
	}
	runExec(t, "", "read", `{"part":["user"],"turn_part":["1","2.1"]}`).wantOK(t)
	runExec(t, "", "read", `{"search":["answer"]}`).wantOK(t)
	missing := runExec(t, "", "read", `{"turn_part":["9"]}`)
	missing.wantError(t, 1, "no_matching_parts")
	if strings.Contains(missing.stdout, f.root) {
		t.Fatalf("an error head names a path:\n%s", missing.stdout)
	}
	runExec(t, "", "read", `{"get_part":["3-4"]}`).wantError(t, 1, "invalid_get_part")
}

func TestTranscriptExecFileReadsOutsideTheWorkspace(t *testing.T) {
	f := newExecFixture(t)
	elsewhere := filepath.Join(t.TempDir(), "other", "messages.jsonl")
	execWriteFile(t, elsewhere, execUserLine("elsewhere question"), execAnswerLine(1, "elsewhere answer"))
	f.env(t, map[string]string{"JAD_WORKSPACE_DIR": f.root})
	// No JAD_MESSAGES_FILE is needed for file://, and the file is outside JAD_WORKSPACE_DIR.
	result := runExec(t, "", "read", `{"source":"file://`+elsewhere+`"}`)
	result.wantOK(t)
	if !strings.Contains(result.body(), "elsewhere question") {
		t.Fatalf("outside path:\n%s", result.stdout)
	}
	if strings.Contains(result.stdout, elsewhere) {
		t.Fatalf("the output names the path:\n%s", result.stdout)
	}
	// profile is ignored with file://, and the head says so.
	ignored := runExec(t, "", "read", `{"profile":"cat/name","source":"file://`+elsewhere+`"}`)
	ignored.wantOK(t)
	if got := fmt.Sprint(ignored.head(t)["ignored"]); got != "[profile]" {
		t.Fatalf("ignored = %s:\n%s", got, ignored.stdout)
	}
	// A relative path is taken from JAD_WORKSPACE_DIR.
	relative := runExec(t, "", "read", `{"source":"file://state/messages.jsonl"}`)
	relative.wantOK(t)
	// Any file that is not a transcript is refused.
	notes := filepath.Join(f.root, "notes.txt")
	if err := os.WriteFile(notes, []byte("not a transcript\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runExec(t, "", "read", `{"source":"file://`+notes+`"}`).wantError(t, 1, "not_a_transcript")
}

func TestTranscriptExecInputComesFromOneArgumentOrStdin(t *testing.T) {
	newExecFixture(t)

	fromStdin := runExec(t, `{"turn_part":["1"]}`, "read")
	fromStdin.wantOK(t)
	fromArgument := runExec(t, "", "read", `{"turn_part":["1"]}`)
	fromArgument.wantOK(t)
	if fromStdin.stdout != fromArgument.stdout {
		t.Fatalf("stdin and argument differ:\n%s\n%s", fromStdin.stdout, fromArgument.stdout)
	}
	// Blank input in one place does not count as input.
	runExec(t, "  \n", "read", `{"turn_part":["1"]}`).wantOK(t)
	runExec(t, `{"turn_part":["1"]}`, "read", " ").wantOK(t)
	runExec(t, "", "read").wantOK(t)

	both := runExec(t, `{"turn_part":["1"]}`, "read", `{"turn_part":["2"]}`)
	both.wantError(t, exitUsage, "validation_failed")
	if both.stderr != "" {
		t.Fatalf("a usage error must be on stdout only, stderr: %q", both.stderr)
	}
	runExec(t, "", "read", `{}`, `{}`).wantError(t, exitUsage, "validation_failed")
	// A terminal is not read: /dev/null is a character device, as a terminal is.
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Skip("no " + os.DevNull)
	}
	defer null.Close()
	var stdout bytes.Buffer
	if err := dispatchCommand([]string{"transcript", "read", `{"turn_part":["1"]}`}, commandStreams{stdin: null, stdout: &stdout, stderr: &bytes.Buffer{}}); err != nil {
		t.Fatalf("a character device as stdin: %v", err)
	}
}

func TestTranscriptExecValidationIsExitTwoWithAHeadOnStdout(t *testing.T) {
	newExecFixture(t)
	cases := map[string][]string{
		"unknown key":        {"read", `{"turn":"1"}`},
		"wrong type":         {"read", `{"source":1}`},
		"old tool property":  {"read", `{"path":"x"}`},
		"bad part kind":      {"read", `{"part":["nope"]}`},
		"not JSON":           {"read", `turns`},
		"array":              {"read", `[1]`},
		"string":             {"read", `"x"`},
		"null":               {"read", `null`},
		"list unknown key":   {"list", `{"profile":"a/b"}`},
		"list wrong type":    {"list", `{"limit":"3"}`},
		"list not an object": {"list", `7`},
	}
	for name, args := range cases {
		result := runExec(t, "", args...)
		head := result.wantError(t, exitUsage, "validation_failed")
		if msg, _ := head["msg"].(string); msg == "" {
			t.Errorf("%s: no msg in %v", name, head)
		}
		if result.stderr != "" || result.body() != "" {
			t.Errorf("%s: stderr %q body %q", name, result.stderr, result.body())
		}
	}
	unknown := runExec(t, "", "read", `{"turn":"1"}`).head(t)["msg"].(string)
	wantUnknown := `turn: unknown property; did you mean "turn_part"?`
	if unknown != wantUnknown || strings.Contains(unknown, "unknown key:") {
		t.Fatalf("the unknown property msg = %q, want %q", unknown, wantUnknown)
	}
	multi := runExec(t, "", "read", `{"turn":"1","source":1}`)
	multiHead := multi.wantError(t, exitUsage, "validation_failed")
	if multi.stderr != "" || multi.body() != "" {
		t.Fatalf("multi: stderr %q body %q", multi.stderr, multi.body())
	}
	wantMulti := `turn: unknown property; did you mean "turn_part"?; source: got 1; want string`
	if gotMulti, _ := multiHead["msg"].(string); gotMulti != wantMulti {
		t.Fatalf("multi msg = %q, want %q", gotMulti, wantMulti)
	}
}

func TestTranscriptUnknownSubcommandIsAUsageError(t *testing.T) {
	// No subcommand at all keeps the exit code it had before read and list.
	if result := runExec(t, ""); result.code != exitFailed {
		t.Errorf("no subcommand: exit %d, want %d", result.code, exitFailed)
	}
	for _, args := range [][]string{{"bogus"}, {"reads"}} {
		result := runExec(t, "", args...)
		if result.code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, result.code, exitUsage)
		}
	}
	var stdout, stderr bytes.Buffer
	err := dispatchCommand([]string{"transcript", "bogus"}, commandStreams{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr})
	if err == nil || !strings.Contains(err.Error(), "jad transcript read|list") || stdout.Len() != 0 {
		t.Fatalf("usage: %v, stdout %q", err, stdout.String())
	}
}

func TestTranscriptExecRefusesRemotesBeforeReading(t *testing.T) {
	newExecFixture(t)
	cursor := "remote:other/" + base64.RawURLEncoding.EncodeToString([]byte(`{}`))
	for _, test := range []struct {
		args []string
		use  string
	}{
		{[]string{"read", `{"profile":"remote:other/s/a/b"}`}, "extension.profile_transcript"},
		{[]string{"read", `{"cursor":"` + cursor + `"}`}, "extension.profile_transcript"},
		{[]string{"list", `{"path":"remote:other/sessions"}`}, "extension.transcripts"},
		{[]string{"list", `{"cursor":"` + cursor + `"}`}, "extension.transcripts"},
	} {
		head := runExec(t, "", test.args...).wantError(t, 1, "remote_unavailable_in_exec")
		if head["use"] != test.use {
			t.Errorf("%v: use %v, want %s", test.args, head["use"], test.use)
		}
	}
}

func encodedCursor(t *testing.T, value map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func TestTranscriptExecContextUnavailable(t *testing.T) {
	f := newExecFixture(t)
	otherProfile := encodedCursor(t, map[string]any{"v": 1, "m": "list", "i": "", "p": "local:w/s/cat/name", "bt": 1, "bp": 1})
	backupCursor := encodedCursor(t, map[string]any{"v": 1, "m": "list", "i": "", "s": "backup", "bt": 1, "bp": 1})
	sessionsCursor := encodedCursor(t, map[string]any{"l": "sessions", "a": 0, "k": ""})
	cases := []struct {
		name     string
		kind     string
		input    string
		without  string // the variable that is not set
		subject  string // what the message names
		useQuery string
	}{
		{"own transcript", "read", `{}`, "JAD_MESSAGES_FILE", "JAD_MESSAGES_FILE is", "extension.profile_transcript"},
		{"backup", "read", `{"source":"backup"}`, "JAD_MESSAGES_BACKUP_FILE", "JAD_MESSAGES_BACKUP_FILE is", "extension.profile_transcript"},
		{"tag", "read", `{"source":"test"}`, "JAD_MESSAGES_FILE", "JAD_MESSAGES_FILE is", "extension.profile_transcript"},
		{"backup cursor", "read", `{"cursor":"` + backupCursor + `"}`, "JAD_MESSAGES_BACKUP_FILE", "JAD_MESSAGES_BACKUP_FILE is", "extension.profile_transcript"},
		{"own runs", "list", `{}`, "JAD_SUBAGENTS_STATE_DIR", "JAD_SUBAGENTS_STATE_DIR is", "extension.transcripts"},
		{"profile", "read", `{"profile":"cat/name"}`, "", "the transcripts of other profiles and sessions are", "extension.profile_transcript"},
		{"profile of a session", "read", `{"profile":"s/cat/name"}`, "", "the transcripts of other profiles and sessions are", "extension.profile_transcript"},
		{"profile of a workspace", "read", `{"profile":"w/s/cat/name"}`, "", "the transcripts of other profiles and sessions are", "extension.profile_transcript"},
		{"qualified profile", "read", `{"profile":"local:w/s/cat/name"}`, "", "the transcripts of other profiles and sessions are", "extension.profile_transcript"},
		{"profile cursor", "read", `{"cursor":"` + otherProfile + `"}`, "", "the transcripts of other profiles and sessions are", "extension.profile_transcript"},
		{"list sessions", "list", `{"path":"sessions"}`, "", "the transcripts of other profiles and sessions are", "extension.transcripts"},
		{"list a session", "list", `{"path":"local:w/s"}`, "", "the transcripts of other profiles and sessions are", "extension.transcripts"},
		{"list a workspace", "list", `{"path":"local:w"}`, "", "the transcripts of other profiles and sessions are", "extension.transcripts"},
		{"list a profile", "list", `{"path":"cat/name"}`, "", "the transcripts of other profiles and sessions are", "extension.transcripts"},
		{"list a profile of a session", "list", `{"path":"s/cat/name"}`, "", "the transcripts of other profiles and sessions are", "extension.transcripts"},
		{"list cursor", "list", `{"cursor":"` + sessionsCursor + `"}`, "", "the transcripts of other profiles and sessions are", "extension.transcripts"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			values := map[string]string{"JAD_MESSAGES_FILE": f.messages, "JAD_MESSAGES_BACKUP_FILE": f.backup, "JAD_SUBAGENTS_STATE_DIR": f.storage, "JAD_WORKSPACE_DIR": f.root}
			if test.without != "" {
				delete(values, test.without)
			}
			f.env(t, values)
			head := runExec(t, "", test.kind, test.input).wantError(t, 1, "context_unavailable")
			if head["use"] != test.useQuery {
				t.Errorf("use %v, want %s", head["use"], test.useQuery)
			}
			msg, _ := head["msg"].(string)
			if !strings.HasPrefix(msg, test.subject+" ") || !strings.HasSuffix(msg, "not visible in this exec run (not configured or hidden by the sandbox)") {
				t.Errorf("msg %q", msg)
			}
		})
	}
	// Nothing else is missing a variable when only the one it needs is set.
	f.env(t, map[string]string{"JAD_MESSAGES_FILE": f.messages})
	runExec(t, "", "read").wantOK(t)
	f.env(t, map[string]string{"JAD_MESSAGES_BACKUP_FILE": f.backup})
	runExec(t, "", "read", `{"source":"backup"}`).wantOK(t)
	f.env(t, map[string]string{"JAD_SUBAGENTS_STATE_DIR": f.storage})
	runExec(t, "", "list").wantOK(t)
	// The agent directory (JAD_SUBAGENTS_DIR) holds agent definitions, not run folders: it does not stand in for the state directory.
	f.env(t, map[string]string{})
	t.Setenv("JAD_SUBAGENTS_DIR", f.storage)
	for _, call := range [][2]string{{"list", `{}`}, {"read", `{"subagent":"sub_bbbbbbbb"}`}} {
		head := runExec(t, "", call[0], call[1]).wantError(t, 1, "context_unavailable")
		if msg, _ := head["msg"].(string); !strings.HasPrefix(msg, "JAD_SUBAGENTS_STATE_DIR is ") {
			t.Errorf("%s with only JAD_SUBAGENTS_DIR: msg %q", call[0], msg)
		}
	}
	// An empty path is no value: the schema asks for one character.
	runExec(t, "", "list", `{"path":""}`).wantError(t, exitUsage, "validation_failed")
	// The workspace is the working directory when JAD_WORKSPACE_DIR is not set.
	f.env(t, map[string]string{"JAD_MESSAGES_FILE": f.messages})
	runExec(t, "", "read", `{"source":"file://`+f.backup+`"}`).wantOK(t)
	// file:// needs no variable at all, and ignores the profile.
	f.env(t, map[string]string{})
	runExec(t, "", "read", `{"profile":"cat/name","source":"file://`+f.backup+`"}`).wantOK(t)
}

func TestTranscriptExecListsOwnRuns(t *testing.T) {
	f := newExecFixture(t)

	for _, input := range []string{`{}`, `{"status":"done"}`, `{"path":"` + execTranscriptProfile + `"}`} {
		list := runExec(t, "", "list", input)
		list.wantOK(t)
		if _, warned := list.head(t)["warn"]; warned {
			t.Errorf("%s: the head warns: %s", input, list.stdout)
		}
		lines := strings.Split(strings.TrimSpace(list.body()), "\n")
		if len(lines) != len(f.runs) {
			t.Fatalf("%s: %d rows, want %d:\n%s", input, len(lines), len(f.runs), list.stdout)
		}
		for _, line := range lines {
			selector := strings.Fields(line)[0]
			if !strings.HasPrefix(selector, "subagent:sub_") || strings.Contains(line, f.root) {
				t.Fatalf("%s: row %q", input, line)
			}
			// A run is not a profile: profile_transcript does not read its selector.
			runExec(t, "", "read", `{"profile":"`+selector+`"}`).wantError(t, exitFailed, "invalid_profile")
		}
	}
	runExec(t, "", "list", `{"status":"running"}`).wantOK(t)

	// A cursor alone continues the listing in the same environment.
	first := runExec(t, "", "list", `{"limit":1}`)
	first.wantOK(t)
	next, _ := first.head(t)["next"].(map[string]any)
	cursor, _ := next["cursor"].(string)
	if cursor == "" {
		t.Fatalf("no next cursor: %s", first.stdout)
	}
	second := runExec(t, "", "list", `{"cursor":"`+cursor+`"}`)
	second.wantOK(t)
	if strings.TrimSpace(second.body()) == "" || second.body() == first.body() {
		t.Fatalf("second page:\n%s\nfirst page:\n%s", second.stdout, first.stdout)
	}
}

func TestTranscriptExecNeedsNoConfigurationOrCredentials(t *testing.T) {
	f := newExecFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Chdir(t.TempDir())
	f.env(t, map[string]string{"JAD_MESSAGES_FILE": f.messages, "JAD_SUBAGENTS_STATE_DIR": f.storage})
	runExec(t, "", "read").wantOK(t)
	runExec(t, "", "list").wantOK(t)
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Fatalf("a read made files under HOME: %v %v", entries, err)
	}
}

// The command reads no settings, session or credential: its source names no loader of them.
func TestTranscriptExecSourceLoadsNoConfiguration(t *testing.T) {
	source, err := os.ReadFile("transcript_exec.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"LoadSessionSettings", "LoadOptions", "sessionfs.Load", "LoadConfig", "internal/app", "strip-local", "strip-steer", "stripTranscript"} {
		if strings.Contains(string(source), forbidden) {
			t.Errorf("transcript_exec.go mentions %q", forbidden)
		}
	}
}

// snapshot is everything about the tree under root that a read could change.
func execSnapshot(t *testing.T, root string) []string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %v %d %d", path, info.Mode(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			line += fmt.Sprintf(" %x", sha256.Sum256(data))
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return lines
}

func TestTranscriptExecChangesNothingAndLeaksNoEnvironment(t *testing.T) {
	f := newExecFixture(t)
	t.Setenv("OPENAI_API_KEY", execSecret)
	t.Setenv("JAD_TEST_SECRET_TOKEN", execSecret)
	// The own transcript carries the steering marker strip-local blanks: read must not blank it.
	marked := `{"type":"message","role":"user","content":"x","__agent_session_input_steer":true}`
	execWriteFile(t, filepath.Join(f.root, "marked", "messages.jsonl"), marked, execAnswerLine(1, "marked answer"))
	before := execSnapshot(t, f.root)

	calls := [][]string{
		{"read"}, {"read", `{"source":"backup"}`}, {"read", `{"profile":"subagent:sub_aaaaaaaa"}`}, {"read", `{"get_part":["1.1"]}`},
		{"read", `{"source":"file://` + filepath.Join(f.root, "marked", "messages.jsonl") + `"}`}, {"read", `{"turn_part":["9"]}`}, {"read", `{"search":["answer"]}`},
		{"read", `{"profile":"a/b"}`}, {"read", `{"turn":1}`}, {"read", `{"profile":"remote:x/y"}`}, {"read", `{"source":"file:///does/not/exist"}`},
		{"list"}, {"list", `{"path":"sessions"}`}, {"list", `{"filters":["aaaa"]}`}, {"list", `{"limit":"x"}`},
		{"read", "strip-local", f.messages}, {"read", "--dry-run", f.messages}, {"list", "strip-steer", f.root},
	}
	for _, args := range calls {
		result := runExec(t, "", args...)
		for _, text := range []string{result.stdout, result.stderr} {
			if strings.Contains(text, execSecret) || strings.Contains(text, "OPENAI_API_KEY") {
				t.Fatalf("%v leaks the environment: %q", args, text)
			}
		}
	}
	after := execSnapshot(t, f.root)
	if strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Fatalf("the tree changed:\nbefore:\n%s\nafter:\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
	if data, _ := os.ReadFile(filepath.Join(f.root, "marked", "messages.jsonl")); !strings.Contains(string(data), "__agent_session_input_steer") {
		t.Fatal("a read stripped a transcript")
	}
}

// read and list are their own subcommands: a strip-* name after them is only an argument,
// and the strip commands answer as before.
func TestTranscriptExecNeverDispatchesStrip(t *testing.T) {
	f := newExecFixture(t)
	marked := filepath.Join(f.root, "marked.jsonl")
	execWriteFile(t, marked, `{"type":"message","role":"user","content":"x","__agent_session_input_steer":true}`)
	for _, name := range []string{"strip-local", "strip-steer"} {
		result := runExec(t, "", "read", name, "--dry-run", marked)
		result.wantError(t, exitUsage, "validation_failed")
		if strings.Contains(result.stdout, "would strip") {
			t.Fatalf("read %s ran a strip command:\n%s", name, result.stdout)
		}
	}
	stripped := runExec(t, "", "strip-steer", "--dry-run", marked)
	if !strings.Contains(stripped.stdout, "would strip 1 records") {
		t.Fatalf("strip-steer is changed:\n%s", stripped.stdout)
	}
}

// The port knows the own profile only; the command refuses the rest before it, so this is the
// second line.
func TestTranscriptExecPortAnswersOnlyTheOwnProfile(t *testing.T) {
	port := execTranscriptPort{target: native.TranscriptTarget{Session: execTranscriptSession, Profile: execTranscriptProfile, SubagentDir: "/x"}}
	own := execTranscriptSession + "\x00" + execTranscriptProfile
	for _, call := range [][2]string{{"", ""}, {execTranscriptSession, execTranscriptProfile}, {"", execTranscriptProfile}} {
		target, err := port.Profile(t.Context(), own, call[0], call[1])
		if err != nil || target.SubagentDir != "/x" {
			t.Errorf("%v: %v %v", call, target, err)
		}
	}
	for _, call := range [][2]string{{"other", ""}, {"", "cat/name"}, {"other", "cat/name"}} {
		if _, err := port.Profile(t.Context(), own, call[0], call[1]); err == nil || !strings.Contains(err.Error(), "not visible in this exec run") {
			t.Errorf("%v: %v", call, err)
		}
	}
	if profiles, sessions := port.Candidates(t.Context(), own, ""); profiles != nil || sessions != nil {
		t.Fatalf("candidates: %v %v", profiles, sessions)
	}
}

type failOnReadReader struct{ t *testing.T }

func (r failOnReadReader) Read([]byte) (int, error) {
	r.t.Helper()
	r.t.Error("stdin was read during --help")
	return 0, io.EOF
}

func TestTranscriptExecHelpRequiresNoContextOrStdinAndCoversSchema(t *testing.T) {
	for _, name := range []string{"JAD_MESSAGES_FILE", "JAD_MESSAGES_BACKUP_FILE", "JAD_SUBAGENTS_STATE_DIR", "JAD_WORKSPACE_DIR", "JAD_EXECUTABLE"} {
		t.Setenv(name, "")
	}
	readTool, err := newExecTranscriptToolWithEnv(execRead, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	listTool, err := newExecTranscriptToolWithEnv(execList, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	readProps, err := execSchemaProperties(readTool.Definition.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if len(readProps) != 8 {
		t.Fatalf("expected 8 read schema properties, got %d", len(readProps))
	}
	listProps, err := execSchemaProperties(listTool.Definition.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if len(listProps) != 5 {
		t.Fatalf("expected 5 list schema properties, got %d", len(listProps))
	}

	cases := []struct {
		subcommand string
		props      []execSchemaProperty
		want       []string
	}{
		{
			subcommand: "read",
			props:      readProps,
			want: []string{
				"usage: jad transcript read",
				`{"turn_part":["3"]}`,
				"allow_*",
				"file://<path>",
				"$JAD_WORKSPACE_DIR",
				"context_unavailable",
				"extension.profile_transcript",
				"remote_unavailable_in_exec",
				"</dev/null",
				"Line 1",
				"next",
				"<turn.part>",
				"Exit codes: 0",
			},
		},
		{
			subcommand: "list",
			props:      listProps,
			want: []string{
				"usage: jad transcript list",
				"allow_*",
				"context_unavailable",
				"extension.transcripts",
				"remote_unavailable_in_exec",
				"</dev/null",
				"Line 1",
				"next",
				"<path> <status> <size> <active> <call> <agent>",
				"<n>B | missing | unreadable | - (no transcript yet)",
				"Exit codes: 0",
			},
		},
	}

	for _, tc := range cases {
		for _, flag := range []string{"--help", "-h"} {
			t.Run(tc.subcommand+"/"+flag, func(t *testing.T) {
				// Stdin is given as a blocking reader: --help must not read it.
				var stdout, stderr bytes.Buffer
				err := dispatchCommand([]string{"transcript", tc.subcommand, flag}, commandStreams{
					stdin:  failOnReadReader{t: t},
					stdout: &stdout,
					stderr: &stderr,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v (stderr %q)", err, stderr.String())
				}
				if stderr.Len() != 0 {
					t.Fatalf("stderr not empty: %q", stderr.String())
				}
				out := stdout.String()
				if strings.ContainsRune(out, '\x1b') {
					t.Fatalf("help contains ANSI escape:\n%s", out)
				}
				for _, prop := range tc.props {
					if !strings.Contains(out, prop.name+" (") {
						t.Errorf("missing property %q in help:\n%s", prop.name, out)
					}
					if !strings.Contains(out, prop.Description) {
						t.Errorf("missing description for %q in help:\n%s", prop.name, out)
					}
				}
				for _, want := range tc.want {
					if !strings.Contains(out, want) {
						t.Errorf("missing %q in help:\n%s", want, out)
					}
				}

				// Also verify with buffered stdin data (must exit 0, not complain about input).
				withInput := runExec(t, `{"turn_part":["1"]}`, tc.subcommand, flag)
				if withInput.code != 0 || withInput.stdout != out {
					t.Fatalf("with stdin: exit %d, differs=%v", withInput.code, withInput.stdout != out)
				}
			})
		}
		// --help with extra arguments is not the help branch; it validates/fails with exit 2.
		extra := runExec(t, "", tc.subcommand, "--help", "extra")
		extra.wantError(t, exitUsage, "validation_failed")
	}
}

// The retired profile: and session: forms and addresses of the wrong kind are not context
// problems: profile_transcript refuses them as invalid_profile and transcripts as invalid_path.
func TestTranscriptExecRetiredAndMisshapenPathsAreInvalid(t *testing.T) {
	f := newExecFixture(t)
	f.env(t, map[string]string{"JAD_MESSAGES_FILE": f.messages, "JAD_SUBAGENTS_STATE_DIR": f.storage, "JAD_WORKSPACE_DIR": f.root})
	for _, profile := range []string{"profile:cat/name", "session:s", "local:w", "local:w/s", "subagent:local:w", "subagent:sub_aaaaaaaa"} {
		runExec(t, "", "read", `{"profile":"`+profile+`"}`).wantError(t, 1, "invalid_profile")
	}
	for _, path := range []string{"profile:cat/name", "session:s"} {
		runExec(t, "", "list", `{"path":"`+path+`"}`).wantError(t, 1, "invalid_path")
	}
}

func TestTranscriptExecReadsOwnSubagentRun(t *testing.T) {
	f := newExecFixture(t)
	run := filepath.Join(f.storage, "call_1-0a1b2c3d")
	execWriteFile(t, filepath.Join(run, "messages.backup.jsonl"), execUserLine("backup of sub_bbbbbbbb"), execAnswerLine(1, "backup answer"))
	execWriteFile(t, filepath.Join(run, "messages.test.jsonl"), execUserLine("tag of sub_bbbbbbbb"), execAnswerLine(1, "tag answer"))
	cases := []struct{ name, input, want string }{
		{"default", `{"subagent":"sub_bbbbbbbb"}`, "task of sub_bbbbbbbb"},
		{"explicit default", `{"subagent":"sub_bbbbbbbb","source":"default"}`, "task of sub_bbbbbbbb"},
		{"backup", `{"subagent":"sub_bbbbbbbb","source":"backup"}`, "backup of sub_bbbbbbbb"},
		{"tag", `{"subagent":"sub_bbbbbbbb","source":"test"}`, "tag of sub_bbbbbbbb"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// The own transcript variables are not needed for a sub-agent read.
			f.env(t, map[string]string{"JAD_SUBAGENTS_STATE_DIR": f.storage})
			out := runExec(t, "", "read", test.input)
			out.wantOK(t)
			if !strings.Contains(out.body(), test.want) || out.head(t)["subagent"] != "sub_bbbbbbbb" {
				t.Fatalf("read %s:\n%s", test.input, out.stdout)
			}
		})
	}
	t.Run("cursor", func(t *testing.T) {
		f.env(t, map[string]string{"JAD_SUBAGENTS_STATE_DIR": f.storage})
		var long []string
		for turn := 1; turn <= 300; turn++ {
			long = append(long, execUserLine(fmt.Sprintf("long question %d", turn)), execAnswerLine(turn, fmt.Sprintf("long answer %d", turn)))
		}
		execWriteFile(t, filepath.Join(run, "messages.jsonl"), long...)
		first := runExec(t, "", "read", `{"subagent":"sub_bbbbbbbb"}`)
		first.wantOK(t)
		next, _ := first.head(t)["next"].(map[string]any)
		cursor, _ := next["cursor"].(string)
		if cursor == "" {
			t.Fatalf("no next cursor:\n%s", first.stdout)
		}
		if got, ok := native.ProfileTranscriptCursorSubagent(cursor); !ok || got != "sub_bbbbbbbb" {
			t.Fatalf("cursor subagent %q %v", got, ok)
		}
		// The cursor alone continues the read, and needs the same variable.
		runExec(t, "", "read", `{"cursor":"`+cursor+`"}`).wantOK(t)
		f.env(t, map[string]string{"JAD_MESSAGES_FILE": f.messages})
		runExec(t, "", "read", `{"cursor":"`+cursor+`"}`).wantError(t, 1, "context_unavailable")
	})
	t.Run("unavailable without storage", func(t *testing.T) {
		f.env(t, map[string]string{"JAD_MESSAGES_FILE": f.messages, "JAD_MESSAGES_BACKUP_FILE": f.backup})
		head := runExec(t, "", "read", `{"subagent":"sub_bbbbbbbb"}`).wantError(t, 1, "context_unavailable")
		if msg, _ := head["msg"].(string); !strings.HasPrefix(msg, "JAD_SUBAGENTS_STATE_DIR is ") {
			t.Errorf("msg %q", msg)
		}
	})
	t.Run("file ignores subagent", func(t *testing.T) {
		f.env(t, map[string]string{})
		out := runExec(t, "", "read", `{"subagent":"sub_bbbbbbbb","source":"file://`+f.backup+`"}`)
		out.wantOK(t)
		if !strings.Contains(out.body(), "old answer") {
			t.Fatalf("file://:\n%s", out.stdout)
		}
	})
	t.Run("other profile stays unavailable", func(t *testing.T) {
		f.env(t, map[string]string{"JAD_SUBAGENTS_STATE_DIR": f.storage})
		runExec(t, "", "read", `{"profile":"cat/name","subagent":"sub_bbbbbbbb"}`).wantError(t, 1, "context_unavailable")
	})
}

func TestTranscriptExecHelpNamesSubagent(t *testing.T) {
	help := runExec(t, "", "read", "--help")
	for _, want := range []string{"subagent (the run id read)", "ignores profile and subagent", "JAD_SUBAGENTS_STATE_DIR (a subagent read"} {
		if !strings.Contains(help.stdout, want) {
			t.Errorf("help lacks %q", want)
		}
	}
}
