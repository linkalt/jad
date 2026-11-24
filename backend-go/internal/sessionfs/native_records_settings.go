package sessionfs

import (
	"encoding/json"
	"regexp"
)

const (
	defaultNativeRecordsStorageDir               = ".records"
	defaultNativeRecordsMaxTypes           int64 = 64
	defaultNativeRecordsMaxRecords         int64 = 1_000
	defaultNativeRecordsMaxTotal           int64 = 10_000
	defaultNativeRecordsRecordBytes        int64 = 256 * 1024
	defaultNativeRecordsTotalBytes         int64 = 64 * 1024 * 1024
	defaultNativeRecordsListLimit          int64 = 20
	defaultNativeRecordsMaxListLimit       int64 = 100
	defaultNativeRecordsDefaultListPerType int64 = 3
	defaultNativeRecordsListBytes          int64 = 64 * 1024
	defaultNativeRecordsScanRecords        int64 = 2_000
	defaultNativeRecordsScanBytes          int64 = 8 * 1024 * 1024
	defaultNativeRecordsFilterFields       int64 = 8
	defaultNativeRecordsFilterDepth        int64 = 8
	defaultNativeRecordsJSONDepth          int64 = 32
	defaultNativeRecordsMaxCursors         int64 = 1_000
	defaultNativeRecordsCursorTTL          int64 = 24 * 60 * 60 * 1000
	defaultNativeRecordsCursorBytes        int64 = 64 * 1024
	defaultNativeRecordsQueryBytes         int64 = 1024
	maxNativeRecordsQueryBytes             int64 = 64 * 1024
	maxNativeRecordsCount                  int64 = 100_000
	maxNativeRecordsTotalRecords           int64 = 10_000_000
	maxNativeRecordsBytes                  int64 = 10 * 1024 * 1024
	maxNativeRecordsTotalBytes             int64 = maxNativeRecordsBytes * 100
	maxNativeRecordsFilterFields           int64 = 64
	maxNativeRecordsFilterDepth            int64 = 32
	maxNativeRecordsJSONDepth              int64 = 128
	maxNativeRecordsCursorTTL              int64 = 30 * 24 * 60 * 60 * 1000
)

var (
	nativeRecordsTypePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
)

// NativeRecordsSettings contains storage and query bounds for
// native.records.
type NativeRecordsSettings struct {
	StorageDir        string
	MaxTypes          int64
	MaxRecordsPerType int64
	MaxTotalRecords   int64
	MaxRecordBytes    int64
	MaxTotalBytes     int64
	ListLimit         int64
	MaxListLimit      int64
	// DefaultListPerType caps the records per type of the no-parameter overview.
	DefaultListPerType int64
	MaxListBytes       int64
	MaxScanRecords     int64
	MaxScanBytes       int64
	MaxFilterFields    int64
	MaxFilterDepth     int64
	MaxJSONDepth       int64
	MaxCursors         int64
	CursorTTLMS        int64
	MaxCursorBytes     int64
	// MaxQueryBytes bounds the total bytes of the raw filter patterns of one records
	// tool call. MaxFilterFields bounds their count.
	MaxQueryBytes int64
	AllowedTypes  []string
}

// nativeRecordsKeys are the keys of tools.native.records.
var nativeRecordsKeys = []string{"storage_dir", "max_types", "max_records_per_type", "max_total_records", "max_record_bytes", "max_total_bytes", "list_limit", "default_list_per_type", "max_list_limit", "max_list_bytes", "max_scan_records", "max_scan_bytes", "max_filter_fields", "max_filter_depth", "max_json_depth", "max_cursors", "cursor_ttl_ms", "max_cursor_bytes", "max_query_bytes", "allowed_types"}

func normalizeNativeRecordsSettings(setting map[string]json.RawMessage, settingPath, cwd, toolStorageDir string) (*NativeRecordsSettings, error) {
	nativeRaw, exists, err := nativeEnvelope(setting, settingPath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	nativeFields, err := decodeConfigObject(nativeRaw, settingPath+": tools.native")
	if err != nil {
		return nil, err
	}
	recordsRaw, exists := nativeFields["records"]
	if !exists {
		return nil, nil
	}
	fields, err := decodeConfigObject(recordsRaw, settingPath+": tools.native.records")
	if err != nil {
		return nil, err
	}
	for key := range fields {
		if key == "storage_path" {
			return nil, configError("%s: tools.native.records.storage_path was removed; use storage_dir", settingPath)
		}
		if !containsString(nativeRecordsKeys, key) {
			return nil, configError("%s: tools.native.records.%s is not supported", settingPath, key)
		}
	}

	settings := &NativeRecordsSettings{}
	if settings.MaxTypes, err = configuredInteger(fields, "max_types", defaultNativeRecordsMaxTypes, 1, maxNativeRecordsCount, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxRecordsPerType, err = configuredInteger(fields, "max_records_per_type", defaultNativeRecordsMaxRecords, 1, maxNativeRecordsCount, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxTotalRecords, err = configuredInteger(fields, "max_total_records", defaultNativeRecordsMaxTotal, 1, maxNativeRecordsTotalRecords, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxRecordBytes, err = configuredInteger(fields, "max_record_bytes", defaultNativeRecordsRecordBytes, 1, maxNativeRecordsBytes, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxTotalBytes, err = configuredInteger(fields, "max_total_bytes", defaultNativeRecordsTotalBytes, 1, maxNativeRecordsTotalBytes, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxListLimit, err = configuredInteger(fields, "max_list_limit", defaultNativeRecordsMaxListLimit, 1, maxNativeRecordsCount, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.ListLimit, err = configuredInteger(fields, "list_limit", defaultNativeRecordsListLimit, 1, defaultNativeRecordsMaxListLimit, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.DefaultListPerType, err = configuredInteger(fields, "default_list_per_type", defaultNativeRecordsDefaultListPerType, 1, defaultNativeRecordsMaxListLimit, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxListBytes, err = configuredInteger(fields, "max_list_bytes", defaultNativeRecordsListBytes, 1, maxNativeRecordsBytes, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxScanRecords, err = configuredInteger(fields, "max_scan_records", defaultNativeRecordsScanRecords, 1, maxNativeRecordsTotalRecords, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxScanBytes, err = configuredInteger(fields, "max_scan_bytes", defaultNativeRecordsScanBytes, 1, maxNativeRecordsTotalBytes, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxFilterFields, err = configuredInteger(fields, "max_filter_fields", defaultNativeRecordsFilterFields, 1, maxNativeRecordsFilterFields, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxFilterDepth, err = configuredInteger(fields, "max_filter_depth", defaultNativeRecordsFilterDepth, 1, maxNativeRecordsFilterDepth, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxJSONDepth, err = configuredInteger(fields, "max_json_depth", defaultNativeRecordsJSONDepth, 1, maxNativeRecordsJSONDepth, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxCursors, err = configuredInteger(fields, "max_cursors", defaultNativeRecordsMaxCursors, 1, maxNativeRecordsCount, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.CursorTTLMS, err = configuredInteger(fields, "cursor_ttl_ms", defaultNativeRecordsCursorTTL, 1, maxNativeRecordsCursorTTL, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxCursorBytes, err = configuredInteger(fields, "max_cursor_bytes", defaultNativeRecordsCursorBytes, 1, maxNativeRecordsBytes, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.MaxQueryBytes, err = configuredInteger(fields, "max_query_bytes", defaultNativeRecordsQueryBytes, 1, maxNativeRecordsQueryBytes, settingPath, "tools.native.records"); err != nil {
		return nil, err
	}
	if settings.ListLimit > settings.MaxListLimit || settings.MaxRecordBytes > settings.MaxTotalBytes {
		return nil, configError("%s: tools.native.records limits are incompatible", settingPath)
	}
	settings.StorageDir, err = normalizeNativeRecordsStorageDir(fields, cwd, toolStorageDir, settingPath)
	if err != nil {
		return nil, err
	}
	if raw, exists := fields["allowed_types"]; exists {
		var allowed []string
		if err := json.Unmarshal(raw, &allowed); err != nil || allowed == nil {
			return nil, configError("%s: tools.native.records.allowed_types must contain safe type names", settingPath)
		}
		seen := make(map[string]struct{}, len(allowed))
		settings.AllowedTypes = make([]string, 0, len(allowed))
		for _, name := range allowed {
			if !nativeRecordsTypePattern.MatchString(name) {
				return nil, configError("%s: tools.native.records.allowed_types must contain safe type names", settingPath)
			}
			if _, exists := seen[name]; !exists {
				settings.AllowedTypes = append(settings.AllowedTypes, name)
				seen[name] = struct{}{}
			}
		}
	}
	return settings, nil
}

func normalizeNativeRecordsStorageDir(fields map[string]json.RawMessage, cwd, toolStorageDir, settingPath string) (string, error) {
	return normalizeToolStorageSubdir(fields, defaultNativeRecordsStorageDir, cwd, toolStorageDir, "tools.native.records.storage_dir", settingPath)
}
