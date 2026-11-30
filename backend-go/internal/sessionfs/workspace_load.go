package sessionfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The workspace layout (v2, docs/design_workspace_layout.md). It is the only layout: Load needs
// .jad/workspace.json in the start directory (workspace layout v1 was retired in T-041). The global folder G holds the shared catalogs; each workspace W keeps its
// sessions, profiles, private models and tools, and state in W/.jad. Both files are read once
// at start.

const (
	workspaceSettingName = "workspace.json"
	globalSettingName    = "global.json"
	// v1RootSettingName is the setting file of the retired layout v1: a start refuses it (findLegacySetting).
	v1RootSettingName = "setting.json"
	// workspaceSchemaVersion is the only schema_version global.json and workspace.json take.
	workspaceSchemaVersion = 2
)

var (
	globalSettingKeys    = []string{"schema_version", "server", "cli", "workspaces", "catalogs", "defaults", "libraries", profileMessageKey, accessKey}
	workspaceSettingKeys = []string{"schema_version", "id", "label", "defaults", "libraries", profileMessageKey, remoteKeysKey, accessKey}
	workspaceEntryKeys   = []string{"id", "label", "path"}
	// globalCatalogKeys are the catalogs global.json may move; profiles and state belong to
	// each workspace and have fixed folders there.
	globalCatalogKeys = []string{"models", "tools", "mcp", "remotes", "sandbox", "cache"}
	// workspaceIDCleaner turns a folder name into a root ID.
	workspaceIDCleaner = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// Workspace is one workspace of the workspace layout, for the API: a listed workspace that is
// missing or broken is kept with the reason it is unavailable, and has no root.
type Workspace struct {
	ID        string
	Label     string
	Directory string
	// Start is the workspace the server was started in.
	Start bool
	// Unavailable is why a listed workspace was skipped; empty when it is served.
	Unavailable string
}

// workspaceAt reports whether dir has .jad/workspace.json as a regular file. A directory of
// that name is an error, so a typo is never taken for a missing workspace.
func workspaceAt(dir string) (bool, error) {
	path := filepath.Join(dir, ".jad", workspaceSettingName)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s: must be a file", path)
	}
	return true, nil
}

// globalDir is G: LoadOptions.GlobalDir, JAD_GLOBAL_DIR, or $HOME/.jad.
func globalDir(cwd, configured string, env map[string]string) (string, error) {
	value := strings.TrimSpace(configured)
	if value == "" {
		value = strings.TrimSpace(env["JAD_GLOBAL_DIR"])
	}
	home := strings.TrimSpace(env["HOME"])
	if value == "" {
		if home == "" {
			return "", errors.New("workspace layout: the global folder is unknown; set HOME or JAD_GLOBAL_DIR")
		}
		return filepath.Join(home, ".jad"), nil
	}
	return resolveFrom(cwd, expandHomeWith(value, home)), nil
}

// expandHomeWith expands a leading ~ with home (the environment's HOME, so tests are
// deterministic); without a home the value is returned as it is.
func expandHomeWith(value, home string) string {
	if home == "" {
		return value
	}
	if value == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(value, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return value
}

// realPath is path with symlinks resolved, or the clean path when it does not exist.
func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return filepath.Clean(path)
}

// workspaceSpec is one workspace before its root is built.
type workspaceSpec struct {
	id, label, dir, real string
	setting              map[string]json.RawMessage
	start                bool
	// listed says global.json workspaces lists the workspace (the start directory included).
	listed bool
}

// readGlobalSetting selects exactly the invocation directory's .jad/global.json, falling
// back to G only when absent. G remains the storage base regardless of the selected source.
func readGlobalSetting(cwd, global string) (map[string]json.RawMessage, string, error) {
	for _, path := range []string{filepath.Join(cwd, ".jad", globalSettingName), filepath.Join(global, globalSettingName)} {
		// Lstat distinguishes an absent source from an existing dangling symlink. The
		// bounded regular-file reader checks the opened target, including symlinks.
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, "", fmt.Errorf("inspect %s: %w", path, err)
		}
		setting, err := readObject(path)
		if err != nil {
			return nil, "", err
		}
		if err := checkWorkspaceFileKeys(setting, path, globalSettingKeys); err != nil {
			return nil, "", err
		}
		return setting, path, nil
	}
	return map[string]json.RawMessage{}, "", nil
}

// loadWorkspaces resolves settings and the start workspace without changing the invocation
// directory cwd; in particular, relative G overrides are anchored to cwd, not the workspace.
func loadWorkspaces(cwd, configuredGlobal string, env map[string]string) (Config, error) {
	home := strings.TrimSpace(env["HOME"])
	global, err := globalDir(cwd, configuredGlobal, env)
	if err != nil {
		return Config{}, err
	}
	globalReal := realPath(global)
	setting, globalPath, err := readGlobalSetting(cwd, global)
	if err != nil {
		return Config{}, err
	}
	where := globalPath
	if where == "" {
		where = filepath.Join(global, globalSettingName)
	}
	listed, err := listedWorkspaces(setting, where, home)
	if err != nil {
		return Config{}, err
	}
	workspace, err := workspaceAt(cwd)
	if err != nil {
		return Config{}, err
	}
	startDir := cwd
	if !workspace {
		if len(listed) == 0 {
			if legacy := findLegacySetting(cwd, home); legacy != "" {
				return Config{}, fmt.Errorf("workspace layout v1 is no longer supported (found %s); create %s, or %s", legacy, filepath.Join(cwd, ".jad", workspaceSettingName), legacyLayoutHint)
			}
			return Config{}, fmt.Errorf("no workspace: %s not found and %s has no configured workspaces; start jad in a directory that has .jad/workspace.json or configure workspaces: [{id, path, label}] in %s (docs/design_workspace_layout.md)", filepath.Join(cwd, ".jad", workspaceSettingName), where, where)
		}
		startDir = listed[0].dir
	}
	start, err := startWorkspace(startDir)
	if err != nil {
		return Config{}, err
	}
	var warnings []string
	for _, dir := range appendNewStrings([]string{global}, filepath.Join(cwd, ".jad"), filepath.Join(startDir, ".jad")) {
		if info, statErr := os.Stat(filepath.Join(dir, v1RootSettingName)); statErr == nil && info.Mode().IsRegular() {
			warnings = append(warnings, fmt.Sprintf("%s is not read in the workspace layout (start workspace %s has .jad/%s)", filepath.Join(dir, v1RootSettingName), startDir, workspaceSettingName))
		}
	}

	base, err := globalLayout(setting, where, global)
	if err != nil {
		return Config{}, err
	}
	if base.GlobalMessageDeny, _, err = readProfileMessage(setting, where, ""); err != nil {
		return Config{}, err
	}
	globalDefaults, err := workspaceDefaults(setting, where, global, global, home)
	base.RootSetting = globalPath
	if err != nil {
		return Config{}, err
	}
	if base.GlobalAccess, err = readSettingAccess(setting, where); err != nil {
		return Config{}, err
	}

	specs, workspaces, skipped, err := pickWorkspaces(start, listed, globalReal, where)
	if err != nil {
		return Config{}, err
	}
	warnings = append(warnings, skipped...)

	// Every .jad folder of a known workspace, served or not, is hidden from the others, as
	// written and with links resolved (a sandbox binds real paths).
	jadFolders := make(map[string][]string, len(workspaces))
	profileOwnRoots := make([]string, 0, len(workspaces))
	var dataRoots []string
	for _, workspace := range workspaces {
		jad := filepath.Join(workspace.Directory, ".jad")
		jadFolders[workspace.ID] = appendNewStrings([]string{jad}, realPath(jad))
		profileOwnRoots = appendNewStrings(profileOwnRoots, filepath.Join(jad, profileOwnFolder))
		dataRoots = append(dataRoots, filepath.Join(jad, filepath.Dir(profileDataFolder)))
	}
	var listedIDs []string
	for _, spec := range specs {
		if spec.listed {
			listedIDs = append(listedIDs, spec.id)
		}
	}
	auth := appendNewStrings([]string{filepath.Join(global, "auth")}, filepath.Join(globalReal, "auth"))
	roots := make([]Root, 0, len(specs))
	for _, spec := range specs {
		layout, err := spec.layout(base, globalDefaults, home)
		if err != nil {
			return Config{}, err
		}
		layout.FixedHidePaths = slices.Clone(auth)
		ownJad := filepath.Join(spec.dir, ".jad")
		layout.ProfileOwnRoots = appendNewStrings(slices.Clone(profileOwnRoots), filepath.Join(ownJad, profileOwnFolder))
		if layout.Listed {
			layout.MessageWorkspaces = slices.Clone(listedIDs)
		}
		layout.SealedPaths = appendNewStrings(appendNewStrings([]string{global}, globalReal), appendNewStrings([]string{ownJad}, realPath(ownJad))...)
		// The default functions_dir of each tool (relative to W, whatever the session's cwd is; SplitFunctionsDir).
		layout.SealedHelpers = map[string]string{"exec": filepath.Join(ownJad, "exec"), "tool_smith": filepath.Join(ownJad, "functions")}
		for _, workspace := range workspaces {
			if workspace.ID != spec.id {
				layout.FixedHidePaths = appendNewStrings(layout.FixedHidePaths, jadFolders[workspace.ID]...)
			}
		}
		if err := layout.checkToolDefinitionPaths(dataRoots); err != nil {
			return Config{}, configError("workspace %s: %v", spec.id, err)
		}
		roots = append(roots, Root{ID: spec.id, Label: spec.label, Directory: layout.SessionsDir, GlobalJadRoot: global, Layout: layout})
		if spec.start && !defaultsEnableSandbox(layout.Defaults) {
			warnings = append(warnings, fmt.Sprintf("workspace %s: the global and workspace defaults do not enable a sandbox, so tool calls run as you and can read and write every workspace; private means separate storage and names only (docs/design_workspace_layout.md §6)", spec.id))
		}
	}

	serverSettings, err := normalizeServerSettings(setting["server"], where+": server", global)
	if err != nil {
		return Config{}, err
	}
	if serverSettings.LogFile != "" {
		serverSettings.LogFile = resolveFrom(global, serverSettings.LogFile)
	}
	cliSettings, err := normalizeCLISettings(setting["cli"], where)
	if err != nil {
		return Config{}, err
	}
	return Config{Roots: roots, Server: serverSettings, CLI: cliSettings, SettingPath: globalPath, Warnings: warnings, Workspaces: workspaces, GlobalDir: global}, nil
}

// retiredProfileSelfEditKey is the top-level key of global.json and workspace.json that set how far
// profile_edit could change a profile. It went with the tool (T-099): a file that still sets it is
// refused by name, whatever its value.
const retiredProfileSelfEditKey = "profile_self_edit"

// checkWorkspaceFileKeys refuses a key the file does not read and a schema_version other than 2.
func checkWorkspaceFileKeys(setting map[string]json.RawMessage, where string, allowed []string) error {
	// Checked before the other keys so the refusal does not depend on map order.
	if _, exists := setting[retiredProfileSelfEditKey]; exists {
		return configError("%s: %s was removed with profile_edit; delete the key", where, retiredProfileSelfEditKey)
	}
	for key := range setting {
		if !slices.Contains(allowed, key) {
			return configError("%s: %s is not a key of this file (known: %s)", where, key, strings.Join(allowed, ", "))
		}
	}
	if raw, exists := setting["schema_version"]; exists {
		if version, ok := configSafeInteger(raw); !ok || version != workspaceSchemaVersion {
			return configError("%s: unsupported schema_version %s; the workspace layout is schema_version %d", where, strings.TrimSpace(string(raw)), workspaceSchemaVersion)
		}
	}
	return nil
}

// globalLayout is the part of every workspace's layout that global.json gives: the shared
// catalogs, resolved from G, and libraries.tool_definition_paths.
func globalLayout(setting map[string]json.RawMessage, where, global string) (Layout, error) {
	folders := map[string]string{}
	for _, key := range globalCatalogKeys {
		folders[key] = key
	}
	if raw, exists := setting["catalogs"]; exists {
		var configured map[string]json.RawMessage
		if err := json.Unmarshal(raw, &configured); err != nil || configured == nil {
			return Layout{}, configError("%s: catalogs must be an object", where)
		}
		for key, rawValue := range configured {
			if !slices.Contains(globalCatalogKeys, key) {
				return Layout{}, configError("%s: catalogs.%s is not a global catalog (%s); profiles, sessions and state belong to each workspace", where, key, strings.Join(globalCatalogKeys, ", "))
			}
			var folder string
			if err := json.Unmarshal(rawValue, &folder); err != nil || strings.TrimSpace(folder) == "" {
				return Layout{}, configError("%s: catalogs.%s must be a non-empty string", where, key)
			}
			folders[key] = strings.TrimSpace(folder)
		}
	}
	layout := Layout{
		Models:    resolveFrom(global, folders["models"]),
		Tools:     resolveFrom(global, folders["tools"]),
		MCP:       resolveFrom(global, folders["mcp"]),
		Remotes:   resolveFrom(global, folders["remotes"]),
		Cache:     resolveFrom(global, expandHome(folders["cache"])),
		GlobalDir: global,
	}
	if err := layout.setSandboxCatalog(folders["sandbox"], global, where); err != nil {
		return Layout{}, err
	}
	libraries, err := librariesObject(setting, where)
	if err != nil {
		return Layout{}, err
	}
	libraryFolders, err := parseLibraryFolders(libraries, where, global, "tool_definition_paths", "max_asset_bytes")
	if err != nil {
		return Layout{}, err
	}
	layout.Libraries = &Libraries{GlobalDir: global, Global: libraryFolders}
	if raw, exists := libraries["max_asset_bytes"]; exists {
		value, ok := configSafeInteger(raw)
		if !ok || value <= 0 {
			return Layout{}, configError("%s: libraries.max_asset_bytes must be a positive integer", where)
		}
		layout.Libraries.MaxAssetBytes = value
	}
	if rawValue, exists := libraries["tool_definition_paths"]; exists {
		layout.ToolDefinitionPaths, layout.ToolDefinitionWatchDirs, err = parseLibraryDefinitionPaths(rawValue, where, global)
		if err != nil {
			return Layout{}, err
		}
	}
	return layout, nil
}

// workspaceDefaults reads a file's defaults. A relative env_file is resolved here from base,
// the folder of the file (design Q5), and a relative cwd from cwdBase, because the layers are
// merged before any path is read.
func workspaceDefaults(setting map[string]json.RawMessage, where, base, cwdBase, home string) (map[string]json.RawMessage, error) {
	defaults := map[string]json.RawMessage{}
	raw, exists := setting["defaults"]
	if !exists {
		return defaults, nil
	}
	if err := json.Unmarshal(raw, &defaults); err != nil || defaults == nil {
		return nil, configError("%s: defaults must be an object", where)
	}
	if err := checkLayoutSettings(defaults, where+": defaults"); err != nil {
		return nil, err
	}
	for key, from := range map[string]string{"env_file": base, "cwd": cwdBase} {
		value, exists := defaults[key]
		if !exists {
			continue
		}
		var path string
		if err := json.Unmarshal(value, &path); err != nil || strings.TrimSpace(path) == "" {
			return nil, configError("%s: defaults.%s must be a non-empty string", where, key)
		}
		defaults[key] = mustJSON(resolveFrom(from, expandHomeWith(strings.TrimSpace(path), home)))
	}
	// The other relative paths a defaults object can hold (hooks.env_file, the path rules of
	// session_files) resolve from base too; the session reads its settings with W/.jad as the
	// base, which is not the folder of the global setting.
	if raw, ok := defaults["hooks"]; ok {
		var hooks map[string]json.RawMessage
		if json.Unmarshal(raw, &hooks) == nil && hooks != nil && absoluteEnvFile(hooks, base) {
			defaults["hooks"] = mustJSON(hooks)
		}
	}
	if raw, ok := defaults["session_files"]; ok {
		var files map[string]json.RawMessage
		if json.Unmarshal(raw, &files) == nil && files != nil {
			if paths, ok := files["paths"]; ok {
				if rewritten, did := absolutePolicyPaths(paths, base); did {
					files["paths"] = rewritten
					defaults["session_files"] = mustJSON(files)
				}
			}
		}
	}
	return defaults, nil
}

// startWorkspace reads the start directory's workspace.json. Any problem refuses the start:
// this workspace was picked explicitly.
func startWorkspace(cwd string) (workspaceSpec, error) {
	path := filepath.Join(cwd, ".jad", workspaceSettingName)
	setting, err := readObject(path)
	if err != nil {
		return workspaceSpec{}, err
	}
	if err := checkWorkspaceFileKeys(setting, path, workspaceSettingKeys); err != nil {
		return workspaceSpec{}, err
	}
	spec := workspaceSpec{dir: filepath.Clean(cwd), real: realPath(cwd), setting: setting, start: true}
	for key, target := range map[string]*string{"id": &spec.id, "label": &spec.label} {
		raw, exists := setting[key]
		if !exists {
			continue
		}
		if err := json.Unmarshal(raw, target); err != nil || strings.TrimSpace(*target) == "" {
			return workspaceSpec{}, configError("%s: %s must be a non-empty string", path, key)
		}
		*target = strings.TrimSpace(*target)
	}
	if spec.id != "" && !rootIDPattern.MatchString(spec.id) {
		return workspaceSpec{}, configError("%s: id must match %s", path, rootIDPattern.String())
	}
	return spec, nil
}

// listedWorkspaces reads global.json workspaces: [{id, path, label}]. A path must be absolute
// or start with ~; an id must be a root id.
func listedWorkspaces(setting map[string]json.RawMessage, where, home string) ([]workspaceSpec, error) {
	raw, exists := setting["workspaces"]
	if !exists {
		return nil, nil
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, configError("%s: workspaces must be an array of objects with id and path", where)
	}
	specs := make([]workspaceSpec, 0, len(entries))
	for index, entry := range entries {
		at := fmt.Sprintf("%s: workspaces[%d]", where, index)
		if entry == nil {
			return nil, configError("%s must be an object with id and path", at)
		}
		for key := range entry {
			if !slices.Contains(workspaceEntryKeys, key) {
				return nil, configError("%s: %s is not a key of a workspace (id, path, label)", at, key)
			}
		}
		var spec workspaceSpec
		var path string
		for key, target := range map[string]*string{"id": &spec.id, "label": &spec.label, "path": &path} {
			value, exists := entry[key]
			if !exists {
				if key == "label" {
					continue
				}
				return nil, configError("%s: %s is required", at, key)
			}
			if err := json.Unmarshal(value, target); err != nil || strings.TrimSpace(*target) == "" {
				return nil, configError("%s: %s must be a non-empty string", at, key)
			}
			*target = strings.TrimSpace(*target)
		}
		if !rootIDPattern.MatchString(spec.id) {
			return nil, configError("%s: id must match %s", at, rootIDPattern.String())
		}
		expanded := expandHomeWith(path, home)
		if !filepath.IsAbs(expanded) {
			return nil, configError("%s: path %q must be absolute or start with ~", at, path)
		}
		spec.dir = filepath.Clean(expanded)
		spec.real = realPath(spec.dir)
		specs = append(specs, spec)
	}
	return specs, nil
}

// pickWorkspaces checks the start and listed workspaces (design Q2) and returns the ones served,
// start first, and every known workspace for the API. A listed workspace that is missing or
// whose workspace.json is broken is skipped with a warning; everything else wrong refuses the
// start.
func pickWorkspaces(start workspaceSpec, listed []workspaceSpec, globalReal, where string) ([]workspaceSpec, []Workspace, []string, error) {
	ids := map[string]string{}
	dirs := map[string]string{}
	startListed := false
	for index := range listed {
		spec := &listed[index]
		if other, taken := ids[spec.id]; taken {
			return nil, nil, nil, configError("%s: workspace id %s is listed twice (%s and %s)", where, spec.id, other, spec.dir)
		}
		if other, taken := dirs[spec.real]; taken {
			return nil, nil, nil, configError("%s: workspaces %s and %s are the same directory %s", where, other, spec.id, spec.real)
		}
		ids[spec.id], dirs[spec.real] = spec.dir, spec.id
		if spec.real == start.real {
			if start.id != "" && start.id != spec.id {
				return nil, nil, nil, configError("%s: id %s differs from the id %s it is listed under in %s", filepath.Join(start.dir, ".jad", workspaceSettingName), start.id, spec.id, where)
			}
			start.id, startListed = spec.id, true
			start.listed = true
			if start.label == "" {
				start.label = spec.label
			}
		}
	}
	if !startListed {
		if start.id == "" {
			start.id = strings.Trim(workspaceIDCleaner.ReplaceAllString(filepath.Base(start.dir), "-"), "-._")
			if len(start.id) > 64 {
				start.id = start.id[:64]
			}
			if !rootIDPattern.MatchString(start.id) {
				start.id = "workspace"
			}
		}
		if _, taken := ids[start.id]; taken {
			return nil, nil, nil, configError("%s: the start directory %s is not listed, and its id %s is taken by a listed workspace; list it in workspaces with its own id", where, start.dir, start.id)
		}
	}
	if start.label == "" {
		start.label = start.id
	}
	if err := refuseGlobalInside(start, globalReal); err != nil {
		return nil, nil, nil, err
	}
	served := []workspaceSpec{start}
	all := []Workspace{{ID: start.id, Label: start.label, Directory: start.dir, Start: true}}
	var warnings []string
	for _, spec := range listed {
		if spec.real == start.real {
			continue
		}
		if err := refuseGlobalInside(spec, globalReal); err != nil {
			return nil, nil, nil, err
		}
		if spec.label == "" {
			spec.label = spec.id
		}
		known := Workspace{ID: spec.id, Label: spec.label, Directory: spec.dir}
		path := filepath.Join(spec.dir, ".jad", workspaceSettingName)
		setting, err := readObject(path)
		if err == nil {
			err = checkWorkspaceFileKeys(setting, path, workspaceSettingKeys)
		}
		if err == nil {
			if raw, exists := setting["id"]; exists {
				var id string
				if json.Unmarshal(raw, &id) != nil || strings.TrimSpace(id) != spec.id {
					err = configError("%s: id must be %s, the id it is listed under in %s", path, spec.id, where)
				}
			}
		}
		if err != nil {
			known.Unavailable = err.Error()
			warnings = append(warnings, fmt.Sprintf("workspace %s is skipped: %v", spec.id, err))
			all = append(all, known)
			continue
		}
		spec.setting = setting
		spec.listed = true
		served = append(served, spec)
		all = append(all, known)
	}
	return served, all, warnings, nil
}

// refuseGlobalInside refuses a workspace whose .jad is G, or whose tree holds G: its tools would
// see G/auth and every other workspace's settings as project files.
func refuseGlobalInside(spec workspaceSpec, globalReal string) error {
	if PathWithin(spec.real, globalReal) {
		return configError("workspace %s (%s) contains the global folder %s; start in a project directory, not in it or above it", spec.id, spec.dir, globalReal)
	}
	return nil
}

// layout is the workspace's Layout: the shared parts of base, its own folders under W/.jad,
// and the defaults: the global ones, then the workspace's, over a cwd of W.
func (spec workspaceSpec) layout(base Layout, globalDefaults map[string]json.RawMessage, home string) (*Layout, error) {
	jad := filepath.Join(spec.dir, ".jad")
	where := filepath.Join(jad, workspaceSettingName)
	// A relative cwd in workspace.json means a folder of the workspace, not of its .jad folder.
	own, err := workspaceDefaults(spec.setting, where, jad, spec.dir, home)
	if err != nil {
		return nil, err
	}
	messageDeny, messageAllowReset, err := readProfileMessage(spec.setting, where, spec.id)
	if err != nil {
		return nil, err
	}
	layout := base
	layout.Listed = spec.listed
	layout.MessageDeny, layout.MessageAllowReset = messageDeny, messageAllowReset
	if layout.RemoteKeys, err = readRemoteKeyNames(spec.setting[remoteKeysKey], where+": "+remoteKeysKey); err != nil {
		return nil, err
	}
	if layout.Access, err = readSettingAccess(spec.setting, where); err != nil {
		return nil, err
	}
	builtIn := map[string]json.RawMessage{"cwd": mustJSON(spec.dir)}
	layout.Defaults = mergeSettings(mergeSettings(builtIn, globalDefaults), own)
	layout.DefaultLayers = []SettingLayer{{Name: SettingLayerBuiltIn, Values: builtIn}, {Name: SettingLayerGlobal, Values: globalDefaults, File: base.RootSetting}, {Name: SettingLayerWorkspace, Values: own, File: where}}
	layout.Profiles = filepath.Join(jad, "profiles")
	layout.State = filepath.Join(jad, "state")
	layout.WorkspaceModels = filepath.Join(jad, "models")
	layout.WorkspaceTools = filepath.Join(jad, "tools")
	layout.SessionsDir = filepath.Join(jad, "sessions")
	layout.Workspace = spec.dir
	layout.WorkspaceSetting = where
	ownLibraries, ownToolDefinitions, ownWatch, err := workspaceLibraries(spec.setting, where, jad)
	if err != nil {
		return nil, err
	}
	// The global list first, then the workspace's own (4c); the same file in both is read once.
	layout.WorkspaceToolDefinitions = ownToolDefinitions
	layout.ToolDefinitionPaths = appendNewStrings(append([]string(nil), base.ToolDefinitionPaths...), ownToolDefinitions...)
	layout.ToolDefinitionWatchDirs = appendNewStrings(slices.Clone(base.ToolDefinitionWatchDirs), ownWatch...)
	libraries := Libraries{GlobalDir: base.GlobalDir}
	if base.Libraries != nil {
		libraries = *base.Libraries
	}
	libraries.Workspace = ownLibraries
	layout.Libraries = &libraries
	return &layout, nil
}

// defaultsEnableSandbox reports whether defaults turn a sandbox on: an object with enabled true.
// A template name or anything else counts as not enabled, so the start warning errs on the side
// of saying there is no sandbox.
func defaultsEnableSandbox(defaults map[string]json.RawMessage) bool {
	var sandbox struct {
		Enabled bool `json:"enabled"`
	}
	return json.Unmarshal(defaults["sandbox"], &sandbox) == nil && sandbox.Enabled
}

// profileMessageKey is the workspace.json section of the profile_message policy.
const profileMessageKey = "profile_message"

// removedAcceptFromHint: accept_from was the target workspace's consent to a message from
// another workspace. Listed workspaces now trust each other (design §30).
const removedAcceptFromHint = "cross-workspace messages are open between the workspaces global.json lists; delete the key"

// readProfileMessage reads the profile_message section of workspace.json (deny and allow_reset)
// or, with ownWorkspace empty, of global.json (deny only). id is the workspace's id; an
// allow_reset rule may name only the workspace's own profiles.
func readProfileMessage(setting map[string]json.RawMessage, where, ownWorkspace string) (deny, allowReset []MessageRule, err error) {
	raw, exists := setting[profileMessageKey]
	if !exists {
		return nil, nil, nil
	}
	var section map[string]json.RawMessage
	if err := json.Unmarshal(raw, &section); err != nil || section == nil {
		return nil, nil, configError("%s: %s must be an object", where, profileMessageKey)
	}
	for _, key := range slices.Sorted(maps.Keys(section)) {
		switch {
		case key == "accept_from":
			return nil, nil, configError("%s: %s.accept_from was removed; %s", where, profileMessageKey, removedAcceptFromHint)
		case key == "deny", key == "allow_reset" && ownWorkspace != "":
		case key == "allow_reset":
			return nil, nil, configError("%s: %s.allow_reset belongs in the workspace.json of the workspace whose profiles may be reset; global.json has deny only", where, profileMessageKey)
		default:
			return nil, nil, configError("%s: %s.%s is not a key (deny, allow_reset)", where, profileMessageKey, key)
		}
	}
	if deny, err = parseMessageRules(section["deny"], where+": "+profileMessageKey+".deny", true, true, ""); err != nil {
		return nil, nil, err
	}
	if allowReset, err = parseMessageRules(section["allow_reset"], where+": "+profileMessageKey+".allow_reset", true, false, ownWorkspace); err != nil {
		return nil, nil, err
	}
	return deny, allowReset, nil
}

// legacyLayoutHint is what a v1 install is told. The last binary that has `jad migrate workspace`
// is the build of the commit below; the migration copies and never moves or deletes a file.
const legacyLayoutHint = "migrate the v1 setting with a jad built from commit " + LastMigrateCommit + " or earlier (`jad migrate workspace`), which copies it into a workspace without moving or deleting anything"

// LastMigrateCommit is the last commit whose binary still has `jad migrate workspace`.
const LastMigrateCommit = "6ac57497"

// findLegacySetting returns the first place a v1 root setting.json was looked for that holds a
// regular file, or "". It does not parse the file: its presence is enough to refuse the start.
func findLegacySetting(cwd, home string) string {
	candidates := []string{filepath.Join(cwd, ".jad", v1RootSettingName)}
	if home != "" {
		candidates = append(candidates, filepath.Join(home, ".jad", v1RootSettingName))
	}
	candidates = append(candidates, filepath.Join(cwd, v1RootSettingName), filepath.Join(cwd, "..", v1RootSettingName))
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return filepath.Clean(candidate)
		}
	}
	return ""
}
