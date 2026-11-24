package sessionfs

import (
	"path/filepath"
	"testing"
)

// A session of the workspace layout hands its subagent tool the caller it writes the addresses of
// the tool's profile argument as, with no profile_message section needed.
func TestWorkspaceSessionKnowsTheCallerOfItsSubagent(t *testing.T) {
	f, _ := twoMessageWorkspaces(t, true, true, `{}`, `{}`)
	wsPut(t, filepath.Join(f.global, "tools", "coding", "delegate.json"), `{"native":{"async":{},"subagent":{"agents":{"explore":{}}}},"mcp":{}}`)
	a := filepath.Join(f.base, "a")
	wsPut(t, filepath.Join(a, ".jad", "profiles", "dev", "coder.json"), `{"models":["openai/default"],"model_default":"openai/default","toolset":"coding/delegate"}`)
	session, err := wsSession(t, wsMustLoad(t, f, a), "a:s1", "")
	if err != nil {
		t.Fatal(err)
	}
	if session.NativeSubagent == nil || session.NativeProfileMessage != nil {
		t.Fatalf("subagent %v, profile_message %v", session.NativeSubagent, session.NativeProfileMessage)
	}
	if got := session.NativeSubagent.Caller; got != (MessageCaller{Workspace: "a", Session: "s1", Profile: "dev/coder"}) {
		t.Fatalf("caller = %+v", got)
	}
}
