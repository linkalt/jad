package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// skillFixture lays out a global root with two skill directories, like the
// TypeScript skill-tool tests: the earlier directory wins a name clash.
type skillFixture struct {
	root, first, second string
	tool                tools.Tool
}

func newSkillFixture(t *testing.T, settings sessionfs.NativeSkillSettings) skillFixture {
	t.Helper()
	root := t.TempDir()
	fixture := skillFixture{root: root, first: filepath.Join(root, "skills-a"), second: filepath.Join(root, "skills-b")}
	for _, directory := range []string{fixture.first, fixture.second} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	libraries := &sessionfs.Libraries{GlobalDir: root, Global: sessionfs.LibraryFolders{Skills: []string{fixture.first, fixture.second}}}
	tool, err := NewSkillTool(settings, libraries)
	if err != nil {
		t.Fatal(err)
	}
	fixture.tool = tool
	return fixture
}

func addSkill(t *testing.T, directory, name, description, body string, folder ...string) {
	t.Helper()
	folderName := name
	if len(folder) > 0 {
		folderName = folder[0]
	}
	if err := os.MkdirAll(filepath.Join(directory, folderName), 0o755); err != nil {
		t.Fatal(err)
	}
	contents := "---\nname: " + name + "\ndescription: " + description + "\n---\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(directory, folderName, "SKILL.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

// run calls the tool the way the catalog does: normalize, validate, execute.
func (f skillFixture) run(t *testing.T, arguments string) string {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		t.Fatal(err)
	}
	decoded = f.tool.NormalizeArguments(decoded)
	res, err := f.tool.ExecuteResult(context.Background(), decoded, tools.ExecutionContext{CallID: "call_1"})
	if err != nil {
		t.Fatal(err)
	}
	output, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	return output
}

func skillHead(t *testing.T, output string) map[string]any {
	t.Helper()
	return v2HeadOf(t, output)
}

func skillBody(output string) string {
	_, body, _ := strings.Cut(output, "\n")
	return body
}

func TestSkillToolListsSkillsWithDescriptions(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "summarize", "Summarize a document.", "Body one.")
	addSkill(t, f.first, "agent-tool-design", "Design tools for agents.", "Body two.")
	output := f.run(t, `{}`)
	if len(skillHead(t, output)) != 0 {
		t.Fatalf("list output = %s", output)
	}
	if skillBody(output) != "agent-tool-design: Design tools for agents.\nsummarize: Summarize a document." {
		t.Fatalf("skills are not listed by name with their descriptions:\n%s", output)
	}
}

func TestSkillToolEmptyListIsNotAnError(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	output := f.run(t, `{}`)
	if output != "{}\n" {
		t.Fatalf("empty list output = %s", output)
	}
}

func TestSkillToolReturnsInstructionsWithoutFrontmatter(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "summarize", "Summarize a document.", "# Summarize\n\nKeep it short.")
	output := f.run(t, `{"name":"summarize"}`)
	if len(skillHead(t, output)) != 0 {
		t.Fatalf("load output = %s", output)
	}
	if !strings.Contains(output, "# Summarize\n\nKeep it short.") || strings.Contains(output, "description: Summarize a document.") {
		t.Fatalf("instructions were not returned without frontmatter:\n%s", output)
	}
}

func TestSkillToolAcceptsHarmlessNameVariants(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "agent-tool-design", "Design tools.", "Body.")
	for _, variant := range []string{"Agent_Tool_Design", "  agent tool design  ", "AGENT-TOOL-DESIGN"} {
		encoded, _ := json.Marshal(map[string]string{"name": variant})
		output := f.run(t, string(encoded))
		if len(skillHead(t, output)) != 0 || skillBody(output) != "Body." {
			t.Fatalf("variant %q did not load the skill:\n%s", variant, output)
		}
	}
	for _, arguments := range []map[string]any{{"name": "   "}, {}} {
		if got := normalizeSkillArguments(arguments); len(got) != 0 {
			t.Fatalf("normalizeSkillArguments(%v) = %v, want no name", arguments, got)
		}
	}
	// JavaScript's \s includes U+FEFF and excludes U+0085; so does the port.
	if got := normalizeSkillArguments(map[string]any{"name": "\ufeffa\u00a0\u2003b__c\u0085"})["name"]; got != "a-b-c\u0085" {
		t.Fatalf("whitespace handling differs from JavaScript: %q", got)
	}
}

func TestSkillToolUnknownNameListsValidNames(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "summarize", "Summarize.", "Body.")
	addSkill(t, f.first, "review", "Review.", "Body.")
	output := f.run(t, `{"name":"summarise"}`)
	head := skillHead(t, output)
	if head["error"] != "skill_not_found" {
		t.Fatalf("not-found output = %s", output)
	}
	fix, _ := head["fix"].(map[string]any)
	oneOf, _ := fix["one_of"].([]any)
	if len(oneOf) != 2 || oneOf[0] != "review" || oneOf[1] != "summarize" {
		t.Fatalf("fix = %v", head["fix"])
	}
	empty := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	if head := skillHead(t, empty.run(t, `{"name":"x"}`)); head["error"] != "skill_not_found" || head["fix"] != nil {
		t.Fatalf("empty not-found head = %v", head)
	}
}

func TestSkillToolEarlierDirectoryWins(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "summarize", "From project.", "Project body.")
	addSkill(t, f.second, "summarize", "From shared.", "Shared body.")
	addSkill(t, f.second, "only-shared", "Only shared.", "Other body.")
	loaded := f.run(t, `{"name":"summarize"}`)
	if !strings.Contains(loaded, "Project body.") || strings.Contains(loaded, "Shared body.") {
		t.Fatalf("the later directory won:\n%s", loaded)
	}
	listed := f.run(t, `{}`)
	if !strings.Contains(listed, "only-shared: Only shared.") || !strings.Contains(listed, "summarize: From project.") || strings.Contains(listed, "From shared.") {
		t.Fatalf("list output = %s", listed)
	}
}

func TestSkillToolHidesSkillWhoseFolderDoesNotMatchItsName(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "real-name", "Mismatched.", "Hidden body.", "other-folder")
	if got := f.run(t, `{}`); got != "{}\n" {
		t.Fatalf("mismatched skill was listed: %s", got)
	}
	for _, name := range []string{"real-name", "other-folder"} {
		if head := skillHead(t, f.run(t, `{"name":"`+name+`"}`)); head["error"] != "skill_not_found" {
			t.Fatalf("name %q head = %v, want skill_not_found", name, head)
		}
	}
}

func TestSkillToolNameCannotLeaveTheSkillDirectories(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.root, "outside", "Not in a skill directory.", "Secret body.")
	addSkill(t, f.first, "inside", "Inside.", "Body.")
	for _, name := range []string{"../outside", "..", "inside/../../outside", "/etc/passwd"} {
		encoded, _ := json.Marshal(map[string]string{"name": name})
		output := f.run(t, string(encoded))
		if head := skillHead(t, output); head["error"] != "skill_not_found" || strings.Contains(output, "Secret body.") {
			t.Fatalf("name %q reached outside the skill directories:\n%s", name, output)
		}
	}
	// A name over the 64-unit limit is refused without touching the disk.
	long := strings.Repeat("a", 65)
	addSkill(t, f.first, long, "Too long.", "Body.")
	if head := skillHead(t, f.run(t, `{"name":"`+long+`"}`)); head["error"] != "skill_not_found" {
		t.Fatalf("a 65-character name head = %v, want skill_not_found", head)
	}
}

func TestSkillToolCutsAtMaxBytesOnACharacterBoundary(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 11})
	// Each "é" is two bytes, so a cut at 11 bytes would land inside a character.
	addSkill(t, f.first, "long", "Long.", strings.Repeat("é", 13))
	output := f.run(t, `{"name":"long"}`)
	if head := skillHead(t, output); head["cut"] != true {
		t.Fatalf("cut output = %s", output)
	}
	if skillBody(output) != strings.Repeat("é", 5) || strings.Contains(output, "\ufffd") {
		t.Fatalf("the cut did not land on a character boundary:\n%s", output)
	}
}

func TestSkillToolWholeSkillWithinMaxBytesHasNoTruncationMarker(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 1000})
	addSkill(t, f.first, "short", "Short.", "Short body.")
	if _, exists := skillHead(t, f.run(t, `{"name":"short"}`))["cut"]; exists {
		t.Fatal("a skill within max_bytes was marked cut")
	}
}

func TestSkillToolCutsTheListToo(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 20})
	addSkill(t, f.first, "alpha", "A long enough description.", "Body.")
	addSkill(t, f.first, "beta", "Another description.", "Body.")
	output := f.run(t, `{}`)
	if head := skillHead(t, output); head["cut"] != true {
		t.Fatalf("list cut output = %s", output)
	}
}

func TestSkillToolListCollapsesDescriptionWhitespace(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	if err := os.MkdirAll(filepath.Join(f.first, "folded"), 0o755); err != nil {
		t.Fatal(err)
	}
	contents := "---\nname: folded\ndescription: |\n  line one\n  line two\n---\nBody.\n"
	if err := os.WriteFile(filepath.Join(f.first, "folded", "SKILL.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if output := f.run(t, `{}`); skillBody(output) != "folded: line one line two" {
		t.Fatalf("description whitespace was not collapsed:\n%s", output)
	}
}

func TestSkillToolRereadsDirectoriesOnEveryCall(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "one", "First.", "Body.")
	addSkill(t, f.second, "two", "Second.", "Body.")
	if got := f.run(t, `{}`); !strings.Contains(got, "one: First.") || !strings.Contains(got, "two: Second.") {
		t.Fatalf("skills before the edit = %s", got)
	}
	if err := os.RemoveAll(filepath.Join(f.first, "one")); err != nil {
		t.Fatal(err)
	}
	addSkill(t, f.second, "three", "Third.", "Body.")
	if got := f.run(t, `{}`); strings.Contains(got, "one:") || !strings.Contains(got, "two: Second.") || !strings.Contains(got, "three: Third.") {
		t.Fatalf("skills after the edit = %s", got)
	}
	if head := skillHead(t, f.run(t, `{"name":"one"}`)); head["error"] != "skill_not_found" {
		t.Fatalf("a removed skill is still served: %v", head)
	}
}

func TestSkillToolDefaultsToTheEmbeddedDirectoryOfTheGlobalFolder(t *testing.T) {
	root := t.TempDir()
	tool, err := NewSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 131072}, &sessionfs.Libraries{GlobalDir: root})
	if err != nil {
		t.Fatal(err)
	}
	addSkill(t, filepath.Join(root, ".agent", "skills"), "default-dir", "In the default directory.", "Body.")
	res, err := tool.ExecuteResult(context.Background(), map[string]any{}, tools.ExecutionContext{CallID: "call_1"})
	if err != nil {
		t.Fatal(err)
	}
	output, err := tools.Render(res)
	if err != nil || !strings.Contains(output, "default-dir: In the default directory.") {
		t.Fatalf("output = %s (err %v)", output, err)
	}
}

func TestSkillToolSkipsSkillsOverTheAssetSizeLimit(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "small", "Fits.", "Body.")
	addSkill(t, f.first, "big", "Too large.", strings.Repeat("x", 1<<20))
	output := f.run(t, `{}`)
	if !strings.Contains(output, "small: Fits.") || strings.Contains(output, "big") {
		t.Fatalf("list does not hide the oversized skill: %s", output)
	}
	output = f.run(t, `{"name":"big"}`)
	if head := skillHead(t, output); head["error"] != "skill_not_found" {
		t.Fatalf("Read of the oversized skill = %s, want skill_not_found", output)
	}
}

func TestSkillToolSchemaTakesOptionalNameAndFilterOnly(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(f.tool.Definition.InputSchema, &schema); err != nil || schema.Required != nil {
		t.Fatalf("the schema requires %v (err %v)", schema.Required, err)
	}
	var properties struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(f.tool.Definition.InputSchema, &properties); err != nil || len(properties.Properties) != 2 {
		t.Fatalf("the schema properties = %v (err %v), want name and filter", properties.Properties, err)
	}
	var filter struct {
		Type  string `json:"type"`
		Items struct {
			Type string `json:"type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(properties.Properties["filter"], &filter); err != nil || filter.Type != "array" || filter.Items.Type != "string" {
		t.Fatalf("filter schema = %s (err %v), want an array of strings", properties.Properties["filter"], err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{f.tool})
	if err != nil {
		t.Fatal(err)
	}
	// An extra key is ignored: the call goes on to look the skill up.
	if output := executeCatalogCall(t, catalog, "skill", `{"name":"x","extra":true}`); strings.Contains(output, "validation_failed") || !strings.Contains(output, "skill_not_found") {
		t.Fatalf("an extra key was not ignored:\n%s", output)
	}
	output := executeCatalogCall(t, catalog, "skill", `{"name":7}`)
	if !strings.Contains(output, `"error":"validation_failed"`) || !strings.Contains(output, `name: got 7; want string`) {
		t.Fatalf("a number name was accepted:\n%s", output)
	}
}

func executeCatalogCall(t *testing.T, catalog *tools.Catalog, name, arguments string) string {
	t.Helper()
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_1", "name": name, "arguments": arguments})
	raw, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output
}

func TestSkillToolDefinitionMatchesShippedManifest(t *testing.T) {
	data, err := os.ReadFile(sampleManifestPath("extension", "skill"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Tools []tools.Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Tools) != 1 {
		t.Fatalf("shipped skill manifest defines %d tools, want 1", len(manifest.Tools))
	}
	expected := manifest.Tools[0]
	tool, err := NewSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 131072}, &sessionfs.Libraries{GlobalDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if tool.Definition.ID != expected.ID || tool.Definition.Name != expected.Name || tool.Definition.Source != expected.Source || tool.Definition.Description != expected.Description {
		t.Fatalf("definition = %+v, want %+v", tool.Definition, expected)
	}
	var got, want any
	if err := json.Unmarshal(tool.Definition.InputSchema, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(expected.InputSchema, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inputSchema = %s, want %s", tool.Definition.InputSchema, expected.InputSchema)
	}
}

// In the workspace layout the skill tool reads the session's libraries: a skill in both the
// global and the workspace library is a skill_ambiguous error naming both folders, and is not
// listed; a skill in one scope loads (Q3, decider fix B).
func TestWorkspaceSkillToolRefusesANameInBothLibraries(t *testing.T) {
	root := t.TempDir()
	global, own := filepath.Join(root, "g", "skills"), filepath.Join(root, "w", ".jad", "skills")
	addSkill(t, global, "both", "Global copy.", "G.")
	addSkill(t, own, "both", "Workspace copy.", "W.")
	addSkill(t, own, "mine", "Mine.", "Only here.")
	libraries := &sessionfs.Libraries{GlobalDir: filepath.Join(root, "g"), Global: sessionfs.LibraryFolders{Skills: []string{global}}, Workspace: sessionfs.LibraryFolders{Skills: []string{own}}}
	tool, err := NewSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 131072}, libraries)
	if err != nil {
		t.Fatal(err)
	}
	fixture := skillFixture{root: root, tool: tool}
	if output := fixture.run(t, `{"name":"both"}`); !strings.Contains(output, "skill_ambiguous") || !strings.Contains(output, global) || !strings.Contains(output, own) {
		t.Fatalf("both:\n%s", output)
	}
	if output := fixture.run(t, `{"name":"mine"}`); !strings.Contains(output, "Only here.") {
		t.Fatalf("mine:\n%s", output)
	}
	if output := fixture.run(t, `{}`); !strings.Contains(output, "mine") || strings.Contains(output, "both") {
		t.Fatalf("list:\n%s", output)
	}
}

func TestSkillToolListFilter(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "alpha-search", "Search the   Web.", "Body mentions zebra.")
	addSkill(t, f.first, "alpha-write", "Write things.", "Body.")
	addSkill(t, f.first, "beta", "Search notes.", "Body.")
	all := f.run(t, `{}`)
	cases := []struct {
		name, args, want string
	}{
		{"empty equals omitted", `{"filter":[]}`, skillBody(all)},
		{"plain case-insensitive", `{"filter":["ALPHA"]}`, "alpha-search: Search the Web.\nalpha-write: Write things."},
		{"description match", `{"filter":["notes"]}`, "beta: Search notes."},
		{"trimmed", `{"filter":["  notes\t"]}`, "beta: Search notes."},
		{"anchored star", `{"filter":["alpha*"]}`, "alpha-search: Search the Web.\nalpha-write: Write things."},
		{"star unanchored fails", `{"filter":["lpha*"]}`, ""},
		{"question one rune", `{"filter":["bet?"]}`, "beta: Search notes."},
		{"question too short", `{"filter":["bet??"]}`, ""},
		{"AND on same skill", `{"filter":["alpha&web"]}`, "alpha-search: Search the Web."},
		{"AND not across skills", `{"filter":["write&notes"]}`, ""},
		{"OR across elements", `{"filter":["write","notes"]}`, "alpha-write: Write things.\nbeta: Search notes."},
		{"NOT term", `{"filter":["alpha*&!*web*"]}`, "alpha-write: Write things."},
		{"NOT only element", `{"filter":["!alpha*"]}`, "beta: Search notes."},
		{"spaces around operators", `{"filter":[" alpha* & ! *web* "]}`, "alpha-write: Write things."},
		{"escaped star is literal", `{"filter":["\\*beta"]}`, ""},
		{"one-line description", `{"filter":["the web"]}`, "alpha-search: Search the Web."},
		{"body only is no match", `{"filter":["zebra"]}`, ""},
		{"blank name lists", `{"name":"  ","filter":["beta"]}`, "beta: Search notes."},
	}
	for _, tc := range cases {
		output := f.run(t, tc.args)
		if tc.want == "" {
			if output != "{}\n" {
				t.Errorf("%s: output = %q", tc.name, output)
			}
			continue
		}
		if skillBody(output) != tc.want || len(skillHead(t, output)) != 0 {
			t.Errorf("%s: output = %q, want body %q", tc.name, output, tc.want)
		}
	}
}

func TestSkillToolFilterRefusals(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "alpha", "Alpha.", "Body.")
	for _, args := range []string{`{"name":"alpha","filter":["a"]}`, `{"name":"alpha","filter":[]}`} {
		output := f.run(t, args)
		if !strings.Contains(output, "invalid_input") || !strings.Contains(output, "omit name to list") || !strings.Contains(output, "omit filter to load") || strings.Contains(output, "Body.") {
			t.Errorf("%s: %s", args, output)
		}
	}
	for _, args := range []string{`{"filter":["alpha&"]}`, `{"filter":["!"]}`, `{"filter":["a&&b"]}`} {
		output := f.run(t, args)
		if !strings.Contains(output, "invalid_input") || !strings.Contains(output, "filter is invalid") || strings.Contains(output, "alpha:") {
			t.Errorf("%s: %s", args, output)
		}
	}
	for _, args := range []string{`{"filter":[""]}`, `{"filter":["a"," \t"]}`} {
		output := f.run(t, args)
		if !strings.Contains(output, "invalid_input") || !strings.Contains(output, "must not be blank") || strings.Contains(output, "alpha:") {
			t.Errorf("%s: %s", args, output)
		}
	}
}

func TestSkillToolFilterRunsBeforeTheByteCut(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 60})
	for _, name := range []string{"aa", "bb", "cc", "dd"} {
		addSkill(t, f.first, name, "Padding padding padding.", "Body.")
	}
	addSkill(t, f.first, "zz-target", "Late.", "Body.")
	if output := f.run(t, `{}`); strings.Contains(output, "zz-target") {
		t.Fatalf("setup: unfiltered list should hide the late skill: %s", output)
	}
	output := f.run(t, `{"filter":["target"]}`)
	if skillBody(output) != "zz-target: Late." || len(skillHead(t, output)) != 0 {
		t.Fatalf("filtered output = %q", output)
	}
}

func TestSkillToolFilterThroughTheCatalogValidator(t *testing.T) {
	f := newSkillFixture(t, sessionfs.NativeSkillSettings{MaxBytes: 131072})
	addSkill(t, f.first, "alpha-search", "Search the web.", "Body one.")
	addSkill(t, f.first, "beta", "Notes.", "Body two.")
	catalog, err := tools.NewCatalog([]tools.Tool{f.tool})
	if err != nil {
		t.Fatal(err)
	}
	const (
		both      = "alpha-search: Search the web.\nbeta: Notes."
		alphaOnly = "alpha-search: Search the web."
	)
	listed := []struct{ name, args, want string }{
		{"no arguments", `{}`, both},
		{"empty filter", `{"filter":[]}`, both},
		{"glob filter", `{"filter":["ALPHA*","web"]}`, alphaOnly},
		{"no match", `{"filter":["nothing"]}`, "{}\n"},
		{"blank name lists", `{"name":" \t","filter":["beta"]}`, "beta: Notes."},
		{"unknown key stays ignored", `{"filter":["beta"],"extra":true}`, "beta: Notes."},
	}
	for _, tc := range listed {
		output := executeCatalogCall(t, catalog, "skill", tc.args)
		got := skillBody(output)
		if tc.want == "{}\n" {
			got = output
		}
		if got != tc.want || strings.Contains(output, "validation_failed") {
			t.Errorf("%s: output = %q, want %q", tc.name, output, tc.want)
		}
	}
	// Legacy shapes behave as before: an exact load, normalized.
	if output := executeCatalogCall(t, catalog, "skill", `{"name":" Alpha_Search "}`); skillBody(output) != "Body one." {
		t.Errorf("normalized load = %q", output)
	}
	for _, tc := range []struct{ name, args, want string }{
		{"null filter", `{"filter":null}`, "validation_failed"},
		{"string filter", `{"filter":"alpha"}`, "validation_failed"},
		{"non-string item", `{"filter":["alpha",7]}`, "validation_failed"},
		{"name with filter", `{"name":"alpha-search","filter":["a"]}`, "omit filter to load"},
		{"normalized name with empty filter", `{"name":" Alpha_Search ","filter":[]}`, "omit filter to load"},
		{"blank pattern", `{"filter":["alpha"," "]}`, "must not be blank"},
	} {
		output := executeCatalogCall(t, catalog, "skill", tc.args)
		if !strings.Contains(output, tc.want) || strings.Contains(output, "Body one.") || strings.Contains(output, "alpha-search: ") {
			t.Errorf("%s: output = %s, want it to contain %q", tc.name, output, tc.want)
		}
		if tc.want == "validation_failed" != strings.Contains(output, `"error":"validation_failed"`) {
			t.Errorf("%s: wrong refusal path: %s", tc.name, output)
		}
	}
}
