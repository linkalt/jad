package tools

import (
	"fmt"
	"math/big"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/message"
)

func mustCompileTestValidator(t *testing.T, schema string) *SchemaValidator {
	t.Helper()
	v, err := CompileSchema([]byte(schema))
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	return v
}

func TestArgumentIssuesValidAndMalformedJSON(t *testing.T) {
	var nilValidator *SchemaValidator
	if _, err := nilValidator.validateArguments([]byte(`{}`), nil); err == nil {
		t.Fatal("nil validator succeeded")
	}

	v := mustCompileTestValidator(t, `{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"]}`)
	if _, err := v.validateArguments([]byte(`{"a":`), nil); err == nil {
		t.Fatal("malformed JSON did not return decoding error")
	}

	issues, err := v.validateArguments([]byte(`{"a":1}`), nil)
	if err != nil {
		t.Fatalf("validateArguments(valid) error = %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("validateArguments(valid) = %#v, want empty", issues)
	}
	if lines := DescribeArgumentIssues(issues); len(lines) != 0 {
		t.Fatalf("DescribeArgumentIssues(empty) = %#v, want empty", lines)
	}
}

func TestArgumentIssuesTranslationTable(t *testing.T) {
	cases := []struct {
		name     string
		schema   string
		instance string
		wantLine string
	}{
		{
			name:     "type",
			schema:   `{"type":"object","properties":{"wait_ms":{"type":"integer"}}}`,
			instance: `{"wait_ms":"10"}`,
			wantLine: `wait_ms: got "10"; want integer`,
		},
		{
			name:     "type union preserves schema order",
			schema:   `{"type":["string","null"]}`,
			instance: `1`,
			wantLine: `got 1; want string or null`,
		},
		{
			name:     "required with type and description first sentence",
			schema:   `{"type":"object","properties":{"code":{"type":"string","description":"Program source, run by the interpreter named by lang. Extra sentence."}},"required":["code"]}`,
			instance: `{}`,
			wantLine: `code: missing; want string (Program source, run by the interpreter named by lang)`,
		},
		{
			name:     "enum without close match",
			schema:   `{"type":"object","properties":{"action":{"type":"string","enum":["read","update","drop","get","list","find","clear"]}}}`,
			instance: `{"action":"fetch"}`,
			wantLine: `action: got "fetch"; want one of: read, update, drop, get, list, find, clear`,
		},
		{
			name:     "enum with single-rune prefix match (distance > 2)",
			schema:   `{"type":"object","properties":{"action":{"type":"string","enum":["create","get","list"]}}}`,
			instance: `{"action":"c"}`,
			wantLine: `action: got "c"; want one of: create, get, list; did you mean "create"?`,
		},
		{
			name:     "enum empty string makes no closest-name guess",
			schema:   `{"type":"object","properties":{"action":{"type":"string","enum":["create","get"]}}}`,
			instance: `{"action":""}`,
			wantLine: `action: got ""; want one of: create, get`,
		},
		{
			name:     "additionalProperties with single-rune prefix match",
			schema:   `{"type":"object","properties":{"create":{"type":"string"},"get":{"type":"string"}},"additionalProperties":false}`,
			instance: `{"c":"x"}`,
			wantLine: `c: unknown property; did you mean "create"?`,
		},
		{
			name:     "enum with valid edit-distance-1 match",
			schema:   `{"type":"object","properties":{"action":{"type":"string","enum":["read","update","drop","get","list","find","clear"]}}}`,
			instance: `{"action":"updat"}`,
			wantLine: `action: got "updat"; want one of: read, update, drop, get, list, find, clear; did you mean "update"?`,
		},
		{
			name:     "enum with case-insensitive match",
			schema:   `{"type":"object","properties":{"action":{"type":"string","enum":["read","update"]}}}`,
			instance: `{"action":"READ"}`,
			wantLine: `action: got "READ"; want one of: read, update; did you mean "read"?`,
		},
		{
			name:     "const mismatch with prefix hint",
			schema:   `{"type":"object","properties":{"operation":{"const":"create"}}}`,
			instance: `{"operation":"creat"}`,
			wantLine: `operation: got "creat"; want "create"; did you mean "create"?`,
		},
		{
			name:     "const mismatch without close hint",
			schema:   `{"type":"object","properties":{"operation":{"const":"create"}}}`,
			instance: `{"operation":"zzz"}`,
			wantLine: `operation: got "zzz"; want "create"`,
		},
		{
			name:     "additionalProperties with closest allowed name",
			schema:   `{"type":"object","properties":{"action":{"type":"string"},"task":{"type":"string"},"path":{"type":"string"}},"additionalProperties":false}`,
			instance: `{"taks":"T-1"}`,
			wantLine: `taks: unknown property; did you mean "task"?`,
		},
		{
			name:     "additionalProperties lists allowed names in schema order",
			schema:   `{"type":"object","properties":{"action":{"type":"string"},"task":{"type":"string"},"path":{"type":"string"}},"additionalProperties":false}`,
			instance: `{"foo":1}`,
			wantLine: `foo: unknown property; allowed: action, task, path`,
		},
		{
			name:     "additionalProperties caps allowed names at 12",
			schema:   `{"type":"object","properties":{"p1":{"type":"string"},"p2":{"type":"string"},"p3":{"type":"string"},"p4":{"type":"string"},"p5":{"type":"string"},"p6":{"type":"string"},"p7":{"type":"string"},"p8":{"type":"string"},"p9":{"type":"string"},"p10":{"type":"string"},"p11":{"type":"string"},"p12":{"type":"string"},"p13":{"type":"string"},"p14":{"type":"string"}},"additionalProperties":false}`,
			instance: `{"zzz":1}`,
			wantLine: `zzz: unknown property; allowed: p1, p2, p3, p4, p5, p6, p7, p8, p9, p10, p11, p12 (+2 more)`,
		},
		{
			name:     "pattern with description hint preserving e.g.",
			schema:   `{"type":"object","properties":{"task":{"type":"string","pattern":"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$","description":"Task key, e.g. T-023."}}}`,
			instance: `{"task":"T 1"}`,
			wantLine: `task: got "T 1"; want a string matching ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$; Task key, e.g. T-023.`,
		},
		{
			name:     "pattern without description",
			schema:   `{"type":"object","properties":{"code":{"type":"string","pattern":"^a"}}}`,
			instance: `{"code":"b"}`,
			wantLine: `code: got "b"; want a string matching ^a`,
		},
		{
			name:     "minimum",
			schema:   `{"type":"object","properties":{"ids":{"type":"array","items":{"type":"integer","minimum":1}}}}`,
			instance: `{"ids":[1,0]}`,
			wantLine: `ids[1]: got 0; want >= 1`,
		},
		{
			name:     "maximum",
			schema:   `{"type":"integer","maximum":1}`,
			instance: `5`,
			wantLine: `got 5; want <= 1`,
		},
		{
			name:     "exclusiveMinimum",
			schema:   `{"type":"number","exclusiveMinimum":1}`,
			instance: `1`,
			wantLine: `got 1; want > 1`,
		},
		{
			name:     "exclusiveMaximum",
			schema:   `{"type":"number","exclusiveMaximum":1}`,
			instance: `1`,
			wantLine: `got 1; want < 1`,
		},
		{
			name:     "fractional minimum",
			schema:   `{"type":"number","minimum":0.5}`,
			instance: `0`,
			wantLine: `got 0; want >= 0.5`,
		},
		{
			name:     "multipleOf",
			schema:   `{"type":"integer","multipleOf":2}`,
			instance: `3`,
			wantLine: `got 3; want multiple of 2`,
		},
		{
			name:     "minLength",
			schema:   `{"type":"string","minLength":2}`,
			instance: `""`,
			wantLine: `got ""; want at least 2 characters`,
		},
		{
			name:     "maxLength",
			schema:   `{"type":"string","maxLength":2}`,
			instance: `"abc"`,
			wantLine: `got "abc"; want at most 2 characters`,
		},
		{
			name:     "minItems",
			schema:   `{"type":"array","minItems":2}`,
			instance: `[1]`,
			wantLine: `got 1 item; want at least 2`,
		},
		{
			name:     "maxItems",
			schema:   `{"type":"object","properties":{"items":{"type":"array","maxItems":2}}}`,
			instance: `{"items":[1,2,3]}`,
			wantLine: `items: got 3 items; want at most 2`,
		},
		{
			name:     "minProperties",
			schema:   `{"type":"object","minProperties":1}`,
			instance: `{}`,
			wantLine: `got 0 properties; want at least 1`,
		},
		{
			name:     "maxProperties",
			schema:   `{"type":"object","maxProperties":0}`,
			instance: `{"a":1}`,
			wantLine: `got 1 property; want at most 0`,
		},
		{
			name:     "uniqueItems",
			schema:   `{"type":"array","uniqueItems":true}`,
			instance: `[1,1]`,
			wantLine: `got [1,1]; want unique items; items 0 and 1 are identical`,
		},
		{
			name:     "propertyNames",
			schema:   `{"type":"object","propertyNames":{"maxLength":1}}`,
			instance: `{"ab":1}`,
			wantLine: `ab: got "ab"; want at most 1 character`,
		},
		{
			name:     "contains",
			schema:   `{"type":"array","contains":{"type":"string"}}`,
			instance: `[1]`,
			wantLine: `got [1]; want at least 1 item matching string`,
		},
		{
			name:     "falseSchema",
			schema:   `{"type":"object","properties":{"x":false}}`,
			instance: `{"x":1}`,
			wantLine: `x: not allowed here`,
		},
		{
			name:     "not",
			schema:   `{"type":"object","properties":{"x":{"not":{"type":"string"}}}}`,
			instance: `{"x":"hi"}`,
			wantLine: `x: not allowed here`,
		},
		{
			name:     "unhandled keyword fallback (minContains)",
			schema:   `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"arr":{"type":"array","contains":{"type":"string"},"minContains":2}}}`,
			instance: `{"arr":["a"]}`,
			wantLine: `arr: min 2 items required to match contains schema, but matched 1 items at 0`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := mustCompileTestValidator(t, tc.schema)
			issues, err := v.validateArguments([]byte(tc.instance), nil)
			if err != nil {
				t.Fatalf("validateArguments() error = %v", err)
			}
			lines := DescribeArgumentIssues(issues)
			if len(lines) != 1 || lines[0] != tc.wantLine {
				t.Fatalf("DescribeArgumentIssues() = %#v, want [%q]", lines, tc.wantLine)
			}
		})
	}
}

func TestArgumentIssuesConditionalsEnclosingAndLocalRefs(t *testing.T) {
	t.Run("then-only error drops AJV if-line and uses enclosing schema for placeholder", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{
				"operation":{"type":"string","enum":["create","get"]},
				"data":{"type":"object","description":"Record fields. Second sentence."}
			},
			"required":["operation"],
			"allOf":[
				{"if":{"properties":{"operation":{"const":"create"}}},"then":{"properties":{"data":{}},"required":["data"]}}
			]
		}`)
		issues, err := v.validateArguments([]byte(`{"operation":"create"}`), nil)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != "data: missing; want object (Record fields)" {
			t.Fatalf("lines = %#v, want [\"data: missing; want object (Record fields)\"]", lines)
		}
	})

	t.Run("then-only error uses local property metadata when informative and neutral fallback when undeclared", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{"mode":{"type":"string"}},
			"allOf":[
				{
					"if":{"properties":{"mode":{"const":"strict"}}},
					"then":{
						"properties":{"local_only":{"type":"integer","description":"Retry count."}},
						"required":["local_only","undeclared"]
					}
				}
			]
		}`)
		issues, err := v.validateArguments([]byte(`{"mode":"strict"}`), nil)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		want := []string{
			"local_only: missing; want integer (Retry count)",
			"undeclared: missing; want value",
		}
		if len(lines) != 2 || lines[0] != want[0] || lines[1] != want[1] {
			t.Fatalf("lines = %#v, want %#v", lines, want)
		}
	})

	t.Run("nested object and local ref metadata", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{
				"items":{"type":"array","items":{"$ref":"#/definitions/item"}}
			},
			"definitions":{
				"nonEmpty":{"type":"string","minLength":1,"description":"Non-empty label."},
				"item":{
					"type":"object",
					"properties":{
						"label":{"$ref":"#/definitions/nonEmpty"},
						"start":{"type":"integer","minimum":1,"description":"First line, 1-based."}
					},
					"required":["label","start"]
				}
			}
		}`)
		issues, err := v.validateArguments([]byte(`{"items":[{"label":"ok","start":1},{"label":"ok"}]}`), nil)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != "items[1].start: missing; want integer >= 1 (First line, 1-based)" {
			t.Fatalf("lines = %#v", lines)
		}

		issues2, err := v.validateArguments([]byte(`{"items":[{"start":1}]}`), nil)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines2 := DescribeArgumentIssues(issues2)
		if len(lines2) != 1 || lines2[0] != "items[0].label: missing; want string length >= 1 (Non-empty label)" {
			t.Fatalf("lines2 = %#v", lines2)
		}
	})
}

func TestArgumentIssuesMissingDistinctFromNull(t *testing.T) {
	v := mustCompileTestValidator(t, `{
		"type":"object",
		"properties":{"task":{"type":"string","description":"Task key."}},
		"required":["task"]
	}`)

	missingIssues, err := v.validateArguments([]byte(`{}`), nil)
	if err != nil {
		t.Fatalf("validateArguments(missing) error = %v", err)
	}
	if len(missingIssues) != 1 || missingIssues[0].Got != "" {
		t.Fatalf("missingIssues = %#v, want Got == \"\"", missingIssues)
	}
	if got := DescribeArgumentIssues(missingIssues); len(got) != 1 || got[0] != "task: missing; want string (Task key)" {
		t.Fatalf("missing lines = %#v", got)
	}

	nullIssues, err := v.validateArguments([]byte(`{"task":null}`), nil)
	if err != nil {
		t.Fatalf("validateArguments(null) error = %v", err)
	}
	if len(nullIssues) != 1 || nullIssues[0].Got != "null" {
		t.Fatalf("nullIssues = %#v, want Got == \"null\"", nullIssues)
	}
	if got := DescribeArgumentIssues(nullIssues); len(got) != 1 || got[0] != "task: got null; want string" {
		t.Fatalf("null lines = %#v", got)
	}
}

func TestArgumentIssuesAnyOfAndOneOf(t *testing.T) {
	t.Run("integer or patterned string union", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{
				"ids":{
					"type":"array",
					"items":{
						"anyOf":[
							{"type":"integer","minimum":1},
							{"type":"string","pattern":"^[1-9][0-9]*(-[1-9][0-9]*)?$"}
						]
					}
				}
			}
		}`)

		// Integer branch only -> minimum failure
		intIssues, err := v.validateArguments([]byte(`{"ids":[0]}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if lines := DescribeArgumentIssues(intIssues); len(lines) != 1 || lines[0] != `ids[0]: got 0; want >= 1` {
			t.Fatalf("intIssues lines = %#v", lines)
		}

		// Patterned string branch only -> pattern failure (NOT integer expectation)
		strIssues, err := v.validateArguments([]byte(`{"ids":["x"]}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if lines := DescribeArgumentIssues(strIssues); len(lines) != 1 || lines[0] != `ids[0]: got "x"; want a string matching ^[1-9][0-9]*(-[1-9][0-9]*)?$` {
			t.Fatalf("strIssues lines = %#v", lines)
		}

		// Boolean matches neither type -> combined expectation
		boolIssues, err := v.validateArguments([]byte(`{"ids":[true]}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if lines := DescribeArgumentIssues(boolIssues); len(lines) != 1 || lines[0] != `ids[0]: got true; want integer >= 1, or a string matching ^[1-9][0-9]*(-[1-9][0-9]*)?$` {
			t.Fatalf("boolIssues lines = %#v", lines)
		}
	})

	t.Run("unique branch with nested failure omits parent combinator", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"anyOf":[
				{"type":"string","minLength":2},
				{"type":"object","properties":{"n":{"type":"integer","minimum":1}},"required":["n"]}
			]
		}`)
		issues, err := v.validateArguments([]byte(`{"n":0}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `n: got 0; want >= 1` {
			t.Fatalf("lines = %#v, want [\"n: got 0; want >= 1\"]", lines)
		}
	})

	t.Run("ambiguous object union collapses to one line", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"anyOf":[
				{"properties":{"title":{}},"required":["title"]},
				{"properties":{"status":{}},"required":["status"]}
			]
		}`)
		issues, err := v.validateArguments([]byte(`{}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `got {}; want object with title, or object with status` {
			t.Fatalf("lines = %#v", lines)
		}
	})

	t.Run("overlapping oneOf", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{"oneOf":[{"type":"string"},{"type":"string","minLength":1}]}`)
		issues, err := v.validateArguments([]byte(`"x"`), nil)
		if err != nil {
			t.Fatal(err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `got "x"; want exactly one matching schema; matched multiple schemas` {
			t.Fatalf("lines = %#v", lines)
		}
	})

	t.Run("overlapping oneOf with three matching branches and controls", func(t *testing.T) {
		v3 := mustCompileTestValidator(t, `{"oneOf":[{"type":"string"},{"type":"string","minLength":1},{"type":"string","maxLength":5}]}`)
		issues, err := v3.validateArguments([]byte(`"x"`), nil)
		if err != nil {
			t.Fatal(err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `got "x"; want exactly one matching schema; matched multiple schemas` {
			t.Fatalf("3-branch overlap lines = %#v", lines)
		}

		v2 := mustCompileTestValidator(t, `{"oneOf":[{"type":"string"},{"type":"integer"}]}`)
		noMatchIssues, err := v2.validateArguments([]byte(`true`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := DescribeArgumentIssues(noMatchIssues); len(got) != 1 || got[0] != `got true; want string, or integer` {
			t.Fatalf("no-match lines = %#v", got)
		}
		validIssues, err := v2.validateArguments([]byte(`"ok"`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(validIssues) != 0 {
			t.Fatalf("valid non-overlap control = %#v, want empty", validIssues)
		}
	})

	t.Run("integer vs number in union", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"anyOf":[
				{"type":"integer","minimum":10},
				{"type":"number","maximum":0}
			]
		}`)
		// 1.5 is only compatible with number -> reports number branch's maximum error
		fracIssues, err := v.validateArguments([]byte(`1.5`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if lines := DescribeArgumentIssues(fracIssues); len(lines) != 1 || lines[0] != `got 1.5; want <= 0` {
			t.Fatalf("fracIssues lines = %#v", lines)
		}

		// 5 is compatible with both integer and number -> collapsed union expectation
		intIssues, err := v.validateArguments([]byte(`5`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if lines := DescribeArgumentIssues(intIssues); len(lines) != 1 || lines[0] != `got 5; want integer >= 10, or number <= 0` {
			t.Fatalf("intIssues lines = %#v", lines)
		}
	})
}

func TestArgumentIssuesSourceOrderingEscapedPathsAndDedupe(t *testing.T) {
	t.Run("numeric array order and nonalphabetical escaped keys with separate orderSource", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{
				"z":{"type":"integer"},
				"a":{"type":"object","properties":{"b":{"type":"integer"}}},
				"a.b":{"type":"integer"},
				"arr":{"type":"array","items":{"type":"integer"}},
				"norm":{"type":"integer"}
			},
			"required":["z","norm"],
			"additionalProperties":false
		}`)
		// Original source has z, a.b, a.b (nested), arr (with 11 items, #2 and #10 failing), and omits norm (added by normalization).
		orderSource := []byte(`{"z":"bad","a.b":"bad","a":{"b":"bad"},"arr":[1,2,"two",4,5,6,7,8,9,10,"ten"]}`)
		// Normalized JSON re-serialized alphabetically with norm added as wrong type.
		normalized := []byte(`{"a":{"b":"bad"},"a.b":"bad","arr":[1,2,"two",4,5,6,7,8,9,10,"ten"],"norm":"bad","z":"bad"}`)

		issues, err := v.validateArguments(normalized, orderSource)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		want := []string{
			`z: got "bad"; want integer`,
			`["a.b"]: got "bad"; want integer`,
			`a.b: got "bad"; want integer`,
			`arr[2]: got "two"; want integer`,
			`arr[10]: got "ten"; want integer`,
			`norm: got "bad"; want integer`,
		}
		if len(lines) != len(want) {
			t.Fatalf("got %d lines %#v, want %d %#v", len(lines), lines, len(want), want)
		}
		for i := range want {
			if lines[i] != want[i] {
				t.Fatalf("line %d = %q, want %q (all=%#v)", i, lines[i], want[i], lines)
			}
		}
	})

	t.Run("missing siblings go after positioned siblings at their container", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{
				"items":{
					"type":"array",
					"items":{
						"type":"object",
						"properties":{
							"start":{"type":"integer"},
							"end":{"type":"integer"}
						},
						"required":["start"]
					}
				},
				"tail":{"type":"integer"}
			}
		}`)
		raw := []byte(`{"items":[{"start":1,"end":"bad"},{"end":"bad"}],"tail":"bad"}`)
		issues, err := v.validateArguments(raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		lines := DescribeArgumentIssues(issues)
		want := []string{
			`items[0].end: got "bad"; want integer`,
			`items[1].end: got "bad"; want integer`,
			`items[1].start: missing; want integer`,
			`tail: got "bad"; want integer`,
		}
		if len(lines) != len(want) {
			t.Fatalf("got %#v, want %#v", lines, want)
		}
		for i := range want {
			if lines[i] != want[i] {
				t.Fatalf("line %d = %q, want %q", i, lines[i], want[i])
			}
		}
	})

	t.Run("deduplicates same path keeping one deterministic issue", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{"x":{"type":"string","minLength":3,"pattern":"^z"}},
			"allOf":[{"properties":{"x":{"maxLength":0}}}]
		}`)
		issues, err := v.validateArguments([]byte(`{"x":"ab"}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(issues) != 1 {
			t.Fatalf("len(issues) = %d (%#v), want 1 deduped issue", len(issues), issues)
		}
	})
}

func TestArgumentIssuesBoundsUTF8SingleLineAndHints(t *testing.T) {
	// Multibyte + newline safety + Got (60B), Want required (120B), line (200B), and 20-issue cap.
	longDesc := strings.Repeat("語", 60) + "\nSecond line."
	props := make([]string, 0, 25)
	vals := make([]string, 0, 25)
	for i := range 25 {
		props = append(props, fmt.Sprintf(`"k%02d":{"type":"integer"}`, i))
		vals = append(vals, fmt.Sprintf(`"k%02d":"bad\nline"`, i))
	}
	schema := fmt.Sprintf(`{
		"type":"object",
		"properties":{
			"req":{"type":"string","description":%q},
			"long":{"type":"integer"},
			%s
		},
		"required":["req"]
	}`, longDesc, strings.Join(props, ","))
	longStr := strings.Repeat("界", 40) + "\nmore"
	raw := fmt.Sprintf(`{"long":%q,%s}`, longStr, strings.Join(vals, ","))

	v := mustCompileTestValidator(t, schema)
	issues, err := v.validateArguments([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Total deduped issues: 25 + long + req = 27. All 27 must remain in issues for counting!
	if len(issues) != 27 {
		t.Fatalf("len(issues) = %d, want 27", len(issues))
	}
	if len(issues[0].Got) > maxArgumentIssueGotBytes || !utf8.ValidString(issues[0].Got) {
		t.Fatalf("Got bound/UTF-8 violated: len=%d valid=%v %q", len(issues[0].Got), utf8.ValidString(issues[0].Got), issues[0].Got)
	}
	reqIssue := issues[len(issues)-1]
	if len(reqIssue.Want) > maxArgumentIssueRequiredWantBytes || !utf8.ValidString(reqIssue.Want) {
		t.Fatalf("Required Want bound/UTF-8 violated: len=%d valid=%v %q", len(reqIssue.Want), utf8.ValidString(reqIssue.Want), reqIssue.Want)
	}

	lines := DescribeArgumentIssues(issues)
	if len(lines) != maxArgumentIssues+1 {
		t.Fatalf("len(lines) = %d, want %d", len(lines), maxArgumentIssues+1)
	}
	if lines[maxArgumentIssues] != "7 more issues omitted" {
		t.Fatalf("omitted line = %q, want %q", lines[maxArgumentIssues], "7 more issues omitted")
	}
	for i, line := range lines {
		if len(line) > maxArgumentIssueLineBytes || !utf8.ValidString(line) || strings.ContainsAny(line, "\n\r\t\u2028\u2029") {
			t.Fatalf("line %d violated bounds/single-line/UTF-8: len=%d valid=%v %q", i, len(line), utf8.ValidString(line), line)
		}
	}
}

func TestArgumentIssuesRetainsUnknownPropertyForHints(t *testing.T) {
	v := mustCompileTestValidator(t, `{"type":"object","properties":{"code":{"type":"string"}},"additionalProperties":false}`)
	issues, err := v.validateArguments([]byte(`{"command":"ls"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].unknownProperty != "command" {
		t.Fatalf("issues = %#v, want unknownProperty == \"command\"", issues)
	}
	hinted := applyArgumentIssueHints(issues, map[string]string{"command": "send code instead"})
	lines := DescribeArgumentIssues(hinted)
	if len(lines) != 1 || lines[0] != "command: unknown property; send code instead" {
		t.Fatalf("lines = %#v", lines)
	}
	// Original slice was not mutated.
	if orig := DescribeArgumentIssues(issues); orig[0] == lines[0] {
		t.Fatalf("original issues mutated: %#v", orig)
	}
}

func TestArgumentIssuesUnionCyclesAndRecursiveSchemas(t *testing.T) {
	t.Run("same-instance local ref back to enclosing union terminates safely", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{"anyOf":[{"type":"string","minLength":2},{"$ref":"#"}]}`)

		issuesNum, err := v.validateArguments([]byte(`123`), nil)
		if err != nil {
			t.Fatalf("validateArguments(123) error = %v", err)
		}
		linesNum := DescribeArgumentIssues(issuesNum)
		if len(linesNum) != 1 || linesNum[0] != `got 123; want string length >= 2, or value` {
			t.Fatalf("linesNum = %#v", linesNum)
		}

		// Even when branch 0 accepts strings, the cyclic ref branch is unknown so the translator stays conservative.
		issuesShort, err := v.validateArguments([]byte(`"a"`), nil)
		if err != nil {
			t.Fatalf("validateArguments(short) error = %v", err)
		}
		linesShort := DescribeArgumentIssues(issuesShort)
		if len(linesShort) != 1 || linesShort[0] != `got "a"; want string length >= 2, or value` {
			t.Fatalf("linesShort = %#v", linesShort)
		}
	})

	t.Run("indirect combinator and ref cycle terminates with combined diagnostic", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"definitions":{
				"a":{"anyOf":[{"type":"integer","minimum":10},{"$ref":"#/definitions/b"}]},
				"b":{"allOf":[{"type":"integer"},{"$ref":"#/definitions/a"}]}
			},
			"$ref":"#/definitions/a"
		}`)
		issues, err := v.validateArguments([]byte(`5`), nil)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || !strings.HasPrefix(lines[0], `got 5; want `) || strings.Contains(lines[0], "RefCycle") || strings.Contains(lines[0], "causing reference cycle") {
			t.Fatalf("lines = %#v", lines)
		}
	})

	t.Run("legitimate recursive schema descending into instance children reports nested failure", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{
				"name":{"type":"string","minLength":1},
				"child":{"anyOf":[{"type":"null"},{"$ref":"#"}]}
			},
			"required":["name"]
		}`)

		validIssues, err := v.validateArguments([]byte(`{"name":"root","child":{"name":"leaf","child":null}}`), nil)
		if err != nil {
			t.Fatalf("validateArguments(valid) error = %v", err)
		}
		if len(validIssues) != 0 {
			t.Fatalf("validIssues = %#v, want empty", validIssues)
		}

		issues, err := v.validateArguments([]byte(`{"name":"root","child":{"name":"ok","child":{"child":null}}}`), nil)
		if err != nil {
			t.Fatalf("validateArguments(nested invalid) error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `child.child.name: missing; want string length >= 1` {
			t.Fatalf("lines = %#v, want [child.child.name: missing; want string length >= 1]", lines)
		}
	})

	t.Run("recursive union without explicit object type still reports child leaf failure", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"definitions":{
				"node":{
					"anyOf":[
						{"type":"string","minLength":2},
						{
							"allOf":[
								{"type":"object"},
								{
									"properties":{
										"label":{"type":"string"},
										"next":{"$ref":"#/definitions/node"}
									},
									"required":["label","next"]
								}
							]
						}
					]
				}
			},
			"$ref":"#/definitions/node"
		}`)
		issues, err := v.validateArguments([]byte(`{"label":"ok","next":"x"}`), nil)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `next: got "x"; want at least 2 characters` {
			t.Fatalf("lines = %#v, want [next: got \"x\"; want at least 2 characters]", lines)
		}
	})
}

func TestArgumentIssuesExactNumericBounds(t *testing.T) {
	t.Run("high-precision decimal minimum and valid boundary control", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{"type":"number","minimum":0.10000000000000000001}`)

		issues, err := v.validateArguments([]byte(`0.1`), nil)
		if err != nil {
			t.Fatalf("validateArguments(0.1) error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `got 0.1; want >= 0.10000000000000000001` {
			t.Fatalf("lines = %#v, want [got 0.1; want >= 0.10000000000000000001]", lines)
		}

		validIssues, err := v.validateArguments([]byte(`0.10000000000000000001`), nil)
		if err != nil {
			t.Fatalf("validateArguments(boundary) error = %v", err)
		}
		if len(validIssues) != 0 {
			t.Fatalf("validIssues = %#v, want empty", validIssues)
		}
	})

	t.Run("exponent notation preserved through local ref", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"type":"object",
			"properties":{"eps":{"$ref":"#/definitions/tiny"}},
			"definitions":{"tiny":{"type":"number","minimum":1e-20}}
		}`)

		issues, err := v.validateArguments([]byte(`{"eps":0}`), nil)
		if err != nil {
			t.Fatalf("validateArguments(0) error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `eps: got 0; want >= 1e-20` {
			t.Fatalf("lines = %#v, want [eps: got 0; want >= 1e-20]", lines)
		}

		validIssues, err := v.validateArguments([]byte(`{"eps":1e-20}`), nil)
		if err != nil {
			t.Fatalf("validateArguments(1e-20) error = %v", err)
		}
		if len(validIssues) != 0 {
			t.Fatalf("validIssues = %#v, want empty", validIssues)
		}
	})

	t.Run("overlong numeric bound falls back to truthful neutral comparison", func(t *testing.T) {
		overlongBound := "0." + strings.Repeat("0", 110) + "1"
		v := mustCompileTestValidator(t, fmt.Sprintf(`{"type":"number","minimum":%s}`, overlongBound))

		issues, err := v.validateArguments([]byte(`0`), nil)
		if err != nil {
			t.Fatalf("validateArguments(0) error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `got 0; want a larger value` {
			t.Fatalf("lines = %#v, want [got 0; want a larger value]", lines)
		}
	})

	t.Run("exact rational fallback without schema spelling", func(t *testing.T) {
		r, ok := new(big.Rat).SetString("0.10000000000000000001")
		if !ok {
			t.Fatal("SetString failed")
		}
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", r); got != ">= 0.10000000000000000001" {
			t.Fatalf("formatNumericComparisonWant(terminating) = %q", got)
		}
		third := big.NewRat(1, 3)
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", third); got != ">= 1/3" {
			t.Fatalf("formatNumericComparisonWant(1/3) = %q", got)
		}
		huge := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(big.NewInt(10), big.NewInt(50), nil))
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", huge); got != "a larger value" {
			t.Fatalf("formatNumericComparisonWant(1e-50 fallback) = %q", got)
		}
	})

	t.Run("large-rational magnitude guard bounds work while preserving exact caps", func(t *testing.T) {
		// Exact 80-digit integer (10^80 - 1, BitLen == 266) passes guard; 10^80 (81 digits) falls back.
		ten := big.NewInt(10)
		maxInt := new(big.Int).Sub(new(big.Int).Exp(ten, big.NewInt(80), nil), big.NewInt(1))
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", new(big.Rat).SetInt(maxInt)); got != ">= "+maxInt.String() {
			t.Fatalf("formatNumericComparisonWant(10^80-1) = %q", got)
		}
		overInt := new(big.Int).Exp(ten, big.NewInt(80), nil)
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", new(big.Rat).SetInt(overInt)); got != "a larger value" {
			t.Fatalf("formatNumericComparisonWant(10^80) = %q", got)
		}

		// Exact 40-digit terminating decimal (10^-40, Denom BitLen == 133) passes guard.
		exactScale40 := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(ten, big.NewInt(40), nil))
		wantScale40 := ">= 0." + strings.Repeat("0", 39) + "1"
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", exactScale40); got != wantScale40 {
			t.Fatalf("formatNumericComparisonWant(1e-40) = %q, want %q", got, wantScale40)
		}

		// Scale > 40 but compact fraction fits within 40 bytes (1/2^41, 1/5^41).
		pow2_41 := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Lsh(big.NewInt(1), 41))
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", pow2_41); got != ">= 1/2199023255552" {
			t.Fatalf("formatNumericComparisonWant(1/2^41) = %q", got)
		}
		pow5_41 := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(big.NewInt(5), big.NewInt(41), nil))
		if got := formatNumericComparisonWant(nil, "", "minimum", ">=", pow5_41); got != ">= 1/45474735088646411895751953125" {
			t.Fatalf("formatNumericComparisonWant(1/5^41) = %q", got)
		}

		// Huge denominators/numerators exceeding BitLen caps fall back cleanly to neutral text.
		hugeCases := []struct {
			name string
			op   string
			rat  *big.Rat
			want string
		}{
			{
				name: "huge power-of-2 denominator",
				op:   ">=",
				rat:  new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Lsh(big.NewInt(1), 2000)),
				want: "a larger value",
			},
			{
				name: "huge power-of-5 denominator",
				op:   "<=",
				rat:  new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(big.NewInt(5), big.NewInt(1000), nil)),
				want: "a smaller value",
			},
			{
				name: "huge decimal denominator",
				op:   "multiple of",
				rat:  new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(ten, big.NewInt(1000), nil)),
				want: "a valid multiple",
			},
			{
				name: "huge integer",
				op:   ">",
				rat:  new(big.Rat).SetInt(new(big.Int).Exp(ten, big.NewInt(2000), nil)),
				want: "a larger value",
			},
			{
				name: "huge numerator with non-terminating denominator",
				op:   "<",
				rat:  new(big.Rat).SetFrac(new(big.Int).Exp(ten, big.NewInt(70), nil), big.NewInt(3)),
				want: "a smaller value",
			},
		}
		for _, tc := range hugeCases {
			if got := formatNumericComparisonWant(nil, "", "minimum", tc.op, tc.rat); got != tc.want {
				t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
			}
		}
	})
}

func TestArgumentIssuesLegacyAndModernExclusiveBounds(t *testing.T) {
	t.Run("legacy boolean exclusiveMinimum and exclusiveMaximum in union and required", func(t *testing.T) {
		vUnion := mustCompileTestValidator(t, `{
			"$schema":"http://json-schema.org/draft-04/schema#",
			"anyOf":[
				{"type":"number","minimum":1,"exclusiveMinimum":true},
				{"type":"string","minLength":2}
			]
		}`)

		// Incompatible value triggers the combined union summary from summarizeSchemaExpectation.
		issuesUnion, err := vUnion.validateArguments([]byte(`true`), nil)
		if err != nil {
			t.Fatalf("validateArguments(true) error = %v", err)
		}
		linesUnion := DescribeArgumentIssues(issuesUnion)
		if len(linesUnion) != 1 || linesUnion[0] != `got true; want number > 1, or string length >= 2` {
			t.Fatalf("linesUnion = %#v", linesUnion)
		}
		// Boundary value matching only the numeric branch focuses on the leaf comparison detail.
		issuesAtBoundary, err := vUnion.validateArguments([]byte(`1`), nil)
		if err != nil {
			t.Fatalf("validateArguments(1) error = %v", err)
		}
		linesAtBoundary := DescribeArgumentIssues(issuesAtBoundary)
		if len(linesAtBoundary) != 1 || linesAtBoundary[0] != `got 1; want > 1` {
			t.Fatalf("linesAtBoundary = %#v", linesAtBoundary)
		}
		if valid, err := vUnion.validateArguments([]byte(`1.5`), nil); err != nil || len(valid) != 0 {
			t.Fatalf("validateArguments(1.5) = (%#v, %v), want valid", valid, err)
		}

		// Two compatible numeric branches render the combined legacy-boolean union summary.
		vNumericUnion := mustCompileTestValidator(t, `{
			"$schema":"http://json-schema.org/draft-04/schema#",
			"anyOf":[
				{"type":"number","minimum":1,"exclusiveMinimum":true},
				{"type":"number","maximum":0,"exclusiveMaximum":false}
			]
		}`)
		issuesNumUnion, err := vNumericUnion.validateArguments([]byte(`0.5`), nil)
		if err != nil {
			t.Fatalf("validateArguments(0.5) error = %v", err)
		}
		linesNumUnion := DescribeArgumentIssues(issuesNumUnion)
		if len(linesNumUnion) != 1 || linesNumUnion[0] != `got 0.5; want number > 1, or number <= 0` {
			t.Fatalf("linesNumUnion = %#v", linesNumUnion)
		}

		vRequired := mustCompileTestValidator(t, `{
			"$schema":"http://json-schema.org/draft-04/schema#",
			"type":"object",
			"properties":{
				"minStrict":{"type":"number","minimum":1,"exclusiveMinimum":true},
				"minInclusive":{"type":"number","minimum":1,"exclusiveMinimum":false},
				"maxStrict":{"type":"number","maximum":5,"exclusiveMaximum":true},
				"maxInclusive":{"type":"number","maximum":5,"exclusiveMaximum":false}
			},
			"required":["minStrict","minInclusive","maxStrict","maxInclusive"]
		}`)

		issuesMissing, err := vRequired.validateArguments([]byte(`{}`), nil)
		if err != nil {
			t.Fatalf("validateArguments({}) error = %v", err)
		}
		linesMissing := DescribeArgumentIssues(issuesMissing)
		wantMissing := []string{
			`maxInclusive: missing; want number <= 5`,
			`maxStrict: missing; want number < 5`,
			`minInclusive: missing; want number >= 1`,
			`minStrict: missing; want number > 1`,
		}
		if len(linesMissing) != len(wantMissing) {
			t.Fatalf("linesMissing = %#v, want %#v", linesMissing, wantMissing)
		}
		for i := range wantMissing {
			if linesMissing[i] != wantMissing[i] {
				t.Fatalf("linesMissing[%d] = %q, want %q", i, linesMissing[i], wantMissing[i])
			}
		}

		// Valid and invalid direct-comparison decisions stay exact and unchanged.
		if valid, err := vRequired.validateArguments([]byte(`{"minStrict":1.1,"minInclusive":1,"maxStrict":4.9,"maxInclusive":5}`), nil); err != nil || len(valid) != 0 {
			t.Fatalf("validateArguments(valid boundary) = (%#v, %v), want valid", valid, err)
		}
		issuesDirect, err := vRequired.validateArguments([]byte(`{"minStrict":1,"minInclusive":0,"maxStrict":5,"maxInclusive":6}`), nil)
		if err != nil {
			t.Fatalf("validateArguments(direct invalid) error = %v", err)
		}
		linesDirect := DescribeArgumentIssues(issuesDirect)
		wantDirect := []string{
			`minStrict: got 1; want > 1`,
			`minInclusive: got 0; want >= 1`,
			`maxStrict: got 5; want < 5`,
			`maxInclusive: got 6; want <= 5`,
		}
		if len(linesDirect) != len(wantDirect) {
			t.Fatalf("linesDirect = %#v, want %#v", linesDirect, wantDirect)
		}
		for i := range wantDirect {
			if linesDirect[i] != wantDirect[i] {
				t.Fatalf("linesDirect[%d] = %q, want %q", i, linesDirect[i], wantDirect[i])
			}
		}
	})

	t.Run("orphan boolean without type or sibling omits invented bound", func(t *testing.T) {
		// Uncompiled/schema-map summary path when an orphan boolean appears without a sibling bound.
		summary := summarizeSchemaExpectation(nil, map[string]any{
			"type":             "number",
			"exclusiveMinimum": true,
			"exclusiveMaximum": false,
		}, nil, 0)
		if summary != "number" {
			t.Fatalf("summarizeSchemaExpectation(orphan bools) = %q, want %q", summary, "number")
		}
		summaryNoType := summarizeSchemaExpectation(nil, map[string]any{
			"exclusiveMinimum": true,
		}, nil, 0)
		if summaryNoType != "number" {
			t.Fatalf("summarizeSchemaExpectation(orphan bool without type) = %q, want %q", summaryNoType, "number")
		}
		v := mustCompileTestValidator(t, `{
			"$schema":"http://json-schema.org/draft-04/schema#",
			"anyOf":[
				{"type":"number","minimum":1,"exclusiveMinimum":true},
				{"type":"boolean"}
			]
		}`)
		issues, err := v.validateArguments([]byte(`"bad"`), nil)
		if err != nil {
			t.Fatalf("validateArguments() error = %v", err)
		}
		lines := DescribeArgumentIssues(issues)
		if len(lines) != 1 || lines[0] != `got "bad"; want number > 1, or boolean` {
			t.Fatalf("lines = %#v", lines)
		}
		if valid, err := v.validateArguments([]byte(`2`), nil); err != nil || len(valid) != 0 {
			t.Fatalf("validateArguments(2) = (%#v, %v), want valid", valid, err)
		}
	})

	t.Run("modern numeric exclusive bounds preserve exact spellings in union and direct checks", func(t *testing.T) {
		v := mustCompileTestValidator(t, `{
			"anyOf":[
				{"type":"number","exclusiveMinimum":1e-20,"exclusiveMaximum":5.5},
				{"type":"boolean"}
			]
		}`)
		issuesUnion, err := v.validateArguments([]byte(`"bad"`), nil)
		if err != nil {
			t.Fatalf("validateArguments(bad) error = %v", err)
		}
		linesUnion := DescribeArgumentIssues(issuesUnion)
		if len(linesUnion) != 1 || linesUnion[0] != `got "bad"; want number > 1e-20, < 5.5, or boolean` {
			t.Fatalf("linesUnion = %#v", linesUnion)
		}
		if valid, err := v.validateArguments([]byte(`1`), nil); err != nil || len(valid) != 0 {
			t.Fatalf("validateArguments(1) = (%#v, %v), want valid", valid, err)
		}

		vDirect := mustCompileTestValidator(t, `{"type":"number","exclusiveMinimum":1e-20,"exclusiveMaximum":5.5}`)
		issuesMin, err := vDirect.validateArguments([]byte(`1e-20`), nil)
		if err != nil {
			t.Fatalf("validateArguments(1e-20) error = %v", err)
		}
		if lines := DescribeArgumentIssues(issuesMin); len(lines) != 1 || lines[0] != `got 1e-20; want > 1e-20` {
			t.Fatalf("linesMin = %#v", lines)
		}
		issuesMax, err := vDirect.validateArguments([]byte(`5.5`), nil)
		if err != nil {
			t.Fatalf("validateArguments(5.5) error = %v", err)
		}
		if lines := DescribeArgumentIssues(issuesMax); len(lines) != 1 || lines[0] != `got 5.5; want < 5.5` {
			t.Fatalf("linesMax = %#v", lines)
		}
	})
}

type fakeSecretErrorKind struct {
	text string
}

func (k fakeSecretErrorKind) KeywordPath() []string { return []string{"x-fake"} }
func (k fakeSecretErrorKind) LocalizedString(_ *message.Printer) string {
	return k.text
}

func TestWithOmittedArgumentValues(t *testing.T) {
	var nilValidator *SchemaValidator
	if nilValidator.WithOmittedArgumentValues("assets") != nil {
		t.Fatal("nil.WithOmittedArgumentValues() != nil")
	}

	schema := `{
		"type": "object",
		"properties": {
			"input": {"type": "array", "items": {"type": "string"}},
			"assets": {
				"type": "object",
				"minProperties": 1,
				"additionalProperties": {
					"type": "object",
					"properties": {
						"format": {"type": "string", "enum": ["png", "jpg", "jpeg"]},
						"data_base64": {"type": "string", "pattern": "^[A-Za-z0-9+/=]+$"}
					},
					"required": ["format", "data_base64"],
					"additionalProperties": false
				}
			},
			"assets2": {"type": "string"},
			"other": {
				"type": "object",
				"properties": {
					"assets": {"type": "string"}
				}
			}
		},
		"required": ["input"],
		"additionalProperties": false
	}`
	base := mustCompileTestValidator(t, schema)
	opted := base.WithOmittedArgumentValues("assets")
	if opted == base {
		t.Fatal("WithOmittedArgumentValues returned receiver instead of shallow copy")
	}

	// Original shared validator stays unaffected.
	baseIssues, err := base.validateArguments([]byte(`{"input":["ok"],"assets":{"u-1":{"format":"gif","data_base64":"Q0FOQVJZ"}}}`), nil)
	if err != nil {
		t.Fatalf("base.validateArguments() error = %v", err)
	}
	if lines := DescribeArgumentIssues(baseIssues); len(lines) != 1 || lines[0] != `assets["u-1"].format: got "gif"; want one of: png, jpg, jpeg` {
		t.Fatalf("base lines = %#v", lines)
	}

	// Opted-in validator omits protected Got values at assets and descendants,
	// preserves true missing fields, preserves unrelated bad fields, and does
	// not match sibling prefix keys (assets2) or nested same-named keys (other.assets).
	optedIssues, err := opted.validateArguments([]byte(`{
		"input": 123,
		"assets": {"u-1": {"data_base64": "SECRET_DATA"}},
		"assets2": 456,
		"other": {"assets": 789}
	}`), nil)
	if err != nil {
		t.Fatalf("opted.validateArguments() error = %v", err)
	}
	lines := DescribeArgumentIssues(optedIssues)
	wantLines := []string{
		`input: got 123; want array`,
		`assets["u-1"].data_base64: got <omitted>; want a string matching ^[A-Za-z0-9+/=]+$`,
		`assets["u-1"].format: missing; want one of: png, jpg, jpeg`,
		`assets2: got 456; want string`,
		`other.assets: got 789; want string`,
	}
	if len(lines) != len(wantLines) {
		t.Fatalf("got %d lines %#v, want %d %#v", len(lines), lines, len(wantLines), wantLines)
	}
	for i := range wantLines {
		if lines[i] != wantLines[i] {
			t.Fatalf("line[%d] = %q, want %q", i, lines[i], wantLines[i])
		}
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "SECRET_DATA") {
		t.Fatalf("protected value leaked in lines:\n%s", joined)
	}

	// Root issue on malformed argument omits the root payload.
	rootIssues, err := opted.validateArguments([]byte(`["SECRET_ROOT"]`), nil)
	if err != nil {
		t.Fatalf("opted.validateArguments(root array) error = %v", err)
	}
	rootLines := DescribeArgumentIssues(rootIssues)
	if len(rootLines) != 1 || rootLines[0] != `got <omitted>; want object` {
		t.Fatalf("rootLines = %#v", rootLines)
	}

	// Counts under a protected property keep their normal count rendering.
	countIssues, err := opted.validateArguments([]byte(`{"input":["ok"],"assets":{}}`), nil)
	if err != nil {
		t.Fatalf("opted.validateArguments(empty assets) error = %v", err)
	}
	countLines := DescribeArgumentIssues(countIssues)
	if len(countLines) != 1 || countLines[0] != `assets: got 0 properties; want at least 1` {
		t.Fatalf("countLines = %#v", countLines)
	}

	// Chained WithOmittedArgumentValues copies without mutating the intermediate validator.
	chained := opted.WithOmittedArgumentValues("assets2")
	optedAfter, err := opted.validateArguments([]byte(`{"input":["ok"],"assets2":42}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := DescribeArgumentIssues(optedAfter); len(got) != 1 || got[0] != `assets2: got 42; want string` {
		t.Fatalf("intermediate validator mutated: %#v", got)
	}
	chainedIssues, err := chained.validateArguments([]byte(`{"input":["ok"],"assets2":42,"assets":"SECRET"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := DescribeArgumentIssues(chainedIssues); len(got) != 2 || got[0] != `assets2: got <omitted>; want string` || got[1] != `assets: got <omitted>; want object` {
		t.Fatalf("chained issues = %#v", got)
	}
}

func TestProtectedFallbackProseIsNeutral(t *testing.T) {
	omitted := map[string]struct{}{"assets": {}}
	// Root fallback
	rootErr := &jsonschema.ValidationError{ErrorKind: fakeSecretErrorKind{text: `bad value "SECRET"`}}
	if got := formatArgumentIssue(fallbackArgumentIssue(rootErr, map[string]any{}, nil, omitted)); got != "does not match the schema" {
		t.Fatalf("protected root fallback = %q", got)
	}
	// Protected child fallback
	childErr := &jsonschema.ValidationError{
		InstanceLocation: []string{"assets", "u-1"},
		ErrorKind:        fakeSecretErrorKind{text: `bad value "SECRET"`},
	}
	inst := map[string]any{"assets": map[string]any{"u-1": "SECRET"}}
	if got := formatArgumentIssue(fallbackArgumentIssue(childErr, inst, nil, omitted)); got != `assets["u-1"]: does not match the schema` {
		t.Fatalf("protected child fallback = %q", got)
	}
	// Unprotected path and default translator preserve LocalizedString.
	otherErr := &jsonschema.ValidationError{
		InstanceLocation: []string{"input"},
		ErrorKind:        fakeSecretErrorKind{text: `custom library prose`},
	}
	if got := formatArgumentIssue(fallbackArgumentIssue(otherErr, map[string]any{"input": "x"}, nil, omitted)); got != `input: custom library prose` {
		t.Fatalf("unprotected fallback = %q", got)
	}
	if got := formatArgumentIssue(fallbackArgumentIssue(rootErr, map[string]any{}, nil, nil)); got != `bad value "SECRET"` {
		t.Fatalf("default root fallback = %q", got)
	}
}
