package session

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// CostMeter adds up what a run's model responses cost, in US dollars, from the pricing of
// the model that answered each one. A run's meter also adds into the meter of the context
// the run started in: the HTTP executor puts one there to report the run's cost. Sub-agent
// runs start on their manager's context, not the calling run's; the sub-agent launcher puts
// the calling run's meter on the child's context, so the child's spend counts toward the
// caller's cost, max_run_cost_usd and budget. A run with a budget records its meter's spend
// after each round; a child that ends records what the caller's meter holds beyond that
// (RecordUnrecordedSpend), so a background child's spend after the caller's last round
// reaches the budget too. The meter also counts the tokens of the sub-agent runs counted
// toward its run (AddTokens; a run's own tokens are recorded from its responses), so the
// budget counts a child's tokens as well as its cost.
type CostMeter struct {
	parent *CostMeter
	mu     sync.Mutex
	total  float64
	priced int64
	tokens int64
	// budget is the budget of the run that owns the meter, nil when it has none; recorded
	// and recordedTokens are the parts of total and tokens already recorded in it.
	budget         *Budget
	recorded       float64
	recordedTokens int64
}

// NewCostMeter returns a meter that also adds into parent; parent may be nil.
func NewCostMeter(parent *CostMeter) *CostMeter { return &CostMeter{parent: parent} }

// Add counts the cost of one priced response.
func (m *CostMeter) Add(usd float64) {
	for meter := m; meter != nil; meter = meter.parent {
		meter.mu.Lock()
		meter.total += usd
		meter.priced++
		meter.mu.Unlock()
	}
}

// AddTokens counts the tokens of one response of a sub-agent run counted toward the
// meter's run.
func (m *CostMeter) AddTokens(tokens int64) {
	if tokens <= 0 {
		return
	}
	for meter := m; meter != nil; meter = meter.parent {
		meter.mu.Lock()
		meter.tokens += tokens
		meter.mu.Unlock()
	}
}

// Budget returns the budget of the nearest meter of the chain that has one, the budget
// RecordUnrecordedSpend records in; nil when none has.
func (m *CostMeter) Budget() *Budget {
	for meter := m; meter != nil; meter = meter.parent {
		meter.mu.Lock()
		budget := meter.budget
		meter.mu.Unlock()
		if budget != nil {
			return budget
		}
	}
	return nil
}

// takeUnrecordedTokens returns the tokens counted with AddTokens and not recorded in the
// budget yet, and marks them recorded.
func (m *CostMeter) takeUnrecordedTokens() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	delta := m.tokens - m.recordedTokens
	m.recordedTokens = m.tokens
	return delta
}

// takeUnrecorded returns the part of the total not recorded in the budget yet and marks it
// recorded.
func (m *CostMeter) takeUnrecorded() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	delta := m.total - m.recorded
	m.recorded = m.total
	return delta
}

// RecordUnrecordedSpend records, in the budget of the nearest meter of the chain that has
// one, the tokens and cost that meter counted since its run last recorded. A sub-agent
// launcher calls it after each response of a child and when the child ends. Nothing is
// recorded twice: the run's next round records only what is still left.
func (m *CostMeter) RecordUnrecordedSpend(now time.Time) error {
	for meter := m; meter != nil; meter = meter.parent {
		meter.mu.Lock()
		budget := meter.budget
		meter.mu.Unlock()
		if budget != nil {
			return budget.Record(meter.takeUnrecordedTokens(), meter.takeUnrecorded(), now)
		}
	}
	return nil
}

// Total is what the priced responses cost so far, and how many there were.
func (m *CostMeter) Total() (float64, int64) {
	if m == nil {
		return 0, 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.total, m.priced
}

type costMeterKey struct{}

// WithCostMeter returns ctx carrying meter; a provider client that knows its model's
// pricing adds each response's cost to the meter of the context it streams with.
func WithCostMeter(ctx context.Context, meter *CostMeter) context.Context {
	return context.WithValue(ctx, costMeterKey{}, meter)
}

// CostMeterFrom returns the meter of ctx, or nil.
func CostMeterFrom(ctx context.Context) *CostMeter {
	meter, _ := ctx.Value(costMeterKey{}).(*CostMeter)
	return meter
}

// RunCostLimitError is returned when a run has cost max_run_cost_usd and the model asked
// for another round. Its text holds only numbers the harness counted, so a client may read it.
type RunCostLimitError struct {
	Used  float64
	Limit float64
}

func (e *RunCostLimitError) Error() string {
	return fmt.Sprintf("The run stopped before its next round: it cost $%.4f, which reached the max_run_cost_usd limit of $%.4f.", e.Used, e.Limit)
}

// RunDurationLimitError is returned when a run took max_run_duration_ms and was stopped.
// Its text holds only the configured limit, so a client may read it.
type RunDurationLimitError struct {
	Limit time.Duration
}

func (e *RunDurationLimitError) Error() string {
	return fmt.Sprintf("The run was stopped: it ran for the max_run_duration_ms limit of %s.", e.Limit)
}

// ClientMessage is the error's text, which names only the configured limit.
func (e *RunDurationLimitError) ClientMessage() string { return e.Error() }
