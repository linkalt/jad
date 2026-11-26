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

const extensionProfileListToolID = "extension.profile_list"

// profileListDescription is the description of extension.profile_list; the sample manifest
// carries the same text. Its first line is the lazy summary.
const profileListDescription = "List a session's profiles and each one's status.\n" +
	"session: omit for yours; <session>, <workspace>/<session> or remote:<binding>/<session>.\n" +
	"Lines: \"<category>/<name>\" | status: queued, running, done, failed, timed_out, stopped or lost; null when none is tracked.\n" +
	"Profiles you may not reach are left out; a session with none you may reach is session_not_found."

// profileListInputSchema is the input of extension.profile_list: an optional session address and
// an optional filter.
var profileListInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "session":{"type":"string","description":"Omit or blank: your session. Otherwise a session address in a form the description lists."},
    "filter":{"type":"array","items":{"type":"string"},"description":"On profile, status; !>&>OR: items OR, a&b AND, !a NOT; any case; * ? glob else substring; \\ esc."}
  },
  "additionalProperties":false
}`)

// The arguments profile_list takes.
const (
	profileListSessionArgument = "session"
	profileListFilterArgument  = "filter"
)

// ProfileListEntry is one profile of a listed session: its <category>/<name> ID and its status,
// one of the seven run states, or "" when none is tracked (shown as null).
type ProfileListEntry struct {
	Profile string
	Status  string
}

// ProfileListResult is the profiles of one local session the caller may reach, in the session's
// own order. Session is the bare session ID and Workspace the ID of its workspace.
type ProfileListResult struct {
	Session   string
	Workspace string
	Profiles  []ProfileListEntry
}

// Profile list failure classes of a ProfileLister.
const (
	ProfileListInvalidSession = "invalid_session"
	ProfileListNoCaller       = "no_caller"
	ProfileListNotFound       = "not_found"
	ProfileListUnavailable    = "unavailable"
)

// ProfileListError is a profile listing that failed, by class. Its text is the class's, never a
// path or the diagnostic of another session.
type ProfileListError struct{ Class string }

func (e *ProfileListError) Error() string { return "profile list failed: " + e.Class }

// ProfileLister is the port profile_list reads a local session's profiles through. The resolver
// implements it. The caller is the execution's own (its SessionKey), never an input, and is
// established before anything of the session is looked up. An empty session is the caller's own;
// a session that does not exist, one the caller may not reach and one of which the caller may
// reach no profile give the same ProfileListNotFound (the caller's own session may list none).
type ProfileLister interface {
	ListProfiles(ctx context.Context, execution tools.ExecutionContext, session string) (ProfileListResult, error)
}

// profileListTool is extension.profile_list: the read-only list of a session's profiles with their
// status. A local session is read through the lister port, a remote one is the peer's list.
type profileListTool struct {
	lister ProfileLister
	// callers admits the caller of a remote read; nil refuses every remote read.
	callers ProfileCallerChecker
	// remotes are the remotes a remote: session may name.
	remotes remoteSettings
}

// normalizeProfileListArguments trims a session given as text; any other type, and the filter,
// are left for the schema and the filter parser to refuse.
func normalizeProfileListArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	if text, ok := normalized[profileListSessionArgument].(string); ok {
		normalized[profileListSessionArgument] = strings.TrimSpace(text)
	}
	return normalized
}

// profileListIgnoredArguments names no key: no declared argument is without effect. Returning nil
// also drops the keys a load_tool call around this one had stripped, so the call's IgnoredKeys are
// exactly its own stripped keys.
func profileListIgnoredArguments(map[string]any) []string { return nil }

// NewProfileListTool constructs extension.profile_list. lister and callers may be nil: a local
// session, respectively a remote one, then answers that profiles are unavailable. names and
// directory are the remotes a remote: session may name.
func NewProfileListTool(lister ProfileLister, callers ProfileCallerChecker, names []string, directory *remote.Directory) (tools.Tool, error) {
	validator, err := tools.CompileSchema(profileListInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile profile_list schema: %w", err)
	}
	tool := &profileListTool{lister: lister, callers: callers, remotes: remoteSettings{names: names, directory: directory}}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          extensionProfileListToolID,
			Source:      "extension",
			Name:        "profile_list",
			Description: profileListDescription,
			InputSchema: append(json.RawMessage(nil), profileListInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		NormalizeArguments: normalizeProfileListArguments,
		IgnoredArguments:   profileListIgnoredArguments,
		ExampleOperation:   json.RawMessage(`{}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

// fail is an error result: the summary is the one-line message.
func (t *profileListTool) fail(status tools.Status, code, summary string) tools.Result {
	res := tools.ExecutionErrorResult("", status, code, summary)
	res.Msg = oneLine(summary)
	return res
}

// execute checks the call before anything is looked up: session is text or absent, a local
// session is of a form the tool takes and the filter compiles. A remote: session is read on its
// peer, any other through the lister. A key the call does not take is ignored and named on a
// successful result.
func (t *profileListTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	session := ""
	if raw, given := arguments[profileListSessionArgument]; given {
		text, ok := raw.(string)
		if !ok {
			return t.fail(tools.StatusInvalidInput, "invalid_input", "session must be a string: omit it for your own session")
		}
		session = strings.TrimSpace(text)
	}
	filter, refusal := parseProfileListFilter(arguments)
	if refusal != "" {
		return t.fail(tools.StatusInvalidInput, "invalid_filter", refusal)
	}
	var result tools.Result
	if strings.HasPrefix(session, remote.Prefix) {
		result = t.remoteList(ctx, execution, session, filter)
	} else {
		result = t.localList(ctx, execution, session, filter)
	}
	return t.withIgnored(result, arguments, execution)
}

// withIgnored names the keys a direct call carries that the tool does not take under ignored in
// the head of a successful result, after the keys the catalog stripped (the catalog names those
// itself when none is direct), as profile_info does.
func (t *profileListTool) withIgnored(result tools.Result, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	if result.Error != "" || tools.HasHeadKey(result.Head, "ignored") {
		return result
	}
	var direct []string
	for key := range arguments {
		if key != profileListSessionArgument && key != profileListFilterArgument && !slices.Contains(execution.IgnoredKeys, key) {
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

// localList lists a session of this server through the lister. The form of the session is
// checked first, before the lister is reached.
func (t *profileListTool) localList(ctx context.Context, execution tools.ExecutionContext, session string, filter filterExpr) tools.Result {
	if _, _, err := sessionfs.ParseSessionAddress(session); err != nil {
		return t.invalidSession()
	}
	if t.lister == nil {
		return t.unavailable()
	}
	list, err := t.lister.ListProfiles(ctx, execution, session)
	if err != nil {
		return t.listFailure(err)
	}
	return renderProfileList(profileListHeaderLocal(list), list.Profiles, filter)
}

func (t *profileListTool) invalidSession() tools.Result {
	return t.fail(tools.StatusInvalidInput, "invalid_session", "session is not a session address: omit it for your own, or write "+sessionfs.SessionAddressForms)
}

func (t *profileListTool) unavailable() tools.Result {
	return t.fail(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
}

// callerUnknown is the answer for a call whose run names no local caller.
func (t *profileListTool) callerUnknown() tools.Result {
	return t.fail(tools.StatusForbidden, "profile_caller_unknown", "The calling profile is not known here: profile_list needs a run of a profile of a session")
}

// listFailure is the answer for a failed listing, by its class. No answer carries a path or
// anything of another session.
func (t *profileListTool) listFailure(err error) tools.Result {
	var failure *ProfileListError
	if !errors.As(err, &failure) {
		return t.fail(tools.StatusError, "profile_unavailable", "The profiles could not be listed")
	}
	switch failure.Class {
	case ProfileListInvalidSession:
		return t.invalidSession()
	case ProfileListNoCaller:
		return t.callerUnknown()
	case ProfileListNotFound:
		return t.notFound()
	}
	return t.fail(tools.StatusError, "profile_unavailable", "The profiles could not be listed")
}

// notFound is the one answer for a session that does not exist, one the caller may not reach and
// one of which it may reach no profile.
func (t *profileListTool) notFound() tools.Result {
	return t.fail(tools.StatusNotFound, "session_not_found", "No session you may reach has this address")
}

// parseProfileListFilter reads the filter argument: absent or [] restricts nothing; otherwise an
// array of non-blank strings, trimmed, each a valid filter expression (filter_expr.go). The
// second result is the agent-facing refusal when the filter is unusable; a null filter is one.
func parseProfileListFilter(arguments map[string]any) (filterExpr, string) {
	raw, given := arguments[profileListFilterArgument]
	if !given {
		return filterExpr{}, ""
	}
	const shape = "filter must be an array of strings; pass each pattern as one string, or omit filter to list every profile"
	var items []string
	switch typed := raw.(type) {
	case []string:
		items = typed
	case []any:
		items = make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return filterExpr{}, shape
			}
			items = append(items, text)
		}
	default:
		return filterExpr{}, shape
	}
	patterns := make([]string, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(item)
		if text == "" {
			return filterExpr{}, "filter patterns must not be blank; remove the empty pattern, or pass [] or omit filter to list every profile"
		}
		patterns = append(patterns, text)
	}
	expr, err := compileFilterExpr(patterns)
	if err != nil {
		return filterExpr{}, "filter is invalid: " + err.Error() + "; fix the pattern, or omit filter to list every profile"
	}
	return expr, ""
}
