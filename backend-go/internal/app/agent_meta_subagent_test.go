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
// Each initiating input gets its own UI hint when ui_hints is on: the parent's has the request's
// turn ID, the child's (run without one) only its kind.
func TestSubagentChildTranscriptInheritsTheRecordingPolicy(t *testing.T) {
	for name, test := range map[string]struct {
		meta              map[string]any
		stamped, settings bool
		ui                bool
	}{
		"defaults":      {nil, true, true, true},
		"timestamp off": {map[string]any{"user_timestamp": false}, false, true, true},
		"ui off":        {map[string]any{"ui_hints": false}, true, true, false},
		"all off":       {map[string]any{"user_timestamp": false, "turn_settings": false, "ui_hints": false}, false, false, false},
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
		var childUI, parentUI *transcript.UIMeta
		parent := metaRecords(t, filepath.Join(f.stateDir, "messages.jsonl"))
		if test.ui {
			childUI = userUI
			// The parent's turn ID is the one the HTTP run gave it; the child never copies it.
			if parent[0].meta.UI == nil || !strings.HasPrefix(parent[0].meta.UI.TurnID, "web-") {
				t.Fatalf("%s: parent ui %+v: %s", name, parent[0].meta.UI, parent[0].line)
			}
			parentUI = uiHint(parent[0].meta.UI.TurnID, "", transcript.MetaKindUser)
		}
		checkMeta(t, name+" child", children[0], test.stamped, want("openai/child"), childUI)
		checkMeta(t, name+" parent", parent[0], test.stamped, want("openai/parent"), parentUI)
		for _, record := range parent[1:] {
			if record.has {
				t.Errorf("%s: parent record after the input has %s: %s", name, transcript.MetaField, record.line)
			}
		}
	}
}
