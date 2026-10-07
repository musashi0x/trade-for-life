package paperfuturesmatch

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
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

type call struct {
	kind          string
	id            uuid.UUID
	sample, last  paperfutures.PriceSample
	symbol        string
	at            int64
	rate, mark    decimal.Decimal
	delistedMarks map[string]paperfutures.PriceSample
}

type fakeStore struct {
	mu        sync.Mutex
	orders    []store.FuturesOrderRef
	positions []store.FuturesPositionRef
	brackets  paperfutures.Brackets
	calls     []call
	liquidate *store.LiquidationResult
}

func (f *fakeStore) record(c call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeStore) snapshot() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

func (f *fakeStore) OpenOrderRefs(context.Context) ([]store.FuturesOrderRef, error) {
	return f.orders, nil
}
func (f *fakeStore) OpenPositionRefs(context.Context) ([]store.FuturesPositionRef, error) {
	return f.positions, nil
}
func (f *fakeStore) SymbolRules(_ context.Context, symbol string) (store.FuturesSymbolRules, error) {
	return store.FuturesSymbolRules{Symbol: symbol, Brackets: f.brackets}, nil
}
func (f *fakeStore) FillLimit(_ context.Context, id uuid.UUID, s paperfutures.PriceSample, _ paperfutures.FeeSchedule) (*store.FuturesOrderResult, error) {
	f.record(call{kind: "fill", id: id, sample: s})
	return &store.FuturesOrderResult{Order: store.FuturesOrder{ID: id}}, nil
}
func (f *fakeStore) TriggerStop(_ context.Context, id uuid.UUID, working, last paperfutures.PriceSample, _ paperfutures.FeeSchedule) (*store.FuturesOrderResult, error) {
	f.record(call{kind: "trigger", id: id, sample: working, last: last})
	return &store.FuturesOrderResult{Order: store.FuturesOrder{ID: id}}, nil
}
func (f *fakeStore) LiquidatePosition(_ context.Context, id uuid.UUID, mark paperfutures.PriceSample) (*store.LiquidationResult, error) {
	f.record(call{kind: "liquidate", id: id, sample: mark})
	return f.liquidate, nil
}
func (f *fakeStore) SettleFunding(_ context.Context, symbol string, at int64, rate, mark decimal.Decimal) (store.FundingSettlement, error) {
	f.record(call{kind: "funding", symbol: symbol, at: at, rate: rate, mark: mark})
	return store.FundingSettlement{Settled: 1, Forgiven: decimal.Zero}, nil
}
func (f *fakeStore) CloseDelisted(_ context.Context, marks map[string]paperfutures.PriceSample) (int, error) {
	f.record(call{kind: "delist", delistedMarks: marks})
	return len(marks), nil
}
func (f *fakeStore) SymbolsWithOpenPositions(context.Context) ([]string, error) { return nil, nil }

type fakeHistory struct {
	entries []binance.FundingRate
	err     error
}

func (h *fakeHistory) FetchFundingRates(_ context.Context, _ string, start, end int64) ([]binance.FundingRate, error) {
	var out []binance.FundingRate
	for _, e := range h.entries {
		if e.FundingTime >= start && e.FundingTime <= end {
			out = append(out, e)
		}
	}
	return out, h.err
}

type noBus struct{}

func (noBus) Subscribe(context.Context) (Subscription, error) {
	return nil, errors.New("no bus in tests")
}

func newTestMatcher(t *testing.T, st *fakeStore, h *fakeHistory) *Matcher {
	t.Helper()
	m, err := NewMatcher(MatcherOptions{
		Store: st, Bus: noBus{}, History: h,
		Fees:              paperfutures.FeeSchedule{Maker: d("0.0002"), Taker: d("0.0005")},
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		FundingRetryEvery: time.Millisecond, FundingRetryFor: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

// drain runs every queued job on the test goroutine.
func drain(m *Matcher) {
	for {
		select {
		case j := <-m.queue:
			m.run(context.Background(), j)
			if j.key != uuid.Nil {
				m.mu.Lock()
				delete(m.inFlight, j.key)
				m.mu.Unlock()
			}
		default:
			return
		}
	}
}

func lastPrices(symbol string, price string, at int64) binance.FuturesFrame {
	return binance.FuturesFrame{Prices: []binance.PriceSample{{Symbol: symbol, Price: d(price), EventTime: at}}}
}

func marks(symbol, price string, at, next int64, rate string) binance.FuturesFrame {
	m := binance.MarkSample{Symbol: symbol, MarkPrice: d(price), EventTime: at, NextFundingTime: next}
	if rate != "" {
		m.FundingRate = decimal.NullDecimal{Decimal: d(rate), Valid: true}
	}
	return binance.FuturesFrame{Marks: []binance.MarkSample{m}}
}

func TestLimitFillsOnTradeThroughOnlyAndOnce(t *testing.T) {
	id := uuid.New()
	st := &fakeStore{orders: []store.FuturesOrderRef{{
		OrderID: id, Symbol: "BTCUSDT", Side: paperfutures.SideBuy, Type: paperfutures.TypeLimit,
		Price: d("100"), AcceptedPriceTime: 10,
	}}}
	m := newTestMatcher(t, st, &fakeHistory{})

	m.OnFrame(context.Background(), lastPrices("BTCUSDT", "100", 11)) // a touch
	drain(m)
	if len(st.snapshot()) != 0 {
		t.Fatalf("a touch reached the store: %+v", st.snapshot())
	}

	m.OnFrame(context.Background(), lastPrices("BTCUSDT", "99.9", 12))
	m.OnFrame(context.Background(), lastPrices("BTCUSDT", "99.8", 13)) // still queued: deduped
	drain(m)
	calls := st.snapshot()
	if len(calls) != 1 || calls[0].kind != "fill" || calls[0].sample.EventTime != 12 {
		t.Fatalf("calls = %+v, want one fill at the first trade-through", calls)
	}
	// The filled order left the index; another trade-through does nothing.
	m.OnFrame(context.Background(), lastPrices("BTCUSDT", "99", 14))
	drain(m)
	if len(st.snapshot()) != 1 {
		t.Errorf("a filled order was evaluated again")
	}
}

func TestMarkPriceStopWaitsForAFreshLastPrice(t *testing.T) {
	id := uuid.New()
	st := &fakeStore{orders: []store.FuturesOrderRef{{
		OrderID: id, Symbol: "BTCUSDT", Side: paperfutures.SideSell, Type: paperfutures.TypeStopMarket,
		StopPrice: d("100"), WorkingType: paperfutures.MarkPrice, AcceptedPriceTime: 10,
	}}}
	m := newTestMatcher(t, st, &fakeHistory{})

	// Last price below the stop does not trigger a MARK_PRICE stop.
	m.OnFrame(context.Background(), lastPrices("BTCUSDT", "90", 11_000))
	drain(m)
	if len(st.snapshot()) != 0 {
		t.Fatal("a last price triggered a MARK_PRICE stop")
	}
	// The mark triggers it, but the last price is 20s older than the mark: wait.
	m.OnFrame(context.Background(), marks("BTCUSDT", "99", 31_000, 0, ""))
	drain(m)
	if len(st.snapshot()) != 0 {
		t.Fatal("a stale last price was used to fill a triggered stop")
	}
	m.OnFrame(context.Background(), lastPrices("BTCUSDT", "98.5", 31_500))
	m.OnFrame(context.Background(), marks("BTCUSDT", "99", 32_000, 0, ""))
	drain(m)
	calls := st.snapshot()
	if len(calls) != 1 || calls[0].kind != "trigger" || calls[0].sample.EventTime != 32_000 || !calls[0].last.Price.Equal(d("98.5")) {
		t.Fatalf("calls = %+v, want one trigger working on the mark and filling from the last price", calls)
	}
}

func TestLiquidationIsRaisedOnlyForMarksAfterOpening(t *testing.T) {
	id := uuid.New()
	st := &fakeStore{
		positions: []store.FuturesPositionRef{{
			PositionID: id, Symbol: "BTCUSDT", Side: paperfutures.Long, Quantity: d("1"),
			EntryPrice: d("100"), IsolatedMargin: d("10"), OpenedTime: 50,
		}},
		brackets: paperfutures.Brackets{Tiers: []paperfutures.Tier{
			{NotionalFloor: d("0"), NotionalCap: d("1000000"), MaintMarginRate: d("0.004"), MaintAmount: d("0"), MaxLeverage: 125},
		}},
		liquidate: &store.LiquidationResult{Position: store.FuturesPosition{Symbol: "BTCUSDT"}},
	}
	m := newTestMatcher(t, st, &fakeHistory{})

	m.OnFrame(context.Background(), marks("BTCUSDT", "80", 50, 0, "")) // not newer than opening
	m.OnFrame(context.Background(), marks("BTCUSDT", "95", 51, 0, "")) // above liquidation
	drain(m)
	if len(st.snapshot()) != 0 {
		t.Fatalf("calls = %+v, want none", st.snapshot())
	}
	m.OnFrame(context.Background(), marks("BTCUSDT", "90", 52, 0, ""))
	drain(m)
	calls := st.snapshot()
	if len(calls) != 1 || calls[0].kind != "liquidate" || calls[0].id != id {
		t.Fatalf("calls = %+v, want one liquidation", calls)
	}
	m.mu.Lock()
	left := len(m.positions["BTCUSDT"])
	m.mu.Unlock()
	if left != 0 {
		t.Error("a liquidated position stayed in the index")
	}
}

func TestFundingSettlesFromHistoryWhenTPasses(t *testing.T) {
	st := &fakeStore{positions: []store.FuturesPositionRef{{PositionID: uuid.New(), Symbol: "BTCUSDT", Quantity: d("1")}}}
	h := &fakeHistory{entries: []binance.FundingRate{{
		Symbol: "BTCUSDT", FundingTime: 3_600_001, Rate: d("0.0001"),
		MarkPrice: decimal.NullDecimal{Decimal: d("60000"), Valid: true},
	}}}
	m := newTestMatcher(t, st, h)

	m.OnFrame(context.Background(), marks("BTCUSDT", "59990", 3_590_000, 3_600_000, "0.00009"))
	drain(m)
	if len(st.snapshot()) != 0 {
		t.Fatal("funding settled before its time")
	}
	m.OnFrame(context.Background(), marks("BTCUSDT", "60010", 3_600_500, 7_200_000, "0.00011"))
	m.OnFrame(context.Background(), marks("BTCUSDT", "60020", 3_601_500, 7_200_000, "0.00011")) // same T: once
	drain(m)
	calls := st.snapshot()
	if len(calls) != 1 || calls[0].kind != "funding" {
		t.Fatalf("calls = %+v, want one settlement", calls)
	}
	// The realized rate and mark come from history, not the stream's estimate.
	if !calls[0].rate.Equal(d("0.0001")) || !calls[0].mark.Equal(d("60000")) || calls[0].at != 3_600_000 {
		t.Errorf("settled at %d with rate %s mark %s", calls[0].at, calls[0].rate, calls[0].mark)
	}
}

func TestFundingFallsBackToTheStreamWhenHistoryIsSilent(t *testing.T) {
	st := &fakeStore{positions: []store.FuturesPositionRef{{PositionID: uuid.New(), Symbol: "BTCUSDT", Quantity: d("1")}}}
	m := newTestMatcher(t, st, &fakeHistory{})

	m.OnFrame(context.Background(), marks("BTCUSDT", "59990", 3_590_000, 3_600_000, "0.00009"))
	m.OnFrame(context.Background(), marks("BTCUSDT", "60010", 3_600_500, 7_200_000, "0.00011"))
	drain(m)
	calls := st.snapshot()
	if len(calls) != 1 || !calls[0].rate.Equal(d("0.00009")) || !calls[0].mark.Equal(d("60010")) {
		t.Fatalf("calls = %+v, want the rate announced for T and the first mark after it", calls)
	}
	if m.fundingFallbacks.Load() != 1 {
		t.Error("a fallback settlement was not counted")
	}
}

func TestFundingSkipsSymbolsWithoutPositions(t *testing.T) {
	st := &fakeStore{}
	m := newTestMatcher(t, st, &fakeHistory{})
	m.OnFrame(context.Background(), marks("ETHUSDT", "2000", 3_590_000, 3_600_000, "0.0001"))
	m.OnFrame(context.Background(), marks("ETHUSDT", "2000", 3_600_500, 7_200_000, "0.0001"))
	drain(m)
	if len(st.snapshot()) != 0 {
		t.Errorf("funding queued for a symbol with no positions: %+v", st.snapshot())
	}
}

func TestBusMessagesUpdateTheIndex(t *testing.T) {
	st := &fakeStore{}
	m := newTestMatcher(t, st, &fakeHistory{})
	id := uuid.New()
	ref := store.FuturesOrderRef{OrderID: id, Symbol: "BTCUSDT", Side: paperfutures.SideSell, Type: paperfutures.TypeLimit, Price: d("100"), AcceptedPriceTime: 1}

	payload := func(msg paperbus.FuturesMessage) string {
		b, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	m.handleMessage(payload(paperbus.FuturesMessage{Op: paperbus.FuturesOpAddOrder, Order: &ref}))
	m.OnFrame(context.Background(), lastPrices("BTCUSDT", "100.1", 2))
	drain(m)
	if calls := st.snapshot(); len(calls) != 1 || calls[0].id != id {
		t.Fatalf("an order added over the bus was not matched: %+v", calls)
	}

	m.handleMessage(`{"op":"teleport"}`)
	if m.unknownOps.Load() != 1 {
		t.Error("an unknown op was not counted")
	}
	pos := store.FuturesPositionRef{PositionID: uuid.New(), Symbol: "BTCUSDT", Quantity: d("1")}
	m.handleMessage(payload(paperbus.FuturesMessage{Op: paperbus.FuturesOpPosition, Position: &pos}))
	pos.Quantity = decimal.Zero
	m.handleMessage(payload(paperbus.FuturesMessage{Op: paperbus.FuturesOpPosition, Position: &pos}))
	m.mu.Lock()
	n := len(m.positions["BTCUSDT"])
	m.mu.Unlock()
	if n != 0 {
		t.Error("a zero-quantity position message did not remove the position")
	}
}

func TestRetiredSymbolsCloseAtTheLastMark(t *testing.T) {
	st := &fakeStore{positions: []store.FuturesPositionRef{{PositionID: uuid.New(), Symbol: "OLDUSDT", Quantity: d("1")}}}
	m := newTestMatcher(t, st, &fakeHistory{})
	m.OnFrame(context.Background(), marks("OLDUSDT", "1.23", 100, 0, ""))
	m.OnRetired(context.Background(), []string{"OLDUSDT", "NEVERSEENUSDT"})
	drain(m)
	calls := st.snapshot()
	if len(calls) != 1 || calls[0].kind != "delist" {
		t.Fatalf("calls = %+v, want one delisting close", calls)
	}
	if mark, ok := calls[0].delistedMarks["OLDUSDT"]; !ok || !mark.Price.Equal(d("1.23")) || len(calls[0].delistedMarks) != 1 {
		t.Errorf("delisting marks = %+v, want only OLDUSDT at 1.23", calls[0].delistedMarks)
	}
}

// The subscription type must match what go-redis hands out, so the real subscriber compiles
// against the interface.
var _ Subscription = (*redisSubscription)(nil)
var _ = redis.Message{}
