package prices_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

func newTestStore(t *testing.T, now func() time.Time) (*prices.Store, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return prices.NewStore(client, now), mr
}

func sample(symbol, price string, eventTime int64) binance.PriceSample {
	return binance.PriceSample{
		Symbol: symbol, Price: decimal.RequireFromString(price), EventTime: eventTime,
	}
}

func only(symbols ...string) func(string) bool {
	set := &prices.EligibleSet{}
	set.Replace(symbols)
	return set.Contains
}

// The spec scenario: a price from the stream is recorded exactly, with its event time.
func TestWriteRecordsEligiblePricesExactly(t *testing.T) {
	store, mr := newTestStore(t, nil)
	ctx := context.Background()

	err := store.Write(ctx, []binance.PriceSample{
		sample("BTCUSDT", "63250.01000000", 1_700_000_000_123),
		sample("ETHUSDT", "2400.5", 1_700_000_000_456),
	}, only("BTCUSDT", "ETHUSDT"))
	if err != nil {
		t.Fatalf("write: %v", err)
	}

	got, ok, err := store.Get(ctx, "BTCUSDT")
	if err != nil || !ok {
		t.Fatalf("get BTCUSDT: ok=%v err=%v", ok, err)
	}
	if !got.Price.Equal(decimal.RequireFromString("63250.01")) || got.EventTime != 1_700_000_000_123 {
		t.Errorf("BTCUSDT = %s@%d, want 63250.01@1700000000123", got.Price, got.EventTime)
	}

	// The wire format is part of the contract other processes read.
	if raw := mr.HGet(prices.HashKey, "BTCUSDT"); raw != "63250.01|1700000000123" {
		t.Errorf("stored value = %q, want 63250.01|1700000000123", raw)
	}

	last, ok, err := store.LastEventTime(ctx)
	if err != nil || !ok || last != 1_700_000_000_456 {
		t.Errorf("last event time = %d (ok=%v, err=%v), want 1700000000456", last, ok, err)
	}
}

// The spec scenario: a symbol outside the universe never gains a price.
func TestWriteIgnoresIneligibleSymbols(t *testing.T) {
	store, mr := newTestStore(t, nil)
	ctx := context.Background()

	err := store.Write(ctx, []binance.PriceSample{
		sample("BTCUSDT", "1", 10),
		sample("DELISTEDUSDT", "2", 20),
	}, only("BTCUSDT"))
	if err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, ok, _ := store.Get(ctx, "DELISTEDUSDT"); ok {
		t.Error("an ineligible symbol was recorded")
	}
	// LastKey follows what was written, not what arrived.
	if last, _, _ := store.LastEventTime(ctx); last != 10 {
		t.Errorf("last event time = %d, want 10 — the ineligible sample must not advance it", last)
	}

	// A batch with nothing eligible writes nothing, LastKey included.
	mr.Del(prices.LastKey)
	if err := store.Write(ctx, []binance.PriceSample{sample("DELISTEDUSDT", "2", 30)}, only("BTCUSDT")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if mr.Exists(prices.LastKey) {
		t.Error("LastKey was set by a batch that recorded no price")
	}
}

func TestWriteKeepsTheNewestOfADuplicatedSymbol(t *testing.T) {
	store, _ := newTestStore(t, nil)
	ctx := context.Background()

	err := store.Write(ctx, []binance.PriceSample{
		sample("BTCUSDT", "2", 200),
		sample("BTCUSDT", "1", 100),
	}, nil)
	if err != nil {
		t.Fatalf("write: %v", err)
	}

	got, _, _ := store.Get(ctx, "BTCUSDT")
	if got.EventTime != 200 || !got.Price.Equal(decimal.NewFromInt(2)) {
		t.Errorf("BTCUSDT = %s@%d, want 2@200", got.Price, got.EventTime)
	}
}

func TestGetMissingAndMalformed(t *testing.T) {
	store, mr := newTestStore(t, nil)
	ctx := context.Background()

	if _, ok, err := store.Get(ctx, "BTCUSDT"); ok || err != nil {
		t.Errorf("missing price: ok=%v err=%v, want false/nil", ok, err)
	}

	for _, raw := range []string{"no-separator", "abc|1", "1|abc", "0|1", "-1|1"} {
		mr.HSet(prices.HashKey, "BTCUSDT", raw)
		if _, ok, err := store.Get(ctx, "BTCUSDT"); ok || err != nil {
			t.Errorf("stored %q: ok=%v err=%v, want it read as missing", raw, ok, err)
		}
	}
}

func TestGetManyReturnsOnlyRecordedPrices(t *testing.T) {
	store, mr := newTestStore(t, nil)
	ctx := context.Background()

	if err := store.Write(ctx, []binance.PriceSample{
		sample("BTCUSDT", "63250.01", 1), sample("ETHUSDT", "2400.5", 2),
	}, nil); err != nil {
		t.Fatalf("write: %v", err)
	}
	mr.HSet(prices.HashKey, "BADUSDT", "garbage")

	got, err := store.GetMany(ctx, []string{"BTCUSDT", "ETHUSDT", "MISSINGUSDT", "BADUSDT"})
	if err != nil {
		t.Fatalf("get many: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %v, want BTCUSDT and ETHUSDT only", got)
	}
	if !got["ETHUSDT"].Price.Equal(decimal.RequireFromString("2400.5")) || got["ETHUSDT"].EventTime != 2 {
		t.Errorf("ETHUSDT = %+v, want 2400.5@2", got["ETHUSDT"])
	}

	empty, err := store.GetMany(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Errorf("GetMany(nil) = %v, %v; want an empty map", empty, err)
	}
}

func TestRemoveDeletesPrices(t *testing.T) {
	store, _ := newTestStore(t, nil)
	ctx := context.Background()

	if err := store.Write(ctx, []binance.PriceSample{
		sample("BTCUSDT", "1", 1), sample("DELISTEDUSDT", "2", 2),
	}, nil); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := store.Remove(ctx, []string{"DELISTEDUSDT"}); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if _, ok, _ := store.Get(ctx, "DELISTEDUSDT"); ok {
		t.Error("a removed symbol still has a price")
	}
	if _, ok, _ := store.Get(ctx, "BTCUSDT"); !ok {
		t.Error("removing one symbol removed another")
	}
	if err := store.Remove(ctx, nil); err != nil {
		t.Errorf("Remove(nil) = %v, want nil", err)
	}
}

// The readiness probe's view: a feed is degraded when nothing fresh has been recorded.
func TestFeedDegraded(t *testing.T) {
	now := time.UnixMilli(1_700_000_100_000)
	staleAfter := 10 * time.Second

	tests := []struct {
		name string
		last string // "" leaves the key unset
		want bool
	}{
		{name: "never written", last: "", want: true},
		{name: "fresh", last: "1700000095000", want: false},
		{name: "exactly at the limit", last: "1700000090000", want: false},
		{name: "stale", last: "1700000089999", want: true},
		{name: "unreadable", last: "yesterday", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, mr := newTestStore(t, func() time.Time { return now })
			if tt.last != "" {
				if err := mr.Set(prices.LastKey, tt.last); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}
			if got := store.FeedDegraded(context.Background(), staleAfter); got != tt.want {
				t.Errorf("FeedDegraded = %v, want %v", got, tt.want)
			}
		})
	}
}

// Redis being down must read as degraded, never as fresh.
func TestFeedDegradedWhenRedisIsUnreachable(t *testing.T) {
	store, mr := newTestStore(t, nil)
	mr.Close()
	if !store.FeedDegraded(context.Background(), time.Hour) {
		t.Error("FeedDegraded = false with Redis unreachable")
	}
}

func TestEligibleSet(t *testing.T) {
	var set prices.EligibleSet
	if set.Contains("BTCUSDT") || set.Len() != 0 {
		t.Fatal("the zero set is not empty")
	}

	input := []string{"BTCUSDT", "ETHUSDT"}
	set.Replace(input)
	input[0] = "MUTATED" // The set must not alias the caller's slice.
	if !set.Contains("BTCUSDT") || !set.Contains("ETHUSDT") || set.Len() != 2 {
		t.Errorf("set after Replace: BTC=%v ETH=%v len=%d", set.Contains("BTCUSDT"), set.Contains("ETHUSDT"), set.Len())
	}

	set.Replace([]string{"XRPUSDT"})
	if set.Contains("BTCUSDT") || !set.Contains("XRPUSDT") {
		t.Error("Replace did not swap the set")
	}
}

// Reads happen on the feed's goroutine while refreshes happen on the ingestion loop; the
// race detector is what checks this.
func TestEligibleSetIsSafeForConcurrentUse(t *testing.T) {
	var set prices.EligibleSet
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				set.Replace([]string{"BTCUSDT", "ETHUSDT"})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = set.Contains("BTCUSDT")
				_ = set.Len()
			}
		}()
	}
	wg.Wait()
}
