package paperfutures

import (
	"fmt"

	"github.com/shopspring/decimal"
)

// LegKind says what one leg of a fill did to the position.
type LegKind string

const (
	// LegClose reduced or closed the existing position.
	LegClose LegKind = "CLOSE"
	// LegOpen opened a new position (from flat, or the remainder of a flip).
	LegOpen LegKind = "OPEN"
	// LegIncrease added to the existing position on its own side.
	LegIncrease LegKind = "INCREASE"
)

// Leg is one fill row. A flip writes two: a close leg on the old position and an open leg on
// the new one, so every stored fill belongs to exactly one position.
type Leg struct {
	Kind     LegKind
	Quantity decimal.Decimal
	Fee      decimal.Decimal
	// RealizedPnL is what the leg actually credited to the wallet, after the isolated-margin
	// cap: a close can never take more than the margin it releases.
	RealizedPnL decimal.Decimal
	// PositionAmtAfter is the size of the position this leg belongs to, right after it.
	PositionAmtAfter decimal.Decimal
}

// FillInput is everything PlanFill needs, read under the account lock.
type FillInput struct {
	Position Position
	Side     Side
	Quantity decimal.Decimal
	// Price is the execution price, already slipped and snapped for a taker.
	Price   decimal.Decimal
	FeeRate decimal.Decimal
	// Leverage applies to any new exposure; an increase keeps the position's own.
	Leverage   int
	ReduceOnly bool
	Brackets   Brackets
	// Balance is the free balance; Lock is what the order reserved, released back first.
	Balance decimal.Decimal
	Lock    decimal.Decimal
}

// FillPlan is the complete post-fill state. The store writes it whole and never recomputes.
type FillPlan struct {
	Legs []Leg
	// Position is the resulting position on the order's symbol; zero Quantity when flat.
	Position Position
	// ClosedExisting is true when the fill closed the position it started with (a full close
	// or a flip); OpenedNew is true when it created a new position row.
	ClosedExisting bool
	OpenedNew      bool
	// Balance is the new free balance.
	Balance decimal.Decimal
	// Fee and RealizedPnL total the legs. Forgiven is loss or fee beyond what the closing
	// leg could pay, absorbed by the house rather than driving a balance negative.
	Fee         decimal.Decimal
	RealizedPnL decimal.Decimal
	Forgiven    decimal.Decimal
}

// PlanFill applies one fill to a position in one-way mode.
//
// An opposite-side fill reduces the position first: it realizes s × closeQty × (price −
// entry), releases margin pro rata, and pays its fee. The credit is margin released plus PnL,
// floored at zero: an isolated loss never exceeds the margin behind it, and a close past the
// bankruptcy price costs the user that margin and no more. A reduce-only order stops there.
//
// Anything left opens or increases on the order's side: margin quantity × price / leverage
// plus the fee must come out of the free balance (after the order's own lock is released), or
// the fill is refused with ErrInsufficientMargin. The resulting position's notional must sit
// in a tier that allows the leverage, or it is refused with ErrLeverageNotAllowed. An increase
// keeps the position's leverage and averages the entry, rounded against the user.
func PlanFill(in FillInput) (FillPlan, error) {
	if !in.Quantity.IsPositive() || !in.Price.IsPositive() {
		return FillPlan{}, fmt.Errorf("paperfutures: fill needs a positive quantity and price, got %s at %s", in.Quantity, in.Price)
	}
	if in.Lock.IsNegative() || in.Balance.IsNegative() {
		return FillPlan{}, fmt.Errorf("paperfutures: negative balance %s or lock %s", in.Balance, in.Lock)
	}

	plan := FillPlan{Position: in.Position, Balance: in.Balance.Add(in.Lock)}
	remaining := in.Quantity
	pos := in.Position

	if pos.Open() && opens(in.Side) != pos.Side {
		closeQty := decimal.Min(remaining, pos.Quantity)
		leg, after, forgiven := planClose(pos, closeQty, in.Price, in.FeeRate, plan.Balance)
		plan.Balance = after
		plan.Forgiven = plan.Forgiven.Add(forgiven)
		plan.Legs = append(plan.Legs, leg)
		remaining = remaining.Sub(closeQty)

		pos.Quantity = pos.Quantity.Sub(closeQty)
		if pos.Quantity.IsZero() {
			pos = Position{}
			plan.ClosedExisting = true
		} else {
			pos.IsolatedMargin = pos.IsolatedMargin.Sub(releasedMargin(in.Position, closeQty))
		}
	}

	if in.ReduceOnly || !remaining.IsPositive() {
		plan.Position = pos
		return plan.total(), nil
	}

	leverage := in.Leverage
	kind := LegOpen
	if pos.Open() {
		leverage = pos.Leverage
		kind = LegIncrease
	}
	if leverage < 1 {
		return FillPlan{}, fmt.Errorf("paperfutures: leverage %d is below 1", leverage)
	}

	newQty := pos.Quantity.Add(remaining)
	if err := CheckLeverage(newQty.Mul(in.Price), leverage, in.Brackets); err != nil {
		return FillPlan{}, err
	}

	margin := InitialMargin(remaining, in.Price, leverage)
	fee := up(remaining.Mul(in.Price).Mul(in.FeeRate))
	need := margin.Add(fee)
	if plan.Balance.LessThan(need) {
		return FillPlan{}, reject(ErrInsufficientMargin,
			"opening %s needs %s USDT (margin %s + fee %s) but %s is available%s",
			remaining, need, margin, fee, plan.Balance, FundingHint(need, plan.Balance))
	}
	plan.Balance = plan.Balance.Sub(need)

	side := opens(in.Side)
	entry := in.Price
	if pos.Open() {
		entry = averageEntry(pos, remaining, in.Price)
	}
	pos = Position{
		Side:           side,
		Quantity:       newQty,
		EntryPrice:     entry,
		IsolatedMargin: pos.IsolatedMargin.Add(margin),
		Leverage:       leverage,
	}
	plan.OpenedNew = kind == LegOpen
	plan.Legs = append(plan.Legs, Leg{Kind: kind, Quantity: remaining, Fee: fee, PositionAmtAfter: newQty})
	plan.Position = pos
	return plan.total(), nil
}

// planClose prices one closing leg and returns the free balance after it. The fee is taken
// after the margin and PnL are credited; whatever the credit cannot cover is forgiven, so
// closing a position can never be refused for lack of funds.
func planClose(pos Position, closeQty, price, feeRate, balance decimal.Decimal) (Leg, decimal.Decimal, decimal.Decimal) {
	released := releasedMargin(pos, closeQty)
	pnl := pos.Side.sign().Mul(closeQty).Mul(price.Sub(pos.EntryPrice))
	credit := released.Add(pnl)
	forgiven := decimal.Zero
	if credit.IsNegative() {
		forgiven = credit.Neg()
		credit = decimal.Zero
	}
	// The realized PnL recorded is what the wallet actually saw, which is the true PnL
	// unless the cap applied. A loss credited is rounded up (worse for the user), a gain down.
	realized := credit.Sub(released)
	if realized.IsNegative() {
		realized = up(realized)
	} else {
		realized = down(realized)
	}
	after := balance.Add(released).Add(realized)

	fee := up(closeQty.Mul(price).Mul(feeRate))
	if after.LessThan(fee) {
		forgiven = forgiven.Add(fee.Sub(after))
		fee = after
	}
	after = after.Sub(fee)

	return Leg{
		Kind:             LegClose,
		Quantity:         closeQty,
		Fee:              fee,
		RealizedPnL:      realized,
		PositionAmtAfter: pos.Quantity.Sub(closeQty),
	}, after, forgiven
}

// releasedMargin is the margin a partial close frees: margin × closeQty / qty, rounded down so
// the margin left behind never falls short. A full close frees all of it.
func releasedMargin(pos Position, closeQty decimal.Decimal) decimal.Decimal {
	if closeQty.GreaterThanOrEqual(pos.Quantity) {
		return pos.IsolatedMargin
	}
	return down(divScale(pos.IsolatedMargin.Mul(closeQty), pos.Quantity))
}

// averageEntry is the size-weighted entry after an increase, rounded against the user: up for
// a long, down for a short.
func averageEntry(pos Position, addQty, price decimal.Decimal) decimal.Decimal {
	total := pos.Quantity.Add(addQty)
	entry := divScale(pos.Quantity.Mul(pos.EntryPrice).Add(addQty.Mul(price)), total)
	if pos.Side == Long {
		return up(entry)
	}
	return down(entry)
}

// CheckLeverage refuses a position whose notional falls in a tier that does not allow the
// leverage, or past every tier. PlanFill applies it to every fill that adds exposure; the store
// also applies it when a resting order is placed, so an order that could never fill is refused
// up front rather than expiring later.
func CheckLeverage(notional decimal.Decimal, leverage int, b Brackets) error {
	tier, ok := b.TierFor(notional)
	if !ok {
		return reject(ErrLeverageNotAllowed,
			"a position of %s USDT is above the largest this symbol allows", notional.Round(2))
	}
	if leverage > tier.MaxLeverage {
		return reject(ErrLeverageNotAllowed,
			"a position of %s USDT allows at most %dx, not %dx", notional.Round(2), tier.MaxLeverage, leverage)
	}
	return nil
}

func (p FillPlan) total() FillPlan {
	p.Fee, p.RealizedPnL = decimal.Zero, decimal.Zero
	for _, leg := range p.Legs {
		p.Fee = p.Fee.Add(leg.Fee)
		p.RealizedPnL = p.RealizedPnL.Add(leg.RealizedPnL)
	}
	return p
}

// OrderLock is what a resting order that may add exposure reserves from the free balance:
// initial margin plus the larger fee rate at its reference price (the limit price, or the
// stop price for a stop). It locks as if the order opened its full size, which over-reserves
// for an order that will partly close a position; the surplus is released at fill. Reduce-only
// and close-position orders reserve nothing.
func OrderLock(qty, refPrice decimal.Decimal, leverage int, fees FeeSchedule) decimal.Decimal {
	notional := qty.Mul(refPrice)
	return InitialMargin(qty, refPrice, leverage).Add(up(notional.Mul(decimal.Max(fees.Maker, fees.Taker))))
}

// TakerPrice slips the reference against the user and snaps it to tick in the same
// direction: up for a buy, down for a sell.
func TakerPrice(side Side, ref, tick decimal.Decimal, fees FeeSchedule) decimal.Decimal {
	one := decimal.NewFromInt(1)
	if side == SideBuy {
		return ceilTo(ref.Mul(one.Add(slippage(fees))), tick)
	}
	return floorTo(ref.Mul(one.Sub(slippage(fees))), tick)
}

// LimitTakerPrice prices a limit that is marketable on placement: the slipped reference,
// never worse than the limit.
func LimitTakerPrice(side Side, limit, ref, tick decimal.Decimal, fees FeeSchedule) decimal.Decimal {
	price := TakerPrice(side, ref, tick, fees)
	if side == SideBuy {
		return decimal.Min(price, limit)
	}
	return decimal.Max(price, limit)
}

// Marketable reports whether a limit would execute against the reference now. Equality is not
// marketable, as on spot: fills need a strict trade-through.
func Marketable(side Side, limit, ref decimal.Decimal) bool {
	if side == SideBuy {
		return ref.LessThan(limit)
	}
	return ref.GreaterThan(limit)
}

// ReduceOnlyAllowed reports whether a reduce-only order on this side would reduce the position.
func ReduceOnlyAllowed(pos Position, side Side) bool {
	return pos.Open() && opens(side) != pos.Side
}

// ClosePositionSide is the order side that closes the position, for a closePosition stop.
func ClosePositionSide(pos Position) Side {
	if pos.Side == Short {
		return SideBuy
	}
	return SideSell
}
