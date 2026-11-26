package native

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
)

// Exactly the seven parameters, no others; descriptions are for agents, inside the budgets, and
// name no setting.
func TestProfileTranscriptSchemaAndDescription(t *testing.T) {
	f := newPTFixture(t)
	definition := f.tool().Definition
	if definition.Name != "profile_transcript" || definition.ID != extensionProfileTranscriptToolID || definition.Source != "extension" {
		t.Fatalf("definition = %+v", definition)
	}
	var schema struct {
		Properties           map[string]struct{ Description string } `json:"properties"`
		AdditionalProperties bool                                    `json:"additionalProperties"`
		Required             []string                                `json:"required"`
	}
	if err := json.Unmarshal(definition.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name, property := range schema.Properties {
		names = append(names, name)
		if n := len(property.Description); n == 0 || n > parameterDescriptionMaxBytes {
			t.Errorf("%s description is %d bytes", name, n)
		}
		if configPathPattern.MatchString(property.Description) {
			t.Errorf("%s description names a setting path", name)
		}
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "cursor,get_part,part,profile,search,source,subagent,turn_part" || schema.AdditionalProperties || len(schema.Required) != 0 {
		t.Fatalf("properties = %v additional %v required %v", names, schema.AdditionalProperties, schema.Required)
	}
	if n := len(definition.Description); n > toolDescriptionMaxBytes {
		t.Errorf("description is %d bytes", n)
	}
	if configPathPattern.MatchString(definition.Description) || strings.Contains(definition.Description, "{{") {
		t.Errorf("description names settings or tokens: %q", definition.Description)
	}
	for _, word := range []string{"turn.part", "step"} {
		if !strings.Contains(definition.Description, word) {
			t.Errorf("description does not say %q", word)
		}
	}
}

// The arguments are made right before the schema sees them.
func TestNormalizeProfileTranscriptArguments(t *testing.T) {
	f := newPTFixture(t)
	normalized := f.tool().NormalizeArguments(map[string]any{
		"profile":   "  dev/other ",
		"source":    " backup ",
		"cursor":    " c ",
		"part":      "Tool Result",
		"search":    []any{" a ", "", "  "},
		"turn_part": json.Number("3"),
		"get_part":  []any{float64(3), " 3.2 "},
	})
	want := map[string]any{
		"profile": "dev/other", "source": "backup", "cursor": "c",
		"part": []any{"tool_result"}, "search": []any{"a"}, "turn_part": []any{"3"}, "get_part": []any{"3", "3.2"},
	}
	got, _ := json.Marshal(normalized)
	expected, _ := json.Marshal(want)
	if string(got) != string(expected) {
		t.Fatalf("normalized = %s\nwant %s", got, expected)
	}
	// A kind that is none is left for the schema to refuse.
	raw, _ := json.Marshal(f.tool().NormalizeArguments(map[string]any{"part": []any{"banana"}}))
	if issues, _ := f.tool().Validator.Validate(raw); len(issues) == 0 {
		t.Fatal("the schema accepted part banana")
	}
}

func TestParseProfileTranscriptRange(t *testing.T) {
	cases := []struct {
		text     string
		from, to ptAddr
		ok       bool
	}{
		{"3", ptAddr{3, 0}, ptAddr{3, 1<<63 - 1}, true},
		{"3-5", ptAddr{3, 0}, ptAddr{5, 1<<63 - 1}, true},
		{"3.2", ptAddr{3, 2}, ptAddr{3, 2}, true},
		{"3.1-3.9", ptAddr{3, 1}, ptAddr{3, 9}, true},
		{"3.5-4.1", ptAddr{3, 5}, ptAddr{4, 1}, true},
		{"3.1-3.1", ptAddr{3, 1}, ptAddr{3, 1}, true},
		{"4-3", ptAddr{}, ptAddr{}, false},
		{"3.2-3.1", ptAddr{}, ptAddr{}, false},
		{"3.1-4", ptAddr{}, ptAddr{}, false},
		{"3-4.1", ptAddr{}, ptAddr{}, false},
		{"0", ptAddr{}, ptAddr{}, false},
		{"3.0", ptAddr{}, ptAddr{}, false},
		{"99999999999999999999", ptAddr{}, ptAddr{}, false},
		{"", ptAddr{}, ptAddr{}, false},
		{"-", ptAddr{}, ptAddr{}, false},
		{"3-", ptAddr{}, ptAddr{}, false},
	}
	for _, tc := range cases {
		r, ok := parseProfileTranscriptRange(tc.text)
		if ok != tc.ok || ok && (r.from != tc.from || r.to != tc.to) {
			t.Errorf("%q: %+v %v", tc.text, r, ok)
		}
	}
}

// Remote profiles: without a binding the read is refused; a continuation names the remote it came
// from and nothing else; the exec helper reads no remote.
func TestProfileTranscriptRemoteRefusals(t *testing.T) {
	f := newPTFixture(t)
	if out := f.call(map[string]any{"profile": "remote:peer/s1/dev/coder"}); out.errorCode() != "remote_disabled" {
		t.Fatalf("no remotes: %v", out.head)
	}
	f.settings.Remotes = []string{"peer"}
	tool, err := NewProfileTranscriptToolWithRemotes(f.settings, TranscriptFiles{Messages: f.messages}, nil, &remote.Directory{})
	if err != nil {
		t.Fatal(err)
	}
	if out := f.callWith(tool, f.exec, map[string]any{"profile": "remote:other/s1/dev/coder"}); out.errorCode() != "unknown_remote" {
		t.Fatalf("unknown remote: %v", out.head)
	}
	if out := f.callWith(tool, f.exec, map[string]any{"cursor": "remote:other/abc"}); out.errorCode() != "unknown_remote" {
		t.Fatalf("cursor of another remote: %v", out.head)
	}
	if out := f.callWith(tool, f.exec, map[string]any{"cursor": "remote:peer/abc", "search": []any{"a"}}); out.errorCode() != "conflicting_selectors" {
		t.Fatalf("cursor with selectors: %v", out.head)
	}
	// file:// ignores profile, a remote one included: the file is read here.
	f.settings.AllowFile = true
	out := f.call(map[string]any{"profile": "remote:peer/s1/dev/coder", "source": "file://messages.jsonl", "turn_part": []any{"3.1"}})
	if out.body != "3.1 user: third question" {
		t.Fatalf("file with a remote profile: %q %v", out.body, out.head)
	}
	agent, err := NewAgentProfileTranscriptTool(f.settings, TranscriptFiles{Messages: f.messages}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := f.callWith(agent, f.exec, map[string]any{"profile": "remote:peer/s1/dev/coder"}); out.errorCode() != "remote_unavailable_in_exec" || out.head["use"] != "extension.profile_transcript" {
		t.Fatalf("exec: %v", out.head)
	}
	if out := f.callWith(agent, f.exec, map[string]any{"source": "default", "turn_part": []any{"5.4"}}); out.body != "5.4 assistant: answer five" {
		t.Fatalf("exec own: %q", out.body)
	}
}
