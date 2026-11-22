package native

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// workspaceStateFixture is a workspace W whose profile works in W/sub with restricted reads
// ({workspace} only), so the state under W/.jad/state is outside what the sandbox reaches
// (T-069 D6); the profiles of session demo keep their transcripts there.
type workspaceStateFixture struct {
	w, sub    string
	list      *listFixture
	execution tools.ExecutionContext
	sandbox   *sessionfs.SandboxSettings
}

func newWorkspaceStateFixture(t *testing.T) *workspaceStateFixture {
	t.Helper()
	useOwnTempDir(t)
	w := realTempDir(t)
	sub := filepath.Join(w, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &workspaceStateFixture{w: w, sub: sub}
	f.list = &listFixture{dir: filepath.Join(w, ".jad", "state"), profiles: &fakeTranscriptProfiles{targets: map[string]TranscriptTarget{}}, settings: transcriptsTestSettings()}
	f.list.addProfile(t, "demo", "dev/coder", userLine("own question")+"\n", 0)
	f.list.addProfile(t, "demo", "dev/reviewer", userLine("other question")+"\n", 0)
	f.sandbox = bwrapSandbox()
	f.sandbox.ReadPaths, f.sandbox.WritablePaths = []string{"{workspace}"}, []string{"{workspace}"}
	f.execution = tools.ExecutionContext{
		CallID: "c", SessionKey: listCaller, WorkspaceRoot: sub, WorkspaceDir: w,
		SessionDir:      filepath.Join(f.list.dir, "demo"),
		ProfileStateDir: filepath.Join(f.list.dir, "demo", "dev", "coder"),
		Environment:     &tools.Environment{Sandbox: f.sandbox},
	}
	return f
}

func (f *workspaceStateFixture) reviewer() string {
	return f.list.profiles.targets["demo|dev/reviewer"].Files.Messages
}

// The state folder is outside the sandbox's reach, which the call's own policy says; a logical
// selector's file there is shown all the same, and nothing else is: a file outside, a link
// that leads out, a hidden path, a deny rule and the call's path scope still refuse.
func TestLogicalTranscriptDeniedExemptsOnlyTheWorkspaceState(t *testing.T) {
	f := newWorkspaceStateFixture(t)
	var policy sessionfs.NativePathPolicy
	reviewer := f.reviewer()
	if !transcriptDenied(scopedPolicy(policy, f.execution), reviewer) {
		t.Fatal("premise: the restricted sandbox does not reach the state folder")
	}
	if logicalTranscriptDenied(policy, reviewer, f.execution) {
		t.Fatal("a transcript in the workspace state was refused")
	}
	if logicalTranscriptDenied(policy, filepath.Join(f.list.dir, "demo", "dev", "nobody", "messages.jsonl"), f.execution) {
		t.Fatal("a transcript not made yet in the workspace state was refused")
	}

	outside := filepath.Join(realTempDir(t), "messages.jsonl")
	if err := os.WriteFile(outside, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !logicalTranscriptDenied(policy, outside, f.execution) {
		t.Error("a file outside the state folder and the reach was shown")
	}
	link := filepath.Join(f.list.dir, "demo", "dev", "coder", "link.jsonl")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if !logicalTranscriptDenied(policy, link, f.execution) {
		t.Error("a link out of the state folder was shown")
	}
	dangling := filepath.Join(f.list.dir, "demo", "dev", "coder", "dangling.jsonl")
	if err := os.Symlink(filepath.Join(filepath.Dir(outside), "gone", "messages.jsonl"), dangling); err != nil {
		t.Fatal(err)
	}
	if !logicalTranscriptDenied(policy, dangling, f.execution) {
		t.Error("a dangling link out of the state folder was shown")
	}

	hidden := f.execution
	restricted := *f.sandbox
	restricted.HidePaths = []string{filepath.Dir(reviewer)}
	hidden.Environment = &tools.Environment{Sandbox: &restricted}
	if !logicalTranscriptDenied(policy, reviewer, hidden) {
		t.Error("a hidden path was shown")
	}
	if logicalTranscriptDenied(policy, f.list.profiles.targets["demo|dev/coder"].Files.Messages, hidden) {
		t.Error("a path next to the hidden one was refused")
	}
	deny := sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(reviewer)}}}
	if !logicalTranscriptDenied(deny, reviewer, f.execution) {
		t.Error("a deny rule was ignored")
	}
	scoped := f.execution
	scoped.PathScope = &tools.PathScope{Allow: []string{"."}}
	if !logicalTranscriptDenied(policy, reviewer, scoped) {
		t.Error("the call's path scope was ignored")
	}

	// The state folder is known from the session folder when there is no W; nothing known (the
	// remote API) leaves the rules as they are.
	noW := f.execution
	noW.WorkspaceDir = ""
	if logicalTranscriptDenied(policy, reviewer, noW) {
		t.Error("the session folder did not name the state folder")
	}
	none := f.execution
	none.WorkspaceDir, none.SessionDir = "", ""
	if !logicalTranscriptDenied(policy, reviewer, none) {
		t.Error("without a state folder the reach was not applied")
	}
	// W reached through a link names the same state folder.
	linked := filepath.Join(realTempDir(t), "w-link")
	if err := os.Symlink(f.w, linked); err != nil {
		t.Fatal(err)
	}
	viaLink := f.execution
	viaLink.WorkspaceDir = linked
	if logicalTranscriptDenied(policy, reviewer, viaLink) {
		t.Error("W reached through a link did not name its state folder")
	}
}

// transcript: profile: and subagent: read the workspace state under a restricted sandbox with
// the working directory below W; path: still follows the path rules and is refused there.
func TestTranscriptLogicalSelectorsReadTheWorkspaceState(t *testing.T) {
	f := newWorkspaceStateFixture(t)
	runDir := filepath.Join(f.list.dir, "demo", "dev", "coder", "tools", ".subagents", "call-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestTranscript(t, filepath.Join(runDir, "messages.jsonl"), userLine("child task"), answerLine(1, 1, textItem("child answer")))
	writeTestTranscript(t, f.reviewer(), userLine("other question"), answerLine(1, 1, textItem("other answer")))
	runs := NewSubagentManager()
	runs.runs["sub_00000001"] = &subagentRun{id: "sub_00000001", owner: listCaller, dir: runDir}
	settings := transcriptTestSettings()
	settings.AllowPath = true
	tool, err := NewTranscriptTool(settings, TranscriptFiles{Messages: f.list.profiles.targets["demo|dev/coder"].Files.Messages}, uniqueProfiles{f.list.profiles}, runs)
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string) string {
		return callTranscripts(t, tool, `{"path":"`+path+`"}`, f.execution)
	}
	if out := call("profile:dev/reviewer"); !strings.Contains(out, "other answer") {
		t.Fatalf("profile: = %s", out)
	}
	if out := call("subagent:sub_00000001"); !strings.Contains(out, "child answer") {
		t.Fatalf("subagent: = %s", out)
	}
	out := call("path:" + f.reviewer())
	if !strings.Contains(out, "path_outside_workspace") && !strings.Contains(out, "path_outside_agent_paths") {
		t.Fatalf("path: reached the state folder: %s", out)
	}
	// A hidden transcript is still refused through the logical selector.
	hidden := *f.sandbox
	hidden.HidePaths = []string{filepath.Dir(f.reviewer())}
	execution := f.execution
	execution.Environment = &tools.Environment{Sandbox: &hidden}
	if out := callTranscripts(t, tool, `{"path":"profile:dev/reviewer"}`, execution); !strings.Contains(out, "path_denied") {
		t.Fatalf("a hidden transcript = %s", out)
	}
}

// The transcripts listing, profile_info and profile_action answer for the profiles of the
// session with the working directory below W and restricted reads.
func TestProfileListingsReadTheWorkspaceState(t *testing.T) {
	f := newWorkspaceStateFixture(t)
	storage := filepath.Join(f.list.dir, "demo", "dev", "coder", "tools", ".subagents")
	runDir := filepath.Join(storage, "call-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestTranscript(t, filepath.Join(runDir, "messages.jsonl"), userLine("child task"), answerLine(1, 1, textItem("child answer")))
	if err := newSubagentStore(storage, nil).write(subagentManifest{Version: subagentManifestVersion, ID: "sub_00000001", Owner: listCaller, State: subagentRunDone, StartedAt: time.Now(), Dir: runDir}); err != nil {
		t.Fatal(err)
	}
	coder := f.list.profiles.targets["demo|dev/coder"]
	coder.SubagentDir = storage
	f.list.profiles.targets["demo|dev/coder"], f.list.profiles.targets["|dev/coder"] = coder, coder
	listing := f.list.tool(t, nil)
	out := callTranscripts(t, listing, `{"path":"profile:dev/coder"}`, f.execution)
	if !strings.Contains(out, "sub_00000001") || strings.Contains(out, "hidden") {
		t.Fatalf("transcripts listing = %s", out)
	}

	actions := &profileInfoActions{fakeProfileActions: &fakeProfileActions{}}
	info, err := NewProfileInfoTool(profileInfoTestSettings(), uniqueProfiles{f.list.profiles}, actions, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := callTranscripts(t, info, `{"path":"profile:dev/reviewer"}`, f.execution); strings.Contains(out, "profile_denied") || !strings.Contains(out, "profile:demo/dev/reviewer") {
		t.Fatalf("profile_info summary = %s", out)
	}
	infoFixture := &profileInfoFixture{list: &listFixture{dir: f.list.dir, profiles: f.list.profiles, settings: f.list.settings}, actions: actions, tool: info}
	if page := infoFixture.page(t, `{"path":"session"}`, f.execution); len(page.Items) != 2 || page.Hidden != 0 {
		t.Fatalf("profile_info listing = %+v", page)
	}

	act := &fakeProfileActions{}
	port, err := NewProfileActionTool(profileActionTestSettings(), uniqueProfiles{f.list.profiles}, act)
	if err != nil {
		t.Fatal(err)
	}
	if out := callTranscripts(t, port, `{"action":"compact","path":"profile:dev/reviewer"}`, f.execution); strings.Contains(out, "profile_denied") || len(act.calls) != 1 {
		t.Fatalf("profile_action = %s, calls %v", out, act.calls)
	}

	// The same listings with the transcripts hidden count them out.
	hidden := *f.sandbox
	hidden.HidePaths = []string{filepath.Dir(f.reviewer()), runDir}
	execution := f.execution
	execution.Environment = &tools.Environment{Sandbox: &hidden}
	if out := callTranscripts(t, listing, `{"path":"profile:dev/coder"}`, execution); strings.Contains(out, "sub_00000001") || !strings.Contains(out, "hidden") {
		t.Fatalf("transcripts listing with a hidden run = %s", out)
	}
	if page := infoFixture.page(t, `{"path":"session"}`, execution); len(page.Items) != 1 || page.Hidden != 1 {
		t.Fatalf("profile_info listing with a hidden transcript = %+v", page)
	}
	if out := callTranscripts(t, port, `{"action":"compact","path":"profile:dev/reviewer"}`, execution); !strings.Contains(out, "profile_denied") {
		t.Fatalf("profile_action on a hidden transcript = %s", out)
	}
}
