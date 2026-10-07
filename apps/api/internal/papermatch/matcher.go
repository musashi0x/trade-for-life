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

	// fillTimeout bounds one FillOrder or TriggerOrder transaction, so a hung database shows
	// as fill errors and a growing queue rather than a consumer stuck forever.
	fillTimeout = 5 * time.Second

	// defaultCheckpointEvery is the most often one trailing order's tracked extreme is written
	// to Postgres. Between writes a restart can lose at most this much tracking, which can only
	// delay a trigger: the stored extreme is never ahead of a price that was really observed.
	defaultCheckpointEvery = 5 * time.Second
	// defaultCheckpointTick is how often the checkpoint goroutine looks for extremes to write.
	defaultCheckpointTick = time.Second
	// checkpointTimeout bounds one checkpoint write.
	checkpointTimeout = 5 * time.Second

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
	throttleFill        = "paper_fill"
	throttleReload      = "paper_reload"
	throttleSubscribe   = "paper_subscribe"
	throttleBus         = "paper_bus_message"
	throttleUnknownType = "paper_bus_unknown_type"
	throttleCheckpoint  = "paper_trailing_checkpoint"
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
	CheckpointEvery  time.Duration
	CheckpointTick   time.Duration
}

// triggerKind says which store call a queued order needs.
type triggerKind int

const (
	// kindFill: a working order (LIMIT, LIMIT_MAKER, or a stop that has triggered) was traded
	// through; the consumer calls FillOrder.
	kindFill triggerKind = iota
	// kindTrigger: a stop order's trigger condition was met; the consumer calls TriggerOrder.
	kindTrigger
)

// trigger is one order the matcher saw cross its limit or its trigger. It is a value, so the
// consumer owns its copy. trailing is the tracked state a trailing trigger was judged from,
// which the store re-checks.
type trigger struct {
	kind     triggerKind
	orderID  uuid.UUID
	symbol   string
	sample   papertrade.PriceSample
	trailing *papertrade.TrailingState
}

// trailEntry is the matcher's tracking of one untriggered trailing order. It lives in a side
// map rather than in the index, so a reload (which replaces the index) does not reset it.
type trailEntry struct {
	state papertrade.TrailingState
	// dirty is set when state moved since the last checkpoint write was attempted.
	dirty bool
	// lastWrite is when a checkpoint of this order was last attempted.
	lastWrite time.Time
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
	checkpointEvery  time.Duration
	checkpointTick   time.Duration

	mu sync.Mutex
	// index is symbol → order id → order. Inner maps are deleted when they empty, so its
	// length is the number of symbols with open orders.
	index map[string]map[uuid.UUID]store.OpenOrderRef
	// pending holds orders queued for, or inside, a fill attempt. It is what stops one order
	// being queued again on every sample while its first attempt is still running. It lives
	// outside the index so a reload, which replaces the index, cannot forget an in-flight
	// attempt.
	pending map[uuid.UUID]struct{}
	// trailing tracks the untriggered trailing orders, by id. Like pending it survives a
	// reload; a reload drops the entries whose orders it no longer finds open and untriggered,
	// and folds in any stored checkpoint further from the market than the tracked extreme.
	trailing map[uuid.UUID]*trailEntry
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
	samplesReceived  atomic.Int64
	ordersEvaluated  atomic.Int64
	triggers         atomic.Int64
	drops            atomic.Int64
	fills            atomic.Int64
	stopTriggers     atomic.Int64
	expired          atomic.Int64
	races            atomic.Int64
	notFound         atomic.Int64
	fillErrors       atomic.Int64
	reloads          atomic.Int64
	reloadErrors     atomic.Int64
	busMessages      atomic.Int64
	busErrors        atomic.Int64
	busSkipped       atomic.Int64
	checkpoints      atomic.Int64
	checkpointErrors atomic.Int64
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
	if opts.CheckpointEvery <= 0 {
		opts.CheckpointEvery = defaultCheckpointEvery
	}
	if opts.CheckpointTick <= 0 {
		opts.CheckpointTick = defaultCheckpointTick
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
		checkpointEvery:  opts.CheckpointEvery,
		checkpointTick:   opts.CheckpointTick,
		index:            map[string]map[uuid.UUID]store.OpenOrderRef{},
		pending:          map[uuid.UUID]struct{}{},
		trailing:         map[uuid.UUID]*trailEntry{},
		queue:            make(chan trigger, opts.QueueSize),
		reloadNow:        make(chan struct{}, 1),
		delistSymbols:    map[string]struct{}{},
		delistNow:        make(chan struct{}, 1),
		failures:         logging.NewThrottle(0),
	}, nil
}

// OnSamples evaluates a price batch against the index. It is the matcher's price sink and
// runs on the feed's read goroutine, so it never blocks and never touches Postgres: an order
// that needs the store is marked pending and offered to the queue without waiting.
//
// Each order is evaluated by what it is waiting for (evaluateLocked): a working order for a
// trade through its limit, an untriggered stop for its trigger condition, and a trailing order
// for its trailing trigger after the sample has updated its tracked extreme. Tracking sees every
// sample, even while the order is pending, so an extreme is never missed because a trigger
// attempt was in flight.
//
// A full queue drops the entry and clears its pending mark. Nothing is lost by that: the
// order is still in the index, and the next qualifying sample, about a second later, queues
// it again.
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
			t, fire := m.evaluateLocked(ref, sample)
			if !fire {
				continue
			}
			if _, busy := m.pending[id]; busy {
				continue
			}
			triggered++
			m.pending[id] = struct{}{}
			select {
			case m.queue <- t:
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

// evaluateLocked decides whether a sample needs the store for one indexed order, and which
// call. It updates the trailing side map as a side effect and never touches Postgres. The
// caller holds m.mu.
func (m *Matcher) evaluateLocked(ref store.OpenOrderRef, s papertrade.PriceSample) (trigger, bool) {
	t := trigger{orderID: ref.OrderID, symbol: ref.Symbol, sample: s}
	typ := refType(ref)
	switch {
	case isWorking(ref):
		if !papertrade.Triggers(ref.Side, ref.Price, makerGate(ref), s) {
			return trigger{}, false
		}
		t.kind = kindFill
	case typ.IsStop() && ref.TrailingDelta > 0:
		st, fired := m.trackLocked(ref, s)
		if !fired {
			return trigger{}, false
		}
		t.kind, t.trailing = kindTrigger, &st
	case typ.IsStop():
		if !papertrade.StopTriggers(typ, ref.Side, ref.StopPrice, ref.AcceptedPriceTime, s) {
			return trigger{}, false
		}
		t.kind = kindTrigger
	default:
		return trigger{}, false
	}
	return t, true
}

// trackLocked folds a sample into a trailing order's tracked state, creating the entry from
// the order's stored checkpoint on first use, and reports whether the sample triggers it.
func (m *Matcher) trackLocked(ref store.OpenOrderRef, s papertrade.PriceSample) (papertrade.TrailingState, bool) {
	e := m.trailing[ref.OrderID]
	if e == nil {
		e = &trailEntry{state: checkpointOf(ref)}
		m.trailing[ref.OrderID] = e
	}
	next, fired := trailingStopOf(ref).Track(e.state, s)
	if next.ActivatedAt != e.state.ActivatedAt || next.ExtremeTime != e.state.ExtremeTime {
		e.state, e.dirty = next, true
	}
	return next, fired
}

// refType is the order's type; empty (a message from an API that predates stop orders) is LIMIT.
func refType(ref store.OpenOrderRef) papertrade.OrderType {
	if ref.Type == "" {
		return papertrade.TypeLimit
	}
	return ref.Type
}

// isWorking reports whether an order matches as a resting limit: a LIMIT or LIMIT_MAKER from
// acceptance, a stop type once it has triggered.
func isWorking(ref store.OpenOrderRef) bool {
	switch typ := refType(ref); {
	case typ == papertrade.TypeLimit, typ == papertrade.TypeLimitMaker:
		return true
	case typ.IsStop():
		return ref.WorkingTime > 0
	}
	return false
}

// makerGate is the event time a sample must be newer than to fill a working order: its
// acceptance, or for a triggered stop its working time when that is later, so the sample that
// triggered a stop never also maker-fills it. The store applies the same gate.
func makerGate(ref store.OpenOrderRef) int64 {
	return max(ref.AcceptedPriceTime, ref.WorkingTime)
}

func trailingStopOf(ref store.OpenOrderRef) papertrade.TrailingStop {
	return papertrade.TrailingStop{
		Type:              refType(ref),
		Side:              ref.Side,
		StopPrice:         ref.StopPrice,
		Delta:             ref.TrailingDelta,
		AcceptedPriceTime: ref.AcceptedPriceTime,
	}
}

// checkpointOf is the stored checkpoint a ref carries, or the inactive state when it has none.
func checkpointOf(ref store.OpenOrderRef) papertrade.TrailingState {
	if ref.TrailingTime <= 0 || !ref.TrailingExtreme.IsPositive() {
		return papertrade.TrailingState{}
	}
	return papertrade.TrailingState{
		ActivatedAt: ref.TrailingTime,
		Extreme:     ref.TrailingExtreme,
		ExtremeTime: ref.TrailingExtremeTime,
	}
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

// Run drives the fill consumer, the subscription, the periodic reload, the delisting
// goroutine and the trailing checkpoints until the context is cancelled, returning once all
// have stopped. Entries still queued at shutdown are discarded; their orders are still open,
// and the next process start queues them again on the first qualifying sample.
func (m *Matcher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { m.consume(ctx) })
	wg.Go(func() { m.reloadLoop(ctx) })
	wg.Go(func() { m.subscribeLoop(ctx) })
	wg.Go(func() { m.delistLoop(ctx) })
	wg.Go(func() { m.checkpointLoop(ctx) })
	wg.Wait()
}

// consume drains the queue and reports a summary each interval.
func (m *Matcher) consume(ctx context.Context) {
	ticker := time.NewTicker(m.summaryInterval)
	defer ticker.Stop()
	intervalStart := m.now()

	for {
		select {
		case <-ctx.Done():
			return
		case t := <-m.queue:
			if t.kind == kindTrigger {
				m.trigger(ctx, t)
			} else {
				m.fill(ctx, t)
			}
		case <-ticker.C:
			m.report(intervalStart)
			intervalStart = m.now()
		}
	}
}

// outcome is how a store call leaves the index.
type outcome struct {
	// remove drops the order: it filled, is no longer open, or is gone.
	remove bool
	// replace re-indexes the order, still open, with the store's current view of it: a stop
	// that is now working, or an order the store did not agree to fill or trigger. Nil with
	// remove false leaves the entry as it is (a transient error).
	replace *store.OpenOrderRef
	// expired are OCO legs the store ended in the same transaction.
	expired []store.PaperOrder
}

// fill attempts one working order the matcher saw traded through and settles its index entry
// and pending mark.
//
// A fill, an order no longer open, and not-found remove the order (and any OCO leg the fill
// expired). An order the store found open but not traded through stays, refreshed from the
// store's row. A transient error keeps it, so the next sample through the limit retries.
// Whatever the outcome the pending mark is cleared — an order left pending would never be
// evaluated again.
func (m *Matcher) fill(ctx context.Context, t trigger) {
	fillCtx, cancel := context.WithTimeout(ctx, fillTimeout)
	res, err := m.store.FillOrder(fillCtx, t.orderID, t.sample, m.fees)
	cancel()

	switch {
	case err == nil && res.Fill != nil:
		m.fills.Add(1)
		m.failures.Reset(throttleFill)
		// Debug, not info: the summary counts fills, and a busy minute would otherwise
		// produce a line per order.
		m.logger.Debug("paper order filled",
			slog.String("order_id", t.orderID.String()),
			slog.String("symbol", t.symbol),
			slog.String("price", res.Fill.Price.String()),
			slog.Int64("sample_event_time", t.sample.EventTime),
		)
		m.settle(t, outcome{remove: true, expired: res.Expired})

	case err == nil:
		// Filled, cancelled or expired elsewhere between the index read and the account lock,
		// or still open but not traded through by the store's re-check.
		m.races.Add(1)
		m.failures.Reset(throttleFill)
		m.settle(t, stillOpen(res.Order, res.Expired))

	case errors.Is(err, store.ErrPaperOrderNotFound):
		m.notFound.Add(1)
		m.settle(t, outcome{remove: true})

	default:
		m.settle(t, outcome{})
		m.storeFailed(ctx, t, err, "paper fill failed",
			"the order stays open and is retried on the next price through its limit")
	}
}

// trigger attempts one stop order the matcher saw trigger and settles its index entry and
// pending mark. Besides the fill outcomes it has a third: converted, where the stop triggered
// and now rests as a limit, so it stays indexed as a working order.
func (m *Matcher) trigger(ctx context.Context, t trigger) {
	triggerCtx, cancel := context.WithTimeout(ctx, fillTimeout)
	res, err := m.store.TriggerOrder(triggerCtx, t.orderID, t.sample, t.trailing, m.fees)
	cancel()

	if err == nil && res.Triggered {
		m.stopTriggers.Add(1)
		m.logger.Debug("paper stop order triggered",
			slog.String("order_id", t.orderID.String()),
			slog.String("symbol", t.symbol),
			slog.String("sample_price", t.sample.Price.String()),
			slog.Int64("sample_event_time", t.sample.EventTime),
			slog.Bool("filled", res.Fill != nil),
		)
	}
	switch {
	case err == nil && res.Fill != nil:
		m.fills.Add(1)
		m.failures.Reset(throttleFill)
		m.settle(t, outcome{remove: true, expired: res.Expired})

	case err == nil:
		if !res.Triggered {
			m.races.Add(1)
		}
		m.failures.Reset(throttleFill)
		m.settle(t, stillOpen(res.Order, res.Expired))

	case errors.Is(err, store.ErrPaperOrderNotFound):
		m.notFound.Add(1)
		m.settle(t, outcome{remove: true})

	default:
		m.settle(t, outcome{})
		m.storeFailed(ctx, t, err, "paper stop trigger failed",
			"the order stays open and untriggered, and is retried on the next price that meets its trigger")
	}
}

// stillOpen is the outcome for a store call that filled nothing: re-index the order from the
// store's row while it is open, drop it otherwise.
func stillOpen(order store.PaperOrder, expired []store.PaperOrder) outcome {
	if order.Status != papertrade.StatusNew || order.ID == uuid.Nil {
		return outcome{remove: true, expired: expired}
	}
	ref := order.OpenRef()
	return outcome{replace: &ref, expired: expired}
}

// storeFailed reports a transient store failure, unless the matcher is shutting down (the
// cancelled transaction rolled back).
func (m *Matcher) storeFailed(ctx context.Context, t trigger, err error, msg, effect string) {
	if ctx.Err() != nil {
		return
	}
	m.fillErrors.Add(1)
	m.failures.Warn(m.logger, throttleFill, msg,
		slog.String("order_id", t.orderID.String()),
		slog.String("symbol", t.symbol),
		slog.String("error", err.Error()),
		slog.String("effect", effect),
	)
}

// settle applies an outcome to the index and clears the pending mark.
//
// A replacement only lands while the order is still indexed. If a bus message or the delisting
// hook removed it during the store call, re-adding it would resurrect a closed order until the
// next reload; if it is really still open, that reload brings it back.
func (m *Matcher) settle(t trigger, o outcome) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case o.remove:
		m.applyLocked(indexOp{remove: true, ref: store.OpenOrderRef{OrderID: t.orderID, Symbol: t.symbol}})
		delete(m.trailing, t.orderID)
	case o.replace != nil:
		if _, indexed := m.index[o.replace.Symbol][o.replace.OrderID]; indexed {
			m.applyLocked(indexOp{ref: *o.replace})
		}
		if o.replace.WorkingTime > 0 {
			delete(m.trailing, t.orderID)
		}
	}
	for _, leg := range o.expired {
		m.applyLocked(indexOp{remove: true, ref: store.OpenOrderRef{OrderID: leg.ID, Symbol: leg.Symbol}})
		delete(m.trailing, leg.ID)
	}
	m.expired.Add(int64(len(o.expired)))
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
	m.mergeTrailingLocked()
	return nil
}

// mergeTrailingLocked reconciles the trailing side map with a freshly loaded index. An entry
// whose order is no longer open, untriggered and trailing is dropped. For the rest, a stored
// checkpoint further from the market than the tracked extreme (written by an earlier process)
// replaces it, so tracking never regresses below what was durably observed. Orders with no
// entry yet get one from their checkpoint on their next sample. The caller holds m.mu.
func (m *Matcher) mergeTrailingLocked() {
	if len(m.trailing) == 0 {
		return
	}
	live := make(map[uuid.UUID]store.OpenOrderRef, len(m.trailing))
	for _, orders := range m.index {
		for id, ref := range orders {
			if _, tracked := m.trailing[id]; tracked {
				live[id] = ref
			}
		}
	}
	for id, e := range m.trailing {
		ref, ok := live[id]
		if !ok || ref.TrailingDelta <= 0 || ref.WorkingTime > 0 {
			delete(m.trailing, id)
			continue
		}
		if stored := checkpointOf(ref); trailingStopOf(ref).MoreExtreme(stored, e.state) {
			e.state = stored
		}
	}
}

// checkpointLoop writes moved trailing extremes to Postgres off the hot path, at most once per
// checkpointEvery per order. On shutdown it writes whatever is still unsaved, so a restart
// resumes from the newest extreme rather than one up to checkpointEvery old.
func (m *Matcher) checkpointLoop(ctx context.Context) {
	ticker := time.NewTicker(m.checkpointTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkpointTimeout)
			m.flushCheckpoints(flushCtx, true)
			cancel()
			return
		case <-ticker.C:
			m.flushCheckpoints(ctx, false)
		}
	}
}

// flushCheckpoints writes every dirty trailing entry due for a write (or every dirty entry,
// when all is set). The entries are copied out under the lock and written without it, so a
// slow database never stalls OnSamples. A failed write marks the entry dirty again; the store
// write is monotonic, so retrying an older state later cannot regress a newer one.
func (m *Matcher) flushCheckpoints(ctx context.Context, all bool) {
	type due struct {
		id uuid.UUID
		st papertrade.TrailingState
	}
	now := m.now()
	var batch []due
	m.mu.Lock()
	for id, e := range m.trailing {
		if !e.dirty || (!all && now.Sub(e.lastWrite) < m.checkpointEvery) {
			continue
		}
		batch = append(batch, due{id: id, st: e.state})
		e.dirty, e.lastWrite = false, now
	}
	m.mu.Unlock()

	for _, d := range batch {
		writeCtx, cancel := context.WithTimeout(ctx, checkpointTimeout)
		_, err := m.store.CheckpointTrailing(writeCtx, d.id, d.st)
		cancel()
		if err == nil {
			m.checkpoints.Add(1)
			m.failures.Reset(throttleCheckpoint)
			continue
		}
		m.mu.Lock()
		if e := m.trailing[d.id]; e != nil {
			e.dirty = true
		}
		m.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		m.checkpointErrors.Add(1)
		m.failures.Warn(m.logger, throttleCheckpoint, "writing a trailing stop checkpoint failed",
			slog.String("order_id", d.id.String()),
			slog.String("error", err.Error()),
			slog.String("effect", "tracking continues in memory; a restart before the next write resumes from an older extreme"),
		)
	}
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
	if errors.Is(err, errUnknownOrderType) {
		// An API newer than this worker announced a type the matcher cannot evaluate. Skipping
		// it is the safe reading: the order is not matched by this process, and the store still
		// re-checks anything this process does try to fill.
		m.busSkipped.Add(1)
		m.failures.Warn(m.logger, throttleUnknownType, "skipping a paper order of a type this worker does not know",
			slog.String("error", err.Error()),
			slog.String("effect", "the order is not matched until a worker that knows its type runs"),
		)
		return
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

// errUnknownOrderType marks an add message whose order type this worker does not know.
var errUnknownOrderType = errors.New("unknown order type")

// validateMessage rejects a message the index cannot use. An add without a side or a
// positive limit could never trigger, or worse, would trigger on everything; a stop without a
// trigger could never start working. An unknown type is reported as errUnknownOrderType, which
// the caller skips rather than counts as a malformed message.
func validateMessage(msg paperbus.Message) error {
	if msg.Order.OrderID == uuid.Nil {
		return errors.New("message has no order id")
	}
	if msg.Op == paperbus.OpRemove {
		return nil
	}
	ref := msg.Order
	typ := refType(ref)
	switch {
	case typ == papertrade.TypeLimit, typ == papertrade.TypeLimitMaker, typ.IsStop():
	default:
		return fmt.Errorf("add message has %w %q", errUnknownOrderType, ref.Type)
	}
	if ref.Symbol == "" {
		return errors.New("add message has no symbol")
	}
	if ref.Side != papertrade.SideBuy && ref.Side != papertrade.SideSell {
		return fmt.Errorf("add message has side %q", ref.Side)
	}
	if !ref.Price.IsPositive() {
		return errors.New("add message has no positive limit price")
	}
	if typ.IsStop() && !ref.StopPrice.IsPositive() && ref.TrailingDelta <= 0 {
		return fmt.Errorf("add message for a %s has neither a stop price nor a trailing delta", typ)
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
	indexSymbols, pending, trailing := len(m.index), len(m.pending), len(m.trailing)
	m.mu.Unlock()

	drops, fillErrors, checkpointErrors := m.drops.Swap(0), m.fillErrors.Swap(0), m.checkpointErrors.Swap(0)
	attrs := []any{
		slog.Int64("interval_ms", m.now().Sub(intervalStart).Milliseconds()),
		slog.Int64("samples_received", m.samplesReceived.Swap(0)),
		slog.Int64("orders_evaluated", m.ordersEvaluated.Swap(0)),
		slog.Int64("triggers", m.triggers.Swap(0)),
		slog.Int64("dropped_triggers", drops),
		slog.Int64("fills", m.fills.Swap(0)),
		slog.Int64("stop_triggers", m.stopTriggers.Swap(0)),
		slog.Int64("expired", m.expired.Swap(0)),
		slog.Int64("races", m.races.Swap(0)),
		slog.Int64("not_found", m.notFound.Swap(0)),
		slog.Int64("fill_errors", fillErrors),
		slog.Int64("reloads", m.reloads.Swap(0)),
		slog.Int64("reload_errors", m.reloadErrors.Swap(0)),
		slog.Int64("bus_messages", m.busMessages.Swap(0)),
		slog.Int64("bus_errors", m.busErrors.Swap(0)),
		slog.Int64("bus_skipped", m.busSkipped.Swap(0)),
		slog.Int64("checkpoints", m.checkpoints.Swap(0)),
		slog.Int64("checkpoint_errors", checkpointErrors),
		slog.Int("index_orders", indexOrders),
		slog.Int("index_symbols", indexSymbols),
		slog.Int("pending", pending),
		slog.Int("trailing", trailing),
		slog.Int("queue_depth", len(m.queue)),
	}

	// Dropped triggers, failed fills and failed checkpoints are handled — all retry — but they
	// mean fills or tracking are running late, so the line is a warning when any happened.
	if drops > 0 || fillErrors > 0 || checkpointErrors > 0 {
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
