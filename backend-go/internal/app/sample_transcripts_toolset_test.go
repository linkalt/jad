package app

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// The tests below load the real sample files of sample/jad (the profile dev/coder and the toolsets
// coding/full and coding/transcripts) and the real definition files of sample/tools, run the profile
// against the fixture's fake provider and read what the provider was sent. They close G-Q20-1:
// what the model is sent is the request's tools array, not JAD_TOOLS_FILE (whose lazy rows carry
// full schemas by design).

func sampleRoot(t *testing.T, parts ...string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join(append([]string{"..", "..", "..", "sample"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func readSampleJSON(t *testing.T, parts ...string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(sampleRoot(t, parts...))
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

// sampleToolsetFixture is the fixture's session "demo" running the sample profile dev/coder with
// the sample toolsets copied unchanged except for their mcp section (the MCP servers of the sample
// are not running here) and the profile's allow entry for an MCP server of it. tool_definition_paths
// is the shape of a deployment's global.json: one glob for the native definitions and one for the
// extension ones (sample/tools), so the new definitions are reached by the directory entry alone.
// toolsets replaces the profile's toolset; allow false also drops the profile's tools.allow, so
// that everything its toolsets enable is sent (the allow list would hide a tool added to a toolset).
// Requests are captured; script answers them.
func sampleToolsetFixture(t *testing.T, toolsets []string, allow bool, script func(model, body string) string) *layoutFixture {
	t.Helper()
	f := newLayoutFixture(t)
	f.captureBodies = true
	f.script = script
	f.overwrite(t, "global.json", string(mustJSONBytes(t, map[string]any{
		"schema_version": 2,
		"libraries": map[string]any{"tool_definition_paths": []string{
			filepath.Join(sampleRoot(t, "tools", "native"), "*.json"),
			filepath.Join(sampleRoot(t, "tools", "extension"), "*.json"),
		}},
	})))
	for _, name := range []string{"full", "readonly"} {
		toolset := readSampleJSON(t, "jad", "tools", "coding", name+".json")
		delete(toolset, "mcp")
		f.overwrite(t, "tools/coding/"+name+".json", string(mustJSONBytes(t, toolset)))
	}
	// The opt-in carriers and their payloads are installed as shipped (they hold no MCP server).
	for _, rel := range []string{"coding/transcripts", "coding/profiles", "lazy/transcripts", "lazy/profiles"} {
		data, err := os.ReadFile(sampleRoot(t, "jad", "tools", filepath.FromSlash(rel)+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(f.path("tools/"+rel+".json")), 0o755); err != nil {
			t.Fatal(err)
		}
		f.overwrite(t, "tools/"+rel+".json", string(data))
	}
	// The sample toolset reads its sub-agents from the session's .jad/subagents.
	if err := os.MkdirAll(filepath.Join(f.cwd, ".jad", "subagents", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.cwd, ".jad", "subagents", "x", "prompt.md"), []byte("p"))
	writeFile(t, filepath.Join(f.cwd, "CLAUDE.md"), []byte("rules"))

	profile := readSampleJSON(t, "jad", "profiles", "dev", "coder.json")
	profile["models"] = []string{"openai/large"}
	profile["model_default"] = "openai/large"
	profile["toolset"] = toolsets
	var entries []string
	for _, entry := range profile["tools"].(map[string]any)["allow"].([]any) {
		if !strings.HasPrefix(entry.(string), "mcp:") {
			entries = append(entries, entry.(string))
		}
	}
	profile["tools"] = map[string]any{"allow": entries}
	if !allow {
		delete(profile, "tools")
	}
	f.overwrite(t, "profiles/dev/coder.json", string(mustJSONBytes(t, profile)))

	// The root setting is read at start: reload it and serve the session again.
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: f.cwd, GlobalDir: f.global,
		Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_KEY": "k"}})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	service, err := newServiceForLayout(config, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	f.service = service
	f.api = httptest.NewServer(service.Handler)
	t.Cleanup(func() { service.Close(); f.api.Close() })
	return f
}

// sentRequestTools returns the tools array of the n-th request the provider received, as sent: its
// names and its compact JSON.
func sentRequestTools(t *testing.T, f *layoutFixture, n int) (names []string, compact string) {
	t.Helper()
	bodies := f.capturedBodies()
	if len(bodies) <= n {
		t.Fatalf("the provider got %d requests, want request %d", len(bodies), n+1)
	}
	var request struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal([]byte(bodies[n]), &request); err != nil {
		t.Fatal(err)
	}
	for _, raw := range request.Tools {
		var tool struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	body, err := json.Marshal(request.Tools)
	if err != nil {
		t.Fatal(err)
	}
	return names, string(body)
}

// transcriptSchemaBytes are the compact input schemas of the extension definitions of profile_transcript and
// profile_list: the bytes a tools array holds when it carries either tool.
func transcriptSchemaBytes(t *testing.T) []string {
	t.Helper()
	var schemas []string
	for _, name := range []string{"profile_transcript", "profile_list"} {
		document := readSampleJSON(t, "tools", "extension", name+".json")
		schema, err := json.Marshal(document["tools"].([]any)[0].(map[string]any)["inputSchema"])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(schema, []byte(`{"`)) || len(schema) < 200 {
			t.Fatalf("extension %s: input schema is %d bytes, not a schema", name, len(schema))
		}
		schemas = append(schemas, string(schema))
	}
	return schemas
}

func assertNoTranscriptInRequest(t *testing.T, names []string, compact string) {
	t.Helper()
	for _, name := range names {
		if name == "profile_transcript" || name == "profile_list" {
			t.Errorf("the request sends the tool %q (tools: %v)", name, names)
		}
	}
	for _, schema := range transcriptSchemaBytes(t) {
		if strings.Contains(compact, schema) {
			t.Errorf("the request tools hold %d bytes of a transcript input schema", len(schema))
		}
	}
}

// (i) The default sample toolsets send no profile_transcript or profile_list tool and no byte of their
// schemas: coding/full as the sample profile dev/coder uses it, and coding/full and coding/readonly
// with nothing narrowing them. A future change that adds either tool to a default toolset fails here.
func TestDefaultSampleToolsetsSendNoTranscriptSchema(t *testing.T) {
	for _, test := range []struct {
		name     string
		toolsets []string
		allow    bool
		want     string
	}{
		{"sample profile", []string{"coding/full"}, true, "exec"},
		{"coding/full unnarrowed", []string{"coding/full"}, false, "exec"},
		{"coding/readonly unnarrowed", []string{"coding/readonly"}, false, "read_image"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := sampleToolsetFixture(t, test.toolsets, test.allow, nil)
			if status, body := f.postRun("hi"); status != 200 || !strings.Contains(body, "event: completed") {
				t.Fatalf("run status %d: %s", status, body)
			}
			names, compact := sentRequestTools(t, f, 0)
			if !slices.Contains(names, test.want) {
				t.Fatalf("the profile sent %v, want the sample tools (%s ...)", names, test.want)
			}
			assertNoTranscriptInRequest(t, names, compact)
			if slices.Contains(names, "load_tool") {
				t.Errorf("the default profile sends load_tool: %v", names)
			}
		})
	}
}

// (ii) The profile that lists the add-on after coding/full: load_tool is sent, profile_transcript and
// profile_list are not (and none of their schema bytes), they are lazy rows of the tools route, and
// load_tool lists both. The add-on composes next to coding/full (A4): the profile's toolset list
// holds both and nothing else of the sample changes.
func TestOptInTranscriptsToolsetKeepsTheSchemasOutOfTheRequestAndListsThemThroughLoadTool(t *testing.T) {
	f := sampleToolsetFixture(t, []string{"coding/full", "coding/transcripts"}, true, func(_, body string) string {
		if strings.Contains(body, `"function_call_output"`) {
			return ""
		}
		return `{"type":"function_call","call_id":"c1","name":"load_tool","arguments":"{}"}`
	})
	if status, body := f.postRun("hi"); status != 200 || !strings.Contains(body, "event: completed") {
		t.Fatalf("run status %d: %s", status, body)
	}
	for request := 0; request < 2; request++ {
		names, compact := sentRequestTools(t, f, request)
		assertNoTranscriptInRequest(t, names, compact)
		if !slices.Contains(names, "load_tool") || !slices.Contains(names, "exec") {
			t.Fatalf("request %d sent %v, want exec and load_tool", request, names)
		}
	}
	// The listing load_tool returned names both tools, each by its first description line.
	var second struct {
		Input []struct {
			Type   string `json:"type"`
			Output string `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(f.capturedBodies()[1]), &second); err != nil {
		t.Fatal(err)
	}
	listing := ""
	for _, item := range second.Input {
		if item.Type == "function_call_output" {
			listing = item.Output
		}
	}
	for _, want := range []string{"profile_transcript \u2014 Prefer the exec helper `transcript`", "profile_list \u2014 List a session's profiles and each one's status."} {
		if !strings.Contains(listing, want) {
			t.Errorf("the load_tool listing lacks %q:\n%s", want, listing)
		}
	}
	// The route marks both as lazy rows; neither is an eager one.
	tools := routeToolRows(t, f)
	for _, name := range []string{"profile_transcript", "profile_list"} {
		if lazy, found := tools[name]; !found || !lazy {
			t.Errorf("tools route row %q: found=%v lazy=%v, want a lazy row", name, found, lazy)
		}
	}
	if lazy, found := tools["load_tool"]; !found || lazy {
		t.Errorf("tools route row load_tool: found=%v lazy=%v, want an eager row", found, lazy)
	}
	for _, other := range []string{"profile_info", "profile_action", "profile_edit"} {
		if _, found := tools[other]; found {
			t.Errorf("tools route row %s is present, but only the transcripts payload is opted in", other)
		}
	}
}

// routeToolRows is the session's tools route as name -> lazy.
func routeToolRows(t *testing.T, f *layoutFixture) map[string]bool {
	t.Helper()
	status, body := f.do(t, "GET", "/api/sessions/local:demo/tools", "")
	if status != 200 {
		t.Fatalf("tools status %d: %s", status, body)
	}
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
			Lazy bool   `json:"lazy"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{}
	for _, tool := range listed.Tools {
		rows[tool.Name] = tool.Lazy
	}
	return rows
}
