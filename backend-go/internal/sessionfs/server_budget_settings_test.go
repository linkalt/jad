package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerBudgetDefaultIsOffAndValuesLoad(t *testing.T) {
	settings, err := normalizeServerSettings(json.RawMessage(`{}`), "global.json", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	budget := settings.Budget
	if budget.Active() || budget.CostCapped() || budget.TimeZone != "UTC" || budget.KeepDays != 35 || budget.Location == nil {
		t.Fatalf("default server.budget = %+v", budget)
	}
	if defaults := Defaults().Budget; defaults.Active() || defaults.KeepDays != 35 || defaults.Location == nil {
		t.Fatalf("Defaults().Budget = %+v", defaults)
	}
	settings, err = normalizeServerSettings(json.RawMessage(`{"budget":{"max_daily_tokens":5000,"max_daily_cost_usd":2.5,"time_zone":"Europe/Berlin","keep_days":7}}`), "global.json", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	budget = settings.Budget
	if !budget.Active() || !budget.CostCapped() || budget.MaxDailyTokens != 5000 || budget.MaxDailyCostUSD != 2.5 || budget.Location.String() != "Europe/Berlin" || budget.KeepDays != 7 {
		t.Fatalf("server.budget = %+v", budget)
	}
	settings, err = normalizeServerSettings(json.RawMessage(`{"budget":{"max_daily_tokens":10}}`), "global.json", t.TempDir())
	if err != nil || !settings.Budget.Active() || settings.Budget.CostCapped() {
		t.Fatalf("token-only server.budget = %+v, %v", settings.Budget, err)
	}
	if settings, err := normalizeServerSettings(json.RawMessage(`{"budget":null}`), "global.json", t.TempDir()); err != nil || settings.Budget.Active() {
		t.Fatalf("null server.budget = %+v, %v", settings.Budget, err)
	}
}

func TestServerBudgetRefusesBadValues(t *testing.T) {
	for raw, want := range map[string]string{
		`{"max_daily_tokens":0}`:       "server.budget.max_daily_tokens",
		`{"max_daily_tokens":1.5}`:     "server.budget.max_daily_tokens",
		`{"max_daily_cost_usd":0}`:     "server.budget.max_daily_cost_usd",
		`{"max_daily_cost_usd":"1"}`:   "server.budget.max_daily_cost_usd",
		`{"time_zone":"Mars/Olympus"}`: "server.budget.time_zone",
		`{"time_zone":"Local"}`:        "server.budget.time_zone",
		`{"keep_days":0}`:              "server.budget.keep_days",
		`{"keep_days":3661}`:           "server.budget.keep_days",
		`{"max_session_tokens":10}`:    "server.budget.max_session_tokens is not supported",
		`{"max_session_cost_usd":1}`:   "server.budget.max_session_cost_usd is not supported",
		`[]`:                           "server.budget",
	} {
		if _, err := normalizeServerSettings(json.RawMessage(`{"budget":`+raw+`}`), "global.json", t.TempDir()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want it to contain %q", raw, err, want)
		}
	}
}

func TestServerBudgetSchemaMatchesTheLoader(t *testing.T) {
	schema := compileSchema(t, "settings/root-setting.schema.json#/properties/server/properties/budget")
	for raw, accept := range map[string]bool{
		`{}`: true,
		`{"max_daily_tokens":1,"max_daily_cost_usd":0.5,"time_zone":"Europe/Berlin","keep_days":3660}`: true,
		`{"max_daily_tokens":0}`:             false,
		`{"max_daily_tokens":1000000000001}`: false,
		`{"max_daily_cost_usd":0}`:           false,
		`{"max_daily_cost_usd":1000000001}`:  false,
		`{"keep_days":0}`:                    false,
		`{"keep_days":3661}`:                 false,
		`{"max_session_tokens":10}`:          false,
		`{"unknown":1}`:                      false,
	} {
		if got := schemaAccepts(t, schema, raw); got != accept {
			t.Errorf("schema accepts %s = %v, want %v", raw, got, accept)
		}
	}
	var properties struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	data := readRootSettingSchemaServerKey(t, "budget")
	if err := json.Unmarshal(data, &properties); err != nil {
		t.Fatal(err)
	}
	if len(properties.Properties) != len(serverBudgetKeys) {
		t.Fatalf("schema server.budget keys = %d, loader keys = %v", len(properties.Properties), serverBudgetKeys)
	}
	for _, key := range serverBudgetKeys {
		if properties.Properties[key] == nil {
			t.Errorf("schema has no server.budget.%s", key)
		}
	}
	if keep := properties.Properties["keep_days"]; keep["default"] != float64(defaultBudgetKeepDays) || keep["maximum"] != float64(maxBudgetKeepDays) {
		t.Errorf("schema keep_days = %v", keep)
	}
	if zone := properties.Properties["time_zone"]; zone["default"] != defaultBudgetTimeZone {
		t.Errorf("schema time_zone = %v", zone)
	}
	if tokens := properties.Properties["max_daily_tokens"]; tokens["maximum"] != float64(maxConfiguredRunTokens) {
		t.Errorf("schema max_daily_tokens = %v", tokens)
	}
	if cost := properties.Properties["max_daily_cost_usd"]; cost["maximum"] != float64(maxBudgetCostUSD) {
		t.Errorf("schema max_daily_cost_usd = %v", cost)
	}
}

// readRootSettingSchemaServerKey returns the raw schema of server.<key> in
// root-setting.schema.json.
func readRootSettingSchemaServerKey(t *testing.T, key string) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "sample", "schemes", "settings", "root-setting.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Server struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"server"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	return schema.Properties.Server.Properties[key]
}
