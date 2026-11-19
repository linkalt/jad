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

// execContent returns the text between the content fences of a rendered tool result.
func execContent(result string) string {
	marker := "--- CONTENT token="
	start := strings.Index(result, marker)
	if start < 0 {
		return ""
	}
	start = strings.Index(result[start:], "\n") + start + 1
	end := strings.Index(result, "\n--- END CONTENT")
	if end < 0 || end < start {
		return ""
	}
	return result[start:end]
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
	text, err := tools.Render(tools.ResultFormatV1, execution.CallID, res)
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
		if got := execContent(result); got != tc.want || !strings.Contains(result, `"status":"ok"`) {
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
	if !strings.Contains(result, `"status":"error"`) || execField(result, "error_code") != "nonzero_exit" || execField(result, "exit_code") != "3" {
		t.Fatalf("result = %s", result)
	}
	if got := execContent(result); got != "[stdout]\npartial\n[stderr]\nboom\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestExecFailureInTheDefaultLanguageSaysWhatRanAndHowToPickAnother(t *testing.T) {
	requireInterpreters(t, "python3", "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	// Python code that reached bash, as when a model assumes Python and leaves lang out.
	result := runExec(t, root, settings, bash, map[string]any{"code": "import json\nprint(json.dumps({'a': 1}))"})
	if !strings.Contains(result, `"status":"error"`) || execField(result, "error_code") != "nonzero_exit" {
		t.Fatalf("result = %s", result)
	}
	want := "ran as lang=bash, the default when lang is omitted; if the code is for another interpreter, pass lang (available: python, node, bash, sh, ts)"
	if got := execField(result, "suggestion"); got != want {
		t.Fatalf("suggestion = %q, want %q", got, want)
	}
	// The same code with its own language works, so the advice leads somewhere.
	fixed := runExec(t, root, settings, bash, map[string]any{"lang": "python", "code": "import json\nprint(json.dumps({'a': 1}))"})
	if !strings.Contains(fixed, `"status":"ok"`) {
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
	if got := execField(failed, "suggestion"); !strings.HasPrefix(got, "ran as lang=python, the default when lang is omitted;") {
		t.Fatalf("suggestion = %q\n%s", got, failed)
	}
	if ok := runExec(t, root, settings, bash, map[string]any{"code": "print(1)"}); execField(ok, "suggestion") != "" {
		t.Fatalf("a successful call carries advice: %s", ok)
	}
	// A call that names another language than the default is not advised about the default.
	if other := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "exit 3"}); execField(other, "suggestion") != "" {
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
	if got := execField(result, "result_truncated_bytes"); got != "30" {
		t.Fatalf("result_truncated_bytes = %q", got)
	}
}

func TestExecRefusesCodeOverTheLimitWholeAndCountsBytes(t *testing.T) {
	requireInterpreters(t, "bash")
	root := t.TempDir()
	settings, bash := execTestSettings(), bashTestSettings(t, root)
	settings.CodeMaxBytes = 20
	marker := filepath.Join(root, "must-not-exist")
	result := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": "touch " + marker + "; echo xxxxxxxxxxxx"})
	if execField(result, "error_code") != "code_too_large" {
		t.Fatalf("result = %s", result)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the program started although its code was refused")
	}
	settings.CodeMaxBytes = 12
	if execField(runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": ": ✓✓✓✓✓"}), "error_code") != "code_too_large" {
		t.Fatal("5 three-byte characters are 15 bytes and must be over a limit of 12")
	}
	if got := runExec(t, root, settings, bash, map[string]any{"lang": "bash", "code": ": ✓✓✓"}); !strings.Contains(got, `"status":"ok"`) {
		t.Fatalf("3 three-byte characters are 9 bytes and must fit: %s", got)
	}
}

func TestExecListsTheAvailableLanguagesForAnUnknownOne(t *testing.T) {
	root := t.TempDir()
	result := runExec(t, root, execTestSettings(), bashTestSettings(t, root), map[string]any{"lang": "cobol", "code": "x"})
	if execField(result, "error_code") != "unknown_lang" || !strings.Contains(execField(result, "available"), "python, node, bash") {
		t.Fatalf("result = %s", result)
	}
}

func TestExecNamesTheSettingForAnInterpreterThatIsNotInstalled(t *testing.T) {
	root := t.TempDir()
	settings := execTestSettings()
	settings.LangNames = append(settings.LangNames, "ghost")
	settings.Langs["ghost"] = sessionfs.NativeExecLang{Argv: []string{"definitely-not-installed-xyz", "-"}, Mode: sessionfs.NativeExecModeStdin, Aliases: []string{}}
	result := runExec(t, root, settings, bashTestSettings(t, root), map[string]any{"lang": "ghost", "code": "x"})
	if execField(result, "error_code") != "interpreter_unavailable" || execField(result, "interpreter") != "definitely-not-installed-xyz" ||
		!strings.Contains(execField(result, "suggestion"), "tools.native.exec.runners.ghost.argv") {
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
	if execField(result, "error_code") != "timeout" {
		t.Fatalf("result = %s", result)
	}
	if suggestion := execField(result, "suggestion"); !strings.Contains(suggestion, "tools.native.exec.timeout_ms") || strings.Contains(suggestion, "tools.native.bash") {
		t.Fatalf("timeout advice = %q, want it to name tools.native.exec.timeout_ms", suggestion)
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

// callExecThroughTheCatalogV1 is callExecThroughTheCatalogFormat under the v1 result format.
func callExecThroughTheCatalogV1(t *testing.T, root string, settings sessionfs.NativeExecSettings, arguments string) string {
	t.Helper()
	return callExecThroughTheCatalogFormat(t, tools.ResultFormatV1, root, settings, arguments)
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
	if got := execContent(callExecThroughTheCatalogV1(t, root, settings, `{"code":"echo $((6*7))"}`)); !strings.Contains(got, "42") {
		t.Fatalf("code alone through the catalog: %q", got)
	}
	// null is "not given" and is repaired before validation, so it costs no retry.
	if got := execContent(callExecThroughTheCatalogV1(t, root, settings, `{"lang":null,"code":"echo $((6*7))"}`)); !strings.Contains(got, "42") {
		t.Fatalf("lang null through the catalog: %q", got)
	}
	// The configured default, not a hard-coded bash, is what a call without lang runs.
	settings.DefaultLang = "python"
	if got := execContent(callExecThroughTheCatalogV1(t, root, settings, `{"code":"print(6*7)"}`)); !strings.Contains(got, "42") {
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

	t.Run("production bash defaults", func(t *testing.T) {
		settings := builtinExecSettings(t, root)
		// Exit 1 (grep finding nothing) must be nonzero_exit without language suggestion.
		grepFail := callExecThroughTheCatalogV1(t, root, settings, `{"code":"grep -q nope /dev/null"}`)
		if !strings.Contains(grepFail, `"status":"error"`) || execField(grepFail, "error_code") != "nonzero_exit" || execField(grepFail, "exit_code") != "1" {
			t.Fatalf("grep = %s", grepFail)
		}
		if got := execField(grepFail, "suggestion"); got != "" {
			t.Fatalf("grep exit 1 carried suggestion %q", got)
		}
		// Exit 2 (syntax error) gets suggestion.
		syntaxFail := callExecThroughTheCatalogV1(t, root, settings, `{"code":"print(1)"}`)
		if execField(syntaxFail, "exit_code") != "2" || !strings.HasPrefix(execField(syntaxFail, "suggestion"), "ran as lang=bash,") {
			t.Fatalf("syntax error = %s", syntaxFail)
		}
		// Exit 127 (command not found) gets both 127 hint and suggestion.
		notFound := callExecThroughTheCatalogV1(t, root, settings, `{"code":"const x = 1"}`)
		if execField(notFound, "exit_code") != "127" || execField(notFound, "hint") == "" || !strings.HasPrefix(execField(notFound, "suggestion"), "ran as lang=bash,") {
			t.Fatalf("127 = %s", notFound)
		}
		// Exit 126 gets 126/127 hint without suggestion.
		permDenied := callExecThroughTheCatalogV1(t, root, settings, `{"code":"./not-executable"}`)
		if execField(permDenied, "exit_code") != "126" || execField(permDenied, "hint") == "" || execField(permDenied, "suggestion") != "" {
			t.Fatalf("126 = %s", permDenied)
		}
		// Success carries no suggestion.
		if ok := callExecThroughTheCatalogV1(t, root, settings, `{"code":"echo ok"}`); !strings.Contains(ok, `"status":"ok"`) || execField(ok, "suggestion") != "" {
			t.Fatalf("ok = %s", ok)
		}
		// Default alias ("shell") and explicit canonical name ("bash") keep the same gating.
		aliasMatch := callExecThroughTheCatalogV1(t, root, settings, `{"lang":"shell","code":"print(1)"}`)
		if !strings.HasPrefix(execField(aliasMatch, "suggestion"), "ran as lang=bash,") {
			t.Fatalf("alias match = %s", aliasMatch)
		}
		aliasNoMatch := callExecThroughTheCatalogV1(t, root, settings, `{"lang":"shell","code":"grep -q nope /dev/null"}`)
		if execField(aliasNoMatch, "exit_code") != "1" || execField(aliasNoMatch, "suggestion") != "" {
			t.Fatalf("alias nonmatch = %s", aliasNoMatch)
		}
		explicitMatch := callExecThroughTheCatalogV1(t, root, settings, `{"lang":"bash","code":"print(1)"}`)
		if !strings.HasPrefix(execField(explicitMatch, "suggestion"), "ran as lang=bash,") {
			t.Fatalf("explicit default match = %s", explicitMatch)
		}
		// Non-default language gets no suggestion even on its own mismatch exit code.
		nonDefault := callExecThroughTheCatalogV1(t, root, settings, `{"lang":"python","code":"echo hello"}`)
		if execField(nonDefault, "exit_code") != "1" || execField(nonDefault, "suggestion") != "" {
			t.Fatalf("non-default = %s", nonDefault)
		}
		// Non-default bash with exit 127 still keeps the 126/127 hint without suggestion.
		pyDefault := builtinExecSettingsWithDefault(t, root, "python")
		bash127 := callExecThroughTheCatalogV1(t, root, pyDefault, `{"lang":"bash","code":"const x = 1"}`)
		if execField(bash127, "exit_code") != "127" || execField(bash127, "hint") == "" || execField(bash127, "suggestion") != "" {
			t.Fatalf("non-default bash 127 = %s", bash127)
		}
	})

	t.Run("configured replacement without key keeps nil behavior", func(t *testing.T) {
		settings := loadConfiguredExecSettings(t, root, map[string]any{
			"runners": map[string]any{
				"bash": map[string]any{"argv": []any{"bash", "-c", "{code}", "exec"}},
			},
		})
		res := callExecThroughTheCatalogV1(t, root, settings, `{"code":"grep -q nope /dev/null"}`)
		if execField(res, "exit_code") != "1" || !strings.HasPrefix(execField(res, "suggestion"), "ran as lang=bash,") {
			t.Fatalf("replacement without key = %s", res)
		}
	})

	t.Run("explicit null keeps nil behavior", func(t *testing.T) {
		settings := loadConfiguredExecSettings(t, root, map[string]any{
			"runners": map[string]any{
				"bash": map[string]any{"argv": []any{"bash", "-c", "{code}", "exec"}, "lang_mismatch_exit_codes": nil},
			},
		})
		res := callExecThroughTheCatalogV1(t, root, settings, `{"code":"grep -q nope /dev/null"}`)
		if execField(res, "exit_code") != "1" || !strings.HasPrefix(execField(res, "suggestion"), "ran as lang=bash,") {
			t.Fatalf("explicit null = %s", res)
		}
	})

	t.Run("explicit empty disables suggestion while keeping 127 hint", func(t *testing.T) {
		settings := loadConfiguredExecSettings(t, root, map[string]any{
			"runners": map[string]any{
				"bash": map[string]any{"argv": []any{"bash", "-c", "{code}", "exec"}, "lang_mismatch_exit_codes": []any{}},
			},
		})
		syntaxFail := callExecThroughTheCatalogV1(t, root, settings, `{"code":"print(1)"}`)
		if execField(syntaxFail, "exit_code") != "2" || execField(syntaxFail, "suggestion") != "" {
			t.Fatalf("empty list exit 2 = %s", syntaxFail)
		}
		notFound := callExecThroughTheCatalogV1(t, root, settings, `{"code":"const x = 1"}`)
		if execField(notFound, "exit_code") != "127" || execField(notFound, "hint") == "" || execField(notFound, "suggestion") != "" {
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
			res := callExecThroughTheCatalogV1(t, root, settings, `{"code":"`+code+`"}`)
			if !strings.HasPrefix(execField(res, "suggestion"), "ran as lang=bash,") {
				t.Fatalf("%s = %s", code, res)
			}
		}
		for _, code := range []string{"exit 1", "exit 2"} {
			res := callExecThroughTheCatalogV1(t, root, settings, `{"code":"`+code+`"}`)
			if execField(res, "suggestion") != "" {
				t.Fatalf("%s unexpectedly advised: %s", code, res)
			}
		}
	})

	t.Run("missing exit code never advises", func(t *testing.T) {
		for name, list := range map[string][]int{"nil": nil, "populated": {1, 2, 127}} {
			rendered := renderBashExecutionResult("call-1", ".", "bash", 1000, bashChildResult{hasExitCode: false}, bashSpillDecision{}, nil, &shellProgram{
				name:                "bash",
				setting:             "tools.native.exec.runners.bash.argv",
				failureSuggestion:   defaultLangSuggestion("bash", []string{"bash", "python"}),
				suggestionExitCodes: list,
			}, "tools.native.exec")
			if execField(rendered, "error_code") != "nonzero_exit" || execField(rendered, "exit_code") != "" || execField(rendered, "suggestion") != "" {
				t.Fatalf("%s missing exit = %s", name, rendered)
			}
		}
	})

	t.Run("standby path gates suggestion by exit code", func(t *testing.T) {
		isolateStandbyPool(t)
		settings := builtinExecSettingsWithDefault(t, root, "python")
		// Warm python standby first, then test matching exit 1 and non-matching exit 2.
		if warm := callExecThroughTheCatalogV1(t, root, settings, `{"code":"print('ok')"}`); !strings.Contains(warm, `"status":"ok"`) {
			t.Fatalf("warm = %s", warm)
		}
		match := callExecThroughTheCatalogV1(t, root, settings, `{"code":"echo hello"}`)
		if execField(match, "exit_code") != "1" || !strings.HasPrefix(execField(match, "suggestion"), "ran as lang=python,") {
			t.Fatalf("standby match = %s", match)
		}
		nonMatch := callExecThroughTheCatalogV1(t, root, settings, `{"code":"raise SystemExit(2)"}`)
		if execField(nonMatch, "exit_code") != "2" || execField(nonMatch, "suggestion") != "" {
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
			}), tools.ExecutionContext{CallID: "exec", WorkspaceRoot: root, SessionDir: root, SessionKey: "s1", ResultFormat: tools.ResultFormatV1})
			if err != nil {
				t.Fatal(err)
			}
			id := execRunIDOf(t, out)
			_ = callAsyncV1(t, asyncTool, "s1", map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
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
		if res1 := runAsync("grep -q nope /dev/null"); execField(res1, "exit_code") != "1" || execField(res1, "suggestion") != "" {
			t.Fatalf("async exit 1 = %s", res1)
		}
		if res2 := runAsync("print(1)"); execField(res2, "exit_code") != "2" || !strings.HasPrefix(execField(res2, "suggestion"), "ran as lang=bash,") {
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
	catalog = catalog.WithResultFormat(tools.ResultFormatV1)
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
	if !strings.Contains(rejectedOut, `"summary":"Invalid arguments for exec: 1 issue"`) ||
		!strings.Contains(rejectedOut, "issue_1: language: unknown property; exec has no language; use lang\n") ||
		strings.Contains(rejectedOut, "did you mean") ||
		strings.Contains(rejectedOut, "ajv_errors") {
		t.Fatalf("exec rejected-property output:\n%s", rejectedOut)
	}
	if strings.Index(rejectedOut, "issue_1:") > strings.Index(rejectedOut, "example_operation:") {
		t.Fatalf("example_operation must appear after issue_1:\n%s", rejectedOut)
	}

	// Normal execution succeeds through the catalog.
	okOut := call("exec-ok", `{"lang":"bash","code":"echo hi"}`)
	if execContent(okOut) != "hi\n" {
		t.Fatalf("normal catalog exec output:\n%s", okOut)
	}

	// Preserved native refusal control for unknown_lang.
	unknownLang := call("exec-unknown-lang", `{"lang":"nope","code":"echo hi"}`)
	if !strings.Contains(unknownLang, "error_code: unknown_lang") {
		t.Fatalf("unknown_lang refusal control:\n%s", unknownLang)
	}
}
