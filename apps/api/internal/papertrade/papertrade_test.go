package papertrade

import (
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/shopspring/decimal"
)

// d parses a decimal literal; test inputs are constants, so a bad one is a test bug.
func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// eqDec compares by value. Decimals with equal values can differ in internal exponent,
// so == and reflect.DeepEqual are not usable on them.
func eqDec(t *testing.T, label string, got, want decimal.Decimal) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("%s = %s, want %s", label, got, want)
	}
}

// assertBalancesEqual compares two balance maps by value, treating a missing asset as a
// zero balance (the package's own contract), so nil and empty compare equal.
func assertBalancesEqual(t *testing.T, label string, got, want Balances) {
	t.Helper()
	keys := map[string]struct{}{}
	for k := range got {
		keys[k] = struct{}{}
	}
	for k := range want {
		keys[k] = struct{}{}
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		g, w := got.Get(k), want.Get(k)
		if !g.Free.Equal(w.Free) || !g.Locked.Equal(w.Locked) {
			t.Errorf("%s[%s] = %s/%s, want %s/%s", label, k, g.Free, g.Locked, w.Free, w.Locked)
		}
	}
}

// assertPaperErr checks err against a wanted sentinel, or that it is nil when want is
// nil. A non-nil result must be a *Error so the API can map it to a PAPER_* code.
func assertPaperErr(t *testing.T, err, want error) {
	t.Helper()
	if want == nil {
		if err != nil {
			t.Fatalf("error = %v, want nil", err)
		}
		return
	}
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("error %v is not a *Error", err)
	}
}

// assertPlainErr checks that err is a server fault: non-nil and not a client *Error.
func assertPlainErr(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want a server fault")
	}
	var pe *Error
	if errors.As(err, &pe) {
		t.Fatalf("error %v is a client *Error, want a plain server fault", err)
	}
}

func TestFeeSchedule_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		fees    FeeSchedule
		wantErr bool
	}{
		{name: "defaults", fees: defaultFees()},
		{name: "zero fees", fees: FeeSchedule{}},
		{name: "negative maker", fees: FeeSchedule{Maker: d("-0.001"), Taker: d("0.001")}, wantErr: true},
		{name: "negative taker", fees: FeeSchedule{Maker: d("0.001"), Taker: d("-0.001")}, wantErr: true},
		{name: "negative slippage", fees: FeeSchedule{SlippageBps: -1}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.fees.Validate()
			if tt.wantErr {
				assertPlainErr(t, err)
				return
			}
			if err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestBalances_Clone(t *testing.T) {
	t.Parallel()

	var nilBal Balances
	out := nilBal.Clone()
	out["BTC"] = Balance{Free: d("1")} // must not panic: a nil input still yields a writable map
	eqDec(t, "missing asset Free", nilBal.Get("ETH").Free, decimal.Zero)

	in := Balances{"BTC": {Free: d("1"), Locked: d("2")}}
	cp := in.Clone()
	cp["BTC"] = Balance{Free: d("9")}
	eqDec(t, "original Free after clone write", in["BTC"].Free, d("1"))
	eqDec(t, "Total", in.Get("BTC").Total(), d("3"))
}

// TestEngine_randomSequencesConserveFunds drives the engine the way the API and worker
// will — plan, lock, maker-fill, cancel — through a long seeded random sequence over
// several symbols, and checks after every step that:
//   - no free or locked balance is ever negative;
//   - USDT is conserved: start == USDT(free+locked) + Σ buy (quote+fee) − Σ sell (quote−fee);
//   - every base asset's holding equals Σ bought − Σ sold;
//   - every asset's locked balance equals the sum of its open orders' locks;
//   - a position with nothing held carries no cost basis.
//
// It also checks that each path (immediate fills both ways, rests, maker fills, cancels,
// rejections) actually ran, so a change that stops one from being reached fails loudly
// rather than shrinking the test's coverage silently.
func TestEngine_randomSequencesConserveFunds(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(1, 2))
	fees := FeeSchedule{Maker: d("0.0005"), Taker: d("0.001"), SlippageBps: 5}
	markets := []*simMarket{
		{base: "BTC", price: d("30000"), filters: Filters{TickSize: d("0.01"), StepSize: d("0.00001"), MinQty: d("0.00001"), MaxQty: d("9000"), MinNotional: d("5")}},
		{base: "ETH", price: d("2000"), filters: Filters{TickSize: d("0.01"), StepSize: d("0.0001"), MinQty: d("0.0001"), MaxQty: d("9000"), MinNotional: d("5")}},
		{base: "DOGE", price: d("0.08"), filters: Filters{TickSize: d("0.00001"), StepSize: d("1"), MinQty: d("1"), MinNotional: d("1")}},
	}

	start := d("10000")
	bal := Balances{QuoteAsset: {Free: start}}
	positions := map[string]Position{}
	var open []simOrder
	spent, received := decimal.Zero, decimal.Zero
	held := map[string]decimal.Decimal{}
	counts := map[string]int{}
	now := int64(1_700_000_000_000)

	book := func(base string, fill FillPlan, lockAsset string, lockAmount decimal.Decimal) {
		t.Helper()
		next, pos, err := ApplyFill(bal, positions[base], base, fill, lockAsset, lockAmount)
		if err != nil {
			t.Fatalf("ApplyFill(%s %s %s@%s) = %v; a planned fill must always apply",
				base, fill.Side, fill.Quantity, fill.Price, err)
		}
		bal, positions[base] = next, pos
		if fill.Side == SideBuy {
			spent = spent.Add(fill.QuoteAmount.Add(fill.Fee))
			held[base] = held[base].Add(fill.Quantity)
		} else {
			received = received.Add(fill.QuoteAmount.Sub(fill.Fee))
			held[base] = held[base].Sub(fill.Quantity)
		}
	}

	for step := range 2000 {
		now += 1_000
		m := markets[rng.IntN(len(markets))]
		// Random walk of up to ±2% per step, kept on the tick grid and above zero.
		drift := decimal.New(int64(rng.IntN(41)-20), -3)
		if p := floorTo(m.price.Mul(decimal.NewFromInt(1).Add(drift)), m.filters.TickSize); p.IsPositive() {
			m.price = p
		}
		ref := PriceSample{Price: m.price, EventTime: now}

		switch op := rng.IntN(10); {
		case op < 6:
			req := randomOrder(rng, m.base, m.price, m.filters)
			plan, err := PlanPlacement(req, m.filters, bal, ref, fees)
			if err != nil {
				var pe *Error
				if !errors.As(err, &pe) {
					t.Fatalf("step %d: PlanPlacement(%+v) = %v, want only client rejections", step, req, err)
				}
				counts["rejected:"+pe.Code]++
				continue
			}
			if plan.Fill != nil {
				book(m.base, *plan.Fill, "", decimal.Zero)
				counts["immediate:"+string(plan.Fill.Side)]++
				continue
			}
			next, err := LockFunds(bal, plan.Rest.LockAsset, plan.Rest.LockAmount)
			if err != nil {
				t.Fatalf("step %d: LockFunds for a planned rest = %v", step, err)
			}
			bal = next
			open = append(open, simOrder{
				base: m.base, side: req.Side, limit: req.Price, qty: plan.Quantity,
				tick: m.filters.TickSize, lock: *plan.Rest, acceptedAt: ref.EventTime,
			})
			counts["rest"]++

		case op < 8 && len(open) > 0:
			i := rng.IntN(len(open))
			o := open[i]
			through := o.limit.Sub(o.tick)
			if o.side == SideSell {
				through = o.limit.Add(o.tick)
			}
			if Triggers(o.side, o.limit, o.acceptedAt, PriceSample{Price: o.limit, EventTime: now}) {
				t.Fatalf("step %d: a touch at %s triggered %s limit %s", step, o.limit, o.side, o.limit)
			}
			sample := PriceSample{Price: through, EventTime: now}
			if !through.IsPositive() || !Triggers(o.side, o.limit, o.acceptedAt, sample) {
				continue
			}
			book(o.base, MakerFill(o.side, o.limit, o.qty, sample, fees), o.lock.LockAsset, o.lock.LockAmount)
			open = slices.Delete(open, i, i+1)
			counts["maker"]++

		case len(open) > 0:
			i := rng.IntN(len(open))
			next, err := ReleaseLock(bal, open[i].lock.LockAsset, open[i].lock.LockAmount)
			if err != nil {
				t.Fatalf("step %d: ReleaseLock for an open order = %v", step, err)
			}
			bal = next
			open = slices.Delete(open, i, i+1)
			counts["cancel"]++
		}

		assertInvariants(t, step, bal, positions, open, held, start, spent, received)
	}

	for _, path := range []string{
		"immediate:BUY", "immediate:SELL", "rest", "maker", "cancel",
		"rejected:" + ErrInsufficientBalance.Code,
	} {
		if counts[path] < 5 {
			t.Errorf("path %q ran %d times, want at least 5; counts = %v", path, counts[path], counts)
		}
	}
}

// simMarket and simOrder are the property test's model of a symbol and a resting order.
type simMarket struct {
	base    string
	filters Filters
	price   decimal.Decimal
}

type simOrder struct {
	base       string
	side       Side
	limit, qty decimal.Decimal
	tick       decimal.Decimal
	lock       RestPlan
	acceptedAt int64
}

// assertInvariants is the per-step check for TestEngine_randomSequencesConserveFunds.
func assertInvariants(
	t *testing.T,
	step int,
	bal Balances,
	positions map[string]Position,
	open []simOrder,
	held map[string]decimal.Decimal,
	start, spent, received decimal.Decimal,
) {
	t.Helper()

	for asset, b := range bal {
		if b.Free.IsNegative() || b.Locked.IsNegative() {
			t.Fatalf("step %d: %s balance went negative: free %s locked %s", step, asset, b.Free, b.Locked)
		}
	}

	if got := bal.Get(QuoteAsset).Total().Add(spent).Sub(received); !got.Equal(start) {
		t.Fatalf("step %d: USDT not conserved: holdings %s + spent %s - received %s = %s, want %s",
			step, bal.Get(QuoteAsset).Total(), spent, received, got, start)
	}

	for base, qty := range held {
		if total := bal.Get(base).Total(); !total.Equal(qty) {
			t.Fatalf("step %d: %s holding %s, want bought minus sold %s", step, base, total, qty)
		}
		if qty.IsZero() && !positions[base].AvgCost.IsZero() {
			t.Fatalf("step %d: flat %s position kept cost basis %s", step, base, positions[base].AvgCost)
		}
	}

	locks := map[string]decimal.Decimal{}
	for _, o := range open {
		locks[o.lock.LockAsset] = locks[o.lock.LockAsset].Add(o.lock.LockAmount)
	}
	for asset, b := range bal {
		if !b.Locked.Equal(locks[asset]) {
			t.Fatalf("step %d: %s locked %s, want sum of open-order locks %s", step, asset, b.Locked, locks[asset])
		}
	}
}

// randomOrder builds a request that is usually valid: on the grids and sized up to a few
// thousand USDT, so that some orders are affordable and some are not. Limits land within
// ±3% of the market, so both marketable and resting limits occur.
func randomOrder(rng *rand.Rand, base string, price decimal.Decimal, f Filters) OrderRequest {
	req := OrderRequest{Symbol: base + QuoteAsset, BaseAsset: base, Side: SideBuy, Type: TypeMarket}
	if rng.IntN(2) == 0 {
		req.Side = SideSell
	}
	if rng.IntN(2) == 0 {
		req.Type = TypeLimit
		offset := decimal.New(int64(rng.IntN(61)-30), -3)
		req.Price = floorTo(price.Mul(decimal.NewFromInt(1).Add(offset)), f.TickSize)
	}

	if req.Type == TypeMarket && req.Side == SideBuy && rng.IntN(3) == 0 {
		req.QuoteQuantity = decimal.New(rng.Int64N(300_000)+100, -2) // 1.00 .. 3000.99 USDT
		return req
	}
	maxSteps := d("3000").Div(price.Mul(f.StepSize)).IntPart()
	if maxSteps < 1 {
		maxSteps = 1
	}
	req.Quantity = f.StepSize.Mul(decimal.NewFromInt(rng.Int64N(maxSteps) + 1))
	return req
}
