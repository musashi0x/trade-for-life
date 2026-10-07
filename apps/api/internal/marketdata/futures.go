package marketdata

import (
	"context"
	"log/slog"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
)

// Eligibility answers whether a symbol is in a market's stored universe.
type Eligibility interface {
	IsEligible(ctx context.Context, symbol string) (bool, error)
}

// FuturesKlinesOptions configures FuturesKlines.
type FuturesKlinesOptions struct {
	// Store is the futures universe; only its eligible perpetuals may cost upstream weight.
	Store Eligibility
	// Cache must be built with binance.FuturesKlineCacheKeyPrefix: BTCUSDT is listed on both
	// markets, and a shared namespace would serve one market's candles for the other.
	Cache *binance.KlineCache
	// Client is the futures REST client, which spends the futures weight budget.
	Client KlineFetcher
	Logger *slog.Logger
}

// FuturesKlines serves `GET /v1/futures/klines?symbol=&timeframe=`: the spot `/v1/klines`
// contract (parameters, response, errors) over USDⓈ-M perpetuals.
//
// It is a Handlers of its own rather than a mode of the spot one, so its singleflight group
// is separate: the flight key is symbol and timeframe, and a shared group would hand a spot
// flight's candles to a futures caller of the same symbol.
type FuturesKlines struct {
	handlers *Handlers
}

// NewFuturesKlines builds the endpoint.
func NewFuturesKlines(opts FuturesKlinesOptions) *FuturesKlines {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &FuturesKlines{handlers: &Handlers{
		isEligible: opts.Store.IsEligible,
		cache:      opts.Cache,
		client:     opts.Client,
		logger:     opts.Logger.With(slog.String("market", "futures")),
	}}
}

// Register mounts the endpoint on the public group, which gives it the spot endpoint's
// access rule and address limit.
func (f *FuturesKlines) Register(g *echo.Group) {
	g.GET("/futures/klines", f.Klines)
}

// Klines serves a perpetual's closed-candle series, from the futures cache when fresh and
// from Binance's futures REST within the futures budget when not. An unknown or retired
// perpetual is a 404 before anything is fetched.
func (f *FuturesKlines) Klines(c echo.Context) error { return f.handlers.Klines(c) }
