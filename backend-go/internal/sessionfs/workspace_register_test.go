package sessionfs

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func newWorkspaceDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	wsPut(t, filepath.Join(dir, ".jad", workspaceSettingName), `{}`)
	return dir
}

// AppendGlobalWorkspace lists a workspace in global.json and keeps every other key, in its order
// and with its value; Restore puts the exact old bytes back.
func TestAppendGlobalWorkspaceKeepsTheOtherKeysAndRestores(t *testing.T) {
	global := t.TempDir()
	path := filepath.Join(global, globalSettingName)
	existing := newWorkspaceDir(t)
	original := `{
    "server": {"port": 8123, "allowed_origins": ["http://a<b>&c"]},
    "workspaces": [{"id": "first", "path": "` + existing + `", "label": "First"}],
    "profile_message": {"deny": [{"from": "*", "to": "*/x"}]},
    "cli": {"theme": "dark"}
}
`
	wsPut(t, path, original)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	added := newWorkspaceDir(t)
	backup, err := AppendGlobalWorkspace(path, "", " second ", added, " Second ")
	if err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := orderedObjectKeys(written)
	if err != nil || !slices.Equal(keys, []string{"server", "workspaces", "profile_message", "cli"}) {
		t.Fatalf("keys %q %v", keys, err)
	}
	if !bytes.HasPrefix(written, []byte("{\n    \"server\"")) || !strings.Contains(string(written), `http://a<b>&c`) {
		t.Fatalf("indentation or a value changed:\n%s", written)
	}
	var before, after map[string]json.RawMessage
	_ = json.Unmarshal([]byte(original), &before)
	_ = json.Unmarshal(written, &after)
	for _, key := range []string{"server", "profile_message", "cli"} {
		var a, b bytes.Buffer
		_ = json.Compact(&a, before[key])
		_ = json.Compact(&b, after[key])
		if a.String() != b.String() {
			t.Errorf("%s changed: %s -> %s", key, a.String(), b.String())
		}
	}
	listed, err := listedWorkspaces(after, path, "")
	if err != nil || len(listed) != 2 || listed[1].id != "second" || listed[1].label != "Second" || listed[1].dir != added || listed[0].id != "first" {
		t.Fatalf("listed %+v %v", listed, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v %v", info.Mode(), err)
	}
	if err := backup.Restore(); err != nil {
		t.Fatal(err)
	}
	if restored, _ := os.ReadFile(path); string(restored) != original {
		t.Fatalf("restore:\n%s", restored)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(global, "*.tmp-*")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %q", leftovers)
	}
}

// With no global.json the file is made with the one workspace (a ~ path kept as written), and
// Restore removes it again.
func TestAppendGlobalWorkspaceCreatesAMissingFile(t *testing.T) {
	home := t.TempDir()
	wsPut(t, filepath.Join(home, "proj", ".jad", workspaceSettingName), `{}`)
	path := filepath.Join(t.TempDir(), globalSettingName)
	backup, err := AppendGlobalWorkspace(path, home, "proj", "~/proj", "")
	if err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(path)
	var setting map[string]json.RawMessage
	if err := json.Unmarshal(written, &setting); err != nil || len(setting) != 1 || string(setting["workspaces"]) == "" {
		t.Fatalf("%s %v", written, err)
	}
	if !strings.Contains(string(written), `"path": "~/proj"`) || strings.Contains(string(written), "label") {
		t.Fatalf("entry as written:\n%s", written)
	}
	if err := backup.Restore(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore left the file: %v", err)
	}
}

// A bad entry is ErrInvalidWorkspace, an id or folder global.json lists already
// ErrWorkspaceConflict; neither changes the file.
func TestAppendGlobalWorkspaceRefusesBadAndTakenEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), globalSettingName)
	existing := newWorkspaceDir(t)
	original := `{"workspaces": [{"id": "first", "path": "` + existing + `"}]}`
	wsPut(t, path, original)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(existing, link); err != nil {
		t.Fatal(err)
	}
	plain := t.TempDir()
	fresh := newWorkspaceDir(t)
	for _, c := range []struct {
		name, id, path string
		want           error
	}{
		{"bad id", "-bad", fresh, ErrInvalidWorkspace},
		{"long id", strings.Repeat("a", 65), fresh, ErrInvalidWorkspace},
		{"relative path", "rel", "relative/dir", ErrInvalidWorkspace},
		{"empty path", "empty", " ", ErrInvalidWorkspace},
		{"no workspace.json", "plain", plain, ErrInvalidWorkspace},
		{"taken id", "first", fresh, ErrWorkspaceConflict},
		{"taken folder", "again", existing, ErrWorkspaceConflict},
		{"taken folder through a link", "linked", link, ErrWorkspaceConflict},
	} {
		if _, err := AppendGlobalWorkspace(path, "", c.id, c.path, ""); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if now, _ := os.ReadFile(path); string(now) != original {
			t.Fatalf("%s changed the file:\n%s", c.name, now)
		}
	}
}

// The watch folders of a glob entry are the part before its first pattern character and the
// folder of each match; a literal entry has none.
func TestLibraryDefinitionPathsWatchTheFoldersOfTheirGlobs(t *testing.T) {
	base := t.TempDir()
	wsPut(t, filepath.Join(base, "defs", "one", "a.json"), `{}`)
	wsPut(t, filepath.Join(base, "flat", "b.json"), `{}`)
	paths, watch, err := parseLibraryDefinitionPaths(json.RawMessage(`["defs/*/a.json", "flat/*.json", "literal.json"]`), "test", base)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 3 {
		t.Fatalf("paths %q", paths)
	}
	want := []string{filepath.Join(base, "defs"), filepath.Join(base, "defs", "one"), filepath.Join(base, "flat")}
	if !slices.Equal(watch, want) {
		t.Fatalf("watch %q, want %q", watch, want)
	}
}
