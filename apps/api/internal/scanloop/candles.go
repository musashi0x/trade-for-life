package scanloop

import (
	"context"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// CachedCandles reads closed-candle series cache-first, falling back to Binance.
//
// In steady state almost every read is a cache hit: the stream appends each closed candle
// as it arrives, so a sweep only reaches upstream for a series it has never seen or one
// whose entry expired. That is what keeps a few-hundred-symbol scan inside the weight
// budget.
type CachedCandles struct {
	cache  *binance.KlineCache
	client *binance.Client
}

// NewCachedCandles builds the source.
func NewCachedCandles(cache *binance.KlineCache, client *binance.Client) *CachedCandles {
	return &CachedCandles{cache: cache, client: client}
}

// Series returns the closed candles for a symbol and timeframe.
func (c *CachedCandles) Series(
	ctx context.Context, symbol string, timeframe indicators.Timeframe,
) ([]indicators.Candle, error) {
	if candles, ok := c.cache.Get(ctx, symbol, timeframe); ok {
		return candles, nil
	}

	candles, err := c.client.FetchKlines(ctx, symbol, timeframe)
	if err != nil {
		return nil, err
	}

	c.cache.Put(ctx, symbol, timeframe, candles)
	return candles, nil
}
