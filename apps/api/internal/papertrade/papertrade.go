// Package papertrade is the pure accounting engine behind simulated spot trading:
// order validation against Binance's symbol filters, fill planning, limit-order
// triggering, balance and cost-basis updates, and equity marking.
//
// It does no I/O on purpose. Every mutation of a paper account happens inside one
// Postgres transaction that holds the account row FOR UPDATE, and both the API (market
// and marketable-limit fills) and the worker (resting-limit fills) run that
// transaction. Keeping the arithmetic here — values in, values out — means the two
// processes cannot drift apart on how a fill moves money, the math is testable
// without Redis or Postgres, and the caller's transaction stays a thin "read rows,
// call the engine, write rows" sequence.
//
// Every amount is a decimal.Decimal. Binance quotes prices and quantities with up to
// eight decimals, and the paper tables store NUMERIC(38,18); binary floats would turn
// "is this on the tick grid" and "can this account afford it" into epsilon guesses.
// Results that could carry more than Scale fractional digits are rounded at the point
// they are produced, always in the direction that is worse for the user (fees and
// locks up), so a value read back from Postgres equals the value the engine produced.
//
// The engine is conservative by design: when the simulation has to choose, it misses a
// fill rather than inventing one, and it charges the user rather than the house.
package papertrade

import "github.com/shopspring/decimal"

// QuoteAsset is the only quote currency paper trading supports. Fees, cost basis and
// equity are all denominated in it, which is what lets a position's average cost be a
// single number rather than a basket.
const QuoteAsset = "USDT"

// Scale is the number of fractional digits the paper tables store (NUMERIC(38,18)).
// Any engine output that could exceed it is rounded to it before it leaves the
// package; otherwise Postgres would round on insert and the stored balance would
// silently differ from the one the engine checked.
const Scale int32 = 18

// Side is the order direction, spelled the way Binance spells it.
type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

func (s Side) valid() bool { return s == SideBuy || s == SideSell }

// OrderType is the order kind, spelled the way Binance spells it.
//
// LIMIT_MAKER is a post-only limit: it is refused rather than allowed to take liquidity on
// arrival, and after that it rests and matches exactly like a LIMIT. The two stop types are
// limits that wait for a trigger (a stopPrice, a trailingDelta, or both) before they start
// working; until then they hold the same reservation a resting LIMIT would.
type OrderType string

const (
	TypeMarket          OrderType = "MARKET"
	TypeLimit           OrderType = "LIMIT"
	TypeLimitMaker      OrderType = "LIMIT_MAKER"
	TypeStopLossLimit   OrderType = "STOP_LOSS_LIMIT"
	TypeTakeProfitLimit OrderType = "TAKE_PROFIT_LIMIT"
)

func (t OrderType) valid() bool {
	switch t {
	case TypeMarket, TypeLimit, TypeLimitMaker, TypeStopLossLimit, TypeTakeProfitLimit:
		return true
	}
	return false
}

// IsStop reports whether the type waits for a trigger before it works.
func (t OrderType) IsStop() bool { return t == TypeStopLossLimit || t == TypeTakeProfitLimit }

// HasLimitPrice reports whether the type carries a limit price: every type but MARKET.
func (t OrderType) HasLimitPrice() bool { return t.valid() && t != TypeMarket }

// OrderStatus is an order's lifecycle state. The names match Binance's, minus
// PARTIALLY_FILLED, which a full-fill simulator never produces. A stop order stays NEW
// before and after it triggers, as on Binance; EXPIRED is the losing leg of an OCO list.
type OrderStatus string

const (
	StatusNew      OrderStatus = "NEW"
	StatusFilled   OrderStatus = "FILLED"
	StatusCanceled OrderStatus = "CANCELED"
	StatusExpired  OrderStatus = "EXPIRED"
)

// Liquidity records whether a fill added liquidity (a resting limit that was traded
// through) or took it (a market order, or a limit that was marketable on arrival). It
// decides which fee rate applies and is stored on the fill for audit.
type Liquidity string

const (
	LiquidityMaker Liquidity = "MAKER"
	LiquidityTaker Liquidity = "TAKER"
)

// Filters are the subset of a symbol's Binance exchange filters the simulator enforces,
// so that an order the sim accepts is one Binance would also have accepted. TickSize
// and StepSize are mandatory; a zero value means the universe refresh has not stored
// filters for the symbol yet, and the symbol is treated as unavailable rather than
// guessed at. MaxQty zero means "no maximum".
//
// Trailing, AllowTrailingStop and OCOAllowed are the symbol's trailing-stop and OCO rules.
// Their zero values refuse what they govern (no trailing range, no permission), so a caller
// that forgets to resolve them fails closed rather than accepting any delta.
type Filters struct {
	TickSize    decimal.Decimal
	StepSize    decimal.Decimal
	MinQty      decimal.Decimal
	MaxQty      decimal.Decimal
	MinNotional decimal.Decimal

	Trailing          TrailingDeltaBounds
	AllowTrailingStop bool
	OCOAllowed        bool
}

// TrailingDeltaBounds are the basis-point ranges a trailingDelta must lie in, from the
// symbol's TRAILING_DELTA filter. Above applies to trailing orders whose stop sits above the
// market, Below to those whose stop sits below it.
type TrailingDeltaBounds struct {
	MinAbove int32
	MaxAbove int32
	MinBelow int32
	MaxBelow int32
}

// DefaultTrailingDeltaBounds apply to a symbol that publishes no TRAILING_DELTA filter:
// 10 to 2000 basis points (0.1% to 20%) in both directions.
var DefaultTrailingDeltaBounds = TrailingDeltaBounds{MinAbove: 10, MaxAbove: 2000, MinBelow: 10, MaxBelow: 2000}

// FeeSchedule is server configuration, never client input. Maker and Taker are rates
// (0.001 is 0.1%), and SlippageBps pads market fills against the user because the
// reference is the last trade price, not the best bid or ask.
type FeeSchedule struct {
	Maker       decimal.Decimal
	Taker       decimal.Decimal
	SlippageBps int
}

// Validate rejects a schedule that would let a fill pay the user. It returns a plain
// error rather than a *Error because a bad schedule is a deployment fault, not
// something the client did.
func (f FeeSchedule) Validate() error {
	switch {
	case f.Maker.IsNegative():
		return errInvalidSchedule("maker fee is negative")
	case f.Taker.IsNegative():
		return errInvalidSchedule("taker fee is negative")
	case f.SlippageBps < 0:
		return errInvalidSchedule("slippage is negative")
	}
	return nil
}

// slippage is SlippageBps as a fraction (5 bps is 0.0005).
func (f FeeSchedule) slippage() decimal.Decimal {
	return decimal.New(int64(f.SlippageBps), -4)
}

// PriceSample is one last-trade price from the live feed. EventTime is Binance's event
// time in epoch milliseconds, not the server's clock: comparing two samples' event
// times is immune to skew between the worker and the API.
type PriceSample struct {
	Price     decimal.Decimal
	EventTime int64
}

// OrderRequest is a placement as the engine sees it, after the API has resolved the
// symbol to its base asset. Exactly one of Quantity and QuoteQuantity is set, and
// QuoteQuantity is only meaningful for a MARKET BUY ("spend 100 USDT"), the one case
// where the base quantity cannot be known until the fill price is.
type OrderRequest struct {
	Symbol    string
	BaseAsset string
	Side      Side
	Type      OrderType

	// Quantity is the base-asset quantity; zero when QuoteQuantity is used.
	Quantity decimal.Decimal
	// QuoteQuantity is the USDT to spend on a MARKET BUY; zero otherwise.
	QuoteQuantity decimal.Decimal
	// Price is the limit price for every type but MARKET; zero for MARKET.
	Price decimal.Decimal

	// StopPrice is the trigger price of a stop type, or with TrailingDelta the price at which
	// trailing starts; zero when absent. TrailingDelta is the trailing distance in basis points;
	// zero when absent. Both are only allowed on STOP_LOSS_LIMIT and TAKE_PROFIT_LIMIT, which
	// need at least one of them.
	StopPrice     decimal.Decimal
	TrailingDelta int32
}

// Balance is one asset's holdings. Locked is what open orders have reserved; only Free
// can fund a new order.
type Balance struct {
	Free   decimal.Decimal
	Locked decimal.Decimal
}

// Total is Free plus Locked, the quantity the account actually owns.
func (b Balance) Total() decimal.Decimal { return b.Free.Add(b.Locked) }

// Balances maps asset to balance. A missing asset is a zero balance, so callers can
// pass only the rows they loaded. Engine functions never mutate the map they are given;
// they return a modified copy, which lets a caller discard the result on error without
// having to undo anything.
type Balances map[string]Balance

// Clone returns an independent copy. A nil receiver yields an empty, writable map so
// that a caller who loaded no rows can still be handed a result to write into.
func (b Balances) Clone() Balances {
	out := make(Balances, len(b)+2)
	for k, v := range b {
		out[k] = v
	}
	return out
}

// Get returns the balance for asset, or the zero balance when it is absent.
func (b Balances) Get(asset string) Balance { return b[asset] }

// Position is the cost basis for one base asset. Quantity is deliberately absent: it is
// the base asset's Balance.Total, so there is one source of truth for holdings and a
// position can never disagree with the balance it describes.
type Position struct {
	AvgCost     decimal.Decimal
	RealizedPnL decimal.Decimal
}

// FillPlan is a fill the engine has priced but not yet applied. QuoteAmount is
// Price*Quantity before the fee; the fee is always in USDT, so a BUY costs
// QuoteAmount+Fee and a SELL credits QuoteAmount-Fee. ReferencePrice and ReferenceTime
// record the sample the fill was priced from, so the gap between simulated and real
// execution can be measured later.
type FillPlan struct {
	Side           Side
	Price          decimal.Decimal
	Quantity       decimal.Decimal
	QuoteAmount    decimal.Decimal
	Fee            decimal.Decimal
	FeeRate        decimal.Decimal
	Liquidity      Liquidity
	ReferencePrice decimal.Decimal
	ReferenceTime  int64
}

// buyCost is the USDT a BUY fill debits; sellProceeds is the USDT a SELL fill credits.
// Both put the fee on the USDT side so cost basis stays in one currency.
func (f FillPlan) buyCost() decimal.Decimal      { return f.QuoteAmount.Add(f.Fee) }
func (f FillPlan) sellProceeds() decimal.Decimal { return f.QuoteAmount.Sub(f.Fee) }

// RestPlan is what a resting limit order must reserve: LockAmount of LockAsset moves
// from free to locked when the order is accepted and back when it fills or is
// cancelled.
type RestPlan struct {
	LockAsset  string
	LockAmount decimal.Decimal
}

// Placement is the outcome of planning an accepted order. Exactly one of Fill and Rest
// is non-nil. Quantity is the final base quantity, which for a quote-quantity market
// buy is the derived one and therefore the value to store on the order row.
type Placement struct {
	Fill     *FillPlan
	Rest     *RestPlan
	Quantity decimal.Decimal
}
