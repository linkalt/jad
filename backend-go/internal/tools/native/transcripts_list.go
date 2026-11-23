package native

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// transcriptsLegend explains the fields of an item line; it is printed once above the items.
const transcriptsLegend = "each line: kind name | last activity (UTC) | size in bytes | path = what to give the transcript tool | file = the full messages.jsonl path"

// transcriptsLegendNoFile is the legend when file paths are hidden (the remote API).
const transcriptsLegendNoFile = "each line: kind name | last activity (UTC) | size in bytes | path = what to give the transcript tool"

// fileField is the " | file <path>" end of a line, empty when paths are hidden.
func (t *transcriptsTool) fileField(path string) string {
	if t.settings.HidePaths {
		return ""
	}
	return " | file " + path
}

type transcriptsSizeKind string

const (
	transcriptsSizeBytes           transcriptsSizeKind = "bytes"
	transcriptsSizeNoTranscriptYet transcriptsSizeKind = "no-transcript-yet"
	transcriptsSizeMissing         transcriptsSizeKind = "missing"
	transcriptsSizeUnreadable      transcriptsSizeKind = "unreadable"
)

// transcriptsItem is one listed thing, with its line already formatted and typed fields
// filled alongside it. Items are ordered by activity (Unix nanoseconds, newest first),
// then key.
type transcriptsItem struct {
	key      string
	activity int64
	line     string
	selector string
	state    string
	sizeKind transcriptsSizeKind
	bytes    int64
	active   string
	call     string
	agent    string
}

// transcriptsListing is what one level found, before paging.
type transcriptsListing struct {
	what              string // "profiles of session demo"
	items             []transcriptsItem
	hidden            int      // left out because the read path rules deny the file
	skipped           int      // could not be read at all
	notes             []string // lines for the header
	nonpersistentRuns bool
}

func (t *transcriptsTool) list(ctx context.Context, request transcriptsRequest, execution tools.ExecutionContext) tools.Result {
	var listing transcriptsListing
	var failure tools.Result
	var ok bool
	switch request.level.kind {
	case "sessions":
		listing, failure, ok = t.listSessions(ctx, request, execution)
	case "profiles":
		return t.fail(execution, tools.StatusInvalidInput, "profiles_moved", "The profiles of a session are listed by profile_info: use path session there, or local:<workspace>/<session> for another session.")
	default:
		listing, failure, ok = t.listRuns(ctx, request, execution)
	}
	if !ok {
		return failure
	}
	if err := ctx.Err(); err != nil {
		return t.contextFailure(execution, err)
	}
	return t.render(execution, request, listing)
}

func (t *transcriptsTool) contextFailure(execution tools.ExecutionContext, err error) tools.Result {
	if errors.Is(err, context.DeadlineExceeded) {
		return t.fail(execution, tools.StatusError, "transcripts_timeout", "Listing took longer than tools.extension.transcripts.timeout_ms")
	}
	return t.fail(execution, tools.StatusError, "transcripts_cancelled", "The call was cancelled")
}

// tooMany refuses a listing that would examine more items than scan_max_entries.
func (t *transcriptsTool) tooMany(execution tools.ExecutionContext, count int) tools.Result {
	return t.fail(execution, tools.StatusInvalidInput, "too_many", "More items match than tools.extension.transcripts.scan_max_entries allows: add filters",
		tools.Information{Key: "matched", Value: count}, tools.Information{Key: "scan_max_entries", Value: t.settings.ScanMaxEntries})
}

// matchesFilters is true when every filter matches the name or the description.
func matchesFilters(filters []toolSmithFilter, name, description string) bool {
	return toolSmithMatchesFilters(toolSmithListEntry{name: name, description: description}, filters)
}

// transcriptsFile is what a stat of a transcript file found.
type transcriptsFile struct {
	exists     bool
	unreadable bool
	size       int64
	modified   time.Time
}

// statTranscriptsFile looks at path without opening it. A file that is not there is not an
// error (a profile that never ran has none). A symlink is followed only while its target stays
// inside the folder the link is in, so a link cannot point the listing at a foreign file.
func statTranscriptsFile(path string) transcriptsFile {
	link, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return transcriptsFile{}
		}
		return transcriptsFile{exists: true, unreadable: true}
	}
	info := link
	if link.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return transcriptsFile{exists: true, unreadable: true}
		}
		realDir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil || !insideDirectory(realDir, real) {
			return transcriptsFile{exists: true, unreadable: true}
		}
		if info, err = os.Stat(real); err != nil {
			return transcriptsFile{exists: true, unreadable: true}
		}
	}
	if !info.Mode().IsRegular() {
		return transcriptsFile{exists: true, unreadable: true}
	}
	return transcriptsFile{exists: true, size: info.Size(), modified: info.ModTime()}
}

func transcriptsTime(value time.Time) string { return value.UTC().Format(time.RFC3339) }

// fileDenied applies the read path rules to a transcript as it is on disk
// (logicalTranscriptDenied).
func (t *transcriptsTool) fileDenied(path string, execution tools.ExecutionContext) bool {
	return logicalTranscriptDenied(t.settings.Policy, path, execution)
}

func (t *transcriptsTool) listSessions(ctx context.Context, request transcriptsRequest, execution tools.ExecutionContext) (transcriptsListing, tools.Result, bool) {
	callerSession, _, _ := strings.Cut(execution.SessionKey, "\x00")
	var names []string
	listing := transcriptsListing{what: "sessions"}
	switch workspace := request.level.workspace; {
	case workspace != "":
		// A workspace that does not exist, one the caller may not reach and a source that cannot
		// list workspaces all answer the same.
		listing.what = "sessions of " + sessionfs.LocalPrefix + workspace
		source, ok := t.profiles.(TranscriptWorkspaceSessions)
		if !ok {
			return listing, t.fail(execution, tools.StatusNotFound, "no_such_workspace", "No workspace "+workspace), false
		}
		var err error
		if names, err = source.WorkspaceSessions(ctx, execution.SessionKey, workspace); err != nil {
			return listing, t.fail(execution, tools.StatusNotFound, "no_such_workspace", "No workspace "+workspace), false
		}
	case t.sessions != nil:
		names = t.sessions.Sessions(ctx, execution.SessionKey)
	default:
		names = []string{sessionfs.FormatLocalSessionPath("", callerSession)}
	}
	for _, name := range names {
		if name == "" || !matchesFilters(request.filters, strings.ToLower(name), "") {
			continue
		}
		listing.items = append(listing.items, transcriptsItem{
			key:      name,
			selector: name,
			line:     "session " + name + " | path " + name,
		})
	}
	if len(listing.items) > int(t.settings.ScanMaxEntries) {
		return listing, t.tooMany(execution, len(listing.items)), false
	}
	return listing, tools.Result{}, true
}

// page orders the items newest first and cuts the page after the cursor.
func (t *transcriptsTool) page(items []transcriptsItem, request transcriptsRequest) (shown []transcriptsItem, more bool) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].activity != items[j].activity {
			return items[i].activity > items[j].activity
		}
		return items[i].key < items[j].key
	})
	if request.after != nil {
		start := sort.Search(len(items), func(i int) bool {
			if items[i].activity != request.after.Activity {
				return items[i].activity < request.after.Activity
			}
			return items[i].key > request.after.Key
		})
		items = items[start:]
	}
	if len(items) > request.limit {
		return items[:request.limit], true
	}
	return items, false
}

func (t *transcriptsTool) render(execution tools.ExecutionContext, request transcriptsRequest, listing transcriptsListing) tools.Result {
	total := len(listing.items)
	shown, more := t.page(listing.items, request)
	cursor := ""
	if more {
		last := shown[len(shown)-1]
		cursor = encodeTranscriptsCursor(transcriptsCursor{Level: request.level.text(), Filters: request.texts, Status: request.status, Activity: last.activity, Key: last.key})
	}
	return t.outputStrategy().render(execution, transcriptsPage{
		levelKind:         request.level.kind,
		what:              listing.what,
		total:             total,
		afterCursor:       request.after != nil,
		items:             shown,
		more:              more,
		cursor:            cursor,
		limit:             request.limit,
		hasLimit:          request.hasLimit,
		notes:             listing.notes,
		nonpersistentRuns: listing.nonpersistentRuns,
		hidden:            listing.hidden,
		skipped:           listing.skipped,
	})
}

// transcriptsRun is a sub-agent run as the manifest on disk and the live manager know it.
type transcriptsRun struct {
	id, owner, agent, state string
	dir                     string
	startedAt, endedAt      time.Time
	tags                    []string
}

// callOf is the tool call that started a run: its folder is <call id>-<8 hex digits>.
func (r transcriptsRun) callOf() string {
	name := filepath.Base(r.dir)
	if r.dir == "" || len(name) < 10 || name[len(name)-9] != '-' {
		return ""
	}
	return name[:len(name)-9]
}

func (t *transcriptsTool) listRuns(ctx context.Context, request transcriptsRequest, execution tools.ExecutionContext) (transcriptsListing, tools.Result, bool) {
	callerSession, callerProfile, _ := strings.Cut(execution.SessionKey, "\x00")
	profile, session := request.level.profile, request.level.sessionRef()
	listing := transcriptsListing{what: "sub-agent runs of " + sessionfs.FormatLocalProfilePath("", callerSession, profile)}
	var target TranscriptTarget
	own := profile == callerProfile && (session == "" || sameSessionRef(session, callerSession))
	switch {
	case t.profiles != nil:
		var err error
		if target, err = t.profiles.Profile(ctx, execution.SessionKey, session, profile); err != nil {
			if denied := profileDenied(err); denied != nil {
				return listing, t.fail(execution, tools.StatusForbidden, "profile_denied", profileAccessDeniedText(denied)), false
			}
			profiles, sessions := t.profiles.Candidates(ctx, execution.SessionKey, session)
			names, query := profiles, profile
			if profiles == nil {
				names, query = sessions, session
			}
			return listing, t.notFound(execution, "no_such_profile", err.Error(), query, names), false
		}
		own = target.Session == callerSession && target.Profile == callerProfile
	case own:
		target = TranscriptTarget{Session: callerSession, Profile: callerProfile, Runs: t.runs}
	default:
		return listing, t.fail(execution, tools.StatusError, "profile_unavailable", "Listing another profile's sub-agent runs is not available here"), false
	}
	listing.what = "sub-agent runs of " + profileCanonicalPath(target)
	prefix := "subagent:"
	if !own {
		prefix = subagentPathPrefix(target)
	}
	if target.SubagentDir == "" && target.Runs == nil {
		listing.notes = append(listing.notes, "this profile has no sub-agent storage")
		return listing, tools.Result{}, true
	}
	if !target.PersistRuns {
		listing.nonpersistentRuns = true
		listing.notes = append(listing.notes, "persist_runs is off for this profile: a finished run has no manifest, so only runs the running server still holds are listed")
	}
	runs := map[string]transcriptsRun{}
	if target.SubagentDir != "" {
		for _, manifest := range newSubagentStore(target.SubagentDir, nil).load() {
			runs[manifest.ID] = transcriptsRun{id: manifest.ID, owner: manifest.Owner, agent: manifest.Agent, state: manifest.State, dir: manifest.Dir, startedAt: manifest.StartedAt, endedAt: manifest.EndedAt, tags: append([]string(nil), manifest.Tags...)}
		}
	}
	if target.Runs != nil {
		for _, run := range target.Runs.allRuns() {
			view := run.view()
			runs[run.id] = transcriptsRun{id: run.id, owner: run.owner, agent: view.agent, state: view.state, dir: view.dir, startedAt: view.startedAt, endedAt: view.endedAt, tags: append([]string(nil), view.tags...)}
		}
	}
	if len(runs) > int(t.settings.ScanMaxEntries) {
		return listing, t.tooMany(execution, len(runs)), false
	}
	realStorage := ""
	if target.SubagentDir != "" {
		realStorage, _ = filepath.EvalSymlinks(target.SubagentDir)
	}
	owners := map[string]bool{}
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return listing, t.contextFailure(execution, err), false
		}
		if target.MayAgent != nil && !target.MayAgent(run.agent) {
			continue
		}
		if request.status != "" && run.state != request.status || !matchesFilters(request.filters, strings.ToLower(run.id), strings.ToLower(run.agent+" "+run.callOf())) {
			continue
		}
		if !t.mayReadRun(ctx, run, execution, owners) {
			listing.hidden++
			continue
		}
		item, shown := t.runItem(run, prefix, target.SubagentDir, realStorage, execution)
		if !shown {
			listing.hidden++
			continue
		}
		listing.items = append(listing.items, item)
	}
	return listing, tools.Result{}, true
}

// mayReadRun applies to a listed run the rules transcript applies to reading it: a run another
// profile of this session started needs allow_children, and the profile that started it must admit
// the caller (its access), which owners remembers for the call.
func (t *transcriptsTool) mayReadRun(ctx context.Context, run transcriptsRun, execution tools.ExecutionContext, owners map[string]bool) bool {
	if run.owner == execution.SessionKey {
		return true
	}
	if !t.settings.AllowChildren {
		return false
	}
	if run.owner == "" || t.profiles == nil {
		return true
	}
	allowed, known := owners[run.owner]
	if !known {
		ownerSession, ownerProfile, _ := strings.Cut(run.owner, "\x00")
		_, err := t.profiles.Profile(ctx, execution.SessionKey, ownerSession, ownerProfile)
		allowed = profileDenied(err) == nil
		owners[run.owner] = allowed
	}
	return allowed
}

func absentTranscriptSizeKind(state string) transcriptsSizeKind {
	if state == subagentRunQueued || state == subagentRunRunning {
		return transcriptsSizeNoTranscriptYet
	}
	return transcriptsSizeMissing
}

// runItem formats one run; shown is false when the read path rules deny its transcript.
func (t *transcriptsTool) runItem(run transcriptsRun, prefix, storage, realStorage string, execution tools.ExecutionContext) (transcriptsItem, bool) {
	line := fmt.Sprintf("run %s | %s | agent %s | started %s", run.id, run.state, run.agent, transcriptsTime(run.startedAt))
	if !run.endedAt.IsZero() {
		line += " | ended " + transcriptsTime(run.endedAt)
	}
	call := run.callOf()
	if call != "" {
		line += " | call " + call
	}
	if len(run.tags) > 0 {
		if encoded, err := tools.MarshalJSON(run.tags); err == nil {
			line += " | tags " + string(encoded)
		}
	}
	activeTime := run.startedAt
	if !run.endedAt.IsZero() {
		activeTime = run.endedAt
	}
	path := prefix + run.id
	item := transcriptsItem{
		key:      run.id,
		activity: activeTime.UnixNano(),
		selector: path,
		state:    run.state,
		active:   transcriptsTime(activeTime),
		call:     call,
		agent:    run.agent,
	}
	if run.dir == "" {
		item.sizeKind = absentTranscriptSizeKind(run.state)
		item.line = line + " | no transcript yet | path " + path
		return item, true
	}
	file := filepath.Join(run.dir, "messages.jsonl")
	if realDir, err := filepath.EvalSymlinks(run.dir); storage != "" && (err != nil || !insideDirectory(storage, run.dir) || realStorage == "" || !insideDirectory(realStorage, realDir)) {
		item.sizeKind = transcriptsSizeUnreadable
		item.line = line + " | unreadable: the transcript folder is outside the sub-agent storage | path " + path
		return item, true
	}
	if t.fileDenied(file, execution) {
		return transcriptsItem{}, false
	}
	info := statTranscriptsFile(file)
	switch {
	case info.unreadable:
		item.sizeKind = transcriptsSizeUnreadable
		item.line = line + " | unreadable: messages.jsonl is not a regular file inside its folder | path " + path
	case !info.exists:
		item.sizeKind = absentTranscriptSizeKind(run.state)
		item.line = line + " | no transcript yet | path " + path + t.fileField(file)
	default:
		item.activity = info.modified.UnixNano()
		item.sizeKind = transcriptsSizeBytes
		item.bytes = info.size
		item.active = transcriptsTime(info.modified)
		item.line = fmt.Sprintf("%s | active %s | %d bytes | path %s%s", line, item.active, info.size, path, t.fileField(file))
	}
	return item, true
}

// notFound is a not-found error that lists the names nearest to query, at most max_entries.
func (t *transcriptsTool) notFound(execution tools.ExecutionContext, code, summary, query string, names []string) tools.Result {
	var information []tools.Information
	if names = nearestTranscriptNames(query, names, int(t.settings.MaxEntries)); len(names) > 0 {
		information = append(information, tools.Information{Key: "available", Value: strings.Join(names, ", ")})
	}
	return t.fail(execution, tools.StatusNotFound, code, summary, information...)
}
