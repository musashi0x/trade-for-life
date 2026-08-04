// Package cache owns the Redis client.
//
// Redis holds state that is expensive to rebuild but not authoritative: the closed-candle
// cache, the shared Binance weight budget, alert dedupe keys, and the event fan-out
// channel. Losing it degrades the service; it does not lose user data.
package cache

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

const connectTimeout = 5 * time.Second

// redisLogger routes go-redis's internal logging through slog.
//
// go-redis defaults to the standard library logger, which writes plain text straight to
// stderr and bypasses the JSON handler entirely. Those lines do not parse as structured
// attributes, so they are invisible to level and numeric filters — a connection-pool
// failure would be in the output but unfindable by any query an operator would run.
//
// They are logged at warn rather than error: a pool redial during a dependency blip is
// handled degradation, and error level is reserved for what needs a human.
type redisLogger struct{}

func (redisLogger) Printf(ctx context.Context, format string, v ...any) {
	logging.FromContext(ctx).Warn("redis client",
		slog.String("detail", fmt.Sprintf(format, v...)),
	)
}

// SetLogger redirects go-redis's package-level logger. It is package-level state in
// go-redis, so this is called once during Open rather than per client.
func SetLogger() { redis.SetLogger(redisLogger{}) }

// Cache wraps the client so callers depend on this package rather than on go-redis.
type Cache struct {
	Client      *redis.Client
	redactedURL string
}

// Open connects and verifies the connection before returning.
func Open(ctx context.Context, redisURL string) (*Cache, error) {
	SetLogger()

	redacted := logging.RedactURL(redisURL)

	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		// go-redis quotes the input in its parse errors, which would leak the password.
		return nil, fmt.Errorf("parse REDIS_URL (%s): invalid connection string", redacted)
	}

	client := redis.NewClient(opts)

	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping redis at %s: %w", redacted, err)
	}

	return &Cache{Client: client, redactedURL: redacted}, nil
}

// Ping is the readiness probe for Redis.
func (c *Cache) Ping(ctx context.Context) error {
	if err := c.Client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis at %s unreachable: %w", c.redactedURL, err)
	}
	return nil
}

// Close releases the client.
func (c *Cache) Close() error {
	if c.Client == nil {
		return nil
	}
	return c.Client.Close()
}
