package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// These tests run the Python shims sample/exec/python/transcript.py and transcripts.py with
// python3. The "jad" they run is a fake script (to see the argv, the stdin and every exit code)
// or this test binary itself, which acts as jad when JAD_TEST_AS_JAD=1 (see TestMain), so the
// parity tests need no "go build".

const asJadEnv = "JAD_TEST_AS_JAD"

func TestMain(m *testing.M) {
	if os.Getenv(asJadEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func requirePython(t *testing.T) {
	t.Helper()
	for _, name := range []string{"python3", "sh"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s is not installed", name)
		}
	}
}

// pythonShimDir copies the two shims into a temp folder (running them there keeps __pycache__
// out of sample/).
func pythonShimDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"transcript.py", "transcripts.py"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "exec", "python", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const pythonPrelude = `
import json, sys
import transcript as t, transcripts as ts

def attempt(f):
    try:
        return {"ok": True, "v": f()}
    except Exception as e:
        return {"ok": False, "type": type(e).__name__, "msg": str(e)}

def pg(p):
    return {"s": str(p), "head": p.head, "body": p.body, "error": p.error, "next": p.next, "lines": p.lines()}
`

// runPython runs code after the prelude with the shims importable and JAD_EXECUTABLE as given
// ("" is empty); extra is more NAME=value entries. It returns what the code printed as JSON.
func runPython(t *testing.T, dir, executable string, extra []string, code string) map[string]any {
	t.Helper()
	command := exec.Command("python3", "-c", pythonPrelude+code)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "JAD_EXECUTABLE=") && !strings.HasPrefix(entry, "PYTHONPATH=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "PYTHONPATH="+dir, "PYTHONDONTWRITEBYTECODE=1", "JAD_EXECUTABLE="+executable)
	command.Env = append(command.Env, extra...)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("python: %v\nstderr: %s\nstdout: %s", err, stderr.String(), stdout.String())
	}
	var result map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("python printed %q: %v", stdout.String(), err)
	}
	return result
}

// fakeJad is a script standing in for jad: it records each call (argv.N, stdin.N) and answers
// from out.N (else out.last), code.N and err.N.
type fakeJad struct{ dir, exe string }

func newFakeJad(t *testing.T) fakeJad {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
d="$(dirname "$0")"
n=$(cat "$d/n" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" > "$d/n"
printf '%s\n' "$@" > "$d/argv.$n"
cat > "$d/stdin.$n"
f="$d/out.$n"; [ -f "$f" ] || f="$d/out.last"
cat "$f"
if [ -f "$d/err.$n" ]; then cat "$d/err.$n" >&2; elif [ -f "$d/err.last" ]; then cat "$d/err.last" >&2; fi
c=0; if [ -f "$d/code.$n" ]; then c=$(cat "$d/code.$n"); elif [ -f "$d/code.last" ]; then c=$(cat "$d/code.last"); fi
exit "$c"
`
	exe := filepath.Join(dir, "jad")
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return fakeJad{dir: dir, exe: exe}
}

// answer sets what call key ("1", "2", ... or "last") prints, with its exit code and stderr.
func (f fakeJad) answer(t *testing.T, key, stdout string, code int, stderr string) {
	t.Helper()
	for name, content := range map[string]string{"out." + key: stdout, "code." + key: strconv.Itoa(code), "err." + key: stderr} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func (f fakeJad) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatalf("the fake jad did not write %s: %v", name, err)
	}
	return string(raw)
}

func (f fakeJad) calls(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "n"))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return n
}

func asMap(t *testing.T, value any) map[string]any {
	t.Helper()
	typed, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%v is not an object", value)
	}
	return typed
}

func TestPythonShimsRunTheCLIWithJSONOnStdinOnly(t *testing.T) {
	requirePython(t)
	dir, fake := pythonShimDir(t), newFakeJad(t)
	fake.answer(t, "last", "{}\n", 0, "")
	runPython(t, dir, fake.exe, nil, `
t.transcript()
t.transcript({"turns": "-1", "search": "é \"q\" $(x)"})
ts.transcripts()
ts.transcripts({"limit": 2})
print(json.dumps({}))
`)
	for n, want := range []struct{ argv, stdin string }{
		{"transcript\nread\n", `{}`},
		{"transcript\nread\n", `{"turns": "-1", "search": "\u00e9 \"q\" $(x)"}`},
		{"transcript\nlist\n", `{}`},
		{"transcript\nlist\n", `{"limit": 2}`},
	} {
		if got := fake.read(t, fmt.Sprintf("argv.%d", n+1)); got != want.argv {
			t.Errorf("call %d argv = %q, want %q", n+1, got, want.argv)
		}
		if got := fake.read(t, fmt.Sprintf("stdin.%d", n+1)); got != want.stdin {
			t.Errorf("call %d stdin = %q, want %q", n+1, got, want.stdin)
		}
	}
}

func TestPythonShimsReturnPagesForExitZeroOneTwoAndRaiseOtherwise(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	cases := []struct {
		name, stdout, stderr string
		code                 int
		page                 bool
	}{
		{"ok", "{\"holds\":\"1-1\"}\n1.0 user: hi", "", 0, true},
		{"error head exit 1", "{\"error\":\"not_found\",\"msg\":\"x\"}\n", "", 1, true},
		{"error head exit 2", "{\"error\":\"validation_failed\"}\n", "", 2, true},
		{"exit 1 without an error", "{}\n", "", 1, false},
		{"exit 2 with a non-string error", "{\"error\":3}\n", "", 2, false},
		{"exit 3 with an error head", "{\"error\":\"x\"}\n", "", 3, false},
		{"exit 137", "{\"error\":\"x\"}\n", "killed", 137, false},
		{"empty stdout", "", "boom", 0, false},
		{"first line is not JSON", "hello\n{}", "", 0, false},
		{"head is not an object", "[1]\n", "", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeJad(t)
			fake.answer(t, "last", tc.stdout, tc.code, tc.stderr)
			result := runPython(t, dir, fake.exe, nil, `
print(json.dumps({"a": attempt(lambda: pg(t.transcript({}))), "b": attempt(lambda: pg(ts.transcripts({})))}))
`)
			for _, name := range []string{"a", "b"} {
				got := asMap(t, result[name])
				if got["ok"] != tc.page {
					t.Fatalf("%s: %v, want a page: %v", name, got, tc.page)
				}
				if tc.page {
					if page := asMap(t, got["v"]); page["s"] != tc.stdout {
						t.Fatalf("%s: str(page) = %q, want %q", name, page["s"], tc.stdout)
					}
				} else if got["type"] != "RuntimeError" || !strings.Contains(got["msg"].(string), fmt.Sprintf("exit %d", tc.code)) {
					t.Fatalf("%s: %v", name, got)
				}
			}
		})
	}
}

func TestPythonShimsBoundTheStderrTailAndReportALaunchFailure(t *testing.T) {
	requirePython(t)
	dir, fake := pythonShimDir(t), newFakeJad(t)
	fake.answer(t, "last", "", 1, strings.Repeat("Q", 3000)+"END")
	got := asMap(t, runPython(t, dir, fake.exe, nil, `print(json.dumps(attempt(lambda: t.transcript())))`))
	message, _ := got["msg"].(string)
	// The tail is the last 2000 bytes: 1997 Q and END; the rest of the message has no Q.
	if got["type"] != "RuntimeError" || strings.Count(message, "Q") != 1997 || !strings.HasSuffix(message, "END") || len(message) > 2300 {
		t.Fatalf("%v (%d bytes)", got, len(message))
	}

	broken := filepath.Join(t.TempDir(), "jad")
	if err := os.WriteFile(broken, []byte("#!/nonexistent/interpreter\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got = asMap(t, runPython(t, dir, broken, nil, `print(json.dumps(attempt(lambda: ts.transcripts())))`))
	if got["type"] != "RuntimeError" || !strings.Contains(got["msg"].(string), "could not be started") {
		t.Fatalf("%v", got)
	}
}

func TestPythonShimsFailWithContextUnavailableWhenJadIsNotRunnable(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	temp := t.TempDir()
	plain := filepath.Join(temp, "plain")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(temp, "folder")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	const reason = "context_unavailable: JAD_EXECUTABLE is not visible in this exec run (not configured or hidden by the sandbox); use "
	for name, executable := range map[string]string{"empty": "", "not executable": plain, "directory": folder, "missing": filepath.Join(temp, "gone")} {
		t.Run(name, func(t *testing.T) {
			result := runPython(t, dir, executable, nil, `
print(json.dumps({"r": attempt(lambda: t.transcript()), "rp": attempt(lambda: list(t.pages())), "l": attempt(lambda: ts.transcripts()), "lp": attempt(lambda: list(ts.pages()))}))
`)
			for key, use := range map[string]string{"r": "extension.transcript", "rp": "extension.transcript", "l": "extension.transcripts", "lp": "extension.transcripts"} {
				if got := asMap(t, result[key]); got["ok"] != false || got["type"] != "RuntimeError" || got["msg"] != reason+use {
					t.Errorf("%s: %v", key, got)
				}
			}
		})
	}
	// Unset is not the same as empty for os.environ, so test it on its own.
	command := exec.Command("python3", "-c", pythonPrelude+`print(json.dumps(attempt(lambda: t.transcript())))`)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "JAD_EXECUTABLE=") && !strings.HasPrefix(entry, "PYTHONPATH=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "PYTHONPATH="+dir, "PYTHONDONTWRITEBYTECODE=1")
	out, err := command.Output()
	if err != nil || !strings.Contains(string(out), reason+"extension.transcript") {
		t.Fatalf("unset: %v %s", err, out)
	}
}

func TestPythonShimsTakeADictOrNoneAndNothingElse(t *testing.T) {
	requirePython(t)
	dir, fake := pythonShimDir(t), newFakeJad(t)
	fake.answer(t, "last", "{}\n", 0, "")
	result := runPython(t, dir, fake.exe, nil, `
out = {}
for i, bad in enumerate([[], "x", 3, True, ("a",)]):
    out["t%d" % i] = attempt(lambda: t.transcript(bad))
    out["l%d" % i] = attempt(lambda: ts.transcripts(bad))
    out["p%d" % i] = attempt(lambda: list(t.pages(bad)))
    out["q%d" % i] = attempt(lambda: list(ts.pages(bad)))
out["none"] = attempt(lambda: len(list(t.pages(None))))
out["pages0"] = attempt(lambda: t.pages({}, 0))
out["pages0l"] = attempt(lambda: ts.pages({}, max_pages=-1))
print(json.dumps(out))
`)
	for key, value := range result {
		got := asMap(t, value)
		switch {
		case key == "none":
			if got["ok"] != true || got["v"] != float64(1) {
				t.Errorf("none: %v", got)
			}
		case strings.HasPrefix(key, "pages0"):
			if got["type"] != "ValueError" {
				t.Errorf("%s: %v", key, got)
			}
		default:
			if got["type"] != "TypeError" {
				t.Errorf("%s: %v", key, got)
			}
		}
	}
	if fake.calls(t) != 1 {
		t.Errorf("%d calls: only the None case reaches the CLI", fake.calls(t))
	}
}

func TestPythonShimPagesFollowNextVerbatimAndStop(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	next1, next2 := `{"cursor":"c2","role":"user"}`, `{"cursor":"c3","limit":1}`
	for _, module := range []struct{ name, call string }{{"transcript", "t"}, {"transcripts", "ts"}} {
		t.Run(module.name, func(t *testing.T) {
			run := func(answers map[string]string, codes map[string]int, args string) (map[string]any, fakeJad) {
				fake := newFakeJad(t)
				for key, out := range answers {
					fake.answer(t, key, out, codes[key], "")
				}
				return runPython(t, dir, fake.exe, nil, fmt.Sprintf(`
def go():
    return [str(p) for p in %s.pages(%s)]
print(json.dumps({"pages": attempt(go)}))
`, module.call, args)), fake
			}
			three := map[string]string{"1": `{"next":` + next1 + "}\nA", "2": `{"next":` + next2 + "}\nB", "3": "{}\nC", "last": "{}\nZ"}

			// Every next is the complete next request: nothing of the first arguments is added.
			result, fake := run(three, nil, `{"turns": "-1"}`)
			if got := asMap(t, result["pages"]); got["ok"] != true || len(got["v"].([]any)) != 3 || got["v"].([]any)[2] != "{}\nC" {
				t.Fatalf("%v", got)
			}
			if fake.read(t, "stdin.1") != `{"turns": "-1"}` || fake.read(t, "stdin.2") != `{"cursor": "c2", "role": "user"}` || fake.read(t, "stdin.3") != `{"cursor": "c3", "limit": 1}` || fake.calls(t) != 3 {
				t.Fatalf("stdin: %q %q %q, %d calls", fake.read(t, "stdin.1"), fake.read(t, "stdin.2"), fake.read(t, "stdin.3"), fake.calls(t))
			}

			// max_pages caps the calls.
			result, fake = run(three, nil, `{}, max_pages=2`)
			if got := asMap(t, result["pages"]); len(got["v"].([]any)) != 2 || fake.calls(t) != 2 {
				t.Fatalf("%v, %d calls", got, fake.calls(t))
			}
			// A page without next is the last.
			result, fake = run(map[string]string{"last": "{}\nonly"}, nil, ``)
			if got := asMap(t, result["pages"]); len(got["v"].([]any)) != 1 || fake.calls(t) != 1 {
				t.Fatalf("%v, %d calls", got, fake.calls(t))
			}
			// An error page is yielded, and it is the last even when it has a next.
			errorPage := `{"error":"cursor_stale","next":{"cursor":"zz"}}` + "\n"
			result, fake = run(map[string]string{"1": `{"next":` + next1 + "}\nA", "2": errorPage}, map[string]int{"2": 1}, `{}`)
			if got := asMap(t, result["pages"]); len(got["v"].([]any)) != 2 || got["v"].([]any)[1] != errorPage || fake.calls(t) != 2 {
				t.Fatalf("%v, %d calls", got, fake.calls(t))
			}
			// A RuntimeError of a later call propagates.
			result, _ = run(map[string]string{"1": `{"next":` + next1 + "}\nA", "2": "{}\n"}, map[string]int{"2": 1}, `{}`)
			if got := asMap(t, result["pages"]); got["ok"] != false || got["type"] != "RuntimeError" {
				t.Fatalf("%v", got)
			}
		})
	}
}

func TestPythonPageIsTheStdoutAndItsPartsAreComputedFromIt(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	cases := []struct {
		name, stdout string
		body         string
		lines        []string
	}{
		{"head only", "{}\n", "", []string{}},
		{"no newline", "{}", "", []string{}},
		{"one line", "{}\nonly", "only", []string{"only"}},
		{"trailing newline", "{\"holds\":\"1-2\"}\na\nb\n", "a\nb\n", []string{"a", "b"}},
		{"blank line kept", "{}\na\n\nb", "a\n\nb", []string{"a", "", "b"}},
		{"multibyte and crlf", "{}\nhéllo ✓\r\nnext", "héllo ✓\r\nnext", []string{"héllo ✓\r", "next"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeJad(t)
			fake.answer(t, "last", tc.stdout, 0, "")
			result := runPython(t, dir, fake.exe, nil, `
p = t.transcript()
print(json.dumps({"p": pg(p), "isstr": type(p) is not str and isinstance(p, str), "eq": p == str(p), "bytes": list(str(p).encode("utf-8"))}, ensure_ascii=False))
`)
			page := asMap(t, result["p"])
			got := make([]string, 0)
			for _, line := range page["lines"].([]any) {
				got = append(got, line.(string))
			}
			if page["s"] != tc.stdout || page["body"] != tc.body || !reflect.DeepEqual(got, tc.lines) || result["isstr"] != true || result["eq"] != true {
				t.Fatalf("%v", result)
			}
			if len(result["bytes"].([]any)) != len(tc.stdout) {
				t.Fatalf("str(page) is not the stdout byte for byte: %v", result["bytes"])
			}
		})
	}
}

func TestPythonPageRowsRaiseOnErrorsAndOnDetailPages(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	for name, tc := range map[string]struct {
		stdout string
		code   int
		kind   string
	}{
		"error":                   {"{\"error\":\"not_found\",\"msg\":\"no such\"}\n", 1, "TranscriptError"},
		"detail":                  {"{}\n== 3.1 assistant\nhello", 0, "ValueError"},
		"detail span":             {"{\"span\":\"0-9/20\",\"next\":{\"cursor\":\"c\"},\"cut\":true}\nthe middle of a step", 0, "ValueError"},
		"detail by its span only": {"{\"span\":\"0-0/0\"}\n", 0, "ValueError"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeJad(t)
			fake.answer(t, "last", tc.stdout, tc.code, "")
			result := runPython(t, dir, fake.exe, nil, `
def rows():
    p = t.transcript()
    try:
        p.rows()
    except t.TranscriptError as e:
        return {"type": "TranscriptError", "page": str(e.page) == str(p), "head": e.head == p.head, "msg": str(e), "sub": isinstance(e, Exception)}
    except ValueError as e:
        return {"type": "ValueError", "msg": str(e)}
    return {"type": "none"}
print(json.dumps(rows()))
`)
			if result["type"] != tc.kind {
				t.Fatalf("%v", result)
			}
			if tc.kind == "TranscriptError" && (result["page"] != true || result["head"] != true || result["msg"] != "not_found: no such") {
				t.Fatalf("%v", result)
			}
		})
	}
}

// parityFixture writes a transcript with every index line kind and runs with every size kind
// into the exec fixture, and returns the python code's environment.
func parityFixture(t *testing.T) execFixture {
	t.Helper()
	f := newExecFixture(t)
	call := func(id, name, args string) any {
		return map[string]any{"type": "function_call", "call_id": id, "name": name, "arguments": args}
	}
	result := func(id, output string) string {
		raw, _ := json.Marshal(map[string]any{"type": "function_call_output", "call_id": id, "output": output})
		return string(raw)
	}
	completed := func(turn, step int, output ...any) string {
		raw, _ := json.Marshal(map[string]any{"type": "response.completed", "session_turn": turn, "session_step": step, "response": map[string]any{"id": "r", "output": output}})
		return string(raw)
	}
	text := map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "héllo ✓ an answer"}}}
	developer, _ := json.Marshal(map[string]any{"type": "message", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": "a developer note"}}})
	execWriteFile(t, f.messages,
		execUserLine("héllo ✓ one"),
		string(developer),
		completed(1, 1, text, call("c1", "read", `{"path":"a.txt"}`), call("c2", "my tool", `{"x":"ok {"}`), call("c3", "web search", `"a bare string"`), call("c4", "pending", `{}`), call("c5", "a ok b", `{"k":1}`), map[string]any{"type": "web_search_call"}),
		result("c1", "file text"),
		result("c2", `{"status":"error","error":"boom"}`),
		result("c3", "found"),
		result("c5", "fine"),
		result("orphan9", "an orphan result"),
		`{"type":"weird_record"}`,
		`not json at all`,
		execUserLine("second"),
		execAnswerLine(2, "second answer"),
	)

	manifest := func(id, state, dir, agent string) {
		raw, _ := json.Marshal(map[string]any{
			"version": 1, "id": id, "owner": "real-session\x00real/profile", "agent": agent, "task": "t", "state": state,
			"started_at": "2026-01-02T03:04:05Z", "ended_at": "2026-01-02T03:04:06Z", "dir": dir,
		})
		execWriteFile(t, filepath.Join(f.storage, ".runs", id+".json"), string(raw))
	}
	missing := filepath.Join(f.storage, "call_4b-0a1b2c3d")
	unreadable := filepath.Join(f.storage, "call_5-0a1b2c3d")
	for _, dir := range []string{missing, filepath.Join(unreadable, "messages.jsonl")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	manifest("sub_cccccccc", "running", "", "a planner agent")
	manifest("sub_dddddddd", "done", missing, "")
	manifest("sub_eeeeeeee", "stopped", unreadable, "reviewer")
	return f
}

// jadOutput is what "jad transcript <sub> <input>" prints, through the real command in process.
func jadOutput(t *testing.T, sub, input string) string {
	t.Helper()
	return runExec(t, "", sub, input).stdout
}

func TestPythonShimsMatchTheRealCLIByteForByteAndParseEveryLine(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	parityFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	asJad := []string{asJadEnv + "=1"}
	requests := []struct{ sub, input string }{
		{"read", `{}`},
		{"read", `{"turns":"-1"}`},
		{"read", `{"role":"tool"}`},
		{"read", `{"tool":"my*"}`},
		{"read", `{"search":"orphan"}`},
		{"read", `{"step":"1.0"}`},
		{"read", `{"source":"backup"}`},
		{"read", `{"path":"subagent:sub_aaaaaaaa"}`},
		{"read", `{"nope":1}`},
		{"list", `{}`},
		{"list", `{"status":"done"}`},
		{"list", `{"path":"sessions"}`},
		{"list", `{"limit":1}`},
		{"list", `{"nope":1}`},
	}
	for _, request := range requests {
		t.Run(request.sub+" "+request.input, func(t *testing.T) {
			want := jadOutput(t, request.sub, request.input)
			function := map[string]string{"read": "t.transcript", "list": "ts.transcripts"}[request.sub]
			result := runPython(t, dir, self, asJad, fmt.Sprintf(`
p = %s(json.loads(%s))
def rows():
    try:
        return {"ok": True, "v": p.rows()}
    except Exception as e:
        return {"ok": False, "type": type(e).__name__}
print(json.dumps({"s": str(p), "lines": p.lines(), "rows": rows()}, ensure_ascii=False))
`, function, strconv.Quote(request.input)))
			if result["s"] != want {
				t.Fatalf("str(page) differs from the CLI:\n%q\n%q", result["s"], want)
			}
			rows := asMap(t, result["rows"])
			head, body, _ := strings.Cut(want, "\n")
			switch {
			case strings.Contains(head, `"error"`):
				if rows["type"] != "TranscriptError" {
					t.Fatalf("%v", rows)
				}
			case request.sub == "read" && strings.Contains(request.input, "step"):
				if rows["type"] != "ValueError" {
					t.Fatalf("%v", rows)
				}
			default:
				checkRowsRebuildLines(t, request.sub, body, rows["v"].([]any))
			}
		})
	}
}

// checkRowsRebuildLines asserts one row per body line and that each row, written back in the
// grammar of the line, is that line: nothing is lost or misplaced by the parse.
func checkRowsRebuildLines(t *testing.T, sub, body string, rows []any) {
	t.Helper()
	lines := strings.Split(body, "\n")
	if body == "" {
		lines = nil
	}
	if len(rows) != len(lines) {
		t.Fatalf("%d rows for %d lines:\n%s", len(rows), len(lines), body)
	}
	for index, line := range lines {
		row := asMap(t, rows[index])
		var rebuilt string
		switch {
		case sub == "list" && row["status"] != nil:
			call := "-"
			if row["call"] != nil {
				call = row["call"].(string)
			}
			rebuilt = strings.Join([]string{row["path"].(string), row["status"].(string), row["size"].(string), row["active"].(string), call, row["agent"].(string)}, " ")
			if size := row["size"].(string); strings.HasSuffix(size, "B") != (row["bytes"] != nil) {
				t.Errorf("bytes %v for size %q", row["bytes"], size)
			}
		case sub == "list":
			rebuilt = row["path"].(string)
			if rest, _ := row["rest"].(string); rest != "" {
				rebuilt += " " + rest
			}
		default:
			rebuilt = stepRowLine(t, row)
		}
		if rebuilt != line {
			t.Errorf("row %v rebuilds %q, not the line %q", row, rebuilt, line)
		}
	}
}

func stepRowLine(t *testing.T, row map[string]any) string {
	t.Helper()
	id, kind := row["id"].(string), row["kind"].(string)
	switch kind {
	case "call":
		line := id + " call " + row["tool"].(string) + " " + row["status"].(string)
		if row["bytes"] != nil {
			line += " " + strconv.Itoa(int(row["bytes"].(float64))) + "B"
		} else if row["status"] != "no-result" {
			t.Errorf("a call with a result has no bytes: %v", row)
		}
		return line + " " + row["args"].(string)
	case "result":
		return fmt.Sprintf("%s result [%s] %s %dB without its call", id, row["call_id"], row["status"], int(row["bytes"].(float64)))
	case "marker":
		return id + " " + row["text"].(string)
	case "unknown":
		t.Errorf("a line the parse does not know: %v", row)
		return ""
	}
	return id + " " + kind + ": " + row["preview"].(string)
}

func TestPythonShimsParseEveryLineAndSizeKindTheCLIEmits(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	parityFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	result := runPython(t, dir, self, []string{asJadEnv + "=1"}, `
print(json.dumps({"index": t.transcript({}).rows(), "runs": ts.transcripts({}).rows()}, ensure_ascii=False))
`)
	kinds, statuses := map[string]bool{}, map[string]bool{}
	var called []map[string]any
	for _, value := range result["index"].([]any) {
		row := asMap(t, value)
		kinds[row["kind"].(string)] = true
		if row["kind"] == "call" {
			statuses[row["status"].(string)] = true
			called = append(called, row)
		}
	}
	for _, kind := range []string{"user", "assistant", "developer", "call", "result", "marker"} {
		if !kinds[kind] {
			t.Errorf("no %q row: %v", kind, kinds)
		}
	}
	for _, status := range []string{"ok", "error", "no-result"} {
		if !statuses[status] {
			t.Errorf("no %q call: %v", status, statuses)
		}
	}
	tools := map[string]bool{}
	for _, row := range called {
		tools[row["tool"].(string)] = true
		if (row["status"] == "no-result") != (row["bytes"] == nil) {
			t.Errorf("%v", row)
		}
	}
	// A name with a space, and a bare string for the arguments, still parse (A3).
	// (a tool name that holds a status word is cut at the arguments, which start with {).
	if !tools["my tool"] || !tools["web search"] || !tools["read"] || !tools["pending"] || !tools["a ok b"] {
		t.Errorf("tools %v", tools)
	}

	sizes := map[string]bool{}
	var spaced bool
	for _, value := range result["runs"].([]any) {
		row := asMap(t, value)
		size := row["size"].(string)
		switch {
		case strings.HasSuffix(size, "B"):
			sizes["bytes"] = row["bytes"] != nil
		case size == "missing" || size == "unreadable" || size == "-":
			sizes[size] = row["bytes"] == nil
		}
		if size == "-" && row["call"] != nil {
			t.Errorf("a run without a call folder has a call: %v", row)
		}
		spaced = spaced || row["agent"] == "a planner agent"
	}
	for _, size := range []string{"bytes", "missing", "unreadable", "-"} {
		if !sizes[size] {
			t.Errorf("size kind %q is missing or wrongly parsed: %v", size, sizes)
		}
	}
	if !spaced {
		t.Errorf("an agent name with spaces is not kept whole: %v", result["runs"])
	}
}

func TestPythonShimsFollowTheRealCLIPagesLikeTheCommand(t *testing.T) {
	requirePython(t)
	dir := pythonShimDir(t)
	parityFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ sub, module, input string }{
		{"list", "ts.pages", `{"limit":1}`},
		{"read", "t.pages", `{"role":"tool","context":0}`},
	} {
		// The command's own pages: each next is the next request.
		var want []string
		input := tc.input
		for range 10 {
			out := jadOutput(t, tc.sub, input)
			want = append(want, out)
			head, _, _ := strings.Cut(out, "\n")
			var parsed struct {
				Next map[string]any `json:"next"`
			}
			if err := json.Unmarshal([]byte(head), &parsed); err != nil || parsed.Next == nil {
				break
			}
			raw, _ := json.Marshal(parsed.Next)
			input = string(raw)
		}
		result := runPython(t, dir, self, []string{asJadEnv + "=1"}, fmt.Sprintf(`print(json.dumps({"pages": [str(p) for p in %s(json.loads(%s), max_pages=10)]}))`, tc.module, strconv.Quote(tc.input)))
		var got []string
		for _, page := range result["pages"].([]any) {
			got = append(got, page.(string))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s pages:\n%q\nwant\n%q", tc.sub, got, want)
		}
		if tc.sub == "list" && len(want) < 2 {
			t.Errorf("the listing of %s has one page; the fixture should need more", tc.input)
		}
	}
}
