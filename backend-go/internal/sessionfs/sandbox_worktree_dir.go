package sessionfs

// setWorktreeDir hands tools.native.subagent.worktree.dir to every sandbox of the session
// (SandboxSettings.WorktreeDir), so each call's sandbox can hide the other runs' worktrees
// there. It does nothing without a configured folder.
func setWorktreeDir(config *SessionConfig) {
	if config.NativeSubagent == nil || config.NativeSubagent.Worktree.Dir == "" {
		return
	}
	set := worktreeDirSetter(config.NativeSubagent.Worktree.Dir)
	set(config.Sandbox)
	if config.NativeExec != nil {
		set(config.NativeExec.Child.PlanSandbox)
	}
	for index := range config.NativeSubagent.Agents {
		set(config.NativeSubagent.Agents[index].Sandbox)
	}
	for _, choice := range config.NativeSubagent.SandboxChoices {
		set(choice.Sandbox)
	}
	if config.NativeProfileMessage != nil {
		for _, choice := range config.NativeProfileMessage.SandboxChoices {
			set(choice.Sandbox)
		}
	}
}

// setDerivedWorktreeDir does the same for the sandboxes of a toolset a sub-agent uses, which
// has no sub-agent section of its own: dir is the session's.
func setDerivedWorktreeDir(derived *SessionConfig, dir string) {
	if dir == "" {
		return
	}
	set := worktreeDirSetter(dir)
	set(derived.Sandbox)
	if derived.NativeExec != nil {
		set(derived.NativeExec.Child.PlanSandbox)
	}
}

func worktreeDirSetter(dir string) func(*SandboxSettings) {
	return func(sandbox *SandboxSettings) {
		if sandbox != nil {
			sandbox.WorktreeDir = dir
		}
	}
}
