package native

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// normalizeProbe runs a tool's real normalizer and schema through a catalog whose executor only
// records the arguments it receives, so a call reaches the tool exactly as normalized.
type normalizeProbe struct {
	catalog *tools.Catalog
	name    string
	got     map[string]any
	ran     bool
}

func newNormalizeProbe(t *testing.T, tool tools.Tool) *normalizeProbe {
	t.Helper()
	probe := &normalizeProbe{name: tool.Definition.Name}
	tool.ExecuteOutput = nil
	tool.Delegate, tool.DelegateRuns = nil, nil
	tool.Refused = nil
	tool.ExecuteResult = func(_ context.Context, arguments map[string]any, _ tools.ExecutionContext) (tools.Result, error) {
		probe.got, probe.ran = arguments, true
		return tools.Result{Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	probe.catalog = catalog
	return probe
}

// call returns the arguments the executor saw, or nil when the schema refused the call.
func (p *normalizeProbe) call(t *testing.T, arguments string) map[string]any {
	t.Helper()
	p.got, p.ran = nil, false
	encoded, err := json.Marshal(map[string]any{"type": "function_call", "call_id": "c1", "name": p.name, "arguments": arguments})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.catalog.ExecuteFunctionCall(context.Background(), encoded, tools.ExecutionContext{}); err != nil {
		t.Fatal(err)
	}
	if !p.ran {
		return nil
	}
	return p.got
}

// accepted checks the executor ran and saw the given values for the listed keys (compared as JSON).
func (p *normalizeProbe) accepted(t *testing.T, arguments string, want map[string]any) {
	t.Helper()
	got := p.call(t, arguments)
	if got == nil {
		t.Fatalf("%s %s: refused by the schema, want accepted", p.name, arguments)
	}
	for key, value := range want {
		if actual, has := got[key]; value == nil {
			if has {
				t.Fatalf("%s %s: %s = %#v, want absent", p.name, arguments, key, actual)
			}
			continue
		} else if !has || canonicalJSON(t, actual) != canonicalJSON(t, value) {
			t.Fatalf("%s %s: %s = %#v, want %#v (all %#v)", p.name, arguments, key, actual, value, got)
		}
	}
}

func (p *normalizeProbe) refused(t *testing.T, arguments string) {
	t.Helper()
	if got := p.call(t, arguments); got != nil {
		t.Fatalf("%s %s: accepted as %#v, want refused by the schema", p.name, arguments, got)
	}
}

func canonicalJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestNormalizeLSPArguments(t *testing.T) {
	tool, err := NewLSPTool(sessionfs.NativeLSPSettings{})
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"operation":"hover","path":"a.go","line":1,"column":2}`, map[string]any{"action": "hover", "operation": nil})
	probe.accepted(t, `{"op":"definition","path":"a.go","line":"1","column":"10"}`, map[string]any{"action": "definition", "op": nil, "line": 1, "column": 10})
	probe.accepted(t, `{"action":"Type-Definition","path":"a.go","line":1,"symbol":"x"}`, map[string]any{"action": "type_definition"})
	probe.accepted(t, `{"action":"Type Definition","path":"a.go"}`, map[string]any{"action": "type_definition"})
	probe.accepted(t, `{"action":" Workspace-Symbols ","path":"a.go"}`, map[string]any{"action": "workspace_symbols"})
	probe.accepted(t, `{"action":"hover","op":"HOVER","path":"a.go"}`, map[string]any{"action": "hover", "op": nil})
	probe.accepted(t, `{"action":"hover","op":"references","path":"a.go"}`, map[string]any{"op": nil})
	probe.refused(t, `{"action":"hover","path":"a.go","line":"0"}`)
	probe.refused(t, `{"action":"hover","path":"a.go","column":"-1"}`)
	probe.refused(t, `{"action":"hover","path":"a.go","line":"1.5"}`)
	probe.refused(t, `{"action":"hover","path":"a.go","line":"abc"}`)
	probe.refused(t, `{"action":"nothing","path":"a.go"}`)
}

func TestNormalizeProfileActionArguments(t *testing.T) {
	tool, err := NewProfileActionTool(sessionfs.ExtensionProfileActionSettings{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"operation":"reset","path":"dev/a"}`, map[string]any{"action": "reset", "operation": nil})
	probe.accepted(t, `{"op":"compact","path":"dev/a"}`, map[string]any{"action": "compact", "op": nil})
	probe.accepted(t, `{"action":" COMPACT ","path":"dev/a"}`, map[string]any{"action": "compact"})
	probe.accepted(t, `{"action":"compact","operation":"Compact","path":"dev/a"}`, map[string]any{"action": "compact", "operation": nil})
	probe.accepted(t, `{"action":"compact","operation":"reset","path":"dev/a"}`, map[string]any{"operation": nil})
	probe.accepted(t, `{"action":"compact","op":"reset","path":"dev/a"}`, map[string]any{"op": nil})
	probe.refused(t, `{"action":"bogus","path":"dev/a"}`)
}

func TestNormalizeTranscriptsArguments(t *testing.T) {
	tool, err := NewTranscriptsTool(sessionfs.NativeTranscriptsSettings{}, TranscriptFiles{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"status":"timed-out"}`, map[string]any{"status": "timed_out"})
	probe.accepted(t, `{"status":"TIMED OUT"}`, map[string]any{"status": "timed_out"})
	probe.accepted(t, `{"status":" Running "}`, map[string]any{"status": "running"})
	probe.accepted(t, `{"limit":"2"}`, map[string]any{"limit": 2})
	probe.accepted(t, `{"limit":"0"}`, map[string]any{"limit": 1})
	probe.accepted(t, `{"limit":"-5"}`, map[string]any{"limit": 1})
	probe.accepted(t, `{"limit":-5}`, map[string]any{"limit": 1})
	probe.refused(t, `{"limit":"abc"}`)
	probe.refused(t, `{"limit":"1.5"}`)
	probe.refused(t, `{"status":"nope"}`)
}

func TestNormalizeTranscriptArguments(t *testing.T) {
	tool, err := NewTranscriptTool(sessionfs.NativeTranscriptSettings{}, TranscriptFiles{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"source":"BACKUP","role":"TOOL","part":"RESULT"}`, map[string]any{"source": "backup", "role": "tool", "part": "result"})
	probe.accepted(t, `{"source":" Messages "}`, map[string]any{"source": "messages"})
	probe.accepted(t, `{"context":"2"}`, map[string]any{"context": 2})
	probe.accepted(t, `{"context":"-1"}`, map[string]any{"context": 0})
	probe.accepted(t, `{"context":-3}`, map[string]any{"context": 0})
	probe.refused(t, `{"context":"abc"}`)
	probe.refused(t, `{"context":"1.5"}`)
	probe.refused(t, `{"part":"nope"}`)
}

func TestNormalizeProfileInfoArguments(t *testing.T) {
	tool, err := NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{}, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"profile":" dev/coder "}`, map[string]any{"profile": "dev/coder"})
	probe.accepted(t, `{"profile":"   "}`, map[string]any{"profile": ""})
	probe.refused(t, `{"profile":3}`)
	probe.refused(t, `{"profile":null}`)
}

// waitMsProbes runs the shared wait_ms rules against one tool: a decimal string is read as an
// integer, a negative one becomes 0, and a non-integer is left for the schema. The removed
// block_ms is no alias: sent alone or beside wait_ms, the schema refuses it.
func waitMsProbes(t *testing.T, tool tools.Tool, base string) {
	t.Helper()
	probe := newNormalizeProbe(t, tool)
	with := func(fields string) string { return strings.Replace(base, "}", ","+fields+"}", 1) }
	probe.accepted(t, with(`"wait_ms":"250"`), map[string]any{"wait_ms": 250})
	probe.accepted(t, with(`"wait_ms":250`), map[string]any{"wait_ms": 250})
	probe.accepted(t, with(`"wait_ms":"-5"`), map[string]any{"wait_ms": 0})
	probe.accepted(t, with(`"wait_ms":-5`), map[string]any{"wait_ms": 0})
	probe.refused(t, with(`"wait_ms":"abc"`))
	probe.refused(t, with(`"wait_ms":"1.5"`))
	probe.refused(t, with(`"wait_ms":1.5`))
	probe.accepted(t, with(`"block_ms":50`), map[string]any{"block_ms": nil})
	probe.accepted(t, with(`"wait_ms":50,"block_ms":50`), map[string]any{"block_ms": nil})
	probe.accepted(t, with(`"wait_ms":50,"block_ms":100`), map[string]any{"block_ms": nil})
	if schema := string(tool.Definition.InputSchema); !strings.Contains(schema, `"wait_ms"`) || strings.Contains(schema, `"block_ms"`) {
		t.Fatalf("%s schema must take wait_ms only: %s", tool.Definition.Name, schema)
	}
}

func TestNormalizeWaitMsOnStartAndAsyncTools(t *testing.T) {
	t.Run("exec", func(t *testing.T) {
		tool, err := NewExecTool(sessionfs.NativeExecSettings{}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		waitMsProbes(t, tool, `{"code":"echo hi","lang":"bash"}`)
	})
	t.Run("tool_smith", func(t *testing.T) {
		tool, err := NewToolSmithTool(sessionfs.NativeToolSmithSettings{}, "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		waitMsProbes(t, tool, `{"code":"return 1;"}`)
	})
	t.Run("subagent", func(t *testing.T) {
		tool, err := NewSubagentTool(subagentSettings(agentNamed("explore")), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		waitMsProbes(t, tool, `{"task":"look"}`)
	})
	t.Run("profile_message", func(t *testing.T) {
		tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, &fakeMessenger{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		waitMsProbes(t, tool, `{"profile":"dev/reviewer","message":"hi"}`)
	})
	t.Run("async", func(t *testing.T) {
		tool, _, _ := newAsyncToolFixture(t)
		waitMsProbes(t, tool, `{"action":"wait"}`)
	})
}

// The normalizers copy the map they are given: the arguments the hooks and the log hold are
// the ones the model sent.
func TestNormalizersDoNotMutateTheirInput(t *testing.T) {
	cases := map[string]struct {
		normalize func(map[string]any) map[string]any
		input     func() map[string]any
	}{
		"lsp": {normalizeLSPArguments, func() map[string]any {
			return map[string]any{"op": "Type-Definition", "path": "a.go", "line": "1"}
		}},
		"profile_action": {normalizeProfileActionArguments, func() map[string]any {
			return map[string]any{"operation": "COMPACT", "path": "dev/a"}
		}},
		"transcripts": {normalizeTranscriptsArguments, func() map[string]any {
			return map[string]any{"status": "TIMED OUT", "limit": "0"}
		}},
		"transcript": {normalizeTranscriptArguments, func() map[string]any {
			return map[string]any{"source": "BACKUP", "context": "-1"}
		}},
		"profile_info": {normalizeProfileInfoArguments, func() map[string]any {
			return map[string]any{"profile": " dev/coder "}
		}},
		"exec": {func(a map[string]any) map[string]any { return normalizeExecArguments(a, "bash") }, func() map[string]any {
			return map[string]any{"command": "ls", "wait_ms": "-5"}
		}},
		"tool_smith": {normalizeToolSmithArguments, func() map[string]any {
			return map[string]any{"code": "return 1;", "wait_ms": "-5"}
		}},
		"subagent": {normalizeSubagentArguments, func() map[string]any {
			return map[string]any{"task": "x", "agent": " a ", "tags": []any{" T "}, "wait_ms": "-5"}
		}},
		"profile_message": {normalizeProfileMessageArguments, func() map[string]any {
			return map[string]any{"profile": " dev/a ", "message": "hi", "wait_ms": "-5"}
		}},
		"records": {normalizeRecordsArguments, func() map[string]any {
			return map[string]any{"op": "GET", "ref": "note/1", "limit": "0"}
		}},
		"task": {normalizeTaskArguments, func() map[string]any {
			return map[string]any{"op": "list", "offset": "5", "limit": "0"}
		}},
		"task ops": {normalizeTaskArguments, func() map[string]any {
			return map[string]any{"ops": []any{map[string]any{"operation": "list", "offset": 2}}}
		}},
		"task items": {normalizeTaskArguments, func() map[string]any {
			return map[string]any{"items": []any{map[string]any{"operation": "list"}}, "ops": []any{map[string]any{"operation": "list"}}}
		}},
		"code_context": {normalizeCodeContextArguments, func() map[string]any {
			return map[string]any{"op": "update", "task": "T-1", "id": 1, "start": "2"}
		}},
		"async": {normalizeAsyncArguments, func() map[string]any {
			return map[string]any{"id": " job ", "state": "TIMED OUT"}
		}},
		"async wait_ms": {normalizeAsyncArguments, func() map[string]any {
			return map[string]any{"action": "wait", "wait_ms": "-5"}
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			input, before := tc.input(), tc.input()
			got := tc.normalize(input)
			if !reflect.DeepEqual(input, before) {
				t.Fatalf("input mutated: %#v, was %#v", input, before)
			}
			if reflect.DeepEqual(got, before) {
				t.Fatalf("normalizer changed nothing: %#v", got)
			}
		})
	}
}

// toolMeta runs arguments through a real tool's catalog (normalizer, schema and executor) and
// answers the result's meta (not OK when the schema refused the call).
func toolMeta(t *testing.T, tool tools.Tool, execution tools.ExecutionContext, arguments string) *tools.ToolMeta {
	t.Helper()
	_, meta := toolCall(t, tool, execution, arguments)
	return meta
}

func toolCall(t *testing.T, tool tools.Tool, execution tools.ExecutionContext, arguments string) (string, *tools.ToolMeta) {
	t.Helper()
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	return catalogCall(t, catalog, tool.Definition.Name, execution, arguments)
}

// catalogCall runs one call of the named tool through catalog and answers the output text and meta.
func catalogCall(t *testing.T, catalog *tools.Catalog, name string, execution tools.ExecutionContext, arguments string) (string, *tools.ToolMeta) {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"type": "function_call", "call_id": "c1", "name": name, "arguments": arguments})
	if err != nil {
		t.Fatal(err)
	}
	execution.CallID = "c1"
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), encoded, execution)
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

func TestNormalizeRecordsArguments(t *testing.T) {
	tool, err := NewRecordsTool(recordsTestSettings(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"op":"list","type":"note"}`, map[string]any{"action": "list", "op": nil})
	probe.accepted(t, `{"operation":" GET ","type":"note","ref":"note/1"}`, map[string]any{"action": "get", "operation": nil})
	probe.accepted(t, `{"action":"get","operation":"Get","type":"note","ref":"note/1"}`, map[string]any{"action": "get", "operation": nil})
	probe.accepted(t, `{"action":"get","op":"delete","type":"note","ref":"note/1"}`, map[string]any{"op": nil})
	// I6: the type of a ref-based call comes from the ref; a type that was sent is kept.
	probe.accepted(t, `{"action":"get","ref":"note/1"}`, map[string]any{"type": "note"})
	probe.accepted(t, `{"action":"delete","ref":"note/1"}`, map[string]any{"type": "note"})
	probe.accepted(t, `{"action":"get","type":"task","ref":"note/1"}`, map[string]any{"type": "task"})
	probe.accepted(t, `{"action":"get","ref":"plain"}`, map[string]any{"type": nil})
	probe.refused(t, `{"action":"get","type":"","ref":"note/1"}`)
	probe.accepted(t, `{"action":"list","type":"note","order":"OLDEST"}`, map[string]any{"order": "oldest"})
	probe.accepted(t, `{"action":"list","type":"note","limit":"2"}`, map[string]any{"limit": 2})
	probe.accepted(t, `{"action":"list","type":"note","limit":"0"}`, map[string]any{"limit": 1})
	probe.refused(t, `{"action":"list","type":"note","limit":"many"}`)
	probe.refused(t, `{"action":"nothing","type":"note"}`)

	// The derived type reaches the store: a get by ref alone finds the record.
	out, created := toolCall(t, tool, tools.ExecutionContext{}, `{"op":"create","type":"note","data":{"a":1}}`)
	ref := regexp.MustCompile(`note/[^\s"]+`).FindString(out)
	if created == nil || !created.OK || ref == "" {
		t.Fatalf("create meta = %+v, output:\n%s", created, out)
	}
	if out, meta := toolCall(t, tool, tools.ExecutionContext{}, `{"action":"get","ref":"`+ref+`"}`); meta == nil || !meta.OK {
		t.Fatalf("get by ref alone meta = %+v, output:\n%s", meta, out)
	}
	if meta := toolMeta(t, tool, tools.ExecutionContext{}, `{"action":"get","type":"task","ref":"`+ref+`"}`); meta == nil || meta.OK {
		t.Fatalf("get with a type the ref does not have: meta = %+v", meta)
	}
}

func TestNormalizeTaskArguments(t *testing.T) {
	tool, err := NewTaskTool(taskTestSettings(filepath.Join(t.TempDir(), "tasks")), nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"op":"list"}`, map[string]any{"action": "list", "op": nil})
	probe.accepted(t, `{"operation":"get","id":"1"}`, map[string]any{"action": "get", "operation": nil, "id": "T-001"})
	// A conflicting alias is not merged; the catalog ignores it and the canonical key wins.
	probe.accepted(t, `{"action":"list","op":"get"}`, map[string]any{"action": "list", "op": nil})
	// I5: ops is items, and each item is normalized like a flat call.
	for _, key := range []string{"items", "ops"} {
		probe.accepted(t, `{"`+key+`":[{"op":"list","offset":2},{"operation":"get","id":"1"}]}`, map[string]any{"ops": nil, "action": nil, "items": []any{
			map[string]any{"action": "list", "cursor": "2"},
			map[string]any{"action": "get", "id": "T-001"},
		}})
	}
	probe.accepted(t, `{"items":[{"action":"list"}],"ops":[{"action":"list"}]}`, map[string]any{"ops": nil, "items": []any{map[string]any{"action": "list"}}})
	probe.accepted(t, `{"items":[{"action":"list"}],"ops":[{"action":"get","id":"1"}]}`, map[string]any{"ops": nil})
	probe.refused(t, `{"items":"x"}`)
	// data_ext is a patch field: with an id the call is an update; filter is left as sent for
	// the list to judge; a removed key is dropped by the catalog and a call that had only it is a get.
	probe.accepted(t, `{"id":"1","data_ext":{"a":1}}`, map[string]any{"action": "update", "id": "T-001"})
	probe.accepted(t, `{"id":"1","data_ext":{}}`, map[string]any{"action": "update", "id": "T-001"})
	probe.accepted(t, `{"title":"x","data_ext":{"a":1}}`, map[string]any{"action": "add"})
	probe.accepted(t, `{"filter":[" A ",""]}`, map[string]any{"action": "list", "filter": []any{" A ", ""}})
	probe.accepted(t, `{"action":"list","q":" A ","tag":" B "}`, map[string]any{"q": nil, "tag": nil})
	probe.accepted(t, `{"id":"1","documents":["a"]}`, map[string]any{"action": "get", "documents": nil})
	// I2: offset becomes the page cursor.
	probe.accepted(t, `{"action":"list","offset":5}`, map[string]any{"cursor": "5", "offset": nil})
	probe.accepted(t, `{"action":"list","offset":"5"}`, map[string]any{"cursor": "5", "offset": nil})
	probe.accepted(t, `{"action":"list","offset":-4}`, map[string]any{"cursor": "0", "offset": nil})
	probe.accepted(t, `{"action":"list","offset":3,"cursor":" 3 "}`, map[string]any{"cursor": "3", "offset": nil})
	probe.accepted(t, `{"action":"list","offset":3,"cursor":"4"}`, map[string]any{"offset": nil})
	probe.accepted(t, `{"action":"list","offset":"x"}`, map[string]any{"offset": nil})
	probe.accepted(t, `{"action":"list","offset":1.5}`, map[string]any{"offset": nil})
	probe.accepted(t, `{"action":"list","limit":"3"}`, map[string]any{"limit": 3})
	probe.accepted(t, `{"action":"list","limit":"0"}`, map[string]any{"limit": 1})
	probe.refused(t, `{"action":"list","cursor":""}`)

	for _, cursor := range []string{"abc", "-1", "1.5", "+2"} {
		meta := toolMeta(t, tool, tools.ExecutionContext{}, `{"action":"list","cursor":"`+cursor+`"}`)
		if meta == nil || meta.OK || meta.Code != "invalid_list" || meta.Status != tools.StatusInvalidInput {
			t.Fatalf("cursor %q: meta = %+v", cursor, meta)
		}
	}
	if meta := toolMeta(t, tool, tools.ExecutionContext{}, `{"action":"list","offset":"2"}`); meta == nil || !meta.OK {
		t.Fatalf("list by offset meta = %+v", meta)
	}
	// A batch runs the same under items and ops.
	for _, key := range []string{"items", "ops"} {
		out, meta := toolCall(t, tool, tools.ExecutionContext{}, `{"`+key+`":[{"title":"by `+key+`"},{"action":"list"}]}`)
		if meta == nil || !meta.OK || !strings.Contains(out, "by "+key) {
			t.Fatalf("batch by %s: meta = %+v, output:\n%s", key, meta, out)
		}
	}
}

func TestNormalizeCodeContextArguments(t *testing.T) {
	root, tool, _ := newCodeContextResultTestEnv(t, nil)
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"op":"list","task":"T-1"}`, map[string]any{"action": "list", "op": nil})
	probe.accepted(t, `{"operation":"GET","task":"T-1","ids":1}`, map[string]any{"action": "get", "operation": nil, "ids": []any{1}})
	probe.refused(t, `{"op":"get","ids":1}`)
	probe.accepted(t, `{"action":"get","op":"drop","task":"T-1"}`, map[string]any{"action": "get", "op": nil})
	// I4: one id, as id or as a scalar ids, is ids.
	probe.accepted(t, `{"action":"drop","task":"T-1","id":2}`, map[string]any{"ids": []any{2}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":"2"}`, map[string]any{"ids": []any{"2"}, "id": nil})
	probe.accepted(t, `{"action":"update","task":"T-1","id":2,"items":[{"description":"d"}]}`, map[string]any{"ids": []any{2}, "id": nil})
	probe.accepted(t, `{"action":"list","task":"T-1","id":2}`, map[string]any{"ids": []any{2}, "id": nil})
	probe.accepted(t, `{"action":"list","task":"T-1","items":[{"id":2},{"id":"4"}]}`, map[string]any{"ids": []any{2, 4}, "items": nil})
	probe.accepted(t, `{"action":"list","task":"T-1","filters":"Glob"}`, map[string]any{"filters": []any{"Glob"}})
	probe.accepted(t, `{"action":"get","task":"T-1","ids":"1 - 5"}`, map[string]any{"ids": []any{"1-5"}})
	probe.accepted(t, `{"action":"get","task":"T-1","id":1,"ids":[1]}`, map[string]any{"ids": []any{1}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":1,"ids":"1"}`, map[string]any{"ids": []any{"1"}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":"1 - 3","ids":"1-3"}`, map[string]any{"ids": []any{"1-3"}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":"1-3","ids":["1-4"]}`, map[string]any{"id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":1,"ids":[2]}`, map[string]any{"id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":1,"ids":[1,2]}`, map[string]any{"id": nil})
	probe.accepted(t, `{"action":"read","task":"T-1","id":1,"items":[{"path":"a","start":1,"end":1}]}`, map[string]any{"id": nil})
	// I9: whole numbers as text, without clamping.
	probe.accepted(t, `{"action":"read","task":"T-1","items":[{"path":"a","start":"1","end":"3","priority":"2"}]}`, map[string]any{"items": []any{map[string]any{"path": "a", "start": 1, "end": 3, "priority": 2}}})
	probe.accepted(t, `{"action":"update","task":"T-1","items":[{"id":"2","start":"1","end":"4","priority":"5"}]}`, map[string]any{"items": []any{map[string]any{"id": 2, "start": 1, "end": 4, "priority": 5}}})
	// The schema does not look into the items: a bad number is reported on its item when the call
	// runs (TestCodeContextItemErrorsFailAlone), the text it is not a number is left as it is.
	probe.accepted(t, `{"action":"read","task":"T-1","items":[{"path":"a","start":"0","end":"3"}]}`, map[string]any{"items": []any{map[string]any{"path": "a", "start": 0, "end": 3}}})
	probe.accepted(t, `{"action":"read","task":"T-1","items":[{"path":"a","start":"one","end":"3"}]}`, map[string]any{"items": []any{map[string]any{"path": "a", "start": "one", "end": 3}}})

	writeTestWorkspaceFile(t, root, "a.go", "one\ntwo\nthree\n")
	run := func(arguments string) *tools.ToolMeta {
		t.Helper()
		return toolMeta(t, tool, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00executor"}, arguments)
	}
	for _, line := range []string{"1", "2"} {
		if meta := run(`{"action":"read","task":"T-1","items":[{"path":"a.go","start":` + line + `,"end":` + line + `,"description":"line ` + line + `"}]}`); meta == nil || !meta.OK {
			t.Fatalf("read line %s meta = %+v", line, meta)
		}
	}
	for _, arguments := range []string{
		`{"action":"update","task":"T-1","ids":1,"items":[{"description":"by scalar ids"}]}`,
		`{"action":"update","task":"T-1","ids":[1],"items":[{"description":"by one ids"}]}`,
		`{"action":"update","task":"T-1","items":[{"id":1,"description":"by id"}]}`,
		`{"action":"update","task":"T-1","items":[{"id":2,"description":"by item id"}]}`,
	} {
		if meta := run(arguments); meta == nil || !meta.OK {
			t.Fatalf("%s: meta = %+v", arguments, meta)
		}
	}
	for _, arguments := range []string{
		`{"action":"update","task":"T-1","ids":[1,2],"items":[{"description":"two"}]}`,
		`{"action":"update","task":"T-1","ids":"1-3","items":[{"description":"range"}]}`,
	} {
		if meta := run(arguments); meta == nil || meta.OK || meta.Code != "invalid_id" {
			t.Fatalf("%s: meta = %+v, want invalid_id", arguments, meta)
		}
	}
}

func TestNormalizeAsyncArguments(t *testing.T) {
	tool, host, _ := newAsyncToolFixture(t)
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"op":"list"}`, map[string]any{"action": "list", "op": nil})
	probe.accepted(t, `{"operation":"Kill","id":"h1"}`, map[string]any{"action": "stop", "operation": nil, "ids": []any{"h1"}})
	probe.accepted(t, `{"action":"list","op":"wait"}`, map[string]any{"action": "list", "op": nil})
	probe.accepted(t, `{"action":"list","state":"timed-out"}`, map[string]any{"state": "timed_out"})
	probe.accepted(t, `{"action":"list","state":"TIMED OUT"}`, map[string]any{"state": "timed_out"})
	probe.accepted(t, `{"action":"wait","wait_ms":"250"}`, map[string]any{"wait_ms": 250})
	probe.accepted(t, `{"action":"wait","wait_ms":"-1"}`, map[string]any{"wait_ms": 0})
	probe.accepted(t, `{"action":"list","limit":"5"}`, map[string]any{"limit": 5})
	probe.accepted(t, `{"action":"list","limit":"0"}`, map[string]any{"limit": 1})
	// A bare id asks for status, never a wait; I4 makes the one id ids.
	probe.accepted(t, `{"id":"job"}`, map[string]any{"action": "status", "ids": []any{"job"}, "id": nil})
	probe.accepted(t, `{"action":"wait","id":"h1"}`, map[string]any{"ids": []any{"h1"}, "id": nil})
	probe.accepted(t, `{"action":"wait","ids":"h1"}`, map[string]any{"ids": []any{"h1"}})
	probe.accepted(t, `{"ids":"h1"}`, map[string]any{"ids": []any{"h1"}, "action": nil})
	probe.accepted(t, `{"action":"status","id":"h1","ids":[" h1"]}`, map[string]any{"ids": []any{" h1"}, "id": nil})
	probe.accepted(t, `{"action":"status","id":"a","ids":["b"]}`, map[string]any{"id": nil})
	probe.accepted(t, `{"action":"status","id":"a","ids":["a","b"]}`, map[string]any{"id": nil})

	execution := tools.ExecutionContext{SessionKey: "s1"}
	for _, id := range []string{"h1", "h2", "h3"} {
		if err := host.Manager().Register(asyncmgr.Registration{ID: id, Owner: "s1", Kind: "fake"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, arguments := range []string{
		`{"action":"status","ids":"h1"}`,
		`{"action":"status","ids":["h1"]}`,
		`{"action":"status","id":"h1"}`,
		`{"id":"h1"}`,
		`{"action":"status","ids":["h1","h2"]}`,
		`{"action":"info","ids":["h2","h3","h2"]}`,
		`{"action":"stop","ids":"h1"}`,
		`{"action":"stop","ids":["h2"]}`,
		`{"action":"stop","id":"h3"}`,
		`{"action":"stop","ids":["h1","h2"]}`,
		`{"action":"kill","ids":["h2","h3","h2"]}`,
	} {
		if meta := toolMeta(t, tool, execution, arguments); meta == nil || !meta.OK {
			t.Fatalf("%s: meta = %+v", arguments, meta)
		}
	}
	for _, action := range []string{"status", "stop"} {
		invalid := []string{`[]`, `[""]`, `" "`, `["h1",""]`, `["h1"," "]`}
		for _, ids := range invalid {
			arguments := `{"action":"` + action + `","ids":` + ids + `}`
			meta := toolMeta(t, tool, execution, arguments)
			if meta == nil || meta.OK || meta.Code != "invalid_target" || meta.Status != tools.StatusInvalidInput {
				t.Fatalf("%s: meta = %+v, want invalid_target", arguments, meta)
			}
		}
	}
	if !strings.Contains(string(tool.Definition.InputSchema), `"ids"`) || strings.Contains(string(tool.Definition.InputSchema), `"id":`) {
		t.Fatalf("async schema must take ids only: %s", tool.Definition.InputSchema)
	}
}

// I5: runs, the old name of a load_tool batch, is items. Both resolve and run the same batch. No
// normalizer rewrites the call: the call parser reads both keys, for the judgments and for
// execution alike, so a call sending both runs its batch once when they agree and nothing when they
// differ, and is never judged as one batch and run as another.
func TestNormalizeLoadToolArguments(t *testing.T) {
	loadTool, err := NewLoadToolTool(newTestLazySet(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	if loadTool.NormalizeArguments != nil {
		t.Fatal("load_tool rewrites its arguments before the call parser reads them")
	}
	var published struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(loadTool.Definition.InputSchema, &published); err != nil {
		t.Fatal(err)
	}
	_, items := published.Properties["items"]
	_, runs := published.Properties["runs"]
	if items || runs {
		t.Fatalf("the published load_tool schema declares an old batch key: %s", loadTool.Definition.InputSchema)
	}

	f := newBatchFixture(t, 0, 16, sessionfs.HooksSettings{})
	call := func(arguments string) json.RawMessage {
		encoded, err := json.Marshal(map[string]string{"type": "function_call", "call_id": "outer-1", "name": "load_tool", "arguments": arguments})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	byItems, itemsBatch := f.catalog.ResolveCalls(call(`{"items":[{"run":"writer"},{"run":"peek"}]}`))
	byRuns, runsBatch := f.catalog.ResolveCalls(call(`{"runs":[{"run":"writer"},{"run":"peek"}]}`))
	if !itemsBatch || !runsBatch || len(byItems) != 2 || canonicalJSON(t, byItems) != canonicalJSON(t, byRuns) {
		t.Fatalf("ResolveCalls items = %s (%v), runs = %s (%v)", byItems, itemsBatch, byRuns, runsBatch)
	}
	alike := `{"items":[{"run":"writer"},{"run":"peek"}],"runs":[{"run":"writer","note":1},{"run":"peek"}]}`
	if both, batch := f.catalog.ResolveCalls(call(alike)); !batch || canonicalJSON(t, both) != canonicalJSON(t, byItems) {
		t.Fatalf("items and runs alike resolved as %s (%v), want the one batch", both, batch)
	}
	differ := `{"items":[{"run":"writer"}],"runs":[{"run":"peek"}]}`
	if calls, batch := f.catalog.ResolveCalls(call(differ)); batch || len(calls) != 1 || !bytes.Equal(calls[0], call(differ)) {
		t.Fatalf("a differing items and runs resolved as %s (%v), want the load_tool call itself", calls, batch)
	}
	for _, key := range []string{"items", "runs"} {
		_, output := callEnvelope(t, f.catalog, "load_tool", `{"`+key+`":[{"run":"writer"},{"run":"peek"}]}`, tools.ExecutionContext{})
		requireInOrder(t, outputText(t, output), "== 1 writer\nout-writer", "== 2 peek\nout-peek")
	}
	f.probe.started = nil
	_, output := callEnvelope(t, f.catalog, "load_tool", alike, tools.ExecutionContext{})
	requireInOrder(t, outputText(t, output), "== 1 writer\nout-writer", "== 2 peek\nout-peek")
	if got := strings.Join(f.probe.started, ","); got != "writer,peek" {
		t.Fatalf("items and runs alike ran %s, want the batch once", got)
	}
	f.probe.started = nil
	_, output = callEnvelope(t, f.catalog, "load_tool", differ, tools.ExecutionContext{})
	if code, _ := v2Error(t, outputText(t, output)); code != "invalid_input" || len(f.probe.started) != 0 {
		t.Fatalf("a differing items and runs = %s, ran %v", outputText(t, output), f.probe.started)
	}
}

// code_context reports, under v2 only, the keys a successful call accepted but did not read.
func TestCodeContextReportsIgnoredArguments(t *testing.T) {
	for arguments, want := range map[string][]string{
		`{}`: nil,
		// list takes a task and reads its ids and filters; a call without action and task lists tasks, which ids do not select.
		`{"action":"list","task":"T-1","filters":["x"]}`:            nil,
		`{"action":"list","task":"T-1","ids":[1]}`:                  nil,
		`{"filters":["x"]}`:                                         nil,
		`{"ids":[1]}`:                                               {"ids"},
		`{"task":"T-1","ids":[1],"filters":["a"]}`:                  nil,
		`{"action":"get","task":"T-1","ids":[1],"filters":["a"]}`:   {"filters"},
		`{"action":"drop","task":"T-1","ids":[1],"filters":["a"]}`:  {"filters"},
		`{"action":"clear","task":"T-1","ids":[1],"filters":["a"]}`: {"ids", "filters"},
		`{"action":"read","task":"T-1","ids":[1],"filters":"a","items":[{"path":"a","start":1,"end":2}]}`: {"ids", "filters"},
		// An item key the item does not take is reported with its place; read takes no id.
		`{"action":"read","task":"T-1","items":[{"path":"a","start":1,"end":1,"id":3,"x":1},{"path":"c","end":2,"z":2,"y":1}]}`: {"items[0].id", "items[0].x", "items[1].y", "items[1].z"},
		`{"action":"update","task":"T-1","items":[{"id":3,"description":"d","x":1}]}`:                                           {"items[0].x"},
		`{"action":"read","task":"T-1","items":["x"]}`:                                                                          nil,
		// ids of update are the default id of the items without one.
		`{"action":"update","task":"T-1","ids":[1],"items":[{"id":2,"description":"x"}],"filters":["f"]}`: {"ids", "filters"},
		`{"action":"update","task":"T-1","ids":[1],"items":[{"description":"x"},{"id":3}]}`:               nil,
	} {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
			t.Fatal(err)
		}
		if got := codeContextIgnoredArguments(normalizeCodeContextArguments(decoded)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: ignored = %q, want %q", arguments, got, want)
		}
	}

	root, tool, _ := newCodeContextResultTestEnv(t, nil)
	writeTestWorkspaceFile(t, root, "a.go", "one\ntwo\nthree\n")
	execution := tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00executor"}
	head := func(output string) string {
		line, _, _ := strings.Cut(output, "\n")
		return line
	}
	out, meta := toolCall(t, tool, execution, `{"action":"read","task":"T-1","path":"zz.go","items":[{"path":"a.go","start":1,"end":1,"description":"one"}]}`)
	if meta == nil || !meta.OK || !strings.Contains(head(out), `"ignored":["path"]`) {
		t.Fatalf("v2 read with items over path: meta = %+v, output:\n%s", meta, out)
	}
	out, meta = toolCall(t, tool, execution, `{"action":"list","task":"T-1","path":"a.go","start":"2"}`)
	if meta == nil || !meta.OK || !strings.Contains(head(out), `"ignored":["path","start"]`) || strings.Count(out, `"ignored"`) != 1 {
		t.Fatalf("v2 list with path and start: meta = %+v, output:\n%s", meta, out)
	}
	v2List, _ := toolCall(t, tool, execution, `{"action":"list","task":"T-1"}`)
	if strings.Contains(v2List, "ignored") {
		t.Fatalf("v2 list without ignored keys reports some:\n%s", v2List)
	}
	out, meta = toolCall(t, tool, execution, `{"action":"list","task":"T-1","task_description":"x","path":"a.go"}`)
	if meta == nil || meta.OK || meta.Code != "invalid_field" || strings.Contains(out, "ignored") {
		t.Fatalf("list with task_description: meta = %+v, output:\n%s", meta, out)
	}
}

// §10.1: the smallest valid call of each tool runs through a real catalog and succeeds.
func TestSmallestValidCallsSucceed(t *testing.T) {
	ok := func(t *testing.T, label, output string, meta *tools.ToolMeta) {
		t.Helper()
		if meta == nil || !meta.OK {
			t.Fatalf("%s: meta = %+v, output:\n%s", label, meta, output)
		}
	}
	t.Run("exec", func(t *testing.T) {
		requireInterpreters(t, "bash")
		root := t.TempDir()
		settings := execTestSettings()
		settings.Child = bashTestSettings(t, root)
		settings.FunctionsDir = ".jad/exec"
		tool, err := NewExecTool(settings, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		execution := tools.ExecutionContext{WorkspaceRoot: root, SessionDir: root}
		out, meta := toolCall(t, tool, execution, `{}`)
		ok(t, "exec{}", out, meta)
		out, meta = toolCall(t, tool, execution, `{"code":"echo ok"}`)
		ok(t, `exec{"code"}`, out, meta)
		if !strings.Contains(out, "ok") {
			t.Fatalf("exec echo output:\n%s", out)
		}
	})
	t.Run("async", func(t *testing.T) {
		tool, _, _ := newAsyncToolFixture(t)
		start := time.Now()
		out, meta := toolCall(t, tool, tools.ExecutionContext{SessionKey: "s1"}, `{}`)
		ok(t, "async{}", out, meta)
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("async{} blocked for %v", elapsed)
		}
	})
	t.Run("task", func(t *testing.T) {
		tool, err := NewTaskTool(taskTestSettings(filepath.Join(t.TempDir(), "tasks")), nil)
		if err != nil {
			t.Fatal(err)
		}
		out, meta := toolCall(t, tool, tools.ExecutionContext{}, `{}`)
		ok(t, "task{}", out, meta)
	})
	t.Run("records", func(t *testing.T) {
		tool, err := NewRecordsTool(recordsTestSettings(t.TempDir()), nil)
		if err != nil {
			t.Fatal(err)
		}
		out, meta := toolCall(t, tool, tools.ExecutionContext{}, `{"action":"create","type":"note","data":{"a":1}}`)
		ok(t, "records create", out, meta)
		ref := regexp.MustCompile(`note/[^\s"]+`).FindString(out)
		out, meta = toolCall(t, tool, tools.ExecutionContext{}, `{"action":"get","ref":"`+ref+`"}`)
		ok(t, "records get by ref", out, meta)
	})
	t.Run("code_context", func(t *testing.T) {
		root, tool, _ := newCodeContextResultTestEnv(t, nil)
		execution := tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00executor"}
		for _, arguments := range []string{`{}`, `{"task":"T-1"}`, `{"action":"list","task":"T-1"}`} {
			out, meta := toolCall(t, tool, execution, arguments)
			ok(t, "code_context "+arguments, out, meta)
		}
	})
	t.Run("profile_message", func(t *testing.T) {
		messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "done", nil }}
		tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, messenger, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, meta := toolCall(t, tool, tools.ExecutionContext{SessionKey: "s1:main"}, `{"profile":"dev/reviewer","message":"hi"}`)
		ok(t, "profile_message", out, meta)
	})
	t.Run("subagent", func(t *testing.T) {
		catalog, _ := buildSubagentCatalog(t, subagentSettings(agentNamed("explore")), &fakeLauncher{}, readOnlyTool("read"))
		execution := tools.ExecutionContext{WorkspaceRoot: "/work", SessionDir: "/sess", SessionKey: testSessionKey}
		for _, arguments := range []string{`{}`, `{"task":"look"}`} {
			out, meta := catalogCall(t, catalog, "subagent", execution, arguments)
			ok(t, "subagent "+arguments, out, meta)
		}
	})
	t.Run("skill", func(t *testing.T) {
		f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
		addSkill(t, f.first, "demo", "A demo skill.", "Body.")
		out, meta := toolCall(t, f.tool, tools.ExecutionContext{}, `{}`)
		ok(t, "skill{}", out, meta)
	})
	t.Run("load_tool", func(t *testing.T) {
		f := newBatchFixture(t, 0, 16, sessionfs.HooksSettings{})
		out, meta := catalogCall(t, f.catalog, "load_tool", tools.ExecutionContext{}, `{}`)
		ok(t, "load_tool{}", out, meta)
		if !strings.Contains(out, "peek") {
			t.Fatalf("load_tool{} lists no lazy tool:\n%s", out)
		}
	})
}
