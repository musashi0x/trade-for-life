// Package signalbot trades confirmed crossovers in a user's paper futures wallet: long on an
// UP cross, short on a DOWN cross, each entry followed by a stop-loss and a take-profit that
// close the whole position.
//
// This file is the pure part: configuration, the hold/open/reverse decision, sizing, exit
// prices and order ids. The executor (bot.go) does the I/O.
package signalbot

import (
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
)

// Decision statuses.
const (
	StatusOpened   = "OPENED"
	StatusReversed = "REVERSED"
	StatusSkipped  = "SKIPPED"
	StatusFailed   = "FAILED"
)

// Decision reasons.
const (
	ReasonStaleSignal           = "STALE_SIGNAL"
	ReasonSameDirection         = "SAME_DIRECTION"
	ReasonManualExposure        = "MANUAL_EXPOSURE"
	ReasonNotPerpetual          = "NOT_PERPETUAL"
	ReasonMaxPositions          = "MAX_POSITIONS"
	ReasonPriceUnavailable      = "PRICE_UNAVAILABLE"
	ReasonStopBeyondLiquidation = "STOP_BEYOND_LIQUIDATION"
	ReasonBelowMinNotional      = "BELOW_MIN_NOTIONAL"
	ReasonWalletUnfunded        = "WALLET_UNFUNDED"
	ReasonExitWouldTrigger      = "EXIT_WOULD_TRIGGER"
	ReasonRejected              = "REJECTED"
)

// Signal directions, as market_signals stores them.
const (
	DirectionUp   = "UP"
	DirectionDown = "DOWN"
)

// OrderPrefix marks every order the bot places. An open order without it is the user's.
const OrderPrefix = "bot-"

// Order legs, the suffix of a bot clientOrderId.
const (
	LegEntry      = "e"
	LegStopLoss   = "sl"
	LegTakeProfit = "tp"
	LegClose      = "x"
	// LegFlatten closes a position whose exit could not be placed because the price was
	// already past it.
	LegFlatten = "f"
)

// Timeframes a bot can follow: the ones the crossover producer confirms.
var Timeframes = []string{"1h", "4h", "1d"}

// fallbackMaintPct is the first-tier maintenance rate of the conservative fallback bracket,
// in percent. Config save checks the liquidation guard against it; the executor checks again
// with the symbol's own bracket.
var fallbackMaintPct = decimal.RequireFromString("2.5")

var hundred = decimal.NewFromInt(100)

// Config is one user's bot settings. Percentages are percent (2 is 2%).
type Config struct {
	Enabled       bool
	Timeframe     string
	MarginUSDT    decimal.Decimal
	Leverage      int
	MaxPositions  int
	StopLossPct   decimal.Decimal
	TakeProfitPct decimal.Decimal
}

// DefaultConfig is what a user who never saved a configuration sees.
func DefaultConfig() Config {
	return Config{
		Timeframe: "4h", MarginUSDT: decimal.NewFromInt(100), Leverage: 3, MaxPositions: 5,
		StopLossPct: decimal.NewFromInt(2), TakeProfitPct: decimal.NewFromInt(4),
	}
}

// ErrInvalidConfig is the rejection for a configuration out of bounds.
var ErrInvalidConfig = papertrade.ErrInvalidBotConfig

// ValidateConfig checks bounds and that the stop-loss sits inside the liquidation distance of
// the fallback bracket. The message names the field and the limit.
func ValidateConfig(c Config) error {
	if !validTimeframe(c.Timeframe) {
		return invalid("timeframe must be one of %s, got %q", strings.Join(Timeframes, ", "), c.Timeframe)
	}
	if err := decimalIn("marginUsdt", c.MarginUSDT, decimal.NewFromInt(10), decimal.NewFromInt(100_000)); err != nil {
		return err
	}
	if c.Leverage < 1 || c.Leverage > 20 {
		return invalid("leverage must be between 1 and 20, got %d", c.Leverage)
	}
	if c.MaxPositions < 1 || c.MaxPositions > 20 {
		return invalid("maxPositions must be between 1 and 20, got %d", c.MaxPositions)
	}
	if err := decimalIn("stopLossPct", c.StopLossPct, decimal.RequireFromString("0.1"), decimal.NewFromInt(50)); err != nil {
		return err
	}
	if err := decimalIn("takeProfitPct", c.TakeProfitPct, decimal.RequireFromString("0.1"), decimal.NewFromInt(500)); err != nil {
		return err
	}
	if limit := LiquidationLimitPct(c.Leverage, fallbackMaintPct); !c.StopLossPct.LessThan(limit) {
		return invalid("stopLossPct must be below %s at %dx leverage, got %s", limit, c.Leverage, c.StopLossPct)
	}
	return nil
}

// LiquidationLimitPct is the largest adverse move, in percent, an isolated position at this
// leverage survives: 100/leverage minus the maintenance rate in percent. A stop-loss must sit
// strictly inside it, or liquidation comes first and the stop never fires.
func LiquidationLimitPct(leverage int, maintPct decimal.Decimal) decimal.Decimal {
	return hundred.Div(decimal.NewFromInt(int64(leverage))).Sub(maintPct)
}

// Action is what the bot does with a signal on one symbol.
type Action int

const (
	ActionOpen Action = iota
	ActionReverse
	ActionHold
	ActionSkip
)

// SymbolState is what the user holds on the signal's symbol.
type SymbolState struct {
	// BotSide is the side of the bot's open position, empty when it holds none.
	BotSide paperfutures.PositionSide
	// Manual is true when the user holds a position the bot did not open, or an open order
	// without the bot prefix.
	Manual bool
}

// Decide maps a signal direction and the symbol's state to an action. A skip or hold comes
// with its reason.
func Decide(direction string, st SymbolState) (Action, string) {
	switch {
	case st.Manual:
		return ActionSkip, ReasonManualExposure
	case st.BotSide == "":
		return ActionOpen, ""
	case st.BotSide == PositionSide(direction):
		return ActionHold, ReasonSameDirection
	default:
		return ActionReverse, ""
	}
}

// PositionSide is the position a direction opens: LONG for UP, SHORT for DOWN.
func PositionSide(direction string) paperfutures.PositionSide {
	if direction == DirectionDown {
		return paperfutures.Short
	}
	return paperfutures.Long
}

// EntrySide is the order side that opens the direction's position.
func EntrySide(direction string) paperfutures.Side {
	if direction == DirectionDown {
		return paperfutures.SideSell
	}
	return paperfutures.SideBuy
}

// Quantity sizes a MARKET entry: margin × leverage / last, floored to the market step and
// capped at the market maximum. False means the result is below the minimum quantity or the
// minimum notional.
func Quantity(margin decimal.Decimal, leverage int, last decimal.Decimal, f paperfutures.Filters) (decimal.Decimal, bool) {
	if !last.IsPositive() || !f.MarketStepSize.IsPositive() {
		return decimal.Zero, false
	}
	qty := floorTo(margin.Mul(decimal.NewFromInt(int64(leverage))).Div(last), f.MarketStepSize)
	if f.MarketMaxQty.IsPositive() && qty.GreaterThan(f.MarketMaxQty) {
		qty = floorTo(f.MarketMaxQty, f.MarketStepSize)
	}
	if !qty.IsPositive() || qty.LessThan(f.MarketMinQty) || qty.Mul(last).LessThan(f.MinNotional) {
		return decimal.Zero, false
	}
	return qty, true
}

// ExitPrices are the stop-loss and take-profit trigger prices for a position entered at
// entry, rounded to the nearest tick. A long stops below and takes profit above; a short the
// reverse.
func ExitPrices(side paperfutures.PositionSide, entry, slPct, tpPct, tick decimal.Decimal) (stop, takeProfit decimal.Decimal) {
	down := func(pct decimal.Decimal) decimal.Decimal {
		return roundTo(entry.Mul(hundred.Sub(pct)).Div(hundred), tick)
	}
	up := func(pct decimal.Decimal) decimal.Decimal {
		return roundTo(entry.Mul(hundred.Add(pct)).Div(hundred), tick)
	}
	if side == paperfutures.Short {
		return up(slPct), down(tpPct)
	}
	return down(slPct), up(tpPct)
}

// OrderID is the bot's clientOrderId for one leg of the orders a signal produces:
// bot-<first 32 hex characters of the event id>-<leg>. The same signal always yields the same
// ids, so the store answers a replay with the original order.
func OrderID(eventID, leg string) string {
	h := eventID[strings.LastIndexByte(eventID, ':')+1:]
	if len(h) > 32 {
		h = h[:32]
	}
	return OrderPrefix + h + "-" + leg
}

// IsBotOrder reports whether a clientOrderId is the bot's.
func IsBotOrder(clientOrderID string) bool { return strings.HasPrefix(clientOrderID, OrderPrefix) }

func validTimeframe(tf string) bool {
	for _, t := range Timeframes {
		if t == tf {
			return true
		}
	}
	return false
}

func decimalIn(name string, v, lo, hi decimal.Decimal) error {
	if v.LessThan(lo) || v.GreaterThan(hi) {
		return invalid("%s must be between %s and %s, got %s", name, lo, hi, v)
	}
	return nil
}

func invalid(format string, args ...any) error {
	return &papertrade.Error{Code: ErrInvalidConfig.Code, Message: fmt.Sprintf(format, args...)}
}

func floorTo(x, unit decimal.Decimal) decimal.Decimal {
	return x.Div(unit).Floor().Mul(unit)
}

func roundTo(x, unit decimal.Decimal) decimal.Decimal {
	if !unit.IsPositive() {
		return x
	}
	return x.Div(unit).Round(0).Mul(unit)
}
