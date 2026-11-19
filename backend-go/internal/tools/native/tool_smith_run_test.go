package native

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// toolSmithInterpreter returns an argv for bun, or for node when it can run a .ts file.
func toolSmithInterpreter(t *testing.T) []string {
	t.Helper()
	if _, err := exec.LookPath("bun"); err == nil {
		return []string{"bun", "run", "{file}"}
	}
	if _, err := exec.LookPath("node"); err == nil {
		probe := filepath.Join(t.TempDir(), "probe.ts")
		if os.WriteFile(probe, []byte("const x: number = 1;\nconsole.log(x);\n"), 0o600) == nil {
			if out, err := exec.Command("node", probe).Output(); err == nil && strings.TrimSpace(string(out)) == "1" {
				return []string{"node", "{file}"}
			}
		}
	}
	t.Skip("neither bun nor node (with TypeScript support) is installed")
	return nil
}

func toolSmithTestSettings(t *testing.T, root string) sessionfs.NativeToolSmithSettings {
	t.Helper()
	child := bashTestSettings(t, root)
	child.TimeoutMs = 5_000
	child.MaxTimeoutMs = 10_000
	return sessionfs.NativeToolSmithSettings{
		Child:          child,
		CodeMaxBytes:   4096,
		ResultMaxBytes: 64,
		Interpreter:    toolSmithInterpreter(t),
	}
}

func runToolSmith(ctx context.Context, root string, settings sessionfs.NativeToolSmithSettings, arguments map[string]any) string {
	res, _ := executeToolSmith(ctx, normalizeToolSmithArguments(arguments), settings, "", nil, tools.ExecutionContext{
		CallID: "smith-call", WorkspaceRoot: root, SessionDir: root,
	}, nil)
	result, _ := tools.Render(tools.ResultFormatV2, "smith-call", res)
	return result
}

func smithRun(function string, input map[string]any) map[string]any {
	arguments := map[string]any{"code": function}
	if input != nil {
		arguments["input"] = input
	}
	return arguments
}

// useOwnTempDir points os.TempDir at an empty directory and returns it.
func useOwnTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	return dir
}

func requireNoLeftovers(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temp dir %s not clean: %v %v", dir, entries, err)
	}
}

func TestToolSmithRunReturnsTheValueAndRemovesItsDirectory(t *testing.T) {
	root, tmp := t.TempDir(), useOwnTempDir(t)
	settings := toolSmithTestSettings(t, root)
	result := runToolSmith(context.Background(), root, settings, smithRun("return { sum: input.a + input.b, text: 'h\u00e9' };", map[string]any{"a": 1, "b": 2}))
	if !strings.HasPrefix(result, "{}\n") || !strings.Contains(execContent(result), `{"sum":3,"text":"hé"}`) {
		t.Fatalf("result:\n%s", result)
	}
	requireNoLeftovers(t, tmp)
}

func TestToolSmithRejectsTheOldKeysAndNamesCode(t *testing.T) {
	catalog, err := BuildCatalog(toolSmithConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	for _, arguments := range []string{
		`{"run":{"code":"return 1;"}}`,
		`{"run":"return 1;"}`,
		`{"code":"return 1;","run":{"code":"return 2;"}}`,
		`{"function":"return 1;"}`,
		`{"script":"return 1;"}`,
	} {
		output := executeCatalogCall(t, catalog, "tool_smith", arguments)
		if !strings.HasPrefix(output, `{"error":"validation_failed"`) {
			t.Errorf("arguments %s were accepted:\n%s", arguments, output)
		}
	}
	for _, arguments := range []string{`{"run":{"code":"return 1;"}}`, `{"function":"return 1;"}`} {
		output := executeCatalogCall(t, catalog, "tool_smith", arguments)
		// The example sits inside the JSON string of the head's msg, so its quotes are escaped.
		if !strings.Contains(output, "top-level code string") || !strings.Contains(output, `{\"code\":\"console.log(1);\"}`) {
			t.Errorf("the error for %s does not name code:\n%s", arguments, output)
		}
	}
}

func TestToolSmithRunStdoutOnlyScriptIsTheResult(t *testing.T) {
	root := t.TempDir()
	result := runToolSmith(context.Background(), root, toolSmithTestSettings(t, root), smithRun("console.log('hello stdout');", nil))
	if !strings.HasPrefix(result, "{}\n") || !strings.Contains(result, "hello stdout") || strings.Contains(result, "[result]") {
		t.Fatalf("result:\n%s", result)
	}
}

func TestToolSmithRunStdoutAndReturnShowBoth(t *testing.T) {
	root := t.TempDir()
	result := runToolSmith(context.Background(), root, toolSmithTestSettings(t, root), smithRun("console.log('side output'); return { v: 1 };", nil))
	if !strings.Contains(result, "side output") || !strings.Contains(execContent(result), `{"v":1}`) {
		t.Fatalf("result:\n%s", result)
	}
}

func TestToolSmithRunReturnsAStringRaw(t *testing.T) {
	root := t.TempDir()
	result := runToolSmith(context.Background(), root, toolSmithTestSettings(t, root), smithRun("return 'plain';", nil))
	if !strings.Contains(execContent(result), "plain") || strings.Contains(execContent(result), `"plain"`) {
		t.Fatalf("result:\n%s", result)
	}
}

func TestToolSmithRunShowsStdoutAfterTheResult(t *testing.T) {
	root := t.TempDir()
	result := runToolSmith(context.Background(), root, toolSmithTestSettings(t, root), smithRun("console.log('log line'); return 7;", nil))
	if got := execContent(result); !strings.HasPrefix(got, "[result]\n7\n[output]\n") || !strings.Contains(got, "log line") {
		t.Fatalf("content = %q", got)
	}
}

func TestToolSmithRunReportsASyntaxError(t *testing.T) {
	root, tmp := t.TempDir(), useOwnTempDir(t)
	result := runToolSmith(context.Background(), root, toolSmithTestSettings(t, root), smithRun("return (;", nil))
	head := v2HeadOf(t, result)
	if head["exit"] == nil || execContent(result) == "" {
		t.Fatalf("result:\n%s", result)
	}
	requireNoLeftovers(t, tmp)
}

func TestToolSmithRunReportsAThrownError(t *testing.T) {
	root, tmp := t.TempDir(), useOwnTempDir(t)
	result := runToolSmith(context.Background(), root, toolSmithTestSettings(t, root), smithRun("throw new Error('kaboom');", nil))
	head := v2HeadOf(t, result)
	if head["exit"] != float64(1) || !strings.Contains(execContent(result), "kaboom") {
		t.Fatalf("result:\n%s", result)
	}
	requireNoLeftovers(t, tmp)
}

func TestToolSmithRunTimesOut(t *testing.T) {
	root, tmp := t.TempDir(), useOwnTempDir(t)
	settings := toolSmithTestSettings(t, root)
	settings.Child.TimeoutMs = 400
	result := runToolSmith(context.Background(), root, settings, smithRun("await new Promise(() => setInterval(() => {}, 1000));", nil))
	head := v2HeadOf(t, result)
	if head["error"] != "timeout" {
		t.Fatalf("result:\n%s", result)
	}
	requireNoLeftovers(t, tmp)
}

func TestToolSmithCatalogRejectsATimeoutArgument(t *testing.T) {
	catalog, err := BuildCatalog(toolSmithConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	for _, arguments := range []string{
		`{"code":"return 1;","timeout_ms":60000}`,
	} {
		output := executeCatalogCall(t, catalog, "tool_smith", arguments)
		if !strings.HasPrefix(output, `{"error":"validation_failed"`) || !strings.Contains(output, "timeout_ms: unknown property") {
			t.Errorf("arguments %s were accepted:\n%s", arguments, output)
		}
	}
}

func TestToolSmithRunCutsALongValueWithAMarker(t *testing.T) {
	root := t.TempDir()
	settings := toolSmithTestSettings(t, root)
	result := runToolSmith(context.Background(), root, settings, smithRun("return '\u00e9'.repeat(100);", nil))
	content := execContent(result)
	head := v2HeadOf(t, result)
	if head["cut"] != true || !strings.Contains(content, "[result cut: ") {
		t.Fatalf("result:\n%s", result)
	}
	body := strings.SplitN(strings.TrimPrefix(content, "[result]\n"), "\n[result cut", 2)[0]
	if len(body) > int(settings.ResultMaxBytes) || strings.ContainsRune(body, '\uFFFD') {
		t.Fatalf("cut body %d bytes: %q", len(body), body)
	}
}

func TestToolSmithRunReportsAMissingInterpreter(t *testing.T) {
	root, tmp := t.TempDir(), useOwnTempDir(t)
	settings := toolSmithTestSettings(t, root)
	settings.Interpreter = []string{"definitely-not-installed-interpreter", "{file}"}
	result := runToolSmith(context.Background(), root, settings, smithRun("return 1;", nil))
	if v2HeadOf(t, result)["error"] != "interpreter_unavailable" {
		t.Fatalf("result:\n%s", result)
	}
	requireNoLeftovers(t, tmp)
}

func TestToolSmithRunCancelLeavesNoChild(t *testing.T) {
	root, tmp := t.TempDir(), useOwnTempDir(t)
	settings := toolSmithTestSettings(t, root)
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if _, err := os.Stat(pidFile); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
	}()
	runToolSmith(ctx, root, settings, smithRun(
		"await Bun_or_node_write(input.pidFile); await new Promise(() => setInterval(() => {}, 1000));\nasync function Bun_or_node_write(p) { (await import('node:fs')).writeFileSync(p, String(process.pid)); }",
		map[string]any{"pidFile": pidFile}))
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the script never wrote its pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		t.Fatalf("child %d still runs after cancel", pid)
	}
	requireNoLeftovers(t, tmp)
}

func TestToolSmithRunRefusesBadParameters(t *testing.T) {
	root, tmp := t.TempDir(), useOwnTempDir(t)
	settings := toolSmithTestSettings(t, root)
	for name, arguments := range map[string]map[string]any{
		"empty code":      {"code": ""},
		"blank code":      {"code": "  \n"},
		"too large":       smithRun(strings.Repeat("x", int(settings.CodeMaxBytes)), nil),
		"input too large": smithRun("return 1;", map[string]any{"big": strings.Repeat("x", int(settings.CodeMaxBytes))}),
	} {
		result := runToolSmith(context.Background(), root, settings, arguments)
		if v2HeadOf(t, result)["error"] != "invalid_input" {
			t.Fatalf("%s:\n%s", name, result)
		}
		if name != "too large" && name != "input too large" && !strings.Contains(result, "code is empty") {
			t.Fatalf("%s has no example:\n%s", name, result)
		}
	}
	requireNoLeftovers(t, tmp)
}

// A call with neither run nor filters is a list, so it is not an input error; it fails only
// when the library cannot be read.
func TestToolSmithCallWithNeitherRunNorFiltersListsInsteadOfRefusing(t *testing.T) {
	root := t.TempDir()
	settings := toolSmithTestSettings(t, root)
	if result := runToolSmith(context.Background(), root, settings, map[string]any{}); v2HeadOf(t, result)["error"] == "invalid_input" {
		t.Fatalf("neither is a list now:\n%s", result)
	}
}

func TestToolSmithRunRejectsANonObjectInput(t *testing.T) {
	root := t.TempDir()
	for name, input := range map[string]any{"string": "x", "array": []any{1.0}} {
		result := runToolSmith(context.Background(), root, toolSmithTestSettings(t, root), map[string]any{"code": "return 1;", "input": input})
		if v2HeadOf(t, result)["error"] != "invalid_input" || !strings.Contains(result, "input must be an object") {
			t.Errorf("%s:\n%s", name, result)
		}
	}
}

func TestToolSmithRunWinsOverFiltersAndSaysSo(t *testing.T) {
	root := t.TempDir()
	tool, err := NewToolSmithTool(toolSmithTestSettings(t, root), "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := cat.ExecuteFunctionCall(context.Background(), makeCallJSON(t, "smith-ignored", "tool_smith", `{"code":"return 5;","filters":["read*"]}`), tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root})
	if err != nil {
		t.Fatal(err)
	}
	_, result, _ := decodeResultOutput(t, raw)
	if !strings.Contains(execContent(result), "5") || !strings.Contains(result, `"ignored":["filters"]`) {
		t.Fatalf("result:\n%s", result)
	}
}
