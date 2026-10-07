// Package paperfuturesmatch is the worker's paper futures engine room: it fills resting limit
// orders, triggers stop orders, liquidates positions and settles funding from the futures
// feed, and runs the futures equity and prune jobs.
//
// It mirrors papermatch's discipline. Open orders and positions live in an in-memory index, fed
// by the paperbus futures channel and fully reloaded from Postgres every minute, so a price
// sample never costs a database read. The feed goroutine only evaluates and enqueues; one
// consumer goroutine performs every store call, in order. And the index is a hint: every fill,
// trigger, liquidation and settlement is re-checked by the store under the account locks, so a
// stale index can delay an action but never invent one.
package paperfuturesmatch

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Tuning.
const (
	defaultQueueSize       = 1024
	defaultReloadInterval  = time.Minute
	defaultSummaryInterval = time.Minute
	actionTimeout          = 10 * time.Second
	reloadTimeout          = 20 * time.Second

	// fundingRetryEvery and fundingRetryFor bound how long a settlement waits for Binance's
	// funding history to publish T before falling back to the stream's rate. The live capture
	// could not observe the publication delay; the summary logs fallbacks so this can be tuned.
	fundingRetryEvery = 10 * time.Second
	fundingRetryFor   = 3 * time.Minute
	// fundingCatchUpWindow is how far back the start-up catch-up looks for settlements missed
	// while the worker was down. Settlement is idempotent, so overlap costs nothing.
	fundingCatchUpWindow = 24 * time.Hour
	// fundingMatchWindow is how far after T a history entry may be stamped and still be T's.
	fundingMatchWindow = int64(60_000)
)

// Store is the part of store.PaperFuturesStore the matcher uses.
type Store interface {
	OpenOrderRefs(ctx context.Context) ([]store.FuturesOrderRef, error)
	OpenPositionRefs(ctx context.Context) ([]store.FuturesPositionRef, error)
	SymbolRules(ctx context.Context, symbol string) (store.FuturesSymbolRules, error)
	FillLimit(ctx context.Context, orderID uuid.UUID, sample paperfutures.PriceSample, fees paperfutures.FeeSchedule) (*store.FuturesOrderResult, error)
	TriggerStop(ctx context.Context, orderID uuid.UUID, working, last paperfutures.PriceSample, fees paperfutures.FeeSchedule) (*store.FuturesOrderResult, error)
	LiquidatePosition(ctx context.Context, positionID uuid.UUID, mark paperfutures.PriceSample) (*store.LiquidationResult, error)
	SettleFunding(ctx context.Context, symbol string, fundingTime int64, rate, mark decimal.Decimal) (store.FundingSettlement, error)
	CloseDelisted(ctx context.Context, marks map[string]paperfutures.PriceSample) (int, error)
	SymbolsWithOpenPositions(ctx context.Context) ([]string, error)
}

// FundingHistory reads realized funding, the part of binance.FuturesClient the matcher uses.
type FundingHistory interface {
	FetchFundingRates(ctx context.Context, symbol string, startMs, endMs int64) ([]binance.FundingRate, error)
}

// Subscriber opens a confirmed-live subscription to paperbus.FuturesChannelName.
type Subscriber interface {
	Subscribe(ctx context.Context) (Subscription, error)
}

// Subscription is one open subscription.
type Subscription interface {
	Messages() <-chan *redis.Message
	Close() error
}

// MatcherOptions configures a Matcher.
type MatcherOptions struct {
	Store   Store
	Bus     Subscriber
	History FundingHistory
	Fees    paperfutures.FeeSchedule
	// StaleAfter is how old a last price may be, relative to the mark that triggers a
	// MARK_PRICE stop, before the stop waits for a fresher one.
	StaleAfter time.Duration
	Logger     *slog.Logger
	Now        func() time.Time

	QueueSize       int
	ReloadInterval  time.Duration
	SummaryInterval time.Duration
	// FundingRetryEvery and FundingRetryFor override the history wait, for tests.
	FundingRetryEvery time.Duration
	FundingRetryFor   time.Duration
}

type jobKind int

const (
	jobFill jobKind = iota
	jobTrigger
	jobLiquidate
	jobFunding
	jobDelist
)

// job is one store action, queued by the feed goroutine (or the bus) and run by the consumer.
type job struct {
	kind    jobKind
	key     uuid.UUID // order or position id; dedupes in-flight jobs
	symbol  string
	sample  paperfutures.PriceSample // the fill or trigger or liquidation sample
	last    paperfutures.PriceSample // the last price a triggered stop fills from
	funding fundingJob
	delist  map[string]paperfutures.PriceSample
}

type fundingJob struct {
	time int64
	// rate and mark are the stream's view at T, used only when history never publishes.
	rate decimal.Decimal
	mark paperfutures.PriceSample
}

type fundingState struct {
	next int64
	rate decimal.NullDecimal
	// settledThrough is the newest funding time already queued, so a mark stream that keeps
	// announcing an old T after it passed does not queue it twice.
	settledThrough int64
}

// Matcher drives paper futures from the feed.
type Matcher struct {
	store   Store
	bus     Subscriber
	history FundingHistory
	fees    paperfutures.FeeSchedule
	stale   time.Duration
	logger  *slog.Logger
	now     func() time.Time

	reloadInterval  time.Duration
	summaryInterval time.Duration
	retryEvery      time.Duration
	retryFor        time.Duration

	queue    chan job
	failures *logging.Throttle
	reloadCh chan struct{}

	mu        sync.Mutex
	orders    map[string]map[uuid.UUID]store.FuturesOrderRef
	positions map[string]map[uuid.UUID]store.FuturesPositionRef
	brackets  map[string]paperfutures.Brackets
	lastPrice map[string]paperfutures.PriceSample
	lastMark  map[string]paperfutures.PriceSample
	funding   map[string]*fundingState
	inFlight  map[uuid.UUID]struct{}

	// Counters for the summary line.
	fills, triggers, expired, liquidations, fundingSettled, fundingFallbacks, delisted, dropped, unknownOps atomic.Int64
	forgiven                                                                                                decimalCounter
}

// NewMatcher validates the options and builds the matcher.
func NewMatcher(opts MatcherOptions) (*Matcher, error) {
	if opts.Store == nil || opts.Bus == nil || opts.History == nil {
		return nil, errors.New("paperfuturesmatch: store, bus and history are required")
	}
	if err := opts.Fees.Validate(); err != nil {
		return nil, err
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
	if opts.FundingRetryEvery <= 0 {
		opts.FundingRetryEvery = fundingRetryEvery
	}
	if opts.FundingRetryFor <= 0 {
		opts.FundingRetryFor = fundingRetryFor
	}
	if opts.StaleAfter <= 0 {
		opts.StaleAfter = 10 * time.Second
	}
	return &Matcher{
		store: opts.Store, bus: opts.Bus, history: opts.History, fees: opts.Fees, stale: opts.StaleAfter,
		logger: opts.Logger, now: opts.Now,
		reloadInterval: opts.ReloadInterval, summaryInterval: opts.SummaryInterval,
		retryEvery: opts.FundingRetryEvery, retryFor: opts.FundingRetryFor,
		queue:     make(chan job, opts.QueueSize),
		failures:  logging.NewThrottle(0),
		reloadCh:  make(chan struct{}, 1),
		orders:    map[string]map[uuid.UUID]store.FuturesOrderRef{},
		positions: map[string]map[uuid.UUID]store.FuturesPositionRef{},
		brackets:  map[string]paperfutures.Brackets{},
		lastPrice: map[string]paperfutures.PriceSample{},
		lastMark:  map[string]paperfutures.PriceSample{},
		funding:   map[string]*fundingState{},
		inFlight:  map[uuid.UUID]struct{}{},
	}, nil
}

// OnFrame evaluates one feed frame. It runs on the feed's read goroutine, so it only reads the
// index and enqueues; it never touches the database.
func (m *Matcher) OnFrame(_ context.Context, frame binance.FuturesFrame) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, p := range frame.Prices {
		s := paperfutures.PriceSample{Price: p.Price, EventTime: p.EventTime}
		if prev, ok := m.lastPrice[p.Symbol]; !ok || prev.EventTime < s.EventTime {
			m.lastPrice[p.Symbol] = s
		}
		for id, ref := range m.orders[p.Symbol] {
			switch {
			case ref.Type == paperfutures.TypeLimit:
				if paperfutures.LimitTriggers(ref.Side, ref.Price, ref.AcceptedPriceTime, s) {
					m.enqueueLocked(job{kind: jobFill, key: id, symbol: p.Symbol, sample: s})
				}
			case ref.Type.IsStop() && ref.WorkingType != paperfutures.MarkPrice:
				if paperfutures.StopTriggers(ref.Type, ref.Side, ref.StopPrice, ref.AcceptedPriceTime, s) {
					m.enqueueLocked(job{kind: jobTrigger, key: id, symbol: p.Symbol, sample: s, last: s})
				}
			}
		}
	}

	for _, mk := range frame.Marks {
		s := paperfutures.PriceSample{Price: mk.MarkPrice, EventTime: mk.EventTime}
		if prev, ok := m.lastMark[mk.Symbol]; !ok || prev.EventTime < s.EventTime {
			m.lastMark[mk.Symbol] = s
		}
		for id, ref := range m.orders[mk.Symbol] {
			if !ref.Type.IsStop() || ref.WorkingType != paperfutures.MarkPrice {
				continue
			}
			if !paperfutures.StopTriggers(ref.Type, ref.Side, ref.StopPrice, ref.AcceptedPriceTime, s) {
				continue
			}
			last, ok := m.lastPrice[mk.Symbol]
			if !ok || time.Duration(s.EventTime-last.EventTime)*time.Millisecond > m.stale {
				continue // wait for a fresh last price to fill from
			}
			m.enqueueLocked(job{kind: jobTrigger, key: id, symbol: mk.Symbol, sample: s, last: last})
		}
		if b, ok := m.brackets[mk.Symbol]; ok {
			for id, ref := range m.positions[mk.Symbol] {
				if s.EventTime <= ref.OpenedTime {
					continue
				}
				pos := paperfutures.Position{Side: ref.Side, Quantity: ref.Quantity, EntryPrice: ref.EntryPrice, IsolatedMargin: ref.IsolatedMargin}
				if paperfutures.ShouldLiquidate(pos, s.Price, b) {
					m.enqueueLocked(job{kind: jobLiquidate, key: id, symbol: mk.Symbol, sample: s})
				}
			}
		}
		m.trackFundingLocked(mk, s)
	}
}

// trackFundingLocked notices when a symbol's announced funding time passes and queues its
// settlement once. Only symbols with open positions are worth settling.
func (m *Matcher) trackFundingLocked(mk binance.MarkSample, s paperfutures.PriceSample) {
	st := m.funding[mk.Symbol]
	if st == nil {
		st = &fundingState{}
		m.funding[mk.Symbol] = st
	}
	if st.next > 0 && s.EventTime >= st.next && st.next > st.settledThrough {
		if len(m.positions[mk.Symbol]) > 0 {
			rate := decimal.Zero
			if st.rate.Valid {
				rate = st.rate.Decimal
			}
			m.enqueueLocked(job{kind: jobFunding, symbol: mk.Symbol, funding: fundingJob{time: st.next, rate: rate, mark: s}})
		}
		st.settledThrough = st.next
	}
	if mk.NextFundingTime > 0 {
		st.next = mk.NextFundingTime
	}
	if mk.FundingRate.Valid {
		st.rate = mk.FundingRate
	}
}

// enqueueLocked queues a job without blocking. An order or position already queued is not
// queued again; a full queue drops the job, which the next sample or reload re-raises.
func (m *Matcher) enqueueLocked(j job) {
	if j.key != uuid.Nil {
		if _, busy := m.inFlight[j.key]; busy {
			return
		}
	}
	select {
	case m.queue <- j:
		if j.key != uuid.Nil {
			m.inFlight[j.key] = struct{}{}
		}
	default:
		m.dropped.Add(1)
	}
}

// OnRetired closes positions on symbols the universe retired, at the last mark this process
// saw for each. A symbol with no mark seen is reported and left open: settling at a guessed
// price would move money on a number nobody observed.
func (m *Matcher) OnRetired(_ context.Context, retired []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	marks := map[string]paperfutures.PriceSample{}
	for _, symbol := range retired {
		delete(m.orders, symbol)
		if mark, ok := m.lastMark[symbol]; ok {
			marks[symbol] = mark
		} else if len(m.positions[symbol]) > 0 {
			m.logger.Warn("a delisted futures symbol has positions but no mark to settle at",
				slog.String("symbol", symbol),
				slog.String("effect", "its positions stay open until settled by hand"))
		}
	}
	if len(marks) > 0 {
		m.enqueueLocked(job{kind: jobDelist, delist: marks})
	}
}

// Run drives the consumer, the bus, the reloads, the start-up funding catch-up and the summary
// until the context is cancelled.
func (m *Matcher) Run(ctx context.Context) {
	m.reloadLogged(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { m.consume(ctx) })
	wg.Go(func() { m.subscribeLoop(ctx) })
	wg.Go(func() { m.reloadLoop(ctx) })
	wg.Go(func() { m.summaryLoop(ctx) })
	wg.Go(func() { m.catchUpFunding(ctx) })
	wg.Wait()
}

func (m *Matcher) consume(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-m.queue:
			m.run(ctx, j)
			if j.key != uuid.Nil {
				m.mu.Lock()
				delete(m.inFlight, j.key)
				m.mu.Unlock()
			}
		}
	}
}

func (m *Matcher) run(ctx context.Context, j job) {
	switch j.kind {
	case jobFill, jobTrigger:
		actx, cancel := context.WithTimeout(ctx, actionTimeout)
		defer cancel()
		var (
			res *store.FuturesOrderResult
			err error
		)
		if j.kind == jobFill {
			res, err = m.store.FillLimit(actx, j.key, j.sample, m.fees)
		} else {
			res, err = m.store.TriggerStop(actx, j.key, j.sample, j.last, m.fees)
		}
		if err != nil {
			if errors.Is(err, store.ErrPaperOrderNotFound) {
				m.removeOrder(j.symbol, j.key)
				return
			}
			m.storeFailed(ctx, "futures order action failed", err)
			return
		}
		m.applyOrderResult(j.symbol, j.key, j.kind, res)

	case jobLiquidate:
		actx, cancel := context.WithTimeout(ctx, actionTimeout)
		defer cancel()
		res, err := m.store.LiquidatePosition(actx, j.key, j.sample)
		if err != nil {
			if errors.Is(err, store.ErrFuturesPositionNotFound) {
				m.removePosition(j.symbol, j.key)
				return
			}
			m.storeFailed(ctx, "futures liquidation failed", err)
			return
		}
		if res != nil {
			m.liquidations.Add(1)
			m.removePosition(j.symbol, j.key)
			for _, o := range res.Canceled {
				m.removeOrder(o.Symbol, o.ID)
			}
			m.logger.Info("futures position liquidated",
				slog.String("symbol", res.Position.Symbol),
				slog.String("position_id", res.Position.ID.String()),
				slog.String("mark", j.sample.Price.String()),
				slog.String("loss", res.Fill.RealizedPnL.String()))
		}

	case jobFunding:
		m.settleFunding(ctx, j.symbol, j.funding)

	case jobDelist:
		actx, cancel := context.WithTimeout(ctx, reloadTimeout)
		defer cancel()
		n, err := m.store.CloseDelisted(actx, j.delist)
		if err != nil {
			m.storeFailed(ctx, "closing delisted futures positions failed", err)
		}
		m.delisted.Add(int64(n))
		m.requestReload()
	}
}

// applyOrderResult keeps the index in step with what the store did.
func (m *Matcher) applyOrderResult(symbol string, orderID uuid.UUID, kind jobKind, res *store.FuturesOrderResult) {
	if res == nil {
		return // the sample no longer qualified, or the order closed meanwhile: keep it indexed
	}
	m.removeOrder(symbol, orderID)
	switch {
	case res.Expired:
		m.expired.Add(1)
	case kind == jobFill:
		m.fills.Add(1)
	default:
		m.triggers.Add(1)
	}
	if res.Position != nil {
		m.upsertPosition(res.Position.Ref(), res.Position.ClosedAt != nil)
	}
}

// settleFunding settles one funding time at the realized rate and mark from Binance's history,
// polling until it publishes; past the wait it falls back to the stream's view, logged.
func (m *Matcher) settleFunding(ctx context.Context, symbol string, f fundingJob) {
	rate, mark, fromHistory := f.rate, f.mark.Price, false
	deadline := m.now().Add(m.retryFor)
	for {
		hctx, cancel := context.WithTimeout(ctx, actionTimeout)
		entries, err := m.history.FetchFundingRates(hctx, symbol, f.time, f.time+fundingMatchWindow)
		cancel()
		if err == nil {
			if entry, ok := matchFunding(entries, f.time); ok {
				rate, fromHistory = entry.Rate, true
				if entry.MarkPrice.Valid {
					mark = entry.MarkPrice.Decimal
				}
				break
			}
		}
		if !m.now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.retryEvery):
		}
	}
	if !fromHistory {
		m.fundingFallbacks.Add(1)
		m.logger.Warn("funding history did not publish in time; settled at the stream's rate",
			slog.String("symbol", symbol), slog.Int64("funding_time", f.time),
			slog.String("rate", rate.String()), slog.Int64("waited_ms", m.retryFor.Milliseconds()))
	}
	m.settle(ctx, symbol, f.time, rate, mark)
}

func (m *Matcher) settle(ctx context.Context, symbol string, at int64, rate, mark decimal.Decimal) {
	if !mark.IsPositive() {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, reloadTimeout)
	defer cancel()
	stats, err := m.store.SettleFunding(sctx, symbol, at, rate, mark)
	if err != nil {
		m.storeFailed(ctx, "futures funding settlement failed", err)
		return
	}
	m.fundingSettled.Add(int64(stats.Settled))
	m.forgiven.add(stats.Forgiven)
	if stats.Forgiven.IsPositive() {
		m.logger.Warn("funding exceeded margin and balance; the rest was forgiven",
			slog.String("symbol", symbol), slog.Int64("funding_time", at), slog.String("forgiven", stats.Forgiven.String()))
	}
	if stats.Settled > 0 {
		m.requestReload() // margins changed
	}
}

// matchFunding finds the history entry for funding time t: stamped at t or a little after.
func matchFunding(entries []binance.FundingRate, t int64) (binance.FundingRate, bool) {
	for _, e := range entries {
		if e.FundingTime >= t && e.FundingTime < t+fundingMatchWindow {
			return e, true
		}
	}
	return binance.FundingRate{}, false
}

// catchUpFunding settles, once at start, every funding time in the last day for symbols with
// open positions: anything the worker missed while it was down. Settlement is idempotent, so
// times already settled are counted and skipped.
func (m *Matcher) catchUpFunding(ctx context.Context) {
	sctx, cancel := context.WithTimeout(ctx, reloadTimeout)
	symbols, err := m.store.SymbolsWithOpenPositions(sctx)
	cancel()
	if err != nil {
		m.storeFailed(ctx, "listing symbols for the funding catch-up failed", err)
		return
	}
	end := m.now().UnixMilli()
	start := end - fundingCatchUpWindow.Milliseconds()
	for _, symbol := range symbols {
		hctx, cancel := context.WithTimeout(ctx, actionTimeout)
		entries, err := m.history.FetchFundingRates(hctx, symbol, start, end)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			m.failures.Warn(m.logger, "futures_funding_catchup", "funding catch-up fetch failed",
				slog.String("symbol", symbol), slog.String("error", err.Error()))
			continue
		}
		for _, e := range entries {
			if e.MarkPrice.Valid {
				m.settle(ctx, symbol, e.FundingTime, e.Rate, e.MarkPrice.Decimal)
			}
		}
	}
}

func (m *Matcher) storeFailed(ctx context.Context, msg string, err error) {
	if ctx.Err() != nil {
		return
	}
	m.failures.Warn(m.logger, msg, msg, slog.String("error", err.Error()))
}

func (m *Matcher) removeOrder(symbol string, id uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.orders[symbol], id)
}

func (m *Matcher) removePosition(symbol string, id uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.positions[symbol], id)
}

// upsertPosition replaces a position's entry, or removes it when closed. Its symbol's brackets
// are loaded by the next reload if they are not known yet.
func (m *Matcher) upsertPosition(ref store.FuturesPositionRef, closed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if closed || !ref.Quantity.IsPositive() {
		delete(m.positions[ref.Symbol], ref.PositionID)
		return
	}
	if m.positions[ref.Symbol] == nil {
		m.positions[ref.Symbol] = map[uuid.UUID]store.FuturesPositionRef{}
	}
	m.positions[ref.Symbol][ref.PositionID] = ref
	if _, ok := m.brackets[ref.Symbol]; !ok {
		m.requestReloadLocked()
	}
}

func (m *Matcher) requestReload() {
	select {
	case m.reloadCh <- struct{}{}:
	default:
	}
}

func (m *Matcher) requestReloadLocked() { m.requestReload() }

func (m *Matcher) reloadLoop(ctx context.Context) {
	ticker := time.NewTicker(m.reloadInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-m.reloadCh:
		}
		m.reloadLogged(ctx)
	}
}

func (m *Matcher) reloadLogged(ctx context.Context) {
	if err := m.reload(ctx); err != nil && ctx.Err() == nil {
		m.failures.Warn(m.logger, "futures_reload", "futures matcher reload failed",
			slog.String("error", err.Error()), slog.String("effect", "the previous index stays in use"))
		return
	}
	m.failures.Reset("futures_reload")
}

// reload replaces the index from Postgres and loads brackets for every symbol with a position.
func (m *Matcher) reload(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, reloadTimeout)
	defer cancel()
	orders, err := m.store.OpenOrderRefs(ctx)
	if err != nil {
		return err
	}
	positions, err := m.store.OpenPositionRefs(ctx)
	if err != nil {
		return err
	}
	brackets := map[string]paperfutures.Brackets{}
	for _, p := range positions {
		if _, ok := brackets[p.Symbol]; ok {
			continue
		}
		rules, err := m.store.SymbolRules(ctx, p.Symbol)
		if err != nil {
			return err
		}
		brackets[p.Symbol] = rules.Brackets
	}

	nextOrders := map[string]map[uuid.UUID]store.FuturesOrderRef{}
	for _, o := range orders {
		if nextOrders[o.Symbol] == nil {
			nextOrders[o.Symbol] = map[uuid.UUID]store.FuturesOrderRef{}
		}
		nextOrders[o.Symbol][o.OrderID] = o
	}
	nextPositions := map[string]map[uuid.UUID]store.FuturesPositionRef{}
	for _, p := range positions {
		if nextPositions[p.Symbol] == nil {
			nextPositions[p.Symbol] = map[uuid.UUID]store.FuturesPositionRef{}
		}
		nextPositions[p.Symbol][p.PositionID] = p
	}

	m.mu.Lock()
	m.orders, m.positions, m.brackets = nextOrders, nextPositions, brackets
	m.mu.Unlock()
	return nil
}

// subscribeLoop keeps a bus subscription open, backing off while Redis is unreachable.
func (m *Matcher) subscribeLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		sub, err := m.bus.Subscribe(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			m.failures.Warn(m.logger, "futures_subscribe", "futures bus subscribe failed",
				slog.String("error", err.Error()), slog.Int64("retry_in_ms", backoff.Milliseconds()))
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		m.failures.Reset("futures_subscribe")
		// A message may have been lost while unsubscribed; a reload covers the gap.
		m.requestReload()
		m.readBus(ctx, sub)
		_ = sub.Close()
	}
}

func (m *Matcher) readBus(ctx context.Context, sub Subscription) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-sub.Messages():
			if !ok {
				return
			}
			m.handleMessage(msg.Payload)
		}
	}
}

func (m *Matcher) handleMessage(payload string) {
	msg, err := paperbus.DecodeFutures(payload)
	if err != nil {
		m.unknownOps.Add(1)
		return
	}
	switch msg.Op {
	case paperbus.FuturesOpAddOrder:
		o := *msg.Order
		m.mu.Lock()
		if m.orders[o.Symbol] == nil {
			m.orders[o.Symbol] = map[uuid.UUID]store.FuturesOrderRef{}
		}
		m.orders[o.Symbol][o.OrderID] = o
		m.mu.Unlock()
	case paperbus.FuturesOpRemoveOrder:
		m.removeOrder(msg.Order.Symbol, msg.Order.OrderID)
	case paperbus.FuturesOpPosition:
		m.upsertPosition(*msg.Position, false)
	}
}

func (m *Matcher) summaryLoop(ctx context.Context) {
	ticker := time.NewTicker(m.summaryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.report()
		}
	}
}

// report emits one summary line per interval, every quantity a JSON number.
func (m *Matcher) report() {
	m.mu.Lock()
	var orders, positions int
	for _, byID := range m.orders {
		orders += len(byID)
	}
	for _, byID := range m.positions {
		positions += len(byID)
	}
	m.mu.Unlock()
	forgiven, _ := m.forgiven.swap().Float64()
	m.logger.Info("futures matcher summary",
		slog.Int("open_orders", orders),
		slog.Int("open_positions", positions),
		slog.Int64("fills", m.fills.Swap(0)),
		slog.Int64("triggers", m.triggers.Swap(0)),
		slog.Int64("expired", m.expired.Swap(0)),
		slog.Int64("liquidations", m.liquidations.Swap(0)),
		slog.Int64("funding_settled", m.fundingSettled.Swap(0)),
		slog.Int64("funding_fallbacks", m.fundingFallbacks.Swap(0)),
		slog.Float64("funding_forgiven", forgiven),
		slog.Int64("delisted_closed", m.delisted.Swap(0)),
		slog.Int64("dropped_jobs", m.dropped.Swap(0)),
		slog.Int64("unknown_bus_messages", m.unknownOps.Swap(0)),
		slog.Int("queue_depth", len(m.queue)),
	)
}

// decimalCounter accumulates a decimal across goroutines for the summary.
type decimalCounter struct {
	mu  sync.Mutex
	sum decimal.Decimal
}

func (c *decimalCounter) add(d decimal.Decimal) {
	c.mu.Lock()
	c.sum = c.sum.Add(d)
	c.mu.Unlock()
}

func (c *decimalCounter) swap() decimal.Decimal {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.sum
	c.sum = decimal.Zero
	return out
}
