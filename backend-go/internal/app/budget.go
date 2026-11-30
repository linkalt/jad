package app

import (
	"path/filepath"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
)

// budgetFileName is the session's budget ledger in its state directory, shared by its
// profiles.
const budgetFileName = "budget.json"

// sessionBudget returns the session's budget with the caps of config, or nil when the
// budget sets no cap.
func (r *Resolver) sessionBudget(config sessionfs.SessionConfig) *session.Budget {
	settings := config.Budget
	if !settings.Active() {
		return nil
	}
	path := filepath.Join(config.StateDir, budgetFileName)
	r.mu.Lock()
	if r.budgetLedgers == nil {
		r.budgetLedgers = make(map[string]*session.BudgetLedger)
	}
	ledger := r.budgetLedgers[path]
	if ledger == nil {
		ledger = session.NewBudgetLedger(path)
		r.budgetLedgers[path] = ledger
	}
	r.mu.Unlock()
	return &session.Budget{Ledger: ledger, Limits: session.BudgetLimits{
		MaxSessionTokens:  settings.MaxSessionTokens,
		MaxSessionCostUSD: settings.MaxSessionCostUSD,
		MaxDailyTokens:    settings.MaxDailyTokens,
		MaxDailyCostUSD:   settings.MaxDailyCostUSD,
		Location:          settings.Location,
		KeepDays:          int(settings.KeepDays),
	}}
}

// runBudget is the budget a run of config counts into and is checked against: the
// session's, followed by the server-wide one; nil when neither sets a cap.
func (r *Resolver) runBudget(config sessionfs.SessionConfig) *session.Budget {
	budget := r.sessionBudget(config)
	if budget == nil {
		return r.serverBudget
	}
	budget.Also = r.serverBudget
	return budget
}

// ServerBudgetPath is the file of the server-wide budget's ledger: budget.json in the
// global folder (the workspace layout's G, else the first root's, else the root's global
// .jad folder, else the folder of the setting file); empty when there is none.
func ServerBudgetPath(config sessionfs.Config) string {
	global := config.GlobalDir
	if global == "" && len(config.Roots) > 0 {
		root := config.Roots[0]
		global = root.GlobalJadRoot
		if root.Layout != nil && root.Layout.GlobalDir != "" {
			global = root.Layout.GlobalDir
		}
	}
	if global == "" && config.SettingPath != "" {
		global = filepath.Dir(config.SettingPath)
	}
	if global == "" {
		return ""
	}
	return filepath.Join(global, budgetFileName)
}

// newServerBudget returns the server-wide budget of settings counted in the ledger at
// path, or nil when it sets no cap or there is no path.
func newServerBudget(settings sessionfs.ServerBudgetSettings, path string) *session.Budget {
	if !settings.Active() || path == "" {
		return nil
	}
	return &session.Budget{Ledger: session.NewBudgetLedger(path), Server: true, Limits: session.BudgetLimits{
		MaxDailyTokens:  settings.MaxDailyTokens,
		MaxDailyCostUSD: settings.MaxDailyCostUSD,
		Location:        settings.Location,
		KeepDays:        int(settings.KeepDays),
	}}
}

// ServerBudget is the server-wide budget for the server budget routes; nil when
// server.budget sets no cap.
func (r *Resolver) ServerBudget() httpapi.ServerBudget {
	if r.serverBudget == nil {
		return nil
	}
	return r.serverBudget
}
