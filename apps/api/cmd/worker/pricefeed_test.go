package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

// syncBuffer lets the test read log output while goroutines are still writing it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// lines decodes every complete JSON line written so far.
func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	decoder := json.NewDecoder(bytes.NewReader(b.buf.Bytes()))
	for decoder.More() {
		var line map[string]any
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode log line: %v", err)
		}
		out = append(out, line)
	}
	return out
}

func testLogger() (*slog.Logger, *syncBuffer) {
	buf := &syncBuffer{}
	return logging.New(logging.Options{Service: "worker", Level: slog.LevelDebug, Writer: buf}), buf
}

func testPriceStore(t *testing.T) (*prices.Store, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return prices.NewStore(client, nil), mr
}

func priceSample(symbol, price string) binance.PriceSample {
	return binance.PriceSample{Symbol: symbol, Price: decimal.RequireFromString(price), EventTime: 1}
}

// eventually polls cond until it holds or the deadline passes.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// runInBackground starts run and returns a stop that cancels it and waits for it to return.
func runInBackground(t *testing.T, run func(ctx context.Context)) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("did not stop within 2s of cancellation")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func findLog(lines []map[string]any, msg string) map[string]any {
	for _, line := range lines {
		if line["msg"] == msg {
			return line
		}
	}
	return nil
}

type fakeFeedStatus struct {
	last    time.Time
	skipped int64
}

func (f fakeFeedStatus) LastMessageAt() time.Time { return f.last }
func (f fakeFeedStatus) SkippedEntries() int64    { return f.skipped }

func TestFanOutCallsEverySinkInOrder(t *testing.T) {
	var calls []string
	handler := fanOut(
		func(_ context.Context, s []binance.PriceSample) { calls = append(calls, "writer:"+s[0].Symbol) },
		func(_ context.Context, s []binance.PriceSample) { calls = append(calls, "matcher:"+s[0].Symbol) },
	)
	handler(context.Background(), []binance.PriceSample{priceSample("BTCUSDT", "1")})

	if strings.Join(calls, ",") != "writer:BTCUSDT,matcher:BTCUSDT" {
		t.Errorf("calls = %v, want the writer then the matcher", calls)
	}
}

// Offer runs on the feed's read loop; it must never wait for Redis.
func TestPriceWriterDropsRatherThanBlocksWhenTheQueueIsFull(t *testing.T) {
	logger, _ := testLogger()
	store, _ := testPriceStore(t)
	writer := newPriceWriter(priceWriterOptions{
		Store: store, Eligible: &prices.EligibleSet{}, Logger: logger, QueueSize: 1,
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 3; i++ {
			writer.Offer(context.Background(), []binance.PriceSample{priceSample("BTCUSDT", "1")})
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Offer blocked on a full queue")
	}

	if got := writer.droppedBatches.Load(); got != 2 {
		t.Errorf("dropped batches = %d, want 2", got)
	}
	if got := writer.batchesReceived.Load(); got != 3 {
		t.Errorf("batches received = %d, want 3", got)
	}
}

func TestPriceWriterRecordsEligiblePricesAndReportsASummary(t *testing.T) {
	logger, logs := testLogger()
	store, mr := testPriceStore(t)
	eligible := &prices.EligibleSet{}
	eligible.Replace([]string{"BTCUSDT"})

	writer := newPriceWriter(priceWriterOptions{
		Store: store, Eligible: eligible, Logger: logger,
		StaleAfter: 10 * time.Second, SummaryInterval: 50 * time.Millisecond,
	})
	writer.feed = fakeFeedStatus{last: time.Now(), skipped: 3}
	stop := runInBackground(t, writer.Run)

	writer.Offer(context.Background(), []binance.PriceSample{
		priceSample("BTCUSDT", "63250.01"), priceSample("XRPUSDT", "0.5"),
	})

	eventually(t, "BTCUSDT to be written", func() bool { return mr.HGet(prices.HashKey, "BTCUSDT") != "" })
	if mr.HGet(prices.HashKey, "XRPUSDT") != "" {
		t.Error("an ineligible symbol was written")
	}

	// The first summary may close before the write lands; wait for one that saw it.
	var summary map[string]any
	eventually(t, "a summary covering the write", func() bool {
		for _, line := range logs.lines(t) {
			if line["msg"] == "price feed summary" && line["writes"] == float64(1) {
				summary = line
				return true
			}
		}
		return false
	})
	stop()

	if summary["level"] != "INFO" {
		t.Errorf("level = %v, want INFO for a fresh feed", summary["level"])
	}
	want := map[string]float64{
		"batches_received": 1, "samples_received": 2, "dropped_batches": 0, "skipped_entries": 3,
		"writes": 1, "write_errors": 0, "symbols_priced": 1, "eligible_symbols": 1,
	}
	for key, value := range want {
		if summary[key] != value {
			t.Errorf("%s = %v, want %v", key, summary[key], value)
		}
	}
	// Numbers, not strings, so numeric log filters apply.
	for _, key := range []string{"interval_ms", "last_message_age_ms", "queue_depth"} {
		if _, ok := summary[key].(float64); !ok {
			t.Errorf("%s = %#v, want a JSON number", key, summary[key])
		}
	}
}

// A feed that has delivered nothing is the condition an operator most needs to find, so it
// reports at warning level with an age that a numeric query still matches.
func TestPriceWriterSummaryWarnsWhenTheFeedIsStale(t *testing.T) {
	logger, logs := testLogger()
	store, _ := testPriceStore(t)
	writer := newPriceWriter(priceWriterOptions{
		Store: store, Eligible: &prices.EligibleSet{}, Logger: logger,
		StaleAfter: 10 * time.Second, SummaryInterval: 20 * time.Millisecond,
	})
	writer.feed = fakeFeedStatus{} // Never received anything.
	stop := runInBackground(t, writer.Run)

	eventually(t, "a summary", func() bool { return findLog(logs.lines(t), "price feed summary") != nil })
	stop()

	summary := findLog(logs.lines(t), "price feed summary")
	if summary["level"] != "WARN" {
		t.Errorf("level = %v, want WARN", summary["level"])
	}
	if summary["last_message_age_ms"] != float64(-1) {
		t.Errorf("last_message_age_ms = %v, want -1 when nothing has arrived", summary["last_message_age_ms"])
	}
	if summary["stale"] != true {
		t.Errorf("stale = %v, want true", summary["stale"])
	}
}

type failingStore struct{}

func (failingStore) Write(context.Context, []binance.PriceSample, func(string) bool) error {
	return errors.New("redis unavailable")
}

func TestPriceWriterCountsFailedWrites(t *testing.T) {
	logger, logs := testLogger()
	writer := newPriceWriter(priceWriterOptions{
		Store: failingStore{}, Eligible: &prices.EligibleSet{}, Logger: logger,
		StaleAfter: time.Hour, SummaryInterval: 50 * time.Millisecond,
	})
	writer.feed = fakeFeedStatus{last: time.Now()}
	stop := runInBackground(t, writer.Run)

	writer.Offer(context.Background(), []binance.PriceSample{priceSample("BTCUSDT", "1")})

	eventually(t, "a summary counting the failure", func() bool {
		for _, line := range logs.lines(t) {
			if line["msg"] == "price feed summary" && line["write_errors"] == float64(1) {
				return true
			}
		}
		return false
	})
	stop()

	if findLog(logs.lines(t), "price write failed") == nil {
		t.Error("the failed write was not reported")
	}
}

// The whole worker path: a mini-ticker frame from the stream lands in the shared hash for an
// eligible symbol, and a universe refresh that retires the symbol takes its price away.
func TestPricePipelineRecordsStreamPricesAndFollowsTheUniverse(t *testing.T) {
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`[
			{"e":"24hrMiniTicker","E":1700000000123,"s":"BTCUSDT","c":"63250.01000000","o":"62000.00000000","h":"64000.00000000","l":"61000.00000000","v":"10.50000000","q":"650000.00000000"},
			{"e":"24hrMiniTicker","E":1700000000124,"s":"NOTLISTEDUSDT","c":"1.00000000"}
		]`))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)

	logger, _ := testLogger()
	store, mr := testPriceStore(t)
	pipeline := newPricePipeline(pricePipelineOptions{
		Store:      store,
		Logger:     logger,
		StaleAfter: 10 * time.Second,
		Feed:       binance.PriceFeedOptions{BaseURL: "ws" + strings.TrimPrefix(server.URL, "http")},
	})
	pipeline.Seed(context.Background(), func(context.Context) ([]string, error) {
		return []string{"BTCUSDT", "ETHUSDT"}, nil
	})
	stop := runInBackground(t, pipeline.Run)

	eventually(t, "BTCUSDT to be recorded", func() bool { return mr.HGet(prices.HashKey, "BTCUSDT") != "" })
	got, ok, err := store.Get(context.Background(), "BTCUSDT")
	if err != nil || !ok || !got.Price.Equal(decimal.RequireFromString("63250.01")) || got.EventTime != 1700000000123 {
		t.Fatalf("BTCUSDT = %+v (ok=%v, err=%v), want 63250.01@1700000000123", got, ok, err)
	}
	if mr.HGet(prices.HashKey, "NOTLISTEDUSDT") != "" {
		t.Error("a symbol outside the universe was recorded")
	}

	// The same frame feeds the 24h ticker hash, in its own encoding, leaving tfl:px as is.
	eventually(t, "BTCUSDT's 24h window to be recorded", func() bool {
		return mr.HGet(prices.TickerHashKey, "BTCUSDT") != ""
	})
	if got := mr.HGet(prices.TickerHashKey, "BTCUSDT"); got != "62000|64000|61000|63250.01|10.5|650000|1700000000123" {
		t.Errorf("ticker = %q", got)
	}
	if got := mr.HGet(prices.HashKey, "BTCUSDT"); got != "63250.01|1700000000123" {
		t.Errorf("price encoding changed: %q", got)
	}

	pipeline.OnUniverseRefreshed(context.Background(), []string{"ETHUSDT"}, []string{"BTCUSDT"})
	if _, ok, _ := store.Get(context.Background(), "BTCUSDT"); ok {
		t.Error("a retired symbol still has a price")
	}
	if mr.HGet(prices.TickerHashKey, "BTCUSDT") != "" {
		t.Error("a retired symbol still has a 24h ticker")
	}
	if pipeline.eligible.Contains("BTCUSDT") || !pipeline.eligible.Contains("ETHUSDT") {
		t.Error("the eligible set did not follow the refresh")
	}

	stop()
}

// A failed seed is survivable: the pipeline starts empty and the first refresh fills it.
func TestPricePipelineSeedFailureLeavesAnEmptySet(t *testing.T) {
	logger, logs := testLogger()
	store, _ := testPriceStore(t)
	pipeline := newPricePipeline(pricePipelineOptions{Store: store, Logger: logger})

	pipeline.Seed(context.Background(), func(context.Context) ([]string, error) {
		return nil, errors.New("database unavailable")
	})

	if pipeline.eligible.Len() != 0 {
		t.Errorf("eligible = %d symbols after a failed seed, want 0", pipeline.eligible.Len())
	}
	if findLog(logs.lines(t), "loading the eligible symbols for the price feed failed") == nil {
		t.Error("the failed seed was not reported")
	}
}

type blockingTickerStore struct{ release chan struct{} }

func (s blockingTickerStore) WriteTickers(ctx context.Context, _ []binance.PriceSample, _ func(string) bool) error {
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return nil
}

// A stalled Redis must never reach the feed's read goroutine: a full queue drops the batch
// at once and says so.
func TestTickerWriterDropsRatherThanBlocksWhenTheQueueIsFull(t *testing.T) {
	logger, logs := testLogger()
	store := blockingTickerStore{release: make(chan struct{})}
	t.Cleanup(func() { close(store.release) })
	writer := newTickerWriter(store, &prices.EligibleSet{}, logger, 1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 5 {
			writer.Offer(context.Background(), []binance.PriceSample{priceSample("BTCUSDT", "1")})
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Offer blocked on a full queue")
	}
	if findLog(logs.lines(t), "ticker batch dropped; the queue is full") == nil {
		t.Error("the dropped batch was not reported")
	}
}
