package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

// Live market stream tuning.
const (
	// marketQueueSize bounds the events waiting for the publisher. At 25 symbols the book
	// alone is 250 frames a second and a busy pair adds hundreds of trades, so this absorbs
	// a few seconds of Redis stall before frames are dropped — which costs little, because
	// every book frame is a full snapshot and the next one replaces it.
	marketQueueSize = 4096

	// depthFlushInterval caps book updates at five a second per symbol. Binance sends ten;
	// the newest in each window wins, which is all a viewer can see at that rate anyway.
	depthFlushInterval = 200 * time.Millisecond
	// tradeFlushInterval batches trades, so a busy pair costs four publishes a second
	// rather than one per trade.
	tradeFlushInterval = 250 * time.Millisecond
	// maxPendingKlines bounds kline frames held between flushes. Binance sends one per
	// stream every two seconds, so this is never reached unless Redis has stalled.
	maxPendingKlines = 1024

	// marketWriteTimeout bounds one pipelined publish or poll.
	marketWriteTimeout = 2 * time.Second
	// interestPollInterval is how often the worker re-reads which symbols are viewed. The
	// focus stream coalesces changes to the same cadence.
	interestPollInterval = time.Second
	// marketSummaryInterval matches the price feed's summary cadence.
	marketSummaryInterval = time.Minute
)

type marketEventKind uint8

const (
	marketDepth marketEventKind = iota + 1
	marketTrade
	marketKline
)

// marketEvent is one frame from the focus stream on its way to the publisher.
type marketEvent struct {
	kind       marketEventKind
	receivedAt int64 // epoch ms, this server's clock
	depth      binance.DepthEvent
	trade      binance.AggTradeEvent
	kline      binance.KlineFrame
}

// focusStatus is the part of binance.FocusStream the summary reports on.
type focusStatus interface {
	Symbols() []string
	Connected() bool
	LastMessageAt() time.Time
	BadFrames() int64
	LiveStreams() int
}

// marketPublisher moves focus-stream frames into Redis: one pub/sub channel per symbol plus
// a snapshot key per kind, so a viewer that connects mid-stream starts from current state.
//
// It follows the priceWriter pattern. The read goroutine only enqueues, without blocking; this
// goroutine owns the batching state and does all the I/O, one pipeline per flush.
type marketPublisher struct {
	redis         *redis.Client
	keys          marketstream.Keys
	logger        *slog.Logger
	now           func() time.Time
	queue         chan marketEvent
	depthInterval time.Duration
	tradeInterval time.Duration
	failures      *logging.Throttle
	focus         focusStatus

	// Written by the read goroutine.
	received atomic.Int64
	dropped  atomic.Int64

	// Owned by Run's goroutine.
	pendingDepth  map[string]marketstream.Depth
	pendingTrades map[string][]marketstream.Trade // oldest first
	pendingKlines []marketstream.Kline
	stats         publishStats
}

// publishStats is what one summary period accumulated. Owned by Run's goroutine.
type publishStats struct {
	depthPublished  int
	depthSuperseded int
	tradeBatches    int
	trades          int
	klines          int
	flushes         int
	flushErrors     int
}

type marketPublisherOptions struct {
	Redis *redis.Client
	// Keys is the market's namespace; the zero value means marketstream.SpotKeys.
	Keys   marketstream.Keys
	Logger *slog.Logger
	Now    func() time.Time
	// Overrides, for tests.
	QueueSize     int
	DepthInterval time.Duration
	TradeInterval time.Duration
}

func newMarketPublisher(opts marketPublisherOptions) *marketPublisher {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = marketQueueSize
	}
	if opts.DepthInterval <= 0 {
		opts.DepthInterval = depthFlushInterval
	}
	if opts.TradeInterval <= 0 {
		opts.TradeInterval = tradeFlushInterval
	}
	opts.Keys = keysOrSpot(opts.Keys)
	return &marketPublisher{
		redis:         opts.Redis,
		keys:          opts.Keys,
		logger:        opts.Logger,
		now:           opts.Now,
		queue:         make(chan marketEvent, opts.QueueSize),
		depthInterval: opts.DepthInterval,
		tradeInterval: opts.TradeInterval,
		failures:      logging.NewThrottle(0),
		pendingDepth:  map[string]marketstream.Depth{},
		pendingTrades: map[string][]marketstream.Trade{},
	}
}

// OfferDepth, OfferTrade, and OfferKline are the focus stream's callbacks. They enqueue
// without blocking and drop when the queue is full.
func (p *marketPublisher) OfferDepth(e binance.DepthEvent) {
	p.offer(marketEvent{kind: marketDepth, depth: e})
}

func (p *marketPublisher) OfferTrade(e binance.AggTradeEvent) {
	p.offer(marketEvent{kind: marketTrade, trade: e})
}

func (p *marketPublisher) OfferKline(e binance.KlineFrame) {
	p.offer(marketEvent{kind: marketKline, kline: e})
}

func (p *marketPublisher) offer(e marketEvent) {
	e.receivedAt = p.now().UnixMilli()
	p.received.Add(1)
	select {
	case p.queue <- e:
	default:
		p.dropped.Add(1) // Counted, not logged per frame; the summary reports it.
	}
}

// Run batches and publishes until the context is cancelled. Events still queued at shutdown
// are discarded: they are a fraction of a second old and nobody is left to see them.
func (p *marketPublisher) Run(ctx context.Context) {
	depthTicker := time.NewTicker(p.depthInterval)
	defer depthTicker.Stop()
	tradeTicker := time.NewTicker(p.tradeInterval)
	defer tradeTicker.Stop()
	summary := time.NewTicker(marketSummaryInterval)
	defer summary.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case e := <-p.queue:
			p.add(e)
		case <-depthTicker.C:
			p.flush(ctx, true, false)
		case <-tradeTicker.C:
			p.flush(ctx, false, true)
		case <-summary.C:
			p.report()
		}
	}
}

// add folds one event into the pending batch.
func (p *marketPublisher) add(e marketEvent) {
	switch e.kind {
	case marketDepth:
		if _, superseded := p.pendingDepth[e.depth.Symbol]; superseded {
			p.stats.depthSuperseded++
		}
		p.pendingDepth[e.depth.Symbol] = depthPayload(e.depth, e.receivedAt)

	case marketTrade:
		trades := append(p.pendingTrades[e.trade.Symbol], marketstream.Trade{
			ID:         e.trade.ID,
			Price:      e.trade.Price,
			Quantity:   e.trade.Quantity,
			Time:       e.trade.TradeTime,
			BuyerMaker: e.trade.BuyerMaker,
		})
		// A batch carries the newest MaxTrades; older ones in a burst are already history.
		if len(trades) > marketstream.MaxTrades {
			trades = trades[len(trades)-marketstream.MaxTrades:]
		}
		p.pendingTrades[e.trade.Symbol] = trades

	case marketKline:
		if len(p.pendingKlines) >= maxPendingKlines {
			p.pendingKlines = p.pendingKlines[1:]
		}
		p.pendingKlines = append(p.pendingKlines, klinePayload(e.kline))
	}
}

func depthPayload(e binance.DepthEvent, receivedAt int64) marketstream.Depth {
	levels := func(side []binance.BookLevel) [][2]string {
		out := make([][2]string, len(side))
		for i, level := range side {
			out[i] = [2]string{level.Price, level.Quantity}
		}
		return out
	}
	return marketstream.Depth{
		Symbol:       e.Symbol,
		LastUpdateID: e.LastUpdateID,
		Bids:         levels(e.Bids),
		Asks:         levels(e.Asks),
		Time:         receivedAt,
	}
}

func klinePayload(e binance.KlineFrame) marketstream.Kline {
	return marketstream.Kline{
		Symbol:      e.Symbol,
		Interval:    string(e.Timeframe),
		OpenTime:    e.OpenTime,
		CloseTime:   e.CloseTime,
		Open:        e.Open,
		High:        e.High,
		Low:         e.Low,
		Close:       e.Close,
		Volume:      e.Volume,
		QuoteVolume: e.QuoteVolume,
		Closed:      e.Closed,
		EventTime:   e.EventTime,
	}
}

// flush publishes the pending book snapshots (when depth is set) or trade batches (when
// trades is set), plus every pending kline frame, in one pipeline. A failed pipeline is not
// retried: the next frames supersede what it carried.
func (p *marketPublisher) flush(ctx context.Context, depth, trades bool) {
	var commands int
	ctx, cancel := context.WithTimeout(ctx, marketWriteTimeout)
	defer cancel()

	pipe := p.redis.Pipeline()
	stats := publishStats{}

	if depth {
		for symbol, book := range p.pendingDepth {
			data, envelope, err := encodeEvent(marketstream.KindDepth, "", book)
			if err != nil {
				continue
			}
			pipe.Publish(ctx, p.keys.Channel(symbol), envelope)
			pipe.Set(ctx, p.keys.DepthKey(symbol), data, marketstream.DepthTTL)
			stats.depthPublished++
			commands += 2
		}
		clear(p.pendingDepth)
	}

	if trades {
		for symbol, batch := range p.pendingTrades {
			newestFirst := make([]marketstream.Trade, len(batch))
			for i, trade := range batch {
				newestFirst[len(batch)-1-i] = trade
			}
			_, envelope, err := encodeEvent(marketstream.KindTrades, "",
				marketstream.Trades{Symbol: symbol, Trades: newestFirst})
			if err != nil {
				continue
			}
			pipe.Publish(ctx, p.keys.Channel(symbol), envelope)

			// LPUSH pushes its values left one at a time, so oldest-first in leaves the
			// newest at the head — the order the snapshot is served in.
			values := make([]any, 0, len(batch))
			for _, trade := range batch {
				encoded, err := json.Marshal(trade)
				if err != nil {
					continue
				}
				values = append(values, encoded)
			}
			key := p.keys.TradesKey(symbol)
			pipe.LPush(ctx, key, values...)
			pipe.LTrim(ctx, key, 0, marketstream.MaxTrades-1)
			pipe.Expire(ctx, key, marketstream.TradesTTL)
			stats.tradeBatches++
			stats.trades += len(batch)
			commands += 4
		}
		clear(p.pendingTrades)
	}

	for _, kline := range p.pendingKlines {
		data, envelope, err := encodeEvent(marketstream.KindKline, kline.Interval, kline)
		if err != nil {
			continue
		}
		pipe.Publish(ctx, p.keys.Channel(kline.Symbol), envelope)
		pipe.Set(ctx, p.keys.KlineKey(kline.Symbol, kline.Interval), data, marketstream.KlineTTL)
		stats.klines++
		commands += 2
	}
	p.pendingKlines = p.pendingKlines[:0]

	if commands == 0 {
		return
	}
	pipe.Set(ctx, p.keys.LastKey, p.now().UnixMilli(), 0)

	p.stats.flushes++
	if _, err := pipe.Exec(ctx); err != nil {
		p.stats.flushErrors++
		p.failures.Warn(p.logger, "market_publish", "market stream publish failed",
			slog.Int("commands", commands),
			slog.String("error", err.Error()),
		)
		return
	}
	p.failures.Reset("market_publish")
	p.stats.depthPublished += stats.depthPublished
	p.stats.tradeBatches += stats.tradeBatches
	p.stats.trades += stats.trades
	p.stats.klines += stats.klines
}

// encodeEvent marshals a payload and its envelope. The payload is what the snapshot key
// holds and what the SSE client receives; the envelope is what goes on the channel.
func encodeEvent(kind, interval string, payload any) (data, envelope []byte, err error) {
	data, err = json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("encode %s: %w", kind, err)
	}
	envelope, err = json.Marshal(marketstream.Envelope{Kind: kind, Interval: interval, Data: data})
	if err != nil {
		return nil, nil, fmt.Errorf("encode %s envelope: %w", kind, err)
	}
	return data, envelope, nil
}

// report emits one summary line per interval, every quantity a JSON number.
func (p *marketPublisher) report() {
	stats := p.stats
	p.stats = publishStats{}

	attrs := []any{
		slog.Int64("events_received", p.received.Swap(0)),
		slog.Int64("events_dropped", p.dropped.Swap(0)),
		slog.Int("depth_published", stats.depthPublished),
		slog.Int("depth_superseded", stats.depthSuperseded),
		slog.Int("trade_batches", stats.tradeBatches),
		slog.Int("trades_published", stats.trades),
		slog.Int("klines_published", stats.klines),
		slog.Int("flushes", stats.flushes),
		slog.Int("flush_errors", stats.flushErrors),
		slog.Int("queue_depth", len(p.queue)),
	}

	stale := false
	if p.focus != nil {
		focused := len(p.focus.Symbols())
		lastMessageAgeMs := int64(-1)
		if last := p.focus.LastMessageAt(); !last.IsZero() {
			lastMessageAgeMs = p.now().Sub(last).Milliseconds()
		}
		// Nothing focused is healthy; something focused with nothing arriving is not.
		stale = focused > 0 && (!p.focus.Connected() || lastMessageAgeMs < 0 ||
			lastMessageAgeMs > marketstream.StaleAfter.Milliseconds())
		attrs = append(attrs,
			slog.Int("focused_symbols", focused),
			slog.Int("live_streams", p.focus.LiveStreams()),
			slog.Bool("connected", p.focus.Connected()),
			slog.Int64("last_message_age_ms", lastMessageAgeMs),
			slog.Int64("bad_frames_total", p.focus.BadFrames()),
		)
	}

	if stale {
		p.logger.Warn("market stream summary", append(attrs, slog.Bool("stale", true))...)
		return
	}
	p.logger.Info("market stream summary", attrs...)
}

// focusTarget is the part of binance.FocusStream the poller drives.
type focusTarget interface {
	SetSymbols(symbols []string)
}

// interestPoller turns the API replicas' interest ZSET into the focus stream's desired set.
//
// Every second it prunes expired members, keeps the eligible ones, and focuses the newest up
// to the cap. Eligibility is checked here as well as at the API: the API checks the stored
// universe when a stream opens, and this catches a symbol retired since.
type interestPoller struct {
	redis    *redis.Client
	keys     marketstream.Keys
	eligible *prices.EligibleSet
	focus    focusTarget
	max      int
	interval time.Duration
	now      func() time.Time
	logger   *slog.Logger
	failures *logging.Throttle
}

type interestPollerOptions struct {
	Redis *redis.Client
	// Keys is the market's namespace; the zero value means marketstream.SpotKeys.
	Keys       marketstream.Keys
	Eligible   *prices.EligibleSet
	Focus      focusTarget
	MaxSymbols int
	Logger     *slog.Logger
	Now        func() time.Time
	Interval   time.Duration
}

func newInterestPoller(opts interestPollerOptions) *interestPoller {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Interval <= 0 {
		opts.Interval = interestPollInterval
	}
	opts.Keys = keysOrSpot(opts.Keys)
	return &interestPoller{
		redis:    opts.Redis,
		keys:     opts.Keys,
		eligible: opts.Eligible,
		focus:    opts.Focus,
		max:      opts.MaxSymbols,
		interval: opts.Interval,
		now:      opts.Now,
		logger:   opts.Logger,
		failures: logging.NewThrottle(0),
	}
}

// Run polls at once and then every interval until the context is cancelled.
func (p *interestPoller) Run(ctx context.Context) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		if err := p.poll(ctx); err != nil && ctx.Err() == nil {
			// The focused set is left as it was: a Redis blip must not unsubscribe every
			// viewed symbol. The heartbeat is not written either, so readiness notices a
			// failure that lasts.
			p.failures.Warn(p.logger, "interest_poll", "reading market stream interest failed",
				slog.String("error", err.Error()))
		} else {
			p.failures.Reset("interest_poll")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// poll performs one read-and-apply.
func (p *interestPoller) poll(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, marketWriteTimeout)
	defer cancel()

	nowMs := p.now().UnixMilli()
	var members *redis.ZSliceCmd
	_, err := p.redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		// Exclusive bound: a member expiring exactly now is pruned.
		pipe.ZRemRangeByScore(ctx, p.keys.InterestKey, "-inf", "("+strconv.FormatInt(nowMs, 10))
		// Newest expiry first, so the cap keeps the most recently viewed symbols.
		members = pipe.ZRevRangeWithScores(ctx, p.keys.InterestKey, 0, -1)
		return nil
	})
	if err != nil {
		return fmt.Errorf("poll interest: %w", err)
	}

	chosen := make([]string, 0, p.max)
	skipped := 0
	for _, member := range members.Val() {
		symbol, ok := member.Member.(string)
		if !ok || !p.eligible.Contains(symbol) {
			continue
		}
		if len(chosen) == p.max {
			skipped++
			continue
		}
		chosen = append(chosen, symbol)
	}
	p.focus.SetSymbols(chosen)

	if skipped > 0 {
		p.failures.Warn(p.logger, "focus_cap", "more symbols are viewed than the focus cap allows",
			slog.Int("max_symbols", p.max),
			slog.Int("left_out", skipped),
			slog.String("effect", "the least recently viewed symbols show a stale book until a slot frees"),
		)
	} else {
		p.failures.Reset("focus_cap")
	}

	if len(chosen) == 0 {
		// Nothing to publish is healthy. Without this heartbeat readiness could not tell an
		// idle stream from a dead worker.
		if err := p.redis.Set(ctx, p.keys.LastKey, nowMs, 0).Err(); err != nil {
			return fmt.Errorf("write idle heartbeat: %w", err)
		}
	}
	return nil
}

// keysOrSpot returns keys, or the spot namespace when keys is the zero value.
func keysOrSpot(keys marketstream.Keys) marketstream.Keys {
	if keys.InterestKey == "" {
		return marketstream.SpotKeys
	}
	return keys
}

// focusGroup is one market's focus connections driven as one: every connection is given the
// same symbols, and each subscribes only the streams its path serves. Spot has one
// connection; futures has two, because fstream serves the book only on its public path and
// trades and candles only on its market path.
type focusGroup []*binance.FocusStream

// SetSymbols fans the focused set out to every connection.
func (g focusGroup) SetSymbols(symbols []string) {
	for _, focus := range g {
		focus.SetSymbols(symbols)
	}
}

// Symbols reports the focused set, which every connection shares.
func (g focusGroup) Symbols() []string {
	if len(g) == 0 {
		return nil
	}
	return g[0].Symbols()
}

// Connected reports whether every connection is open: a missing book or a missing tape is
// a degraded stream either way.
func (g focusGroup) Connected() bool {
	for _, focus := range g {
		if !focus.Connected() {
			return false
		}
	}
	return len(g) > 0
}

// LastMessageAt reports the oldest of the connections' newest frames, so one silent socket
// shows as stale even while the other is busy. Zero when any connection has had none.
func (g focusGroup) LastMessageAt() time.Time {
	var oldest time.Time
	for _, focus := range g {
		last := focus.LastMessageAt()
		if last.IsZero() {
			return time.Time{}
		}
		if oldest.IsZero() || last.Before(oldest) {
			oldest = last
		}
	}
	return oldest
}

// BadFrames sums every connection's unparseable frames.
func (g focusGroup) BadFrames() int64 {
	var total int64
	for _, focus := range g {
		total += focus.BadFrames()
	}
	return total
}

// LiveStreams sums every connection's subscriptions.
func (g focusGroup) LiveStreams() int {
	total := 0
	for _, focus := range g {
		total += focus.LiveStreams()
	}
	return total
}

// Run drives every connection until the context is cancelled.
func (g focusGroup) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, focus := range g {
		wg.Go(func() { _ = focus.Run(ctx) }) // Returns only the context's error.
	}
	wg.Wait()
}

// marketStreamPipeline is the worker's live market path: interest poller → focus stream(s) →
// publisher. The worker runs one for spot and, with paper futures on, one for futures, each
// in its own Redis namespace.
type marketStreamPipeline struct {
	focus     focusGroup
	publisher *marketPublisher
	poller    *interestPoller
}

type marketStreamPipelineOptions struct {
	Redis *redis.Client
	// Keys is the market's namespace; the zero value means marketstream.SpotKeys.
	Keys       marketstream.Keys
	Eligible   *prices.EligibleSet
	MaxSymbols int
	Logger     *slog.Logger
	// Focus is passed through with its callbacks supplied here. Tests point Dial at a fake.
	Focus binance.FocusStreamOptions
	// Focuses, when set, replaces Focus with several connections sharing one symbol set and
	// one publisher; each entry's StreamNames says which streams that connection carries.
	Focuses []binance.FocusStreamOptions
}

func newMarketStreamPipeline(opts marketStreamPipelineOptions) *marketStreamPipeline {
	keys := keysOrSpot(opts.Keys)
	logger := opts.Logger.With(slog.String("market", keys.Market))
	publisher := newMarketPublisher(marketPublisherOptions{Redis: opts.Redis, Keys: keys, Logger: logger})

	focusOptions := opts.Focuses
	if len(focusOptions) == 0 {
		focusOptions = []binance.FocusStreamOptions{opts.Focus}
	}
	focus := make(focusGroup, 0, len(focusOptions))
	for _, focusOpts := range focusOptions {
		focusOpts.Logger = logger
		focusOpts.OnDepth = publisher.OfferDepth
		focusOpts.OnTrade = publisher.OfferTrade
		focusOpts.OnKline = publisher.OfferKline
		focus = append(focus, binance.NewFocusStream(focusOpts))
	}
	publisher.focus = focus

	poller := newInterestPoller(interestPollerOptions{
		Redis:      opts.Redis,
		Keys:       keys,
		Eligible:   opts.Eligible,
		Focus:      focus,
		MaxSymbols: opts.MaxSymbols,
		Logger:     logger,
	})
	return &marketStreamPipeline{focus: focus, publisher: publisher, poller: poller}
}

// Run drives all three until the context is cancelled, returning once each has stopped.
func (m *marketStreamPipeline) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { m.publisher.Run(ctx) })
	wg.Go(func() { m.poller.Run(ctx) })
	wg.Go(func() { m.focus.Run(ctx) })
	wg.Wait()
}

// futuresFocusOptions is the futures stream's two connections: the book on fstream's public
// path, trades and candles on its market path. Each socket carries its own share of a
// symbol's streams (1 and 6) and keeps its own 5-messages-a-second control budget.
func futuresFocusOptions() []binance.FocusStreamOptions {
	return []binance.FocusStreamOptions{
		{BaseURL: binance.FuturesPublicWSBaseURL, StreamNames: binance.FocusDepthStreamNames, Label: "futures_public"},
		{BaseURL: binance.FuturesWSBaseURL, StreamNames: binance.FocusMarketStreamNames, Label: "futures_market"},
	}
}
