package sessionfs

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestRunStateCapsDefaultAndTakeBounds(t *testing.T) {
	if defaults := Defaults(); defaults.RunStateMaxFinished != 256 || defaults.RunStateMaxBytes != 32<<20 {
		t.Fatalf("defaults = %d runs, %d bytes; want 256 and 33554432", defaults.RunStateMaxFinished, defaults.RunStateMaxBytes)
	}
	for _, server := range []string{`{}`, `{"run_state_max_finished":null,"run_state_max_bytes":null}`} {
		if got := loadServerSetting(t, server); got.RunStateMaxFinished != 256 || got.RunStateMaxBytes != 32<<20 {
			t.Fatalf("%s = %d runs, %d bytes; want the defaults", server, got.RunStateMaxFinished, got.RunStateMaxBytes)
		}
	}
	for _, want := range []int{0, 1, 10000} {
		got := loadServerSetting(t, `{"run_state_max_finished":`+strconv.Itoa(want)+`}`)
		if got.RunStateMaxFinished != want {
			t.Fatalf("run_state_max_finished %d loaded as %d", want, got.RunStateMaxFinished)
		}
	}
	for _, want := range []int64{0, 1, 1 << 30} {
		got := loadServerSetting(t, `{"run_state_max_bytes":`+strconv.FormatInt(want, 10)+`}`)
		if got.RunStateMaxBytes != want {
			t.Fatalf("run_state_max_bytes %d loaded as %d", want, got.RunStateMaxBytes)
		}
	}
}

func TestRunStateCapsRefuseBadValues(t *testing.T) {
	for _, test := range []struct{ name, value, want string }{
		{"run_state_max_finished", "-1", "server.run_state_max_finished must be a safe integer between 0 and 10000"},
		{"run_state_max_finished", "10001", "server.run_state_max_finished must be a safe integer between 0 and 10000"},
		{"run_state_max_finished", "1.5", "server.run_state_max_finished"},
		{"run_state_max_finished", `"8"`, "server.run_state_max_finished"},
		{"run_state_max_bytes", "-1", "server.run_state_max_bytes must be a safe integer between 0 and 1073741824"},
		{"run_state_max_bytes", "1073741825", "server.run_state_max_bytes must be a safe integer between 0 and 1073741824"},
		{"run_state_max_bytes", `"1024"`, "server.run_state_max_bytes"},
	} {
		cwd := t.TempDir()
		writeServerSetting(t, cwd, `{"`+test.name+`":`+test.value+`}`)
		if _, err := loadServerSection(cwd); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s=%s: error = %v, want %q", test.name, test.value, err, test.want)
		}
	}
}

func TestRunStateCapsSchemaMatchesTheLoader(t *testing.T) {
	for _, test := range []struct {
		name   string
		accept map[string]bool
	}{
		{"run_state_max_finished", map[string]bool{"0": true, "256": true, "10000": true, "-1": false, "10001": false, "1.5": false, `"8"`: false}},
		{"run_state_max_bytes", map[string]bool{"0": true, "33554432": true, "1073741824": true, "-1": false, "1073741825": false, `"1024"`: false}},
		{"max_concurrent_runs", map[string]bool{"0": true, "64": true, "1024": true, "-1": false, "1025": false}},
	} {
		schema := compileSchema(t, "settings/root-setting.schema.json#/properties/server/properties/"+test.name)
		for raw, accept := range test.accept {
			if got := schemaAccepts(t, schema, raw); got != accept {
				t.Errorf("%s: schema accepts %s = %v, want %v", test.name, raw, got, accept)
			}
		}
	}
	defaults := schemaServerDefaults(t)
	if defaults["run_state_max_finished"] != float64(Defaults().RunStateMaxFinished) ||
		defaults["run_state_max_bytes"] != float64(Defaults().RunStateMaxBytes) ||
		defaults["max_concurrent_runs"] != float64(Defaults().MaxConcurrentRuns) {
		t.Fatalf("schema defaults = %v, want the loader's", defaults)
	}
}

// schemaServerDefaults reads the default of every server property of root-setting.schema.json.
func schemaServerDefaults(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("../../../sample/schemes/settings/root-setting.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Server struct {
				Properties map[string]struct {
					Default any `json:"default"`
				} `json:"properties"`
			} `json:"server"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	defaults := make(map[string]any)
	for name, property := range schema.Properties.Server.Properties {
		defaults[name] = property.Default
	}
	return defaults
}
