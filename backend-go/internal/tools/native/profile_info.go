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
const profileInfoDescription = "Inspect one profile: yours in full, another as a summary.\n" +
	"profile: omit for yours; <category>/<name>, <session>/<category>/<name>, <workspace>/<session>/<category>/<name>, local:<workspace>/<session>/<category>/<name> or remote:<binding>/<session>/<category>/<name>. No other argument; top-level runs only.\n" +
	"Yours: labeled lines (paths, usage, config revision, file revisions: profile_edit if_match), then your profile file as a json block. Another: profile_detail_unavailable with its input tokens.\n" +
	"Results: one larger than {{response_max_bytes}} bytes fails with too_large, never cut."

// profileInfoInputSchema is the input of extension.profile_info: one optional profile address.
var profileInfoInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "profile":{"type":"string","description":"Omit or blank: your own profile. Otherwise a profile address in a form the description lists."}
  },
  "additionalProperties":false
}`)

// profileInfoArgument is the one argument profile_info takes.
const profileInfoArgument = "profile"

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

// normalizeProfileInfoArguments trims a profile given as text; any other type is left for the
// schema to refuse.
func normalizeProfileInfoArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	if text, ok := normalized[profileInfoArgument].(string); ok {
		normalized[profileInfoArgument] = strings.TrimSpace(text)
	}
	return normalized
}

// profileInfoIgnoredArguments names no key: a call has no argument without effect. Returning nil
// also drops the keys a load_tool call around this one had stripped, so the call's IgnoredKeys are
// exactly its own stripped keys, which the tool refuses.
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

// execute checks the call before anything is looked up: no argument besides profile (the
// catalog's stripped keys and, for a direct call, any other key), profile text or absent, and a
// top-level caller. Then a remote: address is read on its peer and any other is inspected locally.
func (t *profileInfoTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	if unknown := profileInfoUnknownArguments(arguments, execution); len(unknown) > 0 {
		return t.unknownArguments(unknown)
	}
	address := ""
	if raw, given := arguments[profileInfoArgument]; given {
		text, ok := raw.(string)
		if !ok {
			return t.fail(tools.StatusInvalidInput, "invalid_input", "profile must be a string: omit it for your own profile")
		}
		address = strings.TrimSpace(text)
	}
	if execution.AgentDepth != 0 {
		return t.childDenied()
	}
	if strings.HasPrefix(address, remote.Prefix) {
		return t.remoteSummary(ctx, execution, address)
	}
	return t.local(ctx, execution, address)
}

// profileInfoUnknownArguments are the call's keys other than profile: the keys the catalog
// stripped from this call, then those a direct call carries, sorted.
func profileInfoUnknownArguments(arguments map[string]any, execution tools.ExecutionContext) []string {
	unknown := slices.Clone(execution.IgnoredKeys)
	var direct []string
	for key := range arguments {
		if key != profileInfoArgument && !slices.Contains(unknown, key) {
			direct = append(direct, key)
		}
	}
	slices.Sort(direct)
	return append(unknown, direct...)
}

// unknownArguments refuses a call with arguments besides profile, saying how an older call is
// written now.
func (t *profileInfoTool) unknownArguments(keys []string) tools.Result {
	res := t.fail(tools.StatusInvalidInput, "unknown_argument",
		"profile_info takes only profile (omit it for your own). An old path is now profile; sections, listings, cursors, limits, filters and agent: are gone: your own profile's result already holds its file, config revision and file revisions",
		tools.Information{Key: "keys", Value: strings.Join(keys, ", ")})
	res.Head = []tools.Information{{Key: "keys", Value: keys}}
	return res
}

// childDenied refuses a sub-agent: profile_info inspects for top-level runs only, whatever the
// target.
func (t *profileInfoTool) childDenied() tools.Result {
	return t.fail(tools.StatusForbidden, "profile_children_denied", "A sub-agent may not use profile_info: it is for top-level runs")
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
		Execution: execution,
		Address:   address,
		HidePaths: t.settings.HidePaths,
		TranscriptDenied: func(path string) bool {
			return logicalTranscriptDenied(policy, path, execution)
		},
	})
	if err != nil {
		return t.inspectionFailure(err)
	}
	return renderProfileInspection(inspection, t.settings.ResponseMaxBytes)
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
	case ProfileInspectionChildDenied:
		return t.childDenied()
	case ProfileInspectionUnknown:
		return t.fail(tools.StatusNotFound, "unknown_profile", "No profile you may reach has this address")
	case ProfileInspectionTranscriptDenied:
		return t.fail(tools.StatusForbidden, "profile_denied", "Your read path rules deny this profile's transcript")
	case ProfileInspectionPathsHidden:
		return t.fail(tools.StatusForbidden, "profile_paths_hidden", "Your profile's detail holds host paths, which this run may not see")
	}
	return t.fail(tools.StatusError, "profile_unavailable", "The profile could not be inspected")
}
