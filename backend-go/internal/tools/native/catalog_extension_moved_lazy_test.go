package native

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// T-091: turn_summary moved to the extension tools, so it can be lazy: it leaves the tools array, a direct
// call is refused with lazy_tool_not_loaded, and load_tool runs it. A key the schema does not know is
// ignored and named, never a failure.
func TestExtensionTurnSummaryLazyGateAndUnknownKeyIgnored(t *testing.T) {
	root := t.TempDir()
	backup := filepath.Join(root, "messages.backup.jsonl")
	tsWrite(t, backup, tsTurns(2)...)
	config := sessionfs.SessionConfig{
		SettingPath: filepath.Join(root, "setting.json"), WorkingDir: root, MessagesBackupPath: backup,
		ToolDefinitionPaths:  []string{sampleManifestPath("extension", "turn_summary"), sampleLoadToolManifest},
		ExtensionTurnSummary: &sessionfs.NativeTurnSummarySettings{DefaultTurns: 2, MaxTurns: 3, MaxOutputBytes: 65536},
		NativeLoadTool:       &sessionfs.NativeLoadToolSettings{ToolsetLazy: []string{"turn_summary"}, SummaryBytes: 256, LoadMax: 16},
	}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Lazy: tools.NewLazySet(config.LazyTools(), 256, nil)})
	if err != nil {
		t.Fatal(err)
	}
	if names := responseToolNames(t, catalog); slices.Contains(names, "turn_summary") || !slices.Contains(names, "load_tool") {
		t.Fatalf("tools array = %v, want load_tool without turn_summary", names)
	}
	row, found := routeRow(catalog, "turn_summary")
	if !found || !row.Lazy || row.ID != "extension.turn_summary" {
		t.Fatalf("row = %+v", row)
	}
	execution := tools.ExecutionContext{WorkspaceRoot: root}
	_, direct := callEnvelope(t, catalog, "turn_summary", `{}`, execution)
	wantAll(t, outputText(t, direct), "lazy_tool_not_loaded")
	_, via := callEnvelope(t, catalog, "load_tool", `{"run":"turn_summary","arguments":{"turns":1,"count":2}}`, execution)
	text := outputText(t, via)
	if strings.Contains(text, "validation_failed") || strings.Count(text, "=== turn") != 1 {
		t.Fatalf("lazy run with an unknown key:\n%s", text)
	}
}
