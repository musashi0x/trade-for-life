package httpx_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
)

// A client that disconnects mid-request is not a server failure. In production every
// browser reload during a slow batch produced an error-level line and a logged 500.
func TestClientDisconnectIsNotLoggedAsAFailure(t *testing.T) {
	e, logs := newServer(t)
	httpx.V1(e).GET("/slow", func(c echo.Context) error {
		// Wrapped, as it arrives from a handler that was waiting on an upstream call.
		return fmt.Errorf("fetch series: %w", c.Request().Context().Err())
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/slow", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	rec := do(e, req.WithContext(ctx))

	if rec.Code != httpx.StatusClientClosedRequest {
		t.Errorf("status = %d, want %d", rec.Code, httpx.StatusClientClosedRequest)
	}
	lines := strings.ToLower(logs.String())
	if strings.Contains(lines, `"level":"error"`) {
		t.Errorf("a client disconnect was logged at error level:\n%s", logs.String())
	}
	if !strings.Contains(lines, `"status":499`) {
		t.Errorf("access log does not record 499:\n%s", logs.String())
	}
}

// The request's own context still being live means the cancellation came from inside the
// server, which is a bug a human should see.
func TestInternalCancellationIsStillAFailure(t *testing.T) {
	e, _ := newServer(t)
	httpx.V1(e).GET("/broken", func(echo.Context) error {
		return fmt.Errorf("worker stopped: %w", context.Canceled)
	})

	rec := do(e, httptest.NewRequest(http.MethodGet, "/v1/broken", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}
