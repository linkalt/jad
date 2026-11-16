package tools

import (
	"fmt"
	"strings"
	"testing"
)

func TestReportedValidationIssuesBoundsAndSubstitutesHints(t *testing.T) {
	tool := Tool{RejectedProperties: map[string]string{"offset": "no offset here"}}
	issues := []ValidationIssue{
		{Message: "must NOT have additional properties", Params: map[string]any{"additionalProperty": "offset"}},
		{Message: "must NOT have additional properties", Params: map[string]any{"additionalProperty": "other"}},
	}
	for index := range 40 {
		issues = append(issues, ValidationIssue{Message: fmt.Sprintf("issue %d %s", index, strings.Repeat("x", 500)), Params: map[string]any{}})
	}
	reported := ReportedValidationIssues(tool, issues)
	if reported[0].Message != "no offset here" || reported[1].Message != "must NOT have additional properties" {
		t.Fatalf("hints: %q / %q", reported[0].Message, reported[1].Message)
	}
	if len(reported) != maxReportedValidationIssues+1 || !strings.Contains(reported[len(reported)-1].Message, "more issues omitted") {
		t.Fatalf("%d issues, last %q", len(reported), reported[len(reported)-1].Message)
	}
	for _, issue := range reported[:maxReportedValidationIssues] {
		if len(issue.Message) > maxReportedValidationTextSize+len("...") {
			t.Fatalf("an issue text of %d bytes", len(issue.Message))
		}
	}
	if issues[0].Message != "must NOT have additional properties" {
		t.Fatal("the caller's issues were changed")
	}
}
