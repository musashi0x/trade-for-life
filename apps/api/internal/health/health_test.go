package health_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/health"
)

func probe(t *testing.T, checker *health.Checker, path string) (int, map[string]any) {
	t.Helper()
	e := echo.New()
	checker.Register(e)

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))

	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s response: %v (%s)", path, err, recorder.Body.String())
	}
	return recorder.Code, body
}

func TestReadinessNamesAnUnreachableDependency(t *testing.T) {
	checker := health.New("api", "test",
		health.Check{Name: "postgres", Probe: func(context.Context) error { return nil }},
		health.Check{Name: "redis", Probe: func(context.Context) error {
			return fmt.Errorf("redis at redis://[redacted]@host:6379 unreachable")
		}},
	)

	code, body := probe(t, checker, "/readyz")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", code)
	}

	dependencies, _ := body["dependencies"].(map[string]any)
	redisStatus, _ := dependencies["redis"].(map[string]any)
	if redisStatus["status"] != "unavailable" {
		t.Errorf("redis status = %v, want unavailable", redisStatus["status"])
	}
}

// A degraded subsystem is still serving. Failing readiness on one would pull a working
// process out of rotation for a condition it was built to absorb.
func TestReadinessReportsDegradationWithoutFailing(t *testing.T) {
	checker := health.New("api", "test",
		health.Check{Name: "postgres", Probe: func(context.Context) error { return nil }},
	).WithDegradations(
		health.Degradation{Name: "kline_cache", Degraded: func() bool { return true }},
		health.Degradation{Name: "weight_budget", Degraded: func() bool { return false }},
	)

	code, body := probe(t, checker, "/readyz")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 — a degraded process is still ready", code)
	}
	if body["status"] != "degraded" {
		t.Errorf("status = %v, want degraded", body["status"])
	}

	degraded, _ := body["degraded"].([]any)
	if len(degraded) != 1 || degraded[0] != "kline_cache" {
		t.Errorf("degraded = %v, want [kline_cache]", degraded)
	}
}

// A degradation observed through another process gets the probe's context, so it can do
// its read under the probe's deadline, and it is reported the same way as an in-memory one.
func TestReadinessReportsAContextDegradation(t *testing.T) {
	var sawDeadline bool
	checker := health.New("api", "test",
		health.Check{Name: "redis", Probe: func(context.Context) error { return nil }},
	).WithDegradations(
		health.Degradation{Name: "price_feed", DegradedContext: func(ctx context.Context) bool {
			_, sawDeadline = ctx.Deadline()
			return true
		}},
		health.Degradation{Name: "kline_cache", Degraded: func() bool { return false }},
	)

	code, body := probe(t, checker, "/readyz")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 — a stale price feed does not fail readiness", code)
	}
	if body["status"] != "degraded" {
		t.Errorf("status = %v, want degraded", body["status"])
	}
	degraded, _ := body["degraded"].([]any)
	if len(degraded) != 1 || degraded[0] != "price_feed" {
		t.Errorf("degraded = %v, want [price_feed]", degraded)
	}
	if !sawDeadline {
		t.Error("the degradation probe ran without the readiness deadline")
	}
}

func TestReadinessOmitsDegradedWhenEverythingIsHealthy(t *testing.T) {
	checker := health.New("api", "test",
		health.Check{Name: "postgres", Probe: func(context.Context) error { return nil }},
	).WithDegradations(
		health.Degradation{Name: "kline_cache", Degraded: func() bool { return false }},
	)

	code, body := probe(t, checker, "/readyz")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if body["status"] != "ok" {
		t.Errorf("status = %v, want ok", body["status"])
	}
	if _, present := body["degraded"]; present {
		t.Errorf("the readiness body carried a degraded field with nothing degraded: %v", body)
	}
}

// Liveness must not consult dependencies: reporting an outage there produces a restart loop
// that fixes nothing.
func TestLivenessIgnoresDependencies(t *testing.T) {
	checker := health.New("api", "test",
		health.Check{Name: "postgres", Probe: func(context.Context) error {
			return fmt.Errorf("unreachable")
		}},
	).WithDegradations(
		health.Degradation{Name: "kline_cache", Degraded: func() bool { return true }},
	)

	code, body := probe(t, checker, "/livez")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if body["status"] != "ok" {
		t.Errorf("status = %v, want ok", body["status"])
	}
}
