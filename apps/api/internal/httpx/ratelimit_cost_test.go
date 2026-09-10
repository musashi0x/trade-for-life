package httpx

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

func TestAllowNConsumesTheWholeCost(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 10, func() time.Time { return now })

	if allowed, _ := limiter.AllowN("203.0.113.1", 4); !allowed {
		t.Fatal("a cost of 4 was rejected from a full bucket of 10")
	}
	if allowed, _ := limiter.AllowN("203.0.113.1", 6); !allowed {
		t.Fatal("a cost of 6 was rejected with 6 tokens left")
	}
	if allowed, _ := limiter.AllowN("203.0.113.1", 1); allowed {
		t.Error("a request was allowed from an empty bucket")
	}
}

// A request the caller cannot afford must cost nothing, or a rejected batch would drain
// the allowance its retry needs.
func TestAllowNRejectionConsumesNothing(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 5, func() time.Time { return now })

	limiter.AllowN("203.0.113.1", 4)

	allowed, retryAfter := limiter.AllowN("203.0.113.1", 3)
	if allowed {
		t.Fatal("a cost of 3 was allowed with 1 token left")
	}
	if retryAfter <= 0 {
		t.Errorf("retryAfter = %s, want a positive wait", retryAfter)
	}
	if allowed, _ := limiter.AllowN("203.0.113.1", 1); !allowed {
		t.Error("the rejected request consumed the token that was left")
	}
}

// A cost larger than the bucket could never be paid; clamping keeps it servable.
func TestAllowNClampsTheCostToTheBurst(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 3, func() time.Time { return now })

	if allowed, _ := limiter.AllowN("203.0.113.1", 50); !allowed {
		t.Error("a cost above the burst was rejected from a full bucket")
	}
}

func TestRateLimitByAddressCostChargesTheRequestCost(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newRateLimiter(60, 10, func() time.Time { return now })

	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelError, Writer: io.Discard,
	})
	e := NewEcho(logger)
	e.GET("/v1/klines/batch",
		func(c echo.Context) error { return c.NoContent(http.StatusOK) },
		RateLimitByAddressCost(limiter, func(echo.Context) int { return 5 }))

	serve := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/klines/batch", nil))
		return recorder
	}

	for i := 0; i < 2; i++ {
		if recorder := serve(); recorder.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200 inside a burst of 10 at cost 5",
				i+1, recorder.Code)
		}
	}
	recorder := serve()
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("third request status = %d, want 429", recorder.Code)
	}
	if recorder.Header().Get("Retry-After") == "" {
		t.Error("the rejection carried no Retry-After header")
	}
}
