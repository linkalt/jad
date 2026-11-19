package tools

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestCloneArguments(t *testing.T) {
	if got := CloneArguments(nil); got == nil || len(got) != 0 {
		t.Fatalf("CloneArguments(nil) = %#v, want non-nil empty", got)
	}
	original := map[string]any{"a": 1}
	cloned := CloneArguments(original)
	cloned["b"] = 2
	delete(cloned, "a")
	if !reflect.DeepEqual(original, map[string]any{"a": 1}) {
		t.Fatalf("original mutated: %#v", original)
	}
}

func TestNormalizeAliasKey(t *testing.T) {
	tests := []struct {
		name    string
		args    map[string]any
		aliases []string
		want    map[string]any
	}{
		{"moves single alias", map[string]any{"op": "list"}, []string{"operation", "op"}, map[string]any{"action": "list"}},
		{"first alias wins by order", map[string]any{"operation": "a", "op": "b"}, []string{"operation", "op"}, map[string]any{"action": "a", "op": "b"}},
		{"equal duplicate dropped", map[string]any{"action": "list", "op": "LIST"}, []string{"op"}, map[string]any{"action": "list"}},
		{"differing duplicate kept", map[string]any{"action": "compact", "op": "reset"}, []string{"op"}, map[string]any{"action": "compact", "op": "reset"}},
		{"int and string equal", map[string]any{"action": json.Number("500"), "op": "500"}, []string{"op"}, map[string]any{"action": json.Number("500")}},
		{"nil equal", map[string]any{"action": nil, "op": nil}, []string{"op"}, map[string]any{"action": nil}},
		{"absent alias", map[string]any{"action": "x"}, []string{"op"}, map[string]any{"action": "x"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			NormalizeAliasKey(tc.args, "action", tc.aliases...)
			if !reflect.DeepEqual(tc.args, tc.want) {
				t.Fatalf("args = %#v, want %#v", tc.args, tc.want)
			}
		})
	}
}

func TestNormalizeEnum(t *testing.T) {
	tests := []struct {
		name, separator string
		value, want     any
	}{
		{"underscore from hyphen", "_", "Type-Definition", "type_definition"},
		{"underscore from space", "_", "  TIMED OUT ", "timed_out"},
		{"run collapses", "_", "a - _ b", "a_b"},
		{"hyphen separator", "-", "Foo_Bar baz", "foo-bar-baz"},
		{"no separator keeps inner", "", " COMPACT ", "compact"},
		{"no separator keeps hyphen", "", "A-B", "a-b"},
		{"non-string untouched", "_", 5, 5},
		{"nil untouched", "_", nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"k": tc.value}
			NormalizeEnum(args, "k", tc.separator)
			if !reflect.DeepEqual(args["k"], tc.want) {
				t.Fatalf("k = %#v, want %#v", args["k"], tc.want)
			}
		})
	}
	args := map[string]any{}
	NormalizeEnum(args, "k", "_")
	if len(args) != 0 {
		t.Fatalf("absent key was created: %#v", args)
	}
}

func TestNormalizeInt(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  any
	}{
		{"string", "500", json.Number("500")},
		{"negative string kept", "-3", json.Number("-3")},
		{"spaces", " 12 ", json.Number("12")},
		{"number", json.Number("7"), json.Number("7")},
		{"float64", float64(9), json.Number("9")},
		{"int", 4, json.Number("4")},
		{"zero not clamped", "0", json.Number("0")},
		{"fraction string", "1.5", "1.5"},
		{"word", "abc", "abc"},
		{"empty", "", ""},
		{"overflow", "9007199254740992", "9007199254740992"},
		{"huge", "99999999999999999999", "99999999999999999999"},
		{"fraction float", 1.5, 1.5},
		{"bool", true, true},
		{"nil", nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"n": tc.value}
			NormalizeInt(args, "n")
			if !reflect.DeepEqual(args["n"], tc.want) {
				t.Fatalf("n = %#v, want %#v", args["n"], tc.want)
			}
		})
	}
	args := map[string]any{}
	NormalizeInt(args, "n")
	if len(args) != 0 {
		t.Fatalf("absent key was created: %#v", args)
	}
}

func TestNormalizeIntMin(t *testing.T) {
	tests := []struct {
		name  string
		value any
		min   int64
		want  any
	}{
		{"below min clamps", "-5", 0, json.Number("0")},
		{"number below min", json.Number("0"), 1, json.Number("1")},
		{"at min", "1", 1, json.Number("1")},
		{"above min", "250", 0, json.Number("250")},
		{"float above min", float64(3), 1, json.Number("3")},
		{"non-integer untouched", "abc", 0, "abc"},
		{"fraction untouched", "1.5", 1, "1.5"},
		{"bool untouched", false, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"n": tc.value}
			NormalizeIntMin(args, "n", tc.min)
			if !reflect.DeepEqual(args["n"], tc.want) {
				t.Fatalf("n = %#v, want %#v", args["n"], tc.want)
			}
		})
	}
}

func TestNormalizeScalarToArray(t *testing.T) {
	for name, value := range map[string]any{"string": "a", "number": json.Number("2"), "int": 3, "int64": int64(4), "float": 1.5} {
		args := map[string]any{"k": value}
		NormalizeScalarToArray(args, "k")
		if !reflect.DeepEqual(args["k"], []any{value}) {
			t.Fatalf("%s: k = %#v, want wrapped", name, args["k"])
		}
	}
	slice := []any{"a"}
	for name, value := range map[string]any{"slice": slice, "strings": []string{"a"}, "nil": nil, "map": map[string]any{"a": 1}, "bool": true} {
		args := map[string]any{"k": value}
		NormalizeScalarToArray(args, "k")
		if !reflect.DeepEqual(args["k"], value) {
			t.Fatalf("%s: k = %#v, want untouched %#v", name, args["k"], value)
		}
	}
	args := map[string]any{}
	NormalizeScalarToArray(args, "k")
	if len(args) != 0 {
		t.Fatalf("absent key was created: %#v", args)
	}
}
