//go:build integration

package store

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
)

// The stop, post-only and trailing paths. The taker fill a triggered stop can take reads the
// symbol's tick size from `symbols`, so these tests store a row for the test symbol (and only
// that symbol). The row is ineligible, so a universe refresh another test runs concurrently
// never sees it as one of the symbols it retires; the tick lookup ignores eligibility.
//
//	cd apps/api && go test -race -tags=integration -run 'TestPaperStore_(Stop|Trailing|PostOnly|Trigger)' ./internal/store/...

// paperParityFilters is paperTestFilters with trailing stops and OCO lists allowed.
var paperParityFilters = func() papertrade.Filters {
	f := paperTestFilters
	f.Trailing = papertrade.DefaultTrailingDeltaBounds
	f.AllowTrailingStop = true
	f.OCOAllowed = true
	return f
}()

// storeTestSymbol upserts the test symbol's row with paperTestFilters' tick and step.
func storeTestSymbol(t *testing.T, s *PaperStore) {
	t.Helper()
	if _, err := s.db.Pool.Exec(t.Context(), `
		INSERT INTO symbols (symbol, base_asset, quote_asset, quote_volume_24h, last_price,
		                     price_change_percent_24h, eligible, tick_size, step_size, min_qty, min_notional)
		VALUES ($1, $2, 'USDT', 0, 100, 0, FALSE, 0.01, 0.001, 0.001, 5)
		ON CONFLICT (symbol) DO UPDATE SET eligible = FALSE, tick_size = 0.01, step_size = 0.001, min_qty = 0.001, min_notional = 5`,
		paperTestSymbol, paperTestBase); err != nil {
		t.Fatalf("store test symbol: %v", err)
	}
}

// fundBase buys qty of the test base at 100 with no fees, so the account holds it free.
func fundBase(t *testing.T, s *PaperStore, user, qty string) {
	t.Helper()
	if _, err := s.PlaceOrder(t.Context(), user, market(papertrade.SideBuy, qty, "100", paperZeroFees)); err != nil {
		t.Fatalf("fund %s %s: %v", qty, paperTestBase, err)
	}
}

// stopOrder places a stop-type order against a reference of 100 at t=1000. An empty stop or a
// zero delta leaves that trigger unset.
func stopOrder(typ papertrade.OrderType, side papertrade.Side, limit, stop string, delta int32, qty string) PlaceParams {
	req := papertrade.OrderRequest{
		Symbol: paperTestSymbol, BaseAsset: paperTestBase,
		Side: side, Type: typ, Price: dec(limit), Quantity: dec(qty), TrailingDelta: delta,
	}
	if stop != "" {
		req.StopPrice = dec(stop)
	}
	return PlaceParams{Request: req, Filters: paperParityFilters, Fees: paperTestFees, Reference: sample("100", 1000)}
}

func mustPlace(t *testing.T, s *PaperStore, user string, p PlaceParams) PaperOrder {
	t.Helper()
	res, err := s.PlaceOrder(t.Context(), user, p)
	if err != nil {
		t.Fatalf("place %s %s: %v", p.Request.Type, p.Request.Side, err)
	}
	return res.Order
}

func mustTrigger(
	t *testing.T, s *PaperStore, id uuid.UUID, px papertrade.PriceSample, tracked *papertrade.TrailingState,
) TriggerResult {
	t.Helper()
	res, err := s.TriggerOrder(t.Context(), id, px, tracked, paperTestFees)
	if err != nil {
		t.Fatalf("trigger %s at %s@%d: %v", id, px.Price, px.EventTime, err)
	}
	return res
}

// activityTypes is the current epoch's feed for user, as its entry types.
func activityTypes(t *testing.T, s *PaperStore, user string) []string {
	t.Helper()
	entries, _, err := s.ListActivity(t.Context(), user, 0, 200)
	if err != nil {
		t.Fatalf("list activity: %v", err)
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Type
	}
	return out
}

func wantTypes(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("activity = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("activity = %v, want %v", got, want)
		}
	}
}

// Spec: "Stop-loss sell triggers on touch" and "Stop order funds are locked while waiting".
// A stop at 95 with a 94 limit triggers on a sample of exactly 95, and the 94 limit is
// marketable against it, so the order fills at once as a taker at 95 slipped by 5 bps.
func TestPaperStore_StopLossSellTriggersOnTouchAndFills(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	storeTestSymbol(t, s)
	user := newPaperUser(t, s)
	ctx := t.Context()
	fundBase(t, s, user, "1")

	order := mustPlace(t, s, user, stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "94", "95", 0, "1"))
	if order.Status != papertrade.StatusNew || order.WorkingTime != nil || !order.StopPrice.Decimal.Equal(dec("95")) {
		t.Fatalf("placed %+v, want a NEW untriggered stop at 95", order)
	}
	wantBalance(t, mustState(t, s, user), paperTestBase, "0", "1")

	// The worker never fills an untriggered stop; asking is an error, not a silent no-op.
	if _, err := s.FillOrder(ctx, order.ID, sample("200", 2000), paperTestFees); err == nil {
		t.Fatal("FillOrder on an untriggered stop succeeded")
	}
	// Above the stop, or not newer than acceptance: no trigger, nothing written.
	for _, px := range []papertrade.PriceSample{sample("95.01", 2000), sample("90", 1000)} {
		if res := mustTrigger(t, s, order.ID, px, nil); res.Triggered || res.Fill != nil || res.Order.WorkingTime != nil {
			t.Fatalf("trigger at %s@%d = %+v, want a no-op", px.Price, px.EventTime, res)
		}
	}

	res := mustTrigger(t, s, order.ID, sample("95", 2000), nil)
	if !res.Triggered || res.Fill == nil {
		t.Fatalf("trigger at the stop = %+v, want triggered and filled", res)
	}
	if res.Order.Status != papertrade.StatusFilled || res.Order.WorkingTime == nil || *res.Order.WorkingTime != 2000 {
		t.Fatalf("order = %+v, want FILLED with working time 2000", res.Order)
	}
	if !res.Fill.Price.Equal(dec("94.95")) || res.Fill.Liquidity != papertrade.LiquidityTaker {
		t.Fatalf("fill = %s %s, want 94.95 TAKER", res.Fill.Price, res.Fill.Liquidity)
	}
	state := mustState(t, s, user)
	wantBalance(t, state, paperTestBase, "0", "0")
	// 10000 - 100 (the funding buy) + 94.95 - 0.09495 fee.
	wantBalance(t, state, papertrade.QuoteAsset, "9994.85505", "0")
	wantTypes(t, activityTypes(t, s, user),
		PaperActivityOrderCreated, PaperActivityOrderFilled, // the funding buy
		PaperActivityOrderCreated, PaperActivityOrderTriggered, PaperActivityOrderFilled)

	// Triggering a filled order again changes nothing.
	if again := mustTrigger(t, s, order.ID, sample("90", 3000), nil); again.Triggered || again.Fill != nil {
		t.Fatalf("second trigger = %+v, want a no-op", again)
	}
}

// Spec: "Triggering sample cannot also maker-fill". A stop whose limit equals its stop price is
// not marketable against the touch that triggers it, so it rests, working from that sample, and
// only a strictly later trade through the limit fills it, as maker.
func TestPaperStore_TriggeredStopRestsUntilALaterSample(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	storeTestSymbol(t, s)
	user := newPaperUser(t, s)
	ctx := t.Context()
	fundBase(t, s, user, "1")

	order := mustPlace(t, s, user, stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "95", "95", 0, "1"))
	res := mustTrigger(t, s, order.ID, sample("95", 2000), nil)
	if !res.Triggered || res.Fill != nil || res.Order.Status != papertrade.StatusNew {
		t.Fatalf("trigger = %+v, want triggered and resting", res)
	}
	if res.Order.WorkingTime == nil || *res.Order.WorkingTime != 2000 {
		t.Fatalf("working time = %v, want 2000", res.Order.WorkingTime)
	}

	// A sample at the working time cannot fill it, even though it trades through the limit.
	if fr, err := s.FillOrder(ctx, order.ID, sample("96", 2000), paperTestFees); err != nil || fr.Fill != nil {
		t.Fatalf("fill at the working time = %+v, %v; want no fill", fr, err)
	}
	fr, err := s.FillOrder(ctx, order.ID, sample("95.01", 3000), paperTestFees)
	if err != nil || fr.Fill == nil {
		t.Fatalf("fill after the trigger = %+v, %v; want a fill", fr, err)
	}
	if !fr.Fill.Price.Equal(dec("95")) || fr.Fill.Liquidity != papertrade.LiquidityMaker {
		t.Fatalf("fill = %s %s, want 95 MAKER", fr.Fill.Price, fr.Fill.Liquidity)
	}
	wantBalance(t, mustState(t, s, user), paperTestBase, "0", "0")
}

// Spec: "Triggered stop that is marketable fills as taker" — capped at the limit, inside the
// lock the order took at its limit price.
func TestPaperStore_StopBuyTakerFillWithinItsLock(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	storeTestSymbol(t, s)
	user := newPaperUser(t, s)

	order := mustPlace(t, s, user, stopOrder(papertrade.TypeStopLossLimit, papertrade.SideBuy, "112", "110", 0, "1"))
	wantBalance(t, mustState(t, s, user), papertrade.QuoteAsset, "9887.888", "112.112")

	res := mustTrigger(t, s, order.ID, sample("110.50", 2000), nil)
	if res.Fill == nil || !res.Fill.Price.Equal(dec("110.56")) || !res.Fill.Fee.Equal(dec("0.11056")) {
		t.Fatalf("fill = %+v, want 110.56 with fee 0.11056", res.Fill)
	}
	state := mustState(t, s, user)
	wantBalance(t, state, papertrade.QuoteAsset, "9889.32944", "0")
	wantBalance(t, state, paperTestBase, "1", "0")
	assertNoNegativeBalances(t, state)
}

// Spec: "Stop that would trigger immediately" and "Post-only order would take" leave every
// balance as it was; the resting kinds are reported to the matcher with their trigger state.
func TestPaperStore_StopAndPostOnlyPlacement(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	ctx := t.Context()
	fundBase(t, s, user, "2")
	before := mustState(t, s, user)

	rejected := []struct {
		p    PlaceParams
		want error
	}{
		{stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "104", "105", 0, "1"), papertrade.ErrWouldTriggerImmediately},
		{func() PlaceParams {
			p := limitBuy("101", "1")
			p.Request.Type, p.Filters = papertrade.TypeLimitMaker, paperParityFilters
			return p
		}(), papertrade.ErrWouldMatchImmediately},
		{stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "94", "", 5000, "1"), papertrade.ErrInvalidTrailingDelta},
		{stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "94", "", 0, "1"), papertrade.ErrInvalidOrder},
	}
	for _, r := range rejected {
		if _, err := s.PlaceOrder(ctx, user, r.p); !errors.Is(err, r.want) {
			t.Fatalf("place %s = %v, want %v", r.p.Request.Type, err, r.want)
		}
	}
	after := mustState(t, s, user)
	for _, asset := range []string{papertrade.QuoteAsset, paperTestBase} {
		if b, a := before.Balances.Get(asset), after.Balances.Get(asset); !b.Free.Equal(a.Free) || !b.Locked.Equal(a.Locked) {
			t.Fatalf("%s balance moved on rejections: %+v -> %+v", asset, b, a)
		}
	}

	maker := limitBuy("99", "1")
	maker.Request.Type = papertrade.TypeLimitMaker
	makerOrder := mustPlace(t, s, user, maker)
	trailing := mustPlace(t, s, user, stopOrder(papertrade.TypeTakeProfitLimit, papertrade.SideSell, "110", "", 150, "2"))
	if trailing.TrailingDelta == nil || *trailing.TrailingDelta != 150 || trailing.StopPrice.Valid {
		t.Fatalf("trailing order = %+v, want delta 150 and no stop price", trailing)
	}

	open, err := s.ListOpenOrdersForSymbols(ctx, []string{paperTestSymbol})
	if err != nil {
		t.Fatalf("list open: %v", err)
	}
	refs := map[uuid.UUID]OpenOrderRef{}
	for _, r := range open {
		refs[r.OrderID] = r
	}
	if r := refs[makerOrder.ID]; r.Type != papertrade.TypeLimitMaker || !r.Price.Equal(dec("99")) {
		t.Fatalf("post-only ref = %+v", r)
	}
	if r := refs[trailing.ID]; r.Type != papertrade.TypeTakeProfitLimit || r.TrailingDelta != 150 || r.WorkingTime != 0 {
		t.Fatalf("trailing ref = %+v", r)
	}

	// Spec: "Post-only order rests" and later fills only as maker.
	fr, err := s.FillOrder(ctx, makerOrder.ID, sample("98.99", 2000), paperTestFees)
	if err != nil || fr.Fill == nil || fr.Fill.Liquidity != papertrade.LiquidityMaker || !fr.Fill.Price.Equal(dec("99")) {
		t.Fatalf("post-only fill = %+v, %v; want a maker fill at 99", fr, err)
	}
}

// Trailing: the checkpoint only ever moves away from the market, and the store judges a
// reported trigger from the more extreme of the worker's tracked state and that checkpoint.
func TestPaperStore_TrailingCheckpointAndTrigger(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	storeTestSymbol(t, s)
	user := newPaperUser(t, s)
	ctx := t.Context()
	fundBase(t, s, user, "1")

	order := mustPlace(t, s, user, stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "110", "", 100, "1"))
	state := func(activated int64, extreme string, at int64) papertrade.TrailingState {
		return papertrade.TrailingState{ActivatedAt: activated, Extreme: dec(extreme), ExtremeTime: at}
	}
	checkpoint := func(st papertrade.TrailingState) bool {
		t.Helper()
		ok, err := s.CheckpointTrailing(ctx, order.ID, st)
		if err != nil {
			t.Fatalf("checkpoint: %v", err)
		}
		return ok
	}
	stored := func() PaperOrder {
		t.Helper()
		res, found, err := s.FindPlacedOrder(ctx, user, order.ClientOrderID)
		if err != nil || !found {
			t.Fatalf("read order: found %v, err %v", found, err)
		}
		return res.Order
	}

	if checkpoint(state(1000, "100", 1000)) {
		t.Fatal("a checkpoint activated at the acceptance time was written")
	}
	if !checkpoint(state(2000, "100", 2000)) || !checkpoint(state(2000, "120", 3000)) {
		t.Fatal("valid checkpoints were not written")
	}
	// A lower high, even a newer one, never moves a SELL's extreme back.
	checkpoint(state(2500, "90", 3500))
	got := stored()
	if !got.TrailingExtreme.Decimal.Equal(dec("120")) || *got.TrailingExtremeTime != 3000 || *got.TrailingTime != 2000 {
		t.Fatalf("checkpoint = %v@%v from %v, want 120@3000 from 2000",
			got.TrailingExtreme, *got.TrailingExtremeTime, *got.TrailingTime)
	}

	// 119 is above 120 * 0.99, so no trigger even with the stored extreme.
	if res := mustTrigger(t, s, order.ID, sample("119", 4000), &papertrade.TrailingState{}); res.Triggered {
		t.Fatalf("trigger at 119 = %+v, want none", res)
	}
	// A tracker that regressed to 110 is overruled by the 120 checkpoint: 118.80 <= 118.8.
	res := mustTrigger(t, s, order.ID, sample("118.80", 4000), &papertrade.TrailingState{ActivatedAt: 2000, Extreme: dec("110"), ExtremeTime: 3500})
	if !res.Triggered || res.Fill == nil {
		t.Fatalf("trigger at 118.80 = %+v, want triggered and filled (110 limit is marketable)", res)
	}
	if !res.Fill.Price.Equal(dec("118.74")) || !res.Order.TrailingExtreme.Decimal.Equal(dec("120")) {
		t.Fatalf("fill %s with extreme %v, want 118.74 from 120", res.Fill.Price, res.Order.TrailingExtreme)
	}
	// Once triggered, checkpoints are ignored.
	if checkpoint(state(2000, "200", 5000)) {
		t.Fatal("a checkpoint was written to a triggered order")
	}
}

// A worker-reported extreme that set the trailing extreme on the very sample it reports as the
// trigger is refused: the sample that sets the extreme can never trigger the order.
func TestPaperStore_TrailingTriggerNeedsANewerSample(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	user := newPaperUser(t, s)
	fundBase(t, s, user, "1")

	order := mustPlace(t, s, user, stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "90", "", 100, "1"))
	tracked := &papertrade.TrailingState{ActivatedAt: 2000, Extreme: dec("100"), ExtremeTime: 3000}
	if res := mustTrigger(t, s, order.ID, sample("50", 3000), tracked); res.Triggered {
		t.Fatalf("trigger on the extreme's own sample = %+v, want none", res)
	}
	if res := mustTrigger(t, s, order.ID, sample("99", 4000), nil); res.Triggered {
		t.Fatalf("trigger without any tracked state = %+v, want none", res)
	}
	// A tracker claiming activation before acceptance is ignored.
	early := &papertrade.TrailingState{ActivatedAt: 500, Extreme: dec("100"), ExtremeTime: 3000}
	if res := mustTrigger(t, s, order.ID, sample("50", 4000), early); res.Triggered {
		t.Fatalf("trigger from a pre-acceptance tracker = %+v, want none", res)
	}
}

// A trigger racing a user cancel resolves to exactly one outcome, and the reservation comes
// back exactly once either way.
func TestPaperStore_TriggerRacingCancelHasOneOutcome(t *testing.T) {
	s := NewPaperStore(openPaperTestDB(t))
	storeTestSymbol(t, s)

	for round := range 6 {
		user := newPaperUser(t, s)
		ctx := context.WithoutCancel(t.Context())
		fundBase(t, s, user, "1")
		order := mustPlace(t, s, user, stopOrder(papertrade.TypeStopLossLimit, papertrade.SideSell, "94", "95", 0, "1"))

		var (
			wg        sync.WaitGroup
			res       TriggerResult
			trigErr   error
			cancelErr error
		)
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			res, trigErr = s.TriggerOrder(ctx, order.ID, sample("95", 2000), nil, paperTestFees)
		})
		wg.Go(func() {
			<-start
			_, cancelErr = s.CancelOrder(ctx, user, order.ID, "USER")
		})
		close(start)
		wg.Wait()

		if trigErr != nil {
			t.Fatalf("round %d: trigger error %v", round, trigErr)
		}
		filled := res.Fill != nil
		canceled := cancelErr == nil
		if filled == canceled {
			t.Fatalf("round %d: filled %v, canceled %v (cancel err %v); want exactly one", round, filled, canceled, cancelErr)
		}
		if !canceled && !errors.Is(cancelErr, papertrade.ErrOrderNotOpen) {
			t.Fatalf("round %d: losing cancel error %v, want ErrOrderNotOpen", round, cancelErr)
		}
		state := mustState(t, s, user)
		assertNoNegativeBalances(t, state)
		base := "1"
		if filled {
			base = "0"
		}
		wantBalance(t, state, paperTestBase, base, "0")
	}
}
