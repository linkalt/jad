package sessionfs

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// profile_edit's edit and revert, and profile_info's history (docs/design_workspace_layout.md §4.7, decider
// phase 3 S1 to S7): a profile changes its own file, in the workspace layout only. The owner
// is the caller's run, never the model's input; the tool refuses sub-agents, other profiles,
// plan mode and runs another run or server started before this is reached.

// Self-edit actions, as the history records them.
const (
	ProfileEditActionEdit   = "edit"
	ProfileEditActionRevert = "revert"
)

// profileHistoryFolder is the history folder in the profile's own folder: read-only to the
// profile's own sandboxed calls and hidden from other profiles when a sandbox is on (S6).
const profileHistoryFolder = "history"

// profileHistoryName is <sequence>-<12 hex of the stored revision>.json.
var profileHistoryName = regexp.MustCompile(`^([0-9]{6,})-([0-9a-f]{12})\.json$`)

// ProfileEditRequest is one edit or revert of the caller's own profile file.
type ProfileEditRequest struct {
	Action string
	// Contents is the whole new profile file (edit); empty leaves the file as it is.
	Contents json.RawMessage
	// Set and Unset are a shallow patch of the profile file (edit), an alternative to Contents:
	// Set is a JSON object whose top-level keys replace or add the same keys of the file (a
	// value replaces the whole value; nothing is merged), Unset names top-level keys to remove
	// (a missing key is a no-op). The patch is applied to the file as it is under the file lock,
	// after the revision matched.
	Set   json.RawMessage
	Unset []string
	// Documents are the own documents an edit creates, replaces or deletes in the same
	// revision (decider 3b D1).
	Documents []ProfileDocumentChange
	// Models are the own model files an edit creates, replaces or deletes in the same revision
	// (decider 3c C3): Path is the model ID (<category>/<name>), Content the own model file as
	// a JSON object.
	Models []ProfileDocumentChange
	// Toolsets are the own toolset files an edit creates, replaces or deletes in the same
	// revision (phase 3c.3), named and given like Models. An edit gives Contents, Documents,
	// Models, Toolsets or any of them.
	Toolsets []ProfileDocumentChange
	// HistoryID names the history entry whose stored file a revert restores.
	HistoryID string
	// IfMatch is the revision the caller read (profile config); required.
	IfMatch string
	Audit   ProfileEditAudit
}

// ProfileEditAudit is who made a change, as the history entry records it.
type ProfileEditAudit struct {
	Session string `json:"session"`
	CallID  string `json:"call_id,omitempty"`
	// Origin is where the run came from (the tool admits only a profile's own top-level run).
	Origin string `json:"origin"`
}

// ProfileEditResult is the tool's audit record of a change: the revisions before and after,
// the keys that changed and the history entry that holds the file as it was.
type ProfileEditResult struct {
	Profile     string   `json:"profile"`
	Action      string   `json:"action"`
	File        string   `json:"file"`
	Changed     bool     `json:"changed"`
	OldRevision string   `json:"old_revision"`
	Revision    string   `json:"revision"`
	ChangedKeys []string `json:"changed_keys,omitempty"`
	// Documents are the own documents the change created, replaced or deleted.
	Documents []ProfileDocumentRecord `json:"documents,omitempty"`
	// Models are the own model files the change created, replaced or deleted, by ID.
	Models []ProfileDocumentRecord `json:"models,omitempty"`
	// Toolsets are the own toolset files the change created, replaced or deleted, by ID.
	Toolsets   []ProfileDocumentRecord `json:"toolsets,omitempty"`
	HistoryID  string                  `json:"history_id,omitempty"`
	RevertedTo string                  `json:"reverted_to,omitempty"`
	SelfEdit   string                  `json:"profile_self_edit"`
	Note       string                  `json:"note"`
}

// profileHistoryVersion is the version of the history entries written now: 2 (3b) adds the
// documents and leaves Previous out when the profile file did not change, 3 (3c.2) adds the own
// model files, 4 (3c.3) the own toolset files. 3a entries have no version and always hold
// Previous; every version is read.
const profileHistoryVersion = 4

// profileHistoryFilesVersion is the first version whose entries may hold only own files.
const profileHistoryFilesVersion = 2

// ProfileHistoryEntry is one change in a profile's history: the file as it was before the
// change (Previous, left out of listings; only when the file changed), the documents it touched
// with their bytes before (left out of listings) and who made the change.
type ProfileHistoryEntry struct {
	Version     int              `json:"version,omitempty"`
	ID          string           `json:"id"`
	Time        string           `json:"time"`
	Action      string           `json:"action"`
	Profile     string           `json:"profile"`
	Audit       ProfileEditAudit `json:"audit"`
	SelfEdit    string           `json:"profile_self_edit"`
	OldRevision string           `json:"old_revision"`
	NewRevision string           `json:"new_revision"`
	ChangedKeys []string         `json:"changed_keys,omitempty"`
	RevertedTo  string           `json:"reverted_to,omitempty"`
	Previous    string           `json:"previous,omitempty"`
	// Documents are the own documents the change touched (version 2).
	Documents []ProfileDocumentRecord `json:"documents,omitempty"`
	// Models are the own model files the change touched, by ID (version 3).
	Models []ProfileDocumentRecord `json:"models,omitempty"`
	// Toolsets are the own toolset files the change touched, by ID (version 4).
	Toolsets []ProfileDocumentRecord `json:"toolsets,omitempty"`
}

// ProfileHistory is a page of a profile's history, newest first.
type ProfileHistory struct {
	Profile string                `json:"profile"`
	Folder  string                `json:"folder"`
	Entries []ProfileHistoryEntry `json:"entries"`
	More    bool                  `json:"more,omitempty"`
}

// profileFileLocks hold one lock per profile file for the writers of this process: edit,
// revert and the admin writes (model default, catalog write and delete). A writer never waits
// for a session run lock while it holds one, so a run's own edit cannot deadlock (S3). A run
// that starts waits for it (waitProfileFile) while it holds its session's run lock, to read the
// profile's own models of one revision (PinOwnModels, decider 3c.2b); no writer waits for a run,
// so that wait ends when the writer does.
var profileFileLocks sync.Map

// lockProfileFile takes the lock of the profile file at path, or fails at once with a
// ConflictError when another writer holds it.
func lockProfileFile(path string) (func(), error) {
	value, _ := profileFileLocks.LoadOrStore(filepath.Clean(path), &sync.Mutex{})
	mu := value.(*sync.Mutex)
	if !mu.TryLock() {
		return nil, &ConflictError{Message: fmt.Sprintf("%s is being changed by another writer; read it again and retry", path)}
	}
	return mu.Unlock, nil
}

// waitProfileFile takes the lock of the profile file at path, waiting while a writer holds it.
func waitProfileFile(path string) func() {
	value, _ := profileFileLocks.LoadOrStore(filepath.Clean(path), &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// EditProfile edits or reverts the profile file of profile in the session at location: the
// revision must match, the change must pass the profile_self_edit policy and a trial load of
// the session with the candidate in place of the file, and the file as it was is kept in the
// history before the new one is published (S3 to S6). The running run keeps the settings it
// loaded; the change applies from the next run.
func EditProfile(location Location, profile string, request ProfileEditRequest) (ProfileEditResult, error) {
	if location.Root.Layout == nil || !location.UsesLayout() {
		return ProfileEditResult{}, &ClientError{Message: "a profile edits itself only in a session of a workspace"}
	}
	layout := *location.Root.Layout
	level := layout.ProfileSelfEdit
	if level == "" {
		level = ProfileSelfEditOn
	}
	if level == ProfileSelfEditOff {
		return ProfileEditResult{}, &ClientError{Message: "profile_self_edit is off in this workspace: a profile may not change its own file"}
	}
	if request.Action != ProfileEditActionEdit && request.Action != ProfileEditActionRevert {
		return ProfileEditResult{}, &ClientError{Message: "the action is edit or revert"}
	}
	patch, err := parseProfilePatch(request)
	if err != nil {
		return ProfileEditResult{}, err
	}
	ifMatch := strings.TrimSpace(request.IfMatch)
	if ifMatch == "" {
		return ProfileEditResult{}, &CatalogError{Kind: CatalogPreconditionRequired, Message: "if_match is required: give the revision profile config shows"}
	}
	loaded, err := loadLayoutSessionSettings(location, layout, profile, "", nil)
	if err != nil {
		return ProfileEditResult{}, err
	}
	path := loaded.ProfilePath
	own := layout.ProfileOwnDir(loaded.Profile)
	if path == "" || own == "" {
		return ProfileEditResult{}, &ClientError{Message: "the profile has no file of its own to edit"}
	}
	unlock, err := lockProfileFile(path)
	if err != nil {
		return ProfileEditResult{}, err
	}
	defer unlock()

	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return ProfileEditResult{}, configError("%s: not a regular file", path)
	}
	current, err := readRegularFile(path, maxInternalJSONFileBytes)
	if err != nil {
		return ProfileEditResult{}, configError("%s: could not be read: %v", path, err)
	}
	revision := CatalogETag(current)
	if !sameRevision(ifMatch, revision) {
		return ProfileEditResult{}, &CatalogError{Kind: CatalogPreconditionFailed, Message: fmt.Sprintf("the profile file changed since revision %s was read (now %s); read it again with config", ifMatch, revision)}
	}
	result := ProfileEditResult{Profile: loaded.Profile, Action: request.Action, File: path, OldRevision: revision, Revision: revision, SelfEdit: level}
	candidate := current
	changes, modelChanges, toolsetChanges := request.Documents, request.Models, request.Toolsets
	if request.Action == ProfileEditActionEdit {
		if len(request.Contents) == 0 && patch.empty() && len(changes) == 0 && len(modelChanges) == 0 && len(toolsetChanges) == 0 {
			return ProfileEditResult{}, &ClientError{Message: "edit needs contents (the whole new profile file), set or unset, documents, models, toolsets, or any of them"}
		}
		if len(request.Contents) > 0 {
			if candidate, err = editedProfileFile(current, request.Contents); err != nil {
				return ProfileEditResult{}, err
			}
		}
		if !patch.empty() {
			if candidate, err = patchedProfileFile(current, patch); err != nil {
				return ProfileEditResult{}, err
			}
		}
		if modelChanges, err = indentedOwnFiles(ownModelKind, modelChanges); err != nil {
			return ProfileEditResult{}, err
		}
		if toolsetChanges, err = indentedOwnFiles(ownToolsetKind, toolsetChanges); err != nil {
			return ProfileEditResult{}, err
		}
	} else {
		if len(changes) > 0 || len(modelChanges) > 0 || len(toolsetChanges) > 0 || !patch.empty() {
			return ProfileEditResult{}, &ClientError{Message: "revert restores what a history entry touched; it takes no set, unset, documents, models or toolsets"}
		}
		entry, err := readHistoryEntry(layout.Workspace, loaded.Profile, request.HistoryID)
		if err != nil {
			return ProfileEditResult{}, err
		}
		if entry.Previous != "" {
			candidate = []byte(entry.Previous)
		}
		if changes, err = revertDocumentChanges(layout, loaded.Profile, ownDocumentKind, entry, entry.Documents); err != nil {
			return ProfileEditResult{}, err
		}
		if modelChanges, err = revertDocumentChanges(layout, loaded.Profile, ownModelKind, entry, entry.Models); err != nil {
			return ProfileEditResult{}, err
		}
		if toolsetChanges, err = revertDocumentChanges(layout, loaded.Profile, ownToolsetKind, entry, entry.Toolsets); err != nil {
			return ProfileEditResult{}, err
		}
		result.RevertedTo = entry.ID
	}
	steps, err := prepareDocumentSteps(layout, loaded.Profile, ownDocumentKind, changes)
	if err != nil {
		return ProfileEditResult{}, err
	}
	modelSteps, err := prepareDocumentSteps(layout, loaded.Profile, ownModelKind, modelChanges)
	if err != nil {
		return ProfileEditResult{}, err
	}
	if err := checkOwnModelSteps(layout, modelSteps); err != nil {
		return ProfileEditResult{}, err
	}
	toolsetSteps, err := prepareDocumentSteps(layout, loaded.Profile, ownToolsetKind, toolsetChanges)
	if err != nil {
		return ProfileEditResult{}, err
	}
	if err := checkOwnToolsetSteps(layout, toolsetSteps); err != nil {
		return ProfileEditResult{}, err
	}
	steps = append(append(steps, modelSteps...), toolsetSteps...)
	profileChanged := !bytes.Equal(candidate, current)
	if !profileChanged && len(steps) == 0 {
		result.Note = "nothing changed"
		return result, nil
	}
	if len(candidate) > maxInternalJSONFileBytes {
		return ProfileEditResult{}, &ClientError{Message: fmt.Sprintf("the new profile file is larger than %d bytes", maxInternalJSONFileBytes)}
	}
	if profileChanged {
		place := selfEditPlace{layout: layout, profile: loaded.Profile, cwd: loaded.WorkingDir}
		if result.ChangedKeys, err = checkSelfEditPolicy(level, current, candidate, place); err != nil {
			return ProfileEditResult{}, err
		}
	}
	// The trial load: the whole load of the session with this profile selected, reading the
	// candidate in place of the file and the changed documents in place of theirs; nothing is
	// written before it passes (S4, 3b D4).
	overlay := newDocumentOverlay(steps)
	trialLocation := location
	trialLocation.documents = overlay
	trialScans := newTrialScans(path, candidate)
	trialScans.overlayOwnFiles(loaded.Profile, steps)
	trial, err := loadLayoutSessionSettings(trialLocation, layout, loaded.Profile, "", trialScans)
	if err == nil {
		err = judgeTrialModels(layout, trialScans, loaded, trial, steps)
	}
	if err == nil {
		err = judgeTrialToolsets(layout, location.Root, trialScans, loaded.Profile, steps)
	}
	if err != nil {
		return ProfileEditResult{}, &ClientError{Message: "the change does not load, so it was not made: " + err.Error()}
	}
	if document := overlay.readOutside(trial); document != "" {
		return ProfileEditResult{}, &ClientError{Message: fmt.Sprintf("%s is also read by a statecontext trigger, a sub-agent or project_instructions, which the trial load does not judge with the change; it was not made (change that document by hand)", document)}
	}
	newRevision := CatalogETag(candidate)
	entry := ProfileHistoryEntry{Version: profileHistoryVersion, Time: time.Now().UTC().Format(time.RFC3339Nano), Action: request.Action, Profile: loaded.Profile, Audit: request.Audit, SelfEdit: level,
		OldRevision: revision, NewRevision: newRevision, ChangedKeys: result.ChangedKeys, RevertedTo: result.RevertedTo}
	if profileChanged {
		entry.Previous = string(current)
	}
	for _, step := range steps {
		listed := step.record
		listed.Previous = nil
		switch step.kind {
		case ownModelKind:
			entry.Models = append(entry.Models, step.record)
			result.Models = append(result.Models, listed)
			continue
		case ownToolsetKind:
			entry.Toolsets = append(entry.Toolsets, step.record)
			result.Toolsets = append(result.Toolsets, listed)
			continue
		}
		entry.Documents = append(entry.Documents, step.record)
		result.Documents = append(result.Documents, listed)
	}
	// The history entry is on disk before the change is published: if publishing fails, the
	// entry holds every file as it still is (S6, 3b D5).
	if result.HistoryID, err = writeHistoryEntry(layout.Workspace, loaded.Profile, entry); err != nil {
		return ProfileEditResult{}, fmt.Errorf("keep the profile history: %w", err)
	}
	if err := publishProfileEdit(layout.Workspace, loaded.Profile, steps, path, candidate, current, before, profileChanged); err != nil {
		return ProfileEditResult{}, fmt.Errorf("the change was not published (history entry %s): %w", result.HistoryID, err)
	}
	result.Changed, result.Revision = true, newRevision
	result.Note = "saved; the running run keeps the settings it started with, the next run uses the new files"
	return result, nil
}

// ReadProfileHistory lists the history of the profile's own file, newest first, without the
// stored files; at most limit entries (0: all). A non-empty before is a history entry id: only
// entries strictly older than it are listed.
func ReadProfileHistory(location Location, profile string, limit int, before string) (ProfileHistory, error) {
	if location.Root.Layout == nil {
		return ProfileHistory{}, &ClientError{Message: "a profile has a history only in a session of a workspace"}
	}
	own := location.Root.Layout.ProfileOwnDir(profile)
	if own == "" {
		return ProfileHistory{}, &ClientError{Message: "the profile has no folder of its own"}
	}
	before = strings.TrimSpace(before)
	if before != "" && !profileHistoryName.MatchString(before+".json") {
		return ProfileHistory{}, &ClientError{Message: fmt.Sprintf("before %q is not a history entry id", before)}
	}
	history := ProfileHistory{Profile: profile, Folder: filepath.Join(own, profileHistoryFolder), Entries: []ProfileHistoryEntry{}}
	names, err := historyNames(location.Root.Layout.Workspace, profile, false)
	if err != nil || len(names) == 0 {
		return history, err
	}
	end := len(names)
	if before != "" {
		if first := slices.IndexFunc(names, func(name string) bool { return compareSequence(name, before+".json") >= 0 }); first >= 0 {
			end = first
		}
	}
	for index := end - 1; index >= 0; index-- {
		if limit > 0 && len(history.Entries) == limit {
			history.More = true
			break
		}
		entry, err := readHistoryEntry(location.Root.Layout.Workspace, profile, strings.TrimSuffix(names[index], ".json"))
		if err != nil {
			return ProfileHistory{}, err
		}
		entry.Previous = ""
		for index := range entry.Documents {
			entry.Documents[index].Previous = nil
		}
		for index := range entry.Models {
			entry.Models[index].Previous = nil
		}
		for index := range entry.Toolsets {
			entry.Toolsets[index].Previous = nil
		}
		history.Entries = append(history.Entries, entry)
	}
	return history, nil
}

// sameRevision compares a revision given by the caller with the file's, with or without the
// quotes of the entity tag. A wildcard is no revision: the caller must have read the file.
func sameRevision(given, revision string) bool {
	return strings.Trim(strings.TrimSpace(given), `"`) == strings.Trim(revision, `"`)
}

// editedProfileFile is the candidate of an edit: the whole new profile file, its keys in the
// order of the current file and then in the order given, indented like the current file.
func editedProfileFile(current []byte, contents json.RawMessage) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(contents, &fields); err != nil || fields == nil {
		return nil, &ClientError{Message: "contents must be the whole profile file as a JSON object"}
	}
	order, _ := orderedObjectKeys(current)
	given, err := orderedObjectKeys(contents)
	if err != nil {
		return nil, &ClientError{Message: "contents must be the whole profile file as a JSON object"}
	}
	for _, key := range given {
		if !slices.Contains(order, key) {
			order = append(order, key)
		}
	}
	return renderProfileFile(current, fields, order)
}

// profilePatch is a validated shallow patch of a profile file: the keys to set with their values,
// in the order given, and the keys to remove.
type profilePatch struct {
	setOrder []string
	set      map[string]json.RawMessage
	unset    []string
}

func (patch profilePatch) empty() bool { return len(patch.set) == 0 && len(patch.unset) == 0 }

// parseProfilePatch checks the shape of the request's Set and Unset: Set is a JSON object, no
// key is both set and unset, and neither comes with Contents.
func parseProfilePatch(request ProfileEditRequest) (profilePatch, error) {
	patch := profilePatch{unset: request.Unset}
	if len(request.Set) > 0 {
		if err := json.Unmarshal(request.Set, &patch.set); err != nil || patch.set == nil {
			return profilePatch{}, &ClientError{Message: "set must be a JSON object of top-level profile keys"}
		}
		var err error
		if patch.setOrder, err = orderedObjectKeys(request.Set); err != nil {
			return profilePatch{}, &ClientError{Message: "set must be a JSON object of top-level profile keys"}
		}
	}
	if patch.empty() {
		return patch, nil
	}
	if len(request.Contents) > 0 {
		return profilePatch{}, &ClientError{Message: "give contents or set and unset, not both"}
	}
	for _, key := range patch.unset {
		if _, both := patch.set[key]; both {
			return profilePatch{}, &ClientError{Message: fmt.Sprintf("key %q is in both set and unset", key)}
		}
	}
	return patch, nil
}

// patchedProfileFile applies patch to the current profile file: kept keys stay in the current
// order, set keys replace their values in place (a value is replaced whole, never merged), unset
// keys are removed and new set keys follow in the order given; indented like the current file.
func patchedProfileFile(current []byte, patch profilePatch) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(current, &fields); err != nil || fields == nil {
		return nil, &ClientError{Message: "the current profile file is not a JSON object"}
	}
	order, err := orderedObjectKeys(current)
	if err != nil {
		return nil, &ClientError{Message: "the current profile file is not a JSON object"}
	}
	changed := false
	for _, key := range patch.unset {
		if _, exists := fields[key]; exists {
			delete(fields, key)
			changed = true
		}
	}
	for _, key := range patch.setOrder {
		if old, exists := fields[key]; !exists || !sameJSONValue(old, patch.set[key]) {
			changed = true
		}
		fields[key] = patch.set[key]
		if !slices.Contains(order, key) {
			order = append(order, key)
		}
	}
	if !changed {
		// Nothing differs: the file stays byte for byte as it is, so the edit is a no-op.
		return current, nil
	}
	return renderProfileFile(current, fields, order)
}

// sameJSONValue reports whether two JSON values are the same apart from white space.
func sameJSONValue(a, b json.RawMessage) bool {
	var first, second bytes.Buffer
	if json.Compact(&first, a) != nil || json.Compact(&second, b) != nil {
		return false
	}
	return bytes.Equal(first.Bytes(), second.Bytes())
}

// renderProfileFile writes fields in the given key order, indented like the current file.
func renderProfileFile(current []byte, fields map[string]json.RawMessage, order []string) ([]byte, error) {
	compact, err := marshalOrderedObject(fields, order)
	if err != nil {
		return nil, &ClientError{Message: err.Error()}
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", indentOf(current)); err != nil {
		return nil, &ClientError{Message: err.Error()}
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// historyFolder is the history folder of the profile, made or checked by ownFolder.
func historyFolder(workspace, profile string, create bool) (string, error) {
	return ownFolder(workspace, profile, []string{profileHistoryFolder}, create)
}

// ownFolder checks, and with create makes (mode 0700), each folder from the real W/.jad down
// to W/.jad/profile-own/<category>/<name>/<folders...>, refusing a link or a file on the way: a
// link planted there could send the history or a document elsewhere. It returns the folder, or
// "" when it does not exist and create is false.
func ownFolder(workspace, profile string, folders []string, create bool) (string, error) {
	jad := filepath.Join(workspace, ".jad")
	current, err := filepath.EvalSymlinks(jad)
	if err != nil {
		return "", fmt.Errorf("the workspace folder %s: %w", jad, err)
	}
	category, name, found := strings.Cut(profile, "/")
	if !found || !filepath.IsLocal(category) || !filepath.IsLocal(name) || strings.Contains(name, "/") {
		return "", fmt.Errorf("%s is not a <category>/<name> profile", profile)
	}
	for _, part := range append([]string{profileOwnFolder, category, name}, folders...) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			if !create {
				return "", nil
			}
			if err := os.Mkdir(current, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return "", err
			}
			if info, err = os.Lstat(current); err != nil {
				return "", err
			}
		} else if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("%s is a link or not a folder; nothing of the profile's own is kept there", current)
		}
	}
	return current, nil
}

// historyNames are the history entry files of the profile, oldest first.
func historyNames(workspace, profile string, create bool) ([]string, error) {
	dir, err := historyFolder(workspace, profile, create)
	if err != nil || dir == "" {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if profileHistoryName.MatchString(entry.Name()) && entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	slices.SortFunc(names, func(a, b string) int { return compareSequence(a, b) })
	return names, nil
}

// compareSequence orders history file names by their sequence number.
func compareSequence(a, b string) int {
	first, _ := strconv.ParseUint(profileHistoryName.FindStringSubmatch(a)[1], 10, 64)
	second, _ := strconv.ParseUint(profileHistoryName.FindStringSubmatch(b)[1], 10, 64)
	switch {
	case first < second:
		return -1
	case first > second:
		return 1
	}
	return strings.Compare(a, b)
}

// writeHistoryEntry stores entry as the next history file of the profile (made new in the 0700
// history folder, synced with its folder) and returns its id.
func writeHistoryEntry(workspace, profile string, entry ProfileHistoryEntry) (string, error) {
	names, err := historyNames(workspace, profile, true)
	if err != nil {
		return "", err
	}
	dir, err := historyFolder(workspace, profile, false)
	if err != nil {
		return "", err
	}
	next := uint64(1)
	if len(names) > 0 {
		last, _ := strconv.ParseUint(profileHistoryName.FindStringSubmatch(names[len(names)-1])[1], 10, 64)
		next = last + 1
	}
	sum := strings.Trim(entry.OldRevision, `"`)
	if len(sum) < 12 || !isHex(sum[:12]) {
		return "", errors.New("the revision is not a hash")
	}
	entry.ID = fmt.Sprintf("%06d-%s", next, sum[:12])
	encoded, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return "", err
	}
	if len(encoded) >= maxHistoryEntryBytes {
		return "", &ClientError{Message: fmt.Sprintf("the history entry of this change would be larger than %d bytes, too large to read back for a revert; split the change", maxHistoryEntryBytes)}
	}
	if err := createFileExclusive(filepath.Join(dir, entry.ID+".json"), append(encoded, '\n'), true); err != nil {
		return "", err
	}
	if err := syncDirectory(dir); err != nil {
		return "", err
	}
	return entry.ID, nil
}

// readHistoryEntry reads the history entry id of the profile: a regular file of its history
// folder, whose stored file is valid JSON.
func readHistoryEntry(workspace, profile, id string) (ProfileHistoryEntry, error) {
	id = strings.TrimSpace(id)
	if !profileHistoryName.MatchString(id + ".json") {
		return ProfileHistoryEntry{}, &ClientError{Message: fmt.Sprintf("history_id %q is not a history entry id; the history action lists them", id)}
	}
	dir, err := historyFolder(workspace, profile, false)
	if err != nil {
		return ProfileHistoryEntry{}, err
	}
	if dir == "" {
		return ProfileHistoryEntry{}, &ClientError{Message: "the profile has no history yet"}
	}
	path := filepath.Join(dir, id+".json")
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ProfileHistoryEntry{}, &ClientError{Message: fmt.Sprintf("history entry %s does not exist", id)}
	}
	if err != nil || !info.Mode().IsRegular() {
		return ProfileHistoryEntry{}, fmt.Errorf("history entry %s is not a regular file", id)
	}
	contents, err := readRegularFile(path, maxHistoryEntryBytes)
	if err != nil {
		return ProfileHistoryEntry{}, err
	}
	var entry ProfileHistoryEntry
	if err := json.Unmarshal(contents, &entry); err != nil || entry.ID != id || !entry.complete() {
		return ProfileHistoryEntry{}, fmt.Errorf("history entry %s is damaged", id)
	}
	return entry, nil
}

// maxHistoryEntryBytes caps a history entry: the stored profile file is a JSON string inside
// it and documents are base64, so an entry may be larger than the files it holds.
const maxHistoryEntryBytes = 8 * maxInternalJSONFileBytes

// complete reports whether an entry holds what a revert needs: the profile file as it was
// (always in a 3a entry, a valid JSON file), or, from version 2, the own files it touched
// (documents; from version 3 own models, from version 4 own toolsets too).
func (e ProfileHistoryEntry) complete() bool {
	if e.Previous == "" {
		return e.Version >= profileHistoryFilesVersion && len(e.Documents)+len(e.Models)+len(e.Toolsets) > 0
	}
	return json.Valid([]byte(e.Previous))
}

// syncDirectory makes a rename or a new file in dir durable.
func syncDirectory(dir string) error {
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := folder.Sync()
	closeErr := folder.Close()
	return errors.Join(syncErr, closeErr)
}

func isHex(value string) bool {
	_, err := hex.DecodeString(value)
	return err == nil
}
