package paperfutures

import "github.com/shopspring/decimal"

// StopConditionMet is the stop rule, inclusive like spot's stops because a missed protective
// trigger is the harmful error:
//
//	STOP_MARKET        BUY: price >= stop   SELL: price <= stop
//	TAKE_PROFIT_MARKET BUY: price <= stop   SELL: price >= stop
//
// It is both the placement check (a stop that would trigger at once is refused) and the
// trigger itself.
func StopConditionMet(t OrderType, side Side, stop, price decimal.Decimal) bool {
	switch {
	case t == TypeStopMarket && side == SideBuy, t == TypeTakeProfitMarket && side == SideSell:
		return price.GreaterThanOrEqual(stop)
	case t == TypeStopMarket && side == SideSell, t == TypeTakeProfitMarket && side == SideBuy:
		return price.LessThanOrEqual(stop)
	}
	return false
}

// StopTriggers reports whether a sample of the order's working price triggers it. Only samples
// newer, by Binance event time, than the order's acceptance count.
func StopTriggers(t OrderType, side Side, stop decimal.Decimal, acceptedPriceTime int64, s PriceSample) bool {
	if s.EventTime <= acceptedPriceTime || !s.Price.IsPositive() || !stop.IsPositive() {
		return false
	}
	return StopConditionMet(t, side, stop, s.Price)
}

// LimitTriggers reports whether a last-price sample fills a resting limit: a strict
// trade-through by a sample newer than acceptance. A touch does not fill.
func LimitTriggers(side Side, limit decimal.Decimal, acceptedPriceTime int64, s PriceSample) bool {
	if s.EventTime <= acceptedPriceTime || !s.Price.IsPositive() {
		return false
	}
	return Marketable(side, limit, s.Price)
}

// FundingPayment is what a position receives (positive) or pays (negative) at a funding time:
// −s × size × mark × rate. A positive rate means longs pay shorts. A payment is rounded against
// the user: what they pay rounds up, what they receive rounds down.
func FundingPayment(side PositionSide, size, mark, rate decimal.Decimal) decimal.Decimal {
	amount := side.sign().Neg().Mul(size).Mul(mark).Mul(rate)
	if amount.IsNegative() {
		return up(amount)
	}
	return down(amount)
}

// FundingResult is where one funding payment went.
type FundingResult struct {
	Margin  decimal.Decimal
	Balance decimal.Decimal
	// Applied is the payment actually moved; it differs from the payment only by Forgiven.
	Applied  decimal.Decimal
	Forgiven decimal.Decimal
}

// ApplyFunding moves a funding payment for an isolated position. On Binance an isolated
// position's funding changes its isolated margin, so a receipt adds to the margin and a charge
// comes out of it. When the position has closed since the funding time (open is false), the
// payment goes to the free balance instead. A charge larger than the margin takes the rest from
// the free balance, and anything beyond both is forgiven: no balance goes negative, and the
// next mark sample liquidates a position the charge left under maintenance.
func ApplyFunding(open bool, margin, balance, payment decimal.Decimal) FundingResult {
	out := FundingResult{Margin: margin, Balance: balance, Applied: payment}
	if !payment.IsNegative() {
		if open {
			out.Margin = margin.Add(payment)
		} else {
			out.Balance = balance.Add(payment)
		}
		return out
	}

	charge := payment.Neg()
	if open {
		fromMargin := decimal.Min(charge, margin)
		out.Margin = margin.Sub(fromMargin)
		charge = charge.Sub(fromMargin)
	}
	fromBalance := decimal.Min(charge, balance)
	out.Balance = balance.Sub(fromBalance)
	out.Forgiven = charge.Sub(fromBalance)
	out.Applied = payment.Add(out.Forgiven)
	return out
}

// CloseAtPrice closes a whole position at a price outside any order: a delisting settles at
// the last fresh mark. It credits margin plus PnL, floored at zero, and charges no fee.
func CloseAtPrice(pos Position, price, balance decimal.Decimal) (realized, newBalance, forgiven decimal.Decimal) {
	leg, after, forgiven := planClose(pos, pos.Quantity, price, decimal.Zero, balance)
	return leg.RealizedPnL, after, forgiven
}

// LiquidationPlan is a liquidation's effect: the position closes at its bankruptcy price and
// the isolated margin is gone. The free balance does not move.
type LiquidationPlan struct {
	Price       decimal.Decimal
	RealizedPnL decimal.Decimal
}

// PlanLiquidation prices a liquidation. The caller has already re-checked ShouldLiquidate
// against stored values.
func PlanLiquidation(pos Position) LiquidationPlan {
	price := BankruptcyPrice(pos)
	if !price.IsPositive() {
		// A long can only reach this with margin ≥ entry notional, which ShouldLiquidate never
		// accepts; the entry price is a safe stand-in for the record.
		price = pos.EntryPrice
	}
	return LiquidationPlan{Price: price, RealizedPnL: pos.IsolatedMargin.Neg()}
}

// CheckAddMargin refuses adding more than the free balance holds.
func CheckAddMargin(amount, balance decimal.Decimal) error {
	if !amount.IsPositive() {
		return reject(ErrInvalidOrder, "amount %s must be greater than zero", amount)
	}
	if amount.GreaterThan(balance) {
		return reject(ErrInsufficientMargin, "adding %s USDT needs that much free, but %s is free%s",
			amount, balance, FundingHint(amount, balance))
	}
	return nil
}

// CheckReduceMargin refuses removing margin that would leave less than the initial margin at
// mark, or would put the position into liquidation. Binance does not publish its exact rule;
// this is the simulator's, and it errs toward keeping the position safe.
func CheckReduceMargin(pos Position, amount, mark decimal.Decimal, b Brackets) error {
	if !amount.IsPositive() {
		return reject(ErrInvalidOrder, "amount %s must be greater than zero", amount)
	}
	if !pos.Open() {
		return reject(ErrMarginReduceLimit, "there is no position to remove margin from")
	}
	after := pos
	after.IsolatedMargin = pos.IsolatedMargin.Sub(amount)
	floor := InitialMargin(pos.Quantity, mark, pos.Leverage)
	if after.IsolatedMargin.LessThan(floor) {
		removable := decimal.Max(decimal.Zero, pos.IsolatedMargin.Sub(floor))
		return reject(ErrMarginReduceLimit,
			"at most %s USDT can be removed; the position needs %s at %dx", removable, floor, pos.Leverage)
	}
	if ShouldLiquidate(after, mark, b) {
		return reject(ErrMarginReduceLimit, "removing %s USDT would liquidate the position", amount)
	}
	return nil
}

// CheckTransfer refuses moving more than the source holds free.
func CheckTransfer(amount, free decimal.Decimal) error {
	if !amount.IsPositive() {
		return reject(ErrInvalidOrder, "amount %s must be greater than zero", amount)
	}
	if amount.GreaterThan(free) {
		return reject(ErrTransferInsufficient, "%s USDT is not available; %s is free to transfer", amount, free)
	}
	return nil
}

// FundingKey normalizes a funding time to the minute. Binance announces settlement on a whole
// hour (…600000) and stamps the realized entry a few milliseconds later (…600001), and the live
// path and the history catch-up must name the same settlement identically, or the income
// table's unique key would let one settlement be charged twice.
func FundingKey(t int64) int64 { return t - t%60_000 }
