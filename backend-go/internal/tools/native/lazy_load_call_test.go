package native

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// parseLoadToolCall decides alone what a load_tool call lists, describes or runs, so every call
// shape is pinned here: the mode, the patterns, every target with its input object in order, and
// for a refused call a reason with no target, so no valid part of a refused call can run.
func TestParseLoadToolCall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		arguments string
		mode      loadToolMode
		patterns  []string
		targets   []string // "target input-json", in order
	}{
		// Listing.
		{"nothing", `{}`, loadToolList, nil, nil},
		{"empty filter", `{"filter":[]}`, loadToolList, nil, nil},
		{"unknown keys beside an empty filter", `{"filter":[],"other":{"run":"a"},"nam":"read"}`, loadToolList, nil, nil},
		{"unknown key alone", `{"unknown":"x"}`, loadToolList, nil, nil},

		// filter lists the tools it matches.
		{"filter", `{"filter":["read"," mcp:* "]}`, loadToolFilter, []string{"read", " mcp:* "}, nil},
		{"filter repeats a pattern", `{"filter":["a","a"]}`, loadToolFilter, []string{"a", "a"}, nil},
		{"filter text", `{"filter":"read"}`, loadToolInvalid, nil, nil},
		{"filter null", `{"filter":null}`, loadToolInvalid, nil, nil},
		{"filter object", `{"filter":{"a":1}}`, loadToolInvalid, nil, nil},
		{"filter number late", `{"filter":["a",1]}`, loadToolInvalid, nil, nil},
		{"filter blank late", `{"filter":["a","  "]}`, loadToolInvalid, nil, nil},
		{"filter empty pattern", `{"filter":[""]}`, loadToolInvalid, nil, nil},
		{"filter and names", `{"filter":["a"],"names":["a"]}`, loadToolInvalid, nil, nil},
		{"empty filter and names", `{"filter":[],"names":["a"]}`, loadToolInvalid, nil, nil},
		{"empty filter and run", `{"filter":[],"run":"a"}`, loadToolInvalid, nil, nil},
		{"filter and run list", `{"filter":["a"],"run":["a"]}`, loadToolInvalid, nil, nil},
		{"empty filter and argument", `{"filter":[],"argument":[{}]}`, loadToolInvalid, nil, nil},
		{"filter and arguments", `{"filter":["a"],"arguments":{}}`, loadToolInvalid, nil, nil},
		{"filter and items", `{"filter":["a"],"items":[{"run":"a"}]}`, loadToolInvalid, nil, nil},
		{"filter and runs", `{"filter":[],"runs":[{"run":"a"}]}`, loadToolInvalid, nil, nil},

		// names, the old selector.
		// name describes the tools any glob pattern matches by name.
		{"name list", `{"name":["betterwright*"," read "]}`, loadToolName, []string{"betterwright*", " read "}, nil},
		{"name text", `{"name":"read"}`, loadToolName, []string{"read"}, nil},
		{"name repeats a pattern", `{"name":["a","a"]}`, loadToolName, []string{"a", "a"}, nil},
		{"name beside an unknown key", `{"name":["a"],"other":{"run":"b"}}`, loadToolName, []string{"a"}, nil},
		{"name empty text", `{"name":""}`, loadToolInvalid, nil, nil},
		{"name blank text", `{"name":"  "}`, loadToolInvalid, nil, nil},
		{"name empty list", `{"name":[]}`, loadToolInvalid, nil, nil},
		{"name blank late", `{"name":["a"," "]}`, loadToolInvalid, nil, nil},
		{"name empty pattern late", `{"name":["a",""]}`, loadToolInvalid, nil, nil},
		{"name number late", `{"name":["a",1]}`, loadToolInvalid, nil, nil},
		{"name number", `{"name":1}`, loadToolInvalid, nil, nil},
		{"name null", `{"name":null}`, loadToolInvalid, nil, nil},
		{"name object", `{"name":{"a":1}}`, loadToolInvalid, nil, nil},
		{"filter and name", `{"filter":["a"],"name":["a"]}`, loadToolInvalid, nil, nil},
		{"empty filter and name", `{"filter":[],"name":"a"}`, loadToolInvalid, nil, nil},
		{"name and names", `{"name":["a"],"names":["a"]}`, loadToolInvalid, nil, nil},
		{"name and run", `{"name":"other","run":"a"}`, loadToolInvalid, nil, nil},
		{"name and argument", `{"name":["a"],"argument":{}}`, loadToolInvalid, nil, nil},
		{"name and arguments", `{"name":["a"],"arguments":{}}`, loadToolInvalid, nil, nil},
		{"name and items", `{"name":["a"],"items":[{"run":"a"}]}`, loadToolInvalid, nil, nil},
		{"name and runs", `{"name":["a"],"runs":[{"run":"a"}]}`, loadToolInvalid, nil, nil},

		{"names", `{"names":["read","mcp:docs:*"]}`, loadToolNames, []string{"read", "mcp:docs:*"}, nil},
		{"names empty", `{"names":[]}`, loadToolInvalid, nil, nil},
		{"names text", `{"names":"read"}`, loadToolInvalid, nil, nil},
		{"names twice", `{"names":["a","b","a"]}`, loadToolInvalid, nil, nil},
		{"names empty name late", `{"names":["a",""]}`, loadToolInvalid, nil, nil},
		{"names number late", `{"names":["a",2]}`, loadToolInvalid, nil, nil},
		{"names and run", `{"names":["a"],"run":"a"}`, loadToolInvalid, nil, nil},
		{"names and arguments", `{"names":["a"],"arguments":{}}`, loadToolInvalid, nil, nil},
		{"names and items", `{"names":["a"],"items":[{"run":"a"}]}`, loadToolInvalid, nil, nil},

		// run, one target.
		{"run text", `{"run":"a"}`, loadToolSingle, nil, []string{"a {}"}},
		{"run text argument object", `{"run":"a","argument":{"x":1}}`, loadToolSingle, nil, []string{`a {"x":1}`}},
		{"old arguments object", `{"run":"a","arguments":{"x":1}}`, loadToolSingle, nil, []string{`a {"x":1}`}},
		{"empty input", `{"run":"a","argument":{}}`, loadToolSingle, nil, []string{"a {}"}},
		{"unknown keys stay out of the input", `{"run":"a","other":1,"argument":{"path":"p","other":2}}`, loadToolSingle, nil, []string{`a {"other":2,"path":"p"}`}},
		{"nested input kept", `{"run":"a","argument":{"n":{"m":[1,{"k":null}]}}}`, loadToolSingle, nil, []string{`a {"n":{"m":[1,{"k":null}]}}`}},
		{"target not trimmed", `{"run":" a "}`, loadToolSingle, nil, []string{" a  {}"}},
		{"pattern target is parsed, refused later", `{"run":"*"}`, loadToolSingle, nil, []string{"* {}"}},

		// run outside items is one tool name with one input object: a list at run, argument or
		// arguments is refused whole, never run in part, one by one or with a default input.
		{"run list of one", `{"run":["mcp:docs:read"]}`, loadToolInvalid, nil, nil},
		{"run two", `{"run":["a","b"]}`, loadToolInvalid, nil, nil},
		{"run the same target twice", `{"run":["a","a"],"argument":[{"x":1},{"x":2}]}`, loadToolInvalid, nil, nil},
		{"run two old arguments", `{"run":["b","a"],"arguments":[{},{"y":2}]}`, loadToolInvalid, nil, nil},
		{"run text argument list", `{"run":"a","argument":[{"x":1}]}`, loadToolInvalid, nil, nil},
		{"run text old arguments list", `{"run":"a","arguments":[{"x":1}]}`, loadToolInvalid, nil, nil},
		{"run list argument object", `{"run":["a"],"argument":{"x":1}}`, loadToolInvalid, nil, nil},
		{"run list argument list", `{"run":["a"],"argument":[{"x":1}]}`, loadToolInvalid, nil, nil},
		{"old arguments list", `{"run":["a"],"arguments":[{"x":1}]}`, loadToolInvalid, nil, nil},
		{"run text empty old arguments list", `{"run":"a","arguments":[]}`, loadToolInvalid, nil, nil},
		{"run list beside an unknown key", `{"run":["a"],"other":{"run":"a"}}`, loadToolInvalid, nil, nil},

		// run refused.
		{"run empty text", `{"run":""}`, loadToolInvalid, nil, nil},
		{"run empty list", `{"run":[]}`, loadToolInvalid, nil, nil},
		{"run null", `{"run":null}`, loadToolInvalid, nil, nil},
		{"run object", `{"run":{"run":"a"}}`, loadToolInvalid, nil, nil},
		{"run number", `{"run":1}`, loadToolInvalid, nil, nil},
		{"run empty target late", `{"run":["a",""]}`, loadToolInvalid, nil, nil},
		{"run number late", `{"run":["a",1]}`, loadToolInvalid, nil, nil},
		{"run nested list", `{"run":[["a"]]}`, loadToolInvalid, nil, nil},
		{"fewer inputs than targets", `{"run":["a","b"],"argument":[{}]}`, loadToolInvalid, nil, nil},
		{"more inputs than targets", `{"run":["a"],"argument":[{},{}]}`, loadToolInvalid, nil, nil},
		{"one object for two targets", `{"run":["a","b"],"argument":{"x":1}}`, loadToolInvalid, nil, nil},
		{"empty input list", `{"run":"a","argument":[]}`, loadToolInvalid, nil, nil},
		{"null input", `{"run":"a","argument":null}`, loadToolInvalid, nil, nil},
		{"null input in list late", `{"run":["a","b"],"argument":[{},null]}`, loadToolInvalid, nil, nil},
		{"text input", `{"run":"a","argument":"x"}`, loadToolInvalid, nil, nil},
		{"list input in list", `{"run":"a","argument":[[]]}`, loadToolInvalid, nil, nil},
		{"old arguments null", `{"run":"a","arguments":null}`, loadToolInvalid, nil, nil},
		{"argument and arguments equal", `{"run":"a","argument":{},"arguments":{}}`, loadToolInvalid, nil, nil},
		{"argument and arguments differ", `{"run":["a"],"argument":[{"x":1}],"arguments":[{"x":2}]}`, loadToolInvalid, nil, nil},
		{"argument alone", `{"argument":[{}]}`, loadToolInvalid, nil, nil},
		{"arguments alone", `{"arguments":{}}`, loadToolInvalid, nil, nil},
		{"argument and arguments alone", `{"argument":[{}],"arguments":{}}`, loadToolInvalid, nil, nil},

		// The old items/runs batch.
		{"items of one is a batch", `{"items":[{"run":"a"}]}`, loadToolBatch, nil, []string{"a {}"}},
		{"runs of one is a batch", `{"runs":[{"run":"a"}]}`, loadToolBatch, nil, []string{"a {}"}},
		{"items", `{"items":[{"run":"a","arguments":{"x":1}},{"run":"b"},{"run":"a"}]}`, loadToolBatch, nil, []string{`a {"x":1}`, "b {}", "a {}"}},
		{"runs", `{"runs":[{"run":"b"},{"run":"a","arguments":{"x":1}}]}`, loadToolBatch, nil, []string{"b {}", `a {"x":1}`}},
		{"item keys other than run and its input", `{"items":[{"run":"a","other":1,"argument":{"x":1}}]}`, loadToolBatch, nil, []string{`a {"x":1}`}},
		{"items with argument, repeated target", `{"items":[{"run":"a","argument":{"k":{"n":[1,"x"]}}},{"run":"a","argument":{"k":{"n":[2]},"other":true}}]}`, loadToolBatch, nil, []string{`a {"k":{"n":[1,"x"]}}`, `a {"k":{"n":[2]},"other":true}`}},
		{"items of one with argument", `{"items":[{"run":"a","argument":{"x":1}}]}`, loadToolBatch, nil, []string{`a {"x":1}`}},
		{"runs with argument", `{"runs":[{"run":"b","argument":{"y":2}}]}`, loadToolBatch, nil, []string{`b {"y":2}`}},
		{"items mixing argument and arguments", `{"items":[{"run":"a","argument":{"x":1}},{"run":"b","arguments":{"y":2}},{"run":"a"}]}`, loadToolBatch, nil, []string{`a {"x":1}`, `b {"y":2}`, "a {}"}},
		{"items and runs alike in other spellings", `{"items":[{"run":"a","argument":{"x":1}},{"run":"b"}],"runs":[{"run":"a","arguments":{"x":1}},{"run":"b","argument":{}}]}`, loadToolBatch, nil, []string{`a {"x":1}`, "b {}"}},
		{"items and runs differ in argument", `{"items":[{"run":"a","argument":{"x":1}}],"runs":[{"run":"a","argument":{"x":2}}]}`, loadToolInvalid, nil, nil},
		{"items and runs differ in input across spellings", `{"items":[{"run":"a","argument":{"x":1}}],"runs":[{"run":"a","arguments":{"x":2}}]}`, loadToolInvalid, nil, nil},
		{"item argument and arguments equal", `{"items":[{"run":"a","argument":{},"arguments":{}}]}`, loadToolInvalid, nil, nil},
		{"item argument and arguments late", `{"items":[{"run":"a","argument":{"x":1}},{"run":"b","argument":{"y":1},"arguments":{"y":1}}]}`, loadToolInvalid, nil, nil},
		{"runs item argument and arguments", `{"runs":[{"run":"a","argument":{"x":1},"arguments":{"x":2}}]}`, loadToolInvalid, nil, nil},
		{"item argument list", `{"items":[{"run":"a","argument":[{}]}]}`, loadToolInvalid, nil, nil},
		{"item argument null late", `{"items":[{"run":"a"},{"run":"b","argument":null}]}`, loadToolInvalid, nil, nil},
		{"item argument text", `{"items":[{"run":"a","argument":"x"}]}`, loadToolInvalid, nil, nil},
		{"item argument without run", `{"items":[{"run":"a"},{"argument":{}}]}`, loadToolInvalid, nil, nil},
		{"unknown top key beside items", `{"items":[{"run":"a"}],"other":1,"nam":"b"}`, loadToolBatch, nil, []string{"a {}"}},
		{"items and runs the same", `{"items":[{"run":"a","arguments":{}},{"run":"b","arguments":{"x":1}}],"runs":[{"run":"a","noise":1},{"run":"b","arguments":{"x":1}}]}`, loadToolBatch, nil, []string{"a {}", `b {"x":1}`}},
		{"items and runs differ in target", `{"items":[{"run":"a"}],"runs":[{"run":"b"}]}`, loadToolInvalid, nil, nil},
		{"items and runs differ in case", `{"items":[{"run":"a"}],"runs":[{"run":"A"}]}`, loadToolInvalid, nil, nil},
		{"items and runs differ in input", `{"items":[{"run":"a","arguments":{"x":1}}],"runs":[{"run":"a","arguments":{"x":2}}]}`, loadToolInvalid, nil, nil},
		{"items and runs differ in input text case", `{"items":[{"run":"a","arguments":{"p":"A"}}],"runs":[{"run":"a","arguments":{"p":"a"}}]}`, loadToolInvalid, nil, nil},
		{"items and runs differ in order", `{"items":[{"run":"a"},{"run":"b"}],"runs":[{"run":"b"},{"run":"a"}]}`, loadToolInvalid, nil, nil},
		{"items and runs differ in length", `{"items":[{"run":"a"}],"runs":[{"run":"a"},{"run":"a"}]}`, loadToolInvalid, nil, nil},
		{"runs malformed beside items", `{"items":[{"run":"a"}],"runs":[{"run":""}]}`, loadToolInvalid, nil, nil},
		{"items malformed beside runs", `{"items":[],"runs":[{"run":"a"}]}`, loadToolInvalid, nil, nil},
		{"items empty", `{"items":[]}`, loadToolInvalid, nil, nil},
		{"items null", `{"items":null}`, loadToolInvalid, nil, nil},
		{"items object", `{"items":{"run":"a"}}`, loadToolInvalid, nil, nil},
		{"item text", `{"items":["a"]}`, loadToolInvalid, nil, nil},
		{"item without run late", `{"items":[{"run":"a"},{"arguments":{}}]}`, loadToolInvalid, nil, nil},
		{"item with only other keys", `{"items":[{"other":1}]}`, loadToolInvalid, nil, nil},
		{"item run empty", `{"items":[{"run":""}]}`, loadToolInvalid, nil, nil},
		{"item run number", `{"items":[{"run":1}]}`, loadToolInvalid, nil, nil},
		{"item run list", `{"items":[{"run":["a"]}]}`, loadToolInvalid, nil, nil},
		{"item arguments list", `{"items":[{"run":"a","arguments":[]}]}`, loadToolInvalid, nil, nil},
		{"item arguments null late", `{"items":[{"run":"a"},{"run":"b","arguments":null}]}`, loadToolInvalid, nil, nil},
		{"items and run", `{"items":[{"run":"a"}],"run":"a"}`, loadToolInvalid, nil, nil},
		{"runs and run list", `{"runs":[{"run":"a"}],"run":["a"]}`, loadToolInvalid, nil, nil},
		{"items and argument", `{"items":[{"run":"a"}],"argument":[{}]}`, loadToolInvalid, nil, nil},
		{"items and arguments", `{"items":[{"run":"a"}],"arguments":{}}`, loadToolInvalid, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arguments, err := tools.DecodeArguments([]byte(tc.arguments))
			if err != nil {
				t.Fatal(err)
			}
			before, err := tools.DecodeArguments([]byte(tc.arguments))
			if err != nil {
				t.Fatal(err)
			}
			call := parseLoadToolCall(arguments)
			if !reflect.DeepEqual(arguments, before) {
				t.Fatalf("the parse changed the arguments: %v, want %v", arguments, before)
			}
			if call.mode != tc.mode {
				t.Fatalf("mode = %d, want %d (reason %q)", call.mode, tc.mode, call.reason)
			}
			if !reflect.DeepEqual(call.patterns, tc.patterns) {
				t.Errorf("patterns = %q, want %q", call.patterns, tc.patterns)
			}
			var got []string
			for _, target := range call.targets {
				if target.Arguments == nil {
					t.Fatalf("target %s has no input object", target.Target)
				}
				encoded, err := json.Marshal(target.Arguments)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, target.Target+" "+string(encoded))
			}
			if !reflect.DeepEqual(got, tc.targets) {
				t.Errorf("targets = %q, want %q", got, tc.targets)
			}
			if (tc.mode == loadToolInvalid) != (strings.TrimSpace(call.reason) != "") {
				t.Errorf("reason = %q for mode %d", call.reason, call.mode)
			}
		})
	}
}

// A target sent without an input gets an empty object of its own: one target's input never
// becomes another's, in an items batch or in an old runs batch.
func TestParseLoadToolCallGivesEachTargetItsOwnDefaultInput(t *testing.T) {
	for _, arguments := range []map[string]any{
		{"runs": []any{map[string]any{"run": "a"}, map[string]any{"run": "b"}}},
		{"items": []any{map[string]any{"run": "a"}, map[string]any{"run": "b"}}},
	} {
		call := parseLoadToolCall(arguments)
		if call.mode != loadToolBatch || len(call.targets) != 2 {
			t.Fatalf("parse of %v = %+v", arguments, call)
		}
		call.targets[0].Arguments["k"] = 1
		if len(call.targets[1].Arguments) != 0 {
			t.Fatalf("the second target's input changed with the first: %v", call.targets[1].Arguments)
		}
		again := parseLoadToolCall(arguments)
		if len(again.targets[0].Arguments) != 0 {
			t.Fatalf("a later parse shares an input object: %v", again.targets[0].Arguments)
		}
	}
}

// A refused call that asks to run something, or that holds an input with no tool, is told the
// declared way to run tools, each tool in its own item with its own input, and never to run with
// run outside items or with a list of inputs beside a list of tools.
func TestParseLoadToolCallPointsARefusedRunToItems(t *testing.T) {
	for _, arguments := range []string{
		`{"run":["a","b"]}`,
		`{"run":["a"],"argument":{}}`,
		`{"run":"a","argument":[{}]}`,
		`{"run":"a","arguments":[{}]}`,
		`{"run":""}`,
		`{"argument":{"x":1}}`,
		`{"arguments":{}}`,
		`{"run":"a","argument":{},"arguments":{}}`,
		`{"names":["a"],"run":"a"}`,
		`{"name":["a"],"run":"a"}`,
		`{"name":"a","items":[{"run":"a"}]}`,
		`{"filter":["a"],"items":[{"run":"a"}]}`,
		`{"filter":[],"argument":{}}`,
	} {
		decoded, err := tools.DecodeArguments([]byte(arguments))
		if err != nil {
			t.Fatal(err)
		}
		call := parseLoadToolCall(decoded)
		if call.mode != loadToolInvalid || !strings.Contains(call.reason, loadToolItemsRecovery) {
			t.Errorf("%s: mode %d, reason %q; want a refusal pointing to items", arguments, call.mode, call.reason)
		}
		if strings.Contains(call.reason, "run with run") || strings.Contains(call.reason, "one per tool in run") {
			t.Errorf("%s: reason %q still teaches run outside items", arguments, call.reason)
		}
	}
}

// A call that mixes selectors is told which one lists (filter) and which one describes (name), and
// a malformed name is told what name takes.
func TestParseLoadToolCallTellsTheSelectorsApart(t *testing.T) {
	for arguments, want := range map[string]string{
		`{"filter":["a"],"name":["a"]}`:  "list with filter in one call; describe with name in another",
		`{"filter":["a"],"names":["a"]}`: "list with filter in one call; describe with name in another",
		`{"name":["a"],"names":["a"]}`:   "describe with name",
		`{"names":[]}`:                   "describe with name",
		`{"name":[]}`:                    "name must be a non-empty list of non-blank tool name patterns",
		`{"filter":["a"],"run":"a"}`:     "list with filter in one call",
	} {
		decoded, err := tools.DecodeArguments([]byte(arguments))
		if err != nil {
			t.Fatal(err)
		}
		call := parseLoadToolCall(decoded)
		if call.mode != loadToolInvalid || !strings.Contains(call.reason, want) {
			t.Errorf("%s: %+v, want a refusal saying %q", arguments, call, want)
		}
	}
}
