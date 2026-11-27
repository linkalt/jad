package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"jad/backend-go/internal/checkpoint"
	"jad/backend-go/internal/sessionfs"
)

// A checkpoint restore leaves the profile-own folders alone: restoring a checkpoint taken before
// the profile's files changed puts the workspace's own files back, while the profile file, the
// own document, the own model and the history stay as they were left (SelfEditPaths).
func TestCheckpointRestoreLeavesTheProfileOwnFolders(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	w := filepath.Join(base, "w")
	writeWorkspaceTestFile(t, filepath.Join(home, ".jad", "models", "openai", "default.json"), `{"provider":"openai","model":"gpt-test","api_key_env":"FIXTURE_KEY"}`)
	writeWorkspaceTestFile(t, filepath.Join(w, ".jad", "workspace.json"), `{}`)
	writeWorkspaceTestFile(t, filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1}`)
	file := filepath.Join(w, ".jad", "profiles", "dev", "coder.json")
	writeWorkspaceTestFile(t, file, `{"models":["openai/default"],"settings":{"max_tool_rounds":3}}`)
	own := filepath.Join(w, ".jad", "profile-own", "dev", "coder")
	document := filepath.Join(own, "documents", "notes.md")
	model := filepath.Join(own, "models", "openai", "fast.json")
	history := filepath.Join(own, "history")
	writeWorkspaceTestFile(t, document, "n0\n")
	writeWorkspaceTestFile(t, model, `{"based_on":"global:openai/default","set":{"request":{"temperature":0.1}}}`)
	writeWorkspaceTestFile(t, filepath.Join(history, "000001-aaaaaaaaaaaa.json"), `{"action":"edit"}`)
	writeWorkspaceTestFile(t, filepath.Join(w, "a.txt"), "a0\n")
	loaded, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: w, Environment: map[string]string{"HOME": home}})
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver(loaded.Roots, map[string]string{}, CatalogConfig{SnapshotTurns: 24, MaxPageTurns: 50})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	running, err := resolver.Resolve(ctx, "s1", "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	config := running.Runner.(boundRunner).config
	if config.WorkingDir != w {
		t.Fatalf("cwd %s, want the workspace %s", config.WorkingDir, w)
	}
	config.Checkpoint = sessionfs.CheckpointSettings{Enabled: true, GitBinary: "git", MaxCheckpoints: 20, MaxFiles: 20_000,
		MaxTotalBytes: 512 << 20, TimeoutMS: 120_000, SnapshotOn: "first_mutation", SafeRestore: true}
	service := checkpoint.ForSession(config, nil)

	id := service.Begin(ctx, "turn-1", 1)
	if id == "" {
		t.Fatalf("no checkpoint was taken: %+v", service.List())
	}
	// After the checkpoint the workspace file and every profile-own file change.
	writeWorkspaceTestFile(t, filepath.Join(w, "a.txt"), "a1\n")
	writeWorkspaceTestFile(t, file, `{"models":["openai/default"],"settings":{"max_tool_rounds":7}}`)
	writeWorkspaceTestFile(t, document, "n1\n")
	writeWorkspaceTestFile(t, model, `{"based_on":"global:openai/default","set":{"request":{"temperature":0.9}}}`)
	writeWorkspaceTestFile(t, filepath.Join(history, "000002-bbbbbbbbbbbb.json"), `{"action":"edit"}`)
	service.Finish(id)
	profileAfter, documentAfter, modelAfter, entriesAfter := readFile(t, file), readFile(t, document), readFile(t, model), listNames(t, history)

	for _, mode := range []string{checkpoint.ModeSafe, checkpoint.ModeFull} {
		writeWorkspaceTestFile(t, filepath.Join(w, "a.txt"), "a1\n")
		result, err := service.Restore(ctx, id, checkpoint.RestoreOptions{Mode: mode})
		if err != nil {
			t.Fatalf("%s restore: %v", mode, err)
		}
		if got := readFile(t, filepath.Join(w, "a.txt")); got != "a0\n" {
			t.Fatalf("%s restore left a.txt %q: %+v", mode, got, result)
		}
		if readFile(t, file) != profileAfter || readFile(t, document) != documentAfter || readFile(t, model) != modelAfter || !slices.Equal(listNames(t, history), entriesAfter) {
			t.Fatalf("%s restore changed the profile-own folders: %+v", mode, result)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func listNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
