package sessionfs

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

type layoutSettingsCase struct {
	Name     string                     `json:"name"`
	Native   map[string]any             `json:"native"`
	Settings map[string]json.RawMessage `json:"settings"`
	OK       bool                       `json:"ok"`
	Error    string                     `json:"error"`
}

// goOnlyTools are tools older error texts in the case file do not list.
var goOnlyTools = []string{"notebook", "lsp", "apply_patch", "subagent", "read_image", "profile_message", "tool_smith", "load_tool", "code_context"}

// layoutErrorPrefix strips the file path (and the "settings" label) a layout error starts with.
var layoutErrorPrefix = regexp.MustCompile(`^\S+\.json(: settings)?: `)

// TestLayoutSettingsCases replays 138 settings through the catalog layout (the `native`
// block goes in the toolset, the rest in the session's settings) and compares each
// rejection's message with the text in testdata/layout-settings.cases.json. The texts were
// written by the removed TypeScript loader and are fixed test data.
func TestLayoutFileRefusesDataAfterTheObject(t *testing.T) {
	for _, contents := range []string{`{"name":"a"} garbage`, `{"name":"a"} }`, `{"name":"a"} {}`, `{"name":"a"} 1`} {
		var into struct {
			Name string `json:"name"`
		}
		if err := parseLayoutFile("f.json", []byte(contents), &into); err == nil || !strings.Contains(err.Error(), "unexpected data after the JSON object") {
			t.Fatalf("parseLayoutFile(%s) error = %v, want the trailing-data refusal", contents, err)
		}
	}
	var into struct {
		Name string `json:"name"`
	}
	if err := parseLayoutFile("f.json", []byte("{\"name\":\"a\"}\n"), &into); err != nil {
		t.Fatalf("a trailing newline must be allowed: %v", err)
	}
}

// movedToExtension are the tools that left tools.native for tools.extension (T-091). The frozen cases
// were written when they were native tools, so the delta is asserted here instead of editing the file:
// a case that configures one is run twice, once under native (refused as moved) and once under
// extension (the original outcome, with the section name rewritten); the supported-key lists of the
// native cases lose the moved names.
var movedToExtension = []string{"skill", "task", "records", "request_draft", "turn_summary"}

// layoutCaseMessage loads the spec and returns the error message with the path prefix and the
// Go-only tool names removed, or "" with ok true when the setting loaded.
func layoutCaseMessage(t *testing.T, spec layouttest.Spec) (message string, ok bool) {
	t.Helper()
	_, err := loadLayoutConfig(t, spec)
	if err == nil {
		return "", true
	}
	var configErr *ConfigError
	var clientErr *ClientError
	switch {
	case errors.As(err, &configErr):
		message = configErr.Message
	case errors.As(err, &clientErr):
		message = clientErr.Message
	default:
		message = err.Error()
	}
	message = layoutErrorPrefix.ReplaceAllString(message, "")
	for _, name := range goOnlyTools {
		if strings.Contains(message, ", "+name) {
			message = strings.Replace(message, ", "+name, "", 1)
		} else {
			message = strings.Replace(message, " "+name+", ", " ", 1)
		}
	}
	return message, false
}

// withoutListed removes one name from a "a, b, c" list in an expected message.
func withoutListed(message, name string) string {
	for _, pair := range [][2]string{{" " + name + ",", ""}, {", " + name + ";", ";"}} {
		if strings.Contains(message, pair[0]) {
			return strings.Replace(message, pair[0], pair[1], 1)
		}
	}
	return message
}

func TestLayoutSettingsCases(t *testing.T) {
	var cases []layoutSettingsCase
	readJSONFile(t, "testdata/layout-settings.cases.json", &cases)
	if len(cases) != 140 {
		t.Fatalf("%d cases, want 140", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			native := tc.Native
			var movedKey string
			for _, name := range movedToExtension {
				if _, configured := native[name]; configured {
					movedKey = name
				}
			}
			switch {
			case movedKey != "":
				// T-091: the tool moved. Native is refused by name; extension keeps the original outcome.
				refused, ok := layoutCaseMessage(t, layouttest.Spec{Native: native, RawSettings: tc.Settings})
				wantRefusal := "tools.native." + movedKey + " moved to tools.extension." + movedKey + "; move the settings there"
				if ok || !strings.HasPrefix(refused, wantRefusal) {
					t.Fatalf("native %s = %q (loaded %v), want a refusal starting %q", movedKey, refused, ok, wantRefusal)
				}
				message, ok := layoutCaseMessage(t, layouttest.Spec{Extension: native, RawSettings: tc.Settings})
				if tc.OK {
					if !ok {
						t.Fatalf("extension rejected a setting that was accepted: %s", message)
					}
					return
				}
				want := strings.ReplaceAll(tc.Error, "tools.native."+movedKey, "tools.extension."+movedKey)
				if ok || message != want {
					t.Fatalf("extension error mismatch (loaded %v)\n got:  %s\n want: %s", ok, message, want)
				}
			case tc.Name == "native tool typo suggests skill":
				// T-091: skill is no longer a native tool, so native lists what is left and extension suggests it.
				message, ok := layoutCaseMessage(t, layouttest.Spec{Native: native, RawSettings: tc.Settings})
				want := "tools.native.skil is not supported; supported keys are async, exec; MCP servers are configured under tools.mcp"
				if ok || message != want {
					t.Fatalf("native error mismatch (loaded %v)\n got:  %s\n want: %s", ok, message, want)
				}
				message, ok = layoutCaseMessage(t, layouttest.Spec{Extension: native, RawSettings: tc.Settings})
				want = "tools.extension.skil is not supported; did you mean skill?"
				if ok || message != want {
					t.Fatalf("extension error mismatch (loaded %v)\n got:  %s\n want: %s", ok, message, want)
				}
			default:
				message, ok := layoutCaseMessage(t, layouttest.Spec{Native: native, RawSettings: tc.Settings})
				if tc.OK {
					if !ok {
						t.Fatalf("rejected a setting that was accepted: %s", message)
					}
					return
				}
				if ok {
					t.Fatalf("accepted a setting that was rejected with %q", tc.Error)
				}
				want := tc.Error
				if tc.Name == "native tool unknown lists skill" {
					// T-091: the frozen text lists the tools that were native then.
					for _, name := range movedToExtension {
						want = withoutListed(want, name)
					}
				}
				if message != want {
					t.Fatalf("error mismatch\n got:  %s\n want: %s", message, want)
				}
			}
		})
	}
}

func readJSONFile(t *testing.T, path string, target any) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(contents, target); err != nil {
		t.Fatal(err)
	}
}
