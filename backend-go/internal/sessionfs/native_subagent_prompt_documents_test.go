package sessionfs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// newAgentPromptFixture is a catalog-layout session whose toolset has the subagent tool with the
// given inline agents. A folder agent is written under W/.jad/subagents, a default folder of
// the loader. The session's own profile reads no document when profileOptsOut, so a test sees
// the agents' documents alone.
func newAgentPromptFixture(t *testing.T, inline map[string]any, profileOptsOut bool) promptDocFixture {
	t.Helper()
	spec := layouttest.Spec{Native: map[string]any{"subagent": map[string]any{"agents": inline}}}
	if profileOptsOut {
		spec.ProfileExtra = map[string]any{"prompt_documents": []string{}}
	}
	return newPromptDocFixture(t, spec)
}

// agentFolder is the folder of the agent folder named name.
func (f promptDocFixture) agentFolder(name string) string {
	return filepath.Join(f.Root, "subagents", name)
}

func (f promptDocFixture) agent(t *testing.T, name string) NativeSubagentAgent {
	t.Helper()
	config := f.mustLoad(t)
	if config.NativeSubagent == nil {
		t.Fatal("no subagent settings")
	}
	agent, ok := config.NativeSubagent.Agent(name)
	if !ok {
		t.Fatalf("agent %s is missing from %v", name, agentNames(config.NativeSubagent))
	}
	return agent
}

func wantAgentDocuments(t *testing.T, agent NativeSubagentAgent, paths []string, text string) {
	t.Helper()
	if !slices.Equal(agent.PromptDocuments, paths) {
		t.Fatalf("%s documents = %v, want %v", agent.Name, agent.PromptDocuments, paths)
	}
	if agent.PromptText != text {
		t.Fatalf("%s prompt = %q, want %q", agent.Name, agent.PromptText, text)
	}
}

// An agent without a list (absent or null), inline or a folder, reads the default documents
// the profile does: G then W, a W or working directory file of the same name in the place of
// the earlier one, and no other file of the working directory. An agent folder's prompt.md leads.
func TestSubagentDefaultPromptDocumentsMatchTheProfiles(t *testing.T) {
	f := newAgentPromptFixture(t, map[string]any{
		"inl": map[string]any{"instructions": "INSTR"},
		"nul": map[string]any{"prompt_documents": nil},
	}, false)
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	writeFileT(t, filepath.Join(f.g, "b.md"), "B")
	writeFileT(t, filepath.Join(f.w, "b.md"), "WB")
	writeFileT(t, filepath.Join(f.w, "c.md"), "C")
	writeFileT(t, filepath.Join(f.cwd, "c.md"), "CC")
	writeFileT(t, filepath.Join(f.cwd, "README.md"), "readme")
	writeFileT(t, filepath.Join(f.agentFolder("fol"), "prompt.md"), "FOLDER PROMPT")
	writeFileT(t, filepath.Join(f.agentFolder("only_json"), "agent.json"), `{"schema_version":1}`)

	config := f.mustLoad(t)
	paths := []string{filepath.Join(f.g, "a.md"), filepath.Join(f.w, "b.md"), filepath.Join(f.cwd, "c.md")}
	wantDocuments(t, config, paths, "A\n\nWB\n\nCC")
	byName := func(name string) NativeSubagentAgent {
		agent, ok := config.NativeSubagent.Agent(name)
		if !ok {
			t.Fatalf("agent %s is missing", name)
		}
		return agent
	}
	wantAgentDocuments(t, byName("inl"), paths, "INSTR\n\nA\n\nWB\n\nCC")
	wantAgentDocuments(t, byName("nul"), paths, "A\n\nWB\n\nCC")
	wantAgentDocuments(t, byName("fol"), append([]string{filepath.Join(f.agentFolder("fol"), "prompt.md")}, paths...), "FOLDER PROMPT\n\nA\n\nWB\n\nCC")
	// A folder with settings and no prompt.md reads the defaults and nothing leads them.
	wantAgentDocuments(t, byName("only_json"), paths, "A\n\nWB\n\nCC")
}

// Where the agents' defaults are found is not the agent's folder: a file of the agent folder
// that is named like a default document does not take its place.
func TestSubagentDefaultsAreFoundFromTheWorkingDirectoryNotTheAgentFolder(t *testing.T) {
	f := newAgentPromptFixture(t, map[string]any{}, true)
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	writeFileT(t, filepath.Join(f.agentFolder("fol"), "a.md"), "FOLDER A")
	writeFileT(t, filepath.Join(f.agentFolder("fol"), "prompt.md"), "P")
	wantAgentDocuments(t, f.agent(t, "fol"), []string{filepath.Join(f.agentFolder("fol"), "prompt.md"), filepath.Join(f.g, "a.md")}, "P\n\nA")
}

// prompt.md leads an agent folder's documents; a default document that is the same file, by a
// link, is not read twice.
func TestSubagentPromptMdIsNotReadAgainAsADefaultDocument(t *testing.T) {
	f := newAgentPromptFixture(t, map[string]any{}, true)
	promptFile := filepath.Join(f.agentFolder("fol"), "prompt.md")
	writeFileT(t, promptFile, "FOLDER PROMPT")
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	if err := os.Symlink(promptFile, filepath.Join(f.g, "p.md")); err != nil {
		t.Fatal(err)
	}
	wantAgentDocuments(t, f.agent(t, "fol"), []string{promptFile, filepath.Join(f.g, "a.md")}, "FOLDER PROMPT\n\nA")
}

// Two default documents that are one file after links are read once, in the first one's place.
func TestSubagentDefaultDocumentsReachingOneFileAreReadOnce(t *testing.T) {
	f := newAgentPromptFixture(t, map[string]any{"inl": map[string]any{}}, true)
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	if err := os.MkdirAll(f.w, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.g, "a.md"), filepath.Join(f.w, "alias.md")); err != nil {
		t.Fatal(err)
	}
	// alias.md is a new name, so it is listed after a.md and replaces it in its place.
	wantAgentDocuments(t, f.agent(t, "inl"), []string{filepath.Join(f.w, "alias.md")}, "A")
}

// A list, even an empty one, replaces the defaults; the agent folder keeps its prompt.md and
// the inline agent its instructions.
func TestSubagentExplicitEmptyListOptsOutOfTheDefaults(t *testing.T) {
	f := newAgentPromptFixture(t, map[string]any{"inl": map[string]any{"instructions": "INSTR", "prompt_documents": []string{}}}, false)
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	writeFileT(t, filepath.Join(f.agentFolder("fol"), "agent.json"), `{"schema_version":1,"prompt_documents":[]}`)
	writeFileT(t, filepath.Join(f.agentFolder("fol"), "prompt.md"), "FOLDER PROMPT")
	config := f.mustLoad(t)
	wantDocuments(t, config, []string{filepath.Join(f.g, "a.md")}, "A")
	inline, _ := config.NativeSubagent.Agent("inl")
	wantAgentDocuments(t, inline, []string{}, "INSTR")
	folder, _ := config.NativeSubagent.Agent("fol")
	wantAgentDocuments(t, folder, []string{filepath.Join(f.agentFolder("fol"), "prompt.md")}, "FOLDER PROMPT")
}

// An absolute entry is the file as it is, and the defaults are not added to a list.
func TestSubagentAbsolutePromptDocumentsAreReadAsTheyAre(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.md")
	writeFileT(t, outside, "OUTSIDE")
	f := newAgentPromptFixture(t, map[string]any{"inl": map[string]any{"prompt_documents": []string{outside}}}, true)
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	writeFileT(t, filepath.Join(f.agentFolder("fol"), "agent.json"), `{"schema_version":1,"prompt_documents":["`+outside+`"]}`)
	wantAgentDocuments(t, f.agent(t, "inl"), []string{outside}, "OUTSIDE")
	wantAgentDocuments(t, f.agent(t, "fol"), []string{outside}, "OUTSIDE")
}

// A listed relative entry is searched in the agent's own folder (a folder agent), the working
// directory, then W's and G's default folders; the first that has it is the file.
func TestSubagentRelativePromptDocumentsAreSearchedInOrder(t *testing.T) {
	f := newAgentPromptFixture(t, map[string]any{"inl": map[string]any{"prompt_documents": []string{"x.md"}}}, true)
	folder := f.agentFolder("fol")
	writeFileT(t, filepath.Join(folder, "agent.json"), `{"schema_version":1,"prompt_documents":["x.md"]}`)
	steps := []struct {
		name, put      string
		inline, folder string
	}{
		{"global only", filepath.Join(f.g, "x.md"), filepath.Join(f.g, "x.md"), filepath.Join(f.g, "x.md")},
		{"workspace before global", filepath.Join(f.w, "x.md"), filepath.Join(f.w, "x.md"), filepath.Join(f.w, "x.md")},
		{"working directory before the folders", filepath.Join(f.cwd, "x.md"), filepath.Join(f.cwd, "x.md"), filepath.Join(f.cwd, "x.md")},
		{"the agent folder first for a folder agent", filepath.Join(folder, "x.md"), filepath.Join(f.cwd, "x.md"), filepath.Join(folder, "x.md")},
	}
	written := map[string]string{}
	for _, step := range steps {
		writeFileT(t, step.put, step.name)
		written[step.put] = step.name
		// A file is read as the text its writer gave it: the step that wrote it.
		wantAgentDocuments(t, f.agent(t, "inl"), []string{step.inline}, written[step.inline])
		wantAgentDocuments(t, f.agent(t, "fol"), []string{step.folder}, written[step.folder])
	}
}

// ../ leaves the agent's folder or the working directory, but not a default folder; a path that
// leaves one is not searched there.
func TestSubagentDotDotLeavesTheBaseButNotTheDefaultFolders(t *testing.T) {
	f := newAgentPromptFixture(t, map[string]any{"up": map[string]any{"prompt_documents": []string{"../shared.md"}}}, true)
	shared := filepath.Join(filepath.Dir(f.cwd), "shared.md")
	writeFileT(t, shared, "SHARED")
	sibling := filepath.Join(f.Root, "subagents", "sibling.md")
	writeFileT(t, sibling, "SIBLING")
	writeFileT(t, filepath.Join(f.agentFolder("fol"), "agent.json"), `{"schema_version":1,"prompt_documents":["../sibling.md"]}`)
	wantAgentDocuments(t, f.agent(t, "up"), []string{shared}, "SHARED")
	wantAgentDocuments(t, f.agent(t, "fol"), []string{sibling}, "SIBLING")

	for name, folder := range map[string]string{"inline": "", "folder": "fol"} {
		t.Run(name, func(t *testing.T) {
			inline := map[string]any{}
			if folder == "" {
				inline["gone"] = map[string]any{"prompt_documents": []string{"../escape.md"}}
			}
			f := newAgentPromptFixture(t, inline, true)
			if folder != "" {
				writeFileT(t, filepath.Join(f.agentFolder("gone"), "agent.json"), `{"schema_version":1,"prompt_documents":["../escape.md"]}`)
			}
			// W/.jad/escape.md and G/escape.md are what ../escape.md would be from a default folder.
			writeFileT(t, filepath.Join(f.w, "..", "escape.md"), "ESCAPED")
			writeFileT(t, filepath.Join(f.g, "..", "escape.md"), "ESCAPED")
			if _, err := f.load(t); err == nil || !strings.Contains(err.Error(), "prompt_documents[0] could not be read") {
				t.Fatalf("load = %v, want the document not found", err)
			}
		})
	}
}

// A document listed twice, or by two paths to one file, is refused for an agent, as it always was.
func TestSubagentListingADocumentTwiceIsRefused(t *testing.T) {
	for name, list := range map[string][]string{
		"the same entry":        {"a.md", "a.md"},
		"a link to it":          {"a.md", "link.md"},
		"relative and absolute": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newAgentPromptFixture(t, map[string]any{}, true)
			writeFileT(t, filepath.Join(f.cwd, "a.md"), "A")
			if err := os.Symlink(filepath.Join(f.cwd, "a.md"), filepath.Join(f.cwd, "link.md")); err != nil {
				t.Fatal(err)
			}
			if list == nil {
				list = []string{"a.md", filepath.Join(f.cwd, "a.md")}
			}
			encoded := `["` + strings.Join(list, `","`) + `"]`
			writeFileT(t, filepath.Join(f.agentFolder("fol"), "agent.json"), `{"schema_version":1,"prompt_documents":`+encoded+`}`)
			if _, err := f.load(t); err == nil || !strings.Contains(err.Error(), "prompt_documents lists") || !strings.Contains(err.Error(), "twice") {
				t.Fatalf("load = %v, want the document listed twice", err)
			}
		})
	}
}

// The stamp sees what would change an agent's documents: a default document added, removed or
// edited, and a file that would take the place of a listed relative document, in the agent's
// folder or the working directory, even in a folder the stamp does not list otherwise.
func TestSettingsStampSeesWhatChangesAnAgentsPromptDocuments(t *testing.T) {
	t.Run("a default document added or edited", func(t *testing.T) {
		for name, change := range map[string]func(promptDocFixture){
			"added":  func(f promptDocFixture) { writeFileT(t, filepath.Join(f.g, "b.md"), "B") },
			"edited": func(f promptDocFixture) { writeFileT(t, filepath.Join(f.g, "a.md"), "A, longer") },
		} {
			f := newAgentPromptFixture(t, map[string]any{"inl": map[string]any{}}, true)
			writeFileT(t, filepath.Join(f.g, "a.md"), "A")
			backdateTree(t, f.Root, f.GlobalDir, f.cwd)
			_, stamp := stampedLoad(t, f.Fixture)
			change(f)
			if stamp.Current() {
				t.Errorf("%s: the stamp is current after a default document changed", name)
			}
		}
	})
	t.Run("a file that takes the place of a listed document", func(t *testing.T) {
		// sub/x.md is found in G; sub/ exists in the working directory and in the agent folder, so
		// creating sub/x.md there changes no folder the stamp lists.
		for name, shadow := range map[string]func(promptDocFixture) string{
			"working directory": func(f promptDocFixture) string { return filepath.Join(f.cwd, "sub", "x.md") },
			"agent folder":      func(f promptDocFixture) string { return filepath.Join(f.agentFolder("fol"), "sub", "x.md") },
		} {
			t.Run(name, func(t *testing.T) {
				f := newAgentPromptFixture(t, map[string]any{}, true)
				writeFileT(t, filepath.Join(f.agentFolder("fol"), "agent.json"), `{"schema_version":1,"prompt_documents":["sub/x.md"]}`)
				writeFileT(t, filepath.Join(f.g, "sub", "x.md"), "G")
				writeFileT(t, filepath.Join(f.cwd, "sub", "other.md"), "other")
				writeFileT(t, filepath.Join(f.agentFolder("fol"), "sub", "other.md"), "other")
				backdateTree(t, f.Root, f.GlobalDir, f.cwd)
				config, stamp := stampedLoad(t, f.Fixture)
				agent, _ := config.NativeSubagent.Agent("fol")
				wantAgentDocuments(t, agent, []string{filepath.Join(f.g, "sub", "x.md")}, "G")
				writeFileT(t, filepath.Join(f.cwd, "sub", "unrelated.md"), "unrelated")
				if name == "agent folder" {
					writeFileT(t, filepath.Join(f.agentFolder("fol"), "sub", "unrelated.md"), "unrelated")
				}
				if !stamp.Current() {
					t.Fatal("the stamp is stale after a file no document names was created")
				}
				writeFileT(t, shadow(f), "shadow")
				if stamp.Current() {
					t.Error("the stamp is current after a file took the place of the document")
				}
			})
		}
	})
}

// The private-document guard covers an agent's default and searched documents: a link in a default
// folder to another profile's private document is refused for the profile whose agent reads it,
// and an agent that lists no document is not affected.
func TestSubagentPromptDocumentsAreCheckedAgainstOtherProfilesPrivateFolders(t *testing.T) {
	setup := func(t *testing.T, agent map[string]any) promptDocFixture {
		f := newAgentPromptFixture(t, map[string]any{"reader": agent}, true)
		secret := filepath.Join(f.Fixture.Workspace, ".jad", "profile-own", "dev", "other", "documents", "secret.md")
		writeFileT(t, secret, "secret")
		if err := os.MkdirAll(f.g, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, filepath.Join(f.g, "linked.md")); err != nil {
			t.Fatal(err)
		}
		return f
	}
	for name, agent := range map[string]map[string]any{
		"the default documents": {},
		"a searched entry":      {"prompt_documents": []string{"linked.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := setup(t, agent).load(t); err == nil || !strings.Contains(err.Error(), "another profile's private folder") {
				t.Fatalf("load = %v, want the private folder refused", err)
			}
		})
	}
	t.Run("an agent that lists nothing", func(t *testing.T) {
		f := setup(t, map[string]any{"prompt_documents": []string{}})
		if config := f.mustLoad(t); config.NativeSubagent == nil {
			t.Fatal("no subagent settings")
		}
	})
}
