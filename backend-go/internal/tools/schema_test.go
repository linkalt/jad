package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompileSchemaMatchesDraft7NativeKeywordsAndLocalRefs(t *testing.T) {
	validator, err := CompileSchema([]byte(`{
		"type":"object",
		"properties":{
			"action":{"type":"string","enum":["add","get"]},
			"id":{"$ref":"#/definitions/nonEmpty"}
		},
		"required":["action"],
		"additionalProperties":false,
		"allOf":[{
			"if":{"properties":{"action":{"const":"get"}},"required":["action"]},
			"then":{"required":["id"]}
		}],
		"definitions":{"nonEmpty":{"type":"string","minLength":1}}
	}`))
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}

	issues, err := validator.Validate([]byte(`{"action":"get"}`))
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	lines := DescribeArgumentIssues(issues)
	if len(lines) != 1 || lines[0] != "id: missing; want string length >= 1" {
		t.Fatalf("Validate() lines = %#v, want [\"id: missing; want string length >= 1\"]", lines)
	}

	valid, err := validator.Validate([]byte(`{"action":"get","id":"non-empty"}`))
	if err != nil {
		t.Fatalf("Validate(valid) error = %v", err)
	}
	if len(valid) != 0 {
		t.Fatalf("Validate(valid) issues = %#v", valid)
	}

	badReference, err := validator.Validate([]byte(`{"action":"get","id":""}`))
	if err != nil {
		t.Fatalf("Validate(invalid referenced property) error = %v", err)
	}
	badLines := DescribeArgumentIssues(badReference)
	if len(badLines) != 1 || badLines[0] != `id: got ""; want at least 1 character` {
		t.Fatalf("Validate(invalid referenced property) lines = %#v", badLines)
	}
}

func TestCompileSchemaRejectsExternalReferences(t *testing.T) {
	_, err := CompileSchema([]byte(`{"$ref":"file:///etc/passwd"}`))
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("CompileSchema() error = %v, want external reference rejection", err)
	}
}

func TestSchemaValidatorRejectsInvalidJSONAndReportsArgumentIssues(t *testing.T) {
	validator, err := CompileSchema([]byte(`{
		"type":"object",
		"properties":{"name":{"type":"string"}},
		"required":["name"],
		"additionalProperties":false
	}`))
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	if _, err := validator.Validate([]byte(`{"name":`)); err == nil {
		t.Fatal("Validate() accepted malformed JSON")
	}

	issues, err := validator.Validate([]byte(`{"extra":true}`))
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	lines := DescribeArgumentIssues(issues)
	want := []string{
		"extra: unknown property; allowed: name",
		"name: missing; want string",
	}
	if len(lines) != len(want) || lines[0] != want[0] || lines[1] != want[1] {
		t.Fatalf("Validate() lines = %#v, want %#v", lines, want)
	}
}

func TestSchemaValidatorRejectsDraft2020ExtraTupleItems(t *testing.T) {
	validator, err := CompileSchema([]byte(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"pair":{"type":"array","prefixItems":[{"type":"string"},{"type":"integer"}],"items":false}},"required":["pair"]}`))
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	issues, err := validator.Validate([]byte(`{"pair":["word",42,true]}`))
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if len(issues) != 1 || issues[0].Path != "pair[2]" {
		t.Fatalf("Validate() issues = %#v, want one issue at pair[2]", issues)
	}
	if lines := DescribeArgumentIssues(issues); len(lines) != 1 || lines[0] != "pair[2]: not allowed here" {
		t.Fatalf("Validate() lines = %#v, want [\"pair[2]: not allowed here\"]", lines)
	}
}

func TestUninitializedSchemaValidatorReturnsError(t *testing.T) {
	var validator *SchemaValidator
	if _, err := validator.Validate(json.RawMessage(`{}`)); err == nil {
		t.Fatal("Validate() on nil validator succeeded")
	}
}

func BenchmarkSchemaValidatorValidate(b *testing.B) {
	validator, err := CompileSchema([]byte(`{"type":"object","properties":{"path":{"type":"string","minLength":1}},"required":["path"],"additionalProperties":false}`))
	if err != nil {
		b.Fatal(err)
	}
	instance := []byte(`{"path":"src/main.go"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		issues, err := validator.Validate(instance)
		if err != nil || len(issues) != 0 {
			b.Fatalf("Validate() = (%#v, %v)", issues, err)
		}
	}
}
