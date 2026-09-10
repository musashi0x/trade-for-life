package binance_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

const hourMs = int64(60 * 60 * 1000)

func TestGetManySplitsFreshHitsFromMisses(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 10*60*1000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(lastClose, 5))
	// Two candles behind: the candle after its newest one has already closed.
	cache.Put(ctx, "ETHUSDT", indicators.TF1h, hourlyCandles(lastClose-2*hourMs, 5))

	hits, misses := cache.GetMany(ctx, []string{"BTCUSDT", "ETHUSDT", "XRPUSDT"}, indicators.TF1h)

	if len(hits) != 1 || len(hits["BTCUSDT"]) != 5 {
		t.Errorf("hits = %v, want the fresh BTCUSDT series only", hits)
	}
	if !slices.Equal(misses, []string{"ETHUSDT", "XRPUSDT"}) {
		t.Errorf("misses = %v, want [ETHUSDT XRPUSDT] in request order", misses)
	}
}

// Get and GetMany must agree on every entry, or the batch and single endpoints would serve
// different answers for the same series.
func TestGetManyAgreesWithGet(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 10*60*1000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	cache.Put(ctx, "BTCUSDT", indicators.TF1h, hourlyCandles(lastClose, 5))
	cache.Put(ctx, "ETHUSDT", indicators.TF4h, hourlyCandles(lastClose, 5))
	symbols := []string{"BTCUSDT", "ETHUSDT", "XRPUSDT"}

	hits, _ := cache.GetMany(ctx, symbols, indicators.TF1h)
	for _, symbol := range symbols {
		_, single := cache.Get(ctx, symbol, indicators.TF1h)
		if _, batched := hits[symbol]; batched != single {
			t.Errorf("%s: GetMany hit=%v, Get hit=%v", symbol, batched, single)
		}
	}
}

func TestGetManyTreatsAnUnreadableEntryAsAMiss(t *testing.T) {
	client := testRedis(t)
	lastClose := int64(1_700_000_000_000)
	clock := &fixedClock{now: time.UnixMilli(lastClose + 60_000)}
	cache := newCache(t, client, clock)
	ctx := context.Background()

	if err := client.Set(ctx, "binance:klines:BTCUSDT:1h", "{not json", time.Minute).Err(); err != nil {
		t.Fatalf("seed: %v", err)
	}

	hits, misses := cache.GetMany(ctx, []string{"BTCUSDT"}, indicators.TF1h)
	if len(hits) != 0 || !slices.Equal(misses, []string{"BTCUSDT"}) {
		t.Errorf("hits=%v misses=%v, want an unreadable entry reported as a miss", hits, misses)
	}
	if _, err := client.Get(ctx, "binance:klines:BTCUSDT:1h").Result(); err == nil {
		t.Error("the unreadable entry was left in place")
	}
}

func TestGetManyWithoutRedisReportsEveryMiss(t *testing.T) {
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := binance.NewKlineCache(nil, nil, clock.Now)

	hits, misses := cache.GetMany(context.Background(), []string{"BTCUSDT", "ETHUSDT"}, indicators.TF1h)
	if len(hits) != 0 || !slices.Equal(misses, []string{"BTCUSDT", "ETHUSDT"}) {
		t.Errorf("hits=%v misses=%v, want every symbol as a miss", hits, misses)
	}
}

func TestGetManyDegradesWhenRedisIsUnreachable(t *testing.T) {
	client := redis.NewClient(&redis.Options{
		Addr: "localhost:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1,
	})
	t.Cleanup(func() { _ = client.Close() })
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := newCache(t, client, clock)

	hits, misses := cache.GetMany(context.Background(), []string{"BTCUSDT"}, indicators.TF1h)
	if len(hits) != 0 || !slices.Equal(misses, []string{"BTCUSDT"}) {
		t.Errorf("hits=%v misses=%v, want a miss while Redis is down", hits, misses)
	}
	if !cache.Degraded() {
		t.Error("an unreachable cache was not reported degraded")
	}
}

func TestGetManyWithNoSymbolsIsEmpty(t *testing.T) {
	cache := binance.NewKlineCache(nil, nil, time.Now)

	hits, misses := cache.GetMany(context.Background(), nil, indicators.TF1h)
	if len(hits) != 0 || len(misses) != 0 {
		t.Errorf("hits=%v misses=%v, want both empty", hits, misses)
	}
}
