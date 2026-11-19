package native

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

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
