// Command migrate applies database migrations.
//
// It is a separate binary run as an explicit deployment step rather than something the API
// does at startup, so there is never more than one migrator regardless of how many API
// replicas are running.
//
// Usage:
//
//	migrate         apply every pending migration
//	migrate status  report which migrations have been applied
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

const serviceName = "migrate"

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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	command := "up"
	if len(os.Args) > 1 {
		command = os.Args[1]
	}

	switch command {
	case "up":
		logger.Info("applying migrations")
		if err := store.Migrate(ctx, cfg.DatabaseURL, logger); err != nil {
			return err
		}
		logger.Info("migrations applied")
		return nil
	case "status":
		return store.Status(ctx, cfg.DatabaseURL, logger)
	default:
		return fmt.Errorf("unknown command %q; use \"up\" or \"status\"", command)
	}
}
