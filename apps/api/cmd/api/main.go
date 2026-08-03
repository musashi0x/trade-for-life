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

	"github.com/musashi0x/trade-for-life/apps/api/internal/accountapi"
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
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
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
	checker.Register(e)

	v1 := httpx.V1(e)
	v1.GET("", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{
			"service": cfg.Service,
			"version": version,
			"api":     httpx.APIVersion,
		})
	})

	// Public market data. The per-address limit is applied to this group only: it exists
	// because these endpoints spend the shared Binance budget for an unauthenticated
	// caller, which is not true of the account-scoped endpoints.
	public := v1.Group("", httpx.RateLimitByAddress(
		httpx.NewRateLimiter(cfg.PublicRateLimitPerMinute, cfg.PublicRateLimitBurst)))

	marketdata.New(marketdata.Options{
		Store:  store.NewMarketStore(db),
		Cache:  klineCache,
		Client: binanceClient,
		Budget: budget,
		Logger: logger,
	}).Register(public)

	// The screener. Public for the same reason the market data is: the results are shared,
	// and a signed-out visitor sees exactly what a signed-in one sees before their own
	// timeframe filter is applied.
	scanapi.New(scanapi.Options{
		Store:  store.NewScanStore(db),
		Logger: logger,
	}).Register(public)

	// Browser error reports. Public for a reason the others do not share: a signed-out
	// visitor is precisely the case where a client-only failure is otherwise invisible, so
	// requiring a session would blind the endpoint to the reports worth having. Identity is
	// attached when the request carries a verifiable one and never taken from the body.
	var clientErrorAuth *clienterrors.AuthOptions
	if cfg.AuthEnabled() {
		clientErrorAuth = &clienterrors.AuthOptions{
			AuthorizedParties: cfg.ClerkAuthorizedParties,
		}
	}
	clienterrors.New(clienterrors.Options{
		Logger: logger,
		Auth:   clientErrorAuth,
	}).Register(public)

	// Account-scoped endpoints. Mounted only when Clerk is configured: mounting them
	// without a way to verify a token would answer 401 to a correct request, which reads as
	// a bug in the client rather than as a misconfigured server.
	if cfg.AuthEnabled() {
		clerk.SetKey(cfg.ClerkSecretKey)

		authenticated := v1.Group("",
			auth.Middleware(auth.Options{
				AuthorizedParties: cfg.ClerkAuthorizedParties,
				Logger:            logger,
			}),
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

		accountapi.New(accountapi.Options{
			Store:  store.NewAccountStore(db),
			Logger: logger,
		}).Register(authenticated)

		alertapi.New(alertapi.Options{
			Store:  alertStore,
			Logger: logger,
		}).Register(authenticated)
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
