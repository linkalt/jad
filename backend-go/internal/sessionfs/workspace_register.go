package sessionfs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidWorkspace is a workspace to register whose id or path is not usable (a bad id, a
// path that is neither absolute nor ~, or a folder without .jad/workspace.json).
var ErrInvalidWorkspace = errors.New("invalid workspace")

// ErrWorkspaceConflict is a workspace to register whose id or folder a known workspace has.
var ErrWorkspaceConflict = errors.New("workspace conflict")

// WorkspaceEntry checks one workspace to list in global.json and returns its folder: id must
// match the workspace id pattern, rawPath be absolute or start with ~ (expanded with home) and
// the folder have .jad/workspace.json. Failures wrap ErrInvalidWorkspace.
func WorkspaceEntry(id, rawPath, home string) (string, error) {
	id, rawPath = strings.TrimSpace(id), strings.TrimSpace(rawPath)
	if !rootIDPattern.MatchString(id) {
		return "", fmt.Errorf("%w: id %q must match %s", ErrInvalidWorkspace, id, rootIDPattern.String())
	}
	if rawPath == "" {
		return "", fmt.Errorf("%w: path is required", ErrInvalidWorkspace)
	}
	expanded := expandHomeWith(rawPath, home)
	if !filepath.IsAbs(expanded) {
		return "", fmt.Errorf("%w: path %q must be absolute or start with ~", ErrInvalidWorkspace, rawPath)
	}
	dir := filepath.Clean(expanded)
	setting := filepath.Join(dir, ".jad", workspaceSettingName)
	if info, err := os.Stat(setting); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s is not a workspace (%s is missing)", ErrInvalidWorkspace, dir, setting)
	}
	return dir, nil
}

// SameDirectory reports whether a and b are one folder, as written or with links resolved.
func SameDirectory(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b) || realPath(a) == realPath(b)
}

// GlobalSettingBackup is what a global.json held before AppendGlobalWorkspace changed it.
type GlobalSettingBackup struct {
	path     string
	contents []byte
	existed  bool
	mode     fs.FileMode
}

// AppendGlobalWorkspace lists the workspace {id, path, label} in the global setting file path
// (the global.json the server reads; created when absent). The other keys keep their order and
// values; the file is replaced through a synced temporary file and a rename. A bad entry wraps
// ErrInvalidWorkspace, an id or folder already listed ErrWorkspaceConflict. The backup restores
// the file as it was.
func AppendGlobalWorkspace(path, home, id, rawPath, label string) (GlobalSettingBackup, error) {
	id, rawPath, label = strings.TrimSpace(id), strings.TrimSpace(rawPath), strings.TrimSpace(label)
	dir, err := WorkspaceEntry(id, rawPath, home)
	if err != nil {
		return GlobalSettingBackup{}, err
	}
	// A linked global.json is changed where it points to, so the link stays.
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	backup := GlobalSettingBackup{path: target, mode: 0o644}
	setting := map[string]json.RawMessage{}
	var keys []string
	info, err := os.Stat(target)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return GlobalSettingBackup{}, fmt.Errorf("%s is not a regular file", target)
		}
		backup.existed, backup.mode = true, info.Mode().Perm()
		if backup.contents, err = readRegularFile(target, maxInternalJSONFileBytes); err != nil {
			return GlobalSettingBackup{}, fmt.Errorf("read %s: %w", target, err)
		}
		setting = nil
		if err := json.Unmarshal(backup.contents, &setting); err != nil {
			return GlobalSettingBackup{}, fmt.Errorf("%s: invalid JSON: %w", target, err)
		}
		if setting == nil {
			return GlobalSettingBackup{}, fmt.Errorf("%s: expected a JSON object", target)
		}
		if keys, err = orderedObjectKeys(backup.contents); err != nil {
			return GlobalSettingBackup{}, fmt.Errorf("%s: %w", target, err)
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return GlobalSettingBackup{}, fmt.Errorf("inspect %s: %w", target, err)
	}
	listed, err := listedWorkspaces(setting, path, home)
	if err != nil {
		return GlobalSettingBackup{}, err
	}
	for _, spec := range listed {
		if spec.id == id {
			return GlobalSettingBackup{}, fmt.Errorf("%w: workspace id %s is already listed in %s", ErrWorkspaceConflict, id, path)
		}
		if SameDirectory(spec.dir, dir) {
			return GlobalSettingBackup{}, fmt.Errorf("%w: %s is already listed in %s as workspace %s", ErrWorkspaceConflict, dir, path, spec.id)
		}
	}
	entry := struct {
		ID    string `json:"id"`
		Path  string `json:"path"`
		Label string `json:"label,omitempty"`
	}{id, rawPath, label}
	encoded, err := json.Marshal(entry)
	if err != nil {
		return GlobalSettingBackup{}, err
	}
	var entries []json.RawMessage
	if raw, exists := setting["workspaces"]; exists {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return GlobalSettingBackup{}, fmt.Errorf("%s: workspaces must be an array: %w", path, err)
		}
	}
	if setting["workspaces"], err = json.Marshal(append(entries, encoded)); err != nil {
		return GlobalSettingBackup{}, err
	}
	if !containsString(keys, "workspaces") {
		keys = append(keys, "workspaces")
	}
	compact, err := marshalOrderedObject(setting, keys)
	if err != nil {
		return GlobalSettingBackup{}, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", indentOf(backup.contents)); err != nil {
		return GlobalSettingBackup{}, err
	}
	out.WriteByte('\n')
	if err := replaceFileSynced(target, out.Bytes(), backup.mode); err != nil {
		return GlobalSettingBackup{}, fmt.Errorf("write %s: %w", target, err)
	}
	return backup, nil
}

// Restore puts the global setting file back as it was before AppendGlobalWorkspace: the old
// contents, or no file when there was none.
func (b GlobalSettingBackup) Restore() error {
	if b.path == "" {
		return nil
	}
	if !b.existed {
		if err := os.Remove(b.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDirectory(filepath.Dir(b.path))
	}
	return replaceFileSynced(b.path, b.contents, b.mode)
}

// replaceFileSynced replaces path with data through a synced temporary file in its folder, a
// rename and a sync of the folder, so a crash leaves the old file or the new one.
func replaceFileSynced(path string, data []byte, mode fs.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	temporaryPath := file.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func syncDirectory(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}
