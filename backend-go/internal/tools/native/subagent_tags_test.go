package native

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func TestSubagentTagsNormalizationAndLimits(t *testing.T) {
	s := &subagentTool{settings: sessionfs.NativeSubagentSettings{MaxTags: 2, MaxTagChars: 4}}
	cases := []struct {
		name, raw, want string
		valid           bool
	}{
		{"absent", `{}`, `{}`, true},
		{"empty", `{"tags":[]}`, `{"tags":[]}`, true},
		{"blank", `{"tags":[" ","\t"]}`, `{"tags":[]}`, true},
		{"order", `{"tags":[" B ","a","b","A",""]}`, `{"tags":["b","a"]}`, true},
		{"count at limit", `{"tags":["a","b"]}`, `{"tags":["a","b"]}`, true},
		{"count over limit", `{"tags":["a","b","c"]}`, `{"tags":["a","b","c"]}`, false},
		{"UTF16 at limit", `{"tags":[" 😀😀 "]}`, `{"tags":["😀😀"]}`, true},
		{"UTF16 over limit", `{"tags":["😀😀a"]}`, `{"tags":["😀😀a"]}`, false},
		{"length after lower", `{"tags":["KKKK"]}`, `{"tags":["kkkk"]}`, true},
		{"null", `{"tags":null}`, `{"tags":null}`, false},
		{"scalar", `{"tags":"x"}`, `{"tags":"x"}`, false},
		{"object", `{"tags":{}}`, `{"tags":{}}`, false},
		{"mixed", `{"tags":[" a ",42,"A"]}`, `{"tags":["a",42]}`, false},
		{"null member", `{"tags":[null]}`, `{"tags":[null]}`, false},
		{"array member", `{"tags":[[]]}`, `{"tags":[[]]}`, false},
		{"bool member", `{"tags":[true]}`, `{"tags":[true]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var args, want map[string]any
			if err := json.Unmarshal([]byte(tc.raw), &args); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			normalized := normalizeSubagentArguments(args)
			if !reflect.DeepEqual(normalized, want) {
				t.Fatalf("normalized = %#v, want %#v", normalized, want)
			}
			if valid := s.normalizeAndValidateTags(args); valid != tc.valid {
				t.Fatalf("valid = %v, want %v", valid, tc.valid)
			}
			if !reflect.DeepEqual(args, want) {
				t.Fatalf("runtime normalization = %#v, want %#v", args, want)
			}
			if again := normalizeSubagentArguments(args); !reflect.DeepEqual(again, want) {
				t.Fatalf("not idempotent: %#v", again)
			}
		})
	}
}

func TestSubagentTagsSchemaAllChoices(t *testing.T) {
	for _, model := range []bool{false, true} {
		for _, sandbox := range []bool{false, true} {
			schema := optionalPropertiesSchema(subagentInputSchema, []optionalProperty{{subagentModelProperty, model}, {subagentSandboxProperty, sandbox}})
			var decoded struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			}
			if err := json.Unmarshal(schema, &decoded); err != nil {
				t.Fatal(err)
			}
			var tags map[string]any
			if err := json.Unmarshal(decoded.Properties["tags"], &tags); err != nil {
				t.Fatal(err)
			}
			if tags["type"] != "array" || !reflect.DeepEqual(tags["items"], map[string]any{"type": "string"}) || len(tags) != 3 {
				t.Fatalf("tags schema = %v", tags)
			}
			for _, required := range decoded.Required {
				if required == "tags" {
					t.Fatal("tags is required")
				}
			}
			validator, err := tools.CompileSchema(schema)
			if err != nil {
				t.Fatal(err)
			}
			for _, raw := range []string{`{"task":"go"}`, `{"task":"go","tags":[]}`, `{"task":"go","tags":["a"]}`} {
				issues, err := validator.Validate([]byte(raw))
				if err != nil || len(issues) != 0 {
					t.Fatalf("schema rejected %s: %v %v", raw, issues, err)
				}
			}
			for _, raw := range []string{`{"tags":null}`, `{"tags":"a"}`, `{"tags":{}}`, `{"tags":[null]}`, `{"tags":[1]}`} {
				issues, err := validator.Validate([]byte(raw))
				if err != nil || len(issues) == 0 {
					t.Fatalf("schema accepted %s: %v %v", raw, issues, err)
				}
			}
		}
	}
}

func TestSubagentTagsRuntimeRefusesBeforeAnyWork(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, func(s *sessionfs.NativeSubagentSettings) { s.MaxTags = 1; s.MaxTagChars = 2 }).v2()
	var requests atomic.Int32
	f.peer.handler.mu.Lock()
	next := f.peer.handler.next
	f.peer.handler.next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); next.ServeHTTP(w, r) })
	f.peer.handler.mu.Unlock()
	for _, target := range []string{"local", "resume", "remote", "remote resume"} {
		t.Run(target, func(t *testing.T) {
			for _, raw := range []string{`null`, `"x"`, `{}`, `[null]`, `["a",1]`, `["a","b"]`, `["😀a"]`} {
				var tags any
				if err := json.Unmarshal([]byte(raw), &tags); err != nil {
					t.Fatal(err)
				}
				args := map[string]any{"task": "find the answer", "agent": "explore", "tags": tags, "block_ms": json.Number("0")}
				if strings.Contains(target, "remote") {
					args["agent"] = remoteAgent
				}
				if strings.Contains(target, "resume") {
					args["resume"] = "sub_00000001"
					if target == "remote resume" {
						args["resume"] = "peer/rr_0123456789abcdef"
					}
				}
				out, meta := execToolTextMeta(t, f.tool, context.Background(), args, f.callerContext(remoteCaller))
				if !strings.HasPrefix(out, `{"error":"invalid_tags"`) || meta.Code != "invalid_tags" || meta.Status != tools.StatusInvalidInput {
					t.Fatalf("%s: %q (meta %+v)", raw, out, meta)
				}
			}
		})
	}
	if got := f.local.count(); got != 0 {
		t.Fatalf("local launches = %d", got)
	}
	if runs := f.manager.list(remoteCaller.SessionKey); len(runs) != 0 {
		t.Fatalf("runs = %v", runs)
	}
	handles, err := f.host.manager.List(asyncmgr.ListQuery{Owner: remoteCaller.SessionKey, State: "all"})
	if err != nil || len(handles.Items) != 0 {
		t.Fatalf("handles = %v, %v", handles, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("remote requests = %d", requests.Load())
	}
	f.peer.backend.mu.Lock()
	defer f.peer.backend.mu.Unlock()
	if len(f.peer.backend.subs) != 0 {
		t.Fatalf("remote starts = %v", f.peer.backend.subs)
	}
}

func TestSubagentTagsDirectStartGuard(t *testing.T) {
	s := &subagentTool{settings: sessionfs.NativeSubagentSettings{MaxTags: 1, MaxTagChars: 2}}
	res, err := s.startRunFrom(context.Background(), "call", "go", map[string]any{"tags": []any{nil}}, tools.ExecutionContext{}, resumeStart{})
	var out string
	if err == nil {
		out, err = tools.Render(tools.ResultFormatV1, "call", res)
	}
	if err != nil || !strings.Contains(out, "invalid_tags") {
		t.Fatalf("direct start = %q %v", out, err)
	}
}

func TestSubagentTagsCatalogAndDirectRuntimeCanonicalize(t *testing.T) {
	settings := subagentSettings(agentNamed("explore"))
	settings.MaxTags, settings.MaxTagChars = 1, 2
	launcher := &fakeLauncher{}
	catalog, tool := buildSubagentCatalog(t, settings, launcher)
	for _, raw := range []string{`{"task":"go","tags":[" A ","a",""]}`, `{"task":"go","tags":[]}`, `{"task":"go","tags":[" "]}`, `{"task":"go"}`} {
		call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": "call", "name": "subagent", "arguments": raw})
		out, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{SessionKey: testSessionKey})
		if err != nil || !strings.Contains(string(out), "found it") {
			t.Fatalf("catalog %s = %s %v", raw, out, err)
		}
	}
	args := map[string]any{"task": "go", "tags": []any{" A ", "a", ""}}
	out, err := execToolText(tool, context.Background(), args, tools.ExecutionContext{CallID: "direct", SessionKey: testSessionKey})
	if err != nil || !strings.Contains(out, "found it") || !reflect.DeepEqual(args["tags"], []any{"a"}) {
		t.Fatalf("direct = %q %v, tags %v", out, err, args["tags"])
	}
	out, err = execToolText(tool, context.Background(), map[string]any{"task": "go", "tags": []any{"abc"}}, tools.ExecutionContext{CallID: "long", SessionKey: testSessionKey})
	if err != nil || !strings.Contains(out, "invalid_tags") {
		t.Fatalf("configured length = %q %v", out, err)
	}
	if got := launcher.count(); got != 5 {
		t.Fatalf("launches = %d, want 5", got)
	}
}
