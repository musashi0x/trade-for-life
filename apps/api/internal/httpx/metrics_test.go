package httpx

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestAccessLogRecordsRouteTemplateMetrics(t *testing.T) {
	e := NewEcho(slog.New(slog.DiscardHandler))
	e.GET("/v1/things/:symbol", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })

	route := httpRequests.WithLabelValues(http.MethodGet, "/v1/things/:symbol", "204")
	unmatched := httpRequests.WithLabelValues(http.MethodGet, "unmatched", "404")
	beforeRoute, beforeUnmatched := testutil.ToFloat64(route), testutil.ToFloat64(unmatched)
	beforeSeries := testutil.CollectAndCount(httpRequests)

	for _, path := range []string{"/v1/things/BTCUSDT", "/v1/things/ETHUSDT", "/nope/ETHUSDT"} {
		e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	if got := testutil.ToFloat64(route) - beforeRoute; got != 2 {
		t.Errorf("route counter grew by %v, want 2", got)
	}
	if got := testutil.ToFloat64(unmatched) - beforeUnmatched; got != 1 {
		t.Errorf("unmatched counter grew by %v, want 1", got)
	}
	// A raw path as a label value would mean one series per symbol.
	if n := testutil.CollectAndCount(httpRequests); n != beforeSeries {
		t.Errorf("httpRequests went from %d to %d series; raw paths leaking into labels?", beforeSeries, n)
	}
}
