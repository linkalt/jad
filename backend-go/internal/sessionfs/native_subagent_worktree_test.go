package sessionfs

import (
	"strings"
	"testing"
)

func TestNativeSubagentWorktreeDefaultsAndValues(t *testing.T) {
	got, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{"plain":{"tools":["exec"]}}}`), "/s/setting.json", "/w", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Worktree != DefaultNativeSubagentWorktreeSettings() || got.Agents[0].Isolation != "" || got.Agents[0].Isolated() || !got.Agents[0].ChangesWorkspace() {
		t.Fatalf("defaults: %+v, agent %+v", got.Worktree, got.Agents[0])
	}
	want := NativeSubagentWorktreeSettings{Dir: "", BranchPrefix: "jad/", Git: "git", AuthorName: "jad", AuthorEmail: "jad@localhost", TimeoutMS: 60_000, CollectAttempts: 3, BaseCacheGCIntervalMS: 300_000}
	if got.Worktree != want {
		t.Fatalf("default values = %+v", got.Worktree)
	}

	custom, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{
		"worktree": {"dir": "trees", "branch_prefix": "agents/", "git": "/usr/bin/git", "author_name": "Bot", "author_email": "bot@example.com", "commit_hooks": true, "timeout_ms": 5000, "collect_attempts": 5, "base_cache_gc_interval_ms": 0},
		"agents": {"iso": {"tools": ["read_image","exec"], "isolation": "worktree"}, "none": {"tools": ["exec"], "isolation": "none"}}}`), "/s/setting.json", "/w", "")
	if err != nil {
		t.Fatal(err)
	}
	want = NativeSubagentWorktreeSettings{Dir: "/w/trees", BranchPrefix: "agents/", Git: "/usr/bin/git", AuthorName: "Bot", AuthorEmail: "bot@example.com", CommitHooks: true, TimeoutMS: 5000, CollectAttempts: 5, BaseCacheGCIntervalMS: 0}
	if custom.Worktree != want {
		t.Fatalf("values = %+v", custom.Worktree)
	}
	iso, _ := custom.Agent("iso")
	none, _ := custom.Agent("none")
	if !iso.Isolated() || iso.ChangesWorkspace() || !iso.ChangesFiles() || none.Isolated() || none.Isolation != "" {
		t.Fatalf("agents: iso %+v, none %+v", iso, none)
	}
}

func TestNativeSubagentWorktreeRefusals(t *testing.T) {
	for name, test := range map[string]struct{ section, want string }{
		"unknown isolation":    {`{"agents":{"a":{"tools":["exec"],"isolation":"container"}}}`, `isolation must be "none" or "worktree"`},
		"isolation not text":   {`{"agents":{"a":{"tools":["exec"],"isolation":true}}}`, "isolation must be a non-empty string"},
		"read tools isolated":  {`{"agents":{"a":{"tools":["read_image"],"isolation":"worktree"}}}`, "isolation worktree needs a tool that changes files"},
		"mcp tools isolated":   {`{"agents":{"a":{"tools":["mcp:zvec:search"],"isolation":"worktree"}}}`, "an mcp: tool does not count"},
		"worktree not object":  {`{"worktree":[],"agents":{}}`, "worktree must be an object"},
		"unknown worktree key": {`{"worktree":{"keep":true},"agents":{}}`, "keep"},
		"bad prefix":           {`{"worktree":{"branch_prefix":"a b/"},"agents":{}}`, "cannot start a git branch name"},
		"dash prefix":          {`{"worktree":{"branch_prefix":"-x/"},"agents":{}}`, "cannot start a git branch name"},
		"dots prefix":          {`{"worktree":{"branch_prefix":"a..b/"},"agents":{}}`, "cannot start a git branch name"},
		"blank git":            {`{"worktree":{"git":" "},"agents":{}}`, "git must be a non-empty string"},
		"timeout too small":    {`{"worktree":{"timeout_ms":10},"agents":{}}`, "timeout_ms"},
		"timeout too large":    {`{"worktree":{"timeout_ms":600001},"agents":{}}`, "timeout_ms"},
		"attempts zero":        {`{"worktree":{"collect_attempts":0},"agents":{}}`, "collect_attempts"},
		"attempts too large":   {`{"worktree":{"collect_attempts":101},"agents":{}}`, "collect_attempts"},
		"hooks not a boolean":  {`{"worktree":{"commit_hooks":"yes"},"agents":{}}`, "commit_hooks"},
		"gc interval negative": {`{"worktree":{"base_cache_gc_interval_ms":-1},"agents":{}}`, "base_cache_gc_interval_ms"},
		"gc interval too long": {`{"worktree":{"base_cache_gc_interval_ms":86400001},"agents":{}}`, "base_cache_gc_interval_ms"},
	} {
		_, err := normalizeNativeSubagentSettings(subagentSettingsFor(test.section), "/s/setting.json", "/w", "")
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", name, err, test.want)
		}
	}
}

// SEC-09: tools.native.subagent.worktree.base_cache_gc_interval_ms is an integer 0..86400000
// in the schema and the loader alike.
func TestWorktreeGCIntervalSchemaAgreesWithTheLoader(t *testing.T) {
	setting := compileSchema(t, "settings/setting.schema.json")
	for value, ok := range map[string]bool{
		`0`:        true,
		`1`:        true,
		`300000`:   true,
		`86400000`: true,
		`86400001`: false,
		`-1`:       false,
		`1.5`:      false,
		`"300000"`: false,
		`true`:     false,
	} {
		worktree := `{"base_cache_gc_interval_ms":` + value + `}`
		doc := `{"tools":{"native":{"subagent":{"agents":{},"worktree":` + worktree + `}}}}`
		if got := schemaAccepts(t, setting, doc); got != ok {
			t.Errorf("base_cache_gc_interval_ms %s: schema accepts = %v, want %v", value, got, ok)
		}
		_, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{},"worktree":`+worktree+`}`), "/s/setting.json", "/w", "")
		if (err == nil) != ok {
			t.Errorf("base_cache_gc_interval_ms %s: loader accepts = %v, want %v (err: %v)", value, err == nil, ok, err)
		}
	}
}
