package app

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AGENT-03 (design_unified_agent_runs.md §6, "Narrowing"): the sandbox of a caller holds at every
// level of a mixed chain, checked with real bwrap (requireBwrap skips the test only where bwrap
// cannot run). The chain is
//
//	level 0  dev/coder, a profile run in its own bwrap sandbox, may write dirs 0, 1, 2
//	level 1  its sub-agent explore, called with sandbox narrow1: dirs 1, 2
//	level 2  review/reviewer, messaged by explore with sandbox narrow2: dir 2 (the second test
//	         sends the message with no choice, and the reviewer takes explore's: dirs 1, 2)
//	level 3  its sub-agent finder, which takes the reviewer's sandbox as it is
//
// and every level runs exec to write a file into each of the three dirs and into a fourth dir no
// template names. The files that exist afterwards show what each level could write.

const bwrapChainLevels = 4

// bwrapChainExec is the command of level: one write into each directory, silent when refused.
func bwrapChainExec(level int, dirs []string) string {
	var script strings.Builder
	for _, dir := range dirs {
		fmt.Fprintf(&script, "echo level-%d > %q 2>/dev/null; ", level, filepath.Join(dir, fmt.Sprintf("by-level-%d.txt", level)))
	}
	return script.String() + "true"
}

// bwrapChainScript is the model of every level: its first request runs exec, its second makes
// the call to the next level, and its last answers. The level is told by the text it was started
// with, the lowest of those its request holds (a caller's request holds the next level's text in
// its own call).
func bwrapChainScript(dirs []string, choiceAtLevel2 bool) func(model, body string) string {
	markers := []string{"start the chain", "LEVEL-1", "LEVEL-2", "LEVEL-3"}
	return func(_, body string) string {
		level := -1
		for index, marker := range markers {
			if strings.Contains(body, marker) {
				level = index
				break
			}
		}
		if level < 0 {
			return ""
		}
		switch outputs := strings.Count(body, `"function_call_output"`); {
		case outputs == 0:
			return layoutCall(fmt.Sprintf("call-exec-%d", level), "exec", map[string]any{"code": bwrapChainExec(level, dirs)})
		case outputs == 1 && level == 0:
			return layoutCall("call-1", "subagent", map[string]any{"agent": "explore", "task": "LEVEL-1", "sandbox": "narrow1"})
		case outputs == 1 && level == 1:
			arguments := map[string]any{"profile": "review/reviewer", "message": "LEVEL-2"}
			if choiceAtLevel2 {
				arguments["sandbox"] = "narrow2"
			}
			return layoutCall("call-2", "profile_message", arguments)
		case outputs == 1 && level == 2:
			return layoutCall("call-3", "subagent", map[string]any{"agent": "finder", "task": "LEVEL-3"})
		}
		return ""
	}
}

// runBwrapChain runs the chain and checks, from the files each level wrote into the four
// directories, that level k could write exactly the directories want[k] marks. With
// choiceAtLevel2 the message to the reviewer names narrow2; without it the reviewer, which has
// no sandbox of its own, takes its caller's.
func runBwrapChain(t *testing.T, choiceAtLevel2 bool, want [bwrapChainLevels][]bool) {
	t.Helper()
	requireBwrap(t)
	f := newLayoutFixture(t)
	outside := t.TempDir()
	if real, err := filepath.EvalSymlinks(outside); err == nil {
		outside = real
	}
	dirs := make([]string, 4)
	for index := range dirs {
		dirs[index] = filepath.Join(outside, fmt.Sprintf("dir%d", index))
		if err := os.MkdirAll(dirs[index], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// dirs[3] is named by no template: no level may write it.
	template := func(paths ...string) string {
		quoted := make([]string, len(paths))
		for index, path := range paths {
			quoted[index] = fmt.Sprintf("%q", path)
		}
		return `{"schema_version":1,"description":"Narrows","enabled":true,"backend":"bwrap","tools":["exec"],"write":{"paths":[` + strings.Join(quoted, ",") + `,"{tmp}"],"plan_paths":["{tmp}"]}}`
	}
	if err := os.MkdirAll(filepath.Join(f.global, "sandbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.overwrite(t, "sandbox/narrow1.json", template(dirs[1], dirs[2]))
	f.overwrite(t, "sandbox/narrow2.json", template(dirs[2]))
	f.overwrite(t, "tools/coding/exec.json", `{"native":{"exec":{"spill":{"enabled":false}},"async":{},"profile_message":{"max_chain":8,"sandbox_choice":["narrow2"]},`+
		`"subagent":{"max_depth":6,"sandbox_choice":["narrow1"],"agents":{`+
		`"explore":{"description":"Messages the reviewer.","tools":["exec","profile_message"]},`+
		`"finder":{"description":"Writes.","tools":["exec"]}}}},"mcp":{}}`)
	sandbox := fmt.Sprintf(`"settings":{"sandbox":{"enabled":true,"backend":"bwrap","executable":"bwrap","writable_paths":[%q,%q,%q,"{tmp}"],"plan_writable_paths":["{tmp}"]}}`, dirs[0], dirs[1], dirs[2])
	f.overwrite(t, "profiles/dev/coder.json", `{"models":["openai/small"],"model_default":"openai/small","toolset":"coding/exec",`+sandbox+`}`)
	f.overwrite(t, "profiles/review/reviewer.json", `{"models":["openai/large"],"toolset":"coding/exec"}`)
	f.script = bwrapChainScript(dirs, choiceAtLevel2)
	status, body := f.do(t, http.MethodPost, "/api/sessions/local:demo/run?profile="+url.QueryEscape("dev/coder"), `{"input":"start the chain"}`)
	if status != http.StatusOK || !strings.Contains(body, "event: completed") {
		t.Fatalf("run: %d %s", status, body)
	}
	awaitTargetSessionFree(t, f)
	// What each level wrote: the dirs it could write hold its file.
	for level := range bwrapChainLevels {
		for index, dir := range dirs {
			_, err := os.Stat(filepath.Join(dir, fmt.Sprintf("by-level-%d.txt", level)))
			if wrote := err == nil; wrote != want[level][index] {
				t.Errorf("level %d: wrote into dir%d = %v, want %v", level, index, wrote, want[level][index])
			}
		}
	}
	m := newRunBaselineMasker(map[string]string{f.cwd: "<cwd>", f.root: "<root>", f.api.URL: "<api>"})
	transcripts := runTranscripts(t, filepath.Join(f.cwd, ".jad", "state"), m)
	if strings.Count(transcripts, "=== ") != 4 {
		t.Fatalf("want the transcripts of the coder, its child, the reviewer and the reviewer's child:\n%s", transcripts)
	}
	for _, run := range mixedRunManifests(t, f) {
		if run.State != "done" {
			t.Fatalf("run %+v did not end done", run)
		}
	}
}

// With the choice at level 2 the reviewer is narrowed to dir 2, and its sub-agent keeps that.
func TestRealBwrapNarrowsTheSandboxAtEveryLevelOfAMixedChain(t *testing.T) {
	runBwrapChain(t, true, [bwrapChainLevels][]bool{
		{true, true, true, false},
		{false, true, true, false},
		{false, false, true, false},
		{false, false, true, false},
	})
}

// With no choice at level 2 the reviewer takes the sandbox of its caller, the sub-agent narrowed
// to dirs 1 and 2, and passes it on to its own sub-agent.
func TestRealBwrapTargetWithoutAChoiceKeepsTheCallersSandboxAtEveryLevel(t *testing.T) {
	runBwrapChain(t, false, [bwrapChainLevels][]bool{
		{true, true, true, false},
		{false, true, true, false},
		{false, true, true, false},
		{false, true, true, false},
	})
}
