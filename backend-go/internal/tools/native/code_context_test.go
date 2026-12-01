package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func codeContextTestSettings(storage string) sessionfs.NativeCodeContextSettings {
	return sessionfs.NativeCodeContextSettings{
		StorageDir:          storage,
		Policy:              sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{}},
		MaxEntries:          50,
		MaxDescriptionChars: 400,
		MaxRangeLines:       100,
		MaxFileBytes:        1 << 20,
		MaxOutputBytes:      1 << 20,
		MaxListBytes:        16_384,
		MaxStorageBytes:     1 << 20,
		Relocate:            true,
		DefaultPriority:     6,
		MaxScanTasks:        200,
		MaxBatchItems:       50,
	}
}

// codeContextFixture is a workspace with the tool loaded from the sample definition, so
// the sample file, the catalog wiring and the schema are exercised with every call. Its catalog
// renders under the v2 result format, whatever the package default is.
type codeContextFixture struct {
	t         *testing.T
	root      string
	catalog   *tools.Catalog
	execution tools.ExecutionContext
}

func newCodeContextFixture(t *testing.T, mutate func(*sessionfs.NativeCodeContextSettings)) *codeContextFixture {
	t.Helper()
	return newCodeContextFixtureAt(t, t.TempDir(), filepath.Join(t.TempDir(), "ctx"), mutate)
}

func newCodeContextFixtureAt(t *testing.T, root, storage string, mutate func(*sessionfs.NativeCodeContextSettings)) *codeContextFixture {
	t.Helper()
	settings := codeContextTestSettings(storage)
	if mutate != nil {
		mutate(&settings)
	}
	catalog, err := BuildCatalog(sessionfs.SessionConfig{
		SettingPath:          filepath.Join(root, "setting.json"),
		ToolDefinitionPaths:  []string{filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "code_context.json")},
		ExtensionCodeContext: &settings,
	})
	if err != nil {
		t.Fatalf("BuildCatalog: %v", err)
	}
	return &codeContextFixture{t: t, root: root, catalog: catalog, execution: tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00executor"}}
}

func (f *codeContextFixture) write(name, content string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *codeContextFixture) call(arguments string) string {
	f.t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_1", "name": "code_context", "arguments": arguments})
	raw, err := f.catalog.ExecuteFunctionCall(context.Background(), call, f.execution)
	if err != nil {
		f.t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		f.t.Fatal(err)
	}
	return item.Output
}

// ccV2 is the v2 text of a code_context result: the head naming the task's generation, then the
// body.
func ccV2(generation int, body string) string {
	return "{\"gen\":" + strconv.Itoa(generation) + "}\n" + body
}

// ccBody is the text of a v2 result after its head line.
func ccBody(output string) string {
	_, body, _ := strings.Cut(output, "\n")
	return body
}

// ccCode is the error code of a v2 failure, or "" when the result is not a failure.
func ccCode(t *testing.T, output string) string {
	t.Helper()
	code, _ := v2Error(t, output)
	return code
}

// numbered is lines "<prefix>1" to "<prefix>n", each ending in a newline.
func numbered(prefix string, n int) string {
	var builder strings.Builder
	for line := 1; line <= n; line++ {
		builder.WriteString(prefix + strconv.Itoa(line) + "\n")
	}
	return builder.String()
}

func codeBlock(t *testing.T, output, path string) string {
	t.Helper()
	start := strings.Index(output, "=== "+path+" lines ")
	if start < 0 {
		t.Fatalf("no block for %s in:\n%s", path, output)
	}
	rest := output[start:]
	open := strings.Index(rest, "--- code ")
	if open < 0 {
		t.Fatalf("block for %s has no code:\n%s", path, output)
	}
	rest = rest[open:]
	rest = rest[strings.Index(rest, "\n")+1:]
	end := strings.Index(rest, "--- end code ")
	return rest[:end]
}

func TestCodeContextSaveListAndGetPrintExactCode(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("pkg/a.go", numbered("a", 10))
	added := f.call(`{"action":"read","task":"T-001","items":[{"path":"pkg/a.go","start":3,"end":5,"description":"  Builds the matcher.\nThe cap lives here.  ","priority":1}]}`)
	if added != ccV2(1, "saved: #1\n") {
		t.Fatalf("read with a description = %s", added)
	}
	// The same range again is not a second entry.
	again := f.call(`{"action":"read","task":"T-001","items":[{"path":"./pkg/a.go","start":3,"end":5}]}`)
	if !strings.HasPrefix(again, "{\"gen\":1}\nalready #1\n=== pkg/a.go lines 3-5 ===\n#1 p1 lines 3-5  Builds the matcher.\n  The cap lives here.\n") || codeBlock(t, again, "pkg/a.go") != "a3\na4\na5\n" {
		t.Fatalf("read of a saved range = %s", again)
	}
	if listed := f.call(`{"action":"list","task":"T-001"}`); listed != ccV2(1, "#1 p1 pkg/a.go:3-5  Builds the matcher.\n  The cap lives here.\n") {
		t.Fatalf("list = %s", listed)
	}
	got := f.call(`{"action":"get","task":"T-001"}`)
	if code := codeBlock(t, got, "pkg/a.go"); code != "a3\na4\na5\n" {
		t.Fatalf("code = %q, want lines 3-5 exactly; output:\n%s", code, got)
	}
	if !strings.HasPrefix(got, "{\"gen\":1}\n=== pkg/a.go lines 3-5 ===\n#1 p1 lines 3-5  Builds the matcher.\n  The cap lives here.\n--- code ") {
		t.Fatalf("get lacks the description:\n%s", got)
	}
	// What the model never needs is not printed.
	for _, output := range []string{added, got} {
		if strings.Contains(output, "sha256") || strings.Contains(output, "updated by") || strings.Contains(output, "updated_by") {
			t.Fatalf("output carries hashes or writers:\n%s", output)
		}
	}
}

func TestCodeContextEntryIsStaleOnlyWhenItsLinesChange(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	original := numbered("b", 10)
	f.write("b.go", original)
	f.call(`{"action":"read","task":"T-002","items":[{"path":"b.go","start":4,"end":6,"description":"the target","priority":1}]}`)

	// A change below the range leaves its lines as saved: still current.
	f.write("b.go", strings.Replace(original, "b9\n", "b9 changed\n", 1))
	if got := f.call(`{"action":"get","task":"T-002"}`); codeBlock(t, got, "b.go") != "b4\nb5\nb6\n" || strings.Contains(got, "stale") {
		t.Fatalf("an edit outside the range made it stale:\n%s", got)
	}

	// Lines inserted above move the code; its bytes occur once, so the entry follows them
	// and the move is saved.
	moved := "new1\nnew2\n" + original
	f.write("b.go", moved)
	got := f.call(`{"action":"get","task":"T-002"}`)
	if codeBlock(t, got, "b.go") != "b4\nb5\nb6\n" || strings.Contains(got, "stale") || !strings.HasPrefix(got, "{\"gen\":2}\n=== b.go lines 6-8 ===\n#1 p1 lines 6-8 [moved from 4-6]  the target\n") {
		t.Fatalf("moved code was not relocated:\n%s", got)
	}
	if listed := f.call(`{"action":"list","task":"T-002"}`); listed != ccV2(2, "#1 p1 b.go:6-8  the target\n") {
		t.Fatalf("the relocation was not saved:\n%s", listed)
	}

	// The code itself changes: stale, its code not printed.
	f.write("b.go", strings.Replace(moved, "b5\n", "b5 changed\n", 1))
	got = f.call(`{"action":"get","task":"T-002"}`)
	if strings.Contains(got, "--- code ") || staleIDs(got) != "#1" ||
		!strings.Contains(got, "#1 p1 b.go:6-8 [stale: the file changed and these lines differ from what was saved]  the target\n") {
		t.Fatalf("a changed range was not reported stale, or its code was printed:\n%s", got)
	}
	if listed := f.call(`{"action":"list","task":"T-002"}`); !strings.HasPrefix(listed, "{\"gen\":2}\n#1 p1 b.go:6-8 [stale: ") {
		t.Fatalf("list of a stale entry = %s", listed)
	}

	// The caller re-reads and updates the range; the id is kept.
	updated := f.call(`{"action":"update","task":"T-002","items":[{"id":1,"start":6,"end":8}]}`)
	if updated != ccV2(3, "saved: #1\n") {
		t.Fatalf("update = %s", updated)
	}
	if got := f.call(`{"action":"get","task":"T-002"}`); codeBlock(t, got, "b.go") != "b4\nb5 changed\nb6\n" || strings.Contains(got, "stale") {
		t.Fatalf("updated entry:\n%s", got)
	}

	// The file is removed: stale, with the reason.
	if err := os.Remove(filepath.Join(f.root, "b.go")); err != nil {
		t.Fatal(err)
	}
	if got := f.call(`{"action":"get","task":"T-002"}`); !strings.Contains(got, "the file no longer exists") {
		t.Fatalf("missing file:\n%s", got)
	}
}

func TestCodeContextRevertedFileIsCurrentAgain(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	original := numbered("r", 5)
	f.write("r.go", original)
	f.call(`{"action":"read","task":"T-003","items":[{"path":"r.go","start":2,"end":3,"description":"d","priority":1}]}`)
	f.write("r.go", strings.Replace(original, "r2\n", "r2 edited\n", 1))
	if got := f.call(`{"action":"get","task":"T-003"}`); staleIDs(got) != "#1" {
		t.Fatalf("edited range not stale:\n%s", got)
	}
	f.write("r.go", original)
	if got := f.call(`{"action":"get","task":"T-003"}`); strings.Contains(got, "stale") || codeBlock(t, got, "r.go") != "r2\nr3\n" {
		t.Fatalf("reverted range not current:\n%s", got)
	}
}

func TestCodeContextGetMergesOverlappingRangesOfAFile(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("m.go", numbered("m", 20))
	f.call(`{"action":"read","task":"T-004","items":[{"path":"m.go","start":2,"end":6,"description":"first","priority":3}]}`)
	f.call(`{"action":"read","task":"T-004","items":[{"path":"m.go","start":5,"end":9,"description":"second","priority":1}]}`)
	f.call(`{"action":"read","task":"T-004","items":[{"path":"m.go","start":10,"end":11,"description":"touching","priority":2}]}`)
	f.call(`{"action":"read","task":"T-004","items":[{"path":"m.go","start":15,"end":16,"description":"apart","priority":4}]}`)
	got := f.call(`{"action":"get","task":"T-004"}`)
	if !strings.Contains(got, "=== m.go lines 2-11 ===") || !strings.Contains(got, "=== m.go lines 15-16 ===") || strings.Count(got, "--- code ") != 2 {
		t.Fatalf("blocks:\n%s", got)
	}
	if code := codeBlock(t, got, "m.go"); code != "m2\nm3\nm4\nm5\nm6\nm7\nm8\nm9\nm10\nm11\n" {
		t.Fatalf("merged code = %q", code)
	}
	for _, want := range []string{"#1 p3 lines 2-6  first\n", "#2 p1 lines 5-9  second\n", "#3 p2 lines 10-11  touching\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("merged block lacks %q:\n%s", want, got)
		}
	}
	// The merged block (best priority 1) comes before the priority 4 block.
	if strings.Index(got, "lines 2-11") > strings.Index(got, "lines 15-16") {
		t.Fatalf("blocks not ordered by priority:\n%s", got)
	}
	// A subset by id prints only those.
	if subset := f.call(`{"action":"get","task":"T-004","ids":[4,9]}`); !strings.Contains(subset, "=== m.go lines 15-16 ===") || strings.Contains(subset, "lines 2-") || !strings.Contains(subset, "no entry 9") {
		t.Fatalf("get by ids:\n%s", subset)
	}
}

func TestCodeContextGetLeavesOutTheHighestPriorityNumbersFirst(t *testing.T) {
	f := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) { settings.MaxOutputBytes = 400 })
	f.write("target.go", numbered("t", 5))
	f.write("big_test.go", numbered("long test line ", 60))
	f.write("helper.go", numbered("h", 3))
	f.call(`{"action":"read","task":"T-005","items":[{"path":"big_test.go","start":1,"end":60,"description":"tests","priority":5}]}`)
	f.call(`{"action":"read","task":"T-005","items":[{"path":"target.go","start":1,"end":5,"description":"target","priority":1}]}`)
	f.call(`{"action":"read","task":"T-005","items":[{"path":"helper.go","start":1,"end":3,"description":"helper","priority":6}]}`)
	got := f.call(`{"action":"get","task":"T-005"}`)
	if !strings.Contains(got, "=== target.go lines 1-5 ===") || strings.Contains(got, "=== big_test.go") {
		t.Fatalf("budget did not keep priority 1 and leave out priority 5:\n%s", got)
	}
	// helper.go would fit, but it ranks below a block already left out.
	if strings.Contains(got, "=== helper.go") || !strings.HasSuffix(got, "\n=== left out (max_output_bytes) ===\n#1 p5 big_test.go:1-60\n#3 p6 helper.go:1-3\n") {
		t.Fatalf("left-out list:\n%s", got)
	}
}

func TestCodeContextDropClearAndRefusals(t *testing.T) {
	f := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) {
		settings.MaxEntries = 2
		settings.MaxRangeLines = 5
	})
	f.write("d.go", numbered("d", 10))
	f.write("bin.dat", "a\x00b\n")
	for arguments, want := range map[string]string{
		`{"action":"read","task":"../x","items":[{"path":"d.go","start":1,"end":2,"description":"d","priority":1}]}`:     "validation_failed",
		`{"action":"read","task":"T-6","items":[{"path":"d.go","start":1,"end":2,"description":"d","priority":1001}]}`:   "invalid_priority",
		`{"action":"read","task":"T-6","items":[{"path":"d.go","start":9,"end":11,"description":"d","priority":1}]}`:     "range_outside_file",
		`{"action":"read","task":"T-6","items":[{"path":"d.go","start":5,"end":4,"description":"d","priority":1}]}`:      "invalid_range",
		`{"action":"read","task":"T-6","items":[{"path":"d.go","start":1,"end":6,"description":"d","priority":1}]}`:      "range_too_long",
		`{"action":"read","task":"T-6","items":[{"path":"d.go","start":1,"end":2,"description":"   ","priority":1}]}`:    "invalid_description",
		`{"action":"read","task":"T-6","items":[{"path":"none.go","start":1,"end":2,"description":"d","priority":1}]}`:   "not_found",
		`{"action":"read","task":"T-6","items":[{"path":"../out.go","start":1,"end":2,"description":"d","priority":1}]}`: "path_outside_workspace",
		`{"action":"read","task":"T-6","items":[{"path":"bin.dat","start":1,"end":1,"description":"d","priority":1}]}`:   "not_text",
		`{"action":"drop","task":"T-6"}`:                                     "missing_fields",
		`{"action":"read","task":"T-6","items":[{"path":"d.go","start":1}]}`: "missing_fields",
		`{"action":"update","task":"T-6","items":[{"description":"d"}]}`:     "missing_fields",
		`{"action":"list","task":"T-6","task_description":"x"}`:              "invalid_field",
		`{"action":"clear"}`:                                  "validation_failed",
		`{"action":"update","task":"T-6","id":3}`:             "missing_fields",
		`{"action":"update","task":"T-6","items":[{"id":3}]}`: "entry_not_found",
	} {
		if got := f.call(arguments); ccCode(t, got) != want {
			t.Errorf("%s = %s, want %s", arguments, got, want)
		}
	}
	f.call(`{"action":"read","task":"T-6","items":[{"path":"d.go","start":1,"end":2,"description":"one","priority":1}]}`)
	f.call(`{"action":"read","task":"T-6","items":[{"path":"d.go","start":4,"end":5,"description":"two","priority":1}]}`)
	if got := f.call(`{"action":"read","task":"T-6","items":[{"path":"d.go","start":7,"end":8,"description":"three","priority":1}]}`); ccCode(t, got) != "too_many_entries" {
		t.Fatalf("max_entries not enforced: %s", got)
	}
	if got := f.call(`{"action":"update","task":"T-6","items":[{"id":2,"start":1,"end":2}]}`); ccCode(t, got) != "duplicate_entry" {
		t.Fatalf("update onto another entry's range: %s", got)
	}
	if got := f.call(`{"action":"drop","task":"T-6","ids":[1,5]}`); got != ccV2(3, "no entry 5\n") {
		t.Fatalf("drop = %q", got)
	}
	// Ids are never reused.
	if got := f.call(`{"action":"read","task":"T-6","items":[{"path":"d.go","start":7,"end":8,"description":"three","priority":1}]}`); got != ccV2(4, "saved: #3\n") {
		t.Fatalf("id after a drop: %s", got)
	}
	if got := f.call(`{"action":"list","task":"T-6"}`); !strings.Contains(got, "#3 p1 d.go:7-8") {
		t.Fatalf("the saved entry did not get the next id:\n%s", got)
	}
	if got := f.call(`{"action":"clear","task":"T-6"}`); got != "{}\n" {
		t.Fatalf("clear = %q", got)
	}
	if got := f.call(`{"action":"get","task":"T-6"}`); got != "{}\n" {
		t.Fatalf("get after clear = %s", got)
	}
	if got := f.call(`{}`); got != "{}\n" {
		t.Fatalf("the cleared task is still listed: %s", got)
	}
	if got := f.call(`{"action":"clear","task":"T-6"}`); got != "{\"empty\":true}\n" {
		t.Fatalf("second clear = %q", got)
	}
}

func TestCodeContextHonorsItsPathRules(t *testing.T) {
	var secret string
	f := newCodeContextFixture(t, nil)
	secret = filepath.Join(f.root, "secret")
	settings := codeContextTestSettings(filepath.Join(t.TempDir(), "ctx"))
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: secret}}}
	tool, err := NewCodeContextTool(settings)
	if err != nil {
		t.Fatal(err)
	}
	f.write("secret/key.go", "k\n")
	res, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "read", "task": "T-7", "items": []any{map[string]any{"path": "secret/key.go", "start": json.Number("1"), "end": json.Number("1"), "priority": json.Number("1"), "description": "d"}}}, f.execution)
	if err != nil {
		t.Fatal(err)
	}
	output, err := tools.Render(res)
	if err != nil || ccCode(t, output) != "path_denied" {
		t.Fatalf("denied path = %s, %v", output, err)
	}
}

func TestCodeContextProfilesSharingADirectorySeeEachOthersEntries(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.WriteFile(filepath.Join(root, "s.go"), []byte(numbered("s", 4)), 0o644); err != nil {
		t.Fatal(err)
	}
	executor, _ := NewCodeContextTool(codeContextTestSettings(shared))
	reviewer, _ := NewCodeContextTool(codeContextTestSettings(shared))
	add := map[string]any{"action": "read", "task": "T-8", "items": []any{map[string]any{"path": "s.go", "start": json.Number("1"), "end": json.Number("2"), "priority": json.Number("1"), "description": "d"}}}
	if _, err := executor.ExecuteResult(context.Background(), add, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00jad/reviewer"}); err != nil {
		t.Fatal(err)
	}
	gotRes, _ := reviewer.ExecuteResult(context.Background(), map[string]any{"action": "get", "task": "T-8"}, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00jad/reviewer0", AgentName: "checker"})
	got, _ := tools.Render(gotRes)
	if !strings.Contains(got, "s1\ns2\n") {
		t.Fatalf("shared get = %s", got)
	}
	listedRes, _ := reviewer.ExecuteResult(context.Background(), map[string]any{}, tools.ExecutionContext{WorkspaceRoot: root, AgentName: "checker"})
	listed, _ := tools.Render(listedRes)
	if !strings.Contains(listed, "T-8: 1 entries, generation 1, by jad/reviewer, ") {
		t.Fatalf("the task list does not name the profile that wrote it = %s", listed)
	}
	updatedRes, _ := reviewer.ExecuteResult(context.Background(), map[string]any{"action": "update", "task": "T-8", "items": []any{map[string]any{"id": json.Number("1")}}}, tools.ExecutionContext{WorkspaceRoot: root, AgentName: "checker"})
	updated, _ := tools.Render(updatedRes)
	listedRes, _ = reviewer.ExecuteResult(context.Background(), map[string]any{}, tools.ExecutionContext{WorkspaceRoot: root, AgentName: "checker"})
	listed, _ = tools.Render(listedRes)
	if !strings.Contains(updated, "saved") || !strings.Contains(listed, "T-8: 1 entries, generation 2, by checker, ") {
		t.Fatalf("update by a sub-agent = %s\n%s", updated, listed)
	}
}

func TestCodeContextLines(t *testing.T) {
	for _, tc := range []struct {
		data       string
		start, end int64
		want       string
		lines      int64
		ok         bool
	}{
		{"a\nb\nc\n", 1, 1, "a\n", 3, true},
		{"a\nb\nc\n", 2, 3, "b\nc\n", 3, true},
		{"a\nb\nc", 3, 3, "c", 3, true},
		{"a\nb\nc", 1, 3, "a\nb\nc", 3, true},
		{"a\nb\nc\n", 3, 4, "", 3, false},
		{"a\r\nb\r\n", 2, 2, "b\r\n", 2, true},
		{"\n\n", 2, 2, "\n", 2, true},
		{"", 1, 1, "", 0, false},
	} {
		got, lines, ok := codeContextLines([]byte(tc.data), tc.start, tc.end)
		if string(got) != tc.want || lines != tc.lines || ok != tc.ok {
			t.Errorf("codeContextLines(%q, %d, %d) = %q, %d, %v; want %q, %d, %v", tc.data, tc.start, tc.end, got, lines, ok, tc.want, tc.lines, tc.ok)
		}
	}
}

func TestCodeContextSampleDefinitionMatchesTheGoSchema(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "code_context.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Tools []tools.Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
		t.Fatalf("code_context.json: %v", err)
	}
	tool, err := NewCodeContextTool(codeContextTestSettings(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	sample := document.Tools[0]
	if same, err := sameJSON(sample.InputSchema, tool.Definition.InputSchema); err != nil || !same {
		t.Fatalf("sample schema differs from the Go schema (%v)", err)
	}
	if sample.ID != tool.Definition.ID || sample.Name != tool.Definition.Name || sample.Description != tool.Definition.Description {
		t.Fatalf("sample definition %+v, want %+v", sample, tool.Definition)
	}
}

func TestCodeContextListByteBudgetExactFitAndStickyOverflow(t *testing.T) {
	setup := func(maxListBytes int64) *codeContextFixture {
		f := newCodeContextFixture(t, func(settings *sessionfs.NativeCodeContextSettings) {
			settings.MaxListBytes = maxListBytes
		})
		f.write("a.go", numbered("a", 5))
		f.write("b.go", numbered("b", 5))
		f.write("c.go", numbered("c", 5))
		f.write("d.go", numbered("d", 5))
		f.call(`{"action":"read","task":"T-LIST","items":[{"path":"a.go","start":1,"end":2,"description":"αβγ line1\nline2","priority":1}]}`)
		f.call(`{"action":"read","task":"T-LIST","items":[{"path":"b.go","start":1,"end":2,"description":"second","priority":2}]}`)
		longDesc := strings.Repeat("w", 150)
		f.call(`{"action":"read","task":"T-LIST","items":[{"path":"c.go","start":1,"end":2,"description":"` + longDesc + `","priority":3}]}`)
		f.call(`{"action":"read","task":"T-LIST","items":[{"path":"d.go","start":1,"end":2,"description":"x","priority":4}]}`)
		// Make #3 moved and #4 stale.
		f.write("c.go", "\n\n"+numbered("c", 5))
		f.write("d.go", "changed\n"+numbered("d", 5)[2:])
		return f
	}

	// v2 measures max_list_bytes over the body, after the head line.
	full := ccBody(setup(16_384).call(`{"action":"list","task":"T-LIST"}`))
	marker3 := "\n#3 p3 c.go:3-4 [moved from 1-2]  "
	idx3 := strings.Index(full, marker3)
	if idx3 < 0 {
		t.Fatalf("missing #3 in full list:\n%s", full)
	}
	marker4 := "\n#4 p4 d.go:1-2 [stale: "
	idx4 := strings.Index(full, marker4)
	if idx4 < 0 {
		t.Fatalf("missing #4 in full list:\n%s", full)
	}
	baseLen := int64(idx3 + 1) // #1 (UTF-8 multiline) + #2
	full3Len := int64(idx4 - idx3)
	hdr3Len := int64(len("#3 p3 c.go:3-4 [moved from 1-2]\n"))
	full4Len := int64(len(full) - (idx4 + 1))

	t.Run("exact fit at equality", func(t *testing.T) {
		got := setup(baseLen).call(`{"action":"list","task":"T-LIST"}`)
		wantNote := "(2 descriptions omitted; max_list_bytes=" + strconv.FormatInt(baseLen, 10) + ")\n"
		if !strings.Contains(got, "#1 p1 a.go:1-2  αβγ line1\n  line2\n") {
			t.Fatalf("entry #1 description should fit:\n%s", got)
		}
		if !strings.Contains(got, "#2 p2 b.go:1-2  second\n") {
			t.Fatalf("entry #2 description should fit at equality:\n%s", got)
		}
		if strings.Contains(got, strings.Repeat("w", 150)) || strings.Contains(got, "  x\n") {
			t.Fatalf("overflowed #3 and #4 should omit descriptions:\n%s", got)
		}
		if !strings.HasSuffix(got, wantNote) {
			t.Fatalf("missing or wrong omission footer:\n%s", got)
		}

		// One byte below baseLen must overflow #2 as well.
		gotLess := setup(baseLen - 1).call(`{"action":"list","task":"T-LIST"}`)
		if strings.Contains(gotLess, "  second\n") {
			t.Fatalf("entry #2 should overflow at baseLen-1:\n%s", gotLess)
		}
		if !strings.Contains(gotLess, "#2 p2 b.go:1-2\n") {
			t.Fatalf("entry #2 header should remain at baseLen-1:\n%s", gotLess)
		}
		wantLessNote := "(3 descriptions omitted; max_list_bytes=" + strconv.FormatInt(baseLen-1, 10) + ")\n"
		if !strings.HasSuffix(gotLess, wantLessNote) {
			t.Fatalf("missing or wrong omission footer at baseLen-1:\n%s", gotLess)
		}
	})

	t.Run("sticky overflow even when later entry would fit remaining budget", func(t *testing.T) {
		stickyBudget := baseLen + hdr3Len + full4Len
		if baseLen+full3Len <= stickyBudget {
			t.Fatalf("invalid test budget: baseLen(%d)+full3Len(%d) <= stickyBudget(%d)", baseLen, full3Len, stickyBudget)
		}
		if baseLen+hdr3Len+full4Len > stickyBudget {
			t.Fatalf("invalid test budget: baseLen(%d)+hdr3Len(%d)+full4Len(%d) > stickyBudget(%d)", baseLen, hdr3Len, full4Len, stickyBudget)
		}
		got := setup(stickyBudget).call(`{"action":"list","task":"T-LIST"}`)
		wantNote := "(2 descriptions omitted; max_list_bytes=" + strconv.FormatInt(stickyBudget, 10) + ")\n"
		if !strings.Contains(got, "#1 p1 a.go:1-2  αβγ line1\n  line2\n") {
			t.Fatalf("entry #1 description should fit:\n%s", got)
		}
		if !strings.Contains(got, "#2 p2 b.go:1-2  second\n") {
			t.Fatalf("entry #2 description should fit:\n%s", got)
		}
		if strings.Contains(got, strings.Repeat("w", 150)) {
			t.Fatalf("overflowed #3 should omit description:\n%s", got)
		}
		if strings.Contains(got, "  x\n") {
			t.Fatalf("sticky overflow must omit #4 description even though %d+%d+%d <= %d:\n%s", baseLen, hdr3Len, full4Len, stickyBudget, got)
		}
		if !strings.Contains(got, "#3 p3 c.go:3-4 [moved from 1-2]\n") {
			t.Fatalf("entry #3 should retain moved note in header-only form:\n%s", got)
		}
		if !strings.Contains(got, "#4 p4 d.go:1-2 [stale: ") {
			t.Fatalf("entry #4 should retain stale note in header-only form:\n%s", got)
		}
		if !strings.HasSuffix(got, wantNote) {
			t.Fatalf("missing or wrong omission footer:\n%s", got)
		}
	})
}

func TestCodeContextListByteBudgetUnconditionalHeaderAndNoEmptyWithheldNote(t *testing.T) {
	// Seed a task with a normal storage cap, trigger a relocation, then list the same
	// task with MaxListBytes=10 and a MaxStorageBytes too small to save the relocation.
	// Task description, the actual relocation-save check note, and header-only entries
	// all survive without a withheld-descriptions footer.
	root := t.TempDir()
	storage := filepath.Join(t.TempDir(), "ctx")
	fSeed := newCodeContextFixtureAt(t, root, storage, nil)
	fSeed.write("a.go", numbered("a", 5))
	fSeed.write("b.go", numbered("b", 5))
	fSeed.call(`{"action":"read","task":"T-HDR","task_description":"long task description exceeding ten bytes","items":[{"path":"a.go","start":1,"end":2,"priority":1}]}`)
	fSeed.call(`{"action":"read","task":"T-HDR","items":[{"path":"b.go","start":1,"end":2,"priority":2}]}`)
	fSeed.write("a.go", "\n"+numbered("a", 5))

	fList := newCodeContextFixtureAt(t, root, storage, func(settings *sessionfs.NativeCodeContextSettings) {
		settings.MaxListBytes = 10
		settings.MaxStorageBytes = 100
	})
	got := fList.call(`{"action":"list","task":"T-HDR"}`)
	if !strings.HasPrefix(got, "{\"gen\":2}\ntask description: long task description exceeding ten bytes\n") {
		t.Fatalf("task description must be unconditional:\n%s", got)
	}
	if !strings.Contains(got, "\nthe relocated ranges could not be saved (code_context storage of task T-HDR would be ") ||
		!strings.Contains(got, "; max_storage_bytes is 100); they are shown where the code is now\n") {
		t.Fatalf("relocation-save check note missing:\n%s", got)
	}
	if !strings.Contains(got, "#1 p1 a.go:2-3 [moved from 1-2]\n") || !strings.Contains(got, "#2 p2 b.go:1-2\n") {
		t.Fatalf("all entry headers and notes must be retained:\n%s", got)
	}
	if strings.Contains(got, "(no description)") {
		t.Fatalf("header-only entries must not print (no description):\n%s", got)
	}
	if strings.Contains(got, "omitted") {
		t.Fatalf("no omission footer when no nonempty description was withheld:\n%s", got)
	}
}

func TestCodeContextCatalogReportsUnionPatternAndNormalizedOrder(t *testing.T) {
	f := newCodeContextFixture(t, nil)

	// Union issue on ids[]
	unionOut := f.call(`{"action":"get","task":"T-1","ids":[true]}`)
	if code, msg := v2Error(t, unionOut); code != "validation_failed" || msg != `ids[0]: got true; want integer >= 1, or a string matching ^[1-9][0-9]*(-[1-9][0-9]*)?$` {
		t.Fatalf("union output:\n%s", unionOut)
	}

	// Pattern issue on task
	patternOut := f.call(`{"action":"list","task":"../x"}`)
	if code, msg := v2Error(t, patternOut); code != "validation_failed" || msg != `task: got "../x"; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023; required; no parameters lists tasks.` {
		t.Fatalf("pattern output:\n%s", patternOut)
	}

	// Nested + document order preserved even after NormalizeArguments lowercases action and copies the map.
	// The schema validating a call does not look into the items, so an item of the wrong type is
	// not an issue of the call: only the task is.
	nestedOut := f.call(`{"action":" UPDATE ","items":[{"end":"x","start":0,"id":"bad"}],"task":"../x"}`)
	if code, msg := v2Error(t, nestedOut); code != "validation_failed" || strings.Contains(nestedOut, "ajv_errors") ||
		msg != `task: got "../x"; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023; required; no parameters lists tasks.` {
		t.Fatalf("nested output:\n%s", nestedOut)
	}
}

func TestCodeContextSchemaRequiresTaskForNonListActions(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	const wantIssue = "task: missing; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ (Task key, e.g. T-023; required; no parameters lists tasks)"

	for _, arguments := range []string{
		`{"action":"get"}`,
		`{"action":" GET "}`,
		`{"action":"read"}`,
		`{"action":"update"}`,
		`{"action":"drop"}`,
		`{"action":"clear"}`,
		`{"action":"list"}`,
		`{"action":" LIST "}`,
		`{"action":"list","filters":["glob"]}`,
		`{"action":"list","ids":[1],"filters":["fix"]}`,
	} {
		got := f.call(arguments)
		if code, msg := v2Error(t, got); code != "validation_failed" || msg != wantIssue {
			t.Errorf("%s answered %s, want validation_failed with %q", arguments, got, wantIssue)
		}
		for _, forbid := range []string{"invalid_task", "ajv_errors", "issue_2:"} {
			if strings.Contains(got, forbid) {
				t.Errorf("%s unexpectedly contained %q in:\n%s", arguments, forbid, got)
			}
		}
	}

	// Present but malformed task reports pattern mismatch, not missing.
	for _, tc := range []struct {
		arguments string
		wantGot   string
	}{
		{`{"action":"get","task":"../x"}`, `task: got "../x"; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023; required; no parameters lists tasks.`},
		{`{"action":"get","task":""}`, `task: got ""; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023; required; no parameters lists tasks.`},
	} {
		got := f.call(tc.arguments)
		if code, msg := v2Error(t, got); code != "validation_failed" || msg != tc.wantGot {
			t.Errorf("%s = %s, want %q", tc.arguments, got, tc.wantGot)
		}
		if strings.Contains(got, "task: missing") || strings.Contains(got, "invalid_task") {
			t.Errorf("%s unexpectedly reported missing/invalid_task:\n%s", tc.arguments, got)
		}
	}

	// A call without action and task lists tasks; list with a task lists its entries.
	for _, arguments := range []string{`{}`, `{"action":""}`, `{"action":"list","task":"T-999"}`} {
		if got := f.call(arguments); got != "{}\n" {
			t.Errorf("%s = %q", arguments, got)
		}
	}
	if got := f.call(`{"action":"get","task":"T-999"}`); got != "{}\n" {
		t.Errorf("valid get without entries = %q", got)
	}

	// Native guard remains a defensive backstop if Execute is called directly without schema validation.
	tool, err := NewCodeContextTool(codeContextTestSettings(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	directRes, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "get"}, f.execution)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := tools.Render(directRes)
	if err != nil || ccCode(t, direct) != "invalid_task" {
		t.Fatalf("direct Execute backstop = %q, %v; want invalid_task", direct, err)
	}
	directRes, err = tool.ExecuteResult(context.Background(), map[string]any{"action": "list"}, f.execution)
	if err != nil {
		t.Fatal(err)
	}
	if direct, err = tools.Render(directRes); err != nil || ccCode(t, direct) != "invalid_task" {
		t.Fatalf("direct list without task = %q, %v; want invalid_task", direct, err)
	}
	directRes, err = tool.ExecuteResult(context.Background(), map[string]any{}, f.execution)
	if err != nil {
		t.Fatal(err)
	}
	if direct, err = tools.Render(directRes); err != nil || direct != "{}\n" {
		t.Fatalf("direct task list = %q, %v; want {}", direct, err)
	}
	directRes, err = tool.ExecuteResult(context.Background(), map[string]any{"task": "T-1"}, f.execution)
	if err != nil {
		t.Fatal(err)
	}
	if direct, err = tools.Render(directRes); err != nil || ccCode(t, direct) != "invalid_action" {
		t.Fatalf("direct task without action = %q, %v; want invalid_action", direct, err)
	}
}

// ccStorageFiles is every file under dir with its content, to prove a refused call wrote nothing.
func ccStorageFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, readErr := os.ReadFile(path)
		files[path] = string(data)
		return readErr
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return files
}

// update needs items; ids alone, with or without a task description, is refused before any file
// is read or the task is written.
func TestCodeContextUpdateWithoutItemsIsRefusedBeforeAnyWrite(t *testing.T) {
	storage := filepath.Join(t.TempDir(), "ctx")
	f := newCodeContextFixtureAt(t, t.TempDir(), storage, nil)
	f.write("n.go", numbered("n", 6))
	f.call(`{"action":"read","task":"T-107","items":[{"path":"n.go","start":1,"end":2,"description":"one","priority":1}]}`)
	before := ccStorageFiles(t, storage)
	if len(before) == 0 {
		t.Fatal("the fixture task was not stored")
	}
	// items omitted: the action's own error, naming update and items.
	for _, arguments := range []string{
		`{"action":"update","ids":[1],"task":"T-107"}`,
		`{"action":"update","id":1,"task":"T-107"}`,
		`{"action":"update","ids":[1],"task":"T-107","task_description":"must not be applied"}`,
		`{"action":"update","ids":[1],"task":"T-107","unknown_key":true}`,
	} {
		got := f.call(arguments)
		if code, msg := v2Error(t, got); code != "missing_fields" || !strings.Contains(msg, "update needs items") {
			t.Errorf("%s answered code %q, msg %q, want missing_fields and \"update needs items\":\n%s", arguments, code, msg, got)
		}
		if !reflect.DeepEqual(ccStorageFiles(t, storage), before) {
			t.Errorf("%s changed the stored task", arguments)
		}
	}
	// items given empty: refused too (the code is not pinned here), and nothing is written.
	for _, arguments := range []string{
		`{"action":"update","ids":[1],"task":"T-107","items":[]}`,
		`{"action":"update","task":"T-107","task_description":"must not be applied","items":[]}`,
	} {
		got := f.call(arguments)
		if ccCode(t, got) == "" {
			t.Errorf("%s was accepted:\n%s", arguments, got)
		}
		if !reflect.DeepEqual(ccStorageFiles(t, storage), before) {
			t.Errorf("%s changed the stored task", arguments)
		}
	}
	// Still valid: a task description alone, and an explicit item for the entry.
	if got := f.call(`{"action":"update","task":"T-107","task_description":"kept"}`); ccCode(t, got) != "" {
		t.Errorf("task_description-only update refused:\n%s", got)
	}
	if got := f.call(`{"action":"update","task":"T-107","ids":[1],"items":[{}]}`); ccCode(t, got) != "" || !strings.Contains(got, "saved: #1") {
		t.Errorf("update with an empty item for the entry answered:\n%s", got)
	}
}
