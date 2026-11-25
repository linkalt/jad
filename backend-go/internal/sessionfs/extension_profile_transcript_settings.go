package sessionfs

import (
	"encoding/json"
	"strings"
)

// Limits of tools.extension.profile_transcript: default, smallest and largest value of each key.
const (
	defaultProfileTranscriptResponseMaxBytes int64 = 64 * 1024
	minProfileTranscriptResponseMaxBytes     int64 = 1024
	defaultProfileTranscriptLineMaxBytes     int64 = 16 * 1024 * 1024
	minProfileTranscriptLineMaxBytes         int64 = 1024
	maxProfileTranscriptLineMaxBytes         int64 = 256 * 1024 * 1024
	defaultProfileTranscriptScanMaxBytes     int64 = 256 * 1024 * 1024
	minProfileTranscriptScanMaxBytes         int64 = 1024
	maxProfileTranscriptScanMaxBytes         int64 = 4 * 1024 * 1024 * 1024
	defaultProfileTranscriptSuggestMax       int64 = 20
	maxProfileTranscriptSuggestMax           int64 = 500
	defaultProfileTranscriptTimeoutMs        int64 = 30_000
	minProfileTranscriptTimeoutMs            int64 = 100
	defaultProfileTranscriptPreviewBytes     int64 = 200
	minProfileTranscriptPreviewBytes         int64 = 32
	maxProfileTranscriptPreviewBytes         int64 = 64 * 1024
	defaultProfileTranscriptValueBytes       int64 = 80
	minProfileTranscriptValueBytes           int64 = 16
	maxProfileTranscriptValueBytes           int64 = 64 * 1024
	defaultProfileTranscriptMaxListEntries   int64 = 100
	maxProfileTranscriptMaxListEntries       int64 = 5000
	defaultProfileTranscriptMaxDetailBytes   int64 = 16 * 1024
	minProfileTranscriptMaxDetailBytes       int64 = 1024
	// defaultProfileTranscriptIndexCacheEntries is how many transcripts' turn tables the process
	// keeps; a table is 16 bytes per turn.
	defaultProfileTranscriptIndexCacheEntries int64 = 32
	maxProfileTranscriptIndexCacheEntries     int64 = 4096
)

var extensionProfileTranscriptKeys = []string{
	"response_max_bytes", "line_max_bytes", "scan_max_bytes", "suggest_max", "timeout_ms",
	"preview_bytes", "value_bytes", "max_list_entries", "max_detail_bytes", "index_cache_entries",
	"allow_other_reasoning", "allow_children", "allow_file",
}

// ExtensionProfileTranscriptSettings holds the limits and switches of extension.profile_transcript,
// the read-only, part-addressed view of a profile's messages files. A nil pointer in SessionConfig
// means the tool is not configured. It is also used by the remote API and the exec helper.
type ExtensionProfileTranscriptSettings struct {
	// Policy is the read path rules (session_files.paths): a transcript they deny is not read.
	Policy           NativePathPolicy
	ResponseMaxBytes int64
	LineMaxBytes     int64
	ScanMaxBytes     int64
	SuggestMax       int64
	TimeoutMs        int64
	PreviewBytes     int64
	ValueBytes       int64
	MaxListEntries   int64
	MaxDetailBytes   int64
	// IndexCacheEntries is how many transcripts' turn tables are kept between calls, so a call
	// parses only what was appended since; 0 parses the whole file every call.
	IndexCacheEntries int64
	// AllowOtherReasoning shows the reasoning of another profile. Off by default: reasoning is
	// private planning.
	AllowOtherReasoning bool
	// AllowChildren lets a sub-agent use the tool. Off by default.
	AllowChildren bool
	// AllowFile lets a call read a transcript by file:// path; the path must pass the read path
	// rules. Off by default.
	AllowFile bool
	// Remotes are the remote bindings the tool may read with remote:<name>/...; the catalog sets
	// them from remote_keys. It is not a key.
	Remotes []string `json:"-"`
	// HidePaths leaves file paths out of every result. It is not a key: the remote API sets it.
	HidePaths bool `json:"-"`
}

// normalizeExtensionProfileTranscriptSettings reads tools.extension.profile_transcript. It is nil
// when the key is absent.
func normalizeExtensionProfileTranscriptSettings(setting map[string]json.RawMessage, settingPath string, readPolicy NativePathPolicy) (*ExtensionProfileTranscriptSettings, error) {
	raw, exists, err := extensionProfileSection(setting, settingPath, "profile_transcript")
	if err != nil || !exists {
		return nil, err
	}
	return normalizeProfileTranscriptSection(raw, settingPath, readPolicy)
}

func normalizeProfileTranscriptSection(raw json.RawMessage, settingPath string, readPolicy NativePathPolicy) (*ExtensionProfileTranscriptSettings, error) {
	const section = "tools.extension.profile_transcript"
	fields, err := checkExtensionSectionKeys(raw, section, settingPath, extensionProfileTranscriptKeys)
	if err != nil {
		return nil, err
	}
	settings := &ExtensionProfileTranscriptSettings{Policy: readPolicy}
	for _, field := range []struct {
		target             *int64
		name               string
		fallback, min, max int64
	}{
		{&settings.ResponseMaxBytes, "response_max_bytes", defaultProfileTranscriptResponseMaxBytes, minProfileTranscriptResponseMaxBytes, maxNativeToolBytes},
		{&settings.LineMaxBytes, "line_max_bytes", defaultProfileTranscriptLineMaxBytes, minProfileTranscriptLineMaxBytes, maxProfileTranscriptLineMaxBytes},
		{&settings.ScanMaxBytes, "scan_max_bytes", defaultProfileTranscriptScanMaxBytes, minProfileTranscriptScanMaxBytes, maxProfileTranscriptScanMaxBytes},
		{&settings.SuggestMax, "suggest_max", defaultProfileTranscriptSuggestMax, 0, maxProfileTranscriptSuggestMax},
		{&settings.TimeoutMs, "timeout_ms", defaultProfileTranscriptTimeoutMs, minProfileTranscriptTimeoutMs, maxToolTimeoutMs},
		{&settings.PreviewBytes, "preview_bytes", defaultProfileTranscriptPreviewBytes, minProfileTranscriptPreviewBytes, maxProfileTranscriptPreviewBytes},
		{&settings.ValueBytes, "value_bytes", defaultProfileTranscriptValueBytes, minProfileTranscriptValueBytes, maxProfileTranscriptValueBytes},
		{&settings.MaxListEntries, "max_list_entries", defaultProfileTranscriptMaxListEntries, 1, maxProfileTranscriptMaxListEntries},
		{&settings.MaxDetailBytes, "max_detail_bytes", defaultProfileTranscriptMaxDetailBytes, minProfileTranscriptMaxDetailBytes, maxNativeToolBytes},
		{&settings.IndexCacheEntries, "index_cache_entries", defaultProfileTranscriptIndexCacheEntries, 0, maxProfileTranscriptIndexCacheEntries},
	} {
		if *field.target, err = configuredInteger(fields, field.name, field.fallback, field.min, field.max, settingPath, section); err != nil {
			return nil, err
		}
	}
	for _, field := range []struct {
		target *bool
		name   string
	}{
		{&settings.AllowOtherReasoning, "allow_other_reasoning"},
		{&settings.AllowChildren, "allow_children"},
		{&settings.AllowFile, "allow_file"},
	} {
		if value, has := fields[field.name]; has && strings.TrimSpace(string(value)) != "null" {
			if json.Unmarshal(value, field.target) != nil {
				return nil, configError("%s: %s.%s must be a boolean", settingPath, section, field.name)
			}
		}
	}
	return settings, nil
}

// RemoteAPIProfileTranscriptSettings are the settings of profile_transcript the remote API runs
// for a token: the defaults of an empty section, no file:// reads, and no file path in a result.
func RemoteAPIProfileTranscriptSettings() (ExtensionProfileTranscriptSettings, error) {
	settings, err := normalizeProfileTranscriptSection(json.RawMessage("{}"), "remote api", NativePathPolicy{})
	if err != nil {
		return ExtensionProfileTranscriptSettings{}, err
	}
	settings.AllowFile, settings.HidePaths = false, true
	return *settings, nil
}
