package native

import (
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// NewAgentProfileTranscriptTool constructs profile_transcript for the exec helper CLI: the caller
// supplies the files it may read, and a remote profile is refused. profiles may be nil.
func NewAgentProfileTranscriptTool(settings sessionfs.ExtensionProfileTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles) (tools.Tool, error) {
	return newProfileTranscriptTool(settings, own, profiles, remoteReader{}, true)
}

// ProfileTranscriptCursorTarget is the profile and the source a profile_transcript cursor was made
// for; ok is false when text is not a cursor of this tool.
func ProfileTranscriptCursorTarget(text string) (profile, source string, ok bool) {
	cursor, ok := decodeProfileTranscriptCursor(text)
	return cursor.Profile, cursor.Source, ok
}

// ProfileTranscriptCursorSubagent is the sub-agent run a profile_transcript cursor was made for
// (empty for a profile's own transcript); ok is false when text is not a cursor of this tool.
func ProfileTranscriptCursorSubagent(text string) (subagent string, ok bool) {
	cursor, ok := decodeProfileTranscriptCursor(text)
	return cursor.Subagent, ok
}
