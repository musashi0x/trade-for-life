package paperfutures_test

import (
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/shopspring/decimal"

	pf "github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
)

// TestRandomSequencesConserveFunds drives one isolated wallet through random fills (opens,
// increases, partial and full closes, flips, reduce-only), funding payments at random rates,
// and liquidations whenever a random mark satisfies the condition, and checks after every step:
//
//   - no free balance or isolated margin is ever negative;
//   - the wallet (free balance + isolated margin) moves by exactly realized PnL − fees for a
//     fill, by exactly the applied payment for funding, and by exactly −margin for a
//     liquidation: no step creates or destroys money it does not account for;
//   - a closing leg never loses more than the margin it released;
//   - each leg's PositionAmtAfter equals the size a replay of the legs gives, which is what
//     funding's size-at-T lookup relies on;
//   - a liquidated position's loss is exactly its isolated margin.
func TestRandomSequencesConserveFunds(t *testing.T) {
	b := pf.Brackets{Tiers: btcTiers()}
	fees := pf.FeeSchedule{Maker: d("0.0002"), Taker: d("0.0005")}

	for seed := uint64(1); seed <= 300; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*7919))
		balance := d("10000")
		var pos pf.Position
		price := d("60000")

		for step := 0; step < 60; step++ {
			price = walk(rng, price)
			walletBefore := balance.Add(pos.IsolatedMargin)

			switch op := rng.IntN(10); {
			case op < 6: // a fill
				side := pf.SideBuy
				if rng.IntN(2) == 0 {
					side = pf.SideSell
				}
				qty := decimal.New(int64(1+rng.IntN(300)), -3) // 0.001 – 0.3
				rate := fees.Taker
				if rng.IntN(2) == 0 {
					rate = fees.Maker
				}
				in := pf.FillInput{
					Position: pos, Side: side, Quantity: qty, Price: price, FeeRate: rate,
					Leverage: 1 + rng.IntN(100), ReduceOnly: pos.Open() && rng.IntN(5) == 0,
					Brackets: b, Balance: balance,
				}
				if in.ReduceOnly && !pf.ReduceOnlyAllowed(pos, side) {
					continue
				}
				plan, err := pf.PlanFill(in)
				if err != nil {
					if errors.Is(err, pf.ErrInsufficientMargin) || errors.Is(err, pf.ErrLeverageNotAllowed) {
						continue
					}
					t.Fatalf("seed %d step %d: PlanFill: %v", seed, step, err)
				}
				checkLegs(t, seed, step, pos, plan)
				walletAfter := plan.Balance.Add(plan.Position.IsolatedMargin)
				if want := walletBefore.Add(plan.RealizedPnL).Sub(plan.Fee); !walletAfter.Equal(want) {
					t.Fatalf("seed %d step %d: wallet %s → %s, want %s (pnl %s, fee %s)",
						seed, step, walletBefore, walletAfter, want, plan.RealizedPnL, plan.Fee)
				}
				balance, pos = plan.Balance, plan.Position

			case op < 8: // funding
				if !pos.Open() {
					continue
				}
				rate := decimal.New(int64(rng.IntN(41)-20), -4) // −0.2% … +0.2%
				payment := pf.FundingPayment(pos.Side, pos.Quantity, price, rate)
				r := pf.ApplyFunding(true, pos.IsolatedMargin, balance, payment)
				if !r.Applied.Sub(payment).Equal(r.Forgiven) {
					t.Fatalf("seed %d step %d: applied %s, payment %s, forgiven %s", seed, step, r.Applied, payment, r.Forgiven)
				}
				if got := r.Balance.Add(r.Margin); !got.Equal(walletBefore.Add(r.Applied)) {
					t.Fatalf("seed %d step %d: funding moved the wallet to %s, want %s", seed, step, got, walletBefore.Add(r.Applied))
				}
				balance, pos.IsolatedMargin = r.Balance, r.Margin

			default: // a mark move that may liquidate
				if !pos.Open() || !pf.ShouldLiquidate(pos, price, b) {
					continue
				}
				plan := pf.PlanLiquidation(pos)
				if !plan.RealizedPnL.Equal(pos.IsolatedMargin.Neg()) {
					t.Fatalf("seed %d step %d: liquidation lost %s, margin was %s", seed, step, plan.RealizedPnL, pos.IsolatedMargin)
				}
				pos = pf.Position{}
			}

			if balance.IsNegative() || pos.IsolatedMargin.IsNegative() {
				t.Fatalf("seed %d step %d: negative balance %s or margin %s", seed, step, balance, pos.IsolatedMargin)
			}
			if balance.Exponent() < -pf.Scale || pos.IsolatedMargin.Exponent() < -pf.Scale || pos.EntryPrice.Exponent() < -pf.Scale {
				t.Fatalf("seed %d step %d: a value carries more than %d places", seed, step, pf.Scale)
			}
		}
	}
}

// checkLegs replays a plan's legs against the starting position.
func checkLegs(t *testing.T, seed uint64, step int, start pf.Position, plan pf.FillPlan) {
	t.Helper()
	size := start.Quantity
	for i, leg := range plan.Legs {
		switch leg.Kind {
		case pf.LegClose:
			size = size.Sub(leg.Quantity)
			released := start.IsolatedMargin
			if !size.IsZero() {
				released = start.IsolatedMargin.Mul(leg.Quantity).DivRound(start.Quantity, pf.Scale+8).RoundFloor(pf.Scale)
			}
			// Released margin is rounded down at Scale; allow that one unit.
			if leg.RealizedPnL.Add(released).LessThan(decimal.New(-1, -pf.Scale)) {
				t.Fatalf("seed %d step %d: close leg lost %s with %s released", seed, step, leg.RealizedPnL, released)
			}
		case pf.LegOpen:
			size = leg.Quantity
		case pf.LegIncrease:
			size = size.Add(leg.Quantity)
		}
		if !leg.PositionAmtAfter.Equal(size) {
			t.Fatalf("seed %d step %d leg %d: PositionAmtAfter %s, replay %s", seed, step, i, leg.PositionAmtAfter, size)
		}
		if leg.PositionAmtAfter.IsNegative() || leg.Fee.IsNegative() {
			t.Fatalf("seed %d step %d leg %d: negative size or fee: %+v", seed, step, i, leg)
		}
	}
	if !plan.Position.Quantity.Equal(size) {
		t.Fatalf("seed %d step %d: position %s, legs replay to %s", seed, step, plan.Position.Quantity, size)
	}
}

// walk moves the price by up to ±3% on a 0.1 tick, never below 1.
func walk(rng *rand.Rand, price decimal.Decimal) decimal.Decimal {
	bps := int64(rng.IntN(601) - 300)
	next := price.Mul(decimal.NewFromInt(10000 + bps)).Div(decimal.NewFromInt(10000)).RoundFloor(1)
	if next.LessThan(decimal.NewFromInt(1)) {
		return decimal.NewFromInt(1)
	}
	return next
}
