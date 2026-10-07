package papertrade

import (
	"testing"
)

// stopReq is a stop-type request on BTCUSDT. Empty stop or zero delta leave that trigger unset.
func stopReq(t OrderType, side Side, price, stop string, delta int32, qty string) OrderRequest {
	r := OrderRequest{
		Symbol: "BTCUSDT", BaseAsset: "BTC", Side: side, Type: t,
		Price: d(price), Quantity: d(qty), TrailingDelta: delta,
	}
	if stop != "" {
		r.StopPrice = d(stop)
	}
	return r
}

// trailingFilters is btcFilters with trailing allowed under the documented fallback bounds.
func trailingFilters() Filters {
	f := btcFilters()
	f.AllowTrailingStop = true
	f.Trailing = DefaultTrailingDeltaBounds
	return f
}

func TestValidateOrder_stopAndPostOnly(t *testing.T) {
	t.Parallel()

	makerReq := func(side Side, price, qty string) OrderRequest {
		r := limitReq(side, price, qty)
		r.Type = TypeLimitMaker
		return r
	}
	narrow := trailingFilters()
	narrow.Trailing = TrailingDeltaBounds{MinAbove: 50, MaxAbove: 500, MinBelow: 20, MaxBelow: 2000}

	tests := []struct {
		name    string
		req     OrderRequest
		filters Filters
		wantErr error
	}{
		{name: "post-only buy", req: makerReq(SideBuy, "100", "0.1"), filters: btcFilters()},
		{name: "stop-loss sell with a stop price", req: stopReq(TypeStopLossLimit, SideSell, "94", "95", 0, "1"), filters: btcFilters()},
		{name: "take-profit buy with a stop price", req: stopReq(TypeTakeProfitLimit, SideBuy, "95", "94", 0, "1"), filters: btcFilters()},
		{name: "trailing stop without a stop price", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 100, "1"), filters: trailingFilters()},
		{name: "trailing stop with an activation price", req: stopReq(TypeStopLossLimit, SideSell, "94", "95", 100, "1"), filters: trailingFilters()},

		// Spec: "Stop type without a trigger" is PAPER_INVALID_ORDER.
		{name: "stop type needs a trigger", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 0, "1"), filters: btcFilters(), wantErr: ErrInvalidOrder},
		{name: "stop price on a limit", req: func() OrderRequest { r := limitReq(SideBuy, "100", "1"); r.StopPrice = d("99"); return r }(), filters: btcFilters(), wantErr: ErrInvalidOrder},
		{name: "trailing delta on a post-only", req: func() OrderRequest { r := makerReq(SideBuy, "100", "1"); r.TrailingDelta = 100; return r }(), filters: trailingFilters(), wantErr: ErrInvalidOrder},
		{name: "stop price on a market order", req: func() OrderRequest { r := marketReq(SideBuy, "1"); r.StopPrice = d("99"); return r }(), filters: btcFilters(), wantErr: ErrInvalidOrder},
		{name: "negative trailing delta", req: stopReq(TypeStopLossLimit, SideSell, "94", "", -5, "1"), filters: trailingFilters(), wantErr: ErrInvalidOrder},
		{name: "unknown type", req: func() OrderRequest { r := limitReq(SideBuy, "100", "1"); r.Type = "STOP_LOSS"; return r }(), filters: btcFilters(), wantErr: ErrInvalidOrder},

		// Price rules apply to every limit-style type.
		{name: "post-only without a price", req: makerReq(SideBuy, "0", "1"), filters: btcFilters(), wantErr: ErrInvalidPrice},
		{name: "stop without a limit price", req: stopReq(TypeStopLossLimit, SideSell, "0", "95", 0, "1"), filters: btcFilters(), wantErr: ErrInvalidPrice},
		{name: "stop limit price off grid", req: stopReq(TypeStopLossLimit, SideSell, "94.001", "95", 0, "1"), filters: btcFilters(), wantErr: ErrInvalidPrice},
		{name: "stop price off grid", req: stopReq(TypeStopLossLimit, SideSell, "94", "95.005", 0, "1"), filters: btcFilters(), wantErr: ErrInvalidStopPrice},
		{name: "post-only notional at the limit price", req: makerReq(SideBuy, "4.99", "1"), filters: btcFilters(), wantErr: ErrMinNotional},
		{name: "stop notional at the limit price, not the stop", req: stopReq(TypeStopLossLimit, SideSell, "4.99", "6", 0, "1"), filters: btcFilters(), wantErr: ErrMinNotional},

		// Trailing permission and bounds, by side and type.
		{name: "symbol does not allow trailing", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 100, "1"), filters: btcFilters(), wantErr: ErrInvalidTrailingDelta},
		{name: "spec: delta above the maximum", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 5000, "1"), filters: trailingFilters(), wantErr: ErrInvalidTrailingDelta},
		{name: "delta below the minimum", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 9, "1"), filters: trailingFilters(), wantErr: ErrInvalidTrailingDelta},
		{name: "delta at the minimum", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 10, "1"), filters: trailingFilters()},
		{name: "delta at the maximum", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 2000, "1"), filters: trailingFilters()},
		{name: "SL SELL uses below bounds", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 1000, "1"), filters: narrow},
		{name: "TP BUY uses below bounds", req: stopReq(TypeTakeProfitLimit, SideBuy, "94", "", 20, "1"), filters: narrow},
		{name: "SL BUY uses above bounds", req: stopReq(TypeStopLossLimit, SideBuy, "94", "", 1000, "1"), filters: narrow, wantErr: ErrInvalidTrailingDelta},
		{name: "TP SELL uses above bounds", req: stopReq(TypeTakeProfitLimit, SideSell, "94", "", 20, "1"), filters: narrow, wantErr: ErrInvalidTrailingDelta},
		{name: "TP SELL inside above bounds", req: stopReq(TypeTakeProfitLimit, SideSell, "94", "", 500, "1"), filters: narrow},
		{name: "zero bounds refuse every delta", req: stopReq(TypeStopLossLimit, SideSell, "94", "", 100, "1"), filters: func() Filters { f := btcFilters(); f.AllowTrailingStop = true; return f }(), wantErr: ErrInvalidTrailingDelta},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertPaperErr(t, ValidateOrder(tt.req, tt.filters), tt.wantErr)
		})
	}
}

func TestPlanPlacement_stopAndPostOnly(t *testing.T) {
	t.Parallel()

	ref := PriceSample{Price: d("100.00"), EventTime: 1_000}
	funded := Balances{QuoteAsset: {Free: d("1000")}, "BTC": {Free: d("5")}}
	makerReq := func(side Side, price, qty string) OrderRequest {
		r := limitReq(side, price, qty)
		r.Type = TypeLimitMaker
		return r
	}

	tests := []struct {
		name      string
		req       OrderRequest
		filters   Filters
		bal       Balances
		wantErr   error
		lockAsset string
		lockAmt   string
	}{
		// Spec: "Post-only order would take" and "Post-only order rests".
		{name: "post-only buy above the market is refused", req: makerReq(SideBuy, "101.00", "1"), wantErr: ErrWouldMatchImmediately},
		{name: "post-only sell below the market is refused", req: makerReq(SideSell, "99.00", "1"), wantErr: ErrWouldMatchImmediately},
		{name: "post-only buy below the market rests", req: makerReq(SideBuy, "99.00", "1"), lockAsset: QuoteAsset, lockAmt: "99.099"},
		{name: "post-only at the last price rests (strict, unlike Binance's book check)", req: makerReq(SideBuy, "100.00", "1"), lockAsset: QuoteAsset, lockAmt: "100.1"},

		// Spec: "Stop that would trigger immediately".
		{name: "stop-loss sell above the market triggers at once", req: stopReq(TypeStopLossLimit, SideSell, "104", "105", 0, "1"), wantErr: ErrWouldTriggerImmediately},
		{name: "stop-loss sell exactly at the market triggers at once", req: stopReq(TypeStopLossLimit, SideSell, "99", "100", 0, "1"), wantErr: ErrWouldTriggerImmediately},
		{name: "stop-loss buy below the market triggers at once", req: stopReq(TypeStopLossLimit, SideBuy, "96", "95", 0, "1"), wantErr: ErrWouldTriggerImmediately},
		{name: "take-profit sell below the market triggers at once", req: stopReq(TypeTakeProfitLimit, SideSell, "94", "95", 0, "1"), wantErr: ErrWouldTriggerImmediately},
		{name: "take-profit buy above the market triggers at once", req: stopReq(TypeTakeProfitLimit, SideBuy, "106", "105", 0, "1"), wantErr: ErrWouldTriggerImmediately},
		{name: "trailing with a met activation price triggers at once", req: stopReq(TypeStopLossLimit, SideSell, "99", "100", 100, "1"), filters: trailingFilters(), wantErr: ErrWouldTriggerImmediately},

		// Spec: "Stop order funds are locked while waiting" — as a resting limit at its price.
		{name: "stop-loss sell locks base", req: stopReq(TypeStopLossLimit, SideSell, "94", "95", 0, "2"), lockAsset: "BTC", lockAmt: "2"},
		{name: "take-profit sell locks base", req: stopReq(TypeTakeProfitLimit, SideSell, "110", "109", 0, "2"), lockAsset: "BTC", lockAmt: "2"},
		{name: "stop-loss buy locks at its limit, not its stop", req: stopReq(TypeStopLossLimit, SideBuy, "112", "110", 0, "1"), lockAsset: QuoteAsset, lockAmt: "112.112"},
		{name: "a marketable stop limit still rests until it triggers", req: stopReq(TypeStopLossLimit, SideSell, "90", "95", 0, "1"), lockAsset: "BTC", lockAmt: "1"},
		{name: "trailing without a stop price rests", req: stopReq(TypeStopLossLimit, SideSell, "90", "", 100, "1"), filters: trailingFilters(), lockAsset: "BTC", lockAmt: "1"},
		{name: "stop that cannot be afforded", req: stopReq(TypeStopLossLimit, SideSell, "94", "95", 0, "6"), wantErr: ErrInsufficientBalance},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			filters := tt.filters
			if filters == (Filters{}) {
				filters = btcFilters()
			}
			bal := tt.bal
			if bal == nil {
				bal = funded
			}
			got, err := PlanPlacement(tt.req, filters, bal, ref, defaultFees())
			assertPaperErr(t, err, tt.wantErr)
			if tt.wantErr != nil {
				return
			}
			if got.Fill != nil || got.Rest == nil {
				t.Fatalf("placement = %+v, want a rest and no fill", got)
			}
			if got.Rest.LockAsset != tt.lockAsset {
				t.Errorf("LockAsset = %q, want %q", got.Rest.LockAsset, tt.lockAsset)
			}
			eqDec(t, "LockAmount", got.Rest.LockAmount, d(tt.lockAmt))
		})
	}
}

func TestStopTriggers(t *testing.T) {
	t.Parallel()

	const accepted = int64(1_000)
	at := func(price string) PriceSample { return PriceSample{Price: d(price), EventTime: accepted + 1} }

	tests := []struct {
		name  string
		typ   OrderType
		side  Side
		stop  string
		s     PriceSample
		fires bool
	}{
		{name: "SL SELL touch", typ: TypeStopLossLimit, side: SideSell, stop: "95", s: at("95"), fires: true},
		{name: "SL SELL through", typ: TypeStopLossLimit, side: SideSell, stop: "95", s: at("94.99"), fires: true},
		{name: "SL SELL above", typ: TypeStopLossLimit, side: SideSell, stop: "95", s: at("95.01")},
		{name: "SL BUY touch", typ: TypeStopLossLimit, side: SideBuy, stop: "110", s: at("110"), fires: true},
		{name: "SL BUY below", typ: TypeStopLossLimit, side: SideBuy, stop: "110", s: at("109.99")},
		{name: "TP SELL touch", typ: TypeTakeProfitLimit, side: SideSell, stop: "110", s: at("110"), fires: true},
		{name: "TP SELL below", typ: TypeTakeProfitLimit, side: SideSell, stop: "110", s: at("109.99")},
		{name: "TP BUY touch", typ: TypeTakeProfitLimit, side: SideBuy, stop: "90", s: at("90"), fires: true},
		{name: "TP BUY above", typ: TypeTakeProfitLimit, side: SideBuy, stop: "90", s: at("90.01")},
		{name: "sample at acceptance time does not count", typ: TypeStopLossLimit, side: SideSell, stop: "95", s: PriceSample{Price: d("90"), EventTime: accepted}},
		{name: "older sample does not count", typ: TypeStopLossLimit, side: SideSell, stop: "95", s: PriceSample{Price: d("90"), EventTime: accepted - 1}},
		{name: "non-positive sample never triggers", typ: TypeTakeProfitLimit, side: SideBuy, stop: "90", s: at("0")},
		{name: "a limit type never triggers", typ: TypeLimit, side: SideSell, stop: "95", s: at("90")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := StopTriggers(tt.typ, tt.side, d(tt.stop), accepted, tt.s); got != tt.fires {
				t.Errorf("StopTriggers = %v, want %v", got, tt.fires)
			}
		})
	}
}

func TestTrailingStop_Track(t *testing.T) {
	t.Parallel()

	type step struct {
		price string
		fires bool
	}
	tests := []struct {
		name  string
		stop  TrailingStop
		steps []step
		// wantExtreme is the tracked extreme after the last step ("" = still inactive).
		wantExtreme string
	}{
		{
			// Spec: "Trailing sell follows the price up" — 118.80 <= 120 * 0.99.
			name:        "spec trailing sell",
			stop:        TrailingStop{Type: TypeStopLossLimit, Side: SideSell, Delta: 100},
			steps:       []step{{"100.00", false}, {"120.00", false}, {"118.80", true}},
			wantExtreme: "120",
		},
		{
			name:        "trailing sell just above the threshold does not trigger",
			stop:        TrailingStop{Type: TypeStopLossLimit, Side: SideSell, Delta: 100},
			steps:       []step{{"100.00", false}, {"120.00", false}, {"118.81", false}},
			wantExtreme: "120",
		},
		{
			// The seeding sample never triggers, even when a later price equals the threshold of
			// a lower seed: 100 seeds, 99 is exactly 100 * 0.99 and triggers on the NEXT sample.
			name:        "seeding sample cannot trigger",
			stop:        TrailingStop{Type: TypeStopLossLimit, Side: SideSell, Delta: 100},
			steps:       []step{{"99.00", false}, {"98.01", true}},
			wantExtreme: "99",
		},
		{
			// With an activation price the trailing order diverges from a plain stop: the sample
			// that first meets the stop condition (95 <= 95) activates and seeds, but does not
			// trigger, and 94.50 is above 95 * 0.99 = 94.05.
			name:        "activation price seeds without triggering",
			stop:        TrailingStop{Type: TypeStopLossLimit, Side: SideSell, StopPrice: d("95"), Delta: 100},
			steps:       []step{{"100.00", false}, {"95.00", false}, {"94.50", false}, {"94.05", true}},
			wantExtreme: "95",
		},
		{
			name:        "activation price not yet met keeps tracking off",
			stop:        TrailingStop{Type: TypeStopLossLimit, Side: SideSell, StopPrice: d("95"), Delta: 100},
			steps:       []step{{"100.00", false}, {"120.00", false}, {"96.00", false}},
			wantExtreme: "",
		},
		{
			name:        "take-profit sell activates on a rise and trails the high",
			stop:        TrailingStop{Type: TypeTakeProfitLimit, Side: SideSell, StopPrice: d("110"), Delta: 200},
			steps:       []step{{"105", false}, {"110", false}, {"115", false}, {"112.70", true}},
			wantExtreme: "115",
		},
		{
			name:        "trailing buy follows the price down",
			stop:        TrailingStop{Type: TypeStopLossLimit, Side: SideBuy, Delta: 100},
			steps:       []step{{"100", false}, {"80", false}, {"80.79", false}, {"80.80", true}},
			wantExtreme: "80",
		},
		{
			name:        "take-profit buy activates on a fall",
			stop:        TrailingStop{Type: TypeTakeProfitLimit, Side: SideBuy, StopPrice: d("90"), Delta: 1000},
			steps:       []step{{"95", false}, {"90", false}, {"85", false}, {"93.50", true}},
			wantExtreme: "85",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.stop.AcceptedPriceTime = 1_000
			var st TrailingState
			for i, s := range tt.steps {
				next, fired := tt.stop.Track(st, PriceSample{Price: d(s.price), EventTime: int64(2_000 + i*1_000)})
				if fired != s.fires {
					t.Fatalf("step %d (%s): fired = %v, want %v", i, s.price, fired, s.fires)
				}
				st = next
			}
			if tt.wantExtreme == "" {
				if st.Active() {
					t.Fatalf("state %+v, want inactive", st)
				}
				return
			}
			eqDec(t, "Extreme", st.Extreme, d(tt.wantExtreme))
		})
	}
}

func TestTrailingStop_TrackIgnoresStaleSamples(t *testing.T) {
	t.Parallel()

	stop := TrailingStop{Type: TypeStopLossLimit, Side: SideSell, Delta: 100, AcceptedPriceTime: 1_000}
	if st, _ := stop.Track(TrailingState{}, PriceSample{Price: d("100"), EventTime: 1_000}); st.Active() {
		t.Fatal("a sample at the acceptance time started tracking")
	}
	st, _ := stop.Track(TrailingState{}, PriceSample{Price: d("100"), EventTime: 2_000})
	st, _ = stop.Track(st, PriceSample{Price: d("120"), EventTime: 3_000})

	// A replayed older sample can neither move the extreme back nor trigger.
	next, fired := stop.Track(st, PriceSample{Price: d("90"), EventTime: 2_500})
	if fired || !next.Extreme.Equal(d("120")) || next.ExtremeTime != 3_000 {
		t.Fatalf("stale sample changed state to %+v (fired %v)", next, fired)
	}
	// Nor can a sample at the extreme's own time.
	if stop.Triggers(st, PriceSample{Price: d("1"), EventTime: 3_000}) {
		t.Fatal("the sample that set the extreme triggered")
	}
}

func TestTrailingStop_MoreExtreme(t *testing.T) {
	t.Parallel()

	sell := TrailingStop{Side: SideSell}
	buy := TrailingStop{Side: SideBuy}
	hi := TrailingState{ActivatedAt: 1, Extreme: d("120"), ExtremeTime: 2}
	lo := TrailingState{ActivatedAt: 1, Extreme: d("100"), ExtremeTime: 3}
	if !sell.MoreExtreme(hi, lo) || sell.MoreExtreme(lo, hi) || sell.MoreExtreme(hi, hi) {
		t.Error("SELL: higher must be more extreme, strictly")
	}
	if !buy.MoreExtreme(lo, hi) || buy.MoreExtreme(hi, lo) {
		t.Error("BUY: lower must be more extreme")
	}
	if !sell.MoreExtreme(hi, TrailingState{}) || sell.MoreExtreme(TrailingState{}, hi) {
		t.Error("an active state must beat an inactive one")
	}
}

func TestTakerFill(t *testing.T) {
	t.Parallel()

	tick := d("0.01")
	tests := []struct {
		name               string
		side               Side
		limit, sample, qty string
		wantPrice, wantFee string
	}{
		// Spec: "Triggered stop that is marketable fills as taker" — 110.50 plus 5 bps is
		// 110.55525, rounded up to 110.56, under the 112.00 cap.
		{name: "spec stop buy", side: SideBuy, limit: "112.00", sample: "110.50", qty: "1", wantPrice: "110.56", wantFee: "0.11056"},
		{name: "buy capped at the limit", side: SideBuy, limit: "112.00", sample: "111.98", qty: "1", wantPrice: "112", wantFee: "0.112"},
		{name: "sell slipped down", side: SideSell, limit: "90.00", sample: "94.00", qty: "2", wantPrice: "93.95", wantFee: "0.1879"},
		{name: "sell floored at the limit", side: SideSell, limit: "93.99", sample: "94.00", qty: "1", wantPrice: "93.99", wantFee: "0.09399"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := PriceSample{Price: d(tt.sample), EventTime: 7}
			f := TakerFill(tt.side, d(tt.limit), d(tt.qty), s, tick, defaultFees())
			eqDec(t, "Price", f.Price, d(tt.wantPrice))
			eqDec(t, "Fee", f.Fee, d(tt.wantFee))
			if f.Liquidity != LiquidityTaker || f.ReferenceTime != 7 || !f.ReferencePrice.Equal(s.Price) {
				t.Errorf("fill = %+v, want a taker fill referencing the sample", f)
			}
			if tt.side == SideBuy {
				lock := RestLock(SideBuy, "BTC", d(tt.limit), d(tt.qty), defaultFees())
				if cost := f.buyCost(); cost.GreaterThan(lock.LockAmount) {
					t.Errorf("buy cost %s exceeds the lock %s it is charged against", cost, lock.LockAmount)
				}
			}
		})
	}
}
