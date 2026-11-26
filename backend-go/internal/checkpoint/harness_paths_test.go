package checkpoint

import (
	"path/filepath"
	"slices"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if filepath.Clean(path) == filepath.Clean(want) {
			return true
		}
	}
	return false
}

// The session file shares its folder with other sessions and its lock file, so the lock is
// excluded on its own; a restore that replaced it would break the stable-inode guarantee.
func TestHarnessPathsExcludeTheSessionLockFileAndStateDirectory(t *testing.T) {
	workspace := t.TempDir()
	sessionFile := filepath.Join(workspace, "sessions", "demo.json")
	state := filepath.Join(workspace, "state", "demo")
	config := sessionfs.SessionConfig{WorkingDir: workspace, SettingPath: sessionFile, StateDir: state}
	paths := HarnessPaths(config)
	if want := filepath.Join(workspace, "sessions", ".demo.json.jad-lock"); !containsPath(paths, want) {
		t.Fatalf("HarnessPaths = %v, want the lock file %s", paths, want)
	}
	if !containsPath(paths, state) {
		t.Fatalf("HarnessPaths = %v, want the state directory %s", paths, state)
	}
	if !containsPath(paths, sessionFile) {
		t.Fatalf("HarnessPaths = %v, want the session file %s", paths, sessionFile)
	}
}

// A sub-agent writes its transcripts under tools.native.subagent.storage_dir. When that
// directory sits inside the workspace, a checkpoint must not record it as a change the
// run made, or restoring would delete the transcripts of children that finished.
func TestHarnessPathsExcludeTheSubagentStorageDirectory(t *testing.T) {
	workspace := t.TempDir()
	storage := filepath.Join(workspace, ".subagents")
	config := sessionfs.SessionConfig{
		WorkingDir:     workspace,
		SettingPath:    filepath.Join(workspace, "sessions", "demo", "setting.json"),
		NativeSubagent: &sessionfs.NativeSubagentSettings{StorageDir: storage},
	}
	if paths := HarnessPaths(config); !containsPath(paths, storage) {
		t.Fatalf("HarnessPaths = %v, want it to hold the sub-agent storage directory %s", paths, storage)
	}

	config.NativeSubagent = nil
	if paths := HarnessPaths(config); containsPath(paths, storage) {
		t.Fatalf("HarnessPaths = %v, holds a sub-agent directory although the tool is off", paths)
	}
}

// exec spills output under its own tools.native.exec.spill.storage_dir.
func TestHarnessPathsHoldTheExecSpillDirectory(t *testing.T) {
	workspace := t.TempDir()
	execSpill := filepath.Join(workspace, ".exec-out")
	config := sessionfs.SessionConfig{
		WorkingDir:  workspace,
		SettingPath: filepath.Join(workspace, "sessions", "demo", "setting.json"),
		NativeExec:  &sessionfs.NativeExecSettings{Child: sessionfs.NativeBashSettings{Spill: sessionfs.NativeBashSpillSettings{StorageDir: execSpill}}},
	}
	paths := HarnessPaths(config)
	if !containsPath(paths, execSpill) {
		t.Fatalf("HarnessPaths = %v, want %s", paths, execSpill)
	}

	config.NativeExec = nil
	if paths := HarnessPaths(config); containsPath(paths, execSpill) {
		t.Fatalf("HarnessPaths = %v, holds exec's directory although the tool is off", paths)
	}
}

// An explicit relative storage_dir resolves from the cwd, so every store can sit inside the
// workspace; each configured one is harness-owned and a tool that is off adds nothing.
func TestHarnessPathsHoldEveryConfiguredStoreDirectory(t *testing.T) {
	workspace := t.TempDir()
	stores := map[string]string{
		"task":         filepath.Join(workspace, "plans"),
		"records":      filepath.Join(workspace, "notes"),
		"code_context": filepath.Join(workspace, "ctx"),
		"tool_smith":   filepath.Join(workspace, "smith-out"),
	}
	config := sessionfs.SessionConfig{
		WorkingDir:           workspace,
		SettingPath:          filepath.Join(workspace, "sessions", "demo", "setting.json"),
		ExtensionTask:        &sessionfs.NativeTaskSettings{StorageDir: stores["task"]},
		ExtensionRecords:     &sessionfs.NativeRecordsSettings{StorageDir: stores["records"]},
		ExtensionCodeContext: &sessionfs.NativeCodeContextSettings{StorageDir: stores["code_context"]},
		NativeToolSmith:      &sessionfs.NativeToolSmithSettings{Child: sessionfs.NativeBashSettings{Spill: sessionfs.NativeBashSpillSettings{StorageDir: stores["tool_smith"]}}},
	}
	patterns := ExclusionPatterns(workspace, HarnessPaths(config))
	for name, dir := range stores {
		if paths := HarnessPaths(config); !containsPath(paths, dir) {
			t.Fatalf("HarnessPaths = %v, want the %s store %s", paths, name, dir)
		}
		rel, _ := filepath.Rel(workspace, dir)
		found := false
		for _, pattern := range patterns {
			found = found || pattern == "/"+rel
		}
		if !found {
			t.Fatalf("ExclusionPatterns = %v, want /%s for the %s store", patterns, rel, name)
		}
	}

	config.ExtensionTask, config.ExtensionRecords, config.ExtensionCodeContext, config.NativeToolSmith = nil, nil, nil, nil
	paths := HarnessPaths(config)
	for name, dir := range stores {
		if containsPath(paths, dir) {
			t.Fatalf("HarnessPaths = %v, holds the %s store although the tool is off", paths, name)
		}
	}
}

// A configured tool whose spill directory is empty must not turn into a pattern for the workspace itself.
func TestHarnessPathsSkipEmptyStoreDirectories(t *testing.T) {
	workspace := t.TempDir()
	config := sessionfs.SessionConfig{
		WorkingDir:           workspace,
		ExtensionCodeContext: &sessionfs.NativeCodeContextSettings{},
		NativeToolSmith:      &sessionfs.NativeToolSmithSettings{},
	}
	if paths := HarnessPaths(config); containsPath(paths, workspace) {
		t.Fatalf("HarnessPaths = %v, holds the workspace for an empty store directory", paths)
	}
}

// The usage baseline holds totals that exist nowhere else, so a checkpoint restore inside the
// workspace must not revert or delete it, like the usage cache it sits beside.
func TestHarnessPathsExcludeTheUsageBaseline(t *testing.T) {
	workspace := t.TempDir()
	cache := filepath.Join(workspace, ".state", "usage-cache.json")
	config := sessionfs.SessionConfig{
		WorkingDir:     workspace,
		SettingPath:    filepath.Join(workspace, "sessions", "demo", "setting.json"),
		UsageCachePath: cache,
	}
	if paths := HarnessPaths(config); !containsPath(paths, cache+".baseline") {
		t.Fatalf("HarnessPaths = %v, want the usage baseline", paths)
	}
}

// The base of a profile's own model is read like the model file, so it is the session's too.
func TestHarnessPathsIncludeTheBaseOfAnOwnModel(t *testing.T) {
	own, base := "/w/.jad/profile-own/dev/coder/models/openai/fast.json", "/w/.jad/models/openai/default.json"
	config := sessionfs.SessionConfig{ModelPath: own, ModelBases: map[string]sessionfs.ModelBase{own: {BasedOn: "workspace:openai/default", Path: base}}}
	if paths := HarnessPaths(config); !containsPath(paths, own) || !containsPath(paths, base) {
		t.Fatalf("paths = %v", paths)
	}
	config.ModelBases = nil
	if paths := HarnessPaths(config); containsPath(paths, base) {
		t.Fatalf("a shared model's paths = %v", paths)
	}
}

// A model's custom cache profile is no file of the session (V5): the harness paths stay those of
// the model files, for a whole model and for an own model with its base.
func TestHarnessPathsLeaveOutTheModelCacheProfile(t *testing.T) {
	workspace := t.TempDir()
	model := filepath.Join(workspace, "models", "m.json")
	base := filepath.Join(workspace, "models", "base.json")
	profile := filepath.Join(workspace, "cache", "fast.json")
	for name, config := range map[string]sessionfs.SessionConfig{
		"whole": {WorkingDir: workspace, ModelPath: model},
		"own":   {WorkingDir: workspace, ModelPath: model, ModelBases: map[string]sessionfs.ModelBase{model: {BasedOn: "global:a/b", Path: base}}},
	} {
		before := HarnessPaths(config)
		config.CacheDir = filepath.Dir(profile)
		config.ModelCachePaths = map[string]string{model: profile}
		after := HarnessPaths(config)
		if !slices.Equal(before, after) || containsPath(after, profile) {
			t.Errorf("%s: HarnessPaths %v, without the cache profile %v", name, after, before)
		}
	}
}
