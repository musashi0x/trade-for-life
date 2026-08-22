// Package scanloop drives server-side scanning.
//
// It is the orchestration the TypeScript ScanEngine performs in a browser — cycle
// scheduling, cache-aware fetching, and recompute on candle close — rebuilt around what the
// server actually has: a WebSocket feeding closed candles, a shared Redis cache, and a
// shared request budget. The classification itself is not here; that is internal/scanner,
// which both languages test against the same fixtures.
//
// This runs in the worker only, and the worker is single-instance. Two copies would scan
// the same symbols twice and write the same rows twice for no benefit.
package scanloop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
)

// Defaults.
const (
	// CycleInterval is how often the full scan set is swept. It matches the browser's old
	// cadence; the steady-state cost is low because the cache only refetches a series whose
	// candle has actually closed.
	CycleInterval = time.Minute

	// MaxConcurrentSymbols bounds how many symbols are analysed at once. The request budget
	// is the real limit on upstream traffic; this bounds the CPU and the number of
	// in-flight cache reads.
	MaxConcurrentSymbols = 8

	// StaleCandleMultiple is how many candle durations may pass before a result counts as
	// stale. Two rather than one: a result computed just before a close is one candle
	// behind the instant that candle closes, which is normal rather than a problem.
	StaleCandleMultiple = 2
)

// Store is the persistence surface the loop needs.
type Store interface {
	// ScanSymbols returns the eligible symbols, highest volume first.
	ScanSymbols(ctx context.Context, minQuoteVolume float64, limit int) ([]string, error)
	// UniverseInfo returns the symbol metadata the screener rows carry.
	UniverseInfo(ctx context.Context, symbols []string) (map[string]scanner.SymbolInfo, error)
	// SaveScanResult persists one symbol's latest result.
	SaveScanResult(ctx context.Context, result Result) error
	// PruneScanResults drops rows for symbols outside the current set.
	PruneScanResults(ctx context.Context, symbols []string) error
}

// Candles supplies closed-candle series, from the shared cache and from upstream on a miss.
type Candles interface {
	Series(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, error)
}

// CrossSink receives one closed-candle series per (symbol, timeframe) the loop evaluates, for
// the EMA7×EMA25 cross+confirm detector that feeds Telegram alerts.
//
// It mirrors AlertSink for the same reason: the delivery path is not this package's to own,
// and one that blocked the sweep would slow every account's scan. So it returns nothing —
// the implementation logs and counts its own failures, and a broken producer costs alerts
// rather than the screener.
//
// The loop calls it once per timeframe it loaded a series for, on the goroutine that
// analysed the symbol. The same closed candle is handed over repeatedly — the loop sweeps on
// a timer and recomputes on every candle close — so an implementation must be idempotent per
// candle rather than assuming one call per close.
type CrossSink interface {
	Cross(ctx context.Context, symbol string, timeframe indicators.Timeframe, candles []indicators.Candle)
}

// CrossCycleReporter is the optional half of CrossSink: a producer that keeps per-cycle
// counters implements it, and the loop calls it once at the end of every cycle so those
// numbers are logged beside the cycle that produced them. A sink that does not implement it
// is simply never called.
type CrossCycleReporter interface {
	ReportCycle(ctx context.Context)
}

// nopCrossSink is the default, so a worker with the crossover producer disabled still scans.
type nopCrossSink struct{}

func (nopCrossSink) Cross(context.Context, string, indicators.Timeframe, []indicators.Candle) {}

// Result is one symbol's persisted scan output.
type Result struct {
	Row scanner.ScanResult
	// NewestCandleOpenTime is the newest candle open time consumed per timeframe, which is
	// what staleness is derived from at read time.
	NewestCandleOpenTime map[indicators.Timeframe]int64
	CycleID              string
}

// Options configures the loop.
type Options struct {
	Store   Store
	Candles Candles
	Budget  *binance.Budget
	Logger  *slog.Logger
	Now     func() time.Time

	// Accounts and Deduper together switch alert evaluation on. Without both the loop is the
	// screener alone, which is what the tests that only exercise scanning run with.
	Accounts Accounts
	Deduper  Deduper
	// Sink defaults to discarding decisions, so a worker without persistence still scans.
	Sink AlertSink
	// CrossSink defaults to discarding series, so a worker without the crossover producer
	// still scans.
	CrossSink CrossSink

	// Settings are the system-wide scan settings. Deliberately not per-account: results are
	// computed once and each account's enabled timeframes filter them, so two users with
	// different timeframes still share one computation.
	Settings scanner.Settings

	MinQuoteVolume24h float64
	// MaxScanSymbols caps the scan set. Zero means unbounded.
	MaxScanSymbols int

	CycleInterval        time.Duration
	MaxConcurrentSymbols int
}

// Loop is the scan loop.
type Loop struct {
	store    Store
	candles  Candles
	budget   *binance.Budget
	logger   *slog.Logger
	now      func() time.Time
	settings scanner.Settings

	accounts  Accounts
	deduper   Deduper
	sink      AlertSink
	crossSink CrossSink
	// accountSnapshot is the per-account configuration the sweep evaluates against. An atomic
	// pointer rather than a locked field: every symbol of every cycle reads it, and it is
	// replaced once per cycle.
	accountSnapshot atomic.Pointer[accountSet]

	// stateMu guards states, separately from mu: the sweep's workers touch it for every
	// symbol, and sharing a lock with the scan set would make them contend with the status
	// endpoint.
	stateMu sync.Mutex
	states  map[string]symbolState

	minQuoteVolume float64
	maxSymbols     int
	interval       time.Duration
	concurrency    int

	mu sync.Mutex
	// scanSet is the symbol list the current cycle covers, with its metadata.
	scanSet   []string
	info      map[string]scanner.SymbolInfo
	truncated bool
	// lastCycle records when the last full sweep finished, for the status endpoint.
	lastCycle time.Time

	// closes carries candle-close recomputes off the stream's read loop. A shard must not
	// block on analysis or on Postgres: it would stop consuming frames for every other
	// stream it carries.
	closes chan binance.CandleCloseEvent
}

// closeQueueSize bounds the recompute queue. Overflow is dropped with a warning rather than
// blocking a read loop, because the next cycle recomputes the symbol anyway — a dropped
// close costs freshness, not correctness.
const closeQueueSize = 512

// New builds the loop.
func New(opts Options) *Loop {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.CycleInterval <= 0 {
		opts.CycleInterval = CycleInterval
	}
	if opts.MaxConcurrentSymbols <= 0 {
		opts.MaxConcurrentSymbols = MaxConcurrentSymbols
	}
	if len(opts.Settings.EnabledTimeframes) == 0 {
		opts.Settings.EnabledTimeframes = indicators.TimeframeOrder
	}
	if opts.Sink == nil {
		opts.Sink = nopAlertSink{}
	}
	if opts.CrossSink == nil {
		opts.CrossSink = nopCrossSink{}
	}

	return &Loop{
		store:          opts.Store,
		candles:        opts.Candles,
		budget:         opts.Budget,
		logger:         opts.Logger,
		now:            opts.Now,
		settings:       opts.Settings,
		accounts:       opts.Accounts,
		deduper:        opts.Deduper,
		sink:           opts.Sink,
		crossSink:      opts.CrossSink,
		states:         map[string]symbolState{},
		minQuoteVolume: opts.MinQuoteVolume24h,
		maxSymbols:     opts.MaxScanSymbols,
		interval:       opts.CycleInterval,
		concurrency:    opts.MaxConcurrentSymbols,
		info:           map[string]scanner.SymbolInfo{},
		closes:         make(chan binance.CandleCloseEvent, closeQueueSize),
	}
}

// OnCandleClose queues a recompute for the symbol whose candle just closed.
//
// This runs on a shard's read loop, so it only enqueues: the analysis and the write happen
// on the loop's own goroutine.
func (l *Loop) OnCandleClose(event binance.CandleCloseEvent) {
	select {
	case l.closes <- event:
	default:
		l.logger.Warn("scan recompute queue full, dropping a candle close",
			slog.String("symbol", event.Symbol),
			slog.String("timeframe", string(event.Timeframe)),
			slog.String("effect", "the next cycle recomputes this symbol"),
		)
	}
}

// Run drives the loop until the context is cancelled.
func (l *Loop) Run(ctx context.Context) error {
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		l.runCloses(ctx)
	}()

	// One cycle up front, so a restart does not leave the screener empty for a full
	// interval.
	l.seedFirstCycle(ctx)

	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		case <-ticker.C:
			l.cycle(ctx)
		}
	}
}

// seedFirstCycle runs the first sweep inside the alert grace period.
//
// A restart carries no previous state, so every confirmation currently standing reads as a
// fresh transition; delivering those shows a user a burst of alerts for moves they already
// missed. The period is ended in a defer, because a first cycle that returns early — a
// cancelled context, a panic in a worker — would otherwise leave the worker silent forever.
func (l *Loop) seedFirstCycle(ctx context.Context) {
	if l.deduper == nil {
		l.cycle(ctx)
		return
	}

	l.deduper.BeginSeeding()
	defer l.deduper.EndSeeding()
	l.cycle(ctx)
}

// runCloses recomputes symbols as their candles close.
func (l *Loop) runCloses(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-l.closes:
			l.recompute(ctx, event.Symbol)
		}
	}
}

// Status is a snapshot for the status endpoint.
type Status struct {
	ScanSymbols    int   `json:"scanSymbols"`
	Truncated      bool  `json:"truncated"`
	LastCycleAgeMs int64 `json:"lastCycleAgeMs"`
}

// Status reports the loop's current state.
func (l *Loop) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()

	var age int64
	if !l.lastCycle.IsZero() {
		age = l.now().Sub(l.lastCycle).Milliseconds()
	}
	return Status{
		ScanSymbols:    len(l.scanSet),
		Truncated:      l.truncated,
		LastCycleAgeMs: age,
	}
}

// newCycleID returns an identifier stamped on every line a cycle emits, so "why did this
// fire" resolves to that cycle's logs.
func newCycleID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
