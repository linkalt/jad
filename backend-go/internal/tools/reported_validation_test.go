package tools

import (
	"fmt"
	"strings"
	"testing"
)

func TestApplyArgumentIssueHintsBoundsAndSubstitutesWithoutMutating(t *testing.T) {
	tool := Tool{RejectedProperties: map[string]string{"offset": "no offset here"}}
	validator, err := CompileSchema([]byte(`{
		"type":"object",
		"properties":{"turns":{"type":"string"}},
		"additionalProperties":false
	}`))
	if err != nil {
		t.Fatal(err)
	}
	issues, err := validator.Validate([]byte(`{"offset":1,"other":2}`))
	if err != nil {
		t.Fatal(err)
	}
	for index := range 40 {
		issues = append(issues, literalArgumentIssue(fmt.Sprintf("item_%d", index), strings.Repeat("x", 500)))
	}
	origHint := issues[0].Hint
	hinted := ApplyArgumentIssueHints(issues, tool.RejectedProperties)
	if hinted[0].Hint != "no offset here" || hinted[1].Hint != issues[1].Hint {
		t.Fatalf("hints: %q / %q", hinted[0].Hint, hinted[1].Hint)
	}
	if issues[0].Hint != origHint {
		t.Fatal("the caller's issues were mutated")
	}

	lines := DescribeArgumentIssues(hinted)
	if len(lines) != maxReportedValidationIssues+1 || lines[maxReportedValidationIssues] != "22 more issues omitted" {
		t.Fatalf("%d lines, last %q", len(lines), lines[len(lines)-1])
	}
	if lines[0] != "offset: unknown property; no offset here" || lines[1] != "other: unknown property; allowed: turns" {
		t.Fatalf("unexpected first lines: %#v", lines[:2])
	}
	for _, line := range lines[:maxReportedValidationIssues] {
		if len(line) > maxReportedValidationTextSize {
			t.Fatalf("a line of %d bytes exceeds %d: %q", len(line), maxReportedValidationTextSize, line)
		}
	}
}
