package binance_test

import (
	"context"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// A caller that gives up mid-read is not a Redis outage. Treating it as one flipped the
// cache to degraded on every browser reload in production.
func TestCancelledReadDoesNotMarkTheCacheDegraded(t *testing.T) {
	client := testRedis(t)
	clock := &fixedClock{now: time.UnixMilli(1_700_000_000_000)}
	cache := newCache(t, client, clock)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, ok := cache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Fatal("a cancelled read reported a hit")
	}
	if _, misses := cache.GetMany(ctx, []string{"BTCUSDT", "ETHUSDT"}, indicators.TF1h); len(misses) != 2 {
		t.Fatalf("a cancelled batch read returned %d misses, want 2", len(misses))
	}
	if cache.Degraded() {
		t.Fatal("a cancelled read marked the cache degraded")
	}
}
