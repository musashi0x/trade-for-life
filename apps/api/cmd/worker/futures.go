package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

// Futures pipeline tuning.
const (
	// futuresQueueSize bounds frames waiting for Redis. Two frames arrive a second (marks and
	// mini-tickers), so this absorbs about sixteen seconds of Redis stall; a dropped frame
	// costs a second of freshness, because the next one carries the same symbols again.
	futuresQueueSize = 32

	// futuresUniverseInterval matches the spot universe cadence: listings change rarely and a
	// delisting is announced days ahead.
	futuresUniverseInterval = time.Hour

	// futuresBracketsInterval is one fetch a day from the website endpoint, which is not an
	// API host and has no published limit to stay under.
	futuresBracketsInterval = 24 * time.Hour

	// futuresRefreshTimeout bounds one universe or brackets refresh.
	futuresRefreshTimeout = time.Minute
)

// futuresExchange is the part of binance.FuturesClient the pipeline uses.
type futuresExchange interface {
	FetchExchangeInfo(ctx context.Context) ([]binance.RawFuturesSymbol, error)
}

// futuresUniverseStore is the part of store.FuturesSymbolStore the pipeline uses.
type futuresUniverseStore interface {
	ReplaceUniverse(ctx context.Context, universe []binance.FuturesSymbol) ([]string, error)
	EligibleSymbols(ctx context.Context) ([]string, error)
	SetBrackets(ctx context.Context, symbol string, tiers []byte, at time.Time) (bool, error)
}

// futuresPriceStore is the part of prices.FuturesStore the pipeline uses.
type futuresPriceStore interface {
	WriteMarks(ctx context.Context, marks []binance.MarkSample, eligible func(string) bool) error
	WritePrices(ctx context.Context, samples []binance.PriceSample, eligible func(string) bool) error
	WriteTickers(ctx context.Context, samples []binance.PriceSample, eligible func(string) bool) error
	Remove(ctx context.Context, symbols []string) error
}

// futuresSink receives each frame after it is queued for Redis. Like a priceSink it runs on
// the feed's read goroutine and must return at once.
type futuresSink func(ctx context.Context, frame binance.FuturesFrame)

// futuresPipeline is the worker's futures market data: the mark and last-price feed, the Redis
// writer, the hourly universe refresh and the daily bracket refresh. It exists only when paper
// futures is on.
type futuresPipeline struct {
	feed          *binance.FuturesFeed
	exchange      futuresExchange
	symbols       futuresUniverseStore
	prices        futuresPriceStore
	fetchBrackets func(ctx context.Context) ([]binance.SymbolBrackets, int, error)
	eligible      *prices.EligibleSet
	sinks         []futuresSink
	// onRetired runs after a refresh retires symbols, once their prices are removed: the
	// matcher closes their positions there.
	onRetired func(ctx context.Context, retired []string)
	logger    *slog.Logger
	now       func() time.Time

	staleAfter      time.Duration
	summaryInterval time.Duration
	queue           chan binance.FuturesFrame
	failures        *logging.Throttle

	framesReceived atomic.Int64
	droppedFrames  atomic.Int64
}

type futuresPipelineOptions struct {
	Exchange      futuresExchange
	Symbols       futuresUniverseStore
	Prices        futuresPriceStore
	FetchBrackets func(ctx context.Context) ([]binance.SymbolBrackets, int, error)
	Sinks         []futuresSink
	OnRetired     func(ctx context.Context, retired []string)
	Logger        *slog.Logger
	Now           func() time.Time
	StaleAfter    time.Duration
	// Feed is passed through with OnFrame supplied here; tests point BaseURL at a local server.
	Feed binance.FuturesFeedOptions
	// QueueSize and SummaryInterval override the defaults, for tests.
	QueueSize       int
	SummaryInterval time.Duration
}

func newFuturesPipeline(opts futuresPipelineOptions) *futuresPipeline {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = futuresQueueSize
	}
	if opts.SummaryInterval <= 0 {
		opts.SummaryInterval = priceSummaryInterval
	}
	if opts.OnRetired == nil {
		opts.OnRetired = func(context.Context, []string) {}
	}
	p := &futuresPipeline{
		exchange:        opts.Exchange,
		symbols:         opts.Symbols,
		prices:          opts.Prices,
		fetchBrackets:   opts.FetchBrackets,
		eligible:        &prices.EligibleSet{},
		sinks:           opts.Sinks,
		onRetired:       opts.OnRetired,
		logger:          opts.Logger,
		now:             opts.Now,
		staleAfter:      opts.StaleAfter,
		summaryInterval: opts.SummaryInterval,
		queue:           make(chan binance.FuturesFrame, opts.QueueSize),
		failures:        logging.NewThrottle(0),
	}
	feedOpts := opts.Feed
	feedOpts.Logger = opts.Logger
	feedOpts.OnFrame = p.offer
	p.feed = binance.NewFuturesFeed(feedOpts)
	return p
}

// offer queues a frame for Redis without blocking and hands it to the sinks.
func (p *futuresPipeline) offer(ctx context.Context, frame binance.FuturesFrame) {
	p.framesReceived.Add(1)
	select {
	case p.queue <- frame:
	default:
		p.droppedFrames.Add(1)
	}
	for _, sink := range p.sinks {
		sink(ctx, frame)
	}
}

// Seed loads the eligible set from the stored universe, so marks are recorded before the
// first refresh finishes. A failure is survivable: the refresh fills the set.
func (p *futuresPipeline) Seed(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, eligibleSeedTimeout)
	defer cancel()
	symbols, err := p.symbols.EligibleSymbols(ctx)
	if err != nil {
		p.logger.Warn("loading the eligible futures symbols failed",
			slog.String("error", err.Error()),
			slog.String("effect", "no futures prices are recorded until the first universe refresh"),
		)
		return
	}
	p.eligible.Replace(symbols)
}

// Run drives the feed, the writer and both refresh loops until the context is cancelled.
func (p *futuresPipeline) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { p.runWriter(ctx) })
	wg.Go(func() { _ = p.feed.Run(ctx) })
	wg.Go(func() { p.every(ctx, futuresUniverseInterval, p.refreshUniverse) })
	wg.Go(func() { p.every(ctx, futuresBracketsInterval, p.refreshBrackets) })
	wg.Wait()
}

// every runs fn at once and then on each tick until the context is cancelled.
func (p *futuresPipeline) every(ctx context.Context, interval time.Duration, fn func(context.Context)) {
	fn(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fn(ctx)
		}
	}
}

// refreshUniverse replaces the stored futures universe and keeps the eligible set, the price
// hashes and the matcher in step with it.
func (p *futuresPipeline) refreshUniverse(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, futuresRefreshTimeout)
	defer cancel()

	raw, err := p.exchange.FetchExchangeInfo(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.failures.Warn(p.logger, "futures_universe", "futures universe refresh failed",
				slog.String("error", err.Error()),
				slog.String("effect", "the stored futures universe stays in use"))
		}
		return
	}
	universe := binance.BuildFuturesUniverse(raw)
	retired, err := p.symbols.ReplaceUniverse(ctx, universe)
	if err != nil {
		p.failures.Warn(p.logger, "futures_universe", "storing the futures universe failed",
			slog.Int("symbols", len(universe)),
			slog.String("error", err.Error()),
			slog.String("effect", "the stored futures universe stays in use"))
		return
	}
	p.failures.Reset("futures_universe")

	names := make([]string, len(universe))
	tradable := 0
	for i, symbol := range universe {
		names[i] = symbol.Symbol
		if symbol.Filters.Complete() {
			tradable++
		}
	}
	// The swap runs first, so a retired symbol stops being recorded before its last prices
	// are removed and its positions closed.
	p.eligible.Replace(names)
	if len(retired) > 0 {
		if err := p.prices.Remove(ctx, retired); err != nil {
			p.logger.Warn("removing retired futures symbols' prices failed",
				slog.Int("symbols", len(retired)),
				slog.String("error", err.Error()))
		}
		p.onRetired(ctx, retired)
	}
	p.logger.Info("futures universe refreshed",
		slog.Int("listed", len(raw)),
		slog.Int("eligible", len(universe)),
		slog.Int("tradable", tradable),
		slog.Int("retired", len(retired)))
}

// refreshBrackets stores each eligible symbol's validated tiers. The endpoint is unofficial:
// a failed fetch, or a symbol whose tiers fail validation, keeps the last good row, and the
// resolver falls back to the snapshot for a symbol that has none.
func (p *futuresPipeline) refreshBrackets(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, futuresRefreshTimeout)
	defer cancel()

	fetched, unparseable, err := p.fetchBrackets(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.failures.Warn(p.logger, "futures_brackets", "futures brackets refresh failed",
				slog.String("error", err.Error()),
				slog.String("effect", "the last stored brackets, or the snapshot, stay in use"))
		}
		return
	}
	p.failures.Reset("futures_brackets")

	at := p.now()
	var stored, rejected, unlisted, writeErrors int
	for _, entry := range fetched {
		if !p.eligible.Contains(entry.Symbol) {
			unlisted++
			continue
		}
		tiers := paperfutures.TiersFromBinance(entry.Tiers)
		if err := paperfutures.ValidateTiers(tiers); err != nil {
			rejected++
			p.failures.Warn(p.logger, "futures_brackets_rejected", "futures brackets rejected for a symbol",
				slog.String("symbol", entry.Symbol),
				slog.String("error", err.Error()),
				slog.String("effect", "its last stored brackets stay in use"))
			continue
		}
		encoded, err := paperfutures.EncodeTiers(tiers)
		if err != nil {
			rejected++
			continue
		}
		ok, err := p.symbols.SetBrackets(ctx, entry.Symbol, encoded, at)
		switch {
		case err != nil:
			writeErrors++
		case ok:
			stored++
		default:
			unlisted++
		}
	}

	attrs := []any{
		slog.Int("fetched", len(fetched)),
		slog.Int("stored", stored),
		slog.Int("rejected", rejected),
		slog.Int("unparseable", unparseable),
		slog.Int("unlisted", unlisted),
		slog.Int("write_errors", writeErrors),
	}
	if rejected > 0 || writeErrors > 0 {
		p.logger.Warn("futures brackets refreshed with failures", attrs...)
		return
	}
	p.logger.Info("futures brackets refreshed", attrs...)
}

// runWriter drains frames into Redis and reports once per interval.
func (p *futuresPipeline) runWriter(ctx context.Context) {
	ticker := time.NewTicker(p.summaryInterval)
	defer ticker.Stop()

	var interval futuresInterval
	interval.start = p.now()
	var lastSkipped int64
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-p.queue:
			p.write(ctx, frame, &interval)
		case <-ticker.C:
			total := p.feed.SkippedEntries()
			p.report(interval, total-lastSkipped)
			lastSkipped = total
			interval = futuresInterval{start: p.now()}
		}
	}
}

type futuresInterval struct {
	start         time.Time
	markWrites    int
	priceWrites   int
	tickerWrites  int
	writeErrors   int
	marksReceived int
}

func (p *futuresPipeline) write(ctx context.Context, frame binance.FuturesFrame, interval *futuresInterval) {
	writeCtx, cancel := context.WithTimeout(ctx, priceWriteTimeout)
	defer cancel()

	var err error
	if len(frame.Marks) > 0 {
		interval.marksReceived += len(frame.Marks)
		if err = p.prices.WriteMarks(writeCtx, frame.Marks, p.eligible.Contains); err == nil {
			interval.markWrites++
		}
	}
	if err == nil && len(frame.Prices) > 0 {
		if err = p.prices.WritePrices(writeCtx, frame.Prices, p.eligible.Contains); err == nil {
			interval.priceWrites++
			// The 24h windows feed the futures market stream's ticker. Written after the last
			// prices so a ticker failure never costs a fill its price.
			if err = p.prices.WriteTickers(writeCtx, frame.Prices, p.eligible.Contains); err == nil {
				interval.tickerWrites++
			}
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		interval.writeErrors++
		p.failures.Warn(p.logger, "futures_write", "futures price write failed",
			slog.String("error", err.Error()))
		return
	}
	p.failures.Reset("futures_write")
}

// report emits one summary line per interval, every quantity a JSON number. A feed with no
// mark inside the staleness window is a handled degradation (liquidation pauses, market
// orders refuse), so it is a warning.
func (p *futuresPipeline) report(interval futuresInterval, skipped int64) {
	now := p.now()
	lastMarkAgeMs := int64(-1)
	stale := true
	if last := p.feed.LastMarkAt(); !last.IsZero() {
		age := now.Sub(last)
		lastMarkAgeMs = age.Milliseconds()
		stale = age > p.staleAfter
	}
	attrs := []any{
		slog.Int64("interval_ms", now.Sub(interval.start).Milliseconds()),
		slog.Int64("frames_received", p.framesReceived.Swap(0)),
		slog.Int64("dropped_frames", p.droppedFrames.Swap(0)),
		slog.Int64("skipped_entries", skipped),
		slog.Int("marks_received", interval.marksReceived),
		slog.Int("mark_writes", interval.markWrites),
		slog.Int("price_writes", interval.priceWrites),
		slog.Int("ticker_writes", interval.tickerWrites),
		slog.Int("write_errors", interval.writeErrors),
		slog.Int("eligible_symbols", p.eligible.Len()),
		slog.Int64("last_mark_age_ms", lastMarkAgeMs),
		slog.Int("queue_depth", len(p.queue)),
	}
	if stale {
		p.logger.Warn("futures feed summary", append(attrs, slog.Bool("stale", true))...)
		return
	}
	p.logger.Info("futures feed summary", attrs...)
}
