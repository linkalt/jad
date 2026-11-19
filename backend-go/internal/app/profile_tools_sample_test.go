package app

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// Exercise the actual opt-in sample through session loading, catalog construction, profile
// filtering and provider translation, including the coder's existing allow list (no new grants).
func TestOptInProfilesSampleKeepsSchemasLazyAndReachable(t *testing.T) {
	for _, restricted := range []bool{true, false} {
		name := "unrestricted"
		if restricted {
			name = "coder_allow_list"
		}
		t.Run(name, func(t *testing.T) {
			f := sampleToolsetFixture(t, []string{"coding/full", "coding/profiles"}, restricted, func(_, body string) string {
				if strings.Contains(body, `"call_id":"c2"`) {
					return ""
				}
				if strings.Contains(body, `"function_call_output"`) {
					return `{"type":"function_call","call_id":"c2","name":"load_tool","arguments":"{\"names\":[\"profile_info\",\"profile_action\",\"profile_edit\"]}"}`
				}
				return `{"type":"function_call","call_id":"c1","name":"load_tool","arguments":"{}"}`
			})
			// Install the exact sample bytes, not a parallel map of the intended settings.
			data, err := os.ReadFile(sampleRoot(t, "jad", "tools", "coding", "profiles.json"))
			if err != nil {
				t.Fatal(err)
			}
			f.overwrite(t, "tools/coding/profiles.json", string(data))
			if status, body := f.postRun("hi"); status != 200 || !strings.Contains(body, "event: completed") {
				t.Fatalf("run status %d: %s", status, body)
			}
			profileNames := []string{"profile_info", "profile_action", "profile_edit"}
			for request := 0; request < 3; request++ {
				names, compact := sentRequestTools(t, f, request)
				if !slices.Contains(names, "load_tool") {
					t.Fatalf("request %d tools = %v, want load_tool", request, names)
				}
				for _, name := range profileNames {
					if slices.Contains(names, name) || strings.Contains(compact, `"name":"`+name+`"`) {
						t.Errorf("request %d eagerly advertises %s", request, name)
					}
				}
			}
			var listing, described string
			for _, body := range f.capturedBodies() {
				var request struct {
					Input []struct {
						Type   string `json:"type"`
						CallID string `json:"call_id"`
						Output string `json:"output"`
					} `json:"input"`
				}
				if err := json.Unmarshal([]byte(body), &request); err != nil {
					t.Fatal(err)
				}
				for _, item := range request.Input {
					if item.Type != "function_call_output" {
						continue
					}
					switch item.CallID {
					case "c1":
						listing = item.Output
					case "c2":
						// The v2 head is {} (nothing to report); the body holds the blocks.
						described = strings.TrimPrefix(item.Output, "{}\n")
					}
				}
			}
			rows := routeToolRows(t, f)
			for _, name := range profileNames {
				if !strings.Contains(listing, name+" — ") {
					t.Errorf("directory lacks %s: %s", name, listing)
				}
				foundDefinition := false
				for _, block := range strings.Split(described, "\n\n") {
					if !strings.HasPrefix(block, "name: "+name+"\nid: extension."+name+"\ndescription: ") {
						continue
					}
					_, schema, found := strings.Cut(block, "\ninputSchema: ")
					foundDefinition = found && json.Valid([]byte(schema))
				}
				if !foundDefinition {
					t.Errorf("lazy selection did not describe %s with its schema: %s", name, described)
				}
				if lazy, found := rows[name]; !found || !lazy {
					t.Errorf("catalog row %s: found=%v lazy=%v, want registered and lazy", name, found, lazy)
				}
			}
			if lazy, found := rows["load_tool"]; !found || lazy {
				t.Errorf("catalog row load_tool: found=%v lazy=%v, want eager", found, lazy)
			}
		})
	}
}
