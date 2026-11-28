package sessionfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The child agent opt-in state_context was removed with the statecontext feature. An agent
// definition that still carries it, inline or in an agent.json folder, fails to load naming the
// key, whatever its value, so a stale definition is never silently accepted. The same definition
// without it loads, keeping its neighbouring settings.
func TestRemovedAgentStateContextKeyIsRefusedByName(t *testing.T) {
	const neighbours = `"description":"d","max_tool_rounds":5,"timeout_ms":2000,"auto_compaction":true,"compaction_trigger_tokens":1000,"isolation":"worktree"`
	dir := t.TempDir()
	loadInline := func(definition string) (NativeSubagentAgent, error) {
		got, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{"a":`+definition+`}}`), filepath.Join(dir, "setting.json"), dir, "")
		if err != nil {
			return NativeSubagentAgent{}, err
		}
		agent, _ := got.Agent("a")
		return agent, nil
	}
	loadFolder := func(name, definition string) (NativeSubagentAgent, error) {
		folder := filepath.Join(dir, "agents", name)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "agent.json"), []byte(definition), 0o644); err != nil {
			t.Fatal(err)
		}
		return loadSubagentFolder(name, folder, subagentPromptSource{})
	}
	for _, value := range []string{"true", "false", "null"} {
		definition := `{` + neighbours + `,"state_context":` + value + `}`
		if _, err := loadInline(definition); err == nil || !strings.Contains(err.Error(), "tools.native.subagent.agents.a.state_context is not supported") {
			t.Errorf("inline state_context %s: error = %v, want a refusal naming the key", value, err)
		}
		if _, err := loadFolder("stale_"+value, definition); err == nil || !strings.Contains(err.Error(), "agent.state_context is not supported") {
			t.Errorf("folder state_context %s: error = %v, want a refusal naming the key", value, err)
		}
	}
	check := func(source string, agent NativeSubagentAgent, err error) {
		if err != nil {
			t.Fatalf("%s control: %v", source, err)
		}
		if agent.Description != "d" || agent.MaxToolRounds != 5 || agent.TimeoutMS != 2000 || !agent.HasAutoCompaction || !agent.AutoCompaction ||
			agent.CompactionTriggerTokens != 1000 || agent.Isolation != SubagentIsolationWorktree {
			t.Errorf("%s control = %+v, want its neighbouring settings kept", source, agent)
		}
	}
	agent, err := loadInline(`{` + neighbours + `}`)
	check("inline", agent, err)
	agent, err = loadFolder("control", `{"schema_version":1,`+neighbours+`}`)
	check("folder", agent, err)
}
