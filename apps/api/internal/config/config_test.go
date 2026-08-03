package config_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
)

func setValid(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://app:hunter2@db.internal:5432/tfl")
	t.Setenv("REDIS_URL", "redis://default:s3cr3t@cache.internal:6379")
}

func TestLoadDefaults(t *testing.T) {
	setValid(t)

	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v, want no error", err)
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want the 8080 default", cfg.Port)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want info", cfg.LogLevel)
	}
	if cfg.Env != config.Development {
		t.Errorf("Env = %q, want development", cfg.Env)
	}
	if cfg.IsProduction() {
		t.Error("IsProduction() = true, want false by default")
	}
}

// One complete message beats discovering missing variables one deploy at a time.
func TestLoadReportsEveryProblemAtOnce(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("REDIS_URL", "")
	t.Setenv("PORT", "not-a-number")
	t.Setenv("LOG_LEVEL", "chatty")
	t.Setenv("APP_ENV", "staging")

	_, err := config.Load("api")
	if err == nil {
		t.Fatal("Load() = nil, want an error")
	}

	for _, want := range []string{"DATABASE_URL", "REDIS_URL", "PORT", "LOG_LEVEL", "APP_ENV"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

func TestPortRangeIsValidated(t *testing.T) {
	setValid(t)
	t.Setenv("PORT", "70000")

	if _, err := config.Load("api"); err == nil {
		t.Fatal("Load() = nil, want an out-of-range port to fail")
	}
}

func TestLogLevelParsing(t *testing.T) {
	cases := map[string]slog.Level{
		"debug": slog.LevelDebug,
		"INFO":  slog.LevelInfo,
		" warn": slog.LevelWarn,
		"error": slog.LevelError,
	}
	for raw, want := range cases {
		t.Run(raw, func(t *testing.T) {
			setValid(t)
			t.Setenv("LOG_LEVEL", raw)

			cfg, err := config.Load("api")
			if err != nil {
				t.Fatalf("Load() = %v", err)
			}
			if cfg.LogLevel != want {
				t.Errorf("LogLevel = %v, want %v", cfg.LogLevel, want)
			}
		})
	}
}

// Logging the whole config is the most likely way for a connection-string password to
// reach a log line, so both rendering paths must redact.
func TestConfigRenderingRedactsCredentials(t *testing.T) {
	setValid(t)

	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}

	rendered := cfg.String() + cfg.LogValue().String()
	for _, secret := range []string{"hunter2", "s3cr3t"} {
		if strings.Contains(rendered, secret) {
			t.Errorf("credential %q leaked: %s", secret, rendered)
		}
	}
	// The host must survive so a log line can still name the dependency.
	for _, want := range []string{"db.internal:5432", "cache.internal:6379"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("expected host %q to survive, got %s", want, rendered)
		}
	}
}
