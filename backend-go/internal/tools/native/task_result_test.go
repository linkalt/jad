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

func callTaskCatalog(t *testing.T, tool tools.Tool, format tools.ResultFormat, args map[string]any) (string, *tools.ToolMeta) {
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
		"call_id":   "call_task",
		"name":      "task",
		"arguments": string(rawArgs),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, tools.ExecutionContext{
		CallID: "call_task",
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

func parseTaskV2Output(t *testing.T, out string) (map[string]any, string) {
	t.Helper()
	headLine, body, _ := strings.Cut(out, "\n")
	var head map[string]any
	if err := json.Unmarshal([]byte(headLine), &head); err != nil {
		t.Fatalf("unmarshal v2 head %q: %v", headLine, err)
	}
	return head, body
}

func newTaskResultTestTool(t *testing.T, maxListBytes int64) (tools.Tool, *TaskStore, sessionfs.NativeTaskSettings) {
	t.Helper()
	settings := taskTestSettings(filepath.Join(t.TempDir(), "tasks"))
	if maxListBytes > 0 {
		settings.MaxListBytes = maxListBytes
	}
	store := NewTaskStore(settings.StorageDir)
	tool, err := NewTaskTool(settings, store)
	if err != nil {
		t.Fatal(err)
	}
	return tool, store, settings
}

func TestTaskResultCRUD(t *testing.T) {
	tool, _, _ := newTaskResultTestTool(t, 0)
	if tool.Execute != nil || tool.ExecuteResult == nil {
		t.Fatalf("NewTaskTool must use ExecuteResult only: Execute=%v ExecuteResult=%v", tool.Execute != nil, tool.ExecuteResult != nil)
	}

	t.Run("v1", func(t *testing.T) {
		outAdd, metaAdd := callTaskCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"action":    "add",
			"title":     "Plan <A> & B",
			"priority":  "high",
			"tags":      []string{"backend", "go"},
			"documents": []string{"docs/plan.md"},
		})
		if metaAdd == nil || !metaAdd.OK || metaAdd.Status != tools.StatusOK || metaAdd.V != 1 {
			t.Fatalf("v1 add meta = %+v", metaAdd)
		}
		for _, want := range []string{`"summary":"Task added"`, "action: add", "task_id: T-001", "title: Plan <A> & B", "priority: high"} {
			if !strings.Contains(outAdd, want) {
				t.Fatalf("v1 add missing %q:\n%s", want, outAdd)
			}
		}

		outGet, metaGet := callTaskCatalog(t, tool, tools.ResultFormatV1, map[string]any{"action": "get", "id": "T-001"})
		if metaGet == nil || !metaGet.OK || metaGet.Status != tools.StatusOK {
			t.Fatalf("v1 get meta = %+v", metaGet)
		}
		if !strings.Contains(outGet, `"summary":"Task retrieved"`) || !strings.Contains(outGet, "task_id: T-001") {
			t.Fatalf("v1 get unexpected:\n%s", outGet)
		}

		outUpdate, _ := callTaskCatalog(t, tool, tools.ResultFormatV1, map[string]any{"action": "update", "id": "T-001", "status": "in-progress"})
		if !strings.Contains(outUpdate, `"summary":"Task updated"`) || !strings.Contains(outUpdate, "status: in-progress") {
			t.Fatalf("v1 update unexpected:\n%s", outUpdate)
		}

		outDone, _ := callTaskCatalog(t, tool, tools.ResultFormatV1, map[string]any{"action": "done", "id": "T-001"})
		if !strings.Contains(outDone, `"summary":"Task completed"`) || !strings.Contains(outDone, "status: done") {
			t.Fatalf("v1 done unexpected:\n%s", outDone)
		}

		outDel, _ := callTaskCatalog(t, tool, tools.ResultFormatV1, map[string]any{"action": "delete", "id": "T-001"})
		if !strings.Contains(outDel, `"summary":"Task deleted"`) || !strings.Contains(outDel, "action: delete") || !strings.Contains(outDel, "task_id: T-001") {
			t.Fatalf("v1 delete unexpected:\n%s", outDel)
		}
	})

	t.Run("v2", func(t *testing.T) {
		toolV2, _, _ := newTaskResultTestTool(t, 0)

		outAdd, metaAdd := callTaskCatalog(t, toolV2, tools.ResultFormatV2, map[string]any{
			"action":    "add",
			"title":     "Ship <v2> & verify",
			"priority":  "urgent",
			"tags":      []string{"v2", "task"},
			"documents": []string{"design.md"},
		})
		if metaAdd == nil || !metaAdd.OK || metaAdd.Status != tools.StatusOK || metaAdd.V != 1 {
			t.Fatalf("v2 add meta = %+v", metaAdd)
		}
		headAdd, bodyAdd := parseTaskV2Output(t, outAdd)
		if bodyAdd != "" {
			t.Fatalf("v2 add body = %q, want empty", bodyAdd)
		}
		if len(headAdd) != 1 || headAdd["id"] != "T-001" {
			t.Fatalf("v2 add head = %#v", headAdd)
		}
		for _, leak := range []string{"action", "title", "status", "priority", "tags", "documents", "Task added"} {
			if strings.Contains(outAdd, leak) {
				t.Fatalf("v2 add leaked %q in %q", leak, outAdd)
			}
		}

		outGet, metaGet := callTaskCatalog(t, toolV2, tools.ResultFormatV2, map[string]any{"action": "get", "id": "T-001"})
		if metaGet == nil || !metaGet.OK || metaGet.Status != tools.StatusOK {
			t.Fatalf("v2 get meta = %+v", metaGet)
		}
		headGet, bodyGet := parseTaskV2Output(t, outGet)
		if len(headGet) != 0 {
			t.Fatalf("v2 get head = %#v, want {}", headGet)
		}
		if strings.Contains(bodyGet, "\n") || strings.Contains(bodyGet, `\u003c`) || strings.Contains(bodyGet, `\u0026`) {
			t.Fatalf("v2 get body not compact/unescaped: %q", bodyGet)
		}
		var got taskGetV2
		if err := json.Unmarshal([]byte(bodyGet), &got); err != nil {
			t.Fatalf("unmarshal v2 get body %q: %v", bodyGet, err)
		}
		if got.ID != "T-001" || got.Status != TaskTodo || got.Priority != TaskPriorityUrgent || got.Title != "Ship <v2> & verify" || got.Updated == "" {
			t.Fatalf("v2 get decoded = %+v", got)
		}
		if len(got.Tags) != 2 || len(got.Documents) != 1 || got.Documents[0] != "design.md" {
			t.Fatalf("v2 get tags/docs = %+v", got)
		}

		outUpdate, _ := callTaskCatalog(t, toolV2, tools.ResultFormatV2, map[string]any{"action": "update", "id": "T-001", "status": "in-progress"})
		headUpd, bodyUpd := parseTaskV2Output(t, outUpdate)
		if bodyUpd != "" || len(headUpd) != 1 || headUpd["id"] != "T-001" {
			t.Fatalf("v2 update head=%#v body=%q", headUpd, bodyUpd)
		}

		outDone, _ := callTaskCatalog(t, toolV2, tools.ResultFormatV2, map[string]any{"action": "done", "id": "T-001"})
		headDone, bodyDone := parseTaskV2Output(t, outDone)
		if bodyDone != "" || len(headDone) != 1 || headDone["id"] != "T-001" {
			t.Fatalf("v2 done head=%#v body=%q", headDone, bodyDone)
		}

		outDel, _ := callTaskCatalog(t, toolV2, tools.ResultFormatV2, map[string]any{"action": "delete", "id": "T-001"})
		headDel, bodyDel := parseTaskV2Output(t, outDel)
		if bodyDel != "" || len(headDel) != 1 || headDel["id"] != "T-001" {
			t.Fatalf("v2 delete head=%#v body=%q", headDel, bodyDel)
		}
	})
}

func TestTaskResultListPagination(t *testing.T) {
	t.Run("empty_list_v2", func(t *testing.T) {
		tool, _, _ := newTaskResultTestTool(t, 0)
		out, meta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"action": "list"})
		if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
			t.Fatalf("meta = %+v", meta)
		}
		head, body := parseTaskV2Output(t, out)
		if len(head) != 0 || body != "" {
			t.Fatalf("empty v2 list head=%#v body=%q", head, body)
		}
	})

	t.Run("v1_vs_v2_and_live_next_roundtrip_with_filters", func(t *testing.T) {
		tool, _, _ := newTaskResultTestTool(t, 1024)
		for _, spec := range []map[string]any{
			{"title": "Alpha match one", "status": "in-progress", "priority": "high", "tags": []string{"api"}, "documents": []string{"a.md", "b.md"}},
			{"title": "Alpha match two", "status": "in-progress", "priority": "high", "tags": []string{"api"}, "documents": []string{"a.md", "b.md"}},
			{"title": "Alpha match three", "status": "in-progress", "priority": "high", "tags": []string{"api"}, "documents": []string{"a.md", "b.md"}},
			{"title": "Other status", "status": "todo", "priority": "high", "tags": []string{"api"}},
			{"title": "Other priority", "status": "in-progress", "priority": "low", "tags": []string{"api"}},
		} {
			callTaskCatalog(t, tool, tools.ResultFormatV2, spec)
		}

		// v1 check
		v1Out, _ := callTaskCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"action":   "list",
			"status":   "in-progress",
			"priority": "high",
			"tag":      "api",
			"q":        "Alpha",
			"limit":    2,
			"detail":   true,
		})
		for _, want := range []string{"action: list", "count: 2", "total: 3", "has_more: true", "next_offset: 2", "| tags: api | documents: a.md,b.md | updated:"} {
			if !strings.Contains(v1Out, want) {
				t.Fatalf("v1 filtered list missing %q:\n%s", want, v1Out)
			}
		}

		// v2 page 1 with all filters + detail: true
		v2Page1, _ := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"action":   "list",
			"status":   "in-progress",
			"priority": "high",
			"tag":      "api",
			"q":        "Alpha",
			"limit":    2,
			"detail":   true,
		})
		head1, body1 := parseTaskV2Output(t, v2Page1)
		for _, forbidden := range []string{"action", "count", "total", "has_more", "next_offset", "listed"} {
			if _, exists := head1[forbidden]; exists {
				t.Fatalf("v2 list top-level head leaked %q: %#v", forbidden, head1)
			}
		}
		if !strings.Contains(body1, "in-progress high Alpha match") || !strings.Contains(body1, "#api docs:a.md,b.md updated:") {
			t.Fatalf("v2 detail line unexpected:\n%s", body1)
		}
		nextArgs, ok := head1["next"].(map[string]any)
		if !ok {
			t.Fatalf("v2 page 1 missing next: %#v", head1)
		}
		if nextArgs["action"] != "list" || nextArgs["cursor"] != "2" || nextArgs["status"] != "in-progress" ||
			nextArgs["priority"] != "high" || nextArgs["tag"] != "api" || nextArgs["q"] != "Alpha" ||
			nextArgs["limit"] != float64(2) || nextArgs["detail"] != true {
			t.Fatalf("v2 next object mismatch: %#v", nextArgs)
		}
		if _, hasOffset := nextArgs["offset"]; hasOffset {
			t.Fatalf("v2 next must carry cursor, not offset: %#v", nextArgs)
		}

		// Live round-trip: pass next directly back to task
		v2Page2, meta2 := callTaskCatalog(t, tool, tools.ResultFormatV2, nextArgs)
		if meta2 == nil || !meta2.OK {
			t.Fatalf("v2 page 2 meta = %+v", meta2)
		}
		head2, body2 := parseTaskV2Output(t, v2Page2)
		if len(head2) != 0 {
			t.Fatalf("v2 page 2 head = %#v, want {}", head2)
		}
		if !strings.Contains(body2, "in-progress high Alpha match") || strings.Contains(body1, body2) {
			t.Fatalf("v2 page 2 body = %q (page1=%q)", body2, body1)
		}

		// Default (non-detail) formatting
		v2Compact, _ := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"action": "list", "limit": 1})
		_, bodyCompact := parseTaskV2Output(t, v2Compact)
		if !strings.Contains(bodyCompact, "docs:2") || strings.Contains(bodyCompact, "updated:") {
			t.Fatalf("v2 non-detail line unexpected: %q", bodyCompact)
		}
	})

	t.Run("max_list_bytes_paging_never_stalls", func(t *testing.T) {
		// Each v2 line is ~34 bytes; budget 20 forces 1 line per page without stalling.
		tool, _, _ := newTaskResultTestTool(t, 20)
		callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": "first task item"})
		callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": "second task item"})

		page1, _ := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"action": "list"})
		head1, body1 := parseTaskV2Output(t, page1)
		if strings.Count(body1, "\n") != 0 || body1 == "" {
			t.Fatalf("page1 body = %q", body1)
		}
		next1, ok := head1["next"].(map[string]any)
		if !ok || next1["cursor"] != "1" {
			t.Fatalf("page1 next = %#v", head1["next"])
		}
		if _, hasOffset := next1["offset"]; hasOffset {
			t.Fatalf("page1 next must carry cursor, not offset: %#v", next1)
		}

		page2, _ := callTaskCatalog(t, tool, tools.ResultFormatV2, next1)
		head2, body2 := parseTaskV2Output(t, page2)
		if len(head2) != 0 || strings.Count(body2, "\n") != 0 || body2 == "" || body2 == body1 {
			t.Fatalf("page2 head=%#v body=%q (page1=%q)", head2, body2, body1)
		}
	})
}

func TestTaskResultListCursor(t *testing.T) {
	tool, _, _ := newTaskResultTestTool(t, 1024)
	for _, title := range []string{"one", "two", "three"} {
		callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": title})
	}

	t.Run("invalid_cursor_is_invalid_list", func(t *testing.T) {
		for _, cursor := range []any{"abc", "-1", "+1", "1.5", "", " ", 2} {
			result, err := tool.ExecuteResult(context.Background(), map[string]any{"action": "list", "cursor": cursor}, tools.ExecutionContext{CallID: "c"})
			if err != nil || result.Meta.OK || result.Meta.Code != "invalid_list" || result.Meta.Status != tools.StatusInvalidInput {
				t.Fatalf("cursor %#v: meta = %+v, err = %v", cursor, result.Meta, err)
			}
		}
		for _, cursor := range []string{"abc", "-1"} {
			_, meta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"action": "list", "cursor": cursor})
			if meta == nil || meta.OK || meta.Code != "invalid_list" {
				t.Fatalf("catalog cursor %q: meta = %+v", cursor, meta)
			}
		}
	})

	t.Run("v2_batch_list_header_names_the_cursor", func(t *testing.T) {
		out, meta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"ops": []any{
			map[string]any{"action": "list", "limit": 1},
			map[string]any{"action": "list", "cursor": "1", "limit": 1},
		}})
		if meta == nil || !meta.OK {
			t.Fatalf("v2 batch meta = %+v, out = %s", meta, out)
		}
		if !strings.Contains(out, "1 list 1 of 3, cursor 1\n") || !strings.Contains(out, "2 list 1 of 3, cursor 2\n") || strings.Contains(out, "next_offset") {
			t.Fatalf("v2 batch list headers:\n%s", out)
		}
	})
}

func TestTaskResultBatch(t *testing.T) {
	t.Run("write_batch_with_add_get_list_and_mutations", func(t *testing.T) {
		tool, _, _ := newTaskResultTestTool(t, 1024)
		// Seed T-001, T-002
		callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": "Seed one"})
		callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": "Seed two"})

		args := map[string]any{
			"ops": []any{
				map[string]any{"action": "add", "title": "Created three", "priority": "high"},
				map[string]any{"action": "update", "id": "T-001", "status": "in-progress"},
				map[string]any{"action": "done", "id": "T-002"},
				map[string]any{"action": "get", "id": "T-003"},
				map[string]any{"action": "list", "status": "all"},
				map[string]any{"action": "delete", "id": "T-002"},
			},
		}
		v2Out, meta := callTaskCatalog(t, tool, tools.ResultFormatV2, args)
		if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
			t.Fatalf("v2 batch meta = %+v", meta)
		}
		head, body := parseTaskV2Output(t, v2Out)
		if head["applied"] != float64(6) {
			t.Fatalf("v2 batch applied = %#v", head)
		}
		ids, ok := head["ids"].([]any)
		if !ok || len(ids) != 1 || ids[0] != "T-003" {
			t.Fatalf("v2 batch ids = %#v", head["ids"])
		}
		lines := strings.Split(body, "\n")
		if len(lines) < 3 || !strings.HasPrefix(lines[0], "4 get {") || !strings.HasPrefix(lines[1], "5 list ") {
			t.Fatalf("v2 batch body should have only get/list outputs:\n%s", body)
		}
		for _, mutation := range []string{"1 add", "2 update", "3 done", "6 delete"} {
			if strings.Contains(body, mutation) {
				t.Fatalf("v2 batch body leaked mutation line %q:\n%s", mutation, body)
			}
		}

		// v1 parity on a fresh store
		toolV1, _, _ := newTaskResultTestTool(t, 1024)
		callTaskCatalog(t, toolV1, tools.ResultFormatV1, map[string]any{"title": "Seed one"})
		callTaskCatalog(t, toolV1, tools.ResultFormatV1, map[string]any{"title": "Seed two"})
		v1Out, _ := callTaskCatalog(t, toolV1, tools.ResultFormatV1, args)
		for _, want := range []string{`"summary":"6 ops applied"`, "action: batch", "count: 6", "1 add T-003 | todo | high", "4 get T-003 | todo | high | Created three", "6 delete T-002"} {
			if !strings.Contains(v1Out, want) {
				t.Fatalf("v1 batch missing %q:\n%s", want, v1Out)
			}
		}
	})

	t.Run("mutation_only_without_add_and_read_only", func(t *testing.T) {
		tool, _, _ := newTaskResultTestTool(t, 1024)
		callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": "Only task"})

		mutOut, _ := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"ops": []any{map[string]any{"action": "done", "id": "T-001"}},
		})
		headMut, bodyMut := parseTaskV2Output(t, mutOut)
		if headMut["applied"] != float64(1) {
			t.Fatalf("mut head = %#v", headMut)
		}
		if _, hasIDs := headMut["ids"]; hasIDs {
			t.Fatalf("mut-only batch without add should omit ids: %#v", headMut)
		}
		if bodyMut != "" {
			t.Fatalf("mut-only batch body = %q, want empty", bodyMut)
		}

		readOut, _ := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"ops": []any{map[string]any{"action": "get", "id": "T-001"}},
		})
		headRead, bodyRead := parseTaskV2Output(t, readOut)
		if len(headRead) != 0 {
			t.Fatalf("read-only batch head = %#v, want {}", headRead)
		}
		if !strings.HasPrefix(bodyRead, "1 get {") {
			t.Fatalf("read-only batch body = %q", bodyRead)
		}
	})

	t.Run("batch_failures_and_pre_op_refusals", func(t *testing.T) {
		tool, _, settings := newTaskResultTestTool(t, 1024)
		callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": "Open task"})

		// Op-level validation failure
		valOut, valMeta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"ops": []any{
				map[string]any{"title": "Good first"},
				map[string]any{"action": "delete"},
			},
		})
		if valMeta == nil || valMeta.OK || valMeta.Code != "batch_failed" || valMeta.Status != tools.StatusInvalidInput {
			t.Fatalf("valMeta = %+v", valMeta)
		}
		valHead, valBody := parseTaskV2Output(t, valOut)
		if valHead["error"] != "batch_failed" || valHead["op"] != float64(2) || valHead["op_code"] != "missing_task_id" || valHead["msg"] == "" || valBody != "" {
			t.Fatalf("valHead=%#v valBody=%q", valHead, valBody)
		}
		if _, hasApplied := valHead["applied"]; hasApplied {
			t.Fatalf("v2 batch_failed leaked applied: %#v", valHead)
		}

		// Op-level task_not_found with Fix.one_of
		nfOut, nfMeta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"ops": []any{map[string]any{"action": "done", "id": "T-999"}},
		})
		if nfMeta == nil || nfMeta.OK || nfMeta.Code != "batch_failed" || nfMeta.Status != tools.StatusNotFound {
			t.Fatalf("nfMeta = %+v", nfMeta)
		}
		nfHead, _ := parseTaskV2Output(t, nfOut)
		fix, ok := nfHead["fix"].(map[string]any)
		if !ok {
			t.Fatalf("nfHead missing fix: %#v", nfHead)
		}
		oneOf, ok := fix["one_of"].([]any)
		if !ok || len(oneOf) != 1 || oneOf[0] != "T-001" {
			t.Fatalf("nfHead fix.one_of = %#v", fix)
		}

		// Pre-op refusal: batch_too_large (direct executeNativeTask since schema allows arbitrary array length)
		tooMany := make([]any, settings.MaxBatchOps+1)
		for i := range tooMany {
			tooMany[i] = map[string]any{"action": "list"}
		}
		resTooMany, err := executeNativeTask(context.Background(), map[string]any{"ops": tooMany}, tools.ExecutionContext{CallID: "c1"}, settings, NewTaskStore(settings.StorageDir))
		if err != nil {
			t.Fatal(err)
		}
		outTooMany, err := tools.Render(tools.ResultFormatV2, "c1", resTooMany)
		if err != nil {
			t.Fatal(err)
		}
		headTooMany, _ := parseTaskV2Output(t, outTooMany)
		if headTooMany["error"] != "batch_too_large" || headTooMany["msg"] == "" {
			t.Fatalf("tooMany head = %#v", headTooMany)
		}
		if _, hasApplied := headTooMany["applied"]; hasApplied {
			t.Fatalf("v2 pre-op refusal leaked applied: %#v", headTooMany)
		}

		// Storage error inside batch
		storagePath := filepath.Join(settings.StorageDir, taskStorageFileName)
		if err := os.WriteFile(storagePath, []byte("corrupt-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		storOut, storMeta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"ops": []any{map[string]any{"title": "Will fail"}},
		})
		if storMeta == nil || storMeta.OK || storMeta.Code != "task_storage_error" || storMeta.Status != tools.StatusError {
			t.Fatalf("storMeta = %+v", storMeta)
		}
		storHead, _ := parseTaskV2Output(t, storOut)
		if storHead["error"] != "task_storage_error" || storHead["msg"] == "" {
			t.Fatalf("storHead = %#v", storHead)
		}
	})
}

func TestTaskResultErrorsAndHooks(t *testing.T) {
	tool, _, settings := newTaskResultTestTool(t, 1024)
	callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"title": "Open one"})

	// task_not_found in v2: Fix.one_of, empty Msg, no task_id echo
	nfOut, nfMeta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"action": "get", "id": "T-999"})
	if nfMeta == nil || nfMeta.OK || nfMeta.Code != "task_not_found" || nfMeta.Status != tools.StatusNotFound {
		t.Fatalf("nfMeta = %+v", nfMeta)
	}
	nfHead, nfBody := parseTaskV2Output(t, nfOut)
	if nfHead["error"] != "task_not_found" || nfBody != "" {
		t.Fatalf("nfHead=%#v nfBody=%q", nfHead, nfBody)
	}
	if _, hasMsg := nfHead["msg"]; hasMsg {
		t.Fatalf("v2 task_not_found should omit msg: %#v", nfHead)
	}
	if _, hasTaskID := nfHead["task_id"]; hasTaskID {
		t.Fatalf("v2 task_not_found leaked task_id: %#v", nfHead)
	}
	fix, ok := nfHead["fix"].(map[string]any)
	if !ok {
		t.Fatalf("v2 task_not_found missing fix: %#v", nfHead)
	}
	if oneOf, ok := fix["one_of"].([]any); !ok || len(oneOf) != 1 || oneOf[0] != "T-001" {
		t.Fatalf("v2 task_not_found fix.one_of = %#v", fix)
	}

	// Invalid input
	invOut, invMeta := callTaskCatalog(t, tool, tools.ResultFormatV2, map[string]any{"action": "delete"})
	if invMeta == nil || invMeta.OK || invMeta.Code != "missing_task_id" || invMeta.Status != tools.StatusInvalidInput {
		t.Fatalf("invMeta = %+v", invMeta)
	}
	invHead, _ := parseTaskV2Output(t, invOut)
	if invHead["error"] != "missing_task_id" || invHead["msg"] == "" {
		t.Fatalf("invHead = %#v", invHead)
	}

	// Corrupt storage
	corruptTool, _, corruptSettings := newTaskResultTestTool(t, 1024)
	if err := os.MkdirAll(corruptSettings.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptSettings.StorageDir, taskStorageFileName), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut, errMeta := callTaskCatalog(t, corruptTool, tools.ResultFormatV2, map[string]any{"title": "Cannot write"})
	if errMeta == nil || errMeta.OK || errMeta.Code != "task_storage_error" || errMeta.Status != tools.StatusError {
		t.Fatalf("errMeta = %+v", errMeta)
	}
	errHead, _ := parseTaskV2Output(t, errOut)
	if errHead["error"] != "task_storage_error" || errHead["msg"] == "" {
		t.Fatalf("errHead = %#v", errHead)
	}

	// WithToolEventHooks wrapper composition under v1 and v2
	_ = settings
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
			Name:  "task-post",
			Match: "task",
			Argv:  []string{hookScript},
		}},
	}
	wrapped := WithToolEventHooks(tool, hookSettings, hookedDir)

	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		out, meta := callTaskCatalog(t, wrapped, format, map[string]any{"title": "Hooked " + string(format)})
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
