package sessionfs

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

// Isolation values of an agent: "none" runs the child in the session's working directory,
// "worktree" in a git worktree of its own whose changes come back as a branch.
const (
	SubagentIsolationNone     = "none"
	SubagentIsolationWorktree = "worktree"
)

const (
	defaultNativeSubagentWorktreeGit          = "git"
	defaultNativeSubagentWorktreeBranchPrefix = "jad/"
	defaultNativeSubagentWorktreeAuthorName   = "jad"
	defaultNativeSubagentWorktreeAuthorEmail  = "jad@localhost"
	defaultNativeSubagentWorktreeTimeoutMS    = int64(60_000)
	maxNativeSubagentWorktreeTimeoutMS        = int64(600_000)
	defaultNativeSubagentWorktreeCollectTries = 3
	maxNativeSubagentWorktreeCollectTries     = 100
	defaultNativeSubagentWorktreeGCIntervalMS = int64(300_000)
	maxNativeSubagentWorktreeGCIntervalMS     = int64(86_400_000)
)

var nativeSubagentWorktreeKeys = []string{"dir", "branch_prefix", "git", "author_name", "author_email", "commit_hooks", "timeout_ms", "collect_attempts", "base_cache_gc_interval_ms"}

// NativeSubagentWorktreeSettings configure the git worktrees of the agents with isolation
// worktree.
type NativeSubagentWorktreeSettings struct {
	// Dir holds one worktree folder per run, absolute; empty means a folder inside the
	// repository's git directory, where the session's search tools never look.
	Dir string
	// BranchPrefix starts each run's branch name; the run id follows it.
	BranchPrefix string
	// Git is the git executable.
	Git string
	// AuthorName and AuthorEmail sign the commit of a run's changes when the repository
	// has no identity of its own.
	AuthorName  string
	AuthorEmail string
	// CommitHooks runs the repository's commit hooks for that commit.
	CommitHooks bool
	// TimeoutMS bounds each git command, and the start and the stop of an overlay run's holder.
	TimeoutMS int64
	// CollectAttempts is how many times jad tries to collect a run's work (commit it and
	// import it into the repository) before it keeps the folders for manual recovery: the
	// first try when the run ends, then one at each server start and each later isolated run.
	CollectAttempts int
	// BaseCacheGCIntervalMS is how often the overlay folders crashed creations left and the
	// unheld base checkouts of a repository the server's isolated runs use are removed
	// (worktree.Sweep); 0 sweeps only at server start.
	BaseCacheGCIntervalMS int64
}

// DefaultNativeSubagentWorktreeSettings are the settings of a section without worktree.
func DefaultNativeSubagentWorktreeSettings() NativeSubagentWorktreeSettings {
	return NativeSubagentWorktreeSettings{
		BranchPrefix: defaultNativeSubagentWorktreeBranchPrefix,
		Git:          defaultNativeSubagentWorktreeGit,
		AuthorName:   defaultNativeSubagentWorktreeAuthorName,
		AuthorEmail:  defaultNativeSubagentWorktreeAuthorEmail,
		TimeoutMS:    defaultNativeSubagentWorktreeTimeoutMS,

		CollectAttempts:       defaultNativeSubagentWorktreeCollectTries,
		BaseCacheGCIntervalMS: defaultNativeSubagentWorktreeGCIntervalMS,
	}
}

// Isolated reports whether the agent's runs work in a git worktree of their own.
func (a NativeSubagentAgent) Isolated() bool { return a.Isolation == SubagentIsolationWorktree }

// ChangesWorkspace reports whether a run of the agent can change the session's own files:
// it can change files, does not work in a worktree of its own, and its sandbox does not keep
// it to scratch (SandboxReader).
func (a NativeSubagentAgent) ChangesWorkspace() bool {
	return a.ChangesFiles() && !a.Isolated() && !a.SandboxReader()
}

// SandboxReader reports whether the agent's own sandbox makes it a reader whatever its tools:
// an enforcing backend (bwrap or seatbelt, as for exec's read_only) whose write paths, in both
// forms, are all inside {tmp}, that covers each tool of the agent that starts processes (exec,
// tool_smith; one it does not cover runs outside it), and no profile_message in its catalog,
// which would start a run in another session (docs/isolation-sandbox-design.md §14.3). Such a
// child is scheduled, handed off and checkpointed like a reader: by its environment, not by a
// promise.
func (a NativeSubagentAgent) SandboxReader() bool {
	sandbox := a.Sandbox
	if sandbox == nil || !a.NoProfileMessage || (sandbox.Backend != SandboxBackendBwrap && sandbox.Backend != SandboxBackendSeatbelt) {
		return false
	}
	for _, tool := range sandboxedChangeTools {
		if (a.ToolsUnrestricted() || containsString(a.Tools, tool)) && !sandbox.Covers(tool) {
			return false
		}
	}
	for _, path := range append(append([]string(nil), sandbox.WritablePaths...), sandbox.PlanWritablePaths...) {
		if path != "{tmp}" && !strings.HasPrefix(path, "{tmp}/") {
			return false
		}
	}
	return true
}

// subagentIsolation reads an agent's isolation key; absent or null is none. An agent that
// cannot change files has nothing to isolate, so worktree is refused for it.
func subagentIsolation(fields map[string]json.RawMessage, agent NativeSubagentAgent, settingPath, section string) (string, error) {
	value, err := optionalSubagentString(fields, "isolation", settingPath, section)
	if err != nil {
		return "", err
	}
	switch value {
	case "", SubagentIsolationNone:
		return "", nil
	case SubagentIsolationWorktree:
		if !agent.ChangesFiles() {
			return "", configError("%s: %s.isolation worktree needs a tool that changes files (%s) in tools, or no tools list (an mcp: tool does not count: its server cannot be moved into a worktree)", settingPath, section, strings.Join(agentChangeTools, ", "))
		}
		return value, nil
	}
	return "", configError("%s: %s.isolation must be %q or %q", settingPath, section, SubagentIsolationNone, SubagentIsolationWorktree)
}

// normalizeNativeSubagentWorktree reads tools.native.subagent.worktree. A relative dir is
// taken from the session's working directory.
func normalizeNativeSubagentWorktree(raw json.RawMessage, cwd, settingPath string) (NativeSubagentWorktreeSettings, error) {
	settings := DefaultNativeSubagentWorktreeSettings()
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return settings, nil
	}
	const section = "tools.native.subagent.worktree"
	fields, err := decodeConfigObject(raw, settingPath+": "+section)
	if err != nil {
		return NativeSubagentWorktreeSettings{}, configError("%s: %s must be an object", settingPath, section)
	}
	for key := range fields {
		if !containsString(nativeSubagentWorktreeKeys, key) {
			return NativeSubagentWorktreeSettings{}, unsupportedToolKey(settingPath+": "+section, key, nativeSubagentWorktreeKeys, "")
		}
	}
	dir, err := optionalSubagentString(fields, "dir", settingPath, section)
	if err != nil {
		return NativeSubagentWorktreeSettings{}, err
	}
	if dir != "" {
		dir = expandHome(dir)
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		settings.Dir = filepath.Clean(dir)
	}
	for _, text := range []struct {
		name   string
		target *string
	}{{"branch_prefix", &settings.BranchPrefix}, {"git", &settings.Git}, {"author_name", &settings.AuthorName}, {"author_email", &settings.AuthorEmail}} {
		value, err := optionalSubagentString(fields, text.name, settingPath, section)
		if err != nil {
			return NativeSubagentWorktreeSettings{}, err
		}
		if value != "" {
			*text.target = value
		}
	}
	if strings.ContainsAny(settings.BranchPrefix, " ~^:?*[\\") || strings.Contains(settings.BranchPrefix, "..") || strings.HasPrefix(settings.BranchPrefix, "-") || strings.HasPrefix(settings.BranchPrefix, "/") {
		return NativeSubagentWorktreeSettings{}, configError("%s: %s.branch_prefix %q cannot start a git branch name", settingPath, section, settings.BranchPrefix)
	}
	if settings.CommitHooks, err = bashBool(fields, "commit_hooks", false, settingPath+": "+section); err != nil {
		return NativeSubagentWorktreeSettings{}, err
	}
	if settings.TimeoutMS, err = configuredInteger(fields, "timeout_ms", defaultNativeSubagentWorktreeTimeoutMS, 1000, maxNativeSubagentWorktreeTimeoutMS, settingPath, section); err != nil {
		return NativeSubagentWorktreeSettings{}, err
	}
	tries, err := configuredInteger(fields, "collect_attempts", defaultNativeSubagentWorktreeCollectTries, 1, maxNativeSubagentWorktreeCollectTries, settingPath, section)
	if err != nil {
		return NativeSubagentWorktreeSettings{}, err
	}
	settings.CollectAttempts = int(tries)
	if settings.BaseCacheGCIntervalMS, err = configuredInteger(fields, "base_cache_gc_interval_ms", defaultNativeSubagentWorktreeGCIntervalMS, 0, maxNativeSubagentWorktreeGCIntervalMS, settingPath, section); err != nil {
		return NativeSubagentWorktreeSettings{}, err
	}
	return settings, nil
}

// sandboxedChangeTools are the change tools whose processes a sandbox confines when its tools
// list names them (subagent and profile_message start runs, not processes).
var sandboxedChangeTools = []string{"exec", "tool_smith"}
