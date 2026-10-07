package papertrade

import (
	"testing"

	"github.com/shopspring/decimal"
)

func TestTriggers(t *testing.T) {
	t.Parallel()

	const accepted = int64(1_000)
	sample := func(price string, at int64) PriceSample { return PriceSample{Price: d(price), EventTime: at} }

	tests := []struct {
		name  string
		side  Side
		limit string
		s     PriceSample
		want  bool
	}{
		// Spec: "Touch does not fill" and "Trade-through fills".
		{name: "buy touch does not fill", side: SideBuy, limit: "50.00", s: sample("50.00", 2_000), want: false},
		{name: "buy trade through fills", side: SideBuy, limit: "50.00", s: sample("49.99", 2_000), want: true},
		{name: "buy above limit", side: SideBuy, limit: "50.00", s: sample("50.01", 2_000), want: false},
		{name: "sell touch does not fill", side: SideSell, limit: "50.00", s: sample("50.00", 2_000), want: false},
		{name: "sell trade through fills", side: SideSell, limit: "50.00", s: sample("50.01", 2_000), want: true},
		{name: "sell below limit", side: SideSell, limit: "50.00", s: sample("49.99", 2_000), want: false},

		// Spec: "Orders placed after a price are not matched against it".
		{name: "sample at accepted time is ignored", side: SideBuy, limit: "50.00", s: sample("49.00", accepted), want: false},
		{name: "older sample is ignored", side: SideBuy, limit: "50.00", s: sample("49.00", accepted-1), want: false},
		{name: "sell older sample is ignored", side: SideSell, limit: "50.00", s: sample("51.00", accepted-500), want: false},
		{name: "first newer sample counts", side: SideSell, limit: "50.00", s: sample("51.00", accepted+1), want: true},

		{name: "unknown side never triggers", side: "HOLD", limit: "50.00", s: sample("1", 2_000), want: false},
		{name: "zero price sample never triggers", side: SideBuy, limit: "50.00", s: PriceSample{EventTime: 2_000}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := Triggers(tt.side, d(tt.limit), accepted, tt.s); got != tt.want {
				t.Errorf("Triggers(%s, %s, %d, %s@%d) = %v, want %v",
					tt.side, tt.limit, accepted, tt.s.Price, tt.s.EventTime, got, tt.want)
			}
		})
	}
}

func TestMakerFill(t *testing.T) {
	t.Parallel()

	fees := FeeSchedule{Maker: d("0.0005"), Taker: d("0.001"), SlippageBps: 5}
	tests := []struct {
		name                 string
		side                 Side
		limit, qty, samplePx string
		wantQuote, wantFee   string
	}{
		{name: "buy fills at limit not sample", side: SideBuy, limit: "50.00", qty: "2", samplePx: "49.99", wantQuote: "100", wantFee: "0.05"},
		{name: "sell fills at limit not sample", side: SideSell, limit: "50.00", qty: "2", samplePx: "50.50", wantQuote: "100", wantFee: "0.05"},
		{name: "fee rounds up to scale", side: SideBuy, limit: "0.00001234", qty: "1.23456789", samplePx: "0.00001", wantQuote: "0.0000152345677626", wantFee: "0.000000007617283882"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := PriceSample{Price: d(tt.samplePx), EventTime: 42}
			got := MakerFill(tt.side, d(tt.limit), d(tt.qty), s, fees)

			if got.Side != tt.side || got.Liquidity != LiquidityMaker {
				t.Errorf("side/liquidity = %s/%s, want %s/%s", got.Side, got.Liquidity, tt.side, LiquidityMaker)
			}
			eqDec(t, "Price", got.Price, d(tt.limit))
			eqDec(t, "Quantity", got.Quantity, d(tt.qty))
			eqDec(t, "QuoteAmount", got.QuoteAmount, d(tt.wantQuote))
			eqDec(t, "Fee", got.Fee, d(tt.wantFee))
			eqDec(t, "FeeRate", got.FeeRate, fees.Maker)
			eqDec(t, "ReferencePrice", got.ReferencePrice, s.Price)
			if got.ReferenceTime != s.EventTime {
				t.Errorf("ReferenceTime = %d, want %d", got.ReferenceTime, s.EventTime)
			}
		})
	}
}

func TestLockFunds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		bal        Balances
		asset      string
		amount     string
		wantErr    error
		wantPlain  bool
		wantFree   string
		wantLocked string
	}{
		{name: "locks from free", bal: Balances{"BTC": {Free: d("2"), Locked: d("1")}}, asset: "BTC", amount: "0.5", wantFree: "1.5", wantLocked: "1.5"},
		{name: "locks all free", bal: Balances{"BTC": {Free: d("2")}}, asset: "BTC", amount: "2", wantFree: "0", wantLocked: "2"},
		{name: "zero is a no-op", bal: Balances{"BTC": {Free: d("2")}}, asset: "BTC", amount: "0", wantFree: "2", wantLocked: "0"},
		{name: "more than free", bal: Balances{"BTC": {Free: d("1"), Locked: d("5")}}, asset: "BTC", amount: "1.1", wantErr: ErrInsufficientBalance},
		{name: "missing asset", bal: Balances{}, asset: "BTC", amount: "1", wantErr: ErrInsufficientBalance},
		{name: "nil balances", bal: nil, asset: "BTC", amount: "1", wantErr: ErrInsufficientBalance},
		{name: "negative amount", bal: Balances{"BTC": {Free: d("1")}}, asset: "BTC", amount: "-1", wantPlain: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			before := tt.bal.Clone()
			got, err := LockFunds(tt.bal, tt.asset, d(tt.amount))
			assertBalancesEqual(t, "input balances", tt.bal, before)
			if tt.wantPlain {
				assertPlainErr(t, err)
				return
			}
			assertPaperErr(t, err, tt.wantErr)
			if tt.wantErr != nil {
				return
			}
			eqDec(t, "Free", got.Get(tt.asset).Free, d(tt.wantFree))
			eqDec(t, "Locked", got.Get(tt.asset).Locked, d(tt.wantLocked))
		})
	}
}

func TestReleaseLock(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		bal        Balances
		asset      string
		amount     string
		wantErr    error
		wantPlain  bool
		wantFree   string
		wantLocked string
	}{
		// Spec: "Cancel releases funds".
		{name: "releases to free", bal: Balances{QuoteAsset: {Free: d("10"), Locked: d("100.1")}}, asset: QuoteAsset, amount: "100.1", wantFree: "110.1", wantLocked: "0"},
		{name: "partial release", bal: Balances{"BTC": {Free: d("1"), Locked: d("3")}}, asset: "BTC", amount: "1", wantFree: "2", wantLocked: "2"},
		{name: "more than locked", bal: Balances{"BTC": {Free: d("100"), Locked: d("1")}}, asset: "BTC", amount: "1.5", wantErr: ErrInsufficientBalance},
		{name: "nil balances", bal: nil, asset: "BTC", amount: "1", wantErr: ErrInsufficientBalance},
		{name: "negative amount", bal: Balances{"BTC": {Locked: d("1")}}, asset: "BTC", amount: "-1", wantPlain: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			before := tt.bal.Clone()
			got, err := ReleaseLock(tt.bal, tt.asset, d(tt.amount))
			assertBalancesEqual(t, "input balances", tt.bal, before)
			if tt.wantPlain {
				assertPlainErr(t, err)
				return
			}
			assertPaperErr(t, err, tt.wantErr)
			if tt.wantErr != nil {
				return
			}
			eqDec(t, "Free", got.Get(tt.asset).Free, d(tt.wantFree))
			eqDec(t, "Locked", got.Get(tt.asset).Locked, d(tt.wantLocked))
		})
	}
}

func TestApplyFill(t *testing.T) {
	t.Parallel()

	fill := func(side Side, price, qty, fee string) FillPlan {
		p, q := d(price), d(qty)
		return FillPlan{
			Side: side, Price: p, Quantity: q, QuoteAmount: p.Mul(q), Fee: d(fee),
			FeeRate: decimal.Zero, Liquidity: LiquidityTaker,
		}
	}
	bals := func(usdtFree, usdtLocked, btcFree, btcLocked string) Balances {
		return Balances{
			QuoteAsset: {Free: d(usdtFree), Locked: d(usdtLocked)},
			"BTC":      {Free: d(btcFree), Locked: d(btcLocked)},
		}
	}
	type want struct {
		usdtFree, usdtLocked, btcFree, btcLocked string
		avg, realized                            string
	}

	tests := []struct {
		name         string
		bal          Balances
		pos          Position
		base         string
		fill         FillPlan
		lockedAsset  string
		lockedAmount string
		wantErr      error
		wantPlain    bool
		want         want
	}{
		{
			name: "first buy sets cost basis including fee",
			bal:  bals("1000", "0", "0", "0"), base: "BTC", fill: fill(SideBuy, "100", "1", "0.1"),
			want: want{usdtFree: "899.9", usdtLocked: "0", btcFree: "1", btcLocked: "0", avg: "100.1", realized: "0"},
		},
		{
			name: "buy averages over free and locked holdings",
			bal:  bals("1000", "0", "0", "1"), pos: Position{AvgCost: d("100")}, base: "BTC",
			fill: fill(SideBuy, "200", "1", "0"),
			want: want{usdtFree: "800", usdtLocked: "0", btcFree: "1", btcLocked: "1", avg: "150", realized: "0"},
		},
		{
			name: "average cost rounds to storage scale",
			bal:  bals("1000", "0", "1", "0"), pos: Position{AvgCost: d("100")}, base: "BTC",
			fill: fill(SideBuy, "100.01", "2", "0"),
			want: want{usdtFree: "799.98", usdtLocked: "0", btcFree: "3", btcLocked: "0", avg: "100.006666666666666667", realized: "0"},
		},
		{
			// Spec: "Trade-through fills" — locked USDT is released, fee charged, base credited.
			name: "resting buy releases its whole lock and keeps the surplus",
			bal:  bals("0", "100.1", "0", "0"), base: "BTC",
			fill:        FillPlan{Side: SideBuy, Price: d("100"), Quantity: d("1"), QuoteAmount: d("100"), Fee: d("0.05"), Liquidity: LiquidityMaker},
			lockedAsset: QuoteAsset, lockedAmount: "100.1",
			want: want{usdtFree: "0.05", usdtLocked: "0", btcFree: "1", btcLocked: "0", avg: "100.05", realized: "0"},
		},
		{
			// Spec: "Sell fee deducted from proceeds" — 1000 notional at 0.1% credits 999.
			name: "sell credits proceeds net of fee",
			bal:  bals("0", "0", "10", "0"), pos: Position{AvgCost: d("90")}, base: "BTC",
			fill: newFill(SideSell, d("100"), d("10"), d("0.001"), LiquidityTaker, PriceSample{}),
			want: want{usdtFree: "999", usdtLocked: "0", btcFree: "0", btcLocked: "0", avg: "0", realized: "99"},
		},
		{
			name: "partial sell keeps average cost",
			bal:  bals("0", "0", "2", "0"), pos: Position{AvgCost: d("150"), RealizedPnL: d("5")}, base: "BTC",
			fill: fill(SideSell, "140", "1", "0"),
			want: want{usdtFree: "140", usdtLocked: "0", btcFree: "1", btcLocked: "0", avg: "150", realized: "-5"},
		},
		{
			name: "selling free base while more is locked keeps average cost",
			bal:  bals("0", "0", "1", "1"), pos: Position{AvgCost: d("100")}, base: "BTC",
			fill: fill(SideSell, "110", "1", "0"),
			want: want{usdtFree: "110", usdtLocked: "0", btcFree: "0", btcLocked: "1", avg: "100", realized: "10"},
		},
		{
			name: "resting sell releases base lock and resets basis when flat",
			bal:  bals("5", "0", "0", "1"), pos: Position{AvgCost: d("100")}, base: "BTC",
			fill:        fill(SideSell, "110", "1", "0.11"),
			lockedAsset: "BTC", lockedAmount: "1",
			want: want{usdtFree: "114.89", usdtLocked: "0", btcFree: "0", btcLocked: "0", avg: "0", realized: "9.89"},
		},
		{
			name: "realized pnl rounds to storage scale",
			bal:  bals("0", "0", "3", "0"), pos: Position{AvgCost: d("100.006666666666666667")}, base: "BTC",
			fill: fill(SideSell, "100", "0.5", "0"),
			want: want{usdtFree: "50", usdtLocked: "0", btcFree: "2.5", btcLocked: "0", avg: "100.006666666666666667", realized: "-0.003333333333333334"},
		},

		// Overdraws leave inputs untouched.
		{
			name: "buy without enough free USDT", bal: bals("100", "1000", "0", "0"), base: "BTC",
			fill: fill(SideBuy, "100", "1", "0.1"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "sell without enough free base", bal: bals("0", "0", "0.5", "1"), base: "BTC",
			fill: fill(SideSell, "100", "1", "0"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "lock larger than locked balance", bal: bals("0", "50", "0", "0"), base: "BTC",
			fill: fill(SideBuy, "40", "1", "0"), lockedAsset: QuoteAsset, lockedAmount: "60",
			wantErr: ErrInsufficientBalance,
		},
		{
			name: "nil balances", bal: nil, base: "BTC",
			fill: fill(SideSell, "100", "1", "0"), wantErr: ErrInsufficientBalance,
		},

		// Malformed fills are server faults.
		{name: "empty base asset", bal: bals("1000", "0", "0", "0"), base: "", fill: fill(SideBuy, "1", "1", "0"), wantPlain: true},
		{name: "quote asset as base", bal: bals("1000", "0", "0", "0"), base: QuoteAsset, fill: fill(SideBuy, "1", "1", "0"), wantPlain: true},
		{name: "unknown side", bal: bals("1000", "0", "0", "0"), base: "BTC", fill: fill("HOLD", "1", "1", "0"), wantPlain: true},
		{name: "zero quantity", bal: bals("1000", "0", "0", "0"), base: "BTC", fill: fill(SideBuy, "1", "0", "0"), wantPlain: true},
		{name: "zero price", bal: bals("1000", "0", "0", "0"), base: "BTC", fill: fill(SideBuy, "0", "1", "0"), wantPlain: true},
		{name: "negative fee", bal: bals("1000", "0", "0", "0"), base: "BTC", fill: fill(SideBuy, "1", "1", "-0.1"), wantPlain: true},
		{
			name: "negative locked amount", bal: bals("1000", "0", "0", "0"), base: "BTC",
			fill: fill(SideBuy, "1", "1", "0"), lockedAsset: QuoteAsset, lockedAmount: "-1", wantPlain: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			locked := decimal.Zero
			if tt.lockedAmount != "" {
				locked = d(tt.lockedAmount)
			}
			before := tt.bal.Clone()

			gotBal, gotPos, err := ApplyFill(tt.bal, tt.pos, tt.base, tt.fill, tt.lockedAsset, locked)
			assertBalancesEqual(t, "input balances", tt.bal, before)
			if tt.wantPlain || tt.wantErr != nil {
				if tt.wantPlain {
					assertPlainErr(t, err)
				} else {
					assertPaperErr(t, err, tt.wantErr)
				}
				assertBalancesEqual(t, "returned balances on error", gotBal, before)
				eqDec(t, "returned AvgCost on error", gotPos.AvgCost, tt.pos.AvgCost)
				eqDec(t, "returned RealizedPnL on error", gotPos.RealizedPnL, tt.pos.RealizedPnL)
				return
			}
			if err != nil {
				t.Fatalf("ApplyFill error = %v, want nil", err)
			}

			eqDec(t, "USDT free", gotBal.Get(QuoteAsset).Free, d(tt.want.usdtFree))
			eqDec(t, "USDT locked", gotBal.Get(QuoteAsset).Locked, d(tt.want.usdtLocked))
			eqDec(t, "BTC free", gotBal.Get("BTC").Free, d(tt.want.btcFree))
			eqDec(t, "BTC locked", gotBal.Get("BTC").Locked, d(tt.want.btcLocked))
			eqDec(t, "AvgCost", gotPos.AvgCost, d(tt.want.avg))
			eqDec(t, "RealizedPnL", gotPos.RealizedPnL, d(tt.want.realized))
		})
	}
}

// TestApplyFill_sellFeeScenario is the spec's "Sell fee deducted from proceeds": a SELL
// of 1000 USDT notional at 0.1% records a 1 USDT fee and credits 999 USDT.
func TestApplyFill_sellFeeScenario(t *testing.T) {
	t.Parallel()

	fees := FeeSchedule{Maker: d("0.001"), Taker: d("0.001")}
	f := MakerFill(SideSell, d("100"), d("10"), PriceSample{Price: d("100.01"), EventTime: 2}, fees)
	eqDec(t, "QuoteAmount", f.QuoteAmount, d("1000"))
	eqDec(t, "Fee", f.Fee, d("1"))

	bal, _, err := ApplyFill(Balances{"BTC": {Free: d("10")}}, Position{AvgCost: d("90")}, "BTC", f, "", decimal.Zero)
	if err != nil {
		t.Fatalf("ApplyFill error = %v", err)
	}
	eqDec(t, "USDT credited", bal.Get(QuoteAsset).Free, d("999"))
}

// TestApplyFill_positionScenarios runs the spec's "Average cost after two buys" and
// "Realized PnL on sell" scenarios as one sequence, fees ignored.
func TestApplyFill_positionScenarios(t *testing.T) {
	t.Parallel()

	zeroFees := FeeSchedule{Maker: decimal.Zero, Taker: decimal.Zero}
	bal := Balances{QuoteAsset: {Free: d("1000")}}
	var pos Position

	steps := []struct {
		name            string
		side            Side
		price           string
		wantQty, wantAv string
		wantRealized    string
	}{
		{name: "buy 1 at 100", side: SideBuy, price: "100", wantQty: "1", wantAv: "100", wantRealized: "0"},
		{name: "buy 1 at 200", side: SideBuy, price: "200", wantQty: "2", wantAv: "150", wantRealized: "0"},
		{name: "sell 1 at 180", side: SideSell, price: "180", wantQty: "1", wantAv: "150", wantRealized: "30"},
	}

	for _, st := range steps {
		f := MakerFill(st.side, d(st.price), d("1"), PriceSample{Price: d(st.price), EventTime: 1}, zeroFees)
		var err error
		bal, pos, err = ApplyFill(bal, pos, "BTC", f, "", decimal.Zero)
		if err != nil {
			t.Fatalf("%s: ApplyFill error = %v", st.name, err)
		}
		eqDec(t, st.name+": quantity", bal.Get("BTC").Total(), d(st.wantQty))
		eqDec(t, st.name+": average cost", pos.AvgCost, d(st.wantAv))
		eqDec(t, st.name+": realized PnL", pos.RealizedPnL, d(st.wantRealized))
	}
	eqDec(t, "USDT after round trip", bal.Get(QuoteAsset).Free, d("880"))
}

func TestApplyFill_doesNotMutateInput(t *testing.T) {
	t.Parallel()

	in := Balances{QuoteAsset: {Free: d("10"), Locked: d("100.1")}}
	f := FillPlan{Side: SideBuy, Price: d("100"), Quantity: d("1"), QuoteAmount: d("100"), Fee: d("0.1")}

	out, _, err := ApplyFill(in, Position{}, "BTC", f, QuoteAsset, d("100.1"))
	if err != nil {
		t.Fatalf("ApplyFill error = %v", err)
	}
	if _, ok := in["BTC"]; ok {
		t.Error("ApplyFill added BTC to the input map")
	}
	eqDec(t, "input USDT locked", in[QuoteAsset].Locked, d("100.1"))
	eqDec(t, "output USDT free", out[QuoteAsset].Free, d("10"))

	out["ETH"] = Balance{Free: d("1")}
	if _, ok := in["ETH"]; ok {
		t.Error("output map aliases the input map")
	}
}
