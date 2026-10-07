package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

const hourMs = int64(60 * 60 * 1000)

func testRedis(t *testing.T) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: "localhost:56379", DB: 14})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		t.Skipf("redis unavailable (%v); run `docker compose up -d`", err)
	}
	if err := client.FlushDB(context.Background()).Err(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	t.Cleanup(func() {
		_ = client.FlushDB(context.Background())
		_ = client.Close()
	})
	return client
}

type fakeStore struct {
	mu         sync.Mutex
	universe   []binance.SymbolInfo
	watchlists []binance.AccountWatchlist
	replaceErr error
}

func (s *fakeStore) ReplaceUniverse(_ context.Context, universe []binance.SymbolInfo) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replaceErr != nil {
		return nil, s.replaceErr
	}

	// Mirrors the store: what was eligible before and is absent now has been retired.
	kept := make(map[string]struct{}, len(universe))
	for _, info := range universe {
		kept[info.Symbol] = struct{}{}
	}
	var retired []string
	for _, info := range s.universe {
		if _, ok := kept[info.Symbol]; !ok {
			retired = append(retired, info.Symbol)
		}
	}

	s.universe = universe
	return retired, nil
}

func (s *fakeStore) ScanSymbols(context.Context, float64, int) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.universe))
	for i, info := range s.universe {
		out[i] = info.Symbol
	}
	return out, nil
}

func (s *fakeStore) Watchlists(context.Context) ([]binance.AccountWatchlist, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watchlists, nil
}

func (s *fakeStore) setWatchlists(list []binance.AccountWatchlist) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watchlists = list
}

// binanceStub serves the REST endpoints ingestion calls, counting kline fetches so a test
// can assert how much upstream traffic a code path costs.
type binanceStub struct {
	mu         sync.Mutex
	klineCalls int
	lastClose  int64
}

func (b *binanceStub) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v3/exchangeInfo", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"symbols": []any{
			map[string]any{"symbol": "BTCUSDT", "status": "TRADING", "baseAsset": "BTC",
				"quoteAsset": "USDT", "isSpotTradingAllowed": true},
			map[string]any{"symbol": "ETHUSDT", "status": "TRADING", "baseAsset": "ETH",
				"quoteAsset": "USDT", "isSpotTradingAllowed": true},
		}})
	})

	mux.HandleFunc("/api/v3/ticker/24hr", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{
			map[string]any{"symbol": "BTCUSDT", "lastPrice": "63000", "priceChangePercent": "1.2", "quoteVolume": "500000000"},
			map[string]any{"symbol": "ETHUSDT", "lastPrice": "2400", "priceChangePercent": "-0.4", "quoteVolume": "200000000"},
		})
	})

	mux.HandleFunc("/api/v3/klines", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.klineCalls++
		lastClose := b.lastClose
		b.mu.Unlock()

		var out [][]any
		for i := 0; i < 3; i++ {
			closeTime := lastClose - int64(2-i)*hourMs
			out = append(out, []any{
				closeTime - hourMs + 1, "100", "101", "99", "100", "10", closeTime,
				"0", 0, "0", "0", "0",
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func (b *binanceStub) calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.klineCalls
}

func candle(openTime, closeTime int64) indicators.Candle {
	return indicators.Candle{
		OpenTime: openTime, Open: 100, High: 101, Low: 99, Close: 100,
		Volume: 10, CloseTime: closeTime,
	}
}

// newService builds a service whose stream never dials, so the test drives the candle-close
// and backfill paths directly.
func newService(t *testing.T, redisClient *redis.Client, stub *binanceStub, store Store,
	now func() time.Time, onClose func(binance.CandleCloseEvent)) (*Service, *binance.KlineCache) {
	t.Helper()
	service, cache, _ := newServiceWithLogs(t, redisClient, stub, store, now, onClose)
	return service, cache
}

// newServiceWithLogs additionally captures the emitted lines, for the assertions about what
// a cycle reports.
func newServiceWithLogs(t *testing.T, redisClient *redis.Client, stub *binanceStub, store Store,
	now func() time.Time, onClose func(binance.CandleCloseEvent),
) (*Service, *binance.KlineCache, func() []map[string]any) {
	t.Helper()

	server := stub.server(t)

	var logs bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "worker", Level: slog.LevelDebug, Writer: &logs,
	})

	klineCache := binance.NewKlineCache(redisClient, logger, now)
	budget := binance.NewBudget(redisClient, binance.BudgetOptions{Logger: logger, Now: now})

	service := New(Options{
		Client: binance.NewClient(binance.ClientOptions{
			BaseURL: server.URL,
			Budget:  budget,
			Logger:  logger,
			Now:     now,
			Sleep:   func(context.Context, time.Duration) error { return nil },
		}),
		Cache:          klineCache,
		Budget:         budget,
		Store:          store,
		Logger:         logger,
		Now:            now,
		ScanTimeframes: []indicators.Timeframe{indicators.TF1h},
		OnCandleClose:  onClose,
		StreamOptions: binance.StreamOptions{
			ShardCount: 1,
			Dial: func(context.Context, string) (binance.WSConn, error) {
				return nil, fmt.Errorf("dialing disabled in this test")
			},
		},
	})

	return service, klineCache, func() []map[string]any {
		var lines []map[string]any
		decoder := json.NewDecoder(bytes.NewReader(logs.Bytes()))
		for decoder.More() {
			var line map[string]any
			if err := decoder.Decode(&line); err != nil {
				t.Fatalf("decode log line: %v", err)
			}
			lines = append(lines, line)
		}
		return lines
	}
}

// findLine returns the first line with the given message.
func findLine(lines []map[string]any, msg string) map[string]any {
	for _, line := range lines {
		if line["msg"] == msg {
			return line
		}
	}
	return nil
}

// Appending the closed candle rather than invalidating is what keeps ingestion inside the
// weight budget: a few thousand streams closing candles would otherwise each trigger a REST
// refetch.
func TestContiguousCandleCloseAppendsWithoutRefetching(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, klineCache := newService(t, redisClient, stub, &fakeStore{}, now, nil)
	ctx := context.Background()

	// Seed a series whose newest candle closed at nowMs - 1.
	seeded := []indicators.Candle{
		candle(nowMs-3*hourMs, nowMs-2*hourMs-1),
		candle(nowMs-2*hourMs, nowMs-hourMs-1),
		candle(nowMs-hourMs, nowMs-1),
	}
	klineCache.Put(ctx, "BTCUSDT", indicators.TF1h, seeded)

	service.handleCandleClose(binance.CandleCloseEvent{
		Symbol:    "BTCUSDT",
		Timeframe: indicators.TF1h,
		Candle:    candle(nowMs, nowMs+hourMs-1),
	})

	got, ok := klineCache.Get(ctx, "BTCUSDT", indicators.TF1h)
	if !ok {
		t.Fatal("series went missing after a contiguous close")
	}
	if len(got) != 4 {
		t.Fatalf("series length = %d, want 4 after the append", len(got))
	}
	if got[3].OpenTime != nowMs {
		t.Errorf("appended the wrong candle: %+v", got[3])
	}
	if stub.calls() != 0 {
		t.Errorf("issued %d kline requests for a contiguous close, want 0", stub.calls())
	}
}

// A close event can only arrive once its candle has closed, and by then the stored series
// is stale under the candle clock: its next candle is the one that just closed. Reading the
// series through the freshness rule here found nothing every time, so every close fell
// through to a refetch and the whole universe hit the weight budget at once.
func TestCandleCloseAppendsWhenTheEventArrivesAfterTheClose(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	closingOpen := int64(1_700_000_000_000)
	nowMs := closingOpen
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, klineCache := newService(t, redisClient, stub, &fakeStore{}, now, nil)
	ctx := context.Background()

	klineCache.Put(ctx, "BTCUSDT", indicators.TF1h, []indicators.Candle{
		candle(closingOpen-2*hourMs, closingOpen-hourMs-1),
		candle(closingOpen-hourMs, closingOpen-1),
	})

	// The closing candle has closed and the event arrives a second later.
	nowMs = closingOpen + hourMs + 1_000
	service.handleCandleClose(binance.CandleCloseEvent{
		Symbol:    "BTCUSDT",
		Timeframe: indicators.TF1h,
		Candle:    candle(closingOpen, closingOpen+hourMs-1),
	})

	got, ok := klineCache.Get(ctx, "BTCUSDT", indicators.TF1h)
	if !ok {
		t.Fatal("a close that arrived after its candle closed was not appended")
	}
	if len(got) != 3 || got[2].OpenTime != closingOpen {
		t.Fatalf("series after the close = %d candles ending at %d, want 3 ending at %d",
			len(got), got[len(got)-1].OpenTime, closingOpen)
	}
	if stub.calls() != 0 {
		t.Errorf("issued %d kline requests for a contiguous close, want 0", stub.calls())
	}
}

// Appending on every close must not grow a series without bound: it is kept at the length
// a fresh fetch would return, so the entry and its decode cost stay constant.
func TestCandleCloseAppendKeepsTheSeriesAtTheFetchLength(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	limit := binance.KlineLimitFor(indicators.TF1h, binance.DefaultLongestEMA)
	closingOpen := int64(1_700_000_000_000)
	nowMs := closingOpen
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, klineCache := newService(t, redisClient, stub, &fakeStore{}, now, nil)
	ctx := context.Background()

	seeded := make([]indicators.Candle, limit)
	for i := range seeded {
		open := closingOpen - int64(limit-i)*hourMs
		seeded[i] = candle(open, open+hourMs-1)
	}
	klineCache.Put(ctx, "BTCUSDT", indicators.TF1h, seeded)

	nowMs = closingOpen + hourMs + 1_000
	service.handleCandleClose(binance.CandleCloseEvent{
		Symbol:    "BTCUSDT",
		Timeframe: indicators.TF1h,
		Candle:    candle(closingOpen, closingOpen+hourMs-1),
	})

	got, ok := klineCache.Get(ctx, "BTCUSDT", indicators.TF1h)
	if !ok {
		t.Fatal("series went missing after a contiguous close")
	}
	if len(got) != limit {
		t.Fatalf("series length = %d, want %d", len(got), limit)
	}
	if got[0].OpenTime != seeded[1].OpenTime || got[limit-1].OpenTime != closingOpen {
		t.Errorf("trimmed the wrong end: first open %d, last open %d", got[0].OpenTime, got[limit-1].OpenTime)
	}
}

// A gap means candles closed while the shard was disconnected. Appending across it would
// leave a hole in the series and classify on discontinuous data.
func TestGappedCandleCloseInvalidatesRatherThanAppending(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, klineCache := newService(t, redisClient, stub, &fakeStore{}, now, nil)
	ctx := context.Background()

	klineCache.Put(ctx, "BTCUSDT", indicators.TF1h, []indicators.Candle{
		candle(nowMs-2*hourMs, nowMs-hourMs-1),
		candle(nowMs-hourMs, nowMs-1),
	})

	// Skips a candle entirely.
	service.handleCandleClose(binance.CandleCloseEvent{
		Symbol:    "BTCUSDT",
		Timeframe: indicators.TF1h,
		Candle:    candle(nowMs+hourMs, nowMs+2*hourMs-1),
	})

	if _, ok := klineCache.Get(ctx, "BTCUSDT", indicators.TF1h); ok {
		t.Error("a gapped close left a discontinuous series in the cache")
	}
}

// Binance redelivers closes after a reconnect. Appending a duplicate would corrupt the
// series ordering, which the indicators assume is monotonic.
func TestDuplicateCandleCloseIsIgnored(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, klineCache := newService(t, redisClient, stub, &fakeStore{}, now, nil)
	ctx := context.Background()

	seeded := []indicators.Candle{
		candle(nowMs-2*hourMs, nowMs-hourMs-1),
		candle(nowMs-hourMs, nowMs-1),
	}
	klineCache.Put(ctx, "BTCUSDT", indicators.TF1h, seeded)

	// Redelivery of the newest candle, and of an older one.
	for _, replay := range []indicators.Candle{
		candle(nowMs-hourMs, nowMs-1),
		candle(nowMs-2*hourMs, nowMs-hourMs-1),
	} {
		service.handleCandleClose(binance.CandleCloseEvent{
			Symbol: "BTCUSDT", Timeframe: indicators.TF1h, Candle: replay,
		})
	}

	got, ok := klineCache.Get(ctx, "BTCUSDT", indicators.TF1h)
	if !ok {
		t.Fatal("series went missing after a redelivered close")
	}
	if len(got) != 2 {
		t.Errorf("series length = %d, want 2 — a duplicate was appended", len(got))
	}
}

// The handler must pass every close on even when the cache path took an early exit, or the
// scan loop silently stops being told about candles.
func TestCandleCloseIsForwardedRegardlessOfCacheState(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	now := func() time.Time { return time.UnixMilli(nowMs) }

	var mu sync.Mutex
	var forwarded []binance.CandleCloseEvent

	service, _ := newService(t, redisClient, stub, &fakeStore{}, now,
		func(e binance.CandleCloseEvent) {
			mu.Lock()
			forwarded = append(forwarded, e)
			mu.Unlock()
		})

	// No cached series at all: the cache path exits early.
	service.handleCandleClose(binance.CandleCloseEvent{
		Symbol: "BTCUSDT", Timeframe: indicators.TF1h, Candle: candle(nowMs, nowMs+hourMs-1),
	})

	mu.Lock()
	defer mu.Unlock()
	if len(forwarded) != 1 {
		t.Fatalf("forwarded %d closes, want 1", len(forwarded))
	}
}

// A short outage cannot have missed a long timeframe's candle, and refetching it would
// spend budget for nothing.
func TestBackfillSkipsTimeframesThatMissedNoClose(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	stub.lastClose = nowMs - 1
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, _ := newService(t, redisClient, stub, &fakeStore{}, now, nil)

	service.backfillGap(context.Background(), backfillRequest{
		shard:    0,
		downtime: 40 * time.Second,
		subscriptions: []binance.Subscription{
			{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
			{Symbol: "ETHUSDT", Timeframe: indicators.TF1d},
		},
	})

	if stub.calls() != 0 {
		t.Errorf("issued %d kline requests for a 40s gap on 1h/1d streams, want 0", stub.calls())
	}
}

// The summary line is the only per-cycle record: per-symbol lines would bury the stream and
// outrun retention. Every measured quantity has to be a JSON number so the platform's
// numeric filters apply to it.
func TestUniverseCycleEmitsTheSummaryWithNumericAttributes(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, _, lines := newServiceWithLogs(t, redisClient, stub, &fakeStore{}, now, nil)

	if err := service.refreshUniverse(context.Background()); err != nil {
		t.Fatalf("refresh universe: %v", err)
	}

	summary := findLine(lines(), "fetch cycle complete")
	if summary == nil {
		t.Fatalf("no cycle summary was emitted; lines: %v", lines())
	}
	if summary["cycle"] != "universe" {
		t.Errorf("cycle = %v, want universe", summary["cycle"])
	}

	// Decoded from JSON, a number arrives as float64 and a string does not — which is
	// exactly the distinction the platform's numeric filters depend on.
	for _, key := range []string{
		"weight_consumed", "weight_ceiling", "symbols_errored", "duration_ms",
	} {
		value, present := summary[key]
		if !present {
			t.Errorf("the summary carried no %s", key)
			continue
		}
		if _, ok := value.(float64); !ok {
			t.Errorf("%s = %#v, want a JSON number", key, value)
		}
	}

	// exchangeInfo plus the 24h ticker snapshot.
	wantWeight := float64(binance.ExchangeInfoWeight + binance.Ticker24hAllWeight)
	if summary["weight_consumed"] != wantWeight {
		t.Errorf("weight_consumed = %v, want %v", summary["weight_consumed"], wantWeight)
	}
	if summary["weight_ceiling"] != float64(binance.WeightSafetyCeiling) {
		t.Errorf("weight_ceiling = %v, want %d",
			summary["weight_ceiling"], binance.WeightSafetyCeiling)
	}
	if summary["symbols_errored"] != float64(0) {
		t.Errorf("symbols_errored = %v, want 0", summary["symbols_errored"])
	}
}

// Paper trading keeps its eligible-symbol set and its open orders in step with the universe
// through this hook, so it must see both the new set and exactly what was retired.
func TestUniverseRefreshReportsEligibleAndRetiredSymbols(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	now := func() time.Time { return time.UnixMilli(1_700_000_000_000) }

	store := &fakeStore{universe: []binance.SymbolInfo{
		{Symbol: "BTCUSDT"}, {Symbol: "ETHUSDT"}, {Symbol: "XRPUSDT"},
	}}
	service, _ := newService(t, redisClient, stub, store, now, nil)

	var calls int
	var gotEligible, gotRetired []string
	service.onUniverseRefreshed = func(_ context.Context, eligible, retired []string) {
		calls++
		gotEligible, gotRetired = eligible, retired
	}

	if err := service.refreshUniverse(context.Background()); err != nil {
		t.Fatalf("refresh universe: %v", err)
	}

	if calls != 1 {
		t.Fatalf("hook called %d times, want 1", calls)
	}
	if fmt.Sprint(gotEligible) != "[BTCUSDT ETHUSDT]" {
		t.Errorf("eligible = %v, want [BTCUSDT ETHUSDT]", gotEligible)
	}
	if fmt.Sprint(gotRetired) != "[XRPUSDT]" {
		t.Errorf("retired = %v, want [XRPUSDT]", gotRetired)
	}

	// The hook's slice is a copy: a consumer reordering it must not change what the
	// reconcile path subscribes to.
	gotEligible[0] = "MUTATED"
	service.mu.Lock()
	first := service.scanSymbols[0]
	service.mu.Unlock()
	if first != "BTCUSDT" {
		t.Errorf("the hook shares the scan set's backing array: scanSymbols[0] = %s", first)
	}
}

// A failed refresh must not reach the hook: an empty or partial view would read as every
// symbol delisting at once.
func TestFailedUniverseRefreshDoesNotCallTheHook(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	now := func() time.Time { return time.UnixMilli(1_700_000_000_000) }

	store := &fakeStore{replaceErr: fmt.Errorf("database unavailable")}
	service, _ := newService(t, redisClient, stub, store, now, nil)

	called := false
	service.onUniverseRefreshed = func(context.Context, []string, []string) { called = true }

	if err := service.refreshUniverse(context.Background()); err == nil {
		t.Fatal("refresh succeeded against a failing store")
	}
	if called {
		t.Error("the hook ran after a failed refresh")
	}
}

// A backfill is a fetch cycle too: its upstream cost has to be queryable the same way.
func TestBackfillCycleEmitsTheSummary(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	stub.lastClose = nowMs - 1
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, _, lines := newServiceWithLogs(t, redisClient, stub, &fakeStore{}, now, nil)

	service.backfillGap(context.Background(), backfillRequest{
		shard:    0,
		downtime: 90 * time.Minute,
		subscriptions: []binance.Subscription{
			{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
		},
	})

	summary := findLine(lines(), "fetch cycle complete")
	if summary == nil {
		t.Fatalf("no cycle summary was emitted; lines: %v", lines())
	}
	if summary["cycle"] != "backfill" {
		t.Errorf("cycle = %v, want backfill", summary["cycle"])
	}
	if summary["weight_consumed"] != float64(binance.KlineRequestWeight) {
		t.Errorf("weight_consumed = %v, want %d",
			summary["weight_consumed"], binance.KlineRequestWeight)
	}
	if summary["symbols_errored"] != float64(0) {
		t.Errorf("symbols_errored = %v, want 0", summary["symbols_errored"])
	}
}

func TestBackfillRefetchesTimeframesThatMissedACLose(t *testing.T) {
	redisClient := testRedis(t)
	stub := &binanceStub{}
	nowMs := int64(1_700_000_000_000)
	stub.lastClose = nowMs - 1
	now := func() time.Time { return time.UnixMilli(nowMs) }

	service, klineCache := newService(t, redisClient, stub, &fakeStore{}, now, nil)
	ctx := context.Background()

	service.backfillGap(ctx, backfillRequest{
		shard:    0,
		downtime: 90 * time.Minute,
		subscriptions: []binance.Subscription{
			{Symbol: "BTCUSDT", Timeframe: indicators.TF1h},
			{Symbol: "ETHUSDT", Timeframe: indicators.TF1d},
		},
	})

	// Only the 1h stream could have missed a close in 90 minutes.
	if stub.calls() != 1 {
		t.Errorf("issued %d kline requests, want 1 (the 1h stream only)", stub.calls())
	}
	if _, ok := klineCache.Get(ctx, "BTCUSDT", indicators.TF1h); !ok {
		t.Error("the backfilled series was not cached")
	}
}
