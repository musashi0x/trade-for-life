package papermatch

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// stopRef is an untriggered stop-type order accepted at t=1000. An empty stop or a zero delta
// leaves that trigger unset.
func stopRef(typ papertrade.OrderType, side papertrade.Side, limit, stop string, delta int32) store.OpenOrderRef {
	r := ref("BTCUSDT", side, limit, 1000)
	r.Type, r.TrailingDelta = typ, delta
	if stop != "" {
		r.StopPrice = dec(stop)
	}
	return r
}

// orderOf is the store's view of an indexed order, for a fake to return.
func orderOf(r store.OpenOrderRef, status papertrade.OrderStatus) store.PaperOrder {
	o := store.PaperOrder{
		ID: r.OrderID, AccountID: r.AccountID, Symbol: r.Symbol, Side: r.Side, Type: r.Type,
		Quantity: r.Quantity, Status: status, AcceptedPriceTime: r.AcceptedPriceTime,
	}
	o.Price.Decimal, o.Price.Valid = r.Price, true
	if r.StopPrice.IsPositive() {
		o.StopPrice.Decimal, o.StopPrice.Valid = r.StopPrice, true
	}
	if r.TrailingDelta > 0 {
		d := r.TrailingDelta
		o.TrailingDelta = &d
	}
	if r.WorkingTime > 0 {
		w := r.WorkingTime
		o.WorkingTime = &w
	}
	return o
}

func (m *Matcher) refOf(id uuid.UUID) (store.OpenOrderRef, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, orders := range m.index {
		if r, ok := orders[id]; ok {
			return r, true
		}
	}
	return store.OpenOrderRef{}, false
}

func (m *Matcher) tracked(id uuid.UUID) (papertrade.TrailingState, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.trailing[id]
	if !ok {
		return papertrade.TrailingState{}, false
	}
	return e.state, true
}

func TestOnSamplesRoutesByOrderKind(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	limit := ref("BTCUSDT", papertrade.SideSell, "110", 1000)
	maker := ref("BTCUSDT", papertrade.SideSell, "105", 1000)
	maker.Type = papertrade.TypeLimitMaker
	stop := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "94", "95", 0)
	takeProfit := stopRef(papertrade.TypeTakeProfitLimit, papertrade.SideSell, "120", "121", 0)
	m.add(limit, maker, stop, takeProfit)

	// 106 trades through the post-only's 105 only; nothing reaches the stops.
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "106", 2000)})
	got := drain(m)
	if len(got) != 1 || got[0].orderID != maker.OrderID || got[0].kind != kindFill {
		t.Fatalf("queued %+v, want one fill for the post-only order", got)
	}

	// A touch of the stop is a trigger, not a fill: the stop's 94 limit is not traded through.
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "95", 3000)})
	got = drain(m)
	if len(got) != 1 || got[0].orderID != stop.OrderID || got[0].kind != kindTrigger || got[0].trailing != nil {
		t.Fatalf("queued %+v, want one plain trigger for the stop", got)
	}

	// A stop is never triggered by a sample from before it was accepted.
	m2 := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	m2.add(stop)
	m2.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "90", 1000)})
	if got := drain(m2); len(got) != 0 {
		t.Fatalf("a sample at the acceptance time queued %+v", got)
	}
}

// The converted outcome: a triggered stop that rests stays indexed as a working order, gated
// by its working time, and later fills as a resting limit.
func TestTriggerConvertedKeepsTheOrderWorking(t *testing.T) {
	stop := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "95", "95", 0)
	st := &fakeOrderStore{triggerFn: func(uuid.UUID, *papertrade.TrailingState) (store.TriggerResult, error) {
		working := stop
		working.WorkingTime = 2000
		return store.TriggerResult{Order: orderOf(working, papertrade.StatusNew), Triggered: true}, nil
	}}
	m := newTestMatcher(t, st, MatcherOptions{})
	m.add(stop)

	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "95", 2000)})
	queued := drain(m)
	if len(queued) != 1 || queued[0].kind != kindTrigger {
		t.Fatalf("queued %+v, want one trigger", queued)
	}
	m.trigger(t.Context(), queued[0])

	r, ok := m.refOf(stop.OrderID)
	if !ok || r.WorkingTime != 2000 || m.isPending(stop.OrderID) {
		t.Fatalf("after the trigger: indexed %v, ref %+v, pending %v; want indexed as working", ok, r, m.isPending(stop.OrderID))
	}
	if m.stopTriggers.Load() != 1 || m.races.Load() != 0 {
		t.Fatalf("stop_triggers %d races %d, want 1 and 0", m.stopTriggers.Load(), m.races.Load())
	}

	// Not refilled by the triggering sample's time, and only filled by a trade through 95.
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "96", 2000), px("BTCUSDT", "95", 3000)})
	if got := drain(m); len(got) != 0 {
		t.Fatalf("queued %+v, want nothing at the working time or at a touch", got)
	}
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "95.01", 4000)})
	if got := drain(m); len(got) != 1 || got[0].kind != kindFill {
		t.Fatalf("queued %+v, want one fill", got)
	}
}

func TestTriggerOutcomes(t *testing.T) {
	sibling := ref("BTCUSDT", papertrade.SideSell, "110", 1000)
	tests := []struct {
		name        string
		result      store.TriggerResult
		err         error
		wantIndexed bool
		wantSibling bool
	}{
		{name: "filled on trigger, sibling expired", result: store.TriggerResult{
			Triggered: true, Fill: &store.PaperFill{},
			Expired: []store.PaperOrder{orderOf(sibling, papertrade.StatusExpired)},
		}},
		{name: "store disagreed, still open", wantIndexed: true, wantSibling: true},
		{name: "no longer open", result: store.TriggerResult{Order: store.PaperOrder{Status: papertrade.StatusCanceled}}, wantSibling: true},
		{name: "not found", err: store.ErrPaperOrderNotFound, wantSibling: true},
		{name: "transient error", err: errors.New("connection reset"), wantIndexed: true, wantSibling: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stop := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "94", "95", 0)
			st := &fakeOrderStore{triggerFn: func(uuid.UUID, *papertrade.TrailingState) (store.TriggerResult, error) {
				res := tt.result
				if res.Order.ID == uuid.Nil && res.Order.Status == "" && tt.err == nil && res.Fill == nil {
					res.Order = orderOf(stop, papertrade.StatusNew) // the store's still-open view
				}
				return res, tt.err
			}}
			m := newTestMatcher(t, st, MatcherOptions{})
			m.add(stop, sibling)
			m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "95", 2000)})
			queued := drain(m)
			if len(queued) != 1 {
				t.Fatalf("queued %+v, want the stop's trigger only", queued)
			}
			m.trigger(t.Context(), queued[0])

			if got := m.indexed(stop.OrderID); got != tt.wantIndexed {
				t.Errorf("stop indexed = %v, want %v", got, tt.wantIndexed)
			}
			if got := m.indexed(sibling.OrderID); got != tt.wantSibling {
				t.Errorf("sibling indexed = %v, want %v", got, tt.wantSibling)
			}
			if m.isPending(stop.OrderID) {
				t.Error("the stop stayed pending")
			}
		})
	}
}

// A fill that expires an OCO sibling drops the sibling from the index at once.
func TestFillDropsExpiredSiblings(t *testing.T) {
	limitLeg := ref("BTCUSDT", papertrade.SideSell, "110", 1000)
	limitLeg.Type = papertrade.TypeLimitMaker
	stopLeg := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "94", "95", 0)
	st := &fakeOrderStore{fillFn: func(uuid.UUID) (store.FillResult, error) {
		return store.FillResult{
			Order:   orderOf(limitLeg, papertrade.StatusFilled),
			Fill:    &store.PaperFill{},
			Expired: []store.PaperOrder{orderOf(stopLeg, papertrade.StatusExpired)},
		}, nil
	}}
	m := newTestMatcher(t, st, MatcherOptions{})
	m.add(limitLeg, stopLeg)
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "111", 2000)})
	queued := drain(m)
	if len(queued) != 1 {
		t.Fatalf("queued %+v, want the limit leg only", queued)
	}
	m.fill(t.Context(), queued[0])
	if m.indexed(limitLeg.OrderID) || m.indexed(stopLeg.OrderID) || m.expired.Load() != 1 {
		t.Fatalf("after the fill: limit %v stop %v expired %d; want both gone", m.indexed(limitLeg.OrderID), m.indexed(stopLeg.OrderID), m.expired.Load())
	}
}

// Spec: "Trailing sell follows the price up", through the matcher: the extreme lives in the
// side map, and the trigger carries the state it was judged from.
func TestTrailingTracksAndTriggers(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	trail := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "110", "", 100)
	m.add(trail)

	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "100", 2000)})
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "120", 3000)})
	if got := drain(m); len(got) != 0 {
		t.Fatalf("queued %+v before the pullback", got)
	}
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "118.80", 4000)})
	got := drain(m)
	if len(got) != 1 || got[0].kind != kindTrigger || got[0].trailing == nil {
		t.Fatalf("queued %+v, want one trailing trigger", got)
	}
	if tr := got[0].trailing; tr.ActivatedAt != 2000 || !tr.Extreme.Equal(dec("120")) || tr.ExtremeTime != 3000 {
		t.Fatalf("trigger state %+v, want activated 2000, extreme 120 at 3000", *tr)
	}

	// While the trigger is pending, tracking still sees new highs, but nothing is re-queued.
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "130", 5000), px("BTCUSDT", "100", 6000)})
	if got := drain(m); len(got) != 0 {
		t.Fatalf("queued %+v while pending", got)
	}
	if st, _ := m.tracked(trail.OrderID); !st.Extreme.Equal(dec("130")) {
		t.Fatalf("extreme %s while pending, want 130", st.Extreme)
	}
}

// The side map survives a reload: entries for orders still open keep their extreme (or take a
// stored checkpoint further from the market), entries for orders gone are dropped.
func TestTrailingSideMapSurvivesReload(t *testing.T) {
	kept := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "110", "", 100)
	behind := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "110", "", 100)
	gone := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "110", "", 100)

	// The reload sees behind with a checkpoint (from an earlier process) above its tracked high.
	behindStored := behind
	behindStored.TrailingTime, behindStored.TrailingExtreme, behindStored.TrailingExtremeTime = 1500, dec("150"), 2500
	st := &fakeOrderStore{open: []store.OpenOrderRef{kept, behindStored}}
	m := newTestMatcher(t, st, MatcherOptions{})
	m.add(kept, behind, gone)

	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "100", 2000), px("BTCUSDT", "120", 3000)})
	for _, id := range []uuid.UUID{kept.OrderID, behind.OrderID, gone.OrderID} {
		if s, ok := m.tracked(id); !ok || !s.Extreme.Equal(dec("120")) {
			t.Fatalf("before reload, %s tracked %+v (%v), want 120", id, s, ok)
		}
	}

	if err := m.reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if s, _ := m.tracked(kept.OrderID); !s.Extreme.Equal(dec("120")) || s.ExtremeTime != 3000 {
		t.Fatalf("kept tracked %+v after reload, want 120@3000", s)
	}
	if s, _ := m.tracked(behind.OrderID); !s.Extreme.Equal(dec("150")) || s.ActivatedAt != 1500 {
		t.Fatalf("behind tracked %+v after reload, want the stored 150 from 1500", s)
	}
	if _, ok := m.tracked(gone.OrderID); ok {
		t.Fatal("a vanished order kept its trailing entry")
	}

	// A fresh matcher (a restart) starts from the stored checkpoint on the first sample.
	restarted := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	restarted.add(behindStored)
	restarted.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "148.50", 4000)})
	if got := drain(restarted); len(got) != 1 || !got[0].trailing.Extreme.Equal(dec("150")) {
		t.Fatalf("restart queued %+v, want a trigger from the stored 150 (148.50 <= 148.5)", got)
	}
}

// Checkpoints are written off the hot path, at most once per interval per order, retried
// after a failure, and flushed in full on shutdown.
func TestTrailingCheckpointsAreThrottled(t *testing.T) {
	var (
		mu  sync.Mutex
		now = time.Unix(1_700_000_000, 0)
	)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}

	fail := true
	st := &fakeOrderStore{checkFn: func(uuid.UUID, papertrade.TrailingState) error {
		if fail {
			return errors.New("connection reset")
		}
		return nil
	}}
	m := newTestMatcher(t, st, MatcherOptions{Now: clock, CheckpointEvery: 5 * time.Second})
	trail := stopRef(papertrade.TypeStopLossLimit, papertrade.SideSell, "110", "", 100)
	m.add(trail)

	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "100", 2000)})
	m.flushCheckpoints(t.Context(), false)
	if n := len(st.checkpointCalls()); n != 1 || m.checkpointErrors.Load() != 1 {
		t.Fatalf("first flush: %d writes, %d errors; want 1 failed write", n, m.checkpointErrors.Load())
	}

	// The failure left it dirty, but the next attempt waits out the interval.
	fail = false
	m.flushCheckpoints(t.Context(), false)
	if n := len(st.checkpointCalls()); n != 1 {
		t.Fatalf("flush within the interval wrote %d times, want still 1", n)
	}
	advance(5 * time.Second)
	m.flushCheckpoints(t.Context(), false)
	calls := st.checkpointCalls()
	if len(calls) != 2 || !calls[1].st.Extreme.Equal(dec("100")) {
		t.Fatalf("checkpoint calls %+v, want a retry of 100", calls)
	}

	// Clean entries are not rewritten; a new high within the interval waits for shutdown.
	advance(10 * time.Second)
	m.flushCheckpoints(t.Context(), false)
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "120", 3000)})
	advance(time.Second)
	m.flushCheckpoints(t.Context(), false)
	if n := len(st.checkpointCalls()); n != 3 {
		t.Fatalf("got %d writes, want 3 (the 120 high is due immediately after a quiet interval)", n)
	}
	m.OnSamples(t.Context(), []binance.PriceSample{px("BTCUSDT", "125", 4000)})
	m.flushCheckpoints(t.Context(), false)
	if n := len(st.checkpointCalls()); n != 3 {
		t.Fatalf("got %d writes within the interval, want 3", n)
	}
	m.flushCheckpoints(t.Context(), true)
	calls = st.checkpointCalls()
	if len(calls) != 4 || !calls[3].st.Extreme.Equal(dec("125")) {
		t.Fatalf("shutdown flush calls %+v, want the 125 high written", calls)
	}
}

func TestValidateMessageOrderKinds(t *testing.T) {
	base := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	with := func(mut func(*store.OpenOrderRef)) paperbus.Message {
		r := base
		mut(&r)
		return paperbus.Message{Op: paperbus.OpAdd, Order: r}
	}
	tests := []struct {
		name        string
		msg         paperbus.Message
		wantErr     bool
		wantUnknown bool
	}{
		{name: "legacy add without a type is a LIMIT", msg: with(func(*store.OpenOrderRef) {})},
		{name: "post-only", msg: with(func(r *store.OpenOrderRef) { r.Type = papertrade.TypeLimitMaker })},
		{name: "stop with a stop price", msg: with(func(r *store.OpenOrderRef) { r.Type, r.StopPrice = papertrade.TypeStopLossLimit, dec("49") })},
		{name: "trailing stop", msg: with(func(r *store.OpenOrderRef) { r.Type, r.TrailingDelta = papertrade.TypeTakeProfitLimit, 100 })},
		{name: "stop without a trigger", msg: with(func(r *store.OpenOrderRef) { r.Type = papertrade.TypeStopLossLimit }), wantErr: true},
		{name: "unknown type", msg: with(func(r *store.OpenOrderRef) { r.Type = "ICEBERG" }), wantErr: true, wantUnknown: true},
		{name: "market is not indexable", msg: with(func(r *store.OpenOrderRef) { r.Type = papertrade.TypeMarket }), wantErr: true, wantUnknown: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateMessage(tt.msg)
			if (err != nil) != tt.wantErr || errors.Is(err, errUnknownOrderType) != tt.wantUnknown {
				t.Fatalf("validateMessage = %v, want error %v (unknown type %v)", err, tt.wantErr, tt.wantUnknown)
			}
		})
	}
}

// An unknown type is skipped and counted apart from malformed messages.
func TestHandleMessageSkipsUnknownTypes(t *testing.T) {
	m := newTestMatcher(t, &fakeOrderStore{}, MatcherOptions{})
	r := ref("BTCUSDT", papertrade.SideBuy, "50", 1000)
	r.Type = "ICEBERG"
	payload := `{"op":"add","order":{"OrderID":"` + r.OrderID.String() + `","Symbol":"BTCUSDT","Side":"BUY","Type":"ICEBERG","Price":"50","Quantity":"1"}}`
	m.handleMessage(payload)
	if m.indexed(r.OrderID) || m.busSkipped.Load() != 1 || m.busErrors.Load() != 0 {
		t.Fatalf("indexed %v skipped %d errors %d; want skipped, not an error", m.indexed(r.OrderID), m.busSkipped.Load(), m.busErrors.Load())
	}
}
