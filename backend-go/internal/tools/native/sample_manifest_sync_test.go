package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

// The sample manifests of the profile_info, profile_message, transcripts and exec tools carry the same input schema
// as the Go code (the catalog refuses a mismatch; for exec it also accepts older schemas, so
// only this catches a stale sample); this pins them so an edit to one shows up here.
func TestProfileTranscriptsAndExecManifestsMatchTheGoSchemas(t *testing.T) {
	for _, tc := range []struct {
		dir, file string
		schema    json.RawMessage
	}{
		{"extension", "transcripts.json", transcriptsInputSchema},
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

// Every sample manifest carries the input schema of its Go constant, byte-for-meaning: the catalog
// refuses a mismatch for most tools, and for the tools that accept older schemas only this catches a
// stale sample. The table covers exactly the 20 manifests of allSampleManifestPaths.
func TestAllSampleManifestsMatchTheGoSchemas(t *testing.T) {
	table := map[string]json.RawMessage{
		sampleManifestPath("native", "async"):               asyncInputSchema,
		sampleManifestPath("native", "code_context"):        codeContextInputSchema,
		sampleManifestPath("native", "exec"):                execInputSchema,
		sampleManifestPath("native", "load_tool"):           loadToolInputSchema,
		sampleManifestPath("native", "profile_message"):     profileMessageInputSchema,
		sampleManifestPath("native", "read_image"):          readImageInputSchema,
		sampleManifestPath("native", "records"):             recordsInputSchema,
		sampleManifestPath("native", "request_draft"):       requestDraftInputSchema,
		sampleManifestPath("native", "skill"):               skillInputSchema,
		sampleManifestPath("native", "subagent"):            subagentInputSchema,
		sampleManifestPath("native", "task"):                taskInputSchema,
		sampleManifestPath("native", "tool_smith"):          toolSmithInputSchema,
		sampleManifestPath("extension", "decide_systemone"): extension.DecideSystemoneInputSchema,
		sampleManifestPath("extension", "lsp"):              lspInputSchema,
		sampleManifestPath("extension", "web_search"):       extension.WebSearchInputSchema,
		sampleManifestPath("extension", "transcript"):       transcriptInputSchema,
		sampleManifestPath("extension", "transcripts"):      transcriptsInputSchema,
		sampleManifestPath("extension", "profile_info"):     profileInfoInputSchema,
		sampleManifestPath("extension", "profile_action"):   profileActionInputSchema,
		sampleManifestPath("extension", "profile_edit"):     profileEditInputSchema,
	}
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
		same, err := sameJSON(document.Tools[0].InputSchema, schema)
		if err != nil || !same {
			t.Errorf("%s inputSchema differs from the in-code schema (err %v)", path, err)
		}
	}
}
