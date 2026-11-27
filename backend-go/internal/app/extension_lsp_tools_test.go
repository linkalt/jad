package app

import (
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

func TestExtensionLSPLazyDenialConfiguration(t *testing.T) {
	// Build real definitions: an absent server or manifest must not explain the refusal.
	config := sessionfs.SessionConfig{SettingPath: "setting.json", Profile: "dev/coder",
		ToolDefinitionPaths: []string{filepath.Join("..", "..", "..", "sample", "tools", "extension", "lsp.json"), filepath.Join("..", "..", "..", "sample", "tools", "native", "load_tool.json")},
		ExtensionLSP:        &sessionfs.NativeLSPSettings{Servers: []sessionfs.NativeLSPServer{{Name: "fake", Command: []string{"env"}, Extensions: []string{".fk"}, LanguageID: "fake"}}},
		NativeLoadTool:      &sessionfs.NativeLoadToolSettings{ToolsetLazy: []string{"lsp"}, ToolsetLazySources: map[string]string{"lsp": "extra/lsp"}, SummaryBytes: 256, LoadMax: 16}}
	for _, tc := range []struct {
		name string
		deny []string
		lazy bool
		want string
	}{
		{"visible", nil, true, ""},
		{"denied LSP", []string{"lsp"}, true, `tools.native.load_tool.toolset lists toolset "extra/lsp", whose derived lazy entry "lsp"`},
		{"denied runner", []string{"load_tool"}, true, `tools hides "load_tool"`},
		{"eager denial", []string{"lsp"}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config
			load := *config.NativeLoadTool
			if !tc.lazy {
				load.ToolsetLazy = nil
			}
			cfg.NativeLoadTool = &load
			cfg.ProfileTools = sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"lsp", "load_tool"}, Deny: tc.deny}
			catalog, err := native.BuildCatalogWith(cfg, native.CatalogDeps{Lazy: openLazySet(cfg)})
			if err != nil {
				t.Fatal(err)
			}
			exposed, _, err := applyProfileTools(cfg, catalog)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if exposed.Has("lsp") == (len(tc.deny) > 0) {
				t.Fatal("LSP deny did not override allow/lazy exposure")
			}
		})
	}
}
