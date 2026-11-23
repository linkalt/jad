package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"jad/backend-go/internal/catalog"
)

// access (docs/design_workspace_layout.md §30, T-071) is the level of reach a target allows: the
// workspace, the session or the profile a tool, or a remote caller, is trying to reach. The tool
// owns no such policy. Levels, from closed to open:
//
//	none      private: only the target itself
//	session   the other profiles of the same session
//	workspace any session and profile of the same workspace
//	local     any listed workspace of this JAD process (the default)
//	open      everyone, an authenticated remote caller included
//
// The nearest level wins: profile file, session file, workspace.json, global.json, then the
// default. A profile cannot change it itself (checkSelfEditPolicy).
const (
	AccessNone      = "none"
	AccessSession   = "session"
	AccessWorkspace = "workspace"
	AccessLocal     = "local"
	AccessOpen      = "open"
	// DefaultAccess keeps the local multi-profile workflows working and keeps a remote caller out
	// until a level opens the target.
	DefaultAccess = AccessLocal
)

// accessKey is the top-level key of global.json, workspace.json, a session file and a profile file.
const accessKey = "access"

const accessLevelList = "none, session, workspace, local, open"

// accessRank orders the levels from closed to open; -1 for anything else.
func accessRank(level string) int {
	switch level {
	case AccessNone:
		return 0
	case AccessSession:
		return 1
	case AccessWorkspace:
		return 2
	case AccessLocal:
		return 3
	case AccessOpen:
		return 4
	}
	return -1
}

// AccessBoundary is the line a caller crosses to reach a target; each needs a level of the target.
type AccessBoundary int

const (
	// AccessBoundarySelf is the same profile of the same session: always allowed.
	AccessBoundarySelf AccessBoundary = iota
	// AccessBoundarySession is another profile of the same session (needs session).
	AccessBoundarySession
	// AccessBoundaryWorkspace is another session of the same workspace (needs workspace).
	AccessBoundaryWorkspace
	// AccessBoundaryLocal is another workspace of this process (needs local).
	AccessBoundaryLocal
	// AccessBoundaryRemote is a caller from another JAD server (needs open).
	AccessBoundaryRemote
)

// BoundaryBetween says which boundary a caller crosses to reach a target. An empty caller
// workspace is a remote caller: the inbound API has no local workspace behind it. Whether the
// two workspaces are listed is the message policy's business, not the target's.
func BoundaryBetween(callerWorkspace, callerSession, callerProfile, targetWorkspace, targetSession, targetProfile string) AccessBoundary {
	switch {
	case callerWorkspace == "":
		return AccessBoundaryRemote
	case callerWorkspace != targetWorkspace:
		return AccessBoundaryLocal
	case callerSession != targetSession:
		return AccessBoundaryWorkspace
	case callerProfile != targetProfile:
		return AccessBoundarySession
	}
	return AccessBoundarySelf
}

// AccessAllows says whether a target at level may be reached across boundary. An unknown level
// allows nothing but the target itself.
func AccessAllows(level string, boundary AccessBoundary) bool {
	if boundary == AccessBoundarySelf {
		return true
	}
	// An unknown level has rank -1, below every boundary.
	return accessRank(level) >= int(boundary)
}

// ResolvedAccess is an effective level and the layer it came from: profile, session, workspace,
// global or default.
type ResolvedAccess struct {
	Level  string
	Source string
}

// Allows is AccessAllows on the resolved level.
func (a ResolvedAccess) Allows(boundary AccessBoundary) bool {
	return AccessAllows(a.Level, boundary)
}

// EffectiveAccess is the nearest level that is set, profile first. An empty level is not set.
func EffectiveAccess(globalLevel, workspaceLevel, sessionLevel, profileLevel string) ResolvedAccess {
	for _, layer := range []ResolvedAccess{{profileLevel, "profile"}, {sessionLevel, "session"}, {workspaceLevel, "workspace"}, {globalLevel, "global"}} {
		if layer.Level != "" {
			return layer
		}
	}
	return ResolvedAccess{DefaultAccess, "default"}
}

// readAccessLevel reads an access value: "" when absent (raw is nil), else exactly one of the
// levels. null, an empty string, another type and an unknown level are config errors.
func readAccessLevel(raw json.RawMessage, where string) (string, error) {
	if raw == nil {
		return "", nil
	}
	var level string
	if err := json.Unmarshal(raw, &level); err != nil || accessRank(level) < 0 {
		return "", configError("%s must be one of %s", where, accessLevelList)
	}
	return level, nil
}

// readSettingAccess reads access of a global.json or workspace.json.
func readSettingAccess(setting map[string]json.RawMessage, where string) (string, error) {
	return readAccessLevel(setting[accessKey], where+": "+accessKey)
}

// checkAccess validates the access of a session file.
func (s layoutSessionFile) checkAccess(path string) error {
	_, err := readAccessLevel(s.Access, path+": "+accessKey)
	return err
}

// ReadLayoutTargetAccess is the effective access of one target: the profile of the session at
// location, or the session itself when profileID is empty. It reads the session file and the one
// profile file, no scan and no model catalog. The target is not checked to exist as a usable
// profile: a profile file that is missing is an error, and callers decide what a target they may
// not see looks like.
func ReadLayoutTargetAccess(location Location, profileID string) (ResolvedAccess, error) {
	layout := location.Root.Layout
	if layout == nil || !location.UsesLayout() {
		return ResolvedAccess{}, configError("%s: access needs a session of a workspace", location.File)
	}
	session, err := readLayoutSession(location)
	if err != nil {
		return ResolvedAccess{}, err
	}
	sessionLevel, err := readAccessLevel(session.Access, location.File+": "+accessKey)
	if err != nil {
		return ResolvedAccess{}, err
	}
	profileLevel := ""
	if profileID != "" {
		if profileLevel, err = readProfileFileAccess(*layout, profileID); err != nil {
			return ResolvedAccess{}, err
		}
	}
	return EffectiveAccess(layout.GlobalAccess, layout.Access, sessionLevel, profileLevel), nil
}

// readProfileFileAccess reads access of <profiles>/<category>/<name>.json. The id is checked as a
// scan checks the names, so no separator, dot segment or glob reaches the path.
func readProfileFileAccess(layout Layout, profileID string) (string, error) {
	category, name, found := strings.Cut(profileID, "/")
	if !found || layout.Profiles == "" || catalog.ValidateIdentifier(category) != nil || catalog.ValidateIdentifier(name) != nil {
		return "", configError("%q is not a profile id (category/name)", profileID)
	}
	path := filepath.Join(layout.Profiles, category, name+".json")
	contents, err := readRegularFile(path, maxInternalJSONFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", configError("%s: profile file not found", path)
		}
		return "", configError("%s: could not be read: %v", path, err)
	}
	var file struct {
		Access json.RawMessage `json:"access"`
	}
	if err := json.Unmarshal(contents, &file); err != nil {
		return "", configError("%s: %v", path, err)
	}
	return readAccessLevel(file.Access, path+": "+accessKey)
}
