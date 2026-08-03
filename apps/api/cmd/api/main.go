// Command api serves the HTTP API.
//
// It is stateless and scales horizontally. The market-data ingestion and scan loop live in
// cmd/worker, which is deliberately single-instance — see the design notes in
// openspec/changes/backend-platform-foundation/design.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/cache"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/health"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const serviceName = "api"

// shutdownTimeout bounds how long in-flight requests get to finish once a signal arrives.
const shutdownTimeout = 20 * time.Second

// version is stamped at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(); err != nil {
		// Configuration and startup failures happen before the logger exists, or because
		// the logger's dependencies are what failed, so this goes to stderr plainly.
		fmt.Fprintf(os.Stderr, "%s: %v\n", serviceName, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(serviceName)
	if err != nil {
		return err
	}

	logger := logging.New(logging.Options{Service: cfg.Service, Level: cfg.LogLevel})
	slog.SetDefault(logger)

	logger.Info("starting", slog.String("version", version), slog.Any("config", cfg))

	// Signals cancel the root context, which unwinds every dependency in reverse order.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	redis, err := cache.Open(ctx, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() {
		if err := redis.Close(); err != nil {
			logger.Warn("closing redis", slog.String("error", err.Error()))
		}
	}()

	e := httpx.NewEcho(logger)

	checker := health.New(cfg.Service, version,
		health.Check{Name: "postgres", Probe: db.Ping},
		health.Check{Name: "redis", Probe: redis.Ping},
	)
	checker.Register(e)

	v1 := httpx.V1(e)
	v1.GET("", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{
			"service": cfg.Service,
			"version": version,
			"api":     httpx.APIVersion,
		})
	})

	server := &http.Server{
		Addr:    fmt.Sprintf(":%d", cfg.Port),
		Handler: e,
		// Bounded timeouts keep a slow or stalled client from holding a connection open
		// indefinitely. ReadHeaderTimeout in particular is the Slowloris guard.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errs := make(chan error, 1)
	go func() {
		logger.Info("listening", slog.Int("port", cfg.Port))
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()

	select {
	case err := <-errs:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	// Stop accepting new connections, then give in-flight requests a bounded grace period.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	logger.Info("stopped")
	return nil
}
