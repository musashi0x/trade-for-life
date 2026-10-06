package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/labstack/echo/v4"
	redisclient "github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth/authtest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/health"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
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
