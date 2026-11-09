package signalbotapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
)

// markPageTTL keeps a closed page for reruns over the next week; it never changes.
const markPageTTL = 7 * 24 * time.Hour

// maxRunWeight is the most futures weight one backtest may spend on uncached pages: a third
// of the per-minute ceiling, so the worker always keeps the rest.
const maxRunWeight = binance.FuturesWeightSafetyCeiling / 3

// MarkFetcher is the ranged mark-price kline call (binance.FuturesClient).
type MarkFetcher interface {
	FetchMarkKlines(ctx context.Context, symbol, interval string, startMs, endMs int64, limit int) ([]indicators.Candle, error)
}

// markPages serves one run's candle pages: Redis first for closed pages, then Binance within
// the run's weight allowance. It is not safe for concurrent use; one run owns one.
type markPages struct {
	redis  *redis.Client
	client MarkFetcher
	now    func() time.Time
	logger *slog.Logger
	spent  int
	memo   map[string][]indicators.Candle
}

func markPageKey(symbol string, page int64) string {
	return fmt.Sprintf("tfl:bt:mark:%s:%d", symbol, page)
}

// Page implements signalbot.MarkCandles.
func (m *markPages) Page(ctx context.Context, symbol string, page int64) ([]indicators.Candle, error) {
	key := markPageKey(symbol, page)
	if c, ok := m.memo[key]; ok {
		return c, nil
	}
	start := page * signalbot.BacktestPageMs
	end := start + signalbot.BacktestPageMs - 1
	closed := end < m.now().UnixMilli()
	if closed {
		raw, err := m.redis.Get(ctx, key).Bytes()
		switch {
		case err == nil:
			var candles []indicators.Candle
			if err := json.Unmarshal(raw, &candles); err == nil {
				m.memo[key] = candles
				return candles, nil
			}
			m.logger.Warn("signalbot.backtest unreadable cached page", slog.String("key", key))
		case !errors.Is(err, redis.Nil):
			// A cache outage costs weight, not correctness.
			m.logger.Warn("signalbot.backtest cache read failed", slog.String("key", key), slog.String("error", err.Error()))
		}
	}

	weight := binance.FuturesKlineWeight(signalbot.BacktestPageCandles)
	if m.spent+weight > maxRunWeight {
		return nil, signalbot.ErrBacktestBudget
	}
	m.spent += weight
	candles, err := m.client.FetchMarkKlines(ctx, symbol, signalbot.BacktestInterval, start, end, signalbot.BacktestPageCandles)
	if err != nil {
		return nil, fmt.Errorf("mark candles %s page %d: %w", symbol, page, err)
	}
	if closed {
		payload, err := json.Marshal(candles)
		if err == nil {
			err = m.redis.Set(ctx, key, payload, markPageTTL).Err()
		}
		if err != nil {
			m.logger.Warn("signalbot.backtest cache write failed", slog.String("key", key), slog.String("error", err.Error()))
		}
	}
	m.memo[key] = candles
	return candles, nil
}
