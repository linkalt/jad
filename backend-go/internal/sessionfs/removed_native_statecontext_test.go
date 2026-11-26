package sessionfs

import (
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// The statecontext selector of the task, records and subagent tools was removed with the
// feature. Wherever a tool's settings are read (the session's toolset, an agent's own
// toolset file, a profile's own toolset tuning), a stale member fails the load and is
// named, for every value it can have; the same setup without it loads.
var removedSelectorValues = map[string]string{
	"valid-looking selector": `[{"type":"task","limit":2}]`,
	"valid-looking object":   `{"statuses":["done"],"states":["running"],"limit":2,"mode":"summary"}`,
	"null":                   `null`,
	"empty object":           `{}`,
	"empty array":            `[]`,
}

func TestRemovedNativeSelectorIsRefusedInTheSessionAndAgentToolsets(t *testing.T) {
	for _, tool := range []string{"task", "records", "subagent"} {
		for _, agentToolset := range []bool{false, true} {
			if agentToolset && tool == "subagent" {
				continue
			}
			// session toolset: the tool's own settings
			sessionTool := func(member string) map[string]any {
				settings := map[string]any{}
				if tool == "subagent" {
					settings["agents"] = map[string]any{"a": map[string]any{}}
				}
				if member != "" {
					settings["statecontext"] = jsonValue(t, member)
				}
				nodes := map[string]any{"native": map[string]any{}}
				nodes[statecontextNamespace(tool)] = map[string]any{tool: settings}
				return map[string]any{"tools": nodes}
			}
			if _, err := loadSetting(t, sessionTool("")); err != nil {
				t.Fatalf("%s without the member: %v", tool, err)
			}
			for name, value := range removedSelectorValues {
				_, err := loadSetting(t, sessionTool(value))
				if err == nil || !strings.Contains(err.Error(), "tools."+statecontextNamespace(tool)+"."+tool+".statecontext") {
					t.Errorf("session toolset, %s, %s: error = %v, want a refusal naming tools.%s.%s.statecontext", tool, name, err, statecontextNamespace(tool), tool)
				}
			}
		}
	}
	// an agent's own toolset file
	agentSpec := func(tool string) layouttest.Spec {
		return layouttest.Spec{Native: map[string]any{"subagent": map[string]any{"agents": map[string]any{"a": map[string]any{"toolset": "extra/search"}}}}, Extension: map[string]any{"request_draft": map[string]any{}}}
	}
	for _, tool := range []string{"task", "records"} {
		toolFile := func(member string) string {
			return `{"` + statecontextNamespace(tool) + `":{"` + tool + `":{` + member + `}}}`
		}
		if _, err := loadToolsetSession(t, agentSpec(tool), map[string]string{"extra/search": toolFile("")}); err != nil {
			t.Fatalf("agent toolset %s without the member: %v", tool, err)
		}
		for name, value := range removedSelectorValues {
			_, err := loadToolsetSession(t, agentSpec(tool), map[string]string{"extra/search": toolFile(`"statecontext":` + value)})
			if err == nil || !strings.Contains(err.Error(), "statecontext") {
				t.Errorf("agent toolset, %s, %s: error = %v, want a refusal naming statecontext", tool, name, err)
			}
		}
	}
}

func TestRemovedNativeSelectorIsRefusedInAProfileOwnToolset(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	wsPut(t, o.base, `{"schema_version":1,"native":{"async":{},"subagent":{"agents":{"a":{}}}},"extension":{"task":{},"records":{}}}`)
	for _, tool := range []string{"task", "records", "subagent"} {
		wsPut(t, o.own, `{"based_on":"global:coding/full","set":{"`+statecontextNamespace(tool)+`":{"`+tool+`":{}}}}`)
		if _, err := o.load(t, "dev/coder"); err != nil {
			t.Fatalf("%s without the member: %v", tool, err)
		}
		for name, value := range removedSelectorValues {
			wsPut(t, o.own, `{"based_on":"global:coding/full","set":{"`+statecontextNamespace(tool)+`":{"`+tool+`":{"statecontext":`+value+`}}}}`)
			_, err := o.load(t, "dev/coder")
			if err == nil || !strings.Contains(err.Error(), "set."+statecontextNamespace(tool)+"."+tool+".statecontext") {
				t.Errorf("own toolset, %s, %s: error = %v, want a refusal naming set.%s.%s.statecontext", tool, name, err, statecontextNamespace(tool), tool)
			}
		}
	}
}

// statecontextNamespace is the tools node of the tool: task and records moved to tools.extension (T-091).
func statecontextNamespace(tool string) string {
	if tool == "subagent" {
		return "native"
	}
	return "extension"
}

func jsonValue(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatal(err)
	}
	return value
}
