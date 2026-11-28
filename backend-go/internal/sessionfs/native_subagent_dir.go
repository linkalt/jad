package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	// subagentDirSettingsFile and subagentDirPromptFile are the two files of an agent
	// folder. Both are optional, but a folder needs at least one of them.
	subagentDirSettingsFile = "agent.json"
	subagentDirPromptFile   = "prompt.md"
	subagentDirSection      = "agent"
)

// subagentDir is one agent directory in load order: the default global or workspace one,
// or a configured agents_dir entry.
type subagentDir struct {
	path      string
	isDefault bool
}

// Where a loaded agent came from, which decides whether a later folder may replace it:
// an inline agent never is, a default-folder agent (global, workspace) is by any later
// folder, and a custom agents_dir agent only with agents_dir_override.
const (
	subagentFromInline = iota
	subagentFromDefaultDir
	subagentFromCustomDir
)

// takenSubagent records where a name was first defined, for the "defined twice" error.
type takenSubagent struct {
	source string
	kind   int
}

// defaultSubagentAgentDirs are the agent directories every session reads before the
// configured agents_dir: <global>/subagents, then <workspace>/.jad/subagents. The global
// folder is the layout's GlobalDir, else the root's GlobalJadRoot; a session without a
// workspace has only that one. A path is listed once.
func defaultSubagentAgentDirs(root Root) []string {
	var dirs []string
	add := func(directory string) {
		if directory = filepath.Clean(directory); !containsString(dirs, directory) {
			dirs = append(dirs, directory)
		}
	}
	global := root.GlobalJadRoot
	if root.Layout != nil && strings.TrimSpace(root.Layout.GlobalDir) != "" {
		global = root.Layout.GlobalDir
	}
	if strings.TrimSpace(global) != "" {
		add(filepath.Join(global, "subagents"))
	}
	if root.Layout != nil && strings.TrimSpace(root.Layout.Workspace) != "" {
		add(filepath.Join(root.Layout.Workspace, ".jad", "subagents"))
	}
	return dirs
}

// normalizeSubagentAgentDirs builds the agent directories of tools.native.subagent: the
// defaults (global, then workspace), then agents_dir, a list of directories each holding
// one folder per agent. A default directory that does not exist is skipped, whatever
// agents_dir_missing_ok says, so a workspace without agents still loads; one that exists
// but is not a directory is an error. A relative agents_dir path resolves from the
// session's cwd, like prompt_documents and the MCP config paths, so one project
// directory works from every session. An agents_dir entry that does not exist is an error,
// not an empty list, so a typo cannot silently remove every agent. With missingOK
// (agents_dir_missing_ok) such an entry is skipped, so one toolset can list a general
// folder and the project's own folder, which a new project may not have; the session then
// simply has no agent from it. A path that exists but is not a directory is always an
// error. An entry that resolves to a default directory is read once, as the default.
// It returns the directories that exist and, separately, every configured one.
func normalizeSubagentAgentDirs(fields map[string]json.RawMessage, cwd, settingPath string, missingOK bool, defaults []string) (existing []subagentDir, configured []string, err error) {
	var values []string
	if raw, exists := fields["agents_dir"]; exists && strings.TrimSpace(string(raw)) != "null" {
		if err := json.Unmarshal(raw, &values); err != nil || values == nil {
			return nil, nil, configError("%s: tools.native.subagent.agents_dir must be an array of directory paths", settingPath)
		}
	}
	for _, directory := range defaults {
		configured = append(configured, directory)
		info, statErr := os.Stat(directory)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil || !info.IsDir() {
			return nil, nil, configError("%s: tools.native.subagent default agents folder is not a directory: %s", settingPath, directory)
		}
		existing = append(existing, subagentDir{path: directory, isDefault: true})
	}
	seen := make(map[string]struct{}, len(values))
	for index, value := range values {
		if strings.TrimSpace(value) == "" {
			return nil, nil, configError("%s: tools.native.subagent.agents_dir[%d] must be a non-empty string", settingPath, index)
		}
		directory := resolveFrom(cwd, expandHome(strings.TrimSpace(value)))
		if _, duplicate := seen[directory]; duplicate {
			return nil, nil, configError("%s: tools.native.subagent.agents_dir lists %s twice", settingPath, directory)
		}
		seen[directory] = struct{}{}
		if containsString(defaults, directory) {
			continue
		}
		configured = append(configured, directory)
		info, statErr := os.Stat(directory)
		if missingOK && errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil || !info.IsDir() {
			return nil, nil, configError("%s: tools.native.subagent.agents_dir[%d] is not a directory: %s", settingPath, index, directory)
		}
		existing = append(existing, subagentDir{path: directory})
	}
	return existing, configured, nil
}

// loadSubagentDirAgents loads every agent folder of one directory, in name order.
// taken maps an agent name to where it was first defined, so the same name in two
// places is refused instead of one silently winning. A name taken by a default folder is
// replaced by this one; with override (agents_dir_override) so is a name taken by an earlier
// configured folder; a name taken inline is still refused (subagentMayBeReplaced).
func loadSubagentDirAgents(dir subagentDir, settingPath string, taken map[string]takenSubagent, override bool, prompt subagentPromptSource) ([]NativeSubagentAgent, error) {
	directory := dir.path
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, configError("%s: tools.native.subagent.agents_dir could not be read: %s: %v", settingPath, directory, err)
	}
	// os.ReadDir returns the entries sorted by filename, so the names come out in
	// name order without a sort of our own.
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		// A symlink to a folder counts, so a shared agent can be linked in.
		info, err := os.Stat(filepath.Join(directory, entry.Name()))
		if err != nil || !info.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		names = append(names, entry.Name())
	}
	agents := make([]NativeSubagentAgent, 0, len(names))
	for _, name := range names {
		folder := filepath.Join(directory, name)
		if !subagentNamePattern.MatchString(name) {
			return nil, configError("%s: tools.native.subagent.agents_dir: folder %s: the name must be 1 to 64 letters, digits, underscores or hyphens", settingPath, folder)
		}
		agent, err := loadSubagentFolder(name, folder, prompt)
		if err != nil {
			return nil, err
		}
		if previous, duplicate := taken[name]; duplicate && !subagentMayBeReplaced(previous, override) {
			return nil, configError("%s: tools.native.subagent: agent %s is defined twice: %s and %s", settingPath, name, previous.source, folder)
		}
		kind := subagentFromCustomDir
		if dir.isDefault {
			kind = subagentFromDefaultDir
		}
		taken[name] = takenSubagent{source: folder, kind: kind}
		agents = append(agents, agent)
	}
	return agents, nil
}

// loadSubagentFolder reads one agent folder: agent.json for the settings and
// prompt.md for the prompt. Relative paths inside agent.json (model, prompt_documents)
// resolve from the folder, so the folder can be copied or shared as a unit.
func loadSubagentFolder(name, folder string, prompt subagentPromptSource) (NativeSubagentAgent, error) {
	settingsPath := filepath.Join(folder, subagentDirSettingsFile)
	promptPath := filepath.Join(folder, subagentDirPromptFile)

	fields := map[string]json.RawMessage{}
	hasSettings, err := regularFileExists(settingsPath)
	if err != nil {
		return NativeSubagentAgent{}, configError("%s: could not read configuration: %v", settingsPath, err)
	}
	if hasSettings {
		raw, err := readRegularFile(settingsPath, maxInternalJSONFileBytes)
		if err != nil {
			return NativeSubagentAgent{}, configError("%s: could not read configuration: %v", settingsPath, err)
		}
		if fields, err = readSessionObject(settingsPath); err != nil {
			return NativeSubagentAgent{}, err
		}
		if err := validateSchemaVersion(fields, settingsPath); err != nil {
			return NativeSubagentAgent{}, err
		}
		keys, err := orderedObjectKeys(raw)
		if err != nil {
			return NativeSubagentAgent{}, configError("%s: expected a JSON object", settingsPath)
		}
		definitionKeys := make([]string, 0, len(keys))
		for _, key := range keys {
			if key != "schema_version" {
				definitionKeys = append(definitionKeys, key)
			}
		}
		if err := checkAgentDefinitionKeys(definitionKeys, settingsPath, subagentDirSection); err != nil {
			return NativeSubagentAgent{}, err
		}
	}
	promptText := ""
	hasPrompt, err := regularFileExists(promptPath)
	if err != nil {
		return NativeSubagentAgent{}, configError("%s: could not read the prompt: %v", promptPath, err)
	}
	if hasPrompt {
		contents, err := readConfigTextFile(promptPath)
		if err != nil {
			return NativeSubagentAgent{}, configError("%s: could not read the prompt: %v", promptPath, err)
		}
		promptText = strings.TrimSpace(string(contents))
	}
	if !hasSettings && !hasPrompt {
		return NativeSubagentAgent{}, configError("%s: agent folder %s has neither %s nor %s", folder, name, subagentDirSettingsFile, subagentDirPromptFile)
	}
	source := subagentSource{path: settingsPath, section: subagentDirSection, modelBase: folder, documentBase: folder, prompt: prompt}
	agent, err := buildNativeSubagentAgent(name, fields, source, promptText, promptPath)
	if err != nil {
		return NativeSubagentAgent{}, err
	}
	if err := confineAgentModel(folder, settingsPath, agent.ModelPath); err != nil {
		return NativeSubagentAgent{}, err
	}
	agent.Dir = folder
	agent.SourcePath = settingsPath
	if !hasSettings {
		agent.SourcePath = promptPath
	}
	return agent, nil
}

// regularFileExists is false for a missing file and an error for anything else that
// cannot be inspected, so a permission problem is not mistaken for "not there".
func regularFileExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// subagentMayBeReplaced reports whether a later folder's agent may replace the one taken
// records: an agent of a default folder always (so the workspace's beats the global one, and
// a configured agents_dir beats both), one of a configured folder only with agents_dir_override,
// and an inline one never.
func subagentMayBeReplaced(previous takenSubagent, override bool) bool {
	switch previous.kind {
	case subagentFromDefaultDir:
		return true
	case subagentFromCustomDir:
		return override
	}
	return false
}

// withSubagentOverrides appends the agents of one folder to agents. A folder agent whose
// name an earlier folder already defined replaces that agent where it stood; the first
// inline entries (the first inline count of agents) are never replaced.
func withSubagentOverrides(agents, folder []NativeSubagentAgent, inline int) []NativeSubagentAgent {
	for _, agent := range folder {
		replaced := false
		for index := inline; index < len(agents); index++ {
			if agents[index].Name == agent.Name {
				agents[index] = agent
				replaced = true
				break
			}
		}
		if !replaced {
			agents = append(agents, agent)
		}
	}
	return agents
}

// confineAgentModel refuses a model file that resolves outside the agent folder
// (".." , an absolute path or a symlink): the file picks api_key_env and base_url,
// so a folder the model can write must not be able to name a file it did not write.
func confineAgentModel(folder, settingsPath, modelPath string) error {
	if modelPath == "" {
		return nil
	}
	refuse := func() error {
		return configError("%s: agent.model %s must stay inside the agent folder %s", settingsPath, modelPath, folder)
	}
	root, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return configError("%s: could not resolve the agent folder: %v", folder, err)
	}
	resolved, err := filepath.EvalSymlinks(modelPath)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(modelPath); statErr == nil {
			return refuse()
		}
		resolved = modelPath
		root = folder
	} else if err != nil {
		return refuse()
	}
	if !PathWithin(root, resolved) {
		return refuse()
	}
	return nil
}
