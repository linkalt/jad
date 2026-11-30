package sessionfs

import (
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// tools.native.subagent.worktree.dir reaches every sandbox the session builds, so a call's
// sandbox can hide the other runs' worktrees there; it is no sandbox property.
func TestWorktreeDirReachesEverySandbox(t *testing.T) {
	const dir = "/var/jad-trees"
	build := func(settings map[string]any) SessionConfig {
		spec := sandboxChoiceSpec(map[string]any{"sandbox_choice": []string{"reader"}, "worktree": map[string]any{"dir": dir}}, map[string]any{"sandbox_choice": []string{"reader"}})
		spec.Native["subagent"].(map[string]any)["agents"] = map[string]any{"finder": map[string]any{"description": "Finds facts.", "tools": []string{"read_image"}, "sandbox": "reader"}}
		spec.Native["exec"] = map[string]any{}
		spec.Settings = settings
		config, err := loadLayoutSpec(t, spec)
		if err != nil {
			t.Fatal(err)
		}
		return config
	}
	config := build(map[string]any{"sandbox": envSandbox(map[string]any{})})
	agent, _ := config.NativeSubagent.Agent("finder")
	sandboxes := map[string]*SandboxSettings{
		"session":                config.Sandbox,
		"agent":                  agent.Sandbox,
		"subagent choice":        config.NativeSubagent.SandboxChoices[0].Sandbox,
		"profile_message choice": config.NativeProfileMessage.SandboxChoices[0].Sandbox,
	}
	for name, sandbox := range sandboxes {
		if sandbox == nil || sandbox.WorktreeDir != dir {
			t.Errorf("%s sandbox = %+v, want WorktreeDir %s", name, sandbox, dir)
		}
	}
	// The plan-mode fallback exec uses when no sandbox covers it.
	config = build(map[string]any{"sandbox": map[string]any{"enabled": false}})
	if plan := config.NativeExec.Child.PlanSandbox; plan != nil && plan.WorktreeDir != dir {
		t.Errorf("plan-mode sandbox WorktreeDir = %q, want %s", plan.WorktreeDir, dir)
	}
	// Without a configured folder nothing is set.
	spec := sandboxChoiceSpec(map[string]any{}, map[string]any{})
	spec.Settings = map[string]any{"sandbox": envSandbox(map[string]any{})}
	config, err := loadLayoutSpec(t, spec)
	if err != nil {
		t.Fatal(err)
	}
	if config.Sandbox.WorktreeDir != "" {
		t.Errorf("WorktreeDir = %q without worktree.dir", config.Sandbox.WorktreeDir)
	}
}

// The folder survives each way a sandbox is copied or narrowed for a run.
func TestWorktreeDirSurvivesPlanModeNarrowingAndInheriting(t *testing.T) {
	const dir = "/var/jad-trees"
	parent := &SandboxSettings{Backend: SandboxBackendBwrap, WritablePaths: []string{"{workspace}", "{tmp}"}, PlanWritablePaths: []string{"{tmp}"}, ReadPaths: []string{"/"}, WorktreeDir: dir}
	child := &SandboxSettings{Backend: SandboxBackendBwrap, WritablePaths: []string{"{tmp}"}, ReadPaths: []string{"/"}}
	if got := parent.ForPlanMode().WorktreeDir; got != dir {
		t.Errorf("ForPlanMode WorktreeDir = %q", got)
	}
	narrowed, err := NarrowSandbox(parent, child, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if narrowed.WorktreeDir != dir {
		t.Errorf("NarrowSandbox WorktreeDir = %q, want the parent's when the child names none", narrowed.WorktreeDir)
	}
	own := *child
	own.WorktreeDir = "/var/other"
	if narrowed, err = NarrowSandbox(parent, &own, nil, nil); err != nil || narrowed.WorktreeDir != "/var/other" {
		t.Errorf("NarrowSandbox kept %+v (%v), want the child's folder", narrowed, err)
	}
	expand := func(path string) string { return strings.ReplaceAll(path, "{workspace}", "/w") }
	if got := InheritSandbox(parent, expand).WorktreeDir; got != dir {
		t.Errorf("InheritSandbox WorktreeDir = %q", got)
	}
}

// A toolset a sub-agent names is loaded as a config of its own, without the sub-agent section:
// its sandbox gets the session's folder all the same.
func TestWorktreeDirReachesAToolsetAgentsSandbox(t *testing.T) {
	const dir = "/var/jad-trees"
	fixture := layouttest.Write(t, layouttest.Spec{
		Settings: map[string]any{"sandbox": envSandbox(map[string]any{"write": map[string]any{"paths": []string{"{workspace}", "{tmp}"}}})},
		Native: map[string]any{"exec": map[string]any{}, "async": map[string]any{},
			"subagent": map[string]any{"worktree": map[string]any{"dir": dir}, "agents": map[string]any{"finder": map[string]any{"toolset": "extra/search"}}}},
	})
	writeToolsetFile(t, fixture, "extra/search", `{"extension":{"read_image":{}}}`)
	config, err := loadSandboxFixture(t, fixture)
	if err != nil {
		t.Fatal(err)
	}
	derived, ok := config.AgentToolsets["extra/search"]
	if !ok || derived.Sandbox == nil || derived.Sandbox.WorktreeDir != dir {
		t.Fatalf("derived toolset sandbox = %+v (found %v), want WorktreeDir %s", derived.Sandbox, ok, dir)
	}
}
