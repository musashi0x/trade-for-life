package binance_test

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// hourlyCandles builds a closed 1h series ending at the given close time.
func hourlyCandles(lastCloseMs int64, count int) []indicators.Candle {
	const hour = int64(60 * 60 * 1000)
	candles := make([]indicators.Candle, count)
	for i := range candles {
		closeTime := lastCloseMs - int64(count-1-i)*hour
		candles[i] = indicators.Candle{
			OpenTime:  closeTime - hour + 1,
			Open:      100,
			High:      101,
			Low:       99,
			Close:     100,
			Volume:    1000,
			CloseTime: closeTime,
		}
	}
	return candles
}

func newCache(t *testing.T, client *redis.Client, clock *fixedClock) *binance.KlineCache {
	t.Helper()
	return binance.NewKlineCache(client, nil, clock.Now)
}

// Freshness follows the candle clock, not a fixed TTL: a series cannot have changed until
// the candle after its newest one closes.
func TestCachedSeriesIsServedWithinTheCandle(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 10*60*1000)} // 10 minutes in
	cache := newCache(t, client, clock)
	ctx := context.Background()

	candles := hourlyCandles(lastClose, 5)
	cache.Put(ctx, "BTCUSDT", indicators.TF1h, candles)

	got, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h)
	if !ok {
		t.Fatal("cache miss inside the candle")
	}
	if len(got) != len(candles) || got[len(got)-1].CloseTime != lastClose {
		t.Errorf("cached series did not round-trip: %d candles, newest close %d",
			len(got), got[len(got)-1].CloseTime)
	}
}

func TestCachedSeriesGoesStaleWhenTheNextCandleCloses(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 10*60*1000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(lastClose, 5))

	// One full hour later the next candle has closed, so the stored series is behind.
	clock.Advance(time.Hour)

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("stale series was served after the next candle closed")
	}
}

// Timeframes must not share an entry: a 5m and a 1h series for the same symbol are
// different data with different lifetimes.
func TestCacheKeysAreScopedByTimeframe(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(lastClose, 3))

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF4h); ok {
		t.Error("a 1h series was served for a 4h request")
	}
	if _, ok := cache.Get(ctx, "ETHUSDT", indicators.TF1h); ok {
		t.Error("BTCUSDT's series was served for ETHUSDT")
	}
}

func TestInvalidateDropsTheEntry(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(lastClose, 3))
	cache.Invalidate(ctx, "BTCUSDT", indicators.TF1h)

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("entry survived invalidation")
	}
}

// A series that is already stale when written would only serve a miss to the next reader,
// so it is not stored at all.
func TestAlreadyStaleSeriesIsNotStored(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 2*60*60*1000)} // two hours late
	cache := newCache(t, client, clock)
	ctx := context.Background()

	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(lastClose, 3))

	if n, err := client.Exists(ctx, "binance:klines:BTCUSDT:1h").Result(); err != nil {
		t.Fatalf("exists: %v", err)
	} else if n != 0 {
		t.Error("an already-stale series was written to the cache")
	}
}

// A corrupt entry is a miss, not a failure: the series is refetched and the bad entry
// overwritten, rather than the scan aborting on it.
func TestCorruptEntryIsTreatedAsAMiss(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	if err := client.Set(ctx, "binance:klines:BTCUSDT:1h", "{not json", time.Minute).Err(); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("corrupt entry was served as a hit")
	}
}

// Losing Redis must degrade to upstream fetching rather than taking the screener offline:
// the cache holds no authoritative data.
func TestCacheDegradesWhenRedisIsUnreachable(t *testing.T) {
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	unreachable := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond})
	defer func() { _ = unreachable.Close() }()

	cache := binance.NewKlineCache(unreachable, nil, clock.Now)
	ctx := context.Background()

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("reported a hit with redis down")
	}
	if !cache.Degraded() {
		t.Error("Degraded = false with redis unreachable")
	}

	// Writing must not panic or block either.
	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(1_700_000_000_000, 3))
}

func TestNilRedisDisablesCachingCleanly(t *testing.T) {
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := binance.NewKlineCache(nil, nil, clock.Now)
	ctx := context.Background()

	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(1_700_000_000_000, 3))
	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("a nil client reported a cache hit")
	}
	cache.Invalidate(ctx, "BTCUSDT", indicators.TF1h)
}
