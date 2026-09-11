// Package watchlistapi holds the background work that bounds the watchlists table.
//
// It is a sibling of alertapi and deliberately the same shape: a ticker, a bounded delete,
// and an advisory lock taken a level down in the store. Watchlist expiry is the alert sweep
// with a different table and one extra rule, that a user can keep a symbol by re-adding it.
package watchlistapi

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// SweepInterval is how often expired watchlist rows are deleted.
//
// Hourly rather than nightly, for the same reason as the alert sweep: a pass that runs once
// a day has to delete a day's expiry at once, and a process restarting on a deploy cadence
// faster than that may never reach it. Hourly keeps each pass small and makes missing one
// harmless — a row that has already lived its window is not harmed by going an hour late.
const SweepInterval = time.Hour

// Pruner deletes expired rows, reporting whether this process did the sweeping.
type Pruner interface {
	PruneWatchlists(ctx context.Context, cutoff time.Time) (deleted int, swept bool, err error)
}

// Counter reports what a sweep would delete without deleting it.
type Counter interface {
	CountExpiredWatchlistRows(ctx context.Context, cutoff time.Time) (int, error)
}

// SweeperOptions configures the sweeper.
type SweeperOptions struct {
	Pruner Pruner
	// Counter is only consulted in dry-run mode and may be nil otherwise.
	Counter Counter
	// Retention is how long a watchlist row stays before it expires. A non-positive value is
	// refused rather than defaulted: zero means "no expiry" to the caller, and the caller
	// expresses that by not building a sweeper at all, so a zero arriving here is a bug.
	Retention time.Duration
	Interval  time.Duration
	// DryRun counts what a sweep would delete and deletes nothing. It is how a first
	// production pass is sized before any row is removed.
	DryRun bool
	Logger *slog.Logger
	Now    func() time.Time
}

// Sweeper deletes watchlist rows past the retention window.
//
// It runs in the API rather than the worker, for the reasons alertapi.Sweeper gives: the API
// is the process that is always up, the worker is the one that restarts, and the sweep is an
// idempotent DELETE that does not need the worker's exclusivity. Several replicas running
// this ticker is handled a level down, by the advisory lock the store takes.
//
// If the sweep never runs, nothing breaks and nothing is lost: watchlists keep working and
// every symbol on them keeps being scanned. What is lost is the bound on the watched
// universe, which is a cost that grows over weeks. It is a chore, not a correctness
// requirement, which is why a failed pass is a warning and the next tick just tries again.
type Sweeper struct {
	pruner    Pruner
	counter   Counter
	retention time.Duration
	interval  time.Duration
	dryRun    bool
	logger    *slog.Logger
	now       func() time.Time
}

// ErrNoRetentionWindow is returned when the sweeper is built without a retention window.
var ErrNoRetentionWindow = errors.New("watchlist retention must be a positive duration")

// ErrNoCounter is returned when a dry-run sweeper is built without something to count with.
var ErrNoCounter = errors.New("a dry-run sweeper needs a counter")

// NewSweeper builds the sweeper.
func NewSweeper(opts SweeperOptions) (*Sweeper, error) {
	if opts.Retention <= 0 {
		return nil, ErrNoRetentionWindow
	}
	if opts.DryRun && opts.Counter == nil {
		return nil, ErrNoCounter
	}
	if opts.Interval <= 0 {
		opts.Interval = SweepInterval
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Sweeper{
		pruner:    opts.Pruner,
		counter:   opts.Counter,
		retention: opts.Retention,
		interval:  opts.Interval,
		dryRun:    opts.DryRun,
		logger:    opts.Logger,
		now:       opts.Now,
	}, nil
}

// Run sweeps on the interval until the context is cancelled.
//
// The first sweep waits for the first tick rather than running at startup. A deploy that
// rolls several replicas would otherwise have all of them contend for the lock in the same
// second, which is work spent for one pass that any of them would have done a moment later.
func (s *Sweeper) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			s.Sweep(ctx)
		}
	}
}

// Sweep runs one pass.
func (s *Sweeper) Sweep(ctx context.Context) {
	cutoff := s.now().Add(-s.retention)

	deleted, swept, err := s.sweep(ctx, cutoff)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Warning rather than error: every watchlist is still served correctly and every
		// symbol on one is still scanned. What is lost is the bound on the watched universe,
		// which matters over weeks rather than now.
		s.logger.Warn("watchlist retention sweep failed",
			slog.String("error", err.Error()),
			slog.String("effect", "expired watchlist rows remain until a later sweep"),
			slog.Int("watchlist_rows_deleted", deleted),
		)
		return
	}

	// Unlike the alert sweep, a pass that deleted nothing is still reported. This one deletes
	// rows a user put there by hand, so "the sweep ran and found nothing" and "the sweep was
	// never constructed" have to be distinguishable in the logs without turning on debug.
	// One line an hour is a price worth paying for that; per-row lines would not be.
	s.logger.Info("swept expired watchlist rows",
		slog.Int("watchlist_rows_deleted", deleted),
		slog.Bool("swept", swept),
		slog.Bool("dry_run", s.dryRun),
		slog.Time("cutoff", cutoff),
		slog.Int64("retention_hours", int64(s.retention/time.Hour)),
	)
}

// sweep performs the pass, counting instead of deleting in dry-run mode.
//
// A dry run reports swept=true: it did the work it was asked to do, and it takes no lock
// because counting is not a mutation that two replicas can conflict over.
func (s *Sweeper) sweep(ctx context.Context, cutoff time.Time) (int, bool, error) {
	if s.dryRun {
		count, err := s.counter.CountExpiredWatchlistRows(ctx, cutoff)
		if err != nil {
			return 0, false, err
		}
		return count, true, nil
	}
	return s.pruner.PruneWatchlists(ctx, cutoff)
}
