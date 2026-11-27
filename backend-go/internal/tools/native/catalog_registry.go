package native

import (
	"encoding/json"
	"fmt"

	"jad/backend-go/internal/imagestore"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

type configuredTool struct {
	source     string
	name       string
	configured func(sessionfs.SessionConfig) bool
}

type earlyBuildContext struct {
	config          sessionfs.SessionConfig
	taskStore       *TaskStore
	recordsStore    *RecordsStore
	asyncHost       *AsyncHost
	toolSmithNested *ToolSmithNested
}

type earlyTool struct {
	configuredTool
	definition func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error)
	build      func(earlyBuildContext) (tools.Tool, error)
	finish     func(earlyBuildContext, tools.Tool) tools.Tool
}

func nativeDefinition(name, id string, schema json.RawMessage) func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
	return func(config sessionfs.SessionConfig, definitions map[string]tools.Definition) (tools.Definition, error) {
		return requireNativeDefinition(config, definitions, name, id, schema)
	}
}

func extensionDefinition(name, id string, schema json.RawMessage) func(sessionfs.SessionConfig, map[string]tools.Definition) (tools.Definition, error) {
	return func(config sessionfs.SessionConfig, definitions map[string]tools.Definition) (tools.Definition, error) {
		return requireDefinition(config, definitions, "extension", name, id, schema)
	}
}

// earlyTools lists the native and extension tools constructed in the early catalog loop in exact
// build and exposure order.
var earlyTools = []earlyTool{
	{
		configuredTool: configuredTool{
			source:     "native",
			name:       "exec",
			configured: func(config sessionfs.SessionConfig) bool { return config.NativeExec != nil },
		},
		definition: requireExecDefinition,
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewExecTool(*ctx.config.NativeExec, ctx.config.Model.APIKeyEnv, ctx.asyncHost)
		},
		finish: func(ctx earlyBuildContext, tool tools.Tool) tools.Tool {
			tool.Definition.Description += sandboxDescription(ctx.config.NativeExec.Child.Sandbox)
			return withConfiguredHooks(ctx.config, WithShellChangeScan(tool, ctx.config.Hooks))
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "lsp",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionLSP != nil },
		},
		definition: extensionDefinition("lsp", lspToolID, lspInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewLSPTool(*ctx.config.ExtensionLSP)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "read_image",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionReadImage != nil },
		},
		definition: extensionDefinition("read_image", readImageToolID, readImageInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewReadImageTool(*ctx.config.ExtensionReadImage, imagestore.FromSettings(ctx.config.ImageStore))
		},
	},
	{
		configuredTool: configuredTool{
			source:     "native",
			name:       "async",
			configured: func(config sessionfs.SessionConfig) bool { return config.NativeAsync != nil },
		},
		definition: nativeDefinition("async", asyncToolID, asyncInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewAsyncTool(ctx.asyncHost)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "task",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionTask != nil },
		},
		definition: requireTaskDefinition,
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewTaskTool(*ctx.config.ExtensionTask, ctx.taskStore)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "code_context",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionCodeContext != nil },
		},
		definition: extensionDefinition("code_context", codeContextToolID, codeContextInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewCodeContextTool(*ctx.config.ExtensionCodeContext)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "records",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionRecords != nil },
		},
		definition: extensionDefinition("records", recordsToolID, recordsInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewRecordsTool(*ctx.config.ExtensionRecords, ctx.recordsStore)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "turn_summary",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionTurnSummary != nil },
		},
		definition: extensionDefinition("turn_summary", turnSummaryToolID, turnSummaryInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewTurnSummaryTool(ctx.config)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "request_draft",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionRequestDraft != nil },
		},
		definition: extensionDefinition("request_draft", requestDraftToolID, requestDraftInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewRequestDraftTool(*ctx.config.ExtensionRequestDraft)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "skill",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionSkill != nil },
		},
		definition: extensionDefinition("skill", skillToolID, skillInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewSkillTool(*ctx.config.ExtensionSkill, ctx.config.Libraries)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "native",
			name:       "tool_smith",
			configured: func(config sessionfs.SessionConfig) bool { return config.NativeToolSmith != nil },
		},
		definition: nativeDefinition("tool_smith", toolSmithToolID, toolSmithInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return NewToolSmithTool(*ctx.config.NativeToolSmith, ctx.config.Model.APIKeyEnv, ctx.toolSmithNested, ctx.asyncHost)
		},
		finish: func(ctx earlyBuildContext, tool tools.Tool) tools.Tool {
			tool.Definition.Description += sandboxDescription(ctx.config.NativeToolSmith.Child.Sandbox)
			return tool
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "decide_systemone",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionDecideSystemone != nil },
		},
		definition: extensionDefinition("decide_systemone", extension.DecideSystemoneToolID, extension.DecideSystemoneInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return extension.NewDecideSystemoneTool(*ctx.config.ExtensionDecideSystemone)
		},
	},
	{
		configuredTool: configuredTool{
			source:     "extension",
			name:       "web_search",
			configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionWebSearch != nil },
		},
		definition: extensionDefinition("web_search", extension.WebSearchToolID, extension.WebSearchInputSchema),
		build: func(ctx earlyBuildContext) (tools.Tool, error) {
			return extension.NewWebSearchTool(*ctx.config.ExtensionWebSearch)
		},
	},
}

// lateTools reserves the dependency-ordered tools constructed explicitly in buildCatalogSections,
// the extension profile_transcript included (buildExtensionTranscripts, before the profile tools).
// They participate in empty-config and configured-name queries only.
var lateTools = []configuredTool{
	{
		source:     "native",
		name:       "profile_message",
		configured: func(config sessionfs.SessionConfig) bool { return config.NativeProfileMessage != nil },
	},
	{
		source:     "native",
		name:       "subagent",
		configured: func(config sessionfs.SessionConfig) bool { return config.NativeSubagent != nil },
	},
	{
		source:     "native",
		name:       "load_tool",
		configured: func(config sessionfs.SessionConfig) bool { return config.NativeLoadTool != nil },
	},
	{
		source:     "extension",
		name:       "profile_transcript",
		configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionProfileTranscript != nil },
	},
	// The extension profile tools are built by buildExtensionProfiles (profile_info, profile_action,
	// profile_list); the entries keep the name and field registries complete and tell the
	// ToolDefinitionPaths guard that they are configured.
	{
		source:     "extension",
		name:       "profile_info",
		configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionProfileInfo != nil },
	},
	{
		source:     "extension",
		name:       "profile_action",
		configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionProfileAction != nil },
	},
	// profile_edit no longer has a tool: the entry only keeps the field registry complete while
	// SessionConfig.ExtensionProfileEdit still exists, and builds nothing (T-099 step 3 retires both).
	{
		source:     "extension",
		name:       "profile_edit",
		configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionProfileEdit != nil },
	},
	{
		source:     "extension",
		name:       "profile_list",
		configured: func(config sessionfs.SessionConfig) bool { return config.ExtensionProfileList != nil },
	},
}

func anyToolConfigured(config sessionfs.SessionConfig) bool {
	for _, entry := range earlyTools {
		if entry.configured(config) {
			return true
		}
	}
	for _, entry := range lateTools {
		if entry.configured(config) {
			return true
		}
	}
	return false
}

func toolConfigured(config sessionfs.SessionConfig, source, name string) bool {
	for _, entry := range earlyTools {
		if entry.source == source && entry.name == name {
			return entry.configured(config)
		}
	}
	for _, entry := range lateTools {
		if entry.source == source && entry.name == name {
			return entry.configured(config)
		}
	}
	return false
}

func buildEarlyTools(ctx earlyBuildContext, entries []earlyTool, definitions map[string]tools.Definition) ([]tools.Tool, error) {
	var loaded []tools.Tool
	for _, entry := range entries {
		if !entry.configured(ctx.config) {
			continue
		}
		definition, err := entry.definition(ctx.config, definitions)
		if err != nil {
			return nil, err
		}
		definition, err = applyToolDescriptionParams(ctx.config, definition)
		if err != nil {
			return nil, err
		}
		// The substituted text is the base a sandboxed child's description is built from
		// (sandboxBaseDescriptions), before the sandbox sentence is appended.
		if definitions != nil {
			definitions[definition.ID] = definition
		}
		tool, err := entry.build(ctx)
		if err != nil {
			return nil, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: %v", ctx.config.SettingPath, err)}
		}
		tool.Definition = definition
		if entry.finish != nil {
			tool = entry.finish(ctx, tool)
		}
		loaded = append(loaded, tool)
	}
	return loaded, nil
}
