// Command worker runs market-data ingestion, the scan loop, and alert evaluation.
//
// It is deliberately single-instance: it holds the Binance WebSocket connections and owns
// the shared request-weight budget, so a second instance would double upstream load
// against a per-IP limit. The API scales horizontally instead.
//
// At this stage the worker only establishes its dependencies and its shutdown path. The
// ingestion and scan loops arrive with their own tasks.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/musashi0x/trade-for-life/apps/api/internal/cache"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const serviceName = "worker"

var version = "dev"

func main() {
	if err := run(); err != nil {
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

	logger.Info("ready")

	<-ctx.Done()
	logger.Info("shutdown signal received")

	// Ingestion and scan loops will register their own shutdown here. Until then there is
	// nothing in flight to drain.
	logger.Info("stopped")
	return nil
}
