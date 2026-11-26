package sessionfs

import (
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// The catalog layout has no "tools" node: the toolset file holds `native` and `mcp`
// directly, and its other keys are refused when the file is read.
func TestLoadSessionConfigMatchesToolNamespaceValidation(t *testing.T) {
	for _, test := range []struct {
		name    string
		toolset string
		wantErr string
	}{
		{name: "native null defaults to an empty object", toolset: `{"native":null}`},
		{name: "mcp null is refused, unlike the legacy tools.mcp", toolset: `{"mcp":null}`, wantErr: "mcp must be an object"},
		{name: "unknown toolset key", toolset: `{"mcp_servers":[]}`, wantErr: `unknown field "mcp_servers"`},
		{name: "unknown native tool with suggestion", toolset: `{"native":{"subagnt":{}}}`, wantErr: "tools.native.subagnt is not supported; did you mean subagent?"},
		{name: "old memory key is refused with the rename", toolset: `{"native":{"memory":{}}}`, wantErr: "tools.native.memory was removed; memory was renamed to records; move the settings to tools.extension.records and use the name records in tool lists; delete the key"},
		{name: "mcp node must be an object", toolset: `{"mcp":[]}`, wantErr: "mcp"},
		{name: "native node must be an object", toolset: `{"native":[]}`, wantErr: "native"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadLayoutConfig(t, layouttest.Spec{ToolsetRaw: test.toolset})
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("LoadSessionConfig() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("LoadSessionConfig() error = %v, want substring %q", err, test.wantErr)
			}
		})
	}
}

func TestNormalizeMCPServersNullDenyToolsUsesDefault(t *testing.T) {
	servers, err := normalizeMCPServers([]byte(`[{"id":"fixture","config_path":"server.json","enabled":true,"deny_tools":null}]`), "/workspace", "/session/setting.json")
	if err != nil {
		t.Fatalf("normalizeMCPServers() error = %v", err)
	}
	if len(servers) != 1 || !servers[0].Enabled || servers[0].DenyTools == nil || len(servers[0].DenyTools) != 0 {
		t.Fatalf("normalized MCP server = %#v, want enabled server with empty deny list", servers)
	}
}

func TestUnsupportedToolKeyWithoutSuggestion(t *testing.T) {
	candidates := []string{"records", "shell"}
	for _, key := range []string{"", "x"} {
		err := unsupportedToolKey("tools.native", key, candidates, "")
		if err == nil || strings.Contains(err.Error(), "did you mean") {
			t.Fatalf("key %q: error = %v, want no suggestion", key, err)
		}
	}
}
