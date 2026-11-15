package session

import (
	"context"
	"sync"

	"jad/backend-go/internal/tools"
)

// AnsweringModel records which model answered a round when a fallback did. The runner puts a
// fresh one on the context of each round (WithAnsweringModel) and the fallback streamer, which
// is shared by runs and sees only the request's context, writes into it. Writes follow the
// attempts of the round, so the last write wins: an overflow retry of the round reuses the
// holder and its answer replaces the earlier one. All methods accept a nil receiver, and a
// holder nobody wrote to means the primary model answered.
type AnsweringModel struct {
	mu       sync.Mutex
	fallback *tools.ModelInfo
}

// Record sets the fallback model that answered, or clears it when the primary answered
// (target nil). The holder keeps its own copy of target.
func (a *AnsweringModel) Record(target *tools.ModelInfo) {
	if a == nil {
		return
	}
	var kept *tools.ModelInfo
	if target != nil {
		copied := *target
		kept = &copied
	}
	a.mu.Lock()
	a.fallback = kept
	a.mu.Unlock()
}

// Fallback returns the fallback model that answered, or nil when the primary did or nothing was
// recorded. The result is a copy.
func (a *AnsweringModel) Fallback() *tools.ModelInfo {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fallback == nil {
		return nil
	}
	copied := *a.fallback
	return &copied
}

type answeringModelKey struct{}

// WithAnsweringModel returns ctx carrying holder; a streamer that answers with a fallback model
// records it in the holder of the context it streams with.
func WithAnsweringModel(ctx context.Context, holder *AnsweringModel) context.Context {
	return context.WithValue(ctx, answeringModelKey{}, holder)
}

// AnsweringModelFrom returns the holder of ctx, or nil.
func AnsweringModelFrom(ctx context.Context) *AnsweringModel {
	holder, _ := ctx.Value(answeringModelKey{}).(*AnsweringModel)
	return holder
}
