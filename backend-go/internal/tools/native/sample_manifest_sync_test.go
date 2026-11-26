package native

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

// The sample manifests of the profile_info, profile_list, profile_message and exec tools carry the same input schema
// as the Go code (the catalog refuses a mismatch; for exec it also accepts older schemas, so
// only this catches a stale sample); this pins them so an edit to one shows up here.
func TestProfileTranscriptsAndExecManifestsMatchTheGoSchemas(t *testing.T) {
	for _, tc := range []struct {
		dir, file string
		schema    json.RawMessage
	}{
		{"extension", "profile_list.json", profileListInputSchema},
		{"extension", "profile_info.json", profileInfoInputSchema},
		{"native", "exec.json", execInputSchema},
		{"native", "profile_message.json", profileMessageInputSchema},
	} {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", tc.dir, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Tools []tools.Definition `json:"tools"`
		}
		if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
			t.Fatalf("%s/%s: %v, %d tools", tc.dir, tc.file, err, len(document.Tools))
		}
		same, err := sameJSON(document.Tools[0].InputSchema, tc.schema)
		if err != nil || !same {
			t.Errorf("sample/tools/%s/%s inputSchema differs from the in-code schema (err %v)", tc.dir, tc.file, err)
		}
	}
}

// sampleManifestSchemas maps each of the 21 manifests of allSampleManifestPaths to its Go input schema.
func sampleManifestSchemas() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		sampleManifestPath("native", "async"):                 asyncInputSchema,
		sampleManifestPath("extension", "code_context"):       codeContextInputSchema,
		sampleManifestPath("native", "exec"):                  execInputSchema,
		sampleManifestPath("native", "load_tool"):             loadToolInputSchema,
		sampleManifestPath("native", "profile_message"):       profileMessageInputSchema,
		sampleManifestPath("extension", "read_image"):         readImageInputSchema,
		sampleManifestPath("extension", "records"):            recordsInputSchema,
		sampleManifestPath("extension", "request_draft"):      requestDraftInputSchema,
		sampleManifestPath("extension", "skill"):              skillInputSchema,
		sampleManifestPath("native", "subagent"):              subagentInputSchema,
		sampleManifestPath("extension", "task"):               taskInputSchema,
		sampleManifestPath("native", "tool_smith"):            toolSmithInputSchema,
		sampleManifestPath("extension", "turn_summary"):       turnSummaryInputSchema,
		sampleManifestPath("extension", "decide_systemone"):   extension.DecideSystemoneInputSchema,
		sampleManifestPath("extension", "lsp"):                lspInputSchema,
		sampleManifestPath("extension", "web_search"):         extension.WebSearchInputSchema,
		sampleManifestPath("extension", "profile_transcript"): profileTranscriptInputSchema,
		sampleManifestPath("extension", "profile_info"):       profileInfoInputSchema,
		sampleManifestPath("extension", "profile_action"):     profileActionInputSchema,
		sampleManifestPath("extension", "profile_edit"):       profileEditInputSchema,
		sampleManifestPath("extension", "profile_list"):       profileListInputSchema,
	}
}

// eachSampleManifest calls check with every manifest of allSampleManifestPaths, its single tool
// definition and its Go input schema; the schema table must cover exactly those 21 manifests.
func eachSampleManifest(t *testing.T, check func(path string, definition tools.Definition, schema json.RawMessage)) {
	t.Helper()
	table := sampleManifestSchemas()
	paths := allSampleManifestPaths()
	if len(table) != len(paths) {
		t.Fatalf("table has %d manifests, allSampleManifestPaths has %d", len(table), len(paths))
	}
	for _, path := range paths {
		schema, listed := table[path]
		if !listed {
			t.Errorf("%s is not in the table", path)
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Tools []tools.Definition `json:"tools"`
		}
		if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
			t.Fatalf("%s: %v, %d tools", path, err, len(document.Tools))
		}
		check(path, document.Tools[0], schema)
	}
}

// Every sample manifest carries the input schema of its Go constant, byte-for-meaning: the catalog
// refuses a mismatch for most tools, and for the tools that accept older schemas only this catches a
// stale sample. The table covers exactly the 21 manifests of allSampleManifestPaths.
func TestAllSampleManifestsMatchTheGoSchemas(t *testing.T) {
	eachSampleManifest(t, func(path string, definition tools.Definition, schema json.RawMessage) {
		same, err := sameJSON(definition.InputSchema, schema)
		if err != nil || !same {
			t.Errorf("%s inputSchema differs from the in-code schema (err %v)", path, err)
		}
	})
}

// §10.5 description budget: a tool description is at most 600 bytes, a parameter description at most
// 120 bytes, and neither names a tools.<setting> path. The 21 shipped manifests also match their Go
// schemas, so the budget holds for the Go text too.
const (
	toolDescriptionMaxBytes      = 600
	parameterDescriptionMaxBytes = 120
)

func TestSampleToolDescriptionsMeetBudget(t *testing.T) {
	eachSampleManifest(t, func(path string, definition tools.Definition, schema json.RawMessage) {
		if same, err := sameJSON(definition.InputSchema, schema); err != nil || !same {
			t.Errorf("%s inputSchema differs from the in-code schema (err %v)", path, err)
		}
		if n := len(definition.Description); n > toolDescriptionMaxBytes {
			t.Errorf("%s: description is %d bytes, budget %d", path, n, toolDescriptionMaxBytes)
		}
		if found := configPathPattern.FindAllString(definition.Description, -1); len(found) > 0 {
			t.Errorf("%s: description names setting paths %v", path, found)
		}
		var root any
		if err := json.Unmarshal(definition.InputSchema, &root); err != nil {
			t.Fatalf("%s inputSchema: %v", path, err)
		}
		for where, description := range schemaDescriptions(root, "inputSchema") {
			if n := len(description); n > parameterDescriptionMaxBytes {
				t.Errorf("%s: %s description is %d bytes, budget %d", path, where, n, parameterDescriptionMaxBytes)
			}
			if found := configPathPattern.FindAllString(description, -1); len(found) > 0 {
				t.Errorf("%s: %s description names setting paths %v", path, where, found)
			}
		}
	})
}

// schemaDescriptions collects the description of every schema reachable from node through properties,
// items (object or array), additionalProperties, allOf/anyOf/oneOf and if/then/else, keyed by its path.
func schemaDescriptions(node any, where string) map[string]string {
	found := map[string]string{}
	var walk func(node any, where string)
	walk = func(node any, where string) {
		switch value := node.(type) {
		case []any:
			for i, item := range value {
				walk(item, fmt.Sprintf("%s[%d]", where, i))
			}
		case map[string]any:
			if description, ok := value["description"].(string); ok {
				found[where] = description
			}
			if properties, ok := value["properties"].(map[string]any); ok {
				for name, property := range properties {
					walk(property, where+".properties."+name)
				}
			}
			for _, key := range []string{"items", "additionalProperties", "allOf", "anyOf", "oneOf", "if", "then", "else"} {
				if child, ok := value[key]; ok {
					walk(child, where+"."+key)
				}
			}
		}
	}
	walk(node, where)
	return found
}
