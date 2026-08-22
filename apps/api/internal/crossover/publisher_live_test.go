//go:build integration

package crossover

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// TestPublisher_LiveRedisRoundTrip is the same producer contract as the miniredis tests, run
// against the Redis the worker actually talks to: state keys land under the documented
// prefix with the documented TTL, and a confirmed cross reaches a real subscriber.
func TestPublisher_LiveRedisRoundTrip(t *testing.T) {
	url := os.Getenv("REDIS_URL")
	if url == "" {
		t.Skip("REDIS_URL is not set")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatalf("parse REDIS_URL: %v", err)
	}
	rdb := redis.NewClient(opts)
	t.Cleanup(func() { _ = rdb.Close() })

	ctx := context.Background()
	symbol := "LIVETESTUSDT"
	key := stateKey(symbol, "4h")
	t.Cleanup(func() { rdb.Del(ctx, key) })
	rdb.Del(ctx, key)

	sub := rdb.Subscribe(ctx, ChannelName)
	t.Cleanup(func() { _ = sub.Close() })
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	p := NewPublisher(PublisherOptions{Redis: rdb})
	candles := crossSeries()

	p.Cross(ctx, symbol, indicators.TF4h, candles[:31])

	ttl, err := rdb.TTL(ctx, key).Result()
	if err != nil {
		t.Fatalf("read state ttl: %v", err)
	}
	if ttl <= 29*24*time.Hour || ttl > 30*24*time.Hour {
		t.Errorf("state ttl = %v, want just under 30 days", ttl)
	}

	p.Cross(ctx, symbol, indicators.TF4h, candles[:32])

	select {
	case msg := <-sub.Channel():
		var ev Event
		if err := json.Unmarshal([]byte(msg.Payload), &ev); err != nil {
			t.Fatalf("payload is not an Event: %v", err)
		}
		if ev.Symbol != symbol || ev.Timeframe != "4h" || ev.Direction != string(DirUp) {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event reached the channel")
	}
}
