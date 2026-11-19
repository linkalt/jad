package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// profileEditDescription is the description of extension.profile_edit; the sample manifest carries
// the same text. Its first line is the lazy summary. Only the shape of an edit is told here: what a
// file may hold is judged by the loader, whose refusal names the rule.
const profileEditDescription = "Edit or revert your own profile for future runs.\nOne atomic change that applies from your next run; it must pass profile_self_edit and load. Each result gives new revisions for the next call. Refused in plan mode, to sub-agents and in a run another run started."

// profileEditInputSchema is the input of extension.profile_edit: if_match is required, a patch
// (set, unset), own files (documents, models, toolsets) or a revert is given.
var profileEditInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "path":{"type":"string","minLength":1,"description":"Omit or self: your own profile, the only target."},
    "if_match":{"type":"string","minLength":1,"description":"Your profile file's revision from profile_info config or your last edit; needed also for files only."},
    "set":{"type":"object","description":"Top-level keys to set; each value replaces the old one whole (no merge)."},
    "unset":{"type":"array","items":{"type":"string","minLength":1},"description":"Top-level keys to remove (a missing key is ignored); not also in set."},
    "documents":{"type":"array","minItems":1,"items":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"delete":{"type":"boolean"},"if_match":{"type":"string","minLength":1}},"required":["path"],"additionalProperties":false},"description":"Own documents by path, as profile_info config lists them. Each: content (whole text) creates or replaces, or delete:true; if_match is its revision, required to replace or delete."},
    "models":{"type":"array","minItems":1,"items":{"type":"object","properties":{"id":{"type":"string"},"content":{"type":"object"},"delete":{"type":"boolean"},"if_match":{"type":"string","minLength":1}},"required":["id"],"additionalProperties":false},"description":"Own models by id (<category>/<name>). Each: content (whole file) or delete:true; if_match as for documents."},
    "toolsets":{"type":"array","minItems":1,"items":{"type":"object","properties":{"id":{"type":"string"},"content":{"type":"object"},"delete":{"type":"boolean"},"if_match":{"type":"string","minLength":1}},"required":["id"],"additionalProperties":false},"description":"Own toolsets by id (<category>/<name>), given as models are."},
    "revert":{"type":"string","minLength":1,"description":"History id from profile_info history: restore what it changed. Not with set, unset, documents, models or toolsets."}
  },
  "required":["if_match"],
  "additionalProperties":false
}`)

// profileEditTool is extension.profile_edit: the caller's own profile file and own files change
// through the ProfileActions port. It changes state, so it is not ReadOnly.
type profileEditTool struct {
	actions ProfileActions
}

// NewProfileEditTool constructs extension.profile_edit. actions may be nil: the tool then answers
// that profiles are unavailable.
func NewProfileEditTool(actions ProfileActions) (tools.Tool, error) {
	validator, err := tools.CompileSchema(profileEditInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile profile_edit schema: %w", err)
	}
	tool := &profileEditTool{actions: actions}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          extensionProfileEditToolID,
			Source:      "extension",
			Name:        "profile_edit",
			Description: profileEditDescription,
			InputSchema: append(json.RawMessage(nil), profileEditInputSchema...),
		},
		Validator:        validator,
		ReadOnly:         false,
		ExampleOperation: json.RawMessage(`{"if_match":"<revision>","set":{"description":"New description"}}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

// fail is an error result: the summary is the v1 summary and, in v2, the one-line message.
func (t *profileEditTool) fail(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := tools.ExecutionErrorResult("", status, code, summary, information...)
	res.Msg = oneLine(summary)
	return res
}

// failQuiet is an error whose code says it all in v2: the summary (config-key prose) is v1 only.
func (t *profileEditTool) failQuiet(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := t.fail(status, code, summary, information...)
	res.Msg = ""
	return res
}

// profileEditResult is a change that was made: the revision of the profile file now, the history
// entry that holds the file as it was and, per own file the change touched (documents/<path>,
// models/<id>, toolsets/<id>), its revision now (null: deleted).
type profileEditResult struct {
	Revision   string             `json:"revision"`
	HistoryID  string             `json:"history_id,omitempty"`
	Files      map[string]*string `json:"files,omitempty"`
	RevertedTo string             `json:"reverted_to,omitempty"`
}

// profileEditNoop is the answer to a change that changed nothing.
type profileEditNoop struct {
	Changed  bool   `json:"changed"`
	Revision string `json:"revision"`
}

// execute runs the gates in order: a sub-agent (always refused), plan mode, a run another run
// started, the caller's identity, the path (own profile only), the port, and then the input: the
// revision, and either a revert or a change. The first three need no input and are checked first.
func (t *profileEditTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	if execution.AgentDepth > 0 {
		return t.fail(tools.StatusForbidden, "profile_children_denied", "A sub-agent may not edit a profile: profile_edit is for a profile's own runs")
	}
	// The tool is lazy-capable, and a call through load_tool may not pass the catalog's plan-mode
	// filter: it refuses here as well.
	if execution.PlanMode || execution.PlanGuarded {
		return t.fail(tools.StatusForbidden, "profile_plan_mode_denied", "Plan mode changes nothing: profile_edit is refused in plan mode")
	}
	if execution.ChainDepth > 0 || execution.RunNode != "" || execution.RemoteHops > 0 {
		return t.fail(tools.StatusForbidden, "profile_started_run_denied", "This run was started by another run, a profile_message or a remote server: only the profile's own top-level runs may edit it")
	}
	callerSession, callerProfile, hasCaller := strings.Cut(execution.SessionKey, "\x00")
	if !hasCaller || callerSession == "" || callerProfile == "" {
		return t.fail(tools.StatusForbidden, "profile_caller_unknown", "The caller's own profile is not known here: profile_edit needs a session and a profile")
	}
	if path := stringArgument(arguments, "path"); path != "" && path != "self" {
		if strings.HasPrefix(path, "agent:") {
			res := t.fail(tools.StatusInvalidInput, "unsupported_target", "Editing agent definitions is not supported yet: profile_edit changes your own profile only", tools.Information{Key: "valid", Value: "self"})
			res.Fix = map[string]any{"one_of": []string{"self"}}
			return res
		}
		session, profile, ok := parseProfilePath(path)
		if !ok {
			res := t.failQuiet(tools.StatusInvalidInput, "invalid_path", "path is not a form this tool accepts", tools.Information{Key: "valid", Value: "self"})
			res.Fix = map[string]any{"one_of": []string{"self"}}
			return res
		}
		if profile != callerProfile || (session != "" && session != callerSession) {
			return t.fail(tools.StatusForbidden, "profile_self_only", "profile_edit acts only on your own profile: omit path, or give self")
		}
	}
	if t.actions == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	request := sessionfs.ProfileEditRequest{IfMatch: stringArgument(arguments, "if_match"),
		Audit: sessionfs.ProfileEditAudit{CallID: execution.CallID, Origin: "the profile's own top-level run"}}
	if strings.TrimSpace(request.IfMatch) == "" {
		return t.fail(tools.StatusInvalidInput, "if_match_required", "profile_edit needs if_match: the revision profile_info config (or your last edit) showed")
	}
	if problem := t.readChange(&request, arguments, execution); problem != nil {
		return *problem
	}
	result, err := t.actions.EditProfile(ctx, execution.SessionKey, request)
	if err != nil {
		return t.fail(editFailureStatus(err), editFailureCode(err), err.Error())
	}
	return t.encode(execution, editedResult(result))
}

// readChange fills request with what the arguments ask for: a revert alone, or a patch and own
// files. It returns the error result when they are not valid, or nil.
func (t *profileEditTool) readChange(request *sessionfs.ProfileEditRequest, arguments map[string]any, execution tools.ExecutionContext) *tools.Result {
	_, hasSet := arguments["set"]
	_, hasUnset := arguments["unset"]
	_, hasDocuments := arguments["documents"]
	_, hasModels := arguments["models"]
	_, hasToolsets := arguments["toolsets"]
	if _, reverting := arguments["revert"]; reverting {
		if hasSet || hasUnset || hasDocuments || hasModels || hasToolsets {
			return t.problem(tools.StatusInvalidInput, "invalid_input", "revert restores what a history entry changed: give it without set, unset, documents, models or toolsets")
		}
		request.Action = sessionfs.ProfileEditActionRevert
		request.HistoryID = stringArgument(arguments, "revert")
		if strings.TrimSpace(request.HistoryID) == "" {
			return t.problem(tools.StatusInvalidInput, "history_id_required", "revert needs a history id: an entry profile_info history lists")
		}
		return nil
	}
	request.Action = sessionfs.ProfileEditActionEdit
	var setKeys int
	if hasSet {
		fields, isObject := arguments["set"].(map[string]any)
		raw, ok := rawArgument(execution.RawArguments, arguments, "set")
		if !isObject || !ok {
			return t.problem(tools.StatusInvalidInput, "invalid_input", "set must be a JSON object of top-level profile keys")
		}
		if setKeys = len(fields); setKeys > 0 {
			request.Set = raw
		}
	}
	if hasUnset {
		unset, problem := unsetArgument(arguments["unset"], arguments["set"])
		if problem != "" {
			return t.problem(tools.StatusInvalidInput, "invalid_input", problem)
		}
		request.Unset = unset
	}
	documents, problem := documentArguments(arguments["documents"])
	if problem != "" {
		return t.problem(tools.StatusInvalidInput, "invalid_documents", problem)
	}
	if problem = duplicateChange("documents", documents); problem != "" {
		return t.problem(tools.StatusInvalidInput, "invalid_input", problem)
	}
	request.Documents = documents
	models, problem := ownFileArguments(execution.RawArguments, arguments["models"], "models", "own model")
	if problem != "" {
		return t.problem(tools.StatusInvalidInput, "invalid_models", problem)
	}
	if problem = duplicateChange("models", models); problem != "" {
		return t.problem(tools.StatusInvalidInput, "invalid_input", problem)
	}
	request.Models = models
	toolsets, problem := ownFileArguments(execution.RawArguments, arguments["toolsets"], "toolsets", "own toolset")
	if problem != "" {
		return t.problem(tools.StatusInvalidInput, "invalid_toolsets", problem)
	}
	if problem = duplicateChange("toolsets", toolsets); problem != "" {
		return t.problem(tools.StatusInvalidInput, "invalid_input", problem)
	}
	request.Toolsets = toolsets
	if setKeys == 0 && len(request.Unset) == 0 && len(documents) == 0 && len(models) == 0 && len(toolsets) == 0 {
		return t.problem(tools.StatusInvalidInput, "invalid_input", "profile_edit needs a change: set or unset, documents, models, toolsets, or revert")
	}
	return nil
}

// unsetArgument is the keys of an edit's unset argument, or why they are not valid: each a
// non-empty string, each once, and none also in set.
func unsetArgument(value, set any) ([]string, string) {
	items, ok := value.([]any)
	if !ok {
		return nil, "unset must be an array of top-level profile keys"
	}
	fields, _ := set.(map[string]any)
	seen := make(map[string]bool, len(items))
	keys := make([]string, 0, len(items))
	for _, item := range items {
		key, ok := item.(string)
		if !ok || key == "" {
			return nil, "unset must be an array of non-empty strings"
		}
		if seen[key] {
			return nil, fmt.Sprintf("unset names %q twice", key)
		}
		if _, both := fields[key]; both {
			return nil, fmt.Sprintf("%q is in both set and unset: it is set or it is removed", key)
		}
		seen[key] = true
		keys = append(keys, key)
	}
	return keys, ""
}

// duplicateChange is why changes name one file twice (empty: none does); one change to a file is
// one entry of its array.
func duplicateChange(name string, changes []sessionfs.ProfileDocumentChange) string {
	seen := make(map[string]bool, len(changes))
	for _, change := range changes {
		if seen[change.Path] {
			return fmt.Sprintf("%s names %q twice: one change per file", name, change.Path)
		}
		seen[change.Path] = true
	}
	return ""
}

// editedResult is the compact answer to a change: a change that changed nothing is the no-op shape,
// any other lists the revision of each own file it touched under kind/path.
func editedResult(result sessionfs.ProfileEditResult) any {
	if !result.Changed {
		return profileEditNoop{Revision: result.Revision}
	}
	out := profileEditResult{Revision: result.Revision, HistoryID: result.HistoryID, RevertedTo: result.RevertedTo}
	add := func(kind string, records []sessionfs.ProfileDocumentRecord) {
		for _, record := range records {
			if out.Files == nil {
				out.Files = map[string]*string{}
			}
			var revision *string
			if record.NewRevision != "" {
				revision = &record.NewRevision
			}
			out.Files[kind+"/"+record.Path] = revision
		}
	}
	add("documents", result.Documents)
	add("models", result.Models)
	add("toolsets", result.Toolsets)
	return out
}

// problem is the error result of an invalid change, as readChange returns it.
func (t *profileEditTool) problem(status tools.Status, code, summary string) *tools.Result {
	res := t.fail(status, code, summary)
	return &res
}

// encode is the success: the compact JSON of the change, raw in v1 and the body of the v2 result.
func (t *profileEditTool) encode(execution tools.ExecutionContext, value any) tools.Result {
	encoded, err := json.Marshal(value)
	if err != nil {
		return t.fail(tools.StatusError, "profile_encode_failed", err.Error())
	}
	res := tools.Result{Body: string(encoded), Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}
	res.PreRendered = execution.ResultFormat != tools.ResultFormatV2
	return res
}

// documentArguments are the document changes of an edit's documents argument (absent: none),
// or why they are not valid. A content string is taken as it is, never trimmed.
func documentArguments(value any) ([]sessionfs.ProfileDocumentChange, string) {
	if value == nil {
		return nil, ""
	}
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return nil, "documents must be a non-empty array of {path, content or delete, if_match}"
	}
	changes := make([]sessionfs.ProfileDocumentChange, 0, len(items))
	for index, item := range items {
		fields, ok := item.(map[string]any)
		if !ok {
			return nil, "documents[" + strconv.Itoa(index) + "] must be an object"
		}
		for key := range fields {
			if key != "path" && key != "content" && key != "delete" && key != "if_match" {
				return nil, "documents[" + strconv.Itoa(index) + "] has an unknown key " + key
			}
		}
		path, _ := fields["path"].(string)
		ifMatch, matchOK := fields["if_match"].(string)
		remove, deleteOK := fields["delete"].(bool)
		content, contentOK := fields["content"].(string)
		_, hasContent := fields["content"]
		_, hasDelete := fields["delete"]
		_, hasMatch := fields["if_match"]
		switch {
		case path == "":
			return nil, "documents[" + strconv.Itoa(index) + "] needs a path"
		case hasMatch && !matchOK, hasDelete && !deleteOK, hasContent && !contentOK:
			return nil, "documents[" + strconv.Itoa(index) + "]: if_match and content are strings, delete is a boolean"
		case hasContent == remove:
			return nil, "documents[" + strconv.Itoa(index) + "] " + path + ": give content to create or replace it, or delete: true to delete it"
		}
		change := sessionfs.ProfileDocumentChange{Path: path, Delete: remove, IfMatch: ifMatch}
		if hasContent {
			change.Content = []byte(content)
		}
		changes = append(changes, change)
	}
	return changes, ""
}

// ownFileArguments are the own model or toolset changes of an edit's models or toolsets
// argument (name; absent: none), or why they are not valid; what names one file (own model, own
// toolset). A content object keeps the key order the model wrote when the raw arguments say the
// same as the parsed ones (rawArgument's rule).
func ownFileArguments(raw json.RawMessage, value any, name, what string) ([]sessionfs.ProfileDocumentChange, string) {
	if value == nil {
		return nil, ""
	}
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return nil, name + " must be a non-empty array of {id, content or delete, if_match}"
	}
	var rawArguments map[string]json.RawMessage
	var rawItems []map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &rawArguments) == nil {
		if json.Unmarshal(rawArguments[name], &rawItems) != nil {
			rawItems = nil
		}
	}
	changes := make([]sessionfs.ProfileDocumentChange, 0, len(items))
	for index, item := range items {
		at := name + "[" + strconv.Itoa(index) + "]"
		fields, ok := item.(map[string]any)
		if !ok {
			return nil, at + " must be an object"
		}
		for key := range fields {
			if key != "id" && key != "content" && key != "delete" && key != "if_match" {
				return nil, at + " has an unknown key " + key
			}
		}
		id, _ := fields["id"].(string)
		ifMatch, matchOK := fields["if_match"].(string)
		remove, deleteOK := fields["delete"].(bool)
		content, contentOK := fields["content"].(map[string]any)
		_, hasContent := fields["content"]
		_, hasDelete := fields["delete"]
		_, hasMatch := fields["if_match"]
		switch {
		case id == "":
			return nil, at + " needs an id (<category>/<name>)"
		case hasMatch && !matchOK, hasDelete && !deleteOK, hasContent && !contentOK:
			return nil, at + ": content is the " + what + " file as a JSON object, if_match a string, delete a boolean"
		case hasContent == remove:
			return nil, at + " " + id + ": give content to create or replace it, or delete: true to delete it"
		}
		change := sessionfs.ProfileDocumentChange{Path: id, Delete: remove, IfMatch: ifMatch}
		if hasContent {
			change.Content = rawItemObject(rawItems, index, content)
			if change.Content == nil {
				return nil, at + " " + id + ": content could not be encoded"
			}
		}
		changes = append(changes, change)
	}
	return changes, ""
}

// rawItemObject is the content object of item index as the model wrote it when it says what
// the parsed value says, else the parsed value encoded; nil when that fails.
func rawItemObject(raw []map[string]json.RawMessage, index int, value map[string]any) []byte {
	if index < len(raw) {
		var decoded any
		if text, found := raw[index]["content"]; found && json.Unmarshal(text, &decoded) == nil && reflect.DeepEqual(decoded, any(value)) {
			return text
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return encoded
}

// rawArgument is the JSON object of one argument as the model wrote it, so the keys of a
// profile file keep their order. The raw text is used only when it says what the parsed
// arguments say; otherwise the parsed value is encoded.
func rawArgument(raw json.RawMessage, arguments map[string]any, key string) (json.RawMessage, bool) {
	value, found := arguments[key].(map[string]any)
	if !found {
		return nil, false
	}
	if len(raw) > 0 {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			var decoded any
			if text, found := fields[key]; found && json.Unmarshal(text, &decoded) == nil && reflect.DeepEqual(decoded, any(value)) {
				return text, true
			}
		}
	}
	encoded, err := json.Marshal(value)
	return encoded, err == nil
}

// editFailureCode names why an edit or revert was refused.
func editFailureCode(err error) string {
	var catalogErr *sessionfs.CatalogError
	var conflict *sessionfs.ConflictError
	var client *sessionfs.ClientError
	switch {
	case errors.As(err, &catalogErr) && catalogErr.Kind == sessionfs.CatalogPreconditionFailed:
		return "profile_revision_changed"
	case errors.As(err, &catalogErr) && catalogErr.Kind == sessionfs.CatalogPreconditionRequired:
		return "if_match_required"
	case errors.As(err, &conflict):
		return "profile_edit_conflict"
	case errors.As(err, &client):
		return "profile_edit_refused"
	}
	return "profile_edit_failed"
}

func editFailureStatus(err error) tools.Status {
	var client *sessionfs.ClientError
	if errors.As(err, &client) {
		return tools.StatusInvalidInput
	}
	return tools.StatusError
}
