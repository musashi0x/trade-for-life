// Package ingest drives market-data ingestion.
//
// It owns the loop that keeps the symbol universe current, the live stream subscriptions
// aligned with what anyone needs, and the closed-candle cache filled. It deliberately does
// not classify anything: the scan loop consumes what this produces.
//
// This runs in the worker only. The worker is single-instance because it holds the Binance
// connections and spends the shared weight budget, and a second copy would double upstream
// load against a per-IP limit.
package ingest

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Default cadences.
const (
	// UniverseRefreshInterval bounds how stale the listing may get. New pairs appear and
	// delistings happen on the order of days, so an hour is generous.
	UniverseRefreshInterval = time.Hour

	// ReconcileInterval bounds how long a watchlist edit waits for a live stream. Reading
	// the watchlists is one indexed query, so this is cheap enough to keep tight.
	ReconcileInterval = 30 * time.Second
)

// Store is the database surface ingestion needs.
type Store interface {
	// ReplaceUniverse persists the discovered universe and marks everything absent from it
	// ineligible, returning the symbols that were eligible before and no longer are.
	ReplaceUniverse(ctx context.Context, universe []binance.SymbolInfo) (newlyIneligible []string, err error)
	// ScanSymbols returns the eligible symbols the scan loop covers.
	ScanSymbols(ctx context.Context, minQuoteVolume float64, limit int) ([]string, error)
	// Watchlists returns every account's watched symbols and enabled timeframes.
	Watchlists(ctx context.Context) ([]binance.AccountWatchlist, error)
}

// Options configures the service.
type Options struct {
	Client *binance.Client
	Cache  *binance.KlineCache
	Store  Store
	Logger *slog.Logger
	Now    func() time.Time

	// Budget is the shared weight budget the client spends. It is supplied here only so
	// each fetch cycle can report what it cost; the client holds its own reference for
	// actually reserving weight. A nil Budget omits the weight attributes.
	Budget *binance.Budget

	// ScanTimeframes are the timeframes the scan loop evaluates for every eligible symbol.
	ScanTimeframes []indicators.Timeframe
	// MinQuoteVolume24h is the floor for entering the scan set.
	MinQuoteVolume24h float64
	// MaxScanSymbols caps the scan set. Zero means unbounded.
	MaxScanSymbols int

	UniverseRefreshInterval time.Duration
	ReconcileInterval       time.Duration

	// StreamOptions is passed through, with the candle-close and reconnect handlers
	// supplied by this package.
	StreamOptions binance.StreamOptions

	// OnCandleClose is called after the cache has been updated, so the scan loop can
	// recompute. It must not block: it runs on a shard's read loop.
	OnCandleClose func(binance.CandleCloseEvent)

	// OnUniverseRefreshed is called after a refreshed universe has been persisted, with
	// every eligible symbol and the symbols this refresh retired. It runs on the ingestion
	// loop, so it must be quick: a slow hook delays the next reconciliation. It is not
	// called when the refresh fails, so a consumer keeps its previous view rather than
	// seeing the market vanish.
	OnUniverseRefreshed func(ctx context.Context, eligible []string, newlyIneligible []string)
}

// Service is the ingestion loop.
type Service struct {
	client *binance.Client
	cache  *binance.KlineCache
	store  Store
	stream *binance.Stream
	budget *binance.Budget
	logger *slog.Logger
	now    func() time.Time

	scanTimeframes    []indicators.Timeframe
	minQuoteVolume    float64
	maxScanSymbols    int
	universeInterval  time.Duration
	reconcileInterval time.Duration

	onCandleClose       func(binance.CandleCloseEvent)
	onUniverseRefreshed func(context.Context, []string, []string)

	// backfill carries reconnect gaps off the read loop. A shard must not block on REST
	// calls: it would stop consuming frames for every other stream it carries.
	backfill chan backfillRequest

	mu           sync.Mutex
	scanSymbols  []string
	lastUniverse time.Time
}

type backfillRequest struct {
	shard         int
	downtime      time.Duration
	subscriptions []binance.Subscription
}

// backfillQueueSize bounds the queue. Overflow is dropped with a warning rather than
// blocking a read loop; the next scan cycle refetches anything missed, so a dropped
// backfill costs freshness, not correctness.
const backfillQueueSize = 64

// New builds the ingestion service.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.UniverseRefreshInterval <= 0 {
		opts.UniverseRefreshInterval = UniverseRefreshInterval
	}
	if opts.ReconcileInterval <= 0 {
		opts.ReconcileInterval = ReconcileInterval
	}
	if len(opts.ScanTimeframes) == 0 {
		opts.ScanTimeframes = indicators.TimeframeOrder
	}
	if opts.OnCandleClose == nil {
		opts.OnCandleClose = func(binance.CandleCloseEvent) {}
	}
	if opts.OnUniverseRefreshed == nil {
		opts.OnUniverseRefreshed = func(context.Context, []string, []string) {}
	}

	s := &Service{
		client:              opts.Client,
		cache:               opts.Cache,
		store:               opts.Store,
		budget:              opts.Budget,
		logger:              opts.Logger,
		now:                 opts.Now,
		scanTimeframes:      opts.ScanTimeframes,
		minQuoteVolume:      opts.MinQuoteVolume24h,
		maxScanSymbols:      opts.MaxScanSymbols,
		universeInterval:    opts.UniverseRefreshInterval,
		reconcileInterval:   opts.ReconcileInterval,
		onCandleClose:       opts.OnCandleClose,
		onUniverseRefreshed: opts.OnUniverseRefreshed,
		backfill:            make(chan backfillRequest, backfillQueueSize),
	}

	streamOpts := opts.StreamOptions
	streamOpts.Logger = opts.Logger
	streamOpts.Now = opts.Now
	streamOpts.OnCandleClose = s.handleCandleClose
	streamOpts.OnReconnect = s.queueBackfill
	s.stream = binance.NewStream(streamOpts)

	return s
}

// Stream exposes the pool, for status reporting.
func (s *Service) Stream() *binance.Stream { return s.stream }

// Run drives ingestion until the context is cancelled.
func (s *Service) Run(ctx context.Context) error {
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.stream.Run(ctx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		s.runBackfill(ctx)
	}()

	// One refresh and one reconciliation up front, so a restart does not wait a full
	// interval before the streams come back.
	if err := s.refreshUniverse(ctx); err != nil {
		// Not fatal: a stale universe from the database is better than no ingestion, and
		// the next tick retries.
		s.logger.Warn("initial universe refresh failed, continuing with the stored set",
			slog.String("error", err.Error()))
	}
	if err := s.reconcile(ctx); err != nil {
		s.logger.Warn("initial subscription reconciliation failed",
			slog.String("error", err.Error()))
	}

	universeTicker := time.NewTicker(s.universeInterval)
	defer universeTicker.Stop()
	reconcileTicker := time.NewTicker(s.reconcileInterval)
	defer reconcileTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()

		case <-universeTicker.C:
			if err := s.refreshUniverse(ctx); err != nil && ctx.Err() == nil {
				s.logger.Warn("universe refresh failed", slog.String("error", err.Error()))
			}

		case <-reconcileTicker.C:
			if err := s.reconcile(ctx); err != nil && ctx.Err() == nil {
				s.logger.Warn("subscription reconciliation failed", slog.String("error", err.Error()))
			}
		}
	}
}

// cycle measures one fetch cycle so it can be reported as a single summary line.
//
// Per-symbol lines are deliberately not emitted: a few hundred symbols per cycle would bury
// everything else and outrun log retention within hours. The summary is what makes the
// cycle queryable — every measured quantity is a JSON number, so the platform's numeric
// filters apply to it.
type cycle struct {
	service       *Service
	kind          string
	start         time.Time
	weightAtStart int64
}

func (s *Service) beginCycle(kind string) cycle {
	c := cycle{service: s, kind: kind, start: s.now()}
	if s.budget != nil {
		c.weightAtStart = s.budget.Consumed()
	}
	return c
}

// complete emits the summary. Extra attributes describe the specific cycle; the four the
// observability requirement names are always present.
func (c cycle) complete(errored int, extra ...slog.Attr) {
	service := c.service

	attrs := []any{
		slog.String("cycle", c.kind),
		slog.Int("symbols_errored", errored),
		slog.Int64("duration_ms", service.now().Sub(c.start).Milliseconds()),
	}
	if service.budget != nil {
		attrs = append(attrs,
			slog.Int64("weight_consumed", service.budget.Consumed()-c.weightAtStart),
			slog.Int("weight_ceiling", service.budget.Ceiling()),
		)
	}
	for _, attr := range extra {
		attrs = append(attrs, attr)
	}

	service.logger.Info("fetch cycle complete", attrs...)
}

// refreshUniverse re-discovers the tradable set and persists it.
func (s *Service) refreshUniverse(ctx context.Context) error {
	cycle := s.beginCycle("universe")

	universe, truncated, err := s.client.FetchUniverse(ctx, binance.UniverseFilterOptions{
		MinQuoteVolume24h: s.minQuoteVolume,
		MaxSymbols:        s.maxScanSymbols,
	})
	if err != nil {
		// The cycle still reports: a failed refresh is exactly when the weight it spent
		// before failing matters.
		cycle.complete(1)
		return err
	}

	retired, err := s.store.ReplaceUniverse(ctx, universe)
	if err != nil {
		cycle.complete(1)
		return err
	}

	symbols := make([]string, len(universe))
	for i, info := range universe {
		symbols[i] = info.Symbol
	}

	s.mu.Lock()
	previous := len(s.scanSymbols)
	s.scanSymbols = symbols
	s.lastUniverse = s.now()
	s.mu.Unlock()

	// The hook receives its own copy: symbols is the slice the reconcile path reads, and a
	// consumer that kept or reordered it would change what gets subscribed.
	s.onUniverseRefreshed(ctx, append([]string(nil), symbols...), retired)

	cycle.complete(0,
		slog.Int("symbols", len(symbols)),
		slog.Int("previous_symbols", previous),
		slog.Int("symbols_retired", len(retired)),
		slog.Bool("truncated", truncated),
	)
	return nil
}

// reconcile aligns the live subscriptions with the union of the scan set and every
// account's watchlist.
func (s *Service) reconcile(ctx context.Context) error {
	s.mu.Lock()
	scanSymbols := append([]string(nil), s.scanSymbols...)
	s.mu.Unlock()

	watchlists, err := s.store.Watchlists(ctx)
	if err != nil {
		return err
	}

	desired := binance.DesiredSubscriptions(binance.SubscriptionSources{
		ScanSymbols:    scanSymbols,
		ScanTimeframes: s.scanTimeframes,
		Watchlists:     watchlists,
	})

	before := len(s.stream.Subscriptions())
	if err := s.stream.Reconcile(ctx, desired); err != nil {
		return err
	}

	if len(desired) != before {
		s.logger.Info("subscriptions reconciled",
			slog.Int("streams", len(desired)),
			slog.Int("previous_streams", before),
			slog.Int("scan_symbols", len(scanSymbols)),
			slog.Int("watchlists", len(watchlists)),
			slog.Int("capacity", s.stream.Capacity()),
		)
	}
	return nil
}

// handleCandleClose folds a closed candle into the cache and hands it on.
//
// Appending rather than invalidating is what keeps ingestion inside the weight budget: at a
// few thousand streams every close would otherwise trigger a REST refetch, which is orders
// of magnitude more upstream traffic than the budget allows.
func (s *Service) handleCandleClose(event binance.CandleCloseEvent) {
	// The read loop must not block on Redis; a short timeout bounds the worst case.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// GetStored, not Get: the event arrives after its candle has closed, which is the moment
	// the candle clock makes the stored series stale. Reading through the freshness rule
	// found nothing on every close, so every series of the closing timeframe was refetched
	// at once and the weight budget sat at its ceiling after each close. The contiguity
	// check below is what decides whether the stored series can be extended.
	cached, ok := s.cache.GetStored(ctx, event.Symbol, event.Timeframe)
	switch {
	case !ok:
		// Nothing cached, or the entry has expired. The next read refetches, which is
		// correct — appending to a series with a hole would be worse than refetching.
	case len(cached) == 0:
		s.cache.Invalidate(ctx, event.Symbol, event.Timeframe)
	default:
		newest := cached[len(cached)-1]
		switch {
		case event.Candle.OpenTime <= newest.OpenTime:
			// Already present, or older than what is stored. Binance can redeliver a
			// close after a reconnect, and appending it would corrupt the series ordering.
		case event.Candle.OpenTime == newest.CloseTime+1:
			// Kept at the length a fresh fetch returns, so a series appended to on every
			// close does not grow for as long as it stays cached.
			series := append(cached, event.Candle)
			if limit := binance.KlineLimitFor(event.Timeframe, binance.DefaultLongestEMA); len(series) > limit {
				series = series[len(series)-limit:]
			}
			s.cache.Put(ctx, event.Symbol, event.Timeframe, series)
		default:
			// A gap: candles closed while this shard was disconnected. Dropping the entry
			// makes the next read refetch a contiguous series rather than classifying
			// across a hole.
			s.cache.Invalidate(ctx, event.Symbol, event.Timeframe)
		}
	}

	s.onCandleClose(event)
}

// queueBackfill hands a reconnect gap to the backfill worker.
//
// This runs on a shard's read loop, so it must never block: the REST calls happen
// elsewhere.
func (s *Service) queueBackfill(shard int, downtime time.Duration, subscriptions []binance.Subscription) {
	select {
	case s.backfill <- backfillRequest{shard: shard, downtime: downtime, subscriptions: subscriptions}:
	default:
		s.logger.Warn("backfill queue full, dropping a reconnect gap",
			slog.Int("shard", shard),
			slog.Int64("downtime_ms", downtime.Milliseconds()),
			slog.Int("subscriptions", len(subscriptions)),
			slog.String("effect", "the next scan cycle refetches these series"),
		)
	}
}

// runBackfill refetches the series that missed candles while a shard was disconnected.
func (s *Service) runBackfill(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-s.backfill:
			s.backfillGap(ctx, request)
		}
	}
}

func (s *Service) backfillGap(ctx context.Context, request backfillRequest) {
	// Only series whose candle could have closed during the gap need refetching. A 1d
	// stream that was down for 40 seconds has missed nothing, and refetching it would
	// spend budget for no reason.
	var stale []binance.Subscription
	for _, sub := range request.subscriptions {
		if request.downtime >= time.Duration(sub.Timeframe.DurationMs())*time.Millisecond {
			stale = append(stale, sub)
			continue
		}
		// Even inside one candle duration the gap may straddle a close, which the cache's
		// own freshness check catches on the next read.
		s.cache.Invalidate(ctx, sub.Symbol, sub.Timeframe)
	}

	if len(stale) == 0 {
		return
	}

	cycle := s.beginCycle("backfill")
	refetched, failed := 0, 0

	for _, sub := range stale {
		if ctx.Err() != nil {
			return
		}
		candles, err := s.client.FetchKlines(ctx, sub.Symbol, sub.Timeframe)
		if err != nil {
			failed++
			// One failing symbol must not abort the rest of the backfill; the entry is
			// dropped so the next read refetches it.
			s.cache.Invalidate(ctx, sub.Symbol, sub.Timeframe)
			continue
		}
		s.cache.Put(ctx, sub.Symbol, sub.Timeframe, candles)
		refetched++
	}

	// A reconnect gap is a handled degradation, so it is reported at warning level in its
	// own right, and separately as a fetch cycle so its upstream cost is queryable
	// alongside every other cycle.
	s.logger.Warn("backfilled a reconnect gap",
		slog.Int("shard", request.shard),
		slog.Int64("downtime_ms", request.downtime.Milliseconds()),
		slog.Int("refetched", refetched),
		slog.Int("failed", failed),
		slog.Int("skipped_no_close_missed", len(request.subscriptions)-len(stale)),
	)

	cycle.complete(failed,
		slog.Int("shard", request.shard),
		slog.Int("symbols_refetched", refetched),
	)
}

// Status is a snapshot for the status endpoint.
type Status struct {
	ScanSymbols     int   `json:"scanSymbols"`
	Streams         int   `json:"streams"`
	ConnectedShards int   `json:"connectedShards"`
	StreamCapacity  int   `json:"streamCapacity"`
	UniverseAgeMs   int64 `json:"universeAgeMs"`
	CacheDegraded   bool  `json:"cacheDegraded"`
	BudgetDegraded  bool  `json:"budgetDegraded"`
}

// Status reports the current ingestion state.
func (s *Service) Status() Status {
	s.mu.Lock()
	scanSymbols := len(s.scanSymbols)
	lastUniverse := s.lastUniverse
	s.mu.Unlock()

	var age int64
	if !lastUniverse.IsZero() {
		age = s.now().Sub(lastUniverse).Milliseconds()
	}

	return Status{
		ScanSymbols:     scanSymbols,
		Streams:         len(s.stream.Subscriptions()),
		ConnectedShards: s.stream.ConnectedShards(),
		StreamCapacity:  s.stream.Capacity(),
		UniverseAgeMs:   age,
		CacheDegraded:   s.cache.Degraded(),
		BudgetDegraded:  s.budget != nil && s.budget.Degraded(),
	}
}
