package papermatch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

func dec(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

var testFees = papertrade.FeeSchedule{Maker: dec("0.001"), Taker: dec("0.001"), SlippageBps: 5}

func ref(symbol string, side papertrade.Side, limit string, acceptedPriceTime int64) store.OpenOrderRef {
	return store.OpenOrderRef{
		OrderID:           uuid.New(),
		AccountID:         uuid.New(),
		Symbol:            symbol,
		Side:              side,
		Price:             dec(limit),
		Quantity:          dec("1"),
		AcceptedPriceTime: acceptedPriceTime,
	}
}

func px(symbol, price string, eventTime int64) binance.PriceSample {
	return binance.PriceSample{Symbol: symbol, Price: dec(price), EventTime: eventTime}
}

// fakeOrderStore records every call. Each behaviour is a function so a test sets only what
// it exercises.
type fakeOrderStore struct {
	mu          sync.Mutex
	open        []store.OpenOrderRef
	listErr     error
	listGate    chan struct{} // when set, ListOpenOrders waits on it (or the context)
	forSymbols  []store.OpenOrderRef
	fillFn      func(id uuid.UUID) (store.FillResult, error)
	triggerFn   func(id uuid.UUID, tracked *papertrade.TrailingState) (store.TriggerResult, error)
	checkFn     func(id uuid.UUID, st papertrade.TrailingState) error
	triggers    []triggerCall
	checkpoints []checkpointCall
	cancelFn    func(id uuid.UUID) (bool, error)
	fillCalls   []uuid.UUID
	fillSamples []papertrade.PriceSample
	fillFees    []papertrade.FeeSchedule
	cancelCalls []string // "id:reason"
	symbolCalls [][]string
	filled      chan uuid.UUID
}

func (f *fakeOrderStore) ListOpenOrders(ctx context.Context) ([]store.OpenOrderRef, error) {
	if f.listGate != nil {
		select {
		case <-f.listGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.OpenOrderRef(nil), f.open...), f.listErr
}

func (f *fakeOrderStore) ListOpenOrdersForSymbols(_ context.Context, symbols []string) ([]store.OpenOrderRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.symbolCalls = append(f.symbolCalls, symbols)
	return f.forSymbols, nil
}

type triggerCall struct {
	id      uuid.UUID
	sample  papertrade.PriceSample
	tracked *papertrade.TrailingState
}

type checkpointCall struct {
	id uuid.UUID
	st papertrade.TrailingState
}

func (f *fakeOrderStore) TriggerOrder(
	_ context.Context, id uuid.UUID, sample papertrade.PriceSample, tracked *papertrade.TrailingState, _ papertrade.FeeSchedule,
) (store.TriggerResult, error) {
	f.mu.Lock()
	f.triggers = append(f.triggers, triggerCall{id: id, sample: sample, tracked: tracked})
	fn := f.triggerFn
	f.mu.Unlock()
	if fn == nil {
		return store.TriggerResult{}, errors.New("unexpected TriggerOrder")
	}
	return fn(id, tracked)
}

func (f *fakeOrderStore) CheckpointTrailing(_ context.Context, id uuid.UUID, st papertrade.TrailingState) (bool, error) {
	f.mu.Lock()
	f.checkpoints = append(f.checkpoints, checkpointCall{id: id, st: st})
	fn := f.checkFn
	f.mu.Unlock()
	if fn != nil {
		if err := fn(id, st); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (f *fakeOrderStore) checkpointCalls() []checkpointCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]checkpointCall(nil), f.checkpoints...)
}

func (f *fakeOrderStore) FillOrder(
	_ context.Context, id uuid.UUID, sample papertrade.PriceSample, fees papertrade.FeeSchedule,
) (store.FillResult, error) {
	f.mu.Lock()
	f.fillCalls = append(f.fillCalls, id)
	f.fillSamples = append(f.fillSamples, sample)
	f.fillFees = append(f.fillFees, fees)
	fn := f.fillFn
	f.mu.Unlock()
	defer func() {
		if f.filled != nil {
			f.filled <- id
		}
	}()
	if fn == nil {
		return store.FillResult{Order: store.PaperOrder{ID: id}, Fill: &store.PaperFill{Price: sample.Price}}, nil
	}
	return fn(id)
}

func (f *fakeOrderStore) CancelOrderSystem(_ context.Context, id uuid.UUID, reason string) (store.PaperOrder, bool, error) {
	f.mu.Lock()
	f.cancelCalls = append(f.cancelCalls, id.String()+":"+reason)
	fn := f.cancelFn
	f.mu.Unlock()
	if fn == nil {
		return store.PaperOrder{ID: id}, true, nil
	}
	ok, err := fn(id)
	return store.PaperOrder{ID: id}, ok, err
}

// fakeBus hands out subscriptions in order; an entry with err set fails that attempt.
type fakeBus struct {
	mu       sync.Mutex
	attempts []fakeAttempt
	calls    int
}

type fakeAttempt struct {
	sub *fakeSub
	err error
}

func (b *fakeBus) Subscribe(ctx context.Context) (Subscription, error) {
	b.mu.Lock()
	if b.calls >= len(b.attempts) {
		b.mu.Unlock()
		<-ctx.Done() // No more scripted attempts: behave like a hung dial.
		return nil, ctx.Err()
	}
	a := b.attempts[b.calls]
	b.calls++
	b.mu.Unlock()
	if a.err != nil {
		return nil, a.err
	}
	return a.sub, nil
}

func (b *fakeBus) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

type fakeSub struct {
	ch        chan *redis.Message
	closeOnce sync.Once
	closed    chan struct{}
}

func newFakeSub() *fakeSub {
	return &fakeSub{ch: make(chan *redis.Message, 16), closed: make(chan struct{})}
}

func (s *fakeSub) Messages() <-chan *redis.Message { return s.ch }
func (s *fakeSub) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func (s *fakeSub) publish(t *testing.T, msg paperbus.Message) {
	t.Helper()
	payload, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s.ch <- &redis.Message{Channel: paperbus.ChannelName, Payload: string(payload)}
}

func newTestMatcher(t *testing.T, st *fakeOrderStore, opts MatcherOptions) *Matcher {
	t.Helper()
	opts.Store = st
	if opts.Bus == nil {
		opts.Bus = &fakeBus{}
	}
	opts.Fees = testFees
	opts.Logger = quietLogger()
	m, err := NewMatcher(opts)
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}
	return m
}

func (m *Matcher) add(refs ...store.OpenOrderRef) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range refs {
		m.applyLocked(indexOp{ref: r})
	}
}

func (m *Matcher) indexed(id uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, orders := range m.index {
		if _, ok := orders[id]; ok {
			return true
		}
	}
	return false
}

func (m *Matcher) isPending(id uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.pending[id]
	return ok
}

func (m *Matcher) indexSize() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, orders := range m.index {
		n += len(orders)
	}
	return n
}

func drain(m *Matcher) []trigger {
	var out []trigger
	for {
		select {
		case t := <-m.queue:
			out = append(out, t)
		default:
			return out
		}
	}
}

func TestNewMatcherRejectsInvalidFees(t *testing.T) {
	_, err := NewMatcher(MatcherOptions{
		Store: &fakeOrderStore{}, Bus: &fakeBus{},
		Fees: papertrade.FeeSchedule{Maker: dec("-0.001"), Taker: dec("0.001")},
	})
	if err == nil {
		t.Fatal("NewMatcher accepted a negative maker fee")
	}
}

func TestOnSamplesTriggersOnlyOnTradeThroughWithNewerSamples(t *testing.T) {
	tests := []struct {
		name   string
		side   papertrade.Side
		sample binance.PriceSample
		want   bool
	}{
		{"buy trade-through", papertrade.SideBuy, px("BTCUSDT", "49.99", 2000), true},
		{"buy touch", papertrade.SideBuy, px("BTCUSDT", "50", 2000), false},
		{"buy above", papertrade.SideBuy, px("BTCUSDT", "51", 2000), false},
		{"buy same event time as acceptance", papertrade.SideBuy, px("BTCUSDT", "49", 1000), false},
		{"buy older than acceptance", papertrade.SideBuy, px("BTCUSDT", "49", 999), false},
		{"sell trade-through", papertrade.SideSell, px("BTCUSDT", "50.01", 2000), true},
		{"sell touch", papertrade.SideSell, px("BTCUSDT", "50", 2000), false},
		{"sell older than acceptance", papertrade.SideSell, px("BTCUSDT", "60", 500), false},
		{"other symbol", papertrade.SideBuy, px("ETHUSDT", "1", 2000), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
			order := ref("BTCUSDT", tt.side, "50", 1000)
			m.add(order)

			m.OnSamples(t.Context(), []binance.PriceSample{tt.sample})

			queued := drain(m)
			if got := len(queued) == 1; got != tt.want {
				t.Fatalf("triggered = %v, want %v (queued %d)", got, tt.want, len(queued))
			}
			if !tt.want {
				if m.isPending(order.OrderID) {
					t.Fatal("an untriggered order was marked pending")
				}
				return
			}
			got := queued[0]
			if got.orderID != order.OrderID || got.symbol != "BTCUSDT" {
				t.Fatalf("queued %+v, want order %s", got, order.OrderID)
			}
			if !got.sample.Price.Equal(tt.sample.Price) || got.sample.EventTime != tt.sample.EventTime {
				t.Fatalf("queued sample %+v, want %+v", got.sample, tt.sample)
			}
			if !m.isPending(order.OrderID) {
				t.Fatal("a queued order is not pending")
			}
		})
	}
}

func TestOnSamplesPendingPreventsDoubleEnqueue(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	order := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	m.add(order)

	// The same symbol twice in one batch, then again in the next batch.
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "49", 2000), px("BTCUSDT", "48", 2001)})
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "47", 3000)})

	if got := len(drain(m)); got != 1 {
		t.Fatalf("queued %d triggers for one order, want 1", got)
	}

	// Once the attempt settles without removing the order, the next sample may queue it again.
	m.settle(trigger{orderID: order.OrderID, symbol: "BTCUSDT"}, outcome{})
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "47", 4000)})
	if got := len(drain(m)); got != 1 {
		t.Fatalf("after settling, queued %d, want 1", got)
	}
}

func TestOnSamplesFullQueueDropsAndRetriesLater(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{QueueSize: 1})
	a := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	b := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	m.add(a, b)

	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "49", 2000)})

	if got := m.drops.Load(); got != 1 {
		t.Fatalf("drops = %d, want 1", got)
	}
	queued := drain(m)
	if len(queued) != 1 {
		t.Fatalf("queued %d, want 1", len(queued))
	}
	inFlight := queued[0].orderID
	dropped := a.OrderID
	if inFlight == a.OrderID {
		dropped = b.OrderID
	}
	if m.isPending(dropped) {
		t.Fatal("a dropped trigger stayed pending, so it would never be retried")
	}
	if !m.indexed(dropped) {
		t.Fatal("a dropped trigger left the index")
	}

	// The first order is still in flight (pending); the next sample retries the dropped one.
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "49", 3000)})
	retried := drain(m)
	if len(retried) != 1 || retried[0].orderID != dropped {
		t.Fatalf("retry queued %+v, want only the dropped order %s", retried, dropped)
	}
}

func TestOnSamplesNeverBlocksOnAFullQueue(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{QueueSize: 1})
	refs := make([]store.OpenOrderRef, 2000)
	for i := range refs {
		refs[i] = ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	}
	m.add(refs...)
	m.queue <- trigger{} // Full before the batch arrives; nothing drains it.

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "49", 2000)})
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("OnSamples blocked on a full queue")
	}
	if got := m.drops.Load(); got != int64(len(refs)) {
		t.Fatalf("drops = %d, want %d", got, len(refs))
	}
	m.mu.Lock()
	pending := len(m.pending)
	m.mu.Unlock()
	if pending != 0 {
		t.Fatalf("%d orders left pending after every trigger was dropped", pending)
	}
}

func TestBusMessagesUpdateTheIndex(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	order := ref("BTCUSDT", papertrade.SideSell, "50", 1000)
	payload := func(msg paperbus.Message) string {
		b, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	m.handleMessage(payload(paperbus.Message{Op: paperbus.OpAdd, Order: order}))
	if !m.indexed(order.OrderID) {
		t.Fatal("OpAdd did not index the order")
	}
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "51", 2000)})
	if got := len(drain(m)); got != 1 {
		t.Fatalf("an order added over the bus did not trigger (queued %d)", got)
	}
	m.settle(trigger{orderID: order.OrderID, symbol: "BTCUSDT"}, outcome{})

	m.handleMessage(payload(paperbus.Message{
		Op: paperbus.OpRemove, Order: store.OpenOrderRef{OrderID: order.OrderID, Symbol: "BTCUSDT"},
	}))
	if m.indexed(order.OrderID) {
		t.Fatal("OpRemove left the order indexed")
	}

	// A remove whose symbol is wrong still finds the order.
	m.handleMessage(payload(paperbus.Message{Op: paperbus.OpAdd, Order: order}))
	m.handleMessage(payload(paperbus.Message{
		Op: paperbus.OpRemove, Order: store.OpenOrderRef{OrderID: order.OrderID, Symbol: "WRONGUSDT"},
	}))
	if m.indexed(order.OrderID) || m.indexSize() != 0 {
		t.Fatal("a remove with a mismatched symbol left the order indexed")
	}

	// Malformed messages change nothing.
	unpriced := ref("BTCUSDT", papertrade.SideBuy, "0", 1000)
	for _, bad := range []string{
		"not json",
		`{"op":"upsert","order":{}}`,
		payload(paperbus.Message{Op: paperbus.OpAdd, Order: unpriced}),
		payload(paperbus.Message{Op: paperbus.OpAdd, Order: store.OpenOrderRef{Symbol: "BTCUSDT"}}),
	} {
		m.handleMessage(bad)
	}
	if got := m.indexSize(); got != 0 {
		t.Fatalf("malformed messages indexed %d orders", got)
	}
	if got := m.busErrors.Load(); got != 4 {
		t.Fatalf("busErrors = %d, want 4", got)
	}
}

func TestReloadReplacesTheIndexAndKeepsPending(t *testing.T) {
	st := &fakeOrderStore{}
	m := newTestMatcher(t, st, MatcherOptions{})
	stale := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	m.add(stale)
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "49", 2000)})
	drain(m) // stale is now in flight.

	fresh := ref("ETHUSDT", papertrade.SideSell, "10", 1000)
	st.open = []store.OpenOrderRef{fresh}
	if err := m.reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}

	if m.indexed(stale.OrderID) || !m.indexed(fresh.OrderID) || m.indexSize() != 1 {
		t.Fatal("reload did not replace the index with the stored open orders")
	}
	if !m.isPending(stale.OrderID) {
		t.Fatal("reload forgot an in-flight attempt")
	}

	// A failed reload keeps the current index.
	st.listErr = errors.New("db down")
	if err := m.reload(t.Context()); err == nil {
		t.Fatal("reload swallowed the store error")
	}
	if !m.indexed(fresh.OrderID) {
		t.Fatal("a failed reload emptied the index")
	}
}

func TestReloadReplaysChangesMadeDuringTheRead(t *testing.T) {
	gate := make(chan struct{})
	filled := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	st := &fakeOrderStore{listGate: gate, open: []store.OpenOrderRef{filled}}
	m := newTestMatcher(t, st, MatcherOptions{})

	done := make(chan error, 1)
	go func() { done <- m.reload(t.Context()) }()

	// Wait until the reload is reading, then change the index under it.
	deadline := time.Now().Add(2 * time.Second)
	for {
		m.mu.Lock()
		reloading := m.reloading
		m.mu.Unlock()
		if reloading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reload never started")
		}
		time.Sleep(time.Millisecond)
	}
	announced := ref("ETHUSDT", papertrade.SideSell, "10", 1000)
	m.add(announced)
	m.settle(trigger{orderID: filled.OrderID, symbol: "BTCUSDT"}, outcome{remove: true})
	close(gate)

	if err := <-done; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !m.indexed(announced.OrderID) {
		t.Fatal("an order announced during the reload was lost")
	}
	if m.indexed(filled.OrderID) {
		t.Fatal("an order removed during the reload was resurrected by the stale read")
	}
}

func TestFillOutcomes(t *testing.T) {
	order := store.PaperOrder{Status: papertrade.StatusCanceled}
	tests := []struct {
		name        string
		fill        func(uuid.UUID) (store.FillResult, error)
		wantIndexed bool
		counter     func(*Matcher) int64
	}{
		{
			name: "filled",
			fill: func(uuid.UUID) (store.FillResult, error) {
				return store.FillResult{Order: order, Fill: &store.PaperFill{}}, nil
			},
			counter: func(m *Matcher) int64 { return m.fills.Load() },
		},
		{
			name:    "no longer open",
			fill:    func(uuid.UUID) (store.FillResult, error) { return store.FillResult{Order: order}, nil },
			counter: func(m *Matcher) int64 { return m.races.Load() },
		},
		{
			name: "not found",
			fill: func(uuid.UUID) (store.FillResult, error) {
				return store.FillResult{}, store.ErrPaperOrderNotFound
			},
			counter: func(m *Matcher) int64 { return m.notFound.Load() },
		},
		{
			name: "transient error",
			fill: func(uuid.UUID) (store.FillResult, error) {
				return store.FillResult{}, errors.New("connection reset")
			},
			wantIndexed: true,
			counter:     func(m *Matcher) int64 { return m.fillErrors.Load() },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeOrderStore{fillFn: tt.fill}
			m := newTestMatcher(t, st, MatcherOptions{})
			o := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
			m.add(o)
			m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "49", 2000)})
			queued := drain(m)
			if len(queued) != 1 {
				t.Fatalf("queued %d, want 1", len(queued))
			}

			m.fill(t.Context(), queued[0])

			if len(st.fillCalls) != 1 || st.fillCalls[0] != o.OrderID {
				t.Fatalf("FillOrder calls %v, want [%s]", st.fillCalls, o.OrderID)
			}
			if st.fillSamples[0].EventTime != 2000 || !st.fillSamples[0].Price.Equal(dec("49")) {
				t.Fatalf("FillOrder sample %+v, want 49 @ 2000", st.fillSamples[0])
			}
			if !st.fillFees[0].Maker.Equal(testFees.Maker) || st.fillFees[0].SlippageBps != testFees.SlippageBps {
				t.Fatalf("FillOrder fees %+v, want %+v", st.fillFees[0], testFees)
			}
			if got := m.indexed(o.OrderID); got != tt.wantIndexed {
				t.Fatalf("indexed after fill = %v, want %v", got, tt.wantIndexed)
			}
			if m.isPending(o.OrderID) {
				t.Fatal("the order stayed pending after its attempt settled")
			}
			if got := tt.counter(m); got != 1 {
				t.Fatalf("outcome counter = %d, want 1", got)
			}

			// Only a kept order is retried by the next sample.
			m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "48", 3000)})
			if got := len(drain(m)) == 1; got != tt.wantIndexed {
				t.Fatalf("retried = %v, want %v", got, tt.wantIndexed)
			}
		})
	}
}

func TestDelistingCancelsAndRemoves(t *testing.T) {
	gone := ref("LUNAUSDT", papertrade.SideBuy, "1", 1000)
	notOpen := ref("LUNAUSDT", papertrade.SideSell, "2", 1000)
	failing := ref("LUNAUSDT", papertrade.SideSell, "3", 1000)
	kept := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	st := &fakeOrderStore{
		forSymbols: []store.OpenOrderRef{gone, notOpen, failing},
		cancelFn: func(id uuid.UUID) (bool, error) {
			switch id {
			case notOpen.OrderID:
				return false, nil
			case failing.OrderID:
				return false, errors.New("lock timeout")
			}
			return true, nil
		},
	}
	m := newTestMatcher(t, st, MatcherOptions{})
	m.add(gone, notOpen, failing, kept)

	m.OnUniverseRefreshed(t.Context(), []string{"BTCUSDT"}, []string{"LUNAUSDT"})

	// The hook drops the symbol at once, before any cancel runs.
	if m.indexed(gone.OrderID) || m.indexed(notOpen.OrderID) || m.indexed(failing.OrderID) {
		t.Fatal("the hook left retired-symbol orders indexed")
	}
	if !m.indexed(kept.OrderID) {
		t.Fatal("the hook removed an order on an eligible symbol")
	}
	if len(st.cancelCalls) != 0 {
		t.Fatal("the hook cancelled on the caller's goroutine")
	}

	<-m.delistNow
	m.delist(t.Context())

	if len(st.symbolCalls) != 1 || len(st.symbolCalls[0]) != 1 || st.symbolCalls[0][0] != "LUNAUSDT" {
		t.Fatalf("ListOpenOrdersForSymbols calls %v, want [[LUNAUSDT]]", st.symbolCalls)
	}
	want := map[string]bool{
		gone.OrderID.String() + ":SYMBOL_UNAVAILABLE":    true,
		notOpen.OrderID.String() + ":SYMBOL_UNAVAILABLE": true,
		failing.OrderID.String() + ":SYMBOL_UNAVAILABLE": true,
	}
	if len(st.cancelCalls) != len(want) {
		t.Fatalf("cancel calls %v, want %d", st.cancelCalls, len(want))
	}
	for _, c := range st.cancelCalls {
		if !want[c] {
			t.Fatalf("unexpected cancel call %q", c)
		}
	}
	if !m.indexed(kept.OrderID) || m.indexSize() != 1 {
		t.Fatal("delisting touched an order on an eligible symbol")
	}

	// Nothing more retired: the next run does no work.
	m.delist(t.Context())
	if len(st.symbolCalls) != 1 {
		t.Fatal("a delisting run with no new symbols queried the store")
	}
}

func TestOnUniverseRefreshedWithoutRetiredSymbolsDoesNothing(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	m.OnUniverseRefreshed(t.Context(), []string{"BTCUSDT"}, nil)
	select {
	case <-m.delistNow:
		t.Fatal("signalled a delisting with nothing retired")
	default:
	}
}

func TestRunEndToEnd(t *testing.T) {
	sub := newFakeSub()
	bus := &fakeBus{attempts: []fakeAttempt{{err: errors.New("redis down")}, {sub: sub}}}
	st := &fakeOrderStore{filled: make(chan uuid.UUID, 4)}
	m := newTestMatcher(t, st, MatcherOptions{
		Bus: bus, SubscribeBackoff: time.Millisecond, ReloadInterval: time.Hour,
	})

	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		m.Run(ctx)
	}()

	// The start-up load and the reload the subscribe asks for both replace the index with
	// the store's (empty) view; wait for them so they cannot erase the bus add below.
	waitFor(t, "the start-up reloads", func() bool { return m.reloads.Load() == 2 })
	order := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	sub.publish(t, paperbus.Message{Op: paperbus.OpAdd, Order: order})
	waitFor(t, "the bus add", func() bool { return m.indexed(order.OrderID) })

	m.OnSamples(ctx, []binance.PriceSample{px("BTCUSDT", "49", 2000)})
	select {
	case id := <-st.filled:
		if id != order.OrderID {
			t.Fatalf("filled %s, want %s", id, order.OrderID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the consumer never filled the triggered order")
	}
	waitFor(t, "the filled order to leave the index", func() bool { return !m.indexed(order.OrderID) })
	if got := bus.callCount(); got != 2 {
		t.Fatalf("subscribe attempts = %d, want 2 (one failure, one retry)", got)
	}

	cancel()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	select {
	case <-sub.closed:
	default:
		t.Fatal("Run returned without closing its subscription")
	}
}

func TestRunResubscribesWhenTheSubscriptionCloses(t *testing.T) {
	first, second := newFakeSub(), newFakeSub()
	bus := &fakeBus{attempts: []fakeAttempt{{sub: first}, {sub: second}}}
	st := &fakeOrderStore{}
	m := newTestMatcher(t, st, MatcherOptions{
		Bus: bus, SubscribeBackoff: time.Millisecond, ReloadInterval: time.Hour,
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		m.Run(ctx)
	}()

	waitFor(t, "the first subscribe and its reload", func() bool {
		return bus.callCount() == 1 && m.reloads.Load() == 2
	})
	close(first.ch)
	// Every successful subscribe asks for a reload, since messages may have been missed.
	waitFor(t, "the resubscribe and its reload", func() bool {
		return bus.callCount() == 2 && m.reloads.Load() == 3
	})

	order := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	second.publish(t, paperbus.Message{Op: paperbus.OpAdd, Order: order})
	waitFor(t, "a message on the new subscription", func() bool { return m.indexed(order.OrderID) })

	cancel()
	<-runDone
}

func TestRunStopsWhileEveryDependencyIsHung(t *testing.T) {
	// The store's read and the bus's dial both block until the context ends.
	st := &fakeOrderStore{listGate: make(chan struct{})}
	m := newTestMatcher(t, st, MatcherOptions{Bus: &fakeBus{}})

	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		m.Run(ctx)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-runDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Run leaked a goroutine: it did not return after cancel")
	}
}

func TestReportResetsCounters(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	m.add(ref("BTCUSDT", papertrade.SideBuy, "50", 1000))
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "49", 2000), px("ETHUSDT", "1", 2000)})

	m.report(time.Now())

	if m.samplesReceived.Load() != 0 || m.triggers.Load() != 0 || m.ordersEvaluated.Load() != 0 {
		t.Fatal("report did not reset the interval counters")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
