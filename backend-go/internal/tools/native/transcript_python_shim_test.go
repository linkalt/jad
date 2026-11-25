package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func samplePythonShim(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "exec", "python", name+".py"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPythonTranscriptShimsHeaders(t *testing.T) {
	for name, help := range map[string]string{
		"transcript":  "see $JAD_EXECUTABLE transcript read --help",
		"transcripts": "see $JAD_EXECUTABLE transcript list --help",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "..", "..", "..", "sample", "exec", "python", name+".py")
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm()&0o111 != 0 {
				t.Errorf("%s is executable: a python helper is imported, not run", path)
			}
			description, input := execFunctionHeader(samplePythonShim(t, name))
			t.Logf("%s: description %d B, input line %d B", name, len(description), len(input))
			if description == "" || input == "" || len(description) > 200 {
				t.Fatalf("description %q (%d B), input %q", description, len(description), input)
			}
			for _, want := range []string{help, "Page(str)", ".head", ".body", ".error", ".next", ".rows()", "pages()"} {
				if !strings.Contains(description, want) {
					t.Errorf("description lacks %q: %q", want, description)
				}
			}
			if !strings.Contains(input, "fn."+name+"(") || !strings.Contains(input, "fn."+name+".pages(") {
				t.Errorf("input line %q does not show both calls", input)
			}
		})
	}
}

// fakeJadScript answers "transcript read" with two pages (the second for the cursor c2) and
// "transcript list" with one run row.
const fakeJadScript = `#!/bin/sh
body="$(cat)"
case "$2" in
read)
  case "$body" in
  *c2*) printf '{}\n1.1 assistant: second page' ;;
  *) printf '{"next":{"cursor":"c2"}}\n1.1 user: first page\n1.2 tool_call read: {"path":"a"}\n1.3 tool_result read (ok): file text' ;;
  esac ;;
list) printf '{}\nsubagent:sub_aaaaaaaa done 5B 2026-01-02T03:04:05Z call_1 my agent' ;;
*) exit 9 ;;
esac
`

// The shims are found by fn.<name> through the real python exec template and loader: the
// entry named like the module, and pages as a module-level function (fn.transcript.pages).
func TestPythonTranscriptShimsAreReachableThroughTheExecLoader(t *testing.T) {
	requireInterpreters(t, "python3", "sh")
	root, settings := execHelpersFixture(t, map[string]string{
		"python/transcript.py":  samplePythonShim(t, "transcript"),
		"python/transcripts.py": samplePythonShim(t, "transcripts"),
	})
	fake := filepath.Join(t.TempDir(), "jad")
	if err := os.WriteFile(fake, []byte(fakeJadScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// The exec run sets JAD_EXECUTABLE to the real jad; the program points it at the fake one.
	code := `
import json, os
os.environ["JAD_EXECUTABLE"] = ` + strconv.Quote(fake) + `
first = fn.transcript({"turn_part": ["1"]})
pages = [str(p) for p in fn.transcript.pages({"turn_part": ["1"]})]
runs = fn.transcripts({})
modules = {name: sorted(k for k in dir(getattr(fn, name)) if not k.startswith("_")) for name in ("transcript", "transcripts")}
print(json.dumps({
    "first": str(first), "next": first.next, "rows": first.rows(), "pages": pages,
    "runs": runs.rows(), "again": str(fn.transcripts.pages({}).__next__()), "modules": modules,
}))
`
	raw := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "python", "code": code})
	got := execContent(raw)
	var result struct {
		First   string              `json:"first"`
		Next    map[string]string   `json:"next"`
		Rows    []map[string]any    `json:"rows"`
		Pages   []string            `json:"pages"`
		Runs    []map[string]any    `json:"runs"`
		Again   string              `json:"again"`
		Modules map[string][]string `json:"modules"`
	}
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatalf("the program printed %q: %v\n%s", got, err, raw)
	}
	if result.Next["cursor"] != "c2" || len(result.Pages) != 2 || result.Pages[1] != "{}\n1.1 assistant: second page" || result.Pages[0] != result.First {
		t.Errorf("transcript: %+v", result)
	}
	if len(result.Rows) != 3 || result.Rows[0]["kind"] != "user" || result.Rows[0]["preview"] != "first page" || result.Rows[1]["kind"] != "tool_call" || result.Rows[1]["tool"] != "read" || result.Rows[1]["args"] != `{"path":"a"}` ||
		result.Rows[2]["kind"] != "tool_result" || result.Rows[2]["status"] != "ok" || result.Rows[2]["text"] != "file text" {
		t.Errorf("rows: %v", result.Rows)
	}
	if len(result.Runs) != 1 || result.Runs[0]["agent"] != "my agent" || result.Runs[0]["bytes"] != float64(5) || result.Again != "{}\nsubagent:sub_aaaaaaaa done 5B 2026-01-02T03:04:05Z call_1 my agent" {
		t.Errorf("transcripts: %v / %q", result.Runs, result.Again)
	}
	// Only the entry, pages and the two classes are public: no helper file, nothing else.
	for name, want := range map[string]string{"transcript": "Page TranscriptError pages transcript", "transcripts": "Page TranscriptError pages transcripts"} {
		if joined := strings.Join(result.Modules[name], " "); joined != want {
			t.Errorf("public names of %s = %q, want %q", name, joined, want)
		}
	}
}
