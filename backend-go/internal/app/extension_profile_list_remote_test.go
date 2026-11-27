package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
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
		NativeLoadTool:       &sessionfs.NativeLoadToolSettings{ToolsetLazy: []string{"profile_list"}, SummaryBytes: 256, LoadMax: 16},
		RemotesDir:           dir,
		RemoteKeys:           map[string]sessionfs.RemoteKey{"peer": {Name: "peer-key", File: keyFile}},
	}
	set := tools.NewLazySet(config.NativeLoadTool.ToolsetLazy, 256, nil)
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
	if listing := call("load_tool", map[string]any{}); !strings.Contains(listing, "profile_list — List a session's profiles") {
		t.Fatalf("load_tool does not list the lazy tool:\n%s", listing)
	}
	if listing := call("load_tool", map[string]any{"filter": []any{"profile_*"}}); !strings.Contains(listing, "profile_list") {
		t.Fatalf("load_tool filter does not keep the lazy tool:\n%s", listing)
	}
	if described := call("load_tool", map[string]any{"name": []any{"profile_list"}}); !strings.Contains(described, "remote:<binding>/<session>") || !strings.Contains(described, `"filter"`) {
		t.Fatalf("load_tool does not describe the lazy tool with its forms and schema:\n%s", described)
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

// profileListCatalogCaller is a call of a tool of a catalog as the run of owner makes it; the
// output must carry no secret and no file path of either machine.
func profileListCatalogCaller(t *testing.T, catalog *tools.Catalog, owner string, leaks ...string) func(name string, arguments any) string {
	t.Helper()
	execution := tools.ExecutionContext{SessionKey: owner}
	return func(name string, arguments any) string {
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
		for _, leak := range append(leaks, "messages.jsonl") {
			if strings.Contains(item.Output, leak) {
				t.Fatalf("%s %v leaks %q:\n%s", name, arguments, leak, item.Output)
			}
		}
		return item.Output
	}
}

func profileListSampleDefinition(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "sample", "tools", "extension", "profile_list.json"))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// An eager profile_list built by the catalog over the real messenger lists the caller's own
// session, a session of its workspace, one of another workspace and a filtered list, each profile
// with the status the registry holds: running, done, or null when none is tracked.
func TestEagerProfileListReportsStatusesOfLocalSessionsThroughTheCatalog(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{aReviewer: true})
	w.service.resolver.SetRunStatus(func(reference, profile string) string {
		switch reference + "\x00" + profile {
		case "b:s1\x00dev/base":
			return "running"
		case "b:s1\x00review/reviewer":
			return "completed"
		case "a:s1\x00dev/base":
			return "failed"
		}
		return ""
	})
	w.service.resolver.SetRunActive(func(string, string) bool { return false })
	config := sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		Profile:              "dev/base",
		Profiles:             []string{"dev/base"},
		ToolDefinitionPaths:  []string{profileListSampleDefinition(t)},
		ExtensionProfileList: &sessionfs.ExtensionProfileListSettings{},
	}
	catalog, err := native.BuildCatalogWith(config, native.CatalogDeps{Messenger: w.messenger()})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	call := profileListCatalogCaller(t, catalog, ownerA, w.a, w.b)
	for _, c := range []struct {
		name      string
		arguments map[string]any
		want      []string
		notWant   []string
	}{
		{"own session", map[string]any{}, []string{`"dev/base" | status: "failed"`, `"review/reviewer" | status: null`, `workspace: "a"`}, []string{"running"}},
		{"a session of the workspace", map[string]any{"session": "s1"}, []string{`session: "s1"`, `workspace: "a"`, `"dev/base" | status: "failed"`}, nil},
		{"a session of another workspace", map[string]any{"session": "b/s1"}, []string{`workspace: "b"`, `"dev/base" | status: "running"`, `"review/reviewer" | status: "done"`}, nil},
		{"a filter on the status", map[string]any{"session": "b/s1", "filter": []any{"done"}}, []string{`"review/reviewer" | status: "done"`}, []string{`"dev/base"`}},
		{"a filter on null", map[string]any{"filter": []any{"null"}}, []string{`"review/reviewer" | status: null`}, []string{`"dev/base"`}},
		{"an unknown key", map[string]any{"session": "b/s1", "limit": 3}, []string{"ignored", "limit", `"dev/base" | status: "running"`}, nil},
	} {
		out := call("profile_list", c.arguments)
		for _, want := range c.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in:\n%s", c.name, want, out)
			}
		}
		for _, not := range c.notWant {
			if strings.Contains(out, not) {
				t.Errorf("%s: has %q in:\n%s", c.name, not, out)
			}
		}
	}
	for session, class := range map[string]string{"ghost": "session_not_found", "c/s1": "session_not_found", "local:b/s1": "invalid_session"} {
		if out := call("profile_list", map[string]any{"session": session}); !strings.Contains(out, class) {
			t.Errorf("session %q, want %s:\n%s", session, class, out)
		}
	}
	// A remote: session needs a remote key; this session has none.
	if out := call("profile_list", map[string]any{"session": "remote:peer:b/s1"}); !strings.Contains(out, "remote_disabled") {
		t.Errorf("remote:peer:b/s1 with no remote key:\n%s", out)
	}
}

// profileListBindings writes a binding and its key for each (name, workspace, token, extra) and
// returns the directory of the bindings and the keys by binding.
func profileListBindings(t *testing.T, url string, rows [][4]string) (string, map[string]sessionfs.RemoteKey) {
	t.Helper()
	dir, keys := t.TempDir(), t.TempDir()
	set := map[string]sessionfs.RemoteKey{}
	for _, row := range rows {
		name, workspace, token, extra := row[0], row[1], row[2], row[3]
		binding := fmt.Sprintf(`{"kind":"remote","remote":{"url":%q,"workspace":%q,"timeout_ms":5000,"poll_ms":300,"lost_after_ms":1500,"retries":1%s}}`, url, workspace, extra)
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(binding), 0o600); err != nil {
			t.Fatal(err)
		}
		keyFile := filepath.Join(keys, name+"-key.json")
		if err := os.WriteFile(keyFile, []byte(`{"kind":"remote_key","binding":"`+name+`","token":"`+token+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		set[name] = sessionfs.RemoteKey{Name: name + "-key", File: keyFile}
	}
	return dir, set
}

// profile_list reads a real remote server over HTTP with a token whose only action is profile: the
// profiles come with the statuses the server's registry holds (running, done, null; the status of
// a profile the token may not see is not sent), the binding's workspace decides which workspace
// is read, a binding's profiles globs withhold the profiles they do not name, and a token without
// the profile action is refused. The remote: form has no workspace of its own.
func TestProfileListReadsStatusesFromARemoteServerOverHTTP(t *testing.T) {
	const statusOnly = "statusonly_0123456789abcdef0123456789abcd"
	profileGrant := `"profiles":["*/*/*"],"actions":["profile"]`
	w := startRemoteWorkspaces(t, tokenTable(
		workspaceRow("peer", e2eToken, "a", profileGrant),
		workspaceRow("peerb", rowBSecret, "b", profileGrant),
		workspaceRow("narrow", statusOnly, "a", `"profiles":["*/*/*"],"actions":["status"]`),
	))
	for _, workspace := range []string{w.a, w.b} {
		for _, profile := range []string{"review/reviewer", "dev/extra"} {
			writeWorkspaceTestFile(t, filepath.Join(workspace, ".jad", "profiles", filepath.FromSlash(profile)+".json"), `{"models":["openai/default"],"model_default":"openai/default"}`)
		}
	}
	w.service.resolver.SetRunStatus(func(reference, profile string) string {
		switch reference + "\x00" + profile {
		case "a:s1\x00dev/base":
			return "running"
		case "a:s1\x00review/reviewer":
			return "completed"
		case "b:s1\x00dev/base":
			return "failed"
		case "b:s1\x00dev/extra":
			return "aborted"
		}
		return ""
	})
	w.service.resolver.SetRunActive(func(string, string) bool { return false })

	// The wire first: the statuses are those of the profiles the token sees, untracked ones are left out.
	status, body := w.call(t, "GET", remoteapi.Prefix+"/profiles?session=a:s1", e2eToken, nil)
	statuses, _ := body["statuses"].(map[string]any)
	if status != http.StatusOK || statuses["dev/base"] != "running" || statuses["review/reviewer"] != "done" || len(statuses) != 2 {
		t.Fatalf("profiles over HTTP: %d %v", status, body)
	}
	if status, body := w.call(t, "GET", remoteapi.Prefix+"/profiles?session=a:s1", statusOnly, nil); status != http.StatusForbidden {
		t.Fatalf("a token without the profile action: %d %v", status, body)
	}

	dir, keys := profileListBindings(t, w.url, [][4]string{
		{"peer", "a", e2eToken, ""},
		{"peerb", "b", rowBSecret, ""},
		{"narrow", "a", statusOnly, ""},
		{"globbed", "a", e2eToken, `,"profiles":["dev/*"]`},
	})
	local := newLayoutFixture(t)
	hub := remote.NewHub(nil)
	t.Cleanup(hub.Close)
	reference, err := local.service.resolver.CanonicalSessionReference("local:demo")
	if err != nil {
		t.Fatal(err)
	}
	config := sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		Profile:              "dev/coder",
		Profiles:             []string{"dev/coder"},
		ToolDefinitionPaths:  []string{profileListSampleDefinition(t)},
		ExtensionProfileList: &sessionfs.ExtensionProfileListSettings{},
		RemotesDir:           dir,
		RemoteKeys:           keys,
	}
	catalog, err := native.BuildCatalogWith(config, native.CatalogDeps{Messenger: remoteClientMessenger{profileMessenger: profileMessenger{resolver: local.service.resolver}, hub: hub}})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	call := profileListCatalogCaller(t, catalog, sessionKey(reference, "dev/coder"), e2eToken, rowBSecret, statusOnly, w.a, w.b, w.url)
	list := func(arguments map[string]any) string {
		t.Helper()
		return call("profile_list", arguments)
	}
	out := list(map[string]any{"session": "remote:peer/s1"})
	for _, want := range []string{`session: "s1"`, `remote: "peer"`, `"dev/base" | status: "running"`, `"review/reviewer" | status: "done"`, `"dev/extra" | status: null`} {
		if !strings.Contains(out, want) {
			t.Errorf("remote:peer/s1 lacks %q:\n%s", want, out)
		}
	}
	// A binding of the other workspace reads that workspace's session and its statuses.
	out = list(map[string]any{"session": "remote:peerb/s1"})
	for _, want := range []string{`remote: "peerb"`, `"dev/base" | status: "failed"`, `"dev/extra" | status: "stopped"`, `"review/reviewer" | status: null`} {
		if !strings.Contains(out, want) {
			t.Errorf("remote:peerb/s1 lacks %q:\n%s", want, out)
		}
	}
	if out := list(map[string]any{"session": "remote:peerb/only-b"}); !strings.Contains(out, `"dev/base"`) {
		t.Errorf("a session only workspace b holds:\n%s", out)
	}
	if out := list(map[string]any{"session": "remote:peer/only-b"}); !strings.Contains(out, "remote_no_session") {
		t.Errorf("a session the binding's workspace does not hold:\n%s", out)
	}
	// A filter over the peer's statuses.
	if out := list(map[string]any{"session": "remote:peer/s1", "filter": []any{"running", "done"}}); !strings.Contains(out, `"dev/base"`) || !strings.Contains(out, `"review/reviewer"`) || strings.Contains(out, `"dev/extra"`) {
		t.Errorf("a status filter:\n%s", out)
	}
	// The binding's profiles globs keep the profiles they name, with their statuses.
	out = list(map[string]any{"session": "remote:globbed/s1"})
	if !strings.Contains(out, `"dev/base" | status: "running"`) || !strings.Contains(out, `"dev/extra"`) || strings.Contains(out, "review/reviewer") {
		t.Errorf("the globbed binding:\n%s", out)
	}
	// A token that may not list profiles is refused by the peer; no token or path comes back.
	if out := list(map[string]any{"session": "remote:narrow/s1"}); !strings.Contains(out, "remote_forbidden") {
		t.Errorf("the status-only token:\n%s", out)
	}
	// The workspace is the binding's: a remote: address has no workspace of its own.
	for session, class := range map[string]string{"remote:peer:b/s1": "unknown_remote", "remote:peer/b:s1": "invalid_session", "remote:peer/b/s1": "invalid_session"} {
		if out := list(map[string]any{"session": session}); !strings.Contains(out, class) {
			t.Errorf("%s, want %s:\n%s", session, class, out)
		}
	}
}
