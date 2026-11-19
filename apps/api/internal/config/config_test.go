package config_test

import (
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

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

// setProductionValid sets everything a production load needs apart from the setting under
// test, so each case fails for the reason it is about.
func setProductionValid(t *testing.T) {
	t.Helper()
	setValid(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("CLERK_SECRET_KEY", "sk_test_key")
	t.Setenv("CLERK_AUTHORIZED_PARTIES", "https://app.example.com")
}

// The gate defaults by environment: a developer runs the API with no Clerk credentials, a
// deployment serves nothing to a caller it cannot identify.
func TestRequireAuthDefaultsByEnvironment(t *testing.T) {
	t.Run("development", func(t *testing.T) {
		setValid(t)

		cfg, err := config.Load("api")
		if err != nil {
			t.Fatalf("Load() = %v, want no error", err)
		}
		if cfg.RequireAuth {
			t.Error("RequireAuth = true, want false in development")
		}
	})

	t.Run("production", func(t *testing.T) {
		setProductionValid(t)

		cfg, err := config.Load("api")
		if err != nil {
			t.Fatalf("Load() = %v, want no error", err)
		}
		if !cfg.RequireAuth {
			t.Error("RequireAuth = false, want true in production")
		}
	})
}

func TestRequireAuthOverride(t *testing.T) {
	t.Run("opts development in, so the gate can be exercised before it ships", func(t *testing.T) {
		setValid(t)
		t.Setenv("REQUIRE_AUTH", "true")
		t.Setenv("CLERK_SECRET_KEY", "sk_test_key")

		cfg, err := config.Load("api")
		if err != nil {
			t.Fatalf("Load() = %v, want no error", err)
		}
		if !cfg.RequireAuth {
			t.Error("RequireAuth = false, want true when REQUIRE_AUTH=true")
		}
	})

	// Refused rather than obeyed: opening every endpoint to anonymous callers must not be
	// reachable by fat-fingering an environment variable in a deployment.
	t.Run("refuses to be turned off in production", func(t *testing.T) {
		setProductionValid(t)
		t.Setenv("REQUIRE_AUTH", "false")

		_, err := config.Load("api")
		if err == nil {
			t.Fatal("Load() = nil, want an error")
		}
		if !strings.Contains(err.Error(), "REQUIRE_AUTH") {
			t.Errorf("error does not mention REQUIRE_AUTH: %v", err)
		}
	})

	t.Run("rejects a non-boolean", func(t *testing.T) {
		setValid(t)
		t.Setenv("REQUIRE_AUTH", "yes-please")

		_, err := config.Load("api")
		if err == nil {
			t.Fatal("Load() = nil, want an error")
		}
		if !strings.Contains(err.Error(), "REQUIRE_AUTH") {
			t.Errorf("error does not mention REQUIRE_AUTH: %v", err)
		}
	})
}

// Requiring a session without the means to verify one would serve every endpoint to
// everybody, which is the failure the setting exists to prevent.
func TestRequireAuthNeedsClerkConfigured(t *testing.T) {
	setValid(t)
	t.Setenv("REQUIRE_AUTH", "true")
	t.Setenv("CLERK_SECRET_KEY", "")

	_, err := config.Load("api")
	if err == nil {
		t.Fatal("Load() = nil, want an error")
	}
	if !strings.Contains(err.Error(), "CLERK_SECRET_KEY") {
		t.Errorf("error does not mention CLERK_SECRET_KEY: %v", err)
	}
}

// Unset is the off switch, and it is what an upgrade gets. The rest of the table is the
// blast radius of a typo: everything that is not a valid non-negative duration must be
// refused rather than rounded down to "delete everything".
func TestWatchlistRetentionParsing(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{name: "unset means no expiry", raw: "", want: 0},
		{name: "the recommended production window", raw: "168h", want: 7 * 24 * time.Hour},
		{name: "a compressed window for staging", raw: "2h", want: 2 * time.Hour},
		{name: "explicit zero is disabled, not an error", raw: "0s", want: 0},
		{name: "a negative window would delete everything", raw: "-1h", wantErr: true},
		{name: "a bare number is not a duration", raw: "7", wantErr: true},
		{name: "days are not a Go duration unit", raw: "7d", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			t.Setenv("WATCHLIST_RETENTION", tt.raw)

			cfg, err := config.Load("api")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() = nil error for %q, want a refusal", tt.raw)
				}
				if !strings.Contains(err.Error(), "WATCHLIST_RETENTION") {
					t.Errorf("error does not name the variable: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
			if cfg.WatchlistRetention != tt.want {
				t.Errorf("WatchlistRetention = %v, want %v", cfg.WatchlistRetention, tt.want)
			}
		})
	}
}

func TestWatchlistRetentionDryRun(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "unset is a real sweep", raw: "", want: false},
		{name: "true counts without deleting", raw: "true", want: true},
		{name: "case does not matter", raw: "TRUE", want: true},
		{name: "anything else is a real sweep", raw: "yes", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			t.Setenv("WATCHLIST_RETENTION", "168h")
			t.Setenv("WATCHLIST_RETENTION_DRY_RUN", tt.raw)

			cfg, err := config.Load("api")
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
			if cfg.WatchlistRetentionDryRun != tt.want {
				t.Errorf("WatchlistRetentionDryRun = %v, want %v",
					cfg.WatchlistRetentionDryRun, tt.want)
			}
		})
	}
}

func TestPaperTradingDefaults(t *testing.T) {
	setValid(t)

	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v, want no error", err)
	}
	if cfg.PaperTradingEnabled {
		t.Error("PaperTradingEnabled = true, want off by default")
	}
	checks := []struct {
		name string
		got  string
		want string
	}{
		{"PaperStartingBalance", cfg.PaperStartingBalance.String(), "10000"},
		{"PaperMakerFee", cfg.PaperMakerFee.String(), "0.001"},
		{"PaperTakerFee", cfg.PaperTakerFee.String(), "0.001"},
		{"PaperTopupMax", cfg.PaperTopupMax.String(), "100000"},
		{"PaperBalanceCap", cfg.PaperBalanceCap.String(), "1000000"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", c.name, c.got, c.want)
		}
	}
	if cfg.PaperSlippageBps != 5 {
		t.Errorf("PaperSlippageBps = %d, want 5", cfg.PaperSlippageBps)
	}
	if cfg.PaperPriceStaleAfter != 10*time.Second {
		t.Errorf("PaperPriceStaleAfter = %v, want 10s", cfg.PaperPriceStaleAfter)
	}
	if cfg.PaperMaxOpenOrders != 50 {
		t.Errorf("PaperMaxOpenOrders = %d, want 50", cfg.PaperMaxOpenOrders)
	}
}

func TestPaperTradingSettingsValidation(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		raw     string
		wantErr bool
	}{
		{name: "zero fee is allowed", key: "PAPER_TAKER_FEE", raw: "0"},
		{name: "a percentage written as a fraction", key: "PAPER_MAKER_FEE", raw: "0.00075"},
		{name: "a percentage written as a percent is refused", key: "PAPER_TAKER_FEE", raw: "0.1", wantErr: true},
		{name: "a negative fee is refused", key: "PAPER_MAKER_FEE", raw: "-0.001", wantErr: true},
		{name: "a fee must be a number", key: "PAPER_MAKER_FEE", raw: "cheap", wantErr: true},
		{name: "zero slippage is allowed", key: "PAPER_SLIPPAGE_BPS", raw: "0"},
		{name: "slippage above 10% is refused", key: "PAPER_SLIPPAGE_BPS", raw: "1001", wantErr: true},
		{name: "a zero starting balance is refused", key: "PAPER_STARTING_BALANCE", raw: "0", wantErr: true},
		{name: "a custom starting balance", key: "PAPER_STARTING_BALANCE", raw: "2500.50"},
		{name: "a stale window must be a duration", key: "PAPER_PRICE_STALE_AFTER", raw: "10", wantErr: true},
		{name: "zero open orders is refused", key: "PAPER_MAX_OPEN_ORDERS", raw: "0", wantErr: true},
		{name: "a custom top-up maximum", key: "PAPER_TOPUP_MAX", raw: "25000.5"},
		{name: "a zero top-up maximum is refused", key: "PAPER_TOPUP_MAX", raw: "0", wantErr: true},
		{name: "a negative top-up maximum is refused", key: "PAPER_TOPUP_MAX", raw: "-1", wantErr: true},
		{name: "a top-up maximum must be a number", key: "PAPER_TOPUP_MAX", raw: "lots", wantErr: true},
		{name: "a top-up maximum above the ceiling is refused", key: "PAPER_TOPUP_MAX", raw: "10000000000001", wantErr: true},
		{name: "a custom balance cap", key: "PAPER_BALANCE_CAP", raw: "500000"},
		{name: "a zero balance cap is refused", key: "PAPER_BALANCE_CAP", raw: "0", wantErr: true},
		{name: "a balance cap must be a number", key: "PAPER_BALANCE_CAP", raw: "none", wantErr: true},
		{name: "a top-up maximum above the default cap is refused", key: "PAPER_TOPUP_MAX", raw: "1000001", wantErr: true},
		{name: "a top-up maximum equal to the cap is allowed", key: "PAPER_TOPUP_MAX", raw: "1000000"},
		{name: "a balance cap below the default top-up maximum is refused", key: "PAPER_BALANCE_CAP", raw: "99999", wantErr: true},
		{name: "a balance cap at the starting balance is refused", key: "PAPER_BALANCE_CAP", raw: "10000", wantErr: true},
		{name: "a starting balance at the default cap is refused", key: "PAPER_STARTING_BALANCE", raw: "1000000", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			t.Setenv(tt.key, tt.raw)

			_, err := config.Load("api")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() = nil error for %s=%q, want a refusal", tt.key, tt.raw)
				}
				if !strings.Contains(err.Error(), tt.key) {
					t.Errorf("error does not name %s: %v", tt.key, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
		})
	}
}

func TestSignalsSettings(t *testing.T) {
	tests := []struct {
		name          string
		enabled       string
		retention     string
		wantEnabled   bool
		wantRetention time.Duration
		wantErr       string
	}{
		{name: "defaults", wantRetention: 30 * 24 * time.Hour},
		{name: "enabled", enabled: "true", wantEnabled: true, wantRetention: 30 * 24 * time.Hour},
		{name: "custom retention", retention: "168h", wantRetention: 168 * time.Hour},
		{name: "retention at the floor", retention: "24h", wantRetention: 24 * time.Hour},
		{name: "retention below the floor", retention: "1h", wantErr: "SIGNALS_RETENTION"},
		{name: "retention not a duration", retention: "30d", wantErr: "SIGNALS_RETENTION"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			t.Setenv("SIGNALS_ENABLED", tt.enabled)
			t.Setenv("SIGNALS_RETENTION", tt.retention)

			cfg, err := config.Load("worker")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load() = %v, want an error naming %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
			if cfg.SignalsEnabled != tt.wantEnabled {
				t.Errorf("SignalsEnabled = %v, want %v", cfg.SignalsEnabled, tt.wantEnabled)
			}
			if cfg.SignalRetention != tt.wantRetention {
				t.Errorf("SignalRetention = %v, want %v", cfg.SignalRetention, tt.wantRetention)
			}
		})
	}
}

func TestCheckWorker(t *testing.T) {
	kinds := []string{"RVOL_SPIKE"}
	tests := []struct {
		name      string
		signals   bool
		crossover bool
		kinds     []string
		bot       bool
		futures   bool
		wantNames []string // an error must name each of these; nil means no error
	}{
		{name: "bot with every dependency", bot: true, futures: true, signals: true, crossover: true},
		{
			name: "bot without signals", bot: true, futures: true, crossover: true,
			wantNames: []string{"SIGNAL_BOT_ENABLED", "SIGNALS_ENABLED"},
		},
		{
			name: "bot alone", bot: true,
			wantNames: []string{"SIGNAL_BOT_ENABLED", "PAPER_FUTURES_ENABLED", "CROSSOVER_ENABLED"},
		},
		{name: "everything off"},
		{name: "crossover only", crossover: true},
		{name: "signals and crossover", signals: true, crossover: true},
		{name: "signals with a kind", signals: true, kinds: kinds},
		{name: "kinds without the crossover producer", signals: true, crossover: false, kinds: []string{"DONCHIAN_BREAKOUT"}},
		{name: "kinds with the crossover producer", signals: true, crossover: true, kinds: kinds},
		{
			name: "signals without any producer", signals: true,
			wantNames: []string{"SIGNALS_ENABLED", "CROSSOVER_ENABLED", "SIGNAL_KINDS"},
		},
		{
			name: "kinds without the feed", kinds: kinds,
			wantNames: []string{"SIGNAL_KINDS", "SIGNALS_ENABLED"},
		},
		{
			name: "kinds without the feed, crossover on", crossover: true, kinds: kinds,
			wantNames: []string{"SIGNAL_KINDS", "SIGNALS_ENABLED"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				SignalsEnabled: tt.signals, CrossoverEnabled: tt.crossover, SignalKinds: tt.kinds,
				SignalBotEnabled: tt.bot, PaperFuturesEnabled: tt.futures,
			}
			err := cfg.CheckWorker()
			if tt.wantNames == nil {
				if err != nil {
					t.Fatalf("CheckWorker() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("CheckWorker() = nil, want an error")
			}
			for _, want := range tt.wantNames {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error does not name %s: %v", want, err)
				}
			}
		})
	}
}

func TestSignalKindsSetting(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		set     bool
		want    []string
		wantErr []string
	}{
		{name: "unset", want: nil},
		{name: "empty", set: true, raw: "", want: nil},
		{name: "blank entries", set: true, raw: " , ,", want: nil},
		{name: "one kind", set: true, raw: "RVOL_SPIKE", want: []string{"RVOL_SPIKE"}},
		{
			name: "all kinds", set: true, raw: "RVOL_SPIKE,DONCHIAN_BREAKOUT,SQUEEZE_BREAKOUT",
			want: []string{"RVOL_SPIKE", "DONCHIAN_BREAKOUT", "SQUEEZE_BREAKOUT"},
		},
		{
			name: "mixed case and spacing", set: true, raw: " rvol_spike , Squeeze_Breakout ",
			want: []string{"RVOL_SPIKE", "SQUEEZE_BREAKOUT"},
		},
		{name: "duplicate", set: true, raw: "RVOL_SPIKE,rvol_spike", want: []string{"RVOL_SPIKE"}},
		{name: "unknown name", set: true, raw: "RVOL_SPIKE,MOON_SHOT", wantErr: []string{"SIGNAL_KINDS", "MOON_SHOT"}},
		{
			name: "the crossover is not a SIGNAL_KINDS name", set: true, raw: "CROSSOVER_CONFIRMED",
			wantErr: []string{"SIGNAL_KINDS", "CROSSOVER_CONFIRMED"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			if tt.set {
				t.Setenv("SIGNAL_KINDS", tt.raw)
			} else {
				// Setenv first so the test's cleanup restores whatever the host had.
				t.Setenv("SIGNAL_KINDS", "")
				os.Unsetenv("SIGNAL_KINDS")
			}

			cfg, err := config.Load("worker")
			if tt.wantErr != nil {
				if err == nil {
					t.Fatal("Load() = nil, want an error")
				}
				for _, want := range tt.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error does not name %s: %v", want, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
			if !slices.Equal(cfg.SignalKinds, tt.want) {
				t.Errorf("SignalKinds = %v, want %v", cfg.SignalKinds, tt.want)
			}
		})
	}
}

func TestNewsSettings(t *testing.T) {
	tests := []struct {
		name        string
		env         map[string]string
		wantSources []string
		wantPoll    time.Duration
		wantRetain  time.Duration
		wantErr     []string
	}{
		{
			name:        "defaults",
			wantSources: []string{"binance", "decrypt", "bitcoinmagazine", "coindesk", "cointelegraph"},
			wantPoll:    5 * time.Minute,
			wantRetain:  30 * 24 * time.Hour,
		},
		{
			name:        "subset, normalised and de-duplicated",
			env:         map[string]string{"NEWS_SOURCES": " Binance,decrypt,,decrypt "},
			wantSources: []string{"binance", "decrypt"},
			wantPoll:    5 * time.Minute,
			wantRetain:  30 * 24 * time.Hour,
		},
		{
			name:    "unknown source",
			env:     map[string]string{"NEWS_SOURCES": "binance,reddit"},
			wantErr: []string{"NEWS_SOURCES", "reddit"},
		},
		{
			name:    "empty while enabled",
			env:     map[string]string{"NEWS_ENABLED": "true", "NEWS_SOURCES": ""},
			wantErr: []string{"NEWS_SOURCES"},
		},
		{
			name:        "empty while disabled is allowed",
			env:         map[string]string{"NEWS_SOURCES": ""},
			wantSources: nil,
			wantPoll:    5 * time.Minute,
			wantRetain:  30 * 24 * time.Hour,
		},
		{
			name:    "poll interval below the floor",
			env:     map[string]string{"NEWS_POLL_INTERVAL": "30s"},
			wantErr: []string{"NEWS_POLL_INTERVAL"},
		},
		{
			name:    "retention below the floor",
			env:     map[string]string{"NEWS_RETENTION": "12h"},
			wantErr: []string{"NEWS_RETENTION"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			cfg, err := config.Load("worker")
			if len(tt.wantErr) > 0 {
				if err == nil {
					t.Fatal("Load() = nil, want an error")
				}
				for _, want := range tt.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error does not mention %s: %v", want, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v", err)
			}
			if strings.Join(cfg.NewsSources, ",") != strings.Join(tt.wantSources, ",") {
				t.Errorf("NewsSources = %v, want %v", cfg.NewsSources, tt.wantSources)
			}
			if cfg.NewsPollInterval != tt.wantPoll || cfg.NewsRetention != tt.wantRetain {
				t.Errorf("poll/retention = %v/%v, want %v/%v",
					cfg.NewsPollInterval, cfg.NewsRetention, tt.wantPoll, tt.wantRetain)
			}
		})
	}
}

// The two top-up limits are checked against each other and against the starting balance, and
// each failure names the setting that has to change.
func TestPaperTopupCrossChecks(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
		// absent is text the error must not contain.
		absent string
	}{
		{
			name: "cap above both is accepted",
			env:  map[string]string{"PAPER_TOPUP_MAX": "5000", "PAPER_BALANCE_CAP": "20000"},
		},
		{
			name:    "top-up maximum above the cap",
			env:     map[string]string{"PAPER_TOPUP_MAX": "30000", "PAPER_BALANCE_CAP": "20000"},
			wantErr: "PAPER_TOPUP_MAX (30000) must not exceed PAPER_BALANCE_CAP (20000)",
		},
		{
			name:    "cap equal to the starting balance",
			env:     map[string]string{"PAPER_TOPUP_MAX": "5000", "PAPER_BALANCE_CAP": "10000"},
			wantErr: "PAPER_STARTING_BALANCE (10000) must be below PAPER_BALANCE_CAP (10000)",
		},
		{
			name:    "starting balance above the cap",
			env:     map[string]string{"PAPER_TOPUP_MAX": "5000", "PAPER_BALANCE_CAP": "20000", "PAPER_STARTING_BALANCE": "25000"},
			wantErr: "PAPER_STARTING_BALANCE (25000) must be below PAPER_BALANCE_CAP (20000)",
		},
		{
			name:    "an unparsable cap does not add a misleading cross-check",
			env:     map[string]string{"PAPER_BALANCE_CAP": "lots"},
			wantErr: "PAPER_BALANCE_CAP must be a decimal number",
			absent:  "must not exceed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			_, err := config.Load("api")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load() = %v, want no error", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Load() = nil error, want one containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want it to contain %q", err, tt.wantErr)
			}
			if tt.absent != "" && strings.Contains(err.Error(), tt.absent) {
				t.Errorf("error = %v, want it not to contain %q", err, tt.absent)
			}
		})
	}
}

func TestMarketStreamDefaults(t *testing.T) {
	setValid(t)

	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if cfg.MarketStreamEnabled {
		t.Error("MarketStreamEnabled = true, want off by default")
	}
	if cfg.MarketStreamMaxSymbols != 25 {
		t.Errorf("MarketStreamMaxSymbols = %d, want 25", cfg.MarketStreamMaxSymbols)
	}
	if cfg.MarketStreamMaxPerCaller != 4 {
		t.Errorf("MarketStreamMaxPerCaller = %d, want 4", cfg.MarketStreamMaxPerCaller)
	}
	if cfg.MarketStreamMaxStreams != config.DefaultMarketStreamMaxStreams {
		t.Errorf("MarketStreamMaxStreams = %d, want %d",
			cfg.MarketStreamMaxStreams, config.DefaultMarketStreamMaxStreams)
	}
}

func TestMarketStreamSettings(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		raw     string
		wantErr bool
	}{
		{name: "the flag turns on", key: "MARKET_STREAM_ENABLED", raw: "true"},
		{name: "a smaller symbol cap", key: "MARKET_STREAM_MAX_SYMBOLS", raw: "5"},
		{name: "the largest symbol cap", key: "MARKET_STREAM_MAX_SYMBOLS", raw: "100"},
		// Seven streams a symbol: past 100 the one focus connection nears Binance's
		// 1024-stream limit.
		{name: "a symbol cap past the connection limit is refused", key: "MARKET_STREAM_MAX_SYMBOLS", raw: "147", wantErr: true},
		{name: "a zero symbol cap is refused", key: "MARKET_STREAM_MAX_SYMBOLS", raw: "0", wantErr: true},
		{name: "a zero per-caller cap is refused", key: "MARKET_STREAM_MAX_PER_CALLER", raw: "0", wantErr: true},
		{name: "a per-caller cap must be a number", key: "MARKET_STREAM_MAX_PER_CALLER", raw: "four", wantErr: true},
		{name: "a negative replica ceiling is refused", key: "MARKET_STREAM_MAX_STREAMS", raw: "-1", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			t.Setenv(tt.key, tt.raw)

			cfg, err := config.Load("worker")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() = nil error for %s=%q, want a refusal", tt.key, tt.raw)
				}
				if !strings.Contains(err.Error(), tt.key) {
					t.Errorf("error does not name %s: %v", tt.key, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
			if tt.key == "MARKET_STREAM_ENABLED" && !cfg.MarketStreamEnabled {
				t.Error("MarketStreamEnabled = false after MARKET_STREAM_ENABLED=true")
			}
		})
	}
}

// The startup line is how an operator confirms the flag and caps reached the process.
func TestMarketStreamSettingsAreLogged(t *testing.T) {
	setValid(t)
	t.Setenv("MARKET_STREAM_ENABLED", "true")
	t.Setenv("MARKET_STREAM_MAX_SYMBOLS", "12")

	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	rendered := cfg.LogValue().String()
	for _, want := range []string{
		"market_stream_enabled=true", "market_stream_max_symbols=12",
		"market_stream_max_per_caller=4", "market_stream_max_streams=",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("LogValue lacks %q: %s", want, rendered)
		}
	}
}

func TestPaperFuturesDefaults(t *testing.T) {
	setValid(t)

	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v, want no error", err)
	}
	if cfg.PaperFuturesEnabled {
		t.Error("PaperFuturesEnabled = true, want off by default")
	}
	if got := cfg.PaperFuturesMakerFee.String(); got != "0.0002" {
		t.Errorf("PaperFuturesMakerFee = %s, want 0.0002", got)
	}
	if got := cfg.PaperFuturesTakerFee.String(); got != "0.0005" {
		t.Errorf("PaperFuturesTakerFee = %s, want 0.0005", got)
	}
	if cfg.PaperFuturesDefaultLeverage != 20 {
		t.Errorf("PaperFuturesDefaultLeverage = %d, want 20", cfg.PaperFuturesDefaultLeverage)
	}
}

func TestPaperFuturesSettings(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "futures on with paper trading", env: map[string]string{
			"PAPER_TRADING_ENABLED": "true", "PAPER_FUTURES_ENABLED": "true"}},
		// The futures wallet is funded from the spot paper account and shares its epoch.
		{name: "futures on without paper trading is refused", env: map[string]string{
			"PAPER_FUTURES_ENABLED": "true"}, wantErr: "PAPER_FUTURES_ENABLED"},
		{name: "zero maker fee is allowed", env: map[string]string{"PAPER_FUTURES_MAKER_FEE": "0"}},
		{name: "a percent written as a percent is refused", env: map[string]string{
			"PAPER_FUTURES_TAKER_FEE": "0.05000001"}, wantErr: "PAPER_FUTURES_TAKER_FEE"},
		{name: "a negative fee is refused", env: map[string]string{
			"PAPER_FUTURES_MAKER_FEE": "-0.0002"}, wantErr: "PAPER_FUTURES_MAKER_FEE"},
		{name: "1x default leverage", env: map[string]string{"PAPER_FUTURES_DEFAULT_LEVERAGE": "1"}},
		{name: "zero leverage is refused", env: map[string]string{
			"PAPER_FUTURES_DEFAULT_LEVERAGE": "0"}, wantErr: "PAPER_FUTURES_DEFAULT_LEVERAGE"},
		{name: "leverage past the ceiling is refused", env: map[string]string{
			"PAPER_FUTURES_DEFAULT_LEVERAGE": "201"}, wantErr: "PAPER_FUTURES_DEFAULT_LEVERAGE"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			cfg, err := config.Load("worker")
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("Load() = nil error for %v, want a refusal", tt.env)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error does not name %s: %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
			if tt.env["PAPER_FUTURES_ENABLED"] == "true" && !cfg.PaperFuturesEnabled {
				t.Error("PaperFuturesEnabled = false after PAPER_FUTURES_ENABLED=true")
			}
		})
	}
}

func TestPaperFuturesSettingsAreLogged(t *testing.T) {
	setValid(t)
	t.Setenv("PAPER_TRADING_ENABLED", "true")
	t.Setenv("PAPER_FUTURES_ENABLED", "true")

	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	rendered := cfg.LogValue().String()
	for _, want := range []string{
		"paper_futures_enabled=true", "paper_futures_maker_fee=0.0002",
		"paper_futures_taker_fee=0.0005", "paper_futures_default_leverage=20",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("LogValue lacks %q: %s", want, rendered)
		}
	}
}

func TestSignalBotConfig(t *testing.T) {
	tests := []struct {
		name, enabled, poll, age string
		wantPoll, wantAge        time.Duration
		wantErr                  string
	}{
		{name: "defaults", wantPoll: 5 * time.Second, wantAge: 5 * time.Minute},
		{name: "custom", enabled: "true", poll: "2s", age: "10m", wantPoll: 2 * time.Second, wantAge: 10 * time.Minute},
		{name: "poll below a second", poll: "500ms", wantErr: "SIGNAL_BOT_POLL_INTERVAL"},
		{name: "age below a minute", age: "30s", wantErr: "SIGNAL_BOT_MAX_SIGNAL_AGE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValid(t)
			t.Setenv("SIGNAL_BOT_ENABLED", tt.enabled)
			t.Setenv("SIGNAL_BOT_POLL_INTERVAL", tt.poll)
			t.Setenv("SIGNAL_BOT_MAX_SIGNAL_AGE", tt.age)

			cfg, err := config.Load("worker")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load() = %v, want an error naming %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v, want no error", err)
			}
			if cfg.SignalBotEnabled != (tt.enabled == "true") {
				t.Errorf("SignalBotEnabled = %v", cfg.SignalBotEnabled)
			}
			if cfg.SignalBotPollInterval != tt.wantPoll || cfg.SignalBotMaxSignalAge != tt.wantAge {
				t.Errorf("poll, age = %v, %v; want %v, %v",
					cfg.SignalBotPollInterval, cfg.SignalBotMaxSignalAge, tt.wantPoll, tt.wantAge)
			}
		})
	}
}

func TestAdminUserIDs(t *testing.T) {
	cases := []struct {
		name    string
		ids     string
		secret  string
		wantErr string
		want    int
	}{
		{name: "empty is off", ids: "", secret: "sk_test_key", want: 0},
		{name: "valid list", ids: "user_a, user_b", secret: "sk_test_key", want: 2},
		{name: "not a clerk id", ids: "alice", secret: "sk_test_key", wantErr: "ADMIN_USER_IDS"},
		{name: "needs clerk", ids: "user_a", secret: "", wantErr: "CLERK_SECRET_KEY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setValid(t)
			t.Setenv("ADMIN_USER_IDS", tc.ids)
			t.Setenv("CLERK_SECRET_KEY", tc.secret)
			cfg, err := config.Load("api")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load() error = %v, want one mentioning %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v", err)
			}
			if len(cfg.AdminUserIDs) != tc.want {
				t.Errorf("AdminUserIDs = %v, want %d entries", cfg.AdminUserIDs, tc.want)
			}
		})
	}
}

// Unset means the default admin, but only where Clerk is configured to verify them.
func TestAdminUserIDsDefault(t *testing.T) {
	setValid(t)
	t.Setenv("CLERK_SECRET_KEY", "sk_test_key")
	t.Setenv("ADMIN_USER_IDS", "")
	if err := os.Unsetenv("ADMIN_USER_IDS"); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load("api")
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if len(cfg.AdminUserIDs) != 1 || cfg.AdminUserIDs[0] != config.DefaultAdminUserIDs[0] {
		t.Errorf("AdminUserIDs = %v, want the default %v", cfg.AdminUserIDs, config.DefaultAdminUserIDs)
	}

	t.Setenv("CLERK_SECRET_KEY", "")
	cfg, err = config.Load("api")
	if err != nil {
		t.Fatalf("Load() without Clerk = %v, want the default dropped, not an error", err)
	}
	if len(cfg.AdminUserIDs) != 0 {
		t.Errorf("AdminUserIDs without Clerk = %v, want none", cfg.AdminUserIDs)
	}
}
