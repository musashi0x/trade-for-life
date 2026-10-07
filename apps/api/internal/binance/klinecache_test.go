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

// Legacy JSON entries (the pre-v1 wire format) must be detected by the version-byte router
// and treated as cache misses without panicking, so a deploy of the new code does not
// require a cache flush.
func TestLegacyJSONEntryIsTreatedAsAMiss(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	// A small JSON object that starts with '{', which is never a valid v1 first byte.
	legacy := `{"fetchedAtMs":1,"candles":[]}`
	if err := client.Set(ctx, "binance:klines:BTCUSDT:1h", legacy, time.Minute).Err(); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("legacy JSON entry was served as a hit")
	}

	// The bad key is dropped on a miss, so a follow-up read returns redis.Nil cleanly.
	if _, err := client.Get(ctx, "binance:klines:BTCUSDT:1h").Result(); err == nil {
		t.Error("legacy JSON entry was not removed on miss")
	}
}

// A version byte other than the current one is treated as a cache miss and the bad key
// is dropped, exactly like the legacy-JSON case. The first byte is the only check.
func TestUnknownVersionByteIsTreatedAsAMiss(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	// 0xFF stays a "future" version across bumps. 9 bytes of header + 1 truncated candle = 65.
	future := make([]byte, 9+56)
	future[0] = 0xFF
	if err := client.Set(ctx, "binance:klines:BTCUSDT:1h", future, time.Minute).Err(); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("unknown-version entry was served as a hit")
	}
	if _, err := client.Get(ctx, "binance:klines:BTCUSDT:1h").Result(); err == nil {
		t.Error("unknown-version entry was not removed on miss")
	}
}

// A v1 entry with a corrupted candle block (truncated) is a miss, not a panic.
func TestCorruptV1EntryIsTreatedAsAMiss(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	// Valid v1 header (version=1, fetchedAtMs=1) but a truncated candle block: 30 bytes
	// is not a multiple of 56.
	truncated := make([]byte, 9+30)
	truncated[0] = 1
	if err := client.Set(ctx, "binance:klines:BTCUSDT:1h", truncated, time.Minute).Err(); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("corrupt v1 entry was served as a hit")
	}
}

// The full 500-candle payload round-trips byte-exactly through the cache. This is the size
// the rest of the system was sized for, so a regression here shows up as a silent loss of
// history on every cache miss.
func TestFullSizeSeriesRoundTripsThroughTheCache(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	in := hourlyCandles(lastClose, 500)
	cache.Put(ctx, "BTCUSDT", indicators.TF1h, in)

	got, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h)
	if !ok {
		t.Fatal("500-candle series was not served from the cache")
	}
	if len(got) != len(in) {
		t.Fatalf("round-tripped %d candles, want %d", len(got), len(in))
	}
	for i := range in {
		if got[i] != in[i] {
			t.Errorf("candle %d differs: got %+v, want %+v", i, got[i], in[i])
		}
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

// The default cap (DefaultKlineCacheMaxEntries) is reflected in Size/MaxEntries
// and starts at zero. A failed Get never changes Size.
func TestCacheSizeStartsAtZeroAndExposesTheCap(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
		Redis: client,
		Now:   clock.Now,
	})
	ctx := context.Background()

	if got := cache.Size(); got != 0 {
		t.Errorf("size = %d, want 0", got)
	}
	if got := cache.MaxEntries(); got != binance.DefaultKlineCacheMaxEntries {
		t.Errorf("maxEntries = %d, want %d", got, binance.DefaultKlineCacheMaxEntries)
	}

	// A Get on an empty key does not change size.
	_, _ = cache.Get(ctx, "BTCUSDT", indicators.TF1h)
	if got := cache.Size(); got != 0 {
		t.Errorf("size after miss = %d, want 0", got)
	}
}

// Writes below the cap grow the size mirror one by one.
func TestCacheSizeGrowsWithWritesUntilTheCap(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
		Redis: client,
		Now:   clock.Now,
	})
	ctx := context.Background()

	candles := hourlyCandles(lastClose, 3)
	for i, sym := range []string{"AAAUSDT", "BBBUSDT", "CCCUSDT"} {
		cache.Put(ctx, sym, indicators.TF1h, candles)
		if got := cache.Size(); got != i+1 {
			t.Errorf("size after %d writes = %d, want %d", i+1, got, i+1)
		}
	}
}

// Once the cap is hit, the next write evicts the oldest entry. A subsequent read of the
// evicted key falls through to upstream (here: a fresh Get returns a miss).
func TestCacheEvictsTheOldestEntryAtTheCap(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
		Redis:      client,
		Now:        clock.Now,
		MaxEntries: 2,
	})
	ctx := context.Background()

	candles := hourlyCandles(lastClose, 3)
	cache.Put(ctx, "AAAUSDT", indicators.TF1h, candles)
	cache.Put(ctx, "BBBUSDT", indicators.TF1h, candles)

	if got := cache.Size(); got != 2 {
		t.Fatalf("size = %d, want 2", got)
	}

	// The third write evicts AAAUSDT (oldest).
	cache.Put(ctx, "CCCUSDT", indicators.TF1h, candles)

	if got := cache.Size(); got != 2 {
		t.Errorf("size after eviction = %d, want 2", got)
	}
	if got := cache.Evictions(); got != 1 {
		t.Errorf("evictions = %d, want 1", got)
	}

	if _, ok := cache.Get(ctx, "AAAUSDT", indicators.TF1h); ok {
		t.Error("evicted entry was still served from the cache")
	}
	// The two newer entries are still served.
	if _, ok := cache.Get(ctx, "BBBUSDT", indicators.TF1h); !ok {
		t.Error("BBBUSDT disappeared after eviction of AAAUSDT")
	}
	if _, ok := cache.Get(ctx, "CCCUSDT", indicators.TF1h); !ok {
		t.Error("CCCUSDT was not served from the cache immediately after write")
	}
}

// Refreshing a series that is already cached replaces it in place. It must not take a new
// slot: when every refresh appended a duplicate name to the order list, a cap-sized working
// set evicted its own live entries and almost every read missed.
func TestCacheRewriteOfAListedKeyDoesNotEvictOrGrow(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
		Redis:      client,
		Now:        clock.Now,
		MaxEntries: 2,
	})
	ctx := context.Background()

	candles := hourlyCandles(lastClose, 3)
	cache.Put(ctx, "AAAUSDT", indicators.TF1h, candles)
	cache.Put(ctx, "BBBUSDT", indicators.TF1h, candles)

	// Rewrite both, twice. The working set never exceeds the cap.
	for range 2 {
		cache.Put(ctx, "AAAUSDT", indicators.TF1h, candles)
		cache.Put(ctx, "BBBUSDT", indicators.TF1h, candles)
	}

	if got := cache.Size(); got != 2 {
		t.Errorf("size after rewrites = %d, want 2", got)
	}
	if got := cache.Evictions(); got != 0 {
		t.Errorf("evictions after rewrites = %d, want 0", got)
	}
	if got, err := client.LLen(ctx, "binance:klines:order").Result(); err != nil || got != 2 {
		t.Errorf("order list length = %d (err %v), want 2", got, err)
	}
	for _, sym := range []string{"AAAUSDT", "BBBUSDT"} {
		if _, ok := cache.Get(ctx, sym, indicators.TF1h); !ok {
			t.Errorf("%s was not served after being rewritten", sym)
		}
	}

	// A rewrite also refreshes recency. The last loop wrote AAAUSDT then BBBUSDT, so a new
	// key at the cap evicts AAAUSDT and keeps BBBUSDT.
	cache.Put(ctx, "CCCUSDT", indicators.TF1h, candles)
	if got := cache.Evictions(); got != 1 {
		t.Errorf("evictions after a new key at the cap = %d, want 1", got)
	}
	if _, ok := cache.Get(ctx, "BBBUSDT", indicators.TF1h); !ok {
		t.Error("BBBUSDT was evicted instead of the older AAAUSDT")
	}
}

// A write well above the cap evicts exactly one entry per write, not more.
func TestCacheEvictsExactlyOneEntryPerOverflowingWrite(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
		Redis:      client,
		Now:        clock.Now,
		MaxEntries: 1,
	})
	ctx := context.Background()

	candles := hourlyCandles(lastClose, 3)
	cache.Put(ctx, "AAAUSDT", indicators.TF1h, candles)
	cache.Put(ctx, "BBBUSDT", indicators.TF1h, candles)
	cache.Put(ctx, "CCCUSDT", indicators.TF1h, candles)

	if got := cache.Size(); got != 1 {
		t.Errorf("size = %d, want 1", got)
	}
	if got := cache.Evictions(); got != 2 {
		t.Errorf("evictions = %d, want 2", got)
	}

	// Only the most recent entry is still in the cache.
	if _, ok := cache.Get(ctx, "CCCUSDT", indicators.TF1h); !ok {
		t.Error("CCCUSDT was not served from the cache")
	}
	if _, ok := cache.Get(ctx, "BBBUSDT", indicators.TF1h); ok {
		t.Error("BBBUSDT survived an eviction but should not have")
	}
	if _, ok := cache.Get(ctx, "AAAUSDT", indicators.TF1h); ok {
		t.Error("AAAUSDT survived two evictions but should not have")
	}
}

// CacheState returns the four public counters in one struct.
func TestCacheStateReportsAllCounters(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
		Redis:      client,
		Now:        clock.Now,
		MaxEntries: 1,
	})
	ctx := context.Background()

	cache.Put(ctx, "AAAUSDT", indicators.TF1h, hourlyCandles(lastClose, 3))
	cache.Put(ctx, "BBBUSDT", indicators.TF1h, hourlyCandles(lastClose, 3))

	state := cache.CacheState()
	if state.Size != 1 {
		t.Errorf("state.Size = %d, want 1", state.Size)
	}
	if state.MaxEntries != 1 {
		t.Errorf("state.MaxEntries = %d, want 1", state.MaxEntries)
	}
	if state.Evictions != 1 {
		t.Errorf("state.Evictions = %d, want 1", state.Evictions)
	}
	if state.Degraded {
		t.Error("state.Degraded = true, want false")
	}
}

// NewKlineCache (the old constructor) still works and gives the default cap.
func TestLegacyNewKlineCacheConstructorStillBuilds(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := binance.NewKlineCache(client, nil, clock.Now)

	if got := cache.MaxEntries(); got != binance.DefaultKlineCacheMaxEntries {
		t.Errorf("maxEntries via legacy constructor = %d, want %d",
			got, binance.DefaultKlineCacheMaxEntries)
	}
}

// The futures cache lives under its own prefix: the same symbol and timeframe on the two
// markets are different series, and neither market's order list may evict the other's.
func TestKlineCacheKeyPrefixSeparatesMarkets(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 10*60*1000)}
	ctx := context.Background()

	spot := binance.NewKlineCache(client, nil, clock.Now)
	futures := binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
		Redis: client, Now: clock.Now, KeyPrefix: binance.FuturesKlineCacheKeyPrefix,
	})

	futures.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(lastClose, 3))
	if _, ok := spot.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Fatal("the spot cache served a futures series")
	}
	if got, ok := futures.Get(ctx, "BTCUSDT", indicators.TF1h); !ok || len(got) != 3 {
		t.Fatalf("futures Get = %d candles, %v", len(got), ok)
	}

	tests := []struct {
		key  string
		want int64
	}{
		{"binance:fapi:klines:BTCUSDT:1h", 1},
		{"binance:fapi:klines:order", 1},
		{"binance:klines:BTCUSDT:1h", 0},
		{"binance:klines:order", 0},
	}
	for _, tt := range tests {
		if got := client.Exists(ctx, tt.key).Val(); got != tt.want {
			t.Errorf("EXISTS %s = %d, want %d", tt.key, got, tt.want)
		}
	}
}
