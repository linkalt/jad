package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/transcript"
)

// writeRunSkill lays out <directory>/<name>/SKILL.md the way the library reads it.
func writeRunSkill(t *testing.T, directory, name, description, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(directory, name), 0o755); err != nil {
		t.Fatal(err)
	}
	contents := "---\nname: " + name + "\ndescription: " + description + "\n---\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(directory, name, "SKILL.md"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerNativeSkillPersistsListFilterAndNoMatchOutputs(t *testing.T) {
	root := t.TempDir()
	skills := filepath.Join(root, "skills")
	// Library order is by name. The first description carries quotes, markup and non-ASCII text
	// that must reach messages.jsonl unchanged. The word in the body of beta-notes appears in no
	// name or description, so a filter on it must find nothing.
	writeRunSkill(t, skills, "alpha-review", `Reviews "Go" code <b>&</b> é`, "alpha body")
	writeRunSkill(t, skills, "beta-notes", "Takes meeting notes", "beta body with body-only-token")
	writeRunSkill(t, skills, "gamma-lint", "Lints Go and shell", "gamma body")

	catalog, err := native.BuildCatalog(sessionfs.SessionConfig{
		SettingPath:         filepath.Join(root, "setting.json"),
		ToolDefinitionPaths: []string{filepath.Join("..", "..", "..", "sample", "tools", "extension", "skill.json")},
		ExtensionSkill:      &sessionfs.NativeSkillSettings{MaxBytes: 131072},
		Libraries:           &sessionfs.Libraries{GlobalDir: root, Global: sessionfs.LibraryFolders{Skills: []string{skills}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	alpha := `alpha-review: Reviews "Go" code <b>&</b> é`
	beta := "beta-notes: Takes meeting notes"
	gamma := "gamma-lint: Lints Go and shell"
	// Each output is the exact text the model receives: an empty head line, then the listed
	// skills one per line without a trailing newline; an empty result is only the head line.
	calls := []struct {
		callID, arguments, output string
	}{
		{"call-all", `{}`, "{}\n" + alpha + "\n" + beta + "\n" + gamma},
		{"call-filter", `{"filter":["GO"]}`, "{}\n" + alpha + "\n" + gamma},
		{"call-and", `{"filter":["go&gamma-*"]}`, "{}\n" + gamma},
		{"call-none", `{"filter":["body-only-token"]}`, "{}\n"},
	}
	steps := make([]recordsRunStep, len(calls))
	for i, call := range calls {
		arguments := call.arguments
		steps[i] = recordsRunStep{callID: call.callID, arguments: func() string { return arguments }}
	}

	store, journal, _ := newTestStore(t, transcript.ResponseMetadataFull)
	streamer := &recordsRunStreamer{steps: steps, tool: "skill"}
	runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(context.Background(), json.RawMessage(`"list skills"`), RunOptions{
		TurnID:        "skill-persisted",
		ToolCatalog:   catalog,
		MaxToolRounds: len(steps),
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if streamer.requests != len(steps)+1 {
		t.Fatalf("provider requests = %d, want %d", streamer.requests, len(steps)+1)
	}

	lines := persistedRecordsLines(t, journal)
	for _, call := range calls {
		arguments, output := persistedRecordsOutput(t, lines, call.callID)
		if arguments != call.arguments {
			t.Errorf("%s persisted arguments %q, want %q", call.callID, arguments, call.arguments)
		}
		if output != call.output {
			t.Errorf("%s persisted output %q, want %q", call.callID, output, call.output)
		}
	}
}
