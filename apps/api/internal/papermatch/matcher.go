package papermatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Matcher tuning.
const (
	// defaultQueueSize bounds the triggered orders waiting for Postgres. A trigger is one
	// order crossing its limit, and the default cap is 50 open orders per account, so even a
	// sharp move across many accounts fits; past this a trigger is dropped and retried on the
	// next sample, about a second later.
	defaultQueueSize = 1024

	// defaultReloadInterval is the safety net under pub/sub. A lost message costs at most this
	// long: an order the matcher never heard about waits this long for its first evaluation.
	defaultReloadInterval = time.Minute

	// defaultSummaryInterval is how often the matcher reports. One line a minute shows a
	// stalled consumer without a line per fill.
	defaultSummaryInterval = time.Minute

	// fillTimeout bounds one FillOrder transaction, so a hung database shows as fill errors
	// and a growing queue rather than a consumer stuck forever.
	fillTimeout = 5 * time.Second

	// reloadTimeout bounds the full open-order read.
	reloadTimeout = 15 * time.Second

	// cancelTimeout bounds one delisting cancel; delistListTimeout the read that finds them.
	cancelTimeout     = 5 * time.Second
	delistListTimeout = 15 * time.Second

	// Subscription retry: doubling from the minimum, capped, reset after a good subscribe.
	defaultSubscribeBackoff = time.Second
	maxSubscribeBackoff     = 30 * time.Second
)

// Throttle keys. Each names one recurring failure, so a streak of it is one line per minute.
const (
	throttleFill      = "paper_fill"
	throttleReload    = "paper_reload"
	throttleSubscribe = "paper_subscribe"
	throttleBus       = "paper_bus_message"
)

// MatcherOptions configures a Matcher.
type MatcherOptions struct {
	Store  OrderStore
	Bus    Subscriber
	Fees   papertrade.FeeSchedule
	Logger *slog.Logger
	// Now is the clock for the summary's interval length. Nil takes time.Now.
	Now func() time.Time

	// The rest override defaults, for tests.
	QueueSize        int
	ReloadInterval   time.Duration
	SummaryInterval  time.Duration
	SubscribeBackoff time.Duration
}

// trigger is one order the matcher saw cross its limit. It is a value, so the consumer
// owns its copy.
type trigger struct {
	orderID uuid.UUID
	symbol  string
	sample  papertrade.PriceSample
}

// indexOp is one change to the index, recorded while a reload is in flight so it can be
// replayed onto the freshly loaded index.
type indexOp struct {
	remove bool
	ref    store.OpenOrderRef
}

// Matcher fills resting limit orders against live prices.
//
// One mutex guards the index, the pending set and the reload journal. The hot path takes it
// once per price batch, and every other holder does in-memory work only, so contention is
// brief; separate locks would buy nothing and add an ordering rule to get wrong.
type Matcher struct {
	store  OrderStore
	bus    Subscriber
	fees   papertrade.FeeSchedule
	logger *slog.Logger
	now    func() time.Time

	reloadInterval   time.Duration
	summaryInterval  time.Duration
	subscribeBackoff time.Duration

	mu sync.Mutex
	// index is symbol → order id → order. Inner maps are deleted when they empty, so its
	// length is the number of symbols with open orders.
	index map[string]map[uuid.UUID]store.OpenOrderRef
	// pending holds orders queued for, or inside, a fill attempt. It is what stops one order
	// being queued again on every sample while its first attempt is still running. It lives
	// outside the index so a reload, which replaces the index, cannot forget an in-flight
	// attempt.
	pending map[uuid.UUID]struct{}
	// reloading is true while a reload reads Postgres. Every index change made meanwhile is
	// appended to journal and replayed onto the new index before it is swapped in; otherwise
	// an order announced during the read would vanish until the next reload.
	reloading bool
	journal   []indexOp

	queue     chan trigger
	reloadNow chan struct{}

	// delistSymbols accumulates retired symbols until the delisting goroutine takes them.
	// A set rather than a queue of batches: the hook may fire again before the last batch is
	// done, and a set can absorb that without blocking the hook or losing a symbol.
	delistMu      sync.Mutex
	delistSymbols map[string]struct{}
	delistNow     chan struct{}

	failures *logging.Throttle

	// Counters for the summary, swapped to zero on each report. Atomic because the feed's
	// read goroutine, the consumer and the bus goroutine all write them.
	samplesReceived atomic.Int64
	ordersEvaluated atomic.Int64
	triggers        atomic.Int64
	drops           atomic.Int64
	fills           atomic.Int64
	races           atomic.Int64
	notFound        atomic.Int64
	fillErrors      atomic.Int64
	reloads         atomic.Int64
	reloadErrors    atomic.Int64
	busMessages     atomic.Int64
	busErrors       atomic.Int64
}

// NewMatcher builds a matcher. The fee schedule is validated here so a misconfiguration
// stops the worker at boot instead of failing every fill.
func NewMatcher(opts MatcherOptions) (*Matcher, error) {
	if opts.Store == nil || opts.Bus == nil {
		return nil, errors.New("papermatch: matcher needs a store and a bus")
	}
	if err := opts.Fees.Validate(); err != nil {
		return nil, fmt.Errorf("papermatch: %w", err)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = defaultQueueSize
	}
	if opts.ReloadInterval <= 0 {
		opts.ReloadInterval = defaultReloadInterval
	}
	if opts.SummaryInterval <= 0 {
		opts.SummaryInterval = defaultSummaryInterval
	}
	if opts.SubscribeBackoff <= 0 {
		opts.SubscribeBackoff = defaultSubscribeBackoff
	}
	return &Matcher{
		store:            opts.Store,
		bus:              opts.Bus,
		fees:             opts.Fees,
		logger:           opts.Logger,
		now:              opts.Now,
		reloadInterval:   opts.ReloadInterval,
		summaryInterval:  opts.SummaryInterval,
		subscribeBackoff: opts.SubscribeBackoff,
		index:            map[string]map[uuid.UUID]store.OpenOrderRef{},
		pending:          map[uuid.UUID]struct{}{},
		queue:            make(chan trigger, opts.QueueSize),
		reloadNow:        make(chan struct{}, 1),
		delistSymbols:    map[string]struct{}{},
		delistNow:        make(chan struct{}, 1),
		failures:         logging.NewThrottle(0),
	}, nil
}

// OnSamples evaluates a price batch against the index. It is the matcher's price sink and
// runs on the feed's read goroutine, so it never blocks and never touches Postgres: a
// triggered order is marked pending and offered to the queue without waiting.
//
// A full queue drops the trigger and clears its pending mark. Nothing is lost by that: the
// order is still in the index, and the next sample that trades through the limit, about a
// second later, triggers it again.
func (m *Matcher) OnSamples(_ context.Context, samples []binance.PriceSample) {
	var evaluated, triggered, dropped int64

	m.mu.Lock()
	for _, s := range samples {
		orders := m.index[s.Symbol]
		if len(orders) == 0 {
			continue
		}
		sample := papertrade.PriceSample{Price: s.Price, EventTime: s.EventTime}
		for id, ref := range orders {
			evaluated++
			if _, busy := m.pending[id]; busy {
				continue
			}
			if !papertrade.Triggers(ref.Side, ref.Price, ref.AcceptedPriceTime, sample) {
				continue
			}
			triggered++
			m.pending[id] = struct{}{}
			select {
			case m.queue <- trigger{orderID: id, symbol: ref.Symbol, sample: sample}:
			default:
				delete(m.pending, id)
				dropped++
			}
		}
	}
	m.mu.Unlock()

	m.samplesReceived.Add(int64(len(samples)))
	m.ordersEvaluated.Add(evaluated)
	m.triggers.Add(triggered)
	m.drops.Add(dropped)
}

// OnUniverseRefreshed cancels open orders on the symbols a universe refresh retired. Its
// signature is the ingestion hook's, and it runs on the ingestion loop, so it only does
// in-memory work: it drops those symbols from the index at once, so no sample can fill them
// while the cancel is in flight, and hands the symbols to the delisting goroutine.
func (m *Matcher) OnUniverseRefreshed(_ context.Context, _ []string, retired []string) {
	if len(retired) == 0 {
		return
	}

	m.mu.Lock()
	for _, symbol := range retired {
		for _, ref := range m.index[symbol] {
			m.applyLocked(indexOp{remove: true, ref: ref})
		}
	}
	m.mu.Unlock()

	m.delistMu.Lock()
	for _, symbol := range retired {
		m.delistSymbols[symbol] = struct{}{}
	}
	m.delistMu.Unlock()

	select {
	case m.delistNow <- struct{}{}:
	default: // A signal is already waiting, and it will pick these symbols up too.
	}
}

// Run drives the fill consumer, the subscription, the periodic reload and the delisting
// goroutine until the context is cancelled, returning once all have stopped. Triggers still
// queued at shutdown are discarded; their orders are still open, and the next process start
// triggers them again on the first sample.
func (m *Matcher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { m.consume(ctx) })
	wg.Go(func() { m.reloadLoop(ctx) })
	wg.Go(func() { m.subscribeLoop(ctx) })
	wg.Go(func() { m.delistLoop(ctx) })
	wg.Wait()
}

// consume drains the fill queue and reports a summary each interval.
func (m *Matcher) consume(ctx context.Context) {
	ticker := time.NewTicker(m.summaryInterval)
	defer ticker.Stop()
	intervalStart := m.now()

	for {
		select {
		case <-ctx.Done():
			return
		case t := <-m.queue:
			m.fill(ctx, t)
		case <-ticker.C:
			m.report(intervalStart)
			intervalStart = m.now()
		}
	}
}

// fill attempts one triggered order and settles its index entry and pending mark.
//
// Every outcome except a transient error removes the order from the index: a fill means it
// is closed, (order, nil, nil) means the store found it no longer open, and not-found means
// it is gone. A transient error keeps it, so the next sample through the limit retries.
// Whatever the outcome the pending mark is cleared — an order left pending would never be
// evaluated again.
func (m *Matcher) fill(ctx context.Context, t trigger) {
	fillCtx, cancel := context.WithTimeout(ctx, fillTimeout)
	_, fill, err := m.store.FillOrder(fillCtx, t.orderID, t.sample, m.fees)
	cancel()

	switch {
	case err == nil && fill != nil:
		m.fills.Add(1)
		m.failures.Reset(throttleFill)
		// Debug, not info: the summary counts fills, and a busy minute would otherwise
		// produce a line per order.
		m.logger.Debug("paper order filled",
			slog.String("order_id", t.orderID.String()),
			slog.String("symbol", t.symbol),
			slog.String("price", fill.Price.String()),
			slog.Int64("sample_event_time", t.sample.EventTime),
		)
		m.settle(t, true)

	case err == nil:
		// Cancelled or filled elsewhere between the index read and the account lock.
		m.races.Add(1)
		m.failures.Reset(throttleFill)
		m.settle(t, true)

	case errors.Is(err, store.ErrPaperOrderNotFound):
		m.notFound.Add(1)
		m.settle(t, true)

	default:
		m.settle(t, false)
		if ctx.Err() != nil {
			return // Shutting down; the cancelled transaction rolled back.
		}
		m.fillErrors.Add(1)
		m.failures.Warn(m.logger, throttleFill, "paper fill failed",
			slog.String("order_id", t.orderID.String()),
			slog.String("symbol", t.symbol),
			slog.String("error", err.Error()),
			slog.String("effect", "the order stays open and is retried on the next price through its limit"),
		)
	}
}

func (m *Matcher) settle(t trigger, remove bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if remove {
		m.applyLocked(indexOp{remove: true, ref: store.OpenOrderRef{OrderID: t.orderID, Symbol: t.symbol}})
	}
	delete(m.pending, t.orderID)
}

// applyLocked changes the live index and, during a reload, journals the change. The caller
// holds m.mu.
func (m *Matcher) applyLocked(op indexOp) {
	if m.reloading {
		m.journal = append(m.journal, op)
	}
	applyTo(m.index, op)
}

func applyTo(index map[string]map[uuid.UUID]store.OpenOrderRef, op indexOp) {
	ref := op.ref
	if !op.remove {
		orders := index[ref.Symbol]
		if orders == nil {
			orders = map[uuid.UUID]store.OpenOrderRef{}
			index[ref.Symbol] = orders
		}
		orders[ref.OrderID] = ref
		return
	}

	if orders, ok := index[ref.Symbol]; ok {
		if _, ok := orders[ref.OrderID]; ok {
			delete(orders, ref.OrderID)
			if len(orders) == 0 {
				delete(index, ref.Symbol)
			}
			return
		}
	}
	// A remove whose symbol does not match the entry (a malformed message, say) still
	// removes the order: scanning a few hundred symbols is cheap next to a stale entry
	// costing a no-op transaction on every sample until the next reload.
	for symbol, orders := range index {
		if _, ok := orders[ref.OrderID]; ok {
			delete(orders, ref.OrderID)
			if len(orders) == 0 {
				delete(index, symbol)
			}
			return
		}
	}
}

// reloadLoop loads the index at start, then reloads it on every interval and whenever the
// subscription asks (after a reconnect, when messages may have been missed).
func (m *Matcher) reloadLoop(ctx context.Context) {
	m.reloadLogged(ctx)

	ticker := time.NewTicker(m.reloadInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.reloadLogged(ctx)
		case <-m.reloadNow:
			m.reloadLogged(ctx)
		}
	}
}

func (m *Matcher) requestReload() {
	select {
	case m.reloadNow <- struct{}{}:
	default: // One is already waiting; a second would read the same rows.
	}
}

func (m *Matcher) reloadLogged(ctx context.Context) {
	if err := m.reload(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		m.reloadErrors.Add(1)
		m.failures.Warn(m.logger, throttleReload, "reloading open paper orders failed",
			slog.String("error", err.Error()),
			slog.String("effect", "the matcher keeps its current index, kept current by pub/sub, until the next reload"),
		)
		return
	}
	m.reloads.Add(1)
	m.failures.Reset(throttleReload)
}

// reload replaces the index with every open order in Postgres. The read happens outside the
// lock; changes that arrive during it are journaled and replayed onto the new index, so the
// swap neither loses an order announced mid-read nor resurrects one filled mid-read.
func (m *Matcher) reload(ctx context.Context) error {
	m.mu.Lock()
	m.reloading, m.journal = true, nil
	m.mu.Unlock()

	readCtx, cancel := context.WithTimeout(ctx, reloadTimeout)
	refs, err := m.store.ListOpenOrders(readCtx)
	cancel()

	m.mu.Lock()
	defer m.mu.Unlock()
	journal := m.journal
	m.reloading, m.journal = false, nil
	if err != nil {
		return err
	}

	next := make(map[string]map[uuid.UUID]store.OpenOrderRef, len(m.index))
	for _, ref := range refs {
		applyTo(next, indexOp{ref: ref})
	}
	for _, op := range journal {
		applyTo(next, op)
	}
	m.index = next
	return nil
}

// subscribeLoop keeps a subscription to the order channel open, backing off while Redis is
// unreachable. Every successful subscribe asks for a reload, because whatever was published
// while there was no subscription is gone.
func (m *Matcher) subscribeLoop(ctx context.Context) {
	backoff := m.subscribeBackoff
	for {
		sub, err := m.bus.Subscribe(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			m.busErrors.Add(1)
			m.failures.Warn(m.logger, throttleSubscribe, "subscribing to paper order changes failed",
				slog.String("channel", paperbus.ChannelName),
				slog.String("error", err.Error()),
				slog.Int64("retry_in_ms", backoff.Milliseconds()),
				slog.String("effect", "new and cancelled orders reach the matcher only at its periodic reload"),
			)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = min(2*backoff, maxSubscribeBackoff)
			continue
		}

		m.failures.Reset(throttleSubscribe)
		backoff = m.subscribeBackoff
		m.requestReload()

		closed := m.readBus(ctx, sub)
		if err := sub.Close(); err != nil && ctx.Err() == nil {
			m.logger.Warn("closing the paper order subscription failed", slog.String("error", err.Error()))
		}
		if !closed {
			return // The context ended.
		}
		m.busErrors.Add(1)
		m.failures.Warn(m.logger, throttleSubscribe, "paper order subscription closed",
			slog.String("channel", paperbus.ChannelName),
			slog.String("effect", "resubscribing; changes published meanwhile arrive with the reload that follows"),
		)
		if !sleepCtx(ctx, backoff) {
			return
		}
	}
}

// readBus applies messages until the context ends (false) or the subscription closes (true).
func (m *Matcher) readBus(ctx context.Context, sub Subscription) bool {
	messages := sub.Messages()
	for {
		select {
		case <-ctx.Done():
			return false
		case msg, ok := <-messages:
			if !ok {
				return true
			}
			m.handleMessage(msg.Payload)
		}
	}
}

func (m *Matcher) handleMessage(payload string) {
	msg, err := paperbus.Decode(payload)
	if err == nil {
		err = validateMessage(msg)
	}
	if err != nil {
		m.busErrors.Add(1)
		// A bad message is a deploy mismatch between the API and the worker; the reload
		// still covers the order it was about.
		m.failures.Warn(m.logger, throttleBus, "ignoring a malformed paper order message",
			slog.String("error", err.Error()),
		)
		return
	}
	m.busMessages.Add(1)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyLocked(indexOp{remove: msg.Op == paperbus.OpRemove, ref: msg.Order})
}

// validateMessage rejects a message the index cannot use. An add without a side or a
// positive limit could never trigger, or worse, would trigger on everything.
func validateMessage(msg paperbus.Message) error {
	if msg.Order.OrderID == uuid.Nil {
		return errors.New("message has no order id")
	}
	if msg.Op == paperbus.OpRemove {
		return nil
	}
	ref := msg.Order
	if ref.Symbol == "" {
		return errors.New("add message has no symbol")
	}
	if ref.Side != papertrade.SideBuy && ref.Side != papertrade.SideSell {
		return fmt.Errorf("add message has side %q", ref.Side)
	}
	if !ref.Price.IsPositive() {
		return errors.New("add message has no positive limit price")
	}
	return nil
}

// delistLoop cancels orders on retired symbols whenever the hook signals.
func (m *Matcher) delistLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.delistNow:
			m.delist(ctx)
		}
	}
}

// delist cancels every open order on the symbols retired since the last run.
//
// A failure is reported, not retried: the next refresh does not report these symbols again,
// so an order whose cancel failed stays open, its funds locked, until its owner cancels it.
// The hook already dropped it from the index, but the next reload brings it back, and if
// Binance still prints prices for the pair the matcher can then fill it.
func (m *Matcher) delist(ctx context.Context) {
	m.delistMu.Lock()
	symbols := make([]string, 0, len(m.delistSymbols))
	for symbol := range m.delistSymbols {
		symbols = append(symbols, symbol)
	}
	clear(m.delistSymbols)
	m.delistMu.Unlock()
	if len(symbols) == 0 {
		return
	}
	slices.Sort(symbols)

	start := m.now()
	listCtx, cancel := context.WithTimeout(ctx, delistListTimeout)
	refs, err := m.store.ListOpenOrdersForSymbols(listCtx, symbols)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		m.logger.Warn("listing open paper orders on retired symbols failed",
			slog.Int("symbols", len(symbols)),
			slog.Any("symbol_list", symbols),
			slog.String("error", err.Error()),
			slog.String("effect", "their open orders stay open, with funds locked, until their owners cancel them"),
		)
		return
	}

	var canceled, notOpen, failed int
	for _, ref := range refs {
		cancelCtx, cancel := context.WithTimeout(ctx, cancelTimeout)
		_, ok, err := m.store.CancelOrderSystem(cancelCtx, ref.OrderID, CancelReasonSymbolUnavailable)
		cancel()
		switch {
		case err == nil && ok:
			canceled++
		case err == nil, errors.Is(err, store.ErrPaperOrderNotFound):
			notOpen++
		default:
			if ctx.Err() != nil {
				return
			}
			failed++
			m.logger.Warn("cancelling a paper order on a retired symbol failed",
				slog.String("order_id", ref.OrderID.String()),
				slog.String("symbol", ref.Symbol),
				slog.String("error", err.Error()),
			)
			continue
		}
		m.mu.Lock()
		m.applyLocked(indexOp{remove: true, ref: ref})
		m.mu.Unlock()
	}

	attrs := []any{
		slog.Int("symbols", len(symbols)),
		slog.Int("orders", len(refs)),
		slog.Int("canceled", canceled),
		slog.Int("not_open", notOpen),
		slog.Int("failed", failed),
		slog.Int64("duration_ms", m.now().Sub(start).Milliseconds()),
	}
	if failed > 0 {
		m.logger.Warn("paper delisting finished with failures", append(attrs,
			slog.String("effect", "the failed orders stay open, with funds locked, until their owners cancel them"))...)
		return
	}
	m.logger.Info("paper delisting finished", attrs...)
}

// report emits the one summary line per interval. Every measured quantity is a JSON
// number, so the platform's numeric filters apply to it.
func (m *Matcher) report(intervalStart time.Time) {
	m.mu.Lock()
	indexOrders := 0
	for _, orders := range m.index {
		indexOrders += len(orders)
	}
	indexSymbols, pending := len(m.index), len(m.pending)
	m.mu.Unlock()

	drops, fillErrors := m.drops.Swap(0), m.fillErrors.Swap(0)
	attrs := []any{
		slog.Int64("interval_ms", m.now().Sub(intervalStart).Milliseconds()),
		slog.Int64("samples_received", m.samplesReceived.Swap(0)),
		slog.Int64("orders_evaluated", m.ordersEvaluated.Swap(0)),
		slog.Int64("triggers", m.triggers.Swap(0)),
		slog.Int64("dropped_triggers", drops),
		slog.Int64("fills", m.fills.Swap(0)),
		slog.Int64("races", m.races.Swap(0)),
		slog.Int64("not_found", m.notFound.Swap(0)),
		slog.Int64("fill_errors", fillErrors),
		slog.Int64("reloads", m.reloads.Swap(0)),
		slog.Int64("reload_errors", m.reloadErrors.Swap(0)),
		slog.Int64("bus_messages", m.busMessages.Swap(0)),
		slog.Int64("bus_errors", m.busErrors.Swap(0)),
		slog.Int("index_orders", indexOrders),
		slog.Int("index_symbols", indexSymbols),
		slog.Int("pending", pending),
		slog.Int("queue_depth", len(m.queue)),
	}

	// Dropped triggers and failed fills are handled — both retry on the next sample — but
	// they mean fills are running late, so the line is a warning when either happened.
	if drops > 0 || fillErrors > 0 {
		m.logger.Warn("paper matcher summary", attrs...)
		return
	}
	m.logger.Info("paper matcher summary", attrs...)
}

// sleepCtx waits for d or the context, reporting whether the full wait elapsed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
