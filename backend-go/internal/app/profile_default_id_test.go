package app

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

// A profile whose file is default.json (id test/default) is an ordinary profile (T-101): it is
// listed, is the session's default and active profile, runs, and nothing is left out or logged,
// whether its instructions are empty, blank or text. Before T-101 an empty instructions made the
// loader leave the profile out, so test/default vanished and test/test became the default.
func TestProfileNamedDefaultIsListedSelectedAndRuns(t *testing.T) {
	for name, instructions := range map[string]string{"empty": "", "blank": "   ", "text": "hy"} {
		t.Run(name, func(t *testing.T) {
			logs := &lockedBuffer{}
			f := newLayoutFixtureWithBudget(t, nil, nil, func(c *Config) { c.HTTP.Logger = slog.New(slog.NewTextHandler(logs, nil)) })
			instructionsJSON, _ := json.Marshal(instructions)
			f.overwrite(t, "sessions/demo.json", `{"schema_version":1,"cwd":`+quoteJSON(f.cwd)+`,"scope":{"profiles":["test"]}}`)
			if err := os.MkdirAll(f.path("profiles/test"), 0o755); err != nil {
				t.Fatal(err)
			}
			f.overwrite(t, "profiles/test/default.json", `{"name":"Default","models":["openai/small"],"toolset":"coding/none","instructions":`+string(instructionsJSON)+`}`)
			f.overwrite(t, "profiles/test/test.json", `{"name":"Test","models":["openai/large"],"toolset":"coding/none"}`)

			status, body := f.do(t, http.MethodGet, "/api/sessions", "")
			if status != http.StatusOK {
				t.Fatalf("list: %d %s", status, body)
			}
			var listed struct {
				Sessions []struct {
					Profiles       []string          `json:"profiles"`
					ActiveProfile  string            `json:"active_profile"`
					DefaultProfile string            `json:"default_profile"`
					ProfileNames   map[string]string `json:"profile_names"`
				} `json:"sessions"`
			}
			if err := json.Unmarshal([]byte(body), &listed); err != nil || len(listed.Sessions) != 1 {
				t.Fatalf("decode the list: %v\n%s", err, body)
			}
			session := listed.Sessions[0]
			if strings.Join(session.Profiles, ",") != "test/default,test/test" || session.DefaultProfile != "test/default" || session.ActiveProfile != "test/default" {
				t.Fatalf("listed = %+v, want both profiles with test/default the default and the active one", session)
			}
			if session.ProfileNames["test/default"] != "Default" || session.ProfileNames["test/test"] != "Test" {
				t.Fatalf("profile_names = %v", session.ProfileNames)
			}
			if strings.Contains(logs.String(), "left out") {
				t.Fatalf("a profile was left out:\n%s", logs.String())
			}

			f.captureBodies = true
			for _, query := range []struct{ profile, model string }{{"", "model-small"}, {"test/default", "model-small"}, {"test/test", "model-large"}} {
				path := "/api/sessions/local:demo/run"
				if query.profile != "" {
					path += "?profile=" + url.QueryEscape(query.profile)
				}
				if status, body := f.do(t, http.MethodPost, path, `{"input":"hi"}`); status != http.StatusOK || strings.Contains(body, "event: error") {
					t.Fatalf("run %q: %d %s", query.profile, status, body)
				}
				if got := f.lastModel(); got != query.model {
					t.Fatalf("run %q used %q, want %q", query.profile, got, query.model)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			for index, request := range f.bodies {
				hasPrompt := strings.Contains(request, `"role":"system"`) || strings.Contains(request, `"role":"developer"`)
				if want := instructions == "hy" && index < 2; hasPrompt != want {
					t.Fatalf("request %d has a prompt item = %v, want %v:\n%s", index, hasPrompt, want, request)
				}
			}
		})
	}
}
