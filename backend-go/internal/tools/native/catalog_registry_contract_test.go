package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func sampleManifestPath(source, name string) string {
	return filepath.Join("..", "..", "..", "..", "sample", "tools", source, name+".json")
}

func allSampleManifestPaths() []string {
	return []string{
		sampleManifestPath("native", "async"),
		sampleManifestPath("native", "code_context"),
		sampleManifestPath("native", "exec"),
		sampleManifestPath("native", "load_tool"),
		sampleManifestPath("native", "profile_message"),
		sampleManifestPath("native", "read_image"),
		sampleManifestPath("native", "records"),
		sampleManifestPath("native", "request_draft"),
		sampleManifestPath("native", "skill"),
		sampleManifestPath("native", "subagent"),
		sampleManifestPath("native", "task"),
		sampleManifestPath("native", "tool_smith"),
		sampleManifestPath("native", "turn_summary"),
		sampleManifestPath("extension", "decide_systemone"),
		sampleManifestPath("extension", "lsp"),
		sampleManifestPath("extension", "web_search"),
		sampleManifestPath("extension", "transcript"),
		sampleManifestPath("extension", "transcripts"),
		sampleManifestPath("extension", "profile_info"),
		sampleManifestPath("extension", "profile_action"),
		sampleManifestPath("extension", "profile_edit"),
	}
}

func fullContractConfig(t *testing.T) sessionfs.SessionConfig {
	t.Helper()
	storageRoot := t.TempDir()
	explore := agentNamed("explore")
	explore.Tools, explore.HasTools = []string{"read_image"}, true
	return sessionfs.SessionConfig{
		SettingPath:         "setting.json",
		Profile:             "dev/main",
		Profiles:            []string{"dev/main", "dev/reviewer"},
		ToolDefinitionPaths: allSampleManifestPaths(),
		StoragePaths: sessionfs.SessionStoragePaths{
			ToolStorage: filepath.Join(storageRoot, "tools"),
			Messages:    filepath.Join(storageRoot, "messages.jsonl"),
		},
		Libraries:                &sessionfs.Libraries{GlobalDir: filepath.Join(storageRoot, "global")},
		NativeExec:               &sessionfs.NativeExecSettings{},
		ExtensionLSP:             &sessionfs.NativeLSPSettings{},
		NativeReadImage:          &sessionfs.NativeReadImageSettings{MaxImageBytes: 1 << 20},
		NativeAsync:              &sessionfs.NativeAsyncSettings{Config: asyncmgr.DefaultConfig()},
		NativeTask:               &sessionfs.NativeTaskSettings{StorageDir: filepath.Join(storageRoot, "tasks")},
		NativeCodeContext:        &sessionfs.NativeCodeContextSettings{StorageDir: filepath.Join(storageRoot, "code_context")},
		NativeRecords:            &sessionfs.NativeRecordsSettings{StorageDir: filepath.Join(storageRoot, "records")},
		NativeRequestDraft:       &sessionfs.NativeRequestDraftSettings{},
		NativeSkill:              &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		NativeToolSmith:          &sessionfs.NativeToolSmithSettings{},
		ExtensionDecideSystemone: &sessionfs.ExtensionDecideSystemoneSettings{BaseURL: "http://127.0.0.1:1", APIKeyEnv: "K", Model: "m", TimeoutMS: 1000, MaxQuestions: 1, MaxInputBytes: 10, MaxResponseBytes: 10},
		ExtensionWebSearch:       &sessionfs.ExtensionWebSearchSettings{Provider: sessionfs.WebSearchProviderBrave, BaseURL: "https://api.example/search", APIKeyEnv: "SEARCH_KEY", DefaultResults: 3, MaxResults: 5, TimeoutMS: 1000, MaxResponseBytes: 4096, MaxSnippetChars: 100, MaxQueryChars: 100, UserAgent: "test", AllowedDomains: []string{}, BlockedDomains: []string{}},
		ExtensionTranscript:      &sessionfs.NativeTranscriptSettings{},
		ExtensionTranscripts:     &sessionfs.NativeTranscriptsSettings{},
		ExtensionProfileInfo:     &sessionfs.ExtensionProfileInfoSettings{ResponseMaxBytes: 16384},
		ExtensionProfileAction:   &sessionfs.ExtensionProfileActionSettings{},
		ExtensionProfileEdit:     &sessionfs.ExtensionProfileEditSettings{},
		NativeProfileMessage:     &sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024},
		NativeSubagent:           &sessionfs.NativeSubagentSettings{ResultMaxBytes: 1024, MaxConcurrent: 2, ListMaxBytes: 4096, KeepFinished: 10, MaxQueued: 4, StorageDir: filepath.Join(storageRoot, "subagents"), MaxDepth: 1, Agents: []sessionfs.NativeSubagentAgent{explore}},
		NativeLoadTool:           &sessionfs.NativeLoadToolSettings{LoadMax: 16},
		NativeTurnSummary:        &sessionfs.NativeTurnSummarySettings{DefaultTurns: 3, MaxTurns: 20, MaxOutputBytes: 65536},
	}
}

func catalogContractHashes(t *testing.T, catalog *tools.Catalog) (names []string, responseHash, routeHash string) {
	t.Helper()
	routes := catalog.RouteDefinitions()
	names = make([]string, len(routes))
	for index, row := range routes {
		names[index] = row.Name
	}
	responseTools, err := catalog.ResponseTools()
	if err != nil {
		t.Fatalf("ResponseTools() error = %v", err)
	}
	responseJSON, err := json.Marshal(responseTools)
	if err != nil {
		t.Fatalf("json.Marshal(ResponseTools) error = %v", err)
	}
	routeJSON, err := json.Marshal(routes)
	if err != nil {
		t.Fatalf("json.Marshal(RouteDefinitions) error = %v", err)
	}
	responseSum := sha256.Sum256(responseJSON)
	routeSum := sha256.Sum256(routeJSON)
	return names, hex.EncodeToString(responseSum[:]), hex.EncodeToString(routeSum[:])
}

func TestCatalogContractOwnerOrderAndHashesViaBuildCatalog(t *testing.T) {
	catalog, err := BuildCatalog(fullContractConfig(t))
	if err != nil {
		t.Fatalf("BuildCatalog() error = %v", err)
	}
	names, responseHash, routeHash := catalogContractHashes(t, catalog)
	wantNames := []string{
		"exec", "lsp", "read_image", "async", "task", "code_context", "records", "turn_summary", "request_draft", "skill", "tool_smith",
		"decide_systemone", "web_search",
		"transcript", "transcripts", "profile_info", "profile_action", "profile_edit", "subagent", "load_tool",
	}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("owner tool order = %v, want %v", names, wantNames)
	}
	const (
		wantResponseHash = "21c1ea68136f80c81b78707672d7baa22b7e3cc77b0950e2082f9d2af837d9a2"
		wantRouteHash    = "1dd8ce498a4ba1cdeb3247ef550b85a46017a66dc9ff304aef7473b10761fbf2"
	)
	if responseHash != wantResponseHash {
		t.Errorf("ResponseTools sha256 = %s, want %s", responseHash, wantResponseHash)
	}
	if routeHash != wantRouteHash {
		t.Errorf("RouteDefinitions sha256 = %s, want %s", routeHash, wantRouteHash)
	}
}

func TestCatalogContractAll18OwnerOrderAndHashesWithMessenger(t *testing.T) {
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
	catalog, err := BuildCatalogWith(fullContractConfig(t), CatalogDeps{Messenger: messenger})
	if err != nil {
		t.Fatalf("BuildCatalogWith() error = %v", err)
	}
	names, responseHash, routeHash := catalogContractHashes(t, catalog)
	wantNames := []string{
		"exec", "lsp", "read_image", "async", "task", "code_context", "records", "turn_summary", "request_draft", "skill", "tool_smith",
		"decide_systemone", "web_search",
		"transcript", "transcripts", "profile_info", "profile_action", "profile_edit", "subagent", "profile_message", "load_tool",
	}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("all-18 owner tool order = %v, want %v", names, wantNames)
	}
	const (
		wantResponseHash = "e896fd2aed165229c07ccbef7bd30e911ababd11ce1756f9950512ace99fdd87"
		wantRouteHash    = "634da481dffeee8c02d608652883f68ecba1eb19a291e2016f0ef497c3d51ebd"
	)
	if responseHash != wantResponseHash {
		t.Errorf("ResponseTools sha256 = %s, want %s", responseHash, wantResponseHash)
	}
	if routeHash != wantRouteHash {
		t.Errorf("RouteDefinitions sha256 = %s, want %s", routeHash, wantRouteHash)
	}
}

// configPathPattern finds a setting path such as tools.lazy_load_max; it does not match the English
// "other tools." or the tool_smith bridge "tools.*".
var configPathPattern = regexp.MustCompile(`\btools\.[a-z][a-z0-9_]*\b`)

// shownDefinitionText is what the model reads of a definition: its description and input schema.
func shownDefinitionText(definition tools.Definition) string {
	return definition.Description + "\n" + string(definition.InputSchema)
}

// §11.2: a catalog built from the 21 shipped definition files shows the session's effective
// settings in the 10 tools with description parameters, and no definition keeps a {{token}} or names
// a tools.<setting> path.
func TestCatalogContractSubstitutesEffectiveSettingsAndHasNoLeakedTokensOrConfigPaths(t *testing.T) {
	config := fullContractConfig(t)
	config.NativeLoadTool.LoadMax = 7
	config.NativeTurnSummary.DefaultTurns, config.NativeTurnSummary.MaxTurns = 2, 9
	config.ExtensionWebSearch.MaxResults = 9
	config.ExtensionProfileInfo.ResponseMaxBytes = 4096
	config.NativeRequestDraft.HeadlessAutoAcceptTimeoutMS = 1234
	config.ExtensionTranscript.AllowPath = true
	config.NativeExec.DefaultLang = "python"
	config.NativeExec.Child.TimeoutMs = 5000
	async := asyncmgr.DefaultConfig()
	async.MaxWaitMs, async.DefaultWaitMs = 61000, 61000
	config.NativeAsync = &sessionfs.NativeAsyncSettings{Config: async}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
	if err != nil {
		t.Fatalf("BuildCatalogWith() error = %v", err)
	}
	for name, wants := range map[string][]string{
		"load_tool":       {"name describes up to 7 tools it matches", "items runs up to 7 of them in one call", "Describe up to 7 tools whose name", "Up to 7 lazy tool calls"},
		"transcript":      {"for another. path:<file> allowed. The header"},
		"turn_summary":    {"Defaults to 2 turns (max 9).", "(default 2, max 9)."},
		"web_search":      {"(at most 9)."},
		"profile_info":    {"one larger than 4096 bytes fails"},
		"request_draft":   {"after 1234 ms."},
		"exec":            {"(default lang python, timeout 5000 ms).", "Defaults to python.", "(timeout 5000 ms). If still running"},
		"subagent":        {"(at most 61000 ms); 0 returns"},
		"profile_message": {"(at most 61000 ms) before a run handle"},
		"tool_smith":      {"waiting up to wait_ms (at most 61000 ms).", "(at most 61000 ms). If still running"},
	} {
		text := shownDefinitionText(builtDefinition(t, catalog, name))
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not show %q:\n%s", name, want, text)
			}
		}
	}
	if len(catalog.Definitions()) != 21 {
		t.Fatalf("catalog has %d definitions, want 21", len(catalog.Definitions()))
	}
	for _, definition := range catalog.Definitions() {
		text := shownDefinitionText(definition)
		if strings.Contains(text, "{{") {
			t.Errorf("%s keeps a {{token}}:\n%s", definition.Name, text)
		}
		if found := configPathPattern.FindAllString(text, -1); len(found) > 0 {
			t.Errorf("%s names setting paths %v", definition.Name, found)
		}
	}

	// Without allow_path the transcript path text drops the note and leaves clean prose.
	config.ExtensionTranscript.AllowPath = false
	catalog, err = BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
	if err != nil {
		t.Fatalf("BuildCatalogWith() without allow_path error = %v", err)
	}
	if text := shownDefinitionText(builtDefinition(t, catalog, "transcript")); !strings.Contains(text, "for another. The header") || strings.Contains(text, "path:<file> allowed") {
		t.Errorf("transcript without allow_path:\n%s", text)
	}
}

// The four (allow_path, a remote binding) combinations of the shipped transcript
// definition read as single-spaced prose with no doubled period. A remote needs a hub to build a
// catalog, so this runs the second phase on the shipped definition directly.
func TestTranscriptOptionalNotesRenderCleanlyInEveryCombination(t *testing.T) {
	data, err := os.ReadFile(sampleManifestPath("extension", "transcript"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Tools []tools.Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
		t.Fatalf("manifest: %v", err)
	}
	for _, tc := range []struct {
		allowPath, allowRemote bool
		want                   string
	}{
		{false, false, "for another. The header"},
		{true, false, "for another. path:<file> allowed. The header"},
		{false, true, "for another. remote:<binding>/<session>/<category>/<name> or remote:<binding>/subagent:<session>/<category>/<name>/<run id> reads another JAD server. The header"},
		{true, true, "for another. path:<file> allowed. remote:<binding>/<session>/<category>/<name> or remote:<binding>/subagent:<session>/<category>/<name>/<run id> reads another JAD server. The header"},
	} {
		config := sessionfs.SessionConfig{SettingPath: "setting.json", ExtensionTranscript: &sessionfs.NativeTranscriptSettings{AllowPath: tc.allowPath}}
		if tc.allowRemote {
			config.ExtensionTranscript.Remotes = []string{"peer"}
		}
		applied, err := applyToolDescriptionParams(config, document.Tools[0])
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(applied.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		path := schema.Properties["path"].Description
		if !strings.Contains(path, tc.want) || strings.Contains(path, "  ") || strings.Contains(path, "..") || strings.Contains(path, "{{") {
			t.Errorf("allow_path %v, remote %v: path description = %q, want it to hold %q", tc.allowPath, tc.allowRemote, path, tc.want)
		}
		if applied.Description != document.Tools[0].Description {
			t.Errorf("the transcript description changed: %q", applied.Description)
		}
	}
}

func TestCatalogContractErrorOrderMatrix(t *testing.T) {
	t.Run("empty paths with read_image and exec reports read_image first", func(t *testing.T) {
		_, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:     "setting.json",
			NativeReadImage: &sessionfs.NativeReadImageSettings{MaxImageBytes: 1 << 20},
			NativeExec:      &sessionfs.NativeExecSettings{},
		})
		want := "setting.json: tools.native.read_image is configured but native.read_image is missing from tool_definition_paths"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})

	t.Run("nonempty valid paths missing read_image and exec reports exec first", func(t *testing.T) {
		_, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{sampleManifestPath("native", "async")},
			NativeReadImage:     &sessionfs.NativeReadImageSettings{MaxImageBytes: 1 << 20},
			NativeExec:          &sessionfs.NativeExecSettings{},
		})
		want := "setting.json: tools.native.exec is configured but native.exec is missing from tool_definition_paths"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})

	t.Run("empty paths checks native tools before extension tools", func(t *testing.T) {
		_, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:              "setting.json",
			NativeLoadTool:           &sessionfs.NativeLoadToolSettings{LoadMax: 16},
			ExtensionDecideSystemone: &sessionfs.ExtensionDecideSystemoneSettings{},
		})
		want := "setting.json: tools.native.load_tool is configured but native.load_tool is missing from tool_definition_paths"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}

		_, err = BuildCatalog(sessionfs.SessionConfig{
			SettingPath:              "setting.json",
			ExtensionWebSearch:       &sessionfs.ExtensionWebSearchSettings{},
			ExtensionDecideSystemone: &sessionfs.ExtensionDecideSystemoneSettings{},
		})
		wantExt := "setting.json: tools.extension.decide_systemone is configured but extension.decide_systemone is missing from tool_definition_paths"
		if err == nil || err.Error() != wantExt {
			t.Fatalf("extension-only err = %v, want %q", err, wantExt)
		}
	})

	t.Run("malformed and duplicate definition files fail before tool definition or build errors", func(t *testing.T) {
		dir := t.TempDir()
		badJSON := filepath.Join(dir, "bad-json.json")
		if err := os.WriteFile(badJSON, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{badJSON},
			NativeExec:          &sessionfs.NativeExecSettings{},
			NativeSkill:         &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		})
		wantBadJSON := badJSON + ": invalid tool definition document: instance must be valid JSON"
		if err == nil || err.Error() != wantBadJSON {
			t.Fatalf("malformed json err = %v, want %q", err, wantBadJSON)
		}

		badDoc := filepath.Join(dir, "bad-doc.json")
		if err := os.WriteFile(badDoc, []byte(`{"not_tools":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{badDoc},
			NativeExec:          &sessionfs.NativeExecSettings{},
			NativeSkill:         &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		})
		wantBadDoc := badDoc + ": invalid tool definition document: tools: missing; want array at least 1 item"
		if err == nil || err.Error() != wantBadDoc {
			t.Fatalf("invalid doc err = %v, want %q", err, wantBadDoc)
		}
		var configErr *sessionfs.ConfigError
		if !errors.As(err, &configErr) {
			t.Fatalf("invalid doc err type = %T, want *sessionfs.ConfigError", err)
		}

		src, err := os.ReadFile(sampleManifestPath("native", "async"))
		if err != nil {
			t.Fatal(err)
		}
		first := filepath.Join(dir, "first.json")
		second := filepath.Join(dir, "second.json")
		if err := os.WriteFile(first, src, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(second, src, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{first, second},
			NativeExec:          &sessionfs.NativeExecSettings{},
			NativeSkill:         &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		})
		wantDup := second + ": duplicate tool definition native.async (also defined in " + first + ")"
		if err == nil || err.Error() != wantDup {
			t.Fatalf("duplicate err = %v, want %q", err, wantDup)
		}
	})

	t.Run("definition error and constructor error interleave in early build order", func(t *testing.T) {
		// Earlier definition error (exec) beats later constructor error (skill with nil Libraries).
		_, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{sampleManifestPath("native", "skill")},
			NativeExec:          &sessionfs.NativeExecSettings{},
			NativeSkill:         &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		})
		wantExecMissing := "setting.json: tools.native.exec is configured but native.exec is missing from tool_definition_paths"
		if err == nil || err.Error() != wantExecMissing {
			t.Fatalf("earlier def error = %v, want %q", err, wantExecMissing)
		}

		// Earlier constructor error (skill with nil Libraries) beats later missing definition (tool_smith, web_search).
		_, err = BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{sampleManifestPath("native", "skill")},
			NativeSkill:         &sessionfs.NativeSkillSettings{MaxBytes: 131072},
			NativeToolSmith:     &sessionfs.NativeToolSmithSettings{},
			ExtensionWebSearch:  &sessionfs.ExtensionWebSearchSettings{},
		})
		wantSkillBuild := "setting.json: the skill tool needs the libraries of a workspace"
		if err == nil || err.Error() != wantSkillBuild {
			t.Fatalf("earlier build error = %v, want %q", err, wantSkillBuild)
		}

		// For the same entry (skill), missing definition error beats constructor error.
		_, err = BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{sampleManifestPath("native", "async")},
			NativeSkill:         &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		})
		wantSkillMissing := "setting.json: tools.native.skill is configured but native.skill is missing from tool_definition_paths"
		if err == nil || err.Error() != wantSkillMissing {
			t.Fatalf("same-entry def error = %v, want %q", err, wantSkillMissing)
		}
	})

	t.Run("nil messenger counts profile_message as configured for empty paths but omits it when building", func(t *testing.T) {
		_, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:          "setting.json",
			NativeProfileMessage: &sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024},
		})
		want := "setting.json: tools.native.profile_message is configured but native.profile_message is missing from tool_definition_paths"
		if err == nil || err.Error() != want {
			t.Fatalf("empty paths err = %v, want %q", err, want)
		}

		for _, paths := range [][]string{
			{sampleManifestPath("native", "profile_message")},
			{sampleManifestPath("native", "async")},
		} {
			catalog, err := BuildCatalog(sessionfs.SessionConfig{
				SettingPath:          "setting.json",
				ToolDefinitionPaths:  paths,
				NativeProfileMessage: &sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024},
			})
			if err != nil {
				t.Fatalf("BuildCatalog(%v) with nil messenger error = %v", paths, err)
			}
			if len(catalog.Definitions()) != 0 || len(catalog.RouteDefinitions()) != 0 {
				t.Fatalf("BuildCatalog(%v) with nil messenger definitions = %v, want empty", paths, catalog.Definitions())
			}
		}
	})

	t.Run("empty SessionConfig with bogus ToolDefinitionPaths returns empty without error", func(t *testing.T) {
		catalog, err := BuildCatalog(sessionfs.SessionConfig{
			SettingPath:         "setting.json",
			ToolDefinitionPaths: []string{filepath.Join(t.TempDir(), "does-not-exist.json")},
		})
		if err != nil {
			t.Fatalf("BuildCatalog(empty with bogus paths) error = %v", err)
		}
		if len(catalog.Definitions()) != 0 || len(catalog.RouteDefinitions()) != 0 {
			t.Fatalf("definitions = %v, want empty", catalog.Definitions())
		}
		responseTools, err := catalog.ResponseTools()
		if err != nil {
			t.Fatalf("ResponseTools() error = %v", err)
		}
		if len(responseTools) != 0 {
			t.Fatalf("responseTools = %v, want empty", responseTools)
		}
	})
}
