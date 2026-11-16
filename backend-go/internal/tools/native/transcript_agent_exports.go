package native

import (
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// NewAgentTranscriptTool constructs the shared transcript tool (the extension tool's implementation) with the agent output (a JSON head line
// and a raw body, see agentTranscriptOutput) for the exec helper CLI. It never reads a remote
// and ignores the host's output rules: the caller supplies the files it may read. profiles and
// runs may be nil.
func NewAgentTranscriptTool(settings sessionfs.NativeTranscriptSettings, own TranscriptFiles, profiles TranscriptProfiles, runs *SubagentManager) (tools.Tool, error) {
	return newAgentTranscriptTool(settings, own, profiles, runs)
}

// NewAgentTranscriptsTool is NewAgentTranscriptTool for the transcripts tool. An empty path lists
// the caller's own sub-agent runs instead of the profiles (see agentTranscriptsOutput).
func NewAgentTranscriptsTool(settings sessionfs.NativeTranscriptsSettings, own TranscriptFiles, profiles TranscriptProfiles, sessions TranscriptSessions, runs *SubagentManager) (tools.Tool, error) {
	return newAgentTranscriptsTool(settings, own, profiles, sessions, runs)
}

// NewManifestSubagentManager returns a manager that holds the runs whose manifests are in the
// sub-agent storage directory, as the manifests record them, and nothing else. It only reads:
// it never writes or removes a manifest, marks a run lost or trims a run, so a process that
// is not the server can use it to find a run's transcript. An empty directory gives an empty
// manager.
func NewManifestSubagentManager(storageDir string) *SubagentManager {
	manager := NewSubagentManager()
	if storageDir == "" {
		return manager
	}
	for _, manifest := range newSubagentStore(storageDir, nil).load() {
		manager.runs[manifest.ID] = restoredSubagentRun(manifest, nil)
	}
	return manager
}

// TranscriptCursorTarget is the transcript selector (the path input) and the source a
// transcript cursor was made for; ok is false when text is not a cursor of this tool.
func TranscriptCursorTarget(text string) (selector, source string, ok bool) {
	cursor, ok := decodeTranscriptCursor(text)
	return cursor.Selector, cursor.Source, ok
}

// TranscriptsCursorPath is the path input a transcripts cursor continues; ok is false when text
// is not a cursor of this tool.
func TranscriptsCursorPath(text string) (path string, ok bool) {
	cursor, ok := decodeTranscriptsCursor(text)
	return cursor.Level, ok
}
