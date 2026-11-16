package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
		sampleManifestPath("native", "lsp"),
		sampleManifestPath("native", "profile"),
		sampleManifestPath("native", "profile_message"),
		sampleManifestPath("native", "read_image"),
		sampleManifestPath("native", "records"),
		sampleManifestPath("native", "request_draft"),
		sampleManifestPath("native", "skill"),
		sampleManifestPath("native", "subagent"),
		sampleManifestPath("native", "task"),
		sampleManifestPath("native", "tool_smith"),
		sampleManifestPath("extension", "decide_systemone"),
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
		NativeLSP:                &sessionfs.NativeLSPSettings{},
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
		ExtensionProfileInfo:     &sessionfs.ExtensionProfileInfoSettings{MaxEntries: 50, ScanMaxEntries: 2000, ResponseMaxBytes: 16384},
		ExtensionProfileAction:   &sessionfs.ExtensionProfileActionSettings{},
		ExtensionProfileEdit:     &sessionfs.ExtensionProfileEditSettings{},
		NativeProfile:            &sessionfs.NativeProfileSettings{},
		NativeProfileMessage:     &sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024},
		NativeSubagent:           &sessionfs.NativeSubagentSettings{ResultMaxBytes: 1024, MaxConcurrent: 2, ListMaxBytes: 4096, KeepFinished: 10, MaxQueued: 4, StorageDir: filepath.Join(storageRoot, "subagents"), MaxDepth: 1, Agents: []sessionfs.NativeSubagentAgent{explore}},
		NativeLoadTool:           &sessionfs.NativeLoadToolSettings{LoadMax: 16},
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
		"exec", "lsp", "read_image", "async", "task", "code_context", "records", "request_draft", "skill", "tool_smith",
		"decide_systemone", "web_search",
		"transcript", "transcripts", "profile_info", "profile_action", "profile_edit", "profile", "subagent", "load_tool",
	}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("owner tool order = %v, want %v", names, wantNames)
	}
	const (
		wantResponseHash = "3aa624c0c0f2a00e2cf055b371983aca1f49bff79ab5dc8466d765888843ccd9"
		wantRouteHash    = "de09bb354186c4f3c97a0e3f30f5368fab461e5f70060252234dfa63ff319093"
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
		"exec", "lsp", "read_image", "async", "task", "code_context", "records", "request_draft", "skill", "tool_smith",
		"decide_systemone", "web_search",
		"transcript", "transcripts", "profile_info", "profile_action", "profile_edit", "profile", "subagent", "profile_message", "load_tool",
	}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("all-18 owner tool order = %v, want %v", names, wantNames)
	}
	const (
		wantResponseHash = "d7a72639f0e67809d9d7edb175774feb316c7c3dfb25a63a8d0daf5bfd08705c"
		wantRouteHash    = "6b740f4154191f180e9d3dd785568c5248c9c183bccc196fa586cb21bd02d04f"
	)
	if responseHash != wantResponseHash {
		t.Errorf("ResponseTools sha256 = %s, want %s", responseHash, wantResponseHash)
	}
	if routeHash != wantRouteHash {
		t.Errorf("RouteDefinitions sha256 = %s, want %s", routeHash, wantRouteHash)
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
		wantBadDoc := badDoc + `: invalid tool definition document: [{"instancePath":"","schemaPath":"#/required","keyword":"required","params":{"missingProperty":"tools"},"message":"must have required property 'tools'"}]`
		if err == nil || err.Error() != wantBadDoc {
			t.Fatalf("invalid doc err = %v, want %q", err, wantBadDoc)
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
