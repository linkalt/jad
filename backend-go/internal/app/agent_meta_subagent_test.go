package app

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/transcript"
)

// A sub-agent's child transcript records with the parent session's persistence.meta (the child
// store is metadata-neutral, so the child run gets it explicitly): its task, a user message, gets
// the stored time and the settings requested for it, each as its own flag says. The agent names a
// catalog model ID, so the child's settings name it; the parent's name the profile's default.
func TestSubagentChildTranscriptInheritsTheRecordingPolicy(t *testing.T) {
	for name, test := range map[string]struct {
		meta              map[string]any
		stamped, settings bool
	}{
		"defaults":      {nil, true, true},
		"timestamp off": {map[string]any{"user_timestamp": false}, false, true},
		"all off":       {map[string]any{"user_timestamp": false, "turn_settings": false, "ui_hints": false}, false, false},
	} {
		agent := map[string]any{"model": "child.json", "__subagent_settings": map[string]any{
			"agents": map[string]any{
				"explore": map[string]any{"model": "openai/child", "description": "Finds facts.", "tools": []string{"skill"}},
			},
		}}
		if test.meta != nil {
			agent["__session"] = map[string]any{"persistence": map[string]any{"meta": test.meta}}
		}
		f := buildSubagentFixture(t, agent, false, nil)
		f.provider.parentFirstCall = [2]string{"subagent", `{"task":"look around","agent":"explore"}`}
		f.provider.childFirstCall = [2]string{"skill", notesCall}
		if body := f.run(t); !strings.Contains(body, "event: completed") {
			t.Fatalf("%s: run did not complete:\n%s", name, body)
		}
		var children []metaRecord
		err := filepath.WalkDir(f.toolDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || entry.Name() != "messages.jsonl" {
				return err
			}
			children = append(children, recordsWith(metaRecords(t, path), "look around")...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		children = slices.DeleteFunc(children, func(record metaRecord) bool { return !record.user })
		if len(children) != 1 {
			t.Fatalf("%s: child task records = %d", name, len(children))
		}
		want := func(modelRef string) *transcript.SettingsMeta {
			if !test.settings {
				return nil
			}
			return requested(modelRef, "", transcript.MetaModeNormal)
		}
		checkMeta(t, name+" child", children[0], test.stamped, want("openai/child"))
		parent := metaRecords(t, filepath.Join(f.stateDir, "messages.jsonl"))
		checkMeta(t, name+" parent", parent[0], test.stamped, want("openai/parent"))
		for _, record := range parent[1:] {
			if record.has {
				t.Errorf("%s: parent record after the input has %s: %s", name, transcript.MetaField, record.line)
			}
		}
	}
}
