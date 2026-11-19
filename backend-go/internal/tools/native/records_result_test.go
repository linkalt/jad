package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func callRecordsCatalogRaw(t *testing.T, tool tools.Tool, format tools.ResultFormat, rawArgs string) (string, *tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(format)
	call, err := json.Marshal(map[string]any{
		"type":      "function_call",
		"call_id":   "call_records",
		"name":      "records",
		"arguments": rawArgs,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, tools.ExecutionContext{
		CallID: "call_records",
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

func callRecordsCatalog(t *testing.T, tool tools.Tool, format tools.ResultFormat, args map[string]any) (string, *tools.ToolMeta) {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return callRecordsCatalogRaw(t, tool, format, string(rawArgs))
}

func parseRecordsV2Output(t *testing.T, out string) (map[string]any, string) {
	t.Helper()
	headLine, body, _ := strings.Cut(out, "\n")
	var head map[string]any
	if err := json.Unmarshal([]byte(headLine), &head); err != nil {
		t.Fatalf("unmarshal v2 head %q: %v", headLine, err)
	}
	return head, body
}

var eightHexRe = regexp.MustCompile(`^[0-9a-f]{8}$`)

func newRecordsResultTestTool(t *testing.T, allowedTypes []string) (tools.Tool, *RecordsStore, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "records")
	store := NewRecordsStore(root)
	store.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	settings := recordsTestSettings(root)
	settings.AllowedTypes = allowedTypes
	settings.MaxRecordsPerType = 10
	settings.MaxTotalRecords = 20
	settings.MaxQueryBytes = 1024
	tool, err := NewRecordsTool(settings, store)
	if err != nil {
		t.Fatal(err)
	}
	return tool, store, root
}

func TestRecordsResultCRUD(t *testing.T) {
	tool, _, _ := newRecordsResultTestTool(t, nil)
	if tool.Execute != nil || tool.ExecuteResult == nil {
		t.Fatalf("NewRecordsTool must use ExecuteResult only: Execute=%v ExecuteResult=%v", tool.Execute != nil, tool.ExecuteResult != nil)
	}

	// v1: byte-exact legacy envelope
	t.Run("v1", func(t *testing.T) {
		outCreate, metaCreate := callRecordsCatalogRaw(t, tool, tools.ResultFormatV1, `{"operation":"create","type":"note","data":{"z":1,"a":{"second":2,"first":1}}}`)
		if metaCreate == nil || !metaCreate.OK || metaCreate.Status != tools.StatusOK || metaCreate.V != 1 {
			t.Fatalf("v1 create meta = %+v", metaCreate)
		}
		for _, want := range []string{`"summary":"Record created"`, "operation: create", "type: note", "ref: note/", "etag: sha256:"} {
			if !strings.Contains(outCreate, want) {
				t.Fatalf("v1 create output missing %q:\n%s", want, outCreate)
			}
		}
		var ref string
		for _, line := range strings.Split(outCreate, "\n") {
			if after, ok := strings.CutPrefix(line, "ref: "); ok {
				ref = strings.TrimSpace(after)
			}
		}
		if ref == "" {
			t.Fatalf("missing ref in v1 create:\n%s", outCreate)
		}

		outGet, metaGet := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"operation": "get",
			"type":      "note",
			"ref":       ref,
		})
		if metaGet == nil || !metaGet.OK || metaGet.Status != tools.StatusOK {
			t.Fatalf("v1 get meta = %+v", metaGet)
		}
		wantPretty := "{\n  \"z\": 1,\n  \"a\": {\n    \"second\": 2,\n    \"first\": 1\n  }\n}"
		for _, want := range []string{`"summary":"Record retrieved"`, "operation: get", "type: note", "etag: sha256:", "--- CONTENT", wantPretty} {
			if !strings.Contains(outGet, want) {
				t.Fatalf("v1 get output missing %q:\n%s", want, outGet)
			}
		}

		outUpd, metaUpd := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"operation": "update",
			"type":      "note",
			"ref":       ref,
			"data":      map[string]any{"k": "v"},
		})
		if metaUpd == nil || !metaUpd.OK || !strings.Contains(outUpd, `"summary":"Record updated"`) || !strings.Contains(outUpd, "etag: sha256:") {
			t.Fatalf("v1 update = %s meta=%+v", outUpd, metaUpd)
		}

		outDel, metaDel := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"operation": "delete",
			"type":      "note",
			"ref":       ref,
		})
		if metaDel == nil || !metaDel.OK || !strings.Contains(outDel, `"summary":"Record deleted"`) || !strings.Contains(outDel, "etag: sha256:") {
			t.Fatalf("v1 delete = %s meta=%+v", outDel, metaDel)
		}
	})

	// v2: compact JSON + 8-hex etag + no leaks
	t.Run("v2", func(t *testing.T) {
		outCreate, metaCreate := callRecordsCatalogRaw(t, tool, tools.ResultFormatV2, `{"operation":"create","type":"note","data":{"z":1,"a":{"second":2,"first":1}}}`)
		if metaCreate == nil || !metaCreate.OK || metaCreate.Status != tools.StatusOK || metaCreate.V != 1 {
			t.Fatalf("v2 create meta = %+v", metaCreate)
		}
		headCreate, bodyCreate := parseRecordsV2Output(t, outCreate)
		if bodyCreate != "" {
			t.Fatalf("v2 create body = %q, want empty", bodyCreate)
		}
		ref, _ := headCreate["ref"].(string)
		etagCreate, _ := headCreate["etag"].(string)
		if !strings.HasPrefix(ref, "note/") || !eightHexRe.MatchString(etagCreate) || len(headCreate) != 2 {
			t.Fatalf("v2 create head = %+v", headCreate)
		}
		for _, leak := range []string{"operation", "type", "Summary", "sha256:"} {
			if strings.Contains(outCreate, leak) {
				t.Fatalf("v2 create leaked %q in %q", leak, outCreate)
			}
		}

		outGet, metaGet := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"operation": "get",
			"type":      "note",
			"ref":       ref,
		})
		if metaGet == nil || !metaGet.OK || metaGet.Status != tools.StatusOK {
			t.Fatalf("v2 get meta = %+v", metaGet)
		}
		headGet, bodyGet := parseRecordsV2Output(t, outGet)
		etagGet, _ := headGet["etag"].(string)
		if etagGet != etagCreate || len(headGet) != 1 {
			t.Fatalf("v2 get head = %+v, want {etag:%s}", headGet, etagCreate)
		}
		wantCompact := `{"z":1,"a":{"second":2,"first":1}}`
		if bodyGet != wantCompact {
			t.Fatalf("v2 get body = %q, want %q", bodyGet, wantCompact)
		}

		outUpd, metaUpd := callRecordsCatalogRaw(t, tool, tools.ResultFormatV2, `{"operation":"update","type":"note","ref":"`+ref+`","data":{"b":2,"a":1}}`)
		if metaUpd == nil || !metaUpd.OK || metaUpd.Status != tools.StatusOK {
			t.Fatalf("v2 update meta = %+v", metaUpd)
		}
		headUpd, bodyUpd := parseRecordsV2Output(t, outUpd)
		etagUpd, _ := headUpd["etag"].(string)
		if bodyUpd != "" || headUpd["ref"] != ref || !eightHexRe.MatchString(etagUpd) || etagUpd == etagCreate || len(headUpd) != 2 {
			t.Fatalf("v2 update head=%+v body=%q", headUpd, bodyUpd)
		}

		outDel, metaDel := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"operation": "delete",
			"type":      "note",
			"ref":       ref,
		})
		if metaDel == nil || !metaDel.OK || metaDel.Status != tools.StatusOK {
			t.Fatalf("v2 delete meta = %+v", metaDel)
		}
		headDel, bodyDel := parseRecordsV2Output(t, outDel)
		if bodyDel != "" || headDel["etag"] != etagUpd || len(headDel) != 1 {
			t.Fatalf("v2 delete head=%+v body=%q", headDel, bodyDel)
		}
		for _, leak := range []string{"operation", "type", "Summary", "sha256:", ref} {
			if strings.Contains(outDel, leak) {
				t.Fatalf("v2 delete leaked %q in %q", leak, outDel)
			}
		}
	})
}

func TestRecordsResultListAndSearch(t *testing.T) {
	tool, _, root := newRecordsResultTestTool(t, nil)

	for _, payload := range []string{
		`{"operation":"create","type":"item","data":{"tag":"alpha","seq":1,"text":"needle one"}}`,
		`{"operation":"create","type":"item","data":{"tag":"alpha","seq":2,"text":"needle two"}}`,
		`{"operation":"create","type":"item","data":{"tag":"alpha","seq":3,"text":"needle three"}}`,
		`{"operation":"create","type":"item","data":{"tag":"beta","seq":4,"text":"other four"}}`,
	} {
		if out, meta := callRecordsCatalogRaw(t, tool, tools.ResultFormatV2, payload); meta == nil || !meta.OK {
			t.Fatalf("seed failed: out=%s meta=%+v", out, meta)
		}
	}

	// Empty list result in v2
	outEmpty, metaEmpty := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
		"operation": "list",
		"type":      "empty_type",
	})
	if metaEmpty == nil || !metaEmpty.OK {
		t.Fatalf("v2 empty list meta = %+v", metaEmpty)
	}
	headEmpty, bodyEmpty := parseRecordsV2Output(t, outEmpty)
	if len(headEmpty) != 0 || bodyEmpty != "" {
		t.Fatalf("v2 empty list head=%+v body=%q", headEmpty, bodyEmpty)
	}

	// v2 list pagination with filter, limit, order, and live next round-trip
	outList1, metaList1 := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
		"operation": "list",
		"type":      "item",
		"filter":    map[string]any{"tag": "alpha"},
		"limit":     2,
		"order":     "newest",
	})
	if metaList1 == nil || !metaList1.OK {
		t.Fatalf("v2 list1 meta = %+v", metaList1)
	}
	headList1, bodyList1 := parseRecordsV2Output(t, outList1)
	nextList, ok := headList1["next"].(map[string]any)
	if !ok {
		t.Fatalf("v2 list1 missing next: %+v", headList1)
	}
	if nextList["action"] != "list" || nextList["type"] != "item" || nextList["cursor"] == "" || nextList["limit"] != float64(2) {
		t.Fatalf("v2 list1 next = %+v", nextList)
	}
	if _, hasOperation := nextList["operation"]; hasOperation {
		t.Fatalf("v2 list1 next must name action, not operation: %+v", nextList)
	}
	if _, hasFilter := nextList["filter"]; hasFilter {
		t.Fatalf("v2 list1 next must omit filter: %+v", nextList)
	}
	lines1 := strings.Split(bodyList1, "\n")
	if len(lines1) != 2 {
		t.Fatalf("v2 list1 lines = %d, want 2:\n%s", len(lines1), bodyList1)
	}
	lineRe := regexp.MustCompile(`^item/\S+ e:[0-9a-f]{8} \{.*\}$`)
	for _, line := range lines1 {
		if !lineRe.MatchString(line) {
			t.Fatalf("v2 list1 bad line format: %q", line)
		}
	}
	for _, leak := range []string{"operation", "type", "count", "has_more", "Summary"} {
		// Note: "action" and "type" appear inside "next", so check head keys directly.
		if _, exists := headList1[leak]; exists {
			t.Fatalf("v2 list1 top-level head leaked %q: %+v", leak, headList1)
		}
	}

	// Pass nextList directly back to records
	outList2, metaList2 := callRecordsCatalog(t, tool, tools.ResultFormatV2, nextList)
	if metaList2 == nil || !metaList2.OK {
		t.Fatalf("v2 list2 meta = %+v, out=%s", metaList2, outList2)
	}
	headList2, bodyList2 := parseRecordsV2Output(t, outList2)
	if _, hasNext := headList2["next"]; hasNext {
		t.Fatalf("v2 list2 unexpected next: %+v", headList2)
	}
	lines2 := strings.Split(bodyList2, "\n")
	if len(lines2) != 1 || !lineRe.MatchString(lines2[0]) {
		t.Fatalf("v2 list2 body = %q", bodyList2)
	}

	// v2 search pagination with live next round-trip
	outSearch1, metaSearch1 := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
		"operation": "search",
		"type":      "item",
		"query":     "needle",
		"filter":    map[string]any{"tag": "alpha"},
		"limit":     2,
		"order":     "oldest",
	})
	if metaSearch1 == nil || !metaSearch1.OK {
		t.Fatalf("v2 search1 meta = %+v", metaSearch1)
	}
	headSearch1, bodySearch1 := parseRecordsV2Output(t, outSearch1)
	nextSearch, ok := headSearch1["next"].(map[string]any)
	if !ok || nextSearch["action"] != "search" || nextSearch["query"] != "needle" || nextSearch["limit"] != float64(2) {
		t.Fatalf("v2 search1 next = %+v", headSearch1)
	}
	if _, hasOperation := nextSearch["operation"]; hasOperation {
		t.Fatalf("v2 search1 next must name action, not operation: %+v", nextSearch)
	}
	if len(strings.Split(bodySearch1, "\n")) != 2 {
		t.Fatalf("v2 search1 body = %q", bodySearch1)
	}
	outSearch2, metaSearch2 := callRecordsCatalog(t, tool, tools.ResultFormatV2, nextSearch)
	if metaSearch2 == nil || !metaSearch2.OK {
		t.Fatalf("v2 search2 meta = %+v, out=%s", metaSearch2, outSearch2)
	}
	headSearch2, bodySearch2 := parseRecordsV2Output(t, outSearch2)
	if _, hasNext := headSearch2["next"]; hasNext || len(strings.Split(bodySearch2, "\n")) != 1 {
		t.Fatalf("v2 search2 head=%+v body=%q", headSearch2, bodySearch2)
	}

	// Malformed record file on disk -> warn in v2, warnings in v1
	if err := os.WriteFile(filepath.Join(root, "item", "item-20260101T000000.000Z-0000000000000099-00000000-0000-4000-8000-000000000099.json"), []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	outWarnV2, _ := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
		"operation": "list",
		"type":      "item",
		"limit":     4,
	})
	headWarnV2, _ := parseRecordsV2Output(t, outWarnV2)
	warnList, ok := headWarnV2["warn"].([]any)
	if !ok || len(warnList) == 0 {
		t.Fatalf("v2 list expected warn in head, got %+v", headWarnV2)
	}
	outWarnV1, _ := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
		"operation": "list",
		"type":      "item",
		"limit":     2,
	})
	for _, want := range []string{`"summary":"2 records listed"`, "operation: list", "type: item", "count: 2", "has_more: true", `"next_cursor":`, `"warnings":`} {
		if !strings.Contains(outWarnV1, want) {
			t.Fatalf("v1 list output missing %q:\n%s", want, outWarnV1)
		}
	}
}

func TestRecordsResultIfMatch(t *testing.T) {
	tool, store, _ := newRecordsResultTestTool(t, nil)
	settings := recordsTestSettings(store.root)

	// Create record to obtain full 71-char ETag
	created, err := store.CreateValue("doc", recordsValueFromGo(map[string]any{"v": 0}), map[string]any{"v": 0}, settings)
	if err != nil {
		t.Fatal(err)
	}
	fullETag := created.ETag
	short := shortETag(fullETag)

	t.Run("v1 exact only", func(t *testing.T) {
		for _, bad := range []string{short, "sha256:" + short, short[:7], "zzzzzzzz"} {
			out, meta := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
				"operation": "update",
				"type":      "doc",
				"ref":       created.Ref,
				"if_match":  bad,
				"data":      map[string]any{"v": 1},
			})
			if meta == nil || meta.OK || meta.Code != "records_conflict" || meta.Status != tools.StatusError {
				t.Fatalf("v1 update if_match=%q meta = %+v", bad, meta)
			}
			if !strings.Contains(out, "error_code: records_conflict") || !strings.Contains(out, "current_etag: "+fullETag) {
				t.Fatalf("v1 update if_match=%q out:\n%s", bad, out)
			}
		}

		// Full sha256:<64hex> succeeds on update
		outUpd, metaUpd := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"operation": "update",
			"type":      "doc",
			"ref":       created.Ref,
			"if_match":  fullETag,
			"data":      map[string]any{"v": 1},
		})
		if metaUpd == nil || !metaUpd.OK || !strings.Contains(outUpd, `"summary":"Record updated"`) {
			t.Fatalf("v1 update exact failed: %s meta=%+v", outUpd, metaUpd)
		}
		var newFullETag string
		for _, line := range strings.Split(outUpd, "\n") {
			if after, ok := strings.CutPrefix(line, "etag: "); ok {
				newFullETag = strings.TrimSpace(after)
			}
		}

		// Delete rejects 8-hex prefix in v1, accepts full ETag
		outDelBad, metaDelBad := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"operation": "delete",
			"type":      "doc",
			"ref":       created.Ref,
			"if_match":  shortETag(newFullETag),
		})
		if metaDelBad == nil || metaDelBad.OK || metaDelBad.Code != "records_conflict" || !strings.Contains(outDelBad, "current_etag: "+newFullETag) {
			t.Fatalf("v1 delete prefix should conflict: %s meta=%+v", outDelBad, metaDelBad)
		}
		outDelOK, metaDelOK := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
			"operation": "delete",
			"type":      "doc",
			"ref":       created.Ref,
			"if_match":  newFullETag,
		})
		if metaDelOK == nil || !metaDelOK.OK || !strings.Contains(outDelOK, `"summary":"Record deleted"`) {
			t.Fatalf("v1 delete exact failed: %s meta=%+v", outDelOK, metaDelOK)
		}
	})

	t.Run("v2 prefix matching", func(t *testing.T) {
		item, err := store.CreateValue("doc", recordsValueFromGo(map[string]any{"v": 0}), map[string]any{"v": 0}, settings)
		if err != nil {
			t.Fatal(err)
		}
		curFull := item.ETag
		curHex := strings.TrimPrefix(curFull, "sha256:")

		// Invalid formats -> invalid_if_match (StatusInvalidInput) on update and delete
		for _, invalid := range []string{curHex[:7], curHex + "a", " " + curHex[:8], "zzzzzzzz"} {
			for _, op := range []string{"update", "delete"} {
				args := map[string]any{"operation": op, "type": "doc", "ref": item.Ref, "if_match": invalid}
				if op == "update" {
					args["data"] = map[string]any{"v": 99}
				}
				out, meta := callRecordsCatalog(t, tool, tools.ResultFormatV2, args)
				if meta == nil || meta.OK || meta.Code != "invalid_if_match" || meta.Status != tools.StatusInvalidInput {
					t.Fatalf("v2 %s invalid=%q meta=%+v out=%s", op, invalid, meta, out)
				}
				head, _ := parseRecordsV2Output(t, out)
				if head["error"] != "invalid_if_match" || head["msg"] == "" {
					t.Fatalf("v2 %s invalid=%q head=%+v", op, invalid, head)
				}
			}
		}

		// Valid-format mismatch -> records_conflict with 8-hex etag only, empty msg
		mismatch := "00000000"
		if curHex[:8] == mismatch {
			mismatch = "ffffffff"
		}
		for _, op := range []string{"update", "delete"} {
			args := map[string]any{"operation": op, "type": "doc", "ref": item.Ref, "if_match": mismatch}
			if op == "update" {
				args["data"] = map[string]any{"v": 99}
			}
			out, meta := callRecordsCatalog(t, tool, tools.ResultFormatV2, args)
			if meta == nil || meta.OK || meta.Code != "records_conflict" || meta.Status != tools.StatusError {
				t.Fatalf("v2 %s mismatch meta=%+v out=%s", op, meta, out)
			}
			head, body := parseRecordsV2Output(t, out)
			if body != "" || head["error"] != "records_conflict" || head["etag"] != curHex[:8] || len(head) != 2 {
				t.Fatalf("v2 %s mismatch head=%+v body=%q", op, head, body)
			}
		}

		// Accepted prefixes on update: 8-hex lower, 8-hex upper, sha256:<8hex>, 16-hex
		prefixes := func(hexStr string) []string {
			return []string{hexStr[:8], strings.ToUpper(hexStr[:8]), "sha256:" + hexStr[:8], hexStr[:16]}
		}
		for i, build := range []func(string) string{
			func(h string) string { return prefixes(h)[0] },
			func(h string) string { return prefixes(h)[1] },
			func(h string) string { return prefixes(h)[2] },
			func(h string) string { return prefixes(h)[3] },
		} {
			out, meta := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
				"operation": "update",
				"type":      "doc",
				"ref":       item.Ref,
				"if_match":  build(curHex),
				"data":      map[string]any{"v": i + 1},
			})
			if meta == nil || !meta.OK {
				t.Fatalf("v2 update step %d failed: out=%s meta=%+v", i, out, meta)
			}
			reloaded, err := store.Get("doc", item.Ref, settings)
			if err != nil {
				t.Fatal(err)
			}
			curFull = reloaded.ETag
			curHex = strings.TrimPrefix(curFull, "sha256:")
		}

		// Full sha256:<64hex> on delete succeeds
		outDel, metaDel := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
			"operation": "delete",
			"type":      "doc",
			"ref":       item.Ref,
			"if_match":  curFull,
		})
		if metaDel == nil || !metaDel.OK {
			t.Fatalf("v2 delete full etag failed: out=%s meta=%+v", outDel, metaDel)
		}
	})
}

func TestRecordsResultErrorsAndHooks(t *testing.T) {
	tool, store, _ := newRecordsResultTestTool(t, []string{"task", "note"})
	settings := recordsTestSettings(store.root)
	settings.AllowedTypes = []string{"task", "note"}
	created, err := store.CreateValue("task", recordsValueFromGo(map[string]any{"x": 1}), map[string]any{"x": 1}, settings)
	if err != nil {
		t.Fatal(err)
	}

	// Disallowed type -> Fix.one_of in v2, available_types in v1
	outBadTypeV2, metaBadTypeV2 := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
		"operation": "list",
		"type":      "other",
	})
	if metaBadTypeV2 == nil || metaBadTypeV2.OK || metaBadTypeV2.Code != "records_storage_error" || metaBadTypeV2.Status != tools.StatusError {
		t.Fatalf("v2 bad type meta = %+v", metaBadTypeV2)
	}
	headBadTypeV2, _ := parseRecordsV2Output(t, outBadTypeV2)
	fixType, ok := headBadTypeV2["fix"].(map[string]any)
	if !ok || len(fixType["one_of"].([]any)) != 2 {
		t.Fatalf("v2 bad type fix = %+v", headBadTypeV2)
	}
	outBadTypeV1, _ := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
		"operation": "list",
		"type":      "other",
	})
	if !strings.Contains(outBadTypeV1, "available_types: task, note") {
		t.Fatalf("v1 bad type out:\n%s", outBadTypeV1)
	}

	// Not-found ref -> StatusNotFound + Fix.one_of in v2, available_refs in v1
	outMissingV2, metaMissingV2 := callRecordsCatalog(t, tool, tools.ResultFormatV2, map[string]any{
		"operation": "get",
		"type":      "task",
		"ref":       "task/task-20200101T000000.000Z-0000000000000001-00000000-0000-4000-8000-000000000000.json",
	})
	if metaMissingV2 == nil || metaMissingV2.OK || metaMissingV2.Code != "records_storage_error" || metaMissingV2.Status != tools.StatusNotFound {
		t.Fatalf("v2 missing ref meta = %+v", metaMissingV2)
	}
	headMissingV2, _ := parseRecordsV2Output(t, outMissingV2)
	fixRef, ok := headMissingV2["fix"].(map[string]any)
	if !ok || fixRef["one_of"].([]any)[0] != created.Ref {
		t.Fatalf("v2 missing ref fix = %+v", headMissingV2)
	}
	outMissingV1, metaMissingV1 := callRecordsCatalog(t, tool, tools.ResultFormatV1, map[string]any{
		"operation": "get",
		"type":      "task",
		"ref":       "task/task-20200101T000000.000Z-0000000000000001-00000000-0000-4000-8000-000000000000.json",
	})
	if metaMissingV1 == nil || metaMissingV1.Status != tools.StatusNotFound || !strings.Contains(outMissingV1, "available_refs: "+created.Ref) {
		t.Fatalf("v1 missing ref meta=%+v out:\n%s", metaMissingV1, outMissingV1)
	}

	// Extra-key invalid_* errors (schema allows extra keys like data on get)
	for _, tc := range []struct {
		args map[string]any
		code string
	}{
		{map[string]any{"operation": "create", "type": "task", "ref": "task/1", "data": map[string]any{"a": 1}}, "invalid_create"},
		{map[string]any{"operation": "get", "type": "task", "ref": created.Ref, "data": map[string]any{"a": 1}}, "invalid_get"},
		{map[string]any{"operation": "list", "type": "task", "query": "x"}, "invalid_list"},
		{map[string]any{"operation": "delete", "type": "task", "ref": created.Ref, "data": map[string]any{"a": 1}}, "invalid_delete"},
	} {
		out, meta := callRecordsCatalog(t, tool, tools.ResultFormatV2, tc.args)
		if meta == nil || meta.OK || meta.Code != tc.code || meta.Status != tools.StatusInvalidInput {
			t.Fatalf("extra key %s meta=%+v out=%s", tc.code, meta, out)
		}
		head, _ := parseRecordsV2Output(t, out)
		if head["error"] != tc.code || head["msg"] == "" {
			t.Fatalf("extra key %s head=%+v", tc.code, head)
		}
	}

	// WithToolEventHooks wrapper composition under v1 and v2
	metaCapture := filepath.Join(t.TempDir(), "post_meta.json")
	hookSettings := eventSettings(nil, []sessionfs.ToolEventHook{{
		Name:  "capture",
		Match: "records",
		Argv:  []string{"sh", "-c", "cat > " + metaCapture + "; echo hook-note"},
	}})
	wrapped := WithToolEventHooks(tool, hookSettings, "")

	for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
		out, meta := callRecordsCatalog(t, wrapped, format, map[string]any{
			"operation": "get",
			"type":      "task",
			"ref":       created.Ref,
		})
		if meta == nil || !meta.OK || meta.Status != tools.StatusOK {
			t.Fatalf("wrapped %s meta = %+v", format, meta)
		}
		if !strings.Contains(out, "hook-note") {
			t.Fatalf("wrapped %s missing hook note:\n%s", format, out)
		}
		payloadBytes, err := os.ReadFile(metaCapture)
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			ResultMeta *tools.ToolMeta `json:"result_meta"`
		}
		if err := json.Unmarshal(payloadBytes, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ResultMeta == nil || !payload.ResultMeta.OK || payload.ResultMeta.Status != tools.StatusOK {
			t.Fatalf("wrapped %s post_tool result_meta = %+v", format, payload.ResultMeta)
		}
	}
}
