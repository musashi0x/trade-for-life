package marketdata_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketdata"
)

// futuresHarness mounts spot /klines and /futures/klines side by side over one Redis, each
// with its own stub upstream, so a test can prove the two never share a cache entry.
type futuresHarness struct {
	*harness
	futuresCalls atomic.Int64
	futuresPath  atomic.Value
}

func newFuturesHarness(t *testing.T, spotEligible, futuresEligible map[string]bool) *futuresHarness {
	t.Helper()
	h := &futuresHarness{}
	h.harness = newHarness(t, &fakeStore{eligible: spotEligible})

	nowMs := int64(1_700_000_000_000)
	now := func() time.Time { return time.UnixMilli(nowMs) }
	logger := logging.New(logging.Options{Service: "test", Level: slog.LevelError, Writer: io.Discard})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.futuresCalls.Add(1)
		h.futuresPath.Store(r.URL.Path)
		// Futures prices differ from the spot stub's 100s, so a crossed cache shows.
		var out [][]any
		for i := 0; i < 2; i++ {
			closeTime := nowMs - int64(1-i)*hourMs - 1
			out = append(out, []any{closeTime - hourMs + 1, "84000.1", "84100", "83900", "84050.5", "12.5", closeTime,
				"0", 0, "0", "0", "0"})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)

	redisClient := testRedisNoFlush(t)
	futuresClient := binance.NewFuturesClient(binance.ClientOptions{
		BaseURL: server.URL,
		Budget: binance.NewBudget(redisClient, binance.BudgetOptions{
			KeyPrefix: binance.FuturesBudgetKeyPrefix, Logger: logger, Now: now,
		}),
		Logger: logger,
		Now:    now,
		Sleep:  func(context.Context, time.Duration) error { return nil },
	})
	marketdata.NewFuturesKlines(marketdata.FuturesKlinesOptions{
		Store: &fakeStore{eligible: futuresEligible},
		Cache: binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
			Redis: redisClient, Logger: logger, Now: now, KeyPrefix: binance.FuturesKlineCacheKeyPrefix,
		}),
		Client: futuresClient,
		Logger: logger,
	}).Register(httpx.V1(h.echo))
	return h
}

// testRedisNoFlush opens the test database without flushing it again: the spot harness
// already did, and owns the cleanup.
func testRedisNoFlush(t *testing.T) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: "localhost:56379", DB: 13})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestFuturesKlinesServesTheSpotShapeFromItsOwnCache(t *testing.T) {
	h := newFuturesHarness(t, map[string]bool{"BTCUSDT": true}, map[string]bool{"BTCUSDT": true})

	// Warm the spot cache first: the futures endpoint must not serve it.
	if rec := h.get("/v1/klines?symbol=BTCUSDT&timeframe=1h"); rec.Code != http.StatusOK {
		t.Fatalf("spot status = %d (%s)", rec.Code, rec.Body.String())
	}

	for i, wantCached := range []bool{false, true} {
		rec := h.get("/v1/futures/klines?symbol=BTCUSDT&timeframe=1h")
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d (%s)", i, rec.Code, rec.Body.String())
		}
		body := decode[marketdata.KlinesResponse](t, rec)
		if body.Symbol != "BTCUSDT" || body.Timeframe != "1h" || body.Cached != wantCached {
			t.Errorf("request %d = %+v, want cached=%v", i, body, wantCached)
		}
		if len(body.Candles) != 2 || body.Candles[1].Close != 84050.5 {
			t.Errorf("request %d candles = %+v, want the futures series", i, body.Candles)
		}

		// The wire shape is the spot one, key for key.
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &raw)
		for _, key := range []string{"symbol", "timeframe", "candles", "cached"} {
			if _, ok := raw[key]; !ok {
				t.Errorf("response lacks %q: %s", key, rec.Body.String())
			}
		}
	}
	if got := h.futuresCalls.Load(); got != 1 {
		t.Errorf("futures upstream calls = %d, want 1 (the second is a cache hit)", got)
	}
	if got, _ := h.futuresPath.Load().(string); got != "/fapi/v1/klines" {
		t.Errorf("futures upstream path = %q", got)
	}
	if got := h.stub.calls.Load(); got != 1 {
		t.Errorf("spot upstream calls = %d, want 1 (futures must not touch it)", got)
	}
}

func TestFuturesKlinesRefusesBeforeSpendingUpstream(t *testing.T) {
	h := newFuturesHarness(t, map[string]bool{"SPOTONLYUSDT": true}, map[string]bool{"BTCUSDT": true})

	tests := []struct {
		name   string
		target string
		status int
		code   string
	}{
		{"missing symbol", "/v1/futures/klines?timeframe=1h", http.StatusBadRequest, httpx.CodeBadRequest},
		{"malformed symbol", "/v1/futures/klines?symbol=BTC%20USDT&timeframe=1h", http.StatusBadRequest, httpx.CodeBadRequest},
		{"missing timeframe", "/v1/futures/klines?symbol=BTCUSDT", http.StatusBadRequest, httpx.CodeBadRequest},
		{"interval is not the parameter", "/v1/futures/klines?symbol=BTCUSDT&interval=1h", http.StatusBadRequest, httpx.CodeBadRequest},
		{"unsupported timeframe", "/v1/futures/klines?symbol=BTCUSDT&timeframe=3m", http.StatusBadRequest, httpx.CodeInvalidTimeframe},
		{"spot-only symbol", "/v1/futures/klines?symbol=SPOTONLYUSDT&timeframe=1h", http.StatusNotFound, httpx.CodeNotFound},
		{"unknown symbol", "/v1/futures/klines?symbol=NOPEUSDT&timeframe=1h", http.StatusNotFound, httpx.CodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := h.get(tt.target)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tt.status, rec.Body.String())
			}
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if body.Error.Code != tt.code {
				t.Errorf("code = %q, want %q", body.Error.Code, tt.code)
			}
		})
	}
	if got := h.futuresCalls.Load(); got != 0 {
		t.Errorf("futures upstream calls = %d, want none for refused requests", got)
	}
}
