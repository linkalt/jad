package native

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func transcriptsTestSettings() sessionfs.NativeTranscriptsSettings {
	return sessionfs.NativeTranscriptsSettings{MaxEntries: 50, ScanMaxEntries: 2000, TimeoutMs: 30000, AllowChildren: true}
}

func callTranscripts(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) string {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
		t.Fatal(err)
	}
	if execution.CallID == "" {
		execution.CallID = "call_1"
	}
	res, err := tool.ExecuteResult(context.Background(), parsed, execution)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBuildCatalogLoadsTranscriptsFromTheSampleManifest(t *testing.T) {
	catalog, err := BuildCatalog(sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		ToolDefinitionPaths:  []string{sampleExtensionTranscriptsManifest},
		ExtensionTranscripts: &sessionfs.NativeTranscriptsSettings{MaxEntries: 5, ScanMaxEntries: 5, TimeoutMs: 1000},
	})
	if err != nil {
		t.Fatal(err)
	}
	definitions := catalog.Definitions()
	if len(definitions) != 1 || definitions[0].ID != extensionTranscriptsToolID || definitions[0].Name != "transcripts" {
		t.Fatalf("definitions = %#v", definitions)
	}
}

func TestBuildCatalogNeedsTheTranscriptsManifest(t *testing.T) {
	_, err := BuildCatalog(sessionfs.SessionConfig{SettingPath: filepath.Join(t.TempDir(), "setting.json"), ExtensionTranscripts: &sessionfs.NativeTranscriptsSettings{}})
	if err == nil || !strings.Contains(err.Error(), "tools.extension.transcripts is configured but extension.transcripts is missing from tool_definition_paths") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseTranscriptsPath(t *testing.T) {
	good := map[string]transcriptsLevel{
		"":                          {kind: "profiles"},
		"sessions":                  {kind: "sessions"},
		"local:main":                {kind: "sessions", workspace: "main"},
		"local:main/demo":           {kind: "profiles", workspace: "main", session: "demo"},
		"dev/coder":                 {kind: "runs", profile: "dev/coder"},
		"demo/dev/coder":            {kind: "runs", session: "demo", profile: "dev/coder"},
		"local:main/demo/dev/coder": {kind: "runs", workspace: "main", session: "demo", profile: "dev/coder"},
	}
	// The four-segment form reads as its local: form, which is the path a cursor carries.
	if got, ok := parseTranscriptsPath("main/demo/dev/coder"); !ok || got != (transcriptsLevel{kind: "runs", workspace: "main", session: "demo", profile: "dev/coder"}) || got.text() != "local:main/demo/dev/coder" {
		t.Errorf("main/demo/dev/coder: got %+v ok=%v text=%q", got, ok, got.text())
	}
	for path, want := range good {
		got, ok := parseTranscriptsPath(path)
		if !ok || got != want || got.text() != path {
			t.Errorf("%q: got %+v ok=%v text=%q", path, got, ok, got.text())
		}
	}
	for _, path := range []string{"session:", "session:demo", "session:a/b", "session:..", "profile:dev", "profile:dev/coder", "profile:demo/dev/coder", "local:", "local:a/b/c", "local:a/b/c/d/e", "a/b/c/d/e", "a/../b", "a//b", "subagent:sub_00000000", "path:/etc", "nope", "sessions:x", "a\\b/c", "main:demo/dev/coder", "remote:peer/demo", "demo\x00"} {
		if _, ok := parseTranscriptsPath(path); ok {
			t.Errorf("%q was accepted", path)
		}
	}
}

func TestTranscriptsRejectsBadInputNamingTheCause(t *testing.T) {
	tool, err := NewTranscriptsTool(transcriptsTestSettings(), TranscriptFiles{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if issues, err := tool.Validator.Validate([]byte(`{"nope":1}`)); err != nil || len(issues) == 0 || !strings.Contains(fmt.Sprint(issues), "nope") {
		t.Fatalf("unknown key issues = %v, err = %v", issues, err)
	}
	execution := tools.ExecutionContext{SessionKey: "demo\x00dev/coder"}
	cursor := encodeTranscriptsCursor(transcriptsCursor{Level: "sessions"})
	for arguments, want := range map[string]string{
		`{"path":"subagent:sub_00000000"}`:              "invalid_path",
		`{"path":"session:demo"}`:                       "invalid_path",
		`{"path":"profile:dev/coder"}`:                  "invalid_path",
		`{"path":"local:a/b/c"}`:                        "invalid_path",
		`{"path":"coder"}`:                              "invalid_path",
		`{"status":"done"}`:                             "status only applies",
		`{"path":"sessions","status":"done"}`:           "status only applies",
		`{"cursor":"!!"}`:                               "invalid_cursor",
		`{"cursor":"` + cursor + `","path":"sessions"}`: "conflicting_selectors",
		`{"cursor":"` + cursor + `","filters":["a"]}`:   "conflicting_selectors",
	} {
		if out := callTranscripts(t, tool, arguments, execution); !strings.Contains(out, want) {
			t.Errorf("%s: %s", arguments, out)
		}
	}
}

// allow_children keeps a sub-agent from the tool; there is no switch for another session or profile,
// the target's access decides (the runs tests).
func TestTranscriptsChildrenSwitchRefusesASubAgent(t *testing.T) {
	settings := transcriptsTestSettings()
	execution := tools.ExecutionContext{SessionKey: "demo\x00dev/coder"}
	child := execution
	child.AgentDepth = 1
	settings.AllowChildren = false
	tool, _ := NewTranscriptsTool(settings, TranscriptFiles{}, nil, nil, nil)
	if out := callTranscripts(t, tool, `{}`, child); !strings.Contains(out, "transcripts_children_denied") {
		t.Errorf("child: %s", out)
	}
}

func TestTranscriptsCursorRoundTrip(t *testing.T) {
	want := transcriptsCursor{Level: "local:main/demo/dev/coder", Filters: []string{"a*"}, Status: "done", Activity: 42, Key: "sub_00000001"}
	got, ok := decodeTranscriptsCursor(encodeTranscriptsCursor(want))
	if !ok || got.Level != want.Level || got.Status != want.Status || got.Activity != 42 || got.Key != want.Key || len(got.Filters) != 1 {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}
