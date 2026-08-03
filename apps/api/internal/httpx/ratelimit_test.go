package httpx

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// newLimitedEcho wires the limiter into the same stack production uses, so the test asserts
// on what a caller actually receives rather than on the limiter in isolation.
func newLimitedEcho(limiter *RateLimiter, handler echo.HandlerFunc) *echo.Echo {
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	e := NewEcho(logger)
	e.GET("/v1/klines", handler, RateLimitByAddress(limiter))
	return e
}

func TestRateLimiterAllowsUpToTheBurstThenRejects(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 3, func() time.Time { return now })

	for i := 0; i < 3; i++ {
		if allowed, _ := limiter.Allow("203.0.113.1"); !allowed {
			t.Fatalf("request %d rejected inside the burst of 3", i+1)
		}
	}

	allowed, retryAfter := limiter.Allow("203.0.113.1")
	if allowed {
		t.Fatal("the fourth request was allowed past a burst of 3")
	}
	if retryAfter <= 0 {
		t.Errorf("retryAfter = %s, want a positive wait", retryAfter)
	}
}

// The limit is per address: one caller exhausting its bucket must not affect anyone else.
func TestRateLimiterIsolatesAddresses(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 2, func() time.Time { return now })

	for i := 0; i < 2; i++ {
		limiter.Allow("203.0.113.1")
	}
	if allowed, _ := limiter.Allow("203.0.113.1"); allowed {
		t.Fatal("the flooding address was not limited")
	}

	if allowed, _ := limiter.Allow("203.0.113.2"); !allowed {
		t.Error("a second address was rejected because of the first address's flood")
	}
}

func TestRateLimiterRefillsOverTime(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	// 60/minute is one token per second.
	limiter := newRateLimiter(60, 1, func() time.Time { return now })

	limiter.Allow("203.0.113.1")
	if allowed, _ := limiter.Allow("203.0.113.1"); allowed {
		t.Fatal("the bucket did not empty")
	}

	now = now.Add(2 * time.Second)
	if allowed, _ := limiter.Allow("203.0.113.1"); !allowed {
		t.Error("the bucket did not refill after two seconds at one token per second")
	}
}

// The requirement is that the rejection tells the client when to come back, in the header
// and not only in the body.
func TestRateLimitedResponseCarriesRetryAfterAndTheEnvelope(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 1, func() time.Time { return now })
	server := newLimitedEcho(limiter, func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	})

	for i := 0; i < 2; i++ {
		request := httptest.NewRequest(http.MethodGet, "/v1/klines", nil)
		request.RemoteAddr = "203.0.113.1:12345"
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, request)

		if i == 0 {
			if recorder.Code != http.StatusOK {
				t.Fatalf("first request status = %d, want 200", recorder.Code)
			}
			continue
		}

		if recorder.Code != http.StatusTooManyRequests {
			t.Fatalf("second request status = %d, want 429", recorder.Code)
		}
		if recorder.Header().Get("Retry-After") == "" {
			t.Error("the rejection carried no Retry-After header")
		}

		var body ErrorResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode error envelope: %v", err)
		}
		if body.Error.Code != CodeRateLimited {
			t.Errorf("error code = %q, want %q", body.Error.Code, CodeRateLimited)
		}
		if body.Error.Details["retry_after_seconds"] == nil {
			t.Error("the envelope did not name the retry delay")
		}
	}
}

// The rejected request must not reach the handler: doing the work and then refusing to
// return it would spend the very upstream budget the limit protects.
func TestRateLimitedRequestDoesNotReachTheHandler(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 1, func() time.Time { return now })

	handled := 0
	e := newLimitedEcho(limiter, func(c echo.Context) error {
		handled++
		return c.NoContent(http.StatusOK)
	})

	for i := 0; i < 3; i++ {
		request := httptest.NewRequest(http.MethodGet, "/v1/klines", nil)
		request.RemoteAddr = "203.0.113.1:12345"
		e.ServeHTTP(httptest.NewRecorder(), request)
	}

	if handled != 1 {
		t.Errorf("handler ran %d times, want 1 — the rejected requests did work", handled)
	}
}

// The authenticated limit is keyed by the verified account, so one account spread across
// many addresses is still limited and an office behind one NAT is not limited as one caller.
func TestRateLimitByKeyIsolatesAccountsRegardlessOfAddress(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 1, func() time.Time { return now })

	account := "account"
	e := NewEcho(logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	}))
	e.GET("/v1/watchlist", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	}, RateLimitByKey(limiter, func(echo.Context) string { return account }))

	call := func(remoteAddr string) int {
		request := httptest.NewRequest(http.MethodGet, "/v1/watchlist", nil)
		request.RemoteAddr = remoteAddr
		recorder := httptest.NewRecorder()
		e.ServeHTTP(recorder, request)
		return recorder.Code
	}

	if code := call("203.0.113.1:1000"); code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", code)
	}
	// Same account, different address: still the same bucket.
	if code := call("198.51.100.9:2000"); code != http.StatusTooManyRequests {
		t.Errorf("second request from another address status = %d, want 429", code)
	}

	// A different account from the very address that was just rejected is unaffected.
	account = "other-account"
	if code := call("198.51.100.9:2000"); code != http.StatusOK {
		t.Errorf("a second account was limited by the first account's usage (status %d)", code)
	}
}

func TestRateLimiterBoundsItsKeySpace(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 1, func() time.Time { return now })

	for i := 0; i < maxTrackedAddresses*2; i++ {
		limiter.Allow(string(rune(i)) + ".address")
	}

	limiter.mu.Lock()
	tracked := len(limiter.buckets)
	limiter.mu.Unlock()

	if tracked > maxTrackedAddresses {
		t.Errorf("tracking %d addresses, want at most %d", tracked, maxTrackedAddresses)
	}
}
