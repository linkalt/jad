package native

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func TestExecWritesTheInputAsJSONToStdin(t *testing.T) {
	requireInterpreters(t, "python3", "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	result := runExec(t, root, settings, bash, map[string]any{
		"lang": "python", "code": "import json,sys\nd=json.load(sys.stdin)\nprint(d['n']+1, d['s'])",
		"input": map[string]any{"n": 41, "s": "é\"q"},
	})
	if got := execContent(result); got != "42 é\"q\n" {
		t.Fatalf("content = %q\n%s", got, result)
	}
	// Any JSON value, not only an object, and one line.
	result = runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "cat", "input": []any{1, "a"}})
	if got := execContent(result); got != "[1,\"a\"]\n" {
		t.Fatalf("array input = %q", got)
	}
}

func TestExecWithoutInputGivesAnEmptyStdin(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	result := runExec(t, root, execTestSettings(), bashTestSettings(t, root), map[string]any{"lang": "bash", "code": "cat | wc -c"})
	if got := strings.TrimSpace(execContent(result)); got != "0" {
		t.Fatalf("stdin bytes = %q\n%s", got, result)
	}
}

func TestExecRefusesCodeOverTheArgLimitWithoutRunningIt(t *testing.T) {
	root := t.TempDir()
	settings := execTestSettings()
	settings.ArgMaxBytes = 10
	result := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "bash", "code": "echo 0123456789"})
	if v2HeadOf(t, result)["error"] != "code_too_large" {
		t.Fatalf("result = %s", result)
	}
}

func TestExecRefusesInputOverTheLimitAndInputForAStdinRunner(t *testing.T) {
	root := t.TempDir()
	settings := execTestSettings()
	settings.InputMaxBytes = 8
	big := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "bash", "code": "cat", "input": "0123456789"})
	if v2HeadOf(t, big)["error"] != "input_too_large" {
		t.Fatalf("big input = %s", big)
	}
	settings = execTestSettings()
	settings.LangNames = append(settings.LangNames, "legacy")
	settings.Langs["legacy"] = sessionfs.NativeExecLang{Argv: []string{"bash", "-s", "--"}, Mode: sessionfs.NativeExecModeStdin, Aliases: []string{}}
	refused := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "legacy", "code": "cat", "input": 1})
	if v2HeadOf(t, refused)["error"] != "input_unsupported" || !strings.Contains(refused, "input is not supported") && !strings.Contains(refused, "reads its code from stdin") {
		t.Fatalf("stdin runner with input = %s", refused)
	}
	requireInterpreters(t, "bash")
	ok := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "legacy", "code": "echo from-stdin"})
	if got := execContent(ok); got != "from-stdin\n" {
		t.Fatalf("stdin runner without input = %q\n%s", got, ok)
	}
}

func TestExecJadResultIsReadBack(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	result := runExec(t, root, execTestSettings(), bashTestSettings(t, root), map[string]any{"lang": "bash", "code": "echo noise; echo answer > \"$JAD_RESULT\"; echo \"old=${EXEC_RESULT-unset}\""})
	got := execContent(result)
	if !strings.HasPrefix(got, "[result]\nanswer\n") || !strings.Contains(got, "old=unset") {
		t.Fatalf("content = %q", got)
	}
}

func TestExecOldNamesAreIgnoredAndNamed(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings := execTestSettings()
	for _, tc := range []struct {
		old   string
		value any
		want  string
	}{
		{"function", "read", "exec has no function mode"},
		{"argv", []any{"ls"}, "exec has no argv; use code with lang"},
		{"args", []any{"x"}, "pass data as input"},
		{"timeout_ms", 5, "exec has no timeout_ms"},
		{"language", "node", "use lang"},
		{"source", "ls", "use code"},
		{"script", "ls", "use code"},
		{"program", "ls", "use code"},
		{"stdin", "x", "use input"},
		{"workdir", ".", "use cwd"},
	} {
		// The old name is an unknown property: the call runs without it and names it as ignored.
		got := callExecThroughTheCatalogV2(t, root, settings, `{"code":"echo hi","`+tc.old+`":`+jsonText(tc.value)+`}`)
		if !strings.HasPrefix(got, `{"ignored":["`+tc.old+`"]}`) || !strings.Contains(got, "hi\n") || strings.Contains(got, "validation_failed") {
			t.Errorf("%s: %s", tc.old, got)
		}
	}
}

func jsonText(value any) string {
	switch v := value.(type) {
	case string:
		return "\"" + v + "\""
	case []any:
		return "[\"" + v[0].(string) + "\"]"
	}
	return "null"
}

func countExecScratch(t *testing.T, tmp string) int {
	t.Helper()
	entries, err := filepath.Glob(filepath.Join(tmp, "exec-*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestExecRemovesItsScratchDirectoryOnEveryExit(t *testing.T) {
	requireInterpreters(t, "bash")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	settings.LangNames = append(settings.LangNames, "viafile")
	settings.Langs["viafile"] = sessionfs.NativeExecLang{Argv: []string{"bash", "{file}"}, Mode: sessionfs.NativeExecModeFile, Ext: ".sh", Aliases: []string{}}
	for name, arguments := range map[string]map[string]any{
		"success": {"lang": "bash", "code": "echo ok"},
		"failure": {"lang": "bash", "code": "exit 3"},
		"file":    {"lang": "viafile", "code": "echo ok"},
		"refused": {"lang": "bash", "code": "echo", "input": make([]any, 5000)},
	} {
		settings.InputMaxBytes = 4096
		runExec(t, root, settings, bash, arguments)
		if left := countExecScratch(t, tmp); left != 0 {
			t.Errorf("%s: %d scratch directories left", name, left)
		}
	}
}

// A program that never reads its stdin must not keep the writer goroutine alive.
func TestExecDoesNotLeakTheStdinWriterWhenTheProgramNeverReads(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	settings.InputMaxBytes = 4 << 20
	big := strings.Repeat("x", 1<<20)
	before := runtime.NumGoroutine()
	for range 5 {
		result := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "echo done", "input": big})
		if got := execContent(result); got != "done\n" {
			t.Fatalf("content = %q\n%s", got, result)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}

func TestExecInputWorksThroughAHandle(t *testing.T) {
	f := newShortBlockExecFixture(t)
	started := f.run(t, "s1", `{"code":"sleep 0.3; cat","input":{"k":1},"wait_ms":10}`)
	execRunIDV2(t, started)
	waited := f.callAsync(t, "s1", map[string]any{"action": "wait", "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, "{\"k\":1}\n") {
		t.Fatalf("the handle lost its input:\n%s", waited)
	}
}

func execNoDefaultLang(t *testing.T, root string, settings sessionfs.NativeExecSettings, bash sessionfs.NativeBashSettings, arguments map[string]any) string {
	t.Helper()
	settings.Child = bash
	return executeNativeExec(context.Background(), arguments, settings, "", tools.ExecutionContext{CallID: "exec-call", WorkspaceRoot: root, SessionDir: root})
}

func TestExecCommandIsAnAliasOfCode(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings := execTestSettings()
	for _, tc := range []struct {
		name, args string
		ran        bool
		want       string
	}{
		{"command only", `{"command":"echo aliased"}`, true, ""},
		{"code only", `{"code":"echo aliased"}`, true, ""},
		{"both equal", `{"code":"echo aliased","command":"echo aliased"}`, true, ""},
		{"command with null code", `{"code":null,"command":"echo aliased"}`, true, ""},
		// A command that differs from code stays an unknown key: code wins and the call names it.
		{"both different", `{"code":"echo one","command":"echo two"}`, false, `{"ignored":["command"]}`},
		// A command that is not a string is not an alias either: it is ignored, and no code is left.
		{"non-string command", `{"command":["echo","x"]}`, false, ""},
		{"neither", `{"lang":"bash"}`, false, ""},
	} {
		got := callExecThroughTheCatalogV2(t, root, settings, tc.args)
		if tc.ran != strings.Contains(got, "aliased\n") || (tc.want != "" && !strings.Contains(got, tc.want)) {
			t.Errorf("%s: %s", tc.name, got)
		}
		if strings.Contains(got, "two\n") {
			t.Errorf("%s ran the alias: %s", tc.name, got)
		}
	}
}

func TestExecNormalizeFoldsTheCommandAlias(t *testing.T) {
	got := normalizeExecArguments(map[string]any{"command": "ls"}, "bash")
	if got["code"] != "ls" || got["lang"] != "bash" || got["command"] != nil {
		t.Fatalf("%v", got)
	}
	got = normalizeExecArguments(map[string]any{"code": "a", "command": "b"}, "bash")
	if got["code"] != "a" || got["command"] != "b" {
		t.Fatalf("a conflict must be kept for the schema to refuse: %v", got)
	}
}

// The input property declares every JSON type, and the schema still takes each of them.
func TestExecInputSchemaDeclaresEveryJSONType(t *testing.T) {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var input struct {
		Type []string `json:"type"`
	}
	if err := json.Unmarshal(execInputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(schema.Properties["input"], &input); err != nil {
		t.Fatal(err)
	}
	want := []string{"object", "array", "string", "number", "boolean", "null"}
	if got := input.Type; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("input type = %v, want %v", got, want)
	}
	validator, err := tools.CompileSchema(execInputSchema)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{`{"a":1}`, `[1,"a"]`, `"text"`, `4.5`, `true`, `null`} {
		issues, err := validator.Validate([]byte(`{"code":"cat","input":` + input + `}`))
		if err != nil || len(issues) > 0 {
			t.Errorf("input %s: %v %v", input, issues, err)
		}
	}
}

// Every JSON value given directly reaches stdin encoded once; null means an empty stdin.
func TestExecWritesEveryDirectJSONValueOnce(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	for _, tc := range []struct {
		input any
		want  string
	}{
		{map[string]any{"a": "b"}, "{\"a\":\"b\"}\n"},
		{[]any{1, "a"}, "[1,\"a\"]\n"},
		{"hello", "\"hello\"\n"},
		{42, "42\n"},
		{true, "true\n"},
		{nil, ""},
	} {
		result := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "cat", "input": tc.input})
		if got := execContent(result); got != tc.want {
			t.Errorf("input %#v: stdin = %q, want %q", tc.input, got, tc.want)
		}
	}
}

// An object or array sent as its JSON text reaches stdin as the value, not as a quoted string,
// both when exec runs directly and through the catalog.
func TestExecTakesAnInputSentAsJSONTextAsTheValue(t *testing.T) {
	requireInterpreters(t, "python3", "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	object := " \n{\"csv\": \"a,\\\"b\\\"\\nc\", \"big\": 9007199254740993}\t"
	array := "[1, \"a\", {\"b\": null}]"
	for _, tc := range []struct {
		input, want string
	}{
		{object, "{\"big\":9007199254740993,\"csv\":\"a,\\\"b\\\"\\nc\"}\n"},
		{array, "[1,\"a\",{\"b\":null}]\n"},
	} {
		result := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "cat", "input": tc.input})
		if got := execContent(result); got != tc.want {
			t.Errorf("direct %q: stdin = %q, want %q", tc.input, got, tc.want)
		}
		got := execContent(callExecThroughTheCatalogV2(t, root, settings, `{"lang":"bash","code":"cat","input":`+jsonString(tc.input)+`}`))
		if got != tc.want {
			t.Errorf("catalog %q: stdin = %q, want %q", tc.input, got, tc.want)
		}
	}
	code := "import json,sys\nd=json.load(sys.stdin)\nprint(type(d).__name__, d['big'], d['csv'].split(',')[0])"
	got := execContent(callExecThroughTheCatalogV2(t, root, settings, `{"lang":"python","code":`+jsonString(code)+`,"input":`+jsonString(object)+`}`))
	if got != "dict 9007199254740993 a\n" {
		t.Errorf("python read %q", got)
	}
}

// Any other string stays a string: plain text, scalar-looking text, broken or several JSON
// values, and JSON text that is itself a quoted string (unwrapped at most once).
func TestExecKeepsOtherStringInputsAsStrings(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	for _, input := range []string{"hello", "", "42", "true", "null", "{not json", "{\"a\":1}{\"b\":2}", "[1] x", "\"{\\\"a\\\":1}\""} {
		want := jsonString(input) + "\n"
		result := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "cat", "input": input})
		if got := execContent(result); got != want {
			t.Errorf("input %q: stdin = %q, want %q", input, got, want)
		}
	}
	// A nested string holding JSON text is the caller's data and stays as sent.
	nested := map[string]any{"raw": "{\"a\":1}"}
	result := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "cat", "input": nested})
	if got := execContent(result); got != "{\"raw\":\"{\\\"a\\\":1}\"}\n" {
		t.Errorf("nested stdin = %q", got)
	}
}

// A definition file with the schema from before input declared its types still loads, and the
// model is shown the current schema.
func TestExecDefinitionFileWithTheUntypedInputStillLoads(t *testing.T) {
	if matches, _ := sameJSON(execInputSchemaBeforeInputType, execInputSchema); matches {
		t.Fatal("the previous schema equals the current one")
	}
	if strings.Contains(string(execInputSchemaBeforeInputType), `"input":{"type"`) || !strings.Contains(string(execInputSchemaBeforeInputType), `"wait_ms"`) {
		t.Fatalf("previous schema = %s", execInputSchemaBeforeInputType)
	}
	config := sessionfs.SessionConfig{SettingPath: "/s/setting.json"}
	old := tools.Definition{ID: execToolID, Source: "native", Name: "exec", Description: "mine", InputSchema: execInputSchemaBeforeInputType}
	definition, err := requireExecDefinition(config, map[string]tools.Definition{execToolID: old})
	if err != nil {
		t.Fatal(err)
	}
	if matches, _ := sameJSON(definition.InputSchema, execInputSchema); !matches || definition.Description != "mine" {
		t.Fatalf("definition = %s %s", definition.Description, definition.InputSchema)
	}
}
