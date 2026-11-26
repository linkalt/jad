package native

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// T-019 Step 9: the transcript shims of sample/exec run, under a restricted bwrap sandbox like
// sample/jad/sandbox/reader.json ({system} and {workspace} read, {tmp} written), against the
// real jad binary. The binary is built outside every read root, so it is visible only because
// sandboxWithExecutable binds it. The run's JAD_* context is made as a real run's is: from the
// RunInfo of the execution (execenv providers), never by hand in the code.

const e2eTimeout = 90 * time.Second

var (
	e2eJadOnce sync.Once
	e2eJadPath string
	e2eJadErr  error
)

// e2eJadBinary builds jad once per package run into a folder of the test's own temp parent
// (removed by TestMain), outside the workspace and every read root. It skips without go.
func e2eJadBinary(t testing.TB) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not installed")
	}
	e2eJadOnce.Do(func() {
		dir, err := os.MkdirTemp(sandboxTempParent(), "jad-e2e-bin-")
		if err != nil {
			e2eJadErr = err
			return
		}
		if dir, err = filepath.EvalSymlinks(dir); err != nil {
			e2eJadErr = err
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		path := filepath.Join(dir, "jad")
		if out, err := exec.CommandContext(ctx, "go", "build", "-o", path, "jad/backend-go/cmd/jad").CombinedOutput(); err != nil {
			e2eJadErr = fmt.Errorf("go build jad: %v\n%s", err, out)
			return
		}
		e2eJadPath = path
	})
	if e2eJadErr != nil {
		t.Fatal(e2eJadErr)
	}
	return e2eJadPath
}

// useJadExecutable makes exec see path as the running jad binary until the test ends. The
// tests that use it do not run in parallel.
func useJadExecutable(t *testing.T, path string) {
	t.Helper()
	previous := jadExecutable
	jadExecutable = func() string { return path }
	t.Cleanup(func() { jadExecutable = previous })
}

// e2eFixture is the files of one run: its transcript, the backup, and sub-agent storage with
// two finished runs, all in the workspace, which the sandbox reads.
type e2eFixture struct {
	root, messages, backup, storage string
	run                             *tools.RunInfo
}

// e2eWriteTranscript is writeTestTranscript for a benchmark too.
func e2eWriteTranscript(tb testing.TB, path string, lines ...string) {
	tb.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		tb.Fatal(err)
	}
}

func newE2EFixture(t testing.TB) *e2eFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".jad", "state")
	f := &e2eFixture{
		root:     root,
		messages: filepath.Join(state, "messages.jsonl"),
		backup:   filepath.Join(state, "messages.backup.jsonl"),
		storage:  filepath.Join(state, "subagents"),
	}
	for _, dir := range []string{state, f.storage} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e2eWriteTranscript(t, f.messages,
		userLine("hello one"),
		answerLine(1, 1, textItem("answer one"), callItem("call_a", "read", `{"path":"a.txt"}`)),
		resultLine("call_a", "file text"),
		answerLine(1, 2, textItem("done one")),
		userLine("hello two"),
		answerLine(2, 1, textItem("answer two")),
	)
	e2eWriteTranscript(t, f.backup, userLine("old question"), answerLine(1, 1, textItem("old answer")))
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for index, id := range []string{"sub_aaaaaaaa", "sub_bbbbbbbb"} {
		dir := filepath.Join(f.storage, fmt.Sprintf("call_%d-0a1b2c3d", index))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		e2eWriteTranscript(t, filepath.Join(dir, "messages.jsonl"), userLine("task of "+id), answerLine(1, 1, textItem("child answer of "+id)))
		err := newSubagentStore(f.storage, nil).write(subagentManifest{
			Version: subagentManifestVersion, ID: id, Owner: "real-session\x00real/profile", Agent: "explorer", State: subagentRunDone,
			StartedAt: started.Add(time.Duration(index) * time.Minute), EndedAt: started.Add(time.Duration(index)*time.Minute + time.Second), Dir: dir,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// The same RunInfo a real run builds: execenv makes JAD_MESSAGES_FILE,
	// JAD_MESSAGES_BACKUP_FILE and JAD_SUBAGENTS_STATE_DIR from it (provider_session.go).
	f.run = &tools.RunInfo{
		SessionName:  "e2e",
		MessagesFile: func() string { return f.messages },
		Config: &sessionfs.SessionConfig{
			StoragePaths:   sessionfs.SessionStoragePaths{MessagesBackup: f.backup},
			NativeSubagent: &sessionfs.NativeSubagentSettings{StorageDir: f.storage},
		},
	}
	return f
}

// library puts the bash shims (and the python ones when python is given) of sample/exec in the
// workspace's functions folder, as a user copies them.
func (f *e2eFixture) library(t *testing.T, python bool) {
	t.Helper()
	names := map[string][]string{"bash": {"transcript", "transcripts"}}
	if python {
		names["python"] = []string{"transcript.py", "transcripts.py"}
	}
	for runner, files := range names {
		dir := filepath.Join(f.root, ".jad", "exec", runner)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "exec", runner, name))
			if err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0o755)
			if runner == "python" {
				mode = 0o644
			}
			if err := os.WriteFile(filepath.Join(dir, name), raw, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// e2eSandbox is reader.json's shape: the system and the workspace are read, {tmp} is written.
func e2eSandbox(hide []string, extraRead ...string) *sessionfs.SandboxSettings {
	sandbox := restrictedExecSandbox(extraRead...)
	sandbox.HidePaths = hide
	return sandbox
}

// execute runs code in lang under sandbox as one exec call of this run and returns the
// result's content. It checks that the result is a success and not a failure to start.
func (f *e2eFixture) execute(t *testing.T, sandbox *sessionfs.SandboxSettings, lang, code string, mutate ...func(*sessionfs.NativeExecSettings)) string {
	t.Helper()
	useOwnTempDir(t)
	settings := execTestSettings()
	settings.FunctionsDir = ".jad/exec"
	settings.ListMaxResults, settings.ListMaxFiles, settings.ListHeaderBytes, settings.FunctionMaxBytes = 50, 200, 2048, 4096
	settings.ResultMaxBytes = 64 * 1024
	settings.Child = bashTestSettings(t, f.root)
	settings.Child.TimeoutMs, settings.Child.MaxTimeoutMs = 60_000, 60_000
	settings.Child.Sandbox = sandbox
	for _, change := range mutate {
		change(&settings)
	}
	if exe := jadExecutable(); strings.HasPrefix(exe, f.root+string(filepath.Separator)) {
		t.Fatalf("the binary %s is inside the workspace, so the sandbox would read it anyway", exe)
	}
	tool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	arguments := tool.NormalizeArguments(map[string]any{"lang": lang, "code": code})
	text, err := execToolText(tool, ctx, arguments, tools.ExecutionContext{CallID: "e2e", WorkspaceRoot: f.root, SessionDir: t.TempDir(), Run: f.run})
	if err != nil {
		t.Fatal(err)
	}
	content := execBodyV2(text)
	if head := v2HeadOf(t, text); len(head) != 0 {
		t.Fatalf("the exec call did not succeed (a clean v2 run has an empty head):\n%s", text)
	}
	return content
}

// e2eSection is what a code printed between "<<name" and ">>name": the text of one step.
func e2eSection(t *testing.T, content, name string) string {
	t.Helper()
	_, after, ok := strings.Cut(content, "<<"+name+"\n")
	if !ok {
		t.Fatalf("no section %s in:\n%s", name, content)
	}
	section, _, ok := strings.Cut(after, ">>"+name+"\n")
	if !ok {
		t.Fatalf("section %s has no end in:\n%s", name, content)
	}
	return section
}

// e2eHead is the first line of a page as JSON, and the rest of the page.
func e2eHead(t *testing.T, page string) (map[string]any, string) {
	t.Helper()
	line, body, _ := strings.Cut(page, "\n")
	var head map[string]any
	if err := json.Unmarshal([]byte(line), &head); err != nil {
		t.Fatalf("the first line is not a JSON head: %q", page)
	}
	return head, body
}

// e2eCall is the bash text of one shim call: the page on stdout between markers, then the
// exit status. Standard error is kept apart so a failure of the shim shows.
func e2eCall(name, command string) string {
	return fmt.Sprintf("echo '<<%[1]s'; %[2]s 2>\"$TMPDIR/%[1]s.err\"; status=$?; echo '>>%[1]s'; echo \"exit-%[1]s=$status\"; echo \"err-%[1]s=$(head -c 300 \"$TMPDIR/%[1]s.err\")\"\n", name, command)
}

// The bash shim reads the run's own transcript through the real jad: the head is JSON, the
// body is the part lines of the fixture, and the output holds no path.
func TestExecE2EOwnTranscriptThroughTheBashShim(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash")
	useJadExecutable(t, e2eJadBinary(t))
	f := newE2EFixture(t)
	f.library(t, false)
	content := f.execute(t, e2eSandbox(nil), "bash", e2eCall("own", "transcript")+e2eCall("sized", `transcript '{"turn_part":["2"]}'`))
	if !strings.Contains(content, "exit-own=0") || !strings.Contains(content, "exit-sized=0") {
		t.Fatalf("the shim failed:\n%s", content)
	}
	head, body := e2eHead(t, e2eSection(t, content, "own"))
	if _, failed := head["error"]; failed {
		t.Fatalf("head: %v", head)
	}
	for _, want := range []string{"1.1 user: hello one", "1.2 assistant: answer one", "1.3 tool_call read: {\"path\":\"a.txt\"}", "1.4 tool_result read (ok): file text", "2.1 user: hello two", "2.2 assistant: answer two"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body has no %q:\n%s", want, body)
		}
	}
	_, sized := e2eHead(t, e2eSection(t, content, "sized"))
	if strings.Contains(sized, "hello one") || !strings.Contains(sized, "hello two") {
		t.Errorf("turn_part 2 body:\n%s", sized)
	}
	if strings.Contains(content, f.root) {
		t.Errorf("the output names the workspace:\n%s", content)
	}
}

// {"source":"backup"} reads the backup file, and nothing of the live transcript.
func TestExecE2EBackupThroughTheBashShim(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash")
	useJadExecutable(t, e2eJadBinary(t))
	f := newE2EFixture(t)
	f.library(t, false)
	content := f.execute(t, e2eSandbox(nil), "bash", e2eCall("backup", `transcript '{"source":"backup"}'`))
	if !strings.Contains(content, "exit-backup=0") {
		t.Fatalf("the shim failed:\n%s", content)
	}
	head, body := e2eHead(t, e2eSection(t, content, "backup"))
	if _, failed := head["error"]; failed || !strings.Contains(body, "1.1 user: old question") || strings.Contains(body, "hello one") {
		t.Fatalf("backup read: head %v\n%s", head, body)
	}
}

// The run's own sub-agent runs are listed by the transcripts shim (JAD_SUBAGENTS_STATE_DIR is how it
// finds them); a run is not a profile, so profile_transcript reads its messages file by file://.
func TestExecE2EOwnSubagentRunsThroughTheBashShims(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash")
	useJadExecutable(t, e2eJadBinary(t))
	f := newE2EFixture(t)
	f.library(t, false)
	content := f.execute(t, e2eSandbox(nil), "bash",
		e2eCall("read", `transcript '{"source":"file://`+filepath.Join(f.storage, "call_0-0a1b2c3d", "messages.jsonl")+`"}'`)+e2eCall("list", "transcripts"))
	if !strings.Contains(content, "exit-read=0") || !strings.Contains(content, "exit-list=0") {
		t.Fatalf("a shim failed:\n%s", content)
	}
	head, body := e2eHead(t, e2eSection(t, content, "read"))
	if _, failed := head["error"]; failed || !strings.Contains(body, "1.1 user: task of sub_aaaaaaaa") || !strings.Contains(body, "child answer of sub_aaaaaaaa") {
		t.Fatalf("sub-agent read: head %v\n%s", head, body)
	}
	head, body = e2eHead(t, e2eSection(t, content, "list"))
	if _, failed := head["error"]; failed {
		t.Fatalf("list head: %v", head)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "subagent:sub_bbbbbbbb done ") || !strings.HasPrefix(lines[1], "subagent:sub_aaaaaaaa done ") {
		t.Fatalf("the listing is not the two own runs, newest first:\n%s", body)
	}
	if strings.Contains(content, f.root) {
		t.Errorf("the output names the workspace:\n%s", content)
	}
}

// A file the sandbox hides is not given to the run: its variable is unset, the shim prints the
// context_unavailable head and exits 1, and nothing of the transcript is read from anywhere
// else (no host fallback: the body is empty and no step text appears).
func TestExecE2EHiddenFilesFailClosedWithoutHostFallback(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash")
	useJadExecutable(t, e2eJadBinary(t))
	f := newE2EFixture(t)
	f.library(t, false)
	probe := `echo "messages=${JAD_MESSAGES_FILE-unset} backup=${JAD_MESSAGES_BACKUP_FILE-unset} subagents=${JAD_SUBAGENTS_STATE_DIR-unset}"` + "\n" +
		e2eCall("read", "transcript") + e2eCall("list", "transcripts") + e2eCall("backup", `transcript '{"source":"backup"}'`)
	cases := []struct {
		name         string
		hide         []string
		wantVars     string
		readFails    bool
		listFails    bool
		backupFails  bool
		wantSubject  string
		wantListSubj string
		unreadable   []string
	}{
		{name: "the messages file", hide: []string{f.messages}, wantVars: "messages=unset backup=" + f.backup + " subagents=" + f.storage, readFails: true, wantSubject: "JAD_MESSAGES_FILE is", unreadable: []string{"hello one", "hello two"}},
		{name: "the whole state folder", hide: []string{filepath.Dir(f.messages)}, wantVars: "messages=unset backup=unset subagents=unset", readFails: true, listFails: true, backupFails: true, wantSubject: "JAD_MESSAGES_FILE is", wantListSubj: "JAD_SUBAGENTS_STATE_DIR is", unreadable: []string{"hello one", "hello two", "old question", "task of sub_"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := f.execute(t, e2eSandbox(tc.hide), "bash", probe)
			if !strings.Contains(content, tc.wantVars+"\n") {
				t.Fatalf("variables, want %q:\n%s", tc.wantVars, content)
			}
			check := func(name string, fails bool, subject string) {
				page := e2eSection(t, content, name)
				if !fails {
					if !strings.Contains(content, "exit-"+name+"=0") {
						t.Errorf("%s should work:\n%s", name, content)
					}
					return
				}
				head, body := e2eHead(t, page)
				if head["error"] != "context_unavailable" || body != "" || !strings.Contains(content, "exit-"+name+"=1") {
					t.Errorf("%s: head %v body %q\n%s", name, head, body, content)
				}
				if msg, _ := head["msg"].(string); !strings.HasPrefix(msg, subject) {
					t.Errorf("%s: msg %q does not start with %q", name, msg, subject)
				}
			}
			check("read", tc.readFails, tc.wantSubject)
			check("list", tc.listFails, tc.wantListSubj)
			check("backup", tc.backupFails, "JAD_MESSAGES_BACKUP_FILE is")
			for _, leaked := range tc.unreadable {
				if strings.Contains(content, leaked) {
					t.Errorf("the output holds %q although the files are hidden:\n%s", leaked, content)
				}
			}
		})
	}
}

// With the jad binary not visible, the shim cannot run it and says so itself: its own
// context_unavailable head and exit 1. Both a hidden folder and a binary the sandbox was
// never given are tried; the second also shows that the build folder is not readable but for
// the binding made for the run.
func TestExecE2EWithoutTheBinaryTheShimSaysSo(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash")
	exe := e2eJadBinary(t)
	f := newE2EFixture(t)
	f.library(t, false)
	for name, tc := range map[string]struct {
		visible string
		hide    []string
	}{
		"hidden folder": {visible: exe, hide: []string{filepath.Dir(exe)}},
		"never bound":   {visible: ""},
	} {
		t.Run(name, func(t *testing.T) {
			useJadExecutable(t, tc.visible)
			probe := `echo "exe=${JAD_EXECUTABLE-unset}"; test -r '` + exe + `' && echo "binary=visible" || echo "binary=absent"` + "\n" + e2eCall("read", "transcript") + e2eCall("list", "transcripts")
			content := f.execute(t, e2eSandbox(tc.hide), "bash", probe)
			if !strings.Contains(content, "exe=unset\n") || !strings.Contains(content, "binary=absent\n") {
				t.Fatalf("the binary is visible:\n%s", content)
			}
			for _, use := range []string{"read:extension.profile_transcript", "list:extension.transcripts"} {
				section, wantUse, _ := strings.Cut(use, ":")
				head, body := e2eHead(t, e2eSection(t, content, section))
				if head["error"] != "context_unavailable" || head["use"] != wantUse || body != "" || !strings.Contains(content, "exit-"+section+"=1") {
					t.Errorf("%s: head %v body %q\n%s", section, head, body, content)
				}
				if msg, _ := head["msg"].(string); !strings.HasPrefix(msg, "JAD_EXECUTABLE is not visible") {
					t.Errorf("%s: msg %q", section, msg)
				}
			}
		})
	}
}

// The JAD_* context of a run that reads transcripts holds the three files and the binary and
// nothing secret: every path value is inside the workspace, the binary, or the run's own
// scratch, and no name suggests a credential.
func TestExecE2ERunContextHoldsNoSecret(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "bash")
	exe := e2eJadBinary(t)
	useJadExecutable(t, exe)
	f := newE2EFixture(t)
	content := f.execute(t, e2eSandbox(nil), "bash", "env | grep '^JAD_' | sort\n")
	values := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok && strings.HasPrefix(name, "JAD_") {
			values[name] = value
		}
	}
	for name, want := range map[string]string{
		"JAD_EXECUTABLE": exe, "JAD_MESSAGES_FILE": f.messages, "JAD_MESSAGES_BACKUP_FILE": f.backup, "JAD_SUBAGENTS_STATE_DIR": f.storage,
	} {
		if values[name] != want {
			t.Errorf("%s = %q, want %q", name, values[name], want)
		}
	}
	secret := regexp.MustCompile(`(?i)key|token|secret|password|credential|auth`)
	for name, value := range values {
		if secret.MatchString(name) {
			t.Errorf("the context has %s", name)
		}
		if strings.HasPrefix(value, "/") && !strings.HasPrefix(value, f.root) && value != exe && !strings.HasPrefix(value, filepath.Join(sandboxTempParent(), "jad-sandbox-")) {
			t.Errorf("%s = %q is outside the workspace, the binary and the run's scratch", name, value)
		}
	}
}

// The python shim, through the exec loader in the same sandbox: fn.transcript reads the run's
// own transcript with the real jad. It skips without python3.
func TestExecE2EOwnTranscriptThroughThePythonShim(t *testing.T) {
	requireBwrap(t)
	requireInterpreters(t, "python3")
	useJadExecutable(t, e2eJadBinary(t))
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(python); err == nil {
		python = real
	}
	f := newE2EFixture(t)
	f.library(t, true)
	code := `import json
page = fn.transcript({"turn_part": ["2"]})
runs = fn.transcripts({})
print(json.dumps({"head": page.head, "body": page.body, "rows": page.rows(), "runs": runs.rows()}))
`
	content := f.execute(t, e2eSandbox(nil, filepath.Dir(filepath.Dir(python))), "python", code, func(settings *sessionfs.NativeExecSettings) {
		lang := settings.Langs["python"]
		lang.Argv = []string{python, "-c", "{code}"}
		settings.Langs = maps.Clone(settings.Langs)
		settings.Langs["python"] = lang
	})
	var got struct {
		Head map[string]any   `json:"head"`
		Body string           `json:"body"`
		Rows []map[string]any `json:"rows"`
		Runs []map[string]any `json:"runs"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(content)), &got); err != nil {
		t.Fatalf("the program printed %q: %v", content, err)
	}
	if _, failed := got.Head["error"]; failed || !strings.Contains(got.Body, "2.1 user: hello two") || strings.Contains(got.Body, "hello one") {
		t.Errorf("head %v body:\n%s", got.Head, got.Body)
	}
	if len(got.Rows) == 0 || len(got.Runs) != 2 {
		t.Errorf("rows %v runs %v", got.Rows, got.Runs)
	}
}
