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
// for the caller's own), whether the profile is another one, and the arguments the call left
// without effect.
type ptResolved struct {
	refs      []ptFileRef
	canonical string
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
// profile unless profile names another, whose access the profile port enforces; a file:// path
// ignores profile and goes through the read path rules and allow_file.
func (t *profileTranscriptTool) resolve(ctx context.Context, execution tools.ExecutionContext, profile string, spec ptSourceSpec) (ptResolved, tools.Result, bool) {
	if spec.kind == ptSourceFile {
		return t.resolveFile(execution, profile, spec.path)
	}
	files, canonical, other, failure, ok := t.profileFiles(ctx, execution, profile)
	if !ok {
		return ptResolved{}, failure, false
	}
	resolved := ptResolved{canonical: canonical, other: other}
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
	address, err := sessionfs.ParseLocalAddress(profile)
	if err != nil || address.Kind != sessionfs.LocalAddressProfile {
		return files, "", false, t.fail(tools.StatusInvalidInput, "invalid_profile", "profile is not a profile address", tools.Information{Key: "valid", Value: sessionfs.LocalProfileForms}), false
	}
	if t.profiles == nil {
		return files, "", false, t.fail(tools.StatusError, "profile_unavailable", "Reading another profile's transcript is not available here"), false
	}
	target, err := t.profiles.Profile(ctx, execution.SessionKey, address.SessionRef(), address.Profile)
	if err != nil {
		return files, "", false, t.lookupFailure(ctx, execution, address, err), false
	}
	callerSession, callerProfile, _ := strings.Cut(execution.SessionKey, "\x00")
	other = target.Session != callerSession || target.Profile != callerProfile
	if other {
		canonical = profileCanonicalPath(target)
	}
	return target.Files, canonical, other, tools.Result{}, true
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
func (t *profileTranscriptTool) resolveFile(execution tools.ExecutionContext, profile, path string) (ptResolved, tools.Result, bool) {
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
		resolved.ignored = []string{"profile"}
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
