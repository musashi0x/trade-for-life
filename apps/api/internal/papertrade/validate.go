package papertrade

import "github.com/shopspring/decimal"

// ValidateOrder checks a request's shape and then its fit against the symbol's filters,
// in the order the design fixes: shape, symbol availability, price grid, stop-price grid,
// trailing delta, quantity grid and range, then minimum notional. The first failure wins, so
// a client fixing errors one at a time sees them in a stable sequence.
//
// A MARKET order's notional is not checked here because its fill price is unknown until
// PlanPlacement reads the reference price; PlanPlacement checks it there. A quoteQuantity is
// the exception: the fill never costs more than the quote, so a quote below the minimum can
// never pass, and rejecting it here names the amount the user actually typed. Every other type
// is checked at its limit price, which is what Binance validates a limit-style order against.
//
// Checks that need the reference price (a stop that would trigger at once, a post-only order
// that would take) are PlanPlacement's, not this function's.
//
// Every rejection for a price, quantity or notional names the offending value and the limit
// it broke; the web shows these messages verbatim.
func ValidateOrder(req OrderRequest, f Filters) error {
	if err := validateShape(req); err != nil {
		return err
	}
	if err := validateSymbol(req, f); err != nil {
		return err
	}
	if req.Type.HasLimitPrice() {
		if err := checkPrice(req.Price, f); err != nil {
			return err
		}
	}
	if req.StopPrice.IsPositive() && !onGrid(req.StopPrice, f.TickSize) {
		return reject(ErrInvalidStopPrice, "stop price %s is not a multiple of tick size %s", req.StopPrice, f.TickSize)
	}
	if req.TrailingDelta != 0 {
		if err := checkTrailingDelta(req, f); err != nil {
			return err
		}
	}
	if !req.Quantity.IsZero() {
		if err := checkQuantity(req.Quantity, f); err != nil {
			return err
		}
	}
	if req.Type.HasLimitPrice() {
		if notional := req.Price.Mul(req.Quantity); notional.LessThan(f.MinNotional) {
			return belowMinNotional(notional, f.MinNotional)
		}
	}
	if req.QuoteQuantity.IsPositive() && req.QuoteQuantity.LessThan(f.MinNotional) {
		return belowMinNotional(req.QuoteQuantity, f.MinNotional)
	}
	return nil
}

// checkPrice applies PRICE_FILTER to a limit price: positive and on the tick grid.
func checkPrice(price decimal.Decimal, f Filters) error {
	if !price.IsPositive() {
		return reject(ErrInvalidPrice, "price %s must be greater than zero", price)
	}
	if !onGrid(price, f.TickSize) {
		return reject(ErrInvalidPrice, "price %s is not a multiple of tick size %s", price, f.TickSize)
	}
	return nil
}

// checkTrailingDelta applies the symbol's trailing permission and TRAILING_DELTA filter.
func checkTrailingDelta(req OrderRequest, f Filters) error {
	if !f.AllowTrailingStop {
		return reject(ErrInvalidTrailingDelta, "symbol %q does not allow trailing stops", req.Symbol)
	}
	lo, hi := f.Trailing.For(req.Type, req.Side)
	if req.TrailingDelta < lo || req.TrailingDelta > hi {
		return reject(ErrInvalidTrailingDelta,
			"trailing delta %d is outside the allowed range %d to %d", req.TrailingDelta, lo, hi)
	}
	return nil
}

// For returns the [min, max] basis-point range that applies to a trailing order of this type
// and side. "Above" covers the orders whose stop sits above the market (STOP_LOSS_LIMIT BUY,
// TAKE_PROFIT_LIMIT SELL), "below" the ones whose stop sits under it (STOP_LOSS_LIMIT SELL,
// TAKE_PROFIT_LIMIT BUY). Any other type has no range: (0, -1) admits nothing.
func (b TrailingDeltaBounds) For(t OrderType, side Side) (lo, hi int32) {
	above := (t == TypeStopLossLimit && side == SideBuy) || (t == TypeTakeProfitLimit && side == SideSell)
	below := (t == TypeStopLossLimit && side == SideSell) || (t == TypeTakeProfitLimit && side == SideBuy)
	switch {
	case above:
		return b.MinAbove, b.MaxAbove
	case below:
		return b.MinBelow, b.MaxBelow
	}
	return 0, -1
}

// belowMinNotional is the one wording of PAPER_MIN_NOTIONAL, so the limit, market and quote
// paths cannot drift apart.
func belowMinNotional(value, minimum decimal.Decimal) *Error {
	return reject(ErrMinNotional, "order value %s %s is below the minimum %s %s", value, QuoteAsset, minimum, QuoteAsset)
}

// validateShape rejects requests that are malformed regardless of symbol: these are
// client bugs, not trading decisions, so they get PAPER_INVALID_ORDER. A non-positive limit
// price is left to the price check, which reports it as PAPER_INVALID_PRICE.
func validateShape(req OrderRequest) error {
	if !req.Side.valid() {
		return reject(ErrInvalidOrder, "side %q is not BUY or SELL", req.Side)
	}
	if !req.Type.valid() {
		return reject(ErrInvalidOrder,
			"type %q is not MARKET, LIMIT, LIMIT_MAKER, STOP_LOSS_LIMIT or TAKE_PROFIT_LIMIT", req.Type)
	}
	if req.Quantity.IsNegative() || req.QuoteQuantity.IsNegative() {
		return reject(ErrInvalidOrder, "quantity and quoteQuantity must not be negative")
	}
	if req.StopPrice.IsNegative() || req.TrailingDelta < 0 {
		return reject(ErrInvalidOrder, "stopPrice and trailingDelta must not be negative")
	}

	hasTrigger := req.StopPrice.IsPositive() || req.TrailingDelta > 0
	switch {
	case req.Type.IsStop() && !hasTrigger:
		return reject(ErrInvalidOrder, "a %s order needs a stopPrice or a trailingDelta", req.Type)
	case !req.Type.IsStop() && hasTrigger:
		return reject(ErrInvalidOrder,
			"stopPrice and trailingDelta are only allowed on STOP_LOSS_LIMIT and TAKE_PROFIT_LIMIT orders")
	}

	hasQty := req.Quantity.IsPositive()
	hasQuote := req.QuoteQuantity.IsPositive()
	switch {
	case hasQty && hasQuote:
		return reject(ErrInvalidOrder, "set exactly one of quantity and quoteQuantity")
	case !hasQty && !hasQuote:
		return reject(ErrInvalidOrder, "quantity must be greater than zero")
	case hasQuote && (req.Type != TypeMarket || req.Side != SideBuy):
		return reject(ErrInvalidOrder, "quoteQuantity is only allowed on a MARKET BUY")
	}

	if req.Type == TypeMarket && !req.Price.IsZero() {
		return reject(ErrInvalidOrder, "price is not allowed on a MARKET order")
	}
	return nil
}

// validateSymbol rejects a symbol the engine cannot account for: one whose filters were
// never stored (zero tick or step would make every grid check divide by zero), or one
// that is not a BASE/USDT pair, since cost basis and equity are keyed on that shape.
func validateSymbol(req OrderRequest, f Filters) error {
	pairOK := req.BaseAsset != "" && req.BaseAsset != QuoteAsset && req.Symbol == req.BaseAsset+QuoteAsset
	if !pairOK {
		return reject(ErrSymbolUnavailable, "symbol %q is not a %s pair", req.Symbol, QuoteAsset)
	}
	filtersOK := f.TickSize.IsPositive() &&
		f.StepSize.IsPositive() &&
		!f.MinQty.IsNegative() &&
		!f.MaxQty.IsNegative() &&
		!f.MinNotional.IsNegative()
	if !filtersOK {
		return reject(ErrSymbolUnavailable, "symbol %q has no trading filters", req.Symbol)
	}
	return nil
}

// checkQuantity applies the LOT_SIZE filter: on the step grid and within [MinQty,
// MaxQty]. It is shared with the quote-quantity path, where the quantity is derived
// rather than supplied but must satisfy the same filter.
func checkQuantity(qty decimal.Decimal, f Filters) error {
	if !onGrid(qty, f.StepSize) {
		return reject(ErrInvalidQuantity, "quantity %s is not a multiple of step size %s", qty, f.StepSize)
	}
	if qty.LessThan(f.MinQty) {
		return reject(ErrInvalidQuantity, "quantity %s is below the minimum %s", qty, f.MinQty)
	}
	if f.MaxQty.IsPositive() && qty.GreaterThan(f.MaxQty) {
		return reject(ErrInvalidQuantity, "quantity %s is above the maximum %s", qty, f.MaxQty)
	}
	return nil
}

// onGrid reports whether x is an exact multiple of unit. QuoRem at precision zero
// divides exactly, where Div would round at 16 digits and could call an off-grid
// price on-grid.
func onGrid(x, unit decimal.Decimal) bool {
	_, r := x.QuoRem(unit, 0)
	return r.IsZero()
}

// floorTo rounds x down to a multiple of unit; ceilTo rounds it up. Both are exact for
// any positive unit, including ones that are not a power of ten. QuoRem truncates
// toward zero, so the sign of the remainder says which way to step.
func floorTo(x, unit decimal.Decimal) decimal.Decimal {
	q, r := x.QuoRem(unit, 0)
	if r.IsNegative() {
		q = q.Sub(decimal.NewFromInt(1))
	}
	return q.Mul(unit)
}

func ceilTo(x, unit decimal.Decimal) decimal.Decimal {
	q, r := x.QuoRem(unit, 0)
	if r.IsPositive() {
		q = q.Add(decimal.NewFromInt(1))
	}
	return q.Mul(unit)
}
