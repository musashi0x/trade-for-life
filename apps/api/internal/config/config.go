// Package config loads and validates process configuration from the environment.
//
// Every required variable is checked at startup and all missing ones are reported
// together, so a misconfigured deployment fails immediately with one complete message
// rather than one variable at a time across successive restarts.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// Environment names the deployment context. It gates behaviour that should differ between
// a developer's machine and a running deployment, never behaviour that affects results.
type Environment string

const (
	Development Environment = "development"
	Production  Environment = "production"
)

// Public rate-limit defaults, sized from what one scanning tab needs rather than from an
// abstract sense of "reasonable" — see internal/httpx for the derivation.
const (
	DefaultPublicRateLimitPerMinute = httpx.DefaultPublicRateLimitPerMinute
	DefaultPublicRateLimitBurst     = httpx.DefaultPublicRateLimitBurst
)

// Config is the fully validated configuration for either binary.
type Config struct {
	// Service names the running binary in every log line.
	Service     string
	Env         Environment
	Port        int
	LogLevel    slog.Level
	DatabaseURL string
	RedisURL    string

	// PublicRateLimitPerMinute and PublicRateLimitBurst bound what one address may ask of
	// the public endpoints. They exist because those endpoints spend the shared Binance
	// weight budget on the caller's behalf.
	PublicRateLimitPerMinute int
	PublicRateLimitBurst     int

	// WebOrigins are the exact origins allowed to make browser requests. Empty means no
	// cross-origin access at all, which is the right default for a deployment that has not
	// been told which origins to trust.
	WebOrigins []string
}

// IsProduction reports whether the process is running in a deployed environment.
func (c *Config) IsProduction() bool { return c.Env == Production }

// String renders the config for logging with the connection strings redacted.
//
// The credentials in DatabaseURL and RedisURL must never reach a log line, and the most
// likely way for that to happen is someone logging the whole struct. Implementing
// fmt.Stringer means that mistake produces a redacted line rather than a leak.
func (c *Config) String() string {
	return fmt.Sprintf(
		"config{service:%s env:%s port:%d log_level:%s database_url:%s redis_url:%s}",
		c.Service, c.Env, c.Port, c.LogLevel, redactURL(c.DatabaseURL), redactURL(c.RedisURL),
	)
}

// LogValue implements slog.LogValuer so that logging a Config as an attribute is redacted
// the same way as formatting it. slog does not route attribute values through Stringer.
func (c *Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("service", c.Service),
		slog.String("env", string(c.Env)),
		slog.Int("port", c.Port),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("database_url", redactURL(c.DatabaseURL)),
		slog.String("redis_url", redactURL(c.RedisURL)),
		slog.Int("public_rate_limit_per_minute", c.PublicRateLimitPerMinute),
		slog.Int("public_rate_limit_burst", c.PublicRateLimitBurst),
		slog.Any("web_origins", c.WebOrigins),
	)
}

// redactURL delegates to the logging package so there is one definition of what a redacted
// connection string looks like.
func redactURL(raw string) string { return logging.RedactURL(raw) }

// Load reads configuration for the named service, returning every validation problem at
// once rather than stopping at the first.
func Load(service string) (*Config, error) {
	var problems []string

	cfg := &Config{Service: service}

	switch env := Environment(getenvDefault("APP_ENV", string(Development))); env {
	case Development, Production:
		cfg.Env = env
	default:
		problems = append(problems, fmt.Sprintf("APP_ENV must be %q or %q, got %q", Development, Production, env))
	}

	// Railway injects PORT. Defaulting keeps `go run ./cmd/api` working with no setup.
	portRaw := getenvDefault("PORT", "8080")
	port, err := strconv.Atoi(portRaw)
	switch {
	case err != nil:
		problems = append(problems, fmt.Sprintf("PORT must be an integer, got %q", portRaw))
	case port < 1 || port > 65535:
		problems = append(problems, fmt.Sprintf("PORT must be between 1 and 65535, got %d", port))
	default:
		cfg.Port = port
	}

	levelRaw := getenvDefault("LOG_LEVEL", "info")
	level, err := parseLevel(levelRaw)
	if err != nil {
		problems = append(problems, err.Error())
	} else {
		cfg.LogLevel = level
	}

	cfg.DatabaseURL = os.Getenv("DATABASE_URL")
	if cfg.DatabaseURL == "" {
		problems = append(problems, "DATABASE_URL is required")
	}

	cfg.RedisURL = os.Getenv("REDIS_URL")
	if cfg.RedisURL == "" {
		problems = append(problems, "REDIS_URL is required")
	}

	cfg.PublicRateLimitPerMinute, err = positiveInt(
		"PUBLIC_RATE_LIMIT_PER_MINUTE", DefaultPublicRateLimitPerMinute)
	if err != nil {
		problems = append(problems, err.Error())
	}

	cfg.PublicRateLimitBurst, err = positiveInt(
		"PUBLIC_RATE_LIMIT_BURST", DefaultPublicRateLimitBurst)
	if err != nil {
		problems = append(problems, err.Error())
	}

	cfg.WebOrigins, err = originList("WEB_ORIGINS")
	if err != nil {
		problems = append(problems, err.Error())
	}

	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return cfg, nil
}

// parseLevel maps the configured level name onto slog's levels.
func parseLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error; got %q", raw)
	}
}

// originList reads a comma-separated list of exact origins.
//
// A wildcard is rejected rather than accepted and worked around: `*` cannot be combined
// with credentials, so allowing it here would produce a configuration that looks permissive
// and then fails in the browser once a session token is attached.
func originList(key string) ([]string, error) {
	raw := os.Getenv(key)
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}

	var origins []string
	for _, part := range strings.Split(raw, ",") {
		origin := strings.TrimSpace(part)
		if origin == "" {
			continue
		}
		if origin == "*" {
			return nil, fmt.Errorf("%s must list exact origins; %q is not allowed", key, origin)
		}
		if !strings.HasPrefix(origin, "http://") && !strings.HasPrefix(origin, "https://") {
			return nil, fmt.Errorf(
				"%s entries must include the scheme, got %q", key, origin)
		}
		origins = append(origins, strings.TrimSuffix(origin, "/"))
	}
	return origins, nil
}

// positiveInt reads an optional positive integer, rejecting zero and negatives rather than
// silently substituting the default: a deployment that sets a limit to 0 means something by
// it, and quietly ignoring the value would hide the mistake.
func positiveInt(key string, fallback int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", key, raw)
	}
	return value, nil
}

func getenvDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
