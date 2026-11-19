package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// tallyTool takes a list of integers, so every string in the list fails.
func tallyTool(t *testing.T) Tool {
	t.Helper()
	schema := json.RawMessage(`{"type":"object","properties":{"a":{"type":"array","items":{"type":"integer"}}},"required":["a"],"additionalProperties":false}`)
	validator, err := CompileSchema(schema)
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	return Tool{
		Definition: Definition{
			ID:          "native.tally",
			Source:      "native",
			Name:        "tally",
			Description: "Count a list of integers.",
			InputSchema: schema,
		},
		Validator:        validator,
		ExampleOperation: json.RawMessage(`{"a":[1,2]}`),
		Execute: func(context.Context, map[string]any, ExecutionContext) (string, error) {
			return "ok", nil
		},
	}
}

func tallyCall(t *testing.T, callID string, arguments map[string]any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(arguments)
	if err != nil {
		t.Fatalf("Marshal(arguments) error = %v", err)
	}
	return callJSON(t, callID, "tally", string(encoded))
}

func tallyArguments(count int, item any) map[string]any {
	items := make([]any, count)
	for index := range items {
		items[index] = item
	}
	return map[string]any{"a": items}
}

// A rejected call is persisted in the transcript and re-sent on every round, so
// its report must not grow with the argument list. Without the bound, 1,000 bad
// items turn 4 KB of arguments into a ~162 KB result (40x).
func TestCatalogBoundsASchemaValidationReport(t *testing.T) {
	catalog := newTestCatalog(t, tallyTool(t)).WithResultFormat(ResultFormatV2)
	arguments := tallyArguments(1000, "x")
	encodedArguments, err := json.Marshal(arguments)
	if err != nil {
		t.Fatalf("Marshal(arguments) error = %v", err)
	}
	output, err := catalog.ExecuteFunctionCall(context.Background(), tallyCall(t, "call-many", arguments), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall() error = %v", err)
	}
	_, text := decodeOutput(t, output)
	t.Logf("arguments=%d bytes report=%d bytes", len(encodedArguments), len(text))
	if !strings.HasPrefix(text, `{"error":"validation_failed","msg":"`) {
		t.Fatalf("report is not a v2 validation_failed head:\n%s", text)
	}
	if !strings.HasSuffix(strings.TrimSpace(text), `; 980 more issues omitted"}`) {
		t.Fatalf("report does not count the dropped issues as the trailing omission marker:\n%s", text)
	}
	if len(text) > 2*len(encodedArguments) {
		t.Fatalf("report of %d bytes amplifies %d bytes of arguments", len(text), len(encodedArguments))
	}
	var head struct {
		Msg string `json:"msg"`
	}
	if err := json.Unmarshal([]byte(text), &head); err != nil {
		t.Fatalf("report is not JSON: %v\n%s", err, text)
	}
	if count := strings.Count(head.Msg, `: got "x"; want integer`); count != maxReportedValidationIssues {
		t.Fatalf("report keeps %d issues, want %d", count, maxReportedValidationIssues)
	}
	if strings.Contains(text, "ajv_errors") {
		t.Fatalf("report still contains ajv_errors:\n%s", text)
	}
	if strings.Contains(text, "example_operation") {
		t.Fatalf("a v2 report carries no example_operation:\n%s", text)
	}
}

// The full deduplicated list stays the validator's contract: only the rendered
// report is bounded, and small failures keep every issue without an omission line.
func TestSchemaValidationReportKeepsEveryIssueForSmallFailures(t *testing.T) {
	validator, err := CompileSchema(tallyTool(t).Definition.InputSchema)
	if err != nil {
		t.Fatalf("CompileSchema() error = %v", err)
	}
	issues, err := validator.Validate([]byte(`{"a":["x"]}`))
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("Validate() returned %d issues, want 1", len(issues))
	}
	lines := DescribeArgumentIssues(issues)
	if len(lines) != 1 || lines[0] != `a[0]: got "x"; want integer` {
		t.Fatalf("DescribeArgumentIssues() = %#v", lines)
	}
	three, err := validator.Validate([]byte(`{"a":["x","y","z"]}`))
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if len(three) != 3 {
		t.Fatalf("Validate() returned %d issues, want 3", len(three))
	}
	if kept := DescribeArgumentIssues(three); len(kept) != 3 || strings.Contains(kept[2], "omitted") {
		t.Fatalf("a report below the cap changed: %#v", kept)
	}

	manyArgs, err := json.Marshal(tallyArguments(25, "x"))
	if err != nil {
		t.Fatal(err)
	}
	many, err := validator.Validate(manyArgs)
	if err != nil {
		t.Fatalf("Validate(25) error = %v", err)
	}
	if len(many) != 25 {
		t.Fatalf("Validate(25) returned %d issues, want uncapped 25", len(many))
	}
	manyLines := DescribeArgumentIssues(many)
	if len(manyLines) != maxReportedValidationIssues+1 || manyLines[maxReportedValidationIssues] != "5 more issues omitted" {
		t.Fatalf("DescribeArgumentIssues(25) = %#v", manyLines)
	}
}

// The strings inside one issue can grow on their own: the instance path names
// properties from the arguments, and an enum carries values from the schema.
func TestSchemaValidationReportCutsTheTextOfOneIssue(t *testing.T) {
	catalog := newTestCatalog(t, tallyTool(t)).WithResultFormat(ResultFormatV2)
	long := strings.Repeat("p", 1000)
	output, err := catalog.ExecuteFunctionCall(context.Background(), tallyCall(t, "call-wide", map[string]any{"a": []any{"x"}, long: 1}), ExecutionContext{})
	if err != nil {
		t.Fatalf("ExecuteFunctionCall() error = %v", err)
	}
	_, text := decodeOutput(t, output)
	t.Logf("report=%d bytes", len(text))
	if len(text) > 2*maxReportedValidationTextSize+1024 {
		t.Fatalf("one issue was not cut: %d bytes", len(text))
	}
	if strings.Contains(text, long) {
		t.Fatal("the report holds the whole property name")
	}
	var head struct {
		Error string `json:"error"`
		Msg   string `json:"msg"`
	}
	if err := json.Unmarshal([]byte(text), &head); err != nil || head.Error != "validation_failed" {
		t.Fatalf("report is not a v2 validation_failed head (%v):\n%s", err, text)
	}
	cut := strings.Repeat("p", maxReportedValidationTextSize-3) + "..."
	if !strings.HasSuffix(head.Msg, "; "+cut) || !strings.HasPrefix(head.Msg, `a[0]: got "x"; want integer; `) {
		t.Fatalf("expected the first issue and a 200-byte cut property name:\n%s", text)
	}
	if last := head.Msg[strings.LastIndex(head.Msg, "; ")+2:]; len(last) > maxReportedValidationTextSize {
		t.Fatalf("the cut issue length = %d, want <= %d: %q", len(last), maxReportedValidationTextSize, last)
	}
}
