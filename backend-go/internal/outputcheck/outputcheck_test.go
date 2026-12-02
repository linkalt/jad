package outputcheck

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"jad/backend-go/internal/tools"
)

func mustCompileOutputValidator(t *testing.T, schema string) *tools.SchemaValidator {
	t.Helper()
	v, err := tools.CompileSchema([]byte(schema))
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	return v
}

func TestCheckValidAndInvalidJSON(t *testing.T) {
	v := mustCompileOutputValidator(t, `{"type":"object","properties":{"answer":{"type":"integer"}},"required":["answer"],"additionalProperties":false}`)

	okVerdict := Check(v, "```json\n{\"answer\": 42}\n```")
	if !okVerdict.Valid || string(okVerdict.Value) != `{"answer":42}` || okVerdict.Error != "" {
		t.Fatalf("okVerdict = %+v", okVerdict)
	}

	notJSON := Check(v, "not json")
	if notJSON.Valid || notJSON.Error != "the final answer is not JSON" {
		t.Fatalf("notJSON = %+v", notJSON)
	}

	rootMismatch := Check(v, `123`)
	if rootMismatch.Valid || rootMismatch.Error != "the final answer does not match the output schema: got 123; want object" {
		t.Fatalf("rootMismatch = %+v", rootMismatch)
	}

	propMismatch := Check(v, `{"answer":"42"}`)
	if propMismatch.Valid || propMismatch.Error != `the final answer does not match the output schema: answer: got "42"; want integer` {
		t.Fatalf("propMismatch = %+v", propMismatch)
	}
}

func TestDescribeIssuesBoundsFiveLinesAndTwoHundredBytesSingleLineUTF8(t *testing.T) {
	v := mustCompileOutputValidator(t, `{
		"type":"object",
		"properties":{
			"a":{"type":"integer"},
			"b":{"type":"integer"},
			"c":{"type":"integer"},
			"d":{"type":"integer"},
			"e":{"type":"integer"},
			"f":{"type":"integer"},
			"g":{"type":"integer"}
		}
	}`)
	verdict := Check(v, `{"a":"x","b":"x","c":"x","d":"x","e":"x","f":"x","g":"x"}`)
	want := `the final answer does not match the output schema: a: got "x"; want integer; b: got "x"; want integer; c: got "x"; want integer; d: got "x"; want integer; e: got "x"; want integer; 2 more issues omitted`
	if verdict.Valid || verdict.Error != want {
		t.Fatalf("verdict = %+v, want error %q", verdict, want)
	}

	longProp := strings.Repeat("é", 150)
	longVal := strings.Repeat("z\n", 150)
	vLong := mustCompileOutputValidator(t, fmt.Sprintf(`{"type":"object","properties":{%q:{"type":"integer"}}}`, longProp))
	longIssues, err := vLong.Validate([]byte(fmt.Sprintf(`{%q:%q}`, longProp, longVal)))
	if err != nil {
		t.Fatal(err)
	}
	described := DescribeIssues(longIssues)
	if len(described) > MaxReportedIssueBytes || !utf8.ValidString(described) || strings.ContainsAny(described, "\n\r") {
		t.Fatalf("described violated bounds/UTF-8/single-line: len=%d valid=%v %q", len(described), utf8.ValidString(described), described)
	}
	if !strings.HasSuffix(described, "...") {
		t.Fatalf("described = %q, want truncated ellipsis", described)
	}
}

func TestJSONTextFencedJSONWithFenceInsideString(t *testing.T) {
	v := mustCompileOutputValidator(t, `{"type":"object","properties":{"note":{"type":"string"}},"required":["note"]}`)
	verdict := Check(v, "```json\n{\"note\": \"use ``` to fence\"}\n```")
	if !verdict.Valid || string(verdict.Value) != "{\"note\":\"use ``` to fence\"}" {
		t.Fatalf("verdict = %+v", verdict)
	}
	two := "```json\n{\"note\":\"a\"}\n```\n```json\n{\"note\":\"b\"}\n```"
	if got := JSONText(two); got != strings.TrimSpace(two) {
		t.Fatalf("multiple blocks were unwrapped: %q", got)
	}
}
