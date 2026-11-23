package native

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// An item of read or update that is wrong, whatever it is wrong in (JSON type, bounds, the data),
// fails alone: its siblings are done in the same write.
func TestCodeContextItemErrorsFailAlone(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("e.go", numbered("e", 10))
	const good = `{"path":"e.go","start":1,"end":1,"description":"good"}`
	for index, tc := range []struct{ item, code string }{
		{`"x"`, "invalid_item"},
		{`7`, "invalid_item"},
		{`null`, "invalid_item"},
		{`[1]`, "invalid_item"},
		{`{"path":7,"start":1,"end":2}`, "invalid_field"},
		{`{"path":"  ","start":1,"end":2}`, "invalid_field"},
		{`{"path":["e.go"],"start":1,"end":2}`, "invalid_field"},
		{`{"path":"e.go","start":"x","end":2}`, "invalid_range"},
		{`{"path":"e.go","start":true,"end":2}`, "invalid_range"},
		{`{"path":"e.go","start":1.5,"end":2}`, "invalid_range"},
		{`{"path":"e.go","start":0,"end":2}`, "invalid_range"},
		{`{"path":"e.go","start":-1,"end":2}`, "invalid_range"},
		{`{"path":"e.go","start":9007199254740993,"end":9007199254740994}`, "invalid_range"},
		{`{"path":"e.go","start":1,"end":[2]}`, "invalid_range"},
		{`{"path":"e.go","start":3,"end":2}`, "invalid_range"},
		{`{"path":"e.go","start":1,"end":2,"description":5}`, "invalid_description"},
		{`{"path":"e.go","start":1,"end":2,"description":"   "}`, "invalid_description"},
		{`{"path":"e.go","start":1,"end":2,"description":"` + strings.Repeat("x", 401) + `"}`, "invalid_description"},
		{`{"path":"e.go","start":1,"end":2,"priority":1001}`, "invalid_priority"},
		{`{"path":"e.go","start":1,"end":2,"priority":0}`, "invalid_priority"},
		{`{"path":"e.go","start":1,"end":2,"priority":"high"}`, "invalid_priority"},
		{`{"path":"e.go","start":1,"end":2,"priority":2.5}`, "invalid_priority"},
		{`{"path":"e.go","start":1,"end":2,"priority":{}}`, "invalid_priority"},
		// Several faults on one item: the first in the order path, start, end, description, priority.
		{`{"path":3,"start":"x","priority":1001}`, "invalid_field"},
		{`{"path":"e.go","start":"x","description":5,"priority":1001}`, "invalid_range"},
		{`{"path":"e.go","start":1,"end":2,"description":5,"priority":1001}`, "invalid_description"},
		// What the data refuses.
		{`{"path":"e.go","start":1}`, "missing_fields"},
		{`{"start":1,"end":2}`, "missing_fields"},
		{`{}`, "missing_fields"},
		{`{"path":"e.go","start":20,"end":21}`, "range_outside_file"},
		{`{"path":"none.go","start":1,"end":2}`, "not_found"},
		{`{"path":"../out.go","start":1,"end":2}`, "path_outside_workspace"},
	} {
		task := fmt.Sprintf("T-60-%d", index)
		want := "{\"gen\":1}\nsaved: #1 failed\nitem 2 failed (" + tc.code + "): "
		if got := f.call(`{"action":"read","task":"` + task + `","items":[` + good + `,` + tc.item + `]}`); !strings.HasPrefix(got, want) {
			t.Errorf("item %s after a good one answered:\n%s\nwant prefix %q", tc.item, got, want)
		}
		// In front, the bad item still takes its own place.
		want = "{\"gen\":1}\nsaved: failed #1\nitem 1 failed (" + tc.code + "): "
		if got := f.call(`{"action":"read","task":"` + task + `-b","items":[` + tc.item + `,` + good + `]}`); !strings.HasPrefix(got, want) {
			t.Errorf("item %s before a good one answered:\n%s\nwant prefix %q", tc.item, got, want)
		}
		// The good item was written, once, whatever the other did.
		if got := f.call(`{"action":"list","task":"` + task + `"}`); got != ccV2(1, "#1 p6 e.go:1-1  good\n") {
			t.Errorf("task after item %s:\n%s", tc.item, got)
		}
	}
}

// A null field is as if it were left out; a key the item does not take is ignored and named.
func TestCodeContextItemNullAndUnknownKeys(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("e.go", numbered("e", 10))
	got := f.call(`{"action":"read","task":"T-61","items":[{"path":"e.go","start":1,"end":2,"description":null,"priority":null}]}`)
	if !strings.HasPrefix(got, "{\"gen\":1}\nsaved #1 (no description)\n=== e.go lines 1-2 ===\n#1 p6 lines 1-2  (no description)\n") {
		t.Errorf("null description and priority were not left out:\n%s", got)
	}
	got = f.call(`{"action":"read","task":"T-61","items":[{"path":"e.go","start":3,"end":4,"description":"d","bogus":1,"id":9}]}`)
	if !strings.Contains(got, `"ignored":["items[0].bogus","items[0].id"]`) || !strings.Contains(got, "saved: #2\n") {
		t.Errorf("unknown keys of an item were not ignored and named:\n%s", got)
	}
	// An id of a read item is not read, so it cannot fail the item.
	got = f.call(`{"action":"read","task":"T-61","items":[{"path":"e.go","start":5,"end":6,"description":"d","id":"zz"},{"path":"e.go","start":7,"end":8,"description":"d"}]}`)
	if !strings.Contains(got, "saved: #3 #4\n") || !strings.Contains(got, `"items[0].id"`) {
		t.Errorf("the id of a read item failed it:\n%s", got)
	}
	// The fields read and update had at the top level are ignored there, and read needs items.
	got = f.call(`{"action":"read","task":"T-61","path":"e.go","start":9,"end":10,"items":[{"path":"e.go","start":9,"end":9,"description":"nine"}]}`)
	for _, key := range []string{`"path"`, `"start"`, `"end"`} {
		if !strings.Contains(got, key) || !strings.Contains(strings.SplitN(got, "\n", 2)[0], `"ignored"`) {
			t.Errorf("top-level %s of a read was not named as ignored:\n%s", key, got)
		}
	}
	if !strings.Contains(got, "saved: #5\n") {
		t.Errorf("the item next to ignored top-level fields was not saved:\n%s", got)
	}
	if got := f.call(`{"action":"read","task":"T-61","path":"e.go","start":9,"end":10}`); ccCode(t, got) != "missing_fields" || !strings.Contains(got, "read needs items") {
		t.Errorf("a read without items answered:\n%s", got)
	}
}

// Update items fail alone too, and an item without an id takes the single ids of the call.
func TestCodeContextUpdateItemErrorsFailAlone(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("u.go", numbered("u", 10))
	f.call(`{"action":"read","task":"T-62","items":[
		{"path":"u.go","start":1,"end":2,"description":"one"},
		{"path":"u.go","start":3,"end":4,"description":"two"}]}`)
	got := f.call(`{"action":"update","task":"T-62","items":[
		{"id":1,"description":"one, described"},
		{"id":"zz","description":"x"},
		{"id":1,"priority":1001},
		{"id":2,"start":0},
		{"id":0},
		"x",
		{"id":-3},
		{"id":2,"description":7},
		{"id":99,"description":"none"},
		{"id":2,"priority":1}]}`)
	want := ccV2(2, "saved: #1 failed failed failed failed failed failed failed failed #2\n"+
		"item 2 failed (invalid_id): id must be a whole number from 1\n"+
		"item 3 failed (invalid_priority): priority must be 1 to 1000\n"+
		"item 4 failed (invalid_range): start must be a whole number from 1\n"+
		"item 5 failed (invalid_id): id must be a whole number from 1\n"+
		"item 6 failed (invalid_item): item must be a JSON object\n"+
		"item 7 failed (invalid_id): id must be a whole number from 1\n"+
		"item 8 failed (invalid_description): description must be a string\n"+
		"item 9 failed (entry_not_found): task T-62 has no entry 99\n")
	if got != want {
		t.Errorf("update with bad items answered:\n%s\nwant:\n%s", got, want)
	}
	if got := f.call(`{"action":"list","task":"T-62"}`); got != ccV2(2, "#2 p1 u.go:3-4  two\n#1 p6 u.go:1-2  one, described\n") {
		t.Errorf("the good items were not saved, or a bad one was:\n%s", got)
	}
	// An item without an id takes the one id of ids; one with its own keeps it.
	got = f.call(`{"action":"update","task":"T-62","ids":[1],"items":[{"description":"by ids"},{"id":2,"description":"by item"},{"id":"zz"}]}`)
	if !strings.HasPrefix(got, "{\"gen\":3}\nsaved: #1 #2 failed\n") {
		t.Errorf("update by ids answered:\n%s", got)
	}
	if got := f.call(`{"action":"list","task":"T-62"}`); got != ccV2(3, "#2 p1 u.go:3-4  by item\n#1 p6 u.go:1-2  by ids\n") {
		t.Errorf("update by ids saved:\n%s", got)
	}
}

// When every item fails nothing is written: not the other items, not the task description, and
// the task need not exist.
func TestCodeContextEveryItemFailingWritesNothing(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("e.go", numbered("e", 3))
	got := f.call(`{"action":"read","task":"T-63","task_description":"never","items":[{"path":"e.go","start":"x","end":1},"x",{"path":"e.go","start":9,"end":9}]}`)
	if ccCode(t, got) != "all_items_failed" ||
		!strings.Contains(got, "item 1 (invalid_range): start must be a whole number from 1\n") ||
		!strings.Contains(got, "item 2 (invalid_item): item must be a JSON object\n") ||
		!strings.Contains(got, "item 3 (range_outside_file): e.go has 3 lines; the range is 9-9\n") {
		t.Errorf("a batch with every item failing answered:\n%s", got)
	}
	if got := f.call(`{}`); got != "{}\n" {
		t.Errorf("a call whose every item failed wrote a task:\n%s", got)
	}
	// One item failing alone is that item's own error.
	if got := f.call(`{"action":"read","task":"T-63","items":["x"]}`); ccCode(t, got) != "invalid_item" {
		t.Errorf("a single bad item answered:\n%s", got)
	}
}

// The model sees the schema of the items and of list's filters; the catalog validates a call
// against the same schema without the items' schema, so an item is checked on its own.
func TestCodeContextSchemaShapeAndValidationSchema(t *testing.T) {
	tool, err := NewCodeContextTool(codeContextTestSettings(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	decode := func(raw []byte) map[string]any {
		t.Helper()
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		return schema
	}
	shown := decode(tool.Definition.InputSchema)
	properties := shown["properties"].(map[string]any)
	for _, key := range []string{"path", "start", "end", "description", "priority", "query"} {
		if _, has := properties[key]; has {
			t.Errorf("the schema still has the top-level property %s", key)
		}
	}
	for _, key := range []string{"action", "task", "task_description", "ids", "filters", "items"} {
		if _, has := properties[key]; !has {
			t.Errorf("the schema lacks the property %s", key)
		}
	}
	if actions, _ := json.Marshal(properties["action"].(map[string]any)["enum"]); string(actions) != `["read","update","drop","get","list","clear"]` {
		t.Errorf("actions = %s", actions)
	}
	items := properties["items"].(map[string]any)["items"].(map[string]any)
	itemProperties := items["properties"].(map[string]any)
	for _, key := range []string{"id", "path", "start", "end", "description", "priority"} {
		if _, has := itemProperties[key]; !has {
			t.Errorf("the schema of the items lacks %s", key)
		}
	}
	if _, closed := items["additionalProperties"]; closed {
		t.Error("the schema of the items refuses unknown keys")
	}
	if shown["additionalProperties"] != false {
		t.Error("the call's schema does not list its own keys")
	}

	validation, err := codeContextValidationSchema()
	if err != nil {
		t.Fatal(err)
	}
	derived := decode(validation)
	derivedItems := derived["properties"].(map[string]any)["items"].(map[string]any)
	if _, has := derivedItems["items"]; has || derivedItems["type"] != "array" || derivedItems["minItems"] == nil {
		t.Errorf("the validation schema of items = %v, want the array without the schema of its items", derivedItems)
	}
	// Everything else is the schema the model sees.
	delete(shown["properties"].(map[string]any)["items"].(map[string]any), "items")
	if !reflect.DeepEqual(derived, shown) {
		t.Errorf("the validation schema differs from the shown one beyond the items:\n%v\n%v", derived, shown)
	}
}
