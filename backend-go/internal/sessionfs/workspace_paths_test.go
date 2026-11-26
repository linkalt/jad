package sessionfs

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

// A relative path in a workspace file resolves from W/.jad and one in a global file from G
// (decider ruling on phase 1a): two workspaces that both name env_file ".env" read their own
// file, never G/.env, and a global toolset still reads its own paths from G.
func TestWorkspacePathsResolveFromTheFolderOfTheirFile(t *testing.T) {
	f := newWSFixture(t)
	a := f.workspace(t, "a", `{}`)
	b := f.workspace(t, "b", `{}`)
	f.globalJSON(t, `{"workspaces":[{"id":"a","path":"`+a+`"},{"id":"b","path":"`+b+`"}],"libraries":{"tool_definition_paths":["defs"]},"defaults":{"session_files":{"paths":{"deny":["gfiles"]}}}}`)
	wsPut(t, filepath.Join(f.global, ".env"), "FROM=global\n")
	wsPut(t, filepath.Join(f.global, "g.env"), "FROM=global-toolset\n")
	wsPut(t, filepath.Join(f.global, "tools", "dev", "shell.json"), `{"native":{"exec":{"paths":{"deny":["gdeny"]}}}}`)
	wsPut(t, filepath.Join(f.global, "tools", "dev", "own.json"), `{"native":{"exec":{"env_file":"g.env"}}}`)
	for _, dir := range []string{a, b} {
		wsPut(t, filepath.Join(dir, ".jad", ".env"), "FROM="+filepath.Base(dir)+"\n")
		wsPut(t, filepath.Join(dir, ".jad", "w.env"), "FROM=workspace-toolset\n")
		wsPut(t, filepath.Join(dir, ".jad", "tools", "ws", "shell.json"), `{"native":{"exec":{"env_file":"w.env","paths":{"deny":["wdeny"]}}}}`)
		wsPut(t, filepath.Join(dir, ".jad", "profiles", "dev", "env.json"), `{"models":["openai/default"],"toolset":["dev/shell"],"settings":{"env_file":".env","hooks":{"env_file":".env"}}}`)
		wsPut(t, filepath.Join(dir, ".jad", "profiles", "dev", "global.json"), `{"models":["openai/default"],"toolset":["dev/own"]}`)
		wsPut(t, filepath.Join(dir, ".jad", "profiles", "dev", "ws.json"), `{"models":["openai/default"],"toolset":["ws/shell"]}`)
	}
	config := wsMustLoad(t, f, a)
	for _, dir := range []string{a, b} {
		id := filepath.Base(dir)
		session, err := wsSession(t, config, id+":s1", "dev/env")
		if err != nil {
			t.Fatal(err)
		}
		own := filepath.Join(dir, ".jad", ".env")
		if session.NativeExec == nil || session.NativeExec.Child.EnvFile != own || session.NativeExec.Child.Env["FROM"] != id {
			t.Fatalf("%s: exec env_file = %+v, want %s", id, session.NativeExec, own)
		}
		if session.Hooks.EnvFile != own {
			t.Fatalf("%s: hooks env_file = %s, want %s", id, session.Hooks.EnvFile, own)
		}
		if !hasDenyRule(session.NativeExec.Child.Policy, filepath.Join(f.global, "gdeny")) {
			t.Fatalf("%s: a global toolset's path rule must resolve from G: %+v", id, session.NativeExec.Child.Policy)
		}
		if !hasDenyRule(session.FilePolicy, filepath.Join(f.global, "gfiles")) {
			t.Fatalf("%s: a global default's path rule must resolve from G: %+v", id, session.FilePolicy)
		}
		if !slices.Equal(session.ToolDefinitionPaths, []string{filepath.Join(f.global, "defs")}) {
			t.Fatalf("%s: tool_definition_paths of global.json = %q, want them from G", id, session.ToolDefinitionPaths)
		}
		global, err := wsSession(t, config, id+":s1", "dev/global")
		if err != nil {
			t.Fatal(err)
		}
		if global.NativeExec.Child.EnvFile != filepath.Join(f.global, "g.env") {
			t.Fatalf("%s: a global toolset's env_file = %s", id, global.NativeExec.Child.EnvFile)
		}
		ws, err := wsSession(t, config, id+":s1", "dev/ws")
		if err != nil {
			t.Fatal(err)
		}
		if ws.NativeExec.Child.EnvFile != filepath.Join(dir, ".jad", "w.env") || !hasDenyRule(ws.NativeExec.Child.Policy, filepath.Join(dir, ".jad", "wdeny")) {
			t.Fatalf("%s: a workspace toolset must resolve from W/.jad: %s %+v", id, ws.NativeExec.Child.EnvFile, ws.NativeExec.Child.Policy)
		}
	}
}

func hasDenyRule(policy NativePathPolicy, path string) bool {
	return slices.ContainsFunc(policy.Paths, func(rule NativePathRule) bool { return rule.Action == "deny" && rule.Path == path })
}

// A narrowed sandbox keeps every sealed folder of both, and a helper folder only where the
// parent lets it stay writable too.
func TestNarrowedSandboxKeepsSealedFoldersAndOnlySharedHelpers(t *testing.T) {
	jad := "/w/.jad"
	sandbox := func(sealed, inner []string) *SandboxSettings {
		return &SandboxSettings{Tools: []string{"exec"}, Backend: SandboxBackendBwrap, Executable: "bwrap", WritablePaths: []string{"/w"}, SealedPaths: sealed, SealedInner: inner}
	}
	helper := filepath.Join(jad, "functions")
	narrowed, err := NarrowSandbox(sandbox([]string{jad}, nil), sandbox([]string{"/g"}, []string{helper, "/other/exec"}), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(narrowed.SealedPaths, []string{"/g", jad}) || !slices.Equal(narrowed.SealedInner, []string{"/other/exec"}) {
		t.Fatalf("sealed %q inner %q", narrowed.SealedPaths, narrowed.SealedInner)
	}
	narrowed, err = NarrowSandbox(sandbox([]string{jad}, []string{helper}), sandbox(nil, []string{helper}), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(narrowed.SealedInner, []string{helper}) {
		t.Fatalf("inner %q", narrowed.SealedInner)
	}
}

// The in-process readers of a workspace session get the fixed hidden paths (decider fix C).
func TestWorkspaceReadersGetTheFixedHiddenPaths(t *testing.T) {
	f := newWSFixture(t)
	a := f.workspace(t, "a", `{}`)
	b := f.workspace(t, "b", `{}`)
	f.globalJSON(t, `{"workspaces":[{"id":"a","path":"`+a+`"},{"id":"b","path":"`+b+`"}]}`)
	wsPut(t, filepath.Join(f.global, "tools", "dev", "read.json"), `{"native":{"exec":{}},"extension":{"code_context":{},"lsp":{"servers":{"go":{"command":["gopls"],"extensions":[".go"],"language_id":"go"}},"paths":{"deny":["private"]}},"transcripts":{}}}`)
	wsPut(t, filepath.Join(a, ".jad", "profiles", "dev", "reader.json"), `{"models":["openai/default"],"toolset":["dev/read"]}`)
	session, err := wsSession(t, wsMustLoad(t, f, a), "a:s1", "dev/reader")
	if err != nil {
		t.Fatal(err)
	}
	if !hasDenyRule(session.ExtensionLSP.Policy, filepath.Join(f.global, "private")) {
		t.Fatal("global LSP denial was not rebased from G")
	}
	want := []string{filepath.Join(f.global, "auth"), filepath.Join(b, ".jad"), filepath.Join(a, ".jad", "profile-own"), filepath.Join(a, ".jad", "data", "profiles")}
	shown := []string{filepath.Join(a, ".jad", "profile-own", "dev", "reader"), filepath.Join(a, ".jad", "data", "profiles", "dev", "reader")}
	for name, policy := range map[string]NativePathPolicy{"transcripts": session.ExtensionTranscripts.Policy,
		"lsp": session.ExtensionLSP.Policy, "code_context": session.ExtensionCodeContext.Policy, "exec": session.NativeExec.Child.Policy, "files": session.FilePolicy} {
		if !slices.Equal(policy.Hidden, want) || !slices.Equal(policy.HiddenExcept, shown) {
			t.Errorf("%s hidden = %q except %q, want %q except %q", name, policy.Hidden, policy.HiddenExcept, want, shown)
		}
		if !policy.Hides(filepath.Join(a, ".jad", "profile-own", "dev", "coder", "x.md")) || policy.Hides(filepath.Join(shown[0], "x.md")) ||
			policy.Hides(filepath.Join(shown[1], "notes")) || !policy.Hides(filepath.Join(a, ".jad", "data", "profiles", "dev", "readers")) {
			t.Errorf("%s hides the wrong profile folders", name)
		}
	}
}

// Q7 addition: sandbox paths are compared cleaned, without following links, so a profile that
// spells an allowed path differently is not refused, and one that climbs out of a placeholder
// still is.
func TestCeilingComparesSandboxPathsCleaned(t *testing.T) {
	for path, want := range map[string]string{
		"/a/b/": "/a/b", "/a/./b": "/a/b", "/a/c/../b": "/a/b", "{workspace}": "{workspace}", "{workspace}/": "{workspace}",
		"{workspace}/./src/": "{workspace}/src", "{workspace}/a/../b": "{workspace}/b", "{workspace}/../x": "{workspace}/../x",
		"{workspace}/../xy": "{workspace}/../xy", "{workspace}x": "{workspace}x", " /a ": "/a",
	} {
		if got := sandboxPathKey(path); got != want {
			t.Errorf("sandboxPathKey(%q) = %q, want %q", path, got, want)
		}
	}
	if missingPathFrom([]string{"{workspace}/", "/tmp/x/"}, []string{"{workspace}", "/tmp/x"}) != "" {
		t.Error("cleaned paths must be equal")
	}
	if got := missingPathFrom([]string{"{workspace}"}, []string{"{workspace}/../etc"}); got != "{workspace}/../etc" {
		t.Errorf("a climbing path must differ: %q", got)
	}
}

func TestGlobalExtensionLSPPathsRebased(t *testing.T) {
	global := filepath.Join(t.TempDir(), "global")
	original := layoutToolsetFile{
		Native:    map[string]json.RawMessage{"lsp": json.RawMessage(`{"paths":{"deny":["native"]}}`), "exec": json.RawMessage(`{"env_file":"native.env","paths":{"deny":["exec"]}}`)},
		Extension: map[string]json.RawMessage{"lsp": json.RawMessage(`{"paths":{"allow":["relative","/absolute","{workspace}/src"],"deny":[{"path":"denied","extra":true},42]},"env_file":"untouched.env","servers":{}}`), "other": json.RawMessage(`{"paths":{"deny":["untouched"]},"env_file":"untouched.env"}`)},
		Hooks:     json.RawMessage(`{"env_file":"hook.env"}`),
	}
	before, _ := json.Marshal(original)
	got := absoluteGlobalToolsetPaths(original, global)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got.Extension["lsp"], &fields); err != nil {
		t.Fatal(err)
	}
	var paths struct {
		Allow []string          `json:"allow"`
		Deny  []json.RawMessage `json:"deny"`
	}
	if err := json.Unmarshal(fields["paths"], &paths); err != nil {
		t.Fatal(err)
	}
	// Match native normalization: policy paths do not expand workspace placeholders.
	want := []string{filepath.Join(global, "relative"), "/absolute", filepath.Join(global, "{workspace}/src")}
	if !slices.Equal(paths.Allow, want) {
		t.Fatalf("allow = %q, want %q", paths.Allow, want)
	}
	var deny map[string]any
	if err := json.Unmarshal(paths.Deny[0], &deny); err != nil {
		t.Fatal(err)
	}
	if deny["path"] != filepath.Join(global, "denied") || deny["extra"] != true || string(paths.Deny[1]) != "42" {
		t.Fatalf("deny = %s", fields["paths"])
	}
	if string(fields["env_file"]) != `"untouched.env"` || string(got.Extension["other"]) != string(original.Extension["other"]) {
		t.Fatal("unrelated extension settings changed")
	}
	if !bytes.Equal(got.Native["lsp"], original.Native["lsp"]) || !bytes.Contains(got.Native["exec"], []byte(filepath.Join(global, "native.env"))) || !bytes.Contains(got.Native["exec"], []byte(filepath.Join(global, "exec"))) || !bytes.Contains(got.Hooks, []byte(filepath.Join(global, "hook.env"))) {
		t.Fatal("native or hook rewrites missing")
	}
	after, _ := json.Marshal(original)
	if !bytes.Equal(before, after) {
		t.Fatal("input was modified")
	}
	again := absoluteGlobalToolsetPaths(got, global)
	if !bytes.Equal(again.Extension["lsp"], got.Extension["lsp"]) {
		t.Fatal("extension paths rebased twice")
	}
	got.Extension["lsp"][0] = 'X'
	if string(original.Extension["lsp"])[0] != '{' {
		t.Fatal("rewritten raw message aliases input")
	}
	delete(got.Extension, "other")
	if _, ok := original.Extension["other"]; !ok {
		t.Fatal("rewritten extension map aliases input")
	}
}

func TestGlobalExtensionLSPMalformedPathsUnchanged(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `42`, `{"paths":null}`, `{"paths":42}`, `{"paths":{"allow":null}}`, `{}`} {
		t.Run(raw, func(t *testing.T) {
			input := layoutToolsetFile{Extension: map[string]json.RawMessage{"lsp": json.RawMessage(raw)}}
			got := absoluteGlobalToolsetPaths(input, t.TempDir())
			if string(got.Extension["lsp"]) != raw {
				t.Fatalf("got %s, want unchanged %s", got.Extension["lsp"], raw)
			}
		})
	}
	if got := absoluteGlobalToolsetPaths(layoutToolsetFile{}, t.TempDir()); got.Extension != nil {
		t.Fatal("nil extension changed")
	}
}

func TestGlobalExtensionLSPArrayPathsRebased(t *testing.T) {
	input := layoutToolsetFile{Extension: map[string]json.RawMessage{"lsp": json.RawMessage(`{"paths":[{"action":"deny","path":"private"}]}`)}}
	global := t.TempDir()
	got := absoluteGlobalToolsetPaths(input, global)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got.Extension["lsp"], &fields); err != nil {
		t.Fatal(err)
	}
	policy, err := normalizeNativePathPolicy(fields["paths"], "/another/base", "paths")
	if err != nil || !hasDenyRule(policy, filepath.Join(global, "private")) {
		t.Fatalf("policy = %+v, err = %v", policy, err)
	}
}

// T-091: read_image and code_context are extension tools, and their relative path rules in a global
// toolset are still made absolute from G (they were native policyPathTools).
func TestGlobalExtensionReadImageAndCodeContextPathsRebased(t *testing.T) {
	global := filepath.Join(t.TempDir(), "global")
	for _, name := range []string{"read_image", "code_context"} {
		t.Run(name, func(t *testing.T) {
			original := layoutToolsetFile{
				Native:    map[string]json.RawMessage{name: json.RawMessage(`{"paths":{"deny":["native"]}}`)},
				Extension: map[string]json.RawMessage{name: json.RawMessage(`{"paths":{"allow":["relative","/absolute"],"deny":[{"path":"denied"}]},"max_image_bytes":1}`), "other": json.RawMessage(`{"paths":{"deny":["untouched"]}}`)},
			}
			before, _ := json.Marshal(original)
			got := absoluteGlobalToolsetPaths(original, global)
			var fields struct {
				Paths struct {
					Allow []string          `json:"allow"`
					Deny  []json.RawMessage `json:"deny"`
				} `json:"paths"`
				MaxImageBytes int `json:"max_image_bytes"`
			}
			if err := json.Unmarshal(got.Extension[name], &fields); err != nil {
				t.Fatal(err)
			}
			if want := []string{filepath.Join(global, "relative"), "/absolute"}; !slices.Equal(fields.Paths.Allow, want) {
				t.Fatalf("allow = %q, want %q", fields.Paths.Allow, want)
			}
			if want := `{"path":"` + filepath.Join(global, "denied") + `"}`; len(fields.Paths.Deny) != 1 || string(fields.Paths.Deny[0]) != want {
				t.Fatalf("deny = %s, want %s", fields.Paths.Deny, want)
			}
			if fields.MaxImageBytes != 1 || string(got.Extension["other"]) != string(original.Extension["other"]) {
				t.Fatal("unrelated extension settings changed")
			}
			// A stale native entry of the same name is no longer a path policy.
			if !bytes.Equal(got.Native[name], original.Native[name]) {
				t.Fatalf("native %s rewritten: %s", name, got.Native[name])
			}
			after, _ := json.Marshal(original)
			if !bytes.Equal(before, after) {
				t.Fatal("input was modified")
			}
			if again := absoluteGlobalToolsetPaths(got, global); !bytes.Equal(again.Extension[name], got.Extension[name]) {
				t.Fatal("extension paths rebased twice")
			}
		})
	}
}

func TestGlobalExtensionReadImageAndCodeContextMalformedPathsUnchanged(t *testing.T) {
	for _, name := range []string{"read_image", "code_context"} {
		for _, raw := range []string{`null`, `[]`, `42`, `{"paths":null}`, `{"paths":42}`, `{}`} {
			input := layoutToolsetFile{Extension: map[string]json.RawMessage{name: json.RawMessage(raw)}}
			if got := absoluteGlobalToolsetPaths(input, t.TempDir()); string(got.Extension[name]) != raw {
				t.Errorf("%s %s: got %s, want it unchanged", name, raw, got.Extension[name])
			}
		}
	}
}
