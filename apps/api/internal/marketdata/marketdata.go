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
	"log/slog"
	"net/http"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/labstack/echo/v4"
	"golang.org/x/sync/singleflight"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// maxSymbolLength bounds what is accepted as a symbol before any lookup, in bytes. Binance's
// longest pair is well inside this; the bound exists so an oversized value cannot reach a
// query. It is generous because a base asset is not always ASCII — `币安人生USDT` is a real
// listed pair, and four CJK runes cost twelve bytes on their own.
const maxSymbolLength = 48

// defaultUniverseLimit caps an unbounded universe request. The full eligible set is a few
// hundred pairs, so this is a guard rather than pagination.
const defaultUniverseLimit = 1000

// Store is the read surface these endpoints need.
type Store interface {
	Universe(ctx context.Context, minQuoteVolume float64, limit int) ([]binance.SymbolInfo, time.Time, error)
	IsEligible(ctx context.Context, symbol string) (bool, error)
}

// Options configures the handlers.
type Options struct {
	Store  Store
	Cache  *binance.KlineCache
	Client *binance.Client
	Budget *binance.Budget
	Logger *slog.Logger
}

// Handlers serves the public market-data endpoints.
type Handlers struct {
	store  Store
	cache  *binance.KlineCache
	client *binance.Client
	budget *binance.Budget
	logger *slog.Logger

	// fetches collapses concurrent misses for the same series into one upstream request.
	// Without it, the hundred-clients-one-candle case becomes a hundred Binance requests
	// whenever they arrive together rather than in sequence.
	fetches singleflight.Group
}

// New builds the handlers.
func New(opts Options) *Handlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Handlers{
		store:  opts.Store,
		cache:  opts.Cache,
		client: opts.Client,
		budget: opts.Budget,
		logger: opts.Logger,
	}
}

// Register mounts the endpoints on the versioned group.
func (h *Handlers) Register(g *echo.Group) {
	g.GET("/universe", h.Universe)
	g.GET("/klines", h.Klines)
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
	eligible, err := h.store.IsEligible(ctx, symbol)
	if err != nil {
		return httpx.Internal(err)
	}
	if !eligible {
		return httpx.NotFound("unknown or ineligible symbol").WithDetail("symbol", symbol)
	}

	candles, err := h.fetch(ctx, symbol, timeframe)
	if err != nil {
		return upstreamError(err)
	}

	return c.JSON(http.StatusOK, KlinesResponse{
		Symbol: symbol, Timeframe: timeframe, Candles: candles, Cached: false,
	})
}

// fetch retrieves a series upstream, collapsing concurrent requests for the same series.
func (h *Handlers) fetch(
	ctx context.Context, symbol string, timeframe indicators.Timeframe,
) ([]indicators.Candle, error) {
	key := symbol + ":" + string(timeframe)

	result, err, _ := h.fetches.Do(key, func() (any, error) {
		// A second check inside the flight: the request this one is sharing with may have
		// just populated the cache.
		if cached, ok := h.cache.Get(ctx, symbol, timeframe); ok {
			return cached, nil
		}
		candles, err := h.client.FetchKlines(ctx, symbol, timeframe)
		if err != nil {
			return nil, err
		}
		h.cache.Put(ctx, symbol, timeframe, candles)

		// Debug rather than info: a miss is normal at every candle close, and a line per
		// series across the universe would be the largest source of volume in the process.
		h.logger.Debug("served a kline series from upstream",
			slog.String("symbol", symbol),
			slog.String("timeframe", string(timeframe)),
			slog.Int("candles", len(candles)),
		)
		return candles, nil
	})
	if err != nil {
		return nil, err
	}
	return result.([]indicators.Candle), nil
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
func upstreamError(err error) error {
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
	if len(raw) > maxSymbolLength || !isSafeSymbol(raw) {
		return "", httpx.BadRequest("symbol is malformed").WithDetail("field", "symbol")
	}
	return raw, nil
}

// isSafeSymbol rejects what cannot appear in a Binance symbol and would be a hazard in a
// cache key or a log attribute: control characters and whitespace.
func isSafeSymbol(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == utf8.RuneError {
			return false
		}
	}
	return utf8.ValidString(value)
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
