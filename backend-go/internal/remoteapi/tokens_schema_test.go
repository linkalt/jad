package remoteapi

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const schemaTestHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// The JSON Schema of the token table (sample/schemes/remotes/tokens.schema.json) and ParseTokens
// must take and refuse the same tables.
func TestTokensSchemaAgreesWithParseTokens(t *testing.T) {
	schema, err := jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "..", "sample", "schemes", "remotes", "tokens.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	row := func(extra string) string {
		return `{"tokens":[{"id":"box","sha256":"` + schemaTestHash + `","workspace":"w1"` + extra + `}]}`
	}
	cases := []struct {
		name  string
		table string
		valid bool
	}{
		{"minimal", row(``), true},
		{"empty table", `{"tokens":[]}`, true},
		{"full", `{"schema_version":1,"tokens":[{"id":"box","sha256":"` + strings.ToUpper(schemaTestHash) + `","workspace":"w1","expires":"2030-01-02T03:04:05Z","revoked":false,"profiles":["main/review/*"],"actions":["message","subagent","status","stop","transcripts","profile"],"max_hops":2}]}`, true},
		{"agents key", row(`,"agents":["main/review/*/x"]`), false},
		{"missing workspace", `{"tokens":[{"id":"box","sha256":"` + schemaTestHash + `"}]}`, false},
		{"bad workspace", `{"tokens":[{"id":"box","sha256":"` + schemaTestHash + `","workspace":"-w"}]}`, false},
		{"unknown action", row(`,"actions":["agents"]`), false},
		{"short sha256", `{"tokens":[{"id":"box","sha256":"abc","workspace":"w1"}]}`, false},
		{"bad id", `{"tokens":[{"id":"_box","sha256":"` + schemaTestHash + `","workspace":"w1"}]}`, false},
		{"negative max_hops", row(`,"max_hops":-1`), false},
		{"colon glob", row(`,"profiles":["w1:s/c/p"]`), false},
		{"class glob", row(`,"profiles":["s/[ab]/p"]`), false},
		{"blank glob", row(`,"profiles":[" "]`), false},
		{"unknown key", row(`,"extra":1`), false},
		{"bad schema_version", `{"schema_version":2,"tokens":[]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var value any
			if err := json.Unmarshal([]byte(tc.table), &value); err != nil {
				t.Fatal(err)
			}
			schemaErr := schema.Validate(value)
			_, parseErr := ParseTokens([]byte(tc.table))
			if (schemaErr == nil) != tc.valid {
				t.Errorf("schema valid = %v, want %v: %v", schemaErr == nil, tc.valid, schemaErr)
			}
			if (parseErr == nil) != tc.valid {
				t.Errorf("ParseTokens valid = %v, want %v: %v", parseErr == nil, tc.valid, parseErr)
			}
		})
	}
}
