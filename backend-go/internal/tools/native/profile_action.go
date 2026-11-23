package native

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// profileActionDescription is the description of extension.profile_action; the sample manifest
// carries the same text. Its first line is the lazy summary.
const profileActionDescription = "Compact or reset another local profile's conversation.\nreset is refused while the profile runs; compact waits for the run to end. Not your own profile."

// profileActionInputSchema is the input of extension.profile_action: both fields are required, and
// the path names one other profile.
var profileActionInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "action":{"type":"string","enum":["compact","reset"],"description":"compact: compact its transcript now. reset: delete its transcript and history."},
    "path":{"type":"string","minLength":1,"description":"[[<workspace>/]<session>/]<category>/<name> or local:<workspace>/<session>/<category>/<name>."}
  },
  "required":["action","path"],
  "additionalProperties":false
}`)

// profileActionTool is extension.profile_action: it compacts or resets another profile's transcript
// through the ProfileActions port. It changes state, so it is not ReadOnly.
type profileActionTool struct {
	settings sessionfs.ExtensionProfileActionSettings
	profiles TranscriptProfiles
	actions  ProfileActions
}

// NewProfileActionTool constructs extension.profile_action. profiles may be nil (the read policy is
// then not applied: there is no transcript to name) and actions may be nil (the tool then answers
// that profiles are unavailable).
func NewProfileActionTool(settings sessionfs.ExtensionProfileActionSettings, profiles TranscriptProfiles, actions ProfileActions) (tools.Tool, error) {
	validator, err := tools.CompileSchema(profileActionInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile profile_action schema: %w", err)
	}
	tool := &profileActionTool{settings: settings, profiles: profiles, actions: actions}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          extensionProfileActionToolID,
			Source:      "extension",
			Name:        "profile_action",
			Description: profileActionDescription,
			InputSchema: append(json.RawMessage(nil), profileActionInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           false,
		NormalizeArguments: normalizeProfileActionArguments,
		ExampleOperation:   json.RawMessage(`{"action":"compact","path":"dev/reviewer"}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

// normalizeProfileActionArguments folds operation/op into action and spells the action as its
// enum value.
func normalizeProfileActionArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeAliasKey(normalized, "action", "operation", "op")
	tools.NormalizeEnum(normalized, "action", "")
	return normalized
}

// fail is an error result: the summary is the v1 summary and, in v2, the one-line message.
func (t *profileActionTool) fail(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := tools.ExecutionErrorResult("", status, code, summary, information...)
	res.Msg = oneLine(summary)
	return res
}

// failQuiet is an error whose code says it all in v2: the summary (config-key prose) is v1 only.
func (t *profileActionTool) failQuiet(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := t.fail(status, code, summary, information...)
	res.Msg = ""
	return res
}

// execute runs the gates in order: a sub-agent (always refused), plan mode, the path form, the
// caller's own profile, the read policy on the target's transcript, and the port, whose answer
// *ProfileDeniedError is the target's access refusing the caller. The result names the profile by
// its canonical path, whatever form the input used.
func (t *profileActionTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	action, path := stringArgument(arguments, "action"), stringArgument(arguments, "path")
	if execution.AgentDepth > 0 {
		return t.fail(tools.StatusForbidden, "profile_children_denied", "A sub-agent may not "+action+" a profile")
	}
	// The tool is lazy-capable, and a call through load_tool may not pass the catalog's plan-mode
	// filter: it refuses here as well.
	if execution.PlanMode || execution.PlanGuarded {
		return t.fail(tools.StatusForbidden, "profile_plan_mode_denied", "Plan mode changes nothing: "+action+" is refused in plan mode")
	}
	address, ok := parseLocalPath(path)
	if !ok || address.Kind != sessionfs.LocalAddressProfile {
		res := t.failQuiet(tools.StatusInvalidInput, "invalid_path", "path names the profile to act on, and no other form", tools.Information{Key: "valid", Value: strings.Join(profileLocalForms, ", ")})
		res.Fix = map[string]any{"one_of": append([]string(nil), profileLocalForms...)}
		return res
	}
	session, profile := address.SessionRef(), address.Profile
	callerSession, callerProfile, hasCaller := strings.Cut(execution.SessionKey, "\x00")
	if !hasCaller || callerSession == "" || callerProfile == "" {
		return t.fail(tools.StatusForbidden, "profile_caller_unknown", "The caller's own profile is not known here: "+action+" needs a session and a profile")
	}
	if session == "" {
		session = callerSession
	}
	if addressIsCaller(address, callerSession, callerProfile) {
		return t.fail(tools.StatusInvalidInput, "profile_self", "A profile may not "+action+" itself from inside its own run: name another profile, or call "+action+" outside a run")
	}
	canonical := sessionfs.FormatLocalProfilePath("", session, profile)
	if t.profiles != nil {
		target, err := t.profiles.Profile(ctx, execution.SessionKey, session, profile)
		if denied := profileDenied(err); denied != nil {
			return t.failQuiet(tools.StatusForbidden, "profile_denied", profileAccessDeniedText(denied))
		}
		if err == nil && logicalTranscriptDenied(t.settings.Policy, target.Files.Messages, execution) {
			return t.failQuiet(tools.StatusForbidden, "profile_denied", "This profile's transcript is not readable by this tool: session_files.paths denies it")
		}
		if err == nil {
			canonical = profileCanonicalPath(target)
		}
	}
	if t.actions == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	switch action {
	case "compact":
		if err := t.actions.CompactProfile(ctx, execution.SessionKey, session, profile); err != nil {
			if denied := profileDenied(err); denied != nil {
				return t.failQuiet(tools.StatusForbidden, "profile_denied", profileAccessDeniedText(denied))
			}
			return t.fail(tools.StatusError, "profile_compact_failed", err.Error())
		}
		return t.done(canonical)
	case "reset":
		if err := t.actions.ResetProfile(ctx, execution.SessionKey, session, profile); err != nil {
			if denied := profileDenied(err); denied != nil {
				return t.failQuiet(tools.StatusForbidden, "profile_denied", profileAccessDeniedText(denied))
			}
			return t.fail(tools.StatusError, "profile_reset_failed", err.Error())
		}
		return t.done(canonical)
	}
	return t.fail(tools.StatusInvalidInput, "invalid_input", "action must be compact or reset")
}

// done returns the canonical path of the profile acted on.
func (t *profileActionTool) done(canonical string) tools.Result {
	return tools.Result{Body: canonical, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}
}
