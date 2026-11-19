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
		toolResults       bool
	}{
		"defaults":         {nil, true, true, true, true},
		"timestamp off":    {map[string]any{"user_timestamp": false}, false, true, true, true},
		"ui off":           {map[string]any{"ui_hints": false}, true, true, false, true},
		"tool results off": {map[string]any{"tool_results": false}, true, true, true, false},
		"all off":          {map[string]any{"user_timestamp": false, "turn_settings": false, "ui_hints": false, "tool_results": false}, false, false, false, false},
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
		var childResponses []metaRecord
		err := filepath.WalkDir(f.toolDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || entry.Name() != "messages.jsonl" {
				return err
			}
			allChild := metaRecords(t, path)
			children = append(children, recordsWith(allChild, "look around")...)
			for _, rec := range allChild {
				if strings.HasPrefix(rec.line, `{"type":"response.completed"`) {
					childResponses = append(childResponses, rec)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		children = slices.DeleteFunc(children, func(record metaRecord) bool { return !record.user })
		if len(children) != 1 {
			t.Fatalf("%s: child task records = %d", name, len(children))
		}
		// The parent's run loads its model before the input is stored, so its record locks the
		// primary selection; a child task's record keeps the requested settings.
		want := func(settings *transcript.SettingsMeta) *transcript.SettingsMeta {
			if !test.settings {
				return nil
			}
			return settings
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
		checkMeta(t, name+" child", children[0], test.stamped, want(requested("openai/child", "", transcript.MetaModeNormal)), childUI)
		checkMeta(t, name+" parent", parent[0], test.stamped, want(locked("openai/parent", "", transcript.MetaModeNormal, "openai", "parent-model")), parentUI)
		parentResponses, parentToolResults := 0, 0
		for _, record := range parent[1:] {
			if strings.HasPrefix(record.line, `{"type":"response.completed"`) {
				parentResponses++
				if record.has != test.ui {
					t.Errorf("%s: parent response %d MetaField=%v, want %v: %s", name, parentResponses, record.has, test.ui, record.line)
				}
				if test.ui && (record.meta.StoredAt != "" || record.meta.Settings != nil || record.meta.UI == nil || *record.meta.UI != (transcript.UIMeta{TurnID: parentUI.TurnID})) {
					t.Errorf("%s: parent response %d meta = %+v (UI=%+v), want TurnID=%q", name, parentResponses, record.meta, record.meta.UI, parentUI.TurnID)
				}
				continue
			}
			// A tool result carries its own tool metadata, and nothing else, by tool_results.
			if strings.HasPrefix(record.line, `{"type":"function_call_output"`) {
				parentToolResults++
				if record.has != test.toolResults {
					t.Errorf("%s: parent tool result MetaField=%v, want %v: %s", name, record.has, test.toolResults, record.line)
				}
				if test.toolResults && (record.meta.StoredAt != "" || record.meta.Settings != nil || record.meta.UI != nil || record.meta.Tool == nil ||
					!record.meta.Tool.OK || record.meta.Tool.Agent != "explore" || record.meta.Tool.Summary != "Agent explore finished" ||
					!strings.HasSuffix(record.meta.Tool.Transcript, "messages.jsonl")) {
					t.Errorf("%s: parent tool result meta = %+v (tool=%+v)", name, record.meta, record.meta.Tool)
				}
				continue
			}
			if record.has {
				t.Errorf("%s: non-response parent record after the input has %s: %s", name, transcript.MetaField, record.line)
			}
		}
		if parentToolResults == 0 {
			t.Fatalf("%s: the parent has no tool result", name)
		}
		if parentResponses != 2 {
			t.Fatalf("%s: parent response records = %d, want 2", name, parentResponses)
		}
		if len(childResponses) != 2 {
			t.Fatalf("%s: child response records = %d, want 2", name, len(childResponses))
		}
		for index, record := range childResponses {
			if record.has != test.ui {
				t.Errorf("%s: child response %d MetaField=%v, want %v: %s", name, index, record.has, test.ui, record.line)
			}
			if test.ui && (record.meta.StoredAt != "" || record.meta.Settings != nil || record.meta.UI == nil || record.meta.UI.TurnID == "" || record.meta.UI.TurnID == parentUI.TurnID || record.meta.UI.ClientMessageID != "" || record.meta.UI.Kind != "") {
				t.Errorf("%s: child response %d meta = %+v (UI=%+v), parent=%q", name, index, record.meta, record.meta.UI, parentUI.TurnID)
			}
		}
	}
}
