package app

import (
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// buildProfileRunInfo constructs an immutable RunInfo for a profile run (or delegated
// profile_message run) from a dedicated value copy of the resolved SessionConfig.
func buildProfileRunInfo(config sessionfs.SessionConfig, layout *sessionfs.Layout, requestedModel, reference string) *tools.RunInfo {
	configCopy := config
	var layoutCopy *sessionfs.Layout
	if layout != nil {
		copied := *layout
		layoutCopy = &copied
	}
	msgPath := configCopy.MessagesPath
	var messagesFile func() string
	if msgPath != "" {
		messagesFile = func() string { return msgPath }
	}
	return &tools.RunInfo{
		Layout:       layoutCopy,
		Config:       &configCopy,
		SessionName:  configCopy.SessionName,
		ProfileKey:   configCopy.Profile,
		SessionRef:   reference,
		MessagesFile: messagesFile,
		Model:        modelInfoForConfig(configCopy, modelAliasForConfig(configCopy, requestedModel)),
		Toolsets:     toolsetRefs(configCopy.ToolsetFiles),
		MCPServers:   mcpServerRefs(configCopy.MCPServers),
		PromptFiles:  promptFilesForProfile(configCopy),
		Instructions: configCopy.Instructions,
	}
}

// buildChildRunInfo constructs an immutable RunInfo for a sub-agent child run from its
// resolved config, effective agent definition, transcript directory and manager-provided
// execution scope.
func buildChildRunInfo(config, base sessionfs.SessionConfig, agent sessionfs.NativeSubagentAgent, dir string, execution tools.ExecutionContext) *tools.RunInfo {
	configCopy := config
	parentRun := execution.Run

	var layoutCopy *sessionfs.Layout
	if parentRun != nil && parentRun.Layout != nil {
		copied := *parentRun.Layout
		layoutCopy = &copied
	}

	var messagesFile func() string
	if parentRun != nil && parentRun.MessagesFile != nil {
		messagesFile = parentRun.MessagesFile
	} else if dir != "" {
		msgPath := filepath.Join(dir, "messages.jsonl")
		messagesFile = func() string { return msgPath }
	}

	var modelAlias string
	if agent.ModelPath != "" {
		if agent.Model != "" && !strings.HasSuffix(agent.Model, ".json") {
			modelAlias = agent.Model
		} else {
			modelAlias = modelAliasForConfig(configCopy, "")
		}
	} else if parentRun != nil && parentRun.Model.Alias != "" {
		modelAlias = parentRun.Model.Alias
	} else {
		modelAlias = modelAliasForConfig(configCopy, "")
	}

	toolsetFiles := configCopy.ToolsetFiles
	mcpServers := configCopy.MCPServers
	if key := agent.ToolsetKey(); key != "" {
		if derived, ok := configCopy.AgentToolsets[key]; ok {
			toolsetFiles = derived.ToolsetFiles
			mcpServers = derived.MCPServers
		}
	}

	agentCopy := agent
	var subInfo *tools.SubagentRunInfo
	if parentRun != nil && parentRun.Subagent != nil {
		copied := *parentRun.Subagent
		copied.Agent = &agentCopy
		subInfo = &copied
	} else {
		parentDir := ""
		if execution.AgentDepth <= 1 && base.MessagesPath != "" {
			parentDir = filepath.Dir(base.MessagesPath)
		}
		var runDir func() string
		if dir != "" {
			runDir = func() string { return dir }
		}
		subInfo = &tools.SubagentRunInfo{
			Name:         agent.Name,
			RunID:        execution.ProcessOwner,
			Depth:        execution.AgentDepth,
			Source:       agent.SourcePath,
			RunDir:       runDir,
			ParentRunDir: parentDir,
			Agent:        &agentCopy,
			AllowTools:   childAgentAllowTools(agent),
			DenyTools:    slices.Clone(agent.DenyTools),
		}
	}

	sessionRef := ""
	if parentRun != nil {
		sessionRef = parentRun.SessionRef
	}
	return &tools.RunInfo{
		Layout:       layoutCopy,
		Config:       &configCopy,
		SessionName:  configCopy.SessionName,
		ProfileKey:   configCopy.Profile,
		SessionRef:   sessionRef,
		MessagesFile: messagesFile,
		Model:        modelInfoForConfig(configCopy, modelAlias),
		Toolsets:     toolsetRefs(toolsetFiles),
		MCPServers:   mcpServerRefs(mcpServers),
		PromptFiles:  slices.Clone(agent.PromptDocuments),
		Instructions: agent.Instructions,
		Subagent:     subInfo,
	}
}

func modelInfoForConfig(config sessionfs.SessionConfig, alias string) tools.ModelInfo {
	return tools.ModelInfo{
		Alias:    alias,
		File:     config.ModelPath,
		BaseFile: baseModelFile(config),
		Effort:   config.Model.Effort,
		Resolved: config.Model,
	}
}

func modelAliasForConfig(config sessionfs.SessionConfig, requestedModel string) string {
	if requestedModel != "" {
		return requestedModel
	}
	if config.ModelDefault != "" {
		defID, defEffort, err := sessionfs.SplitModelEffort(config.ModelDefault)
		if err == nil && defID != "" && config.ModelPaths[defID] == config.ModelPath && defEffort == config.Model.Effort {
			return config.ModelDefault
		}
	}
	if config.ModelPath == "" || len(config.ModelPaths) == 0 {
		return ""
	}
	ids := make([]string, 0, len(config.ModelPaths))
	for id, path := range config.ModelPaths {
		if path == config.ModelPath {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	sort.Strings(ids)
	if config.Model.Effort != "" {
		return ids[0] + "@" + config.Model.Effort
	}
	return ids[0]
}

func baseModelFile(config sessionfs.SessionConfig) string {
	if config.ModelPath == "" || len(config.ModelBases) == 0 {
		return ""
	}
	base, ok := config.ModelBases[config.ModelPath]
	if !ok {
		return ""
	}
	return base.Path
}

func toolsetRefs(files []sessionfs.ToolsetFile) []tools.ToolsetRef {
	if len(files) == 0 {
		return nil
	}
	refs := make([]tools.ToolsetRef, len(files))
	for i, f := range files {
		refs[i] = tools.ToolsetRef{ID: f.ID, File: f.Path}
	}
	return refs
}

func mcpServerRefs(servers []sessionfs.MCPServerReference) []tools.MCPServerRef {
	if len(servers) == 0 {
		return nil
	}
	refs := make([]tools.MCPServerRef, len(servers))
	for i, s := range servers {
		refs[i] = tools.MCPServerRef{ID: s.ID, ConfigPath: s.ConfigPath}
	}
	return refs
}

func promptFilesForProfile(config sessionfs.SessionConfig) []string {
	total := len(config.PromptDocuments) + len(config.ProjectInstructionFiles)
	if total == 0 {
		return nil
	}
	files := make([]string, 0, total)
	files = append(files, config.PromptDocuments...)
	files = append(files, config.ProjectInstructionFiles...)
	return files
}

func childAgentAllowTools(agent sessionfs.NativeSubagentAgent) []string {
	if agent.ToolsUnrestricted() {
		return nil
	}
	if len(agent.Tools) == 0 {
		return []string{}
	}
	return slices.Clone(agent.Tools)
}
