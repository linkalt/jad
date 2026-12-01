package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SessionDeleteTargets is what a session's tools keep on disk, found before the session file is
// removed (CORE-18). StateDir and ToolStorageDirs are used by this session only: a delete closes
// the tool managers kept in them and, with state=delete, removes them. SubagentDirs are the
// sub-agent storage directories outside them, which other sessions may share: a delete with
// state=delete removes only this session's run manifests (and transcripts) from them.
type SessionDeleteTargets struct {
	// Reference is the session's canonical reference; its session keys start with
	// Reference + "\x00".
	Reference string
	StateDir  string
	// ToolStorageDirs are the <tool_storage_dir>/<session id> folders of a relocated tool storage.
	ToolStorageDirs []string
	SubagentDirs    []SubagentStorageDir
}

// SubagentStorageDir is an explicit tools.native.subagent.storage_dir of one of the session's
// profiles and whether that profile deletes its runs' transcripts (delete_transcripts).
type SubagentStorageDir struct {
	Dir               string
	DeleteTranscripts bool
}

// ExclusiveDirs are the folders only this session uses: its state folder and the relocated tool
// storage folders.
func (t SessionDeleteTargets) ExclusiveDirs() []string {
	dirs := make([]string, 0, 1+len(t.ToolStorageDirs))
	if t.StateDir != "" {
		dirs = append(dirs, t.StateDir)
	}
	return append(dirs, t.ToolStorageDirs...)
}

// DeleteTargetsOf finds the SessionDeleteTargets of a session of the catalog layout. It is best
// effort and reads only: a layer that cannot be read (the session file, a profile, the full load
// of a profile) gives what it can, from the layers that can. A relocated folder is
// <tool_storage_dir>/<session id> for the tool_storage_dir each profile of the scope gets from the
// root defaults, the session's settings and its own (as toolStoragePath places it; the session's
// and the defaults' when the profiles cannot be read, the defaults' when the session file
// cannot). It is left out when it is not strictly below that base or would hold the state folder,
// the workspace or another folder jad needs. A sub-agent storage directory inside an exclusive
// folder is not listed: it goes with that folder.
func DeleteTargetsOf(location Location) SessionDeleteTargets {
	targets := SessionDeleteTargets{Reference: location.Reference}
	if !location.UsesLayout() || !validSessionDirName(location.SessionID) {
		return targets
	}
	layout := *location.Root.Layout
	targets.StateDir = filepath.Clean(location.StateDir())
	// The settings each profile's tool storage is placed by; the shared layer, or only the root
	// defaults, when the profiles or the session cannot be read.
	layers := []map[string]json.RawMessage{layout.Defaults}
	var profiles []string
	scans := NewCatalogScans()
	if session, err := readLayoutSession(location); err == nil {
		if sessionLayer, err := session.settingsLayer(); err == nil {
			shared := mergeSettings(layout.Defaults, sessionLayer)
			layers = []map[string]json.RawMessage{shared}
			if judged, err := judgeScope(layout, location, session, location.File, scans); err == nil && judged.all.Len() > 0 {
				layers = layers[:0]
				for _, id := range judged.all.IDs() {
					layers = append(layers, mergeSettings(shared, judged.verdicts[id].file.Settings))
				}
				profiles = judged.usable.IDs()
			}
		}
	}
	protected := protectedDirs(location)
	for _, setting := range layers {
		var cwd string
		if json.Unmarshal(setting["cwd"], &cwd) == nil && strings.TrimSpace(cwd) != "" {
			protected = append(protected, filepath.Clean(expandHome(strings.TrimSpace(cwd))))
		}
	}
	for _, setting := range layers {
		base, set, err := location.Root.toolStorageBase(setting)
		if err != nil || !set {
			continue
		}
		if dir, ok := sessionToolStorageDir(base, location.SessionID, protected); ok && !slices.Contains(targets.ToolStorageDirs, dir) && !inDir(dir, targets.StateDir) {
			targets.ToolStorageDirs = append(targets.ToolStorageDirs, dir)
		}
	}
	exclusive := targets.ExclusiveDirs()
	for _, profile := range profiles {
		config, err := loadLayoutSessionSettings(location, layout, profile, "", scans)
		if err != nil || config.NativeSubagent == nil || config.NativeSubagent.StorageDir == "" {
			continue
		}
		dir := filepath.Clean(config.NativeSubagent.StorageDir)
		if !filepath.IsAbs(dir) || slices.ContainsFunc(exclusive, func(root string) bool { return inDir(dir, root) }) {
			continue
		}
		index := slices.IndexFunc(targets.SubagentDirs, func(known SubagentStorageDir) bool { return known.Dir == dir })
		if index < 0 {
			targets.SubagentDirs = append(targets.SubagentDirs, SubagentStorageDir{Dir: dir, DeleteTranscripts: config.NativeSubagent.DeleteTranscripts})
			continue
		}
		// Two profiles that share the directory: the transcripts go when either deletes them,
		// as either one's manager would delete them as its runs are dropped.
		targets.SubagentDirs[index].DeleteTranscripts = targets.SubagentDirs[index].DeleteTranscripts || config.NativeSubagent.DeleteTranscripts
	}
	return targets
}

// sessionToolStorageDir is <base>/<session id> when it is strictly below an absolute base and holds
// none of the protected folders.
func sessionToolStorageDir(base, sessionID string, protected []string) (string, bool) {
	if base == "" || !filepath.IsAbs(base) {
		return "", false
	}
	base = filepath.Clean(base)
	dir := filepath.Join(base, sessionID)
	if filepath.Dir(dir) != base || filepath.Base(dir) != sessionID {
		return "", false
	}
	for _, keep := range protected {
		if inDir(keep, dir) {
			return "", false
		}
	}
	return dir, true
}

// protectedDirs are folders a relocated tool storage folder must never hold: the state folders,
// the workspace's own folders and the user's home (DeleteTargetsOf adds each layer's cwd).
func protectedDirs(location Location) []string {
	layout := location.Root.Layout
	dirs := []string{location.StateDir(), layout.State, location.Root.Directory, filepath.Dir(location.File), layout.Workspace, layout.GlobalDir, location.Root.GlobalJadRoot}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, home)
	}
	for index, dir := range dirs {
		if dir != "" {
			dirs[index] = filepath.Clean(dir)
		}
	}
	return dirs
}

// validSessionDirName reports whether a session id is one path element.
func validSessionDirName(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\`)
}

// inDir reports whether path is root or lies below it (within); an empty one is in nothing.
func inDir(path, root string) bool {
	return path != "" && root != "" && within(path, root)
}
