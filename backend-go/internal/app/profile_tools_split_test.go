package app

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// splitProfileIDs are the shown/hidden keys (source:id) of the three tools "profile" was split into.
const splitProfileIDs = "extension:extension.profile_action,extension:extension.profile_edit,extension:extension.profile_info"

// requireNoProfileTool fails when a request's tools hold one of the three extension profile tools.
func requireNoProfileTool(t *testing.T, who string, tools []string) {
	t.Helper()
	for _, name := range tools {
		if strings.HasPrefix(name, "profile_") && name != "profile_message" {
			t.Errorf("%s tools = %v, want none of profile_info, profile_action, profile_edit", who, tools)
			return
		}
	}
}

// A profile's tools.deny that still names "profile" (the native tool that was split) hides all three
// extension profile tools from the profile's model, and from its sub-agent through the session deny
// the child gets and the run's deny ceiling; the deny entry counts as registered while one of them is.
func TestProfileDenyOfTheSplitProfileNameHidesTheThreeTools(t *testing.T) {
	f := buildSubagentFixtureWithMCP(t, map[string]any{
		"model": "child.json", "description": "Reads files.", "__profile_tools": true,
		"__session": profileSession(map[string]any{"deny": []string{"profile"}}),
	}, false, nil, &mcpFixture{calls: &atomic.Int32{}})
	shown, hidden := f.shownAndHidden(t)
	if got := strings.Join(hidden, ","); got != splitProfileIDs {
		t.Fatalf("hidden = %q, want %q", got, splitProfileIDs)
	}
	if got := strings.Join(shown, ","); strings.Contains(got, "profile_") {
		t.Fatalf("shown = %q, want no profile tool", got)
	}
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	parent := f.provider.forModel("parent-model")
	child := f.provider.forModel("child-model")
	if len(parent) == 0 || len(child) == 0 {
		t.Fatalf("requests: parent %d, child %d", len(parent), len(child))
	}
	requireNoProfileTool(t, "parent", parent[0].Tools)
	requireNoProfileTool(t, "child", child[0].Tools)
}

// An agent's own deny that names "profile" takes the three tools from its child only: the parent,
// which denies nothing, keeps them.
func TestAgentDenyOfTheSplitProfileNameHidesTheThreeToolsFromTheChild(t *testing.T) {
	f := buildSubagentFixtureWithMCP(t, map[string]any{
		"model": "child.json", "description": "Reads files.", "__profile_tools": true,
		"tools": map[string]any{"deny": []string{"profile"}},
	}, false, nil, &mcpFixture{calls: &atomic.Int32{}})
	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	parent := f.provider.forModel("parent-model")
	child := f.provider.forModel("child-model")
	if len(parent) == 0 || len(child) == 0 {
		t.Fatalf("requests: parent %d, child %d", len(parent), len(child))
	}
	for _, name := range []string{"profile_info", "profile_action", "profile_edit"} {
		if !strings.Contains(","+strings.Join(parent[0].Tools, ",")+",", ","+name+",") {
			t.Errorf("parent tools = %v, want %s", parent[0].Tools, name)
		}
	}
	requireNoProfileTool(t, "child", child[0].Tools)
}

// A profile whose tools.allow still names "profile" fails the load with the split, rather than
// granting the three tools through the deny alias.
func TestProfileAllowOfTheSplitProfileNameFailsTheLoad(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{
		"model": "child.json", "description": "Reads files.", "__profile_tools": true,
		"__session": profileSession(map[string]any{"allow": []string{"subagent", "profile"}}),
	})
	status, body := f.sessionTools(t)
	if want := `"profile" was split into profile_info, profile_action and profile_edit; name the ones you mean`; status == http.StatusOK || !strings.Contains(errorText([]byte(body)), want) {
		t.Fatalf("tools route: status %d, body %s; want the split refusal", status, body)
	}
}

// A deny entry "profile" counts as registered only while one of the three tools is: with none of
// them configured it names nothing, which is a configuration error like any other deny entry.
func TestProfileDenyOfTheSplitProfileNameNeedsOneOfTheThreeTools(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{
		"model": "child.json", "description": "Reads files.",
		"__session": profileSession(map[string]any{"deny": []string{"profile"}}),
	})
	status, body := f.sessionTools(t)
	if want := `tools.deny lists "profile", which is not a registered tool`; status != http.StatusUnprocessableEntity || !strings.Contains(errorText([]byte(body)), want) {
		t.Fatalf("tools route: status %d, body %s; want %q", status, body, want)
	}
}
