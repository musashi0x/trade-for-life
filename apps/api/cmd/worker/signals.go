package main

import (
	"context"
	"log/slog"
	"time"
)

// signalSweepInterval is how often the worker prunes the signals feed. Signals arrive at most
// once per 1h candle per symbol, so an hourly sweep keeps the table within an hour of its
// retention window without running often enough to matter.
const signalSweepInterval = time.Hour

// signalPruner is the part of store.SignalStore the sweep uses, so tests can supply a fake.
type signalPruner interface {
	PruneSignals(ctx context.Context, cutoff time.Time) (deleted int, swept bool, err error)
}

// runSignalRetention sweeps once at start and then every interval until ctx is cancelled.
//
// Sweeping at start means a worker that was down for a while catches up at once rather than
// an hour later. A failed sweep is logged and left to the next tick: the rows it would have
// deleted are still there, and nothing reads them as anything but old signals.
func runSignalRetention(
	ctx context.Context, pruner signalPruner, retention, interval time.Duration, logger *slog.Logger,
) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		sweepSignals(ctx, pruner, time.Now().Add(-retention), logger)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepSignals runs one sweep and logs one summary line for it.
func sweepSignals(ctx context.Context, pruner signalPruner, cutoff time.Time, logger *slog.Logger) {
	deleted, swept, err := pruner.PruneSignals(ctx, cutoff)
	if err != nil {
		// Cancellation is the worker shutting down mid-sweep, not a fault.
		if ctx.Err() != nil {
			return
		}
		logger.Warn("signals.retention.failed",
			slog.Int("deleted", deleted),
			slog.String("error", err.Error()),
		)
		return
	}
	logger.Info("signals.retention",
		slog.Int("deleted", deleted),
		slog.Bool("swept", swept),
		slog.Time("cutoff", cutoff),
	)
}
