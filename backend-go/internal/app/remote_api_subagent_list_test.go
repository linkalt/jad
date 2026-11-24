package app

import (
	"fmt"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
)

// The list route answers with the target profile's own subagent tool list, and the refusals
// match the start route's: outside the token's globs 403, unknown session or profile 404, a bad
// query 400, access that is not open 403.
func TestRemoteAPISubagentListServesTheTargetProfilesList(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(
		tokenRow("peer", remoteTestSecret, fullGrant),
		tokenRow("narrow", "narrow_0123456789abcdef0123456789abcdef", `"profiles":["demo/other/*"],"actions":["subagent"]`),
		tokenRow("noaction", "noaction_0123456789abcdef0123456789abcd", `"profiles":["*/*/*"],"actions":["message"]`)))
	status, body := server.call(t, "GET", remoteapi.Prefix+"/subagents?session=demo&profile=dev/coder", remoteTestSecret, nil)
	if status != 200 || !strings.Contains(fmt.Sprint(body["output"]), "explore") || !strings.Contains(fmt.Sprint(body["output"]), "Finds facts.") {
		t.Fatalf("list: %d %v", status, body)
	}
	for name, c := range map[string]struct {
		secret, query string
		want          int
	}{
		"outside the globs":  {"narrow_0123456789abcdef0123456789abcdef", "session=demo&profile=dev/coder", 403},
		"no subagent action": {"noaction_0123456789abcdef0123456789abcd", "session=demo&profile=dev/coder", 403},
		"extra key":          {remoteTestSecret, "session=demo&profile=dev/coder&agent=explore", 400},
		"profile malformed":  {remoteTestSecret, "session=demo&profile=coder", 400},
		"no profile":         {remoteTestSecret, "session=demo", 400},
		"unknown session":    {remoteTestSecret, "session=ghost&profile=dev/coder", 404},
		"unknown profile":    {remoteTestSecret, "session=demo&profile=dev/ghost", 404},
	} {
		if status, body := server.call(t, "GET", remoteapi.Prefix+"/subagents?"+c.query, c.secret, nil); status != c.want {
			t.Fatalf("%s: %d %v, want %d", name, status, body, c.want)
		}
	}
	setSessionsAccess(t, server.config.Roots, sessionfs.AccessLocal)
	if status, body := server.call(t, "GET", remoteapi.Prefix+"/subagents?session=demo&profile=dev/coder", remoteTestSecret, nil); status != 403 {
		t.Fatalf("access not open: %d %v", status, body)
	}
}
