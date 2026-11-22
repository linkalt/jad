package providerprotocol

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"jad/backend-go/internal/anthropicadapter"
	"jad/backend-go/internal/chatadapter"
	"jad/backend-go/internal/geminiadapter"
)

// modelSchemaPath is the user-facing contract of the model file; go test runs in the
// package directory.
var modelSchemaPath = filepath.Join("..", "..", "..", "sample", "schemes", "models", "model.schema.json")

func readModelSchema(t *testing.T) (apiEnum []string, properties map[string]json.RawMessage) {
	t.Helper()
	data, err := os.ReadFile(modelSchemaPath)
	if err != nil {
		t.Fatalf("read the model schema: %v", err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse the model schema: %v", err)
	}
	var api struct {
		Enum []string `json:"enum"`
	}
	if err := json.Unmarshal(schema.Properties["api"], &api); err != nil {
		t.Fatalf("parse the api property: %v", err)
	}
	return api.Enum, schema.Properties
}

func apis(descriptors []Descriptor) []string {
	names := make([]string, 0, len(descriptors))
	for _, descriptor := range descriptors {
		names = append(names, descriptor.API)
	}
	return names
}

func TestRegistryOrderAndConstants(t *testing.T) {
	got := strings.Join(apis(Descriptors()), ",")
	want := strings.Join([]string{Responses, AnthropicMessages, ChatCompletions, GeminiInteractions}, ",")
	if got != want {
		t.Fatalf("registry order = %s, want %s", got, want)
	}
	if want != "responses,anthropic_messages,chat_completions,gemini_interactions" {
		t.Fatalf("api constants = %s", want)
	}
}

func TestRegistryKeysAreUnique(t *testing.T) {
	seenAPI := map[string]bool{}
	seenKey := map[string]bool{}
	for _, descriptor := range Descriptors() {
		if descriptor.API == "" {
			t.Fatalf("descriptor with an empty api: %+v", descriptor)
		}
		if seenAPI[descriptor.API] {
			t.Errorf("api %q is registered twice", descriptor.API)
		}
		seenAPI[descriptor.API] = true
		if descriptor.SettingsKey == "" {
			continue
		}
		if seenKey[descriptor.SettingsKey] {
			t.Errorf("settings key %q is registered twice", descriptor.SettingsKey)
		}
		seenKey[descriptor.SettingsKey] = true
	}
}

func TestRegistryDescriptorContents(t *testing.T) {
	tests := []struct {
		api, settingsKey, keyEnv string
		translator               bool
	}{
		{Responses, "", "", false},
		{AnthropicMessages, "anthropic", "ANTHROPIC_API_KEY", true},
		{ChatCompletions, "chat_completions", "", true},
		{GeminiInteractions, "gemini_interactions", "GEMINI_API_KEY", true},
	}
	descriptors := Descriptors()
	if len(descriptors) != len(tests) {
		t.Fatalf("%d descriptors, want %d", len(descriptors), len(tests))
	}
	for i, test := range tests {
		descriptor := descriptors[i]
		if descriptor.API != test.api || descriptor.SettingsKey != test.settingsKey || descriptor.APIKeyEnvDefault != test.keyEnv {
			t.Errorf("descriptor %d = {%q %q %q}, want {%q %q %q}", i, descriptor.API, descriptor.SettingsKey, descriptor.APIKeyEnvDefault, test.api, test.settingsKey, test.keyEnv)
		}
		// Callbacks are set exactly for the translators, and neither without the other.
		if (descriptor.Validate != nil) != test.translator || (descriptor.NewHandler != nil) != test.translator {
			t.Errorf("%s: Validate set=%t, NewHandler set=%t, want both %t", descriptor.API, descriptor.Validate != nil, descriptor.NewHandler != nil, test.translator)
		}
		if (descriptor.SettingsKey != "") != test.translator {
			t.Errorf("%s: settings key %q, translator %t", descriptor.API, descriptor.SettingsKey, test.translator)
		}
	}
}

func TestDescriptorsReturnsACopy(t *testing.T) {
	first := Descriptors()
	first[0] = Descriptor{API: "mutated", SettingsKey: "mutated"}
	first[1].API = "mutated"
	first[2].Validate = nil
	first[2].NewHandler = nil

	got := Descriptors()
	if names := strings.Join(apis(got), ","); names != "responses,anthropic_messages,chat_completions,gemini_interactions" {
		t.Fatalf("registry changed through a returned slice: %s", names)
	}
	if got[2].Validate == nil || got[2].NewHandler == nil {
		t.Fatal("registry callbacks changed through a returned slice")
	}
	if descriptor, ok := Lookup(AnthropicMessages); !ok || descriptor.SettingsKey != "anthropic" {
		t.Fatalf("Lookup after mutation = %+v, %t", descriptor, ok)
	}
}

func TestLookup(t *testing.T) {
	for _, api := range []string{Responses, AnthropicMessages, ChatCompletions, GeminiInteractions} {
		descriptor, ok := Lookup(api)
		if !ok || descriptor.API != api {
			t.Errorf("Lookup(%q) = %+v, %t", api, descriptor, ok)
		}
	}
	for _, api := range []string{"", "Responses", "anthropic", "openai", "chat_completions ", "gemini", "Gemini_Interactions"} {
		if descriptor, ok := Lookup(api); ok {
			t.Errorf("Lookup(%q) = %+v, want no match", api, descriptor)
		}
	}
}

func TestRegistryMatchesTheModelSchema(t *testing.T) {
	enum, properties := readModelSchema(t)
	if got, want := strings.Join(apis(Descriptors()), ","), strings.Join(enum, ","); got != want {
		t.Errorf("registry apis = %s, schema api enum = %s", got, want)
	}
	for _, descriptor := range Descriptors() {
		if descriptor.SettingsKey == "" {
			continue
		}
		if _, ok := properties[descriptor.SettingsKey]; !ok {
			t.Errorf("settings key %q of %s is not a property of the model schema", descriptor.SettingsKey, descriptor.API)
		}
	}
}

// The package must stay below sessionfs and app: it imports only adapters and the
// standard library.
func TestPackageImportsOnlyAdaptersAndStdlib(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("list package files: %v (%d files)", err, len(files))
	}
	allowed := map[string]bool{
		"jad/backend-go/internal/anthropicadapter": true,
		"jad/backend-go/internal/chatadapter":      true,
		"jad/backend-go/internal/geminiadapter":    true,
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: import %s: %v", name, spec.Path.Value, err)
			}
			if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") || path == "jad" {
				t.Errorf("%s imports third-party %q", name, path)
			}
			if strings.HasPrefix(path, "jad/") && !allowed[path] {
				t.Errorf("%s imports %q; only the adapter packages are allowed", name, path)
			}
		}
	}
}

var testDeps = BuildDeps{Upstream: &http.Client{}, Logger: slog.New(slog.DiscardHandler)}

// Validate and NewHandler return the adapter's own error text, which the model loader
// prefixes with the settings key and the translator seam turns into the 422 body.
func TestTranslatorErrorsAreTheAdapterErrors(t *testing.T) {
	tests := []struct {
		api      string
		settings string
		baseURL  string
		parse    func(json.RawMessage, string) error
	}{
		{AnthropicMessages, ``, "ftp://bad.example", func(raw json.RawMessage, base string) error {
			_, err := anthropicadapter.ParseEmbeddedConfig(raw, base)
			return err
		}},
		{AnthropicMessages, `{"listen":"127.0.0.1:1"}`, "", func(raw json.RawMessage, base string) error {
			_, err := anthropicadapter.ParseEmbeddedConfig(raw, base)
			return err
		}},
		{AnthropicMessages, `[]`, "", func(raw json.RawMessage, base string) error {
			_, err := anthropicadapter.ParseEmbeddedConfig(raw, base)
			return err
		}},
		{ChatCompletions, ``, "ftp://bad.example", func(raw json.RawMessage, base string) error {
			_, err := chatadapter.ParseConfig(raw, base)
			return err
		}},
		{ChatCompletions, `{"nope":1}`, "", func(raw json.RawMessage, base string) error {
			_, err := chatadapter.ParseConfig(raw, base)
			return err
		}},
		{ChatCompletions, `[]`, "", func(raw json.RawMessage, base string) error {
			_, err := chatadapter.ParseConfig(raw, base)
			return err
		}},
		{GeminiInteractions, ``, "ftp://bad.example", func(raw json.RawMessage, base string) error {
			_, err := geminiadapter.ParseConfig(raw, base)
			return err
		}},
		{GeminiInteractions, `{"nope":1}`, "", func(raw json.RawMessage, base string) error {
			_, err := geminiadapter.ParseConfig(raw, base)
			return err
		}},
		{GeminiInteractions, `[]`, "", func(raw json.RawMessage, base string) error {
			_, err := geminiadapter.ParseConfig(raw, base)
			return err
		}},
	}
	for _, test := range tests {
		name := test.api + " " + test.settings + " " + test.baseURL
		descriptor, ok := Lookup(test.api)
		if !ok {
			t.Fatalf("%s: not registered", test.api)
		}
		settings := json.RawMessage(test.settings)
		want := test.parse(settings, test.baseURL)
		if want == nil {
			t.Fatalf("%s: the adapter accepts the fixture; fix the test", name)
		}
		if err := descriptor.Validate(settings, test.baseURL); err == nil || err.Error() != want.Error() {
			t.Errorf("%s: Validate error = %v, want %q", name, err, want)
		}
		handler, err := descriptor.NewHandler(settings, test.baseURL, testDeps)
		if err == nil || err.Error() != want.Error() {
			t.Errorf("%s: NewHandler error = %v, want %q", name, err, want)
		}
		if handler != nil {
			t.Errorf("%s: NewHandler returned a handler with its error", name)
		}
	}
}

func TestTranslatorsBuildHandlersFromAbsentAndNullSettings(t *testing.T) {
	for _, api := range []string{AnthropicMessages, ChatCompletions, GeminiInteractions} {
		descriptor, _ := Lookup(api)
		for _, settings := range []json.RawMessage{nil, json.RawMessage("null"), json.RawMessage(" {} ")} {
			if err := descriptor.Validate(settings, ""); err != nil {
				t.Errorf("%s settings %q: Validate: %v", api, settings, err)
			}
			handler, err := descriptor.NewHandler(settings, "", testDeps)
			if err != nil || handler == nil {
				t.Errorf("%s settings %q: NewHandler = %v, %v", api, settings, handler, err)
			}
		}
	}
	descriptor, _ := Lookup(AnthropicMessages)
	handler, err := descriptor.NewHandler(nil, "", testDeps)
	if _, ok := handler.(*anthropicadapter.Handler); err != nil || !ok {
		t.Errorf("anthropic handler = %T, %v", handler, err)
	}
	descriptor, _ = Lookup(ChatCompletions)
	handler, err = descriptor.NewHandler(nil, "", testDeps)
	if _, ok := handler.(*chatadapter.Handler); err != nil || !ok {
		t.Errorf("chat handler = %T, %v", handler, err)
	}
	descriptor, _ = Lookup(GeminiInteractions)
	handler, err = descriptor.NewHandler(nil, "", testDeps)
	if _, ok := handler.(*geminiadapter.Handler); err != nil || !ok {
		t.Errorf("gemini handler = %T, %v", handler, err)
	}
}

type recordingTransport struct{ requests []*http.Request }

func (r *recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r.requests = append(r.requests, request)
	return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: request}, nil
}

// The Gemini handler calls the provider through the injected client's transport, at the
// model's base_url, with the caller's key.
func TestGeminiHandlerUsesTheInjectedUpstream(t *testing.T) {
	transport := &recordingTransport{}
	descriptor, _ := Lookup(GeminiInteractions)
	handler, err := descriptor.NewHandler(nil, "https://gemini.example/v1beta", BuildDeps{Upstream: &http.Client{Transport: transport}, Logger: testDeps.Logger})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gemini-test","input":"hi"}`))
	request.Header.Set("Authorization", "Bearer test-key")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if len(transport.requests) != 1 {
		t.Fatalf("%d upstream requests, want 1", len(transport.requests))
	}
	upstream := transport.requests[0]
	if upstream.URL.String() != "https://gemini.example/v1beta/interactions" || upstream.Header.Get("x-goog-api-key") != "test-key" {
		t.Errorf("upstream request %s, x-goog-api-key %q", upstream.URL, upstream.Header.Get("x-goog-api-key"))
	}
}
