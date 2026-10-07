package paperfutures

import "github.com/shopspring/decimal"

// InitialMargin is what opening qty at price with the given leverage takes from the free
// balance: notional / leverage, rounded up.
func InitialMargin(qty, price decimal.Decimal, leverage int) decimal.Decimal {
	return up(divScale(qty.Mul(price), decimal.NewFromInt(int64(leverage))))
}

// Unrealized is the position's PnL at mark: s × qty × (mark − entry). It is exact; callers
// round it where they store it.
func Unrealized(pos Position, mark decimal.Decimal) decimal.Decimal {
	if !pos.Open() {
		return decimal.Zero
	}
	return pos.Side.sign().Mul(pos.Quantity).Mul(mark.Sub(pos.EntryPrice))
}

// MaintenanceMargin is notional at mark × rate − maintenance amount, using the tier the
// notional at mark falls in. A notional past every tier uses the last tier: Binance's tiers
// stop at a cap, but a position can grow past it by price alone, and the last rate is the
// harshest one there is.
func MaintenanceMargin(pos Position, mark decimal.Decimal, b Brackets) decimal.Decimal {
	if len(b.Tiers) == 0 {
		// No table at all is a caller bug; the conservative fallback is the safe answer, and a
		// panic in the liquidation sweep would stop every liquidation.
		b = Brackets{Tiers: fallbackTiers}
	}
	notional := pos.Quantity.Mul(mark)
	tier, ok := b.TierFor(notional)
	if !ok {
		tier = b.Tiers[len(b.Tiers)-1]
	}
	return up(notional.Mul(tier.MaintMarginRate).Sub(tier.MaintAmount))
}

// ShouldLiquidate is the liquidation condition: isolated margin plus unrealized PnL at mark is
// at or below maintenance margin. Inclusive on purpose: a missed liquidation is a free bailout,
// the one error the simulator must not make in the user's favour. The worker evaluates it on
// every fresh mark, and the store evaluates it again from stored values before it acts.
func ShouldLiquidate(pos Position, mark decimal.Decimal, b Brackets) bool {
	if !pos.Open() || !mark.IsPositive() {
		return false
	}
	equity := pos.IsolatedMargin.Add(Unrealized(pos, mark))
	return equity.LessThanOrEqual(MaintenanceMargin(pos, mark, b))
}

// BankruptcyPrice is where the position's equity reaches zero: entry − s × margin / qty. A
// liquidation closes there, so the user loses exactly the isolated margin. For a long whose
// margin covers the whole entry notional (1×) it is zero or below, which means "never".
func BankruptcyPrice(pos Position) decimal.Decimal {
	if !pos.Open() {
		return decimal.Zero
	}
	price := pos.EntryPrice.Sub(pos.Side.sign().Mul(divScale(pos.IsolatedMargin, pos.Quantity)))
	if !price.IsPositive() {
		return decimal.Zero
	}
	return price.Round(Scale)
}

// LiquidationPrice is the mark at which ShouldLiquidate first holds, for display. It solves
//
//	margin + s·q·(P − entry) = q·P·rate − cum
//	P = (s·q·entry − margin − cum) / (q·(s − rate))
//
// tier by tier and returns the first root that lands inside the tier it was solved with.
// Zero means the position cannot be liquidated (a fully collateralised long). The trigger
// never compares against this value: a funding charge or a tier boundary can move it, and the
// condition in ShouldLiquidate is the rule.
func LiquidationPrice(pos Position, b Brackets) decimal.Decimal {
	if !pos.Open() || len(b.Tiers) == 0 {
		return decimal.Zero
	}
	s := pos.Side.sign()
	q := pos.Quantity
	for i, tier := range b.Tiers {
		denominator := q.Mul(s.Sub(tier.MaintMarginRate))
		if denominator.IsZero() {
			continue
		}
		numerator := s.Mul(q).Mul(pos.EntryPrice).Sub(pos.IsolatedMargin).Sub(tier.MaintAmount)
		price := divScale(numerator, denominator)
		if !price.IsPositive() {
			if pos.Side == Long {
				return decimal.Zero
			}
			continue
		}
		notional := q.Mul(price)
		last := i == len(b.Tiers)-1
		if notional.GreaterThanOrEqual(tier.NotionalFloor) && (notional.LessThan(tier.NotionalCap) || last) {
			return price.Round(Scale)
		}
	}
	return decimal.Zero
}

// ROE is unrealized PnL over the margin the position was opened with (entry notional over
// leverage), as Binance shows it. Zero for no position.
func ROE(pos Position, mark decimal.Decimal) decimal.Decimal {
	if !pos.Open() || pos.Leverage < 1 {
		return decimal.Zero
	}
	initial := divScale(pos.Quantity.Mul(pos.EntryPrice), decimal.NewFromInt(int64(pos.Leverage)))
	if initial.IsZero() {
		return decimal.Zero
	}
	return divScale(Unrealized(pos, mark), initial).Round(8)
}

// PositionValue is what an isolated position is worth to the wallet at mark: margin plus
// unrealized PnL, floored at zero because an isolated loss can never exceed its margin.
func PositionValue(pos Position, mark decimal.Decimal) decimal.Decimal {
	value := pos.IsolatedMargin.Add(Unrealized(pos, mark))
	if value.IsNegative() {
		return decimal.Zero
	}
	return down(value)
}

// Equity is the futures wallet's value: free balance, open-order reservations, and each
// position at mark. A position with no mark is valued at its margin, the most it can be
// worth without a price that says otherwise is not knowable; callers mark it stale.
func Equity(balance, locked decimal.Decimal, positions []Position, marks []decimal.Decimal) decimal.Decimal {
	total := balance.Add(locked)
	for i, pos := range positions {
		if i < len(marks) && marks[i].IsPositive() {
			total = total.Add(PositionValue(pos, marks[i]))
			continue
		}
		total = total.Add(pos.IsolatedMargin)
	}
	return total
}

// TotalPnL is equity minus net transfers in: a transfer is never a gain or a loss.
func TotalPnL(equity, netTransfers decimal.Decimal) decimal.Decimal {
	return equity.Sub(netTransfers)
}
