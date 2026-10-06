package papertrade

import "github.com/shopspring/decimal"

// OCORequest is an OCO (one-cancels-the-other) list in Binance's legacy shape: a LIMIT_MAKER
// leg at Price and a STOP_LOSS_LIMIT leg that triggers at StopPrice and then works at
// StopLimitPrice, both with the same side and Quantity. When either leg fills, or the stop leg
// triggers, the other leg expires.
type OCORequest struct {
	Symbol    string
	BaseAsset string
	Side      Side
	Quantity  decimal.Decimal
	// Price is the LIMIT_MAKER leg's limit.
	Price decimal.Decimal
	// StopPrice is the stop leg's trigger; StopLimitPrice is its limit once triggered.
	StopPrice      decimal.Decimal
	StopLimitPrice decimal.Decimal
}

// Legs returns the two orders the list is made of, as single-order requests: the
// LIMIT_MAKER leg and the STOP_LOSS_LIMIT leg.
func (r OCORequest) Legs() (limit, stop OrderRequest) {
	limit = OrderRequest{
		Symbol: r.Symbol, BaseAsset: r.BaseAsset, Side: r.Side, Type: TypeLimitMaker,
		Quantity: r.Quantity, Price: r.Price,
	}
	stop = OrderRequest{
		Symbol: r.Symbol, BaseAsset: r.BaseAsset, Side: r.Side, Type: TypeStopLossLimit,
		Quantity: r.Quantity, Price: r.StopLimitPrice, StopPrice: r.StopPrice,
	}
	return limit, stop
}

// OCOPlan is an accepted OCO list: its two legs and the single reservation the list holds.
// The legs themselves reserve nothing; see PlanOCO.
type OCOPlan struct {
	Limit OrderRequest
	Stop  OrderRequest
	Lock  RestPlan
}

// ValidateOCO checks an OCO list against the symbol's filters without the reference price:
// each leg as an order of its own type (shape, symbol, price grids, quantity, notional at its
// limit), then the symbol's OCO permission. The first failure wins.
func ValidateOCO(req OCORequest, f Filters) error {
	limit, stop := req.Legs()
	if err := ValidateOrder(limit, f); err != nil {
		return err
	}
	if !f.OCOAllowed {
		return reject(ErrInvalidOrder, "symbol %q does not allow OCO order lists", req.Symbol)
	}
	if !req.StopPrice.IsPositive() {
		return reject(ErrInvalidOrder, "an OCO list needs a stopPrice greater than zero")
	}
	return ValidateOrder(stop, f)
}

// PlanOCO validates an OCO list and plans its reservation.
//
// The prices must straddle the reference strictly, as Binance requires: a SELL list needs
// price > reference > stopPrice, a BUY list price < reference < stopPrice. That also means the
// limit leg cannot take on arrival and the stop leg cannot trigger on arrival.
//
// The list reserves once, for whichever leg ends up filling, because only one of them can: the
// base quantity for a SELL, and for a BUY the larger of the two legs' resting-limit locks
// (price x quantity plus the larger fee rate). Binance does not document how it reserves for a
// list; this is the simulator's choice, and it is what lets a fill or a cancel release the
// reservation exactly once from the list instead of from two legs.
func PlanOCO(req OCORequest, f Filters, bal Balances, ref PriceSample, fees FeeSchedule) (OCOPlan, error) {
	if err := fees.Validate(); err != nil {
		return OCOPlan{}, err
	}
	if err := ValidateOCO(req, f); err != nil {
		return OCOPlan{}, err
	}
	if !ref.Price.IsPositive() {
		return OCOPlan{}, reject(ErrPriceUnavailable, "no price is available for %s", req.Symbol)
	}

	last := ref.Price
	switch req.Side {
	case SideSell:
		if straddles := req.Price.GreaterThan(last) && last.GreaterThan(req.StopPrice); !straddles {
			return OCOPlan{}, reject(ErrInvalidOCOPrices,
				"a SELL OCO needs price %s > market price %s > stop price %s", req.Price, last, req.StopPrice)
		}
	case SideBuy:
		if straddles := req.Price.LessThan(last) && last.LessThan(req.StopPrice); !straddles {
			return OCOPlan{}, reject(ErrInvalidOCOPrices,
				"a BUY OCO needs price %s < market price %s < stop price %s", req.Price, last, req.StopPrice)
		}
	}

	limit, stop := req.Legs()
	lock := RestLock(req.Side, req.BaseAsset, req.Price, req.Quantity, fees)
	if req.Side == SideBuy {
		stopLock := RestLock(req.Side, req.BaseAsset, req.StopLimitPrice, req.Quantity, fees)
		lock.LockAmount = decimal.Max(lock.LockAmount, stopLock.LockAmount)
	}
	if free := bal.Get(lock.LockAsset).Free; free.LessThan(lock.LockAmount) {
		return OCOPlan{}, reject(ErrInsufficientBalance,
			"order list needs %s %s but only %s is free", lock.LockAmount, lock.LockAsset, free)
	}
	return OCOPlan{Limit: limit, Stop: stop, Lock: lock}, nil
}
