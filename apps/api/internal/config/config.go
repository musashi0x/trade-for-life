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

	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// Environment names the deployment context. It gates behaviour that should differ between
// a developer's machine and a running deployment, never behaviour that affects results.
type Environment string

const (
	Development Environment = "development"
	Production  Environment = "production"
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

func getenvDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
