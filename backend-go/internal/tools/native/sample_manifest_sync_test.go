package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

// self is named in the path description of both copies of the profile schema, and the schema accepts it.
func TestProfileSchemaNamesSelfInBothCopies(t *testing.T) {
	validator, err := tools.CompileSchema(profileInputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if issues, err := validator.Validate([]byte(`{"action":"info","path":"self"}`)); err != nil || len(issues) != 0 {
		t.Fatalf("path self was refused by the schema: %v %v", issues, err)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Tools []tools.Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
		t.Fatalf("profile.json: %v, %d tools", err, len(document.Tools))
	}
	copies := map[string]json.RawMessage{"in code": profileInputSchema, "sample": document.Tools[0].InputSchema}
	for name, schema := range copies {
		var parsed struct {
			Properties struct {
				Path struct {
					Description string `json:"description"`
				} `json:"path"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(schema, &parsed); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(parsed.Properties.Path.Description, "Omit it, or give self, for your own profile.") {
			t.Errorf("the %s path description does not name self: %q", name, parsed.Properties.Path.Description)
		}
	}
}

// The sample manifests of the profile, profile_message, transcripts and exec tools carry the same input schema
// as the Go code (the catalog refuses a mismatch; for exec it also accepts older schemas, so
// only this catches a stale sample); this pins them so an edit to one shows up here.
func TestProfileTranscriptsAndExecManifestsMatchTheGoSchemas(t *testing.T) {
	for _, tc := range []struct {
		dir, file string
		schema    json.RawMessage
	}{
		{"native", "profile.json", profileInputSchema},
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
