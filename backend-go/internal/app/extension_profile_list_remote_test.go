package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// profile_list built by the catalog (BuildCatalogWith) with the real messenger and a real remote
// API: a direct call of the lazy tool is refused, load_tool run lists the local session's profiles
// and the remote peer's, a key the tool does not take is named as ignored, and neither the token
// nor a file path comes back.
func TestLazyProfileListRunsLocallyAndRemotelyThroughTheCatalog(t *testing.T) {
	server, _ := e2eServer(t)
	writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)

	local := newLayoutFixture(t)
	dir, keys := t.TempDir(), t.TempDir()
	binding := fmt.Sprintf(`{"kind":"remote","remote":{"url":%q,"workspace":"local","timeout_ms":5000,"poll_ms":300,"lost_after_ms":1500,"retries":1}}`, server.url)
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(binding), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(keys, "peer-key.json")
	if err := os.WriteFile(keyFile, []byte(`{"kind":"remote_key","binding":"peer","token":"`+e2eToken+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := remote.NewHub(nil)
	t.Cleanup(hub.Close)
	reference, err := local.service.resolver.CanonicalSessionReference("local:demo")
	if err != nil {
		t.Fatal(err)
	}
	var definitionPaths []string
	for _, name := range []string{"extension/profile_list.json", "native/load_tool.json"} {
		path, err := filepath.Abs(filepath.Join("..", "..", "..", "sample", "tools", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		definitionPaths = append(definitionPaths, path)
	}
	config := sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		Profile:              "dev/coder",
		Profiles:             []string{"dev/coder"},
		ToolDefinitionPaths:  definitionPaths,
		ExtensionProfileList: &sessionfs.ExtensionProfileListSettings{},
		NativeLoadTool:       &sessionfs.NativeLoadToolSettings{Lazy: []string{"profile_list"}, SummaryBytes: 256, LoadMax: 16},
		RemotesDir:           dir,
		RemoteKeys:           map[string]sessionfs.RemoteKey{"peer": {Name: "peer-key", File: keyFile}},
	}
	set := tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil)
	catalog, err := native.BuildCatalogWith(config, native.CatalogDeps{Messenger: remoteClientMessenger{profileMessenger: profileMessenger{resolver: local.service.resolver}, hub: hub}, Lazy: set})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	execution := tools.ExecutionContext{SessionKey: sessionKey(reference, "dev/coder")}
	call := func(name string, arguments any) string {
		t.Helper()
		encoded, _ := json.Marshal(arguments)
		raw, err := catalog.ExecuteFunctionCall(context.Background(), mustJSON(t, map[string]string{"type": "function_call", "call_id": "call", "name": name, "arguments": string(encoded)}), execution)
		if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{e2eToken, keyFile, "messages.jsonl"} {
			if strings.Contains(item.Output, leak) {
				t.Fatalf("%s %v leaks %q:\n%s", name, arguments, leak, item.Output)
			}
		}
		return item.Output
	}
	run := func(arguments map[string]any) string {
		t.Helper()
		return call("load_tool", map[string]any{"run": "profile_list", "arguments": arguments})
	}
	if direct := call("profile_list", map[string]any{}); !strings.Contains(direct, "lazy_tool_not_loaded") {
		t.Fatalf("a direct call of the lazy tool:\n%s", direct)
	}
	if own := run(map[string]any{}); !strings.Contains(own, "dev/coder") {
		t.Fatalf("own session:\n%s", own)
	}
	if extra := run(map[string]any{"limit": 3}); !strings.Contains(extra, "ignored") || !strings.Contains(extra, "limit") || !strings.Contains(extra, "dev/coder") {
		t.Fatalf("an unknown key:\n%s", extra)
	}
	if filtered := run(map[string]any{"filter": []any{"nothing*"}}); strings.Contains(filtered, "dev/coder") {
		t.Fatalf("a filter that matches nothing:\n%s", filtered)
	}
	if remoteList := run(map[string]any{"session": "remote:peer/demo"}); !strings.Contains(remoteList, "dev/coder") || !strings.Contains(remoteList, "peer") {
		t.Fatalf("remote session:\n%s", remoteList)
	}
}
