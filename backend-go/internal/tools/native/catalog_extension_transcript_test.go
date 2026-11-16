package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var (
	sampleExtensionTranscriptManifest  = filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "transcript.json")
	sampleExtensionTranscriptsManifest = filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "transcripts.json")
	sampleNativeTranscriptManifest     = filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "transcript.json")
	sampleNativeTranscriptsManifest    = filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "transcripts.json")
)

// extensionTranscriptFixture is a session whose own transcript holds two turns, and the config that
// enables the extension forms of transcript and transcripts with load_tool and the given lazy entries.
func extensionTranscriptFixture(t *testing.T, lazy []string) sessionfs.SessionConfig {
	t.Helper()
	messages := filepath.Join(t.TempDir(), "messages.jsonl")
	writeTestTranscript(t, messages,
		userLine("first question"), answerLine(1, 1, textItem("first answer")),
		userLine("second question"), answerLine(2, 1, callItem("k1", "read", `{"path":"a.go"}`)), resultLine("k1", "package a"), answerLine(2, 2, textItem("second answer")))
	transcript, transcripts := transcriptTestSettings(), transcriptsTestSettings()
	return sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		Profile:              "main",
		Profiles:             []string{"main"},
		StoragePaths:         sessionfs.SessionStoragePaths{Messages: messages},
		ToolDefinitionPaths:  []string{sampleExtensionTranscriptManifest, sampleExtensionTranscriptsManifest, sampleLoadToolManifest},
		ExtensionTranscript:  &transcript,
		ExtensionTranscripts: &transcripts,
		NativeLoadTool:       &sessionfs.NativeLoadToolSettings{Lazy: lazy, SummaryBytes: 256, LoadMax: 16},
	}
}

// nativeTwin is the same session with the native forms in place of the extension forms and no lazy entry.
func nativeTwin(config sessionfs.SessionConfig) sessionfs.SessionConfig {
	config.NativeTranscript, config.NativeTranscripts = config.ExtensionTranscript, config.ExtensionTranscripts
	config.ExtensionTranscript, config.ExtensionTranscripts = nil, nil
	config.ToolDefinitionPaths = []string{sampleNativeTranscriptManifest, sampleNativeTranscriptsManifest, sampleLoadToolManifest}
	config.NativeLoadTool = &sessionfs.NativeLoadToolSettings{SummaryBytes: 256, LoadMax: 16}
	return config
}

func buildExtensionTranscriptCatalog(t *testing.T, config sessionfs.SessionConfig, set *tools.LazySet) *tools.Catalog {
	t.Helper()
	catalog, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}, Messenger: &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}, Lazy: set})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	return catalog
}

func responseToolNames(t *testing.T, catalog *tools.Catalog) []string {
	t.Helper()
	raw, err := catalog.ResponseTools()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range raw {
		var tool struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &tool); err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	return names
}

func routeRow(catalog *tools.Catalog, name string) (tools.RouteDefinition, bool) {
	for _, row := range catalog.RouteDefinitions() {
		if row.Name == name {
			return row, true
		}
	}
	return tools.RouteDefinition{}, false
}

// schemaLazySummaryBytes reads the default of tools.native.load_tool.lazy_summary_bytes from the
// setting schema, which the sessionfs schema tests hold to the loader's default.
func schemaLazySummaryBytes(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "schemes", "setting.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(data), `"lazy_summary_bytes": {`)
	if !found {
		t.Fatal("setting.schema.json has no lazy_summary_bytes property")
	}
	body, _, _ := strings.Cut(after, "}")
	var property struct {
		Default int `json:"default"`
	}
	if err := json.Unmarshal([]byte("{"+body+"}"), &property); err != nil || property.Default <= 0 {
		t.Fatalf("lazy_summary_bytes default: %v (%d)", err, property.Default)
	}
	return property.Default
}

// Test 1: the sample extension definitions are the native ones with one pointer line in front: the
// inputSchema is the compiled native schema, the description after the first line is the native
// description verbatim, and the pointer line is the lazy summary uncut at the default budget.
func TestExtensionTranscriptDefinitionsMirrorTheNativeOnes(t *testing.T) {
	definitions, err := loadDefinitions([]string{sampleExtensionTranscriptManifest, sampleExtensionTranscriptsManifest, sampleNativeTranscriptManifest, sampleNativeTranscriptsManifest})
	if err != nil {
		t.Fatal(err)
	}
	budget := schemaLazySummaryBytes(t)
	for _, form := range []struct {
		name, id, nativeID string
		schema             json.RawMessage
	}{
		{"transcript", extensionTranscriptToolID, transcriptToolID, transcriptInputSchema},
		{"transcripts", extensionTranscriptsToolID, transcriptsToolID, transcriptsInputSchema},
	} {
		extension, native := definitions[form.id], definitions[form.nativeID]
		if extension.Name != form.name || extension.Source != "extension" {
			t.Fatalf("%s: name %q source %q", form.id, extension.Name, extension.Source)
		}
		for _, schema := range []json.RawMessage{form.schema, native.InputSchema} {
			if same, err := sameJSON(extension.InputSchema, schema); err != nil || !same {
				t.Fatalf("%s inputSchema differs from the native schema (%v)", form.id, err)
			}
		}
		pointer, tail, found := strings.Cut(extension.Description, "\n")
		if !found || tail != native.Description {
			t.Fatalf("%s description tail is not the native description:\n%q\nwant\n%q", form.id, tail, native.Description)
		}
		if pointer == "" || strings.TrimSpace(pointer) != pointer || len(pointer) > budget {
			t.Fatalf("%s pointer line %q (%d bytes) must be trimmed and fit the default summary budget %d", form.id, pointer, len(pointer), budget)
		}
		if summary := tools.LazySummary(extension.Description, budget); summary != pointer {
			t.Fatalf("%s lazy summary %q, want the pointer line %q uncut", form.id, summary, pointer)
		}
	}
}

// Test 2: named lazy, the extension forms are not sent to the model, are lazy rows of the route, and
// load_tool lists them with the pointer line as their summary.
func TestLazyExtensionTranscriptsAreListedOnlyByLoadTool(t *testing.T) {
	config := extensionTranscriptFixture(t, []string{"transcript", "transcripts"})
	set := tools.NewLazySet(config.NativeLoadTool.Lazy, int(config.NativeLoadTool.SummaryBytes), nil)
	catalog := buildExtensionTranscriptCatalog(t, config, set)
	names := responseToolNames(t, catalog)
	if slices.Contains(names, "transcript") || slices.Contains(names, "transcripts") || !slices.Contains(names, "load_tool") {
		t.Fatalf("response tools = %v, want load_tool and neither transcript form", names)
	}
	listing := executeNamedCall(t, catalog, "load_tool", `{}`)
	for _, form := range []struct{ name, id string }{{"transcript", extensionTranscriptToolID}, {"transcripts", extensionTranscriptsToolID}} {
		row, found := routeRow(catalog, form.name)
		if !found || !row.Lazy || row.ID != form.id || row.Source != "extension" {
			t.Fatalf("route row of %s = %+v (found %v), want a lazy extension row", form.name, row, found)
		}
		pointer, _, _ := strings.Cut(row.Description, "\n")
		if !strings.Contains(listing, form.name+" — "+pointer) {
			t.Fatalf("load_tool does not list %s with its pointer summary:\n%s", form.name, listing)
		}
	}
	if len(set.Entries()) != 2 {
		t.Fatalf("the set bound %d tools, want 2", len(set.Entries()))
	}
}

// contentTokens are the CONTENT section tokens, which differ on every call.
var contentTokens = regexp.MustCompile(`token=[A-Za-z0-9_-]+`)

// functionCallOutput is the output value of a function_call_output item, with its content token masked.
func functionCallOutput(t *testing.T, raw string) string {
	t.Helper()
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return contentTokens.ReplaceAllString(item.Output, "token=*")
}

// Test 3: a direct call of a lazy extension form is refused; load_tool run answers byte for byte what
// the native form answers to the same call on the same transcript (the per-call content token aside).
func TestLazyExtensionTranscriptRunsLikeTheNativeForm(t *testing.T) {
	config := extensionTranscriptFixture(t, []string{"transcript", "transcripts"})
	catalog := buildExtensionTranscriptCatalog(t, config, tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil))
	native := buildExtensionTranscriptCatalog(t, nativeTwin(config), tools.NewLazySet(nil, 256, nil))
	calls := []struct{ name, arguments string }{
		{"transcript", `{}`},
		{"transcript", `{"step":"2.1"}`},
		{"transcript", `{"turns":"1"}`},
		{"transcript", `{"step":"bogus"}`},
		{"transcripts", `{}`},
		{"transcripts", `{"path":"sessions"}`},
	}
	for _, call := range calls {
		if direct := executeNamedCall(t, catalog, call.name, call.arguments); !strings.Contains(direct, "lazy_tool_not_loaded") {
			t.Fatalf("a direct call of the lazy %s ran: %s", call.name, direct)
		}
		via := functionCallOutput(t, executeThroughLoadTool(t, catalog, call.name, call.arguments))
		want := functionCallOutput(t, executeNamedCall(t, native, call.name, call.arguments))
		if via != want {
			t.Fatalf("load_tool run %s %s differs from the native form:\n%s\nwant\n%s", call.name, call.arguments, via, want)
		}
	}
	if out := functionCallOutput(t, executeThroughLoadTool(t, catalog, "transcript", `{"step":"2.1"}`)); !strings.Contains(out, `{"path":"a.go"}`) {
		t.Fatalf("the run did not read the session's transcript:\n%s", out)
	}
}

// Test 4: a child catalog gets the owner's gated copy through the child pool: a direct call is refused,
// and the child reaches the tool only through load_tool.
func TestChildInheritsTheLazyExtensionTranscriptGate(t *testing.T) {
	config := extensionTranscriptFixture(t, []string{"transcript"})
	child := agentNamed("explore")
	child.Tools, child.HasTools = []string{"transcript", "load_tool"}, true
	config.ToolDefinitionPaths = append(config.ToolDefinitionPaths, filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "subagent.json"))
	config.NativeSubagent = &sessionfs.NativeSubagentSettings{ResultMaxBytes: 1024, MaxConcurrent: 2, ListMaxBytes: 4096, KeepFinished: 10, MaxQueued: 4, StorageDir: t.TempDir(), MaxDepth: 1, Agents: []sessionfs.NativeSubagentAgent{child}}
	set := tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil)
	mcp := NewSubagentMCP(sessionfs.HooksSettings{}, "")
	launcher := &fakeLauncher{}
	sections, err := BuildCatalogSections(config, CatalogDeps{Launcher: launcher, MCP: mcp, Lazy: set})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := sections.Compose()
	if err != nil {
		t.Fatal(err)
	}
	if err := mcp.SetLazy(set, sections.LoadTool); err != nil {
		t.Fatal(err)
	}
	subagentCall(t, catalog, `{"task":"x","agent":"explore"}`)
	if len(launcher.requests) != 1 {
		t.Fatalf("launcher ran %d times, want 1", len(launcher.requests))
	}
	childCatalog := launcher.requests[0].Tools
	if _, found := routeRow(childCatalog, "transcript"); !found {
		t.Fatal("the child holds no transcript")
	}
	if slices.Contains(responseToolNames(t, childCatalog), "transcript") {
		t.Fatal("the child's model is sent the lazy transcript")
	}
	if direct := executeNamedCall(t, childCatalog, "transcript", `{}`); !strings.Contains(direct, "lazy_tool_not_loaded") {
		t.Fatalf("the child's direct call of the lazy transcript ran: %s", direct)
	}
	if via := executeThroughLoadTool(t, childCatalog, "transcript", `{}`); strings.Contains(via, "lazy_tool_not_loaded") || !strings.Contains(via, "first question") {
		t.Fatalf("the child's load_tool run of transcript: %s", via)
	}
}

// Test 5: configured without a lazy entry, an extension form is an ordinary tool of source extension.
func TestExtensionTranscriptWithoutALazyEntryIsEager(t *testing.T) {
	config := extensionTranscriptFixture(t, nil)
	set := tools.NewLazySet(nil, 256, nil)
	catalog := buildExtensionTranscriptCatalog(t, config, set)
	names := responseToolNames(t, catalog)
	for _, form := range []struct{ name, id string }{{"transcript", extensionTranscriptToolID}, {"transcripts", extensionTranscriptsToolID}} {
		row, found := routeRow(catalog, form.name)
		if !found || row.Lazy || row.Source != "extension" || row.ID != form.id || !slices.Contains(names, form.name) {
			t.Fatalf("%s: row %+v (found %v), response tools %v; want an eager extension tool", form.name, row, found, names)
		}
		if out := executeNamedCall(t, catalog, form.name, `{}`); strings.Contains(out, "lazy_tool_not_loaded") || strings.Contains(out, `"status":"error"`) {
			t.Fatalf("a direct call of the eager %s failed: %s", form.name, out)
		}
	}
	if len(set.Entries()) != 0 {
		t.Fatalf("the set bound %v without a lazy entry", set.Entries())
	}
}

// Test 7: a config built by hand with both forms of a name (the loader refuses it) fails at the
// catalog's duplicate-name check.
func TestBothTranscriptFormsFailTheCatalog(t *testing.T) {
	config := extensionTranscriptFixture(t, nil)
	native := nativeTwin(config)
	config.NativeTranscript = native.NativeTranscript
	config.ExtensionTranscripts = nil
	config.ToolDefinitionPaths = append(config.ToolDefinitionPaths, sampleNativeTranscriptManifest)
	_, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}})
	if err == nil || !strings.Contains(err.Error(), "duplicate tool name") || !strings.Contains(err.Error(), "transcript") {
		t.Fatalf("both forms of transcript: err %v, want duplicate tool name", err)
	}
}

// N62: a configured extension form needs its definition: without tool_definition_paths, or with paths
// that do not hold it, the catalog fails with the missing-definition error; with it the tool builds.
func TestExtensionTranscriptNeedsItsDefinition(t *testing.T) {
	for _, form := range []string{"transcript", "transcripts"} {
		for _, paths := range [][]string{nil, {sampleLoadToolManifest, sampleNativeTranscriptManifest, sampleNativeTranscriptsManifest}} {
			config := extensionTranscriptFixture(t, nil)
			if form == "transcript" {
				config.ExtensionTranscripts = nil
			} else {
				config.ExtensionTranscript = nil
			}
			config.ToolDefinitionPaths = paths
			if paths == nil {
				config.NativeLoadTool = nil
			}
			_, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}})
			want := "tools.extension." + form + " is configured but extension." + form + " is missing from tool_definition_paths"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s with paths %v: err %v, want %q", form, paths, err, want)
			}
		}
	}
	if catalog := buildExtensionTranscriptCatalog(t, extensionTranscriptFixture(t, nil), nil); !catalog.Has("transcript") || !catalog.Has("transcripts") {
		t.Fatal("with the sample definitions the extension forms are not built")
	}
}

// N63: the late extension blocks name their own section in a remote-directory error; the native forms
// keep naming theirs.
func TestExtensionTranscriptRemoteErrorsNameTheExtensionSection(t *testing.T) {
	hub := remote.NewHub(nil)
	t.Cleanup(hub.Close)
	for _, form := range []string{"transcript", "transcripts"} {
		for _, section := range []string{"extension", "native"} {
			config := extensionTranscriptFixture(t, nil)
			config.ExtensionTranscript.Remotes, config.ExtensionTranscripts.Remotes = []string{"nowhere"}, []string{"nowhere"}
			config.ExtensionTranscript.AllowRemote, config.ExtensionTranscripts.AllowRemote = true, true
			if form == "transcript" {
				config.ExtensionTranscripts = nil
			} else {
				config.ExtensionTranscript = nil
			}
			if section == "native" {
				config = nativeTwin(config)
			}
			other := map[string]string{"extension": "tools.native.", "native": "tools.extension."}[section]
			check := func(deps CatalogDeps, want string) {
				t.Helper()
				_, err := BuildCatalogWith(config, deps)
				if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), other) {
					t.Fatalf("%s %s: err %v, want %q and no %q", section, form, err, want, other)
				}
			}
			// Without a messenger that reaches remotes, and with one whose folder has no such remote.
			check(CatalogDeps{Launcher: &fakeLauncher{}}, "tools."+section+"."+form+".remotes needs a catalog-layout session with a remotes folder")
			config.RemotesDir = t.TempDir()
			check(CatalogDeps{Launcher: &fakeLauncher{}, Messenger: remoteMessenger{controlMessenger: &controlMessenger{}, hub: hub}}, "tools."+section+"."+form+`.remotes names remote "nowhere"`)
		}
	}
}
