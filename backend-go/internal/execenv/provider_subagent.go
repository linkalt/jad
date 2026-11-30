package execenv

import (
	"encoding/json"
	"slices"
	"strconv"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// subagentProvider exports the subagent run's source, folder, depth, parent folder, and
// effective agent snapshot (design §5.5). It emits nothing in a profile run.
type subagentProvider struct{}

func (subagentProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "subagent",
		Variables: []VarSpec{
			{Name: "JAD_SUBAGENT_SOURCE", Kind: VarPath, ManifestKey: "source", Description: "Subagent folder, or the setting file defining an inline subagent."},
			{Name: "JAD_SUBAGENT_RUN_DIR", Kind: VarPath, ManifestKey: "run_dir", Description: "This subagent run's own transcript directory."},
			{Name: "JAD_SUBAGENT_FILE", Kind: VarSnapshot, ManifestKey: "snapshot", Description: "Snapshot of the effective subagent definition (redacted)."},
			{Name: "JAD_SUBAGENT_DEPTH", Kind: VarValue, Description: "Subagent nesting depth (1 for child, 2 for grandchild)."},
			{Name: "JAD_PARENT_RUN_DIR", Kind: VarPath, ManifestKey: "parent_run_dir", Description: "Folder holding the caller's messages.jsonl."},
		},
	}
}

type subagentToolsSnapshot struct {
	Allow         *[]string `json:"allow,omitempty"`
	Deny          []string  `json:"deny"`
	InheritedDeny []string  `json:"inherited_deny"`
	HasTools      bool      `json:"has_tools,omitempty"`
	ToolsObject   bool      `json:"tools_object,omitempty"`
}

type subagentSnapshot struct {
	Name                    string                     `json:"name,omitempty"`
	Description             string                     `json:"description,omitempty"`
	Model                   string                     `json:"model,omitempty"`
	ModelPath               string                     `json:"model_path,omitempty"`
	ReasoningEffort         string                     `json:"reasoning_effort,omitempty"`
	Instructions            string                     `json:"instructions,omitempty"`
	PromptDocuments         []string                   `json:"prompt_documents,omitempty"`
	Dir                     string                     `json:"dir,omitempty"`
	SourcePath              string                     `json:"source_path,omitempty"`
	Tools                   *subagentToolsSnapshot     `json:"tools,omitempty"`
	Toolset                 []string                   `json:"toolset,omitempty"`
	MaxToolRounds           int64                      `json:"max_tool_rounds,omitempty"`
	MaxRunTokens            int64                      `json:"max_run_tokens,omitempty"`
	TimeoutMS               int64                      `json:"timeout_ms,omitempty"`
	AutoCompaction          *bool                      `json:"auto_compaction,omitempty"`
	CompactionTriggerTokens int64                      `json:"compaction_trigger_tokens,omitempty"`
	OverflowCompaction      *bool                      `json:"overflow_compaction,omitempty"`
	Isolation               string                     `json:"isolation,omitempty"`
	IsolationBase           string                     `json:"isolation_base,omitempty"`
	IsolationMaterialize    string                     `json:"isolation_materialize,omitempty"`
	IsolationShare          []string                   `json:"isolation_share,omitempty"`
	Sandbox                 *sessionfs.SandboxSettings `json:"sandbox,omitempty"`
	NoChangeTools           bool                       `json:"no_change_tools,omitempty"`
	NoProfileMessage        bool                       `json:"no_profile_message,omitempty"`
}

func (subagentProvider) Build(src Source, out *Builder) error {
	if src.Run == nil || src.Run.Subagent == nil {
		return nil
	}
	sub := src.Run.Subagent
	if sub.Name != "" {
		out.Manifest("name", sub.Name)
	}
	if sub.RunID != "" {
		out.Manifest("id", sub.RunID)
	}

	depth := sub.Depth
	if depth <= 0 {
		depth = src.AgentDepth
	}
	if depth > 0 {
		out.Value("JAD_SUBAGENT_DEPTH", strconv.Itoa(depth))
		out.Manifest("depth", depth)
	}

	out.Path("JAD_SUBAGENT_SOURCE", sub.Source)
	out.Path("JAD_SUBAGENT_RUN_DIR", sub.Dir())
	out.Path("JAD_PARENT_RUN_DIR", sub.ParentRunDir)

	if sub.AllowTools != nil || len(sub.DenyTools) > 0 || len(sub.InheritedDeny) > 0 {
		toolsEntry := map[string]any{
			"deny":           copyOrEmptyStrings(sub.DenyTools),
			"inherited_deny": copyOrEmptyStrings(sub.InheritedDeny),
		}
		if sub.AllowTools != nil {
			toolsEntry["allow"] = slices.Clone(sub.AllowTools)
		}
		out.Manifest("tools", toolsEntry)
	}

	if sub.Agent != nil {
		snap := buildSubagentSnapshot(sub, sub.Agent)
		out.Snapshot("JAD_SUBAGENT_FILE", "subagent.json", func() ([]byte, error) {
			raw, err := json.Marshal(snap)
			if err != nil {
				return nil, err
			}
			return src.RedactJSON(raw)
		})
	}
	return nil
}

func buildSubagentSnapshot(sub *tools.SubagentRunInfo, agent *sessionfs.NativeSubagentAgent) subagentSnapshot {
	snap := subagentSnapshot{
		Name:                    agent.Name,
		Description:             agent.Description,
		Model:                   agent.Model,
		ModelPath:               agent.ModelPath,
		ReasoningEffort:         agent.ReasoningEffort,
		Instructions:            agent.Instructions,
		PromptDocuments:         slices.Clone(agent.PromptDocuments),
		Dir:                     agent.Dir,
		SourcePath:              agent.SourcePath,
		Toolset:                 slices.Clone(agent.Toolset),
		MaxToolRounds:           agent.MaxToolRounds,
		MaxRunTokens:            agent.MaxRunTokens,
		TimeoutMS:               agent.TimeoutMS,
		CompactionTriggerTokens: agent.CompactionTriggerTokens,
		Isolation:               agent.Isolation,
		IsolationBase:           agent.IsolationBase,
		IsolationMaterialize:    agent.IsolationMaterialize,
		IsolationShare:          slices.Clone(agent.IsolationShare),
		Sandbox:                 cloneSandboxSettings(agent.Sandbox),
		NoChangeTools:           agent.NoChangeTools,
		NoProfileMessage:        agent.NoProfileMessage,
	}
	if snap.SourcePath == "" {
		snap.SourcePath = sub.Source
	}
	if agent.HasAutoCompaction {
		v := agent.AutoCompaction
		snap.AutoCompaction = &v
	}
	if agent.HasOverflowCompaction {
		v := agent.OverflowCompaction
		snap.OverflowCompaction = &v
	}
	if sub.AllowTools != nil || len(sub.DenyTools) > 0 || len(sub.InheritedDeny) > 0 || !agent.ToolsUnrestricted() || len(agent.DenyTools) > 0 {
		toolsSnap := &subagentToolsSnapshot{
			Deny:          copyOrEmptyStrings(sub.DenyTools),
			InheritedDeny: copyOrEmptyStrings(sub.InheritedDeny),
			HasTools:      agent.HasTools,
			ToolsObject:   agent.ToolsObject,
		}
		if len(toolsSnap.Deny) == 0 && len(agent.DenyTools) > 0 {
			toolsSnap.Deny = slices.Clone(agent.DenyTools)
		}
		if sub.AllowTools != nil {
			allow := copyOrEmptyStrings(sub.AllowTools)
			toolsSnap.Allow = &allow
		} else if !agent.ToolsUnrestricted() {
			allow := copyOrEmptyStrings(agent.Tools)
			toolsSnap.Allow = &allow
		}
		snap.Tools = toolsSnap
	}
	return snap
}

func cloneSandboxSettings(s *sessionfs.SandboxSettings) *sessionfs.SandboxSettings {
	if s == nil {
		return nil
	}
	copied := *s
	copied.Tools = slices.Clone(s.Tools)
	copied.NetworkAllow = slices.Clone(s.NetworkAllow)
	copied.ReadPaths = slices.Clone(s.ReadPaths)
	copied.WritablePaths = slices.Clone(s.WritablePaths)
	copied.PlanWritablePaths = slices.Clone(s.PlanWritablePaths)
	copied.HidePaths = slices.Clone(s.HidePaths)
	copied.Command = slices.Clone(s.Command)
	copied.ReadOnlyPaths = slices.Clone(s.ReadOnlyPaths)
	copied.SealedPaths = slices.Clone(s.SealedPaths)
	copied.SealedInner = slices.Clone(s.SealedInner)
	copied.ProfileHidden = slices.Clone(s.ProfileHidden)
	copied.ProfileShown = slices.Clone(s.ProfileShown)
	copied.Isolation.SharePaths = slices.Clone(s.Isolation.SharePaths)
	return &copied
}

func copyOrEmptyStrings(s []string) []string {
	if len(s) == 0 {
		return []string{}
	}
	return slices.Clone(s)
}
