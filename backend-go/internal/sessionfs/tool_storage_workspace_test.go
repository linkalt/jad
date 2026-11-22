package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// twoProfiles are dev/coder and dev/other; each lists the default model.
func twoProfiles(coder, other map[string]any) map[string]map[string]any {
	profile := func(settings map[string]any) map[string]any {
		out := map[string]any{"models": []string{"openai/default"}, "model_default": "openai/default"}
		if settings != nil {
			out["settings"] = settings
		}
		return out
	}
	return map[string]map[string]any{"dev/coder": profile(coder), "dev/other": profile(other)}
}

// The tool storage and the transcript live in the same profile state folder of W whatever the
// cwd is, and the config reports W and that folder.
func TestWorkspaceToolStorageIsUnderTheWorkspaceStateWhenTheCWDDiffers(t *testing.T) {
	cwd := t.TempDir()
	location, fixture := layoutLocation(t, layouttest.Spec{CWD: cwd})
	config, err := LoadSessionSettings(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.WorkingDir == fixture.Workspace {
		t.Fatalf("the cwd %s must differ from W", config.WorkingDir)
	}
	profileState := filepath.Join(fixture.Workspace, ".jad", "state", "session-1", "dev", "coder")
	if want := filepath.Join(profileState, "tools"); config.StoragePaths.ToolStorage != want {
		t.Fatalf("tool storage = %s, want %s", config.StoragePaths.ToolStorage, want)
	}
	if config.WorkspaceDir != fixture.Workspace || config.ProfileStateDir != profileState {
		t.Fatalf("WorkspaceDir = %q, ProfileStateDir = %q; want %q, %q", config.WorkspaceDir, config.ProfileStateDir, fixture.Workspace, profileState)
	}
	if config.MessagesPath != filepath.Join(profileState, "messages.jsonl") {
		t.Fatalf("messages = %s", config.MessagesPath)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".jad")); err == nil {
		t.Fatal("the load made a .jad folder under the cwd")
	}
}

// With cwd == W the paths are the same ones, and changing the cwd never moves the tool storage.
func TestWorkspaceToolStorageDoesNotFollowTheCWD(t *testing.T) {
	inW := t.TempDir()
	location, fixture := layoutLocation(t, layouttest.Spec{CWD: inW, Workspace: inW, Native: map[string]any{"exec": map[string]any{}}})
	same, err := LoadSessionSettings(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(inW, ".jad", "state", "session-1", "dev", "coder", "tools")
	if same.StoragePaths.ToolStorage != want || same.WorkspaceDir != fixture.Workspace {
		t.Fatalf("cwd == W: tool storage = %s, W = %s; want %s", same.StoragePaths.ToolStorage, same.WorkspaceDir, want)
	}
	editJSON(t, fixture.SessionFile, func(m map[string]any) { m["cwd"] = t.TempDir() })
	moved, err := LoadSessionSettings(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if moved.WorkingDir == same.WorkingDir {
		t.Fatal("the cwd did not change")
	}
	if moved.StoragePaths.ToolStorage != want || moved.NativeExec.Child.Spill.StorageDir != same.NativeExec.Child.Spill.StorageDir {
		t.Fatalf("a new cwd moved the tool storage: %s, spill %s", moved.StoragePaths.ToolStorage, moved.NativeExec.Child.Spill.StorageDir)
	}
}

// A relative tool_storage_dir is relative to W/.jad, {cwd} and {cwd}/... to the cwd, an
// absolute one is used as it is; {cwd}x is not the placeholder.
func TestWorkspaceToolStorageDirResolution(t *testing.T) {
	cwd := t.TempDir()
	abs := filepath.Join(t.TempDir(), "abs")
	for _, tc := range []struct {
		dir  string
		base func(w string) string
	}{
		{"tools-here", func(w string) string { return filepath.Join(w, ".jad", "tools-here") }},
		{"../up", func(w string) string { return filepath.Join(w, "up") }},
		{"{cwd}/.jad/state", func(string) string { return filepath.Join(cwd, ".jad", "state") }},
		{"{cwd}", func(string) string { return cwd }},
		{"{cwd}x/a", func(w string) string { return filepath.Join(w, ".jad", "{cwd}x", "a") }},
		{abs, func(string) string { return abs }},
	} {
		location, fixture := layoutLocation(t, layouttest.Spec{CWD: cwd, Settings: map[string]any{"tool_storage_dir": tc.dir}})
		config, err := LoadSessionSettings(location, "", "")
		if err != nil {
			t.Fatalf("%s: %v", tc.dir, err)
		}
		if want := filepath.Join(tc.base(fixture.Workspace), "session-1", "dev", "coder", "tools"); config.StoragePaths.ToolStorage != want {
			t.Errorf("%s: tool storage = %s, want %s", tc.dir, config.StoragePaths.ToolStorage, want)
		}
	}
	for _, bad := range []string{"", "  "} {
		location, _ := layoutLocation(t, layouttest.Spec{CWD: cwd, Settings: map[string]any{"tool_storage_dir": bad}})
		if _, err := LoadSessionSettings(location, "", ""); err == nil || !strings.Contains(err.Error(), "tool_storage_dir must be a non-empty string") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	location, _ := layoutLocation(t, layouttest.Spec{CWD: cwd, Settings: map[string]any{"tool_storage_dir": 3}})
	if _, err := LoadSessionSettings(location, "", ""); err == nil || !strings.Contains(err.Error(), "tool_storage_dir must be a non-empty string") {
		t.Errorf("number: %v", err)
	}
}

// One profile's cwd or tool_storage_dir never reaches another profile's tool storage, and a
// sibling whose own tool_storage_dir is unusable does not stop the selected profile loading.
func TestWorkspaceToolStorageDoesNotFanOutToSiblingProfiles(t *testing.T) {
	cwd, profileCWD := t.TempDir(), t.TempDir()
	location, fixture := layoutLocation(t, layouttest.Spec{
		CWD: cwd,
		Profiles: twoProfiles(
			map[string]any{"cwd": profileCWD, "tool_storage_dir": "{cwd}/mine"},
			map[string]any{"tool_storage_dir": ""},
		),
	})
	config, err := LoadSessionSettings(location, "dev/coder", "")
	if err != nil {
		t.Fatalf("the selected profile must load whatever a sibling sets: %v", err)
	}
	if want := filepath.Join(profileCWD, "mine", "session-1", "dev", "coder", "tools"); config.StoragePaths.ToolStorage != want {
		t.Fatalf("selected tool storage = %s, want %s", config.StoragePaths.ToolStorage, want)
	}
	// The sibling's entry is the default under its own state folder, not under the selected cwd.
	if got, want := composedToolStorage(t, location, "dev/other", "dev/coder"), filepath.Join(fixture.Workspace, ".jad", "state", "session-1", "dev", "other", "tools"); got != want {
		t.Fatalf("sibling tool storage = %s, want %s", got, want)
	}
	if got, want := composedToolStorage(t, location, "dev/coder", "dev/coder"), config.StoragePaths.ToolStorage; got != want {
		t.Fatalf("selected entry = %s, want %s", got, want)
	}
}

// composedToolStorage is the tool_storage the compose of the selected profile writes for the
// profile whose ID is entry.
func composedToolStorage(t *testing.T, location Location, entry, selected string) string {
	t.Helper()
	layout := *location.Root.Layout
	var session layoutSessionFile
	if err := readLayoutFile(location.File, &session); err != nil {
		t.Fatal(err)
	}
	scans := NewCatalogScans()
	judged, err := judgeScope(layout, location, session, location.File, scans)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := profileKeys(judged.all, location.File)
	if err != nil {
		t.Fatal(err)
	}
	chosen, err := judged.all.Lookup(selected)
	if err != nil {
		t.Fatal(err)
	}
	c := &layoutCompose{layout: layout, location: location, sessionPath: location.File, session: session, profiles: judged.usable, judged: judged, keys: keys, scans: scans, profileID: chosen.ID()}
	setting, _, err := c.compose(chosen, nil)
	if err != nil {
		t.Fatal(err)
	}
	var paths struct {
		Profiles map[string]struct {
			ToolStorage string `json:"tool_storage"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(setting["paths"], &paths); err != nil {
		t.Fatal(err)
	}
	return paths.Profiles[keys[entry]].ToolStorage
}

// Deleting a session with its state removes the tool storage too, wherever the cwd is.
func TestDeleteSessionStateRemovesToolStorageWhenTheCWDDiffers(t *testing.T) {
	cwd := t.TempDir()
	location, fixture := layoutLocation(t, layouttest.Spec{CWD: cwd})
	config, err := LoadSessionSettings(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, rel := range []string{".tasks/t.json", ".exec-output/out.txt", ".subagents/a/run.json"} {
		path := filepath.Join(config.StoragePaths.ToolStorage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, path)
	}
	if err := os.MkdirAll(filepath.Dir(config.MessagesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.MessagesPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(fixture.SessionFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := []Root{location.Root}
	if _, err := DeleteSessionFile(roots, "session-1", CatalogETag(body), true); err != nil {
		t.Fatal(err)
	}
	for _, path := range append(files, config.MessagesPath) {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s is still there", path)
		}
	}
}
