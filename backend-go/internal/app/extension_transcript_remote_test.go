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

// A remote: read through the lazy extension forms of transcript and transcripts, built by the catalog
// (BuildCatalogWith) from the session's remotes folder and remote keys: load_tool run lists and reads the
// peer's transcript, and neither the token nor a file path comes back.
func TestLazyExtensionTranscriptReadsARemoteThroughTheCatalog(t *testing.T) {
	server, _ := e2eServer(t)
	file := writeRemoteTranscript(t, server, "dev/coder", remoteTranscriptJSONL)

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
	for _, name := range []string{"extension/profile_transcript.json", "extension/transcripts.json", "native/load_tool.json"} {
		path, err := filepath.Abs(filepath.Join("..", "..", "..", "sample", "tools", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		definitionPaths = append(definitionPaths, path)
	}
	transcript, transcripts := transcriptSettings(true, "peer"), transcriptsSettings(true, "peer")
	config := sessionfs.SessionConfig{
		SettingPath:                filepath.Join(t.TempDir(), "setting.json"),
		Profile:                    "dev/coder",
		Profiles:                   []string{"dev/coder"},
		ToolDefinitionPaths:        definitionPaths,
		ExtensionProfileTranscript: &transcript,
		ExtensionTranscripts:       &transcripts,
		NativeLoadTool:             &sessionfs.NativeLoadToolSettings{Lazy: []string{"profile_transcript", "transcripts"}, SummaryBytes: 256, LoadMax: 16},
		RemotesDir:                 dir,
		RemoteKeys:                 map[string]sessionfs.RemoteKey{"peer": {Name: "peer-key", File: keyFile}},
	}
	set := tools.NewLazySet(config.NativeLoadTool.Lazy, 256, nil)
	catalog, err := native.BuildCatalogWith(config, native.CatalogDeps{Messenger: remoteClientMessenger{profileMessenger: profileMessenger{resolver: local.service.resolver}, hub: hub}, Lazy: set})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	run := func(name string, arguments map[string]any) string {
		t.Helper()
		encoded, _ := json.Marshal(map[string]any{"run": name, "arguments": arguments})
		call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call", "name": "load_tool", "arguments": string(encoded)})
		raw, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{SessionKey: sessionKey(reference, "dev/coder")})
		if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{e2eToken, file, "messages.jsonl", keyFile} {
			if strings.Contains(item.Output, leak) {
				t.Fatalf("%s %v leaks %q:\n%s", name, arguments, leak, item.Output)
			}
		}
		return item.Output
	}
	listed := run("transcripts", map[string]any{"path": "remote:peer/demo/dev/coder"})
	if !strings.HasPrefix(listed, "{}\n") || strings.Contains(listed, `"error"`) {
		t.Fatalf("remote listing:\n%s", listed)
	}
	read := run("profile_transcript", map[string]any{"profile": "remote:peer/demo/dev/coder"})
	if !strings.Contains(read, "forty-two") {
		t.Fatalf("remote read:\n%s", read)
	}
	if detail := run("profile_transcript", map[string]any{"profile": "remote:peer/demo/dev/coder", "get_part": []any{"1.2"}}); !strings.Contains(detail, "the answer is forty-two") {
		t.Fatalf("remote detail:\n%s", detail)
	}
}
