//go:build integration

package marketstream_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
)

// integrationRedis connects to the docker-compose Redis. TEST_REDIS_URL picks the database;
// the default is db 4 so these keys stay out of the way of a developer's running stack.
func integrationRedis(t *testing.T) *redis.Client {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		url = "redis://localhost:56379/4"
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatalf("TEST_REDIS_URL: %v", err)
	}
	client := redis.NewClient(opts)
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Ping(t.Context()).Err(); err != nil {
		t.Skipf("redis unreachable: %v", err)
	}
	return client
}

// The hub against a real Redis: RESP3 pub/sub on a PubSub created with no channels, ZADD GT
// for interest, the snapshot pipeline, and unsubscribe on the last client. Pub/sub channels
// are server-wide rather than per database, so the symbol is unique per run.
func TestHubAgainstRealRedis(t *testing.T) {
	client := integrationRedis(t)
	symbol := fmt.Sprintf("ZZSTREAM%dUSDT", time.Now().UnixNano()%1_000_000)
	ctx := context.Background()
	t.Cleanup(func() {
		client.ZRem(ctx, marketstream.InterestKey, symbol)
		client.Del(ctx, marketstream.DepthKey(symbol), marketstream.TradesKey(symbol), marketstream.KlineKey(symbol, "1h"))
	})

	hub := startHub(t, client, marketstream.HubOptions{StaleAfter: time.Hour})
	sub, err := hub.Subscribe(ctx, symbol)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	score, err := client.ZScore(ctx, marketstream.InterestKey, symbol).Result()
	if err != nil || score < float64(time.Now().UnixMilli()) {
		t.Fatalf("interest score = %v (err %v), want a future expiry", score, err)
	}
	// GT never lowers an expiry another replica set later.
	client.ZAddGT(ctx, marketstream.InterestKey, redis.Z{Score: 1, Member: symbol})
	if lowered, _ := client.ZScore(ctx, marketstream.InterestKey, symbol).Result(); lowered != score {
		t.Errorf("ZADD GT lowered the expiry from %v to %v", score, lowered)
	}

	eventually(t, "the channel subscription", func() bool {
		counts, _ := client.PubSubNumSub(ctx, marketstream.Channel(symbol)).Result()
		return counts[marketstream.Channel(symbol)] == 1
	})
	publish(t, client, symbol, marketstream.KindDepth, "", marketstream.Depth{Symbol: symbol, LastUpdateID: 5})
	depth := receive(t, sub.Depth())
	if !strings.Contains(string(depth.Data), `"lastUpdateId":5`) {
		t.Errorf("depth = %s", depth.Data)
	}

	client.Set(ctx, marketstream.DepthKey(symbol), `{"lastUpdateId":5}`, marketstream.DepthTTL)
	client.LPush(ctx, marketstream.TradesKey(symbol), `{"id":1}`)
	snapshot, err := hub.Snapshot(ctx, symbol, "1h")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if string(snapshot.Depth) != `{"lastUpdateId":5}` || !strings.Contains(string(snapshot.Trades), `[{"id":1}]`) || snapshot.Kline != nil {
		t.Errorf("snapshot = depth %s, trades %s, kline %s", snapshot.Depth, snapshot.Trades, snapshot.Kline)
	}

	sub.Close()
	eventually(t, "the channel to be released", func() bool {
		counts, _ := client.PubSubNumSub(ctx, marketstream.Channel(symbol)).Result()
		return counts[marketstream.Channel(symbol)] == 0
	})
}
