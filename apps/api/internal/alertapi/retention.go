package alertapi

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// SweepInterval is how often expired alerts are deleted.
//
// Hourly rather than nightly: a sweep that runs once a day has to delete a day's expiry in
// one pass, and a process restarting on a deploy cadence faster than that may never reach
// it. Hourly keeps each pass small enough to be uninteresting and makes missing one
// harmless.
const SweepInterval = time.Hour

// Pruner is the retention surface the sweeper needs.
type Pruner interface {
	PruneAlerts(ctx context.Context, cutoff time.Time) (int, error)
}

// SweeperOptions configures the sweeper.
type SweeperOptions struct {
	Pruner Pruner
	// Retention is how long an alert stays in history. A non-positive value is refused
	// rather than defaulted, because "delete everything older than now" is what a zero would
	// mean and it would empty the table.
	Retention time.Duration
	Interval  time.Duration
	Logger    *slog.Logger
	Now       func() time.Time
}

// Sweeper deletes alerts past the retention window.
//
// It runs in the API rather than the worker. The API is the process that is always up —
// the worker is single-instance and is the one that restarts — and the sweep is an
// idempotent DELETE, so it does not need the worker's exclusivity. Several replicas running
// this ticker is handled a level down, by the advisory lock the store takes.
//
// If the sweep never runs, nothing breaks and nothing is lost: history keeps being served
// correctly, the endpoints keep working, and the alerts table simply grows without bound
// until reads slow down and the disk fills. It is a chore, not a correctness requirement,
// which is why a failed pass is a warning and the next tick just tries again.
type Sweeper struct {
	pruner    Pruner
	retention time.Duration
	interval  time.Duration
	logger    *slog.Logger
	now       func() time.Time
}

// ErrNoRetentionWindow is returned when the sweeper is built without a retention window.
var ErrNoRetentionWindow = errors.New("alert retention must be a positive duration")

// NewSweeper builds the sweeper.
func NewSweeper(opts SweeperOptions) (*Sweeper, error) {
	if opts.Retention <= 0 {
		return nil, ErrNoRetentionWindow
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
		retention: opts.Retention,
		interval:  opts.Interval,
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

	deleted, err := s.pruner.PruneAlerts(ctx, cutoff)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Warning rather than error: history is still served correctly and every endpoint
		// still works. What is lost is the bound on the table's size, which matters over
		// weeks rather than now.
		s.logger.Warn("alert retention sweep failed",
			slog.String("error", err.Error()),
			slog.String("effect", "expired alerts remain in the table until a later sweep"),
			slog.Int("alerts_deleted", deleted),
		)
		return
	}

	if deleted == 0 {
		return
	}
	s.logger.Info("swept expired alerts",
		slog.Int("alerts_deleted", deleted),
		slog.Int64("retention_hours", int64(s.retention/time.Hour)),
	)
}
