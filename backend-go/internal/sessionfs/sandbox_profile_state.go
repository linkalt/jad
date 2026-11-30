package sessionfs

import (
	"fmt"
	"path/filepath"
)

// ProfileStateWrite is the first of paths, filled in by expand, that is the profile state
// folder profileState or lies inside it once the links of its existing part are resolved
// (CanonicalRulePath), with that resolved form; "" when none is. A path that holds the folder,
// such as {workspace} for W, is not one: the state folder lies in W/.jad, which the layout
// seals. A path expand leaves empty or not absolute ({tmp}, {system}) names no host folder yet
// and is skipped; the run fills it in at its start, where sandboxedLaunch judges it again.
func ProfileStateWrite(paths []string, expand func(string) string, profileState string) (path, resolved string) {
	if profileState == "" {
		return "", ""
	}
	state := CanonicalRulePath(profileState)
	for _, path := range paths {
		filled := path
		if expand != nil {
			filled = expand(path)
		}
		if filled == "" || !filepath.IsAbs(filled) {
			continue
		}
		if real := CanonicalRulePath(filled); PathWithin(state, real) {
			return path, real
		}
	}
	return "", ""
}

// CheckProfileStateWrites refuses a sandbox whose write paths (write.paths or write.plan_paths)
// reach the profile state folder of place, written out, through {workspace_dir} or another
// placeholder, or through a link: the literal {profile_state} is refused when the paths are
// read (sandboxPaths), this judges what they stand for. nil without a sandbox or a state folder.
func CheckProfileStateWrites(sandbox *SandboxSettings, place SandboxPlace) error {
	if sandbox == nil || place.ProfileState == "" {
		return nil
	}
	expand := place.Expander()
	for _, list := range []struct {
		name  string
		paths []string
	}{{"write.paths", sandbox.WritablePaths}, {"write.plan_paths", sandbox.PlanWritablePaths}} {
		if path, resolved := ProfileStateWrite(list.paths, expand, place.ProfileState); path != "" {
			return ProfileStateWriteError(list.name, path, resolved)
		}
	}
	return nil
}

// ProfileStateWriteError is the error of a write path that reaches the profile state folder.
func ProfileStateWriteError(list, path, resolved string) error {
	where := fmt.Sprintf("%q", path)
	if resolved != path {
		where += " (" + resolved + ")"
	}
	return fmt.Errorf("%s entry %s lies in {profile_state}, the engine's own state of the running profile; it may be read or hidden, not written", list, where)
}

// SandboxPlace is the place the config's own runs fill a sandbox's placeholders with: its
// working directory, state, data, workspace and profile state folders.
func (c SessionConfig) SandboxPlace() SandboxPlace {
	return SandboxPlace{Workspace: c.WorkingDir, CWD: c.WorkingDir, SessionDir: c.StateDir, ProfileData: c.ProfileDataDir, WorkspaceDir: c.WorkspaceDir, ProfileState: c.ProfileStateDir}
}
