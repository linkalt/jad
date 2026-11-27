package sessionfs

import (
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

const lazyPayloadID = "coding/lazy_payload"

// loadLazyPayloadText loads dev/lean whose coding/default carries load_tool with toolset
// [coding/lazy_payload], the way a shipped opt-in does, and whose payload file is payload. The
// profile's own tools block (allow/deny) is profileTools. This is the only way a tool is lazy.
func loadLazyPayloadText(t *testing.T, profileTools map[string]any, payload string) (SessionConfig, error) {
	t.Helper()
	profile := map[string]any{}
	if profileTools != nil {
		profile["tools"] = profileTools
	}
	fixture := layouttest.Write(t, layouttest.Spec{
		Native:   map[string]any{"load_tool": map[string]any{"toolset": []any{lazyPayloadID}}},
		Profiles: map[string]map[string]any{"dev/lean": withToolset(profile), "dev/full": withToolset(map[string]any{})},
	})
	writeToolsetFile(t, fixture, lazyPayloadID, payload)
	config, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	location, err := Resolve(config.Roots, fixture.SessionID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return LoadSessionSettings(location, "dev/lean", "")
}

// loadLazyPayload is loadLazyPayloadText for a payload that declares each named extension tool with
// its default settings; the loader makes exactly those lazy (it iterates the declared names sorted, so compare as a set).
func loadLazyPayload(t *testing.T, profileTools map[string]any, extensions ...string) (SessionConfig, error) {
	t.Helper()
	entries := make([]string, len(extensions))
	for index, name := range extensions {
		entries[index] = `"` + name + `":{}`
	}
	return loadLazyPayloadText(t, profileTools, `{"extension":{`+strings.Join(entries, ",")+`}}`)
}
