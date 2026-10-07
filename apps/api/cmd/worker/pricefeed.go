package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

// Price pipeline tuning.
const (
	// priceQueueSize bounds the batches waiting for Redis. Binance sends one batch a second,
	// so this absorbs a sixteen-second Redis stall; past that a batch is dropped, which
	// costs one second of freshness because the next batch carries every symbol that
	// traded again.
	priceQueueSize = 16

	// priceWriteTimeout bounds one pipelined write, so a hung Redis backs up the queue and
	// shows as dropped batches instead of blocking the writer forever.
	priceWriteTimeout = 2 * time.Second

	// priceSummaryInterval is how often the pipeline reports. One line a minute is enough
	// to see a stalled feed without a line per batch burying everything else.
	priceSummaryInterval = time.Minute

	// eligibleSeedTimeout bounds the startup read of the stored universe.
	eligibleSeedTimeout = 5 * time.Second
)

// priceSink receives each batch of samples from the feed.
//
// Sinks run on the feed's read goroutine, one after another, so each must return at once —
// hand the batch to its own goroutine and do the work there. The batch is shared by every
// sink and must not be modified.
type priceSink func(ctx context.Context, samples []binance.PriceSample)

// fanOut builds the feed's handler from the sinks. This is the extension point for anything
// else that consumes live prices: the paper-trading matcher registers here alongside the
// writer rather than opening a second connection.
func fanOut(sinks ...priceSink) func(context.Context, []binance.PriceSample) {
	return func(ctx context.Context, samples []binance.PriceSample) {
		for _, sink := range sinks {
			sink(ctx, samples)
		}
	}
}

// priceWriteStore is the part of prices.Store the writer uses, so tests can supply a fake.
type priceWriteStore interface {
	Write(ctx context.Context, samples []binance.PriceSample, eligible func(symbol string) bool) error
}

// feedStatus is the part of binance.PriceFeed the summary reports on.
type feedStatus interface {
	LastMessageAt() time.Time
	SkippedEntries() int64
}

// priceWriter moves batches off the feed's read goroutine and into Redis.
//
// The read loop must never wait on Redis: a stalled write would stop it consuming frames,
// and past the read deadline the feed would drop a healthy connection. So the feed only
// enqueues, without blocking, and this goroutine does the I/O.
type priceWriter struct {
	store      priceWriteStore
	eligible   *prices.EligibleSet
	feed       feedStatus
	logger     *slog.Logger
	now        func() time.Time
	staleAfter time.Duration

	summaryInterval time.Duration
	queue           chan []binance.PriceSample
	failures        *logging.Throttle

	// Written by the feed's goroutine, read by the summary.
	batchesReceived atomic.Int64
	samplesReceived atomic.Int64
	droppedBatches  atomic.Int64
}

type priceWriterOptions struct {
	Store      priceWriteStore
	Eligible   *prices.EligibleSet
	Logger     *slog.Logger
	Now        func() time.Time
	StaleAfter time.Duration
	// QueueSize and SummaryInterval override the defaults, for tests.
	QueueSize       int
	SummaryInterval time.Duration
}

func newPriceWriter(opts priceWriterOptions) *priceWriter {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = priceQueueSize
	}
	if opts.SummaryInterval <= 0 {
		opts.SummaryInterval = priceSummaryInterval
	}
	return &priceWriter{
		store:           opts.Store,
		eligible:        opts.Eligible,
		logger:          opts.Logger,
		now:             opts.Now,
		staleAfter:      opts.StaleAfter,
		summaryInterval: opts.SummaryInterval,
		queue:           make(chan []binance.PriceSample, opts.QueueSize),
		failures:        logging.NewThrottle(0),
	}
}

// Offer enqueues a batch without blocking. It is the writer's priceSink.
func (w *priceWriter) Offer(_ context.Context, samples []binance.PriceSample) {
	w.batchesReceived.Add(1)
	w.samplesReceived.Add(int64(len(samples)))
	select {
	case w.queue <- samples:
	default:
		// Counted, not logged per batch: a Redis stall drops one batch a second, and the
		// summary reports the total.
		w.droppedBatches.Add(1)
	}
}

// Run drains the queue into Redis and reports a summary each interval, until the context
// is cancelled. Batches still queued at shutdown are discarded; they are a second old and
// the next process start rebuilds the hash within a second.
func (w *priceWriter) Run(ctx context.Context) {
	ticker := time.NewTicker(w.summaryInterval)
	defer ticker.Stop()

	interval := priceInterval{start: w.now(), priced: map[string]struct{}{}}
	var lastSkipped int64

	for {
		select {
		case <-ctx.Done():
			return

		case samples := <-w.queue:
			w.write(ctx, samples, &interval)

		case <-ticker.C:
			skipped := int64(0)
			if w.feed != nil {
				total := w.feed.SkippedEntries()
				skipped, lastSkipped = total-lastSkipped, total
			}
			w.report(interval, skipped)
			interval = priceInterval{start: w.now(), priced: map[string]struct{}{}}
		}
	}
}

// priceInterval is what one summary period accumulated. It is owned by Run's goroutine.
type priceInterval struct {
	start       time.Time
	writes      int
	writeErrors int
	priced      map[string]struct{}
}

func (w *priceWriter) write(ctx context.Context, samples []binance.PriceSample, interval *priceInterval) {
	writeCtx, cancel := context.WithTimeout(ctx, priceWriteTimeout)
	defer cancel()

	if err := w.store.Write(writeCtx, samples, w.eligible.Contains); err != nil {
		if ctx.Err() != nil {
			return // Shutting down; not a failure worth reporting.
		}
		interval.writeErrors++
		// A Redis outage fails every write, once a second. The throttle reports the first
		// at once and then one line per streak, carrying the count.
		w.failures.Warn(w.logger, "price_write", "price write failed",
			slog.Int("samples", len(samples)),
			slog.String("error", err.Error()),
		)
		return
	}
	w.failures.Reset("price_write")

	interval.writes++
	for _, sample := range samples {
		if w.eligible.Contains(sample.Symbol) {
			interval.priced[sample.Symbol] = struct{}{}
		}
	}
}

// report emits the one summary line per interval. Every measured quantity is a JSON
// number, so the platform's numeric filters apply to it.
func (w *priceWriter) report(interval priceInterval, skipped int64) {
	now := w.now()

	// -1 rather than an absent field when nothing has arrived yet, so a query on the age
	// never silently skips the lines that matter most.
	lastMessageAgeMs := int64(-1)
	stale := true
	if w.feed != nil {
		if last := w.feed.LastMessageAt(); !last.IsZero() {
			age := now.Sub(last)
			lastMessageAgeMs = age.Milliseconds()
			stale = age > w.staleAfter
		}
	}

	attrs := []any{
		slog.Int64("interval_ms", now.Sub(interval.start).Milliseconds()),
		slog.Int64("batches_received", w.batchesReceived.Swap(0)),
		slog.Int64("samples_received", w.samplesReceived.Swap(0)),
		slog.Int64("dropped_batches", w.droppedBatches.Swap(0)),
		slog.Int64("skipped_entries", skipped),
		slog.Int("writes", interval.writes),
		slog.Int("write_errors", interval.writeErrors),
		slog.Int("symbols_priced", len(interval.priced)),
		slog.Int("eligible_symbols", w.eligible.Len()),
		slog.Int64("last_message_age_ms", lastMessageAgeMs),
		slog.Int("queue_depth", len(w.queue)),
	}

	// A feed that has gone quiet is a handled degradation — the API refuses market orders
	// on stale prices — so it is a warning; a healthy interval is routine.
	if stale {
		w.logger.Warn("price feed summary", append(attrs, slog.Bool("stale", true))...)
		return
	}
	w.logger.Info("price feed summary", attrs...)
}

// tickerWriteStore is the part of prices.Store the ticker writer uses.
type tickerWriteStore interface {
	WriteTickers(ctx context.Context, samples []binance.PriceSample, eligible func(symbol string) bool) error
}

// tickerWriter records each batch's 24-hour windows in the ticker hash, off the feed's read
// goroutine for the same reason priceWriter is: the read loop must never wait on Redis.
//
// It is a second writer rather than a second command in priceWriter's pipeline so the price
// path stays exactly what paper fills were built against. A Redis stall drops ticker batches
// here without delaying a single price write.
type tickerWriter struct {
	store    tickerWriteStore
	eligible *prices.EligibleSet
	logger   *slog.Logger
	queue    chan []binance.PriceSample
	failures *logging.Throttle
}

func newTickerWriter(store tickerWriteStore, eligible *prices.EligibleSet, logger *slog.Logger, queueSize int) *tickerWriter {
	if queueSize <= 0 {
		queueSize = priceQueueSize
	}
	return &tickerWriter{
		store:    store,
		eligible: eligible,
		logger:   logger,
		queue:    make(chan []binance.PriceSample, queueSize),
		failures: logging.NewThrottle(0),
	}
}

// Offer enqueues a batch without blocking. It is the ticker writer's priceSink.
func (w *tickerWriter) Offer(_ context.Context, samples []binance.PriceSample) {
	select {
	case w.queue <- samples:
	default:
		// The next batch carries every symbol that traded again, so a drop costs a second
		// of freshness. Throttled: a stall drops one a second for as long as it lasts.
		w.failures.Warn(w.logger, "ticker_dropped", "ticker batch dropped; the queue is full",
			slog.Int("queue_size", cap(w.queue)))
	}
}

// Run drains the queue into Redis until the context is cancelled.
func (w *tickerWriter) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case samples := <-w.queue:
			w.write(ctx, samples)
		}
	}
}

func (w *tickerWriter) write(ctx context.Context, samples []binance.PriceSample) {
	writeCtx, cancel := context.WithTimeout(ctx, priceWriteTimeout)
	defer cancel()
	if err := w.store.WriteTickers(writeCtx, samples, w.eligible.Contains); err != nil {
		if ctx.Err() != nil {
			return
		}
		// Degraded, not broken: the header shows the age of the last update it has.
		w.failures.Warn(w.logger, "ticker_write", "ticker write failed",
			slog.Int("samples", len(samples)),
			slog.String("error", err.Error()),
		)
		return
	}
	w.failures.Reset("ticker_write")
}

// pricePipeline is the worker's live-price path: the mini-ticker feed, the eligible-symbol
// filter, and the sinks the feed fans out to — the price writer (tfl:px), the 24h ticker
// writer (tfl:t24), and whatever the caller adds.
type pricePipeline struct {
	feed     *binance.PriceFeed
	writer   *priceWriter
	tickers  *tickerWriter
	store    *prices.Store
	eligible *prices.EligibleSet
	logger   *slog.Logger
}

type pricePipelineOptions struct {
	Store      *prices.Store
	Logger     *slog.Logger
	StaleAfter time.Duration
	// Feed is passed through, with OnSamples supplied here. Tests point BaseURL or Dial at
	// a local server.
	Feed binance.PriceFeedOptions
	// Sinks receive every batch after the price and ticker writers: the paper matcher, when
	// paper trading is on.
	Sinks []priceSink
}

func newPricePipeline(opts pricePipelineOptions) *pricePipeline {
	eligible := &prices.EligibleSet{}
	writer := newPriceWriter(priceWriterOptions{
		Store:      opts.Store,
		Eligible:   eligible,
		Logger:     opts.Logger,
		StaleAfter: opts.StaleAfter,
	})

	tickers := newTickerWriter(opts.Store, eligible, opts.Logger, 0)

	feedOpts := opts.Feed
	feedOpts.Logger = opts.Logger
	feedOpts.OnSamples = fanOut(append([]priceSink{writer.Offer, tickers.Offer}, opts.Sinks...)...)
	feed := binance.NewPriceFeed(feedOpts)
	writer.feed = feed

	return &pricePipeline{
		feed:     feed,
		writer:   writer,
		tickers:  tickers,
		store:    opts.Store,
		eligible: eligible,
		logger:   opts.Logger,
	}
}

// Seed loads the eligible set from the stored universe.
//
// Ingestion tolerates a failed first refresh and carries on with the stored set, and the
// next refresh is an hour away. Without a seed the feed would record nothing for that
// hour. A failed seed is reported and survivable for the same reason: the first successful
// refresh fills the set.
func (p *pricePipeline) Seed(ctx context.Context, load func(ctx context.Context) ([]string, error)) {
	ctx, cancel := context.WithTimeout(ctx, eligibleSeedTimeout)
	defer cancel()

	symbols, err := load(ctx)
	if err != nil {
		p.logger.Warn("loading the eligible symbols for the price feed failed",
			slog.String("error", err.Error()),
			slog.String("effect", "no prices are recorded until the first universe refresh"),
		)
		return
	}
	p.eligible.Replace(symbols)
}

// OnUniverseRefreshed keeps the pipeline in step with the universe. It is the ingestion
// hook, so it runs on the ingestion loop and stays quick: one map swap and, when symbols
// were retired, one bounded Redis delete.
func (p *pricePipeline) OnUniverseRefreshed(ctx context.Context, eligible, retired []string) {
	p.eligible.Replace(eligible)
	if len(retired) == 0 {
		return
	}

	// A retired symbol's last price would otherwise stay readable indefinitely. The swap
	// above already stops new writes for it, so after this nothing brings it back.
	ctx, cancel := context.WithTimeout(ctx, priceWriteTimeout)
	defer cancel()
	if err := p.store.RemoveTickers(ctx, retired); err != nil {
		p.logger.Warn("removing retired symbols' 24h tickers failed",
			slog.Int("symbols", len(retired)),
			slog.String("error", err.Error()),
			slog.String("effect", "their last 24h figures stay readable but are never refreshed"),
		)
	}
	if err := p.store.Remove(ctx, retired); err != nil {
		// Not retried: the next refresh does not report these symbols again. What is left
		// is a price that only ages, which readers already refuse once it is stale, on a
		// symbol the database already marks ineligible.
		p.logger.Warn("removing retired symbols' prices failed",
			slog.Int("symbols", len(retired)),
			slog.String("error", err.Error()),
			slog.String("effect", "their last prices stay readable but are never refreshed"),
		)
	}
}

// Run drives the feed and the writer until the context is cancelled, returning once both
// have stopped.
func (p *pricePipeline) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { p.writer.Run(ctx) })
	wg.Go(func() { p.tickers.Run(ctx) })
	wg.Go(func() { _ = p.feed.Run(ctx) }) // Returns only the context's error.
	wg.Wait()
}
