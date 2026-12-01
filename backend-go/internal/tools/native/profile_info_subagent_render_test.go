package native

import (
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/webui"
)

func subagentRenderInspection() SubagentInspection {
	return SubagentInspection{
		Workspace: "main", Session: "s1", Profile: "reader", ID: "sub_0123abcd", Status: ProfileStatusDone,
		Detail: &SubagentDetail{
			CWD: "/w/tree", CallerProfile: "dev/lead", StateDir: "/w/state/.subagents/call-1", Messages: "/w/state/.subagents/call-1/messages.jsonl",
			ConfigPath:   "/w/agents/reader/agent.json",
			CurrentUsage: &webui.TokenUsage{InputTokens: renderPtr(5)},
			TotalUsage:   &webui.TokenUsage{InputTokens: renderPtr(50), OutputTokens: renderPtr(7)},
			ConfigKind:   "json",
			Config:       []byte("{\n  \"n\": 1.50\n}\n"),
		},
	}
}

// The full result is exactly twelve facts in a fixed order: eleven labeled lines, then the
// agent's definition as the trailing block.
func TestRenderSubagentInspectionFullExact(t *testing.T) {
	got := mustOK(t, renderSubagentInspection(subagentRenderInspection(), 10000))
	want := `cwd: "/w/tree"
subagent id: "sub_0123abcd"
caller profile: "dev/lead"
session: "s1"
workspace: "main"
status: "done"
subagent state dir: "/w/state/.subagents/call-1"
subagent messages.jsonl: "/w/state/.subagents/call-1/messages.jsonl"
subagent messages.backup.jsonl: null
subagent profile: "reader"
subagent config path: "/w/agents/reader/agent.json"
usage: {"current":{"input_tokens":5},"total":{"input_tokens":50,"output_tokens":7}}
` + "```json\n" + `{"n":1.50}` + "\n```"
	if got != want {
		t.Fatalf("body:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderSubagentInspectionUsage(t *testing.T) {
	in := subagentRenderInspection()
	in.Detail.CurrentUsage, in.Detail.TotalUsage, in.Detail.HistoryPartial = nil, &webui.TokenUsage{InputTokens: renderPtr(0)}, true
	if got := subagentUsage(in.Detail); got != `{"current":null,"total":{"input_tokens":0},"history_partial":true}` {
		t.Fatalf("usage = %s", got)
	}
	in.Detail.TotalUsage, in.Detail.HistoryPartial = nil, false
	if got := subagentUsage(in.Detail); got != "null" {
		t.Fatalf("usage = %s", got)
	}
}

// A run without a transcript folder, a backup, a definition or a caller shows null for each; the
// content line then closes the body.
func TestRenderSubagentInspectionNulls(t *testing.T) {
	in := subagentRenderInspection()
	in.Profile = ""
	in.Detail = &SubagentDetail{CWD: "/w"}
	got := mustOK(t, renderSubagentInspection(in, 10000))
	for _, line := range []string{"caller profile: null", "subagent state dir: null", "subagent messages.jsonl: null", "subagent messages.backup.jsonl: null", "subagent config path: null", "usage: null", "subagent profile: null"} {
		if !strings.Contains(got, line+"\n") {
			t.Errorf("body lacks %q:\n%s", line, got)
		}
	}
	if !strings.HasSuffix(got, "\nsubagent config content: null") || strings.Count(got, "\n") != 12 {
		t.Fatalf("body:\n%s", got)
	}
}

// A folder agent's prompt.md is shown as a markdown block fenced longer than any run of backticks
// it holds, so it cannot close its own block; the block ends where the text does.
func TestRenderSubagentInspectionFencesMarkdown(t *testing.T) {
	in := subagentRenderInspection()
	in.Detail.ConfigKind, in.Detail.Config = "markdown", []byte("# Reader\n````go\nx\n````\n```\n")
	got := mustOK(t, renderSubagentInspection(in, 10000))
	if !strings.HasSuffix(got, "\n`````markdown\n# Reader\n````go\nx\n````\n```\n`````") {
		t.Fatalf("body:\n%s", got)
	}
	in.Detail.ConfigKind, in.Detail.Config = "text", []byte("plain")
	if got := mustOK(t, renderSubagentInspection(in, 10000)); !strings.HasSuffix(got, "\n```text\nplain\n```") {
		t.Fatalf("body:\n%s", got)
	}
	for _, bad := range []struct {
		kind    string
		content string
	}{{"json", "[1]"}, {"json", "{"}, {"markdown", "\xff"}} {
		in.Detail.ConfigKind, in.Detail.Config = bad.kind, []byte(bad.content)
		if res := renderSubagentInspection(in, 10000); res.Error != profileConfigInvalidCode || res.Body != "" {
			t.Fatalf("%s %q = %+v", bad.kind, bad.content, res)
		}
	}
}

// Another profile's run is the restricted result: identity and current input tokens only, no
// path, caller or definition.
func TestRenderSubagentInspectionRestricted(t *testing.T) {
	in := SubagentInspection{Workspace: "main", Session: "s1", Profile: "web", ID: "sub_0123abcd", Status: ProfileStatusLost, ContextTokens: renderPtr(77)}
	res := renderSubagentInspection(in, 10000)
	if res.Error != profileDetailUnavailableCode || res.Meta.Status != tools.StatusForbidden {
		t.Fatalf("res = %+v", res)
	}
	want := `subagent id: "sub_0123abcd"
subagent profile: "web"
session: "s1"
workspace: "main"
status: "lost"
current input tokens: 77
`
	if res.Body != want {
		t.Fatalf("body:\n%s\nwant:\n%s", res.Body, want)
	}
	in.ContextTokens = nil
	if res := renderSubagentInspection(SubagentInspection{ID: "sub_0123abcd"}, 10000); !strings.Contains(res.Body, "subagent profile: null\n") {
		t.Fatalf("empty agent body %q", res.Body)
	}
	if res := renderSubagentInspection(in, 10000); !strings.HasSuffix(res.Body, "current input tokens: null\n") {
		t.Fatalf("body %q", res.Body)
	}
}

func TestRenderSubagentInspectionIsCutOverTheLimit(t *testing.T) {
	full := renderSubagentInspection(subagentRenderInspection(), 1<<20)
	res := renderSubagentInspection(subagentRenderInspection(), 50)
	if res.Error == "too_large" || res.Body == "" || !strings.HasPrefix(res.Body, "cwd: \"/w/tree\"\n") {
		t.Fatalf("res = %+v", res)
	}
	requireProfileInfoCut(t, "subagent 50", full, res, 50)
}
