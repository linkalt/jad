package sessionfs

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSubagentAgentCompactionKeys(t *testing.T) {
	got, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{
		"plain":{},
		"cheap":{"compaction_trigger_tokens":32000},
		"off":{"auto_compaction":false},
		"on":{"auto_compaction":true},
		"nulls":{"auto_compaction":null,"compaction_trigger_tokens":null}}}`), "/s/setting.json", "/w", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := func(name string) NativeSubagentAgent {
		found, ok := got.Agent(name)
		if !ok {
			t.Fatalf("agent %s missing", name)
		}
		return found
	}
	for _, name := range []string{"plain", "nulls"} {
		if a := agent(name); a.HasAutoCompaction || a.AutoCompaction || a.CompactionTriggerTokens != 0 {
			t.Errorf("%s = %+v, want every new key unset", name, a)
		}
	}
	if a := agent("cheap"); a.CompactionTriggerTokens != 32000 || a.HasAutoCompaction {
		t.Errorf("cheap = %+v", a)
	}
	if a := agent("off"); !a.HasAutoCompaction || a.AutoCompaction {
		t.Errorf("off = %+v", a)
	}
	if a := agent("on"); !a.HasAutoCompaction || !a.AutoCompaction {
		t.Errorf("on = %+v", a)
	}
}

func TestSubagentAgentCompactionKeysAreChecked(t *testing.T) {
	for name, tc := range map[string]struct{ setting, want string }{
		"auto not a bool":     {`{"agents":{"a":{"auto_compaction":"yes"}}}`, "agents.a.auto_compaction must be a boolean"},
		"trigger zero":        {`{"agents":{"a":{"compaction_trigger_tokens":0}}}`, "agents.a.compaction_trigger_tokens must be a safe integer between 1 and 10000000"},
		"trigger too big":     {`{"agents":{"a":{"compaction_trigger_tokens":10000001}}}`, "agents.a.compaction_trigger_tokens must be a safe integer between 1 and 10000000"},
		"trigger not integer": {`{"agents":{"a":{"compaction_trigger_tokens":"big"}}}`, "agents.a.compaction_trigger_tokens must be a safe integer"},
		"trigger while off":   {`{"agents":{"a":{"auto_compaction":false,"compaction_trigger_tokens":5000}}}`, "compaction_trigger_tokens has no effect when auto_compaction is false"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeNativeSubagentSettings(subagentSettingsFor(tc.setting), "setting.json", "/w", "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSubagentAgentOverflowCompactionKey(t *testing.T) {
	got, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{
		"plain":{},
		"on":{"overflow_compaction":true},
		"off":{"overflow_compaction":false},
		"nulls":{"overflow_compaction":null},
		"both":{"auto_compaction":true,"overflow_compaction":false}}}`), "/s/setting.json", "/w", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := func(name string) NativeSubagentAgent {
		found, ok := got.Agent(name)
		if !ok {
			t.Fatalf("agent %s missing", name)
		}
		return found
	}
	for _, name := range []string{"plain", "nulls"} {
		if a := agent(name); a.HasOverflowCompaction || a.OverflowCompaction {
			t.Errorf("%s = %+v, want overflow_compaction unset", name, a)
		}
	}
	if a := agent("on"); !a.HasOverflowCompaction || !a.OverflowCompaction {
		t.Errorf("on = %+v", a)
	}
	if a := agent("off"); !a.HasOverflowCompaction || a.OverflowCompaction {
		t.Errorf("off = %+v", a)
	}
	if a := agent("both"); !a.HasAutoCompaction || !a.AutoCompaction || !a.HasOverflowCompaction || a.OverflowCompaction {
		t.Errorf("both = %+v", a)
	}
	// The JSON of an agent is what the run's fingerprint hashes: an agent without the key keeps
	// the fingerprint it had before the key existed, and false differs from absent.
	encode := func(name string) string {
		encoded, err := json.Marshal(agent(name))
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	if strings.Contains(encode("plain"), "OverflowCompaction") {
		t.Errorf("an agent without the key encodes it: %s", encode("plain"))
	}
	if encode("off") == encode("plain") || encode("on") == encode("off") {
		t.Errorf("the fingerprint does not tell absent, false and true apart:\n%s\n%s\n%s", encode("plain"), encode("off"), encode("on"))
	}
}

func TestSubagentAgentOverflowCompactionIsChecked(t *testing.T) {
	_, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{"a":{"overflow_compaction":"yes"}}}`), "setting.json", "/w", "")
	if err == nil || !strings.Contains(err.Error(), "agents.a.overflow_compaction must be a boolean") {
		t.Fatalf("error = %v", err)
	}
}
