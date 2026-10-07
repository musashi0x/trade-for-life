package paperfutures

import "github.com/shopspring/decimal"

// ValidateOrder checks a request's shape and its fit against the symbol's filters, in a fixed
// order so a client fixing errors one at a time sees them in a stable sequence: shape, symbol,
// limit price, stop price, quantity, then minimum notional.
//
// Quantity grids follow Binance: a LIMIT obeys LOT_SIZE, and anything that executes as a
// market order (MARKET, and the stop-market types when they trigger) obeys MARKET_LOT_SIZE.
// Minimum notional is checked at the limit price for a LIMIT and at the stop price for a stop;
// a MARKET's is checked by the placement planner once the fill price is known. Reduce-only and
// close-position orders are exempt from the minimum, as on Binance ("unless you choose reduce
// only"): a position below the minimum must still be closable.
//
// Whether a reduce-only order reduces, and whether a stop would trigger at once, depend on the
// position and the price, so those checks are the planner's.
func ValidateOrder(req OrderRequest, f Filters) error {
	if err := validateShape(req); err != nil {
		return err
	}
	if !f.Tradable {
		return reject(ErrSymbolUnavailable, "symbol %q is not available for paper futures", req.Symbol)
	}
	if req.Type == TypeLimit {
		if err := checkPrice(ErrInvalidPrice, "price", req.Price, f); err != nil {
			return err
		}
	}
	if req.Type.IsStop() {
		if err := checkPrice(ErrInvalidStopPrice, "stop price", req.StopPrice, f); err != nil {
			return err
		}
	}
	if req.ClosePosition {
		return nil
	}
	if err := checkQuantity(req, f); err != nil {
		return err
	}
	if req.ReduceOnly || req.Type == TypeMarket {
		return nil
	}
	at := req.Price
	if req.Type.IsStop() {
		at = req.StopPrice
	}
	return CheckMinNotional(req.Quantity.Mul(at), f)
}

// CheckMinNotional applies MIN_NOTIONAL to an order value.
func CheckMinNotional(value decimal.Decimal, f Filters) error {
	if value.LessThan(f.MinNotional) {
		return reject(ErrMinNotional, "order value %s USDT is below the minimum %s USDT", value, f.MinNotional)
	}
	return nil
}

func validateShape(req OrderRequest) error {
	if req.Side != SideBuy && req.Side != SideSell {
		return reject(ErrInvalidOrder, "side %q is not BUY or SELL", req.Side)
	}
	if !req.Type.valid() {
		return reject(ErrInvalidOrder, "type %q is not MARKET, LIMIT, STOP_MARKET or TAKE_PROFIT_MARKET", req.Type)
	}
	if req.WorkingType != "" && !req.WorkingType.valid() {
		return reject(ErrInvalidOrder, "workingType %q is not CONTRACT_PRICE or MARK_PRICE", req.WorkingType)
	}
	if req.WorkingType != "" && !req.Type.IsStop() {
		return reject(ErrInvalidOrder, "workingType applies only to stop orders")
	}
	if req.Type != TypeLimit && !req.Price.IsZero() {
		return reject(ErrInvalidOrder, "price applies only to LIMIT orders")
	}
	if !req.Type.IsStop() && !req.StopPrice.IsZero() {
		return reject(ErrInvalidOrder, "stopPrice applies only to STOP_MARKET and TAKE_PROFIT_MARKET")
	}
	if req.ClosePosition {
		if !req.Type.IsStop() {
			return reject(ErrInvalidOrder, "closePosition applies only to STOP_MARKET and TAKE_PROFIT_MARKET")
		}
		if req.ReduceOnly {
			return reject(ErrInvalidOrder, "closePosition cannot be combined with reduceOnly")
		}
		if !req.Quantity.IsZero() {
			return reject(ErrInvalidOrder, "a closePosition order takes no quantity")
		}
		return nil
	}
	if !req.Quantity.IsPositive() {
		return reject(ErrInvalidQuantity, "quantity %s must be greater than zero", req.Quantity)
	}
	return nil
}

func checkPrice(sentinel *Error, name string, price decimal.Decimal, f Filters) error {
	if !price.IsPositive() {
		return reject(sentinel, "%s %s must be greater than zero", name, price)
	}
	if !onGrid(price, f.TickSize) {
		return reject(sentinel, "%s %s is not a multiple of tick size %s", name, price, f.TickSize)
	}
	if f.MinPrice.IsPositive() && price.LessThan(f.MinPrice) {
		return reject(sentinel, "%s %s is below the minimum %s", name, price, f.MinPrice)
	}
	if f.MaxPrice.IsPositive() && price.GreaterThan(f.MaxPrice) {
		return reject(sentinel, "%s %s is above the maximum %s", name, price, f.MaxPrice)
	}
	return nil
}

func checkQuantity(req OrderRequest, f Filters) error {
	step, lo, hi := f.StepSize, f.MinQty, f.MaxQty
	if req.Type != TypeLimit {
		step, lo, hi = f.MarketStepSize, f.MarketMinQty, f.MarketMaxQty
	}
	qty := req.Quantity
	if !onGrid(qty, step) {
		return reject(ErrInvalidQuantity, "quantity %s is not a multiple of step size %s", qty, step)
	}
	if qty.LessThan(lo) {
		return reject(ErrInvalidQuantity, "quantity %s is below the minimum %s", qty, lo)
	}
	if hi.IsPositive() && qty.GreaterThan(hi) {
		return reject(ErrInvalidQuantity, "quantity %s is above the maximum %s", qty, hi)
	}
	return nil
}
