package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/webui"
)

const (
	inspectRunID       = "sub_0123abcd"
	inspectOtherRunID  = "sub_89abcdef"
	inspectAgentConfig = `{"description":"Explores"}`
)

// inspectSubagentFixture is the two workspaces of the profile tests where every dev/base (and a's
// review/reviewer) offers the sub-agent tool with the inline agent explore, a's folder agent
// reader holds an agent.json and its folder agent notes only a prompt.md.
type inspectSubagentFixture struct {
	w *messageWorkspaces
	m profileMessenger
}

func newInspectSubagentFixture(t *testing.T, options messageWorkspaceOptions) *inspectSubagentFixture {
	t.Helper()
	options.aReviewer = true
	w := startMessageWorkspaces(t, options)
	home := filepath.Join(filepath.Dir(w.a), "home", ".jad")
	writeWorkspaceTestFile(t, filepath.Join(home, "tools", "coding", "none.json"), `{"native":{"async":{},"subagent":{"agents":{"explore":`+inspectAgentConfig+`,"scout":{"description":"Scouts"}}}},"mcp":{}}`)
	writeWorkspaceTestFile(t, filepath.Join(w.a, ".jad", "profiles", "review", "reviewer.json"), `{"models":["openai/default"],"model_default":"openai/default","toolset":"coding/none"}`)
	writeWorkspaceTestFile(t, filepath.Join(w.a, ".jad", "subagents", "reader", "agent.json"), "{\n  \"description\": \"Reads\"\n}\n")
	writeWorkspaceTestFile(t, filepath.Join(w.a, ".jad", "subagents", "notes", "prompt.md"), "Notes ```inline``` agent\n")
	return &inspectSubagentFixture{w: w, m: w.messenger()}
}

// storage is the sub-agent storage folder of the profile address names for owner.
func (f *inspectSubagentFixture) storage(t *testing.T, owner, address string) string {
	t.Helper()
	config := boundConfig(t, f.m, owner, address)
	if config.NativeSubagent == nil {
		t.Fatalf("%s has no sub-agent settings", address)
	}
	return config.NativeSubagent.StorageDir
}

// run writes the manifest of a finished run in storage, its transcript folder and, when text is
// not empty, its transcript; it returns the folder.
func (f *inspectSubagentFixture) run(t *testing.T, storage, id, owner, agent, text string) string {
	t.Helper()
	dir := filepath.Join(storage, "call-"+id)
	manifest := map[string]any{"version": 1, "id": id, "owner": owner, "agent": agent, "state": "done", "started_at": "2026-01-02T03:04:05Z", "dir": dir}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTestFile(t, filepath.Join(storage, ".runs", id+".json"), string(data))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if text != "" {
		writeWorkspaceTestFile(t, filepath.Join(dir, "messages.jsonl"), text)
	}
	return dir
}

func (f *inspectSubagentFixture) inspect(execution tools.ExecutionContext, address, subagent string, guard *inspectionGuard, hide bool) (native.SubagentInspection, error) {
	return f.m.InspectSubagent(context.Background(), native.SubagentInspectionRequest{Execution: execution, Profile: address, Subagent: subagent, HidePaths: hide, TranscriptDenied: guard.denied})
}

const inspectTranscript = usageReaderUser + "\n" + usageReaderFirst + "\n" + usageReaderSecond + "\n"

// webuiUsage is a usage of input, output and total tokens, and cached ones unless negative.
func webuiUsage(input, output, total, cached int64) webui.TokenUsage {
	usage := webui.TokenUsage{InputTokens: &input, OutputTokens: &output, TotalTokens: &total}
	if cached >= 0 {
		usage.CachedInputTokens = &cached
	}
	return usage
}

func inspectTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil {
			data, _ := os.ReadFile(path)
			tree[path] = string(data)
		}
		return nil
	})
	return tree
}

// A sub-agent run reads itself in full on the profile it lives on: bare, as depth 2, with its own
// working directory, the folder and transcript of the run, no backup, the usage of that
// transcript and only its own entry of the toolset that defines the agent. A run asking for
// itself needs no read access to its profile and creates nothing.
func TestInspectSubagentShowsTheRunItself(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storage := f.storage(t, ownerA, "")
	dir := f.run(t, storage, inspectRunID, ownerA, "explore", inspectTranscript)
	config := boundConfig(t, f.m, ownerA, "")
	agent, _ := config.NativeSubagent.Agent("explore")
	before := inspectTree(t, filepath.Dir(storage))
	want := native.SubagentInspection{Workspace: "a", Session: "s1", Profile: "explore", ID: inspectRunID, Status: "done", Detail: &native.SubagentDetail{
		CWD:           "/tree",
		CallerProfile: "dev/base",
		StateDir:      dir,
		Messages:      filepath.Join(dir, "messages.jsonl"),
		ConfigPath:    agent.SourcePath,
		CurrentUsage:  knownTokenUsage(webuiUsage(250, 3, 253, -1)),
		TotalUsage:    knownTokenUsage(webuiUsage(350, 10, 360, 40)),
		ConfigKind:    "json",
		Config:        []byte(inspectAgentConfig),
	}}
	for _, depth := range []int{1, 2} {
		for _, subagent := range []string{"", inspectRunID} {
			guard := &inspectionGuard{}
			execution := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: depth, ProcessOwner: inspectRunID, WorkspaceRoot: "/tree", Run: &tools.RunInfo{ProfileKey: "dev/base"}}
			got, err := f.inspect(execution, "", subagent, guard, false)
			if err != nil {
				t.Fatalf("depth %d, %q: %v", depth, subagent, err)
			}
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(guard.judged, []string{filepath.Join(dir, "messages.jsonl")}) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(want)
				t.Errorf("depth %d, %q:\n got %s\nwant %s\njudged %v", depth, subagent, gotJSON, wantJSON, guard.judged)
			}
		}
	}
	if after := inspectTree(t, filepath.Dir(storage)); !reflect.DeepEqual(before, after) {
		t.Errorf("the inspection changed the storage:\nbefore %v\n after %v", before, after)
	}
}

// A cross-profile run: its caller's key is the starter's (profile dev/base) while the run lives on
// another profile of the session, so the run is found there, by its run info, and its caller is
// the starter.
func TestInspectSubagentFindsACrossProfileRunItself(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storage := f.storage(t, ownerA, "s1/review/reviewer")
	dir := f.run(t, storage, inspectRunID, ownerA, "explore", "")
	execution := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1, ProcessOwner: inspectRunID, WorkspaceRoot: "/tree/wt", Run: &tools.RunInfo{ProfileKey: "review/reviewer"}}
	got, err := f.inspect(execution, "", "", &inspectionGuard{}, false)
	if err != nil || got.Detail == nil {
		t.Fatalf("%+v, %v", got, err)
	}
	if got.Profile != "explore" || got.Detail.CallerProfile != "dev/base" || got.Detail.StateDir != dir || got.Detail.CWD != "/tree/wt" {
		t.Errorf("inspection = %+v %+v", got, got.Detail)
	}
	// Without a run info the run is looked up on the caller's own profile, which does not hold it.
	execution.Run = nil
	if _, err := f.inspect(execution, "", "", &inspectionGuard{}, false); !hasClass(err, native.ProfileInspectionUnknownSubagent) {
		t.Errorf("a run of another profile without its run info: %v", err)
	}
}

// A profile run names a run of its own profile: any run held there is in full, its working
// directory the profile's, its caller as the profile's session reads an
// address, and the agent definitions of every kind: an agent.json, an inline entry, a prompt.md
// and one no longer configured.
func TestInspectSubagentOfTheCallersOwnProfile(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storage := f.storage(t, ownerA, "")
	config := boundConfig(t, f.m, ownerA, "")
	reader, _ := config.NativeSubagent.Agent("reader")
	notes, _ := config.NativeSubagent.Agent("notes")
	f.run(t, storage, "sub_00000001", ownerA, "reader", "")
	f.run(t, storage, "sub_00000002", ownerB, "notes", "")
	f.run(t, storage, "sub_00000003", ownerA, "gone", "")
	cases := []struct {
		id, agent, caller, cwd, path, kind, content string
	}{
		{"sub_00000001", "reader", "dev/base", config.WorkingDir, reader.SourcePath, "json", "{\n  \"description\": \"Reads\"\n}\n"},
		{"sub_00000002", "notes", "dev/base", config.WorkingDir, notes.SourcePath, "markdown", "Notes ```inline``` agent\n"},
		{"sub_00000003", "gone", "dev/base", config.WorkingDir, "", "", ""},
	}
	for _, c := range cases {
		got, err := f.inspect(tools.ExecutionContext{SessionKey: ownerA}, "", c.id, &inspectionGuard{}, false)
		if err != nil || got.Detail == nil {
			t.Fatalf("%s: %+v, %v", c.id, got, err)
		}
		d := got.Detail
		if got.ID != c.id || got.Profile != c.agent || d.CallerProfile != c.caller || d.CWD != c.cwd || d.ConfigPath != c.path || d.ConfigKind != c.kind || string(d.Config) != c.content {
			t.Errorf("%s: %+v %+v", c.id, got, d)
		}
		if d.CurrentUsage != nil || d.TotalUsage != nil || d.HistoryPartial || d.MessagesBackup != "" {
			t.Errorf("%s: a run without a transcript shows %+v", c.id, d)
		}
	}
}

// A run of another admitted profile is in full only when the caller started it; any other is
// its identity and current input tokens, with no path, caller or definition. Every spelling of the
// address binds the same profile.
func TestInspectSubagentOfAnotherProfile(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storage := f.storage(t, ownerA, "local:b/s1/dev/base")
	f.run(t, storage, inspectRunID, ownerA, "explore", inspectTranscript)
	f.run(t, storage, inspectOtherRunID, ownerB, "explore", inspectTranscript)
	for _, address := range []string{"local:b/s1/dev/base", "b/s1/dev/base"} {
		started, err := f.inspect(tools.ExecutionContext{SessionKey: ownerA}, address, inspectRunID, &inspectionGuard{}, false)
		if err != nil || started.Detail == nil || started.Workspace != "b" || started.Detail.CallerProfile != "dev/base" || started.Profile != "explore" {
			t.Fatalf("%s: a run the caller started: %+v, %v", address, started, err)
		}
		restricted, err := f.inspect(tools.ExecutionContext{SessionKey: ownerA}, address, inspectOtherRunID, &inspectionGuard{}, true)
		if err != nil || restricted.Detail != nil || restricted.ContextTokens == nil || *restricted.ContextTokens != 250 {
			t.Fatalf("%s: another's run: %+v, %v", address, restricted, err)
		}
		if restricted.ID != inspectOtherRunID || restricted.Workspace != "b" || restricted.Session != "s1" || restricted.Profile != "explore" {
			t.Errorf("%s: identity = %+v", address, restricted)
		}
	}
	// A sub-agent caller names a run the same way, and not itself.
	execution := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1, ProcessOwner: inspectRunID}
	if got, err := f.inspect(execution, "local:b/s1/dev/base", inspectOtherRunID, &inspectionGuard{}, false); err != nil || got.Detail != nil || got.ContextTokens == nil {
		t.Errorf("a sub-agent caller naming another's run: %+v, %v", got, err)
	}
}

// Every refusal is a class or the target's access refusal, found before the transcript is read:
// an unknown run, a profile without the tool, a malformed id, a profile that is refused, a
// transcript denied, hidden paths for the full detail only, a key that names no caller and a
// request without the caller's transcript rules.
func TestInspectSubagentRefusals(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"none"`)})
	storage := f.storage(t, ownerA, "")
	dir := f.run(t, storage, inspectRunID, ownerA, "explore", inspectTranscript)
	refuseUsageReads(t)
	run := func(execution tools.ExecutionContext, address, subagent string, hide bool) (*inspectionGuard, error) {
		guard := &inspectionGuard{}
		_, err := f.inspect(execution, address, subagent, guard, hide)
		return guard, err
	}
	caller := tools.ExecutionContext{SessionKey: ownerA}
	for _, c := range []struct {
		name, address, subagent string
	}{
		{"an unknown run", "", inspectOtherRunID},
		{"a malformed id", "", "../.runs/" + inspectRunID},
		{"a profile without the tool", "local:b/s1/review/reviewer", inspectRunID},
		{"a run of another profile", "local:b/s1/dev/base", inspectRunID},
	} {
		guard, err := run(caller, c.address, c.subagent, false)
		wantClass := native.ProfileInspectionUnknownSubagent
		if c.name == "a profile without the tool" {
			// b's reviewer refuses access: the same refusal as any inspection of it.
			if by, denied := deniedBy(err); !denied || by != "profile" {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if !hasClass(err, wantClass) || len(guard.judged) != 0 {
			t.Errorf("%s: %v (judged %v)", c.name, err, guard.judged)
		}
	}
	if _, err := run(caller, "local:b/s1/nope/none", inspectRunID, false); !hasClass(err, native.ProfileInspectionUnknown) {
		t.Errorf("an unknown profile: %v", err)
	}
	if _, err := run(caller, "not an address", inspectRunID, false); !hasClass(err, native.ProfileInspectionInvalidAddress) {
		t.Errorf("a bad address: %v", err)
	}
	messages := filepath.Join(dir, "messages.jsonl")
	guard := &inspectionGuard{deny: map[string]bool{messages: true}}
	if _, err := f.inspect(caller, "", inspectRunID, guard, false); !hasClass(err, native.ProfileInspectionTranscriptDenied) || !reflect.DeepEqual(guard.judged, []string{messages}) {
		t.Errorf("a transcript denied: %v (judged %v)", err, guard.judged)
	}
	if _, err := run(caller, "", inspectRunID, true); !hasClass(err, native.ProfileInspectionPathsHidden) {
		t.Errorf("hidden paths: %v", err)
	} else {
		requireNoMarker(t, "paths hidden", err.Error(), f.w.a, "/")
	}
	self := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1, ProcessOwner: inspectRunID, Run: &tools.RunInfo{ProfileKey: "dev/base"}}
	if _, err := run(self, "", "", true); !hasClass(err, native.ProfileInspectionPathsHidden) {
		t.Errorf("a run asking for itself with paths hidden: %v", err)
	}
	selfWithoutID := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1}
	if _, err := run(selfWithoutID, "", "", false); !hasClass(err, native.ProfileInspectionUnknownSubagent) {
		t.Errorf("a sub-agent run without its id: %v", err)
	}
	for _, owner := range []string{"", "a:s1", remoteTranscriptCaller, "a:ghost\x00dev/base"} {
		if _, err := run(tools.ExecutionContext{SessionKey: owner, AgentDepth: 1, ProcessOwner: inspectRunID}, "", "", false); !hasClass(err, native.ProfileInspectionNoCaller) {
			t.Errorf("owner %q: %v", owner, err)
		}
	}
	if _, err := f.m.InspectSubagent(context.Background(), native.SubagentInspectionRequest{Execution: caller, Subagent: inspectRunID}); !hasClass(err, native.ProfileInspectionUnavailable) {
		t.Errorf("no transcript rules: %v", err)
	}
}

// A sub-agent caller inspects a profile as any caller does (T-090 lifts the top-level-only rule):
// the profile is the session key's, whatever the run's depth.
func TestInspectProfileServesASubagentCaller(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	config := boundConfig(t, m, ownerA, "")
	writeTranscript(t, config, usageReaderUser+"\n"+usageReaderFirst+"\n")
	for _, depth := range []int{1, 2} {
		got, err := m.InspectProfile(context.Background(), native.ProfileInspectionRequest{Execution: tools.ExecutionContext{SessionKey: ownerA, AgentDepth: depth}, TranscriptDenied: (&inspectionGuard{}).denied})
		if err != nil || got.Detail == nil || got.Detail.CWD != config.WorkingDir || got.Profile != "dev/base" {
			t.Errorf("depth %d: %+v, %v", depth, got, err)
		}
	}
	if got, err := inspect(m, ownerA, "local:b/s1/dev/base", &inspectionGuard{}); err != nil || got.Detail != nil {
		t.Errorf("another profile: %+v, %v", got, err)
	}
}

// A folder agent is named by its folder, as the run file records it; a run file with no agent
// names it only to the run itself, from its own run info.
func TestInspectSubagentProfileIsTheAgentName(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{})
	storage := f.storage(t, ownerA, "")
	writeWorkspaceTestFile(t, filepath.Join(f.w.a, ".jad", "subagents", "web", "agent.json"), "{\n  \"description\": \"Browses\"\n}\n")
	f.run(t, storage, "sub_00000001", ownerA, "web", "")
	f.run(t, storage, "sub_00000002", ownerA, "", "")
	got, err := f.inspect(tools.ExecutionContext{SessionKey: ownerA}, "", "sub_00000001", &inspectionGuard{}, false)
	if err != nil || got.Detail == nil || got.Profile != "web" || filepath.Base(filepath.Dir(got.Detail.ConfigPath)) != "web" {
		t.Fatalf("folder agent: %+v, %v", got, err)
	}
	legacy, err := f.inspect(tools.ExecutionContext{SessionKey: ownerA}, "", "sub_00000002", &inspectionGuard{}, false)
	if err != nil || legacy.Profile != "" {
		t.Fatalf("a run file without an agent named by another call: %+v, %v", legacy, err)
	}
	for name, execution := range map[string]tools.ExecutionContext{
		"agent name": {SessionKey: ownerA, AgentDepth: 1, ProcessOwner: "sub_00000002", AgentName: "web"},
		"run info":   {SessionKey: ownerA, AgentDepth: 1, ProcessOwner: "sub_00000002", Run: &tools.RunInfo{Subagent: &tools.SubagentRunInfo{Name: "web"}}},
		"folder":     {SessionKey: ownerA, AgentDepth: 1, ProcessOwner: "sub_00000002", Run: &tools.RunInfo{Subagent: &tools.SubagentRunInfo{Agent: &sessionfs.NativeSubagentAgent{Dir: "/x/agents/web"}}}},
	} {
		if self, err := f.inspect(execution, "", "", &inspectionGuard{}, false); err != nil || self.Profile != "web" {
			t.Errorf("%s: %+v, %v", name, self, err)
		}
	}
}

// The caller is its plain profile, whichever profile it is.
func TestSubagentCallerProfileIsPlain(t *testing.T) {
	for _, c := range []struct{ owner, fallback, want string }{
		{ownerA, "", "dev/base"},
		{"b:other\x00review/reviewer", "", "review/reviewer"},
		{"", ownerB, "dev/base"},
		{"", "", ""},
		{remoteTranscriptCaller, "", ""},
		{"a:s1\x00", "", ""},
	} {
		if got := subagentCallerProfile(c.owner, c.fallback); got != c.want {
			t.Errorf("subagentCallerProfile(%q, %q) = %q, want %q", c.owner, c.fallback, got, c.want)
		}
	}
}
