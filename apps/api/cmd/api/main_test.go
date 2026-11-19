package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/labstack/echo/v4"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth/authtest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/health"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// The unauthenticated path must still throttle, otherwise the limiter the rest of the
// stack relies on has been silently turned off for the case that motivates it.
func TestRateLimitByAddressExceptAccountStillThrottlesAnonymous(t *testing.T) {
	e, g := newGroup(t, "")

	// Burst of 1, so the second request is the first rejection.
	g.GET("/klines", okHandler,
		rateLimitByAddressExceptAccount(httpx.NewRateLimiter(60, 1)))

	rec := doRequest(e, "203.0.113.1")
	if rec.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", rec.Code)
	}

	rec = doRequest(e, "203.0.113.1")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second anonymous request status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("a 429 carried no Retry-After")
	}
}

// A verified account is skipped: their per-account limit is the right ceiling, and a
// per-address limit on top would penalise a user for opening another tab or sharing a NAT
// with a neighbour.
func TestRateLimitByAddressExceptAccountSkipsVerifiedCaller(t *testing.T) {
	e, g := newGroup(t, "user_verified")

	// Burst of 1 deliberately: with the limiter active this would reject on request 2.
	g.GET("/klines", okHandler,
		rateLimitByAddressExceptAccount(httpx.NewRateLimiter(60, 1)))

	for i := 0; i < 5; i++ {
		rec := doRequest(e, "203.0.113.7")
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200 (verified caller was throttled)", i+1, rec.Code)
		}
	}
}

// Two verified callers from the same address must both be free of the address limit: a
// residential NAT serving two signed-in users is one address, and only the per-account
// limit should see their traffic.
func TestRateLimitByAddressExceptAccountSkipsEveryVerifiedCallerBehindOneNAT(t *testing.T) {
	eA, gA := newGroup(t, "user_a")
	gA.GET("/klines", okHandler,
		rateLimitByAddressExceptAccount(httpx.NewRateLimiter(60, 1)))

	for i := 0; i < 3; i++ {
		if rec := doRequest(eA, "198.51.100.1"); rec.Code != http.StatusOK {
			t.Fatalf("user_a request %d status = %d, want 200", i+1, rec.Code)
		}
	}

	// A second signed-in user from the same address: the address bucket is now empty, but
	// the skip runs on the verified-owner check, not on the bucket, so this still passes.
	eB, gB := newGroup(t, "user_b")
	gB.GET("/klines", okHandler,
		rateLimitByAddressExceptAccount(httpx.NewRateLimiter(60, 1)))

	if rec := doRequest(eB, "198.51.100.1"); rec.Code != http.StatusOK {
		t.Errorf("user_b from the same address status = %d, want 200", rec.Code)
	}
}

// newGroup returns the v1 group so the test registers routes through it. Registering on
// the root echo would skip the owner middleware mounted on the group, which is the only
// thing that puts a verified account on the request context. The returned echo is the
// server the test should serve against, since echo.Group has no public accessor for it.
func newGroup(t *testing.T, owner string) (*echo.Echo, *echo.Group) {
	t.Helper()
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	e := httpx.NewEcho(logger)
	group := httpx.V1(e)
	if owner != "" {
		group.Use(authtest.OwnerMiddleware(owner))
	}
	return e, group
}

func doRequest(e *echo.Echo, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/v1/klines", nil)
	req.RemoteAddr = remoteAddr + ":12345"
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func okHandler(c echo.Context) error { return c.NoContent(http.StatusOK) }

// A stale price feed is reported on readiness without failing it: the replica keeps serving
// everything that does not need a live price.
func TestReadinessReportsAStalePriceFeedWithoutFailing(t *testing.T) {
	now := time.UnixMilli(1_700_000_100_000)
	staleAfter := 10 * time.Second

	tests := []struct {
		name         string
		lastEventMs  string // "" leaves the timestamp unset
		wantStatus   string
		wantDegraded bool
	}{
		{name: "stale timestamp", lastEventMs: "1700000060000", wantStatus: "degraded", wantDegraded: true},
		{name: "no timestamp yet", lastEventMs: "", wantStatus: "degraded", wantDegraded: true},
		{name: "fresh timestamp", lastEventMs: "1700000099000", wantStatus: "ok", wantDegraded: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			client := redisclient.NewClient(&redisclient.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			if tt.lastEventMs != "" {
				if err := mr.Set(prices.LastKey, tt.lastEventMs); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}

			checker := health.New("api", "test",
				health.Check{Name: "redis", Probe: func(context.Context) error { return nil }},
			).WithDegradations(priceFeedDegradation(
				prices.NewStore(client, func() time.Time { return now }), staleAfter))

			e := echo.New()
			checker.Register(e)
			recorder := httptest.NewRecorder()
			e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 — the price feed must not fail readiness", recorder.Code)
			}
			var body struct {
				Status   string   `json:"status"`
				Degraded []string `json:"degraded"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", body.Status, tt.wantStatus)
			}
			gotDegraded := len(body.Degraded) == 1 && body.Degraded[0] == prices.DegradationPriceFeed
			if gotDegraded != tt.wantDegraded {
				t.Errorf("degraded = %v, want price_feed listed: %v", body.Degraded, tt.wantDegraded)
			}
		})
	}
}

// paperStub serves GET /v1/paper/account with an empty account. The embedded interface is
// nil on purpose: any other store method a request reached would panic, which is the signal
// that the route set changed.
type paperStub struct{ paperapi.Store }

func (paperStub) EnsureAccount(context.Context, string, decimal.Decimal) (store.PaperAccount, error) {
	return store.PaperAccount{}, nil
}

func (paperStub) AccountState(context.Context, string) (store.PaperAccountState, error) {
	return store.PaperAccountState{
		Account:  store.PaperAccount{Epoch: 1, StartingBalance: decimal.NewFromInt(10000)},
		Balances: papertrade.Balances{"USDT": {Free: decimal.NewFromInt(10000)}},
	}, nil
}

type noPrices struct{ paperapi.Prices }

func (noPrices) GetMany(context.Context, []string) (map[string]prices.Sample, error) {
	return nil, nil
}

// With the flag off the routes must not exist: a signed-in caller gets Echo's 404, rendered in
// the standard error envelope, and no paper dependency is ever constructed.
func TestPaperRoutesAreAbsentWhenDisabled(t *testing.T) {
	e, g := newGroup(t, "user_paper")

	built := false
	mounted := mountPaperTrading(g, false, func() *paperapi.Handlers {
		built = true
		return nil
	})
	if mounted != nil || built {
		t.Fatalf("mounted = %v, built = %v, want neither with the flag off", mounted != nil, built)
	}

	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/v1/paper/account"},
		{http.MethodPost, "/v1/paper/orders"},
		{http.MethodDelete, "/v1/paper/orders/11111111-1111-1111-1111-111111111111"},
		{http.MethodGet, "/v1/paper/equity"},
	} {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(route.method, route.path, nil))

		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s status = %d, want 404", route.method, route.path, rec.Code)
		}
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s %s body is not the error envelope: %v\n%s", route.method, route.path, err, rec.Body.String())
		}
		if body.Error.Code != httpx.CodeNotFound || body.Error.Message == "" {
			t.Errorf("%s %s envelope = %+v, want code %q and a message", route.method, route.path, body.Error, httpx.CodeNotFound)
		}
	}
}

// The counterpart: with the flag on the same request reaches the handler.
func TestPaperRoutesAreMountedWhenEnabled(t *testing.T) {
	e, g := newGroup(t, "user_paper")

	mounted := mountPaperTrading(g, true, func() *paperapi.Handlers {
		return paperapi.New(paperapi.Options{
			Store:  paperStub{},
			Prices: noPrices{},
			Config: paperapi.Config{StartingBalance: decimal.NewFromInt(10000), PriceStaleAfter: 10 * time.Second},
		})
	})
	if mounted == nil {
		t.Fatal("mountPaperTrading reported not mounted with the flag on")
	}

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/paper/account", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Simulated bool   `json:"simulated"`
		Equity    string `json:"equity"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Simulated || body.Equity != "10000" {
		t.Errorf("body = %+v, want simulated true and equity 10000", body)
	}
}

// The focus stream's heartbeat appears on readiness as market_stream without failing it.
func TestReadinessReportsAStaleMarketStreamWithoutFailing(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redisclient.NewClient(&redisclient.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	checker := health.New("api", "test",
		health.Check{Name: "redis", Probe: func(context.Context) error { return nil }},
	).WithDegradations(marketStreamDegradation(client, marketstream.SpotKeys))
	e := echo.New()
	checker.Register(e)

	ready := func() (int, []string) {
		recorder := httptest.NewRecorder()
		e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		var body struct {
			Degraded []string `json:"degraded"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body.Degraded
	}

	code, degraded := ready()
	if code != http.StatusOK || len(degraded) != 1 || degraded[0] != marketstream.DegradationName {
		t.Errorf("no heartbeat: status %d, degraded %v; want 200 with market_stream", code, degraded)
	}

	_ = mr.Set(marketstream.LastKey, strconv.FormatInt(time.Now().UnixMilli(), 10))
	if code, degraded := ready(); code != http.StatusOK || len(degraded) != 0 {
		t.Errorf("fresh heartbeat: status %d, degraded %v; want 200 and nothing degraded", code, degraded)
	}
}

// With MARKET_STREAM_ENABLED off the stream route does not exist and nothing is built; on,
// the same request reaches the handler, which rejects the missing parameters itself.
func TestMarketStreamRouteFollowsItsFlag(t *testing.T) {
	e, g := newGroup(t, "user_market")
	built := false
	if handler := mountMarketStream(g, false, func() *marketstream.Handler {
		built = true
		return nil
	}); handler != nil || built {
		t.Fatalf("handler = %v, built = %v, want neither with the flag off", handler, built)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/market/stream?symbol=BTCUSDT&interval=1h", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("flag off: status = %d, want 404", rec.Code)
	}

	e, g = newGroup(t, "user_market")
	mr := miniredis.RunT(t)
	client := redisclient.NewClient(&redisclient.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	handler := mountMarketStream(g, true, func() *marketstream.Handler {
		return marketstream.NewHandler(marketstream.HandlerOptions{
			Hub:    marketstream.NewHub(marketstream.HubOptions{Redis: client}),
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
	})
	if handler == nil {
		t.Fatal("mountMarketStream returned no handler with the flag on")
	}
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/market/stream", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("flag on: status = %d, want the handler's 400 for a missing symbol", rec.Code)
	}
}

// Each market's heartbeat decides only its own degradation: a busy spot stream must not hide
// a dead futures one, and the reverse.
func TestReadinessReportsEachMarketStreamOnItsOwnHeartbeat(t *testing.T) {
	tests := []struct {
		name         string
		freshKeys    []marketstream.Keys
		wantDegraded []string
	}{
		{"both silent", nil, []string{"futures_market_stream", "market_stream"}},
		{"spot fresh", []marketstream.Keys{marketstream.SpotKeys}, []string{"futures_market_stream"}},
		{"futures fresh", []marketstream.Keys{marketstream.FuturesKeys}, []string{"market_stream"}},
		{"both fresh", []marketstream.Keys{marketstream.SpotKeys, marketstream.FuturesKeys}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			client := redisclient.NewClient(&redisclient.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			for _, keys := range tt.freshKeys {
				_ = mr.Set(keys.LastKey, strconv.FormatInt(time.Now().UnixMilli(), 10))
			}

			checker := health.New("api", "test",
				health.Check{Name: "redis", Probe: func(context.Context) error { return nil }},
			).WithDegradations(
				marketStreamDegradation(client, marketstream.SpotKeys),
				marketStreamDegradation(client, marketstream.FuturesKeys),
			)
			e := echo.New()
			checker.Register(e)
			recorder := httptest.NewRecorder()
			e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			var body struct {
				Degraded []string `json:"degraded"`
			}
			_ = json.Unmarshal(recorder.Body.Bytes(), &body)
			if recorder.Code != http.StatusOK {
				t.Errorf("status = %d, want 200: a stale stream is a degradation", recorder.Code)
			}
			if strings.Join(body.Degraded, ",") != strings.Join(tt.wantDegraded, ",") {
				t.Errorf("degraded = %v, want %v", body.Degraded, tt.wantDegraded)
			}
		})
	}
}
