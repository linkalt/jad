package app

import (
	"errors"
	"slices"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
)

// A profile_message target runs in its own session, but never outside the caller's sandbox
// (docs/isolation-decisions.md D20): its sandbox is narrowed by the caller's, compared with the
// paths each session fills in ({workspace} of the caller is not the target's), a target with
// no sandbox takes the caller's with the caller's paths, and a target whose own sandbox would
// reach more is refused. The narrowing is applied to the runner of the target run, after the
// target's settings are loaded, so a cached config of the target is never the narrowed one.
//
// MCP: when the narrowing changes where the target's stdio servers start (the narrowed sandbox
// covers mcp), the run lists and calls servers started in it, on a manager of that narrowing
// (runMCPManager), which lives while a run of the narrowing or what such a run left going can
// call it (mcpScopeHold); the target's shared servers, which its own runs use, stay as its
// settings start them and are not restarted by the message. An isolated target's run starts its
// own in its worktree (run_mcp.go) and stops the ones it listed from once those started. Not covered: the MCP servers of the target's agent toolsets, and a
// remote target, which runs on its own server, outside any sandbox of this one.

// confineTarget is target narrowed by the caller's sandbox, then by the sandbox template the
// call picked (chooseTargetSandbox); caller nil and choice nil leave it as it is.
//
// otherWorkspace says the target is a session of another workspace (design §29): a target with
// no sandbox of its own then takes nothing from the caller's, whose paths are the caller's
// workspace's (confineByCaller).
func confineTarget(caller *sessionfs.SandboxSettings, callerPlace sessionfs.SandboxPlace, choice *sessionfs.SandboxChoice, target sessionfs.SessionConfig, otherWorkspace bool) (sessionfs.SessionConfig, error) {
	target, err := confineByCaller(caller, callerPlace, target, otherWorkspace)
	if err != nil || choice == nil {
		return target, err
	}
	return chooseTargetSandbox(choice, target)
}

// choiceWidensError is a sandbox choice that would widen the target's run.
type choiceWidensError struct {
	choice string
	err    error
}

func (e *choiceWidensError) Error() string { return e.err.Error() }

// chooseTargetSandbox is target with the sandbox template choice narrowing its sandbox (the
// target's own, already narrowed by the caller's): the template's placeholders stand for the
// target's places, as the run fills them in. Its isolation.mode worktree makes the message's
// run work in a worktree of its own; none cannot take a target out of its worktree.
func chooseTargetSandbox(choice *sessionfs.SandboxChoice, target sessionfs.SessionConfig) (sessionfs.SessionConfig, error) {
	switch choice.Isolation.Mode {
	case sessionfs.SandboxIsolationNone:
		if target.Isolation.Mode == sessionfs.SandboxIsolationWorktree {
			return sessionfs.SessionConfig{}, &choiceWidensError{choice: choice.Name, err: errors.New(sessionfs.SandboxWidensPrefix + "isolation.mode none, and the profile runs a message in a git worktree of its own")}
		}
	case sessionfs.SandboxIsolationWorktree:
		target.Isolation = choice.Isolation
	}
	if choice.Sandbox == nil {
		return target, nil
	}
	place := target.SandboxPlace()
	narrowed, err := sessionfs.NarrowSandbox(target.Sandbox, choice.Sandbox, place.Expander(), place.Expander())
	if err == nil {
		err = refuseProfileStateWrites(narrowed, place)
	}
	if err != nil {
		return sessionfs.SessionConfig{}, &choiceWidensError{choice: choice.Name, err: err}
	}
	// The template's read-only paths are the caller's session's; the target's own session
	// file stays read-only too, as for a target that inherits the caller's sandbox.
	if target.SettingPath != "" && !slices.Contains(narrowed.ReadOnlyPaths, target.SettingPath) {
		copied := *narrowed
		copied.ReadOnlyPaths = append(append([]string(nil), narrowed.ReadOnlyPaths...), target.SettingPath)
		narrowed = &copied
	}
	return withRunSandbox(target, narrowed), nil
}

// confineByCaller is target narrowed by the caller's sandbox; caller nil leaves it as it is.
//
// A target of another workspace that has no sandbox is refused, not given the caller's: the
// caller's sandbox names the caller workspace's folders, which would be the only ones the run
// could read, and the target's own folders would be outside it; and its paths would be handed to
// a run of another workspace. A target that has one is narrowed with each side's own places.
func confineByCaller(caller *sessionfs.SandboxSettings, callerPlace sessionfs.SandboxPlace, target sessionfs.SessionConfig, otherWorkspace bool) (sessionfs.SessionConfig, error) {
	if caller == nil {
		return target, nil
	}
	callerExpand, targetPlace := callerPlace.Expander(), target.SandboxPlace()
	var confined *sessionfs.SandboxSettings
	if target.Sandbox == nil && otherWorkspace {
		return sessionfs.SessionConfig{}, errors.New(sessionfs.SandboxWidensPrefix + "the profile is in another workspace and has no sandbox of its own, so there is none to narrow by this run's sandbox; give it one that this run's sandbox covers")
	}
	if target.Sandbox == nil {
		confined = sessionfs.InheritSandbox(caller, callerExpand)
		// The caller's read-only paths are its session's; the target's own session file is
		// kept read-only too (the catalogs and the state folder are the layout's, shared).
		if target.SettingPath != "" && !slices.Contains(confined.ReadOnlyPaths, target.SettingPath) {
			confined.ReadOnlyPaths = append(append([]string(nil), confined.ReadOnlyPaths...), target.SettingPath)
		}
	} else {
		var err error
		if confined, err = sessionfs.NarrowSandbox(caller, target.Sandbox, callerExpand, targetPlace.Expander()); err != nil {
			return sessionfs.SessionConfig{}, err
		}
	}
	// The caller's write paths, filled in for its own place, may reach the target's state folder.
	if err := refuseProfileStateWrites(confined, targetPlace); err != nil {
		return sessionfs.SessionConfig{}, err
	}
	return withRunSandbox(target, confined), nil
}

// refuseProfileStateWrites refuses a narrowed sandbox whose write paths reach the state folder
// of the run's profile at place (sessionfs.CheckProfileStateWrites), as more than the run may get.
func refuseProfileStateWrites(sandbox *sessionfs.SandboxSettings, place sessionfs.SandboxPlace) error {
	if err := sessionfs.CheckProfileStateWrites(sandbox, place); err != nil {
		return errors.New(sessionfs.SandboxWidensPrefix + err.Error())
	}
	return nil
}

// withRunSandbox is config with sandbox in place of its own, handed to the tools it covers
// as the loader does, on copies of their settings so the loaded config is not changed.
func withRunSandbox(config sessionfs.SessionConfig, sandbox *sessionfs.SandboxSettings) sessionfs.SessionConfig {
	covered := func(tool string) *sessionfs.SandboxSettings {
		if sandbox.Covers(tool) {
			return sandbox
		}
		return nil
	}
	config.Sandbox = sandbox
	if config.NativeExec != nil {
		copied := *config.NativeExec
		copied.Child.Sandbox = covered("exec")
		config.NativeExec = &copied
	}
	if config.NativeToolSmith != nil {
		copied := *config.NativeToolSmith
		copied.Child.Sandbox = covered("tool_smith")
		config.NativeToolSmith = &copied
	}
	if config.ExtensionLSP != nil {
		copied := *config.ExtensionLSP
		copied.Sandbox = covered("lsp")
		config.ExtensionLSP = &copied
	}
	config.Hooks.Sandbox = covered("hooks")
	return config
}

// targetConfiner is the Confine hook of a profile_message run: the target's runner with its
// config narrowed by the caller's sandbox and the call's sandbox choice. A runner it cannot
// narrow fails the start.
func targetConfiner(caller *sessionfs.SandboxSettings, callerPlace sessionfs.SandboxPlace, choice *sessionfs.SandboxChoice, otherWorkspace bool) func(httpapi.RunSession) (httpapi.RunSession, error) {
	return func(runner httpapi.RunSession) (httpapi.RunSession, error) {
		bound, ok := runner.(boundRunner)
		if !ok {
			return nil, errors.New("the target's run cannot be confined to the caller's sandbox")
		}
		config, err := confineTarget(caller, callerPlace, choice, bound.config, otherWorkspace)
		if err != nil {
			return nil, profileSandboxError(err)
		}
		bound.config = config
		return bound, nil
	}
}

// profileSandboxError is the native error of a target that confineTarget refused: a sandbox
// choice that would widen the run names the choice.
func profileSandboxError(err error) *native.ProfileSandboxError {
	refused := &native.ProfileSandboxError{Message: err.Error()}
	var choice *choiceWidensError
	if errors.As(err, &choice) {
		refused.Choice = choice.choice
	}
	return refused
}
