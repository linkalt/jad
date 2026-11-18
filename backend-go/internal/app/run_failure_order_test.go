package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
)

// A run stores the user message before it connects tool servers and resolves the credential.
// The model file is read just before the message is appended, so that the locked model is
// stored with it, but a failure of that read is returned only after the message is stored and
// accepted. A failure in any of these steps is reported on the event stream (HTTP 200 with an
// error event), and the message stays in the transcript.
func TestRunStoresInputBeforeModelToolsAndCredentialAreResolved(t *testing.T) {
	cases := []struct {
		name  string
		model string
	}{
		{"missing credential", `{"provider":"openai","model":"gpt-test","api_key_env":"FIXTURE_UNSET_KEY"}`},
		{"invalid model file", `{"provider":"openai","api_key_env":"not a name"}`},
	}
	models := map[string]map[string]any{}
	profiles := map[string]map[string]any{}
	for _, test := range cases {
		name := strings.ReplaceAll(test.name, " ", "-")
		var model map[string]any
		if err := json.Unmarshal([]byte(test.model), &model); err != nil {
			t.Fatal(err)
		}
		models["openai/"+name] = model
		profiles["dev/"+name] = map[string]any{"models": []string{"openai/" + name}, "model_default": "openai/" + name}
	}
	first := strings.ReplaceAll(cases[0].name, " ", "-")
	config, fixture := layoutConfig(t, layouttest.Spec{
		SessionID: first, Models: models, Profiles: profiles,
		Session: map[string]any{"scope": map[string]any{"profiles": []string{"dev/" + first}}},
	}, map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_KEY": "k"})
	for _, test := range cases[1:] {
		name := strings.ReplaceAll(test.name, " ", "-")
		fixture.AddSessionOn(t, name, fixture.CWD, "dev/"+name)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	api := httptest.NewServer(service.Handler)
	defer func() {
		service.Close()
		api.Close()
	}()

	for _, test := range cases {
		id := strings.ReplaceAll(test.name, " ", "-")
		t.Run(test.name, func(t *testing.T) {
			response := postRunBody(t, api.URL+"/api/sessions/"+id+"/run", `{"input":"keep this message"}`)
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("run status = %d, want 200 with an error event; body=%s", response.StatusCode, body)
			}
			text := string(body)
			if !strings.Contains(text, "event: error") || !strings.Contains(text, "The run failed. Response details were withheld; check server logs for diagnostics.") {
				t.Fatalf("run stream lacks the generic error event:\n%s", text)
			}
			if strings.Contains(text, "api_key_env") || strings.Contains(text, "FIXTURE_UNSET_KEY") {
				t.Fatalf("run stream leaked configuration detail:\n%s", text)
			}
			location, err := sessionfs.Resolve(config.Roots, "local:"+id)
			if err != nil {
				t.Fatal(err)
			}
			sessionSettings, err := sessionfs.LoadSessionSettings(location, "", "")
			if err != nil {
				t.Fatal(err)
			}
			transcript, err := os.ReadFile(sessionSettings.MessagesPath)
			if err != nil || !strings.Contains(string(transcript), "keep this message") {
				t.Fatalf("user message was not stored before the failure: %v\n%s", err, transcript)
			}
		})
	}

	// The list reads only the settings, so a session whose model file fails validation is still
	// listed. Its model is not offered: no model_default, no models and no option for it.
	list := getAPI(t, api.URL, "/api/sessions", integrationAPIToken, "")
	listBody, _ := io.ReadAll(list.Body)
	list.Body.Close()
	var listed struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(listBody, &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, session := range listed.Sessions {
		if string(session["id"]) != `"invalid-model-file"` {
			continue
		}
		found = true
		if string(session["models"]) != `[]` || session["model_options"] != nil || session["model_default"] != nil || string(session["model"]) != `{"provider":"unknown","model":"invalid-model-file"}` {
			t.Errorf("a session whose model file fails offers it: models %s options %s default %s model %s", session["models"], session["model_options"], session["model_default"], session["model"])
		}
	}
	if !found {
		t.Fatalf("session with an invalid model file is missing from the list:\n%s", listBody)
	}
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func quote(value string) string { return `"` + strings.ReplaceAll(value, `\`, `\\`) + `"` }

func postRunBody(t *testing.T, address, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, address, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}
