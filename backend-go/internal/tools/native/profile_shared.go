package native

import (
	"context"
	"fmt"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// What the native profile tool and the extension profile tools share.

// ProfileActions is the port the profile tools (native.profile, and the extension tools profile_info,
// profile_action and profile_edit) use to read and change profiles. The resolver implements it: info reads the profile's latest usage, compact and reset go through the same
// maintenance the HTTP routes use. ownerKey is the session key of the calling run, so the
// session is looked up as the caller sees it (in the workspace layout, only in its workspace).
type ProfileActions interface {
	// ProfileInfo returns the input tokens of the profile's last completed response, or nil
	// when no response has completed (or none carried usage).
	ProfileInfo(ctx context.Context, ownerKey, session, profile string) (*int64, error)
	// CompactProfile compacts the profile's transcript now.
	CompactProfile(ctx context.Context, ownerKey, session, profile string) error
	// ResetProfile resets the profile's transcript and history; it refuses while a run is active.
	ResetProfile(ctx context.Context, ownerKey, session, profile string) error
	// ProfileConfig describes the caller's own profile: the session and profile come from
	// ownerKey only, never from the model's input.
	ProfileConfig(ctx context.Context, ownerKey string, run sessionfs.ProfileRun) (sessionfs.ProfileConfig, error)
	// EditProfile edits or reverts the caller's own profile file (sessionfs.EditProfile); the
	// session and profile come from ownerKey only.
	EditProfile(ctx context.Context, ownerKey string, request sessionfs.ProfileEditRequest) (sessionfs.ProfileEditResult, error)
	// ProfileHistory lists the history of the caller's own profile file, newest first; a
	// non-empty before is a history entry id, and only older entries are listed.
	ProfileHistory(ctx context.Context, ownerKey string, limit int, before string) (sessionfs.ProfileHistory, error)
}

// profileNoUsage is what info prints when no response has completed.
const profileNoUsage = "no usage yet"

// parseProfilePath reads a profile path of the profile tools. An empty path is the caller's own profile.
func parseProfilePath(path string) (session, profile string, ok bool) {
	if path == "" {
		return "", "", true
	}
	kind, rest, found := strings.Cut(path, ":")
	if !found || rest == "" {
		return "", "", false
	}
	parts, ok := splitTranscriptName(rest)
	if !ok {
		return "", "", false
	}
	switch {
	case kind == "profile" && len(parts) == 2:
		return "", strings.Join(parts, "/"), true
	case kind == "profile" && len(parts) == 3:
		return parts[0], parts[1] + "/" + parts[2], true
	}
	return "", "", false
}

// ProfileInfoText is the one line that reports a profile's context tokens; the local tool and the
// remote API both print it, so they cannot differ.
func ProfileInfoText(profile string, tokens *int64) string {
	if tokens == nil {
		return "profile " + profile + " | context tokens: " + profileNoUsage
	}
	return fmt.Sprintf("profile %s | context tokens: %d", profile, *tokens)
}

// profileFilters reads the filters argument: each is matched case-insensitively against the
// profile name, a wildcard with * and ? or a substring otherwise.
func profileFilters(arguments map[string]any) []toolSmithFilter {
	var filters []toolSmithFilter
	given, _ := arguments["filters"].([]any)
	for _, item := range given {
		if text, ok := item.(string); ok {
			if text = strings.ToLower(strings.TrimSpace(text)); text != "" {
				filters = append(filters, newToolSmithFilter(text))
			}
		}
	}
	return filters
}
