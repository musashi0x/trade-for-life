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
	"sort"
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

// Degradation is a named subsystem that reports whether it is currently running in a
// reduced mode.
//
// It is deliberately separate from Check: a degradation is a component that is still
// serving, just less well — the kline cache missing every read, or the weight budget
// running on its per-process fallback. Failing readiness on one would take a serving
// process out of rotation for a condition it was designed to absorb, so these are reported
// and not fatal.
type Degradation struct {
	Name     string
	Degraded func() bool

	// DegradedContext is the form for a subsystem whose state lives in another process —
	// the worker's price feed, observed through Redis — and so needs I/O to answer. It runs
	// under the probe's deadline, so a hung dependency cannot hang readiness. A
	// degradation sets one of the two; when both are set either reporting true counts.
	DegradedContext func(ctx context.Context) bool
}

// Checker runs the registered dependency probes.
type Checker struct {
	service      string
	version      string
	checks       []Check
	degradations []Degradation
}

// New builds a Checker for the named service.
func New(service, version string, checks ...Check) *Checker {
	return &Checker{service: service, version: version, checks: checks}
}

// WithDegradations registers the subsystems whose reduced modes appear on the readiness
// response. It returns the Checker so it can be chained onto New.
func (c *Checker) WithDegradations(degradations ...Degradation) *Checker {
	c.degradations = append(c.degradations, degradations...)
	return c
}

// Degraded names the subsystems currently running in a reduced mode, sorted so the value is
// stable between calls.
func (c *Checker) Degraded(ctx context.Context) []string {
	var names []string
	for _, degradation := range c.degradations {
		if degradation.isDegraded(ctx) {
			names = append(names, degradation.Name)
		}
	}
	sort.Strings(names)
	return names
}

func (d Degradation) isDegraded(ctx context.Context) bool {
	if d.Degraded != nil && d.Degraded() {
		return true
	}
	return d.DegradedContext != nil && d.DegradedContext(ctx)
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
	// Degraded names subsystems serving in a reduced mode. Its presence does not change
	// the status code — a degraded process is still ready.
	Degraded []string `json:"degraded,omitempty"`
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

	degraded := c.Degraded(ctx)
	if code == http.StatusOK && len(degraded) > 0 {
		// Still serving, but not at full capability. Reported in the body rather than as a
		// failure so the platform keeps routing traffic here while an operator can still
		// see the reduced mode.
		overall = "degraded"
	}

	if code != http.StatusOK {
		slog.Default().Warn("readiness probe failed", slog.Any("dependencies", failed))
	}

	return ectx.JSON(code, readinessResponse{
		Status:       overall,
		Service:      c.service,
		Version:      c.version,
		Dependencies: results,
		Degraded:     degraded,
	})
}

// Register mounts both probes. They sit outside the versioned API because platform probes
// are not part of the client contract and must not move when the API version does.
func (c *Checker) Register(e *echo.Echo) {
	e.GET("/livez", c.Live)
	e.GET("/readyz", c.Ready)
}
