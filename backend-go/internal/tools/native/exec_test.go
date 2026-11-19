package native

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
	"jad/backend-go/internal/tools"
)

func execTestSettings() sessionfs.NativeExecSettings {
	names := []string{"python", "node", "bash", "sh", "ts"}
	return sessionfs.NativeExecSettings{
		LangNames: names,
		Langs: map[string]sessionfs.NativeExecLang{
			"python": {Argv: []string{"python3", "-c", "{code}"}, Mode: sessionfs.NativeExecModeArg, Ext: ".py", Aliases: []string{"python3", "py"}, LibEnv: "PYTHONPATH", Template: sessionfs.NativeExecTemplatePython},
			"node":   {Argv: []string{"node", "-r", "{template}", "-e", "{code}"}, Mode: sessionfs.NativeExecModeArg, Ext: ".js", Aliases: []string{"js"}, LibEnv: "NODE_PATH", Template: sessionfs.NativeExecTemplateJS},
			"bash":   {Argv: []string{"bash", "-c", "{code}", "exec"}, Mode: sessionfs.NativeExecModeArg, Ext: ".sh", Aliases: []string{"shell"}, LibEnv: "PATH"},
			"sh":     {Argv: []string{"sh", "-c", "{code}", "exec"}, Mode: sessionfs.NativeExecModeArg, Ext: ".sh", Aliases: []string{}, LibEnv: "PATH"},
			"ts":     {Argv: []string{"bun", "--no-install", "--preload", "{template}", "-e", "{code}"}, Mode: sessionfs.NativeExecModeArg, Ext: ".ts", Aliases: []string{"typescript"}, LibEnv: "NODE_PATH", Template: sessionfs.NativeExecTemplateJS},
		},
		DefaultLang:    "bash",
		CodeMaxBytes:   64 * 1024,
		InputMaxBytes:  4096,
		ArgMaxBytes:    64 * 1024,
		ResultMaxBytes: 1024,
		LineAware:      true,
	}
}

func requireInterpreters(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s is not installed", name)
		}
	}
}

func runExec(t *testing.T, root string, settings sessionfs.NativeExecSettings, bash sessionfs.NativeBashSettings, arguments map[string]any) string {
	t.Helper()
	normalized := normalizeExecArguments(arguments, settings.DefaultLang)
	settings.Child = bash
	return executeNativeExec(context.Background(), normalized, settings, "", tools.ExecutionContext{
		CallID: "exec-call", WorkspaceRoot: root, SessionDir: root,
	})
}

// execContent returns the body of a rendered v2 tool result (after its JSON head line).
func execContent(result string) string {
	_, body, _ := strings.Cut(result, "\n")
	return body
}

// execBodyV2 is the text of a v2 result after its JSON head line: stdout, then a [stderr] section.
func execBodyV2(result string) string {
	_, body, _ := strings.Cut(result, "\n")
	return body
}

// execField reads one `key: value` line of the information block, which ends at the first
// blank line after its header.
func execField(result, key string) string {
	_, block, found := strings.Cut(result, "--- INFORMATION ---\n")
	if !found {
		return ""
	}
	for _, line := range strings.Split(block, "\n") {
		if line == "" {
			break
		}
		if strings.HasPrefix(line, key+": ") {
			return strings.TrimPrefix(line, key+": ")
		}
	}
	return ""
}

// executeNativeExec runs the program to its end: the shape the tests use for the sync path,
// which is the registered tool with no async host (P6BM-19: it lives here because only tests
// call it).
func execToolText(tool tools.Tool, ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (string, error) {
	res, err := tool.ExecuteResult(ctx, arguments, execution)
	if err != nil {
		return "", err
	}
	res.Meta.V = 1
	return tools.Render(execution.ResultFormat, execution.CallID, res)
}

func executeNativeExec(
	ctx context.Context,
	arguments map[string]any,
	settings sessionfs.NativeExecSettings,
	apiKeyEnv string,
	execution tools.ExecutionContext,
) string {
	res, _ := executeNativeExecAsync(ctx, arguments, settings, apiKeyEnv, execution, execution.PlanMode, nil)
	text, err := tools.Render(tools.ResultFormatV2, execution.CallID, res)
	if err != nil {
		return ""
	}
	return text
}

func TestExecRunsTheSmallestCallInEachBuiltInInterpreter(t *testing.T) {
	requireInterpreters(t, "python3", "node", "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	for _, tc := range []struct{ lang, code, want string }{
		{"python", "print(1 + 2)", "3\n"},
		{"node", "console.log(6 * 7)", "42\n"},
		{"bash", "echo $((6 * 7))", "42\n"},
		{"Python3", "print('p')", "p\n"},
		{" JS ", "console.log('j')", "j\n"},
	} {
		result := runExec(t, root, settings, bash, map[string]any{"lang": tc.lang, "code": tc.code})
		if got := execContent(result); got != tc.want || !strings.HasPrefix(result, "{}\n") {
			t.Fatalf("%s: content %q, want %q\n%s", tc.lang, got, tc.want, result)
		}
	}
}

func TestExecReportsANonZeroExitWithItsOutput(t *testing.T) {
	requireInterpreters(t, "python3")
	root := t.TempDir()
	result := runExec(t, root, execTestSettings(), bashTestSettings(t, root), map[string]any{
		"lang": "python", "code": "import sys\nprint('partial')\nsys.stderr.write('boom\\n')\nsys.exit(3)",
	})
	if v2HeadOf(t, result)["exit"] != float64(3) {
		t.Fatalf("result = %s", result)
	}
	if got := execContent(result); got != "partial\n[stderr]\nboom\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestExecFailureInTheDefaultLanguageSaysWhatRanAndHowToPickAnother(t *testing.T) {
	requireInterpreters(t, "python3", "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	// Python code that reached bash, as when a model assumes Python and leaves lang out.
	result := runExec(t, root, settings, bash, map[string]any{"code": "import json\nprint(json.dumps({'a': 1}))"})
	head := v2HeadOf(t, result)
	if head["exit"] == nil {
		t.Fatalf("result = %s", result)
	}
	want := "ran as lang=bash, the default when lang is omitted; if the code is for another interpreter, pass lang (available: python, node, bash, sh, ts)"
	if got := head["hint"]; got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
	// The same code with its own language works, so the advice leads somewhere.
	fixed := runExec(t, root, settings, bash, map[string]any{"lang": "python", "code": "import json\nprint(json.dumps({'a': 1}))"})
	if !strings.HasPrefix(fixed, "{}\n") {
		t.Fatalf("python run = %s", fixed)
	}
}

func TestExecDefaultLanguageAdviceFollowsTheSettingAndIsAbsentOtherwise(t *testing.T) {
	requireInterpreters(t, "python3", "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	settings.DefaultLang = "python"
	py := settings.Langs["python"]
	py.LangMismatchExitCodes = []int{1}
	settings.Langs["python"] = py
	failed := runExec(t, root, settings, bash, map[string]any{"code": "ls -la"})
	if got, _ := v2HeadOf(t, failed)["hint"].(string); !strings.HasPrefix(got, "ran as lang=python, the default when lang is omitted;") {
		t.Fatalf("hint = %q\n%s", got, failed)
	}
	if ok := runExec(t, root, settings, bash, map[string]any{"code": "print(1)"}); v2HeadOf(t, ok)["hint"] != nil {
		t.Fatalf("a successful call carries advice: %s", ok)
	}
	// A call that names another language than the default is not advised about the default.
	if other := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "exit 3"}); v2HeadOf(t, other)["hint"] != nil {
		t.Fatalf("a call in another language carries advice: %s", other)
	}
}

func TestExecShowsTheResultFileAheadOfTheRawOutput(t *testing.T) {
	requireInterpreters(t, "python3", "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	code := "import os\nprint('noisy line')\nopen(os.environ['JAD_RESULT'], 'w').write('the answer is 42\\n')"
	if got, want := execContent(runExec(t, root, settings, bash, map[string]any{"lang": "python", "code": code})), "[result]\nthe answer is 42\n[output]\nnoisy line\n"; got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
	if got := execContent(runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": `echo -n "just this" > "$JAD_RESULT"`})); got != "[result]\njust this" {
		t.Fatalf("result only = %q", got)
	}
	// An empty result file is the same as none.
	if got := execContent(runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": `echo shown; : > "$JAD_RESULT"`})); got != "shown\n" {
		t.Fatalf("empty result file = %q", got)
	}
}

func TestExecCutsALongResultAtACharacterAndSaysHowMuchWasDropped(t *testing.T) {
	requireInterpreters(t, "python3")
	root := t.TempDir()
	settings := execTestSettings()
	// 11 is odd, so the cut lands in the middle of the sixth two-byte character.
	settings.ResultMaxBytes = 11
	result := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{
		"lang": "python", "code": "import os\nopen(os.environ['JAD_RESULT'], 'w').write('é' * 20)",
	})
	if got, want := execContent(result), "[result]\n"+strings.Repeat("é", 5); got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
	if got := v2HeadOf(t, result)["cut"]; got != true {
		t.Fatalf("cut = %v, want true", got)
	}
}

func TestExecRefusesCodeOverTheLimitWholeAndCountsBytes(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	settings.CodeMaxBytes = 20
	marker := filepath.Join(root, "must-not-exist")
	result := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "touch " + marker + "; echo xxxxxxxxxxxx"})
	if v2HeadOf(t, result)["error"] != "code_too_large" {
		t.Fatalf("result = %s", result)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the program started although its code was refused")
	}
	settings.CodeMaxBytes = 12
	if v2HeadOf(t, runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": ": ✓✓✓✓✓"}))["error"] != "code_too_large" {
		t.Fatal("5 three-byte characters are 15 bytes and must be over a limit of 12")
	}
	if got := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": ": ✓✓✓"}); !strings.HasPrefix(got, "{}\n") {
		t.Fatalf("3 three-byte characters are 9 bytes and must fit: %s", got)
	}
}

func TestExecListsTheAvailableLanguagesForAnUnknownOne(t *testing.T) {
	root := t.TempDir()
	result := runExec(t, root, execTestSettings(), bashTestSettings(t, root), map[string]any{"lang": "cobol", "code": "x"})
	head := v2HeadOf(t, result)
	if head["error"] != "unknown_lang" || !strings.Contains(result, `"python","node","bash"`) {
		t.Fatalf("result = %s", result)
	}
}

func TestExecNamesTheSettingForAnInterpreterThatIsNotInstalled(t *testing.T) {
	root := t.TempDir()
	settings := execTestSettings()
	settings.LangNames = append(settings.LangNames, "ghost")
	settings.Langs["ghost"] = sessionfs.NativeExecLang{Argv: []string{"definitely-not-installed-xyz", "-"}, Mode: sessionfs.NativeExecModeStdin, Aliases: []string{}}
	result := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "ghost", "code": "x"})
	if v2HeadOf(t, result)["error"] != "interpreter_unavailable" {
		t.Fatalf("result = %s", result)
	}
}

func TestExecDeliversCodeAsAFileThatIsRemovedAfterwards(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings := execTestSettings()
	settings.LangNames = append(settings.LangNames, "viafile")
	settings.Langs["viafile"] = sessionfs.NativeExecLang{Argv: []string{"bash", "{file}"}, Mode: sessionfs.NativeExecModeFile, Ext: ".sh", Aliases: []string{}}
	code := `echo "ran $(basename "$0")"; echo "dir=$(dirname "$0")" >&2`
	result := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "viafile", "code": code, "input": "z"})
	text := execContent(result)
	if !strings.Contains(text, "ran code.sh") {
		t.Fatalf("content = %q", text)
	}
	match := regexp.MustCompile(`dir=(\S+)`).FindStringSubmatch(text)
	if match == nil || !strings.Contains(match[1], "exec-") {
		t.Fatalf("no scratch directory reported in %q", text)
	}
	if _, err := os.Stat(match[1]); err == nil {
		t.Fatalf("scratch directory %s was left behind", match[1])
	}
}

func TestExecUsesBashsEnvironmentAndNeverShowsTheHarnessCredential(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	bash := bashTestSettings(t, root)
	bash.Env["EXEC_VISIBLE"] = "yes"
	t.Setenv("JAD_API_TOKEN", "secret-token-value")
	result := runExec(t, root, execTestSettings(), bash, map[string]any{"lang": "bash", "code": `echo "visible=$EXEC_VISIBLE token=${JAD_API_TOKEN:-none}"`})
	if got := execContent(result); got != "visible=yes token=none\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestExecTimesOutUnderBashsTimeoutPolicy(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	bash := bashTestSettings(t, root)
	bash.TimeoutMs, bash.MaxTimeoutMs = 1000, 1000
	result := runExec(t, root, execTestSettings(), bash, map[string]any{"lang": "bash", "code": "sleep 5"})
	if v2HeadOf(t, result)["error"] != "timeout" {
		t.Fatalf("result = %s", result)
	}
}

func TestExecCutsByLineWhileBashWithTheSameBudgetDoesNot(t *testing.T) {
	requireInterpreters(t, "python3")
	root := t.TempDir()
	bash := bashTestSettings(t, root)
	// 43 is not a multiple of the 8-byte rows, so a plain cut lands inside a row.
	bash.Stdout = sessionfs.NativeBashStreamBudget{HeadBytes: 43, TailBytes: 43}
	bash.Stderr = sessionfs.NativeBashStreamBudget{HeadBytes: 43, TailBytes: 43}
	bash.MaxBytes = 4096
	code := "for i in range(100):\n    print('row-%03d' % i)"
	whole := regexp.MustCompile(`^(row-\d{3}|\[\.\.\. \d+ bytes omitted \.\.\.\]|)$`)
	settings := execTestSettings()
	for _, line := range strings.Split(execContent(runExec(t, root, settings, bash, map[string]any{"lang": "python", "code": code})), "\n") {
		if !whole.MatchString(line) {
			t.Fatalf("line-aware output shows a partial line %q", line)
		}
	}
	settings.LineAware = false
	partial := false
	for _, line := range strings.Split(execContent(runExec(t, root, settings, bash, map[string]any{"lang": "python", "code": code})), "\n") {
		if !whole.MatchString(line) {
			partial = true
		}
	}
	if !partial {
		t.Fatal("a plain cut at a budget that is not a multiple of the row size should show a partial row")
	}
}

func TestLineAwareWindowsDropOnlyPartialLines(t *testing.T) {
	head, tail := lineAwareWindows("a\nb\nc", "d\ne\nf\n")
	if head != "a\nb\n" || tail != "e\nf\n" {
		t.Fatalf("head %q tail %q", head, tail)
	}
	// One very long line has no break to cut at and is left alone.
	head, tail = lineAwareWindows("xxxxxxxxxx", "yyyyyyyyyy")
	if head != "xxxxxxxxxx" || tail != "yyyyyyyyyy" {
		t.Fatalf("long line: head %q tail %q", head, tail)
	}
	// A window that ends exactly on a break keeps everything.
	head, tail = lineAwareWindows("a\nb\n", "\nc\n")
	if head != "a\nb\n" || tail != "c\n" {
		t.Fatalf("on the break: head %q tail %q", head, tail)
	}
}

func TestLineAwareCountsEveryDroppedByteInTheMarker(t *testing.T) {
	limits := bashStreamLimits{headBytes: 25, tailBytes: 25}
	var builder strings.Builder
	for i := 0; i < 40; i++ {
		builder.WriteString("line-" + strings.Repeat("0", 2-len(itoa(i))) + itoa(i) + "\n")
	}
	lines := builder.String()
	plain := newBashOutputCollector(limits, bashStreamLimits{}, 2000, true)
	aware := newBashOutputCollector(limits, bashStreamLimits{}, 2000, true)
	aware.lineAware = true
	for _, collector := range []*bashOutputCollector{plain, aware} {
		collector.push(bashStdout, []byte(lines))
		collector.end()
	}
	plainOut, awareOut := plain.render(), aware.render()
	if awareOut.omittedBytes <= plainOut.omittedBytes {
		t.Fatalf("dropping partial lines must drop more bytes: aware %d, plain %d", awareOut.omittedBytes, plainOut.omittedBytes)
	}
	shown := int64(len(regexp.MustCompile(`\[\.\.\. \d+ bytes omitted \.\.\.\]\n?`).ReplaceAllString(awareOut.text, "")))
	if want := int64(len(lines)) - shown; awareOut.omittedBytes != want {
		t.Fatalf("omitted %d, want produced-shown = %d", awareOut.omittedBytes, want)
	}
}

func itoa(value int) string {
	return strings.TrimSpace(strings.Join([]string{string(rune('0' + value/10)), string(rune('0' + value%10))}, ""))
}

// callExecThroughTheCatalogV2 is callExecThroughTheCatalogFormat under the v2 result format.
func callExecThroughTheCatalogV2(t *testing.T, root string, settings sessionfs.NativeExecSettings, arguments string) string {
	t.Helper()
	return callExecThroughTheCatalogFormat(t, tools.ResultFormatV2, root, settings, arguments)
}

// callExecThroughTheCatalogFormat runs one exec call through a catalog bound to format and
// returns the rendered output of its function_call_output item.
func callExecThroughTheCatalogFormat(t *testing.T, format tools.ResultFormat, root string, settings sessionfs.NativeExecSettings, arguments string) string {
	t.Helper()
	if settings.Child.Shell == "" {
		settings.Child = bashTestSettings(t, root)
	}
	tool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(format)
	call, err := json.Marshal(map[string]any{"type": "function_call", "call_id": "exec-call", "name": "exec", "arguments": arguments})
	if err != nil {
		t.Fatal(err)
	}
	execution := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}
	output, err := catalog.ExecuteFunctionCall(context.Background(), call, execution)
	if err != nil {
		t.Fatal(err)
	}
	// The catalog wraps the rendered result in a function_call_output item.
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(output, &item); err != nil {
		t.Fatalf("function_call_output: %v: %s", err, output)
	}
	return item.Output
}

func TestExecThroughTheCatalogAcceptsCodeAlone(t *testing.T) {
	requireInterpreters(t, "bash", "python3")
	root := t.TempDir()
	settings := execTestSettings()
	// Neither code nor argv is required by the schema: the executor names the missing key.
	settings.Child = bashTestSettings(t, root)
	tool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.Definition.InputSchema, &schema); err != nil || len(schema.Required) != 0 {
		t.Fatalf("required = %v (%v), want none", schema.Required, err)
	}
	if got := execContent(callExecThroughTheCatalogV2(t, root, settings, `{"code":"echo $((6*7))"}`)); !strings.Contains(got, "42") {
		t.Fatalf("code alone through the catalog: %q", got)
	}
	// null is "not given" and is repaired before validation, so it costs no retry.
	if got := execContent(callExecThroughTheCatalogV2(t, root, settings, `{"lang":null,"code":"echo $((6*7))"}`)); !strings.Contains(got, "42") {
		t.Fatalf("lang null through the catalog: %q", got)
	}
	// The configured default, not a hard-coded bash, is what a call without lang runs.
	settings.DefaultLang = "python"
	if got := execContent(callExecThroughTheCatalogV2(t, root, settings, `{"code":"print(6*7)"}`)); !strings.Contains(got, "42") {
		t.Fatalf("a configured default python through the catalog: %q", got)
	}
}

func TestExecNormalizationFillsTheDefaultLanguage(t *testing.T) {
	got := normalizeExecArguments(map[string]any{"code": "ls"}, "bash")
	if got["lang"] != "bash" {
		t.Fatalf("lang = %v, want bash", got["lang"])
	}
	if got := normalizeExecArguments(map[string]any{"code": "ls"}, ""); got["lang"] != nil {
		t.Fatalf("lang = %v, want absent", got["lang"])
	}
}

func TestFindExecLangMatchesNamesAndAliasesOnly(t *testing.T) {
	settings := execTestSettings()
	if name, _, ok := findExecLang(settings, "PY"); !ok || name != "python" {
		t.Fatalf("PY -> %q %v", name, ok)
	}
	if _, _, ok := findExecLang(settings, "pyth"); ok {
		t.Fatal("a prefix must not match")
	}
}

// exec runs with the environment of its own Child settings, not with bash's.
func TestExecUsesItsOwnEnvironment(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	child := bashTestSettings(t, root)
	child.Env = map[string]string{"WHO": "exec"}

	result := runExec(t, root, execTestSettings(), child, map[string]any{"lang": "bash", "code": "echo $WHO"})
	if got := execContent(result); got != "exec\n" {
		t.Fatalf("exec environment: %q\n%s", got, result)
	}
}

func TestNormalizeExecArgumentsRepairsLangButKeepsOtherNamesForTheSchemaToRefuse(t *testing.T) {
	got := normalizeExecArguments(map[string]any{"lang": " Python ", "code": "print(1)", "language": "node"}, "bash")
	if got["lang"] != "Python" || got["code"] != "print(1)" {
		t.Fatalf("normalized = %v", got)
	}
	if got["language"] != "node" {
		t.Fatalf("a near-miss name must reach the schema, not be rewritten: %v", got)
	}
}

func loadConfiguredExecSettings(t *testing.T, root string, execCfg map[string]any) sessionfs.NativeExecSettings {
	t.Helper()
	fixture := layouttest.Write(t, layouttest.Spec{Native: map[string]any{"exec": execCfg}})
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := sessionfs.Resolve(loaded.Roots, fixture.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	config, err := sessionfs.LoadSessionSettings(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	settings := *config.NativeExec
	settings.Child = bashTestSettings(t, root)
	return settings
}

func TestExecDefaultLanguageSuggestionExitCodeGating(t *testing.T) {
	requireInterpreters(t, "bash", "python3")
	root := t.TempDir()
	nonExec := filepath.Join(root, "not-executable")
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\necho hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hintOf := func(out string) string {
		val, _ := v2HeadOf(t, out)["hint"].(string)
		return val
	}

	t.Run("production bash defaults", func(t *testing.T) {
		settings := builtinExecSettings(t, root)
		// Exit 1 (grep finding nothing) must be nonzero_exit without language hint.
		grepFail := callExecThroughTheCatalogV2(t, root, settings, `{"code":"grep -q nope /dev/null"}`)
		if v2HeadOf(t, grepFail)["exit"] != float64(1) {
			t.Fatalf("grep = %s", grepFail)
		}
		if got := hintOf(grepFail); got != "" {
			t.Fatalf("grep exit 1 carried hint %q", got)
		}
		// Exit 2 (syntax error) gets wrong-lang hint.
		syntaxFail := callExecThroughTheCatalogV2(t, root, settings, `{"code":"print(1)"}`)
		if v2HeadOf(t, syntaxFail)["exit"] != float64(2) || !strings.HasPrefix(hintOf(syntaxFail), "ran as lang=bash,") {
			t.Fatalf("syntax error = %s", syntaxFail)
		}
		// Exit 127 (command not found) gets wrong-lang hint (overrides 126/127 hint).
		notFound := callExecThroughTheCatalogV2(t, root, settings, `{"code":"const x = 1"}`)
		if v2HeadOf(t, notFound)["exit"] != float64(127) || !strings.HasPrefix(hintOf(notFound), "ran as lang=bash,") {
			t.Fatalf("127 = %s", notFound)
		}
		// Exit 126 gets 126/127 hint without wrong-lang hint.
		permDenied := callExecThroughTheCatalogV2(t, root, settings, `{"code":"./not-executable"}`)
		if v2HeadOf(t, permDenied)["exit"] != float64(126) || !strings.Contains(hintOf(permDenied), "126 means") {
			t.Fatalf("126 = %s", permDenied)
		}
		// Success carries no hint.
		if ok := callExecThroughTheCatalogV2(t, root, settings, `{"code":"echo ok"}`); !strings.HasPrefix(ok, "{}\n") || hintOf(ok) != "" {
			t.Fatalf("ok = %s", ok)
		}
		// Default alias ("shell") and explicit canonical name ("bash") keep the same gating.
		aliasMatch := callExecThroughTheCatalogV2(t, root, settings, `{"lang":"shell","code":"print(1)"}`)
		if !strings.HasPrefix(hintOf(aliasMatch), "ran as lang=bash,") {
			t.Fatalf("alias match = %s", aliasMatch)
		}
		aliasNoMatch := callExecThroughTheCatalogV2(t, root, settings, `{"lang":"shell","code":"grep -q nope /dev/null"}`)
		if v2HeadOf(t, aliasNoMatch)["exit"] != float64(1) || hintOf(aliasNoMatch) != "" {
			t.Fatalf("alias nonmatch = %s", aliasNoMatch)
		}
		explicitMatch := callExecThroughTheCatalogV2(t, root, settings, `{"lang":"bash","code":"print(1)"}`)
		if !strings.HasPrefix(hintOf(explicitMatch), "ran as lang=bash,") {
			t.Fatalf("explicit default match = %s", explicitMatch)
		}
		// Non-default language gets no hint even on its own mismatch exit code.
		nonDefault := callExecThroughTheCatalogV2(t, root, settings, `{"lang":"python","code":"echo hello"}`)
		if v2HeadOf(t, nonDefault)["exit"] != float64(1) || hintOf(nonDefault) != "" {
			t.Fatalf("non-default = %s", nonDefault)
		}
		// Non-default bash with exit 127 still keeps the 126/127 hint without wrong-lang hint.
		pyDefault := builtinExecSettingsWithDefault(t, root, "python")
		bash127 := callExecThroughTheCatalogV2(t, root, pyDefault, `{"lang":"bash","code":"const x = 1"}`)
		if v2HeadOf(t, bash127)["exit"] != float64(127) || !strings.Contains(hintOf(bash127), "127 means") {
			t.Fatalf("non-default bash 127 = %s", bash127)
		}
	})

	t.Run("configured replacement without key keeps nil behavior", func(t *testing.T) {
		settings := loadConfiguredExecSettings(t, root, map[string]any{
			"runners": map[string]any{
				"bash": map[string]any{"argv": []any{"bash", "-c", "{code}", "exec"}},
			},
		})
		res := callExecThroughTheCatalogV2(t, root, settings, `{"code":"grep -q nope /dev/null"}`)
		if v2HeadOf(t, res)["exit"] != float64(1) || !strings.HasPrefix(hintOf(res), "ran as lang=bash,") {
			t.Fatalf("replacement without key = %s", res)
		}
	})

	t.Run("explicit null keeps nil behavior", func(t *testing.T) {
		settings := loadConfiguredExecSettings(t, root, map[string]any{
			"runners": map[string]any{
				"bash": map[string]any{"argv": []any{"bash", "-c", "{code}", "exec"}, "lang_mismatch_exit_codes": nil},
			},
		})
		res := callExecThroughTheCatalogV2(t, root, settings, `{"code":"grep -q nope /dev/null"}`)
		if v2HeadOf(t, res)["exit"] != float64(1) || !strings.HasPrefix(hintOf(res), "ran as lang=bash,") {
			t.Fatalf("explicit null = %s", res)
		}
	})

	t.Run("explicit empty disables suggestion while keeping 127 hint", func(t *testing.T) {
		settings := loadConfiguredExecSettings(t, root, map[string]any{
			"runners": map[string]any{
				"bash": map[string]any{"argv": []any{"bash", "-c", "{code}", "exec"}, "lang_mismatch_exit_codes": []any{}},
			},
		})
		syntaxFail := callExecThroughTheCatalogV2(t, root, settings, `{"code":"print(1)"}`)
		if v2HeadOf(t, syntaxFail)["exit"] != float64(2) || hintOf(syntaxFail) != "" {
			t.Fatalf("empty list exit 2 = %s", syntaxFail)
		}
		notFound := callExecThroughTheCatalogV2(t, root, settings, `{"code":"const x = 1"}`)
		if v2HeadOf(t, notFound)["exit"] != float64(127) || !strings.Contains(hintOf(notFound), "127 means") {
			t.Fatalf("empty list exit 127 = %s", notFound)
		}
	})

	t.Run("populated custom list matches listed codes only", func(t *testing.T) {
		settings := loadConfiguredExecSettings(t, root, map[string]any{
			"runners": map[string]any{
				"bash": map[string]any{"argv": []any{"bash", "-c", "{code}", "exec"}, "lang_mismatch_exit_codes": []any{3, 7}},
			},
		})
		for _, code := range []string{"exit 3", "exit 7"} {
			res := callExecThroughTheCatalogV2(t, root, settings, `{"code":"`+code+`"}`)
			if !strings.HasPrefix(hintOf(res), "ran as lang=bash,") {
				t.Fatalf("%s = %s", code, res)
			}
		}
		for _, code := range []string{"exit 1", "exit 2"} {
			res := callExecThroughTheCatalogV2(t, root, settings, `{"code":"`+code+`"}`)
			if hintOf(res) != "" {
				t.Fatalf("%s unexpectedly advised: %s", code, res)
			}
		}
	})

	t.Run("missing exit code never advises", func(t *testing.T) {
		for name, list := range map[string][]int{"nil": nil, "populated": {1, 2, 127}} {
			res := bashExecutionResult(1000, bashChildResult{hasExitCode: false}, bashSpillDecision{}, nil, &shellProgram{
				name:                "bash",
				setting:             "tools.native.exec.runners.bash.argv",
				failureSuggestion:   defaultLangSuggestion("bash", []string{"bash", "python"}),
				suggestionExitCodes: list,
			})
			rendered, err := tools.Render(tools.ResultFormatV2, "call-1", res)
			if err != nil {
				t.Fatal(err)
			}
			if v2HeadOf(t, rendered)["error"] != "nonzero_exit" || v2HeadOf(t, rendered)["exit"] != nil || hintOf(rendered) != "" {
				t.Fatalf("%s missing exit = %s", name, rendered)
			}
		}
	})

	t.Run("standby path gates suggestion by exit code", func(t *testing.T) {
		isolateStandbyPool(t)
		settings := builtinExecSettingsWithDefault(t, root, "python")
		// Warm python standby first, then test matching exit 1 and non-matching exit 2.
		if warm := callExecThroughTheCatalogV2(t, root, settings, `{"code":"print('ok')"}`); !strings.HasPrefix(warm, "{}\n") {
			t.Fatalf("warm = %s", warm)
		}
		match := callExecThroughTheCatalogV2(t, root, settings, `{"code":"echo hello"}`)
		if v2HeadOf(t, match)["exit"] != float64(1) || !strings.HasPrefix(hintOf(match), "ran as lang=python,") {
			t.Fatalf("standby match = %s", match)
		}
		nonMatch := callExecThroughTheCatalogV2(t, root, settings, `{"code":"raise SystemExit(2)"}`)
		if v2HeadOf(t, nonMatch)["exit"] != float64(2) || hintOf(nonMatch) != "" {
			t.Fatalf("standby nonmatch = %s", nonMatch)
		}
	})

	t.Run("async path preserves gated suggestion in saved result", func(t *testing.T) {
		cfg := asyncmgr.DefaultConfig()
		host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer host.Close()
		settings := builtinExecSettings(t, root)
		execTool, err := NewExecTool(settings, "", host)
		if err != nil {
			t.Fatal(err)
		}
		asyncTool, err := NewAsyncTool(host)
		if err != nil {
			t.Fatal(err)
		}
		runAsync := func(code string) string {
			out, err := execToolText(execTool, context.Background(), execTool.NormalizeArguments(map[string]any{
				"code": code, "block_ms": json.Number("0"),
			}), tools.ExecutionContext{CallID: "exec", WorkspaceRoot: root, SessionDir: root, SessionKey: "s1", ResultFormat: tools.ResultFormatV2})
			if err != nil {
				t.Fatal(err)
			}
			id := execRunIDV2(t, out)
			_ = callAsyncFormat(t, asyncTool, tools.ResultFormatV2, "s1", map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
			entry, err := host.Manager().Status("s1", id)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(entry.Ref)
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		if res1 := runAsync("grep -q nope /dev/null"); v2HeadOf(t, res1)["exit"] != float64(1) || hintOf(res1) != "" {
			t.Fatalf("async exit 1 = %s", res1)
		}
		if res2 := runAsync("print(1)"); v2HeadOf(t, res2)["exit"] != float64(2) || !strings.HasPrefix(hintOf(res2), "ran as lang=bash,") {
			t.Fatalf("async exit 2 = %s", res2)
		}
	})
}

func TestExecCatalogRejectedPropertyPrecedenceAndControls(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings := execTestSettings()
	settings.Child = bashTestSettings(t, root)
	tool, err := NewExecTool(settings, "", nil)
	if err != nil {
		t.Fatalf("NewExecTool: %v", err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	call := func(id, arguments string) string {
		t.Helper()
		raw, err := json.Marshal(map[string]string{
			"type":      "function_call",
			"call_id":   id,
			"name":      "exec",
			"arguments": arguments,
		})
		if err != nil {
			t.Fatal(err)
		}
		out, err := catalog.ExecuteFunctionCall(context.Background(), raw, tools.ExecutionContext{
			CallID:        id,
			WorkspaceRoot: root,
			SessionDir:    root,
		})
		if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(out, &item); err != nil {
			t.Fatal(err)
		}
		return item.Output
	}

	// "language" is a prefix of "lang", so RejectedProperties must win over closestName ("did you mean").
	rejectedOut := call("exec-rejected", `{"language":"bash","code":"echo hi"}`)
	if v2HeadOf(t, rejectedOut)["error"] != "validation_failed" ||
		!strings.Contains(rejectedOut, "language: unknown property; exec has no language; use lang") ||
		strings.Contains(rejectedOut, "did you mean") ||
		strings.Contains(rejectedOut, "ajv_errors") {
		t.Fatalf("exec rejected-property output:\n%s", rejectedOut)
	}

	// Normal execution succeeds through the catalog.
	okOut := call("exec-ok", `{"lang":"bash","code":"echo hi"}`)
	if execContent(okOut) != "hi\n" {
		t.Fatalf("normal catalog exec output:\n%s", okOut)
	}

	// Preserved native refusal control for unknown_lang.
	unknownLang := call("exec-unknown-lang", `{"lang":"nope","code":"echo hi"}`)
	if v2HeadOf(t, unknownLang)["error"] != "unknown_lang" {
		t.Fatalf("unknown_lang refusal control:\n%s", unknownLang)
	}
}
