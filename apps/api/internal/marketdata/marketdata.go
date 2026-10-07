// Package marketdata serves the public market-data endpoints.
//
// These are the endpoints that replace the web app's own Binance proxy: the browser asks
// this API for the universe and for candle series, and never talks to the exchange. That is
// what decouples client count from upstream load — a hundred clients asking for the same
// series inside one candle produce at most one Binance request.
package marketdata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// defaultUniverseLimit caps an unbounded universe request. The full eligible set is a few
// hundred pairs, so this is a guard rather than pagination.
const defaultUniverseLimit = 1000

// Store is the read surface these endpoints need.
type Store interface {
	Universe(ctx context.Context, minQuoteVolume float64, limit int) ([]binance.SymbolInfo, time.Time, error)
	IsEligible(ctx context.Context, symbol string) (bool, error)
	// EligibleAmong answers IsEligible for a whole batch in one query.
	EligibleAmong(ctx context.Context, symbols []string) (map[string]struct{}, error)
}

// KlineFetcher fetches a closed-candle series upstream: *binance.Client for spot,
// *binance.FuturesClient for perpetuals.
type KlineFetcher interface {
	FetchKlines(ctx context.Context, symbol string, timeframe indicators.Timeframe) ([]indicators.Candle, error)
}

// Options configures the handlers.
type Options struct {
	Store  Store
	Cache  *binance.KlineCache
	Client *binance.Client
	Budget *binance.Budget
	Logger *slog.Logger
	// BatchMissWait bounds how long a batch request waits on upstream misses. Zero takes
	// DefaultBatchMissWait.
	BatchMissWait time.Duration
}

// Handlers serves the public market-data endpoints.
type Handlers struct {
	store Store
	// isEligible decides whether a cache miss may become an upstream request. It is the
	// store's IsEligible for spot and the futures universe's for FuturesKlines.
	isEligible func(ctx context.Context, symbol string) (bool, error)
	cache      *binance.KlineCache
	client     KlineFetcher
	budget     *binance.Budget
	logger     *slog.Logger

	// fetches collapses concurrent misses for the same series into one upstream request.
	// Without it, the hundred-clients-one-candle case becomes a hundred Binance requests
	// whenever they arrive together rather than in sequence.
	fetches singleflight.Group

	batchMissWait time.Duration
}

// New builds the handlers.
func New(opts Options) *Handlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.BatchMissWait <= 0 {
		opts.BatchMissWait = DefaultBatchMissWait
	}
	h := &Handlers{
		store:         opts.Store,
		cache:         opts.Cache,
		client:        opts.Client,
		budget:        opts.Budget,
		logger:        opts.Logger,
		batchMissWait: opts.BatchMissWait,
	}
	if opts.Store != nil {
		h.isEligible = opts.Store.IsEligible
	}
	return h
}

// Register mounts the endpoints on the versioned group.
func (h *Handlers) Register(g *echo.Group) {
	g.GET("/universe", h.Universe)
	g.GET("/klines", h.Klines)
	// Gzip on this route only: a full batch is around a megabyte of candle JSON, which
	// compresses by close to an order of magnitude, while every other response is small.
	g.GET("/klines/batch", h.KlinesBatch, middleware.Gzip())
	g.GET("/status", h.Status)
}

// UniverseResponse is the shape of GET /v1/universe.
type UniverseResponse struct {
	Symbols []binance.SymbolInfo `json:"symbols"`
	Count   int                  `json:"count"`
	// UpdatedAt is when the snapshot was last refreshed by the ingestion worker, so a
	// client can tell a live universe from one frozen by a stalled worker.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
}

// Universe serves the filtered symbol universe from the stored snapshot.
//
// It reads Postgres rather than Binance: the worker owns discovery, and having every API
// replica refresh its own would multiply upstream weight by the replica count.
func (h *Handlers) Universe(c echo.Context) error {
	ctx := c.Request().Context()

	minQuoteVolume, err := floatParam(c, "minQuoteVolume", 0)
	if err != nil {
		return err
	}
	limit, err := intParam(c, "limit", defaultUniverseLimit)
	if err != nil {
		return err
	}
	if limit > defaultUniverseLimit {
		limit = defaultUniverseLimit
	}

	universe, updatedAt, err := h.store.Universe(ctx, minQuoteVolume, limit)
	if err != nil {
		return httpx.Internal(err)
	}

	return c.JSON(http.StatusOK, UniverseResponse{
		Symbols:   universe,
		Count:     len(universe),
		UpdatedAt: updatedAt,
	})
}

// KlinesResponse is the shape of GET /v1/klines.
type KlinesResponse struct {
	Symbol    string               `json:"symbol"`
	Timeframe indicators.Timeframe `json:"timeframe"`
	Candles   []indicators.Candle  `json:"candles"`
	// Cached reports whether the series was served from the shared cache. It exists so the
	// cache-hit ratio is observable from the outside rather than only in the logs.
	Cached bool `json:"cached"`
}

// Klines serves a closed-candle series, from the shared cache when it is fresh and from
// Binance within the weight budget when it is not.
func (h *Handlers) Klines(c echo.Context) error {
	ctx := c.Request().Context()

	symbol, err := symbolParam(c)
	if err != nil {
		return err
	}
	timeframe, err := timeframeParam(c)
	if err != nil {
		return err
	}

	if candles, ok := h.cache.Get(ctx, symbol, timeframe); ok {
		return c.JSON(http.StatusOK, KlinesResponse{
			Symbol: symbol, Timeframe: timeframe, Candles: candles, Cached: true,
		})
	}

	// Eligibility is checked only on a miss, so the common path costs no query. An unknown
	// symbol is refused here rather than forwarded: turning an arbitrary request parameter
	// into upstream weight is exactly what the shared budget cannot afford.
	eligible, err := h.isEligible(ctx, symbol)
	if err != nil {
		return httpx.Internal(err)
	}
	if !eligible {
		return httpx.NotFound("unknown or ineligible symbol").WithDetail("symbol", symbol)
	}

	candles, err := h.fetch(ctx, symbol, timeframe)
	if err != nil {
		if ctx.Err() != nil {
			// The client left. The fetch carries on and lands in the cache for the next caller.
			return ctx.Err()
		}
		return upstreamError(err)
	}

	return c.JSON(http.StatusOK, KlinesResponse{
		Symbol: symbol, Timeframe: timeframe, Candles: candles, Cached: false,
	})
}

// upstreamFetchTimeout bounds one upstream fetch, including its wait on the weight budget.
// The fetch runs detached from its callers, so this is what guarantees it ends.
const upstreamFetchTimeout = 60 * time.Second

// fetch retrieves a series upstream, collapsing concurrent requests for the same series.
//
// The upstream call runs detached from the caller. A caller that stops waiting (a client
// that disconnects, a batch whose wait ran out) returns at once, while the fetch finishes
// and lands in the cache for the next request. Tied to the caller, one cancellation threw
// away weight the budget had already spent and failed every request sharing the flight.
func (h *Handlers) fetch(
	ctx context.Context, symbol string, timeframe indicators.Timeframe,
) ([]indicators.Candle, error) {
	key := symbol + ":" + string(timeframe)

	flight := h.fetches.DoChan(key, func() (any, error) {
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamFetchTimeout)
		defer cancel()

		// A second check inside the flight: the request this one is sharing with may have
		// just populated the cache.
		if cached, ok := h.cache.Get(flightCtx, symbol, timeframe); ok {
			return cached, nil
		}
		candles, err := h.client.FetchKlines(flightCtx, symbol, timeframe)
		if err != nil {
			return nil, err
		}
		h.cache.Put(flightCtx, symbol, timeframe, candles)

		// Debug rather than info: a miss is normal at every candle close, and a line per
		// series across the universe would be the largest source of volume in the process.
		h.logger.Debug("served a kline series from upstream",
			slog.String("symbol", symbol),
			slog.String("timeframe", string(timeframe)),
			slog.Int("candles", len(candles)),
		)
		return candles, nil
	})

	select {
	case result := <-flight:
		if result.Err != nil {
			return nil, result.Err
		}
		return result.Val.([]indicators.Candle), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// MaxBatchSymbols caps the distinct symbols in one batch request. The full universe across
// five timeframes is about 2,200 series, so this is ~45 requests for a cold sweep, while
// bounding both the response size and how many upstream misses one request can cause.
const MaxBatchSymbols = 50

// batchSymbolsPerToken is how many symbols one rate-limit token buys.
const batchSymbolsPerToken = 10

// batchFetchConcurrency bounds the upstream misses one batch has in flight. The shared
// weight budget is the real ceiling; this keeps one batch from queueing fifty requests on
// it at once.
const batchFetchConcurrency = 4

// DefaultBatchMissWait is how long a batch waits on upstream misses before answering with
// what it has. A cold cache can queue fifty fetches behind the shared weight budget; a
// request that waited for all of them held the client for minutes.
const DefaultBatchMissWait = 5 * time.Second

// batchPendingRetryAfterSeconds is the retry hint on a series the batch stopped waiting
// for. Its fetch is still running, so a short wait is usually enough.
const batchPendingRetryAfterSeconds = 2

// KlinesBatchSeries is one series in a batch response.
type KlinesBatchSeries struct {
	Symbol  string              `json:"symbol"`
	Candles []indicators.Candle `json:"candles"`
	Cached  bool                `json:"cached"`
}

// KlinesBatchItemError reports one symbol the batch could not serve. It carries the same
// code, message, and details the single-series endpoint would have answered with.
type KlinesBatchItemError struct {
	Symbol  string         `json:"symbol"`
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// KlinesBatchResponse is the shape of GET /v1/klines/batch. Every distinct requested symbol
// appears exactly once, in Series or in Errors, and both are always arrays.
type KlinesBatchResponse struct {
	Timeframe indicators.Timeframe   `json:"timeframe"`
	Series    []KlinesBatchSeries    `json:"series"`
	Errors    []KlinesBatchItemError `json:"errors"`
}

// KlinesBatch serves up to MaxBatchSymbols series of one timeframe.
//
// It answers the same question as Klines for many symbols at once, with the same rules:
// fresh series come from the shared cache, and a miss is fetched upstream only for a
// symbol in the stored universe and only within the weight budget. A symbol that cannot
// be served is reported on its own rather than failing the other series in the batch.
func (h *Handlers) KlinesBatch(c echo.Context) error {
	ctx := c.Request().Context()

	timeframe, err := timeframeParam(c)
	if err != nil {
		return err
	}
	symbols, err := batchSymbolsParam(c)
	if err != nil {
		return err
	}

	hits, misses := h.cache.GetMany(ctx, symbols, timeframe)
	fetched, failures, err := h.fetchMisses(ctx, misses, timeframe)
	if err != nil {
		return err
	}

	response := KlinesBatchResponse{
		Timeframe: timeframe,
		Series:    make([]KlinesBatchSeries, 0, len(symbols)),
		Errors:    []KlinesBatchItemError{},
	}
	for _, symbol := range symbols {
		if candles, ok := hits[symbol]; ok {
			response.Series = append(response.Series,
				KlinesBatchSeries{Symbol: symbol, Candles: candles, Cached: true})
			continue
		}
		if candles, ok := fetched[symbol]; ok {
			response.Series = append(response.Series,
				KlinesBatchSeries{Symbol: symbol, Candles: candles, Cached: false})
			continue
		}
		if failure, ok := failures[symbol]; ok {
			response.Errors = append(response.Errors, failure)
		}
	}

	return c.JSON(http.StatusOK, response)
}

// fetchMisses resolves the symbols the cache could not serve: ineligible ones become
// not_found items without an upstream request, and eligible ones are fetched through the
// same singleflight path as Klines, so a batch and a single read of one series share one
// upstream call.
//
// Misses are waited on for at most batchMissWait. A series still being fetched then is
// reported as pending with a retry hint; fetches already started finish in the background
// and fill the cache, while symbols not yet started are left for a later request.
//
// The returned error is reserved for the eligibility query itself failing, which leaves
// nothing in the batch servable safely, and for the client having disconnected. Per-symbol
// upstream failures are returned as items.
func (h *Handlers) fetchMisses(
	ctx context.Context, misses []string, timeframe indicators.Timeframe,
) (map[string][]indicators.Candle, map[string]KlinesBatchItemError, error) {
	fetched := make(map[string][]indicators.Candle, len(misses))
	failures := make(map[string]KlinesBatchItemError)
	if len(misses) == 0 {
		return fetched, failures, nil
	}

	eligible, err := h.store.EligibleAmong(ctx, misses)
	if err != nil {
		return nil, nil, httpx.Internal(err)
	}

	// Ineligible symbols are settled before any goroutine starts, so the maps below are
	// only ever written under mu.
	toFetch := make([]string, 0, len(misses))
	for _, symbol := range misses {
		if _, ok := eligible[symbol]; !ok {
			failures[symbol] = batchItemError(symbol,
				httpx.NotFound("unknown or ineligible symbol"))
			continue
		}
		toFetch = append(toFetch, symbol)
	}

	waitCtx, cancel := context.WithTimeout(ctx, h.batchMissWait)
	defer cancel()

	var (
		mu        sync.Mutex
		group     errgroup.Group
		failed    int
		pending   int
		lastCause error
	)
	group.SetLimit(batchFetchConcurrency)
	for _, symbol := range toFetch {
		group.Go(func() error {
			// A symbol whose turn comes after the wait ran out is not started: a background
			// fetch nobody is waiting for would only spend budget ahead of real requests.
			var candles []indicators.Candle
			err := waitCtx.Err()
			if err == nil {
				candles, err = h.fetch(waitCtx, symbol, timeframe)
			}

			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				fetched[symbol] = candles
			case ctx.Err() != nil:
				// The client left; nothing recorded here is read.
			case errors.Is(err, context.DeadlineExceeded):
				failures[symbol] = batchPendingError(symbol)
				pending++
			default:
				failures[symbol] = batchItemError(symbol, upstreamError(err))
				failed++
				lastCause = err
			}
			return nil
		})
	}
	// Every goroutine records its own outcome and returns nil: one symbol's failure must
	// not cancel or hide the others.
	_ = group.Wait()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	if pending > 0 {
		// Expected while the cache is cold, so info rather than warn: it says how far behind
		// the budget is, not that something broke.
		h.logger.Info("batch returned before every upstream miss was served",
			slog.String("timeframe", string(timeframe)),
			slog.Int("pending", pending),
			slog.Int("attempted", len(toFetch)),
		)
	}
	if failed > 0 {
		// One summary line per batch rather than one per symbol: a degraded upstream would
		// otherwise log fifty lines per request.
		h.logger.Warn("batch kline reads could not be served upstream",
			slog.String("timeframe", string(timeframe)),
			slog.Int("failed", failed),
			slog.Int("attempted", len(toFetch)),
			slog.String("error", lastCause.Error()),
		)
	}

	return fetched, failures, nil
}

func batchItemError(symbol string, apiErr *httpx.APIError) KlinesBatchItemError {
	return KlinesBatchItemError{
		Symbol:  symbol,
		Code:    apiErr.Code,
		Message: apiErr.Message,
		Details: apiErr.Details,
	}
}

// batchPendingError reports a series whose upstream fetch had not finished when the batch
// stopped waiting. The fetch is still running and will land in the cache, so it carries the
// usual transient code with a short retry hint.
func batchPendingError(symbol string) KlinesBatchItemError {
	return batchItemError(symbol, httpx.NewError(http.StatusServiceUnavailable,
		httpx.CodeUnavailable, "series is still being fetched upstream").
		WithDetail("retry_after_seconds", batchPendingRetryAfterSeconds))
}

// batchSymbolsParam reads the repeated `symbol` parameter, de-duplicated in first-seen
// order. Repeated parameters rather than one comma-separated value because a comma is a
// legal symbol character as far as IsSafeSymbol is concerned, which would make a joined
// list ambiguous.
func batchSymbolsParam(c echo.Context) ([]string, error) {
	raw := c.QueryParams()["symbol"]
	if len(raw) == 0 {
		return nil, httpx.BadRequest("at least one symbol is required").
			WithDetail("field", "symbol")
	}

	seen := make(map[string]struct{}, min(len(raw), MaxBatchSymbols))
	symbols := make([]string, 0, min(len(raw), MaxBatchSymbols))
	for _, symbol := range raw {
		if !binance.IsSafeSymbol(symbol) {
			return nil, httpx.BadRequest("symbol is malformed").WithDetail("field", "symbol")
		}
		if _, duplicate := seen[symbol]; duplicate {
			continue
		}
		seen[symbol] = struct{}{}
		symbols = append(symbols, symbol)
		if len(symbols) > MaxBatchSymbols {
			return nil, httpx.BadRequest(
				fmt.Sprintf("at most %d distinct symbols per request", MaxBatchSymbols)).
				WithDetail("field", "symbol").
				WithDetail("max", MaxBatchSymbols)
		}
	}
	return symbols, nil
}

// RequestCost is the per-address rate-limit cost of a public market-data request: one
// token per batchSymbolsPerToken distinct `symbol` parameters, rounded up, never below one.
//
// Only the batch route takes more than one symbol, so every other route — the single-series
// one included — keeps costing one token without the limiter having to know route paths.
// The count stops at MaxBatchSymbols, since a request past it is rejected by the handler.
func RequestCost(c echo.Context) int {
	raw := c.QueryParams()["symbol"]
	if len(raw) <= 1 {
		return 1
	}

	distinct := make(map[string]struct{}, min(len(raw), MaxBatchSymbols))
	for _, symbol := range raw {
		distinct[symbol] = struct{}{}
		if len(distinct) >= MaxBatchSymbols {
			break
		}
	}
	return max(1, (len(distinct)+batchSymbolsPerToken-1)/batchSymbolsPerToken)
}

// StatusResponse is the shape of GET /v1/status.
type StatusResponse struct {
	// Budget is the shared Binance weight window.
	Budget binance.State `json:"budget"`
	// RateLimited is true while a backoff from a 429 or 418 is in force.
	RateLimited bool `json:"rateLimited"`
	// CacheDegraded is true while the closed-candle cache is unreachable and every read is
	// being served upstream.
	CacheDegraded bool `json:"cacheDegraded"`
	// KlineCache reports the cache size, cap, eviction count, and degraded flag so an
	// operator can tell whether the cap is doing its job without redis-cli. Size is a
	// local mirror updated on every write, not a live key count, so a manual DEL outside
	// the cache leaves it slightly high until the next eviction.
	KlineCache binance.KlineCacheState `json:"klineCache"`
	// Degraded names every subsystem in a reduced mode, so a client has one field to branch
	// on rather than having to know which flags exist.
	Degraded []string  `json:"degraded,omitempty"`
	ServerAt time.Time `json:"serverAt"`
}

// Status reports upstream health so the web application can show a degraded-data notice.
func (h *Handlers) Status(c echo.Context) error {
	ctx := c.Request().Context()

	state := h.budget.State(ctx)
	now := time.Now()

	response := StatusResponse{
		Budget:        state,
		RateLimited:   state.BackoffUntil > now.UnixMilli(),
		CacheDegraded: h.cache.Degraded(),
		KlineCache:    h.cache.CacheState(),
		ServerAt:      now,
	}
	response.Degraded = degradedNames(state.Degraded, response.CacheDegraded)

	return c.JSON(http.StatusOK, response)
}

// degradedNames uses the same names as the readiness probe, so the two surfaces cannot
// disagree about what a degradation is called.
func degradedNames(budgetDegraded, cacheDegraded bool) []string {
	var names []string
	if budgetDegraded {
		names = append(names, DegradationWeightBudget)
	}
	if cacheDegraded {
		names = append(names, DegradationKlineCache)
	}
	return names
}

// The names reported by both /v1/status and the readiness probe.
const (
	DegradationWeightBudget = "weight_budget"
	DegradationKlineCache   = "kline_cache"
)

// upstreamError maps a Binance failure onto the envelope.
//
// None of these are the caller's fault, and all of them are transient, so they answer 503
// with a retry hint rather than surfacing an upstream status code the client cannot act on.
func upstreamError(err error) *httpx.APIError {
	var rateLimit *binance.RateLimitError
	if errors.As(err, &rateLimit) {
		seconds := int(rateLimit.RetryAfter.Seconds())
		if seconds < 1 {
			seconds = 1
		}
		return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
			"upstream market data is rate limited").
			WithDetail("retry_after_seconds", seconds).
			WithCause(err)
	}

	if errors.Is(err, binance.ErrWeightExceedsCeiling) {
		return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
			"upstream request budget is exhausted").WithCause(err)
	}

	var unsupported *indicators.UnsupportedTimeframeError
	if errors.As(err, &unsupported) {
		// Reachable only if the validated set and the indicator package disagree.
		return httpx.NewError(http.StatusBadRequest, httpx.CodeInvalidTimeframe,
			unsupported.Error()).WithDetail("field", "timeframe")
	}

	return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
		"upstream market data is unavailable").WithCause(err)
}

// symbolParam validates the symbol before it reaches a query or an upstream call.
//
// The check is deliberately about safety rather than about shape. What symbols exist is
// decided by the stored universe, which is the only thing that actually knows — an
// uppercase-alphanumeric rule looks tighter but is simply wrong: `币安人生USDT` is a listed
// pair, and rejecting it here would serve a symbol on `/v1/universe` that `/v1/klines`
// refuses.
func symbolParam(c echo.Context) (string, error) {
	raw := c.QueryParam("symbol")
	if raw == "" {
		return "", httpx.BadRequest("symbol is required").WithDetail("field", "symbol")
	}
	if !binance.IsSafeSymbol(raw) {
		return "", httpx.BadRequest("symbol is malformed").WithDetail("field", "symbol")
	}
	return raw, nil
}

func timeframeParam(c echo.Context) (indicators.Timeframe, error) {
	raw := c.QueryParam("timeframe")
	if raw == "" {
		return "", httpx.BadRequest("timeframe is required").WithDetail("field", "timeframe")
	}
	if !indicators.IsTimeframe(raw) {
		return "", httpx.NewError(http.StatusBadRequest, httpx.CodeInvalidTimeframe,
			(&indicators.UnsupportedTimeframeError{Value: raw}).Error()).
			WithDetail("field", "timeframe")
	}
	return indicators.Timeframe(raw), nil
}

func floatParam(c echo.Context, name string, fallback float64) (float64, error) {
	raw := c.QueryParam(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value < 0 {
		return 0, httpx.BadRequest(name+" must be a non-negative number").
			WithDetail("field", name)
	}
	return value, nil
}

func intParam(c echo.Context, name string, fallback int) (int, error) {
	raw := c.QueryParam(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 0, httpx.BadRequest(name+" must be a positive integer").
			WithDetail("field", name)
	}
	return value, nil
}
