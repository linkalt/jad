package native

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

func TestBuildCatalogLoadsConfiguredSkillAndServesIt(t *testing.T) {
	directory := t.TempDir()
	addSkill(t, filepath.Join(directory, ".agent", "skills"), "demo", "A demo skill.", "Demo body.")
	catalog, err := BuildCatalog(sessionfs.SessionConfig{
		SettingPath:         filepath.Join(directory, "setting.json"),
		ToolDefinitionPaths: []string{sampleManifestPath("extension", "skill")},
		ExtensionSkill:      &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		Libraries:           &sessionfs.Libraries{GlobalDir: directory},
	})
	if err != nil {
		t.Fatalf("BuildCatalog: %v", err)
	}
	definitions := catalog.Definitions()
	if len(definitions) != 1 || definitions[0].ID != skillToolID || definitions[0].Name != "skill" {
		t.Fatalf("skill catalog definitions = %#v", definitions)
	}
	output := executeCatalogCall(t, catalog, "skill", `{"name":"Demo"}`)
	if head := v2HeadOf(t, output); head["error"] != nil || !strings.Contains(output, "Demo body.") {
		t.Fatalf("the catalog did not serve the skill:\n%s", output)
	}
}

func TestBuildCatalogRequiresTheSkillManifestAndItsExactSchema(t *testing.T) {
	directory := t.TempDir()
	settings := &sessionfs.NativeSkillSettings{MaxBytes: 131072}
	_, err := BuildCatalog(sessionfs.SessionConfig{SettingPath: filepath.Join(directory, "setting.json"), ExtensionSkill: settings, Libraries: &sessionfs.Libraries{GlobalDir: directory}})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.skill is configured but extension.skill is missing from tool_definition_paths") {
		t.Fatalf("missing skill manifest error = %v", err)
	}
	tampered := filepath.Join(directory, "tampered.json")
	manifest := `{"schema_version":1,"tools":[{"id":"extension.skill","source":"extension","name":"skill","description":"d","inputSchema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}}]}`
	if err := os.WriteFile(tampered, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = BuildCatalog(sessionfs.SessionConfig{SettingPath: filepath.Join(directory, "setting.json"), ToolDefinitionPaths: []string{tampered}, ExtensionSkill: settings, Libraries: &sessionfs.Libraries{GlobalDir: directory}})
	if err == nil || !strings.Contains(err.Error(), "inputSchema must exactly match") {
		t.Fatalf("tampered skill schema error = %v", err)
	}
}

func TestBuildCatalogOmitsTheSkillToolWhenItIsNotConfigured(t *testing.T) {
	catalog, err := BuildCatalog(sessionfs.SessionConfig{SettingPath: "setting.json"})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Definitions()) != 0 {
		t.Fatalf("an unconfigured catalog exposes %v", catalog.Definitions())
	}
	output := executeCatalogCall(t, catalog, "skill", `{}`)
	if code, _ := v2Error(t, output); code != "unknown_tool" {
		t.Fatalf("an unconfigured skill call = %s", output)
	}
}
