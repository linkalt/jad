package native

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// agentDefinitionFile is the file of an agent folder that holds its settings; a folder with only a
// prompt.md has no definition to show.
const agentDefinitionFile = "agent.json"

type profileInfoAgentSummary struct {
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
	Model       string `json:"model"`
}

type profileInfoAgentConfig struct {
	Path       string          `json:"path"`
	Source     string          `json:"source"`
	Definition json.RawMessage `json:"definition,omitempty"`
	// Editable is always false: this tool never claims that an agent definition can be edited.
	Editable bool `json:"editable"`
}

type profileInfoAgentTools struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny"`
}

type profileInfoAgentEffective struct {
	Path            string                `json:"path"`
	Description     string                `json:"description"`
	Model           string                `json:"model"`
	ReasoningEffort string                `json:"reasoning_effort,omitempty"`
	Tools           profileInfoAgentTools `json:"tools"`
	Toolset         []string              `json:"toolset,omitempty"`
	MaxToolRounds   int64                 `json:"max_tool_rounds,omitempty"`
	MaxRunTokens    int64                 `json:"max_run_tokens,omitempty"`
	TimeoutMS       int64                 `json:"timeout_ms,omitempty"`
	Isolation       string                `json:"isolation,omitempty"`
	PromptBytes     int                   `json:"prompt_bytes"`
	// The paths are left out when the tool hides paths.
	Dir             string   `json:"dir,omitempty"`
	ModelPath       string   `json:"model_path,omitempty"`
	PromptDocuments []string `json:"prompt_documents,omitempty"`
}

// agent shows one configured child agent: its summary, the definition as stored (config) or what
// its runs get (effective). The list of agents is the subagent tool's; it is not repeated here.
// An agent denied by deny_agents is not configured, so it is not found. A sub-agent reads the
// summary only, the same as a profile's own sections (design v2 decision 3). It never claims the
// definition can be edited.
func (t *profileInfoTool) agent(execution tools.ExecutionContext, name, section string) tools.Result {
	if name == "" {
		return t.fail(tools.StatusInvalidInput, "invalid_path", "agent: needs an agent name")
	}
	if section == "history" {
		return t.fail(tools.StatusInvalidInput, "unsupported_section", "An agent definition has no history: use summary, config or effective")
	}
	if section != "summary" {
		if denied, ok := t.childDenied(execution, section); ok {
			return denied
		}
	}
	path := "agent:" + name
	var configured sessionfs.NativeSubagentAgent
	var found bool
	if t.subagent != nil && !slices.Contains(t.subagent.DenyAgents, name) {
		configured, found = t.subagent.Agent(name)
	}
	if !found {
		return t.fail(tools.StatusNotFound, "not_found", "No agent "+name+": call subagent without a task to list the agents")
	}
	model := configured.Model
	if model == "" {
		model = "inherit"
	}
	switch section {
	case "config":
		view := profileInfoAgentConfig{Path: path, Source: "inline"}
		var file []tools.Information
		if configured.Dir != "" {
			view.Source = "folder"
			if filepath.Base(configured.SourcePath) == agentDefinitionFile {
				definition, failure := t.readAgentDefinition(execution, configured.SourcePath)
				if failure != nil {
					return *failure
				}
				view.Definition = definition
				if !t.hidePaths(execution) {
					file = append(file, tools.Information{Key: "file", Value: configured.SourcePath})
				}
			}
		}
		return t.respond(execution, view, file...)
	case "effective":
		allowed := configured.ToolSettings(t.sessionDeny)
		view := profileInfoAgentEffective{Path: path, Description: configured.Description, Model: model, ReasoningEffort: configured.ReasoningEffort,
			Tools:   profileInfoAgentTools{Allow: allowed.Allow, Deny: append([]string{}, allowed.Deny...)},
			Toolset: configured.Toolset, MaxToolRounds: configured.MaxToolRounds, MaxRunTokens: configured.MaxRunTokens, TimeoutMS: configured.TimeoutMS,
			Isolation: configured.Isolation, PromptBytes: len(configured.PromptText)}
		if !t.hidePaths(execution) {
			view.Dir, view.ModelPath, view.PromptDocuments = configured.Dir, configured.ModelPath, configured.PromptDocuments
		}
		return t.respond(execution, view)
	}
	return t.respond(execution, profileInfoAgentSummary{Path: path, Description: configured.Description, Model: model})
}

// readAgentDefinition reads the agent.json of a folder agent as stored. A file larger than
// response_max_bytes is refused with too_large before it is read, so a result is never cut.
func (t *profileInfoTool) readAgentDefinition(execution tools.ExecutionContext, path string) (json.RawMessage, *tools.Result) {
	file, err := os.Open(path)
	if err != nil {
		res := t.fail(tools.StatusError, "profile_config_failed", fmt.Sprintf("could not read the agent definition: %v", err))
		res.Msg = "could not read the agent definition" // the error carries the host path
		return nil, &res
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		res := t.fail(tools.StatusError, "profile_config_failed", "the agent definition is not a regular file")
		return nil, &res
	}
	if info.Size() > t.settings.ResponseMaxBytes {
		information := []tools.Information{{Key: "bytes", Value: info.Size()}, {Key: "response_max_bytes", Value: t.settings.ResponseMaxBytes}}
		if !t.hidePaths(execution) {
			information = append(information, tools.Information{Key: "file", Value: path})
		}
		res := t.failQuiet(tools.StatusInvalidInput, "too_large", "The agent definition is larger than tools.extension.profile_info.response_max_bytes allows; it is not cut", information...)
		res.Head = []tools.Information{{Key: "bytes", Value: info.Size()}, {Key: "max_bytes", Value: t.settings.ResponseMaxBytes}}
		return nil, &res
	}
	raw, err := io.ReadAll(io.LimitReader(file, t.settings.ResponseMaxBytes+1))
	if err != nil || !json.Valid(raw) {
		res := t.fail(tools.StatusError, "profile_config_failed", "the agent definition is not valid JSON")
		return nil, &res
	}
	return raw, nil
}
