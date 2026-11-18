package signalbot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// trailPeriod is the EMA the trailing stop follows.
const trailPeriod = 7

// Candles reads the closed-candle series the scan loop keeps fresh (binance.KlineCache). It
// never spends upstream weight.
type Candles interface {
	GetStored(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, bool)
}

// TrailStop is where an EMA7 trailing stop moves a position's stop: EMA7 rounded to the tick,
// when that is further toward the price than the current stop. A long's stop only rises and a
// short's only falls; false means it stays.
func TrailStop(side paperfutures.PositionSide, current, ema7, tick decimal.Decimal) (decimal.Decimal, bool) {
	next := roundTo(ema7, tick)
	if !next.IsPositive() {
		return decimal.Zero, false
	}
	if side == paperfutures.Short {
		return next, next.LessThan(current)
	}
	return next, next.GreaterThan(current)
}

// lastClosedEMA7 is EMA7 at the newest candle of the bot's timeframe that closed after the
// position opened, and that candle's open time. False means no such candle is cached yet.
func (b *Bot) lastClosedEMA7(ctx context.Context, pos store.FuturesPosition, timeframe string) (float64, int64, bool) {
	meta, err := indicators.Meta(timeframe)
	if err != nil || b.candles == nil {
		return 0, 0, false
	}
	candles, ok := b.candles.GetStored(ctx, pos.Symbol, indicators.Timeframe(timeframe))
	if !ok || len(candles) < trailPeriod {
		return 0, 0, false
	}
	last := candles[len(candles)-1]
	if last.OpenTime+meta.DurationMs <= pos.OpenedAt.UnixMilli() {
		return 0, 0, false
	}
	closes := make([]float64, len(candles))
	for i, c := range candles {
		closes[i] = c.Close
	}
	res, err := indicators.Ema(closes, trailPeriod)
	if err != nil {
		return 0, 0, false
	}
	ema, ok := res.Values.At(len(closes) - 1)
	return ema, last.OpenTime, ok
}

// trail applies the EMA7 trailing stop to one bot position, once per closed candle of the
// timeframe whose signal opened it. When the candle closed beyond EMA7, the stop cannot move
// there without triggering at once, so the position is closed at market (leg ts) instead and
// closed is true.
func (b *Bot) trail(
	ctx context.Context, bot store.SignalBotConfig, pos store.FuturesPosition, dec store.SignalBotDecision,
	open []store.FuturesOrder, c *cycle,
) (closed bool, err error) {
	ema, candleOpen, ok := b.lastClosedEMA7(ctx, pos, dec.Timeframe)
	if !ok || b.trailed[pos.ID] >= candleOpen {
		return false, nil
	}
	var stop *store.FuturesOrder
	for i := range open {
		if open[i].Type == paperfutures.TypeStopMarket && open[i].ClientOrderID == OrderID(dec.EventID, LegStopLoss) {
			stop = &open[i]
		}
	}
	if stop == nil {
		// No live stop to move; the repair sweep places one, and the next candle trails it.
		return false, nil
	}
	_, rules, err := b.trader.Rules(ctx, pos.Symbol)
	if err != nil {
		return false, err
	}
	next, move := TrailStop(pos.Side, stop.StopPrice.Decimal, decimal.NewFromFloat(ema), rules.Filters.TickSize)
	if !move {
		b.trailed[pos.ID] = candleOpen
		return false, nil
	}
	_, err = b.trader.AmendStop(ctx, bot.ClerkUserID, *stop, next)
	switch {
	case errors.Is(err, paperfutures.ErrWouldTriggerImmediately):
		if _, err := b.trader.Place(ctx, bot.ClerkUserID, paperfutures.OrderRequest{
			Symbol: pos.Symbol, Side: paperfutures.ClosePositionSide(pos.Engine()), Type: paperfutures.TypeMarket,
			Quantity: pos.Quantity, ReduceOnly: true,
		}, OrderID(dec.EventID, LegTrailClose)); err != nil {
			if _, ok := rejection(err); ok {
				b.log.Warn("signalbot trailing close not placed", slog.String("owner", bot.ClerkUserID),
					slog.String("symbol", pos.Symbol), slog.String("error", err.Error()))
				return false, nil // stale price: retry next tick
			}
			return false, err
		}
		if err := b.cancelBotOrders(ctx, bot.ClerkUserID, open); err != nil {
			return true, err
		}
		c.trailClosed++
		closed = true
	case err != nil:
		if _, ok := rejection(err); ok {
			b.log.Warn("signalbot trailing stop not moved", slog.String("owner", bot.ClerkUserID),
				slog.String("symbol", pos.Symbol), slog.String("error", err.Error()))
			return false, nil // stale price or an order that just filled: retry next tick
		}
		return false, fmt.Errorf("trail %s: %w", pos.Symbol, err)
	default:
		c.trailed++
	}
	b.trailed[pos.ID] = candleOpen
	return closed, nil
}
