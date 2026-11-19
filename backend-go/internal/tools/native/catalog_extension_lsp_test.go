package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
	"jad/backend-go/internal/tools"
)

const sampleExtensionLSPManifest = "../../../../sample/tools/extension/lsp.json"
const extensionLSPHover = `{"action":"hover","path":"main.fk","line":1,"column":1}`

func extensionLSPConfig(t *testing.T, lazy []string) sessionfs.SessionConfig {
	t.Helper()
	t.Cleanup(ShutdownLanguageServers)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.fk"), []byte("target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := fakeLSPSettings(t)
	return sessionfs.SessionConfig{SettingPath: filepath.Join(root, "setting.json"), WorkingDir: root,
		ToolDefinitionPaths: []string{sampleExtensionLSPManifest, sampleLoadToolManifest}, ExtensionLSP: &settings,
		NativeLoadTool: &sessionfs.NativeLoadToolSettings{Lazy: lazy, SummaryBytes: 256, LoadMax: 16}}
}

// wantLSPHover requires the v2 result of a successful hover: a head without an error, then the hover text.
func wantLSPHover(t *testing.T, text string) {
	t.Helper()
	if head := v2HeadOf(t, text); head["error"] != nil {
		t.Errorf("the hover failed: %s", text)
	}
	wantAll(t, text, "func target() int")
}

func TestExtensionLSPEagerAndDefinitionBoundary(t *testing.T) {
	config := extensionLSPConfig(t, nil)
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	planned, err := catalog.PlanMode(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*tools.Catalog{catalog, planned} {
		_, out := callEnvelope(t, c, "lsp", extensionLSPHover, tools.ExecutionContext{WorkspaceRoot: config.WorkingDir})
		wantLSPHover(t, outputText(t, out))
	}
	// An actual legacy native definition, not a path to a missing old sample, cannot act as an alias.
	raw, err := os.ReadFile(sampleExtensionLSPManifest)
	if err != nil {
		t.Fatal(err)
	}
	legacy := strings.ReplaceAll(strings.ReplaceAll(string(raw), `"extension.lsp"`, `"native.lsp"`), `"extension"`, `"native"`)
	oldPath := filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(oldPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{nil, {sampleLoadToolManifest}, {oldPath, sampleLoadToolManifest}} {
		config.ToolDefinitionPaths = paths
		config.NativeLoadTool = nil
		if _, err := BuildCatalog(config); err == nil || !strings.Contains(err.Error(), "tools.extension.lsp is configured but extension.lsp is missing from tool_definition_paths") {
			t.Fatalf("paths %v: %v", paths, err)
		}
	}
}

func TestExtensionLSPLazyExposureAndExecution(t *testing.T) {
	config := extensionLSPConfig(t, []string{"lsp"})
	set := tools.NewLazySet(config.LazyTools(), 256, nil)
	catalog, err := BuildCatalogWith(config, CatalogDeps{Lazy: set})
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	before, err := catalog.ResponseTools()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(responseToolNames(t, catalog), "lsp") || !slices.Contains(responseToolNames(t, catalog), "load_tool") {
		t.Fatal("lazy LSP schema advertised eagerly")
	}
	row, found := routeRow(catalog, "lsp")
	if !found || !row.Lazy || row.ID != "extension.lsp" {
		t.Fatalf("row = %+v", row)
	}
	if listing := executeNamedCall(t, catalog, "load_tool", `{}`); !strings.Contains(listing, "lsp — ") {
		t.Fatal(listing)
	}
	description := functionCallOutput(t, executeNamedCall(t, catalog, "load_tool", `{"names":["lsp"]}`))
	wantAll(t, description, "name: lsp", "id: extension.lsp", lspDescription)
	_, schema, found := strings.Cut(description, "inputSchema: ")
	schema, _, _ = strings.Cut(schema, "\n")
	if !found || !jsonEqual(t, json.RawMessage(schema), lspInputSchema) {
		t.Fatalf("lazy schema = %s", schema)
	}
	execution := tools.ExecutionContext{WorkspaceRoot: config.WorkingDir}
	_, direct := callEnvelope(t, catalog, "lsp", extensionLSPHover, execution)
	wantAll(t, outputText(t, direct), "lazy_tool_not_loaded")
	_, via := callEnvelope(t, catalog, "load_tool", `{"run":"lsp","arguments":`+extensionLSPHover+`}`, execution)
	wantLSPHover(t, outputText(t, via))
	after, err := catalog.ResponseTools()
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("list/describe/run changed provider tools: %v", err)
	}
}

func TestExtensionLSPChildLazyGateAndDenyCeiling(t *testing.T) {
	config := extensionLSPConfig(t, []string{"lsp"})
	child := agentNamed("explore")
	child.Tools, child.HasTools = []string{"lsp", "load_tool"}, true
	config.ToolDefinitionPaths = append(config.ToolDefinitionPaths, "../../../../sample/tools/native/subagent.json")
	config.NativeSubagent = &sessionfs.NativeSubagentSettings{ResultMaxBytes: 1024, MaxConcurrent: 2, ListMaxBytes: 4096, KeepFinished: 10, MaxQueued: 4, StorageDir: t.TempDir(), MaxDepth: 1, Agents: []sessionfs.NativeSubagentAgent{child}}
	set := tools.NewLazySet(config.LazyTools(), 256, nil)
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
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	if err := mcp.SetLazy(set, sections.LoadTool); err != nil {
		t.Fatal(err)
	}
	for index, deny := range [][]string{nil, {"lsp"}, nil} {
		subagentCallDenied(t, catalog, `{"task":"x","agent":"explore"}`, deny...)
		if len(launcher.requests) != index+1 {
			t.Fatal("child did not launch")
		}
		c := launcher.requests[len(launcher.requests)-1].Tools
		if slices.Contains(responseToolNames(t, c), "lsp") {
			t.Fatal("child advertises lazy LSP")
		}
		execution := tools.ExecutionContext{WorkspaceRoot: config.WorkingDir}
		_, direct := callEnvelope(t, c, "lsp", extensionLSPHover, execution)
		_, via := callEnvelope(t, c, "load_tool", `{"run":"lsp","arguments":`+extensionLSPHover+`}`, execution)
		if len(deny) == 0 {
			wantAll(t, outputText(t, direct), "lazy_tool_not_loaded")
			wantLSPHover(t, outputText(t, via))
		} else {
			if c.Has("lsp") || strings.Contains(outputText(t, via), "func target() int") || strings.Contains(executeNamedCall(t, c, "load_tool", `{"names":["lsp"]}`), "id: extension.lsp") {
				t.Fatalf("deny bypass: direct %s via %s", direct, via)
			}
		}
	}
	if len(launcher.requests) != 3 {
		t.Fatalf("launched %d children", len(launcher.requests))
	}
}

func TestExtensionLSPHookIdentityAndResultBoundary(t *testing.T) {
	config := extensionLSPConfig(t, nil)
	marker := filepath.Join(t.TempDir(), "post.json")
	config.Hooks = eventSettings(nil, []sessionfs.ToolEventHook{eventHook("capture", "lsp", `tee "`+marker+`"`)})
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	_, out := callEnvelope(t, catalog, "lsp", extensionLSPHover, tools.ExecutionContext{WorkspaceRoot: config.WorkingDir, AgentName: "worker"})
	text := outputText(t, out)
	wantLSPHover(t, text)
	wantAll(t, text, "post-tool hooks for lsp", `"tool_id":"extension.lsp"`)
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var arguments map[string]any
	if err := json.Unmarshal([]byte(extensionLSPHover), &arguments); err != nil {
		t.Fatal(err)
	}
	// The hook receives the unadorned result. Echoing identity reaches the function-call output;
	// it is not a transcript-format change or an unconditional persistence of hook payloads.
	result, ok := got["result"].(string)
	if !ok || !strings.HasPrefix(text, result) {
		t.Fatalf("hook did not receive the original tool result: %v", got)
	}
	wantLSPHover(t, result)
	want := map[string]any{"event": "post_tool", "tool": "lsp", "tool_id": "extension.lsp", "call_id": "outer-1", "agent": "worker", "workspace_root": config.WorkingDir, "arguments": arguments, "status": "ok", "result": result, "result_meta": map[string]any{"v": float64(1), "ok": true, "status": "ok"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %#v, want %#v", got, want)
	}
}

func TestExtensionLSPGlobalPolicyAndFixedHiding(t *testing.T) {
	settings := fakeLSPSettings(t)
	t.Cleanup(ShutdownLanguageServers)
	server := settings.Servers[0]
	raw, err := json.Marshal(map[string]any{"extension": map[string]any{"lsp": map[string]any{
		"servers": map[string]any{"fake": map[string]any{"command": server.Command, "extensions": server.Extensions, "language_id": server.LanguageID, "env": server.Env}},
		"paths":   map[string]any{"allow": []string{"."}, "deny": []string{"private"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := filepath.Abs(sampleExtensionLSPManifest)
	if err != nil {
		t.Fatal(err)
	}
	f := layouttest.Write(t, layouttest.Spec{ToolsetRaw: string(raw), ToolDefinitionPaths: []string{manifest}})
	for _, rel := range []string{"allowed.fk", "private/blocked.fk", "auth/key.fk"} {
		path := filepath.Join(f.GlobalDir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("target\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: f.Workspace, GlobalDir: f.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := sessionfs.Resolve(root.Roots, "local:"+f.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	config, err := sessionfs.LoadSessionSettings(location, "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatal(err)
	}
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	for _, tc := range []struct{ path, want string }{
		{"allowed.fk", ""}, {"private/blocked.fk", `"error":"path_denied"`}, {"auth/key.fk", `"error":"not_found"`},
	} {
		args, err := json.Marshal(map[string]any{"action": "hover", "path": filepath.Join(f.GlobalDir, tc.path), "line": 1, "column": 1})
		if err != nil {
			t.Fatal(err)
		}
		_, out := callEnvelope(t, catalog, "lsp", string(args), tools.ExecutionContext{WorkspaceRoot: f.CWD})
		if tc.want == "" {
			wantLSPHover(t, outputText(t, out))
		} else {
			wantAll(t, outputText(t, out), tc.want)
		}
	}
}
