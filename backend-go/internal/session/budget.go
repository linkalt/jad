package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// BudgetLimits caps what all the runs of a session use: in total and per calendar day in
// Location. A zero cap is no cap.
type BudgetLimits struct {
	MaxSessionTokens  int64
	MaxSessionCostUSD float64
	MaxDailyTokens    int64
	MaxDailyCostUSD   float64
	Location          *time.Location
	// KeepDays is how many days the ledger keeps; older days are dropped when it is written.
	KeepDays int
}

// BudgetLimitError is returned when a run would start, or start another round, after a
// budget cap was reached. Its text holds only numbers the harness counted, so a client
// may read it.
type BudgetLimitError struct {
	// Scope is "session" or "daily".
	Scope string
	// Unit is "tokens" or "cost".
	Unit  string
	Used  float64
	Limit float64
	// Day is the day of a daily cap, as YYYY-MM-DD in the budget's time zone.
	Day string
	// Server marks a cap of the server-wide budget (server.budget), which counts the runs of
	// every session of the server.
	Server bool
}

func (e *BudgetLimitError) Error() string {
	used, limit := strconv.FormatInt(int64(e.Used), 10)+" tokens", strconv.FormatInt(int64(e.Limit), 10)+" tokens"
	if e.Unit == "cost" {
		used, limit = fmt.Sprintf("$%.4f", e.Used), fmt.Sprintf("$%.4f", e.Limit)
	}
	if e.Server {
		return fmt.Sprintf("The run stopped before its next round: the server's runs used %s on %s, which reached the server.budget.max_daily_%s limit of %s.", used, e.Day, budgetKeyUnit(e.Unit), limit)
	}
	if e.Scope == "daily" {
		return fmt.Sprintf("The run stopped before its next round: the session used %s on %s, which reached the budget.max_daily_%s limit of %s.", used, e.Day, budgetKeyUnit(e.Unit), limit)
	}
	return fmt.Sprintf("The run stopped before its next round: the session used %s, which reached the budget.max_session_%s limit of %s.", used, budgetKeyUnit(e.Unit), limit)
}

// ClientMessage is the error's text, which names only counted numbers and the limit.
func (e *BudgetLimitError) ClientMessage() string { return e.Error() }

func budgetKeyUnit(unit string) string {
	if unit == "cost" {
		return "cost_usd"
	}
	return "tokens"
}

// BudgetUsage is what was used in one scope.
type BudgetUsage struct {
	Tokens  int64   `json:"tokens"`
	CostUSD float64 `json:"cost_usd"`
}

// budgetFile is the ledger as stored.
type budgetFile struct {
	SchemaVersion int                    `json:"schema_version"`
	Session       BudgetUsage            `json:"session"`
	Days          map[string]BudgetUsage `json:"days"`
}

// BudgetLedger holds the counts of one budget, stored as JSON at its path. The process
// keeps one ledger per path, so the runs of every profile of a session add to the same
// counts under one lock. Another process (a `jad run` beside the server) may count into the
// same file: every read and write holds an advisory lock on <path>.lock (budget_lock_*.go),
// a write reads the file again under it first, and a check reads it again when it changed.
// It is safe for concurrent use.
type BudgetLedger struct {
	mu     sync.Mutex
	path   string
	state  budgetFile
	stamp  time.Time
	size   int64
	loaded bool
}

// NewBudgetLedger returns the ledger stored at path.
func NewBudgetLedger(path string) *BudgetLedger {
	return &BudgetLedger{path: path}
}

// Budget is a ledger with the caps one run applies to it. Also is a further budget the
// same runs count into and are checked against (a session's budget is followed by the
// server-wide one): Check and Record go through the chain, Snapshot and Reset do not.
type Budget struct {
	Ledger *BudgetLedger
	Limits BudgetLimits
	// Server marks the server-wide budget (server.budget), whose refusals say so.
	Server bool
	Also   *Budget
}

func (b *Budget) location() *time.Location {
	if b.Limits.Location == nil {
		return time.UTC
	}
	return b.Limits.Location
}

// Check returns a *BudgetLimitError when a cap of the budget, or of a budget it is
// followed by, is reached at now, and nil otherwise. A nil budget checks nothing.
func (b *Budget) Check(now time.Time) error {
	for budget := b; budget != nil; budget = budget.Also {
		if err := budget.check(now); err != nil {
			return err
		}
	}
	return nil
}

func (b *Budget) check(now time.Time) error {
	if b.Ledger == nil {
		return nil
	}
	var limitErr error
	err := b.Ledger.locked(false, func(state *budgetFile) (bool, error) {
		limits := b.Limits
		day := now.In(b.location()).Format(time.DateOnly)
		today := state.Days[day]
		switch {
		case limits.MaxSessionTokens > 0 && state.Session.Tokens >= limits.MaxSessionTokens:
			limitErr = &BudgetLimitError{Scope: "session", Unit: "tokens", Used: float64(state.Session.Tokens), Limit: float64(limits.MaxSessionTokens), Server: b.Server}
		case limits.MaxSessionCostUSD > 0 && state.Session.CostUSD >= limits.MaxSessionCostUSD:
			limitErr = &BudgetLimitError{Scope: "session", Unit: "cost", Used: state.Session.CostUSD, Limit: limits.MaxSessionCostUSD, Server: b.Server}
		case limits.MaxDailyTokens > 0 && today.Tokens >= limits.MaxDailyTokens:
			limitErr = &BudgetLimitError{Scope: "daily", Unit: "tokens", Used: float64(today.Tokens), Limit: float64(limits.MaxDailyTokens), Day: day, Server: b.Server}
		case limits.MaxDailyCostUSD > 0 && today.CostUSD >= limits.MaxDailyCostUSD:
			limitErr = &BudgetLimitError{Scope: "daily", Unit: "cost", Used: today.CostUSD, Limit: limits.MaxDailyCostUSD, Day: day, Server: b.Server}
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	return limitErr
}

// Record adds what one response used to the budget and to every budget it is followed by,
// and stores their ledgers. A ledger that cannot be written does not keep the others from
// being counted; the errors are joined.
func (b *Budget) Record(tokens int64, costUSD float64, now time.Time) error {
	if tokens <= 0 && costUSD <= 0 {
		return nil
	}
	tokens, costUSD = max(tokens, 0), max(costUSD, 0)
	var errs []error
	for budget := b; budget != nil; budget = budget.Also {
		if budget.Ledger == nil {
			continue
		}
		location := budget.location()
		day := now.In(location).Format(time.DateOnly)
		err := budget.Ledger.locked(true, func(state *budgetFile) (bool, error) {
			state.Session.Tokens += tokens
			state.Session.CostUSD += costUSD
			today := state.Days[day]
			today.Tokens += tokens
			today.CostUSD += costUSD
			state.Days[day] = today
			budget.Ledger.prune(now.In(location), budget.Limits.KeepDays)
			return true, nil
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// BudgetSnapshot is what a budget's ledger holds at one moment: the day in the budget's
// time zone, what was used that day, in total (since the ledger was started or last reset
// as a whole) and on every day the ledger keeps, with the budget's caps.
type BudgetSnapshot struct {
	Day    string
	Today  BudgetUsage
	Total  BudgetUsage
	Days   map[string]BudgetUsage
	Limits BudgetLimits
}

// Snapshot returns the budget's counts at now; it does not go through Also.
func (b *Budget) Snapshot(now time.Time) (BudgetSnapshot, error) {
	if b == nil || b.Ledger == nil {
		return BudgetSnapshot{}, errors.New("no budget is set")
	}
	snapshot := BudgetSnapshot{Day: now.In(b.location()).Format(time.DateOnly), Limits: b.Limits}
	err := b.Ledger.locked(false, func(state *budgetFile) (bool, error) {
		snapshot.Today = state.Days[snapshot.Day]
		snapshot.Total = state.Session
		snapshot.Days = make(map[string]BudgetUsage, len(state.Days))
		for day, usage := range state.Days {
			snapshot.Days[day] = usage
		}
		return false, nil
	})
	if err != nil {
		return BudgetSnapshot{}, err
	}
	if snapshot.Limits.Location == nil {
		snapshot.Limits.Location = time.UTC
	}
	return snapshot, nil
}

// The scopes of Budget.Reset.
const (
	// BudgetResetToday clears the counts of the day of now; the total and other days stay.
	BudgetResetToday = "today"
	// BudgetResetAll clears every count, the total included.
	BudgetResetAll = "all"
)

// Reset clears the counts of scope (BudgetResetToday or BudgetResetAll) and stores the
// ledger; it does not go through Also.
func (b *Budget) Reset(scope string, now time.Time) error {
	if b == nil || b.Ledger == nil {
		return errors.New("no budget is set")
	}
	if scope != BudgetResetToday && scope != BudgetResetAll {
		return fmt.Errorf("budget reset scope %q is not %q or %q", scope, BudgetResetToday, BudgetResetAll)
	}
	day := now.In(b.location()).Format(time.DateOnly)
	return b.Ledger.locked(true, func(state *budgetFile) (bool, error) {
		if scope == BudgetResetAll {
			*state = budgetFile{SchemaVersion: 1, Days: map[string]BudgetUsage{}}
		} else {
			delete(state.Days, day)
		}
		return true, nil
	})
}

// locked runs do on the ledger's state with the process lock and the file lock held. The
// state is read from the file first: always when fresh is set (a write must never lose a
// count another process stored), else only when the file changed. When do reports a change,
// the state is stored before the locks are released.
func (l *BudgetLedger) locked(fresh bool, do func(*budgetFile) (bool, error)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	unlock, err := lockBudgetFile(l.path + ".lock")
	if err != nil {
		return fmt.Errorf("lock the budget ledger: %w", err)
	}
	defer unlock()
	if err := l.load(fresh); err != nil {
		return err
	}
	changed, err := do(&l.state)
	if err != nil || !changed {
		return err
	}
	return l.store()
}

// load reads the file when fresh is set or the file changed since it was last read. A
// missing file is an empty ledger; read fresh, it drops the counts held in memory too.
func (l *BudgetLedger) load(fresh bool) error {
	info, err := os.Stat(l.path)
	if errors.Is(err, os.ErrNotExist) {
		if !l.loaded || fresh {
			l.state = budgetFile{SchemaVersion: 1, Days: map[string]BudgetUsage{}}
			l.loaded = true
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the budget ledger: %w", err)
	}
	if !fresh && l.loaded && info.ModTime().Equal(l.stamp) && info.Size() == l.size {
		return nil
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		return fmt.Errorf("read the budget ledger: %w", err)
	}
	var state budgetFile
	if err := json.Unmarshal(data, &state); err != nil {
		return fmt.Errorf("read the budget ledger %s: %w", l.path, err)
	}
	if state.Days == nil {
		state.Days = map[string]BudgetUsage{}
	}
	l.state, l.stamp, l.size, l.loaded = state, info.ModTime(), info.Size(), true
	return nil
}

func (l *BudgetLedger) prune(now time.Time, keep int) {
	if keep <= 0 || len(l.state.Days) <= keep {
		return
	}
	oldest := now.AddDate(0, 0, -(keep - 1)).Format(time.DateOnly)
	days := make([]string, 0, len(l.state.Days))
	for day := range l.state.Days {
		days = append(days, day)
	}
	sort.Strings(days)
	for _, day := range days {
		if day < oldest {
			delete(l.state.Days, day)
		}
	}
}

// store writes the ledger through a temporary file and a rename.
func (l *BudgetLedger) store() error {
	l.state.SchemaVersion = 1
	data, err := json.MarshalIndent(l.state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return fmt.Errorf("store the budget ledger: %w", err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(l.path), filepath.Base(l.path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("store the budget ledger: %w", err)
	}
	_, writeErr := temporary.Write(append(data, '\n'))
	closeErr := temporary.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr == nil {
		writeErr = os.Rename(temporary.Name(), l.path)
	}
	if writeErr != nil {
		_ = os.Remove(temporary.Name())
		return fmt.Errorf("store the budget ledger: %w", writeErr)
	}
	if info, err := os.Stat(l.path); err == nil {
		l.stamp, l.size = info.ModTime(), info.Size()
	}
	return nil
}
