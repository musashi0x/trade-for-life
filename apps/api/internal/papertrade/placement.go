package papertrade

import "github.com/shopspring/decimal"

// PlanPlacement decides what an accepted order does to the account: fill now as a
// taker (any MARKET order, or a LIMIT that the reference price already trades through),
// or rest and lock funds. It validates the request itself, so a caller cannot plan an
// order it forgot to validate.
//
// LIMIT_MAKER and the two stop types never fill on placement. A LIMIT_MAKER that would take
// is refused with PAPER_WOULD_MATCH_IMMEDIATELY; a stop whose trigger condition already holds
// against ref is refused with PAPER_WOULD_TRIGGER_IMMEDIATELY (Binance documents both). A
// trailing order without a stopPrice has no such check: its tracking simply starts with the
// next sample. Everything else rests with the reservation a LIMIT at the same price would take.
//
// ref is the newest price sample for the symbol. The caller has already rejected it if
// it is stale; the engine only refuses a non-positive one. A resting limit needs ref
// too: its EventTime becomes the order's accepted_price_time, and Triggers will only
// match the order against samples newer than that.
//
// Balances are read, never written. The caller applies the plan with ApplyFill or
// LockFunds inside the same locked transaction it read the balances in.
func PlanPlacement(
	req OrderRequest,
	f Filters,
	bal Balances,
	ref PriceSample,
	fees FeeSchedule,
) (Placement, error) {
	if err := fees.Validate(); err != nil {
		return Placement{}, err
	}
	if err := ValidateOrder(req, f); err != nil {
		return Placement{}, err
	}
	if !ref.Price.IsPositive() {
		return Placement{}, reject(ErrPriceUnavailable, "no price is available for %s", req.Symbol)
	}

	if req.Type == TypeMarket {
		return planMarket(req, f, bal, ref, fees)
	}
	return planLimit(req, f, bal, ref, fees)
}

// planMarket prices a market order at the reference plus slippage, rounded to the tick
// away from the user, and fills it in full as a taker.
func planMarket(req OrderRequest, f Filters, bal Balances, ref PriceSample, fees FeeSchedule) (Placement, error) {
	price := slippedPrice(req.Side, ref.Price, f.TickSize, fees.slippage())
	if !price.IsPositive() {
		// A SELL whose slipped price floors to zero ticks cannot be priced honestly.
		return Placement{}, reject(ErrPriceUnavailable, "price for %s is below one tick", req.Symbol)
	}

	qty := req.Quantity
	if req.QuoteQuantity.IsPositive() {
		qty = quoteToQuantity(req.QuoteQuantity, price, fees.Taker, f.StepSize)
		if !qty.IsPositive() {
			return Placement{}, reject(ErrInvalidQuantity,
				"amount %s %s buys less than the step size %s %s at price %s",
				req.QuoteQuantity, QuoteAsset, f.StepSize, req.BaseAsset, price)
		}
		if err := checkQuantity(qty, f); err != nil {
			return Placement{}, err
		}
	}

	fill := newFill(req.Side, price, qty, fees.Taker, LiquidityTaker, ref)
	if fill.QuoteAmount.LessThan(f.MinNotional) {
		return Placement{}, belowMinNotional(fill.QuoteAmount, f.MinNotional)
	}
	if err := checkFillAffordable(fill, req.BaseAsset, bal); err != nil {
		return Placement{}, err
	}
	return Placement{Fill: &fill, Quantity: qty}, nil
}

// planLimit fills a marketable LIMIT immediately as a taker and rests everything else.
//
// Marketable means the reference strictly trades through the limit, the same strict rule
// Triggers applies to resting orders: a limit placed exactly at the market rests. The taker
// price is the slipped reference capped at the limit (TakerFill), so the user is never filled
// worse than they asked. The notional floor was checked at the limit price, which is what
// Binance validates a LIMIT against, so it is not re-checked at the (better) fill price.
//
// A LIMIT_MAKER is checked against the same strict rule, so one priced exactly at the last
// trade rests here where Binance, which checks the best opposite book price inclusively, might
// refuse it. A stop type is checked against its trigger condition instead, inclusively, as the
// trigger itself is.
func planLimit(req OrderRequest, f Filters, bal Balances, ref PriceSample, fees FeeSchedule) (Placement, error) {
	limit := req.Price
	qty := req.Quantity

	switch {
	case req.Type == TypeLimitMaker && Marketable(req.Side, limit, ref.Price):
		return Placement{}, reject(ErrWouldMatchImmediately,
			"post-only %s at %s would match the market price %s immediately", req.Side, limit, ref.Price)

	case req.Type.IsStop() && req.StopPrice.IsPositive() &&
		StopConditionMet(req.Type, req.Side, req.StopPrice, ref.Price):
		return Placement{}, reject(ErrWouldTriggerImmediately,
			"%s %s with stop price %s would trigger immediately at the market price %s",
			req.Type, req.Side, req.StopPrice, ref.Price)

	case req.Type == TypeLimit && Marketable(req.Side, limit, ref.Price):
		fill := TakerFill(req.Side, limit, qty, ref, f.TickSize, fees)
		if err := checkFillAffordable(fill, req.BaseAsset, bal); err != nil {
			return Placement{}, err
		}
		return Placement{Fill: &fill, Quantity: qty}, nil
	}

	rest := RestLock(req.Side, req.BaseAsset, limit, qty, fees)
	if free := bal.Get(rest.LockAsset).Free; free.LessThan(rest.LockAmount) {
		return Placement{}, reject(ErrInsufficientBalance,
			"order needs %s %s but only %s is free", rest.LockAmount, rest.LockAsset, free)
	}
	return Placement{Rest: &rest, Quantity: qty}, nil
}

// RestLock is the reservation a resting limit-style order holds: the base quantity for a
// SELL, and for a BUY its notional plus the larger fee rate (buyLock). Stop orders hold it
// while they wait for their trigger, so a triggered stop can always pay for its own fill.
func RestLock(side Side, base string, limit, qty decimal.Decimal, fees FeeSchedule) RestPlan {
	if side == SideBuy {
		return RestPlan{LockAsset: QuoteAsset, LockAmount: buyLock(limit, qty, fees)}
	}
	return RestPlan{LockAsset: base, LockAmount: qty}
}

// TakerFill prices a limit-style order that is marketable against s: the reference slipped
// against the user and snapped to tick, capped at the limit so the user is never filled worse
// than they asked. The cap is also what keeps a BUY's cost inside the buyLock it reserved at
// its limit price, which is why the worker can take-fill a triggered stop against that lock.
func TakerFill(side Side, limit, qty decimal.Decimal, s PriceSample, tick decimal.Decimal, fees FeeSchedule) FillPlan {
	price := slippedPrice(side, s.Price, tick, fees.slippage())
	if side == SideBuy {
		price = decimal.Min(price, limit)
	} else {
		price = decimal.Max(price, limit)
	}
	return newFill(side, price, qty, fees.Taker, LiquidityTaker, s)
}

// slippedPrice moves the reference against the user by s and snaps it to the tick grid
// in the same direction: up for a BUY, down for a SELL. Rounding toward the user would
// hand back part of the slippage.
func slippedPrice(side Side, ref, tick, s decimal.Decimal) decimal.Decimal {
	one := decimal.NewFromInt(1)
	if side == SideBuy {
		return ceilTo(ref.Mul(one.Add(s)), tick)
	}
	return floorTo(ref.Mul(one.Sub(s)), tick)
}

// Marketable reports whether a limit at this price would execute against the reference
// right now. Equality is not marketable; see planLimit. The worker applies it to a stop that
// just triggered, against the triggering sample, to choose between a taker fill and resting.
func Marketable(side Side, limit, ref decimal.Decimal) bool {
	if side == SideBuy {
		return ref.LessThan(limit)
	}
	return ref.GreaterThan(limit)
}

// quoteToQuantity is the largest step multiple whose cost including the taker fee fits
// in quote: floor_step(quote / (price * (1 + taker))). Dividing by price*(1+taker)*step
// with QuoRem yields the step count exactly, so the result can never cost more than
// quote before fee rounding, which Div's 16-digit rounding could not promise.
func quoteToQuantity(quote, price, taker, step decimal.Decimal) decimal.Decimal {
	perStep := price.Mul(decimal.NewFromInt(1).Add(taker)).Mul(step)
	steps, _ := quote.QuoRem(perStep, 0)
	return steps.Mul(step)
}

// buyLock is what a resting BUY reserves: its notional plus the larger of the two fee
// rates, so the reservation covers the fill whichever role it ends up taking. The fee
// part is rounded up exactly as newFill rounds a fee, which guarantees the lock is never
// smaller than the cost ApplyFill will later charge against it.
func buyLock(limit, qty decimal.Decimal, fees FeeSchedule) decimal.Decimal {
	notional := limit.Mul(qty)
	maxFee := decimal.Max(fees.Maker, fees.Taker)
	return notional.Add(feeFor(notional, maxFee))
}

// newFill prices a full fill. The fee is rounded up to Scale: rounding it down would
// let many small fills each shave a fraction of a unit off the house.
func newFill(side Side, price, qty, rate decimal.Decimal, liq Liquidity, ref PriceSample) FillPlan {
	quote := price.Mul(qty)
	return FillPlan{
		Side:           side,
		Price:          price,
		Quantity:       qty,
		QuoteAmount:    quote,
		Fee:            feeFor(quote, rate),
		FeeRate:        rate,
		Liquidity:      liq,
		ReferencePrice: ref.Price,
		ReferenceTime:  ref.EventTime,
	}
}

func feeFor(quote, rate decimal.Decimal) decimal.Decimal {
	return quote.Mul(rate).RoundCeil(Scale)
}

// checkFillAffordable rejects an immediate fill the account's free balance cannot pay
// for. Locked funds belong to other open orders and never fund a new one.
func checkFillAffordable(fill FillPlan, base string, bal Balances) error {
	if fill.Side == SideBuy {
		cost := fill.buyCost()
		if free := bal.Get(QuoteAsset).Free; free.LessThan(cost) {
			return reject(ErrInsufficientBalance,
				"order costs %s %s but only %s is free", cost, QuoteAsset, free)
		}
		return nil
	}
	if free := bal.Get(base).Free; free.LessThan(fill.Quantity) {
		return reject(ErrInsufficientBalance,
			"order sells %s %s but only %s is free", fill.Quantity, base, free)
	}
	return nil
}
