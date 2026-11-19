package native

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// profileInfoDescription is the description of extension.profile_info; the sample manifest carries
// the same text. Its first line is the lazy summary.
const profileInfoDescription = "Inspect profiles and agent definitions; no arguments returns your summary.\nResults are compact JSON; one larger than {{response_max_bytes}} bytes fails with too_large, never cut."

// profileInfoInputSchema is the input of extension.profile_info. The path follows the transcripts
// tools; section picks what is shown of a profile.
var profileInfoInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "path":{"type":"string","minLength":1,"description":"Default self. profile:<category>/<name> or profile:<session>/<category>/<name>: another profile (summary only). session or session:<id>: list its profiles. agent:<name>: an agent definition (summary, config, effective). remote:<binding>/profile:<session>/<category>/<name>: summary only."},
    "section":{"type":"string","enum":["summary","config","effective","history"],"description":"summary (default): context tokens. config: your profile file, its revision (profile_edit's if_match), your own documents, models, toolsets with revisions. effective: settings you run with and their source. history: your changes, newest first. Of a profile, not summary: own only."},
    "filters":{"type":"array","items":{"type":"string"},"description":"Listing: names matching all (substring, or * ? wildcards)."},
    "limit":{"type":"integer","minimum":1,"description":"Listing, history: most items."},
    "cursor":{"type":"string","minLength":1,"description":"Continue a listing or history; give only this (and limit)."}
  },
  "additionalProperties":false
}`)

// profileInfoTool is extension.profile_info: the read-only inspection of profiles. It never
// changes anything, so it is ReadOnly (the usage scan behind a summary may write the derived usage
// cache, which every read of the session does).
type profileInfoTool struct {
	settings sessionfs.ExtensionProfileInfoSettings
	profiles TranscriptProfiles
	actions  ProfileActions
	// remotes are the remotes a remote: path may name; a remote summary is read there.
	remotes remoteSettings
	// subagent holds the configured agents an agent: path shows (nil: none are configured), and
	// sessionDeny is the session profile's tools.deny that narrows every agent's tools.
	subagent    *sessionfs.NativeSubagentSettings
	sessionDeny []string
}

// NewProfileInfoTool constructs extension.profile_info. profiles and actions may be nil: a listing
// then shows nothing and the other sections answer that profiles are unavailable. subagent may be
// nil: no agent is then found.
// normalizeProfileInfoArguments spells section as its enum value and reads limit as an integer,
// raised to the schema minimum of 1.
func normalizeProfileInfoArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeEnum(normalized, "section", "")
	tools.NormalizeIntMin(normalized, "limit", 1)
	return normalized
}

func NewProfileInfoTool(settings sessionfs.ExtensionProfileInfoSettings, profiles TranscriptProfiles, actions ProfileActions, names []string, directory *remote.Directory, subagent *sessionfs.NativeSubagentSettings, sessionDeny []string) (tools.Tool, error) {
	validator, err := tools.CompileSchema(profileInfoInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile profile_info schema: %w", err)
	}
	tool := &profileInfoTool{settings: settings, profiles: profiles, actions: actions, remotes: remoteSettings{names: names, directory: directory}, subagent: subagent, sessionDeny: sessionDeny}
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

// failQuiet is an error whose code says it all in v2: the summary (config-key prose) is v1 only.
func (t *profileInfoTool) failQuiet(status tools.Status, code, summary string, information ...tools.Information) tools.Result {
	res := t.fail(status, code, summary, information...)
	res.Msg = ""
	return res
}

// hidePaths is true when host filesystem paths stay out of the result: the tool hides paths, or
// the call is rendered in v2 (Q5).
func (t *profileInfoTool) hidePaths(execution tools.ExecutionContext) bool {
	return t.settings.HidePaths || execution.ResultFormat == tools.ResultFormatV2
}

// profileInfoInput is what the call asked for, with which optional fields it gave.
type profileInfoInput struct {
	path, section, cursor string
	filters               []string
	limit                 int
	hasSection            bool
	hasFilters, hasLimit  bool
}

func (t *profileInfoTool) readInput(arguments map[string]any) profileInfoInput {
	input := profileInfoInput{path: stringArgument(arguments, "path"), section: stringArgument(arguments, "section"), cursor: stringArgument(arguments, "cursor"), limit: int(t.settings.MaxEntries)}
	input.hasSection = input.section != ""
	if input.section == "" {
		input.section = "summary"
	}
	_, input.hasFilters = arguments["filters"]
	input.filters = profileFilterTexts(arguments)
	_, input.hasLimit = arguments["limit"]
	if value, ok := safeInteger(arguments["limit"]); ok {
		input.limit = int(min(value, t.settings.MaxEntries))
	}
	// The schema allows 1 or more; a page always holds at least one item (history reads 0 as "all").
	input.limit = max(input.limit, 1)
	return input
}

func (t *profileInfoTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	if execution.AgentDepth > 0 && !t.settings.AllowChildren {
		return t.failQuiet(tools.StatusForbidden, "profile_children_denied", "A sub-agent may not use the profile_info tool: tools.extension.profile_info.allow_children is false")
	}
	input := t.readInput(arguments)
	if input.cursor != "" {
		return t.continuation(ctx, execution, input)
	}
	if input.path == "session" || strings.HasPrefix(input.path, "session:") {
		if input.hasSection {
			return t.fail(tools.StatusInvalidInput, "invalid_input", "section does not apply to a session listing: leave it out")
		}
		session := ""
		if id, found := strings.CutPrefix(input.path, "session:"); found {
			if id == "" {
				return t.fail(tools.StatusInvalidInput, "invalid_path", "session: needs a session id; use session for your own session")
			}
			session = id
		}
		return t.listing(ctx, execution, session, input.filters, input.limit, nil)
	}
	if input.hasFilters {
		return t.fail(tools.StatusInvalidInput, "invalid_input", "filters apply to a session listing only: path session or session:<id>")
	}
	if input.hasLimit && input.section != "history" {
		return t.fail(tools.StatusInvalidInput, "invalid_input", "limit applies to a session listing and to section history only")
	}
	if name, found := strings.CutPrefix(input.path, "agent:"); found {
		return t.agent(execution, name, input.section)
	}
	if strings.HasPrefix(input.path, remote.Prefix) {
		return t.remoteSummary(ctx, execution, input.path, input.section)
	}
	callerSession, callerProfile, hasCaller := strings.Cut(execution.SessionKey, "\x00")
	known := hasCaller && callerSession != "" && callerProfile != ""
	session, profile := callerSession, callerProfile
	if input.path != "" && input.path != "self" {
		var ok bool
		if session, profile, ok = parseProfilePath(input.path); !ok {
			res := t.failQuiet(tools.StatusInvalidInput, "invalid_path", "path is not a form this tool accepts", tools.Information{Key: "valid", Value: "self, profile:<category>/<name>, profile:<session>/<category>/<name>, session:<id>"})
			res.Fix = map[string]any{"one_of": []string{"self", "profile:<category>/<name>", "profile:<session>/<category>/<name>", "session:<id>"}}
			return res
		}
		if session == "" {
			session = callerSession
		}
	} else if !known {
		return t.fail(tools.StatusForbidden, "profile_caller_unknown", "The caller's own profile is not known here: self needs a session and a profile")
	}
	if input.section == "summary" {
		return t.summary(ctx, execution, session, profile)
	}
	if denied, ok := t.childDenied(execution, input.section); ok {
		return denied
	}
	if !known || session != callerSession || profile != callerProfile {
		return t.fail(tools.StatusForbidden, "profile_config_self_only", input.section+" shows only your own profile: omit path, or give self")
	}
	switch input.section {
	case "history":
		return t.history(ctx, execution, input.limit, "")
	default:
		return t.profileFile(ctx, execution, input.section)
	}
}

// childDenied refuses a sub-agent the sections of a profile that are for its own runs, whatever
// allow_children says (design v2 decision 3); it returns the error and true, or false for a run
// that may read them.
func (t *profileInfoTool) childDenied(execution tools.ExecutionContext, section string) (tools.Result, bool) {
	if execution.AgentDepth == 0 {
		return tools.Result{}, false
	}
	res := t.fail(tools.StatusForbidden, "profile_children_denied", "A sub-agent may not read a profile's "+section+": it is for a profile's own runs")
	res.Msg = "A sub-agent may not read " + section
	return res, true
}

// continuation continues a listing or a history from the cursor. The cursor stands alone: it holds
// the target and the filters of the call that gave it, so the others are refused.
func (t *profileInfoTool) continuation(ctx context.Context, execution tools.ExecutionContext, input profileInfoInput) tools.Result {
	if input.path != "" || input.hasSection || input.hasFilters {
		return t.fail(tools.StatusInvalidInput, "invalid_input", "cursor continues alone: give only cursor (and limit)")
	}
	kind, ok := profileInfoCursorKind(input.cursor)
	switch {
	case ok && kind == "l":
		cursor, ok := decodeProfileInfoCursor[profileInfoListCursor](input.cursor)
		if ok {
			return t.listing(ctx, execution, cursor.Session, cursor.Filters, input.limit, &cursor)
		}
	case ok && kind == "h":
		cursor, ok := decodeProfileInfoCursor[profileInfoHistoryCursor](input.cursor)
		if ok && cursor.Before != "" {
			if denied, ok := t.childDenied(execution, "history"); ok {
				return denied
			}
			return t.history(ctx, execution, input.limit, cursor.Before)
		}
	}
	return t.failQuiet(tools.StatusInvalidInput, "invalid_cursor", "cursor is not a cursor this tool gave")
}

// summary reports the context tokens of a profile: the input tokens of its last completed
// response, or null before any response completed. The gates are the other session and profile
// switches and the read path rules on the profile's transcript.
func (t *profileInfoTool) summary(ctx context.Context, execution tools.ExecutionContext, session, profile string) tools.Result {
	callerSession, callerProfile, _ := strings.Cut(execution.SessionKey, "\x00")
	if session != callerSession && !t.settings.AllowOtherSessions {
		return t.failQuiet(tools.StatusForbidden, "profile_session_denied", "Another session: tools.extension.profile_info.allow_other_sessions is false")
	}
	if profile != callerProfile && !t.settings.AllowOtherProfiles {
		return t.failQuiet(tools.StatusForbidden, "profile_profile_denied", "Another profile: tools.extension.profile_info.allow_other_profiles is false")
	}
	if t.actions == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	if t.profiles != nil {
		target, err := t.profiles.Profile(ctx, execution.SessionKey, session, profile)
		if err == nil && transcriptDenied(scopedPolicy(t.settings.Policy, execution), target.Files.Messages) {
			return t.failQuiet(tools.StatusForbidden, "profile_denied", "This profile's transcript is not readable by this tool: session_files.paths denies it")
		}
	}
	tokens, err := t.actions.ProfileInfo(ctx, execution.SessionKey, session, profile)
	if err != nil {
		return t.fail(tools.StatusError, "profile_info_failed", err.Error())
	}
	return t.respond(execution, profileInfoSummary{Path: profileInfoPath(session, profile), ContextTokens: tokens})
}

type profileInfoSummary struct {
	Path          string `json:"path"`
	ContextTokens *int64 `json:"context_tokens"`
}

// profileInfoPath is the canonical path of a profile: profile:<session>/<category>/<name>.
func profileInfoPath(session, profile string) string {
	if session == "" {
		return "profile:" + profile
	}
	return "profile:" + session + "/" + profile
}

// profileInventory is the {path-or-id: revision} map of an own folder; a pointer keeps an empty
// one in the result.
type profileInventory map[string]string

type profileInfoConfig struct {
	Revision       string            `json:"revision"`
	Contents       json.RawMessage   `json:"contents"`
	Documents      *profileInventory `json:"documents,omitempty"`
	Models         *profileInventory `json:"models,omitempty"`
	Toolsets       *profileInventory `json:"toolsets,omitempty"`
	DocumentsError string            `json:"documents_error,omitempty"`
	ModelsError    string            `json:"models_error,omitempty"`
	ToolsetsError  string            `json:"toolsets_error,omitempty"`
	SelfEdit       string            `json:"self_edit"`
	Editable       []string          `json:"editable"`
}

type profileInfoEffective struct {
	Settings     map[string]json.RawMessage `json:"settings"`
	From         map[string]any             `json:"from"`
	DataWritable bool                       `json:"data_writable"`
	DataAccess   string                     `json:"data_access,omitempty"`
	OwnDir       string                     `json:"own_dir,omitempty"`
	DataDir      string                     `json:"data_dir,omitempty"`
}

// profileFile shows the caller's own profile as config (the stored file and its inventories) or
// effective (the settings it runs with and where each comes from). The caller is already known
// to be the profile's own top-level run.
func (t *profileInfoTool) profileFile(ctx context.Context, execution tools.ExecutionContext, section string) tools.Result {
	if t.actions == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	run := sessionfs.ProfileRun{PlanMode: execution.PlanMode}
	if execution.Environment != nil {
		run.HasEnvironment, run.Sandbox = true, execution.Environment.Sandbox
	}
	config, err := t.actions.ProfileConfig(ctx, execution.SessionKey, run)
	if err != nil {
		return t.fail(tools.StatusError, "profile_config_failed", err.Error())
	}
	var file []tools.Information
	if config.File != "" && !t.hidePaths(execution) {
		file = append(file, tools.Information{Key: "file", Value: config.File})
	}
	if section == "config" {
		return t.respond(execution, configView(config), file...)
	}
	return t.respond(execution, t.effectiveView(execution, config), file...)
}

func configView(config sessionfs.ProfileConfig) profileInfoConfig {
	view := profileInfoConfig{Revision: config.Revision, Contents: config.Contents, SelfEdit: config.SelfEdit, Editable: config.Editable,
		DocumentsError: config.DocumentsError, ModelsError: config.ModelsError, ToolsetsError: config.ToolsetsError}
	if view.Editable == nil {
		view.Editable = []string{}
	}
	if config.OwnDir != "" {
		view.Documents, view.Models, view.Toolsets = inventoryOf(config.Documents), inventoryOf(config.Models), inventoryOf(config.Toolsets)
	}
	return view
}

func inventoryOf(files []sessionfs.ProfileDocument) *profileInventory {
	inventory := profileInventory{}
	for _, file := range files {
		inventory[file.Path] = file.Revision
	}
	return &inventory
}

// effectiveView is the settings the profile runs with and, for each key a layer above the built-in
// defaults set, the layer (a string) or layers (an array) in merge order. Own paths are left out
// when paths are hidden.
func (t *profileInfoTool) effectiveView(execution tools.ExecutionContext, config sessionfs.ProfileConfig) profileInfoEffective {
	view := profileInfoEffective{Settings: config.Effective, From: map[string]any{}, DataWritable: config.DataWritable, DataAccess: config.DataAccess}
	if view.Settings == nil {
		view.Settings = map[string]json.RawMessage{}
	}
	for key, layers := range config.SetBy {
		switch {
		case len(layers) == 0 || (len(layers) == 1 && layers[0] == sessionfs.SettingLayerBuiltIn):
		case len(layers) == 1:
			view.From[key] = layers[0]
		default:
			view.From[key] = layers
		}
	}
	if !t.hidePaths(execution) {
		view.OwnDir, view.DataDir = config.OwnDir, config.DataDir
	}
	return view
}

type profileInfoHistoryItem struct {
	ID         string   `json:"id"`
	At         string   `json:"at"`
	Action     string   `json:"action"`
	Changed    []string `json:"changed"`
	RevertedTo string   `json:"reverted_to,omitempty"`
}

type profileInfoHistory struct {
	Items  []profileInfoHistoryItem `json:"items"`
	Cursor string                   `json:"cursor,omitempty"`
}

// history lists the caller's own profile's changes, newest first, one page; before is the id of the
// last entry of the previous page.
func (t *profileInfoTool) history(ctx context.Context, execution tools.ExecutionContext, limit int, before string) tools.Result {
	callerSession, callerProfile, hasCaller := strings.Cut(execution.SessionKey, "\x00")
	if !hasCaller || callerSession == "" || callerProfile == "" {
		return t.fail(tools.StatusForbidden, "profile_caller_unknown", "The caller's own profile is not known here: history needs a session and a profile")
	}
	if t.actions == nil {
		return t.failQuiet(tools.StatusError, "profile_unavailable", "Profiles are not available to this tool")
	}
	history, err := t.actions.ProfileHistory(ctx, execution.SessionKey, limit, before)
	if err != nil {
		return t.fail(tools.StatusError, "profile_history_failed", err.Error())
	}
	page := profileInfoHistory{Items: make([]profileInfoHistoryItem, 0, len(history.Entries))}
	for _, entry := range history.Entries {
		item := profileInfoHistoryItem{ID: entry.ID, At: entry.Time, Action: entry.Action, Changed: append([]string{}, entry.ChangedKeys...), RevertedTo: entry.RevertedTo}
		for _, kind := range []struct {
			prefix  string
			records []sessionfs.ProfileDocumentRecord
		}{{"documents/", entry.Documents}, {"models/", entry.Models}, {"toolsets/", entry.Toolsets}} {
			for _, record := range kind.records {
				item.Changed = append(item.Changed, kind.prefix+record.Path)
			}
		}
		page.Items = append(page.Items, item)
	}
	if history.More && len(page.Items) > 0 {
		page.Cursor = encodeProfileInfoCursor(profileInfoHistoryCursor{Kind: "h", Before: page.Items[len(page.Items)-1].ID})
	}
	return t.respond(execution, page, tools.Information{Key: "hint", Value: "lower limit to shorten the page"})
}

type profileInfoItem struct {
	Path   string `json:"path"`
	Own    bool   `json:"own,omitempty"`
	Active string `json:"active,omitempty"`
	Bytes  *int64 `json:"bytes,omitempty"`
	Backup bool   `json:"backup,omitempty"`
	State  string `json:"state,omitempty"`
}

type profileInfoListing struct {
	Items  []profileInfoItem `json:"items"`
	Cursor string            `json:"cursor,omitempty"`
	Hidden int               `json:"hidden,omitempty"`
}

type profileInfoEntry struct {
	name     string
	activity int64
	item     profileInfoItem
}

// listing shows the profiles of a session, newest transcript first. A profile the caller may not
// see is left out and counted (allow_other_profiles, the read path rules); the scan limit refuses a
// listing that would examine too many, and the limit pages the result after the cursor.
func (t *profileInfoTool) listing(ctx context.Context, execution tools.ExecutionContext, session string, filterTexts []string, limit int, after *profileInfoListCursor) tools.Result {
	callerSession, callerProfile, _ := strings.Cut(execution.SessionKey, "\x00")
	if session == "" {
		session = callerSession
	}
	if session != callerSession && !t.settings.AllowOtherSessions {
		return t.failQuiet(tools.StatusForbidden, "profile_session_denied", "Another session: tools.extension.profile_info.allow_other_sessions is false")
	}
	filters := make([]toolSmithFilter, 0, len(filterTexts))
	for _, text := range filterTexts {
		filters = append(filters, newToolSmithFilter(text))
	}
	var entries []profileInfoEntry
	hidden := 0
	if t.profiles != nil {
		names, sessions := t.profiles.Candidates(ctx, execution.SessionKey, session)
		if names == nil && session != callerSession && !containsName(sessions, session) {
			return t.fail(tools.StatusNotFound, "no_such_session", "No session "+session)
		}
		var candidates []string
		for _, name := range names {
			if !t.settings.AllowOtherProfiles && name != callerProfile {
				continue
			}
			if matchesFilters(filters, strings.ToLower(name), "") {
				candidates = append(candidates, name)
			}
		}
		if len(candidates) > int(t.settings.ScanMaxEntries) {
			res := t.fail(tools.StatusInvalidInput, "too_many", "More profiles match than tools.extension.profile_info.scan_max_entries allows: add filters",
				tools.Information{Key: "matched", Value: len(candidates)}, tools.Information{Key: "scan_max_entries", Value: t.settings.ScanMaxEntries})
			res.Head = []tools.Information{{Key: "matched", Value: len(candidates)}, {Key: "max_entries", Value: t.settings.ScanMaxEntries}}
			res.Msg = "add filters"
			return res
		}
		for _, name := range candidates {
			if err := ctx.Err(); err != nil {
				return t.failQuiet(tools.StatusError, "profile_cancelled", "The call was cancelled")
			}
			target, err := t.profiles.Profile(ctx, execution.SessionKey, session, name)
			if err != nil {
				continue
			}
			own := target.Session == callerSession && target.Profile == callerProfile
			if !own && transcriptDenied(scopedPolicy(t.settings.Policy, execution), target.Files.Messages) {
				hidden++
				continue
			}
			entries = append(entries, profileInfoEntryOf(target, own))
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].activity != entries[j].activity {
			return entries[i].activity > entries[j].activity
		}
		return entries[i].name < entries[j].name
	})
	if after != nil {
		start := sort.Search(len(entries), func(i int) bool {
			if entries[i].activity != after.Activity {
				return entries[i].activity < after.Activity
			}
			return entries[i].name > after.Name
		})
		entries = entries[start:]
	}
	more := len(entries) > limit
	if more {
		entries = entries[:limit]
	}
	page := profileInfoListing{Items: make([]profileInfoItem, 0, len(entries)), Hidden: hidden}
	for _, entry := range entries {
		page.Items = append(page.Items, entry.item)
	}
	if more {
		last := entries[len(entries)-1]
		page.Cursor = encodeProfileInfoCursor(profileInfoListCursor{Kind: "l", Session: session, Filters: filterTexts, Activity: last.activity, Name: last.name})
	}
	return t.respond(execution, page, tools.Information{Key: "hint", Value: "lower limit to shorten the page"})
}

// profileInfoEntryOf describes one listed profile: when its transcript last changed, its size and
// whether a compaction backup exists, or why there is no such figure.
func profileInfoEntryOf(target TranscriptTarget, own bool) profileInfoEntry {
	entry := profileInfoEntry{name: target.Profile, item: profileInfoItem{Path: profileInfoPath(target.Session, target.Profile), Own: own}}
	file := statTranscriptsFile(target.Files.Messages)
	switch {
	case file.unreadable:
		entry.item.State = "unreadable"
	case !file.exists:
		entry.item.State = "no_transcript"
	default:
		entry.activity = file.modified.UnixNano()
		entry.item.Active = transcriptsTime(file.modified)
		size := file.size
		entry.item.Bytes = &size
		if target.Files.Backup != "" {
			if info := statTranscriptsFile(target.Files.Backup); info.exists && !info.unreadable {
				entry.item.Backup = true
			}
		}
	}
	return entry
}

// respond renders a success result as compact JSON: raw in v1, the body of the v2 result. A result
// larger than response_max_bytes is refused with too_large and never cut; extra says where else to
// read it or how to shrink it (its hint is the v2 message; a file path is never given in v2).
func (t *profileInfoTool) respond(execution tools.ExecutionContext, value any, extra ...tools.Information) tools.Result {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return t.fail(tools.StatusError, "profile_encode_failed", err.Error())
	}
	encoded := bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
	if int64(len(encoded)) > t.settings.ResponseMaxBytes {
		information := append([]tools.Information{{Key: "bytes", Value: len(encoded)}, {Key: "response_max_bytes", Value: t.settings.ResponseMaxBytes}}, extra...)
		res := t.failQuiet(tools.StatusInvalidInput, "too_large", "The result is larger than tools.extension.profile_info.response_max_bytes allows; it is not cut", information...)
		res.Head = []tools.Information{{Key: "bytes", Value: len(encoded)}, {Key: "max_bytes", Value: t.settings.ResponseMaxBytes}}
		for _, entry := range extra {
			if entry.Key == "hint" {
				res.Msg, _ = entry.Value.(string)
			}
		}
		return res
	}
	res := tools.Result{Body: string(encoded), Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}
	// v1 is the raw compact JSON, without the v2 header.
	res.PreRendered = execution.ResultFormat != tools.ResultFormatV2
	return res
}

// profileFilterTexts reads the filters argument as the texts the filters are made from: trimmed,
// lower case, empty ones dropped.
func profileFilterTexts(arguments map[string]any) []string {
	var texts []string
	given, _ := arguments["filters"].([]any)
	for _, item := range given {
		if text, ok := item.(string); ok {
			if text = strings.ToLower(strings.TrimSpace(text)); text != "" {
				texts = append(texts, text)
			}
		}
	}
	return texts
}

// profileInfoListCursor continues a listing after the item (Activity, Name) of Session, with the
// filters of the call that gave it.
type profileInfoListCursor struct {
	Kind     string   `json:"k"`
	Session  string   `json:"s"`
	Filters  []string `json:"f,omitempty"`
	Activity int64    `json:"a"`
	Name     string   `json:"n"`
}

// profileInfoHistoryCursor continues a history with the entries older than Before.
type profileInfoHistoryCursor struct {
	Kind   string `json:"k"`
	Before string `json:"b"`
}

func encodeProfileInfoCursor(cursor any) string {
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// profileInfoCursorKind reads the kind a cursor says it is.
func profileInfoCursorKind(text string) (string, bool) {
	cursor, ok := decodeProfileInfoCursor[struct {
		Kind string `json:"k"`
	}](text)
	return cursor.Kind, ok
}

func decodeProfileInfoCursor[T any](text string) (T, bool) {
	var cursor T
	raw, err := base64.RawURLEncoding.DecodeString(text)
	return cursor, err == nil && json.Unmarshal(raw, &cursor) == nil
}
