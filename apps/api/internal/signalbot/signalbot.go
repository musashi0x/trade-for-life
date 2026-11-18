// Package signalbot trades confirmed crossovers in a user's paper futures wallet: long on an
// UP cross, short on a DOWN cross, each entry followed by a stop-loss and a take-profit that
// close the whole position.
//
// This file is the pure part: configuration, the hold/open/reverse decision, sizing, exit
// prices and order ids. The executor (bot.go) does the I/O.
package signalbot

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Decision statuses.
const (
	StatusOpened   = "OPENED"
	StatusReversed = "REVERSED"
	StatusSkipped  = "SKIPPED"
	StatusFailed   = "FAILED"
	// StatusClosed is an opposite signal that only closed the bot's position.
	StatusClosed = "CLOSED"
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
	ReasonDirectionFiltered     = "DIRECTION_FILTERED"
	ReasonOppositeIgnored       = "OPPOSITE_IGNORED"
	// ReasonEntryFiltered is a signal that failed the Bollinger or volume entry filter.
	ReasonEntryFiltered = "ENTRY_FILTERED"
)

// Stop-loss modes (Config.TrailingStop).
const (
	TrailingOff = "OFF"
	// TrailingEMA7 moves the stop to EMA7 at each candle close of the bot's timeframe, only
	// ever toward the price.
	TrailingEMA7 = "EMA7"
)

// Which signal directions a bot opens positions for (Config.Direction).
const (
	TradeBoth  = "BOTH"
	TradeLong  = "LONG"
	TradeShort = "SHORT"
)

// Which symbols a bot follows (Config.SymbolScope).
const (
	ScopeWatchlist = "WATCHLIST"
	ScopeAll       = "ALL"
)

// What a bot does when a signal opposes its open position (Config.OnOpposite).
const (
	OppositeReverse = "REVERSE"
	OppositeClose   = "CLOSE"
	OppositeIgnore  = "IGNORE"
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
	// LegCloseOnly closes a position on an opposite signal that opens nothing in its place.
	LegCloseOnly = "c"
	// LegFlatten closes a position whose exit could not be placed because the price was
	// already past it.
	LegFlatten = "f"
	// LegTrailClose closes a position whose candle closed beyond its EMA7 trailing stop.
	LegTrailClose = "ts"
)

// Timeframes a bot can follow: the ones the crossover producer confirms.
var Timeframes = []string{"5m", "15m", "1h", "4h", "1d"}

// maxVolumeRatio bounds Config.MinVolumeRatio.
var maxVolumeRatio = decimal.NewFromInt(10)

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
	// Direction is TradeBoth, TradeLong or TradeShort.
	Direction string
	// SymbolScope is ScopeWatchlist or ScopeAll.
	SymbolScope string
	// OnOpposite is OppositeReverse, OppositeClose or OppositeIgnore.
	OnOpposite string
	// EntryBollinger opens only when the confirm close is on the trade's side of the
	// Bollinger middle band: at or above it for a long, at or below it for a short.
	EntryBollinger bool
	// MinVolumeRatio opens only when the confirm candle's volume is above this multiple of
	// the 20-candle mean before it. Zero is off.
	MinVolumeRatio decimal.Decimal
	// TrailingStop is TrailingOff or TrailingEMA7.
	TrailingStop string
}

// DefaultConfig is what a user who never saved a configuration sees.
func DefaultConfig() Config {
	return Config{
		Timeframe: "4h", MarginUSDT: decimal.NewFromInt(100), Leverage: 3, MaxPositions: 5,
		StopLossPct: decimal.NewFromInt(2), TakeProfitPct: decimal.NewFromInt(4),
		Direction: TradeBoth, SymbolScope: ScopeWatchlist, OnOpposite: OppositeReverse,
		TrailingStop: TrailingOff,
	}
}

// ConfigFromStore is the stored configuration as the rules see it.
func ConfigFromStore(c store.SignalBotConfig) Config {
	return Config{
		Enabled: c.Enabled, Timeframe: c.Timeframe, MarginUSDT: c.MarginUSDT, Leverage: c.Leverage,
		MaxPositions: c.MaxPositions, StopLossPct: c.StopLossPct, TakeProfitPct: c.TakeProfitPct,
		Direction: c.Direction, SymbolScope: c.SymbolScope, OnOpposite: c.OnOpposite,
		EntryBollinger: c.EntryBollinger, MinVolumeRatio: c.MinVolumeRatio, TrailingStop: c.TrailingStop,
	}
}

// Store is the configuration as the store saves it for owner.
func (c Config) Store(owner string) store.SignalBotConfig {
	return store.SignalBotConfig{
		ClerkUserID: owner, Enabled: c.Enabled, Timeframe: c.Timeframe, MarginUSDT: c.MarginUSDT,
		Leverage: c.Leverage, MaxPositions: c.MaxPositions, StopLossPct: c.StopLossPct, TakeProfitPct: c.TakeProfitPct,
		Direction: c.Direction, SymbolScope: c.SymbolScope, OnOpposite: c.OnOpposite,
		EntryBollinger: c.EntryBollinger, MinVolumeRatio: c.MinVolumeRatio, TrailingStop: c.TrailingStop,
	}
}

// EntryFilter checks a signal against the configuration's entry filters. It returns "" when
// the signal may open a position, else what failed. A signal recorded without the entry
// context (before it existed, or on too short a series) fails any filter that needs it.
func EntryFilter(sig store.MarketSignal, c Config) string {
	if !c.EntryBollinger && !c.MinVolumeRatio.IsPositive() {
		return ""
	}
	var d struct {
		BBMiddle    *decimal.Decimal `json:"bbMiddle"`
		VolumeRatio *float64         `json:"volumeRatio"`
	}
	if len(sig.Details) > 0 {
		if err := json.Unmarshal(sig.Details, &d); err != nil {
			return "the signal's entry context is unreadable"
		}
	}
	if c.EntryBollinger {
		switch {
		case d.BBMiddle == nil:
			return "the signal has no Bollinger middle band"
		case sig.Direction == DirectionUp && sig.Price.LessThan(*d.BBMiddle):
			return fmt.Sprintf("close %s is below the Bollinger middle band %s", sig.Price, d.BBMiddle.Round(8))
		case sig.Direction == DirectionDown && sig.Price.GreaterThan(*d.BBMiddle):
			return fmt.Sprintf("close %s is above the Bollinger middle band %s", sig.Price, d.BBMiddle.Round(8))
		}
	}
	if c.MinVolumeRatio.IsPositive() {
		switch {
		case d.VolumeRatio == nil:
			return "the signal has no volume baseline"
		case !decimal.NewFromFloat(*d.VolumeRatio).GreaterThan(c.MinVolumeRatio):
			return fmt.Sprintf("volume is %s× the 20-candle mean, not above %s×",
				decimal.NewFromFloat(*d.VolumeRatio).Round(2), c.MinVolumeRatio)
		}
	}
	return ""
}

// opens reports whether the configuration opens positions for a signal direction.
func (c Config) opens(direction string) bool {
	switch c.Direction {
	case TradeLong:
		return direction == DirectionUp
	case TradeShort:
		return direction == DirectionDown
	}
	return true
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
	if !c.MinVolumeRatio.IsZero() {
		if err := decimalIn("minVolumeRatio", c.MinVolumeRatio, decimal.NewFromInt(1), maxVolumeRatio); err != nil {
			return invalid("minVolumeRatio must be 0 (off) or between 1 and %s, got %s", maxVolumeRatio, c.MinVolumeRatio)
		}
	}
	if limit := LiquidationLimitPct(c.Leverage, fallbackMaintPct); !c.StopLossPct.LessThan(limit) {
		return invalid("stopLossPct must be below %s at %dx leverage, got %s", limit, c.Leverage, c.StopLossPct)
	}
	for _, f := range []struct {
		name, value string
		allowed     []string
	}{
		{"direction", c.Direction, []string{TradeBoth, TradeLong, TradeShort}},
		{"symbolScope", c.SymbolScope, []string{ScopeWatchlist, ScopeAll}},
		{"onOpposite", c.OnOpposite, []string{OppositeReverse, OppositeClose, OppositeIgnore}},
		{"trailingStop", c.TrailingStop, []string{TrailingOff, TrailingEMA7}},
	} {
		if !slices.Contains(f.allowed, f.value) {
			return invalid("%s must be one of %s, got %q", f.name, strings.Join(f.allowed, ", "), f.value)
		}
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
	// ActionClose closes the bot's position and opens nothing.
	ActionClose
)

// SymbolState is what the user holds on the signal's symbol.
type SymbolState struct {
	// BotSide is the side of the bot's open position, empty when it holds none.
	BotSide paperfutures.PositionSide
	// Manual is true when the user holds a position the bot did not open, or an open order
	// without the bot prefix.
	Manual bool
}

// Decide maps a signal direction and the symbol's state to an action under the configuration's
// direction filter and opposite-signal rule. filtered is true when the signal failed an entry
// filter (EntryFilter). A skip or hold comes with its reason. An opposite signal set to
// reverse into a filtered direction, or with a filtered entry, only closes.
func Decide(direction string, filtered bool, st SymbolState, c Config) (Action, string) {
	switch {
	case st.Manual:
		return ActionSkip, ReasonManualExposure
	case st.BotSide == "":
		if !c.opens(direction) {
			return ActionSkip, ReasonDirectionFiltered
		}
		if filtered {
			return ActionSkip, ReasonEntryFiltered
		}
		return ActionOpen, ""
	case st.BotSide == PositionSide(direction):
		return ActionHold, ReasonSameDirection
	case c.OnOpposite == OppositeIgnore:
		return ActionHold, ReasonOppositeIgnored
	case c.OnOpposite == OppositeClose || !c.opens(direction) || filtered:
		return ActionClose, ""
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
