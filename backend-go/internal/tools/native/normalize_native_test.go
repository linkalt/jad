package native

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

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
	tool.Execute, tool.ExecuteOutput = nil, nil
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
	probe.refused(t, `{"action":"hover","op":"references","path":"a.go"}`)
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
	probe.accepted(t, `{"operation":"reset","path":"profile:dev/a"}`, map[string]any{"action": "reset", "operation": nil})
	probe.accepted(t, `{"op":"compact","path":"profile:dev/a"}`, map[string]any{"action": "compact", "op": nil})
	probe.accepted(t, `{"action":" COMPACT ","path":"profile:dev/a"}`, map[string]any{"action": "compact"})
	probe.accepted(t, `{"action":"compact","operation":"Compact","path":"profile:dev/a"}`, map[string]any{"action": "compact", "operation": nil})
	probe.refused(t, `{"action":"compact","operation":"reset","path":"profile:dev/a"}`)
	probe.refused(t, `{"action":"compact","op":"reset","path":"profile:dev/a"}`)
	probe.refused(t, `{"action":"bogus","path":"profile:dev/a"}`)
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
	tool, err := NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{}, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"section":"SUMMARY"}`, map[string]any{"section": "summary"})
	probe.accepted(t, `{"section":" History "}`, map[string]any{"section": "history"})
	probe.accepted(t, `{"limit":"3"}`, map[string]any{"limit": 3})
	probe.accepted(t, `{"limit":"0"}`, map[string]any{"limit": 1})
	probe.accepted(t, `{"limit":0}`, map[string]any{"limit": 1})
	probe.refused(t, `{"limit":"abc"}`)
	probe.refused(t, `{"limit":"1.5"}`)
	probe.refused(t, `{"section":"nope"}`)
}

// blockMsProbes runs the shared block_ms rules against one tool: a decimal string is read as an
// integer, a negative one becomes 0, and a non-integer is left for the schema.
func blockMsProbes(t *testing.T, tool tools.Tool, base string) {
	t.Helper()
	probe := newNormalizeProbe(t, tool)
	with := func(blockMs string) string { return strings.Replace(base, "}", `,"block_ms":`+blockMs+"}", 1) }
	probe.accepted(t, with(`"250"`), map[string]any{"block_ms": 250})
	probe.accepted(t, with(`250`), map[string]any{"block_ms": 250})
	probe.accepted(t, with(`"-5"`), map[string]any{"block_ms": 0})
	probe.accepted(t, with(`-5`), map[string]any{"block_ms": 0})
	probe.refused(t, with(`"abc"`))
	probe.refused(t, with(`"1.5"`))
	probe.refused(t, with(`1.5`))
}

func TestNormalizeBlockMsOnShellAndMessageTools(t *testing.T) {
	t.Run("exec", func(t *testing.T) {
		tool, err := NewExecTool(sessionfs.NativeExecSettings{}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		blockMsProbes(t, tool, `{"code":"echo hi","lang":"bash"}`)
	})
	t.Run("tool_smith", func(t *testing.T) {
		tool, err := NewToolSmithTool(sessionfs.NativeToolSmithSettings{}, "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		blockMsProbes(t, tool, `{"code":"return 1;"}`)
	})
	t.Run("subagent", func(t *testing.T) {
		tool, err := NewSubagentTool(subagentSettings(agentNamed("explore")), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		blockMsProbes(t, tool, `{"task":"look"}`)
	})
	t.Run("profile_message", func(t *testing.T) {
		tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, &fakeMessenger{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		blockMsProbes(t, tool, `{"profile":"dev/reviewer","message":"hi"}`)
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
			return map[string]any{"operation": "COMPACT", "path": "profile:dev/a"}
		}},
		"transcripts": {normalizeTranscriptsArguments, func() map[string]any {
			return map[string]any{"status": "TIMED OUT", "limit": "0"}
		}},
		"transcript": {normalizeTranscriptArguments, func() map[string]any {
			return map[string]any{"source": "BACKUP", "context": "-1"}
		}},
		"profile_info": {normalizeProfileInfoArguments, func() map[string]any {
			return map[string]any{"section": "SUMMARY", "limit": "0"}
		}},
		"exec": {func(a map[string]any) map[string]any { return normalizeExecArguments(a, "bash") }, func() map[string]any {
			return map[string]any{"command": "ls", "block_ms": "-5"}
		}},
		"tool_smith": {normalizeToolSmithArguments, func() map[string]any {
			return map[string]any{"code": "return 1;", "block_ms": "-5"}
		}},
		"subagent": {normalizeSubagentArguments, func() map[string]any {
			return map[string]any{"task": "x", "agent": " a ", "tags": []any{" T "}, "block_ms": "-5"}
		}},
		"profile_message": {normalizeProfileMessageArguments, func() map[string]any {
			return map[string]any{"profile": " dev/a ", "message": "hi", "block_ms": "-5"}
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
		"code_context": {normalizeCodeContextArguments, func() map[string]any {
			return map[string]any{"op": "update", "task": "T-1", "id": 1, "start": "2"}
		}},
		"async": {normalizeAsyncArguments, func() map[string]any {
			return map[string]any{"id": " job ", "state": "TIMED OUT"}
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
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	encoded, err := json.Marshal(map[string]any{"type": "function_call", "call_id": "c1", "name": tool.Definition.Name, "arguments": arguments})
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
	probe.refused(t, `{"action":"get","op":"delete","type":"note","ref":"note/1"}`)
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
	probe.refused(t, `{"action":"list","op":"get"}`)
	probe.accepted(t, `{"ops":[{"op":"list","offset":2},{"operation":"get","id":"1"}]}`, map[string]any{"ops": []any{
		map[string]any{"action": "list", "cursor": "2"},
		map[string]any{"action": "get", "id": "T-001"},
	}})
	// I2: offset becomes the page cursor.
	probe.accepted(t, `{"action":"list","offset":5}`, map[string]any{"cursor": "5", "offset": nil})
	probe.accepted(t, `{"action":"list","offset":"5"}`, map[string]any{"cursor": "5", "offset": nil})
	probe.accepted(t, `{"action":"list","offset":-4}`, map[string]any{"cursor": "0", "offset": nil})
	probe.accepted(t, `{"action":"list","offset":3,"cursor":" 3 "}`, map[string]any{"cursor": "3", "offset": nil})
	probe.refused(t, `{"action":"list","offset":3,"cursor":"4"}`)
	probe.refused(t, `{"action":"list","offset":"x"}`)
	probe.refused(t, `{"action":"list","offset":1.5}`)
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
}

func TestNormalizeCodeContextArguments(t *testing.T) {
	root, tool, _ := newCodeContextResultTestEnv(t, nil)
	probe := newNormalizeProbe(t, tool)
	probe.accepted(t, `{"op":"list"}`, map[string]any{"action": "list", "op": nil})
	probe.accepted(t, `{"operation":"GET","task":"T-1","ids":1}`, map[string]any{"action": "get", "operation": nil, "ids": []any{1}})
	probe.refused(t, `{"op":"get","ids":1}`)
	probe.refused(t, `{"action":"get","op":"drop","task":"T-1"}`)
	// I4: one id, as id or as a scalar ids, is ids.
	probe.accepted(t, `{"action":"drop","task":"T-1","id":2}`, map[string]any{"ids": []any{2}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":"2"}`, map[string]any{"ids": []any{"2"}, "id": nil})
	probe.accepted(t, `{"action":"update","task":"T-1","id":2,"description":"d"}`, map[string]any{"ids": []any{2}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","ids":"1 - 5"}`, map[string]any{"ids": []any{"1-5"}})
	probe.accepted(t, `{"action":"get","task":"T-1","id":1,"ids":[1]}`, map[string]any{"ids": []any{1}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":1,"ids":"1"}`, map[string]any{"ids": []any{"1"}, "id": nil})
	probe.accepted(t, `{"action":"get","task":"T-1","id":"1 - 3","ids":"1-3"}`, map[string]any{"ids": []any{"1-3"}, "id": nil})
	probe.refused(t, `{"action":"get","task":"T-1","id":"1-3","ids":["1-4"]}`)
	probe.refused(t, `{"action":"get","task":"T-1","id":1,"ids":[2]}`)
	probe.refused(t, `{"action":"get","task":"T-1","id":1,"ids":[1,2]}`)
	probe.refused(t, `{"action":"read","task":"T-1","id":1,"path":"a","start":1,"end":1}`)
	// I9: whole numbers as text, without clamping.
	probe.accepted(t, `{"action":"read","task":"T-1","path":"a","start":"1","end":"3","priority":"2"}`, map[string]any{"start": 1, "end": 3, "priority": 2})
	probe.accepted(t, `{"action":"update","task":"T-1","items":[{"id":"2","start":"1","end":"4","priority":"5"}]}`, map[string]any{"items": []any{map[string]any{"id": 2, "start": 1, "end": 4, "priority": 5}}})
	probe.refused(t, `{"action":"read","task":"T-1","path":"a","start":"0","end":"3"}`)
	probe.refused(t, `{"action":"read","task":"T-1","items":[{"path":"a","start":"0","end":"1"}]}`)
	probe.refused(t, `{"action":"read","task":"T-1","path":"a","start":"one","end":"3"}`)

	writeTestWorkspaceFile(t, root, "a.go", "one\ntwo\nthree\n")
	run := func(arguments string) *tools.ToolMeta {
		t.Helper()
		return toolMeta(t, tool, tools.ExecutionContext{WorkspaceRoot: root, SessionKey: "demo\x00executor"}, arguments)
	}
	for _, line := range []string{"1", "2"} {
		if meta := run(`{"action":"read","task":"T-1","path":"a.go","start":` + line + `,"end":` + line + `,"description":"line ` + line + `"}`); meta == nil || !meta.OK {
			t.Fatalf("read line %s meta = %+v", line, meta)
		}
	}
	for _, arguments := range []string{
		`{"action":"update","task":"T-1","ids":1,"description":"by scalar ids"}`,
		`{"action":"update","task":"T-1","ids":[1],"description":"by one ids"}`,
		`{"action":"update","task":"T-1","id":1,"description":"by id"}`,
		`{"action":"update","task":"T-1","items":[{"id":2,"description":"by item id"}]}`,
	} {
		if meta := run(arguments); meta == nil || !meta.OK {
			t.Fatalf("%s: meta = %+v", arguments, meta)
		}
	}
	for _, arguments := range []string{
		`{"action":"update","task":"T-1","ids":[1,2],"description":"two"}`,
		`{"action":"update","task":"T-1","ids":"1-3","description":"range"}`,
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
	probe.refused(t, `{"action":"list","op":"wait"}`)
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
	probe.refused(t, `{"action":"status","id":"a","ids":["b"]}`)
	probe.refused(t, `{"action":"status","id":"a","ids":["a","b"]}`)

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
		`{"action":"stop","ids":"h1"}`,
		`{"action":"stop","ids":["h2"]}`,
		`{"action":"stop","id":"h3"}`,
	} {
		if meta := toolMeta(t, tool, execution, arguments); meta == nil || !meta.OK {
			t.Fatalf("%s: meta = %+v", arguments, meta)
		}
	}
	for _, action := range []string{"status", "stop"} {
		for _, ids := range []string{`[]`, `["a","b"]`, `[""]`, `" "`} {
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
