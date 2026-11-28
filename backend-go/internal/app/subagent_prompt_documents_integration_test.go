package app

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// defaultDocuments is the fixture's default prompt documents: G/system_instructions has a.md
// and b.md, W/.jad/system_instructions b.md and c.md, and the working directory a c.md. The
// documents of one name come from the nearest folder (working directory, W, G) in the place
// of the first, so the order is a (G), b (W), c (working directory).
func defaultDocuments() (map[string]map[string]string, map[string]string) {
	return map[string]map[string]string{
			"global":    {"a.md": "GLOBAL A DOC", "b.md": "GLOBAL B DOC"},
			"workspace": {"b.md": "WORKSPACE B DOC", "c.md": "WORKSPACE C DOC"},
		},
		map[string]string{"c.md": "CWD C DOC"}
}

// wantInOrder checks that every text is in the prompt, in the given order, and that none of the
// absent ones is.
func wantInOrder(t *testing.T, label, prompt string, present, absent []string) {
	t.Helper()
	last := -1
	for _, text := range present {
		at := strings.Index(prompt, text)
		if at < 0 || at < last {
			t.Fatalf("%s: %q is missing or out of order (at %d, after %d):\n%s", label, text, at, last, prompt)
		}
		last = at
	}
	for _, text := range absent {
		if strings.Contains(prompt, text) {
			t.Fatalf("%s: the prompt has %q:\n%s", label, text, prompt)
		}
	}
}

// A profile and an agent that list no prompt documents read the same defaults: G then W, a
// nearer file of the same name in the place of the earlier one.
func TestProfileAndSubagentReadTheSameDefaultPromptDocuments(t *testing.T) {
	instructions, files := defaultDocuments()
	f := newSubagentFixtureWithFiles(t, map[string]any{
		"model": "child.json", "instructions": "You are the explorer.",
		"__system_instructions": instructions,
	}, files)
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	present := []string{"GLOBAL A DOC", "WORKSPACE B DOC", "CWD C DOC"}
	absent := []string{"GLOBAL B DOC", "WORKSPACE C DOC"}
	parent := f.provider.forModel("parent-model")
	child := f.provider.forModel("child-model")
	if len(parent) != 2 || len(child) != 2 {
		t.Fatalf("provider requests: parent %d (want 2), child %d (want 2)", len(parent), len(child))
	}
	wantInOrder(t, "parent", parent[0].Text, present, absent)
	// The child's instructions come first, then the same documents.
	wantInOrder(t, "child", child[0].Text, append([]string{"You are the explorer."}, present...), absent)
	if !strings.Contains(child[1].Text, "CWD C DOC") {
		t.Fatalf("the child's second round lost its documents:\n%s", child[1].Text)
	}
}

// An agent's empty list reads nothing, and the profile's own explicit list is never the agent's:
// the child reads the defaults while the parent reads its list.
func TestSubagentPromptDocumentsAreItsOwnNeverTheParents(t *testing.T) {
	instructions, files := defaultDocuments()
	files["parent-only.md"] = "PARENT ONLY DOC"
	t.Run("a list opts out", func(t *testing.T) {
		f := newSubagentFixtureWithFiles(t, map[string]any{
			"model": "child.json", "instructions": "You are the explorer.", "prompt_documents": []string{},
			"__system_instructions": instructions,
		}, files)
		if body := f.run(t); !strings.Contains(body, "event: completed") {
			t.Fatalf("run did not complete:\n%s", body)
		}
		child := f.provider.forModel("child-model")
		wantInOrder(t, "child", child[0].Text, []string{"You are the explorer."}, []string{"GLOBAL A DOC", "WORKSPACE B DOC", "CWD C DOC"})
		wantInOrder(t, "parent", f.provider.forModel("parent-model")[0].Text, []string{"GLOBAL A DOC", "WORKSPACE B DOC", "CWD C DOC"}, nil)
	})
	t.Run("the parent's list is not inherited", func(t *testing.T) {
		f := newSubagentFixtureWithFiles(t, map[string]any{
			"model": "child.json", "instructions": "You are the explorer.",
			"__system_instructions": instructions,
			"__session":             map[string]any{"__profile_extra": map[string]any{"prompt_documents": []string{"parent-only.md"}}},
		}, files)
		if body := f.run(t); !strings.Contains(body, "event: completed") {
			t.Fatalf("run did not complete:\n%s", body)
		}
		wantInOrder(t, "parent", f.provider.forModel("parent-model")[0].Text, []string{"PARENT ONLY DOC"}, []string{"GLOBAL A DOC", "WORKSPACE B DOC"})
		wantInOrder(t, "child", f.provider.forModel("child-model")[0].Text,
			[]string{"You are the explorer.", "GLOBAL A DOC", "WORKSPACE B DOC", "CWD C DOC"}, []string{"PARENT ONLY DOC"})
	})
}

// An agent folder reads the defaults from the session's working directory, not from its own
// folder, after its prompt.md; an absolute path in an agent's list is the file as it is.
func TestSubagentFolderAndAbsolutePromptDocuments(t *testing.T) {
	instructions, files := defaultDocuments()
	files["agent-files/explore/agent.json"] = `{"description":"Finds facts.","model":"child.json"}`
	files["agent-files/explore/prompt.md"] = "FOLDER PROMPT"
	files["agent-files/explore/c.md"] = "FOLDER C DOC"
	t.Run("defaults", func(t *testing.T) {
		f := newSubagentFixtureWithFiles(t, map[string]any{"__agents_dir": "agent-files", "__system_instructions": instructions}, files)
		if body := f.run(t); !strings.Contains(body, "event: completed") {
			t.Fatalf("run did not complete:\n%s", body)
		}
		wantInOrder(t, "child", f.provider.forModel("child-model")[0].Text,
			[]string{"FOLDER PROMPT", "GLOBAL A DOC", "WORKSPACE B DOC", "CWD C DOC"}, []string{"FOLDER C DOC", "GLOBAL B DOC"})
	})
	t.Run("an absolute path", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "outside.md")
		writeFile(t, outside, []byte("OUTSIDE DOC"))
		f := newSubagentFixtureWithFiles(t, map[string]any{
			"model": "child.json", "instructions": "You are the explorer.", "prompt_documents": []string{outside},
			"__system_instructions": instructions,
		}, files)
		if body := f.run(t); !strings.Contains(body, "event: completed") {
			t.Fatalf("run did not complete:\n%s", body)
		}
		wantInOrder(t, "child", f.provider.forModel("child-model")[0].Text,
			[]string{"You are the explorer.", "OUTSIDE DOC"}, []string{"GLOBAL A DOC", "WORKSPACE B DOC", "CWD C DOC"})
	})
}

// The documents a child runs with are the resolved files, and its run info names them as the
// agent's prompt files.
func TestSubagentRunInfoNamesTheResolvedDefaultDocuments(t *testing.T) {
	instructions, files := defaultDocuments()
	f := newSubagentFixtureWithFiles(t, map[string]any{"model": "child.json", "__system_instructions": instructions}, files)
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: f.config.Roots[0].Layout.Workspace, GlobalDir: f.config.Roots[0].Layout.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := sessionfs.Resolve(loaded.Roots, "demo")
	if err != nil {
		t.Fatal(err)
	}
	config, err := sessionfs.LoadSessionSettings(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	agent, ok := config.NativeSubagent.Agent("explore")
	if !ok {
		t.Fatal("the explore agent is missing")
	}
	global, workspace := location.Root.Layout.GlobalDir, location.Root.Layout.Workspace
	want := []string{
		filepath.Join(global, "system_instructions", "a.md"),
		filepath.Join(workspace, ".jad", "system_instructions", "b.md"),
		filepath.Join(f.workspace, "c.md"),
	}
	if !slices.Equal(agent.PromptDocuments, want) {
		t.Fatalf("agent documents = %v, want %v", agent.PromptDocuments, want)
	}
	info := buildChildRunInfo(config, config, agent, "", tools.ExecutionContext{})
	if !slices.Equal(info.PromptFiles, want) {
		t.Fatalf("run info prompt files = %v, want %v", info.PromptFiles, want)
	}
}
