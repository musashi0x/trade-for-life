package marketdata_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketdata"
)

const hourMs = int64(60 * 60 * 1000)

func testRedis(t *testing.T) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: "localhost:56379", DB: 13})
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

// fakeStore stands in for Postgres. The eligible set is what decides whether a symbol may
// be turned into an upstream request.
type fakeStore struct {
	universe  []binance.SymbolInfo
	updatedAt time.Time
	eligible  map[string]bool
	err       error
}

func (s *fakeStore) Universe(
	context.Context, float64, int,
) ([]binance.SymbolInfo, time.Time, error) {
	if s.err != nil {
		return nil, time.Time{}, s.err
	}
	return s.universe, s.updatedAt, nil
}

func (s *fakeStore) IsEligible(_ context.Context, symbol string) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	return s.eligible[symbol], nil
}

func (s *fakeStore) EligibleAmong(
	_ context.Context, symbols []string,
) (map[string]struct{}, error) {
	if s.err != nil {
		return nil, s.err
	}
	eligible := map[string]struct{}{}
	for _, symbol := range symbols {
		if s.eligible[symbol] {
			eligible[symbol] = struct{}{}
		}
	}
	return eligible, nil
}

// binanceStub serves klines, counting calls so a test can assert on upstream cost.
type binanceStub struct {
	calls   atomic.Int64
	nowMs   int64
	release chan struct{}
	// fail names symbols the stub answers with a server error, for per-item failure tests.
	fail map[string]bool
}

func (b *binanceStub) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/klines", func(w http.ResponseWriter, r *http.Request) {
		b.calls.Add(1)
		if b.release != nil {
			// Held open so a test can put several requests in flight at once.
			<-b.release
		}
		if b.fail[r.URL.Query().Get("symbol")] {
			http.Error(w, "upstream failure", http.StatusServiceUnavailable)
			return
		}
		// The newest candle closes at nowMs-1, so the series is fresh for the rest of the
		// current candle — which is what makes the cache-hit assertion meaningful.
		var out [][]any
		for i := 0; i < 3; i++ {
			closeTime := b.nowMs - int64(2-i)*hourMs - 1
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

type harness struct {
	echo  *echo.Echo
	cache *binance.KlineCache
	stub  *binanceStub
	store *fakeStore
}

// newHarness builds the handlers over a stub Binance and the test Redis. configure, when
// given, adjusts the handler options before they are built.
func newHarness(t *testing.T, store *fakeStore, configure ...func(*marketdata.Options)) *harness {
	t.Helper()

	redisClient := testRedis(t)
	nowMs := int64(1_700_000_000_000)
	now := func() time.Time { return time.UnixMilli(nowMs) }

	stub := &binanceStub{nowMs: nowMs}
	server := stub.server(t)

	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})

	budget := binance.NewBudget(redisClient, binance.BudgetOptions{Logger: logger, Now: now})
	cache := binance.NewKlineCache(redisClient, logger, now)
	client := binance.NewClient(binance.ClientOptions{
		BaseURL: server.URL,
		Budget:  budget,
		Logger:  logger,
		Now:     now,
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})

	opts := marketdata.Options{
		Store: store, Cache: cache, Client: client, Budget: budget, Logger: logger,
	}
	for _, apply := range configure {
		apply(&opts)
	}

	e := httpx.NewEcho(logger)
	marketdata.New(opts).Register(httpx.V1(e))

	return &harness{echo: e, cache: cache, stub: stub, store: store}
}

func (h *harness) get(target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	h.echo.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

func decode[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var body T
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v (%s)", err, recorder.Body.String())
	}
	return body
}

func TestUniverseServesTheStoredSnapshot(t *testing.T) {
	updated := time.Unix(1_700_000_000, 0).UTC()
	h := newHarness(t, &fakeStore{
		universe: []binance.SymbolInfo{
			{Symbol: "BTCUSDT", BaseAsset: "BTC", QuoteAsset: "USDT", QuoteVolume24h: 5e8},
			{Symbol: "ETHUSDT", BaseAsset: "ETH", QuoteAsset: "USDT", QuoteVolume24h: 2e8},
		},
		updatedAt: updated,
	})

	recorder := h.get("/v1/universe")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	body := decode[marketdata.UniverseResponse](t, recorder)
	if body.Count != 2 || len(body.Symbols) != 2 {
		t.Fatalf("returned %d symbols, want 2", len(body.Symbols))
	}
	if body.Symbols[0].Symbol != "BTCUSDT" {
		t.Errorf("first symbol = %q, want BTCUSDT — the store's ordering was not preserved",
			body.Symbols[0].Symbol)
	}
	if !body.UpdatedAt.Equal(updated) {
		t.Errorf("updatedAt = %s, want %s", body.UpdatedAt, updated)
	}
	// Serving the universe must never touch Binance: the worker owns discovery.
	if h.stub.calls.Load() != 0 {
		t.Errorf("issued %d upstream requests serving the universe, want 0", h.stub.calls.Load())
	}
}

func TestUniverseRejectsAMalformedLimit(t *testing.T) {
	h := newHarness(t, &fakeStore{})

	recorder := h.get("/v1/universe?limit=nonsense")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}

	body := decode[httpx.ErrorResponse](t, recorder)
	if body.Error.Details["field"] != "limit" {
		t.Errorf("details did not name the offending field: %+v", body.Error.Details)
	}
}

func TestKlinesServesFromCacheWithoutAnUpstreamRequest(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	// Prime the cache the way ingestion would, then read it back through the endpoint.
	if recorder := h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h"); recorder.Code != http.StatusOK {
		t.Fatalf("priming request status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}
	if h.stub.calls.Load() != 1 {
		t.Fatalf("priming issued %d upstream requests, want 1", h.stub.calls.Load())
	}

	recorder := h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h")
	body := decode[marketdata.KlinesResponse](t, recorder)
	if !body.Cached {
		t.Error("the second read was not served from cache")
	}
	if len(body.Candles) != 3 {
		t.Errorf("returned %d candles, want 3", len(body.Candles))
	}
	if h.stub.calls.Load() != 1 {
		t.Errorf("issued %d upstream requests for two reads inside one candle, want 1",
			h.stub.calls.Load())
	}
}

// The requirement is that client count does not multiply upstream load. Sequential reads
// are covered by the cache; concurrent ones need the requests collapsed.
func TestConcurrentMissesCollapseIntoOneUpstreamRequest(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})
	h.stub.release = make(chan struct{})

	const callers = 25
	var wg sync.WaitGroup
	codes := make([]int, callers)

	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h").Code
		}(i)
	}

	// Give every caller time to arrive, then let the single in-flight fetch finish.
	time.Sleep(100 * time.Millisecond)
	close(h.stub.release)
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("caller %d status = %d, want 200", i, code)
		}
	}
	if calls := h.stub.calls.Load(); calls != 1 {
		t.Errorf("issued %d upstream requests for %d concurrent callers, want 1", calls, callers)
	}
}

// An arbitrary symbol from a request must not become upstream weight.
func TestKlinesRefusesAnIneligibleSymbol(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	recorder := h.get("/v1/klines?symbol=NOTAPAIR&timeframe=1h")
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
	if h.stub.calls.Load() != 0 {
		t.Errorf("issued %d upstream requests for an unknown symbol, want 0", h.stub.calls.Load())
	}
}

func TestKlinesRejectsAnUnsupportedTimeframe(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	recorder := h.get("/v1/klines?symbol=BTCUSDT&timeframe=3m")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}

	body := decode[httpx.ErrorResponse](t, recorder)
	if body.Error.Code != httpx.CodeInvalidTimeframe {
		t.Errorf("error code = %q, want %q", body.Error.Code, httpx.CodeInvalidTimeframe)
	}
	if body.Error.Details["field"] != "timeframe" {
		t.Errorf("details did not name the offending field: %+v", body.Error.Details)
	}
	if h.stub.calls.Load() != 0 {
		t.Errorf("an unsupported timeframe reached Binance (%d calls)", h.stub.calls.Load())
	}
}

func TestKlinesRejectsAnUnsafeSymbol(t *testing.T) {
	h := newHarness(t, &fakeStore{})

	unsafe := map[string]string{
		"empty":      "",
		"whitespace": "BTC USDT",
		"newline":    "BTC\nUSDT",
		"oversized":  strings.Repeat("A", 64),
		"sql-ish":    "BTCUSDT'; DROP TABLE symbols--",
	}

	for name, symbol := range unsafe {
		recorder := h.get("/v1/klines?symbol=" + url.QueryEscape(symbol) + "&timeframe=1h")
		if name == "sql-ish" {
			// Not unsafe by shape — it carries no control characters — so it is settled by
			// the universe lookup rather than by the format guard. Either answer is a
			// refusal; what matters is that it never reaches Binance.
			if recorder.Code != http.StatusNotFound && recorder.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 404 or 400", name, recorder.Code)
			}
			continue
		}
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s (%q): status = %d, want 400", name, symbol, recorder.Code)
		}
	}

	if h.stub.calls.Load() != 0 {
		t.Errorf("a malformed symbol reached Binance (%d calls)", h.stub.calls.Load())
	}
}

// Binance lists pairs whose base asset is not ASCII. An uppercase-alphanumeric rule looks
// tighter and is simply wrong: it would serve the symbol on /v1/universe and then refuse
// its candles.
func TestKlinesAcceptsANonAsciiListedSymbol(t *testing.T) {
	const symbol = "币安人生USDT"
	h := newHarness(t, &fakeStore{eligible: map[string]bool{symbol: true}})

	recorder := h.get("/v1/klines?symbol=" + url.QueryEscape(symbol) + "&timeframe=1h")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	body := decode[marketdata.KlinesResponse](t, recorder)
	if body.Symbol != symbol {
		t.Errorf("symbol = %q, want %q", body.Symbol, symbol)
	}
}

func TestStatusReportsTheBudgetAndDegradedFlags(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	// One fetch so the shared window has recorded weight.
	h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h")

	recorder := h.get("/v1/status")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}

	body := decode[marketdata.StatusResponse](t, recorder)
	if body.Budget.Ceiling != binance.WeightSafetyCeiling {
		t.Errorf("ceiling = %d, want %d", body.Budget.Ceiling, binance.WeightSafetyCeiling)
	}
	if body.Budget.UsedWeight != binance.KlineRequestWeight {
		t.Errorf("usedWeight = %d, want %d after one kline request",
			body.Budget.UsedWeight, binance.KlineRequestWeight)
	}
	if body.RateLimited {
		t.Error("reported rate-limited with no backoff in force")
	}
	if len(body.Degraded) != 0 {
		t.Errorf("reported degraded subsystems %v with every dependency healthy", body.Degraded)
	}
}

// The degraded flags exist so a client can show a degraded-data notice; the point of this
// test is that the status endpoint actually reads them.
func TestStatusSurfacesCacheDegradation(t *testing.T) {
	h := newHarness(t, &fakeStore{eligible: map[string]bool{"BTCUSDT": true}})

	// A cache pointed at a dead address reports every read as a failure. Retries are
	// disabled so the test does not spend seconds proving something is unreachable.
	closed := redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1",
		MaxRetries:  -1,
		DialTimeout: 50 * time.Millisecond,
	})
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	brokenCache := binance.NewKlineCache(closed, logger, time.Now)
	brokenCache.Get(context.Background(), "BTCUSDT", indicators.TF1h)

	if !brokenCache.Degraded() {
		t.Fatal("the cache did not mark itself degraded after an unreachable Redis")
	}

	e := httpx.NewEcho(logger)
	marketdata.New(marketdata.Options{
		Store:  h.store,
		Cache:  brokenCache,
		Budget: binance.NewBudget(nil, binance.BudgetOptions{Logger: logger}),
		Logger: logger,
	}).Register(httpx.V1(e))

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/status", nil))

	body := decode[marketdata.StatusResponse](t, recorder)
	if !body.CacheDegraded {
		t.Error("cacheDegraded was false while the cache was unreachable")
	}
	if len(body.Degraded) != 1 || body.Degraded[0] != marketdata.DegradationKlineCache {
		t.Errorf("degraded = %v, want [%s]", body.Degraded, marketdata.DegradationKlineCache)
	}
}

// The status endpoint surfaces the cache cap state (Size, MaxEntries, Evictions, Degraded)
// so an operator can tell whether the cap is doing its job without redis-cli. A fresh
// cache reports the default cap and a size of 0.
func TestStatusReportsKlineCacheState(t *testing.T) {
	h := newHarness(t, &fakeStore{})

	body := decode[marketdata.StatusResponse](t, h.get("/v1/status"))
	if got, want := body.KlineCache.MaxEntries, binance.DefaultKlineCacheMaxEntries; got != want {
		t.Errorf("KlineCache.MaxEntries = %d, want %d", got, want)
	}
	if got := body.KlineCache.Size; got != 0 {
		t.Errorf("KlineCache.Size = %d, want 0", got)
	}
	if got := body.KlineCache.Evictions; got != 0 {
		t.Errorf("KlineCache.Evictions = %d, want 0", got)
	}
	if body.KlineCache.Degraded {
		t.Error("KlineCache.Degraded = true, want false (nil client is treated as no cache, not as degraded)")
	}
}

// After a successful Klines fetch, the cache's size mirror increments by exactly one. A
// second identical request is a hit and does not change the mirror.
func TestStatusKlineCacheSizeReflectsWritesOnly(t *testing.T) {
	h := newHarness(t, &fakeStore{
		eligible: map[string]bool{"BTCUSDT": true},
	})

	// First call: cache miss + upstream fetch + write. Size grows to 1.
	if r := h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h"); r.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", r.Code)
	}

	body := decode[marketdata.StatusResponse](t, h.get("/v1/status"))
	if got, want := body.KlineCache.Size, 1; got != want {
		t.Errorf("KlineCache.Size after one write = %d, want %d", got, want)
	}

	// Second call: cache hit. Size must not change.
	if r := h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h"); r.Code != http.StatusOK {
		t.Fatalf("second request status = %d, want 200", r.Code)
	}

	body2 := decode[marketdata.StatusResponse](t, h.get("/v1/status"))
	if got, want := body2.KlineCache.Size, 1; got != want {
		t.Errorf("KlineCache.Size after a hit = %d, want %d", got, want)
	}
}
