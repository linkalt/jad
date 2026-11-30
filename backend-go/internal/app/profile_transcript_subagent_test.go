package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// ptsCall is the profile_transcript tool over the real profile port, called as execution.
func ptsCall(t *testing.T, f *inspectSubagentFixture, allowChildren bool, execution tools.ExecutionContext, arguments map[string]any) (map[string]any, string) {
	t.Helper()
	settings := transcriptSettings(false)
	settings.AllowChildren = allowChildren
	tool, err := native.NewProfileTranscriptTool(settings, native.TranscriptFiles{}, f.m)
	if err != nil {
		t.Fatal(err)
	}
	normalized := tool.NormalizeArguments(arguments)
	res, err := tool.ExecuteResult(context.Background(), normalized, execution)
	if err != nil {
		t.Fatal(err)
	}
	text, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	head, body, _ := strings.Cut(text, "\n")
	var parsed map[string]any
	if strings.HasPrefix(head, "{") {
		if err := json.Unmarshal([]byte(head), &parsed); err != nil {
			t.Fatalf("head %q: %v", head, err)
		}
		return parsed, body
	}
	return nil, text
}

func ptsErr(head map[string]any) string {
	code, _ := head["error"].(string)
	return code
}

const ptsReviewer = `,"access":"none","toolset":"coding/none"`

// A sub-agent reads its own run on the profile it lives on, whatever that profile's access says
// about its starter and whatever allow_children says: the run info names the profile and the
// session, a grandchild's own id is the one read, and nothing but the run itself is read.
func TestProfileTranscriptSubagentSelfOnAnotherSessionProfile(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{bReviewer: reviewerWith(ptsReviewer)})
	storageB := f.storage(t, "b:s1\x00review/reviewer", "")
	outerDir := f.run(t, storageB, inspectRunID, ownerA, "explore", "")
	writeWorkspaceTestFile(t, filepath.Join(outerDir, "messages.jsonl"), remoteUser("outer question")+remoteAnswer(1, "outer answer"))
	innerDir := f.run(t, storageB, inspectOtherRunID, ownerA, "scout", "")
	writeWorkspaceTestFile(t, filepath.Join(innerDir, "messages.jsonl"), remoteUser("inner question")+remoteAnswer(1, "inner answer"))
	resolved, err := sessionfs.Resolve(f.m.resolver.currentRoots(), "b:s1")
	if err != nil {
		t.Fatal(err)
	}
	target := resolved.Reference

	execution := tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1, ProcessOwner: inspectRunID, Run: &tools.RunInfo{ProfileKey: "review/reviewer", SessionRef: target}}
	head, body := ptsCall(t, f, false, execution, map[string]any{"source": "default"})
	if ptsErr(head) != "" || head["subagent"] != inspectRunID || head["profile"] != nil || !strings.Contains(body, "outer question") {
		t.Fatalf("self read: %v %q", head, body)
	}
	// The grandchild's run info still names the outer child; its own id is what it reads.
	execution.AgentDepth, execution.ProcessOwner = 2, inspectOtherRunID
	execution.Run = &tools.RunInfo{ProfileKey: "review/reviewer", SessionRef: target, Subagent: &tools.SubagentRunInfo{RunID: inspectRunID, Depth: 1, RunDir: func() string { return outerDir }}}
	head, body = ptsCall(t, f, false, execution, map[string]any{"source": "default"})
	if ptsErr(head) != "" || head["subagent"] != inspectOtherRunID || !strings.Contains(body, "inner question") || strings.Contains(body, "outer question") {
		t.Fatalf("depth 2: %v %q", head, body)
	}
	// Another run on that profile is not its own: allow_children is off, so it is refused.
	if head, _ = ptsCall(t, f, false, execution, map[string]any{"subagent": inspectRunID}); ptsErr(head) != "profile_transcript_children_denied" {
		t.Fatalf("another run: %v", head)
	}
	// A run that is gone from its profile is not found, and the starter's own profile never answers.
	execution.ProcessOwner = "sub_00000000"
	if head, _ = ptsCall(t, f, false, execution, map[string]any{}); ptsErr(head) != "no_such_run" {
		t.Fatalf("gone run: %v", head)
	}
}

// profile and subagent together read a run of that profile once its access admits the caller, from
// the default, the backup and a tag file; a profile whose access refuses the caller answers
// profile_denied with no run looked up.
func TestProfileTranscriptSubagentOnAdmittedAndDeniedProfile(t *testing.T) {
	f := newInspectSubagentFixture(t, messageWorkspaceOptions{bReviewer: reviewerWith(ptsReviewer)})
	storage := f.storage(t, ownerA, "local:b/s1/dev/base")
	dir := f.run(t, storage, inspectRunID, ownerA, "explore", "")
	writeWorkspaceTestFile(t, filepath.Join(dir, "messages.jsonl"), remoteUser("live question")+remoteAnswer(1, "live answer"))
	writeWorkspaceTestFile(t, filepath.Join(dir, "messages.backup.jsonl"), remoteUser("old question")+remoteAnswer(1, "old answer"))
	writeWorkspaceTestFile(t, filepath.Join(dir, "messages.test.jsonl"), remoteUser("tag question")+remoteAnswer(1, "tag answer"))
	reviewer := f.run(t, f.storage(t, "b:s1\x00review/reviewer", ""), inspectRunID, ownerA, "explore", "")
	writeWorkspaceTestFile(t, filepath.Join(reviewer, "messages.jsonl"), remoteUser("hidden question")+remoteAnswer(1, "hidden answer"))

	execution := tools.ExecutionContext{SessionKey: ownerA}
	for source, want := range map[string]string{"default": "live question", "backup": "old question", "test": "tag question", "": "live question"} {
		head, body := ptsCall(t, f, false, execution, map[string]any{"profile": "local:b/s1/dev/base", "subagent": inspectRunID, "source": source})
		if ptsErr(head) != "" || head["subagent"] != inspectRunID || !strings.Contains(body, want) {
			t.Fatalf("source %q: %v %q", source, head, body)
		}
	}
	head, body := ptsCall(t, f, false, execution, map[string]any{"profile": "local:b/s1/review/reviewer", "subagent": inspectRunID})
	if ptsErr(head) != "profile_denied" || strings.Contains(body, "hidden") {
		t.Fatalf("denied profile: %v %q", head, body)
	}
	if head, _ = ptsCall(t, f, false, execution, map[string]any{"profile": "local:b/s1/dev/base", "subagent": "sub_00000000"}); ptsErr(head) != "no_such_run" {
		t.Fatalf("unknown run: %v", head)
	}
}
