// Package health implements the liveness and readiness probes.
//
// The two answer different questions and must not be conflated. Liveness asks "is this
// process able to serve HTTP" — if it fails, the platform should restart the container.
// Readiness asks "can this process do useful work right now" — if it fails, the platform
// should stop routing traffic here, but restarting would not help.
//
// Reporting a dependency outage as a liveness failure produces a restart loop that fixes
// nothing and destroys in-flight work, which is why liveness deliberately checks nothing.
package health

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
)

// checkTimeout bounds a single dependency probe. Without it a hung dependency makes the
// readiness endpoint hang too, and the platform cannot tell "not ready" from "not
// responding".
const checkTimeout = 2 * time.Second

// Check is one named dependency probe.
type Check struct {
	Name  string
	Probe func(ctx context.Context) error
}

// Checker runs the registered dependency probes.
type Checker struct {
	service string
	version string
	checks  []Check
}

// New builds a Checker for the named service.
func New(service, version string, checks ...Check) *Checker {
	return &Checker{service: service, version: version, checks: checks}
}

type dependencyStatus struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type readinessResponse struct {
	Status       string                      `json:"status"`
	Service      string                      `json:"service"`
	Version      string                      `json:"version,omitempty"`
	Dependencies map[string]dependencyStatus `json:"dependencies"`
}

// Live reports that the process can serve HTTP. It intentionally consults nothing.
func (c *Checker) Live(ctx echo.Context) error {
	return ctx.JSON(http.StatusOK, map[string]string{
		"status":  "ok",
		"service": c.service,
	})
}

// Ready runs every dependency probe and fails with 503 when any is unreachable, naming
// which one so an operator does not have to guess.
func (c *Checker) Ready(ectx echo.Context) error {
	ctx, cancel := context.WithTimeout(ectx.Request().Context(), checkTimeout)
	defer cancel()

	results := make(map[string]dependencyStatus, len(c.checks))
	var mu sync.Mutex
	var wg sync.WaitGroup

	// Probes run concurrently so total latency is the slowest dependency, not their sum.
	for _, check := range c.checks {
		wg.Add(1)
		go func(check Check) {
			defer wg.Done()
			status := dependencyStatus{Status: "ok"}
			if err := check.Probe(ctx); err != nil {
				// The error text may name a host but never a credential: connection
				// strings are redacted before they reach any error the drivers surface.
				status = dependencyStatus{Status: "unavailable", Error: err.Error()}
			}
			mu.Lock()
			results[check.Name] = status
			mu.Unlock()
		}(check)
	}
	wg.Wait()

	code := http.StatusOK
	overall := "ok"
	var failed []string
	for name, status := range results {
		if status.Status != "ok" {
			code = http.StatusServiceUnavailable
			overall = "unavailable"
			failed = append(failed, name)
		}
	}

	if code != http.StatusOK {
		slog.Default().Warn("readiness probe failed", slog.Any("dependencies", failed))
	}

	return ectx.JSON(code, readinessResponse{
		Status:       overall,
		Service:      c.service,
		Version:      c.version,
		Dependencies: results,
	})
}

// Register mounts both probes. They sit outside the versioned API because platform probes
// are not part of the client contract and must not move when the API version does.
func (c *Checker) Register(e *echo.Echo) {
	e.GET("/livez", c.Live)
	e.GET("/readyz", c.Ready)
}
