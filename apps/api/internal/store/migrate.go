package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/musashi0x/trade-for-life/apps/api/migrations"
)

// Migrate applies every pending migration.
//
// This runs as its own command rather than at API startup. API replicas scale
// horizontally, and several of them racing to migrate the same database on deploy is a
// failure mode worth not having at all: making migration an explicit, single step means
// there is never more than one migrator.
func Migrate(ctx context.Context, databaseURL string, logger *slog.Logger) error {
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(gooseLogger{logger: logger})

	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}

	db, err := Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	// goose needs a database/sql handle; stdlib adapts the pgx pool without a second
	// connection pool.
	sqlDB := stdlib.OpenDBFromPool(db.Pool)
	defer func() { _ = sqlDB.Close() }()

	if err := goose.UpContext(ctx, sqlDB, migrations.Dir); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// Status reports which migrations have been applied.
func Status(ctx context.Context, databaseURL string, logger *slog.Logger) error {
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(gooseLogger{logger: logger})

	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("set goose dialect: %w", err)
	}

	db, err := Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	sqlDB := stdlib.OpenDBFromPool(db.Pool)
	defer func() { _ = sqlDB.Close() }()

	if err := goose.StatusContext(ctx, sqlDB, migrations.Dir); err != nil {
		return fmt.Errorf("migration status: %w", err)
	}
	return nil
}

// gooseLogger routes goose's output through slog so migration output is structured JSON
// like everything else rather than bare text the log explorer cannot parse.
type gooseLogger struct{ logger *slog.Logger }

func (g gooseLogger) Fatalf(format string, v ...any) {
	g.logger.Error("migration failed", slog.String("detail", fmt.Sprintf(format, v...)))
}

func (g gooseLogger) Printf(format string, v ...any) {
	g.logger.Info("migration", slog.String("detail", fmt.Sprintf(format, v...)))
}
