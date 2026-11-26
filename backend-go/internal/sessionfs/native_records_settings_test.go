package sessionfs

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeNativeRecordsSettingsDefaultsAndSelectors(t *testing.T) {
	cwd := t.TempDir()
	defaults, err := normalizeExtensionRecordsSettings(map[string]json.RawMessage{
		"tools": json.RawMessage(`{"extension":{"records":{}}}`),
	}, "/session/setting.json", cwd, "")
	if err != nil {
		t.Fatalf("normalize default records settings: %v", err)
	}
	if defaults.StorageDir != filepath.Join(cwd, ".records") || defaults.MaxTypes != 64 || defaults.MaxRecordsPerType != 1_000 || defaults.MaxTotalRecords != 10_000 || defaults.ListLimit != 20 || defaults.MaxListLimit != 100 || defaults.DefaultListPerType != 3 || defaults.MaxCursors != 1_000 || defaults.CursorTTLMS != 86_400_000 || defaults.MaxQueryBytes != 1024 {
		t.Fatalf("records defaults = %+v", defaults)
	}

	settings, err := normalizeExtensionRecordsSettings(map[string]json.RawMessage{
		"tools": json.RawMessage(`{"extension":{"records":{"storage_dir":"state/records","allowed_types":["task","task","note"],"list_limit":2,"default_list_per_type":5,"max_list_limit":3,"max_query_bytes":65536}}}`),
	}, "/session/setting.json", cwd, "")
	if err != nil {
		t.Fatalf("normalize configured records settings: %v", err)
	}
	if settings.StorageDir != filepath.Join(cwd, "state", "records") || settings.ListLimit != 2 || settings.MaxListLimit != 3 || settings.DefaultListPerType != 5 || settings.MaxQueryBytes != 65536 || !reflect.DeepEqual(settings.AllowedTypes, []string{"task", "note"}) {
		t.Fatalf("configured records settings = %+v", settings)
	}
}

func TestNormalizeNativeRecordsSettingsRejectsInvalidPolicies(t *testing.T) {
	cwd := t.TempDir()
	for _, raw := range []string{
		`{"storage_path":"records"}`,
		`{"list_limit":4,"max_list_limit":3}`,
		`{"max_record_bytes":100,"max_total_bytes":10}`,
		`{"default_list_per_type":0}`,
		`{"default_list_per_type":-1}`,
		`{"default_list_per_type":"3"}`,
		`{"default_list_per_type":1.5}`,
		`{"default_list_per_type":101}`,
		`{"max_query_bytes":0}`,
		`{"max_query_bytes":65537}`,
		`{"allowed_types":["../escape"]}`,
		`{"allowed_types":null}`,
	} {
		_, err := normalizeExtensionRecordsSettings(map[string]json.RawMessage{
			"tools": json.RawMessage(`{"extension":{"records":` + raw + `}}`),
		}, "/session/setting.json", cwd, "")
		if err == nil || !strings.Contains(err.Error(), "tools.extension.records") {
			t.Errorf("normalize invalid records policy %s error = %v", raw, err)
		}
	}
}

func TestNormalizeNativeRecordsSettingsDefaultListPerType(t *testing.T) {
	cwd := t.TempDir()
	for raw, want := range map[string]int64{`{"default_list_per_type":null}`: 3, `{"default_list_per_type":1}`: 1, `{"default_list_per_type":100}`: 100} {
		settings, err := normalizeExtensionRecordsSettings(map[string]json.RawMessage{
			"tools": json.RawMessage(`{"extension":{"records":` + raw + `}}`),
		}, "/session/setting.json", cwd, "")
		if err != nil || settings.DefaultListPerType != want {
			t.Errorf("%s: got %+v, %v; want %d", raw, settings, err, want)
		}
	}
}
