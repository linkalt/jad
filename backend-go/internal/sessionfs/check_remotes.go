package sessionfs

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"jad/backend-go/internal/remote"
)

// checkRemoteFiles reads, in the workspace layout, every binding of G/remotes and every key file
// of G/auth/keys the way a session load would, and reports what is wrong with them. A key file's
// secret is never read into the report: the messages name the key and the binding only.
func (r *CheckReport) checkRemoteFiles(layout Layout) {
	if layout.Remotes == "" {
		return
	}
	entries, problems := remote.ListBindings(layout.Remotes)
	for _, problem := range problems {
		r.Checked++
		r.add("remote", "", problem)
	}
	bindings := map[string]bool{}
	for _, entry := range entries {
		r.Checked++
		bindings[entry.Name] = true
	}
	items, err := os.ReadDir(layout.remoteKeysDir())
	if err != nil {
		return // no key files is a valid state; an unreadable folder fails a run that needs a key
	}
	for _, item := range items {
		name, ok := strings.CutSuffix(item.Name(), ".json")
		if !ok || item.IsDir() {
			continue
		}
		r.Checked++
		binding, err := remote.KeyBinding(name, filepath.Join(layout.remoteKeysDir(), item.Name()))
		if err != nil {
			r.add("remote key", name, err)
			continue
		}
		if !bindings[binding] {
			r.add("remote key", name, fmt.Errorf("key %s is for binding %s, which has no valid file in %s", name, binding, layout.Remotes))
		}
	}
}

// checkRemoteKeysOf reports a session or profile whose remote_keys cannot be used, and notes each
// keyed binding that remote.access closes: no tool of this server uses it. A note never fails the check.
func (r *CheckReport) checkRemoteKeysOf(id string, config SessionConfig) {
	if config.RemoteKeyFault != nil {
		r.add("session", id, config.RemoteKeyFault)
		return
	}
	for _, binding := range slices.Sorted(maps.Keys(config.RemoteKeys)) {
		if entry, err := remote.LoadBinding(config.RemotesDir, binding); err == nil && !entry.AllowsLocalAccess() {
			r.note(fmt.Sprintf("%s: remote_keys has a key for binding %s, but its remote.access is %q: no tool of this server uses the binding", id, binding, remote.AccessNone))
		}
	}
}

// note records a message that does not fail the check, once.
func (r *CheckReport) note(message string) {
	if !slices.Contains(r.Notes, message) {
		r.Notes = append(r.Notes, message)
	}
}
