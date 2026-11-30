package sessionfs

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs/layouttest"
)

func normalizeAsync(t *testing.T, tools string) (*NativeAsyncSettings, error) {
	t.Helper()
	return normalizeNativeAsyncSettings(map[string]json.RawMessage{"tools": json.RawMessage(tools)}, "setting.json")
}

func TestNativeAsyncSettingsAbsentIsNil(t *testing.T) {
	for _, tools := range []string{`{}`, `{"native":{"exec":{}}}`} {
		settings, err := normalizeAsync(t, tools)
		if err != nil || settings != nil {
			t.Errorf("%s: settings = %+v, err = %v, want nil", tools, settings, err)
		}
	}
	if _, err := normalizeAsync(t, `{"native":null}`); err == nil || err.Error() != "setting.json: tools.native must be a JSON object" {
		t.Fatalf("null native: err = %v, want refusal", err)
	}
	if settings, err := normalizeNativeAsyncSettings(map[string]json.RawMessage{}, "setting.json"); settings != nil || err != nil {
		t.Fatalf("no tools: %+v, %v", settings, err)
	}
}

func TestNativeAsyncSettingsEmptyObjectUsesDefaults(t *testing.T) {
	settings, err := normalizeAsync(t, `{"native":{"async":{}}}`)
	if err != nil || settings == nil {
		t.Fatalf("settings = %+v, err = %v", settings, err)
	}
	if settings.Config != asyncmgr.DefaultConfig() {
		t.Fatalf("config = %+v, want defaults %+v", settings.Config, asyncmgr.DefaultConfig())
	}
}

func TestNativeAsyncSettingsEveryKeyOverridesAndNullKeepsDefault(t *testing.T) {
	settings, err := normalizeAsync(t, `{"native":{"async":{"max_handles":3,"max_handles_total":9,"default_wait_ms":6,"max_wait_ms":60,"min_wait_ms":7,"wait_max_signals":4,"list_default_limit":5,"list_max_limit":25,"summary_max_bytes":100,"status_summary_max_bytes":200,"response_max_bytes":4000,"keep_finished":7,"retention_days":0,"unread_max":8,"unread_ttl_days":0,"stop_wait_ms":0,"sse_max_ids":4,"index_flush_ms":0,"peer_check_ms":0,"result_max_total_bytes":0,"waiting_conversation":{"enabled":false,"min_wait_ms":10}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := asyncmgr.Config{MaxHandles: 3, MaxHandlesTotal: 9, DefaultWaitMs: 6, MaxWaitMs: 60, MinWaitMs: 7,
		WaitMaxSignals: 4, ListDefaultLimit: 5, ListMaxLimit: 25, SummaryMaxBytes: 100, StatusSummaryBytes: 200, ResponseMaxBytes: 4000,
		KeepFinished: 7, RetentionDays: 0, UnreadMax: 8, UnreadTTLDays: 0, StopWaitMs: 0, SSEMaxIDs: 4,
		LatestBytes: 500, LatestLines: 3, LatestTotalBytes: 2000, LatestValueBytes: 80, LatestScanMaxBytes: 8 << 20,
		WaitingConversation: asyncmgr.WaitingConversationConfig{Enabled: false, MinWaitMs: 10}}
	if settings.Config != want {
		t.Fatalf("config = %+v, want %+v", settings.Config, want)
	}
	nulled, err := normalizeAsync(t, `{"native":{"async":{"max_handles":null}}}`)
	if err != nil || nulled.Config.MaxHandles != 16 {
		t.Fatalf("null key: %+v, %v", nulled, err)
	}
}

func TestNativeAsyncMinWaitMsSetting(t *testing.T) {
	if got := asyncmgr.DefaultConfig().MinWaitMs; got != 10_000 {
		t.Fatalf("default min_wait_ms = %d, want 10000", got)
	}
	ok := map[string]int64{
		`{}`:                   10_000,
		`{"min_wait_ms":null}`: 10_000,
		`{"min_wait_ms":0}`:    0,
		`{"min_wait_ms":250}`:  250,
		`{"min_wait_ms":21600000,"max_wait_ms":21600000}`: 21_600_000,
		// A cap that was valid before the floor existed still loads; the cap wins at run time.
		`{"default_wait_ms":1000,"max_wait_ms":5000}`: 10_000,
		`{"default_wait_ms":1,"max_wait_ms":1}`:       10_000,
		// The nested waiting_conversation floor is a separate setting.
		`{"waiting_conversation":{"min_wait_ms":20}}`: 10_000,
	}
	for body, want := range ok {
		settings, err := normalizeAsync(t, `{"native":{"async":`+body+`}}`)
		if err != nil {
			t.Errorf("%s: %v", body, err)
			continue
		}
		if settings.Config.MinWaitMs != want {
			t.Errorf("%s: min_wait_ms = %d, want %d", body, settings.Config.MinWaitMs, want)
		}
	}
	nested, err := normalizeAsync(t, `{"native":{"async":{"min_wait_ms":5,"waiting_conversation":{"min_wait_ms":20}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if nested.Config.MinWaitMs != 5 || nested.Config.WaitingConversation.MinWaitMs != 20 {
		t.Errorf("min_wait_ms %d, waiting_conversation.min_wait_ms %d, want 5 and 20", nested.Config.MinWaitMs, nested.Config.WaitingConversation.MinWaitMs)
	}
	for _, body := range []string{`{"min_wait_ms":-1}`, `{"min_wait_ms":1.5}`, `{"min_wait_ms":"10"}`, `{"min_wait_ms":21600001}`} {
		if _, err := normalizeAsync(t, `{"native":{"async":`+body+`}}`); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	// A floor above the cap is valid and the cap wins.
	settings, err := normalizeAsync(t, `{"native":{"async":{"default_wait_ms":1000,"max_wait_ms":5000}}}`)
	if err != nil {
		t.Fatal(err)
	}
	cfg := settings.Config
	explicit := int64(1000)
	if got := cfg.WaitDuration(&explicit); got != 5*time.Second {
		t.Errorf("explicit 1000 ms under cap 5000 = %v, want 5s", got)
	}
}

// TestNativeAsyncSettingsRefusesTheRemovedBlockKeys: the *_block_ms keys were replaced by
// default_wait_ms, max_wait_ms and min_wait_ms; they are refused as unknown keys.
func TestNativeAsyncSettingsRefusesTheRemovedBlockKeys(t *testing.T) {
	for _, key := range []string{"default_block_ms", "max_block_ms", "min_block_ms"} {
		_, err := normalizeAsync(t, `{"native":{"async":{"`+key+`":1000}}}`)
		if err == nil || !strings.Contains(err.Error(), key+" is not supported") {
			t.Errorf("%s: err = %v, want an unsupported-key refusal", key, err)
		}
	}
}

func TestNativeAsyncSettingsRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"unknown key":         `{"native":{"async":{"max_handle":3}}}`,
		"not an object":       `{"native":{"async":[]}}`,
		"string value":        `{"native":{"async":{"max_handles":"3"}}}`,
		"zero handles":        `{"native":{"async":{"max_handles":0}}}`,
		"negative retention":  `{"native":{"async":{"retention_days":-1}}}`,
		"huge":                `{"native":{"async":{"keep_finished":99999999999}}}`,
		"retention too long":  `{"native":{"async":{"retention_days":100001}}}`,
		"unread ttl too long": `{"native":{"async":{"unread_ttl_days":100001}}}`,
		"wait order":          `{"native":{"async":{"default_wait_ms":500,"max_wait_ms":100}}}`,
		"budget too small":    `{"native":{"async":{"response_max_bytes":600}}}`,
		"unread below wait":   `{"native":{"async":{"unread_max":2}}}`,
		"flush negative":      `{"native":{"async":{"index_flush_ms":-1}}}`,
		"flush too long":      `{"native":{"async":{"index_flush_ms":60001}}}`,
		"sse ids negative":    `{"native":{"async":{"sse_max_ids":-1}}}`,
		"peer check negative": `{"native":{"async":{"peer_check_ms":-1}}}`,
		"peer check too long": `{"native":{"async":{"peer_check_ms":21600001}}}`,
		"sse ids too many":    `{"native":{"async":{"sse_max_ids":101}}}`,
		"latest zero":         `{"native":{"async":{"latest_bytes":0}}}`,
		"latest lines zero":   `{"native":{"async":{"latest_lines":0}}}`,
		"total below bytes":   `{"native":{"async":{"latest_bytes":600,"latest_total_bytes":500}}}`,
		"value above bytes":   `{"native":{"async":{"latest_bytes":50,"latest_value_bytes":80}}}`,
		"latest string":       `{"native":{"async":{"latest_bytes":"500"}}}`,
		"result cap negative": `{"native":{"async":{"result_max_total_bytes":-1}}}`,
		"result cap too big":  `{"native":{"async":{"result_max_total_bytes":1099511627777}}}`,
	}
	for name, tools := range cases {
		if _, err := normalizeAsync(t, tools); err == nil {
			t.Errorf("%s: accepted %s", name, tools)
		}
	}
	_, err := normalizeAsync(t, `{"native":{"async":{"max_handle":3}}}`)
	if err == nil || !strings.Contains(err.Error(), "max_handles") {
		t.Fatalf("typo error = %v, want a suggestion", err)
	}
}

func TestNativeAsyncIsAnAllowListableTool(t *testing.T) {
	if !containsString(NativeToolNames(), "async") {
		t.Fatal("async missing from NativeToolNames")
	}
}

func TestNativeAsyncSSEMaxIDsDefaultsToTenAndAllowsZero(t *testing.T) {
	settings, err := normalizeAsync(t, `{"native":{"async":{}}}`)
	if err != nil || settings.Config.SSEMaxIDs != 10 {
		t.Fatalf("default = %+v, %v", settings, err)
	}
	settings, err = normalizeAsync(t, `{"native":{"async":{"sse_max_ids":0}}}`)
	if err != nil || settings.Config.SSEMaxIDs != 0 {
		t.Fatalf("zero = %+v, %v", settings, err)
	}
}

func TestSubagentAndToolSmithNeedTheAsyncTool(t *testing.T) {
	cases := map[string]string{
		"tool_smith": `"tool_smith":{}`,
		"subagent":   `"subagent":{"agents":{"a":{"description":"d","instructions":"p","model":"openai/default"}}}`,
	}
	for tool, entry := range cases {
		_, err := loadLayoutSpec(t, layouttest.Spec{ToolsetRaw: `{"extension":{"read_image":{}},"native":{` + entry + `}}`})
		if err == nil || !strings.Contains(err.Error(), "tools.native."+tool+" needs tools.native.async") {
			t.Fatalf("%s without async: error = %v, want the async requirement", tool, err)
		}
		if _, err := loadLayoutSpec(t, layouttest.Spec{ToolsetRaw: `{"extension":{"read_image":{}},"native":{"async":{},` + entry + `}}`}); err != nil {
			t.Fatalf("%s with async: %v", tool, err)
		}
	}
	if _, err := loadLayoutSpec(t, layouttest.Spec{ToolsetRaw: `{"extension":{"read_image":{}}}`}); err != nil {
		t.Fatalf("a session with neither tool: %v", err)
	}
}

func TestNativeAsyncSettingsLatestKeysOverrideAndDefault(t *testing.T) {
	settings, err := normalizeAsync(t, `{"native":{"async":{"latest_bytes":200,"latest_lines":5,"latest_total_bytes":900,"latest_value_bytes":40,"latest_scan_max_bytes":1000}}}`)
	if err != nil {
		t.Fatal(err)
	}
	c := settings.Config
	if c.LatestBytes != 200 || c.LatestLines != 5 || c.LatestTotalBytes != 900 || c.LatestValueBytes != 40 || c.LatestScanMaxBytes != 1000 {
		t.Fatalf("latest settings = %+v", c)
	}
	d := asyncmgr.DefaultConfig()
	if d.LatestBytes != 500 || d.LatestLines != 3 || d.LatestTotalBytes != 2000 {
		t.Fatalf("defaults = %+v", d)
	}
}

func TestNativeAsyncSettingsAcceptsTheMaximumDayCounts(t *testing.T) {
	settings, err := normalizeAsync(t, `{"native":{"async":{"retention_days":100000,"unread_ttl_days":100000}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Config.RetentionDays != 100000 || settings.Config.UnreadTTLDays != 100000 {
		t.Fatalf("days = %d/%d", settings.Config.RetentionDays, settings.Config.UnreadTTLDays)
	}
}

func TestNativeAsyncSettingsWaitingConversation(t *testing.T) {
	defaults, err := normalizeAsync(t, `{"native":{"async":{}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if !defaults.Config.WaitingConversation.Enabled || defaults.Config.WaitingConversation.MinWaitMs != 30_000 {
		t.Fatalf("default waiting_conversation = %+v", defaults.Config.WaitingConversation)
	}

	// Null object and null fields preserve defaults.
	for _, body := range []string{
		`{"native":{"async":{"waiting_conversation":null}}}`,
		`{"native":{"async":{"waiting_conversation":{}}}}`,
		`{"native":{"async":{"waiting_conversation":{"enabled":null,"min_wait_ms":null}}}}`,
	} {
		got, err := normalizeAsync(t, body)
		if err != nil {
			t.Fatalf("%s: err = %v", body, err)
		}
		if got.Config.WaitingConversation != (asyncmgr.WaitingConversationConfig{Enabled: true, MinWaitMs: 30_000}) {
			t.Fatalf("%s: got %+v", body, got.Config.WaitingConversation)
		}
	}

	// Lowering max_wait_ms without overriding min_wait_ms remains valid.
	lowMax, err := normalizeAsync(t, `{"native":{"async":{"max_wait_ms":5000}}}`)
	if err != nil {
		t.Fatalf("low max_wait_ms without min_wait_ms: %v", err)
	}
	if lowMax.Config.MaxWaitMs != 5000 || lowMax.Config.WaitingConversation.MinWaitMs != 30_000 {
		t.Fatalf("low max_wait_ms config = %+v", lowMax.Config)
	}

	// Raising max_wait_ms allows min_wait_ms up to maxToolTimeoutMs (6 hours).
	sixHours, err := normalizeAsync(t, `{"native":{"async":{"max_wait_ms":21600000,"waiting_conversation":{"min_wait_ms":21600000}}}}`)
	if err != nil {
		t.Fatalf("6h min_wait_ms: %v", err)
	}
	if sixHours.Config.WaitingConversation.MinWaitMs != 21_600_000 {
		t.Fatalf("6h min_wait_ms = %d", sixHours.Config.WaitingConversation.MinWaitMs)
	}

	// Zero min_wait_ms and disabled with large min_wait_ms are valid.
	zeroMin, err := normalizeAsync(t, `{"native":{"async":{"waiting_conversation":{"min_wait_ms":0}}}}`)
	if err != nil || zeroMin.Config.WaitingConversation.MinWaitMs != 0 || !zeroMin.Config.WaitingConversation.Enabled {
		t.Fatalf("zero min_wait_ms = %+v, err = %v", zeroMin, err)
	}
	disabledHigh, err := normalizeAsync(t, `{"native":{"async":{"waiting_conversation":{"enabled":false,"min_wait_ms":300000}}}}`)
	if err != nil || disabledHigh.Config.WaitingConversation.Enabled || disabledHigh.Config.WaitingConversation.MinWaitMs != 300000 {
		t.Fatalf("disabled high min_wait_ms = %+v, err = %v", disabledHigh, err)
	}

	bad := map[string]string{
		"not an object":        `{"native":{"async":{"waiting_conversation":[]}}}`,
		"unknown key":          `{"native":{"async":{"waiting_conversation":{"min_wait":30000}}}}`,
		"enabled string":       `{"native":{"async":{"waiting_conversation":{"enabled":"true"}}}}`,
		"min_wait_ms negative": `{"native":{"async":{"waiting_conversation":{"min_wait_ms":-1}}}}`,
		"min_wait_ms over 6h":  `{"native":{"async":{"waiting_conversation":{"min_wait_ms":21600001}}}}`,
		"min_wait_ms string":   `{"native":{"async":{"waiting_conversation":{"min_wait_ms":"30000"}}}}`,
		"min_wait_ms > max":    `{"native":{"async":{"waiting_conversation":{"enabled":true,"min_wait_ms":150000}}}}`,
	}
	for name, body := range bad {
		if _, err := normalizeAsync(t, body); err == nil {
			t.Errorf("%s: accepted %s", name, body)
		}
	}
	if _, err := normalizeAsync(t, `{"native":{"async":{"waiting_conversation":{"min_wait":1}}}}`); err == nil || !strings.Contains(err.Error(), "min_wait_ms") {
		t.Fatalf("typo error = %v, want suggestion for min_wait_ms", err)
	}

	settingSchema := compileSchema(t, "settings/setting.schema.json")
	toolsetSchema := compileSchema(t, "tools/toolset.schema.json")
	validDoc := `{"tools":{"native":{"async":{"waiting_conversation":{"enabled":true,"min_wait_ms":30000}}}}}`
	if !schemaAccepts(t, settingSchema, validDoc) {
		t.Errorf("setting.schema.json rejected %s", validDoc)
	}
	validToolset := `{"schema_version":1,"native":{"async":{"waiting_conversation":{"enabled":false,"min_wait_ms":0}}}}`
	if !schemaAccepts(t, toolsetSchema, validToolset) {
		t.Errorf("toolset.schema.json rejected %s", validToolset)
	}
	for _, invalidDoc := range []string{
		`{"tools":{"native":{"async":{"waiting_conversation":{"nope":1}}}}}`,
		`{"tools":{"native":{"async":{"waiting_conversation":{"enabled":"yes"}}}}}`,
		`{"tools":{"native":{"async":{"waiting_conversation":{"min_wait_ms":-1}}}}}`,
		`{"tools":{"native":{"async":{"waiting_conversation":{"min_wait_ms":21600001}}}}}`,
	} {
		if schemaAccepts(t, settingSchema, invalidDoc) {
			t.Errorf("setting.schema.json accepted %s", invalidDoc)
		}
	}
}

// result_max_total_bytes defaults to 128 MiB, takes 0 (no cap) up to 1 TiB, and the setting schema
// says the same.
func TestNativeAsyncResultMaxTotalBytesSettingAndSchema(t *testing.T) {
	settings, err := normalizeAsync(t, `{"native":{"async":{}}}`)
	if err != nil || settings.Config.ResultMaxTotalBytes != 128<<20 {
		t.Fatalf("default = %+v, %v; want 128 MiB", settings, err)
	}
	for _, value := range []int64{0, 1, maxNativeAsyncResultBytes} {
		got, err := normalizeAsync(t, fmt.Sprintf(`{"native":{"async":{"result_max_total_bytes":%d}}}`, value))
		if err != nil || got.Config.ResultMaxTotalBytes != value {
			t.Fatalf("%d: %+v, %v", value, got, err)
		}
	}
	schema := readSchemaJSON(t, "settings/setting.schema.json")
	node := schema["properties"].(map[string]any)["tools"].(map[string]any)["properties"].(map[string]any)["native"].(map[string]any)["properties"].(map[string]any)["async"].(map[string]any)["properties"].(map[string]any)["result_max_total_bytes"].(map[string]any)
	if node["type"] != "integer" || node["minimum"] != float64(0) || node["maximum"] != float64(maxNativeAsyncResultBytes) || node["default"] != float64(asyncmgr.DefaultConfig().ResultMaxTotalBytes) {
		t.Fatalf("schema = %v, want integer 0..%d default %d", node, maxNativeAsyncResultBytes, asyncmgr.DefaultConfig().ResultMaxTotalBytes)
	}
	compiled := compileSchema(t, "settings/setting.schema.json")
	if !schemaAccepts(t, compiled, `{"tools":{"native":{"async":{"result_max_total_bytes":0}}}}`) {
		t.Error("setting.schema.json refuses result_max_total_bytes 0")
	}
	for _, refused := range []string{`{"tools":{"native":{"async":{"result_max_total_bytes":-1}}}}`, `{"tools":{"native":{"async":{"result_max_total_bytes":1099511627777}}}}`} {
		if schemaAccepts(t, compiled, refused) {
			t.Errorf("setting.schema.json accepts %s", refused)
		}
	}
}
