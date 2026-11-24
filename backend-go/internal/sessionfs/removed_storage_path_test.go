package sessionfs

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// loadPathProfiles runs the session loader on a setting whose paths.profiles holds the given
// profiles, with "a" active, and selects the requested one.
func loadPathProfiles(t *testing.T, profiles map[string]map[string]any, requested string) (SessionConfig, error) {
	t.Helper()
	paths, err := json.Marshal(map[string]any{"active_profile": "a", "profiles": profiles})
	if err != nil {
		t.Fatal(err)
	}
	cwd, _ := json.Marshal(t.TempDir())
	setting := map[string]json.RawMessage{"schema_version": json.RawMessage("1"), "cwd": cwd, "paths": paths}
	return loadSessionSettingsFrom(Location{}, setting, filepath.Join(t.TempDir(), "setting.json"), "", requested, "")
}

// The state-context sidecar was removed, and with it its storage path. A profile that still
// names paths.profiles.<name>.statecontext is refused by name, whether or not it is the one
// selected, while its other storage paths stay valid.
func TestRemovedStateContextStoragePathIsRefusedByName(t *testing.T) {
	root := t.TempDir()
	profile := func(name string, stale bool) map[string]any {
		dir := filepath.Join(root, name)
		fields := map[string]any{
			"messages":        filepath.Join(dir, "messages.jsonl"),
			"staging":         filepath.Join(dir, "staging"),
			"usage_cache":     filepath.Join(dir, "usage.json"),
			"run_error_cache": filepath.Join(dir, "run-errors.json"),
		}
		if stale {
			fields["statecontext"] = filepath.Join(dir, "state.jsonl")
		}
		return fields
	}

	config, err := loadPathProfiles(t, map[string]map[string]any{"a": profile("a", false), "b": profile("b", false)}, "")
	if err != nil {
		t.Fatalf("valid storage paths must load: %v", err)
	}
	if want := filepath.Join(root, "a", "run-errors.json"); config.StoragePaths.RunErrorCache != want || config.StoragePaths.Staging != filepath.Join(root, "a", "staging") {
		t.Fatalf("storage paths = %+v, want the configured ones of profile a", config.StoragePaths)
	}

	for name, tc := range map[string]struct {
		stale, requested string
	}{
		"selected":   {stale: "a", requested: "a"},
		"unselected": {stale: "b", requested: "a"},
		"other way":  {stale: "a", requested: "b"},
	} {
		t.Run(name, func(t *testing.T) {
			profiles := map[string]map[string]any{"a": profile("a", tc.stale == "a"), "b": profile("b", tc.stale == "b")}
			_, err := loadPathProfiles(t, profiles, tc.requested)
			want := "paths.profiles." + tc.stale + ".statecontext is not a supported session path or profile model setting"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
		})
	}
}
