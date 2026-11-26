package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const (
	ptNameBackup  = "backup"
	ptNameDefault = "default"
	ptNameFile    = "file"
)

type ptSourceKind int

const (
	// ptSourceCombined is the empty source: backup then default.
	ptSourceCombined ptSourceKind = iota
	ptSourceDefault
	ptSourceBackup
	ptSourceTag
	ptSourceFile
)

// ptSourceSpec is a parsed source: which messages file the call reads.
type ptSourceSpec struct {
	kind ptSourceKind
	// tag names messages.<tag>.jsonl in the profile state folder; path is a file:// path.
	tag, path string
}

// profileTranscriptTag is the tag of a messages.<tag>.jsonl file: a plain name, no separator.
var profileTranscriptTag = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

const profileTranscriptFilePrefix = "file://"

// parseProfileTranscriptSource reads source: empty is backup and default together; default,
// messages and messages.jsonl the live file; backup and messages.backup.jsonl the backup; a tag or
// messages.<tag>.jsonl (test is messages.test.jsonl) a file of the profile state folder; file://
// a file by path. The keywords are case-insensitive.
func parseProfileTranscriptSource(text string) (ptSourceSpec, bool) {
	text = strings.TrimSpace(text)
	lower := strings.ToLower(text)
	switch lower {
	case "":
		return ptSourceSpec{kind: ptSourceCombined}, true
	case "default", "messages", "messages.jsonl":
		return ptSourceSpec{kind: ptSourceDefault}, true
	case "backup", "messages.backup.jsonl":
		return ptSourceSpec{kind: ptSourceBackup}, true
	}
	if strings.HasPrefix(lower, profileTranscriptFilePrefix) {
		path := strings.TrimSpace(text[len(profileTranscriptFilePrefix):])
		return ptSourceSpec{kind: ptSourceFile, path: path}, path != ""
	}
	tag := text
	if inner, ok := strings.CutPrefix(text, "messages."); ok {
		if inner, ok = strings.CutSuffix(inner, ".jsonl"); ok {
			tag = inner
		}
	}
	if !profileTranscriptTag.MatchString(tag) {
		return ptSourceSpec{}, false
	}
	if strings.EqualFold(tag, "backup") || strings.EqualFold(tag, "default") {
		// These two name the live and the backup file; messages.default.jsonl is not a file.
		return ptSourceSpec{}, false
	}
	return ptSourceSpec{kind: ptSourceTag, tag: tag}, true
}

// label names the source in a not-found text.
func (s ptSourceSpec) label() string {
	switch s.kind {
	case ptSourceDefault:
		return "default"
	case ptSourceBackup:
		return "backup"
	case ptSourceTag:
		return s.tag
	case ptSourceFile:
		return "file"
	}
	return "backup or default"
}

// ptFileRef is one file of a call. target is set for a file:// path, which is opened the way the
// path rules resolved it.
type ptFileRef struct {
	name, path string
	target     *resolvedTarget
}

// ptResolved is where a call reads: the files, the canonical address of another profile (empty
// for the caller's own), whether the profile is another one, the sub-agent run it reads (empty
// for a profile's own transcript) and the arguments the call left without effect.
type ptResolved struct {
	refs      []ptFileRef
	canonical string
	subagent  string
	other     bool
	ignored   []string
}

// ptSrc is one opened messages file with its turn table. visible is how many of its turns the
// call shows: a combined read hides the backup turns the default file holds again.
type ptSrc struct {
	name     string
	path     string
	file     *os.File
	identity string
	turns    []transcriptTurn
	complete int64
	visible  int
}

// turnRange is the byte range of turn index.
func (s *ptSrc) turnRange(index int) (start, end int64) {
	start, end = s.turns[index].off, s.complete
	if index+1 < len(s.turns) {
		end = s.turns[index+1].off
	}
	return start, end
}

// find returns the index of the visible turn with this number.
func (s *ptSrc) find(number int64) (int, bool) {
	index := sort.Search(s.visible, func(i int) bool { return s.turns[i].number >= number })
	return index, index < s.visible && s.turns[index].number == number
}

func (t *profileTranscriptTool) deniedFile(path string, execution tools.ExecutionContext) bool {
	return logicalTranscriptDenied(t.settings.Policy, path, execution)
}

// resolve finds the files a call reads and checks that the caller may read them: the caller's own
// profile unless profile names another, whose access the profile port enforces, or the run
// subagent names (a sub-agent caller naming neither reads its own run); a file:// path ignores
// profile and subagent and goes through the read path rules and allow_file.
func (t *profileTranscriptTool) resolve(ctx context.Context, execution tools.ExecutionContext, profile, subagent string, spec ptSourceSpec) (ptResolved, tools.Result, bool) {
	if spec.kind == ptSourceFile {
		return t.resolveFile(execution, profile, subagent, spec.path)
	}
	var (
		files    TranscriptFiles
		resolved ptResolved
		failure  tools.Result
		ok       bool
	)
	if subagent != "" || execution.AgentDepth > 0 && profile == "" {
		files, resolved, failure, ok = t.subagentFiles(ctx, execution, profile, subagent)
	} else {
		files, resolved.canonical, resolved.other, failure, ok = t.profileFiles(ctx, execution, profile)
	}
	if !ok {
		return ptResolved{}, failure, false
	}
	add := func(name, path string) {
		if path != "" {
			resolved.refs = append(resolved.refs, ptFileRef{name: name, path: path})
		}
	}
	switch spec.kind {
	case ptSourceCombined:
		add(ptNameBackup, files.Backup)
		add(ptNameDefault, files.Messages)
	case ptSourceDefault:
		add(ptNameDefault, files.Messages)
	case ptSourceBackup:
		add(ptNameBackup, files.Backup)
	case ptSourceTag:
		if files.Messages != "" {
			add(spec.tag, filepath.Join(filepath.Dir(files.Messages), "messages."+spec.tag+".jsonl"))
		}
	}
	for _, ref := range resolved.refs {
		if t.deniedFile(ref.path, execution) {
			return ptResolved{}, t.fail(tools.StatusForbidden, "path_denied", "The transcript is denied by the read path rules"), false
		}
	}
	return resolved, tools.Result{}, true
}

// profileFiles are the files of the caller's own profile (profile empty) or of the profile the
// address names; other is true when that is not the caller's.
func (t *profileTranscriptTool) profileFiles(ctx context.Context, execution tools.ExecutionContext, profile string) (files TranscriptFiles, canonical string, other bool, failure tools.Result, ok bool) {
	if profile == "" {
		return t.own, "", false, tools.Result{}, true
	}
	target, canonical, other, failure, ok := t.namedProfile(ctx, execution, profile)
	if !ok {
		return files, "", false, failure, false
	}
	return target.Files, canonical, other, tools.Result{}, true
}

// namedProfile is the profile a non-empty profile address names, found and admitted by the
// profile port; other is true when it is not the caller's own, and canonical then its address.
func (t *profileTranscriptTool) namedProfile(ctx context.Context, execution tools.ExecutionContext, profile string) (target TranscriptTarget, canonical string, other bool, failure tools.Result, ok bool) {
	address, err := sessionfs.ParseLocalAddress(profile)
	if err != nil || address.Kind != sessionfs.LocalAddressProfile {
		return target, "", false, t.fail(tools.StatusInvalidInput, "invalid_profile", "profile is not a profile address", tools.Information{Key: "valid", Value: sessionfs.LocalProfileForms}), false
	}
	if t.profiles == nil {
		return target, "", false, t.fail(tools.StatusError, "profile_unavailable", "Reading another profile's transcript is not available here"), false
	}
	target, err = t.profiles.Profile(ctx, execution.SessionKey, address.SessionRef(), address.Profile)
	if err != nil {
		return target, "", false, t.lookupFailure(ctx, execution, address, err), false
	}
	callerSession, callerProfile, _ := strings.Cut(execution.SessionKey, "\x00")
	other = target.Session != callerSession || target.Profile != callerProfile
	if other {
		canonical = profileCanonicalPath(target)
	}
	return target, canonical, other, tools.Result{}, true
}

// subagentFiles are the transcript files of one sub-agent run and who it is: the calling run itself
// (a sub-agent caller naming no profile and no run, or its own id), found on the profile it lives
// on and needing no access to it, or run id subagent on the caller's own profile or on the
// profile the address names, whose access the port enforces before any run is looked up. A run
// of another profile that the caller did not start must also be one that profile's owner admits
// the caller to. Every miss is no_such_run, which names no path.
func (t *profileTranscriptTool) subagentFiles(ctx context.Context, execution tools.ExecutionContext, profile, subagent string) (files TranscriptFiles, resolved ptResolved, failure tools.Result, ok bool) {
	noRun := func() (TranscriptFiles, ptResolved, tools.Result, bool) {
		return files, ptResolved{}, t.fail(tools.StatusNotFound, "no_such_run", "No sub-agent run you may reach has this id on that profile"), false
	}
	self := execution.AgentDepth > 0 && profile == "" && (subagent == "" || subagent == execution.ProcessOwner)
	id := subagent
	var target TranscriptTarget
	var canonical string
	var other bool
	var err error
	switch {
	case self:
		if id = execution.ProcessOwner; id == "" {
			return noRun()
		}
		target, err = t.selfTarget(ctx, execution)
		if err != nil {
			return noRun()
		}
	case profile == "":
		if target, err = t.ownTarget(ctx, execution); err != nil {
			return noRun()
		}
	default:
		if target, canonical, other, failure, ok = t.namedProfile(ctx, execution, profile); !ok {
			return files, ptResolved{}, failure, false
		}
	}
	run, found := target.Runs.InspectRun(id)
	if !found {
		run, found = LoadSubagentManifest(target.SubagentDir, id)
	}
	if !found || !t.runAdmitted(ctx, execution, run, target, self) {
		return noRun()
	}
	if run.Dir != "" {
		if target.SubagentDir != "" && !sessionfs.PathWithin(sessionfs.ResolveExisting(target.SubagentDir), sessionfs.ResolveExisting(run.Dir)) {
			return files, ptResolved{}, t.fail(tools.StatusForbidden, "path_denied", "The transcript is denied by the read path rules"), false
		}
		files = TranscriptFiles{Messages: filepath.Join(run.Dir, "messages.jsonl"), Backup: filepath.Join(run.Dir, "messages.backup.jsonl")}
	}
	return files, ptResolved{canonical: canonical, subagent: run.ID, other: !self && other && run.Owner != execution.SessionKey}, tools.Result{}, true
}

// selfTarget is the profile the calling sub-agent run lives on: the one its source finds for it,
// else the caller's own.
func (t *profileTranscriptTool) selfTarget(ctx context.Context, execution tools.ExecutionContext) (TranscriptTarget, error) {
	if source, ok := t.profiles.(TranscriptSubagentSelf); ok {
		return source.SelfSubagentTarget(ctx, execution)
	}
	return t.ownTarget(ctx, execution)
}

// ownTarget is the caller's own profile: its sub-agent storage and live manager come from the
// profile port when there is one, else from the tool itself.
func (t *profileTranscriptTool) ownTarget(ctx context.Context, execution tools.ExecutionContext) (TranscriptTarget, error) {
	if t.profiles != nil {
		return t.profiles.Profile(ctx, execution.SessionKey, "", "")
	}
	return TranscriptTarget{SubagentDir: t.subagentDir, Runs: t.runs}, nil
}

// runAdmitted says whether the caller may read run, found on target. The run itself always may. A
// run the caller's own session key started, and a run of the profile the call is bound to, need
// nothing more; a run another profile started needs that profile to admit the caller.
func (t *profileTranscriptTool) runAdmitted(ctx context.Context, execution tools.ExecutionContext, run SubagentRunSnapshot, target TranscriptTarget, self bool) bool {
	if self || run.Owner == "" || run.Owner == execution.SessionKey || t.profiles == nil {
		return true
	}
	if target.Session != "" && run.Owner == target.Session+"\x00"+target.Profile {
		return true
	}
	ownerSession, ownerProfile, _ := strings.Cut(run.Owner, "\x00")
	_, err := t.profiles.Profile(ctx, execution.SessionKey, ownerSession, ownerProfile)
	return err == nil
}

// lookupFailure answers a profile the port did not find or refused: profile_denied when its
// access does not admit the caller, else not found naming the nearest profiles.
func (t *profileTranscriptTool) lookupFailure(ctx context.Context, execution tools.ExecutionContext, address sessionfs.LocalAddress, err error) tools.Result {
	if denied := profileDenied(err); denied != nil {
		return t.fail(tools.StatusForbidden, "profile_denied", profileAccessDeniedText(denied))
	}
	profiles, sessions := t.profiles.Candidates(ctx, execution.SessionKey, address.SessionRef())
	names, query := profiles, address.Profile
	if profiles == nil {
		names, query = sessions, address.SessionRef()
	}
	var information []tools.Information
	if names = nearestTranscriptNames(query, names, int(t.settings.SuggestMax)); len(names) > 0 {
		information = append(information, tools.Information{Key: "available", Value: strings.Join(names, ", ")})
	}
	return t.fail(tools.StatusNotFound, "no_such_profile", err.Error(), information...)
}

// resolveFile resolves a file:// path: allow_file, then the read path rules (symlinks resolved, a
// hidden or denied path answers as missing or denied), then a regular file that is a transcript.
func (t *profileTranscriptTool) resolveFile(execution tools.ExecutionContext, profile, subagent, path string) (ptResolved, tools.Result, bool) {
	if !t.settings.AllowFile {
		return ptResolved{}, t.fail(tools.StatusForbidden, "transcript_file_disabled", "Reading a transcript by file:// is not enabled for this tool"), false
	}
	root := execution.WorkspaceRoot
	if root == "" {
		root = execution.WorkspaceDir
	}
	target, failure := resolveExistingTargetFailure(path, root, scopedPolicy(t.settings.Policy, execution))
	if !failure.ok() {
		return ptResolved{}, t.fail(failure.status, failure.code, failure.summary), false
	}
	if !looksLikeProfileTranscript(target, t.settings.LineMaxBytes) {
		return ptResolved{}, t.fail(tools.StatusInvalidInput, "not_a_transcript", "The file is not a messages.jsonl transcript"), false
	}
	resolved := ptResolved{refs: []ptFileRef{{name: ptNameFile, path: target.openPath, target: &target}}}
	if profile != "" {
		resolved.ignored = append(resolved.ignored, "profile")
	}
	if subagent != "" {
		resolved.ignored = append(resolved.ignored, "subagent")
	}
	return resolved, tools.Result{}, true
}

// looksLikeProfileTranscript reports whether target is a regular file that is empty or whose
// first line is a JSON object with a string type, as every record of a messages.jsonl is.
func looksLikeProfileTranscript(target resolvedTarget, maxLine int64) bool {
	file, err := target.open()
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if info.Size() == 0 {
		return true
	}
	ok := false
	_ = scanTranscript(context.Background(), file, 0, info.Size(), maxLine, func(line transcriptLine) (bool, error) {
		var head struct {
			Type string `json:"type"`
		}
		ok = !line.tooLong && json.Unmarshal(line.data, &head) == nil && head.Type != ""
		return false, nil
	})
	return ok
}
