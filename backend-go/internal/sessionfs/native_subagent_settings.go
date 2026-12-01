package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"jad/backend-go/internal/catalog"
)

const (
	defaultNativeSubagentResultMaxBytes int64 = 32 * 1024
	defaultNativeSubagentMaxConcurrent  int64 = 3
	// defaultNativeSubagentListMaxBytes keeps a handful of agents with one-line
	// descriptions inline in the tool description and moves a large set behind a call.
	defaultNativeSubagentListMaxBytes  int64 = 4096
	maxNativeSubagentListMaxBytes      int64 = 1024 * 1024
	maxNativeSubagentConcurrent        int64 = 32
	defaultNativeSubagentStorageDir          = ".subagents"
	defaultNativeSubagentMaxToolRounds int64 = 30
	defaultNativeSubagentTimeoutMS     int64 = 600_000
	maxNativeSubagentTimeoutMS         int64 = maxToolTimeoutMs
	defaultNativeSubagentKeepDone      int64 = 50
	maxNativeSubagentKeepDone          int64 = 1000
	defaultNativeSubagentMaxQueued     int64 = 32
	// defaultNativeSubagentMaxQueueWaitMS is how long a top-level run may wait for a free slot
	// (AGENT-06); zero turns the limit off.
	defaultNativeSubagentMaxQueueWaitMS int64 = 300_000
	// defaultNativeSubagentChangedFilesMax is how many changed files a run lists in its
	// result; a child that changes more says how many it left out.
	defaultNativeSubagentChangedFilesMax int64 = 100
	maxNativeSubagentChangedFilesMax     int64 = 10_000
	maxNativeSubagentMaxQueued           int64 = 1024
	// defaultNativeSubagentMaxBackgroundWriters is how many writer runs one session may
	// have going as handles at once; a start beyond it waits for its end instead.
	defaultNativeSubagentMaxBackgroundWriters int64 = 1
	// Nesting: how deep a child may start children (1 = never), and how many runs one
	// top-level run and one session may have going at once through such starts.
	defaultNativeSubagentMaxDepth          int64 = 2
	maxNativeSubagentMaxDepth              int64 = 8
	defaultNativeSubagentMaxRunsPerRoot    int64 = 16
	defaultNativeSubagentMaxRunsPerSession int64 = 32
	maxNativeSubagentMaxRuns               int64 = 1024
	// maxNativeSubagentDescriptionChars bounds the text each agent adds to the tool
	// description, which is sent to the model on every request.
	maxNativeSubagentDescriptionChars = 500
)

var (
	nativeSubagentKeys      = []string{"agents", "agents_dir", "agents_dir_missing_ok", "agents_dir_override", "result_max_bytes", "max_concurrent", "list_max_bytes", "keep_finished", "max_queued", "max_queue_wait_ms", "persist_runs", "delete_transcripts", "deny_agents", "changed_files_max", "max_tags", "max_tag_chars", "background_writers", "max_background_writers", "max_depth", "max_runs_per_root", "max_runs_per_session", "storage_dir", "remote_timeout_ms", "default_wait_ms", "worktree", "model_choice", "sandbox_choice"}
	nativeSubagentAgentKeys = []string{"description", "model", "tools", "toolset", "instructions", "prompt_documents", "max_tool_rounds", "max_run_tokens", "timeout_ms", "auto_compaction", "compaction_trigger_tokens", "overflow_compaction", "isolation", "sandbox"}
	subagentNamePattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// NativeSubagentSettings contains the normalized settings of native.subagent.
type NativeSubagentSettings struct {
	// ModelChoice (model_choice, off by default) gives the tool a model argument and lists the
	// calling profile's models in its description. Off, the tool's definition is the one it had
	// before the model argument existed, and the loader leaves ProfileModels nil.
	ModelChoice bool
	// ProfileModels maps each model ID the calling profile lists to its file: the models a
	// call's model argument may pick. The catalog-layout loader fills it when ModelChoice is
	// on; nil offers none.
	ProfileModels map[string]string
	// ProfileModelOffer is ProfileModels as catalog entries with the scope each was offered from:
	// what a call's models selectors narrow, so a scope prefix picks only an offered model. The
	// catalog-layout loader fills it with ProfileModels; nil narrows ProfileModels without scopes.
	ProfileModelOffer *catalog.Catalog `json:"-"`
	// SandboxChoice (sandbox_choice, off by default) are the sandbox templates a call's sandbox
	// argument may pick; SandboxChoices are them resolved by the catalog-layout loader. Nil
	// offers none, and the tool's definition is the one it had before the argument existed.
	SandboxChoice  []string
	SandboxChoices []SandboxChoice `json:"-"`
	// ResultMaxBytes is the most child text one call returns; a longer answer is cut
	// and the result says so.
	ResultMaxBytes int64
	// Remotes are the remote entries (remotes folder) whose agents the model may start with
	// agent "remote:<name>/<session>/<category>/<profile>/<agent>"; none by default.
	Remotes []string
	// RemoteTimeoutMs bounds a remote sub-agent run from the local side: past it the run is
	// stopped on the remote and ends as timed_out.
	RemoteTimeoutMs int64
	// DefaultWaitMs is how long a call that sends no wait_ms waits for the answer before
	// it returns a run id, clamped to tools.native.async max_wait_ms. Zero (settings built
	// in code) means the async default_wait_ms.
	// A call that later calls of its response wait behind (ExecutionContext.BatchWaiting) waits
	// the async default_wait_ms instead.
	DefaultWaitMs int64
	// MaxConcurrent is the most children that run at once. Children outlive a call, so
	// the limit counts every child of the same storage directory, across runs; the
	// session that first uses the directory sets it.
	MaxConcurrent int64
	// KeepFinished is how many finished runs stay readable by id; the oldest go first.
	// Runs still going are never dropped.
	KeepFinished int64
	// MaxQueued is how many runs may wait for a free slot while MaxConcurrent are
	// going. A start beyond it is refused. Zero allows no waiting at all.
	MaxQueued int64
	// MaxQueueWaitMS is the longest a top-level run waits for a free slot (max_queue_wait_ms):
	// past it the run ends as timed_out without having started. The agent's timeout_ms counts
	// only from the moment the run holds a slot, so this bounds the wait before it. Zero waits
	// without a limit, which is also the value of a hand-built struct; the loader's default
	// is 300000. A start from inside a run never waits (it is refused with no slot instead).
	MaxQueueWaitMS int64
	// ChangedFilesMax is the most files a run lists as changed (exec's changes are found by
	// the hooks.shell_changes scan); zero turns the list off.
	ChangedFilesMax int64
	// MaxTags and MaxTagChars bound the count and UTF-16 length of subagent tags.
	MaxTags     int64
	MaxTagChars int64
	// BackgroundWriters lets an agent that can change files run as an async handle (it
	// honours wait_ms). Off by default: a writer then runs to its end, as before.
	BackgroundWriters bool
	// MaxBackgroundWriters is the most writer runs one session may have going as handles
	// at once; a writer started beyond it runs to its end instead. Zero, only possible in
	// a hand-built struct, means no limit.
	MaxBackgroundWriters int64
	// MaxDepth is how many levels of runs may exist below the session: 1 lets only the
	// session start children, 2 lets a child start a child of its own. A run that
	// profile_message starts counts as one level below its caller (R6), so a sub-agent of a
	// message target is counted from there, and a profile_message whose run would pass it is
	// refused (RunMaxDepth, also when the subagent tool is not offered). Zero, only possible in a hand-built struct, means 1.
	MaxDepth int64
	// MaxRunsPerRoot is the most runs below one top-level run that may be going at once,
	// and MaxRunsPerSession the most runs one session executes (any depth) that a nested start
	// may find going. Both count the process's one run tree (native.RunTree, T-007): sub-agent
	// runs of every storage folder and profile_message runs, queued or running. A top-level run's
	// MaxRunsPerRoot is its tree's ceiling, which a caller below may narrow. Zero, only possible
	// in a hand-built struct, means no limit. Neither is visible to the model.
	MaxRunsPerRoot    int64
	MaxRunsPerSession int64
	// PersistRuns writes a small manifest per run, so run ids and finished results
	// survive a server restart. A run that was going at the restart is reported as
	// lost. The zero value of this struct means "memory only"; the loader sets true.
	PersistRuns bool
	// DeleteTranscripts deletes a child's transcript folder from the storage directory
	// when keep_finished drops its run, so the folders stop growing. Off by default:
	// the transcript is the record of what a child did, and nothing deletes it unless
	// asked. The zero value is the default.
	DeleteTranscripts bool
	// DenyAgents are agent names removed from Agents after loading; a name that matches no agent is ignored.
	DenyAgents []string
	// DenyTools is the selected profile's tools.deny, set when the catalog is built and
	// not read from the subagent section: a tool it covers is in no child's catalog.
	DenyTools []string
	// ListMaxBytes is the most bytes of agent list the tool description may carry:
	// the full list when it fits, else the names, else a count. Zero never lists
	// inline, so the model has to ask. The zero value of this struct therefore means
	// "ask", not "default"; the loader always sets it.
	ListMaxBytes int64
	// StorageDir holds one transcript directory per child run.
	StorageDir string
	// Worktree configures the git worktrees of the agents with isolation worktree.
	Worktree NativeSubagentWorktreeSettings
	// AgentDirs are the absolute agent directories that exist, in load order: the default
	// <global>/subagents and <workspace>/.jad/subagents, then agents_dir.
	AgentDirs []string
	// ConfiguredAgentDirs are all agent directories in load order, including the default
	// ones and those agents_dir_missing_ok skipped: the places a new agent folder can go.
	ConfiguredAgentDirs []string
	// Agents are the configured children: the inline ones in file order, then each
	// directory's folders in name order; a later directory's agent replaces an earlier
	// one's of the same name where it stood (subagentMayBeReplaced).
	Agents []NativeSubagentAgent
	// Caller is the workspace, session and profile this section belongs to: the writer of a
	// profile address given to the tool's profile argument. It is set from the layout, not read from
	// the section; outside the workspace layout its Profile is empty, which has no address grammar.
	Caller MessageCaller `json:"-"`
}

// agentChangeTools are the native tools that let a child change files or run code: exec and
// tool_smith run code, and subagent and profile_message start runs that may change files. They
// are not a restriction on what a child may use (every tool of the session is offered to it);
// they tell a restricted agent's tools list apart from a reading one (ChangesFiles).
var agentChangeTools = []string{"exec", "tool_smith", "subagent", "profile_message"}

// IsChangeTool reports whether the named native tool can change files or run code, so an agent that
// has it can change files.
func IsChangeTool(name string) bool { return containsString(agentChangeTools, name) }

// deprecatedAgentTools are the names an agent's tools list needed to opt in to a tool the
// default child set left out. Every tool is in a child's set now, so a list that names only
// these restricts nothing (ToolsUnrestricted).
var deprecatedAgentTools = []string{"async", "exec", "tool_smith", "subagent", "profile_message", LoadToolName}

// NativeSubagentAgent is one configured child agent.
type NativeSubagentAgent struct {
	Name        string
	Description string
	// ModelPath is the absolute model file; empty means the calling session's model.
	ModelPath string
	// ReasoningEffort is the effort written after "@" in a model ID; empty keeps the model file's own.
	ReasoningEffort string
	// Model is the `model` value as written. A catalog-layout session reads a value that
	// does not end in .json as a model ID and replaces ModelPath with that model's file
	// (resolveSubagentModels).
	Model        string
	Instructions string
	// PromptDocuments are the absolute paths of the files read into PromptText.
	PromptDocuments []string
	// PromptText is the child's whole system prompt: Instructions first, then
	// prompt.md of an agent folder, then each document in order, joined by a blank
	// line. Empty means the child gets none.
	PromptText string
	// Dir is the agent's folder when it was loaded from agents_dir; empty for an
	// agent defined inline in setting.json.
	Dir string
	// SourcePath is the file that defines the agent: its agent.json (or prompt.md when it has
	// no agent.json) for a folder agent, and the toolset file that gives the subagent tool for
	// an inline one (a setting layer cannot carry tools). Empty when the loader cannot tell. It feeds the run's environment manifest only, so it
	// stays out of JSON and of the fingerprint.
	SourcePath string `json:"-"`
	// Tools is the agent's own allow list, written like a profile's tools.allow: native
	// tool names, mcp:<server>:<tool> and mcp:<server>:*. HasTools is false when the key
	// is absent, which means every tool the session registers (minus the session profile's
	// tools.deny), exactly as a profile without a tools block. A list naming only
	// deprecatedAgentTools restricts nothing either (ToolsUnrestricted).
	Tools    []string
	HasTools bool
	// DenyTools is the agent's own deny list (tools.deny of the object form of the tools
	// key), in the same entry form; it wins over Tools. Left out of JSON when empty, so the
	// fingerprint of an agent without it is what it was before the key existed.
	DenyTools []string `json:",omitempty"`
	// ToolsObject is true when the tools key is the object form (allow and deny written like a profile's
	// block). Its allow list is taken as written; only an array of the old opt-in names restricts nothing.
	ToolsObject bool `json:",omitempty"`
	// Toolset lists the "<category>/<name>" of the toolset files this agent draws its tools
	// from instead of the session's own toolset, first one winning a clash; empty means
	// the session's.
	Toolset       []string
	MaxToolRounds int64
	// MaxRunTokens is the most tokens the child may use; zero means no cap.
	MaxRunTokens int64
	TimeoutMS    int64
	// HasAutoCompaction is true when auto_compaction is written; AutoCompaction is its
	// value. Absent, the child follows the session's compaction.auto_enabled, or is on
	// when CompactionTriggerTokens is set.
	AutoCompaction    bool
	HasAutoCompaction bool
	// CompactionTriggerTokens is the input size, in tokens, at which this agent's child
	// compacts its own transcript. Zero means the session's compaction.trigger_tokens.
	CompactionTriggerTokens int64
	// HasOverflowCompaction is true when overflow_compaction is written; OverflowCompaction is
	// its value: whether this agent's child compacts and sends a round again when the provider
	// refuses it for being over the context window (compaction.overflow, with the session's
	// max_attempts, patterns and tool_output_max_bytes). Absent, the child follows the
	// session's compaction.overflow.enabled. Either way it needs the child's automatic
	// compaction to be on. Left out of JSON when unset, so the fingerprint of an agent without
	// the key is what it was before the key existed.
	OverflowCompaction    bool `json:",omitempty"`
	HasOverflowCompaction bool `json:",omitempty"`
	// Isolation is SubagentIsolationWorktree for an agent whose runs work in a git worktree
	// of their own, and empty otherwise. It is left out of JSON when empty, so the
	// fingerprint of an agent without it is what it was before the key existed.
	Isolation string `json:",omitempty"`
	// IsolationBase is sandbox.isolation.base of the agent's own sandbox: what its worktree
	// starts from (SandboxIsolationBaseWorking; empty is HEAD). Left out of JSON when empty.
	IsolationBase string `json:",omitempty"`
	// IsolationMaterialize and IsolationShare are sandbox.isolation.materialize and
	// share_paths of the agent's own sandbox (how its worktree gets its files, and the
	// session folders bound read-only into an overlay run). Left out of JSON when empty.
	IsolationMaterialize string   `json:",omitempty"`
	IsolationShare       []string `json:",omitempty"`
	// Sandbox is the agent's own sandbox (the agent key sandbox: a template name, a template
	// with overrides or an object), narrowed by the session's (NarrowSandbox); nil runs the
	// agent in its caller's. Left out of JSON when nil, so the fingerprint of an agent without
	// it is what it was before the key existed, while an edited template changes it.
	Sandbox *SandboxSettings `json:",omitempty"`
	// sandboxRaw is the sandbox value as written, expanded and narrowed once the session's
	// sandbox and template folder are known (resolveAgentSandboxes); isolationKey says the
	// agent key isolation was written, which sandbox.isolation may not repeat.
	sandboxRaw   json.RawMessage
	isolationKey bool
	// promptDocumentMissed are the paths searched for a prompt document or a default document
	// that did not exist and would take its place if created. The settings stamp watches them
	// absent (settingsInputs.collect); never JSON, never the fingerprint.
	promptDocumentMissed []string
	// NoChangeTools is set by the subagent tool when it builds the agent's catalog and finds no
	// tool in it that can change files (exec, tool_smith, profile_message, or subagent when it may
	// nest): the agent is then a reader, whatever its settings allowed. It is not read from a file.
	NoChangeTools bool `json:",omitempty"`
	// NoProfileMessage is set with NoChangeTools when the agent's catalog has no
	// profile_message: such a child reaches no other session, so an enforcing sandbox that
	// writes only scratch makes it a reader (SandboxReader). Not part of the fingerprint.
	NoProfileMessage bool `json:"-"`
}

// RunMaxDepth is the max_depth every local start of a run of this config is checked on, a
// sub-agent or a profile_message (R6): the section's max_depth, or its default when the config
// has no tools.native.subagent section (s is nil). A profile that only sends messages sets it by
// adding the section with "agents": {} (which needs tools.native.async) and may deny the subagent
// tool in its tools block.
func (s *NativeSubagentSettings) RunMaxDepth() int64 {
	if s == nil {
		return defaultNativeSubagentMaxDepth
	}
	return s.MaxDepth
}

// RunMaxRunsPerRoot and RunMaxRunsPerSession are the run caps of this config in the run tree
// (T-007): the section's max_runs_per_root and max_runs_per_session, or their defaults when the
// config has no tools.native.subagent section (s is nil). The root cap bounds every local start
// from a run of this config, a sub-agent or a profile_message; the session cap bounds every run
// this config's session executes: its own sub-agents and a profile_message run that targets it.
func (s *NativeSubagentSettings) RunMaxRunsPerRoot() int64 {
	if s == nil {
		return defaultNativeSubagentMaxRunsPerRoot
	}
	return s.MaxRunsPerRoot
}

func (s *NativeSubagentSettings) RunMaxRunsPerSession() int64 {
	if s == nil {
		return defaultNativeSubagentMaxRunsPerSession
	}
	return s.MaxRunsPerSession
}

// Agent returns the configured agent with the given name.
func (s NativeSubagentSettings) Agent(name string) (NativeSubagentAgent, bool) {
	for _, agent := range s.Agents {
		if agent.Name == name {
			return agent, true
		}
	}
	return NativeSubagentAgent{}, false
}

func normalizeNativeSubagentSettings(setting map[string]json.RawMessage, settingPath, cwd, toolStorageDir string) (*NativeSubagentSettings, error) {
	return normalizeNativeSubagentSettingsWithDefaults(setting, settingPath, cwd, toolStorageDir, nil, promptDocumentDirs{})
}

// normalizeNativeSubagentSettingsWithDefaults is normalizeNativeSubagentSettings with the
// default agent directories (defaultSubagentAgentDirs) read before agents_dir, and the
// default prompt document folders (defaultPromptDocumentDirs) an agent without a
// prompt_documents list reads.
func normalizeNativeSubagentSettingsWithDefaults(setting map[string]json.RawMessage, settingPath, cwd, toolStorageDir string, defaultAgentDirs []string, promptDirs promptDocumentDirs) (*NativeSubagentSettings, error) {
	nativeRaw, exists, err := nativeEnvelope(setting, settingPath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	nativeFields, err := decodeConfigObject(nativeRaw, settingPath+": tools.native")
	if err != nil {
		return nil, err
	}
	raw, exists := nativeFields["subagent"]
	if !exists {
		return nil, nil
	}
	const section = "tools.native.subagent"
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	for _, key := range keys {
		if key == "allow_write" {
			return nil, configError("%s: %s.allow_write was removed; %s", settingPath, section, removedAllowWriteHint)
		}
		if key == "process_max_running" {
			return nil, configError("%s: %s.process_max_running was removed; %s", settingPath, section, removedProcessMaxRunningHint)
		}
		if err := rejectRemovedReachKey(settingPath, section, key); err != nil {
			return nil, err
		}
		if !containsString(nativeSubagentKeys, key) {
			return nil, unsupportedToolKey(settingPath+": "+section, key, nativeSubagentKeys, "")
		}
	}
	settings := &NativeSubagentSettings{}
	if settings.ResultMaxBytes, err = configuredInteger(fields, "result_max_bytes", defaultNativeSubagentResultMaxBytes, 1, maxNativeToolBytes, settingPath, section); err != nil {
		return nil, err
	}
	if settings.RemoteTimeoutMs, err = configuredInteger(fields, "remote_timeout_ms", defaultNativeSubagentTimeoutMS, 1000, maxNativeSubagentTimeoutMS, settingPath, section); err != nil {
		return nil, err
	}
	if settings.DefaultWaitMs, err = configuredInteger(fields, "default_wait_ms", DefaultNativeAgentWaitMs, 1, maxToolTimeoutMs, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxConcurrent, err = configuredInteger(fields, "max_concurrent", defaultNativeSubagentMaxConcurrent, 1, maxNativeSubagentConcurrent, settingPath, section); err != nil {
		return nil, err
	}
	if settings.ListMaxBytes, err = configuredInteger(fields, "list_max_bytes", defaultNativeSubagentListMaxBytes, 0, maxNativeSubagentListMaxBytes, settingPath, section); err != nil {
		return nil, err
	}
	if settings.KeepFinished, err = configuredInteger(fields, "keep_finished", defaultNativeSubagentKeepDone, 1, maxNativeSubagentKeepDone, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxQueued, err = configuredInteger(fields, "max_queued", defaultNativeSubagentMaxQueued, 0, maxNativeSubagentMaxQueued, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxQueueWaitMS, err = configuredInteger(fields, "max_queue_wait_ms", defaultNativeSubagentMaxQueueWaitMS, 0, maxNativeSubagentTimeoutMS, settingPath, section); err != nil {
		return nil, err
	}
	if settings.ChangedFilesMax, err = configuredInteger(fields, "changed_files_max", defaultNativeSubagentChangedFilesMax, 0, maxNativeSubagentChangedFilesMax, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxTags, err = configuredInteger(fields, "max_tags", defaultNativeTaskMaxTags, 1, maxNativeTaskMaxTags, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxTagChars, err = configuredInteger(fields, "max_tag_chars", defaultNativeTaskMaxTagChars, 1, maxNativeTaskMaxTagChars, settingPath, section); err != nil {
		return nil, err
	}
	if settings.BackgroundWriters, err = bashBool(fields, "background_writers", false, settingPath+": "+section); err != nil {
		return nil, err
	}
	if settings.ModelChoice, err = bashBool(fields, "model_choice", false, settingPath+": "+section); err != nil {
		return nil, err
	}
	if settings.SandboxChoice, err = normalizeSandboxChoiceNames(fields["sandbox_choice"], settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxBackgroundWriters, err = configuredInteger(fields, "max_background_writers", defaultNativeSubagentMaxBackgroundWriters, 1, maxNativeSubagentConcurrent, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxDepth, err = configuredInteger(fields, "max_depth", defaultNativeSubagentMaxDepth, 1, maxNativeSubagentMaxDepth, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxRunsPerRoot, err = configuredInteger(fields, "max_runs_per_root", defaultNativeSubagentMaxRunsPerRoot, 1, maxNativeSubagentMaxRuns, settingPath, section); err != nil {
		return nil, err
	}
	if settings.MaxRunsPerSession, err = configuredInteger(fields, "max_runs_per_session", defaultNativeSubagentMaxRunsPerSession, 1, maxNativeSubagentMaxRuns, settingPath, section); err != nil {
		return nil, err
	}
	if settings.PersistRuns, err = bashBool(fields, "persist_runs", true, settingPath+": "+section); err != nil {
		return nil, err
	}
	if settings.DeleteTranscripts, err = bashBool(fields, "delete_transcripts", false, settingPath+": "+section); err != nil {
		return nil, err
	}
	if settings.DenyAgents, err = subagentDenyAgents(fields, settingPath, section); err != nil {
		return nil, err
	}
	if settings.StorageDir, err = normalizeNativeSubagentStorageDir(fields, cwd, toolStorageDir, settingPath); err != nil {
		return nil, err
	}
	if settings.Worktree, err = normalizeNativeSubagentWorktree(fields["worktree"], cwd, settingPath); err != nil {
		return nil, err
	}
	agentsRaw, hasAgents := fields["agents"]
	hasAgents = hasAgents && strings.TrimSpace(string(agentsRaw)) != "null"
	missingOK, err := bashBool(fields, "agents_dir_missing_ok", false, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	override, err := bashBool(fields, "agents_dir_override", false, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	// Zero agents is a valid state (a new project the model fills itself), so a section
	// with neither agents nor agents_dir is fine: it reads the default folders.
	dirs, configured, err := normalizeSubagentAgentDirs(fields, cwd, settingPath, missingOK, defaultAgentDirs)
	if err != nil {
		return nil, err
	}
	settings.ConfiguredAgentDirs = configured
	for _, dir := range dirs {
		settings.AgentDirs = append(settings.AgentDirs, dir.path)
	}
	taken := make(map[string]takenSubagent)
	if hasAgents {
		names, err := orderedObjectKeys(agentsRaw)
		if err != nil {
			return nil, configError("%s: %s.agents must be an object", settingPath, section)
		}
		agentFields, err := decodeConfigObject(agentsRaw, settingPath+": "+section+".agents")
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if !subagentNamePattern.MatchString(name) {
				return nil, configError("%s: %s.agents.%s: the name must be 1 to 64 letters, digits, underscores or hyphens", settingPath, section, name)
			}
			agent, err := normalizeNativeSubagentAgent(name, agentFields[name], settingPath, filepath.Dir(settingPath), cwd, promptDirs)
			if err != nil {
				return nil, err
			}
			taken[name] = takenSubagent{source: settingPath + " (" + section + ".agents)", kind: subagentFromInline}
			settings.Agents = append(settings.Agents, agent)
		}
	}
	inline := len(settings.Agents)
	for _, dir := range dirs {
		agents, err := loadSubagentDirAgents(dir, settingPath, taken, override, subagentPromptSource{cwd: cwd, dirs: promptDirs})
		if err != nil {
			return nil, err
		}
		settings.Agents = withSubagentOverrides(settings.Agents, agents, inline)
	}
	settings.Agents = withoutDeniedSubagents(settings.Agents, settings.DenyAgents)
	return settings, nil
}

func normalizeNativeSubagentStorageDir(fields map[string]json.RawMessage, cwd, toolStorageDir, settingPath string) (string, error) {
	const field = "tools.native.subagent.storage_dir"
	dir, err := normalizeToolStorageSubdir(fields, defaultNativeSubagentStorageDir, cwd, toolStorageDir, field, settingPath)
	var problem *ConfigError
	if err != nil && !errors.As(err, &problem) {
		// Keep the config error of a path that cannot be made absolute, so it still maps to 422.
		return "", configError("%s: %s could not be resolved: %v", settingPath, field, errors.Unwrap(err))
	}
	return dir, err
}

// checkAgentDefinitionKeys refuses a key of one agent definition that the loader does not read:
// the removed paths and read_only by name with their hint, any other unknown key with the list of
// the known ones. Inline agents (tools.native.subagent.agents) and agent folders (agent.json) are
// one definition and go through this one check; a folder drops its schema_version first.
func checkAgentDefinitionKeys(keys []string, settingPath, section string) error {
	for _, key := range keys {
		if key == "paths" {
			return configError("%s: %s.paths was removed; %s", settingPath, section, removedAgentPathsHint)
		}
		if key == "read_only" {
			return configError("%s: %s.read_only was removed; %s", settingPath, section, removedAgentReadOnlyHint)
		}
		if !containsString(nativeSubagentAgentKeys, key) {
			return unsupportedToolKey(settingPath+": "+section, key, nativeSubagentAgentKeys, "")
		}
	}
	return nil
}

func normalizeNativeSubagentAgent(name string, raw json.RawMessage, settingPath, settingDir, cwd string, promptDirs promptDocumentDirs) (NativeSubagentAgent, error) {
	section := "tools.native.subagent.agents." + name
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return NativeSubagentAgent{}, configError("%s: %s must be an object", settingPath, section)
	}
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return NativeSubagentAgent{}, configError("%s: %s must be an object", settingPath, section)
	}
	if err := checkAgentDefinitionKeys(keys, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	return buildNativeSubagentAgent(name, fields, subagentSource{path: settingPath, section: section, modelBase: settingDir, documentBase: cwd, prompt: subagentPromptSource{cwd: cwd, dirs: promptDirs}}, "", "")
}

// subagentSource says where an agent was defined, for error messages and for
// resolving the relative paths it names.
type subagentSource struct {
	// path and section start every error: "<path>: <section>.<key> ...".
	path    string
	section string
	// modelBase and documentBase are what a relative model and a relative
	// prompt_documents entry resolve from.
	modelBase    string
	documentBase string
	// prompt is what the prompt documents are also found from, whatever the agent's base.
	prompt subagentPromptSource
}

// subagentPromptSource is where an agent's prompt documents are found besides its own base:
// the session's working directory, which a default document of the same name replaces, and
// the default folders. The zero value finds nothing there, so an agent loaded in isolation
// (a test) reads no default document.
type subagentPromptSource struct {
	cwd  string
	dirs promptDocumentDirs
}

// buildNativeSubagentAgent turns already checked fields into an agent. promptFile is
// the text of an agent folder's prompt.md (empty for an inline agent) and
// promptFilePath its path.
func buildNativeSubagentAgent(name string, fields map[string]json.RawMessage, source subagentSource, promptFile, promptFilePath string) (NativeSubagentAgent, error) {
	settingPath, section, settingDir := source.path, source.section, source.modelBase
	var err error
	agent := NativeSubagentAgent{Name: name}
	if agent.Description, err = optionalSubagentString(fields, "description", settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if len([]rune(agent.Description)) > maxNativeSubagentDescriptionChars {
		return NativeSubagentAgent{}, configError("%s: %s.description must be at most %d characters", settingPath, section, maxNativeSubagentDescriptionChars)
	}
	model, err := optionalSubagentString(fields, "model", settingPath, section)
	if err != nil {
		return NativeSubagentAgent{}, err
	}
	agent.Model = model
	if model != "" {
		agent.ModelPath = resolveFrom(settingDir, expandHome(model))
	}
	if agent.Instructions, err = optionalSubagentString(fields, "instructions", settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	// prompt.md leads the agent's documents, so a default document that is that file is not
	// read again.
	promptFilePrepended := ""
	if strings.TrimSpace(promptFile) != "" {
		promptFilePrepended = promptFilePath
	}
	if agent.PromptDocuments, agent.PromptText, agent.promptDocumentMissed, err = loadSubagentPrompt(fields, []string{agent.Instructions, promptFile}, source, promptFilePrepended); err != nil {
		return NativeSubagentAgent{}, err
	}
	if promptFilePrepended != "" {
		agent.PromptDocuments = append([]string{promptFilePath}, agent.PromptDocuments...)
	}
	if agent.Tools, agent.HasTools, agent.DenyTools, agent.ToolsObject, err = optionalSubagentTools(fields, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.Toolset, err = optionalSubagentToolsets(fields, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.MaxToolRounds, err = configuredInteger(fields, "max_tool_rounds", defaultNativeSubagentMaxToolRounds, 1, maxConfiguredToolRounds, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.MaxRunTokens, err = configuredInteger(fields, "max_run_tokens", 0, 1, maxConfiguredRunTokens, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.TimeoutMS, err = configuredInteger(fields, "timeout_ms", defaultNativeSubagentTimeoutMS, 1000, maxNativeSubagentTimeoutMS, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.AutoCompaction, agent.HasAutoCompaction, err = optionalSubagentBool(fields, "auto_compaction", settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.CompactionTriggerTokens, err = configuredInteger(fields, "compaction_trigger_tokens", 0, 1, maxCompactionTriggerTokens, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.OverflowCompaction, agent.HasOverflowCompaction, err = optionalSubagentBool(fields, "overflow_compaction", settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if agent.HasAutoCompaction && !agent.AutoCompaction && agent.CompactionTriggerTokens > 0 {
		return NativeSubagentAgent{}, configError("%s: %s.compaction_trigger_tokens has no effect when auto_compaction is false", settingPath, section)
	}
	if agent.Isolation, err = subagentIsolation(fields, agent, settingPath, section); err != nil {
		return NativeSubagentAgent{}, err
	}
	if raw, has := fields["isolation"]; has && strings.TrimSpace(string(raw)) != "null" {
		agent.isolationKey = true
	}
	if raw, has := fields["sandbox"]; has && strings.TrimSpace(string(raw)) != "null" {
		agent.sandboxRaw = raw
	}
	return agent, nil
}

// loadSubagentPrompt reads the agent's prompt documents the way the session reads its own.
// Without a prompt_documents list (absent or null) they are the default documents, found
// from the session's working directory (discoverDefaultPromptDocuments); a list, even an
// empty one, replaces them. A listed relative path is searched in the agent's own base (its
// folder, or the working directory for an inline agent), the working directory, then the
// default folders (resolvePromptDocumentPath); ~ is expanded and an absolute path is read
// as it is. The files are read when the settings load, so a missing file fails the session
// at once and not in the middle of a child run. The prompt is the leading texts (the
// instructions, then an agent folder's prompt.md) and then each document, joined by a blank
// line. prompted is the path of the prompt.md that leads the agent's documents, or empty:
// a default document that is that file is not read again. missed are the paths searched
// where nothing was, for the settings stamp.
func loadSubagentPrompt(fields map[string]json.RawMessage, leading []string, source subagentSource, prompted string) (resolvedPaths []string, text string, missed []string, err error) {
	settingPath, section := source.path, source.section
	var paths []string
	listed := false
	if raw, exists := fields["prompt_documents"]; exists && strings.TrimSpace(string(raw)) != "null" {
		if err := json.Unmarshal(raw, &paths); err != nil || paths == nil {
			return nil, "", nil, configError("%s: %s.prompt_documents must be an array of file paths", settingPath, section)
		}
		listed = true
	}
	parts := make([]string, 0, len(paths)+len(leading))
	for _, lead := range leading {
		if strings.TrimSpace(lead) != "" {
			parts = append(parts, lead)
		}
	}
	// Never nil, as the agent definitions' JSON (and so a fingerprint) has always had it.
	resolvedPaths = make([]string, 0, len(paths))
	if !listed {
		defaults, shadows, err := discoverDefaultPromptDocuments(source.prompt.dirs, source.prompt.cwd, settingPath, section+".prompt_documents")
		if err != nil {
			return nil, "", nil, err
		}
		for _, resolved := range defaults {
			if prompted != "" && realPath(resolved) == realPath(prompted) {
				continue
			}
			contents, err := readConfigTextFile(resolved)
			if err != nil {
				return nil, "", nil, configError("%s: %s.prompt_documents could not be read: %s: %v", settingPath, section, resolved, err)
			}
			parts = append(parts, string(contents))
			resolvedPaths = append(resolvedPaths, resolved)
		}
		return resolvedPaths, strings.Join(parts, "\n\n"), shadows, nil
	}
	primary := nonEmptyStrings(source.documentBase, source.prompt.cwd)
	fallback := source.prompt.dirs.fallbackOrder()
	seen := make(map[string]struct{}, len(paths))
	for index, document := range paths {
		document = strings.TrimSpace(document)
		if document == "" {
			return nil, "", nil, configError("%s: %s.prompt_documents[%d] must be a non-empty string", settingPath, section, index)
		}
		resolved, shadows, searched, err := resolvePromptDocumentPath(document, primary, fallback)
		missed = append(missed, shadows...)
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil, configError("%s: %s.prompt_documents[%d] could not be read: %s%s", settingPath, section, index, resolved, notFoundSuffix(searched))
		}
		// The same file twice, written alike or by two paths to it, is refused.
		real := realPath(resolved)
		if _, duplicate := seen[real]; duplicate {
			return nil, "", nil, configError("%s: %s.prompt_documents lists %s twice", settingPath, section, resolved)
		}
		seen[real] = struct{}{}
		contents, err := readConfigTextFile(resolved)
		if err != nil {
			return nil, "", nil, configError("%s: %s.prompt_documents[%d] could not be read: %s: %v", settingPath, section, index, resolved, err)
		}
		parts = append(parts, string(contents))
		resolvedPaths = append(resolvedPaths, resolved)
	}
	return resolvedPaths, strings.Join(parts, "\n\n"), missed, nil
}

// optionalSubagentBool reads a boolean that may be absent or null; has reports whether
// a value was written.
func optionalSubagentBool(fields map[string]json.RawMessage, name, settingPath, section string) (value, has bool, err error) {
	raw, exists := fields[name]
	if !exists || strings.TrimSpace(string(raw)) == "null" {
		return false, false, nil
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, false, configError("%s: %s.%s must be a boolean", settingPath, section, name)
	}
	return value, true, nil
}

// optionalSubagentString reads a string that may be absent or null; a present
// value must not be blank.
func optionalSubagentString(fields map[string]json.RawMessage, name, settingPath, section string) (string, error) {
	raw, exists := fields[name]
	if !exists || strings.TrimSpace(string(raw)) == "null" {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || strings.TrimSpace(value) == "" {
		return "", configError("%s: %s.%s must be a non-empty string", settingPath, section, name)
	}
	return strings.TrimSpace(value), nil
}

// optionalSubagentToolsets reads the toolset key: a string or an array, trimmed; absent or null is none.
func optionalSubagentToolsets(fields map[string]json.RawMessage, settingPath, section string) ([]string, error) {
	raw, exists := fields["toolset"]
	if !exists {
		return nil, nil
	}
	ids, problem := parseToolsetRefs(raw, true)
	if problem != "" {
		return nil, configError("%s: %s.toolset %s", settingPath, section, problem)
	}
	return ids, nil
}

// optionalSubagentTools reads an agent's tools key: an array of tool names (the allow list),
// or an object with allow and deny arrays, written like a profile's tools block. It returns
// the allow list, whether there is one, and the deny list.
func optionalSubagentTools(fields map[string]json.RawMessage, settingPath, section string) (allow []string, hasAllow bool, deny []string, object bool, err error) {
	raw, exists := fields["tools"]
	if !exists || strings.TrimSpace(string(raw)) == "null" {
		return nil, false, nil, false, nil
	}
	if strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		settings, err := normalizeProfileTools(raw, settingPath+": "+section)
		if err != nil {
			return nil, false, nil, false, err
		}
		return settings.Allow, settings.HasAllow, settings.Deny, true, nil
	}
	names, hasAllow, err := subagentToolNames(raw, settingPath, section)
	return names, hasAllow, nil, false, err
}

func subagentToolNames(raw json.RawMessage, settingPath, section string) ([]string, bool, error) {
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil || names == nil {
		return nil, false, configError("%s: %s.tools must be an array of tool names, or an object with allow and deny", settingPath, section)
	}
	seen := make(map[string]struct{}, len(names))
	for index, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, false, configError("%s: %s.tools[%d] must be a non-empty string", settingPath, section, index)
		}
		_, removed := removedToolHint(name)
		_, split := splitNativeTools[name]
		if removed || split || strings.HasPrefix(name, ProfileToolMCPPrefix) {
			if err := checkProfileToolEntry(name); err != nil {
				return nil, false, configError("%s: %s.tools[%d] %v", settingPath, section, index, err)
			}
		}
		if _, duplicate := seen[name]; duplicate {
			return nil, false, configError("%s: %s.tools lists %s twice", settingPath, section, name)
		}
		seen[name] = struct{}{}
		names[index] = name
	}
	return names, true, nil
}

// ChangeTools returns the tools of the agent's list that can change files or run code,
// in list order.
func (a NativeSubagentAgent) ChangeTools() []string {
	var names []string
	for _, name := range a.Tools {
		if containsString(agentChangeTools, name) {
			names = append(names, name)
		}
	}
	return names
}

// ToolsUnrestricted reports whether the agent's own tools list leaves the whole catalog in
// place: no list, or an array that names only the deprecated opt-in tools (async, exec, tool_smith,
// subagent, profile_message, load_tool), which a child has by default now. An empty list is a
// list: it allows nothing, as an empty tools.allow does; so is an allow of the object form.
func (a NativeSubagentAgent) ToolsUnrestricted() bool {
	if !a.HasTools {
		return true
	}
	if len(a.Tools) == 0 || a.ToolsObject {
		return false
	}
	for _, name := range a.Tools {
		if !containsString(deprecatedAgentTools, name) {
			return false
		}
	}
	return true
}

// ToolsListDeprecated reports whether the agent's tools list is one that names only the
// deprecated opt-in tools, which the loader ignores (and warns about).
func (a NativeSubagentAgent) ToolsListDeprecated() bool {
	return a.HasTools && len(a.Tools) > 0 && !a.ToolsObject && a.ToolsUnrestricted()
}

// ToolSettings is the agent's own narrowing as a profile's tools block: its allow list when it
// restricts, and its deny list and the session profile's tools.deny (sessionDeny). The child
// catalog is the registered one shown by it, the way applyProfileTools shows a profile's.
func (a NativeSubagentAgent) ToolSettings(sessionDeny []string) ProfileToolSettings {
	settings := ProfileToolSettings{Restricted: true}
	if !a.ToolsUnrestricted() {
		settings.HasAllow, settings.Allow = true, a.Tools
	}
	settings.Deny = append(append([]string(nil), sessionDeny...), a.DenyTools...)
	return settings
}

// ChangesFiles reports whether the agent can change files: it can when it has no tools list;
// with a list, when the list names a tool that can. Once the subagent tool has built the
// agent's catalog, NoChangeTools says there is no such tool in it. There is no read-only mode:
// whether the files a run changes are the session's own is isolation's to say (ChangesWorkspace).
// MCP tools are not counted here, because the loaded tools are not known to the settings: the
// sub-agent tool adds an MCP tool that may write when it classifies a call (subagentAgent.changesFiles).
func (a NativeSubagentAgent) ChangesFiles() bool {
	if a.NoChangeTools {
		return false
	}
	if a.ToolsUnrestricted() {
		return true
	}
	return len(a.ChangeTools()) > 0
}

// ToolsetKeySeparator joins the toolset IDs of an agent into one key. An ID never holds
// it, and the order of the IDs is their precedence, so [a, b] and [b, a] are two keys.
const ToolsetKeySeparator = "+"

// ToolsetKey is the key of the agent's toolsets in SessionConfig.AgentToolsets: the ID
// itself for one toolset, the IDs joined for several, empty for none.
func (a NativeSubagentAgent) ToolsetKey() string {
	return strings.Join(a.Toolset, ToolsetKeySeparator)
}
