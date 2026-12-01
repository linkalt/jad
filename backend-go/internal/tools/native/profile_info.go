package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// profileInfoDescription is the description of extension.profile_info; the sample manifest carries
// the same text. Its first line is the lazy summary.
const profileInfoDescription = "Inspect a profile or sub-agent run: yours in full, others as a summary.\n" +
	"profile: omit for yours; <category>/<name>, <session>/<category>/<name>, <workspace>/<session>/<category>/<name>, local:<workspace>/<session>/<category>/<name> or remote:<binding>/<session>/<category>/<name>.\n" +
	"subagent: run id (sub_...) on it. Omit: you in a sub-agent run, else none.\n" +
	"Yours: status, cwd, paths, usage, revisions, config. Run: status, cwd, id, paths, usage, agent config. Others: status + summary (profile_detail_unavailable).\n" +
	"Over {{response_max_bytes}} bytes: cut, with cut: true."

// profileInfoInputSchema is the input of extension.profile_info: an optional profile address and
// an optional sub-agent run id.
var profileInfoInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "profile":{"type":"string","description":"Omit or blank: your own profile. Otherwise a profile address in a form the description lists."},
    "subagent":{"type":"string","description":"Omit or blank: yourself in a sub-agent run, else no sub-agent. Otherwise the id of a sub-agent run."}
  },
  "additionalProperties":false
}`)

// The arguments profile_info takes.
const (
	profileInfoArgument         = "profile"
	profileInfoSubagentArgument = "subagent"
)

// profileInfoTool is extension.profile_info: the read-only inspection of one profile. A local
// profile is inspected through the inspector port, a remote one is the peer's summary.
type profileInfoTool struct {
	settings  sessionfs.ExtensionProfileInfoSettings
	inspector ProfileInspector
	// callers admits the caller of a remote read; nil refuses every remote read.
	callers ProfileCallerChecker
	// remotes are the remotes a remote: address may name; a remote summary is read there.
	remotes remoteSettings
}

// normalizeProfileInfoArguments trims a profile and a sub-agent given as text; any other type is
// left for the schema to refuse.
func normalizeProfileInfoArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	for _, key := range []string{profileInfoArgument, profileInfoSubagentArgument} {
		if text, ok := normalized[key].(string); ok {
			normalized[key] = strings.TrimSpace(text)
		}
	}
	return normalized
}

// profileInfoIgnoredArguments names no key: no declared argument is without effect. Returning nil
// also drops the keys a load_tool call around this one had stripped, so the call's IgnoredKeys are
// exactly its own stripped keys.
func profileInfoIgnoredArguments(map[string]any) []string { return nil }

// NewProfileInfoTool constructs extension.profile_info. inspector and callers may be nil: a local
// profile, respectively a remote one, then answers that profiles are unavailable. names and
// directory are the remotes a remote: address may name.
func NewProfileInfoTool(settings sessionfs.ExtensionProfileInfoSettings, inspector ProfileInspector, callers ProfileCallerChecker, names []string, directory *remote.Directory) (tools.Tool, error) {
	validator, err := tools.CompileSchema(profileInfoInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile profile_info schema: %w", err)
	}
	tool := &profileInfoTool{settings: settings, inspector: inspector, callers: callers, remotes: remoteSettings{names: names, directory: directory}}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          extensionProfileInfoToolID,
			Source:      "extension",
			Name:        "profile_info",
			Description: profileInfoDescription,
			InputSchema: append(json.RawMessage(nil), profileInfoInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		NormalizeArguments: normalizeProfileInfoArguments,
		IgnoredArguments:   profileInfoIgnoredArguments,
		ExampleOperation:   json.RawMessage(`{}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

// fail is an error result: the summary is the v1 summary and, in v2, the one-line message.
func (t *profileInfoTool) fail(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := tools.ExecutionErrorResult("", status, code, summary, information...)
	res.Msg = oneLine(summary)
	return res
}

// failQuiet is an error whose code says it all in v2: the summary is v1 only.
func (t *profileInfoTool) failQuiet(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := t.fail(status, code, summary, information...)
	res.Msg = ""
	return res
}

// execute checks the call before anything is looked up: profile and subagent are text or absent.
// A call is about a sub-agent run when subagent is given, or when a sub-agent run names no profile
// (itself); any other is about a profile. A remote: profile is read on its peer, any other is
// inspected locally. A key the call does not take is ignored and named on a successful result.
func (t *profileInfoTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	text := map[string]string{}
	for _, key := range []string{profileInfoArgument, profileInfoSubagentArgument} {
		raw, given := arguments[key]
		if !given {
			continue
		}
		value, ok := raw.(string)
		if !ok {
			return t.fail(tools.StatusInvalidInput, "invalid_input", key+" must be a string: omit it when it does not apply")
		}
		text[key] = strings.TrimSpace(value)
	}
	address, subagent := text[profileInfoArgument], text[profileInfoSubagentArgument]
	var result tools.Result
	switch {
	case subagent == "" && (address != "" || execution.AgentDepth <= 0):
		if strings.HasPrefix(address, remote.Prefix) {
			result = t.remoteSummary(ctx, execution, address, "")
		} else {
			result = t.local(ctx, execution, address)
		}
	case strings.HasPrefix(address, remote.Prefix):
		result = t.remoteSummary(ctx, execution, address, subagent)
	default:
		result = t.localSubagent(ctx, execution, address, subagent)
	}
	return t.withIgnored(result, arguments, execution)
}

// withIgnored names the keys a direct call carries that the tool does not take under ignored in
// the head of a successful result, after the keys the catalog stripped (the catalog names those
// itself when none is direct), as profile_transcript does.
func (t *profileInfoTool) withIgnored(result tools.Result, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	if result.Error != "" || tools.HasHeadKey(result.Head, "ignored") {
		return result
	}
	var direct []string
	for key := range arguments {
		if key != profileInfoArgument && key != profileInfoSubagentArgument && !slices.Contains(execution.IgnoredKeys, key) {
			direct = append(direct, key)
		}
	}
	if len(direct) == 0 {
		return result
	}
	slices.Sort(direct)
	ignored := append(slices.Clone(execution.IgnoredKeys), direct...)
	result.Head = append(slices.Clone(result.Head), tools.Information{Key: "ignored", Value: ignored})
	return result
}

// local inspects one local profile: the caller's own when address is empty. The inspection is
// bound to the execution, its read path rules and hide-paths setting; the result is rendered
// within response_max_bytes.
func (t *profileInfoTool) local(ctx context.Context, execution tools.ExecutionContext, address string) tools.Result {
	if t.inspector == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	policy := t.settings.Policy
	inspection, err := t.inspector.InspectProfile(ctx, ProfileInspectionRequest{
		Execution:               execution,
		Address:                 address,
		HidePaths:               t.settings.HidePaths,
		AllowCrossProfileDetail: t.settings.AllowCrossProfileDetail,
		TranscriptDenied: func(path string) bool {
			return logicalTranscriptDenied(policy, path, execution)
		},
	})
	if err != nil {
		return t.inspectionFailure(err)
	}
	return renderProfileInspection(inspection, t.settings.ResponseMaxBytes)
}

// localSubagent inspects one sub-agent run of a local profile: address names the profile (empty:
// the caller's own, or the run's for a sub-agent calling for itself) and subagent the run (empty:
// the calling run). The inspection is bound like a profile's; the result is rendered within
// response_max_bytes.
func (t *profileInfoTool) localSubagent(ctx context.Context, execution tools.ExecutionContext, address, subagent string) tools.Result {
	if t.inspector == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	policy := t.settings.Policy
	inspection, err := t.inspector.InspectSubagent(ctx, SubagentInspectionRequest{
		Execution:               execution,
		Profile:                 address,
		Subagent:                subagent,
		HidePaths:               t.settings.HidePaths,
		AllowCrossProfileDetail: t.settings.AllowCrossProfileDetail,
		TranscriptDenied: func(path string) bool {
			return logicalTranscriptDenied(policy, path, execution)
		},
	})
	if err != nil {
		return t.inspectionFailure(err)
	}
	return renderSubagentInspection(inspection, t.settings.ResponseMaxBytes)
}

// inspectionFailure is the answer for a failed inspection, by its class. No answer carries a
// path, a loader diagnostic or anything of another profile.
func (t *profileInfoTool) inspectionFailure(err error) tools.Result {
	if denied := profileDenied(err); denied != nil {
		return t.failQuiet(tools.StatusForbidden, "profile_denied", profileAccessDeniedText(denied))
	}
	class := ProfileInspectionUnavailable
	var failure *ProfileInspectionError
	if errors.As(err, &failure) {
		class = failure.Class
	}
	switch class {
	case ProfileInspectionInvalidAddress:
		return t.fail(tools.StatusInvalidInput, "invalid_profile_ref", "profile is not a profile address: omit it for your own, or write "+sessionfs.MessageRefForms)
	case ProfileInspectionNoCaller:
		return t.fail(tools.StatusForbidden, "profile_caller_unknown", "The calling profile is not known here: profile_info needs a run of a profile of a session")
	case ProfileInspectionUnknown:
		return t.fail(tools.StatusNotFound, "unknown_profile", "No profile you may reach has this address")
	case ProfileInspectionUnknownSubagent:
		return t.fail(tools.StatusNotFound, "unknown_subagent", "No sub-agent run you may reach has this id on that profile")
	case ProfileInspectionTranscriptDenied:
		return t.fail(tools.StatusForbidden, "profile_denied", "Your read path rules deny this profile's transcript")
	case ProfileInspectionPathsHidden:
		return t.fail(tools.StatusForbidden, "profile_paths_hidden", "Your profile's detail holds host paths, which this run may not see")
	}
	return t.fail(tools.StatusError, "profile_unavailable", "The profile could not be inspected")
}
