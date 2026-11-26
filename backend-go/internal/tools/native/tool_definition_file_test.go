package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// Each loaded definition keeps the file it came from, and the catalog hands it on with the
// tool; the file never reaches the definition's JSON (the provider-facing form).
func TestLoadedDefinitionsKeepTheirFile(t *testing.T) {
	directory := t.TempDir()
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "async.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(directory, "async.json")
	if err := os.WriteFile(first, source, 0o600); err != nil {
		t.Fatal(err)
	}
	second := makeRequestDraftManifest(t, directory, false)
	definitions, err := loadDefinitions([]string{first, second})
	if err != nil {
		t.Fatal(err)
	}
	if len(definitions) < 2 {
		t.Fatalf("definitions = %v", definitions)
	}
	for id, definition := range definitions {
		want := first
		if id == requestDraftToolID {
			want = second
		}
		if definition.File != want {
			t.Fatalf("%s File = %q, want %q", id, definition.File, want)
		}
		encoded, err := json.Marshal(definition)
		if err != nil || strings.Contains(string(encoded), directory) {
			t.Fatalf("%s JSON = %s (%v): the file leaked", id, encoded, err)
		}
	}

	settings := sessionfs.NativeRequestDraftSettings{
		TimeoutMS: 300_000, HeadlessAutoAcceptTimeoutMS: 600_000, MaxTimeoutMS: 1_800_000, ExtendMS: 300_000,
		MaxDraftBytes: 32 * 1024, MaxDraftDepth: 8, MaxTitleChars: 200,
	}
	catalog, err := BuildCatalog(sessionfs.SessionConfig{
		SettingPath:           filepath.Join(directory, "setting.json"),
		ToolDefinitionPaths:   []string{second},
		ExtensionRequestDraft: &settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if listed := catalog.Definitions(); len(listed) != 1 || listed[0].File != second {
		t.Fatalf("catalog definitions = %+v, want File %q", listed, second)
	}
}
