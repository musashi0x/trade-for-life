// Command api serves the HTTP API.
//
// It is stateless and scales horizontally. The market-data ingestion and scan loop live in
// cmd/worker, which is deliberately single-instance — see the design notes in
// openspec/changes/backend-platform-foundation/design.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/clerk/clerk-sdk-go/v2"
	"github.com/labstack/echo/v4"
	redisclient "github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/accountapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/adminapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/alertapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/cache"
	"github.com/musashi0x/trade-for-life/apps/api/internal/clienterrors"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/health"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketdata"
	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
	"github.com/musashi0x/trade-for-life/apps/api/internal/newsapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbotapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegramapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/watchlistapi"
)

const serviceName = "api"

// shutdownTimeout bounds how long in-flight requests get to finish once a signal arrives.
const shutdownTimeout = 20 * time.Second

// version is stamped at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(); err != nil {
		// Configuration and startup failures happen before the logger exists, or because
		// the logger's dependencies are what failed, so this goes to stderr plainly.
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

	// Signals cancel the root context, which unwinds every dependency in reverse order.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.MetricsAddr != "" {
		go httpx.ServeMetrics(ctx, cfg.MetricsAddr, logger)
	}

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

	// The API reads the shared budget and cache rather than owning them: the worker fills
	// the cache and spends most of the weight, and these give an API replica a way to serve
	// a series the worker has not cached yet without going around the shared budget.
	budget := binance.NewBudget(redis.Client, binance.BudgetOptions{Logger: logger})
	klineCache := binance.NewKlineCache(redis.Client, logger, time.Now)
	binanceClient := binance.NewClient(binance.ClientOptions{Budget: budget, Logger: logger})

	// Shared between the endpoints that read history and the sweeper that bounds it.
	alertStore := store.NewAlertStore(db)

	e := httpx.NewEcho(logger)

	// Applied above every route, including the probes: a browser preflight for a versioned
	// endpoint must not depend on which group the endpoint lives in.
	e.Use(httpx.CORS(cfg.WebOrigins))
	if len(cfg.WebOrigins) == 0 {
		logger.Warn("no web origins configured; browser requests will be refused",
			slog.String("variable", "WEB_ORIGINS"))
	}

	checker := health.New(cfg.Service, version,
		health.Check{Name: "postgres", Probe: db.Ping},
		health.Check{Name: "redis", Probe: redis.Ping},
	).WithDegradations(
		// Neither fails readiness: both describe a process that is still serving, just
		// spending more upstream weight to do it.
		health.Degradation{
			Name:     marketdata.DegradationKlineCache,
			Degraded: klineCache.Degraded,
		},
		health.Degradation{
			Name:     marketdata.DegradationWeightBudget,
			Degraded: budget.Degraded,
		},
	)
	// One price store serves both the readiness detail and the paper endpoints. It is only
	// built when the feature is on, so a deployment with the flag off carries no trace of it.
	// The worker runs the mini-ticker feed when either flag is on, so the 24h ticker hash
	// the header strip reads exists under the same condition.
	priceFeedRunning := cfg.PaperTradingEnabled || cfg.MarketStreamEnabled
	var priceStore *prices.Store
	if priceFeedRunning {
		priceStore = prices.NewStore(redis.Client, time.Now)
	}
	if cfg.PaperTradingEnabled {
		checker.WithDegradations(priceFeedDegradation(priceStore, cfg.PaperPriceStaleAfter))
	}
	// Paper futures reads the worker's futures hashes. Built once and shared by the public
	// premium-index route and the authenticated routes; absent while the flag is off, so both
	// answer 404 and the readiness probe carries no futures line.
	var futuresHandlers *paperapi.FuturesHandlers
	if cfg.PaperFuturesEnabled {
		futuresPrices := prices.NewFuturesStore(redis.Client, time.Now)
		checker.WithDegradations(health.Degradation{
			Name: prices.DegradationFuturesPriceFeed,
			DegradedContext: func(ctx context.Context) bool {
				return futuresPrices.FeedDegraded(ctx, cfg.PaperPriceStaleAfter)
			},
		})
		futuresHandlers = paperapi.NewFutures(paperapi.FuturesOptions{
			Store:     store.NewPaperFuturesStore(db),
			Prices:    futuresPrices,
			Publisher: paperapi.NewFuturesBusPublisher(redis.Client),
			Config:    paperapi.FuturesConfigFrom(cfg),
			Logger:    logger,
		})
	}
	checker.Register(e)

	v1 := httpx.V1(e)
	v1.GET("", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{
			"service": cfg.Service,
			"version": version,
			"api":     httpx.APIVersion,
		})
	})

	// Clerk's key is set before any group is built, because the session requirement can now
	// apply to the market-data group as well as to the account one.
	if cfg.AuthEnabled() {
		clerk.SetKey(cfg.ClerkSecretKey)
	}

	sessionRequired := auth.Middleware(auth.Options{
		AuthorizedParties: cfg.ClerkAuthorizedParties,
		Logger:            logger,
	})

	// Market data and the screener. The per-address limit is applied to this group only: it
	// exists because these endpoints spend the shared Binance budget on the caller's behalf,
	// which is not true of the account-scoped endpoints.
	//
	// Whether the group is reachable without a session is a deployment decision, not a
	// property of the data: config.RequireAuth is true in production and false in
	// development, so a developer runs the API with no Clerk credentials while a deployment
	// serves nothing to a caller it cannot identify.
	publicMiddleware := []echo.MiddlewareFunc{
		// Verified accounts are skipped, not keyed under an empty string: an empty key
		// would put every signed-in user in one bucket, so one legitimate scan sweep would
		// throttle every other signed-in browser. The address limit still covers
		// unauthenticated callers, which is the case the limit exists to bound.
		rateLimitByAddressExceptAccount(
			httpx.NewRateLimiter(cfg.PublicRateLimitPerMinute, cfg.PublicRateLimitBurst)),
	}
	if cfg.RequireAuth {
		// Verification runs first: an unauthenticated caller should not be able to consume
		// an address's rate-limit allowance on requests that were never going to be served.
		publicMiddleware = append([]echo.MiddlewareFunc{sessionRequired}, publicMiddleware...)
	}
	public := v1.Group("", publicMiddleware...)

	marketdata.New(marketdata.Options{
		Store:  store.NewMarketStore(db),
		Cache:  klineCache,
		Client: binanceClient,
		Budget: budget,
		Logger: logger,
	}).Register(public)

	// The screener. It shares the market-data group's access rule for the same reason it
	// shares its rate limit: the rows are computed once and served to everyone, so there is
	// no case where one of the two is readable and the other is not.
	scanapi.New(scanapi.Options{
		Store:  store.NewScanStore(db),
		Logger: logger,
	}).Register(public)

	// The signals feed. Public for the screener's reason: one recorded set served to
	// everyone. Not mounted when the flag is off, so the 404 tells the page the feature is
	// disabled rather than empty.
	if cfg.SignalsEnabled {
		signalapi.New(signalapi.Options{
			Store:  store.NewSignalStore(db),
			Logger: logger,
		}).Register(public)
	}

	// The news feed, on the same terms as signals: public, and absent while the flag is off.
	if cfg.NewsEnabled {
		newsapi.New(newsapi.Options{
			Store:  store.NewNewsStore(db),
			Logger: logger,
		}).Register(public)
	}

	// The futures premium index (mark, index, funding) and the perpetuals' candle series are
	// public for the screener's reason. The klines route is /v1/klines over the futures
	// universe: its own REST client and weight budget (Binance counts futures weight apart
	// from spot) and its own cache namespace, since BTCUSDT names a series on both markets.
	if futuresHandlers != nil {
		futuresHandlers.RegisterPublic(public)
		marketdata.NewFuturesKlines(marketdata.FuturesKlinesOptions{
			Store: store.NewFuturesSymbolStore(db),
			Cache: binance.NewKlineCacheWithOptions(binance.KlineCacheOptions{
				Redis: redis.Client, Logger: logger, KeyPrefix: binance.FuturesKlineCacheKeyPrefix,
			}),
			Client: binance.NewFuturesClient(binance.ClientOptions{
				Budget: binance.NewBudget(redis.Client, binance.BudgetOptions{
					KeyPrefix: binance.FuturesBudgetKeyPrefix,
					Ceiling:   binance.FuturesWeightSafetyCeiling,
					Logger:    logger,
				}),
				Logger: logger,
			}),
			Logger: logger,
		}).Register(public)
	}

	// The busiest pairs' 24h windows, for the header strip. Public for the screener's
	// reason, and absent (404) when no price feed fills the hash.
	if priceFeedRunning {
		marketstream.NewTickersHandler(priceStore).Register(public)
	}

	// The live market stream: book, trades, forming candle, and 24h ticker for one symbol
	// over SSE. It shares the public group's access rule and address limit, and is mounted
	// only when its flag is on, so with the flag off the path answers 404. The hub stops with
	// the root context, which ends every stream before Shutdown starts waiting.
	marketStream := mountMarketStream(public, cfg.MarketStreamEnabled, func() *marketstream.Handler {
		hub := marketstream.NewHub(marketstream.HubOptions{Redis: redis.Client, Logger: logger})
		go hub.Run(ctx)
		checker.WithDegradations(marketStreamDegradation(redis.Client, marketstream.SpotKeys))
		return marketstream.NewHandler(marketstream.HandlerOptions{
			Hub:          hub,
			Eligibility:  store.NewMarketStore(db),
			MaxPerCaller: cfg.MarketStreamMaxPerCaller,
			MaxStreams:   cfg.MarketStreamMaxStreams,
			Logger:       logger,
		})
	})

	// The futures twin at /v1/futures/market/stream: the same events from the worker's
	// futures namespace (tfl:fmd:*, tfl:ft24), eligible over the futures universe. It needs
	// both flags; its stream caps are the spot values with separate counters.
	futuresMarketStream := mountMarketStream(public, cfg.MarketStreamEnabled && cfg.PaperFuturesEnabled,
		func() *marketstream.Handler {
			hub := marketstream.NewHub(marketstream.HubOptions{
				Redis: redis.Client, Logger: logger, Keys: marketstream.FuturesKeys,
			})
			go hub.Run(ctx)
			checker.WithDegradations(marketStreamDegradation(redis.Client, marketstream.FuturesKeys))
			return marketstream.NewHandler(marketstream.HandlerOptions{
				Hub:          hub,
				Eligibility:  store.NewFuturesSymbolStore(db),
				MaxPerCaller: cfg.MarketStreamMaxPerCaller,
				MaxStreams:   cfg.MarketStreamMaxStreams,
				Logger:       logger,
				Path:         "/futures/market/stream",
			})
		})

	// Browser error reports. Reachable without a session even when RequireAuth is set, for a
	// reason the other endpoints do not share: a signed-out visitor is precisely the case
	// where a client-only failure is otherwise invisible, and the sign-in page itself is the
	// page most worth hearing about. It discloses nothing — it only accepts a report — and
	// identity is attached when the request carries a verifiable one, never taken from the
	// body. It keeps the per-address limit, which is what bounds an anonymous writer.
	reports := v1.Group("", httpx.RateLimitByAddress(
		httpx.NewRateLimiter(cfg.PublicRateLimitPerMinute, cfg.PublicRateLimitBurst)))

	var clientErrorAuth *clienterrors.AuthOptions
	if cfg.AuthEnabled() {
		clientErrorAuth = &clienterrors.AuthOptions{
			AuthorizedParties: cfg.ClerkAuthorizedParties,
		}
	}
	clienterrors.New(clienterrors.Options{
		Logger: logger,
		Auth:   clientErrorAuth,
	}).Register(reports)

	// Account-scoped endpoints. Mounted only when Clerk is configured: mounting them
	// without a way to verify a token would answer 401 to a correct request, which reads as
	// a bug in the client rather than as a misconfigured server.
	if cfg.AuthEnabled() {
		authenticated := v1.Group("",
			sessionRequired,
			// Keyed by the verified account, so one account spread across many addresses is
			// still limited and an office behind one NAT is not limited as one caller. It
			// runs after verification for the same reason: the key has to be one the caller
			// cannot choose.
			httpx.RateLimitByKey(
				httpx.NewRateLimiter(cfg.AccountRateLimitPerMinute, cfg.AccountRateLimitBurst),
				func(c echo.Context) string {
					owner, _ := auth.OwnerFromContext(c.Request().Context())
					return owner
				},
			),
		)

		// Handlers the admin API reuses under a swapped owner are kept, not just registered.
		var reused adminapi.Reused

		reused.Account = accountapi.New(accountapi.Options{
			Store:  store.NewAccountStore(db),
			Logger: logger,
			// The same window the sweeper runs on, so the expiry a row reports is the one
			// that will actually delete it.
			Retention: cfg.WatchlistRetention,
		})
		reused.Account.Register(authenticated)

		alertapi.New(alertapi.Options{
			Store:  alertStore,
			Logger: logger,
		}).Register(authenticated)

		// Telegram settings. Mounted under the same authenticated
		// group as the rest of the per-account endpoints. The
		// dispatcher's BotName is just a string the handler reads
		// when building the deep link response; the bot's
		// long-poll goroutine lives in cmd/telegram-dispatcher, not
		// here, so this API process never calls Telegram itself
		// except for the BotName() lookup.
		//
		// When TELEGRAM_ENABLED is false the handlers return 503 on
		// every endpoint, which is the documented rollout posture
		// for environments that have not yet been registered with
		// BotFather.
		tgRdbOpts, err := redisclient.ParseURL(cfg.RedisURL)
		if err != nil {
			return fmt.Errorf("parse REDIS_URL for telegram token store: %w", err)
		}
		tgRdb := redisclient.NewClient(tgRdbOpts)
		defer func() { _ = tgRdb.Close() }()
		tgTokens := telegram.NewTokenStore(tgRdb)
		tgAccountStore := store.NewAccountStore(db)
		// apiBot is a stub that only serves BotName(); the real Bot
		// lives in cmd/telegram-dispatcher. The handler's BotNamer
		// interface does not require the long-poll machinery.
		apiBot := &apiBotNameOnly{name: cfg.TelegramBotUsername}
		reused.Telegram = telegramapi.New(telegramapi.Options{
			Store:   &telegramStoreAdapter{tg: store.NewTelegramStore(dbgen.New(db.Pool)), account: tgAccountStore},
			Tokens:  tgTokens,
			Bot:     apiBot,
			Enabled: cfg.TelegramEnabled,
			Logger:  logger,
		})
		reused.Telegram.Register(authenticated)

		// Paper trading. Mounted on the same authenticated group, so it inherits Clerk
		// verification and the per-account rate limiter, and only when the flag is on.
		reused.Paper = mountPaperTrading(authenticated, cfg.PaperTradingEnabled, func() *paperapi.Handlers {
			return paperapi.New(paperapi.Options{
				Store:     store.NewPaperStore(db),
				Symbols:   dbgen.New(db.Pool),
				Prices:    priceStore,
				Publisher: paperapi.NewBusPublisher(redis.Client),
				Config:    paperapi.ConfigFrom(cfg),
				Logger:    logger,
			})
		})
		// Paper futures, on the same group and terms, only with its own flag on.
		if futuresHandlers != nil {
			futuresHandlers.Register(authenticated)
			reused.Futures = futuresHandlers
		}
		// The signal bot trades in the futures wallet, so its routes need both flags; off,
		// /v1/paper/bot is a 404 and the web hides the tab.
		if cfg.SignalBotEnabled && cfg.PaperFuturesEnabled {
			signalBots := store.NewSignalBotStore(db)
			reused.Bot = signalbotapi.New(signalbotapi.Options{
				Store:    signalBots,
				Accounts: store.NewAccountStore(db),
				// Backtests price on public mark-price candles, spent from the shared futures
				// budget (the window lives in Redis, so this client shares it).
				Backtest: &signalbotapi.BacktestOptions{
					Signals: signalBots,
					Rules:   store.NewPaperFuturesStore(db),
					Redis:   redis.Client,
					Candles: binance.NewFuturesClient(binance.ClientOptions{
						Budget: binance.NewBudget(redis.Client, binance.BudgetOptions{
							KeyPrefix: binance.FuturesBudgetKeyPrefix,
							Ceiling:   binance.FuturesWeightSafetyCeiling,
							Logger:    logger,
						}),
						Logger: logger,
					}),
					Fees: paperapi.FuturesConfigFrom(cfg).Fees,
				},
				Logger: logger,
			})
			reused.Bot.Register(authenticated)
		}

		// The admin dashboard. Unmounted without an allowlist, so /v1/admin is a 404 for
		// everyone, the same as an unknown route.
		if len(cfg.AdminUserIDs) > 0 {
			adminapi.New(adminapi.Options{
				AdminIDs: cfg.AdminUserIDs,
				Store:    store.NewAdminStore(db),
				Clerk:    adminapi.ClerkDirectory{},
				Reused:   reused,
				Logger:   logger,
			}).Register(authenticated)
		}
	} else {
		logger.Warn("clerk is not configured; account endpoints are not mounted",
			slog.String("variable", "CLERK_SECRET_KEY"))
	}

	// Alert retention. It runs here rather than in the worker because the API is the process
	// that is always up, and the sweep is an idempotent DELETE that does not need the
	// worker's exclusivity — replicas coordinate through an advisory lock in the store. It
	// is unconditional: the table grows whether or not this build serves the endpoints that
	// read it.
	sweeper, err := alertapi.NewSweeper(alertapi.SweeperOptions{
		Pruner:    alertStore,
		Retention: cfg.AlertRetention,
		Logger:    logger,
	})
	if err != nil {
		return err
	}
	go func() {
		if err := sweeper.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Warn("alert retention stopped", slog.String("error", err.Error()))
		}
	}()

	// Watchlist retention, beside the alert sweep and for the same reasons. Unlike it, this
	// one is conditional: it deletes rows a user added by hand, so a deployment that has not
	// asked for expiry keeps every row forever, which is what it does today.
	if cfg.WatchlistRetention > 0 {
		watchlistStore := store.NewAccountStore(db)
		watchlistSweeper, err := watchlistapi.NewSweeper(watchlistapi.SweeperOptions{
			Pruner:    watchlistStore,
			Counter:   watchlistStore,
			Retention: cfg.WatchlistRetention,
			DryRun:    cfg.WatchlistRetentionDryRun,
			Logger:    logger,
		})
		if err != nil {
			return err
		}
		logger.Info("watchlist retention enabled",
			slog.Int64("retention_hours", int64(cfg.WatchlistRetention/time.Hour)),
			slog.Bool("dry_run", cfg.WatchlistRetentionDryRun),
		)
		go func() {
			if err := watchlistSweeper.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Warn("watchlist retention stopped", slog.String("error", err.Error()))
			}
		}()
	} else {
		// Said out loud because the failure it guards against is silent: a deployment that
		// believes expiry is on and never sees a sweep line has no other way to tell that the
		// variable never reached the process.
		logger.Info("watchlist retention is off; watchlist rows never expire",
			slog.String("enable_with", "WATCHLIST_RETENTION"))
	}

	server := &http.Server{
		Addr:    fmt.Sprintf(":%d", cfg.Port),
		Handler: e,
		// Bounded timeouts keep a slow or stalled client from holding a connection open
		// indefinitely. ReadHeaderTimeout in particular is the Slowloris guard.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	// Shutdown waits for active requests, and a stream never ends on its own.
	for _, stream := range []*marketstream.Handler{marketStream, futuresMarketStream} {
		if stream != nil {
			server.RegisterOnShutdown(stream.Shutdown)
		}
	}

	errs := make(chan error, 1)
	go func() {
		logger.Info("listening", slog.Int("port", cfg.Port))
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()

	select {
	case err := <-errs:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	// Stop accepting new connections, then give in-flight requests a bounded grace period.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}

	logger.Info("stopped")
	return nil
}

// apiBotNameOnly satisfies the telegramapi.BotNamer interface with
// just the @handle. The real Telegram Bot — which holds the long-poll
// loop, the link-flow handler, and the SendMessage calls — lives in
// cmd/telegram-dispatcher. The API process only needs the name to
// build the deep link response.
type apiBotNameOnly struct{ name string }

func (b *apiBotNameOnly) BotName() string { return b.name }

// telegramStoreAdapter wraps *store.TelegramStore with the
// telegramapi.Store interface. EnsureUserSettings is on the account
// store, not the Telegram store, so the adapter holds both and the
// call lands on the account store.
type telegramStoreAdapter struct {
	tg      *store.TelegramStore
	account *store.AccountStore
}

func (a *telegramStoreAdapter) GetLink(ctx context.Context, userID string) (*store.TelegramLink, error) {
	return a.tg.GetLink(ctx, userID)
}

func (a *telegramStoreAdapter) MintLinkToken(ctx context.Context, userID, token string) error {
	return a.tg.MintLinkToken(ctx, userID, token)
}

func (a *telegramStoreAdapter) RevokeLink(ctx context.Context, userID string) error {
	return a.tg.RevokeLink(ctx, userID)
}

func (a *telegramStoreAdapter) ListOptOut(ctx context.Context, userID string) ([]string, error) {
	return a.tg.ListOptOut(ctx, userID)
}

func (a *telegramStoreAdapter) ReplaceOptOut(ctx context.Context, userID string, symbols []string) error {
	return a.tg.ReplaceOptOut(ctx, userID, symbols)
}

func (a *telegramStoreAdapter) GetWatchlistDirection(ctx context.Context, userID, symbol string) (string, error) {
	return a.tg.GetWatchlistDirection(ctx, userID, symbol)
}

func (a *telegramStoreAdapter) SetWatchlistDirection(ctx context.Context, userID, symbol, direction string) error {
	return a.tg.SetWatchlistDirection(ctx, userID, symbol, direction)
}

func (a *telegramStoreAdapter) IsWatchlistSymbol(ctx context.Context, userID, symbol string) (bool, error) {
	return a.tg.IsWatchlistSymbol(ctx, userID, symbol)
}

func (a *telegramStoreAdapter) EnsureUserSettings(ctx context.Context, userID string) error {
	return a.account.EnsureUserSettings(ctx, userID)
}

// mountPaperTrading registers the /v1/paper routes on the authenticated group when enabled.
//
// With the flag off nothing is registered and build is never called, so the paths fall
// through to Echo's router and answer 404 in the standard error envelope, and no paper
// dependency is constructed. It reports whether it mounted, for the startup log and tests.
func mountPaperTrading(g *echo.Group, enabled bool, build func() *paperapi.Handlers) *paperapi.Handlers {
	if !enabled {
		return nil
	}
	h := build()
	h.Register(g)
	return h
}

// rateLimitByAddressExceptAccount applies the per-address limit only to a caller that has
// no verified account.
//
// The limiter exists to bound the shared Binance weight budget one caller can spend. A
// signed-in user is identified, so the per-account limit on the authenticated group is what
// bounds their share; layering an address limit on top means a user opening several tabs
// shares one bucket and a user behind a residential NAT is throttled by their neighbour.
// Skipping rather than keying under the account here also avoids the trap that bit the
// per-account limiter on the report endpoint — an empty key would put every signed-in
// caller in one bucket.
//
// Requires `sessionRequired` to have already populated the request context when
// `cfg.RequireAuth` is true, which is the order `publicMiddleware` wires.
func rateLimitByAddressExceptAccount(limiter *httpx.RateLimiter) echo.MiddlewareFunc {
	// Weighted by symbol count so a batch read pays for the series it asks for; every
	// single-symbol or symbol-less public request still costs one token.
	limited := httpx.RateLimitByAddressCost(limiter, marketdata.RequestCost)

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if _, ok := auth.OwnerFromContext(c.Request().Context()); ok {
				return next(c)
			}
			return limited(next)(c)
		}
	}
}

// priceFeedDegradation reports the worker's price feed on this replica's readiness probe.
//
// The feed runs in the worker, but only the API serves /readyz, so freshness is read from
// the timestamp the worker writes to Redis with every batch. A stale feed is a degradation
// and not a readiness failure: every endpoint except paper market orders still works, and
// those refuse on their own with a stale-price error. Pulling the replica out of rotation
// would take the whole API down for a condition only one feature depends on.
func priceFeedDegradation(store *prices.Store, staleAfter time.Duration) health.Degradation {
	return health.Degradation{
		Name: prices.DegradationPriceFeed,
		DegradedContext: func(ctx context.Context) bool {
			return store.FeedDegraded(ctx, staleAfter)
		},
	}
}

// mountMarketStream registers the SSE route on the public group when enabled, and returns
// the handler so the server can end its streams on shutdown. With the flag off build is never
// called, nothing is constructed, and the path answers 404 in the standard envelope.
func mountMarketStream(g *echo.Group, enabled bool, build func() *marketstream.Handler) *marketstream.Handler {
	if !enabled {
		return nil
	}
	handler := build()
	handler.Register(g)
	return handler
}

// marketStreamDegradation reports one market's worker focus stream on this replica's readiness
// probe, read from the heartbeat the worker writes with every publish (or every idle poll,
// when nobody is viewing anything). Like the price feed it is a degradation, not a failure:
// trading and every other endpoint still work while the live book is stale.
func marketStreamDegradation(client *redisclient.Client, keys marketstream.Keys) health.Degradation {
	return health.Degradation{
		Name: keys.DegradationName,
		DegradedContext: func(ctx context.Context) bool {
			return keys.FocusDegraded(ctx, client, time.Now(), marketstream.StaleAfter)
		},
	}
}
