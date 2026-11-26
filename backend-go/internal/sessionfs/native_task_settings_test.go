package sessionfs

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeNativeTaskSettingsDefaultsAndOverrides(t *testing.T) {
	cwd := t.TempDir()
	defaultSettings, err := normalizeExtensionTaskSettings(map[string]json.RawMessage{}, "/session/setting.json", cwd, "")
	if err != nil {
		t.Fatalf("normalize defaults: %v", err)
	}
	if defaultSettings != nil {
		t.Fatalf("task settings without tools = %+v, want nil", defaultSettings)
	}

	settings, err := normalizeExtensionTaskSettings(map[string]json.RawMessage{
		"tools": json.RawMessage(`{"extension":{"task":{"max_tasks":12,"list_limit":2,"max_list_limit":3,"storage_dir":"plans"}}}`),
	}, "/session/setting.json", cwd, filepath.Join(cwd, "tool-data"))
	if err != nil {
		t.Fatalf("normalize configured task settings: %v", err)
	}
	if settings.MaxTasks != 12 || settings.ListLimit != 2 || settings.MaxListLimit != 3 || settings.MaxTitleChars != defaultNativeTaskMaxTitle {
		t.Fatalf("normalized task limits = %+v", settings)
	}
	if settings.MaxBatchOps != 20 {
		t.Fatalf("default max_batch_ops = %d, want 20", settings.MaxBatchOps)
	}
	if settings.MaxDataExtBytes != DefaultNativeTaskMaxDataExtBytes || settings.MaxDataExtDepth != DefaultNativeTaskMaxDataExtDepth ||
		settings.MaxFilterPatterns != DefaultNativeTaskMaxFilterPatterns || settings.MaxFilterBytes != DefaultNativeTaskMaxFilterBytes {
		t.Fatalf("default data_ext/filter limits = %+v", settings)
	}
	if settings.StorageDir != filepath.Join(cwd, "plans") {
		t.Fatalf("task storage dir = %q", settings.StorageDir)
	}

	for raw, want := range map[string]int64{`{"max_batch_ops":1}`: 1, `{"max_batch_ops":50}`: 50, `{"max_batch_ops":200}`: 200} {
		settings, err = normalizeExtensionTaskSettings(map[string]json.RawMessage{
			"tools": json.RawMessage(`{"extension":{"task":` + raw + `}}`),
		}, "/session/setting.json", cwd, "")
		if err != nil || settings.MaxBatchOps != want {
			t.Fatalf("task settings %s: max_batch_ops = %+v, error = %v, want %d", raw, settings, err, want)
		}
	}

	absolute := filepath.Join(cwd, "absolute-tasks")
	settings, err = normalizeExtensionTaskSettings(map[string]json.RawMessage{
		"tools": json.RawMessage(`{"extension":{"task":{"storage_dir":"` + absolute + `"}}}`),
	}, "/session/setting.json", cwd, "")
	if err != nil || settings.StorageDir != absolute {
		t.Fatalf("absolute storage_dir = %+v, error = %v", settings, err)
	}
}

func TestNormalizeNativeTaskSettingsRejectsInvalidPolicies(t *testing.T) {
	cwd := t.TempDir()
	for _, raw := range []string{
		`{"storage_path":"tasks.json"}`,
		`{"max_documents":4}`,
		`{"max_document_chars":100}`,
		`{"unknown":1}`,
		`{"max_tasks":0}`,
		`{"list_limit":501}`,
		`{"list_limit":3,"max_list_limit":2}`,
		`{"storage_dir":"  "}`,
		`{"max_batch_ops":0}`,
		`{"max_batch_ops":201}`,
		`{"max_batch_ops":"20"}`,
		`{"max_batch_ops":1.5}`,
		`{"max_data_ext_bytes":0}`,
		`{"max_data_ext_bytes":1048577}`,
		`{"max_data_ext_depth":0}`,
		`{"max_data_ext_depth":65}`,
		`{"max_filter_patterns":0}`,
		`{"max_filter_patterns":129}`,
		`{"max_filter_bytes":0}`,
		`{"max_filter_bytes":16385}`,
		`{"max_filter_bytes":"512"}`,
	} {
		_, err := normalizeExtensionTaskSettings(map[string]json.RawMessage{
			"tools": json.RawMessage(`{"extension":{"task":` + raw + `}}`),
		}, "/session/setting.json", cwd, "")
		if err == nil || !strings.Contains(err.Error(), "tools.extension.task") {
			t.Errorf("invalid task policy %s error = %v", raw, err)
		}
	}
}

func TestNormalizeNativeTaskSettingsDataExtAndFilterLimits(t *testing.T) {
	cwd := t.TempDir()
	settings, err := normalizeExtensionTaskSettings(map[string]json.RawMessage{
		"tools": json.RawMessage(`{"extension":{"task":{"max_data_ext_bytes":1048576,"max_data_ext_depth":64,"max_filter_patterns":128,"max_filter_bytes":16384}}}`),
	}, "/session/setting.json", cwd, "")
	if err != nil {
		t.Fatalf("normalize data_ext/filter limits: %v", err)
	}
	if settings.MaxDataExtBytes != 1048576 || settings.MaxDataExtDepth != 64 || settings.MaxFilterPatterns != 128 || settings.MaxFilterBytes != 16384 {
		t.Fatalf("data_ext/filter limits = %+v", settings)
	}
}
