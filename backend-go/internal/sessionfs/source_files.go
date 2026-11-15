package sessionfs

// ToolsetFile is one toolset file a configuration was composed from: its ID
// ("<category>/<name>") and the file it was read from. A configuration lists them in
// priority order, the order applyToolsets merges them in, where the first listed wins a
// clash. It is kept for the run's environment manifest only and is never serialized.
type ToolsetFile struct {
	ID   string
	Path string
	// FromLoadTool is true for a toolset that tools.native.load_tool.toolset names (lazy tools)
	// instead of the profile's own toolset list.
	FromLoadTool bool
}

// subagentToolName is the tools.native key of the sub-agent tool.
const subagentToolName = "subagent"

// toolsetFiles lists the loaded toolsets in the order they are applied.
func toolsetFiles(loaded []loadedToolset) []ToolsetFile {
	if len(loaded) == 0 {
		return nil
	}
	files := make([]ToolsetFile, 0, len(loaded))
	for _, item := range loaded {
		files = append(files, ToolsetFile{ID: item.id, Path: item.path, FromLoadTool: item.fromLoadTool})
	}
	return files
}

// stampInlineAgentFiles records the file that defines each inline agent of config. A setting
// layer cannot carry tools (layoutSettingKeys has no "tools"), so the composed tools.native
// of a catalog-layout session come only from toolsets, and an inline agent is defined in the
// first toolset that names the subagent tool (nativeFiles, the file that won the clash).
func stampInlineAgentFiles(config *SessionConfig, nativeFiles map[string]string) {
	file := nativeFiles[subagentToolName]
	if config.NativeSubagent == nil || file == "" {
		return
	}
	for index := range config.NativeSubagent.Agents {
		if agent := &config.NativeSubagent.Agents[index]; agent.Dir == "" {
			agent.SourcePath = file
		}
	}
}
