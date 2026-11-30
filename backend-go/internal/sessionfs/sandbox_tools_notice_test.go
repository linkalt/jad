package sessionfs

import (
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

func TestUnknownSandboxToolsNotice(t *testing.T) {
	if got := unknownSandboxToolsNotice("w", SandboxTools); got != "" {
		t.Fatalf("recognized tools gave a notice: %s", got)
	}
	got := unknownSandboxToolsNotice("w", []string{"exc", "exec", "exc", "read"})
	for _, want := range []string{"w: ", sandboxToolsNoticeMarker, `["exc" "read"]`, "exec, tool_smith, hooks, mcp, lsp"} {
		if !strings.Contains(got, want) {
			t.Errorf("notice %q lacks %q", got, want)
		}
	}
}

func sandboxToolsSpec(sessionTools []string) layouttest.Spec {
	return layouttest.Spec{
		SandboxTemplates: map[string]map[string]any{
			"typo": envSandbox(map[string]any{"tools": []string{"exc"}}),
			"off":  {"enabled": false, "tools": []string{"bash"}},
			"good": envSandbox(map[string]any{"tools": []string{"exec", "hooks"}}),
		},
		Settings: map[string]any{"sandbox": envSandbox(map[string]any{"tools": sessionTools})},
		Native: map[string]any{
			"exec":  map[string]any{},
			"async": map[string]any{},
			"subagent": map[string]any{
				"sandbox_choice": []string{"typo", "good", "off"},
				"agents": map[string]any{
					"typed": map[string]any{"tools": []string{"exec"}, "sandbox": envSandbox(map[string]any{"tools": []string{"exec", "lspp"}})},
					"clean": map[string]any{"tools": []string{"exec"}, "sandbox": "good"},
				},
			},
		},
	}
}

// SEC-03: a name sandbox.tools lists that no sandbox covers still loads (T-120 batch 5), and the
// load warns of it once, naming where it is; recognized names and disabled sandboxes warn of nothing.
func TestSandboxToolsUnrecognizedNamesWarnAndStillLoad(t *testing.T) {
	config, err := loadLayoutSpec(t, sandboxToolsSpec([]string{"exc", "exec", "exc"}))
	if err != nil {
		t.Fatal(err)
	}
	if !config.Sandbox.Covers("exc") || !config.Sandbox.Covers("exec") {
		t.Fatalf("tools = %v", config.Sandbox.Tools)
	}
	var notices []string
	for _, warning := range config.Warnings {
		if strings.Contains(warning, sandboxToolsNoticeMarker) {
			notices = append(notices, warning)
		}
	}
	if len(notices) != 3 {
		t.Fatalf("notices = %q, want session, choice typo and agent typed", notices)
	}
	all := strings.Join(notices, "\n")
	for _, want := range []string{`: sandbox: unrecognized sandbox.tools ["exc"]`, "sandbox_choice typo", `agent typed sandbox: unrecognized sandbox.tools ["lspp"]`} {
		if !strings.Contains(all, want) {
			t.Errorf("no notice with %q in\n%s", want, all)
		}
	}
	for _, quiet := range []string{"good", "clean", "off"} {
		if strings.Contains(all, quiet) {
			t.Errorf("%s drew a notice:\n%s", quiet, all)
		}
	}
	clean, err := loadLayoutSpec(t, sandboxToolsSpec([]string{"exec", "mcp"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, warning := range clean.Warnings {
		if strings.Contains(warning, sandboxToolsNoticeMarker) && strings.Contains(warning, ": sandbox: ") {
			t.Fatalf("recognized session tools gave a notice: %s", warning)
		}
	}
}

// jad check reports the same names as notes, from the template files and the sessions, once each,
// and they do not make it fail.
func TestCheckLayoutNotesUnrecognizedSandboxTools(t *testing.T) {
	spec := sandboxToolsSpec([]string{"exc"})
	fixture := layouttest.Write(t, spec)
	config, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	report, err := CheckLayout(config.Roots, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Problems) != 0 {
		t.Fatalf("problems: %s", problemText(report))
	}
	counts := map[string]int{}
	for _, note := range report.Notes {
		counts[note]++
		if counts[note] > 1 {
			t.Errorf("note repeated: %s", note)
		}
	}
	all := strings.Join(report.Notes, "\n")
	for _, want := range []string{"typo.json: sandbox: unrecognized sandbox.tools [\"exc\"]", "off.json: sandbox: unrecognized sandbox.tools [\"bash\"]", `: sandbox: unrecognized sandbox.tools ["exc"]`, `agent typed sandbox: unrecognized sandbox.tools ["lspp"]`} {
		if !strings.Contains(all, want) {
			t.Errorf("no note with %q in\n%s", want, all)
		}
	}
	if strings.Contains(all, "good.json") {
		t.Errorf("a recognized template drew a note:\n%s", all)
	}
}
