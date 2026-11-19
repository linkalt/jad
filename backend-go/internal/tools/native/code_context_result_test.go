package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callCodeContextCatalog(t *testing.T, tool tools.Tool, format tools.ResultFormat, workspace string, args map[string]any) (string, *tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(format)
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	call, err := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "call_cc",
		"name":      "code_context",
		"arguments": string(rawArgs),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, tools.ExecutionContext{
		CallID:        "call_cc",
		WorkspaceRoot: workspace,
		SessionKey:    "demo\x00executor",
	})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output, meta
}

func parseCodeContextV2Output(t *testing.T, out string) (map[string]any, string) {
	t.Helper()
	headLine, body, _ := strings.Cut(out, "\n")
	var head map[string]any
	if err := json.Unmarshal([]byte(headLine), &head); err != nil {
		t.Fatalf("unmarshal v2 head %q: %v", headLine, err)
	}
	return head, body
}

func newCodeContextResultTestEnv(t *testing.T, mutate func(*sessionfs.NativeCodeContextSettings)) (string, tools.Tool, sessionfs.NativeCodeContextSettings) {
	t.Helper()
	root := t.TempDir()
	settings := codeContextTestSettings(filepath.Join(t.TempDir(), "ctx"))
	if mutate != nil {
		mutate(&settings)
	}
	tool, err := NewCodeContextTool(settings)
	if err != nil {
		t.Fatal(err)
	}
	return root, tool, settings
}

func writeTestWorkspaceFile(t *testing.T, root, rel, data string) {
	t.Helper()
	target := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCodeContextResultReadUpdateDropClear(t *testing.T) {
	root, tool, _ := newCodeContextResultTestEnv(t, nil)
	if tool.Execute != nil || tool.ExecuteResult == nil {
		t.Fatalf("NewCodeContextTool must use ExecuteResult only: Execute=%v ExecuteResult=%v", tool.Execute != nil, tool.ExecuteResult != nil)
	}
	writeTestWorkspaceFile(t, root, "a.go", numbered("a", 6))

	t.Run("v1", func(t *testing.T) {
		outRead, meta := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{
			"action": "read", "task": "T-1", "path": "a.go", "start": 1, "end": 2,
		})
		if meta == nil || !meta.OK || meta.Status != tools.StatusOK || meta.V != 1 {
			t.Fatalf("v1 read meta = %+v", meta)
		}
		if !strings.HasPrefix(outRead, "code_context task T-1, generation 1: #1 saved, no description yet\n") {
			t.Fatalf("v1 read unexpected:\n%s", outRead)
		}
		if !strings.Contains(outRead, "a1\na2\n") {
			t.Fatalf("v1 read missing code:\n%s", outRead)
		}

		outDesc, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{
			"action": "update", "task": "T-1", "task_description": "Map handlers",
		})
		if outDesc != "code_context task T-1, generation 2: task description set\n" {
			t.Fatalf("v1 task_description update = %q", outDesc)
		}

		outDrop, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{
			"action": "drop", "task": "T-1", "ids": []any{1, 99},
		})
		if outDrop != "code_context task T-1 generation 3: dropped 1; no entry 99\n" {
			t.Fatalf("v1 drop = %q", outDrop)
		}

		outClear, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{
			"action": "clear", "task": "T-1",
		})
		if outClear != "code_context task T-1 cleared\n" {
			t.Fatalf("v1 clear = %q", outClear)
		}

		outClearEmpty, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{
			"action": "clear", "task": "T-1",
		})
		if outClearEmpty != "code_context task T-1 has no entries; nothing to clear\n" {
			t.Fatalf("v1 empty clear = %q", outClearEmpty)
		}
	})

	t.Run("v2", func(t *testing.T) {
		rootV2, toolV2, _ := newCodeContextResultTestEnv(t, nil)
		writeTestWorkspaceFile(t, rootV2, "a.go", numbered("a", 8))

		// read without description prints code
		outRead, metaRead := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "read", "task": "T-2", "path": "a.go", "start": 1, "end": 2,
		})
		if metaRead == nil || !metaRead.OK || metaRead.Status != tools.StatusOK || metaRead.V != 1 {
			t.Fatalf("v2 read meta = %+v", metaRead)
		}
		headRead, bodyRead := parseCodeContextV2Output(t, outRead)
		if headRead["gen"] != float64(1) || len(headRead) != 1 {
			t.Fatalf("v2 read head = %#v", headRead)
		}
		if strings.Contains(bodyRead, "code_context task") {
			t.Fatalf("v2 read leaked legacy header:\n%s", bodyRead)
		}
		if !strings.HasPrefix(bodyRead, "saved #1 (no description)\n=== a.go lines 1-2 ===\n") || !strings.Contains(bodyRead, "a1\na2\n") {
			t.Fatalf("v2 read body unexpected:\n%s", bodyRead)
		}

		// read with description saves without printing
		outSave, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "read", "task": "T-2", "path": "a.go", "start": 4, "end": 5, "description": "helper lines", "priority": 2,
		})
		headSave, bodySave := parseCodeContextV2Output(t, outSave)
		if headSave["gen"] != float64(2) {
			t.Fatalf("v2 save head = %#v", headSave)
		}
		if !strings.HasPrefix(bodySave, "saved #2\n#2 p2 a.go:4-5\n") || strings.Contains(bodySave, "--- code ") {
			t.Fatalf("v2 save body unexpected:\n%s", bodySave)
		}

		// Mutate lines 1-2 to make #1 stale, then read lines 7-8 of the same file
		writeTestWorkspaceFile(t, rootV2, "a.go", "changed1\nchanged2\n"+strings.Join(strings.Split(numbered("a", 8), "\n")[2:], "\n"))
		outStale, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "read", "task": "T-2", "path": "a.go", "start": 7, "end": 8, "description": "tail",
		})
		_, bodyStale := parseCodeContextV2Output(t, outStale)
		if !strings.HasPrefix(bodyStale, "saved #3; stale #1\n") {
			t.Fatalf("v2 stale notice body unexpected:\n%s", bodyStale)
		}

		// Refresh stale #1
		outRefresh, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "read", "task": "T-2", "path": "a.go", "start": 1, "end": 2,
		})
		_, bodyRefresh := parseCodeContextV2Output(t, outRefresh)
		if !strings.HasPrefix(bodyRefresh, "updated #1 (code changed; check description)\n") {
			t.Fatalf("v2 refresh stale body unexpected:\n%s", bodyRefresh)
		}

		// update entry
		outUpd, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "update", "task": "T-2", "id": 1, "description": "updated desc",
		})
		_, bodyUpd := parseCodeContextV2Output(t, outUpd)
		if !strings.HasPrefix(bodyUpd, "updated #1\n#1 p6 a.go:1-2\n") {
			t.Fatalf("v2 update body unexpected:\n%s", bodyUpd)
		}

		// task_description-only update emits empty body
		outTaskDesc, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "update", "task": "T-2", "task_description": "v2 task",
		})
		headTD, bodyTD := parseCodeContextV2Output(t, outTaskDesc)
		if headTD["gen"] != float64(6) || bodyTD != "" {
			t.Fatalf("v2 task_description head=%#v body=%q", headTD, bodyTD)
		}

		// drop with unmatched ID
		outDropMiss, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "drop", "task": "T-2", "ids": []any{99},
		})
		headDM, bodyDM := parseCodeContextV2Output(t, outDropMiss)
		if len(headDM) != 0 || bodyDM != "no entry 99\n" {
			t.Fatalf("v2 unmatched drop head=%#v body=%q", headDM, bodyDM)
		}

		// drop matching IDs only -> empty body
		outDropOK, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "drop", "task": "T-2", "ids": []any{1, 2, 3},
		})
		headDOK, bodyDOK := parseCodeContextV2Output(t, outDropOK)
		if headDOK["gen"] != float64(7) || bodyDOK != "" {
			t.Fatalf("v2 drop head=%#v body=%q", headDOK, bodyDOK)
		}

		// clear populated -> {}, empty body; clear empty -> {"empty":true}, empty body
		outClear, metaClear := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "clear", "task": "T-2",
		})
		if metaClear == nil || !metaClear.OK {
			t.Fatalf("v2 clear meta = %+v", metaClear)
		}
		headClear, bodyClear := parseCodeContextV2Output(t, outClear)
		if len(headClear) != 0 || bodyClear != "" {
			t.Fatalf("v2 clear head=%#v body=%q", headClear, bodyClear)
		}

		outClearEmpty, _ := callCodeContextCatalog(t, toolV2, tools.ResultFormatV2, rootV2, map[string]any{
			"action": "clear", "task": "T-2",
		})
		headCE, bodyCE := parseCodeContextV2Output(t, outClearEmpty)
		if headCE["empty"] != true || len(headCE) != 1 || bodyCE != "" {
			t.Fatalf("v2 empty clear head=%#v body=%q", headCE, bodyCE)
		}
	})
}

func TestCodeContextResultListAndD7Budget(t *testing.T) {
	t.Run("list_tasks_and_empty_task", func(t *testing.T) {
		root, tool, _ := newCodeContextResultTestEnv(t, func(s *sessionfs.NativeCodeContextSettings) {
			s.MaxScanTasks = 2
		})
		// Empty list without task
		outEmptyV2, meta := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{"action": "list"})
		if meta == nil || !meta.OK {
			t.Fatalf("meta = %+v", meta)
		}
		headEmpty, bodyEmpty := parseCodeContextV2Output(t, outEmptyV2)
		if len(headEmpty) != 0 || bodyEmpty != "" {
			t.Fatalf("v2 empty tasks head=%#v body=%q", headEmpty, bodyEmpty)
		}

		// Empty list with task
		outTaskEmptyV2, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{"action": "list", "task": "T-0"})
		headTE, bodyTE := parseCodeContextV2Output(t, outTaskEmptyV2)
		if len(headTE) != 0 || bodyTE != "" {
			t.Fatalf("v2 empty task list head=%#v body=%q", headTE, bodyTE)
		}

		// Create 3 tasks to trigger max_scan_tasks truncation
		writeTestWorkspaceFile(t, root, "a.go", numbered("a", 5))
		for _, taskName := range []string{"T-1", "T-2", "T-3"} {
			callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
				"action": "read", "task": taskName, "path": "a.go", "start": 1, "end": 1, "description": "d",
			})
		}
		outTasksV2, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{"action": "list"})
		headTasks, bodyTasks := parseCodeContextV2Output(t, outTasksV2)
		if len(headTasks) != 0 {
			t.Fatalf("v2 tasks head = %#v, want {}", headTasks)
		}
		if strings.Contains(bodyTasks, "code_context:") || !strings.HasPrefix(bodyTasks, "(2 of 3 tasks shown)\n") {
			t.Fatalf("v2 tasks body unexpected:\n%s", bodyTasks)
		}
	})

	t.Run("d7_max_list_bytes_degradation", func(t *testing.T) {
		root, tool, _ := newCodeContextResultTestEnv(t, func(s *sessionfs.NativeCodeContextSettings) {
			s.MaxListBytes = 90
		})
		writeTestWorkspaceFile(t, root, "a.go", numbered("a", 10))
		callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "read", "task": "T-BUD",
			"items": []any{
				map[string]any{"path": "a.go", "start": 1, "end": 2, "priority": 1, "description": "first entry description fits"},
				map[string]any{"path": "a.go", "start": 3, "end": 4, "priority": 2, "description": "second entry description gets omitted by max_list_bytes"},
			},
		})

		// v1 keeps legacy prose
		outV1, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{"action": "list", "task": "T-BUD"})
		if !strings.Contains(outV1, "find searches them, get with ids prints them") {
			t.Fatalf("v1 list missing legacy truncation prose:\n%s", outV1)
		}

		// v2 has NO next key, degrades second entry to header-only, and omits H6 prose
		outV2, metaV2 := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{"action": "list", "task": "T-BUD"})
		if metaV2 == nil || !metaV2.OK {
			t.Fatalf("v2 list meta = %+v", metaV2)
		}
		headV2, bodyV2 := parseCodeContextV2Output(t, outV2)
		if headV2["gen"] != float64(1) {
			t.Fatalf("v2 list head = %#v", headV2)
		}
		if _, hasNext := headV2["next"]; hasNext {
			t.Fatalf("D7 violation: v2 code_context list must not emit next: %#v", headV2)
		}
		for _, forbidden := range []string{"code_context task", "find searches them", "second entry description"} {
			if strings.Contains(bodyV2, forbidden) {
				t.Fatalf("v2 list leaked %q:\n%s", forbidden, bodyV2)
			}
		}
		if !strings.Contains(bodyV2, "#1 p1 a.go:1-2  first entry description fits\n") {
			t.Fatalf("v2 list missing full first entry:\n%s", bodyV2)
		}
		if !strings.Contains(bodyV2, "#2 p2 a.go:3-4\n(1 descriptions omitted; max_list_bytes=90)\n") {
			t.Fatalf("v2 list missing degraded second entry + omission line:\n%s", bodyV2)
		}
	})
}

func TestCodeContextResultGetAndFind(t *testing.T) {
	t.Run("get_current_stale_leftout_and_missing", func(t *testing.T) {
		root, tool, _ := newCodeContextResultTestEnv(t, func(s *sessionfs.NativeCodeContextSettings) {
			s.MaxOutputBytes = 120
		})
		// Empty task get in v2: {} + empty body
		outEmpty, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{"action": "get", "task": "T-EMPTY"})
		headEmpty, bodyEmpty := parseCodeContextV2Output(t, outEmpty)
		if len(headEmpty) != 0 || bodyEmpty != "" {
			t.Fatalf("v2 empty get head=%#v body=%q", headEmpty, bodyEmpty)
		}

		writeTestWorkspaceFile(t, root, "a.go", numbered("line_", 20))
		callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "read", "task": "T-GET",
			"items": []any{
				map[string]any{"path": "a.go", "start": 1, "end": 2, "priority": 1, "description": "first"},
				map[string]any{"path": "a.go", "start": 10, "end": 18, "priority": 5, "description": "too big for budget"},
				map[string]any{"path": "a.go", "start": 19, "end": 20, "priority": 3, "description": "becomes stale"},
			},
		})
		// Mutate lines 19-20 so #3 becomes stale
		lines := strings.Split(strings.TrimSuffix(numbered("line_", 20), "\n"), "\n")
		lines[18] = "changed_19"
		writeTestWorkspaceFile(t, root, "a.go", strings.Join(lines, "\n")+"\n")

		// v1 retains legacy header and prose
		outV1, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{
			"action": "get", "task": "T-GET", "ids": []any{1, 2, 3, 99},
		})
		if !strings.Contains(outV1, "Re-read each range") || !strings.Contains(outV1, "left out by max_output_bytes: get them with ids") {
			t.Fatalf("v1 get missing legacy headers:\n%s", outV1)
		}

		// v2 drops prose headers, omits leading blank line before code when no prefix, and includes clean stale/left-out sections
		outV2, metaV2 := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "get", "task": "T-GET", "ids": []any{1, 2, 3, 99},
		})
		if metaV2 == nil || !metaV2.OK {
			t.Fatalf("v2 get meta = %+v", metaV2)
		}
		headV2, bodyV2 := parseCodeContextV2Output(t, outV2)
		if headV2["gen"] != float64(1) {
			t.Fatalf("v2 get head = %#v", headV2)
		}
		for _, forbidden := range []string{"code_context task", "Re-read each range", "get them with ids"} {
			if strings.Contains(bodyV2, forbidden) {
				t.Fatalf("v2 get leaked %q:\n%s", forbidden, bodyV2)
			}
		}
		if !strings.HasPrefix(bodyV2, "no entry 99\n\n=== a.go lines 1-2 ===\n") {
			t.Fatalf("v2 get prefix/code ordering unexpected:\n%s", bodyV2)
		}
		if !strings.Contains(bodyV2, "\n=== stale (code not shown) ===\n#3 p3 a.go:19-20 [stale:") {
			t.Fatalf("v2 get missing stale section:\n%s", bodyV2)
		}
		if !strings.Contains(bodyV2, "\n=== left out (max_output_bytes) ===\n#2 p5 a.go:10-18\n") {
			t.Fatalf("v2 get missing left-out section:\n%s", bodyV2)
		}

		// get with only a current entry has no leading blank line in body
		outSingleV2, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "get", "task": "T-GET", "ids": []any{1},
		})
		_, bodySingle := parseCodeContextV2Output(t, outSingleV2)
		if !strings.HasPrefix(bodySingle, "=== a.go lines 1-2 ===\n") {
			t.Fatalf("v2 single get should start directly with block header:\n%s", bodySingle)
		}
	})

	t.Run("find_exact_partial_zero_and_limit", func(t *testing.T) {
		root, tool, _ := newCodeContextResultTestEnv(t, func(s *sessionfs.NativeCodeContextSettings) {
			s.MaxFindResults = 1
		})
		writeTestWorkspaceFile(t, root, "auth.go", numbered("auth", 6))
		callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "read", "task": "T-FIND",
			"items": []any{
				map[string]any{"path": "auth.go", "start": 1, "end": 2, "description": "alpha token validator"},
				map[string]any{"path": "auth.go", "start": 3, "end": 4, "description": "alpha session store"},
			},
		})

		// Zero match -> {"gen":1} + empty body
		outZero, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "find", "task": "T-FIND", "query": "nonexistent",
		})
		headZero, bodyZero := parseCodeContextV2Output(t, outZero)
		if headZero["gen"] != float64(1) || bodyZero != "" {
			t.Fatalf("v2 find zero head=%#v body=%q", headZero, bodyZero)
		}

		// Exact match with max_find_results=1 truncation
		outExact, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "find", "task": "T-FIND", "query": "alpha",
		})
		headExact, bodyExact := parseCodeContextV2Output(t, outExact)
		if headExact["gen"] != float64(1) {
			t.Fatalf("v2 find exact head = %#v", headExact)
		}
		if strings.Contains(bodyExact, "code_context find") || !strings.HasPrefix(bodyExact, "(1 more omitted; max_find_results=1)\n#1 p6 auth.go:1-2  alpha token validator\n") {
			t.Fatalf("v2 find exact body unexpected:\n%s", bodyExact)
		}

		// Partial match
		outPartial, _ := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
			"action": "find", "task": "T-FIND", "query": "validator missingword",
		})
		_, bodyPartial := parseCodeContextV2Output(t, outPartial)
		if !strings.HasPrefix(bodyPartial, "partial match\n#1 p6 auth.go:1-2  alpha token validator\n") {
			t.Fatalf("v2 find partial body unexpected:\n%s", bodyPartial)
		}
	})
}

func TestCodeContextResultBatchAndTypedFailures(t *testing.T) {
	root, tool, _ := newCodeContextResultTestEnv(t, nil)
	writeTestWorkspaceFile(t, root, "a.go", numbered("a", 5))

	// Partial batch failure
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		taskName := "T-PART-" + string(format)
		out, meta := callCodeContextCatalog(t, tool, format, root, map[string]any{
			"action": "read", "task": taskName,
			"items": []any{
				map[string]any{"path": "a.go", "start": 1, "end": 2, "description": "ok"},
				map[string]any{"path": "missing.go", "start": 1, "end": 2, "description": "bad"},
			},
		})
		if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
			t.Fatalf("%s partial batch meta = %+v", format, meta)
		}
		if format == tools.ResultFormatV1 {
			if !strings.Contains(out, "1 of 2 items done") || !strings.Contains(out, "item 2 failed (not_found):") {
				t.Fatalf("v1 partial batch unexpected:\n%s", out)
			}
			continue
		}
		head, body := parseCodeContextV2Output(t, out)
		if head["gen"] != float64(1) {
			t.Fatalf("v2 partial batch head = %#v", head)
		}
		if !strings.Contains(body, "item 1: saved #1\n") || !strings.Contains(body, "item 2 failed (not_found):") {
			t.Fatalf("v2 partial batch body unexpected:\n%s", body)
		}
	}

	// Batch all_items_failed: v1 legacy item_1/item_2 vs v2 body lines + Status from item 1
	argsAllFail := map[string]any{
		"action": "read", "task": "T-FAIL",
		"items": []any{
			map[string]any{"path": "missing.go", "start": 1, "end": 2, "description": "bad1"},
			map[string]any{"path": "a.go", "start": 9, "end": 2, "description": "bad2"},
		},
	}
	outFailV1, metaFailV1 := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, argsAllFail)
	if metaFailV1 == nil || metaFailV1.OK || metaFailV1.Code != "all_items_failed" || metaFailV1.Status != tools.StatusNotFound {
		t.Fatalf("v1 all_items_failed meta = %+v", metaFailV1)
	}
	if !strings.Contains(outFailV1, "error_code: all_items_failed") || !strings.Contains(outFailV1, "item_1: not_found:") || !strings.Contains(outFailV1, "item_2: invalid_range:") {
		t.Fatalf("v1 all_items_failed unexpected:\n%s", outFailV1)
	}

	outFailV2, metaFailV2 := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, argsAllFail)
	if metaFailV2 == nil || metaFailV2.OK || metaFailV2.Code != "all_items_failed" || metaFailV2.Status != tools.StatusNotFound {
		t.Fatalf("v2 all_items_failed meta = %+v", metaFailV2)
	}
	headFail, bodyFail := parseCodeContextV2Output(t, outFailV2)
	if headFail["error"] != "all_items_failed" || len(headFail) != 1 {
		t.Fatalf("v2 all_items_failed head = %#v", headFail)
	}
	if !strings.Contains(bodyFail, "item 1 (not_found):") || !strings.Contains(bodyFail, "item 2 (invalid_range):") {
		t.Fatalf("v2 all_items_failed body = %q", bodyFail)
	}
}

func TestCodeContextResultErrorsH11AndHooks(t *testing.T) {
	root, tool, settings := newCodeContextResultTestEnv(t, nil)
	writeTestWorkspaceFile(t, root, "a.go", numbered("a", 5))

	// H11 path refusals: not_found & path_outside_workspace
	outOutsideV1, metaOutV1 := callCodeContextCatalog(t, tool, tools.ResultFormatV1, root, map[string]any{
		"action": "read", "task": "T-ERR", "path": "../out.go", "start": 1, "end": 1,
	})
	if metaOutV1 == nil || metaOutV1.OK || metaOutV1.Code != "path_outside_workspace" || metaOutV1.Status != tools.StatusForbidden {
		t.Fatalf("v1 outside meta = %+v", metaOutV1)
	}
	if !strings.Contains(outOutsideV1, "error_code: path_outside_workspace") || !strings.Contains(outOutsideV1, "path: ../out.go") {
		t.Fatalf("v1 outside unexpected:\n%s", outOutsideV1)
	}

	outOutsideV2, metaOutV2 := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
		"action": "read", "task": "T-ERR", "path": "../out.go", "start": 1, "end": 1,
	})
	if metaOutV2 == nil || metaOutV2.OK || metaOutV2.Code != "path_outside_workspace" || metaOutV2.Status != tools.StatusForbidden {
		t.Fatalf("v2 outside meta = %+v", metaOutV2)
	}
	headOutside, bodyOutside := parseCodeContextV2Output(t, outOutsideV2)
	if headOutside["error"] != "path_outside_workspace" || headOutside["path"] != "../out.go" || bodyOutside != "" {
		t.Fatalf("v2 outside head=%#v body=%q", headOutside, bodyOutside)
	}
	if _, hasMsg := headOutside["msg"]; hasMsg {
		t.Fatalf("v2 path refusal must omit msg: %#v", headOutside)
	}

	outNFV2, metaNFV2 := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
		"action": "read", "task": "T-ERR", "path": "sub/nope.go", "start": 1, "end": 1,
	})
	if metaNFV2 == nil || metaNFV2.OK || metaNFV2.Code != "not_found" || metaNFV2.Status != tools.StatusNotFound {
		t.Fatalf("v2 not_found meta = %+v", metaNFV2)
	}
	headNF, _ := parseCodeContextV2Output(t, outNFV2)
	if headNF["error"] != "not_found" || headNF["path"] != "sub/nope.go" {
		t.Fatalf("v2 not_found head = %#v", headNF)
	}
	if _, hasMsg := headNF["msg"]; hasMsg {
		t.Fatalf("v2 not_found must omit msg: %#v", headNF)
	}

	// Setup entries for duplicate_entry & entry_not_found
	callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
		"action": "read", "task": "T-ERR",
		"items": []any{
			map[string]any{"path": "a.go", "start": 1, "end": 2, "description": "e1"},
			map[string]any{"path": "a.go", "start": 3, "end": 4, "description": "e2"},
		},
	})

	for _, tc := range []struct {
		name     string
		args     map[string]any
		wantCode string
		wantStat tools.Status
	}{
		{
			name:     "invalid_query",
			args:     map[string]any{"action": "find", "task": "T-ERR", "query": "!!!"},
			wantCode: "invalid_query",
			wantStat: tools.StatusInvalidInput,
		},
		{
			name:     "range_outside_file",
			args:     map[string]any{"action": "read", "task": "T-ERR", "path": "a.go", "start": 1, "end": 99},
			wantCode: "range_outside_file",
			wantStat: tools.StatusInvalidInput,
		},
		{
			name:     "entry_not_found",
			args:     map[string]any{"action": "update", "task": "T-ERR", "id": 99, "description": "x"},
			wantCode: "entry_not_found",
			wantStat: tools.StatusNotFound,
		},
		{
			name:     "duplicate_entry",
			args:     map[string]any{"action": "update", "task": "T-ERR", "id": 2, "start": 1, "end": 2},
			wantCode: "duplicate_entry",
			wantStat: tools.StatusInvalidInput,
		},
	} {
		out, meta := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, tc.args)
		if meta == nil || meta.OK || meta.Code != tc.wantCode || meta.Status != tc.wantStat {
			t.Fatalf("%s meta = %+v", tc.name, meta)
		}
		head, _ := parseCodeContextV2Output(t, out)
		if head["error"] != tc.wantCode || head["msg"] == "" {
			t.Fatalf("%s head = %#v", tc.name, head)
		}
	}

	// Corrupt storage -> code_context_storage
	if err := os.MkdirAll(settings.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settings.StorageDir, "T-CORRUPT.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	outStor, metaStor := callCodeContextCatalog(t, tool, tools.ResultFormatV2, root, map[string]any{
		"action": "get", "task": "T-CORRUPT",
	})
	if metaStor == nil || metaStor.OK || metaStor.Code != "code_context_storage" || metaStor.Status != tools.StatusError {
		t.Fatalf("storage meta = %+v", metaStor)
	}
	headStor, _ := parseCodeContextV2Output(t, outStor)
	if headStor["error"] != "code_context_storage" || headStor["msg"] == "" {
		t.Fatalf("storage head = %#v", headStor)
	}

	// WithToolEventHooks composition under v1 and v2
	hookedDir := t.TempDir()
	hookScript := filepath.Join(hookedDir, "post.sh")
	hookLog := filepath.Join(hookedDir, "payload.json")
	scriptBody := "#!/bin/sh\ncat > " + hookLog + "\nprintf 'hook-note\\n'\n"
	if err := os.WriteFile(hookScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	hookSettings := sessionfs.HooksSettings{
		Enabled:        true,
		TimeoutMS:      5000,
		MaxOutputBytes: 4096,
		PostTool: []sessionfs.ToolEventHook{{
			Name:  "cc-post",
			Match: "code_context",
			Argv:  []string{hookScript},
		}},
	}
	wrapped := WithToolEventHooks(tool, hookSettings, root)
	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		out, meta := callCodeContextCatalog(t, wrapped, format, root, map[string]any{
			"action": "list", "task": "T-ERR",
		})
		if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
			t.Fatalf("%s hooked meta = %+v", format, meta)
		}
		if !strings.Contains(out, "hook-note") {
			t.Fatalf("%s hooked output missing note:\n%s", format, out)
		}
		rawPayload, err := os.ReadFile(hookLog)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(rawPayload, &payload); err != nil {
			t.Fatalf("%s hook payload json: %v", format, err)
		}
		rm, ok := payload["result_meta"].(map[string]any)
		if !ok || rm["ok"] != true || rm["status"] != "ok" {
			t.Fatalf("%s hook result_meta = %#v", format, payload["result_meta"])
		}
	}
}
