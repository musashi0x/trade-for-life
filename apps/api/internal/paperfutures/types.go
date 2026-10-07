package paperfutures

import (
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
)

// Scale is the stored precision, shared with spot: NUMERIC(38,18).
const Scale = papertrade.Scale

// Side is the order direction, spelled as Binance spells it.
type Side = papertrade.Side

const (
	SideBuy  = papertrade.SideBuy
	SideSell = papertrade.SideSell
)

// PositionSide is the direction of an open position in one-way mode.
type PositionSide string

const (
	Long  PositionSide = "LONG"
	Short PositionSide = "SHORT"
)

// sign is +1 for a long and −1 for a short, the s in every PnL formula.
func (p PositionSide) sign() decimal.Decimal {
	if p == Short {
		return decimal.NewFromInt(-1)
	}
	return decimal.NewFromInt(1)
}

// opens returns the position side an order of this side opens in one-way mode.
func opens(side Side) PositionSide {
	if side == SideSell {
		return Short
	}
	return Long
}

// OrderType is the futures order kind. STOP_MARKET and TAKE_PROFIT_MARKET wait for their
// stop condition and then execute as market orders.
type OrderType string

const (
	TypeMarket           OrderType = "MARKET"
	TypeLimit            OrderType = "LIMIT"
	TypeStopMarket       OrderType = "STOP_MARKET"
	TypeTakeProfitMarket OrderType = "TAKE_PROFIT_MARKET"
)

func (t OrderType) valid() bool {
	switch t {
	case TypeMarket, TypeLimit, TypeStopMarket, TypeTakeProfitMarket:
		return true
	}
	return false
}

// IsStop reports whether the type waits for a stop condition.
func (t OrderType) IsStop() bool { return t == TypeStopMarket || t == TypeTakeProfitMarket }

// WorkingType chooses which price a stop condition reads.
type WorkingType string

const (
	// ContractPrice is the last trade price, Binance's default.
	ContractPrice WorkingType = "CONTRACT_PRICE"
	// MarkPrice is the mark price.
	MarkPrice WorkingType = "MARK_PRICE"
)

func (w WorkingType) valid() bool { return w == ContractPrice || w == MarkPrice }

// Liquidity is the role a fill played. Liquidations are takers with IsLiquidation set.
type Liquidity = papertrade.Liquidity

const (
	Maker = papertrade.LiquidityMaker
	Taker = papertrade.LiquidityTaker
)

// FeeSchedule is server policy, shared in shape with spot. SlippageBps pads taker fills
// against the user because the reference is the last trade, not the book.
type FeeSchedule = papertrade.FeeSchedule

// slippage is SlippageBps as a fraction.
func slippage(f FeeSchedule) decimal.Decimal { return decimal.New(int64(f.SlippageBps), -4) }

// PriceSample is one sampled price with its Binance event time.
type PriceSample = papertrade.PriceSample

// Filters are a futures symbol's trading rules. Tradable is false when any rule is missing,
// and every order on the symbol is refused.
type Filters struct {
	Tradable       bool
	TickSize       decimal.Decimal
	MinPrice       decimal.Decimal
	MaxPrice       decimal.Decimal
	StepSize       decimal.Decimal
	MinQty         decimal.Decimal
	MaxQty         decimal.Decimal
	MarketStepSize decimal.Decimal
	MarketMinQty   decimal.Decimal
	MarketMaxQty   decimal.Decimal
	MinNotional    decimal.Decimal
}

// Position is an open isolated position. A zero Quantity means there is none.
type Position struct {
	Side           PositionSide
	Quantity       decimal.Decimal
	EntryPrice     decimal.Decimal
	IsolatedMargin decimal.Decimal
	Leverage       int
}

// Open reports whether there is a position.
func (p Position) Open() bool { return p.Quantity.IsPositive() }

// OrderRequest is a placement as the engine sees it.
type OrderRequest struct {
	Symbol string
	Side   Side
	Type   OrderType
	// Quantity is zero only for a closePosition order.
	Quantity decimal.Decimal
	// Price is the limit price of a LIMIT; zero otherwise.
	Price decimal.Decimal
	// StopPrice is the trigger of a stop type; zero otherwise.
	StopPrice     decimal.Decimal
	WorkingType   WorkingType
	ReduceOnly    bool
	ClosePosition bool
}

// Error is the spot engine's rejection type: a code the API maps to a status, and a message
// safe to show the user. Futures shares it so one error path serves both markets.
type Error = papertrade.Error

// Sentinels. The ones spot already defines are reused where the meaning is the same; the
// futures-only ones are new codes that must also land in paperapi's statusByCode and the
// contracts' PaperErrorCode.
var (
	ErrInvalidOrder            = papertrade.ErrInvalidOrder
	ErrInvalidPrice            = papertrade.ErrInvalidPrice
	ErrInvalidQuantity         = papertrade.ErrInvalidQuantity
	ErrInvalidStopPrice        = papertrade.ErrInvalidStopPrice
	ErrMinNotional             = papertrade.ErrMinNotional
	ErrPriceUnavailable        = papertrade.ErrPriceUnavailable
	ErrWouldTriggerImmediately = papertrade.ErrWouldTriggerImmediately
	ErrTooManyOpenOrders       = papertrade.ErrTooManyOpenOrders
	ErrOrderNotOpen            = papertrade.ErrOrderNotOpen

	ErrSymbolUnavailable = &Error{
		Code:    "PAPER_FUTURES_SYMBOL_UNAVAILABLE",
		Message: "symbol is not available for paper futures",
	}
	ErrInsufficientMargin = &Error{
		Code:    "PAPER_FUTURES_INSUFFICIENT_MARGIN",
		Message: "insufficient margin",
	}
	ErrReduceOnlyRejected = &Error{
		Code:    "PAPER_FUTURES_REDUCE_ONLY_REJECTED",
		Message: "a reduce-only order would not reduce the position",
	}
	ErrLeverageNotAllowed = &Error{
		Code:    "PAPER_FUTURES_LEVERAGE_NOT_ALLOWED",
		Message: "the position size is too large for this leverage",
	}
	ErrLeverageLocked = &Error{
		Code:    "PAPER_FUTURES_LEVERAGE_LOCKED",
		Message: "leverage cannot change while the symbol has a position or open orders",
	}
	ErrMarginReduceLimit = &Error{
		Code:    "PAPER_FUTURES_MARGIN_REDUCE_LIMIT",
		Message: "that much margin cannot be removed from the position",
	}
	ErrTransferInsufficient = &Error{
		Code:    "PAPER_TRANSFER_INSUFFICIENT",
		Message: "the amount is not available to transfer",
	}
)

// FuturesErrorCodes lists every code only futures returns, for the API's mapping test.
var FuturesErrorCodes = []string{
	ErrSymbolUnavailable.Code, ErrInsufficientMargin.Code, ErrReduceOnlyRejected.Code,
	ErrLeverageNotAllowed.Code, ErrLeverageLocked.Code, ErrMarginReduceLimit.Code,
	ErrTransferInsufficient.Code,
}

func reject(sentinel *Error, format string, args ...any) *Error {
	return &Error{Code: sentinel.Code, Message: fmt.Sprintf(format, args...)}
}

// FundingHint completes an insufficient-margin message with the way out: the futures wallet
// is funded only by transfers from the spot paper account, so name the transfer that covers
// the shortfall, rounded up to the cent.
func FundingHint(need, free decimal.Decimal) string {
	if !free.IsPositive() {
		return "; the futures wallet is empty, so transfer USDT from spot first"
	}
	return fmt.Sprintf("; transfer at least %s USDT from spot to cover it", need.Sub(free).RoundCeil(2))
}

// Decimal helpers, exact for any positive unit (see papertrade's floorTo/ceilTo).

func onGrid(x, unit decimal.Decimal) bool {
	_, r := x.QuoRem(unit, 0)
	return r.IsZero()
}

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

// up and down round to Scale; every charge to the user rounds up, every credit down.
func up(x decimal.Decimal) decimal.Decimal   { return x.RoundCeil(Scale) }
func down(x decimal.Decimal) decimal.Decimal { return x.RoundFloor(Scale) }

// divScale divides with enough guard digits that the Scale-rounded result is exact.
func divScale(x, y decimal.Decimal) decimal.Decimal { return x.DivRound(y, Scale+8) }
