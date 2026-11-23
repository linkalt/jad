package extrabody

import (
	"encoding/json"
	"strings"
	"testing"
)

func raw(m map[string]string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range m {
		out[k] = json.RawMessage(v)
	}
	return out
}

func TestMergeValue(t *testing.T) {
	for _, c := range []struct{ name, base, over, want string }{
		{"prompt example", `{"B":1,"D":3}`, `{"B":2,"C":2}`, `{"B":2,"C":2,"D":3}`},
		{"three levels", `{"a":{"b":{"c":1,"d":2}}}`, `{"a":{"b":{"c":9,"e":3}}}`, `{"a":{"b":{"c":9,"d":2,"e":3}}}`},
		{"null removes nested key", `{"a":1,"b":2}`, `{"a":null}`, `{"b":2}`},
		{"null for an absent key", `{"b":2}`, `{"a":null}`, `{"b":2}`},
		{"null under an absent parent", ``, `{"a":{"b":null,"c":1}}`, `{"a":{"c":1}}`},
		{"all keys removed keeps {}", `{"a":1}`, `{"a":null}`, `{}`},
		{"null elements in arrays stay", `[1]`, `[null,2]`, `[null,2]`},
		{"array replaces array", `[1,2,3]`, `[4]`, `[4]`},
		{"scalar replaces scalar", `1`, `"x"`, `"x"`},
		{"object replaces scalar", `1`, `{"a":1,"b":null}`, `{"a":1}`},
		{"object replaces array", `[1]`, `{"a":1}`, `{"a":1}`},
		{"scalar replaces object", `{"a":1}`, `5`, `5`},
		{"array replaces object", `{"a":1}`, `[1]`, `[1]`},
		{"raw numbers", ``, `{"a":12345678901234567890,"b":1.10}`, `{"a":12345678901234567890,"b":1.10}`},
		{"html not escaped", `{"x":"a<b"}`, `{"y":"c&d>"}`, `{"x":"a<b","y":"c&d>"}`},
		{"whitespace compacted", ``, ` { "a" : [ 1 , 2 ] } `, `{"a":[1,2]}`},
	} {
		got, keep, err := MergeValue(json.RawMessage(c.base), json.RawMessage(c.over))
		if err != nil || !keep || string(got) != c.want {
			t.Errorf("%s: got %s keep=%v err=%v, want %s", c.name, got, keep, err, c.want)
		}
	}
	if got, keep, err := MergeValue(json.RawMessage(`{"a":1}`), json.RawMessage(` null `)); got != nil || keep || err != nil {
		t.Errorf("null: %s %v %v", got, keep, err)
	}
}

func TestMergeValueRefusesInvalidJSON(t *testing.T) {
	for _, over := range []string{``, `  `, `{`, `{"a":}`, `nul`} {
		if _, _, err := MergeValue(nil, json.RawMessage(over)); err == nil {
			t.Errorf("over %q: no error", over)
		}
	}
	if _, _, err := MergeValue(json.RawMessage(`{bad`), json.RawMessage(`{"a":1}`)); err == nil {
		t.Error("invalid object base: no error")
	}
	if _, err := MergeMap(nil, raw(map[string]string{"a": `{`})); err == nil || !strings.Contains(err.Error(), "a:") {
		t.Errorf("MergeMap error = %v", err)
	}
}

func TestMergeMapAndJSONDoNotModifyInputs(t *testing.T) {
	base := raw(map[string]string{"a": `{"b":1,"d":3}`, "keep": `1`, "gone": `2`})
	extra := raw(map[string]string{"a": `{"b":2,"c":2}`, "gone": `null`, "new": `[null]`})
	merged, err := MergeMap(base, extra)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := EncodeObject(merged)
	if string(encoded) != `{"a":{"b":2,"c":2,"d":3},"keep":1,"new":[null]}` {
		t.Fatalf("merged = %s", encoded)
	}
	if string(base["a"]) != `{"b":1,"d":3}` || string(base["gone"]) != `2` || len(base) != 3 || string(extra["gone"]) != `null` || len(extra) != 3 {
		t.Fatalf("inputs changed: %v %v", base, extra)
	}
	out, err := MergeJSON([]byte(`{"z":1,"a":{"x":"<"}}`), raw(map[string]string{"a": `{"y":1.10}`}))
	if err != nil || string(out) != `{"a":{"x":"<","y":1.10},"z":1}` {
		t.Fatalf("MergeJSON = %s %v", out, err)
	}
	if _, err := MergeJSON([]byte(`[]`), nil); err == nil {
		t.Error("MergeJSON of a non-object: no error")
	}
}
