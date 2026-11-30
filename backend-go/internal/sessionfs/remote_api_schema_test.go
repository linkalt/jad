package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The schema documents listen_unix_mode as the range 384-438 and says that a group or
// other write bit is refused. Each mode in that range must get the answer the description
// states: refused exactly when mode & 0o022 is set.
func TestRemoteAPIListenUnixModeSchemaMatchesTheLoader(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "schemes", "settings", "root-setting.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Properties map[string]struct {
					Minimum     int    `json:"minimum"`
					Maximum     int    `json:"maximum"`
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	mode := schema.Properties["server"].Properties["remote_api"].Properties["listen_unix_mode"]
	if mode.Minimum != 384 || mode.Maximum != 438 {
		t.Fatalf("listen_unix_mode range = %d-%d, want 384-438", mode.Minimum, mode.Maximum)
	}
	if !strings.Contains(mode.Description, "group or other write") {
		t.Fatalf("listen_unix_mode description does not say group or other write is refused: %q", mode.Description)
	}
	for value := mode.Minimum; value <= mode.Maximum; value++ {
		_, err := remoteAPI(t, `{"enabled":true,"tokens_file":"t.json","listen_unix":"/run/jad.sock","listen_unix_mode":`+strconv.Itoa(value)+`}`)
		refused := value&0o022 != 0
		if refused != (err != nil) {
			t.Fatalf("listen_unix_mode %d (%#o): refused = %v, want %v (err %v)", value, value, err != nil, refused, err)
		}
	}
}

// The schema and the loader take the same remote_api keys: every key of the loader is a schema
// property and the reverse, and allow_insecure_tcp is a boolean in both.
func TestRemoteAPISchemaAgreesWithTheLoaderOnAllowInsecureTCP(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "schemes", "settings", "root-setting.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Server struct {
				Properties struct {
					RemoteAPI struct {
						Properties map[string]struct {
							Type    string `json:"type"`
							Default any    `json:"default"`
						} `json:"properties"`
					} `json:"remote_api"`
				} `json:"properties"`
			} `json:"server"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	properties := schema.Properties.Server.Properties.RemoteAPI.Properties
	for _, key := range remoteAPIKeys {
		if _, ok := properties[key]; !ok {
			t.Errorf("the loader reads server.remote_api.%s, the schema has no property for it", key)
		}
	}
	for key := range properties {
		if !containsString(remoteAPIKeys, key) {
			t.Errorf("the schema lists server.remote_api.%s, the loader refuses it", key)
		}
	}
	if p := properties["allow_insecure_tcp"]; p.Type != "boolean" || p.Default != false {
		t.Fatalf("allow_insecure_tcp schema = %+v, want a boolean defaulting to false", p)
	}
	root := compileSchema(t, "settings/root-setting.schema.json")
	for text, want := range map[string]bool{
		`{"server":{"remote_api":{"enabled":true,"tokens_file":"t.json","allow_insecure_tcp":true}}}`:  true,
		`{"server":{"remote_api":{"enabled":true,"tokens_file":"t.json","allow_insecure_tcp":"yes"}}}`: false,
	} {
		if got := schemaAccepts(t, root, text); got != want {
			t.Errorf("%s: schema accepts = %v, want %v", text, got, want)
		}
	}
}

// expose_ephemeral_runs is a boolean in both the schema and the loader, off by default, and the
// schema says what it shows.
func TestRemoteAPISchemaAgreesWithTheLoaderOnExposeEphemeralRuns(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "schemes", "settings", "root-setting.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Server struct {
				Properties struct {
					RemoteAPI struct {
						Description string `json:"description"`
						Properties  map[string]struct {
							Type        string `json:"type"`
							Default     any    `json:"default"`
							Description string `json:"description"`
						} `json:"properties"`
					} `json:"remote_api"`
				} `json:"properties"`
			} `json:"server"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	remoteAPISchema := schema.Properties.Server.Properties.RemoteAPI
	property := remoteAPISchema.Properties["expose_ephemeral_runs"]
	if property.Type != "boolean" || property.Default != false || !strings.Contains(property.Description, "persist_runs") {
		t.Fatalf("expose_ephemeral_runs schema = %+v, want a boolean defaulting to false that names persist_runs", property)
	}
	if strings.Contains(remoteAPISchema.Description, "applies after a restart") {
		t.Fatalf("server.remote_api reloads without a restart, but its description says otherwise: %q", remoteAPISchema.Description)
	}
	root := compileSchema(t, "settings/root-setting.schema.json")
	for text, want := range map[string]bool{
		`{"server":{"remote_api":{"enabled":true,"tokens_file":"t.json"}}}`:                               true,
		`{"server":{"remote_api":{"enabled":true,"tokens_file":"t.json","expose_ephemeral_runs":true}}}`:  true,
		`{"server":{"remote_api":{"enabled":true,"tokens_file":"t.json","expose_ephemeral_runs":false}}}`: true,
		`{"server":{"remote_api":{"enabled":true,"tokens_file":"t.json","expose_ephemeral_runs":"yes"}}}`: false,
		`{"server":{"remote_api":{"enabled":true,"tokens_file":"t.json","expose_ephemeral_runs":1}}}`:     false,
	} {
		if got := schemaAccepts(t, root, text); got != want {
			t.Errorf("%s: schema accepts = %v, want %v", text, got, want)
		}
		settings, err := remoteAPI(t, strings.TrimSuffix(strings.TrimPrefix(text, `{"server":{"remote_api":`), `}}`))
		if (err == nil) != want {
			t.Errorf("%s: loader error = %v, want accepted = %v", text, err, want)
		}
		if want && err == nil && settings.ExposeEphemeralRuns != strings.Contains(text, `"expose_ephemeral_runs":true`) {
			t.Errorf("%s: loaded %v", text, settings.ExposeEphemeralRuns)
		}
	}
	// The global.json schema reuses this block and no longer says every server setting waits for a restart.
	globalData, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "schemes", "settings", "global.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var global struct {
		Description string `json:"description"`
	}
	if err := json.Unmarshal(globalData, &global); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(global.Description, "server.remote_api reloads") {
		t.Fatalf("global.schema.json does not say server.remote_api reloads live: %q", global.Description)
	}
}

// remote.schema.json takes the binding keys the loader takes: the sample binding validates, and
// allow_insecure_tcp is a boolean there too.
func TestRemoteSchemaValidatesTheSampleBindingAndTheOptIn(t *testing.T) {
	remoteSchema := compileSchema(t, "remotes/remote.schema.json")
	sample, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "workspace-layout", "remotes", "build-box.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !schemaAccepts(t, remoteSchema, string(sample)) {
		t.Fatalf("the sample binding does not validate against remote.schema.json:\n%s", sample)
	}
	binding := func(extra string) string {
		return `{"schema_version":1,"kind":"remote","remote":{"url":"http://10.8.0.2:8787","workspace":"main"` + extra + `}}`
	}
	for extra, want := range map[string]bool{``: true, `,"allow_insecure_tcp":true`: true, `,"allow_insecure_tcp":false`: true, `,"allow_insecure_tcp":"true"`: false, `,"allow_insecure_tcp":1`: false} {
		if got := schemaAccepts(t, remoteSchema, binding(extra)); got != want {
			t.Errorf("binding%s: schema accepts = %v, want %v", extra, got, want)
		}
	}
}
