package sessionfs

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	defaultBudgetTimeZone       = "UTC"
	defaultBudgetKeepDays int64 = 35
	maxBudgetKeepDays     int64 = 3660
	maxBudgetCostUSD            = 1_000_000_000
	budgetSection               = "budget"
)

var budgetKeys = []string{"max_session_tokens", "max_session_cost_usd", "max_daily_tokens", "max_daily_cost_usd", "time_zone", "keep_days"}

// BudgetSettings are the normalized `budget` settings: caps on what all the runs of a
// session use, in total and per calendar day, on top of the per-run max_run_tokens and
// max_run_cost_usd. A zero cap is no cap; with every cap zero the budget is off and
// nothing is counted.
type BudgetSettings struct {
	MaxSessionTokens  int64
	MaxSessionCostUSD float64
	MaxDailyTokens    int64
	MaxDailyCostUSD   float64
	// TimeZone is the IANA name whose midnight starts a new day.
	TimeZone string
	Location *time.Location
	// KeepDays is how many past days the ledger keeps.
	KeepDays int64
}

// Active reports whether any cap is set.
func (settings BudgetSettings) Active() bool {
	return settings.MaxSessionTokens > 0 || settings.MaxSessionCostUSD > 0 || settings.MaxDailyTokens > 0 || settings.MaxDailyCostUSD > 0
}

// CostCapped reports whether a cap is in US dollars, which needs the model's pricing.
func (settings BudgetSettings) CostCapped() bool {
	return settings.MaxSessionCostUSD > 0 || settings.MaxDailyCostUSD > 0
}

func defaultBudgetSettings() BudgetSettings {
	return BudgetSettings{TimeZone: defaultBudgetTimeZone, Location: time.UTC, KeepDays: defaultBudgetKeepDays}
}

func normalizeBudget(raw json.RawMessage, settingPath string) (BudgetSettings, error) {
	return normalizeBudgetSection(raw, settingPath, budgetSection, budgetKeys)
}

// serverBudgetKeys are the keys of server.budget: the daily caps only, since its ledger
// counts every session of the server and has no session of its own.
var serverBudgetKeys = []string{"max_daily_tokens", "max_daily_cost_usd", "time_zone", "keep_days"}

// ServerBudgetSettings are the normalized server.budget settings: daily caps on what the
// runs of every session of the server use together, sub-agent runs included, counted in
// <global folder>/budget.json. A zero cap is no cap; with both zero the budget is off.
type ServerBudgetSettings struct {
	MaxDailyTokens  int64
	MaxDailyCostUSD float64
	// TimeZone is the IANA name whose midnight starts a new day.
	TimeZone string
	Location *time.Location
	// KeepDays is how many past days the ledger keeps.
	KeepDays int64
}

// Active reports whether any cap is set.
func (settings ServerBudgetSettings) Active() bool {
	return settings.MaxDailyTokens > 0 || settings.MaxDailyCostUSD > 0
}

// CostCapped reports whether a cap is in US dollars, which needs the model's pricing.
func (settings ServerBudgetSettings) CostCapped() bool { return settings.MaxDailyCostUSD > 0 }

func defaultServerBudgetSettings() ServerBudgetSettings {
	return ServerBudgetSettings{TimeZone: defaultBudgetTimeZone, Location: time.UTC, KeepDays: defaultBudgetKeepDays}
}

func normalizeServerBudget(raw json.RawMessage, settingPath string) (ServerBudgetSettings, error) {
	settings, err := normalizeBudgetSection(raw, settingPath, "server.budget", serverBudgetKeys)
	if err != nil {
		return ServerBudgetSettings{}, err
	}
	return ServerBudgetSettings{
		MaxDailyTokens:  settings.MaxDailyTokens,
		MaxDailyCostUSD: settings.MaxDailyCostUSD,
		TimeZone:        settings.TimeZone,
		Location:        settings.Location,
		KeepDays:        settings.KeepDays,
	}, nil
}

// normalizeBudgetSection reads a budget object named section that may hold keys; a cap it
// does not list stays zero.
func normalizeBudgetSection(raw json.RawMessage, settingPath, section string, keys []string) (BudgetSettings, error) {
	settings := defaultBudgetSettings()
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return settings, nil
	}
	fields, err := decodeConfigObject(raw, settingPath+": "+section)
	if err != nil {
		return BudgetSettings{}, err
	}
	for key := range fields {
		if !slices.Contains(keys, key) {
			return BudgetSettings{}, configError("%s: %s.%s is not supported", settingPath, section, key)
		}
	}
	if settings.MaxSessionTokens, err = configuredInteger(fields, "max_session_tokens", 0, 1, maxConfiguredRunTokens, settingPath, section); err != nil {
		return BudgetSettings{}, err
	}
	if settings.MaxDailyTokens, err = configuredInteger(fields, "max_daily_tokens", 0, 1, maxConfiguredRunTokens, settingPath, section); err != nil {
		return BudgetSettings{}, err
	}
	if settings.MaxSessionCostUSD, err = budgetCost(fields, "max_session_cost_usd", settingPath, section); err != nil {
		return BudgetSettings{}, err
	}
	if settings.MaxDailyCostUSD, err = budgetCost(fields, "max_daily_cost_usd", settingPath, section); err != nil {
		return BudgetSettings{}, err
	}
	if settings.KeepDays, err = configuredInteger(fields, "keep_days", defaultBudgetKeepDays, 1, maxBudgetKeepDays, settingPath, section); err != nil {
		return BudgetSettings{}, err
	}
	if settings.TimeZone, err = bashString(fields, "time_zone", defaultBudgetTimeZone, settingPath+": "+section, true); err != nil {
		return BudgetSettings{}, err
	}
	settings.TimeZone = strings.TrimSpace(settings.TimeZone)
	location, err := time.LoadLocation(settings.TimeZone)
	if err != nil || settings.TimeZone == "" || strings.EqualFold(settings.TimeZone, "local") {
		return BudgetSettings{}, configError("%s: %s.time_zone must be an IANA time zone name such as UTC or Europe/Berlin", settingPath, section)
	}
	settings.Location = location
	return settings, nil
}

func budgetCost(fields map[string]json.RawMessage, name, settingPath, section string) (float64, error) {
	raw, exists := fields[name]
	if !exists || strings.TrimSpace(string(raw)) == "null" {
		return 0, nil
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil || math.IsNaN(value) || value <= 0 || value > maxBudgetCostUSD {
		return 0, configError("%s: %s.%s must be a number of US dollars above 0 and at most %d", settingPath, section, name, maxBudgetCostUSD)
	}
	return value, nil
}
