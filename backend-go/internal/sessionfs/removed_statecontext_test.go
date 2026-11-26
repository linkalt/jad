package sessionfs

import (
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// The session-level statecontext setting was removed with the feature. Wherever a settings
// object can carry it (the root defaults, a profile, a session), a stale member fails the
// load and is named, for every value it can have; the same setup without it loads and
// composes, with or without an agent that runs its own toolset.
func TestRemovedStateContextSettingIsRefusedByName(t *testing.T) {
	values := map[string]string{
		"valid-looking object": `{"enabled":true,"triggers":{"compaction":{"tools":["task"]}}}`,
		"null":                 `null`,
		"empty object":         `{}`,
	}
	agents := map[string]map[string]any{
		"plain":            {"a": map[string]any{}},
		"explicit toolset": {"a": map[string]any{"toolset": "extra/search"}},
	}
	build := func(layer, value string) layouttest.Spec {
		spec := layouttest.Spec{
			Native:    map[string]any{},
			Extension: map[string]any{"read_image": map[string]any{}},
		}
		if value == "" {
			return spec
		}
		raw := json.RawMessage(value)
		switch layer {
		case "session":
			spec.RawSettings = map[string]json.RawMessage{"statecontext": raw}
		case "defaults":
			spec.Defaults = map[string]any{"statecontext": raw}
		case "profile":
			spec.ProfileExtra = map[string]any{"settings": map[string]any{"statecontext": raw}}
		}
		return spec
	}
	load := func(spec layouttest.Spec, agent map[string]any) (SessionConfig, error) {
		spec.Native["async"] = map[string]any{}
		spec.Native["subagent"] = map[string]any{"agents": agent}
		fixture := layouttest.Write(t, spec)
		writeToolsetFile(t, fixture, "extra/search", `{"extension":{"read_image":{}}}`)
		roots, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
		if err != nil {
			return SessionConfig{}, err
		}
		location, err := Resolve(roots.Roots, fixture.SessionID)
		if err != nil {
			return SessionConfig{}, err
		}
		return LoadSessionSettings(location, "", "")
	}
	for _, layer := range []string{"session", "defaults", "profile"} {
		for agentName, agent := range agents {
			control, err := load(build(layer, ""), agent)
			if err != nil {
				t.Fatalf("%s layer, %s agent, without the member: %v", layer, agentName, err)
			}
			if control.NativeSubagent == nil || len(control.NativeSubagent.Agents) != 1 || control.NativeSubagent.Agents[0].Name != "a" {
				t.Fatalf("%s layer, %s agent: control composed %+v", layer, agentName, control.NativeSubagent)
			}
			if agentName == "explicit toolset" && control.AgentToolsets["extra/search"].ExtensionReadImage == nil {
				t.Fatalf("%s layer: the agent's explicit toolset was not composed: %v", layer, control.AgentToolsets)
			}
			for valueName, value := range values {
				_, err := load(build(layer, value), agent)
				if err == nil || !strings.Contains(err.Error(), "settings may not carry statecontext") {
					t.Errorf("%s layer, %s agent, %s: error = %v, want a refusal naming statecontext", layer, agentName, valueName, err)
				}
			}
		}
	}
}
