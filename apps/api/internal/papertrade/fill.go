package papertrade

import (
	"fmt"

	"github.com/shopspring/decimal"
)

// Triggers reports whether a price sample fills a resting limit order.
//
// The market must trade through the limit, not touch it: a BUY needs a price strictly
// below the limit, a SELL strictly above. A last-trade price equal to the limit says a
// trade happened there, not that this order would have been reached in the queue, and
// the sim would rather miss that fill than invent it.
//
// The sample must also be newer, by Binance event time, than acceptedPriceTime, the
// event time of the sample the order was placed against. Without that rule an order
// could be filled by a price that existed before it did. Equal times do not trigger.
//
// A stop order that has triggered rests as a limit from its working time, so for it the caller
// passes gate = max(acceptedPriceTime, workingTime): the sample that triggered a stop can never
// also maker-fill it.
func Triggers(side Side, limit decimal.Decimal, gate int64, s PriceSample) bool {
	if s.EventTime <= gate || !s.Price.IsPositive() {
		return false
	}
	switch side {
	case SideBuy:
		return s.Price.LessThan(limit)
	case SideSell:
		return s.Price.GreaterThan(limit)
	default:
		return false
	}
}

// MakerFill prices the fill of a resting limit that Triggers accepted. It fills at the
// limit rather than at the sample, because the sample only shows the market went
// through the level and says nothing about price improvement a real book would give.
func MakerFill(side Side, limit, quantity decimal.Decimal, s PriceSample, fees FeeSchedule) FillPlan {
	return newFill(side, limit, quantity, fees.Maker, LiquidityMaker, s)
}

// LockFunds moves amount of asset from free to locked, applying a RestPlan. It returns
// ErrInsufficientBalance, and leaves the input untouched, when free cannot cover it.
func LockFunds(bal Balances, asset string, amount decimal.Decimal) (Balances, error) {
	if amount.IsNegative() {
		return bal, fmt.Errorf("papertrade: lock amount %s is negative", amount)
	}
	b := bal.Get(asset)
	if b.Free.LessThan(amount) {
		return bal, reject(ErrInsufficientBalance,
			"cannot lock %s %s with only %s free", amount, asset, b.Free)
	}
	out := bal.Clone()
	out[asset] = Balance{Free: b.Free.Sub(amount), Locked: b.Locked.Add(amount)}
	return out, nil
}

// ReleaseLock moves amount of asset from locked back to free, undoing LockFunds when an
// order is cancelled. A release larger than what is locked means the order row and the
// balance row disagree; it is refused rather than clamped, so the transaction rolls back
// instead of minting funds.
func ReleaseLock(bal Balances, asset string, amount decimal.Decimal) (Balances, error) {
	if amount.IsNegative() {
		return bal, fmt.Errorf("papertrade: release amount %s is negative", amount)
	}
	b := bal.Get(asset)
	if b.Locked.LessThan(amount) {
		return bal, reject(ErrInsufficientBalance,
			"cannot release %s %s with only %s locked", amount, asset, b.Locked)
	}
	out := bal.Clone()
	out[asset] = Balance{Free: b.Free.Add(amount), Locked: b.Locked.Sub(amount)}
	return out, nil
}

// ApplyFill books a fill against the account and the base asset's position.
//
// For a resting order, lockedAsset and lockedAmount are what the order reserved; the
// whole reservation goes back to free first and the fill is then charged against free.
// That is how a BUY's surplus lock (it reserved the higher of the two fee rates, and the
// fill may have paid the lower) returns to the user without a separate step. For an
// immediate fill, pass a zero lockedAmount.
//
// Cost basis is weighted average including buy fees, measured over the base asset's
// whole holding (free plus locked) before the fill. A sell realizes proceeds net of fee
// minus the average cost of what it sold and leaves the average unchanged, except that
// selling the last unit resets it to zero so a later buy starts a fresh basis.
//
// On any failure the original bal and pos are returned unchanged. A balance that would
// go negative is reported as ErrInsufficientBalance; a malformed fill is a plain error.
func ApplyFill(
	bal Balances,
	pos Position,
	baseAsset string,
	fill FillPlan,
	lockedAsset string,
	lockedAmount decimal.Decimal,
) (Balances, Position, error) {
	if err := checkFill(baseAsset, fill, lockedAmount); err != nil {
		return bal, pos, err
	}

	oldQty := bal.Get(baseAsset).Total()
	out := bal
	if lockedAmount.IsPositive() {
		released, err := ReleaseLock(bal, lockedAsset, lockedAmount)
		if err != nil {
			return bal, pos, err
		}
		out = released
	}
	out = out.Clone()

	quote := out.Get(QuoteAsset)
	base := out.Get(baseAsset)
	next := pos

	if fill.Side == SideBuy {
		quote.Free = quote.Free.Sub(fill.buyCost())
		base.Free = base.Free.Add(fill.Quantity)
		basis := oldQty.Mul(pos.AvgCost).Add(fill.buyCost())
		next.AvgCost = basis.DivRound(oldQty.Add(fill.Quantity), Scale)
	} else {
		base.Free = base.Free.Sub(fill.Quantity)
		quote.Free = quote.Free.Add(fill.sellProceeds())
		costOfSold := pos.AvgCost.Mul(fill.Quantity)
		next.RealizedPnL = pos.RealizedPnL.Add(fill.sellProceeds().Sub(costOfSold)).Round(Scale)
		if base.Total().IsZero() {
			next.AvgCost = decimal.Zero
		}
	}

	if quote.Free.IsNegative() || base.Free.IsNegative() {
		return bal, pos, reject(ErrInsufficientBalance,
			"fill of %s %s would overdraw the account", fill.Quantity, baseAsset)
	}
	out[QuoteAsset] = quote
	out[baseAsset] = base
	return out, next, nil
}

// checkFill rejects a fill no planner in this package could have produced. These are
// server faults (a corrupt row, a caller bug), so they are plain errors, not *Error.
func checkFill(baseAsset string, fill FillPlan, lockedAmount decimal.Decimal) error {
	switch {
	case baseAsset == "" || baseAsset == QuoteAsset:
		return fmt.Errorf("papertrade: base asset %q is not tradable against %s", baseAsset, QuoteAsset)
	case !fill.Side.valid():
		return fmt.Errorf("papertrade: fill side %q is invalid", fill.Side)
	case !fill.Price.IsPositive() || !fill.Quantity.IsPositive():
		return fmt.Errorf("papertrade: fill price %s and quantity %s must be positive", fill.Price, fill.Quantity)
	case fill.QuoteAmount.IsNegative() || fill.Fee.IsNegative():
		return fmt.Errorf("papertrade: fill quote amount %s and fee %s must not be negative", fill.QuoteAmount, fill.Fee)
	case lockedAmount.IsNegative():
		return fmt.Errorf("papertrade: locked amount %s is negative", lockedAmount)
	}
	return nil
}
