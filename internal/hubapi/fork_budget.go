package hubapi

import (
	"fmt"
	"sync/atomic"
)

const (
	// MaxBackgroundSyncGitForks is the maximum number of git subprocesses
	// permitted on a background-synced toggle/save hot path (strategy.md invariant).
	MaxBackgroundSyncGitForks = 18
	// MaxOwnerSendGitForks is the maximum number of git subprocesses permitted
	// on an owner-signed Send hot path (strategy.md invariant).
	MaxOwnerSendGitForks = 20
)

// ForkBudget tracks subprocess spawn counts for hot-path regression checks
// matching crates/mixtape-web/src/fork_budget.rs.
type ForkBudget struct {
	limit int64
	count atomic.Int64
}

// NewForkBudget creates a ForkBudget with the given upper bound.
func NewForkBudget(limit int) *ForkBudget {
	return &ForkBudget{limit: int64(limit)}
}

// Record increments the observed subprocess count and returns the updated total.
func (b *ForkBudget) Record() int64 {
	return b.count.Add(1)
}

// Count returns the total number of recorded forks so far.
func (b *ForkBudget) Count() int64 {
	return b.count.Load()
}

// Check returns an error if recorded forks exceed the configured budget.
func (b *ForkBudget) Check(label string) error {
	got := b.count.Load()
	if b.limit > 0 && got > b.limit {
		return fmt.Errorf("%s exceeded git fork budget: %d > %d", label, got, b.limit)
	}
	return nil
}
