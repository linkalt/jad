package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/worktree"
)

// DelegatedWorktree is the git worktree a delegated profile run works in: the run that a
// profile_message starts in a profile whose sandbox.isolation.mode is worktree
// (docs/isolation-sandbox-design.md §9.7). It is made and finished like a sub-agent's
// (openWorktree, closeWorktree), and its result carries the same worktree_* lines.
//
// While the run goes the worktree is recorded in the target session's state folder, so a
// server that stops meanwhile finishes it at its next start (RecoverDelegatedWorktrees).
type DelegatedWorktree struct {
	tree *worktree.Tree
	// record is the file the worktree is recorded in; empty without one.
	record string
	// mcp is the run's own MCP servers (StartMCP); stopped before the worktree is finished.
	mcp *runMCP
}

// DelegatedWorktreeResult is what the end of a delegated run's worktree is reported as.
type DelegatedWorktreeResult struct {
	// Information are the worktree_* lines of the profile_message result; Text is them as
	// one line, for an async handle's summary.
	Information []tools.Information
	Text        string
	v2          *worktreeV2
}

// OpenDelegatedWorktree creates the run's worktree from the repository that holds
// execution.WorkspaceRoot and points execution at it, as openWorktree does for a sub-agent.
// settings are the target's tools.native.subagent settings (nil takes the defaults of its
// worktree key); isolation.Base "working" starts the run from the session's uncommitted
// files. The worktree is recorded in stateDir, the target session's state folder, with
// message, the commit message its work gets if a restart has to finish it; an empty stateDir
// keeps no record.
func OpenDelegatedWorktree(ctx context.Context, settings *sessionfs.NativeSubagentSettings, isolation sessionfs.SandboxIsolation, execution *tools.ExecutionContext, stateDir, message string) (*DelegatedWorktree, error) {
	var worktreeSettings sessionfs.NativeSubagentWorktreeSettings
	if settings != nil {
		worktreeSettings = settings.Worktree
	}
	// A collection that failed before is tried again first (RecoverDelegatedWorktrees).
	RecoverDelegatedWorktrees(context.WithoutCancel(ctx), stateDir, settings, nil)
	options := worktreeOptions(worktreeSettings)
	if isolation.Base == sessionfs.SandboxIsolationBaseWorking {
		options.Base = worktree.BaseWorking
	}
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return nil, fmt.Errorf("name the run's worktree: %w", err)
	}
	parentRoot := execution.WorkspaceRoot
	tree, holder, err := openIsolatedTree(ctx, options, isolation.Materialize, isolation.SharePaths, executionSandbox(*execution), parentRoot, "profile-"+hex.EncodeToString(random), "")
	if err != nil {
		return nil, err
	}
	record, err := writeDelegatedWorktreeRecord(stateDir, tree, message)
	if err != nil {
		// Without a record a restart could not finish the worktree, so the run does not start.
		holder.stop()
		if finishErr := tree.Remove(context.WithoutCancel(ctx)); finishErr != nil {
			return nil, fmt.Errorf("%w (and the new worktree at %s could not be removed: %v)", err, tree.Path, finishErr)
		}
		return nil, err
	}
	if execution.WorkspaceOrigin == "" {
		execution.WorkspaceOrigin = parentRoot
	}
	execution.WorkspaceRoot = tree.Workspace
	execution.PathScope = movedScope(execution.PathScope, parentRoot, tree.Workspace)
	registerIsolatedRun(tree)
	if holder != nil {
		attachHolder(tree, holder)
	}
	opened := &DelegatedWorktree{tree: tree, record: record}
	execution.MCPRoute, opened.mcp = openRunMCP(tree, execution.WorkspaceOrigin, delegatedMCPRecorder(record))
	return opened, nil
}

// Sandbox is sandbox for the run's calls moved from origin (the session's own folder) into the
// worktree (worktreeSandbox); workspaceDir is the workspace folder W that {workspace_dir}
// stands for. Nil stays nil.
func (d *DelegatedWorktree) Sandbox(sandbox *sessionfs.SandboxSettings, origin, workspaceDir string) *sessionfs.SandboxSettings {
	return worktreeSandbox(sandbox, origin, workspaceDir, d.tree.Workspace)
}

// worktreeSandbox is sandbox for a run moved from origin into the worktree workspace to, as a
// copy (the caller's sandbox is never changed). A placeholder such as {workspace} is filled in
// with the worktree already; an absolute path is what a target that inherits its caller's
// sandbox carries (D20), and {workspace_dir} (workspaceDir, origin when empty) stays the
// workspace folder W. So the run writes in its worktree, never in the session's folder or W:
//
//   - a write path inside origin, written out, through {workspace_dir} or through a link, is
//     moved into the worktree;
//   - a write path that holds origin (such as {workspace_dir} for a session in W or W/sub)
//     becomes the worktree (what it allowed beside origin is left out: an isolated run writes
//     only where its work is collected from);
//   - a write path through {workspace_dir}, or one inside W, outside origin is left out;
//   - a read path inside origin is moved into the worktree, not kept: a run whose sandbox
//     pinned the session's folder as readable reads its worktree, not the session's other
//     files (SEC-12); the repository's git folder stays readable when that path held it, as the
//     worktree's git commands (and the collection of its work) read it; a read path that
//     holds origin is kept;
//   - hidden and read-only paths inside origin are kept and also moved, so the worktree's
//     copy of a hidden or read-only file stays so.
//
// The data folder stays the workspace's own and read-only: an isolated run writes only in its
// worktree (decider S2), so no {profile_data} is filled and nothing is bound writable.
func worktreeSandbox(sandbox *sessionfs.SandboxSettings, origin, workspaceDir, to string) *sessionfs.SandboxSettings {
	if sandbox == nil {
		return nil
	}
	if workspaceDir == "" {
		workspaceDir = origin
	}
	origins, workspaces := ruleForms(origin), ruleForms(workspaceDir)
	// hostForms are the forms of path as a host folder (written out and with its links
	// resolved), none for a placeholder the run fills in; named says {workspace_dir} led to it.
	hostForms := func(path string) (forms []string, named bool) {
		if strings.Contains(path, sessionfs.WorkspaceDirPlaceholder) {
			path, named = strings.ReplaceAll(path, sessionfs.WorkspaceDirPlaceholder, workspaceDir), true
		}
		if strings.Contains(path, "{") || !filepath.IsAbs(path) {
			return nil, named
		}
		return ruleForms(path), named
	}
	// inside is the moved form of path when one of its forms lies in origin.
	inside := func(forms []string) (string, bool) {
		for _, form := range forms {
			if withinAny(origins, form) {
				return movePath(origins, to, form), true
			}
		}
		return "", false
	}
	writes := func(paths []string) []string {
		var moved []string
		for _, path := range paths {
			forms, named := hostForms(path)
			if forms == nil && !named {
				moved = appendNew(moved, path)
				continue
			}
			if movedPath, ok := inside(forms); ok {
				moved = appendNew(moved, movedPath)
				continue
			}
			switch {
			case slices.ContainsFunc(forms, func(form string) bool { return holdsAny(form, origins) }):
				moved = appendNew(moved, to)
			case named || slices.ContainsFunc(forms, func(form string) bool { return withinAny(workspaces, form) }):
				// W outside the session's folder: not the run's to write.
			default:
				moved = appendNew(moved, path)
			}
		}
		return moved
	}
	gitDir, gitKnown := "", false
	reads := func(paths []string) []string {
		var moved []string
		for _, path := range paths {
			if forms, _ := hostForms(path); forms != nil {
				if movedPath, ok := inside(forms); ok {
					moved = appendNew(moved, movedPath)
					if !gitKnown {
						gitDir, gitKnown = sessionfs.GitCommonDir(origin), true
					}
					if gitDir != "" && slices.ContainsFunc(forms, func(form string) bool { return holdsAny(form, ruleForms(gitDir)) }) {
						moved = appendNew(moved, gitDir)
					}
					continue
				}
			}
			moved = appendNew(moved, path)
		}
		return moved
	}
	alsoMoved := func(paths []string) []string {
		var moved []string
		for _, path := range paths {
			moved = appendNew(moved, path)
			if forms, _ := hostForms(path); forms != nil {
				if movedPath, ok := inside(forms); ok {
					moved = appendNew(moved, movedPath)
				}
			}
		}
		return moved
	}
	copied := *sandbox
	copied.WritablePaths = writes(sandbox.WritablePaths)
	copied.PlanWritablePaths = writes(sandbox.PlanWritablePaths)
	if sandbox.ReadPaths != nil {
		copied.ReadPaths = reads(sandbox.ReadPaths)
	}
	copied.HidePaths = alsoMoved(sandbox.HidePaths)
	copied.ReadOnlyPaths = alsoMoved(sandbox.ReadOnlyPaths)
	copied.SealedPaths = alsoMoved(sandbox.SealedPaths)
	copied.SealedInner = alsoMoved(sandbox.SealedInner)
	copied.ProfileHidden = alsoMoved(sandbox.ProfileHidden)
	copied.ProfileShown = alsoMoved(sandbox.ProfileShown)
	copied.ProfileData = ""
	return &copied
}

// ruleForms are path cleaned and, when a link leads elsewhere, its resolved form
// (sessionfs.CanonicalRulePath).
func ruleForms(path string) []string {
	forms := []string{filepath.Clean(path)}
	if canonical := sessionfs.CanonicalRulePath(path); canonical != forms[0] {
		forms = append(forms, canonical)
	}
	return forms
}

// holdsAny reports whether one of paths lies inside root.
func holdsAny(root string, paths []string) bool {
	for _, path := range paths {
		if sessionfs.PathWithin(root, path) {
			return true
		}
	}
	return false
}

func appendNew(list []string, value string) []string {
	if slices.Contains(list, value) {
		return list
	}
	return append(list, value)
}

// Close commits what the run left in the worktree (in the run's sandbox, from execution:
// the context the run's tools had) and removes the folder; the branch stays when the run
// changed something. Call it once nothing of the run works in the folder any more.
func (d *DelegatedWorktree) Close(ctx context.Context, execution tools.ExecutionContext, message string) DelegatedWorktreeResult {
	defer forgetIsolatedRun(d.tree)
	// The run's MCP and language servers stop before what the run left is collected.
	d.mcp.end()
	languageServers.shutdownRoot(d.tree.Path)
	outcome, err := finishIsolatedTree(context.WithoutCancel(ctx), d.tree, message, func() worktree.Launcher { return collectLauncher(execution, d.tree) }, holderExecutable(executionSandbox(execution)), d.tree.Timeout())
	if d.record != "" {
		if outcome.Kept {
			// The collection failed: the folders are kept and so is the record, which a later
			// start or run tries again from (RecoverDelegatedWorktrees); the caller is told the
			// path now.
			if kept, readErr := readDelegatedWorktreeRecord(d.record); readErr == nil {
				_ = keepDelegatedWorktreeRecord(d.record, kept, 1, fmt.Sprint(err))
			}
		} else {
			_ = os.Remove(d.record)
		}
	}
	record := worktreeRecord(outcome)
	if err != nil {
		record.Error = boundedReason(err.Error())
	}
	if outcome.Kept {
		record.Path = d.tree.Path
	}
	view := subagentRunView{worktree: &record}
	return DelegatedWorktreeResult{Information: worktreeInformation(view), Text: worktreeText(view), v2: worktreeHead(&record)}
}
