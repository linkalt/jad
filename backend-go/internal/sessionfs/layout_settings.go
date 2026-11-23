package sessionfs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReadLayoutProfileInfo returns the profiles a catalog-layout session offers and its
// active profile, both as <category>/<name> IDs.
func ReadLayoutProfileInfo(location Location) (ProfileInfo, error) {
	layout := *location.Root.Layout
	session, err := readLayoutSession(location)
	if err != nil {
		return ProfileInfo{}, err
	}
	// The same verdicts as the session load, so the profiles named here and the default are
	// the ones a load offers.
	judged, err := judgeScope(layout, location, session, location.SettingFile(), nil)
	if err != nil {
		return ProfileInfo{}, err
	}
	sessionAccess, profileAccess, err := layout.effectiveAccess(session, location.SettingFile(), judged)
	if err != nil {
		return ProfileInfo{}, err
	}
	return ProfileInfo{ActiveProfile: session.defaultProfile(judged.usable), Profiles: judged.usable.IDs(), SessionAccess: sessionAccess, ProfileAccess: profileAccess}, nil
}

// effectiveAccess is the access of the session itself and of each usable profile of judged, by ID.
// checkAccess ran in readLayoutSession and judgeScope left out a profile whose access is invalid,
// so these reads cannot fail; the error is returned all the same.
func (l Layout) effectiveAccess(session layoutSessionFile, sessionPath string, judged scopeJudgement) (ResolvedAccess, map[string]ResolvedAccess, error) {
	sessionLevel, err := readAccessLevel(session.Access, sessionPath+": "+accessKey)
	if err != nil {
		return ResolvedAccess{}, nil, err
	}
	usable := judged.usable.IDs()
	profiles := make(map[string]ResolvedAccess, len(usable))
	for _, id := range usable {
		profileLevel, err := readAccessLevel(judged.verdicts[id].file.Access, id+": "+accessKey)
		if err != nil {
			return ResolvedAccess{}, nil, err
		}
		profiles[id] = EffectiveAccess(l.GlobalAccess, l.Access, sessionLevel, profileLevel)
	}
	return EffectiveAccess(l.GlobalAccess, l.Access, sessionLevel, ""), profiles, nil
}

func readLayoutSession(location Location) (layoutSessionFile, error) {
	var session layoutSessionFile
	if err := readLayoutFile(location.SettingFile(), &session); err != nil {
		return layoutSessionFile{}, err
	}
	if err := session.refuseModelDefaults(location.SettingFile()); err != nil {
		return layoutSessionFile{}, err
	}
	if err := session.checkAccess(location.SettingFile()); err != nil {
		return layoutSessionFile{}, err
	}
	return session, nil
}

// ConflictError reports that a file changed between the read and the write of an update,
// so the update was not made. The client may read again and retry.
type ConflictError struct {
	Message string
}

func (e *ConflictError) Error() string { return e.Message }

// SetLayoutModelDefault makes model the model_default of the profile's own file, so the
// choice holds for every session that uses the profile. The file is rewritten with its key
// order and indentation kept. When the file changes between the read and the write, nothing
// is written and a ConflictError is returned.
func SetLayoutModelDefault(location Location, profile, model string, durability string) (ModelDefaultUpdate, error) {
	return SetLayoutModelDefaultIfMatch(location, profile, model, durability, "")
}

// SetLayoutModelDefaultIfMatch is SetLayoutModelDefault that first checks ifMatch, when set,
// against the profile file's entity tag (CatalogETag): a file that changed since the client
// read it is a CatalogPreconditionFailed error and is not written.
func SetLayoutModelDefaultIfMatch(location Location, profile, model, durability, ifMatch string) (ModelDefaultUpdate, error) {
	layout := *location.Root.Layout
	sessionPath := location.SettingFile()
	model = strings.TrimSpace(model)
	if model == "" {
		return ModelDefaultUpdate{}, &ClientError{Message: "model_default must be a non-empty string"}
	}
	id, effort, err := SplitModelEffort(model)
	if err != nil {
		return ModelDefaultUpdate{}, err
	}
	session, err := readLayoutSession(location)
	if err != nil {
		return ModelDefaultUpdate{}, err
	}
	judged, err := judgeScope(layout, location, session, sessionPath, nil)
	if err != nil {
		return ModelDefaultUpdate{}, err
	}
	profiles := judged.usable
	entry, found := judged.all.Get(profile)
	if !found {
		return ModelDefaultUpdate{}, &ClientError{Message: fmt.Sprintf("profile '%s' is not available to this session", profile)}
	}
	if verdict := judged.verdicts[profile]; verdict.err != nil {
		return ModelDefaultUpdate{}, configError("%s: profile %s cannot be used: %v", sessionPath, profile, verdict.err)
	}
	// The writers of a profile file share one lock (a profile's own edit included).
	unlock, err := lockProfileFile(entry.Path)
	if err != nil {
		return ModelDefaultUpdate{}, err
	}
	defer unlock()
	before, err := os.Stat(entry.Path)
	if err != nil {
		return ModelDefaultUpdate{}, configError("%s: could not be read: %v", entry.Path, err)
	}
	contents, err := readRegularFile(entry.Path, maxInternalJSONFileBytes)
	if err != nil {
		return ModelDefaultUpdate{}, configError("%s: could not be read: %v", entry.Path, err)
	}
	if ifMatch != "" && !IfMatchSatisfied(ifMatch, CatalogETag(contents)) {
		return ModelDefaultUpdate{}, &CatalogError{Kind: CatalogPreconditionFailed, Message: fmt.Sprintf("profile %q changed since it was read; read it again", profile)}
	}
	var file layoutProfileFile
	if err := readLayoutFile(entry.Path, &file); err != nil {
		return ModelDefaultUpdate{}, err
	}
	// The profile's catalog: the shared models and its own (phase 3c).
	own, err := layout.profileModels(nil, profile)
	if err != nil {
		return ModelDefaultUpdate{}, configError("%s: %v", entry.Path, err)
	}
	models, err := own.catalog.Narrow(file.Models)
	if err != nil {
		return ModelDefaultUpdate{}, configError("%s: models: %v", entry.Path, err)
	}
	modelEntry, offered := models.Get(id)
	if !offered {
		return ModelDefaultUpdate{}, &ClientError{Message: fmt.Sprintf("model '%s' is not offered by profile '%s'", id, profile)}
	}
	if err := own.effort(modelEntry.Path, effort); err != nil {
		return ModelDefaultUpdate{}, err
	}
	update := ModelDefaultUpdate{ActiveProfile: profile, Profiles: profiles.IDs(), ModelDefault: model, Changed: file.ModelDefault != model, ETag: CatalogETag(contents)}
	if !update.Changed {
		return update, nil
	}
	rewritten, err := withModelDefault(contents, model)
	if err != nil {
		return ModelDefaultUpdate{}, configError("%s: %v", entry.Path, err)
	}
	if err := writeFileIfUnchanged(entry.Path, rewritten, before, durability == "strict"); err != nil {
		return ModelDefaultUpdate{}, err
	}
	update.ETag = CatalogETag(rewritten)
	return update, nil
}

// withModelDefault returns the profile file with model_default set, keeping the order of
// the other keys and the file's indentation. A new key goes after models, else last.
func withModelDefault(contents []byte, model string) ([]byte, error) {
	keys, err := orderedObjectKeys(contents)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(contents, &fields); err != nil {
		return nil, err
	}
	if fields["model_default"], err = json.Marshal(model); err != nil {
		return nil, err
	}
	if !containsString(keys, "model_default") {
		at := len(keys)
		for index, key := range keys {
			if key == "models" {
				at = index + 1
			}
		}
		keys = append(keys[:at], append([]string{"model_default"}, keys[at:]...)...)
	}
	compact, err := marshalOrderedObject(fields, keys)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", indentOf(contents)); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// indentOf is the indentation of the first indented line, two spaces when there is none.
func indentOf(contents []byte) string {
	for _, line := range strings.Split(string(contents), "\n")[1:] {
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed != "" && len(trimmed) < len(line) {
			return line[:len(line)-len(trimmed)]
		}
	}
	return "  "
}

// writeFileIfUnchanged replaces path with data through a temporary file and a rename, keeping
// the file's mode, but only when its size and modification time still equal before.
func writeFileIfUnchanged(path string, data []byte, before os.FileInfo, syncWrite bool) (result error) {
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	temporaryPath := file.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Chmod(before.Mode().Perm()); err != nil {
		_ = file.Close()
		return err
	}
	if syncWrite {
		if err := file.Sync(); err != nil {
			_ = file.Close()
			return err
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	now, err := os.Stat(path)
	if err != nil || now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()) {
		return &ConflictError{Message: fmt.Sprintf("%s changed while it was being updated; read it again and retry", path)}
	}
	return os.Rename(temporaryPath, path)
}
