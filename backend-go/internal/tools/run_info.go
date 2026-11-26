package tools

import (
	"encoding/json"

	"jad/backend-go/internal/sessionfs"
)

// RunInfo describes the run a call belongs to: where its files live and how it is
// configured. The run's owner builds it once and shares it read-only, so a reader must
// not change anything it points to. It is run-scoped: ForNested keeps it, and the runner
// of a sub-agent replaces it with the child's own. It is never sent over a remote hop; a
// server builds its own for the runs it starts. A nil RunInfo means the run did not set
// one, and a reader then has less to report. Every accessor accepts a nil receiver.
type RunInfo struct {
	// Layout is the catalog layout the run's configuration was loaded from; nil when the
	// session does not use the catalog layout.
	Layout *sessionfs.Layout
	// Config is the run's resolved configuration (the run's own copy, not the session's).
	Config *sessionfs.SessionConfig
	// SessionName and ProfileKey name the session and the owning profile.
	SessionName string
	ProfileKey  string
	// SessionRef is the canonical session reference (location.Reference) of the profile the run
	// executes on; empty when unknown. A cross-profile run keeps the target profile's session here,
	// which its SessionKey (the starting call's) does not name.
	SessionRef string
	// MessagesFile reports the run's messages.jsonl: the profile's storage path, or the
	// sub-agent's own transcript, which exists only once its folder has been created. It
	// returns "" while the file is not known. Read it through MessagesPath.
	MessagesFile func() string
	// Model is the model the run is configured with. Another model may answer a round
	// (RoundInfo.Answer).
	Model ModelInfo
	// Toolsets are the toolsets in force, in priority order (the first wins a clash).
	Toolsets []ToolsetRef
	// MCPServers are the MCP servers the run is configured with.
	MCPServers []MCPServerRef
	// PromptFiles are the prompt documents followed by the project instruction files, in
	// the order they are joined into the prompt. Instructions is the inline text that has
	// no file.
	PromptFiles  []string
	Instructions string
	// Subagent is set only in a sub-agent run.
	Subagent *SubagentRunInfo
}

// ModelInfo is one model as a run knows it: its alias, its file, the base file of an own
// model, the effort in force and the merged settings.
type ModelInfo struct {
	// Alias is the model's ID in the profile, or the model_fallback entry's ID for a
	// fallback.
	Alias string
	// File is the model file; BaseFile is the file an own model is based on, empty when
	// there is none.
	File     string
	BaseFile string
	// Effort is the reasoning effort in force, empty when none.
	Effort string
	// Resolved is the merged model in force.
	Resolved sessionfs.Model
}

// ToolsetRef is a toolset in force and the file it was loaded from (empty when unknown).
type ToolsetRef struct {
	ID   string
	File string
}

// MCPServerRef is an MCP server of the run and the file that configures it.
type MCPServerRef struct {
	ID         string
	ConfigPath string
}

// SubagentRunInfo describes a sub-agent run. Everything but RunDir is fixed when the run is
// built.
type SubagentRunInfo struct {
	Name  string
	RunID string
	// Depth is 1 for a child, 2 for the child of a child.
	Depth int
	// Source is the agent's folder, or the setting file that defines an inline agent; empty
	// when unknown.
	Source string
	// RunDir reports the run's own folder (its transcript directory). The folder is made
	// after the run is built, so it returns "" until then. It is safe to call from any
	// goroutine. Read it through Dir.
	RunDir func() string
	// ParentRunDir is the folder that holds the caller's messages.jsonl: the parent
	// sub-agent's run folder, or the profile's storage folder.
	ParentRunDir string
	// Agent is the effective agent definition.
	Agent *sessionfs.NativeSubagentAgent
	// AllowTools and DenyTools are the agent's own tools lists; InheritedDeny is what the
	// callers above it deny.
	AllowTools    []string
	DenyTools     []string
	InheritedDeny []string
}

// MessagesPath returns the run's messages.jsonl, or "" when there is no run info or the
// file is not known yet.
func (r *RunInfo) MessagesPath() string {
	if r == nil || r.MessagesFile == nil {
		return ""
	}
	return r.MessagesFile()
}

// Dir returns the run's own folder, or "" when it is not known yet.
func (s *SubagentRunInfo) Dir() string {
	if s == nil || s.RunDir == nil {
		return ""
	}
	return s.RunDir()
}

// RoundInfo describes the model round a call belongs to. The runner builds one for each
// round and the calls of that round share it read-only. It is run-scoped like RunInfo
// (ForNested keeps it), and a sub-agent's run starts with none until its own runner sets
// one. A nil RoundInfo means no round information; the readers then use RunInfo alone.
type RoundInfo struct {
	// Answer is the model that answered the round when a fallback did; nil when the
	// primary answered or no fallback is configured.
	Answer *ModelInfo
	// Tools are the tool definitions sent in the round's request, exactly as sent, and
	// HostedTools the provider-side tools sent after them.
	Tools       []json.RawMessage
	HostedTools []json.RawMessage
	// ToolRoutes lists the tools with their source and lazy status. The catalog is asked
	// only when a caller needs it, so a round that does not use it pays nothing.
	ToolRoutes func() []RouteDefinition
	// PromptText is the system prompt sent in the round.
	PromptText string
}

// Routes returns the tool routes, or nil when there is no round information.
func (r *RoundInfo) Routes() []RouteDefinition {
	if r == nil || r.ToolRoutes == nil {
		return nil
	}
	return r.ToolRoutes()
}
