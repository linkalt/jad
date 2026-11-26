package sessionfs

import (
	"errors"
	"os"
)

// errWorkspaceSessionNotFound is what a tool gets for a session outside its workspace and for
// one that does not exist: the same error, so the answer does not tell that a session of
// another workspace exists (design Q6).
var errWorkspaceSessionNotFound = &ResolveError{Kind: ResolveSessionNotFound, Message: "session not found"}

// ResolveFrom resolves reference as a tool of the session caller sees it (transcript,
// transcripts, profile, profile_message and the sub-agent runs they reach). In the workspace
// layout only the caller's own workspace is visible: an unqualified ID is looked up there, a
// session of another workspace (even named <workspace>:<id>) and a session that does not
// exist are both "session not found".
func ResolveFrom(roots []Root, caller, reference string) (Location, error) {
	from, err := Resolve(roots, caller)
	if err != nil {
		return Location{}, errWorkspaceSessionNotFound
	}
	rootID, sessionID, qualified, err := parseReference(reference)
	if err != nil {
		return Location{}, err
	}
	if qualified && rootID != from.Root.ID {
		return Location{}, errWorkspaceSessionNotFound
	}
	location := makeLocation(from.Root, sessionID, len(roots))
	info, err := os.Stat(location.File)
	if err != nil || !info.Mode().IsRegular() {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Location{}, err
		}
		return Location{}, errWorkspaceSessionNotFound
	}
	return location, nil
}

// VisibleFrom keeps the session references (as ListSessionFiles gives them) a tool of the
// session caller may see: those of its own workspace.
func VisibleFrom(roots []Root, caller string, references []string) []string {
	from, err := Resolve(roots, caller)
	if err != nil {
		return nil
	}
	kept := references[:0:0]
	for _, reference := range references {
		if location, err := Resolve(roots, reference); err == nil && location.Root.ID == from.Root.ID {
			kept = append(kept, reference)
		}
	}
	return kept
}

// ResolveMessageTarget resolves the session a profile_message of the session caller addresses,
// and says whether it is in another workspace. It is ResolveFrom except that a session written
// <workspace>:<session> of another workspace is reached when both workspaces are listed in
// global.json (design §30): listing is the only opt-in, and there is no consent of the target
// beyond it. A workspace that is not listed, one that is not served and a session that does not
// exist all give the same error, so the answer does not tell them apart. The profile tools (profile_message, profile_info, profile_action, profile_transcript, profile_list) call this; ResolveFrom is what a tool resolves a session of its own workspace with.
func ResolveMessageTarget(roots []Root, caller, reference string) (Location, bool, error) {
	from, err := Resolve(roots, caller)
	if err != nil {
		return Location{}, false, errWorkspaceSessionNotFound
	}
	rootID, sessionID, qualified, err := parseReference(reference)
	if err != nil {
		return Location{}, false, err
	}
	if !qualified || rootID == from.Root.ID {
		location, err := ResolveFrom(roots, caller, reference)
		return location, false, err
	}
	for _, root := range roots {
		if root.ID != rootID {
			continue
		}
		if root.Layout == nil || !root.Layout.Listed || from.Root.Layout == nil || !from.Root.Layout.Listed {
			break
		}
		location := makeLocation(root, sessionID, len(roots))
		info, err := os.Stat(location.File)
		if err != nil || !info.Mode().IsRegular() {
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return Location{}, false, err
			}
			break
		}
		return location, true, nil
	}
	return Location{}, false, errWorkspaceSessionNotFound
}
