package native

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func listTestSettings(dir string) sessionfs.NativeToolSmithSettings {
	return sessionfs.NativeToolSmithSettings{FunctionsDir: dir, ListMaxResults: 50, ListMaxFiles: 200, ListHeaderBytes: 2048}
}

func listTestFunction(name, description string) string {
	return fmt.Sprintf("// %s\nexport async function %s(input: {a: string}) {\n  return 1;\n}\n", description, name)
}

func listTestWrite(t *testing.T, root, relative, content string) {
	t.Helper()
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runToolSmithList(root string, settings sessionfs.NativeToolSmithSettings, filters ...string) string {
	items := make([]any, len(filters))
	for index, filter := range filters {
		items[index] = filter
	}
	out, _ := tools.Render(executeToolSmithList(map[string]any{"filters": items}, settings, tools.ExecutionContext{CallID: "list-call", WorkspaceRoot: root}))
	return out
}

func TestToolSmithListParsesHeaderAndSignature(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/trace_callers.ts", "\n// Find callers of a symbol\n// second line\n\nexport async function trace_callers(\n")
	listTestWrite(t, root, "fn/inspect.ts", "// Search project code\r\nexport async function inspect(input: {query: string, path?: string}): Promise<string> {\r\n}\r\n")
	listTestWrite(t, root, "fn/notes.txt", "ignored")
	result := runToolSmithList(root, listTestSettings("fn"))
	content := execContent(result)
	want := toolSmithListLegend + "\nfn.inspect(input: {query: string, path?: string})   inspect.ts — Search project code\nfn.trace_callers()   trace_callers.ts — Find callers of a symbol"
	if !strings.HasPrefix(result, "{}\n") || content != want {
		t.Fatalf("content = %q\nresult:\n%s", content, result)
	}
}

// TestToolSmithListCapsTheMalformedFilesItShows is P6BM-11: the problems half is bounded by the
// library directory, not by list_max_files, so it is capped like the entries are.
func TestToolSmithListCapsTheMalformedFilesItShows(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"bad_a", "bad_b", "bad_c", "bad_d", "bad_e"} {
		listTestWrite(t, root, "fn/"+name+".ts", "export function x() {}\n")
	}
	settings := listTestSettings("fn")
	settings.ListMaxResults = 2
	content := execContent(runToolSmithList(root, settings))
	if got := strings.Count(content, "- bad_"); got != 2 {
		t.Fatalf("listed %d malformed files, want 2:\n%s", got, content)
	}
	if !strings.Contains(content, "malformed files (5):") || !strings.Contains(content, "- …and 3 more") {
		t.Fatalf("the listing does not say how many files are hidden:\n%s", content)
	}
}

func TestToolSmithListFiltersAreOrOfElementsAndOfTermsWithNot(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/alpha_one.ts", listTestFunction("alpha_one", "Search the Web"))
	listTestWrite(t, root, "fn/alpha_two.ts", listTestFunction("alpha_two", "Other"))
	listTestWrite(t, root, "fn/beta.ts", listTestFunction("beta", "search things"))
	settings := listTestSettings("fn")
	if got := execContent(runToolSmithList(root, settings, "ALPHA")); !strings.Contains(got, "alpha_one") || !strings.Contains(got, "alpha_two") || strings.Contains(got, "beta") {
		t.Fatalf("single filter: %q", got)
	}
	if got := execContent(runToolSmithList(root, settings, "alpha&web")); !strings.Contains(got, "fn.alpha_one(") || strings.Contains(got, "alpha_two") || strings.Contains(got, "beta") {
		t.Fatalf("AND in one element: %q", got)
	}
	if got := execContent(runToolSmithList(root, settings, "alpha_one", "beta")); !strings.Contains(got, "fn.alpha_one(") || !strings.Contains(got, "fn.beta(") || strings.Contains(got, "alpha_two") {
		t.Fatalf("elements are OR: %q", got)
	}
	if got := execContent(runToolSmithList(root, settings, "alpha*&!*web*")); !strings.Contains(got, "fn.alpha_two(") || strings.Contains(got, "alpha_one") {
		t.Fatalf("NOT term: %q", got)
	}
	if got := execContent(runToolSmithList(root, settings, `!alpha*`)); !strings.Contains(got, "fn.beta(") || strings.Contains(got, "alpha_") {
		t.Fatalf("NOT-only element: %q", got)
	}
	if got := execContent(runToolSmithList(root, settings, `\*beta`)); strings.Contains(got, "fn.beta(") {
		t.Fatalf("escaped star must be literal: %q", got)
	}
	result := runToolSmithList(root, settings, "nothing-matches")
	if result != "{}\n" {
		t.Fatalf("no match:\n%s", result)
	}
}

func TestToolSmithListCapsResultsAndFiles(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c", "d"} {
		listTestWrite(t, root, "fn/"+name+".ts", listTestFunction(name, "Function "+name))
	}
	settings := listTestSettings("fn")
	settings.ListMaxResults = 2
	result := runToolSmithList(root, settings)
	head := v2HeadOf(t, result)
	if head["cut"] != true || head["shown"] != "2 of 4" {
		t.Fatalf("head = %v\n%s", head, result)
	}
	if strings.Contains(execContent(result), "c(") {
		t.Fatalf("result:\n%s", result)
	}

	settings = listTestSettings("fn")
	settings.ListMaxFiles = 3
	result = runToolSmithList(root, settings)
	head = v2HeadOf(t, result)
	if head["cut"] != true || head["shown"] != "3 of 3; scanned 3 of 4 files" {
		t.Fatalf("head = %v\n%s", head, result)
	}
	if strings.Contains(execContent(result), "d(") {
		t.Fatalf("file past the cap listed:\n%s", result)
	}

	if got := v2HeadOf(t, runToolSmithList(root, listTestSettings("fn")))["cut"]; got != nil {
		t.Fatalf("uncut result truncated = %q", got)
	}
}

func TestToolSmithListReadsOnlyTheHeaderBytes(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/late.ts", "// Late\n"+strings.Repeat("// pad\n", 20)+"export async function late(input) {}\n")
	settings := listTestSettings("fn")
	settings.ListHeaderBytes = 40
	result := runToolSmithList(root, settings)
	if !strings.Contains(execContent(result), "late.ts: no `export async function late(`") {
		t.Fatalf("result:\n%s", result)
	}
}

func TestToolSmithListEmptyLibraryIsOkAndMissingDirectoryIsEmptyAndNonDirectoryIsAnError(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "fn"), 0o755); err != nil {
		t.Fatal(err)
	}
	result := runToolSmithList(root, listTestSettings("fn"))
	if result != "{}\n" {
		t.Fatalf("empty:\n%s", result)
	}
	result = runToolSmithList(root, listTestSettings("missing"))
	if result != "{}\n" {
		t.Fatalf("missing:\n%s", result)
	}
	result = runToolSmithList(root, listTestSettings(".jad/functions"), "read*")
	if result != "{}\n" {
		t.Fatalf("missing parent with a filter:\n%s", result)
	}
	listTestWrite(t, root, "plain", "x")
	if result = runToolSmithList(root, listTestSettings("plain")); v2HeadOf(t, result)["error"] != "list_failed" {
		t.Fatalf("file as directory:\n%s", result)
	}
}

func TestToolSmithListReportsAllMalformedFilesInOneSection(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/good.ts", listTestFunction("good", "Fine"))
	listTestWrite(t, root, "fn/BadName.ts", listTestFunction("BadName", "Bad"))
	listTestWrite(t, root, "fn/nohead.ts", "export async function nohead() {}\n")
	listTestWrite(t, root, "fn/wrongfn.ts", "// Described\nexport async function other() {}\n")
	result := runToolSmithList(root, listTestSettings("fn"))
	content := execContent(result)
	if !strings.HasPrefix(content, toolSmithListLegend+"\nfn.good(input: {a: string})   good.ts — Fine\n\nmalformed files (3):\n") {
		t.Fatalf("content = %q", content)
	}
	listTestWrite(t, root, "fn/my-helper.ts", "// Dash\nexport async function my() {}\n")
	if got := execContent(runToolSmithList(root, listTestSettings("fn"))); !strings.Contains(got, "- my-helper.ts: name must match") || strings.Contains(got, "fn.my-helper") || strings.Contains(got, `fn["my-helper"]`) {
		t.Fatalf("non-identifier name must be reported malformed, not listed: %q", got)
	}
	for _, want := range []string{"- BadName.ts: name must match", "- nohead.ts: missing leading // header", "- wrongfn.ts: no `export async function wrongfn(`"} {
		if !strings.Contains(content, want) {
			t.Fatalf("missing %q in %q", want, content)
		}
	}
	if !strings.HasPrefix(result, "{}\n") {
		t.Fatalf("result:\n%s", result)
	}
}

func TestToolSmithListRejectsPathsThatEscapeTheWorkspace(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "work")
	listTestWrite(t, root, "keep", "x")
	listTestWrite(t, parent, "outside/out.ts", listTestFunction("out", "Outside"))
	if err := os.Symlink(filepath.Join(parent, "outside"), filepath.Join(root, "linked")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for name, dir := range map[string]string{
		"absolute":     filepath.Join(parent, "outside"),
		"dotdot":       "../outside",
		"inner dotdot": "fn/../../outside",
		"symlink":      "linked",
	} {
		result := runToolSmithList(root, listTestSettings(dir))
		if v2HeadOf(t, result)["error"] != "list_failed" || strings.Contains(result, "out(") {
			t.Errorf("%s:\n%s", name, result)
		}
	}
}

func TestToolSmithListDoesNotFollowFileSymlinksOutOfTheLibrary(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "work")
	listTestWrite(t, root, "fn/good.ts", listTestFunction("good", "Fine"))
	listTestWrite(t, parent, "secret.ts", listTestFunction("leak", "Secret"))
	if err := os.Symlink(filepath.Join(parent, "secret.ts"), filepath.Join(root, "fn", "leak.ts")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	content := execContent(runToolSmithList(root, listTestSettings("fn")))
	if !strings.Contains(content, "- leak.ts: symlink leaves the functions directory") || strings.Contains(content, "Secret") {
		t.Fatalf("content = %q", content)
	}
}

func TestToolSmithListRejectsNonStringFilters(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/a.ts", listTestFunction("a", "A"))
	result, _ := tools.Render(executeToolSmithList(map[string]any{"filters": []any{"a", 123.0}}, listTestSettings("fn"), tools.ExecutionContext{CallID: "list-call", WorkspaceRoot: root}))
	if v2HeadOf(t, result)["error"] != "invalid_input" || !strings.Contains(result, "filters must be strings") {
		t.Fatalf("result:\n%s", result)
	}
}

func TestToolSmithListRefusesInvalidFilterSyntax(t *testing.T) {
	root := t.TempDir()
	listTestWrite(t, root, "fn/alpha.ts", listTestFunction("alpha", "Search"))
	for _, filter := range []string{"alpha&", "&alpha", "!", "a&&b"} {
		result := runToolSmithList(root, listTestSettings("fn"), filter)
		if !strings.Contains(result, "invalid_input") || !strings.Contains(result, "filters are invalid") || strings.Contains(result, "fn.alpha(") {
			t.Errorf("filter %q was not refused:\n%s", filter, result)
		}
	}
	if got := runToolSmithList(root, listTestSettings("fn"), " ", ""); !strings.Contains(got, "fn.alpha(") {
		t.Errorf("blank filters must stay dropped:\n%s", got)
	}
}
