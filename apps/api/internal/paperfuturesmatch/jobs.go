package paperfuturesmatch

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Job cadence, matching the spot jobs: an hourly snapshot a minute past the hour, a daily
// prune of what is older than ninety days.
const (
	jobsRetention    = 90 * 24 * time.Hour
	jobsPruneEvery   = 24 * time.Hour
	snapshotOffset   = time.Minute
	jobsStartDelay   = 30 * time.Second
	walletPage       = 500
	jobsStepTimeout  = 15 * time.Second
	jobsPruneTimeout = 2 * time.Minute
)

// JobStore is the part of store.PaperFuturesStore the jobs use.
type JobStore interface {
	ActiveWallets(ctx context.Context, afterID uuid.UUID, limit int) ([]store.FuturesWalletSnapshot, error)
	InsertEquitySnapshot(ctx context.Context, accountID uuid.UUID, epoch int32, takenAt time.Time, equity, netTransfers decimal.Decimal) error
	Prune(ctx context.Context, olderThan time.Time) (int64, error)
}

// MarkReader is the part of prices.FuturesStore the equity job uses.
type MarkReader interface {
	GetMarks(ctx context.Context, symbols []string) (map[string]prices.Mark, error)
}

// Jobs runs the hourly futures equity snapshot and the daily prune.
type Jobs struct {
	store      JobStore
	marks      MarkReader
	logger     *slog.Logger
	now        func() time.Time
	staleAfter time.Duration
	startDelay time.Duration
}

// JobsOptions configures Jobs.
type JobsOptions struct {
	Store      JobStore
	Marks      MarkReader
	Logger     *slog.Logger
	Now        func() time.Time
	StaleAfter time.Duration
	// StartDelay overrides the wait before the first run, for tests.
	StartDelay time.Duration
}

// NewJobs builds the jobs.
func NewJobs(opts JobsOptions) *Jobs {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.StartDelay <= 0 {
		opts.StartDelay = jobsStartDelay
	}
	if opts.StaleAfter <= 0 {
		opts.StaleAfter = 10 * time.Second
	}
	return &Jobs{store: opts.Store, marks: opts.Marks, logger: opts.Logger, now: opts.Now,
		staleAfter: opts.StaleAfter, startDelay: opts.StartDelay}
}

// Run snapshots once after the start delay and then a minute past every hour, and prunes once
// a day, until the context is cancelled.
func (j *Jobs) Run(ctx context.Context) {
	if !sleep(ctx, j.startDelay) {
		return
	}
	now := j.now()
	j.snapshot(ctx, now)
	lastPrune := now
	j.prune(ctx, now)
	for {
		now = j.now()
		next := now.Truncate(time.Hour).Add(time.Hour + snapshotOffset)
		if !sleep(ctx, next.Sub(now)) {
			return
		}
		now = j.now()
		j.snapshot(ctx, now)
		if now.Sub(lastPrune) >= jobsPruneEvery {
			j.prune(ctx, now)
			lastPrune = now
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// SnapshotStats is one snapshot run.
type SnapshotStats struct {
	Wallets, Written, StaleMarks, Errors int
}

// Snapshot values every active wallet at its positions' marks and records it under the hour.
// A position whose mark is missing or stale is valued at its margin and counted, so a snapshot
// is never skipped for want of one price.
func (j *Jobs) Snapshot(ctx context.Context, now time.Time) SnapshotStats {
	takenAt := now.Truncate(time.Hour)
	var stats SnapshotStats
	after := uuid.Nil
	for {
		pctx, cancel := context.WithTimeout(ctx, jobsStepTimeout)
		page, err := j.store.ActiveWallets(pctx, after, walletPage)
		cancel()
		if err != nil {
			stats.Errors++
			return stats
		}
		symbols := map[string]struct{}{}
		for _, w := range page {
			for _, p := range w.Positions {
				symbols[p.Symbol] = struct{}{}
			}
		}
		list := make([]string, 0, len(symbols))
		for s := range symbols {
			list = append(list, s)
		}
		mctx, cancel := context.WithTimeout(ctx, jobsStepTimeout)
		marks, err := j.marks.GetMarks(mctx, list)
		cancel()
		if err != nil {
			marks = map[string]prices.Mark{}
		}

		for _, w := range page {
			stats.Wallets++
			positions := make([]paperfutures.Position, len(w.Positions))
			values := make([]decimal.Decimal, len(w.Positions))
			for i, p := range w.Positions {
				positions[i] = p.Engine()
				if mark, ok := marks[p.Symbol]; ok && now.Sub(time.UnixMilli(mark.EventTime)) <= j.staleAfter {
					values[i] = mark.MarkPrice
				} else {
					stats.StaleMarks++
				}
			}
			equity := paperfutures.Equity(w.Balance, w.Locked, positions, values)
			wctx, cancel := context.WithTimeout(ctx, jobsStepTimeout)
			err := j.store.InsertEquitySnapshot(wctx, w.AccountID, w.Epoch, takenAt, equity, w.NetTransfers)
			cancel()
			if err != nil {
				stats.Errors++
				continue
			}
			stats.Written++
		}
		if len(page) < walletPage {
			return stats
		}
		after = page[len(page)-1].AccountID
	}
}

func (j *Jobs) snapshot(ctx context.Context, now time.Time) {
	stats := j.Snapshot(ctx, now)
	if ctx.Err() != nil {
		return
	}
	attrs := []any{
		slog.Int("wallets", stats.Wallets), slog.Int("written", stats.Written),
		slog.Int("stale_marks", stats.StaleMarks), slog.Int("errors", stats.Errors),
	}
	if stats.Errors > 0 {
		j.logger.Warn("futures equity snapshot finished with errors", attrs...)
		return
	}
	j.logger.Info("futures equity snapshot", attrs...)
}

func (j *Jobs) prune(ctx context.Context, now time.Time) {
	pctx, cancel := context.WithTimeout(ctx, jobsPruneTimeout)
	defer cancel()
	n, err := j.store.Prune(pctx, now.Add(-jobsRetention))
	if err != nil {
		if ctx.Err() == nil {
			j.logger.Warn("futures prune failed", slog.String("error", err.Error()))
		}
		return
	}
	j.logger.Info("futures prune", slog.Int64("rows_deleted", n))
}
