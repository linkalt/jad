package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const agentDefinitionText = "{\n  \"schema_version\": 1,\n  \"description\": \"Reads code\",\n  \"model\": \"fast@low\",\n  \"tools\": [\"transcript\"]\n}\n"

// agentFixture is profile_info with three agents: a folder agent with an agent.json, a folder agent
// with a prompt.md only and an inline one, plus a denied name that is also listed.
type agentFixture struct {
	*profileInfoFixture
	dir string
}

func newAgentFixture(t *testing.T, settings sessionfs.ExtensionProfileInfoSettings, sessionDeny []string) *agentFixture {
	t.Helper()
	f := &agentFixture{profileInfoFixture: newProfileInfoFixture(t, settings), dir: t.TempDir()}
	reader := filepath.Join(f.dir, "reader")
	promptOnly := filepath.Join(f.dir, "scribe")
	for _, folder := range []string{reader, promptOnly} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(reader, "agent.json"), []byte(agentDefinitionText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(promptOnly, "prompt.md"), []byte("Write notes."), 0o644); err != nil {
		t.Fatal(err)
	}
	subagent := &sessionfs.NativeSubagentSettings{DenyAgents: []string{"secret"}, Agents: []sessionfs.NativeSubagentAgent{
		{Name: "reader", Description: "Reads code", Model: "fast@low", ReasoningEffort: "low", PromptText: "Read it.", PromptDocuments: []string{filepath.Join(reader, "prompt.md")},
			Dir: reader, SourcePath: filepath.Join(reader, "agent.json"), ModelPath: filepath.Join(f.dir, "fast.json"),
			Tools: []string{"transcript"}, HasTools: true, DenyTools: []string{"exec"}, ToolsObject: true,
			Toolset: []string{"coding/base"}, MaxToolRounds: 7, MaxRunTokens: 9000, TimeoutMS: 120000, Isolation: sessionfs.SubagentIsolationWorktree},
		{Name: "scribe", Dir: promptOnly, SourcePath: filepath.Join(promptOnly, "prompt.md"), PromptText: "Write notes."},
		{Name: "inline", Description: "Inline agent", PromptText: "abc"},
		{Name: "secret", Description: "denied"},
	}}
	tool, err := NewProfileInfoTool(settings, uniqueProfiles{f.list.profiles}, f.actions, nil, nil, subagent, sessionDeny)
	if err != nil {
		t.Fatal(err)
	}
	f.tool = tool
	return f
}

func decodeMap(t *testing.T, out string) map[string]any {
	t.Helper()
	var value map[string]any
	decodeInfo(t, out, &value)
	return value
}

func TestProfileInfoAgentSummary(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	reader := decodeMap(t, f.call(t, `{"path":"agent:reader"}`, tools.ExecutionContext{}))
	if reader["path"] != "agent:reader" || reader["description"] != "Reads code" || reader["model"] != "fast@low" || len(reader) != 3 {
		t.Fatalf("reader summary = %v", reader)
	}
	// A model left out is inherited; an agent without a description has no description key.
	scribe := decodeMap(t, f.call(t, `{"path":"agent:scribe","section":"summary"}`, tools.ExecutionContext{}))
	if scribe["model"] != "inherit" || scribe["description"] != nil || len(scribe) != 2 {
		t.Fatalf("scribe summary = %v", scribe)
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("an agent read reached the profile port: %v", f.actions.calls)
	}
}

func TestProfileInfoAgentConfigFolderWithDefinition(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	config := decodeMap(t, f.call(t, `{"path":"agent:reader","section":"config"}`, tools.ExecutionContext{}))
	definition, _ := config["definition"].(map[string]any)
	if config["source"] != "folder" || config["editable"] != false || definition["description"] != "Reads code" || definition["schema_version"] != float64(1) || len(config) != 4 {
		t.Fatalf("config = %v", config)
	}
}

func TestProfileInfoAgentConfigPromptOnlyFolderAndInline(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	scribe := decodeMap(t, f.call(t, `{"path":"agent:scribe","section":"config"}`, tools.ExecutionContext{}))
	if scribe["source"] != "folder" || scribe["definition"] != nil || scribe["editable"] != false {
		t.Fatalf("prompt-only folder config = %v", scribe)
	}
	inline := decodeMap(t, f.call(t, `{"path":"agent:inline","section":"config"}`, tools.ExecutionContext{}))
	if inline["source"] != "inline" || inline["definition"] != nil || inline["editable"] != false {
		t.Fatalf("inline config = %v", inline)
	}
}

func TestProfileInfoAgentConfigNeverClaimsEditing(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	for _, name := range []string{"reader", "scribe", "inline"} {
		out := f.call(t, `{"path":"agent:`+name+`","section":"config"}`, tools.ExecutionContext{})
		if !strings.Contains(out, `"editable":false`) {
			t.Fatalf("%s: %s", name, out)
		}
	}
}

func TestProfileInfoAgentEffective(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), []string{"web_search"})
	view := decodeMap(t, f.call(t, `{"path":"agent:reader","section":"effective"}`, tools.ExecutionContext{}))
	tool, _ := view["tools"].(map[string]any)
	allow, _ := tool["allow"].([]any)
	deny, _ := tool["deny"].([]any)
	if view["description"] != "Reads code" || view["model"] != "fast@low" || view["reasoning_effort"] != "low" || view["isolation"] != "worktree" ||
		view["max_tool_rounds"] != float64(7) || view["max_run_tokens"] != float64(9000) || view["timeout_ms"] != float64(120000) || view["prompt_bytes"] != float64(8) ||
		len(allow) != 1 || allow[0] != "transcript" || len(deny) != 2 || deny[0] != "web_search" || deny[1] != "exec" {
		t.Fatalf("effective = %v", view)
	}
	if toolset, _ := view["toolset"].([]any); len(toolset) != 1 || toolset[0] != "coding/base" {
		t.Fatalf("toolset = %v", view["toolset"])
	}
	if view["dir"] != filepath.Join(f.dir, "reader") || view["model_path"] != filepath.Join(f.dir, "fast.json") || view["prompt_documents"] == nil {
		t.Fatalf("paths missing: %v", view)
	}
}

func TestProfileInfoAgentEffectiveOfASparseAgent(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	out := f.call(t, `{"path":"agent:inline","section":"effective"}`, tools.ExecutionContext{})
	// No allow list, an empty deny list that is still an array, and no zero-valued optional keys.
	if want := `{"path":"agent:inline","description":"Inline agent","model":"inherit","tools":{"deny":[]},"prompt_bytes":3}`; out != want {
		t.Fatalf("effective = %s\nwant %s", out, want)
	}
}

func TestProfileInfoAgentHidePathsLeavesOutEveryPath(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.HidePaths = true
	f := newAgentFixture(t, settings, nil)
	for _, section := range []string{"summary", "config", "effective"} {
		out := f.call(t, `{"path":"agent:reader","section":"`+section+`"}`, tools.ExecutionContext{})
		if strings.Contains(out, f.dir) || strings.Contains(out, `"dir"`) || strings.Contains(out, "model_path") || strings.Contains(out, "prompt_documents") {
			t.Fatalf("%s shows a path with hide_paths:\n%s", section, out)
		}
	}
	// A result too large to show names the file to read, unless paths are hidden.
	settings = profileInfoTestSettings()
	settings.ResponseMaxBytes = 16
	visible := newAgentFixture(t, settings, nil)
	if out := visible.call(t, `{"path":"agent:reader","section":"config"}`, tools.ExecutionContext{}); !strings.Contains(out, "too_large") || !strings.Contains(out, filepath.Join(visible.dir, "reader", "agent.json")) {
		t.Fatalf("too_large config should name the file:\n%s", out)
	}
	settings.HidePaths = true
	hidden := newAgentFixture(t, settings, nil)
	if out := hidden.call(t, `{"path":"agent:reader","section":"config"}`, tools.ExecutionContext{}); !strings.Contains(out, "too_large") || strings.Contains(out, hidden.dir) {
		t.Fatalf("too_large config shows a path with hide_paths:\n%s", out)
	}
}

func TestProfileInfoAgentDefinitionIsNeverCut(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.ResponseMaxBytes = int64(len(agentDefinitionText)) - 1
	f := newAgentFixture(t, settings, nil)
	out := f.call(t, `{"path":"agent:reader","section":"config"}`, tools.ExecutionContext{})
	// The size reported is the file's, so a file over the limit is not read at all.
	if !strings.Contains(out, "error_code: too_large\n") || strings.Contains(out, "Reads code") || !strings.Contains(out, "bytes: "+strconv.Itoa(len(agentDefinitionText))+"\n") {
		t.Fatalf("a definition above the limit must fail, not be cut:\n%s", out)
	}
}

func TestProfileInfoAgentNotFound(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	for _, section := range []string{"summary", "config", "effective"} {
		for _, name := range []string{"missing", "secret"} {
			out := f.call(t, `{"path":"agent:`+name+`","section":"`+section+`"}`, tools.ExecutionContext{})
			if !strings.Contains(out, "error_code: not_found\n") || !strings.Contains(out, "subagent") {
				t.Errorf("%s %s = %s", name, section, out)
			}
		}
	}
	// No subagent settings at all: nothing is found.
	bare := newProfileInfoFixture(t, profileInfoTestSettings())
	if out := bare.call(t, `{"path":"agent:reader"}`, tools.ExecutionContext{}); !strings.Contains(out, "error_code: not_found\n") {
		t.Fatalf("no subagent settings = %s", out)
	}
	if out := f.call(t, `{"path":"agent:"}`, tools.ExecutionContext{}); !strings.Contains(out, "error_code: invalid_path\n") {
		t.Fatalf("empty name = %s", out)
	}
}

func TestProfileInfoAgentHistoryIsUnsupported(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	for _, arguments := range []string{`{"path":"agent:reader","section":"history"}`, `{"path":"agent:reader","section":"history","limit":2}`, `{"path":"agent:missing","section":"history"}`} {
		if out := f.call(t, arguments, tools.ExecutionContext{}); !strings.Contains(out, "error_code: unsupported_section\n") {
			t.Errorf("%s = %s", arguments, out)
		}
	}
}

func TestProfileInfoAgentChildrenReadTheSummaryOnly(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	child := tools.ExecutionContext{AgentDepth: 1}
	if out := f.call(t, `{"path":"agent:reader"}`, child); strings.Contains(out, "error_code") {
		t.Fatalf("a child's agent summary = %s", out)
	}
	for _, section := range []string{"config", "effective"} {
		if out := f.call(t, `{"path":"agent:reader","section":"`+section+`"}`, child); !strings.Contains(out, "error_code: profile_children_denied\n") {
			t.Errorf("a child's %s = %s", section, out)
		}
	}
	off := profileInfoTestSettings()
	off.AllowChildren = false
	g := newAgentFixture(t, off, nil)
	if out := g.call(t, `{"path":"agent:reader"}`, child); !strings.Contains(out, "error_code: profile_children_denied\n") {
		t.Fatalf("allow_children off: %s", out)
	}
}

func TestProfileInfoAgentRefusesFiltersAndLimitOutsideHistory(t *testing.T) {
	f := newAgentFixture(t, profileInfoTestSettings(), nil)
	for _, arguments := range []string{`{"path":"agent:reader","filters":["a"]}`, `{"path":"agent:reader","limit":2}`} {
		if out := f.call(t, arguments, tools.ExecutionContext{}); !strings.Contains(out, "error_code: invalid_input\n") {
			t.Errorf("%s = %s", arguments, out)
		}
	}
}

// remoteInfoTool builds profile_info over a real peer with the given settings.
func remoteInfoTool(t *testing.T, p *peer, mutate func(*sessionfs.ExtensionProfileInfoSettings), names []string) tools.Tool {
	t.Helper()
	hub := remote.NewHub(func(name string) string {
		if name == "JAD_REMOTE_PEER" {
			return remoteSecret
		}
		return ""
	})
	t.Cleanup(hub.Close)
	settings := profileInfoTestSettings()
	settings.AllowRemote, settings.Remotes = true, []string{"peer"}
	if mutate != nil {
		mutate(&settings)
	}
	tool, err := NewProfileInfoTool(settings, nil, &fakeProfileActions{}, names, p.directory(hub), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func TestProfileInfoRemoteSummaryRelaysThePeerTextVerbatim(t *testing.T) {
	p := startPeer(t, peerGrant)
	tool := remoteInfoTool(t, p, nil, []string{"peer"})
	out := callTranscripts(t, tool, `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{SessionKey: listCaller, RemoteHops: 0})
	var result struct {
		Path    string `json:"path"`
		Summary string `json:"summary"`
	}
	decodeInfo(t, out, &result)
	tokens := int64(42)
	if result.Path != "remote:peer/profile:main/review/reviewer" || result.Summary != ProfileInfoText("review/reviewer", &tokens) {
		t.Fatalf("remote summary = %s", out)
	}
	if len(p.backend.infos) != 1 || p.backend.infos[0].Session != "main" || p.backend.infos[0].Profile != "review/reviewer" {
		t.Fatalf("peer requests: %#v", p.backend.infos)
	}
	// An explicit summary section reads the same way.
	callTranscripts(t, tool, `{"path":"remote:peer/profile:main/review/reviewer","section":"summary"}`, tools.ExecutionContext{SessionKey: listCaller})
	if len(p.backend.infos) != 2 {
		t.Fatalf("peer requests: %#v", p.backend.infos)
	}
}

func TestProfileInfoRemoteOtherSectionsAreRefusedBeforeAnyRequest(t *testing.T) {
	p := startPeer(t, peerGrant)
	tool := remoteInfoTool(t, p, nil, []string{"peer"})
	for _, section := range []string{"config", "effective", "history"} {
		out := callTranscripts(t, tool, `{"path":"remote:peer/profile:main/review/reviewer","section":"`+section+`"}`, tools.ExecutionContext{SessionKey: listCaller})
		if !strings.Contains(out, "error_code: unsupported_section\n") {
			t.Errorf("%s = %s", section, out)
		}
	}
	if len(p.backend.infos) != 0 {
		t.Fatalf("a refused section reached the peer: %#v", p.backend.infos)
	}
}

func TestProfileInfoRemoteGates(t *testing.T) {
	p := startPeer(t, peerGrant)
	cases := []struct {
		name   string
		mutate func(*sessionfs.ExtensionProfileInfoSettings)
		names  []string
		path   string
		code   string
	}{
		{"allow_remote off", func(s *sessionfs.ExtensionProfileInfoSettings) { s.AllowRemote = false }, []string{"peer"}, "remote:peer/profile:main/review/reviewer", "remote_disabled"},
		{"no usable remote", nil, nil, "remote:peer/profile:main/review/reviewer", "remote_disabled"},
		{"unknown remote", nil, []string{"peer"}, "remote:other/profile:main/review/reviewer", "unknown_remote"},
		{"not a profile", nil, []string{"peer"}, "remote:peer/agent:main/review/reviewer/x", "bad_remote_reference"},
		{"malformed profile", nil, []string{"peer"}, "remote:peer/profile:main", "bad_remote_reference"},
	}
	for _, c := range cases {
		tool := remoteInfoTool(t, p, c.mutate, c.names)
		out := callTranscripts(t, tool, `{"path":"`+c.path+`"}`, tools.ExecutionContext{SessionKey: listCaller})
		if !strings.Contains(out, "error_code: "+c.code+"\n") {
			t.Errorf("%s = %s", c.name, out)
		}
	}
	if len(p.backend.infos) != 0 {
		t.Fatalf("a refused call reached the peer: %#v", p.backend.infos)
	}
}

func TestProfileInfoRemoteEntryNarrowsWhatIsReachable(t *testing.T) {
	p := startPeer(t, peerGrant)
	entry, err := os.ReadFile(filepath.Join(p.dir, "peer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	_ = json.Unmarshal(entry, &file)
	file["remote"].(map[string]any)["profiles"] = []string{"dev/*"}
	narrowed, _ := json.Marshal(file)
	if err := os.WriteFile(filepath.Join(p.dir, "peer.json"), narrowed, 0o600); err != nil {
		t.Fatal(err)
	}
	out := callTranscripts(t, remoteInfoTool(t, p, nil, []string{"peer"}), `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{SessionKey: listCaller})
	if !strings.Contains(out, "error_code: remote_not_allowed\n") || len(p.backend.infos) != 0 {
		t.Fatalf("remote_not_allowed expected:\n%s", out)
	}
}

func TestProfileInfoRemoteChildWithAllowChildrenOffIsRefusedFirst(t *testing.T) {
	p := startPeer(t, peerGrant)
	tool := remoteInfoTool(t, p, func(s *sessionfs.ExtensionProfileInfoSettings) { s.AllowChildren = false }, []string{"peer"})
	out := callTranscripts(t, tool, `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{SessionKey: listCaller, AgentDepth: 1})
	if !strings.Contains(out, "error_code: profile_children_denied\n") || len(p.backend.infos) != 0 {
		t.Fatalf("%s", out)
	}
}

// The request counts the hop it makes: a run already one hop in reaches a peer that allows one hop no more.
func TestProfileInfoRemoteCountsTheHop(t *testing.T) {
	p := startPeerWith(t, peerGrant, func(o *remoteapi.Options) { o.MaxHops = 1 }, 0)
	tool := remoteInfoTool(t, p, nil, []string{"peer"})
	if out := callTranscripts(t, tool, `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{SessionKey: listCaller}); strings.Contains(out, "error_code") {
		t.Fatalf("a first hop = %s", out)
	}
	out := callTranscripts(t, tool, `{"path":"remote:peer/profile:main/review/reviewer"}`, tools.ExecutionContext{SessionKey: listCaller, RemoteHops: 1})
	if !strings.Contains(out, "error_code: remote_failed\n") || len(p.backend.infos) != 1 {
		t.Fatalf("a second hop must be refused by the peer:\n%s", out)
	}
}
