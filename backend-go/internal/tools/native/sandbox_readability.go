package native

import (
	"path/filepath"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/worktree"
)

// sandboxReadScope carries the pure path inputs used to evaluate whether a
// sandbox lets a launched process read a path, without touching the filesystem,
// reading globals, or resolving symlinks.
type sandboxReadScope struct {
	workspace     string
	cwd           string
	tmp           string
	tempRoot      string
	sessionDir    string
	home          string
	gitCommonDir  string
	ownGitDir     string
	isolatedAdmin string
	workspaceDir  string
	profileState  string
}

// sandboxPathReadable reports whether target is provably readable inside a
// child process started under the effective sandbox form (the result of
// childCallSandbox, already adjusted for PlanMode and AgentDepth).
//
// The check is pure: it performs no filesystem I/O, no symlink resolution, and
// mutates no globals or sandbox settings. Any condition that depends on live
// filesystem state (such as symlinks on disk or unprovided dynamic roots) is
// omitted or handled conservatively so that the function never returns a false
// "readable" when readability cannot be proved from the policy and scope.
func sandboxPathReadable(sandbox *sessionfs.SandboxSettings, scope sandboxReadScope, target string) bool {
	if target == "" || !filepath.IsAbs(target) {
		return false
	}
	target = filepath.Clean(target)
	if sandbox == nil {
		return true
	}
	if sandbox.Backend != sessionfs.SandboxBackendBwrap && sandbox.Backend != sessionfs.SandboxBackendSeatbelt {
		return false
	}

	workspace := cleanAbsPath(scope.workspace)
	cwd := cleanAbsPath(scope.cwd)
	tmp := cleanAbsPath(scope.tmp)
	tempRoot := cleanAbsPath(scope.tempRoot)
	sessionDir := cleanAbsPath(scope.sessionDir)
	home := cleanAbsPath(scope.home)
	gitCommon := cleanAbsPath(scope.gitCommonDir)
	ownGitDir := cleanAbsPath(scope.ownGitDir)
	isolatedAdmin := cleanAbsPath(scope.isolatedAdmin)
	profileData := cleanAbsPath(sandbox.ProfileData)
	workspaceDir := cleanAbsPath(scope.workspaceDir)
	profileState := cleanAbsPath(scope.profileState)

	expand := pureSandboxExpander([]sandboxPlaceholderValue{
		{name: "{workspace}", value: workspace},
		{name: "{cwd}", value: cwd},
		{name: "{tmp}", value: tmp},
		{name: "{home}", value: home},
		{name: "{session_dir}", value: sessionDir},
		{name: sessionfs.ProfileDataPlaceholder, value: profileData},
		{name: "{git_common_dir}", value: gitCommon},
		{name: sessionfs.WorkspaceDirPlaceholder, value: workspaceDir},
		{name: sessionfs.ProfileStatePlaceholder, value: profileState},
	})

	writableSource := sandbox.WritablePaths
	if isolatedAdmin != "" {
		narrowed := make([]string, 0, len(sandbox.WritablePaths))
		for _, path := range sandbox.WritablePaths {
			rest, found := strings.CutPrefix(path, "{git_common_dir}")
			switch {
			case !found:
				narrowed = append(narrowed, path)
			case rest == "":
				narrowed = append(narrowed, isolatedAdmin)
			default:
				if gitCommon != "" {
					if full := filepath.Clean(filepath.Join(gitCommon, rest)); pathInside(full, isolatedAdmin) {
						narrowed = append(narrowed, full)
					}
				}
			}
		}
		writableSource = narrowed
	}

	writable := make([]string, 0, len(writableSource))
	for _, path := range writableSource {
		if expanded := expand(path); expanded != "" && filepath.IsAbs(expanded) {
			writable = append(writable, filepath.Clean(expanded))
		}
	}

	whole := sandbox.WholeFileSystemReadable()
	var readRoots []string
	if !whole {
		readRoots = make([]string, 0, len(sandbox.ReadPaths))
		for _, path := range sandbox.ReadPaths {
			if path == sessionfs.SandboxSystemPlaceholder {
				for _, sys := range sessionfs.SandboxSystemPaths() {
					if sys != "" && filepath.IsAbs(sys) {
						readRoots = append(readRoots, filepath.Clean(sys))
					}
				}
				continue
			}
			if expanded := expand(path); expanded != "" && filepath.IsAbs(expanded) {
				readRoots = append(readRoots, filepath.Clean(expanded))
			}
		}
	}

	visible := func(path string) bool {
		return whole || insideAny(path, readRoots) || insideAny(path, writable)
	}
	if !visible(target) {
		return false
	}

	// Fixed rules: ProfileHidden / ProfileShown.
	for _, hiddenRaw := range sandbox.ProfileHidden {
		hidden := cleanAbsPath(hiddenRaw)
		if hidden == "" {
			if hiddenRaw != "" {
				return false
			}
			continue
		}
		if !visible(hidden) {
			continue
		}
		if pathInside(target, hidden) {
			kept := false
			for _, shownRaw := range sandbox.ProfileShown {
				shown := cleanAbsPath(shownRaw)
				if shown == "" {
					continue
				}
				if _, ok := localBelow(hidden, shown); ok && pathInside(target, shown) {
					kept = true
					break
				}
			}
			if !kept {
				return false
			}
		}
	}

	// Fixed rule: sandboxTempRoot hides all other calls' {tmp} directories.
	if tempRoot != "" && pathInside(target, tempRoot) {
		if tmp == "" || tmp == tempRoot || !pathInside(tmp, tempRoot) || !pathInside(target, tmp) {
			return false
		}
	}

	// Fixed rules: git worktrees and jad-worktrees hide other runs.
	if gitCommon != "" {
		admin := filepath.Join(gitCommon, "worktrees")
		if pathInside(target, admin) {
			if ownGitDir == "" || ownGitDir == gitCommon || ownGitDir == admin || !pathInside(ownGitDir, admin) || !pathInside(target, ownGitDir) {
				return false
			}
		}
		if inOtherRun(target, filepath.Join(gitCommon, worktree.DefaultDirName), workspace) {
			return false
		}
	}
	// The configured worktree folder (SandboxSettings.WorktreeDir) hides other runs the same way.
	if dir := cleanAbsPath(sandbox.WorktreeDir); dir != "" && dir != workspace && inOtherRun(target, dir, workspace) {
		return false
	}

	// User and fixed HidePaths run last and override read, write, and kept roots.
	for _, raw := range sandbox.HidePaths {
		expanded := expand(raw)
		if expanded == "" {
			continue
		}
		if !filepath.IsAbs(expanded) {
			return false
		}
		if pathInside(target, filepath.Clean(expanded)) {
			return false
		}
	}

	return true
}

type sandboxPlaceholderValue struct {
	name  string
	value string
}

func pureSandboxExpander(entries []sandboxPlaceholderValue) func(string) string {
	pairs := make([]string, 0, 2*len(entries))
	for _, entry := range entries {
		pairs = append(pairs, entry.name, entry.value)
	}
	replacer := strings.NewReplacer(pairs...)
	return func(value string) string {
		for _, entry := range entries {
			if strings.Contains(value, entry.name) && entry.value == "" {
				return ""
			}
		}
		return replacer.Replace(value)
	}
}

func cleanAbsPath(path string) string {
	if path == "" || !filepath.IsAbs(path) {
		return ""
	}
	return filepath.Clean(path)
}

// inOtherRun reports whether target lies in runs, the folder that holds one worktree per run,
// outside the run that holds workspace (the one the sandbox keeps).
func inOtherRun(target, runs, workspace string) bool {
	if !pathInside(target, runs) {
		return false
	}
	if workspace != "" && workspace != runs && pathInside(workspace, runs) {
		if rel, err := filepath.Rel(runs, workspace); err == nil {
			first, _, _ := strings.Cut(rel, string(filepath.Separator))
			if first != "" && first != "." && first != ".." {
				return !pathInside(target, filepath.Join(runs, first))
			}
		}
	}
	return true
}
