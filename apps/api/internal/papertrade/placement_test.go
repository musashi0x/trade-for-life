package papertrade

import (
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/shopspring/decimal"
)

// defaultFees are the design defaults: 0.1% both sides, 5 bps slippage.
func defaultFees() FeeSchedule {
	return FeeSchedule{Maker: d("0.001"), Taker: d("0.001"), SlippageBps: 5}
}

func TestPlanPlacement(t *testing.T) {
	t.Parallel()

	const refTime = int64(1_700_000_000_000)
	ref := func(price string) PriceSample { return PriceSample{Price: d(price), EventTime: refTime} }
	usdt := func(free string) Balances { return Balances{QuoteAsset: {Free: d(free)}} }
	btc := func(free, locked string) Balances {
		return Balances{"BTC": {Free: d(free), Locked: d(locked)}, QuoteAsset: {Free: d("1000")}}
	}
	with := func(mut func(*Filters)) Filters {
		f := btcFilters()
		mut(&f)
		return f
	}

	type wantFill struct {
		price, qty, quote, fee, rate string
		liq                          Liquidity
	}
	type wantRest struct {
		asset, amount string
	}

	tests := []struct {
		name     string
		req      OrderRequest
		filters  Filters
		bal      Balances
		ref      PriceSample
		fees     FeeSchedule
		wantErr  error
		wantFill *wantFill
		wantRest *wantRest
		wantQty  string
	}{
		// Market orders.
		{
			// Spec: "Market buy fill price" — 100.00 at 5 bps fills at 100.05 with a 0.1% taker fee.
			name: "market buy pads by slippage", req: marketReq(SideBuy, "1"),
			bal: usdt("1000"), ref: ref("100.00"),
			wantFill: &wantFill{price: "100.05", qty: "1", quote: "100.05", fee: "0.10005", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "market sell pads by slippage", req: marketReq(SideSell, "1"),
			bal: btc("1", "0"), ref: ref("100.00"),
			wantFill: &wantFill{price: "99.95", qty: "1", quote: "99.95", fee: "0.09995", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "market buy rounds up to tick", req: marketReq(SideBuy, "1"),
			bal: usdt("1000"), ref: ref("100.01"),
			wantFill: &wantFill{price: "100.07", qty: "1", quote: "100.07", fee: "0.10007", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "market sell rounds down to tick", req: marketReq(SideSell, "1"),
			bal: btc("1", "0"), ref: ref("100.01"),
			wantFill: &wantFill{price: "99.95", qty: "1", quote: "99.95", fee: "0.09995", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "zero slippage fills at reference", req: marketReq(SideBuy, "2"),
			bal: usdt("1000"), ref: ref("100"), fees: FeeSchedule{Maker: d("0.001"), Taker: d("0.002")},
			wantFill: &wantFill{price: "100", qty: "2", quote: "200", fee: "0.4", rate: "0.002", liq: LiquidityTaker},
			wantQty:  "2",
		},
		{
			// 100 / (100.05 * 1.001) = 0.99850..., floored to the 0.001 step.
			name: "market buy by quote derives quantity", req: quoteReq("100"),
			bal: usdt("100"), ref: ref("100"),
			wantFill: &wantFill{price: "100.05", qty: "0.998", quote: "99.8499", fee: "0.0998499", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "0.998",
		},
		{
			name: "quote buys less than one step", req: quoteReq("0.05"),
			filters: with(func(f *Filters) { f.MinNotional = decimal.Zero }),
			bal:     usdt("100"), ref: ref("100"), wantErr: ErrInvalidQuantity,
		},
		{
			name: "quote below the minimum notional is rejected before pricing", req: quoteReq("1"),
			bal: usdt("100"), ref: ref("100"), wantErr: ErrMinNotional,
		},
		{
			name: "quote derived quantity below minimum", req: quoteReq("0.5"),
			filters: with(func(f *Filters) { f.MinQty, f.MinNotional = d("0.01"), decimal.Zero }),
			bal:     usdt("100"), ref: ref("100"), wantErr: ErrInvalidQuantity,
		},
		{
			name: "quote derived quantity above maximum", req: quoteReq("100"),
			filters: with(func(f *Filters) { f.MaxQty = d("0.5") }),
			bal:     usdt("100"), ref: ref("100"), wantErr: ErrInvalidQuantity,
		},
		{
			name: "quote derived notional below minimum", req: quoteReq("4"),
			bal: usdt("100"), ref: ref("100"), wantErr: ErrMinNotional,
		},
		{
			name: "market notional checked at fill price", req: marketReq(SideBuy, "0.049"),
			bal: usdt("100"), ref: ref("100"), wantErr: ErrMinNotional,
		},
		{
			name: "market buy cannot afford fee", req: marketReq(SideBuy, "1"),
			bal: usdt("100.05"), ref: ref("100"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "market buy affords exactly cost plus fee", req: marketReq(SideBuy, "1"),
			bal: usdt("100.15005"), ref: ref("100"),
			wantFill: &wantFill{price: "100.05", qty: "1", quote: "100.05", fee: "0.10005", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "market sell ignores locked base", req: marketReq(SideSell, "1"),
			bal: btc("0.5", "1"), ref: ref("100"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "nil balances cannot fund anything", req: marketReq(SideBuy, "1"),
			bal: nil, ref: ref("100"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "no reference price", req: marketReq(SideBuy, "1"),
			bal: usdt("1000"), ref: PriceSample{}, wantErr: ErrPriceUnavailable,
		},
		{
			name: "negative reference price", req: marketReq(SideBuy, "1"),
			bal: usdt("1000"), ref: ref("-1"), wantErr: ErrPriceUnavailable,
		},
		{
			name: "sell price floors to zero ticks", req: marketReq(SideSell, "1"),
			filters: with(func(f *Filters) { f.MinNotional = decimal.Zero }),
			bal:     btc("1", "0"), ref: ref("0.01"), wantErr: ErrPriceUnavailable,
		},

		// Marketable limits fill now as takers, never worse than the limit.
		{
			// Spec: "Marketable limit on placement" — limit 105 against 100 fills at 100.05.
			name: "marketable limit buy fills at slipped reference", req: limitReq(SideBuy, "105", "1"),
			bal: usdt("1000"), ref: ref("100.00"),
			wantFill: &wantFill{price: "100.05", qty: "1", quote: "100.05", fee: "0.10005", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "marketable limit buy capped at limit", req: limitReq(SideBuy, "100.03", "1"),
			bal: usdt("1000"), ref: ref("100.00"),
			wantFill: &wantFill{price: "100.03", qty: "1", quote: "100.03", fee: "0.10003", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "marketable limit sell fills at slipped reference", req: limitReq(SideSell, "95", "1"),
			bal: btc("1", "0"), ref: ref("100"),
			wantFill: &wantFill{price: "99.95", qty: "1", quote: "99.95", fee: "0.09995", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "marketable limit sell capped at limit", req: limitReq(SideSell, "99.98", "1"),
			bal: btc("1", "0"), ref: ref("100"),
			wantFill: &wantFill{price: "99.98", qty: "1", quote: "99.98", fee: "0.09998", rate: "0.001", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "marketable limit uses taker rate", req: limitReq(SideBuy, "105", "1"),
			bal: usdt("1000"), ref: ref("100"), fees: FeeSchedule{Maker: d("0.0005"), Taker: d("0.002"), SlippageBps: 5},
			wantFill: &wantFill{price: "100.05", qty: "1", quote: "100.05", fee: "0.2001", rate: "0.002", liq: LiquidityTaker},
			wantQty:  "1",
		},
		{
			name: "marketable limit buy unaffordable", req: limitReq(SideBuy, "105", "1"),
			bal: usdt("100"), ref: ref("100"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "marketable limit sell unaffordable", req: limitReq(SideSell, "95", "1"),
			bal: btc("0.999", "0"), ref: ref("100"), wantErr: ErrInsufficientBalance,
		},

		// Resting limits lock funds.
		{
			// Spec: "Limit buy locks funds" — cost plus the maximum fee.
			name: "limit buy rests and locks cost plus fee", req: limitReq(SideBuy, "99", "1"),
			bal: usdt("1000"), ref: ref("100"),
			wantRest: &wantRest{asset: QuoteAsset, amount: "99.099"}, wantQty: "1",
		},
		{
			name: "limit at the market rests", req: limitReq(SideBuy, "100", "1"),
			bal: usdt("1000"), ref: ref("100"),
			wantRest: &wantRest{asset: QuoteAsset, amount: "100.1"}, wantQty: "1",
		},
		{
			name: "limit buy lock uses the larger fee rate", req: limitReq(SideBuy, "99", "1"),
			bal: usdt("1000"), ref: ref("100"), fees: FeeSchedule{Maker: d("0.0005"), Taker: d("0.002"), SlippageBps: 5},
			wantRest: &wantRest{asset: QuoteAsset, amount: "99.198"}, wantQty: "1",
		},
		{
			name: "limit sell rests and locks base", req: limitReq(SideSell, "110", "0.5"),
			bal: btc("0.5", "0"), ref: ref("100"),
			wantRest: &wantRest{asset: "BTC", amount: "0.5"}, wantQty: "0.5",
		},
		{
			// Spec: "Insufficient USDT" — 100 free cannot cover a 100 USDT buy plus fee.
			name: "limit buy cannot cover fee", req: limitReq(SideBuy, "100", "1"),
			bal: usdt("100"), ref: ref("100.5"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "limit buy ignores locked USDT", req: limitReq(SideBuy, "99", "1"),
			bal: Balances{QuoteAsset: {Free: d("50"), Locked: d("1000")}}, ref: ref("100"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "limit sell ignores locked base", req: limitReq(SideSell, "110", "1"),
			bal: btc("0.5", "1"), ref: ref("100"), wantErr: ErrInsufficientBalance,
		},
		{
			name: "resting limit still needs a reference price", req: limitReq(SideBuy, "99", "1"),
			bal: usdt("1000"), ref: PriceSample{EventTime: refTime}, wantErr: ErrPriceUnavailable,
		},
		{
			// 0.00001234 * 1.23456789 = 0.0000152345677626; its 0.1% fee has 19
			// fractional digits and must round up to Scale, never down.
			name: "lock fee rounds up to storage scale",
			req: OrderRequest{
				Symbol: "XUSDT", BaseAsset: "X", Side: SideBuy, Type: TypeLimit,
				Price: d("0.00001234"), Quantity: d("1.23456789"),
			},
			filters: Filters{TickSize: d("0.00000001"), StepSize: d("0.00000001")},
			bal:     usdt("1"), ref: ref("0.00002"),
			wantRest: &wantRest{asset: QuoteAsset, amount: "0.000015249802330363"}, wantQty: "1.23456789",
		},

		// Validation runs first.
		{
			name: "validation errors pass through", req: limitReq(SideBuy, "100.005", "1"),
			bal: usdt("1000"), ref: ref("100"), wantErr: ErrInvalidPrice,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			filters := tt.filters
			if filters == (Filters{}) {
				filters = btcFilters()
			}
			fees := tt.fees
			if fees == (FeeSchedule{}) {
				fees = defaultFees()
			}
			before := tt.bal.Clone()

			got, err := PlanPlacement(tt.req, filters, tt.bal, tt.ref, fees)
			assertBalancesEqual(t, "input balances", tt.bal, before)
			assertPaperErr(t, err, tt.wantErr)
			if tt.wantErr != nil {
				return
			}

			eqDec(t, "Placement.Quantity", got.Quantity, d(tt.wantQty))
			if (got.Fill == nil) == (got.Rest == nil) {
				t.Fatalf("Placement has Fill=%v Rest=%v, want exactly one", got.Fill, got.Rest)
			}
			if tt.wantFill != nil {
				if got.Fill == nil {
					t.Fatalf("Placement.Fill = nil, want a fill; Rest = %+v", *got.Rest)
				}
				f := got.Fill
				if f.Side != tt.req.Side || f.Liquidity != tt.wantFill.liq {
					t.Errorf("Fill side/liquidity = %s/%s, want %s/%s", f.Side, f.Liquidity, tt.req.Side, tt.wantFill.liq)
				}
				eqDec(t, "Fill.Price", f.Price, d(tt.wantFill.price))
				eqDec(t, "Fill.Quantity", f.Quantity, d(tt.wantFill.qty))
				eqDec(t, "Fill.QuoteAmount", f.QuoteAmount, d(tt.wantFill.quote))
				eqDec(t, "Fill.Fee", f.Fee, d(tt.wantFill.fee))
				eqDec(t, "Fill.FeeRate", f.FeeRate, d(tt.wantFill.rate))
				eqDec(t, "Fill.ReferencePrice", f.ReferencePrice, tt.ref.Price)
				if f.ReferenceTime != tt.ref.EventTime {
					t.Errorf("Fill.ReferenceTime = %d, want %d", f.ReferenceTime, tt.ref.EventTime)
				}
			}
			if tt.wantRest != nil {
				if got.Rest == nil {
					t.Fatalf("Placement.Rest = nil, want a rest; Fill = %+v", *got.Fill)
				}
				if got.Rest.LockAsset != tt.wantRest.asset {
					t.Errorf("Rest.LockAsset = %q, want %q", got.Rest.LockAsset, tt.wantRest.asset)
				}
				eqDec(t, "Rest.LockAmount", got.Rest.LockAmount, d(tt.wantRest.amount))
			}
		})
	}
}

func TestPlanPlacement_invalidFeeSchedule(t *testing.T) {
	t.Parallel()

	_, err := PlanPlacement(
		marketReq(SideBuy, "1"),
		btcFilters(),
		Balances{QuoteAsset: {Free: d("1000")}},
		PriceSample{Price: d("100"), EventTime: 1},
		FeeSchedule{Maker: d("0.001"), Taker: d("-0.001")},
	)
	if err == nil {
		t.Fatal("PlanPlacement with a negative taker fee succeeded, want an error")
	}
	var pe *Error
	if errors.As(err, &pe) {
		t.Errorf("error = %v is a client error, want a plain server fault", err)
	}
}

// TestPlanPlacement_quoteQuantityNeverOverspends checks that the derived quantity is
// the largest step multiple whose notional plus taker fee fits in the quote: buying one
// step more would overspend, and the chosen quantity never does (before the fee is
// rounded to Scale).
func TestPlanPlacement_quoteQuantityNeverOverspends(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(7, 11))
	filters := Filters{TickSize: d("0.01"), StepSize: d("0.00001"), MinQty: d("0.00001")}
	fees := FeeSchedule{Maker: d("0.001"), Taker: d("0.00075"), SlippageBps: 3}
	one := decimal.NewFromInt(1)

	for range 500 {
		quote := decimal.New(rng.Int64N(1_000_000)+1, -2) // 0.01 .. 10000.00
		ref := decimal.New(rng.Int64N(10_000_000)+1, -2)  // 0.01 .. 100000.00
		req := OrderRequest{Symbol: "BTCUSDT", BaseAsset: "BTC", Side: SideBuy, Type: TypeMarket, QuoteQuantity: quote}

		got, err := PlanPlacement(req, filters, Balances{QuoteAsset: {Free: d("1000000")}}, PriceSample{Price: ref, EventTime: 1}, fees)
		if errors.Is(err, ErrInvalidQuantity) {
			continue // the quote buys less than one step
		}
		if err != nil {
			t.Fatalf("quote %s ref %s: unexpected error %v", quote, ref, err)
		}
		perUnit := got.Fill.Price.Mul(one.Add(fees.Taker))
		if spent := got.Quantity.Mul(perUnit); spent.GreaterThan(quote) {
			t.Fatalf("quote %s ref %s: quantity %s costs %s, more than the quote", quote, ref, got.Quantity, spent)
		}
		if next := got.Quantity.Add(filters.StepSize).Mul(perUnit); !next.GreaterThan(quote) {
			t.Fatalf("quote %s ref %s: quantity %s leaves a whole step unspent", quote, ref, got.Quantity)
		}
	}
}
