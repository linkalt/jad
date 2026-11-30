package sessionfs

import (
	"encoding/json"
	"strings"
)

const (
	defaultNativeProfileMessageTimeoutMS      int64 = 600_000
	maxNativeProfileMessageTimeoutMS          int64 = maxToolTimeoutMs
	defaultNativeProfileMessageResultMaxBytes int64 = 16 * 1024
	maxNativeProfileMessageMaxChain           int64 = 8
	defaultNativeProfileMessageMaxQueued      int64 = 4
	maxNativeProfileMessageMaxQueued          int64 = 256
)

// DefaultNativeAgentWaitMs is the default_wait_ms of subagent and profile_message: a model
// run usually takes longer than a shell command, so these calls wait longer for the answer
// than tools.native.async default_wait_ms (which the other start tools use) before they
// hand back an id to collect with async.
const DefaultNativeAgentWaitMs int64 = 120_000

// DefaultProfileMessageMaxChain is the longest chain of profiles a message may travel
// through when max_chain is not set: the caller and one profile it reaches.
const DefaultProfileMessageMaxChain = 2

// The queue_recovery values: what a server does at start with the messages that were still
// queued for a busy target when it stopped (the durable profile_message queue).
const (
	// ProfileMessageQueueRecoveryRedispatch (default) queues them again, in their order, for
	// their target; one whose deadline passed is dropped.
	ProfileMessageQueueRecoveryRedispatch = "redispatch"
	// ProfileMessageQueueRecoveryMarkRecoverable keeps them on disk, marked recoverable, and
	// sends none.
	ProfileMessageQueueRecoveryMarkRecoverable = "mark_recoverable"
	// ProfileMessageQueueRecoveryOff deletes them.
	ProfileMessageQueueRecoveryOff = "off"
)

// nativeProfileMessageKeys are the keys the section knows. deny_profiles and sessions (the
// removed v1 keys) are refused before this list is looked at, so that they get their replacement
// hint, not a generic unknown key.
var nativeProfileMessageKeys = []string{"timeout_ms", "busy_wait_ms", "result_max_bytes", "context_trigger", "max_chain", "max_queued_per_profile", "default_wait_ms", "model_choice", "sandbox_choice", "wait_controls", "queue_recovery"}

// NativeProfileMessageSettings holds the settings of native.profile_message. A nil
// pointer in SessionConfig means the tool is not configured.
type NativeProfileMessageSettings struct {
	// TimeoutMs bounds the whole call, the time queued behind a busy target included.
	TimeoutMs int
	// DefaultWaitMs is how long a call that sends no wait_ms waits for the answer before
	// it returns an id, clamped to tools.native.async max_wait_ms. Zero (settings built in
	// code) means the async default_wait_ms.
	// A call that later calls of its response wait behind (ExecutionContext.BatchWaiting) waits
	// the async default_wait_ms instead.
	DefaultWaitMs int64
	// BusyWaitMs is the longest a call may stay queued behind a busy target before it fails
	// with profile_busy; 0 (default) sets no limit of its own, so TimeoutMs bounds the wait.
	BusyWaitMs int
	// MaxQueued is the most calls that may wait for one target profile at once; a call
	// over it fails at once with profile_busy. 0 queues nobody: a busy target fails at once.
	MaxQueued int
	// ResultMaxBytes is the most reply text one call returns.
	ResultMaxBytes int
	// MaxChain is the most profiles one message chain may hold, the first caller included.
	// 2 lets a profile message another but that one message no further. It is a cap of its
	// own beside tools.native.subagent.max_depth (NativeSubagentSettings.RunMaxDepth): a message
	// must pass both, so a longer max_chain never lets a chain run deeper than max_depth.
	MaxChain int
	// Remotes are the names of the remote bindings the model may message with remote:<name>/...:
	// the session's remote_keys whose binding is not closed by remote.access. It is not a setting;
	// the catalog sets it, so a session without a key reaches no other server.
	Remotes []string `json:"-"`
	// ContextTrigger (context_trigger) is what happens to the target's transcript before a
	// message: nothing (default), a compaction before every message, or a reset of its whole
	// history before every message.
	ContextTrigger ProfileMessageContextTrigger
	// ModelChoice (model_choice, off by default) gives the tool a model argument, the model
	// the target answers with. Off, the tool's definition is the one it had before the model
	// argument existed, and a call cannot name a model.
	ModelChoice bool
	// SandboxChoice (sandbox_choice, off by default) are the sandbox templates a call's sandbox
	// argument may pick for the target's run; SandboxChoices are them resolved by the
	// catalog-layout loader in the caller's session.
	SandboxChoice  []string
	SandboxChoices []SandboxChoice `json:"-"`
	// WaitControls (wait_controls, off by default) lets a run this tool starts in the target
	// profile show the user the stop-wait button, the countdown and the message panel of an
	// async(wait) the target's agent makes, in the target's own profile pane. The caller owns
	// it because it is the party that takes the target's answer; the target's own
	// tools.native.async.waiting_conversation still has to allow the wait. Off, a delegated run has
	// no wait control, as before the key existed.
	WaitControls bool
	// QueueRecovery (queue_recovery) is what a server does at start with this caller's messages
	// that were queued for a busy target when the server stopped: one of the
	// ProfileMessageQueueRecovery values, ProfileMessageQueueRecoveryRedispatch by default.
	QueueRecovery string
	// Caller is the calling session. Addresses are read by the grammar of message_address.go.
	// Set by the session loader, never by a setting.
	Caller MessageCaller `json:"-"`
	// Workspaces are the ids of the other workspaces a message may reach by local:<workspace>/...:
	// the listed workspaces of this process, when the caller's own workspace is listed too. It
	// only feeds the tool's description; the messenger decides.
	Workspaces []string `json:"-"`
	// GlobalDeny and WorkspaceDeny are the rules of G/global.json and of the caller's
	// workspace.json (profile_message.deny), set by the session loader; the messenger judges every
	// call by them again, this copy only keeps denied profiles out of the tool description.
	GlobalDeny    []MessageRule `json:"-"`
	WorkspaceDeny []MessageRule `json:"-"`
	// AccessDeniedTargets are the profiles of the caller's own session whose effective access
	// refuses their peers (access none), set by the session loader. Like the deny rules it only
	// keeps them out of the tool description; the messenger judges every call by the target's access.
	AccessDeniedTargets map[string]bool `json:"-"`
}

// removedProfileMessageSessionsHint: the sessions globs of the retired v1 layout no longer gate
// anything; a profile reaches any profile of a session of its workspace and of a listed
// workspace, and what it may not reach is a deny rule (design §30).
const removedProfileMessageSessionsHint = "other sessions and listed workspaces are reachable without it, written <session>/<category>/<profile> or local:<workspace>/<session>/<category>/<profile>; delete the key, and use profile_message.deny in workspace.json or global.json, or the target's access, to restrict what a profile may reach"

// removedProfileMessageDenyProfilesHint: deny_profiles named profiles by <category>/<profile> in
// the caller's workspace; deny is the one general rule list. The replacement for each entry is
// {"to": "local:*/*/<category>/<profile>"}, which refuses at least what the entry refused.
const removedProfileMessageDenyProfilesHint = `replace each entry <category>/<profile> with a deny rule {"to": "local:*/*/<category>/<profile>"} in profile_message.deny of workspace.json or global.json, and delete the key`

// normalizeNativeProfileMessageSettings reads tools.native.profile_message of the calling session
// caller. The keys of the retired v1 layout (sessions, deny_profiles) are errors that say what
// replaces them.
func normalizeNativeProfileMessageSettings(setting map[string]json.RawMessage, settingPath string, caller MessageCaller) (*NativeProfileMessageSettings, error) {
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
	raw, exists := nativeFields["profile_message"]
	if !exists {
		return nil, nil
	}
	const section = "tools.native.profile_message"
	fields, err := decodeConfigObject(raw, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	keys, err := orderedObjectKeys(raw)
	if err != nil {
		return nil, configError("%s: %s must be an object", settingPath, section)
	}
	if err := rejectRemovedApproval(fields, section, settingPath); err != nil {
		return nil, err
	}
	for _, key := range []string{"compact", "compact_after"} {
		if _, removed := fields[key]; removed {
			return nil, configError("%s: %s.%s was removed; %s", settingPath, section, key, removedProfileMessageCompactHint)
		}
	}
	if _, removed := fields["sessions"]; removed {
		return nil, configError("%s: %s.sessions was removed with workspace layout v1; %s", settingPath, section, removedProfileMessageSessionsHint)
	}
	if _, removed := fields["deny_profiles"]; removed {
		return nil, configError("%s: %s.deny_profiles was removed with workspace layout v1; %s", settingPath, section, removedProfileMessageDenyProfilesHint)
	}
	for _, key := range keys {
		if err := rejectRemovedReachKey(settingPath, section, key); err != nil {
			return nil, err
		}
		if !containsString(nativeProfileMessageKeys, key) {
			return nil, unsupportedToolKey(settingPath+": "+section, key, nativeProfileMessageKeys, "")
		}
	}
	timeoutMS, err := configuredInteger(fields, "timeout_ms", defaultNativeProfileMessageTimeoutMS, 1, maxNativeProfileMessageTimeoutMS, settingPath, section)
	if err != nil {
		return nil, err
	}
	busyWaitMS, err := configuredInteger(fields, "busy_wait_ms", 0, 0, maxNativeProfileMessageTimeoutMS, settingPath, section)
	if err != nil {
		return nil, err
	}
	if busyWaitMS > timeoutMS {
		return nil, configError("%s: %s.busy_wait_ms must not exceed timeout_ms", settingPath, section)
	}
	defaultWaitMS, err := configuredInteger(fields, "default_wait_ms", DefaultNativeAgentWaitMs, 1, maxToolTimeoutMs, settingPath, section)
	if err != nil {
		return nil, err
	}
	resultMaxBytes, err := configuredInteger(fields, "result_max_bytes", defaultNativeProfileMessageResultMaxBytes, 1, maxNativeToolBytes, settingPath, section)
	if err != nil {
		return nil, err
	}
	maxChain, err := configuredInteger(fields, "max_chain", int64(DefaultProfileMessageMaxChain), 2, maxNativeProfileMessageMaxChain, settingPath, section)
	if err != nil {
		return nil, err
	}
	maxQueued, err := configuredInteger(fields, "max_queued_per_profile", defaultNativeProfileMessageMaxQueued, 0, maxNativeProfileMessageMaxQueued, settingPath, section)
	if err != nil {
		return nil, err
	}
	contextTrigger, err := normalizeProfileMessageContextTrigger(fields, settingPath, section)
	if err != nil {
		return nil, err
	}
	modelChoice, err := bashBool(fields, "model_choice", false, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	sandboxChoice, err := normalizeSandboxChoiceNames(fields["sandbox_choice"], settingPath, section)
	if err != nil {
		return nil, err
	}
	waitControls, err := bashBool(fields, "wait_controls", false, settingPath+": "+section)
	if err != nil {
		return nil, err
	}
	queueRecovery, err := normalizeProfileMessageQueueRecovery(fields, settingPath, section)
	if err != nil {
		return nil, err
	}
	return &NativeProfileMessageSettings{Caller: caller, ModelChoice: modelChoice, WaitControls: waitControls, QueueRecovery: queueRecovery, SandboxChoice: sandboxChoice, TimeoutMs: int(timeoutMS), DefaultWaitMs: defaultWaitMS, BusyWaitMs: int(busyWaitMS), MaxQueued: int(maxQueued), ResultMaxBytes: int(resultMaxBytes), MaxChain: int(maxChain), ContextTrigger: contextTrigger}, nil
}

// normalizeProfileMessageQueueRecovery reads queue_recovery: absent or null is
// ProfileMessageQueueRecoveryRedispatch; any other value than the three names is refused.
func normalizeProfileMessageQueueRecovery(fields map[string]json.RawMessage, settingPath, section string) (string, error) {
	raw, exists := fields["queue_recovery"]
	if !exists || strings.TrimSpace(string(raw)) == "null" {
		return ProfileMessageQueueRecoveryRedispatch, nil
	}
	var mode string
	if json.Unmarshal(raw, &mode) != nil || (mode != ProfileMessageQueueRecoveryRedispatch && mode != ProfileMessageQueueRecoveryMarkRecoverable && mode != ProfileMessageQueueRecoveryOff) {
		return "", configError("%s: %s.queue_recovery must be \"redispatch\", \"mark_recoverable\" or \"off\"", settingPath, section)
	}
	return mode, nil
}

// ProfileMessageTargets returns the session's profiles other than the caller's own, in session
// order: the profiles the tool description lists (before the deny rules are applied to them).
func ProfileMessageTargets(sessionProfiles []string, caller string) []string {
	var targets []string
	for _, id := range sessionProfiles {
		if id != caller {
			targets = append(targets, id)
		}
	}
	return targets
}
