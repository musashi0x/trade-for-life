// Package store owns the Postgres connection pool.
package store

import (
	"context"
	"fmt"
	"time"

	pgxdecimal "github.com/jackc/pgx-shopspring-decimal"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// connectTimeout bounds startup. Failing fast on an unreachable database is better than a
// process that appears to start and then serves errors.
const connectTimeout = 10 * time.Second

// DB wraps the pool so callers depend on this package rather than on pgx directly.
type DB struct {
	Pool *pgxpool.Pool
	// redactedURL is kept for log lines; the raw URL is never retained in a loggable field.
	redactedURL string
}

// Open connects and verifies the connection before returning.
func Open(ctx context.Context, databaseURL string) (*DB, error) {
	redacted := logging.RedactURL(databaseURL)

	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// The driver's parse errors can quote the input, which would put the password in
		// the error text and from there into a log line.
		return nil, fmt.Errorf("parse DATABASE_URL (%s): invalid connection string", redacted)
	}

	// NUMERIC columns scan into decimal.Decimal (see the sqlc override). Registering the codec
	// on every connection is what makes that mapping work at runtime; without it pgx refuses to
	// scan a NUMERIC into a type it does not know.
	cfg.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		pgxdecimal.Register(conn.TypeMap())
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to postgres at %s: %w", redacted, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres at %s: %w", redacted, err)
	}

	return &DB{Pool: pool, redactedURL: redacted}, nil
}

// Ping is the readiness probe for Postgres.
func (db *DB) Ping(ctx context.Context) error {
	if err := db.Pool.Ping(ctx); err != nil {
		return fmt.Errorf("postgres at %s unreachable: %w", db.redactedURL, err)
	}
	return nil
}

// Close releases the pool.
func (db *DB) Close() {
	if db.Pool != nil {
		db.Pool.Close()
	}
}
