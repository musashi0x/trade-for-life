package binance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// KlineCache holds closed-candle series in Redis, shared by every process and every user.
//
// This is what makes client count independent of upstream load: a hundred clients asking
// for the same symbol and timeframe inside one candle produce at most one Binance request.
type KlineCache struct {
	redis  *redis.Client
	logger *slog.Logger
	now    func() time.Time

	// degraded tracks whether Redis is currently unreachable, so the transition is logged
	// once rather than per lookup.
	degraded atomic.Bool
}

// NewKlineCache builds a cache over the given Redis client. A nil client disables caching
// entirely, which is a valid configuration for a test.
func NewKlineCache(client *redis.Client, logger *slog.Logger, now func() time.Time) *KlineCache {
	if logger == nil {
		logger = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &KlineCache{redis: client, logger: logger, now: now}
}

func klineKey(symbol string, timeframe indicators.Timeframe) string {
	return fmt.Sprintf("binance:klines:%s:%s", symbol, timeframe)
}

// cachedSeries is the stored payload. The fetch time is stored alongside the candles so a
// reader can tell a fresh entry from one written just before a candle closed.
type cachedSeries struct {
	FetchedAtMs int64               `json:"fetchedAtMs"`
	Candles     []indicators.Candle `json:"candles"`
}

// Get returns the cached series when it is still fresh.
//
// Freshness is defined by the candle clock, not by a fixed duration: a series stays valid
// until the candle after its newest one has closed. A time-based TTL would either refetch
// series that cannot have changed or serve a series that has.
func (c *KlineCache) Get(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, bool) {
	if c.redis == nil {
		return nil, false
	}

	raw, err := c.redis.Get(ctx, klineKey(symbol, timeframe)).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			c.markDegraded(err)
		}
		return nil, false
	}
	c.markHealthy()

	var stored cachedSeries
	if err := json.Unmarshal(raw, &stored); err != nil {
		// A corrupt entry is a cache miss, not a failure: the series is refetched and the
		// bad entry overwritten.
		c.logger.Warn("discarding a corrupt cached kline series",
			slog.String("symbol", symbol),
			slog.String("timeframe", string(timeframe)),
			slog.String("error", err.Error()),
		)
		return nil, false
	}

	if len(stored.Candles) == 0 {
		return nil, false
	}
	if !c.isFresh(stored.Candles, timeframe) {
		return nil, false
	}

	return stored.Candles, true
}

// isFresh reports whether the next candle after the newest stored one has yet to close.
func (c *KlineCache) isFresh(candles []indicators.Candle, timeframe indicators.Timeframe) bool {
	duration := timeframe.DurationMs()
	if duration <= 0 {
		return false
	}
	newest := candles[len(candles)-1]
	// The next candle closes one full duration after the newest stored close.
	nextClose := newest.CloseTime + duration
	return c.now().UnixMilli() < nextClose
}

// Put stores a series, expiring it no later than the close of the next candle.
//
// The TTL is a backstop rather than the freshness rule — Get re-derives freshness from the
// candle clock — but it keeps Redis from accumulating series for symbols that leave the
// scan set.
func (c *KlineCache) Put(ctx context.Context, symbol string, timeframe indicators.Timeframe, candles []indicators.Candle) {
	if c.redis == nil || len(candles) == 0 {
		return
	}

	payload, err := json.Marshal(cachedSeries{
		FetchedAtMs: c.now().UnixMilli(),
		Candles:     candles,
	})
	if err != nil {
		c.logger.Warn("failed to encode a kline series for caching",
			slog.String("symbol", symbol),
			slog.String("error", err.Error()),
		)
		return
	}

	ttl := c.ttl(candles, timeframe)
	if ttl <= 0 {
		// Already stale on arrival; storing it would only serve a miss to the next reader.
		return
	}

	if err := c.redis.Set(ctx, klineKey(symbol, timeframe), payload, ttl).Err(); err != nil {
		c.markDegraded(err)
		return
	}
	c.markHealthy()
}

// ttl is the time remaining until the next candle closes, plus a small grace period so an
// entry does not vanish in the instant between a reader checking freshness and reading it.
func (c *KlineCache) ttl(candles []indicators.Candle, timeframe indicators.Timeframe) time.Duration {
	duration := timeframe.DurationMs()
	if duration <= 0 {
		return 0
	}
	newest := candles[len(candles)-1]
	remaining := newest.CloseTime + duration - c.now().UnixMilli()
	if remaining <= 0 {
		return 0
	}
	return time.Duration(remaining)*time.Millisecond + 5*time.Second
}

// Invalidate drops a cached series, used when a candle-close event arrives for it.
func (c *KlineCache) Invalidate(ctx context.Context, symbol string, timeframe indicators.Timeframe) {
	if c.redis == nil {
		return
	}
	if err := c.redis.Del(ctx, klineKey(symbol, timeframe)).Err(); err != nil {
		c.markDegraded(err)
	}
}

// Degraded reports whether the cache is currently unreachable, for the readiness and
// status endpoints.
func (c *KlineCache) Degraded() bool { return c.degraded.Load() }

func (c *KlineCache) markDegraded(cause error) {
	if c.degraded.CompareAndSwap(false, true) {
		c.logger.Warn("kline cache unavailable, serving from upstream within the budget",
			slog.String("cause", cause.Error()),
		)
	}
}

func (c *KlineCache) markHealthy() {
	if c.degraded.CompareAndSwap(true, false) {
		c.logger.Warn("kline cache recovered")
	}
}
