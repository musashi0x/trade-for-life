package papertrade

import (
	"errors"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/shopspring/decimal"
)

// paritySim is the property test's model of one open thing that holds a reservation: a resting
// single order (LIMIT, LIMIT_MAKER or a stop type), or an OCO list. A list holds one lock for
// both legs, exactly as the store keeps it on the list row; its legs hold nothing.
type paritySim struct {
	base       string
	side       Side
	qty        decimal.Decimal
	tick       decimal.Decimal
	lock       RestPlan
	acceptedAt int64

	// A single order.
	typ   OrderType
	limit decimal.Decimal
	stop  decimal.Decimal
	// working is set once a stop has triggered (and, for a list, once its stop leg has); from
	// then on it rests as a limit gated by workingAt.
	working   bool
	workingAt int64

	// An OCO list: the LIMIT_MAKER leg's price and the stop leg's limit (stop is its trigger).
	// The limit leg is open until the stop leg triggers (it then expires) or either fills.
	list      bool
	listLimit decimal.Decimal
}

// TestEngine_randomParitySequencesConserveFunds drives the engine through random sequences of
// placements (market, limit, post-only, stop-loss and take-profit limits, OCO lists), stop
// triggers that fill at once or convert to resting orders, maker fills, cancels, OCO leg
// expiry and account resets, composing the engine calls the way the store does. After every
// step it checks the invariants of TestEngine_randomSequencesConserveFunds: nothing negative,
// USDT and every base asset conserved against the fills booked, and each asset's locked balance
// equal to the open reservations, with an OCO list counted once however many legs are open. Every
// fill must also be covered by the reservation it is charged against, whichever leg fills.
func TestEngine_randomParitySequencesConserveFunds(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(7, 11))
	fees := FeeSchedule{Maker: d("0.0005"), Taker: d("0.001"), SlippageBps: 5}
	markets := []*simMarket{
		{base: "BTC", price: d("30000"), filters: Filters{TickSize: d("0.01"), StepSize: d("0.00001"), MinQty: d("0.00001"), MaxQty: d("9000"), MinNotional: d("5")}},
		{base: "ETH", price: d("2000"), filters: Filters{TickSize: d("0.01"), StepSize: d("0.0001"), MinQty: d("0.0001"), MaxQty: d("9000"), MinNotional: d("5")}},
		{base: "DOGE", price: d("0.08"), filters: Filters{TickSize: d("0.00001"), StepSize: d("1"), MinQty: d("1"), MinNotional: d("1")}},
	}
	for _, m := range markets {
		m.filters.OCOAllowed = true
	}

	start := d("10000")
	var (
		bal       Balances
		positions map[string]Position
		open      []paritySim
		held      map[string]decimal.Decimal
		spent     decimal.Decimal
		received  decimal.Decimal
	)
	reset := func() {
		bal = Balances{QuoteAsset: {Free: start}}
		positions = map[string]Position{}
		open = nil
		held = map[string]decimal.Decimal{}
		spent, received = decimal.Zero, decimal.Zero
	}
	reset()
	counts := map[string]int{}
	now := int64(1_700_000_000_000)

	book := func(step int, base string, fill FillPlan, lockAsset string, lockAmount decimal.Decimal) {
		t.Helper()
		// A reservation must cover the fill charged against it on its own; otherwise the fill
		// would quietly draw on free funds the user never committed to the order.
		if lockAmount.IsPositive() {
			need, asset := fill.Quantity, base
			if fill.Side == SideBuy {
				need, asset = fill.buyCost(), QuoteAsset
			}
			if asset != lockAsset || need.GreaterThan(lockAmount) {
				t.Fatalf("step %d: %s fill needs %s %s but its reservation is %s %s",
					step, fill.Side, need, asset, lockAmount, lockAsset)
			}
		}
		next, pos, err := ApplyFill(bal, positions[base], base, fill, lockAsset, lockAmount)
		if err != nil {
			t.Fatalf("step %d: ApplyFill(%s %s %s@%s against %s %s) = %v; a planned fill must apply",
				step, base, fill.Side, fill.Quantity, fill.Price, lockAmount, lockAsset, err)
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
	rejected := func(step int, err error) {
		t.Helper()
		var pe *Error
		if !errors.As(err, &pe) {
			t.Fatalf("step %d: planning returned %v, want only client rejections", step, err)
		}
		counts["rejected:"+pe.Code]++
	}

	for step := range 6000 {
		now += 1_000
		m := markets[rng.IntN(len(markets))]
		drift := decimal.New(int64(rng.IntN(41)-20), -3)
		if p := floorTo(m.price.Mul(decimal.NewFromInt(1).Add(drift)), m.filters.TickSize); p.IsPositive() {
			m.price = p
		}
		ref := PriceSample{Price: m.price, EventTime: now}

		switch op := rng.IntN(100); {
		case op < 30: // a single order of any type
			req := randomParityOrder(rng, m)
			plan, err := PlanPlacement(req, m.filters, bal, ref, fees)
			if err != nil {
				rejected(step, err)
				continue
			}
			if plan.Fill != nil {
				book(step, m.base, *plan.Fill, "", decimal.Zero)
				counts["immediate"]++
				continue
			}
			if bal, err = LockFunds(bal, plan.Rest.LockAsset, plan.Rest.LockAmount); err != nil {
				t.Fatalf("step %d: LockFunds for a planned rest = %v", step, err)
			}
			open = append(open, paritySim{
				base: m.base, side: req.Side, qty: plan.Quantity, tick: m.filters.TickSize, lock: *plan.Rest,
				acceptedAt: now, typ: req.Type, limit: req.Price, stop: req.StopPrice,
			})
			counts["rest:"+string(req.Type)]++

		case op < 42: // an OCO list
			req := randomOCO(rng, m)
			plan, err := PlanOCO(req, m.filters, bal, ref, fees)
			if err != nil {
				rejected(step, err)
				continue
			}
			if bal, err = LockFunds(bal, plan.Lock.LockAsset, plan.Lock.LockAmount); err != nil {
				t.Fatalf("step %d: LockFunds for a planned list = %v", step, err)
			}
			open = append(open, paritySim{
				base: m.base, side: req.Side, qty: req.Quantity, tick: m.filters.TickSize, lock: plan.Lock,
				acceptedAt: now, typ: TypeStopLossLimit, limit: req.StopLimitPrice, stop: req.StopPrice,
				list: true, listLimit: req.Price,
			})
			counts["rest:OCO"]++

		case op < 82 && len(open) > 0: // a sample that moves one open thing
			i := rng.IntN(len(open))
			o := &open[i]
			done, path := advanceParity(t, step, rng, o, now, fees, func(fill FillPlan) {
				book(step, o.base, fill, o.lock.LockAsset, o.lock.LockAmount)
			})
			if path != "" {
				counts[path]++
			}
			if done {
				open = slices.Delete(open, i, i+1)
			}

		case op < 98 && len(open) > 0: // a cancel releases the reservation once
			i := rng.IntN(len(open))
			next, err := ReleaseLock(bal, open[i].lock.LockAsset, open[i].lock.LockAmount)
			if err != nil {
				t.Fatalf("step %d: ReleaseLock for an open reservation = %v", step, err)
			}
			bal = next
			if open[i].list {
				counts["cancel:list"]++
			} else {
				counts["cancel"]++
			}
			open = slices.Delete(open, i, i+1)

		case op >= 98:
			reset()
			counts["reset"]++
		}

		simOpen := make([]simOrder, len(open))
		for j, o := range open {
			simOpen[j] = simOrder{lock: o.lock}
		}
		assertInvariants(t, step, bal, positions, simOpen, held, start, spent, received)
	}

	for _, path := range []string{
		"immediate", "rest:" + string(TypeLimitMaker), "rest:" + string(TypeStopLossLimit),
		"rest:" + string(TypeTakeProfitLimit), "rest:OCO",
		"maker", "stop:taker", "stop:rest", "stop:working-fill",
		"list:limit-fill", "list:taker", "list:rest", "list:working-fill",
		"cancel", "cancel:list", "reset",
		"rejected:" + ErrWouldTriggerImmediately.Code, "rejected:" + ErrWouldMatchImmediately.Code,
		"rejected:" + ErrInvalidOCOPrices.Code, "rejected:" + ErrInsufficientBalance.Code,
	} {
		if counts[path] < 3 {
			t.Errorf("path %q ran %d times, want at least 3; counts = %v", path, counts[path], counts)
		}
	}
}

// advanceParity feeds one open thing a sample chosen to move it, through the same engine calls
// the worker and store make, and reports whether it is now closed and which path ran. fill
// books a fill against the thing's reservation (its own, or its list's).
func advanceParity(
	t *testing.T, step int, rng *rand.Rand, o *paritySim, now int64, fees FeeSchedule, fill func(FillPlan),
) (done bool, path string) {
	t.Helper()
	prefix := "stop:"
	if o.list {
		prefix = "list:"
	}

	// A working order (a LIMIT or LIMIT_MAKER, or a stop or list stop leg that has triggered)
	// fills as maker on a trade through its limit after its gate.
	if !o.typ.IsStop() || o.working {
		s := PriceSample{Price: throughPrice(o.side, o.limit, o.tick), EventTime: now}
		if Triggers(o.side, o.limit, max(o.acceptedAt, o.workingAt), PriceSample{Price: o.limit, EventTime: now}) {
			t.Fatalf("step %d: a touch at %s filled a %s limit %s", step, o.limit, o.side, o.limit)
		}
		if !s.Price.IsPositive() || !Triggers(o.side, o.limit, max(o.acceptedAt, o.workingAt), s) {
			return false, ""
		}
		fill(MakerFill(o.side, o.limit, o.qty, s, fees))
		switch {
		case !o.typ.IsStop():
			return true, "maker"
		default:
			return true, prefix + "working-fill"
		}
	}

	// An untriggered OCO list may instead fill on its LIMIT_MAKER leg; the stop leg expires.
	if o.list && rng.IntN(2) == 0 {
		s := PriceSample{Price: throughPrice(o.side, o.listLimit, o.tick), EventTime: now}
		if !s.Price.IsPositive() || !Triggers(o.side, o.listLimit, o.acceptedAt, s) {
			return false, ""
		}
		fill(MakerFill(o.side, o.listLimit, o.qty, s, fees))
		return true, "list:limit-fill"
	}

	// The stop (or the list's stop leg) triggers on a touch or a move past it.
	s := PriceSample{Price: triggerPrice(rng, o.typ, o.side, o.stop, o.tick), EventTime: now}
	if !s.Price.IsPositive() {
		return false, ""
	}
	if !StopTriggers(o.typ, o.side, o.stop, o.acceptedAt, s) {
		t.Fatalf("step %d: %s %s stop %s did not trigger at %s", step, o.typ, o.side, o.stop, s.Price)
	}
	if Marketable(o.side, o.limit, s.Price) {
		fill(TakerFill(o.side, o.limit, o.qty, s, o.tick, fees))
		return true, prefix + "taker"
	}
	o.working, o.workingAt = true, now
	return false, prefix + "rest"
}

// throughPrice is one tick through a limit in the filling direction.
func throughPrice(side Side, limit, tick decimal.Decimal) decimal.Decimal {
	if side == SideBuy {
		return limit.Sub(tick)
	}
	return limit.Add(tick)
}

// triggerPrice is a touch of the stop or up to three ticks past it in its trigger direction.
func triggerPrice(rng *rand.Rand, typ OrderType, side Side, stop, tick decimal.Decimal) decimal.Decimal {
	past := tick.Mul(decimal.NewFromInt(int64(rng.IntN(4))))
	if StopConditionMet(typ, side, stop, stop.Sub(tick)) { // the condition holds below the stop
		return stop.Sub(past)
	}
	return stop.Add(past)
}

// randomParityOrder builds a single order of any type around the market: limits within ±3%,
// stops on either side so that some would trigger at once, stop limits near their stop.
func randomParityOrder(rng *rand.Rand, m *simMarket) OrderRequest {
	types := []OrderType{TypeMarket, TypeLimit, TypeLimitMaker, TypeStopLossLimit, TypeTakeProfitLimit}
	req := randomOrder(rng, m.base, m.price, m.filters)
	req.Type = types[rng.IntN(len(types))]
	if req.Type != TypeMarket {
		req.QuoteQuantity = decimal.Zero
		if req.Quantity.IsZero() {
			req.Quantity = m.filters.StepSize.Mul(decimal.NewFromInt(int64(rng.IntN(100) + 1)))
		}
		req.Price = nearPrice(rng, m.price, 30, m.filters.TickSize)
	} else {
		req.Price = decimal.Zero
	}
	if req.Type.IsStop() {
		req.StopPrice = nearPrice(rng, m.price, 30, m.filters.TickSize)
		req.Price = nearPrice(rng, req.StopPrice, 10, m.filters.TickSize)
	}
	return req
}

// randomOCO builds an OCO list whose prices usually straddle the market correctly, sometimes
// not, so the strict price rule is exercised too.
func randomOCO(rng *rand.Rand, m *simMarket) OCORequest {
	req := OCORequest{Symbol: m.base + QuoteAsset, BaseAsset: m.base, Side: SideBuy}
	if rng.IntN(2) == 0 {
		req.Side = SideSell
	}
	maxSteps := d("3000").Div(m.price.Mul(m.filters.StepSize)).IntPart()
	req.Quantity = m.filters.StepSize.Mul(decimal.NewFromInt(rng.Int64N(max(maxSteps, 1)) + 1))
	above, below := nearPrice(rng, m.price, 30, m.filters.TickSize), nearPrice(rng, m.price, 30, m.filters.TickSize)
	if above.LessThan(below) {
		above, below = below, above
	}
	if req.Side == SideSell {
		req.Price, req.StopPrice = above, below
	} else {
		req.Price, req.StopPrice = below, above
	}
	req.StopLimitPrice = nearPrice(rng, req.StopPrice, 10, m.filters.TickSize)
	return req
}

// nearPrice is p moved by up to ±permille/1000, floored to tick and kept at least one tick.
func nearPrice(rng *rand.Rand, p decimal.Decimal, permille int, tick decimal.Decimal) decimal.Decimal {
	offset := decimal.New(int64(rng.IntN(2*permille+1)-permille), -3)
	return decimal.Max(floorTo(p.Mul(decimal.NewFromInt(1).Add(offset)), tick), tick)
}
