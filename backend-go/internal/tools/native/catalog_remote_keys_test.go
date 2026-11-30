package native

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
)

// The remote bindings of a session's tools are its remote_keys, in name order, minus the bindings
// remote.access closes and the ones whose file no longer reads: no tool has a remote list of its own.
func TestRemoteDirectoryIsTheSessionsKeysAndRemoteAccess(t *testing.T) {
	dir := t.TempDir()
	put := func(name, remoteBody string) {
		t.Helper()
		body := `{"kind":"remote","remote":{"url":"http://10.0.0.2:8787","allow_insecure_tcp":true,"workspace":"proj"` + remoteBody + `}}`
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("boxb", ``)
	put("boxa", `,"access":"open"`)
	put("closed", `,"access":"none"`)
	put("unkeyed", ``)
	hub := remote.NewHub(nil)
	defer hub.Close()
	messenger := remoteMessenger{controlMessenger: &controlMessenger{}, hub: hub}
	key := func(name string) sessionfs.RemoteKey {
		return sessionfs.RemoteKey{Name: "k" + name, File: filepath.Join(dir, "k"+name+".json")}
	}
	config := sessionfs.SessionConfig{
		SettingPath: "setting.json",
		RemotesDir:  dir,
		RemoteKeys:  map[string]sessionfs.RemoteKey{"boxb": key("boxb"), "boxa": key("boxa"), "closed": key("closed"), "gone": key("gone")},
	}
	directory, names, err := remoteDirectory(config, messenger)
	if err != nil || directory == nil {
		t.Fatalf("directory %v, err %v", directory, err)
	}
	if want := []string{"boxa", "boxb"}; !slices.Equal(names, want) {
		t.Fatalf("names = %q, want %q (sorted; closed by remote.access and a missing file left out; a binding without a key is not listed)", names, want)
	}
	// A binding the session has no key for is not reachable through the directory.
	if entry, err := directory.Entry("unkeyed"); err == nil && entry.Keyed() {
		t.Fatalf("unkeyed binding is keyed: %+v", entry)
	}

	// No key: no remote, whatever the folder holds. A messenger that reaches no server, or a session
	// without a remotes folder, has none either.
	for name, c := range map[string]struct {
		config    sessionfs.SessionConfig
		messenger ProfileMessenger
	}{
		"no keys":      {sessionfs.SessionConfig{RemotesDir: dir}, messenger},
		"no messenger": {config, &controlMessenger{}},
		"no folder":    {sessionfs.SessionConfig{RemoteKeys: config.RemoteKeys}, messenger},
	} {
		if directory, names, err := remoteDirectory(c.config, c.messenger); directory != nil || len(names) != 0 || err != nil {
			t.Errorf("%s: %v %q %v", name, directory, names, err)
		}
	}
}
