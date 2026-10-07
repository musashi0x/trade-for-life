package papermatch

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Job schedule and limits.
const (
	// equityActiveWindow is how recently an account must have been created, reset or traded
	// for the hourly job to value it. An abandoned account's curve is flat, and valuing it
	// every hour forever would grow the snapshot table with nothing anyone reads.
	equityActiveWindow = 30 * 24 * time.Hour

	// retention is how long snapshots and old-epoch history are kept; the spec promises at
	// least 90 days of equity history.
	retention = 90 * 24 * time.Hour

	// pruneEvery spaces prunes a day apart. A failed prune is retried on the next hourly run.
	pruneEvery = 24 * time.Hour

	// snapshotOffset runs the hourly job a minute past the hour. Snapshots are filed under
	// the hour the job runs in, and a timer that fires a few milliseconds early on the hour
	// itself would file under the previous hour, be ignored as a duplicate, and leave the
	// new hour with no snapshot at all.
	snapshotOffset = time.Minute

	// defaultStartDelay lets the worker settle, and the price feed fill the hash, before the
	// first run. Valuing accounts before any price has arrived would mark them all stale.
	defaultStartDelay = 30 * time.Second

	// defaultAccountPage is accounts per page. maxAccountPage is the store's own ceiling;
	// asking for more would come back short and end the paging early.
	defaultAccountPage = 500
	maxAccountPage     = 1000

	// jobStepTimeout bounds each database or Redis call; pruneTimeout the whole prune, which
	// may delete a day's worth of rows.
	jobStepTimeout = 15 * time.Second
	pruneTimeout   = 2 * time.Minute
)

const throttleSnapshot = "paper_equity_snapshot"

// JobsOptions configures Jobs.
type JobsOptions struct {
	Store  JobStore
	Prices PriceReader
	Logger *slog.Logger
	// Clock defaults to the real clock.
	Clock Clock
	// StaleAfter is the price age past which an account's equity counts as approximate in
	// the run summary; it should match the API's PaperPriceStaleAfter.
	StaleAfter time.Duration

	// StartDelay and PageSize override the defaults, for tests.
	StartDelay time.Duration
	PageSize   int
}

// Jobs runs the hourly equity snapshot and the daily prune.
type Jobs struct {
	store      JobStore
	prices     PriceReader
	logger     *slog.Logger
	clock      Clock
	staleAfter time.Duration
	startDelay time.Duration
	pageSize   int
	failures   *logging.Throttle
}

// SnapshotStats is what one equity run did.
type SnapshotStats struct {
	Pages         int
	Accounts      int
	Written       int
	StaleAccounts int
	WriteErrors   int
}

// NewJobs builds the jobs.
func NewJobs(opts JobsOptions) *Jobs {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.StartDelay <= 0 {
		opts.StartDelay = defaultStartDelay
	}
	if opts.PageSize <= 0 {
		opts.PageSize = defaultAccountPage
	}
	opts.PageSize = min(opts.PageSize, maxAccountPage)
	return &Jobs{
		store:      opts.Store,
		prices:     opts.Prices,
		logger:     opts.Logger,
		clock:      opts.Clock,
		staleAfter: opts.StaleAfter,
		startDelay: opts.StartDelay,
		pageSize:   opts.PageSize,
		failures:   logging.NewThrottle(0),
	}
}

// Run snapshots and prunes once shortly after start, then snapshots a minute past every
// hour and prunes once a day, until the context is cancelled.
func (j *Jobs) Run(ctx context.Context) {
	if !j.wait(ctx, j.startDelay) {
		return
	}
	now := j.clock.Now()
	j.runSnapshot(ctx, now)
	var lastPrune time.Time
	if j.runPrune(ctx, now) {
		lastPrune = now
	}

	for {
		now = j.clock.Now()
		next := now.Truncate(time.Hour).Add(time.Hour + snapshotOffset)
		if !j.wait(ctx, next.Sub(now)) {
			return
		}
		now = j.clock.Now()
		j.runSnapshot(ctx, now)
		if now.Sub(lastPrune) >= pruneEvery && j.runPrune(ctx, now) {
			lastPrune = now
		}
	}
}

func (j *Jobs) wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-j.clock.After(d):
		return true
	}
}

func (j *Jobs) runSnapshot(ctx context.Context, now time.Time) {
	stats, err := j.SnapshotEquity(ctx, now)
	if ctx.Err() != nil {
		return
	}
	attrs := []any{
		slog.Time("taken_at", now.Truncate(time.Hour)),
		slog.Int("pages", stats.Pages),
		slog.Int("accounts", stats.Accounts),
		slog.Int("written", stats.Written),
		slog.Int("stale_accounts", stats.StaleAccounts),
		slog.Int("write_errors", stats.WriteErrors),
		slog.Int64("duration_ms", j.clock.Now().Sub(now).Milliseconds()),
	}
	if err != nil {
		j.logger.Warn("paper equity snapshot stopped early", append(attrs,
			slog.String("error", err.Error()),
			slog.String("effect", "accounts not yet reached have no snapshot for this hour"))...)
		return
	}
	if stats.WriteErrors > 0 {
		j.logger.Warn("paper equity snapshot finished with failures", attrs...)
		return
	}
	j.logger.Info("paper equity snapshot finished", attrs...)
}

// SnapshotEquity values every account active in the last 30 days at the current prices and
// records one snapshot each, filed under now truncated to the hour.
//
// A missing or old price still produces a snapshot: papertrade.Equity marks an old price at
// its last value and leaves a missing one out, and the run counts those accounts as stale.
// A gap in the curve would be worse than an approximate point. A failed price read stops
// the run instead, because then every account would be valued at its USDT alone.
//
// A failed write skips that account and carries on. Writes are idempotent per account and
// hour, so a rerun in the same hour fills only what is missing.
func (j *Jobs) SnapshotEquity(ctx context.Context, now time.Time) (SnapshotStats, error) {
	var stats SnapshotStats
	takenAt := now.Truncate(time.Hour)
	since := now.Add(-equityActiveWindow)
	nowMs := now.UnixMilli()
	staleAfterMs := j.staleAfter.Milliseconds()

	afterID := uuid.Nil
	for {
		pageCtx, cancel := context.WithTimeout(ctx, jobStepTimeout)
		page, err := j.store.ActiveAccountBalances(pageCtx, since, afterID, j.pageSize)
		cancel()
		if err != nil {
			return stats, err
		}
		stats.Pages++
		if len(page) == 0 {
			return stats, nil
		}

		symbols := heldSymbols(page)
		priceCtx, cancel := context.WithTimeout(ctx, jobStepTimeout)
		samples, err := j.prices.GetMany(priceCtx, symbols)
		cancel()
		if err != nil {
			return stats, err
		}
		marks := make(map[string]papertrade.PriceSample, len(samples))
		for symbol, s := range samples {
			marks[symbol] = papertrade.PriceSample(s)
		}

		for _, acct := range page {
			equity, stale := papertrade.Equity(acct.Balances, marks, nowMs, staleAfterMs)
			stats.Accounts++
			if stale {
				stats.StaleAccounts++
			}
			writeCtx, cancel := context.WithTimeout(ctx, jobStepTimeout)
			// NetDeposits and NetTransfers are the values read with these balances, so the
			// snapshot's equity and its PnL baseline describe the same moment even if a deposit
			// or transfer lands before the write.
			err := j.store.InsertEquitySnapshot(
				writeCtx, acct.AccountID, acct.Epoch, takenAt, equity, acct.NetDeposits, acct.NetTransfers)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return stats, ctx.Err()
				}
				stats.WriteErrors++
				j.failures.Warn(j.logger, throttleSnapshot, "writing a paper equity snapshot failed",
					slog.String("account_id", acct.AccountID.String()),
					slog.String("error", err.Error()),
				)
				continue
			}
			stats.Written++
		}

		if len(page) < j.pageSize {
			return stats, nil
		}
		afterID = page[len(page)-1].AccountID
	}
}

// heldSymbols lists, once each, the symbol of every non-USDT asset any account holds.
func heldSymbols(page []store.AccountBalances) []string {
	seen := map[string]struct{}{}
	symbols := []string{}
	for _, acct := range page {
		for asset, b := range acct.Balances {
			if asset == papertrade.QuoteAsset || b.Total().IsZero() {
				continue
			}
			symbol := asset + papertrade.QuoteAsset
			if _, ok := seen[symbol]; ok {
				continue
			}
			seen[symbol] = struct{}{}
			symbols = append(symbols, symbol)
		}
	}
	return symbols
}

func (j *Jobs) runPrune(ctx context.Context, now time.Time) bool {
	deleted, err := j.Prune(ctx, now)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		j.logger.Warn("paper prune failed",
			slog.Int64("deleted", deleted),
			slog.String("error", err.Error()),
			slog.String("effect", "old rows stay until the next hourly attempt"),
		)
		return false
	}
	j.logger.Info("paper prune finished",
		slog.Int64("deleted", deleted),
		slog.Time("cutoff", now.Add(-retention)),
	)
	return true
}

// Prune deletes snapshots and old-epoch history (orders, fills, deposits, activity) older than
// the retention window.
func (j *Jobs) Prune(ctx context.Context, now time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, pruneTimeout)
	defer cancel()
	deleted, err := j.store.Prune(ctx, now.Add(-retention))
	if err != nil {
		return deleted, fmt.Errorf("prune paper history: %w", err)
	}
	return deleted, nil
}
