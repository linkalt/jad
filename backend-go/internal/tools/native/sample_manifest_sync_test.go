package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/tools"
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
