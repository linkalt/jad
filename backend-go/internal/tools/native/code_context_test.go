package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
		MaxFindResults:      20,
		MaxScanTasks:        200,
		MaxBatchItems:       50,
	}
}

// codeContextFixture is a workspace with the tool loaded from the sample definition, so
// the sample file, the catalog wiring and the schema are exercised with every call.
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
		SettingPath:         filepath.Join(root, "setting.json"),
		ToolDefinitionPaths: []string{filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "code_context.json")},
		NativeCodeContext:   &settings,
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
	added := f.call(`{"action":"read","task":"T-001","path":"pkg/a.go","start":3,"end":5,"priority":1,"description":"  Builds the matcher.\nThe cap lives here.  "}`)
	if added != "code_context task T-001, generation 1: #1 saved\n#1 p1 pkg/a.go:3-5\n" {
		t.Fatalf("read with a description = %s", added)
	}
	// The same range again is not a second entry.
	again := f.call(`{"action":"read","task":"T-001","path":"./pkg/a.go","start":3,"end":5}`)
	if !strings.HasPrefix(again, "code_context task T-001, generation 1: already saved as #1; get it with ids next time\n=== pkg/a.go lines 3-5 ===\n#1 p1 lines 3-5  Builds the matcher.\n  The cap lives here.\n") || codeBlock(t, again, "pkg/a.go") != "a3\na4\na5\n" {
		t.Fatalf("read of a saved range = %s", again)
	}
	if listed := f.call(`{"action":"list","task":"T-001"}`); listed != "code_context task T-001, generation 1: 1 entries\n#1 p1 pkg/a.go:3-5  Builds the matcher.\n  The cap lives here.\n" {
		t.Fatalf("list = %s", listed)
	}
	got := f.call(`{"action":"get","task":"T-001"}`)
	if code := codeBlock(t, got, "pkg/a.go"); code != "a3\na4\na5\n" {
		t.Fatalf("code = %q, want lines 3-5 exactly; output:\n%s", code, got)
	}
	if !strings.HasPrefix(got, "code_context task T-001, generation 1: 1 entries shown\n\n=== pkg/a.go lines 3-5 ===\n#1 p1 lines 3-5  Builds the matcher.\n  The cap lives here.\n--- code ") {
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
	f.call(`{"action":"read","task":"T-002","path":"b.go","start":4,"end":6,"priority":1,"description":"the target"}`)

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
	if codeBlock(t, got, "b.go") != "b4\nb5\nb6\n" || strings.Contains(got, "stale") || !strings.Contains(got, "1 relocated") ||
		!strings.Contains(got, "#1 p1 lines 6-8 [moved from 4-6]  the target\n") {
		t.Fatalf("moved code was not relocated:\n%s", got)
	}
	if listed := f.call(`{"action":"list","task":"T-002"}`); listed != "code_context task T-002, generation 2: 1 entries\n#1 p1 b.go:6-8  the target\n" {
		t.Fatalf("the relocation was not saved:\n%s", listed)
	}

	// The code itself changes: stale, its code not printed.
	f.write("b.go", strings.Replace(moved, "b5\n", "b5 changed\n", 1))
	got = f.call(`{"action":"get","task":"T-002"}`)
	if strings.Contains(got, "--- code ") || !strings.Contains(got, "1 stale entries") ||
		!strings.Contains(got, "#1 p1 b.go:6-8 [stale: the file changed and these lines differ from what was saved]  the target\n") {
		t.Fatalf("a changed range was not reported stale, or its code was printed:\n%s", got)
	}
	if listed := f.call(`{"action":"list","task":"T-002"}`); !strings.Contains(listed, "1 entries, 1 stale (#1)\n#1 p1 b.go:6-8 [stale: ") {
		t.Fatalf("list of a stale entry = %s", listed)
	}

	// The caller re-reads and updates the range; the id is kept.
	updated := f.call(`{"action":"update","task":"T-002","id":1,"start":6,"end":8}`)
	if updated != "code_context task T-002, generation 3: #1 updated\n#1 p1 b.go:6-8  the target\n" {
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
	f.call(`{"action":"read","task":"T-003","path":"r.go","start":2,"end":3,"priority":1,"description":"d"}`)
	f.write("r.go", strings.Replace(original, "r2\n", "r2 edited\n", 1))
	if got := f.call(`{"action":"get","task":"T-003"}`); !strings.Contains(got, "1 stale") {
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
	f.call(`{"action":"read","task":"T-004","path":"m.go","start":2,"end":6,"priority":3,"description":"first"}`)
	f.call(`{"action":"read","task":"T-004","path":"m.go","start":5,"end":9,"priority":1,"description":"second"}`)
	f.call(`{"action":"read","task":"T-004","path":"m.go","start":10,"end":11,"priority":2,"description":"touching"}`)
	f.call(`{"action":"read","task":"T-004","path":"m.go","start":15,"end":16,"priority":4,"description":"apart"}`)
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
	f.call(`{"action":"read","task":"T-005","path":"big_test.go","start":1,"end":60,"priority":5,"description":"tests"}`)
	f.call(`{"action":"read","task":"T-005","path":"target.go","start":1,"end":5,"priority":1,"description":"target"}`)
	f.call(`{"action":"read","task":"T-005","path":"helper.go","start":1,"end":3,"priority":6,"description":"helper"}`)
	got := f.call(`{"action":"get","task":"T-005"}`)
	if !strings.Contains(got, "=== target.go lines 1-5 ===") || strings.Contains(got, "=== big_test.go") {
		t.Fatalf("budget did not keep priority 1 and leave out priority 5:\n%s", got)
	}
	// helper.go would fit, but it ranks below a block already left out.
	if strings.Contains(got, "=== helper.go") || !strings.Contains(got, "2 left out by max_output_bytes") ||
		!strings.Contains(got, "\n#1 p5 big_test.go:1-60\n#3 p6 helper.go:1-3\n") {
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
		`{"action":"read","task":"../x","path":"d.go","start":1,"end":2,"priority":1,"description":"d"}`:     `"status":"invalid_input"`,
		`{"action":"read","task":"T-6","path":"d.go","start":1,"end":2,"priority":7,"description":"d"}`:      `"status":"invalid_input"`,
		`{"action":"read","task":"T-6","path":"d.go","start":9,"end":11,"priority":1,"description":"d"}`:     "error_code: range_outside_file",
		`{"action":"read","task":"T-6","path":"d.go","start":5,"end":4,"priority":1,"description":"d"}`:      "error_code: invalid_range",
		`{"action":"read","task":"T-6","path":"d.go","start":1,"end":6,"priority":1,"description":"d"}`:      "error_code: range_too_long",
		`{"action":"read","task":"T-6","path":"d.go","start":1,"end":2,"priority":1,"description":"   "}`:    "error_code: invalid_description",
		`{"action":"read","task":"T-6","path":"none.go","start":1,"end":2,"priority":1,"description":"d"}`:   "error_code: not_found",
		`{"action":"read","task":"T-6","path":"../out.go","start":1,"end":2,"priority":1,"description":"d"}`: "error_code: path_outside_workspace",
		`{"action":"read","task":"T-6","path":"bin.dat","start":1,"end":1,"priority":1,"description":"d"}`:   "error_code: not_text",
		`{"action":"drop","task":"T-6"}`:                         "error_code: missing_fields",
		`{"action":"find","task":"T-6"}`:                         "error_code: missing_fields",
		`{"action":"read","task":"T-6","path":"d.go","start":1}`: "error_code: missing_fields",
		`{"action":"update","task":"T-6","description":"d"}`:     "error_code: missing_fields",
		`{"action":"list","task":"T-6","task_description":"x"}`:  "error_code: invalid_field",
		`{"action":"clear"}`:                                     "error_code: validation_failed",
		`{"action":"update","task":"T-6","id":3}`:                "error_code: entry_not_found",
	} {
		if got := f.call(arguments); !strings.Contains(got, want) {
			t.Errorf("%s = %s, want %s", arguments, got, want)
		}
	}
	f.call(`{"action":"read","task":"T-6","path":"d.go","start":1,"end":2,"priority":1,"description":"one"}`)
	f.call(`{"action":"read","task":"T-6","path":"d.go","start":4,"end":5,"priority":1,"description":"two"}`)
	if got := f.call(`{"action":"read","task":"T-6","path":"d.go","start":7,"end":8,"priority":1,"description":"three"}`); !strings.Contains(got, "error_code: too_many_entries") {
		t.Fatalf("max_entries not enforced: %s", got)
	}
	if got := f.call(`{"action":"update","task":"T-6","id":2,"start":1,"end":2}`); !strings.Contains(got, "error_code: duplicate_entry") {
		t.Fatalf("update onto another entry's range: %s", got)
	}
	if got := f.call(`{"action":"drop","task":"T-6","ids":[1,5]}`); got != "code_context task T-6 generation 3: dropped 1; no entry 5\n" {
		t.Fatalf("drop = %q", got)
	}
	// Ids are never reused.
	if got := f.call(`{"action":"read","task":"T-6","path":"d.go","start":7,"end":8,"priority":1,"description":"three"}`); !strings.Contains(got, ": #3 saved\n") {
		t.Fatalf("id after a drop: %s", got)
	}
	if got := f.call(`{"action":"clear","task":"T-6"}`); got != "code_context task T-6 cleared\n" {
		t.Fatalf("clear = %q", got)
	}
	if got := f.call(`{"action":"get","task":"T-6"}`); !strings.Contains(got, "the task has no entries") {
		t.Fatalf("get after clear = %s", got)
	}
	if got := f.call(`{"action":"clear","task":"T-6"}`); !strings.Contains(got, "nothing to clear") {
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
	res, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "read", "task": "T-7", "path": "secret/key.go", "start": json.Number("1"), "end": json.Number("1"), "priority": json.Number("1"), "description": "d"}, f.execution)
	if err != nil {
		t.Fatal(err)
	}
	output, err := tools.Render(tools.ResultFormatV1, f.execution.CallID, res)
	if err != nil || !strings.Contains(output, "error_code: path_denied") {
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
	add := map[string]any{"action": "read", "task": "T-8", "path": "s.go", "start": json.Number("1"), "end": json.Number("2"), "priority": json.Number("1"), "description": "d"}
	if _, err := executor.ExecuteResult(context.Background(), add, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00jad/reviewer"}); err != nil {
		t.Fatal(err)
	}
	gotRes, _ := reviewer.ExecuteResult(context.Background(), map[string]any{"action": "get", "task": "T-8"}, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00jad/reviewer0", AgentName: "checker"})
	got, _ := tools.Render(tools.ResultFormatV1, "", gotRes)
	if !strings.Contains(got, "s1\ns2\n") {
		t.Fatalf("shared get = %s", got)
	}
	listedRes, _ := reviewer.ExecuteResult(context.Background(), map[string]any{"action": "list"}, tools.ExecutionContext{WorkspaceRoot: root, AgentName: "checker"})
	listed, _ := tools.Render(tools.ResultFormatV1, "", listedRes)
	if !strings.Contains(listed, "T-8: 1 entries, generation 1, by jad/reviewer, ") {
		t.Fatalf("the task list does not name the profile that wrote it = %s", listed)
	}
	updatedRes, _ := reviewer.ExecuteResult(context.Background(), map[string]any{"action": "update", "task": "T-8", "id": json.Number("1")}, tools.ExecutionContext{WorkspaceRoot: root, AgentName: "checker"})
	updated, _ := tools.Render(tools.ResultFormatV1, "", updatedRes)
	listedRes, _ = reviewer.ExecuteResult(context.Background(), map[string]any{"action": "list"}, tools.ExecutionContext{WorkspaceRoot: root, AgentName: "checker"})
	listed, _ = tools.Render(tools.ResultFormatV1, "", listedRes)
	if !strings.Contains(updated, "#1 updated") || !strings.Contains(listed, "T-8: 1 entries, generation 2, by checker, ") {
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
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "code_context.json"))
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
		f.call(`{"action":"read","task":"T-LIST","path":"a.go","start":1,"end":2,"priority":1,"description":"αβγ line1\nline2"}`)
		f.call(`{"action":"read","task":"T-LIST","path":"b.go","start":1,"end":2,"priority":2,"description":"second"}`)
		longDesc := strings.Repeat("w", 150)
		f.call(`{"action":"read","task":"T-LIST","path":"c.go","start":1,"end":2,"priority":3,"description":"` + longDesc + `"}`)
		f.call(`{"action":"read","task":"T-LIST","path":"d.go","start":1,"end":2,"priority":4,"description":"x"}`)
		// Make #3 moved and #4 stale.
		f.write("c.go", "\n\n"+numbered("c", 5))
		f.write("d.go", "changed\n"+numbered("d", 5)[2:])
		return f
	}

	full := setup(16_384).call(`{"action":"list","task":"T-LIST"}`)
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
	baseLen := int64(idx3 + 1) // summary + #1 (UTF-8 multiline) + #2
	full3Len := int64(idx4 - idx3)
	hdr3Len := int64(len("#3 p3 c.go:3-4 [moved from 1-2]\n"))
	full4Len := int64(len(full) - (idx4 + 1))

	t.Run("exact fit at equality", func(t *testing.T) {
		got := setup(baseLen).call(`{"action":"list","task":"T-LIST"}`)
		wantNote := "(descriptions of 2 entries left out: max_list_bytes is " + strconv.FormatInt(baseLen, 10) + "; find searches them, get with ids prints them)\n"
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
		wantLessNote := "(descriptions of 3 entries left out: max_list_bytes is " + strconv.FormatInt(baseLen-1, 10) + "; find searches them, get with ids prints them)\n"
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
		wantNote := "(descriptions of 2 entries left out: max_list_bytes is " + strconv.FormatInt(stickyBudget, 10) + "; find searches them, get with ids prints them)\n"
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
	fSeed.call(`{"action":"read","task":"T-HDR","task_description":"long task description exceeding ten bytes","path":"a.go","start":1,"end":2,"priority":1}`)
	fSeed.call(`{"action":"read","task":"T-HDR","path":"b.go","start":1,"end":2,"priority":2}`)
	fSeed.write("a.go", "\n"+numbered("a", 5))

	fList := newCodeContextFixtureAt(t, root, storage, func(settings *sessionfs.NativeCodeContextSettings) {
		settings.MaxListBytes = 10
		settings.MaxStorageBytes = 100
	})
	got := fList.call(`{"action":"list","task":"T-HDR"}`)
	if !strings.Contains(got, "1 relocated") {
		t.Fatalf("summary count missing relocated:\n%s", got)
	}
	if !strings.Contains(got, "\ntask description: long task description exceeding ten bytes\n") {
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
	if strings.Contains(got, "left out:") {
		t.Fatalf("no omission footer when no nonempty description was withheld:\n%s", got)
	}
}

func TestCodeContextCatalogReportsUnionPatternAndNormalizedOrder(t *testing.T) {
	f := newCodeContextFixture(t, nil)

	// Union issue on ids[]
	unionOut := f.call(`{"action":"get","task":"T-1","ids":[true]}`)
	if !strings.Contains(unionOut, `"summary":"Invalid arguments for code_context: 1 issue"`) ||
		!strings.Contains(unionOut, `issue_1: ids[0]: got true; want integer >= 1, or a string matching ^[1-9][0-9]*(-[1-9][0-9]*)?$`) ||
		strings.Contains(unionOut, "ajv_errors") {
		t.Fatalf("union output:\n%s", unionOut)
	}

	// Pattern issue on task
	patternOut := f.call(`{"action":"list","task":"../x"}`)
	if !strings.Contains(patternOut, `"summary":"Invalid arguments for code_context: 1 issue"`) ||
		!strings.Contains(patternOut, `issue_1: task: got "../x"; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023; required except when listing tasks.`) ||
		strings.Contains(patternOut, "ajv_errors") {
		t.Fatalf("pattern output:\n%s", patternOut)
	}

	// Nested + document order preserved even after NormalizeArguments lowercases action and copies the map.
	nestedOut := f.call(`{"action":" UPDATE ","items":[{"end":"x","start":0,"id":"bad"}],"task":"../x"}`)
	if !strings.Contains(nestedOut, `"summary":"Invalid arguments for code_context: 4 issues"`) ||
		strings.Contains(nestedOut, "ajv_errors") {
		t.Fatalf("nested summary:\n%s", nestedOut)
	}
	wantOrder := []string{
		`issue_1: items[0].end: got "x"; want integer`,
		`issue_2: items[0].start: got 0; want >= 1`,
		`issue_3: items[0].id: got "bad"; want integer`,
		`issue_4: task: got "../x"; want a string matching`,
	}
	prevIdx := -1
	for _, want := range wantOrder {
		idx := strings.Index(nestedOut, want)
		if idx < 0 || idx <= prevIdx {
			t.Fatalf("missing or out-of-order %q in:\n%s", want, nestedOut)
		}
		prevIdx = idx
	}
	if strings.Index(nestedOut, "issue_4:") > strings.Index(nestedOut, "example_operation:") {
		t.Fatalf("example_operation must appear after issues:\n%s", nestedOut)
	}
}

func TestCodeContextSchemaRequiresTaskForNonListActions(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	const wantIssue = "issue_1: task: missing; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ (Task key, e.g. T-023; required except when listing tasks)"

	for _, arguments := range []string{
		`{"action":"get"}`,
		`{"action":" GET "}`,
		`{"action":"read"}`,
		`{"action":"update"}`,
		`{"action":"drop"}`,
		`{"action":"find"}`,
		`{"action":"clear"}`,
	} {
		got := f.call(arguments)
		for _, want := range []string{
			`"status":"invalid_input"`,
			`"summary":"Invalid arguments for code_context: 1 issue"`,
			"error_type: schema",
			"error_code: validation_failed",
			wantIssue,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s missing %q in:\n%s", arguments, want, got)
			}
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
		{`{"action":"get","task":"../x"}`, `issue_1: task: got "../x"; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023; required except when listing tasks.`},
		{`{"action":"get","task":""}`, `issue_1: task: got ""; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023; required except when listing tasks.`},
	} {
		got := f.call(tc.arguments)
		if !strings.Contains(got, "error_code: validation_failed") || !strings.Contains(got, tc.wantGot) {
			t.Errorf("%s = %s, want %q", tc.arguments, got, tc.wantGot)
		}
		if strings.Contains(got, "task: missing") || strings.Contains(got, "invalid_task") {
			t.Errorf("%s unexpectedly reported missing/invalid_task:\n%s", tc.arguments, got)
		}
	}

	// Omitted/default/explicit list still succeed without task, and valid get still runs.
	for _, arguments := range []string{`{}`, `{"action":"list"}`, `{"action":" LIST "}`} {
		if got := f.call(arguments); got != "code_context: no tasks yet; read a range with a task to start one\n" {
			t.Errorf("%s = %q", arguments, got)
		}
	}
	if got := f.call(`{"action":"get","task":"T-999"}`); !strings.Contains(got, "the task has no entries") {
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
	direct, err := tools.Render(tools.ResultFormatV1, f.execution.CallID, directRes)
	if err != nil || !strings.Contains(direct, "error_code: invalid_task") {
		t.Fatalf("direct Execute backstop = %q, %v; want error_code: invalid_task", direct, err)
	}
}
