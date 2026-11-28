package sessionfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// promptDocumentDirName is the folder of default prompt documents: G/system_instructions in
// the global folder and W/.jad/system_instructions in a workspace (the same layout as the
// subagents folders).
const promptDocumentDirName = "system_instructions"

// promptDocumentDirs are the folders of default prompt documents. A field is empty where its
// scope does not exist (no workspace, no global folder).
type promptDocumentDirs struct {
	global, workspace string
}

// promptDocumentDirsOf builds the folders from G and W; a workspace folder that is the
// global one (W/.jad is G) is kept once, as the global.
func promptDocumentDirsOf(global, workspace string) promptDocumentDirs {
	var dirs promptDocumentDirs
	if strings.TrimSpace(global) != "" {
		dirs.global = filepath.Join(global, promptDocumentDirName)
	}
	if strings.TrimSpace(workspace) != "" {
		dirs.workspace = filepath.Join(workspace, ".jad", promptDocumentDirName)
	}
	if dirs.workspace == dirs.global {
		dirs.workspace = ""
	}
	return dirs
}

// promptDocumentDirs is the layout's default folders; fallbackGlobal is G where the layout
// does not name it.
func (l Layout) promptDocumentDirs(fallbackGlobal string) promptDocumentDirs {
	global := l.GlobalDir
	if strings.TrimSpace(global) == "" {
		global = fallbackGlobal
	}
	return promptDocumentDirsOf(global, l.Workspace)
}

// defaultPromptDocumentDirs are the default prompt document folders of a session of root:
// the layout's GlobalDir, else the root's GlobalJadRoot, and the workspace of the layout.
func defaultPromptDocumentDirs(root Root) promptDocumentDirs {
	if root.Layout != nil {
		return root.Layout.promptDocumentDirs(root.GlobalJadRoot)
	}
	return promptDocumentDirsOf(root.GlobalJadRoot, "")
}

// watchDirs are the folders in the order their files are listed: global, then workspace.
func (d promptDocumentDirs) watchDirs() []string {
	return nonEmptyStrings(d.global, d.workspace)
}

// fallbackOrder are the folders a relative prompt document is searched in after the working
// directory: the workspace's first, then the global one.
func (d promptDocumentDirs) fallbackOrder() []string {
	return nonEmptyStrings(d.workspace, d.global)
}

func nonEmptyStrings(values ...string) []string {
	var kept []string
	for _, value := range values {
		if value != "" {
			kept = append(kept, value)
		}
	}
	return kept
}

// discoverDefaultPromptDocuments are the prompt documents of a session or agent that lists
// none: the files of G/system_instructions, then those of W/.jad/system_instructions whose
// name is new, each in name order. A file named like one in the working directory is read
// from there instead, and one named like a workspace file is read from the workspace, in
// the place the name had; so is a file that resolves, after links, to one already listed.
// Only the files named in the two folders are read: the working directory is never listed.
// A missing folder is skipped; one that is not a folder, or a link that cannot be followed,
// is an error. missed are the working directory files that do not exist (or are not files)
// and would take the place of a default if they were created.
func discoverDefaultPromptDocuments(dirs promptDocumentDirs, cwd, settingPath, field string) (paths, missed []string, err error) {
	var names []string
	for _, dir := range dirs.watchDirs() {
		listed, err := listPromptDocumentNames(dir, settingPath, field)
		if err != nil {
			return nil, nil, err
		}
		for _, name := range listed {
			if !containsString(names, name) {
				names = append(names, name)
			}
		}
	}
	slots := make(map[string]int, len(names))
	for _, name := range names {
		selected := ""
		if cwd != "" {
			if candidate := filepath.Join(cwd, name); isRegularFile(candidate) {
				selected = candidate
			} else {
				missed = append(missed, candidate)
			}
		}
		for _, dir := range dirs.fallbackOrder() {
			if selected != "" {
				break
			}
			if candidate := filepath.Join(dir, name); isRegularFile(candidate) {
				selected = candidate
			}
		}
		if selected == "" {
			continue
		}
		key := realPath(selected)
		if slot, listed := slots[key]; listed {
			paths[slot] = selected
			continue
		}
		slots[key] = len(paths)
		paths = append(paths, selected)
	}
	return paths, missed, nil
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// listPromptDocumentNames are the names of the files of one default folder, sorted: no
// hidden name and no folder.
func listPromptDocumentNames(dir, settingPath, field string) ([]string, error) {
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, configError("%s: default %s folder %s could not be read: %v", settingPath, field, dir, err)
	}
	if !info.IsDir() {
		return nil, configError("%s: default %s folder %s is not a directory", settingPath, field, dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, configError("%s: default %s folder %s could not be read: %v", settingPath, field, dir, err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		file, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return nil, configError("%s: default %s %s could not be read: %v", settingPath, field, filepath.Join(dir, name), err)
		}
		if file.Mode().IsRegular() {
			names = append(names, name)
		}
	}
	return names, nil
}

// resolvePromptDocumentPath finds the file of one listed prompt document, after a leading
// ~ is expanded. An absolute path is the file, as it is. A relative one is searched in the
// primary folders (they may be left with ..), then in the fallback folders (never left: a
// path that leaves one is not searched there); the first folder where the path
// exists is the file. A path that exists but is not a file, or cannot be inspected, ends
// the search there, so the read reports it. resolved is the file, or the path in the first
// folder when there is none (err is os.ErrNotExist). searched is every path tried, in
// order; missed those before the file that did not exist.
func resolvePromptDocumentPath(document string, primary, fallback []string) (resolved string, missed, searched []string, err error) {
	expanded := expandHome(document)
	if filepath.IsAbs(expanded) {
		return filepath.Clean(expanded), nil, nil, nil
	}
	candidates := make([]string, 0, len(primary)+len(fallback))
	add := func(dir string) {
		candidate := filepath.Clean(filepath.Join(dir, expanded))
		if !containsString(candidates, candidate) {
			candidates = append(candidates, candidate)
		}
	}
	for _, dir := range primary {
		add(dir)
	}
	for _, dir := range fallback {
		// A path that leaves the folder, as ../x does, is not searched there.
		if PathWithin(dir, filepath.Join(dir, expanded)) {
			add(dir)
		}
	}
	if len(candidates) == 0 {
		return filepath.Clean(expanded), nil, nil, os.ErrNotExist
	}
	for _, candidate := range candidates {
		_, statErr := os.Stat(candidate)
		searched = append(searched, candidate)
		if errors.Is(statErr, os.ErrNotExist) {
			missed = append(missed, candidate)
			continue
		}
		// Found, or present and not readable as a file: either way the search ends here.
		return candidate, missed, searched, nil
	}
	return candidates[0], missed, searched, os.ErrNotExist
}

// notFoundSuffix names the other paths a document was searched at, for the error that
// names the first.
func notFoundSuffix(searched []string) string {
	if len(searched) < 2 {
		return ""
	}
	return fmt.Sprintf(" (also searched %s)", strings.Join(searched[1:], ", "))
}
