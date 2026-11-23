package native

import (
	"context"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// transcriptPathKinds are the forms of path, as the error for a bad one lists them.
const transcriptPathKinds = sessionfs.LocalProfileForms + ", subagent:<run id>, subagent:<category>/<name>/<run id>, subagent:<session>/<category>/<name>/<run id>, subagent:<workspace>/<session>/<category>/<name>/<run id>, path:<file>"

// transcriptSubagentForms is what the error for a bad subagent: path says.
const transcriptSubagentForms = "subagent needs a run id (sub_ and eight hex digits), after the profile that started it unless it is yours: subagent:<run id>, subagent:<category>/<name>/<run id>, subagent:<session>/<category>/<name>/<run id> or subagent:<workspace>/<session>/<category>/<name>/<run id>"

// subagentPathPrefix is the start of the subagent: path of a run of target: the profile written as
// its local path without the local: prefix, so subagent:<workspace>/<session>/<category>/<name>/
// (subagent:<session>/<category>/<name>/ when the source names no workspace).
func subagentPathPrefix(target TranscriptTarget) string {
	return "subagent:" + strings.TrimPrefix(profileCanonicalPath(target), sessionfs.LocalPrefix) + "/"
}

// parseSubagentPath reads the part of a subagent: path after the prefix: a run id, alone (the
// caller's own profile) or after the profile that started it in one of the local profile forms
// (local:<workspace>/... too). own is true for the bare run id.
func parseSubagentPath(rest string) (address sessionfs.LocalAddress, id string, own, ok bool) {
	profile, id, found := cutLast(rest, "/")
	if !found {
		return sessionfs.LocalAddress{}, rest, true, transcriptRunID.MatchString(rest)
	}
	address, err := sessionfs.ParseLocalAddress(profile)
	if err != nil || address.Kind != sessionfs.LocalAddressProfile || !transcriptRunID.MatchString(id) {
		return sessionfs.LocalAddress{}, "", false, false
	}
	return address, id, false, true
}

// cutLast cuts text around the last sep.
func cutLast(text, sep string) (before, after string, found bool) {
	if index := strings.LastIndex(text, sep); index >= 0 {
		return text[:index], text[index+len(sep):], true
	}
	return "", text, false
}

var transcriptRunID = regexp.MustCompile("^sub_[0-9a-f]{8}$")

// nearestTranscriptNames puts the names that share the longest start with query, or contain it,
// first, then the rest in order, and cuts the list at limit.
func nearestTranscriptNames(query string, names []string, limit int) []string {
	query = strings.ToLower(query)
	score := func(name string) int {
		name = strings.ToLower(name)
		if query != "" && strings.Contains(name, query) {
			return len(query) + 1
		}
		common := 0
		for common < len(name) && common < len(query) && name[common] == query[common] {
			common++
		}
		return common
	}
	sorted := append([]string(nil), names...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if a, b := score(sorted[i]), score(sorted[j]); a != b {
			return a > b
		}
		return sorted[i] < sorted[j]
	})
	if len(sorted) > limit {
		sorted = sorted[:limit]
	}
	return sorted
}

// notFound is a not-found error that lists the names nearest to query.
func (t *transcriptTool) notFound(execution tools.ExecutionContext, code, summary, query string, names []string) tools.Result {
	var information []tools.Information
	if names = nearestTranscriptNames(query, names, int(t.settings.SuggestMax)); len(names) > 0 {
		information = append(information, tools.Information{Key: "available", Value: strings.Join(names, ", ")})
	}
	return t.fail(execution, tools.StatusNotFound, code, summary, information...)
}

// resolve finds the files of the transcript that selector (the path input) names and checks
// that the caller may read them. An empty selector is the caller's own transcript, or the
// caller's own run when it is a sub-agent. canonical is the exact path to give again, empty for
// the own transcript.
func (t *transcriptTool) resolve(ctx context.Context, selector, source string, execution tools.ExecutionContext) (TranscriptFiles, string, tools.Result, bool) {
	forbid := func(code, summary string) (TranscriptFiles, string, tools.Result, bool) {
		return TranscriptFiles{}, "", t.fail(execution, tools.StatusForbidden, code, summary), false
	}
	invalid := func(summary string) (TranscriptFiles, string, tools.Result, bool) {
		return TranscriptFiles{}, "", t.fail(execution, tools.StatusInvalidInput, "invalid_path", summary, tools.Information{Key: "valid", Value: transcriptPathKinds}), false
	}
	policy := scopedPolicy(t.settings.Policy, execution)
	callerSession, callerProfile, _ := strings.Cut(execution.SessionKey, "\x00")
	if selector == "" {
		if execution.AgentDepth == 0 || execution.ProcessOwner == "" {
			return t.own, "", tools.Result{}, true
		}
		selector = "subagent:" + execution.ProcessOwner
	}
	if rest, ok := strings.CutPrefix(selector, "path:"); ok {
		if rest == "" {
			return invalid("path: needs a file after it")
		}
		if source == "backup" {
			return TranscriptFiles{}, "", t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "source backup does not apply to path: name the backup file itself"), false
		}
		if !t.settings.AllowPath {
			return forbid("transcript_path_disabled", "Reading a transcript by path is off: set tools.extension.transcript.allow_path to true")
		}
		target, failure := resolveExistingTargetFailure(rest, execution.WorkspaceRoot, policy)
		if !failure.ok() {
			return TranscriptFiles{}, "", t.fail(execution, failure.status, failure.code, failure.summary, failure.information...), false
		}
		if !looksLikeTranscript(target.openPath, t.settings.LineMaxBytes) {
			return TranscriptFiles{}, "", t.fail(execution, tools.StatusInvalidInput, "not_a_transcript", "The file is not a messages.jsonl transcript", tools.Information{Key: "path", Value: target.displayPath}), false
		}
		return TranscriptFiles{Messages: target.openPath}, "path:" + target.displayPath, tools.Result{}, true
	}
	if rest, ok := strings.CutPrefix(selector, "subagent:"); ok {
		address, id, own, valid := parseSubagentPath(rest)
		if !valid {
			return invalid(transcriptSubagentForms)
		}
		if source == "backup" {
			return TranscriptFiles{}, "", t.fail(execution, tools.StatusInvalidInput, "conflicting_selectors", "source backup does not apply to subagent: a sub-agent transcript has no backup"), false
		}
		canonical := "subagent:" + id
		var dir, owner string
		var found bool
		var ids []string
		var target TranscriptTarget
		if !own {
			if t.profiles == nil {
				return TranscriptFiles{}, "", t.fail(execution, tools.StatusError, "profile_unavailable", "Reading another profile's sub-agent run is not available here"), false
			}
			var failure tools.Result
			var okProfile bool
			if target, failure, okProfile = t.lookupProfile(ctx, execution, address.SessionRef(), address.Profile); !okProfile {
				return TranscriptFiles{}, "", failure, false
			}
			otherSession, otherProfile := target.Session != callerSession, target.Profile != callerProfile
			own = !otherSession && !otherProfile
			canonical = subagentPathPrefix(target) + id
		}
		if own {
			canonical = "subagent:" + id
			if t.runs == nil {
				return TranscriptFiles{}, "", t.fail(execution, tools.StatusError, "subagent_unavailable", "Sub-agent runs are not available in this session"), false
			}
			dir, owner, found = t.runs.RunTranscript(id)
			for _, run := range t.runs.ownedRuns(execution.SessionKey) {
				ids = append(ids, run.id)
			}
		} else {
			var agent string
			dir, owner, agent, found = runOfTarget(target, id)
			if found && target.MayAgent != nil && !target.MayAgent(agent) {
				found = false
			}
			ids = subagentRunIDs(target.SubagentDir, target.MayAgent)
		}
		if !found {
			return TranscriptFiles{}, "", t.notFound(execution, "no_such_run", "No sub-agent run "+rest, id, ids), false
		}
		ownerSession, ownerProfile, _ := strings.Cut(owner, "\x00")
		if owner != execution.SessionKey {
			if !t.settings.AllowChildren {
				return forbid("transcript_subagent_denied", "This run was not started by this session: tools.extension.transcript.allow_children is false")
			}
			// A run is found by its id alone (subagent:<run id>), so the profile that started it is
			// checked against its own access: a run id cannot read round the target's access.
			if owner != "" && t.profiles != nil {
				if _, err := t.profiles.Profile(ctx, execution.SessionKey, ownerSession, ownerProfile); profileDenied(err) != nil {
					return forbid("profile_denied", profileAccessDeniedText(profileDenied(err)))
				}
			}
		}
		if dir == "" {
			return TranscriptFiles{}, "", t.fail(execution, tools.StatusNotFound, "no_transcript_yet", "Sub-agent run "+id+" has no transcript yet"), false
		}
		files := TranscriptFiles{Messages: filepath.Join(dir, "messages.jsonl"), OtherSession: ownerSession != callerSession}
		if t.deniedFile(files.Messages, execution) {
			return forbid("path_denied", "The sub-agent transcript is denied by the read path rules")
		}
		return files, canonical, tools.Result{}, true
	}
	address, err := sessionfs.ParseLocalAddress(selector)
	if err != nil || address.Kind != sessionfs.LocalAddressProfile {
		return invalid("path is not a profile, a sub-agent run or a file: a profile is " + sessionfs.LocalProfileForms)
	}
	if t.profiles == nil {
		return TranscriptFiles{}, "", t.fail(execution, tools.StatusError, "profile_unavailable", "Reading another profile's transcript is not available here"), false
	}
	target, failure, okProfile := t.lookupProfile(ctx, execution, address.SessionRef(), address.Profile)
	if !okProfile {
		return TranscriptFiles{}, "", failure, false
	}
	otherSession, otherProfile := target.Session != callerSession, target.Profile != callerProfile
	if (otherSession || otherProfile) && t.deniedFile(target.Files.Messages, execution) {
		return forbid("path_denied", "The transcript is denied by the read path rules")
	}
	files := target.Files
	files.OtherSession = otherSession
	return files, profileCanonicalPath(target), tools.Result{}, true
}

// lookupProfile finds a profile of a session, or fails with a not-found error that names the
// nearest profiles or sessions, or with profile_denied when the target's access refuses the caller.
func (t *transcriptTool) lookupProfile(ctx context.Context, execution tools.ExecutionContext, session, profile string) (TranscriptTarget, tools.Result, bool) {
	target, err := t.profiles.Profile(ctx, execution.SessionKey, session, profile)
	if err == nil {
		return target, tools.Result{}, true
	}
	if denied := profileDenied(err); denied != nil {
		return TranscriptTarget{}, t.fail(execution, tools.StatusForbidden, "profile_denied", profileAccessDeniedText(denied)), false
	}
	profiles, sessions := t.profiles.Candidates(ctx, execution.SessionKey, session)
	names, query := profiles, profile
	if profiles == nil {
		names, query = sessions, session
	}
	return TranscriptTarget{}, t.notFound(execution, "no_such_profile", err.Error(), query, names), false
}

// runOfTarget finds a run in the sub-agent storage of another profile: the live manager when
// the profile has one, else the run's manifest on disk.
func runOfTarget(target TranscriptTarget, id string) (dir, owner, agent string, found bool) {
	if target.Runs != nil {
		if run := target.Runs.byID(id); run != nil {
			run.mu.Lock()
			defer run.mu.Unlock()
			return run.dir, run.owner, run.agent, true
		}
	}
	return readSubagentManifest(target.SubagentDir, id)
}
