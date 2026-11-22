package native

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"jad/backend-go/internal/execenv"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// execContextOptions are the execenv options exec builds its context environment with: the
// registered providers, os.Stat, atomic writes and the default logger. Tests replace it to
// inject providers or write failures.
var execContextOptions = execenv.Options{}

// execContextProviders are the providers exec's context environment comes from.
func execContextProviders() []execenv.Provider {
	if execContextOptions.Providers != nil {
		return execContextOptions.Providers
	}
	return execenv.Providers
}

// execContextReserved are the names of exec's context contract (every registered variable,
// JAD_ENV_VERSION and JAD_CONTEXT_FILE): a fresh start removes them from the configured
// environment before the generated values are added (design §8.2).
func execContextReserved() []string {
	return execenv.ReservedNames(execContextProviders())
}

// execContextEnvironment builds the call's JAD_* context variables (design §5), writes the
// manifest and snapshots into workDir, and returns the variables whose files were written. It
// never fails the call: a provider or write failure only leaves its variables out (logged by
// execenv), and anything unexpected leaves every generated variable out with one warning.
// A standby handover calls it too, for the standby's directory, just before the code goes in
// (design §9): its result is the environment the standby must have been started with.
func execContextEnvironment(workDir string, execution tools.ExecutionContext, ownerPlanMode bool, apiKeyEnv string, sandbox *sessionfs.SandboxSettings, place sandboxPlace) (environment map[string]string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logger := execContextOptions.Logger
			if logger == nil {
				logger = slog.Default()
			}
			logger.Warn("exec context environment failed", "call_id", execution.CallID, "error", recovered)
			environment = nil
		}
	}()
	result := execenv.BuildWithOptions(execContextSource(execution, ownerPlanMode, apiKeyEnv, sandbox, place), execContextOptions)
	environment = result.Env(workDir)
	written := result.Write(workDir)
	for _, name := range written.Unset {
		delete(environment, name)
	}
	return environment
}

// execContextStandbyEnvironment is the context environment a standby of the call starts
// with, for the standby's directory (design §9, decision P11): the same variables as
// execContextEnvironment, built once for the call, with nothing written; the manifest and
// snapshots are written at handover. Passing standbyKeyDir gives the placeholder form of the
// key. The build is quiet, since the handover or the fresh start of the call builds again and
// reports any failure once; anything unexpected gives no variables.
func execContextStandbyEnvironment(execution tools.ExecutionContext, ownerPlanMode bool, apiKeyEnv string, sandbox *sessionfs.SandboxSettings, place sandboxPlace) func(workDir string) map[string]string {
	built, ok := func() (result execenv.Result, ok bool) {
		defer func() {
			if recover() != nil {
				ok = false
			}
		}()
		options := execContextOptions
		options.Logger = slog.New(slog.DiscardHandler)
		return execenv.BuildWithOptions(execContextSource(execution, ownerPlanMode, apiKeyEnv, sandbox, place), options), true
	}()
	if !ok {
		return func(string) map[string]string { return nil }
	}
	return built.Env
}

// execContextSource is what the call's context environment is built from.
func execContextSource(execution tools.ExecutionContext, ownerPlanMode bool, apiKeyEnv string, sandbox *sessionfs.SandboxSettings, place sandboxPlace) execenv.Source {
	return execenv.Source{
		Run:           execution.Run,
		Round:         execution.Round,
		WorkRoot:      execution.WorkspaceRoot,
		AgentDepth:    execution.AgentDepth,
		OwnerPlanMode: ownerPlanMode,
		Executable:    jadExecutable(),
		Readable:      execPathReadable(sandbox, place),
		Secrets:       execContextSecrets(apiKeyEnv, execution),
	}
}

// execContextSecrets are the resolved values of the model keys and the server token, which
// never appear in a manifest or snapshot.
func execContextSecrets(apiKeyEnv string, execution tools.ExecutionContext) []string {
	var secrets []string
	for _, name := range append(callModelKeys(apiKeyEnv, execution), "JAD_API_TOKEN") {
		if name == "" {
			continue
		}
		if value := os.Getenv(name); value != "" && !slices.Contains(secrets, value) {
			secrets = append(secrets, value)
		}
	}
	return secrets
}

// jadExecutable is the running jad binary, absolute and resolved through symlinks, or ""
// when it cannot be found (decision DD22). It is the one source of that path for exec: the
// sandbox read entry (sandboxWithExecutable) and JAD_EXECUTABLE both use it. The network
// forwarder keeps finding its binary itself (sandboxedLaunch).
var jadExecutable = sync.OnceValue(func() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(real) {
		return ""
	}
	return real
})

// sandboxWithExecutable is the sandbox an exec call starts in at place, so that its code can
// run jad (JAD_EXECUTABLE): sandboxWithReadPath of exe, the one file.
func sandboxWithExecutable(sandbox *sessionfs.SandboxSettings, place sandboxPlace, exe string) *sessionfs.SandboxSettings {
	return sandboxWithReadPath(sandbox, place, exe)
}

// sandboxWithReadPath is the sandbox a child starts in at place, so that it can read path:
// sandbox itself when path is empty, not absolute or has a "{" (it could read as a
// placeholder when the read paths are expanded), the backend is neither bwrap nor seatbelt,
// the read paths are whole, or path is readable already; otherwise a copy (never the
// original, decision N7) whose read paths also list path. bwrap binds it and seatbelt allows
// it from the read paths like any other, and execPathReadable judges the same settings, so
// path is readable exactly where it is bound. A link on the way to path is followed: the
// place it leads to is listed too (sandboxReadForms), as the bind is made there. A hidden path
// or fixed rule that covers path or a folder above it wins: the copy is dropped and path stays
// unreadable, a hidden profile folder (hidden only where it is readable itself) included.
func sandboxWithReadPath(sandbox *sessionfs.SandboxSettings, place sandboxPlace, path string) *sessionfs.SandboxSettings {
	if path == "" || !filepath.IsAbs(path) || strings.Contains(path, "{") || sandbox.WholeFileSystemReadable() {
		return sandbox
	}
	if sandbox.Backend != sessionfs.SandboxBackendBwrap && sandbox.Backend != sessionfs.SandboxBackendSeatbelt {
		return sandbox
	}
	if execPathReadable(sandbox, place)(path) {
		return sandbox
	}
	forms, ok := sandboxReadForms(sandbox, place, path)
	if !ok {
		return sandbox
	}
	form := *sandbox
	form.ReadPaths = append(slices.Clone(sandbox.ReadPaths), forms...)
	if profileHiddenForms(&form, place, forms) || !execPathReadable(&form, place)(path) {
		return sandbox
	}
	return &form
}

// sandboxReadForms are the places a read path names for the sandbox: path as it is and,
// where a link on the way leads elsewhere (a macOS /var folder, a workspace reached through a
// link), the place it ends, where bwrap binds and the child sees it. ok is false where a
// link a writable root holds leads away, since the child could have made or changed that link
// and would be shown whatever it points at (as sandboxReadRoots leaves such a read path out),
// and where the part of path that exists does not resolve. The part of path not made yet is
// kept as written.
func sandboxReadForms(sandbox *sessionfs.SandboxSettings, place sandboxPlace, path string) (forms []string, ok bool) {
	path = filepath.Clean(path)
	existing := path
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return nil, false
		}
		existing = parent
	}
	writable := sandboxWritableRoots(sandboxWritePaths(sandbox.WritablePaths, place), sandboxExpander(place))
	_, controlled, resolves := resolveThrough(existing, writable)
	if !resolves {
		return nil, false
	}
	real := sessionfs.ResolveExisting(path)
	if real == path {
		return []string{path}, true
	}
	if controlled {
		return nil, false
	}
	return []string{path, real}, true
}

// profileHiddenForms is whether any of forms lies in a hidden profile folder of sandbox (as
// sandboxResolvedForm lists them, links resolved) outside its shown folders.
func profileHiddenForms(sandbox *sessionfs.SandboxSettings, place sandboxPlace, forms []string) bool {
	judged := sandboxResolvedForm(sandbox, place)
	for _, form := range forms {
		if profileHiddenCovers(judged, form) {
			return true
		}
	}
	return false
}

// sandboxWithSpillDir is the sandbox a call starts in at place, so that it can read the
// files its output spills to (cut.full) where its read paths leave them out, as when the
// tool storage under W/.jad/state is outside a working directory below W: sandboxWithReadPath
// of the spill folder alone (spill.storage_dir, relative to the workspace root as the spill
// writer takes it), never the profile state folder around it (design D5, D7). The folder is
// read-only to the child: jad writes it, from outside. It is made before the child starts,
// since a folder that does not exist then is not bound, and only where the child would then
// read it: neither a hidden path (as configured or through links), a hidden profile folder
// nor a profile-own folder gets a folder made. sandbox itself when spill is off or uses the
// older stdout_full and stderr_full templates.
func sandboxWithSpillDir(sandbox *sessionfs.SandboxSettings, place sandboxPlace, spill sessionfs.NativeBashSpillSettings, profileOwnRoots []string) *sessionfs.SandboxSettings {
	if !spill.Enabled || spill.StorageDir == "" || strings.Contains(spill.StorageDir, "{") || sandbox.WholeFileSystemReadable() {
		return sandbox
	}
	if sandbox.Backend != sessionfs.SandboxBackendBwrap && sandbox.Backend != sessionfs.SandboxBackendSeatbelt {
		return sandbox
	}
	dir := spill.StorageDir
	if !filepath.IsAbs(dir) {
		if place.workspace == "" {
			return sandbox
		}
		dir = filepath.Join(place.workspace, dir)
	}
	dir = filepath.Clean(dir)
	if _, root := sessionfs.ProfileOwnTarget(profileOwnRoots, dir); root != "" {
		return sandbox
	}
	if execPathReadable(sandbox, place)(dir) {
		return sandbox
	}
	forms, ok := sandboxReadForms(sandbox, place, dir)
	if !ok {
		return sandbox
	}
	form := *sandbox
	form.ReadPaths = append(slices.Clone(sandbox.ReadPaths), forms...)
	if profileHiddenForms(&form, place, forms) {
		// A hidden profile folder is hidden only where it is readable itself, so a folder
		// inside it bound alone would show; it is not bound.
		return sandbox
	}
	if _, err := os.Lstat(dir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return sandbox
		}
		judged := sandboxResolvedForm(&form, place)
		raw, resolved := sandboxReadScopes(place)
		if !sandboxPathReadable(judged, raw, dir) || !sandboxPathReadable(judged, resolved, forms[len(forms)-1]) {
			return sandbox
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return sandbox
		}
	}
	return sandboxWithReadPath(sandbox, place, dir)
}

// profileHiddenCovers is whether path lies in one of the sandbox's hidden profile folders
// outside the shown ones inside it.
func profileHiddenCovers(sandbox *sessionfs.SandboxSettings, path string) bool {
	for _, hidden := range sandbox.ProfileHidden {
		if !pathInside(path, hidden) {
			continue
		}
		shown := false
		for _, kept := range sandbox.ProfileShown {
			if pathInside(kept, hidden) && pathInside(path, kept) {
				shown = true
				break
			}
		}
		if !shown {
			return true
		}
	}
	return false
}

// execPathReadable is whether the child started in sandbox at place can read a path
// (decision N8): sandboxPathReadable must hold both for the cleaned path and for its
// symlink-resolved form, each against scope inputs in the same form, with the hidden paths
// listed both as configured and resolved. A path that does not resolve is not readable.
func execPathReadable(sandbox *sessionfs.SandboxSettings, place sandboxPlace) func(string) bool {
	if sandbox != nil && sandbox.Backend != sessionfs.SandboxBackendBwrap && sandbox.Backend != sessionfs.SandboxBackendSeatbelt {
		return func(string) bool { return false }
	}
	var form *sessionfs.SandboxSettings
	var raw, resolved sandboxReadScope
	if sandbox != nil {
		form = sandboxResolvedForm(sandbox, place)
		raw, resolved = sandboxReadScopes(place)
	}
	return func(path string) bool {
		if path == "" || !filepath.IsAbs(path) {
			return false
		}
		clean := filepath.Clean(path)
		real, err := filepath.EvalSymlinks(clean)
		if err != nil {
			return false
		}
		return sandboxPathReadable(form, raw, clean) && sandboxPathReadable(form, resolved, real)
	}
}

// sandboxReadScopes are the scope inputs the enforcement code uses for place (bwrapArguments,
// sandboxFixedRules), as given and with every path resolved through symlinks where it
// resolves.
func sandboxReadScopes(place sandboxPlace) (raw, resolved sandboxReadScope) {
	home, _ := os.UserHomeDir()
	tmp := place.tmp
	if tmp == "" {
		tmp = os.TempDir()
	}
	common := gitCommonDir(place.workspace)
	raw = sandboxReadScope{
		workspace:    place.workspace,
		cwd:          place.cwd,
		tmp:          tmp,
		tempRoot:     sandboxTempRoot(),
		sessionDir:   place.sessionDir,
		home:         home,
		workspaceDir: place.workspaceDir,
		profileState: place.profileState,
	}
	if common != "" {
		raw.gitCommonDir = common
		raw.ownGitDir = workspaceGitDir(place.workspace, common)
	}
	if run, ok := isolatedRunOf(place.workspace); ok {
		raw.isolatedAdmin = run.admin
	}
	resolved = sandboxReadScope{
		workspace:     resolvedOr(raw.workspace),
		cwd:           resolvedOr(raw.cwd),
		tmp:           resolvedOr(raw.tmp),
		tempRoot:      resolvedOr(raw.tempRoot),
		sessionDir:    resolvedOr(raw.sessionDir),
		home:          resolvedOr(raw.home),
		gitCommonDir:  resolvedOr(raw.gitCommonDir),
		isolatedAdmin: resolvedOr(raw.isolatedAdmin),
		workspaceDir:  resolvedOr(raw.workspaceDir),
		profileState:  resolvedOr(raw.profileState),
	}
	if resolved.gitCommonDir != "" {
		resolved.ownGitDir = resolvedOr(workspaceGitDir(place.workspace, resolved.gitCommonDir))
	}
	return raw, resolved
}

// sandboxResolvedForm is a copy of sandbox (never the original, decision N7) whose hidden
// paths also name their expanded and symlink-resolved forms, and whose profile-shown paths
// keep only the ones the enforcement keeps (sandboxProfileRules), in both forms.
func sandboxResolvedForm(sandbox *sessionfs.SandboxSettings, place sandboxPlace) *sessionfs.SandboxSettings {
	form := *sandbox
	expand := sandboxExpander(place)
	hide := slices.Clone(sandbox.HidePaths)
	for _, path := range sandbox.HidePaths {
		expanded := expand(path)
		if expanded == "" || !filepath.IsAbs(expanded) {
			continue
		}
		hide = appendNew(hide, filepath.Clean(expanded))
		if real, err := filepath.EvalSymlinks(expanded); err == nil {
			hide = appendNew(hide, real)
		}
	}
	form.HidePaths = hide
	hidden := slices.Clone(sandbox.ProfileHidden)
	for _, path := range sandbox.ProfileHidden {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			hidden = appendNew(hidden, real)
		}
	}
	form.ProfileHidden = hidden
	var shown []string
	for _, path := range sandbox.ProfileShown {
		kept, forms := true, []string{path}
		for _, root := range sandbox.ProfileHidden {
			relative, below := localBelow(root, path)
			if !below {
				continue
			}
			real, err := filepath.EvalSymlinks(root)
			if err != nil {
				continue
			}
			inner := filepath.Join(real, relative)
			if info, err := os.Lstat(inner); err != nil || !info.IsDir() || !noSymlinkBelow(real, inner) {
				kept = false
				break
			}
			forms = append(forms, inner)
		}
		if kept {
			for _, item := range forms {
				shown = appendNew(shown, item)
			}
		}
	}
	form.ProfileShown = shown
	return &form
}

// resolvedOr is path resolved through symlinks, or path itself when it does not resolve.
func resolvedOr(path string) string {
	if path == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}
