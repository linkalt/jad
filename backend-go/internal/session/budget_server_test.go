package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A session budget followed by the server-wide one: Record counts into both ledgers, and
// Check refuses at the server's cap while the session's is not reached, naming server.budget.
func TestBudgetChainCountsIntoEveryLedgerAndChecksEveryCap(t *testing.T) {
	dir := t.TempDir()
	server := &Budget{Ledger: NewBudgetLedger(filepath.Join(dir, "global", "budget.json")), Limits: BudgetLimits{MaxDailyTokens: 100}, Server: true}
	sessionPath := filepath.Join(dir, "session", "budget.json")
	chained := &Budget{Ledger: NewBudgetLedger(sessionPath), Limits: BudgetLimits{MaxSessionTokens: 1000}, Also: server}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if err := chained.Record(60, 0.5, now); err != nil {
		t.Fatal(err)
	}
	// Another session of the server counts into the same server ledger.
	other := &Budget{Ledger: NewBudgetLedger(filepath.Join(dir, "other", "budget.json")), Limits: BudgetLimits{MaxSessionTokens: 1000}, Also: server}
	if err := other.Record(40, 0, now); err != nil {
		t.Fatal(err)
	}
	for name, budget := range map[string]*Budget{"session": chained, "other": other} {
		var limit *BudgetLimitError
		if err := budget.Check(now); !errors.As(err, &limit) || !limit.Server || limit.Used != 100 || limit.Day != "2026-11-30" {
			t.Fatalf("%s: Check at the server cap = %v", name, err)
		}
	}
	snapshot, err := chained.Snapshot(now)
	if err != nil || snapshot.Total.Tokens != 60 || snapshot.Today.CostUSD != 0.5 {
		t.Fatalf("session snapshot = %+v, %v", snapshot, err)
	}
	snapshot, err = server.Snapshot(now)
	if err != nil || snapshot.Total.Tokens != 100 || snapshot.Today.Tokens != 100 || snapshot.Day != "2026-11-30" || snapshot.Limits.Location != time.UTC {
		t.Fatalf("server snapshot = %+v, %v", snapshot, err)
	}
	// The next day is under the server's daily cap again.
	if err := chained.Check(now.AddDate(0, 0, 1)); err != nil {
		t.Fatalf("Check on the next day = %v", err)
	}
	var none *Budget
	if err := none.Check(now); err != nil {
		t.Fatalf("a nil budget checks nothing: %v", err)
	}
	if err := none.Record(10, 1, now); err != nil {
		t.Fatalf("a nil budget records nothing: %v", err)
	}
}

func TestServerBudgetLimitErrorText(t *testing.T) {
	text := (&BudgetLimitError{Scope: "daily", Unit: "cost", Used: 2.5, Limit: 2, Day: "2026-11-30", Server: true}).Error()
	if !strings.Contains(text, "server.budget.max_daily_cost_usd limit of $2.0000") || !strings.Contains(text, "$2.5000 on 2026-11-30") || strings.Contains(text, "the session used") {
		t.Fatalf("server cost text = %q", text)
	}
	text = (&BudgetLimitError{Scope: "daily", Unit: "tokens", Used: 50, Limit: 50, Day: "2026-11-30", Server: true}).ClientMessage()
	if !strings.Contains(text, "server.budget.max_daily_tokens limit of 50 tokens") {
		t.Fatalf("server token text = %q", text)
	}
}

func TestBudgetResetClearsTodayOrEverything(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.json")
	budget := &Budget{Ledger: NewBudgetLedger(path), Limits: BudgetLimits{MaxDailyTokens: 50}, Server: true}
	yesterday := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	today := yesterday.AddDate(0, 0, 1)
	for _, at := range []time.Time{yesterday, today} {
		if err := budget.Record(50, 0, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := budget.Reset("week", today); err == nil {
		t.Fatal("an unknown reset scope was taken")
	}
	if err := budget.Reset(BudgetResetToday, today); err != nil {
		t.Fatal(err)
	}
	if err := budget.Check(today); err != nil {
		t.Fatalf("Check after resetting today = %v", err)
	}
	// Another process's ledger over the file sees the reset.
	again := &Budget{Ledger: NewBudgetLedger(path), Limits: budget.Limits}
	snapshot, err := again.Snapshot(today)
	if err != nil || snapshot.Today.Tokens != 0 || snapshot.Total.Tokens != 100 || snapshot.Days["2026-11-29"].Tokens != 50 {
		t.Fatalf("snapshot after resetting today = %+v, %v", snapshot, err)
	}
	if err := again.Reset(BudgetResetAll, today); err != nil {
		t.Fatal(err)
	}
	snapshot, err = budget.Snapshot(today)
	if err != nil || snapshot.Total.Tokens != 0 || len(snapshot.Days) != 0 {
		t.Fatalf("snapshot after resetting all = %+v, %v", snapshot, err)
	}
	if _, err := (*Budget)(nil).Snapshot(today); err == nil {
		t.Fatal("a nil budget has a snapshot")
	}
	if err := (*Budget)(nil).Reset(BudgetResetAll, today); err == nil {
		t.Fatal("a nil budget was reset")
	}
}

const budgetHelperPath = "JAD_TEST_BUDGET_LEDGER_PATH"

// TestBudgetLedgerHelperProcess is the other process of
// TestBudgetLedgerLosesNoCountAcrossProcesses; it does nothing in a normal test run.
func TestBudgetLedgerHelperProcess(t *testing.T) {
	path := os.Getenv(budgetHelperPath)
	if path == "" {
		t.Skip("helper process only")
	}
	recordBudgetCounts(t, path, 100)
}

func recordBudgetCounts(t *testing.T, path string, count int) {
	budget := &Budget{Ledger: NewBudgetLedger(path), Limits: BudgetLimits{MaxDailyTokens: 1 << 40}}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for range count {
		if err := budget.Record(1, 0, now); err != nil {
			t.Error(err)
			return
		}
	}
}

// Two other processes and two ledgers of this one count into one file at the same time; the
// file lock and the read under it keep every count.
func TestBudgetLedgerLosesNoCountAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.json")
	var wait sync.WaitGroup
	var outputs [2][]byte
	var errs [2]error
	for index := range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			command := exec.Command(os.Args[0], "-test.run=^TestBudgetLedgerHelperProcess$", "-test.count=1")
			command.Env = append(os.Environ(), budgetHelperPath+"="+path)
			outputs[index], errs[index] = command.CombinedOutput()
		}()
	}
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			recordBudgetCounts(t, path, 100)
		}()
	}
	wait.Wait()
	for index := range 2 {
		if errs[index] != nil {
			t.Fatalf("helper process %d: %v\n%s", index, errs[index], outputs[index])
		}
	}
	snapshot, err := (&Budget{Ledger: NewBudgetLedger(path)}).Snapshot(time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Total.Tokens != 400 || snapshot.Today.Tokens != 400 {
		t.Fatalf("total = %d, today = %d, want 400 each", snapshot.Total.Tokens, snapshot.Today.Tokens)
	}
}

// A sub-agent's tokens and cost reach the caller's budget through the caller's meter once:
// what RecordUnrecordedSpend recorded is not recorded again by the caller's next round.
func TestCostMeterRecordsSubagentTokensAndCostOnce(t *testing.T) {
	budget := &Budget{Ledger: NewBudgetLedger(filepath.Join(t.TempDir(), "budget.json")), Limits: BudgetLimits{MaxSessionTokens: 1 << 40}}
	caller := NewCostMeter(nil)
	caller.budget = budget
	child := NewCostMeter(caller)
	if child.Budget() != budget || NewCostMeter(nil).Budget() != nil || (*CostMeter)(nil).Budget() != nil {
		t.Fatal("Budget is not the nearest meter's budget")
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	child.Add(0.25)
	child.AddTokens(30)
	if err := child.RecordUnrecordedSpend(now); err != nil {
		t.Fatal(err)
	}
	// The caller's own round: its response's tokens plus what its meter still holds.
	if tokens, cost := caller.takeUnrecordedTokens(), caller.takeUnrecorded(); tokens != 0 || cost != 0 {
		t.Fatalf("the caller's next round would record %d tokens and $%v again", tokens, cost)
	}
	child.AddTokens(5)
	if err := budget.Record(20+caller.takeUnrecordedTokens(), caller.takeUnrecorded(), now); err != nil {
		t.Fatal(err)
	}
	snapshot, err := budget.Snapshot(now)
	if err != nil || snapshot.Total.Tokens != 55 || snapshot.Total.CostUSD != 0.25 {
		t.Fatalf("ledger = %+v, %v; want 55 tokens and $0.25", snapshot.Total, err)
	}
}

// A write reads the file under the lock first, even when another process's write left the
// same size and time stamp, so it never stores over a count it did not see.
func TestBudgetRecordReadsTheFileAgainBeforeItWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.json")
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	first := &Budget{Ledger: NewBudgetLedger(path)}
	if err := first.Record(1, 0, now); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Budget{Ledger: NewBudgetLedger(path)}).Record(1, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := first.Record(1, 0, now); err != nil {
		t.Fatal(err)
	}
	snapshot, err := (&Budget{Ledger: NewBudgetLedger(path)}).Snapshot(now)
	if err != nil || snapshot.Total.Tokens != 3 {
		t.Fatalf("total = %+v, %v; want 3 tokens", snapshot.Total, err)
	}
}
