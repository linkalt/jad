package webui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// renderedSubagentResult writes a subagent result in the historical v1 line format (a JSON
// header line, then the information section and an optional content section) that persisted
// transcripts may still hold and the web UI still reads (a read-only fallback). Values are
// written as the v1 renderer wrote them: a one-line string as is, anything else as compact JSON.
func renderedSubagentResult(t *testing.T, information []tools.Information, content string) string {
	t.Helper()
	header, err := tools.MarshalJSON(struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Summary string `json:"summary"`
	}{ID: "c1", Status: "ok", Summary: "Agent explore finished"})
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{string(header), "", "--- INFORMATION ---"}
	for _, item := range information {
		value, ok := item.Value.(string)
		if !ok || strings.Contains(value, "\n") {
			encoded, err := tools.MarshalJSON(item.Value)
			if err != nil {
				t.Fatal(err)
			}
			value = string(encoded)
		}
		lines = append(lines, item.Key+": "+value)
	}
	if content != "" {
		const token = "r_historical"
		lines = append(lines, "", "--- CONTENT token="+token+" encoding=utf8 ---", content, "--- END CONTENT token="+token+" ---")
	}
	return strings.Join(lines, "\n") + "\n"
}

func subagentCallFor(t *testing.T, arguments, output string) SubagentCall {
	t.Helper()
	message := toolMessage("subagent", arguments, output)
	call, ok := SubagentCallOf(message.Parts[0], message.Parts[1])
	if !ok {
		t.Fatalf("not a subagent call: %s", output)
	}
	return call
}

func oneStepSnapshot() *SubagentSnapshot {
	return &SubagentSnapshot{Agent: "explore", Steps: []SubagentStep{{ID: "1.1", Status: SubagentStepCompleted, Parts: []Part{{Type: "text", Text: "x"}}}}}
}

// TestSubagentSummaryCarriesTheTagsTheResultReports: the tags of a summary are the ones the
// result's information reports (a local run, a remote run, a resumed run that inherited
// them), never the ones of the call's arguments, which a resumed call may leave out or name
// stale. A value is read as the JSON the tool wrote, escapes and all.
func TestSubagentSummaryCarriesTheTagsTheResultReports(t *testing.T) {
	odd := []string{`say "hi"`, `back\slash`, "key: value", "a,b;c|d", "line\nbreak", "caf\u00e9 \u2028 \U0001F600", "<&>"}
	cases := []struct {
		name, arguments string
		information     []tools.Information
		want            []string
		handedOff       bool
	}{
		{"local finished", `{"agent":"explore","task":"t","tags":["auth"]}`,
			[]tools.Information{{Key: "agent", Value: "explore"}, {Key: "transcript", Value: "/store/c1-0a1b2c3d/messages.jsonl"}, {Key: "tags", Value: []string{"auth", "bug"}}}, []string{"auth", "bug"}, false},
		{"local escaped", `{"agent":"explore"}`,
			[]tools.Information{{Key: "agent", Value: "explore"}, {Key: "tags", Value: odd}}, odd, false},
		{"resumed and inherited", `{"agent":"explore","resume":"sub_0a1b2c3d"}`,
			[]tools.Information{{Key: "agent", Value: "explore"}, {Key: "resumed_from", Value: "sub_0a1b2c3d"}, {Key: "tags", Value: []string{"inherited"}}}, []string{"inherited"}, false},
		{"result over stale arguments", `{"agent":"explore","resume":"sub_0a1b2c3d","tags":[" Stale ","stale"]}`,
			[]tools.Information{{Key: "agent", Value: "explore"}, {Key: "tags", Value: []string{"fresh"}}}, []string{"fresh"}, false},
		{"arguments only", `{"agent":"explore","tags":["argonly"]}`,
			[]tools.Information{{Key: "agent", Value: "explore"}}, nil, false},
		{"remote handed off", `{"agent":"explore","remote":"peer"}`,
			[]tools.Information{{Key: "run", Value: "rs_0a1b2c3d"}, {Key: "state", Value: "running"}, {Key: "remote_run", Value: "peer/run-1"}, {Key: "resumed_from", Value: "rs_00000000"}, {Key: "tags", Value: []string{"remote", "x:y"}}}, []string{"remote", "x:y"}, true},
	}
	for _, tc := range cases {
		output := renderedSubagentResult(t, tc.information, `tags: ["from content"]`)
		call := subagentCallFor(t, tc.arguments, output)
		if !reflect.DeepEqual(call.Tags, tc.want) || call.HandedOff != tc.handedOff || call.Agent != "explore" {
			t.Errorf("%s: call = %+v, want tags %q\n%s", tc.name, call, tc.want, output)
			continue
		}
		var snapshot *SubagentSnapshot
		steps := 0
		if !tc.handedOff {
			snapshot, steps = oneStepSnapshot(), 1
		}
		want := &SubagentSummary{Agent: "explore", Steps: steps, OmitsLastText: tc.handedOff, Tags: tc.want}
		if got := SubagentSummaryOf(call, snapshot); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: live summary = %+v, want %+v", tc.name, got, want)
		}
		message := toolMessage("subagent", tc.arguments, output)
		attached := AttachSubagents([]Message{message}, func(SubagentCall) *SubagentSnapshot { return snapshot })
		if got := attached[0].Parts[1].Subagent; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: replay summary = %+v, want %+v", tc.name, got, want)
		}
		encoded, err := json.Marshal(attached[0].Parts[1].Subagent)
		if err != nil {
			t.Fatal(err)
		}
		var decoded SubagentSummary
		if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded.Tags, tc.want) {
			t.Errorf("%s: summary JSON %s decodes to tags %q, want %q", tc.name, encoded, decoded.Tags, tc.want)
		}
		if tc.want == nil && strings.Contains(string(encoded), "tags") {
			t.Errorf("%s: an untagged summary names tags: %s", tc.name, encoded)
		}
	}
}

// TestSubagentTagsAreReadOnlyFromTheInformationSection: a tags line in the content, after the
// blank line that ends the information, or in a result without an information section is
// not the result's tags; nor is a key that only resembles it.
func TestSubagentTagsAreReadOnlyFromTheInformationSection(t *testing.T) {
	outputs := map[string]string{
		"content line":     strings.Replace(subagentOutput(""), "the answer", "tags: [\"content\"]", 1),
		"after blank line": "{\"id\":\"c1\",\"status\":\"ok\",\"summary\":\"s\"}\n\n--- INFORMATION ---\nagent: explore\n\ntags: [\"late\"]\n",
		"no information":   "tags: [\"plain\"]\n",
		"other keys":       subagentOutput("tag: [\"a\"]\n tags: [\"b\"]\ntags_extra: [\"c\"]\ntags:[\"d\"]\n"),
		"in another value": subagentOutput("summary_note: tags: [\"e\"]\n"),
	}
	for name, output := range outputs {
		if call := subagentCallFor(t, `{"agent":"explore","tags":["argument"]}`, output); call.Tags != nil {
			t.Errorf("%s: tags = %q", name, call.Tags)
		}
	}
}

// TestUnreadableSubagentTagsAreIgnoredAndTheSummaryStays: tags are optional extra data, so a
// value that is not a JSON array of strings alone is left out whole (no element of a mixed
// array is kept, a null is never read as ""), and the result keeps everything else it says.
func TestUnreadableSubagentTagsAreIgnoredAndTheSummaryStays(t *testing.T) {
	values := []string{``, `null`, `"a"`, `1`, `true`, `{}`, `{"a":"b"}`, `[]`, `[null]`, `["a",null]`, `["a",1]`, `["a",["b"]]`, `["a",{}]`, `["a"`, `["a"] x`, `a,b`, `[a]`}
	for _, value := range values {
		information := "transcript: /store/c1-0a1b2c3d/messages.jsonl\nstate: running\ntruncated: true\ntags: " + value + "\n"
		call := subagentCallFor(t, `{"agent":"fromargs","tags":["argument"]}`, subagentOutput(information))
		want := SubagentCall{CallID: "c1", Agent: "explore", Transcript: "/store/c1-0a1b2c3d/messages.jsonl", OmitsLastText: true, HandedOff: true}
		if !reflect.DeepEqual(call, want) {
			t.Errorf("tags %q: call = %+v, want %+v", value, call, want)
		}
		summary := SubagentSummaryOf(call, oneStepSnapshot())
		if !reflect.DeepEqual(summary, &SubagentSummary{Agent: "explore", Steps: 1, OmitsLastText: true}) {
			t.Errorf("tags %q: summary = %+v", value, summary)
		}
	}
	// The first readable tags line counts, as the first non-empty value of other keys does.
	call := subagentCallFor(t, `{}`, subagentOutput("tags: [\"a\",null]\ntags: [\"b\"]\ntags: [\"c\"]\n"))
	if !reflect.DeepEqual(call.Tags, []string{"b"}) {
		t.Fatalf("tags = %q, want the first readable value", call.Tags)
	}
}

// TestUntaggedSubagentSummaryIsUnchanged: a result without tags, or with none left, gives
// the summary and the JSON it gave before tags existed; tags alone never make a summary of
// a child without a step, nor change how many steps one counts.
func TestUntaggedSubagentSummaryIsUnchanged(t *testing.T) {
	snapshot := oneStepSnapshot()
	for _, tags := range [][]string{nil, {}} {
		if summary := SubagentSummaryOf(SubagentCall{Tags: tags}, snapshot); !reflect.DeepEqual(summary, &SubagentSummary{Agent: "explore", Steps: 1}) {
			t.Fatalf("untagged summary (tags %#v) = %#v", tags, summary)
		}
		encoded, err := json.Marshal(Part{Type: "tool_result", Subagent: SubagentSummaryOf(SubagentCall{Tags: tags}, snapshot)})
		if err != nil || string(encoded) != `{"type":"tool_result","subagent":{"agent":"explore","steps":1}}` {
			t.Fatalf("untagged summary JSON (tags %#v) = %s, %v", tags, encoded, err)
		}
		encoded, _ = json.Marshal(Part{Type: "tool_result", Subagent: SubagentSummaryOf(SubagentCall{Agent: "explore", HandedOff: true, OmitsLastText: true, Tags: tags}, nil)})
		if string(encoded) != `{"type":"tool_result","subagent":{"agent":"explore","steps":0,"omitsLastText":true}}` {
			t.Fatalf("untagged handed-off summary JSON (tags %#v) = %s", tags, encoded)
		}
	}
	encoded, _ := json.Marshal(Part{Type: "tool_result", Subagent: SubagentSummaryOf(SubagentCall{OmitsLastText: true, Tags: []string{"a", "b"}}, snapshot)})
	if string(encoded) != `{"type":"tool_result","subagent":{"agent":"explore","steps":1,"omitsLastText":true,"tags":["a","b"]}}` {
		t.Fatalf("tagged summary JSON = %s", encoded)
	}
	tagged := SubagentCall{Agent: "explore", Tags: []string{"a"}}
	if SubagentSummaryOf(tagged, nil) != nil || SubagentSummaryOf(tagged, &SubagentSnapshot{Agent: "explore"}) != nil {
		t.Fatal("tags alone made a summary of a child with no step")
	}
	if got := SubagentSummaryOf(tagged, snapshot); got == nil || got.Steps != 1 || snapshot.Summary().Tags != nil {
		t.Fatalf("summary = %+v; the snapshot's own summary must stay untagged", got)
	}
}

// TestSubagentTagsAreCopiedNotShared: every summary owns its tags, so a holder that edits
// one (against the rule) changes no other summary, the call it came from, or what a later
// read of the same messages gives; the messages and snapshot passed in are never edited.
func TestSubagentTagsAreCopiedNotShared(t *testing.T) {
	output := subagentOutput("tags: [\"a\",\"b\"]\n")
	call := subagentCallFor(t, `{"agent":"explore"}`, output)
	if again := subagentCallFor(t, `{"agent":"explore"}`, output); &again.Tags[0] == &call.Tags[0] {
		t.Fatal("two reads of one result share their tags")
	}
	snapshot := oneStepSnapshot()
	first, second := SubagentSummaryOf(call, snapshot), SubagentSummaryOf(call, snapshot)
	first.Tags[0] = "edited"
	call.Tags[1] = "edited"
	if !reflect.DeepEqual(second.Tags, []string{"a", "b"}) || first.Tags[1] != "b" || call.Tags[0] != "a" {
		t.Fatalf("summaries share tags: first %q, second %q, call %q", first.Tags, second.Tags, call.Tags)
	}

	messages := []Message{toolMessage("subagent", `{"agent":"explore"}`, output)}
	var asked []SubagentCall
	lookup := func(call SubagentCall) *SubagentSnapshot {
		asked = append(asked, call)
		return snapshot
	}
	attached := AttachSubagents(messages, lookup)
	attached[0].Parts[1].Subagent.Tags[0] = "edited"
	asked[0].Tags[1] = "edited"
	again := AttachSubagents(messages, lookup)
	if got := again[0].Parts[1].Subagent; got == nil || !reflect.DeepEqual(got.Tags, []string{"a", "b"}) {
		t.Fatalf("a later replay summary = %+v", got)
	}
	if messages[0].Parts[1].Subagent != nil || messages[0].Parts[1].Output != output {
		t.Fatal("AttachSubagents edited its input")
	}
	if !reflect.DeepEqual(snapshot, oneStepSnapshot()) {
		t.Fatalf("the snapshot was edited: %+v", snapshot)
	}
}
