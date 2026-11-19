// Package config loads and validates process configuration from the environment.
//
// Every required variable is checked at startup and all missing ones are reported
// together, so a misconfigured deployment fails immediately with one complete message
// rather than one variable at a time across successive restarts.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/news"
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

// Account rate-limit defaults. These endpoints are watchlist and settings edits — user
// actions, not a scan sweep — so the ceiling is far below the public one and still orders of
// magnitude above what a person generates.
const (
	DefaultAccountRateLimitPerMinute = 120
	DefaultAccountRateLimitBurst     = 40
)

// DefaultAdminUserIDs is the admin allowlist when ADMIN_USER_IDS is unset: the principal's
// Clerk account. Set ADMIN_USER_IDS to replace it, or to an empty value to turn admin off.
var DefaultAdminUserIDs = []string{"user_3J8zbGXeRA5to6WkNjv8iKVF8SM"}

// DefaultAlertRetentionDays is how long a raised alert stays in history.
//
// Thirty days is set by what the feed is for rather than by what storage costs. The feed
// answers "what did I miss", and an alert is a statement about a market that has since
// moved — a confirmation from two months ago cannot be acted on, and nobody scrolls back for
// it. Thirty days still covers a month away from the app and about thirty closes of the
// slowest timeframe the scanner runs, so the alerts on the longest cycle are not the ones
// that expire first.
//
// It is a window rather than a per-account cap because a cap truncates a busy month for one
// account while leaving a quiet year for another, and "why did mine disappear sooner" is a
// worse thing to have to explain than one rule for everybody.
const DefaultAlertRetentionDays = 30

// DefaultSignalRetention is how long a market signal stays in the public feed. Thirty days
// for the reason alerts use the same window: a crossover from two months ago describes a
// market that has since moved, and the feed is for reading what happened recently.
const DefaultSignalRetention = 30 * 24 * time.Hour

// KnownSignalKinds are the names SIGNAL_KINDS accepts: the signal kinds the worker can detect
// beyond the crossover, which has its own flag. They are spelled out here because this package
// stays free of the detectors' dependencies; signaldetect's tests fail if the two lists drift.
var KnownSignalKinds = []string{"RVOL_SPIKE", "DONCHIAN_BREAKOUT", "SQUEEZE_BREAKOUT"}

// MinSignalRetention is the shortest SIGNALS_RETENTION accepted. Anything shorter would
// delete a 1d crossover before the next 1d candle closes, which is a misread unit rather
// than a deliberate choice.
const MinSignalRetention = 24 * time.Hour

// Signal bot timing defaults: how often the worker polls for new signals, and how old a
// signal may be when the bot sees it and still be traded.
const (
	DefaultSignalBotPollInterval = 5 * time.Second
	DefaultSignalBotMaxSignalAge = 5 * time.Minute
)

// News feed defaults and floors. A poll interval under a minute would be impolite to the
// sources for no gain: none of them publishes that often, and the feeds advertise a 5 minute
// TTL.
const (
	DefaultNewsPollInterval = 5 * time.Minute
	MinNewsPollInterval     = time.Minute
	DefaultNewsRetention    = 30 * 24 * time.Hour
	MinNewsRetention        = 24 * time.Hour
)

// RecommendedWatchlistRetention is the production value for WATCHLIST_RETENTION.
//
// It is not a default. Watchlist rows are data the user put there deliberately, so a
// deployment that upgrades without setting the variable must keep every row forever, which
// is what it does today. Seven days is the window the feature was asked for: long enough
// that a list curated last weekend is still there, short enough that a symbol added once and
// forgotten stops costing a stream subscription.
const RecommendedWatchlistRetention = 7 * 24 * time.Hour

// Paper trading defaults. Fees match Binance's base spot tier (0.1% maker and taker) so a
// result on paper is comparable to what the same trades would have cost without a BNB
// discount. Slippage pads the gap between the sampled last price and the price a real market
// order would get from the book; five basis points is about the spread of a liquid USDT pair.
const (
	DefaultPaperStartingBalance = "10000"
	DefaultPaperFeeRate         = "0.001"
	DefaultPaperSlippageBps     = 5
	DefaultPaperPriceStaleAfter = 10 * time.Second
	DefaultPaperMaxOpenOrders   = 50
	// Virtual top-up limits: the most one request may add, and the most an account may hold
	// in starting balance plus net deposits. Both are in USDT.
	DefaultPaperTopupMax   = "100000"
	DefaultPaperBalanceCap = "1000000"
)

// Paper futures defaults. Fees match Binance's base USDⓈ-M tier (0.02% maker, 0.05% taker),
// and 20× is the leverage Binance gives a symbol nobody has set. The leverage ceiling only
// catches a typo: every symbol's own bracket caps leverage again, lower, when an order is
// placed.
const (
	DefaultPaperFuturesMakerFee = "0.0002"
	DefaultPaperFuturesTakerFee = "0.0005"
	DefaultPaperFuturesLeverage = 20
	MaxPaperFuturesLeverage     = 200
)

// Live market stream defaults.
//
// The symbol cap bounds what the worker's focus connections carry: seven streams a symbol
// (book, trades, five candle intervals), so 25 symbols is 175 streams on the spot socket.
// MaxMarketStreamSymbols keeps 7×N under Binance's 1024-stream connection limit with room
// to spare. The futures stream (paper futures on) applies the same cap to its own symbols,
// split over two sockets: 1×N on fstream's public path (the book) and 6×N on its market
// path (trades and candles). The per-caller cap is a workspace in a few tabs; the per-replica ceiling bounds
// the goroutines and buffers one API process will hold for open streams.
const (
	DefaultMarketStreamMaxSymbols   = 25
	MaxMarketStreamSymbols          = 100
	DefaultMarketStreamMaxPerCaller = 4
	DefaultMarketStreamMaxStreams   = 1000
)

// Config is the fully validated configuration for either binary.
type Config struct {
	// Service names the running binary in every log line.
	Service string
	Env     Environment
	Port    int
	// MetricsAddr is the Prometheus listener (e.g. ":9100"); empty turns it off. Off by
	// default because api and worker share one host in local development.
	MetricsAddr string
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

	// ClerkSecretKey authenticates the API to Clerk when fetching the JWKS used to verify
	// session tokens. Required in production; empty in development leaves the authenticated
	// endpoints unmounted rather than mounted and unverifiable.
	ClerkSecretKey string

	// ClerkAuthorizedParties is the `azp` allowlist. A token minted for another Clerk
	// application is a valid token and would otherwise be accepted here.
	ClerkAuthorizedParties []string

	// AdminUserIDs are the Clerk subjects allowed to use /v1/admin: DefaultAdminUserIDs when
	// ADMIN_USER_IDS is unset, the listed ids when set, none when set to empty. Empty leaves the admin
	// group unmounted. Read by the API only.
	AdminUserIDs []string

	// RequireAuth extends the session requirement from the account endpoints to every
	// resource endpoint, including market data and the shared screener.
	//
	// It defaults to true in production and false in development, which is the shape the
	// product wants: a developer runs `go run ./cmd/api` against local Postgres without
	// holding Clerk credentials, and a deployment serves nothing to a caller it cannot
	// identify. REQUIRE_AUTH overrides it upwards — never downwards in production, where an
	// explicit false is refused rather than obeyed.
	RequireAuth bool

	// AccountRateLimitPerMinute and AccountRateLimitBurst bound what one verified account
	// may ask of the authenticated endpoints.
	AccountRateLimitPerMinute int
	AccountRateLimitBurst     int

	// AlertRetention is how long a raised alert stays in history before the sweep deletes
	// it. Configurable so a deployment can widen the window without a release, but it has a
	// working default: an unset retention would mean unbounded growth, which is not a
	// sensible thing to fall back to.
	AlertRetention time.Duration

	// WatchlistRetention is how long a watchlist row stays before the sweep deletes it.
	//
	// Zero means no expiry, and zero is the default: this deletes data a user put there by
	// hand, so upgrading must not start removing it. Setting the variable is the feature
	// flag, which is why there is no separate boolean to keep consistent with it — and why a
	// typo fails towards deleting nothing.
	//
	// A duration rather than the day count ALERT_RETENTION_DAYS uses, because the rollout
	// wants a compressed window in staging (`2h`) to watch a sweep actually happen, and a
	// window measured in days cannot express that. RecommendedWatchlistRetention is the
	// production value.
	WatchlistRetention time.Duration

	// WatchlistRetentionDryRun makes the sweep count what it would delete and delete
	// nothing. It is how the first production pass is sized before any row is removed.
	WatchlistRetentionDryRun bool

	// Telegram delivery channel. TelegramEnabled is the feature flag — when false the
	// dispatcher binary is a no-op and the API returns 503 on link endpoints, which lets us
	// ship the schema and the migration before the bot is approved by BotFather.
	//
	// TelegramBotToken is the bot's secret. It is optional everywhere; an empty token with
	// TelegramEnabled=true is the misconfiguration that logging.RedactURL's neighbour in
	// the logging package redacts before any value can reach a log line.
	//
	// TelegramBotUsername is the @handle without the leading @, used to build deep links of
	// the form https://t.me/<username>?start=<token>.
	//
	// TelegramDispatchRatePerSecond is the process-local global rate-limit ceiling for
	// outbound messages, kept below Telegram's 30/s global limit so a second dispatcher
	// instance could be added without a coordinated cluster counter.
	TelegramEnabled               bool
	TelegramBotToken              string
	TelegramBotUsername           string
	TelegramDispatchRatePerSecond int

	// CrossoverEnabled is the producer-side flag for the EMA7×EMA25 cross+confirm
	// detector in the worker. It is deliberately separate from TelegramEnabled, which
	// gates the consumer: with the producer on and the dispatcher off, the detector
	// accumulates state and reports its cycle counts while nobody is messaged, which is
	// how a rollout verifies the detection rate against the live market before any user
	// receives a notification.
	CrossoverEnabled bool

	// SignalsEnabled gates the public signals feed in both binaries: the worker records each
	// confirmed crossover and sweeps old ones, and the API mounts GET /v1/signals. Signals
	// come from the crossover producer, so the worker refuses to start with this on and
	// CrossoverEnabled off (see CheckWorker); the API does not read CrossoverEnabled.
	SignalsEnabled bool
	// SignalKinds are the detector kinds the worker runs and records, from SIGNAL_KINDS.
	// Empty means none, which is the unchanged behaviour. The API does not read it: it serves
	// whatever kinds are stored.
	SignalKinds []string
	// SignalRetention is how long a recorded signal stays before the worker's sweep deletes
	// it.
	SignalRetention time.Duration

	// NewsEnabled gates the news feed in both binaries: the worker polls the sources and the
	// API mounts GET /v1/news. NewsSources, NewsPollInterval and NewsRetention are read by the
	// worker only; the API serves whatever is stored.
	NewsEnabled      bool
	NewsSources      []string
	NewsPollInterval time.Duration
	NewsRetention    time.Duration

	// PaperTradingEnabled gates simulated trading in both binaries. Off, the API does not
	// mount /v1/paper and the worker builds neither the price feed nor the matcher, so the
	// feature costs nothing until a deployment opts in.
	//
	// The remaining Paper* settings are server policy, never client input: a fee or slippage
	// a caller could choose would make every result on paper meaningless.
	PaperTradingEnabled  bool
	PaperStartingBalance decimal.Decimal
	PaperMakerFee        decimal.Decimal
	PaperTakerFee        decimal.Decimal
	PaperSlippageBps     int
	// PaperPriceStaleAfter is how old a sampled price may be before a market order refuses to
	// fill against it.
	PaperPriceStaleAfter time.Duration
	PaperMaxOpenOrders   int
	// PaperTopupMax is the largest single virtual deposit. PaperBalanceCap bounds starting
	// balance plus net deposits for one reset epoch. The cap is on what was put in, not on
	// equity, so it needs no prices and losing money first cannot raise the allowance.
	PaperTopupMax   decimal.Decimal
	PaperBalanceCap decimal.Decimal

	// PaperFuturesEnabled gates simulated USDⓈ-M futures in both binaries. Off, the API does
	// not mount /v1/paper/futures or /v1/futures and the worker opens no futures connection.
	// It requires PaperTradingEnabled: the futures wallet is funded from the spot paper
	// account and shares its reset epoch.
	//
	// The fees and the default leverage are server policy, never client input.
	PaperFuturesEnabled         bool
	PaperFuturesMakerFee        decimal.Decimal
	PaperFuturesTakerFee        decimal.Decimal
	PaperFuturesDefaultLeverage int

	// SignalBotEnabled gates the signal bot in both binaries: the worker trades confirmed
	// crossovers in each opted-in user's paper futures wallet, and the API mounts
	// /v1/paper/bot. In the worker it needs paper futures, signals and the crossover producer
	// (CheckWorker); the API mounts the routes only with paper futures on too.
	//
	// SignalBotPollInterval is how often the worker reads new signals and reconciles bot
	// orders. SignalBotMaxSignalAge is how old a signal may be and still be traded.
	SignalBotEnabled      bool
	SignalBotPollInterval time.Duration
	SignalBotMaxSignalAge time.Duration

	// MarketStreamEnabled gates the live market stream in both binaries: the worker's focus
	// connection (depth, trades, forming candles for viewed symbols) and the API's
	// `/v1/market/stream` route. It also starts the mini-ticker feed, which the 24h ticker
	// reads, when paper trading is off.
	//
	// MarketStreamMaxSymbols caps how many symbols the worker focuses at once (worker only).
	// MarketStreamMaxPerCaller and MarketStreamMaxStreams cap concurrent streams per caller
	// and per API replica (API only). Both caps are process-local, like the rate limiters.
	MarketStreamEnabled      bool
	MarketStreamMaxSymbols   int
	MarketStreamMaxPerCaller int
	MarketStreamMaxStreams   int
}

// AuthEnabled reports whether the authenticated endpoints can be served.
func (c *Config) AuthEnabled() bool { return c.ClerkSecretKey != "" }

// IsProduction reports whether the process is running in a deployed environment.
func (c *Config) IsProduction() bool { return c.Env == Production }

// CheckWorker reports settings that are valid on their own but contradictory in the worker.
//
// It is separate from Load because the API shares the config but not the producer: the API
// never reads CROSSOVER_ENABLED, so a deployment should not have to set it there for the API
// to start.
func (c *Config) CheckWorker() error {
	if len(c.SignalKinds) > 0 && !c.SignalsEnabled {
		// Kinds are recorded into the feed. With the feed off the worker would start
		// cleanly and run detectors whose output goes nowhere.
		return errors.New("SIGNAL_KINDS names a kind but SIGNALS_ENABLED=false in the worker")
	}
	if c.SignalsEnabled && !c.CrossoverEnabled && len(c.SignalKinds) == 0 {
		// The feed is recorded from the crossover producer or from a named kind. With
		// neither the worker would start cleanly and the feed would stay empty forever.
		return errors.New("SIGNALS_ENABLED=true requires CROSSOVER_ENABLED=true or SIGNAL_KINDS in the worker")
	}
	if c.SignalBotEnabled {
		// The bot trades stored crossovers in the futures wallet: without any of these it
		// would start cleanly and never place an order.
		var missing []string
		for _, dep := range []struct {
			name string
			on   bool
		}{
			{"PAPER_FUTURES_ENABLED", c.PaperFuturesEnabled},
			{"SIGNALS_ENABLED", c.SignalsEnabled},
			{"CROSSOVER_ENABLED", c.CrossoverEnabled},
		} {
			if !dep.on {
				missing = append(missing, dep.name+"=true")
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("SIGNAL_BOT_ENABLED=true requires %s in the worker", strings.Join(missing, ", "))
		}
	}
	return nil
}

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
		slog.Bool("auth_enabled", c.AuthEnabled()),
		slog.Bool("require_auth", c.RequireAuth),
		slog.Int("clerk_authorized_parties", len(c.ClerkAuthorizedParties)),
		slog.Int("admin_user_ids", len(c.AdminUserIDs)),
		slog.Int("account_rate_limit_per_minute", c.AccountRateLimitPerMinute),
		slog.Int64("alert_retention_hours", int64(c.AlertRetention/time.Hour)),
		slog.Int64("watchlist_retention_hours", int64(c.WatchlistRetention/time.Hour)),
		slog.Bool("watchlist_retention_dry_run", c.WatchlistRetentionDryRun),
		slog.Bool("telegram_enabled", c.TelegramEnabled),
		// The token is intentionally not logged: the slog handler in package logging
		// would also redact it under the `telegram_bot_token` key, but emitting the key at
		// all is the leak we are guarding against. A boolean "configured" is enough to
		// diagnose the deployment.
		slog.Bool("telegram_bot_configured", c.TelegramBotToken != ""),
		slog.String("telegram_bot_username", c.TelegramBotUsername),
		slog.Int("telegram_dispatch_rate_per_sec", c.TelegramDispatchRatePerSecond),
		slog.Bool("crossover_enabled", c.CrossoverEnabled),
		slog.Bool("signals_enabled", c.SignalsEnabled),
		slog.Any("signal_kinds", c.SignalKinds),
		slog.Int64("signal_retention_hours", int64(c.SignalRetention/time.Hour)),
		slog.Bool("news_enabled", c.NewsEnabled),
		slog.Any("news_sources", c.NewsSources),
		slog.Int64("news_poll_interval_s", int64(c.NewsPollInterval/time.Second)),
		slog.Int64("news_retention_hours", int64(c.NewsRetention/time.Hour)),
		slog.Bool("paper_trading_enabled", c.PaperTradingEnabled),
		slog.String("paper_starting_balance", c.PaperStartingBalance.String()),
		slog.String("paper_maker_fee", c.PaperMakerFee.String()),
		slog.String("paper_taker_fee", c.PaperTakerFee.String()),
		slog.Int("paper_slippage_bps", c.PaperSlippageBps),
		slog.Int64("paper_price_stale_after_ms", c.PaperPriceStaleAfter.Milliseconds()),
		slog.Int("paper_max_open_orders", c.PaperMaxOpenOrders),
		slog.String("paper_topup_max", c.PaperTopupMax.String()),
		slog.String("paper_balance_cap", c.PaperBalanceCap.String()),
		slog.Bool("paper_futures_enabled", c.PaperFuturesEnabled),
		slog.String("paper_futures_maker_fee", c.PaperFuturesMakerFee.String()),
		slog.String("paper_futures_taker_fee", c.PaperFuturesTakerFee.String()),
		slog.Int("paper_futures_default_leverage", c.PaperFuturesDefaultLeverage),
		slog.Bool("signal_bot_enabled", c.SignalBotEnabled),
		slog.String("signal_bot_poll_interval", c.SignalBotPollInterval.String()),
		slog.String("signal_bot_max_signal_age", c.SignalBotMaxSignalAge.String()),
		slog.Bool("market_stream_enabled", c.MarketStreamEnabled),
		slog.Int("market_stream_max_symbols", c.MarketStreamMaxSymbols),
		slog.Int("market_stream_max_per_caller", c.MarketStreamMaxPerCaller),
		slog.Int("market_stream_max_streams", c.MarketStreamMaxStreams),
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

	// Hosting platforms often inject PORT. Defaulting keeps `go run ./cmd/api` working with no setup.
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

	cfg.MetricsAddr = os.Getenv("METRICS_ADDR")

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

	cfg.AccountRateLimitPerMinute, err = positiveInt(
		"ACCOUNT_RATE_LIMIT_PER_MINUTE", DefaultAccountRateLimitPerMinute)
	if err != nil {
		problems = append(problems, err.Error())
	}

	cfg.AccountRateLimitBurst, err = positiveInt(
		"ACCOUNT_RATE_LIMIT_BURST", DefaultAccountRateLimitBurst)
	if err != nil {
		problems = append(problems, err.Error())
	}

	retentionDays, err := positiveInt("ALERT_RETENTION_DAYS", DefaultAlertRetentionDays)
	if err != nil {
		problems = append(problems, err.Error())
	} else {
		cfg.AlertRetention = time.Duration(retentionDays) * 24 * time.Hour
	}

	// Watchlist retention. Unset is the off switch and the default, so a deployment that
	// upgrades without opting in keeps every watchlist row exactly as it does today.
	cfg.WatchlistRetention, err = optionalDuration("WATCHLIST_RETENTION")
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.WatchlistRetentionDryRun = strings.EqualFold(
		os.Getenv("WATCHLIST_RETENTION_DRY_RUN"), "true")

	// Dry-run without a window is the misconfiguration worth naming: someone meant to size a
	// first sweep and will read "0 rows would be deleted" as good news, when in fact no sweep
	// was ever constructed. We warn rather than refuse, because the safe thing is still what
	// happens.
	if cfg.WatchlistRetentionDryRun && cfg.WatchlistRetention <= 0 {
		fmt.Fprintf(os.Stderr,
			"WARN: WATCHLIST_RETENTION_DRY_RUN=true but WATCHLIST_RETENTION is unset; no sweep will run\n")
	}

	// Telegram delivery. All four settings are optional: an unset bot token is a
	// valid configuration for a deployment that has not yet registered a bot, and the
	// dispatcher binary reacts to an empty token by logging `telegram.disabled` and
	// exiting 0. TELEGRAM_ENABLED=false is the explicit feature-flag off switch used
	// during staged rollouts.
	cfg.TelegramEnabled = strings.EqualFold(os.Getenv("TELEGRAM_ENABLED"), "true")
	cfg.TelegramBotToken = os.Getenv("TELEGRAM_BOT_TOKEN")
	cfg.TelegramBotUsername = strings.TrimPrefix(os.Getenv("TELEGRAM_BOT_USERNAME"), "@")

	telegramRate, err := positiveInt("TELEGRAM_DISPATCH_RATE_PER_SEC", 25)
	if err != nil {
		problems = append(problems, err.Error())
	} else {
		cfg.TelegramDispatchRatePerSecond = telegramRate
	}

	// A non-empty token with TELEGRAM_ENABLED=false is the misconfiguration we want to
	// catch: a token was provisioned but the feature flag is still off, which usually
	// means the deploy order is wrong. We warn rather than refuse so a developer can
	// iterate without restarting the API.
	if cfg.TelegramBotToken != "" && !cfg.TelegramEnabled {
		fmt.Fprintf(os.Stderr,
			"WARN: TELEGRAM_BOT_TOKEN is set but TELEGRAM_ENABLED=false; dispatcher will not send\n")
	}

	// The crossover producer defaults off, so the worker's behaviour is unchanged until a
	// deployment opts in. It is read by cmd/worker only; the API and the dispatcher ignore
	// it.
	cfg.CrossoverEnabled = strings.EqualFold(os.Getenv("CROSSOVER_ENABLED"), "true")

	// Signals default off. The retention window is validated even with the flag off, so a
	// bad value surfaces at deploy time rather than the day the flag is flipped.
	cfg.SignalsEnabled = strings.EqualFold(os.Getenv("SIGNALS_ENABLED"), "true")
	cfg.SignalRetention, err = optionalDuration("SIGNALS_RETENTION")
	switch {
	case err != nil:
		problems = append(problems, err.Error())
	case cfg.SignalRetention == 0:
		cfg.SignalRetention = DefaultSignalRetention
	case cfg.SignalRetention < MinSignalRetention:
		problems = append(problems, fmt.Sprintf(
			"SIGNALS_RETENTION must be at least %s, got %s", MinSignalRetention, cfg.SignalRetention))
	}

	// Signal kinds default to none. The names are validated even with the feed off, so a typo
	// surfaces at deploy time; naming a kind with the feed off is CheckWorker's refusal, since
	// only the worker reads it.
	cfg.SignalKinds, err = signalKinds()
	if err != nil {
		problems = append(problems, err.Error())
	}

	// News feed. Like signals, the settings are validated with the flag off so a typo in
	// NEWS_SOURCES surfaces at deploy time.
	cfg.NewsEnabled = strings.EqualFold(os.Getenv("NEWS_ENABLED"), "true")
	cfg.NewsSources, err = newsSources(cfg.NewsEnabled)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.NewsPollInterval, err = durationAtLeast("NEWS_POLL_INTERVAL", DefaultNewsPollInterval, MinNewsPollInterval)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.NewsRetention, err = durationAtLeast("NEWS_RETENTION", DefaultNewsRetention, MinNewsRetention)
	if err != nil {
		problems = append(problems, err.Error())
	}

	// Paper trading. Every setting has a working default, and the values are validated even
	// with the flag off so a bad setting surfaces at deploy time rather than the day the flag
	// is flipped.
	cfg.PaperTradingEnabled = strings.EqualFold(os.Getenv("PAPER_TRADING_ENABLED"), "true")

	cfg.PaperStartingBalance, err = decimalInRange(
		"PAPER_STARTING_BALANCE", DefaultPaperStartingBalance, decimal.Zero, false, decimal.New(1, 12))
	if err != nil {
		problems = append(problems, err.Error())
	}

	// A fee is a fraction, so 0.1% is written 0.001. The 5% ceiling exists to catch someone
	// writing the percentage instead, which would otherwise quietly charge 10% per trade.
	maxFee := decimal.RequireFromString("0.05")
	cfg.PaperMakerFee, err = decimalInRange("PAPER_MAKER_FEE", DefaultPaperFeeRate, decimal.Zero, true, maxFee)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.PaperTakerFee, err = decimalInRange("PAPER_TAKER_FEE", DefaultPaperFeeRate, decimal.Zero, true, maxFee)
	if err != nil {
		problems = append(problems, err.Error())
	}

	cfg.PaperSlippageBps, err = intInRange("PAPER_SLIPPAGE_BPS", DefaultPaperSlippageBps, 0, 1000)
	if err != nil {
		problems = append(problems, err.Error())
	}

	cfg.PaperPriceStaleAfter, err = optionalDuration("PAPER_PRICE_STALE_AFTER")
	switch {
	case err != nil:
		problems = append(problems, err.Error())
	case cfg.PaperPriceStaleAfter == 0:
		cfg.PaperPriceStaleAfter = DefaultPaperPriceStaleAfter
	}

	cfg.PaperMaxOpenOrders, err = positiveInt("PAPER_MAX_OPEN_ORDERS", DefaultPaperMaxOpenOrders)
	if err != nil {
		problems = append(problems, err.Error())
	}

	// Top-up limits. They share the starting balance's ceiling, which is far inside what
	// NUMERIC(38,18) holds. The cross-checks run only when every value parsed: against the
	// zero a failed parse leaves behind, they would add a second, misleading complaint.
	topupMaxOK, balanceCapOK := true, true
	cfg.PaperTopupMax, err = decimalInRange(
		"PAPER_TOPUP_MAX", DefaultPaperTopupMax, decimal.Zero, false, decimal.New(1, 12))
	if err != nil {
		topupMaxOK = false
		problems = append(problems, err.Error())
	}
	cfg.PaperBalanceCap, err = decimalInRange(
		"PAPER_BALANCE_CAP", DefaultPaperBalanceCap, decimal.Zero, false, decimal.New(1, 12))
	if err != nil {
		balanceCapOK = false
		problems = append(problems, err.Error())
	}
	if balanceCapOK {
		if topupMaxOK && cfg.PaperTopupMax.GreaterThan(cfg.PaperBalanceCap) {
			problems = append(problems, fmt.Sprintf(
				"PAPER_TOPUP_MAX (%s) must not exceed PAPER_BALANCE_CAP (%s)",
				cfg.PaperTopupMax, cfg.PaperBalanceCap))
		}
		// An account that starts at or over the cap could never be topped up, and a reset
		// would restore it to a state the cap already forbids.
		if !cfg.PaperStartingBalance.IsZero() && cfg.PaperStartingBalance.GreaterThanOrEqual(cfg.PaperBalanceCap) {
			problems = append(problems, fmt.Sprintf(
				"PAPER_STARTING_BALANCE (%s) must be below PAPER_BALANCE_CAP (%s)",
				cfg.PaperStartingBalance, cfg.PaperBalanceCap))
		}
	}

	// Paper futures. Validated even with the flag off, like paper trading. The flag cannot be
	// on without paper trading in either binary: the API would mount transfers into a spot
	// account it does not serve, and the worker would liquidate positions nobody can see.
	cfg.PaperFuturesEnabled = strings.EqualFold(os.Getenv("PAPER_FUTURES_ENABLED"), "true")
	if cfg.PaperFuturesEnabled && !cfg.PaperTradingEnabled {
		problems = append(problems, "PAPER_FUTURES_ENABLED=true requires PAPER_TRADING_ENABLED=true")
	}
	cfg.PaperFuturesMakerFee, err = decimalInRange(
		"PAPER_FUTURES_MAKER_FEE", DefaultPaperFuturesMakerFee, decimal.Zero, true, maxFee)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.PaperFuturesTakerFee, err = decimalInRange(
		"PAPER_FUTURES_TAKER_FEE", DefaultPaperFuturesTakerFee, decimal.Zero, true, maxFee)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.PaperFuturesDefaultLeverage, err = intInRange(
		"PAPER_FUTURES_DEFAULT_LEVERAGE", DefaultPaperFuturesLeverage, 1, MaxPaperFuturesLeverage)
	if err != nil {
		problems = append(problems, err.Error())
	}

	// Signal bot. Off by default; the timings are validated even with the flag off.
	cfg.SignalBotEnabled = strings.EqualFold(os.Getenv("SIGNAL_BOT_ENABLED"), "true")
	cfg.SignalBotPollInterval, err = durationAtLeast("SIGNAL_BOT_POLL_INTERVAL", DefaultSignalBotPollInterval, time.Second)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.SignalBotMaxSignalAge, err = durationAtLeast("SIGNAL_BOT_MAX_SIGNAL_AGE", DefaultSignalBotMaxSignalAge, time.Minute)
	if err != nil {
		problems = append(problems, err.Error())
	}

	// Live market stream. Off by default; the caps are validated even with the flag off so a
	// bad value surfaces at deploy time rather than the day the flag is flipped.
	cfg.MarketStreamEnabled = strings.EqualFold(os.Getenv("MARKET_STREAM_ENABLED"), "true")
	cfg.MarketStreamMaxSymbols, err = intInRange(
		"MARKET_STREAM_MAX_SYMBOLS", DefaultMarketStreamMaxSymbols, 1, MaxMarketStreamSymbols)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.MarketStreamMaxPerCaller, err = positiveInt(
		"MARKET_STREAM_MAX_PER_CALLER", DefaultMarketStreamMaxPerCaller)
	if err != nil {
		problems = append(problems, err.Error())
	}
	cfg.MarketStreamMaxStreams, err = positiveInt(
		"MARKET_STREAM_MAX_STREAMS", DefaultMarketStreamMaxStreams)
	if err != nil {
		problems = append(problems, err.Error())
	}

	cfg.ClerkSecretKey = os.Getenv("CLERK_SECRET_KEY")
	cfg.ClerkAuthorizedParties = csvList("CLERK_AUTHORIZED_PARTIES")

	_, adminsSet := os.LookupEnv("ADMIN_USER_IDS")
	cfg.AdminUserIDs = csvList("ADMIN_USER_IDS")
	if !adminsSet && cfg.ClerkSecretKey != "" {
		// The default needs Clerk; a build without it simply has no admin group.
		cfg.AdminUserIDs = append([]string(nil), DefaultAdminUserIDs...)
	}
	for _, id := range cfg.AdminUserIDs {
		if !strings.HasPrefix(id, "user_") {
			problems = append(problems, fmt.Sprintf("ADMIN_USER_IDS entries must be Clerk user ids (user_…), got %q", id))
		}
	}
	if len(cfg.AdminUserIDs) > 0 && cfg.ClerkSecretKey == "" {
		problems = append(problems, "ADMIN_USER_IDS needs CLERK_SECRET_KEY: the admin API verifies sessions and calls Clerk")
	}

	// Required in production only. A developer running the API to work on market data
	// should not have to hold Clerk credentials, and leaving the authenticated endpoints
	// unmounted is honest about what that build can serve — mounting them with no way to
	// verify a token would answer 401 to a correct request and read as a bug in the client.
	if cfg.Env == Production {
		if cfg.ClerkSecretKey == "" {
			problems = append(problems, "CLERK_SECRET_KEY is required in production")
		}
		if len(cfg.ClerkAuthorizedParties) == 0 {
			problems = append(problems,
				"CLERK_AUTHORIZED_PARTIES is required in production: without it a token "+
					"minted for another Clerk application is accepted by this API")
		}
	}

	requireAuth, err := requireAuthSetting(cfg.Env)
	if err != nil {
		problems = append(problems, err.Error())
	} else {
		cfg.RequireAuth = requireAuth
	}

	// Refused rather than downgraded. Serving every endpoint anonymously because the token
	// verifier is missing is the exact failure this setting exists to prevent, and silently
	// opening the API is a worse outcome than refusing to start.
	if cfg.RequireAuth && cfg.ClerkSecretKey == "" {
		problems = append(problems,
			"CLERK_SECRET_KEY is required when REQUIRE_AUTH is set: every endpoint needs a "+
				"verified session and there would be no way to verify one")
	}

	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid configuration:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return cfg, nil
}

// requireAuthSetting resolves REQUIRE_AUTH against the environment's default.
//
// The asymmetry is deliberate. Unset means "whatever this environment should do", an
// explicit true is honoured everywhere so the gate can be exercised locally before it ships,
// and an explicit false in production is an error rather than an instruction: turning the
// whole API anonymous is not something a deployment should be able to do by fat-fingering an
// environment variable.
func requireAuthSetting(env Environment) (bool, error) {
	raw, ok := os.LookupEnv("REQUIRE_AUTH")
	if !ok || strings.TrimSpace(raw) == "" {
		return env == Production, nil
	}

	value, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return env == Production, fmt.Errorf("REQUIRE_AUTH must be a boolean, got %q", raw)
	}
	if !value && env == Production {
		return true, fmt.Errorf(
			"REQUIRE_AUTH must not be false in production: it would serve market data, the " +
				"screener, and every other endpoint to unauthenticated callers")
	}
	return value, nil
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

// csvList reads a comma-separated list, dropping empty entries.
func csvList(key string) []string {
	raw := os.Getenv(key)
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var values []string
	for _, part := range strings.Split(raw, ",") {
		if value := strings.TrimSpace(part); value != "" {
			values = append(values, value)
		}
	}
	return values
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

// optionalDuration reads a Go duration, treating unset as zero rather than as an error.
//
// Zero is a meaningful value for the settings that use this — it is how a window is turned
// off — so only an unparseable or negative value is a problem. A negative window would mean
// a cutoff in the future, which is "delete everything".
// durationAtLeast reads an optional Go duration, defaulting when unset and refusing values
// below minimum.
func durationAtLeast(key string, fallback, minimum time.Duration) (time.Duration, error) {
	value, err := optionalDuration(key)
	switch {
	case err != nil:
		return 0, err
	case value == 0:
		return fallback, nil
	case value < minimum:
		return 0, fmt.Errorf("%s must be at least %s, got %s", key, minimum, value)
	}
	return value, nil
}

// newsSources reads NEWS_SOURCES: a comma list of known source ids, defaulting to all of
// them. An empty list is refused while news is enabled, since the feed would never fill.
// signalKinds parses SIGNAL_KINDS: trimmed, case-insensitive, de-duplicated, in the order
// named. Unset or empty is no kinds. An unknown name is an error naming the variable and the
// name, so a typo cannot silently leave a detector off.
func signalKinds() ([]string, error) {
	var kinds, unknown []string
	seen := map[string]bool{}
	for _, part := range strings.Split(os.Getenv("SIGNAL_KINDS"), ",") {
		kind := strings.ToUpper(strings.TrimSpace(part))
		if kind == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		if !slices.Contains(KnownSignalKinds, kind) {
			unknown = append(unknown, kind)
			continue
		}
		kinds = append(kinds, kind)
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("SIGNAL_KINDS has unknown kind(s) %s; known: %s",
			strings.Join(unknown, ", "), strings.Join(KnownSignalKinds, ", "))
	}
	return kinds, nil
}

func newsSources(enabled bool) ([]string, error) {
	raw, set := os.LookupEnv("NEWS_SOURCES")
	if !set {
		return append([]string(nil), news.SourceIDs...), nil
	}
	var sources []string
	var unknown []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		id := strings.ToLower(strings.TrimSpace(part))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if !news.IsKnownSource(id) {
			unknown = append(unknown, id)
			continue
		}
		sources = append(sources, id)
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("NEWS_SOURCES has unknown source(s) %s; known: %s",
			strings.Join(unknown, ", "), strings.Join(news.SourceIDs, ", "))
	}
	if enabled && len(sources) == 0 {
		return nil, errors.New("NEWS_SOURCES is empty while NEWS_ENABLED=true")
	}
	return sources, nil
}

func optionalDuration(key string) (time.Duration, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a Go duration such as 168h, got %q", key, raw)
	}
	if value < 0 {
		return 0, fmt.Errorf("%s must not be negative, got %q", key, raw)
	}
	return value, nil
}

// decimalInRange reads an optional decimal bounded below by min (inclusive when
// minInclusive) and above by max (inclusive).
func decimalInRange(
	key, fallback string, minimum decimal.Decimal, minInclusive bool, maximum decimal.Decimal,
) (decimal.Decimal, error) {
	raw := getenvDefault(key, fallback)
	value, err := decimal.NewFromString(strings.TrimSpace(raw))
	if err != nil {
		return decimal.Zero, fmt.Errorf("%s must be a decimal number, got %q", key, raw)
	}
	belowMin := value.LessThan(minimum) || (!minInclusive && value.Equal(minimum))
	if belowMin || value.GreaterThan(maximum) {
		bound := ">"
		if minInclusive {
			bound = ">="
		}
		return decimal.Zero, fmt.Errorf("%s must be %s %s and <= %s, got %q", key, bound, minimum, maximum, raw)
	}
	return value, nil
}

// intInRange reads an optional integer within [minimum, maximum]. Unlike positiveInt it
// accepts zero when the range does, because zero slippage is a legitimate setting.
func intInRange(key string, fallback, minimum, maximum int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return 0, fmt.Errorf("%s must be an integer between %d and %d, got %q", key, minimum, maximum, raw)
	}
	return value, nil
}

func getenvDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
