package webui

import (
	"reflect"
	"testing"
)

func TestPartsEqualCoversEveryPartField(t *testing.T) {
	want := []string{"Type", "Text", "CallID", "Name", "Arguments", "Output", "Status", "Target", "Raw", "Citations", "Images", "InlineImages", "Files", "Partial", "Truncated", "Subagent", "SubagentMeta", "AsyncConversation"}
	partType := reflect.TypeOf(Part{})
	if partType.NumField() != len(want) {
		t.Fatalf("Part has %d fields, partsEqual covers %d: compare the new field in partsEqual and update this list", partType.NumField(), len(want))
	}
	for index, name := range want {
		if partType.Field(index).Name != name {
			t.Fatalf("Part field %d = %s, want %s: update partsEqual and this list", index, partType.Field(index).Name, name)
		}
	}
}

func partVariants() []Part {
	str := func(s string) *string { return &s }
	return []Part{
		{},
		{Type: "text", Text: "a"},
		{Type: "text", Text: "b"},
		{CallID: "c"},
		{Name: "n"},
		{Arguments: str("")},
		{Arguments: str("{}")},
		{Arguments: str("{}")},
		{Output: "o"},
		{Status: "s"},
		{Target: "t"},
		{Raw: "r"},
		{Citations: []Citation{}},
		{Citations: []Citation{{URL: "u"}}},
		{Citations: []Citation{{URL: "u", Title: "t"}}},
		{Images: []string{}},
		{Images: []string{"a.png"}},
		{Images: []string{"b.png"}},
		{InlineImages: 2},
		{Files: []string{}},
		{Files: []string{"f"}},
		{Partial: true},
		{Truncated: &PartTruncation{}},
		{Truncated: &PartTruncation{Bytes: 5}},
		{Truncated: &PartTruncation{Bytes: 5}},
		{Type: "tool_call", CallID: "c", Name: "n", Arguments: str("{"), Partial: true},
		{Subagent: &SubagentSummary{}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 3}},
		{Subagent: &SubagentSummary{Agent: "b", Steps: 2}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2, OmitsLastText: true}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2, Tags: []string{}}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2, Tags: []string{"x"}}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2, Tags: []string{"x"}}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2, Tags: []string{"y"}}},
		{Subagent: &SubagentSummary{Agent: "a", Steps: 2, Tags: []string{"x", "y"}}},
		{SubagentMeta: &SubagentToolMeta{}},
		{SubagentMeta: &SubagentToolMeta{Agent: "a"}},
		{SubagentMeta: &SubagentToolMeta{Agent: "a"}},
		{SubagentMeta: &SubagentToolMeta{Agent: "b"}},
		{SubagentMeta: &SubagentToolMeta{Transcript: "t"}},
		{SubagentMeta: &SubagentToolMeta{State: "running"}},
		{SubagentMeta: &SubagentToolMeta{Code: "c"}},
		{SubagentMeta: &SubagentToolMeta{Truncated: true}},
		{SubagentMeta: &SubagentToolMeta{Tags: []string{}}},
		{SubagentMeta: &SubagentToolMeta{Tags: []string{"x"}}},
		{SubagentMeta: &SubagentToolMeta{Tags: []string{"x"}}},
		{SubagentMeta: &SubagentToolMeta{Tags: []string{"y"}}},
		{AsyncConversation: &AsyncConversation{}},
		{AsyncConversation: &AsyncConversation{Reason: "r"}},
		{AsyncConversation: &AsyncConversation{Reason: "r"}},
		{AsyncConversation: &AsyncConversation{Reason: "s"}},
		{AsyncConversation: &AsyncConversation{Reason: "r", Message: "m"}},
		{AsyncConversation: &AsyncConversation{Reason: "r", ElapsedMS: int64Pointer(0)}},
		{AsyncConversation: &AsyncConversation{Reason: "r", ElapsedMS: int64Pointer(0)}},
		{AsyncConversation: &AsyncConversation{Reason: "r", ElapsedMS: int64Pointer(5)}},
		{AsyncConversation: &AsyncConversation{Reason: "r", RemainingMS: int64Pointer(0)}},
		{AsyncConversation: &AsyncConversation{Reason: "r", RemainingMS: int64Pointer(7)}},
	}
}

func int64Pointer(value int64) *int64 { return &value }

func TestSubagentToolMetasAndAsyncConversationsEqualCoverEveryField(t *testing.T) {
	for _, check := range []struct {
		value any
		want  []string
	}{
		{SubagentToolMeta{}, []string{"Agent", "Transcript", "State", "Code", "Truncated", "Tags"}},
		{AsyncConversation{}, []string{"Reason", "Message", "ElapsedMS", "RemainingMS"}},
	} {
		valueType := reflect.TypeOf(check.value)
		if valueType.NumField() != len(check.want) {
			t.Fatalf("%s has %d fields, its equality covers %d: compare the new field there and update this list", valueType.Name(), valueType.NumField(), len(check.want))
		}
		for index, name := range check.want {
			if valueType.Field(index).Name != name {
				t.Fatalf("%s field %d = %s, want %s: update its equality and this list", valueType.Name(), index, valueType.Field(index).Name, name)
			}
		}
	}
}

func TestSubagentSummariesEqualCoversEveryField(t *testing.T) {
	want := []string{"Agent", "Steps", "OmitsLastText", "Tags"}
	summaryType := reflect.TypeOf(SubagentSummary{})
	if summaryType.NumField() != len(want) {
		t.Fatalf("SubagentSummary has %d fields, subagentSummariesEqual covers %d: compare the new field there and update this list", summaryType.NumField(), len(want))
	}
	for index, name := range want {
		if summaryType.Field(index).Name != name {
			t.Fatalf("SubagentSummary field %d = %s, want %s: update subagentSummariesEqual and this list", index, summaryType.Field(index).Name, name)
		}
	}
}

func TestPartsEqualMatchesDeepEqual(t *testing.T) {
	variants := partVariants()
	for i, a := range variants {
		for j, b := range variants {
			if got, want := partsEqual(a, b), reflect.DeepEqual(a, b); got != want {
				t.Fatalf("partsEqual(variant %d, variant %d) = %v, DeepEqual = %v", i, j, got, want)
			}
		}
	}
}

func TestSliceComparisonsMatchDeepEqual(t *testing.T) {
	steps := [][]Step{nil, {}, {{ID: "a"}}, {{ID: "a"}}, {{ID: "a", EndPart: 1}}, {{ID: "a"}, {ID: "b"}}}
	for i, a := range steps {
		for j, b := range steps {
			if got, want := stepsEqual(a, b), reflect.DeepEqual(a, b); got != want {
				t.Fatalf("stepsEqual(%d, %d) = %v, DeepEqual = %v", i, j, got, want)
			}
		}
	}
	citations := [][]Citation{nil, {}, {{URL: "a"}}, {{URL: "a"}}, {{URL: "a", Title: "t"}}, {{URL: "a"}, {URL: "b"}}}
	for i, a := range citations {
		for j, b := range citations {
			if got, want := citationsEqual(a, b), reflect.DeepEqual(a, b); got != want {
				t.Fatalf("citationsEqual(%d, %d) = %v, DeepEqual = %v", i, j, got, want)
			}
		}
	}
}
