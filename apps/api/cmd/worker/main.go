// Command worker runs market-data ingestion, the scan loop, and alert evaluation.
//
// It is deliberately single-instance: it holds the Binance WebSocket connections and owns
// the shared request-weight budget, so a second instance would double upstream load against
// a per-IP limit. The API scales horizontally instead.
//
// The scan loop and alert evaluation arrive with their own tasks; today this runs ingestion.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/cache"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/ingest"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const serviceName = "worker"

// shutdownTimeout bounds how long ingestion gets to unwind once a signal arrives.
const shutdownTimeout = 20 * time.Second

var version = "dev"

// scanTimeframes are the timeframes evaluated for every eligible symbol.
//
// System-wide rather than per-account: results are computed once and each account's enabled
// set is applied as a filter over them, so two users with different timeframes still share
// one computation.
var scanTimeframes = []indicators.Timeframe{
	indicators.TF5m, indicators.TF15m, indicators.TF1h, indicators.TF4h, indicators.TF1d,
}

// minQuoteVolume24h keeps essentially the whole tradable market while dropping dust.
const minQuoteVolume24h = 100_000

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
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

	budget := binance.NewBudget(redis.Client, binance.BudgetOptions{Logger: logger})
	klineCache := binance.NewKlineCache(redis.Client, logger, time.Now)

	client := binance.NewClient(binance.ClientOptions{
		Budget: budget,
		Logger: logger,
	})

	service := ingest.New(ingest.Options{
		Client:            client,
		Cache:             klineCache,
		Budget:            budget,
		Store:             store.NewIngestStore(db),
		Logger:            logger,
		ScanTimeframes:    scanTimeframes,
		MinQuoteVolume24h: minQuoteVolume24h,
		OnCandleClose: func(event binance.CandleCloseEvent) {
			// The scan loop subscribes here once it exists. Logged at debug because a few
			// thousand streams produce a close every few seconds, and one line each at
			// info would bury everything else.
			logger.Debug("candle closed",
				slog.String("symbol", event.Symbol),
				slog.String("timeframe", string(event.Timeframe)),
				slog.Int64("candle_open_time", event.Candle.OpenTime),
			)
		},
	})

	logger.Info("ready",
		slog.Int("scan_timeframes", len(scanTimeframes)),
		slog.Int("stream_capacity", service.Stream().Capacity()),
	)

	// Ingestion runs until the signal context is cancelled. The channel is closed by the
	// goroutine when Run returns, so the shutdown path below can wait on it exactly once
	// whether ingestion stopped on its own or because of the signal.
	done := make(chan error, 1)
	go func() {
		done <- service.Run(ctx)
		close(done)
	}()

	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("ingestion: %w", err)
		}
		logger.Info("stopped")
		return nil

	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	// Ingestion unwinds with the context; this bounds how long that may take before the
	// process exits anyway.
	select {
	case <-done:
	case <-time.After(shutdownTimeout):
		logger.Warn("ingestion did not stop within the shutdown timeout",
			slog.Int64("timeout_ms", shutdownTimeout.Milliseconds()))
	}

	logger.Info("stopped")
	return nil
}
