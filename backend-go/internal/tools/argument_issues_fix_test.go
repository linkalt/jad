package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestArgumentIssuesAllowedAndOneOf(t *testing.T) {
	t.Run("allowed set on <=12 properties and nil on >12", func(t *testing.T) {
		schema12 := `{
			"type": "object",
			"properties": {
				"p01": {"type":"string"}, "p02": {"type":"string"}, "p03": {"type":"string"}, "p04": {"type":"string"},
				"p05": {"type":"string"}, "p06": {"type":"string"}, "p07": {"type":"string"}, "p08": {"type":"string"},
				"p09": {"type":"string"}, "p10": {"type":"string"}, "p11": {"type":"string"}, "p12": {"type":"string"}
			},
			"additionalProperties": false
		}`
		v12 := mustCompileTestSchema(t, schema12)
		issues12, err := v12.Validate([]byte(`{"bogus": 1}`))
		if err != nil {
			t.Fatalf("Validate(12) error = %v", err)
		}
		if len(issues12) != 1 {
			t.Fatalf("issues12 len = %d, want 1", len(issues12))
		}
		want12 := []string{"p01", "p02", "p03", "p04", "p05", "p06", "p07", "p08", "p09", "p10", "p11", "p12"}
		if !slices.Equal(issues12[0].allowed, want12) {
			t.Fatalf("issues12[0].allowed = %v, want %v", issues12[0].allowed, want12)
		}

		schema13 := `{
			"type": "object",
			"properties": {
				"p01": {"type":"string"}, "p02": {"type":"string"}, "p03": {"type":"string"}, "p04": {"type":"string"},
				"p05": {"type":"string"}, "p06": {"type":"string"}, "p07": {"type":"string"}, "p08": {"type":"string"},
				"p09": {"type":"string"}, "p10": {"type":"string"}, "p11": {"type":"string"}, "p12": {"type":"string"},
				"p13": {"type":"string"}
			},
			"additionalProperties": false
		}`
		v13 := mustCompileTestSchema(t, schema13)
		issues13, err := v13.Validate([]byte(`{"bogus": 1}`))
		if err != nil {
			t.Fatalf("Validate(13) error = %v", err)
		}
		if len(issues13) != 1 {
			t.Fatalf("issues13 len = %d, want 1", len(issues13))
		}
		if issues13[0].allowed != nil {
			t.Fatalf("issues13[0].allowed = %v, want nil (>12)", issues13[0].allowed)
		}
	})

	t.Run("allowed cleared by RejectedProperties hint without mutating input", func(t *testing.T) {
		v := mustCompileTestSchema(t, `{"type":"object","properties":{"command":{"type":"string"},"cwd":{"type":"string"}},"additionalProperties":false}`)
		issues, err := v.Validate([]byte(`{"legacy": 1}`))
		if err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		if len(issues) != 1 || !slices.Equal(issues[0].allowed, []string{"command", "cwd"}) {
			t.Fatalf("unexpected initial issues = %+v", issues)
		}
		updated := ApplyArgumentIssueHints(issues, map[string]string{"legacy": "legacy was removed; use command"})
		if updated[0].allowed != nil {
			t.Fatalf("updated[0].allowed = %v, want nil", updated[0].allowed)
		}
		if updated[0].Hint != "legacy was removed; use command" {
			t.Fatalf("updated[0].Hint = %q", updated[0].Hint)
		}
		if !slices.Equal(issues[0].allowed, []string{"command", "cwd"}) {
			t.Fatalf("input issues mutated: %+v", issues[0].allowed)
		}
	})

	t.Run("allowed omitted when path covered by WithOmittedArgumentValues", func(t *testing.T) {
		v := mustCompileTestSchema(t, `{
			"type": "object",
			"properties": {
				"secret": {
					"type": "object",
					"properties": {"token": {"type": "string"}, "scope": {"type": "string"}},
					"additionalProperties": false
				},
				"public": {"type": "string"}
			},
			"additionalProperties": false
		}`).WithOmittedArgumentValues("secret")

		nestedIssues, err := v.Validate([]byte(`{"secret":{"bogus":"val"}}`))
		if err != nil {
			t.Fatalf("Validate(nested) error = %v", err)
		}
		if len(nestedIssues) != 1 || nestedIssues[0].allowed != nil {
			t.Fatalf("nested omitted issue should have nil allowed, got %+v", nestedIssues)
		}

		topIssues, err := v.Validate([]byte(`{"other": 1}`))
		if err != nil {
			t.Fatalf("Validate(top) error = %v", err)
		}
		if len(topIssues) != 1 || !slices.Equal(topIssues[0].allowed, []string{"secret", "public"}) {
			t.Fatalf("non-omitted path should retain allowed, got %+v", topIssues)
		}
	})

	t.Run("oneOf set on scalar enum <=12 and nil on >12, non-scalar, or omitted", func(t *testing.T) {
		vScalar := mustCompileTestSchema(t, `{"type":"object","properties":{"mode":{"enum":["a",1,true,null]}},"additionalProperties":false}`)
		issues, err := vScalar.Validate([]byte(`{"mode":"bad"}`))
		if err != nil {
			t.Fatalf("Validate(scalar enum) error = %v", err)
		}
		if len(issues) != 1 {
			t.Fatalf("issues len = %d, want 1", len(issues))
		}
		want := []any{"a", json.Number("1"), true, nil}
		if !reflect.DeepEqual(issues[0].oneOf, want) {
			t.Fatalf("issues[0].oneOf = %#v, want %#v", issues[0].oneOf, want)
		}

		// Boundary 12 values -> set; 13 values -> nil.
		vals12 := `["v01","v02","v03","v04","v05","v06","v07","v08","v09","v10","v11","v12"]`
		v12 := mustCompileTestSchema(t, fmt.Sprintf(`{"type":"object","properties":{"k":{"enum":%s}}}`, vals12))
		issues12, err := v12.Validate([]byte(`{"k":"x"}`))
		if err != nil {
			t.Fatalf("Validate(enum 12) error = %v", err)
		}
		if len(issues12) != 1 || len(issues12[0].oneOf) != 12 {
			t.Fatalf("enum 12 oneOf = %+v", issues12)
		}

		vals13 := `["v01","v02","v03","v04","v05","v06","v07","v08","v09","v10","v11","v12","v13"]`
		v13 := mustCompileTestSchema(t, fmt.Sprintf(`{"type":"object","properties":{"k":{"enum":%s}}}`, vals13))
		issues13, err := v13.Validate([]byte(`{"k":"x"}`))
		if err != nil {
			t.Fatalf("Validate(enum 13) error = %v", err)
		}
		if len(issues13) != 1 || issues13[0].oneOf != nil {
			t.Fatalf("enum 13 oneOf = %v, want nil", issues13[0].oneOf)
		}

		// Non-scalar enum -> nil.
		vNonScalar := mustCompileTestSchema(t, `{"type":"object","properties":{"k":{"enum":[{"a":1},"b"]}}}`)
		issuesNonScalar, err := vNonScalar.Validate([]byte(`{"k":"x"}`))
		if err != nil {
			t.Fatalf("Validate(non-scalar enum) error = %v", err)
		}
		if len(issuesNonScalar) != 1 || issuesNonScalar[0].oneOf != nil {
			t.Fatalf("non-scalar enum oneOf = %v, want nil", issuesNonScalar[0].oneOf)
		}

		// Omitted path (A5) -> nil.
		vOmitted := mustCompileTestSchema(t, `{"type":"object","properties":{"secret":{"enum":["alpha","beta"]}}}`).WithOmittedArgumentValues("secret")
		issuesOmitted, err := vOmitted.Validate([]byte(`{"secret":"gamma"}`))
		if err != nil {
			t.Fatalf("Validate(omitted enum) error = %v", err)
		}
		if len(issuesOmitted) != 1 || issuesOmitted[0].oneOf != nil || issuesOmitted[0].Got != omittedArgumentGot {
			t.Fatalf("omitted enum issue = %+v, want oneOf=nil and Got=<omitted>", issuesOmitted)
		}
	})
}

func TestArgumentIssuesFix(t *testing.T) {
	if got := argumentIssuesFix(nil); got != nil {
		t.Fatalf("argumentIssuesFix(nil) = %#v, want nil", got)
	}
	if got := argumentIssuesFix([]ArgumentIssue{{Path: "x"}}); got != nil {
		t.Fatalf("argumentIssuesFix(empty fix) = %#v, want nil", got)
	}
	if got := argumentIssuesFix([]ArgumentIssue{{allowed: []string{"a", "b"}}}); !reflect.DeepEqual(got, map[string]any{"allowed": []string{"a", "b"}}) {
		t.Fatalf("single allowed fix = %#v", got)
	}
	if got := argumentIssuesFix([]ArgumentIssue{{oneOf: []any{"x", "y"}}}); !reflect.DeepEqual(got, map[string]any{"one_of": []any{"x", "y"}}) {
		t.Fatalf("single oneOf fix = %#v", got)
	}
	shared := []ArgumentIssue{
		{Path: "u1", allowed: []string{"a", "b"}},
		{Path: "u2", allowed: []string{"a", "b"}},
	}
	if got := argumentIssuesFix(shared); !reflect.DeepEqual(got, map[string]any{"allowed": []string{"a", "b"}}) {
		t.Fatalf("shared allowed fix = %#v", got)
	}

	mixed := [][]ArgumentIssue{
		{{allowed: []string{"a", "b"}}, {allowed: []string{"a", "c"}}},
		{{allowed: []string{"a", "b"}}, {Path: "x"}},
		{{allowed: []string{"a", "b"}}, {oneOf: []any{"x"}}},
		{{oneOf: []any{"x"}}, {oneOf: []any{"y"}}},
	}
	for i, issues := range mixed {
		if got := argumentIssuesFix(issues); got != nil {
			t.Fatalf("mixed[%d] = %#v, want nil", i, got)
		}
	}
}

func TestCatalogSchemaFixV2AndV1ByteIdentity(t *testing.T) {
	schema := `{
		"type": "object",
		"properties": {
			"action": {"enum": ["read", "write"]},
			"secret": {"enum": ["s1", "s2"]},
			"nested": {
				"type": "object",
				"properties": {"k1": {"type": "string"}},
				"additionalProperties": false
			},
			"nonscalar": {"enum": [{"x": 1}, "ok"]}
		},
		"additionalProperties": false
	}`
	validator := mustCompileTestSchema(t, schema).WithOmittedArgumentValues("secret")
	tool := Tool{
		Definition: Definition{
			ID:          "native.sample",
			Source:      "native",
			Name:        "sample",
			Description: "Sample tool.",
			InputSchema: json.RawMessage(schema),
		},
		Validator:          validator,
		ExampleOperation:   json.RawMessage(`{"action":"read"}`),
		RejectedProperties: map[string]string{"old_field": "old_field was removed; use action"},
		Execute: func(context.Context, map[string]any, ExecutionContext) (string, error) {
			return "ok", nil
		},
	}
	catV1 := newV1TestCatalog(t, tool)
	catV2 := catV1.WithResultFormat(ResultFormatV2)

	assertParityAndV2Head := func(t *testing.T, callID, argsJSON, wantV2 string) {
		t.Helper()
		call := callJSON(t, callID, "sample", argsJSON)

		rawV1, metaV1, err := catV1.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v1 error = %v", err)
		}
		_, gotV1 := decodeOutput(t, rawV1)

		issues, err := validator.validateArguments([]byte(argsJSON), []byte(argsJSON))
		if err != nil {
			t.Fatalf("validateArguments error = %v", err)
		}
		issues = ApplyArgumentIssueHints(issues, tool.RejectedProperties)
		wantV1 := SchemaError(callID, "Invalid arguments for sample", issues, tool.ExampleOperation)
		if gotV1 != wantV1 {
			t.Fatalf("v1 output drifted:\ngot:\n%s\nwant:\n%s", gotV1, wantV1)
		}

		rawV2, metaV2, err := catV2.ExecuteFunctionCallWithMeta(context.Background(), call, ExecutionContext{})
		if err != nil {
			t.Fatalf("v2 error = %v", err)
		}
		_, gotV2 := decodeOutput(t, rawV2)
		if gotV2 != wantV2 {
			t.Fatalf("v2 output =\n%q\nwant:\n%q", gotV2, wantV2)
		}
		wantMeta := ToolMeta{V: 1, OK: false, Code: "validation_failed", Status: StatusInvalidInput}
		if metaV1 == nil || metaV2 == nil || !reflect.DeepEqual(*metaV1, wantMeta) || !reflect.DeepEqual(*metaV2, wantMeta) {
			t.Fatalf("meta mismatch: v1=%+v v2=%+v", metaV1, metaV2)
		}
	}

	t.Run("fix.allowed", func(t *testing.T) {
		args := `{"bogus":1}`
		issues, _ := validator.validateArguments([]byte(args), []byte(args))
		wantMsg, _ := MarshalJSON(strings.Join(DescribeArgumentIssues(issues), "; "))
		wantV2 := fmt.Sprintf(`{"error":"validation_failed","msg":%s,"fix":{"allowed":["action","secret","nested","nonscalar"]}}`+"\n", wantMsg)
		assertParityAndV2Head(t, "c-allowed", args, wantV2)
	})

	t.Run("fix.one_of", func(t *testing.T) {
		args := `{"action":"delete"}`
		issues, _ := validator.validateArguments([]byte(args), []byte(args))
		wantMsg, _ := MarshalJSON(strings.Join(DescribeArgumentIssues(issues), "; "))
		wantV2 := fmt.Sprintf(`{"error":"validation_failed","msg":%s,"fix":{"one_of":["read","write"]}}`+"\n", wantMsg)
		assertParityAndV2Head(t, "c-oneof", args, wantV2)
	})

	t.Run("no fix when rejected property clears allowed", func(t *testing.T) {
		args := `{"old_field":1}`
		issues, _ := validator.validateArguments([]byte(args), []byte(args))
		issues = ApplyArgumentIssueHints(issues, tool.RejectedProperties)
		wantMsg, _ := MarshalJSON(strings.Join(DescribeArgumentIssues(issues), "; "))
		wantV2 := fmt.Sprintf(`{"error":"validation_failed","msg":%s}`+"\n", wantMsg)
		assertParityAndV2Head(t, "c-rejected", args, wantV2)
	})

	t.Run("no fix for omitted enum (A5)", func(t *testing.T) {
		args := `{"secret":"canary-value"}`
		issues, _ := validator.validateArguments([]byte(args), []byte(args))
		wantMsg, _ := MarshalJSON(strings.Join(DescribeArgumentIssues(issues), "; "))
		wantV2 := fmt.Sprintf(`{"error":"validation_failed","msg":%s}`+"\n", wantMsg)
		assertParityAndV2Head(t, "c-a5", args, wantV2)
	})

	t.Run("no fix for non-scalar enum", func(t *testing.T) {
		args := `{"nonscalar":"nope"}`
		issues, _ := validator.validateArguments([]byte(args), []byte(args))
		wantMsg, _ := MarshalJSON(strings.Join(DescribeArgumentIssues(issues), "; "))
		wantV2 := fmt.Sprintf(`{"error":"validation_failed","msg":%s}`+"\n", wantMsg)
		assertParityAndV2Head(t, "c-nonscalar", args, wantV2)
	})

	t.Run("no fix for mixed issues across scopes", func(t *testing.T) {
		args := `{"bogus":1,"nested":{"nope":2}}`
		issues, _ := validator.validateArguments([]byte(args), []byte(args))
		wantMsg, _ := MarshalJSON(strings.Join(DescribeArgumentIssues(issues), "; "))
		wantV2 := fmt.Sprintf(`{"error":"validation_failed","msg":%s}`+"\n", wantMsg)
		assertParityAndV2Head(t, "c-mixed", args, wantV2)
	})
}

func TestExecutionErrorResult(t *testing.T) {
	t.Run("without information", func(t *testing.T) {
		res := ExecutionErrorResult("c-1", StatusForbidden, "forbidden_action", "Caller may not read this file")
		wantMeta := ToolMeta{V: 1, OK: false, Code: "forbidden_action", Status: StatusForbidden}
		if !reflect.DeepEqual(res.Meta, wantMeta) {
			t.Fatalf("Meta = %+v, want %+v", res.Meta, wantMeta)
		}
		gotV1, err := Render(ResultFormatV1, "c-1", res)
		if err != nil {
			t.Fatalf("Render(v1) error = %v", err)
		}
		wantV1 := ExecutionError("c-1", StatusForbidden, "forbidden_action", "Caller may not read this file")
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}
		gotV2, err := Render(ResultFormatV2, "c-1", res)
		if err != nil {
			t.Fatalf("Render(v2) error = %v", err)
		}
		if gotV2 != `{"error":"forbidden_action"}`+"\n" {
			t.Fatalf("v2 = %q", gotV2)
		}
	})

	t.Run("with information stays V1-only", func(t *testing.T) {
		info := []Information{{Key: "path", Value: "/tmp/secret"}, {Key: "limit", Value: 10}}
		res := ExecutionErrorResult("c-2", StatusNotFound, "missing_target", "Target summary prose", info...)
		wantMeta := ToolMeta{V: 1, OK: false, Code: "missing_target", Status: StatusNotFound}
		if !reflect.DeepEqual(res.Meta, wantMeta) {
			t.Fatalf("Meta = %+v, want %+v", res.Meta, wantMeta)
		}
		gotV1, err := Render(ResultFormatV1, "c-2", res)
		if err != nil {
			t.Fatalf("Render(v1) error = %v", err)
		}
		wantV1 := ExecutionError("c-2", StatusNotFound, "missing_target", "Target summary prose", info...)
		if gotV1 != wantV1 {
			t.Fatalf("v1 =\n%s\nwant:\n%s", gotV1, wantV1)
		}
		gotV2, err := Render(ResultFormatV2, "c-2", res)
		if err != nil {
			t.Fatalf("Render(v2) error = %v", err)
		}
		if gotV2 != `{"error":"missing_target"}`+"\n" {
			t.Fatalf("v2 = %q", gotV2)
		}
	})
}
