package app

import (
	"os"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// openToRemotes sets access "open" in every session file of roots, so a caller from another
// server reaches the sessions' profiles (design §30, T-071: the default local keeps it out). The
// session file is read at each call, so this works on a running service too.
func openToRemotes(t *testing.T, roots []sessionfs.Root) {
	t.Helper()
	setSessionsAccess(t, roots, sessionfs.AccessOpen)
}

// setSessionsAccess writes access level into every session file of roots.
func setSessionsAccess(t *testing.T, roots []sessionfs.Root, level string) {
	t.Helper()
	files, err := sessionfs.ListSessionFiles(roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		location, err := sessionfs.Resolve(roots, file.ID)
		if err != nil {
			t.Fatal(err)
		}
		setJSONKey(t, location.File, "access", level)
	}
}

// setJSONKey sets one top-level key of a JSON object file (setTopLevelJSONKey).
func setJSONKey(t *testing.T, path, key string, value any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if data, err = setTopLevelJSONKey(data, key, value); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
