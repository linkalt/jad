package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// callLSPFormat runs lsp through a catalog in the given result format and returns the rendered
// output and the call's ToolMeta.
func callLSPFormat(t *testing.T, settings sessionfs.NativeLSPSettings, root string, format tools.ResultFormat, arguments map[string]any) (string, tools.ToolMeta) {
	t.Helper()
	tool, err := NewLSPTool(settings)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		t.Fatal(err)
	}
	raw, meta, err := catalog.WithResultFormat(format).ExecuteFunctionCallWithMeta(context.Background(),
		json.RawMessage(`{"type":"function_call","call_id":"call_1","name":"lsp","arguments":`+quoteJSON(string(encoded))+`}`),
		tools.ExecutionContext{CallID: "call_1", WorkspaceRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	if meta == nil {
		t.Fatal("no ToolMeta")
	}
	return item.Output, *meta
}

func TestLSPUsesExecuteResultOnly(t *testing.T) {
	tool, err := NewLSPTool(fakeLSPSettings(t))
	if err != nil {
		t.Fatal(err)
	}
	if tool.Execute != nil || tool.ExecuteResult == nil || tool.ExecuteOutput != nil {
		t.Fatalf("lsp must use ExecuteResult only: %v %v %v", tool.Execute != nil, tool.ExecuteResult != nil, tool.ExecuteOutput != nil)
	}
}

func TestLSPResultV1AndV2(t *testing.T) {
	t.Cleanup(ShutdownLanguageServers)
	root := t.TempDir()
	settings := fakeLSPSettings(t)
	write := func(name, text string) { _ = os.WriteFile(filepath.Join(root, name), []byte(text), 0o644) }
	write("main.fk", "var é𝒳 = target\nok BAD here\nline three\nfour\nfive\n")
	write("a.fk", "one\nCRASH\n")
	write("q.fk", "SILENT\n")
	write("a.txt", "x")
	_ = os.Mkdir(filepath.Join(root, "d.fk"), 0o755)
	outside := filepath.Join(t.TempDir(), "b.fk")

	ok := func(meta tools.ToolMeta) {
		t.Helper()
		if !meta.OK || meta.Status != tools.StatusOK || meta.V != 1 {
			t.Errorf("meta = %+v, want ok", meta)
		}
	}
	failed := func(meta tools.ToolMeta, code string, status tools.Status) {
		t.Helper()
		if meta.OK || meta.Code != code || meta.Status != status {
			t.Errorf("meta = %+v, want %s/%s", meta, code, status)
		}
	}

	// Success, not cut: v1 keeps the envelope; v2 is the head {} and the body only.
	args := map[string]any{"action": "symbols", "path": "main.fk"}
	v1, meta := callLSPFormat(t, settings, root, tools.ResultFormatV1, args)
	wantAll(t, v1, "server: fake", "action: symbols", "path: main.fk", "results: 2")
	ok(meta)
	v2, meta := callLSPFormat(t, settings, root, tools.ResultFormatV2, args)
	if !strings.HasPrefix(v2, "{}\n") || strings.Contains(v2, "results") || strings.Contains(v2, "main.fk\n") || strings.Contains(v2, "server") {
		t.Errorf("v2 symbols = %q", v2)
	}
	wantAll(t, v2, "struct Server struct  1:6\n  method Start  2:2\n")
	ok(meta)

	// Cut: v1 says which setting; v2 only {"cut":true}.
	args = map[string]any{"action": "references", "path": "main.fk", "line": 1, "column": 1}
	v1, _ = callLSPFormat(t, settings, root, tools.ResultFormatV1, args)
	wantAll(t, v1, "results: 5", "truncated: only the first results are shown (setting: tools.extension.lsp.max_results)")
	v2, meta = callLSPFormat(t, settings, root, tools.ResultFormatV2, args)
	if !strings.HasPrefix(v2, "{\"cut\":true}\n") || strings.Contains(v2, "max_results") || strings.Contains(v2, "results:") || strings.Contains(v2, "main.fk:4:1") {
		t.Errorf("v2 references = %q", v2)
	}
	wantAll(t, v2, "main.fk:3:1  line three")
	ok(meta)

	// Diagnostics: the wait note is v1 only.
	quick := settings
	quick.DiagnosticsWaitMs = 200
	args = map[string]any{"action": "diagnostics", "path": "q.fk"}
	v1, _ = callLSPFormat(t, quick, root, tools.ResultFormatV1, args)
	wantAll(t, v1, "0 diagnostics", "diagnostics_wait_ms")
	v2, meta = callLSPFormat(t, quick, root, tools.ResultFormatV2, args)
	if v2 != "{}\n" {
		t.Errorf("v2 empty diagnostics = %q", v2)
	}
	ok(meta)
	v2, _ = callLSPFormat(t, settings, root, tools.ResultFormatV2, map[string]any{"action": "diagnostics", "path": "main.fk"})
	if v2 != "{}\nmain.fk:2:4: error: bad thing v1 [fake F1]\n" {
		t.Errorf("v2 diagnostics = %q", v2)
	}

	// Errors.
	v1, meta = callLSPFormat(t, settings, root, tools.ResultFormatV1, map[string]any{"action": "symbols", "path": "a.txt"})
	wantAll(t, v1, "error_code: no_language_server", "tools.extension.lsp.servers", "path: a.txt")
	v2, _ = callLSPFormat(t, settings, root, tools.ResultFormatV2, map[string]any{"action": "symbols", "path": "a.txt"})
	if v2 != "{\"error\":\"no_language_server\",\"msg\":\"No language server is configured for this file\",\"fix\":{\"configured_extensions\":[\".fk\"]}}\n" {
		t.Errorf("v2 no_language_server = %q", v2)
	}
	failed(meta, "no_language_server", tools.StatusError)

	v2, meta = callLSPFormat(t, settings, root, tools.ResultFormatV2, map[string]any{"action": "symbols", "path": "d.fk"})
	if v2 != "{\"error\":\"not_a_file\",\"path\":\"d.fk\"}\n" {
		t.Errorf("v2 not_a_file = %q", v2)
	}
	failed(meta, "not_a_file", tools.StatusError)

	small := settings
	small.MaxFileBytes = 1
	v1, _ = callLSPFormat(t, small, root, tools.ResultFormatV1, map[string]any{"action": "symbols", "path": "a.fk"})
	wantAll(t, v1, "error_code: size_limit", "tools.extension.lsp.max_file_bytes", "path: a.fk")
	v2, meta = callLSPFormat(t, small, root, tools.ResultFormatV2, map[string]any{"action": "symbols", "path": "a.fk"})
	if v2 != "{\"error\":\"size_limit\",\"bytes\":10,\"max_bytes\":1}\n" {
		t.Errorf("v2 size_limit = %q", v2)
	}
	failed(meta, "size_limit", tools.StatusBlocked)

	for name, test := range map[string]struct {
		arguments map[string]any
		code      string
		v2        string
	}{
		"no position":      {map[string]any{"action": "definition", "path": "a.fk"}, "position_required", "{\"error\":\"position_required\",\"msg\":\"definition needs line and column or symbol\"}\n"},
		"no column":        {map[string]any{"action": "definition", "path": "a.fk", "line": 1}, "position_required", "{\"error\":\"position_required\",\"msg\":\"definition needs column or symbol\"}\n"},
		"line too far":     {map[string]any{"action": "hover", "path": "a.fk", "line": 9, "column": 1}, "line_out_of_range", "{\"error\":\"line_out_of_range\",\"msg\":\"The file has 3 lines\"}\n"},
		"symbol not there": {map[string]any{"action": "hover", "path": "a.fk", "line": 1, "symbol": "two"}, "symbol_not_on_line", "{\"error\":\"symbol_not_on_line\",\"msg\":\"\\\"two\\\" is not on line 1: one\"}\n"},
		"column too far":   {map[string]any{"action": "hover", "path": "a.fk", "line": 1, "column": 9}, "column_out_of_range", "{\"error\":\"column_out_of_range\",\"msg\":\"Line 1 has 3 characters\"}\n"},
		"outside":          {map[string]any{"action": "symbols", "path": outside}, "path_outside_workspace", ""},
	} {
		v1, _ := callLSPFormat(t, settings, root, tools.ResultFormatV1, test.arguments)
		wantAll(t, v1, "error_code: "+test.code)
		v2, meta := callLSPFormat(t, settings, root, tools.ResultFormatV2, test.arguments)
		if test.v2 != "" && v2 != test.v2 {
			t.Errorf("%s: v2 = %q, want %q", name, v2, test.v2)
		}
		if !strings.Contains(v2, `"error":"`+test.code+`"`) {
			t.Errorf("%s: v2 = %q", name, v2)
		}
		if meta.OK || meta.Code != test.code || meta.Status != tools.StatusInvalidInput && test.code != "path_outside_workspace" {
			t.Errorf("%s: meta = %+v", name, meta)
		}
	}
	// H11: v2 gives the exact requested path; v1 the safe one.
	v1, _ = callLSPFormat(t, settings, root, tools.ResultFormatV1, map[string]any{"action": "symbols", "path": outside})
	v2, _ = callLSPFormat(t, settings, root, tools.ResultFormatV2, map[string]any{"action": "symbols", "path": outside})
	if !strings.Contains(v2, `"path":`+quoteJSON(outside)) {
		t.Errorf("v2 outside lost the requested path: %q", v2)
	}
	if strings.Contains(v1, outside) {
		t.Errorf("v1 outside echoed the full path: %q", v1)
	}

	// A server that dies: retry in v2.
	v1, meta = callLSPFormat(t, settings, root, tools.ResultFormatV1, map[string]any{"action": "hover", "path": "a.fk", "line": 2, "column": 1})
	wantAll(t, v1, "error_code: server_error", "fake crashed on purpose", "server: fake")
	failed(meta, "server_error", tools.StatusError)
	_ = os.WriteFile(filepath.Join(root, "a.fk"), []byte("one\nCRASH\n"), 0o644)
	v2, _ = callLSPFormat(t, settings, root, tools.ResultFormatV2, map[string]any{"action": "hover", "path": "a.fk", "line": 2, "column": 1})
	wantAll(t, v2, `"error":"server_error"`, `"retry":true`, "fake crashed on purpose")
	if strings.Contains(v2, "system_error") {
		t.Errorf("v2 server_error echoes v1 keys: %q", v2)
	}

	// A server that cannot start.
	missing := settings
	missing.Servers = []sessionfs.NativeLSPServer{{Name: "gone", Command: []string{"jad-no-such-language-server"}, Extensions: []string{".fk"}, LanguageID: "x"}}
	v1, _ = callLSPFormat(t, missing, root, tools.ResultFormatV1, map[string]any{"action": "symbols", "path": "main.fk"})
	wantAll(t, v1, "error_code: server_unavailable", "system_error:", "server: gone")
	v2, meta = callLSPFormat(t, missing, root, tools.ResultFormatV2, map[string]any{"action": "symbols", "path": "main.fk"})
	wantAll(t, v2, `"error":"server_unavailable"`, "gone: ", "jad-no-such-language-server")
	failed(meta, "server_unavailable", tools.StatusError)
}
