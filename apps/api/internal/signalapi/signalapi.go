// Package signalapi serves the public market signals feed.
//
// Signals are recorded once by the worker and read here by everyone. Every filter is a plain
// market-data query: a "watchlist only" view is the client sending its watchlist symbols, so
// the endpoint never needs to know who is asking.
//
//	GET /signals   newest first (?kind=&timeframe=&direction=&symbol=&before=&limit=)
package signalapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Page bounds for limit.
const (
	DefaultLimit = 50
	MaxLimit     = 100
)

// maxSymbolLength bounds one symbol in the filter. The longest Binance spot symbol is well
// under this; the bound only stops a caller from sending a kilobyte as one "symbol".
const maxSymbolLength = 20

// supportedKinds are the kinds the table can hold. A filter for any other one can never
// match, so it is refused rather than answered with a silent empty page.
var supportedKinds = map[string]bool{}

func init() {
	for _, kind := range store.SignalKinds {
		supportedKinds[kind] = true
	}
}

// supportedTimeframes are the timeframes the crossover producer evaluates. A filter for any
// other one can never match, so it is refused rather than answered with a silent empty page.
var supportedTimeframes = map[string]bool{"5m": true, "15m": true, "1h": true, "4h": true, "1d": true}

var supportedDirections = map[string]bool{"UP": true, "DOWN": true}

// Store is the read surface the endpoint needs.
type Store interface {
	ListSignals(ctx context.Context, filter store.SignalFilter) ([]store.MarketSignal, int64, error)
}

// Options configures the handlers.
type Options struct {
	Store  Store
	Logger *slog.Logger
}

// Handlers serves the signals endpoint.
type Handlers struct {
	store  Store
	logger *slog.Logger
}

// New builds the handlers.
func New(opts Options) *Handlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Handlers{store: opts.Store, logger: opts.Logger}
}

// Register mounts the endpoint.
func (h *Handlers) Register(g *echo.Group) {
	g.GET("/signals", h.List)
}

// Signal is one signal as served. Prices are decimal strings, as every money field in the
// API is, so a client never sees a float rounding artefact.
type Signal struct {
	EventID   string `json:"eventId"`
	Kind      string `json:"kind"`
	Symbol    string `json:"symbol"`
	Timeframe string `json:"timeframe"`
	Direction string `json:"direction"`
	Price     string `json:"price"`
	// EmaFast, EmaSlow and CrossOpenTime describe a crossover and are null for every other
	// kind.
	EmaFast        *string    `json:"emaFast"`
	EmaSlow        *string    `json:"emaSlow"`
	CandleOpenTime time.Time  `json:"candleOpenTime"`
	CrossOpenTime  *time.Time `json:"crossOpenTime"`
	DetectedAt     time.Time  `json:"detectedAt"`
	CatchUp        bool       `json:"catchUp"`
	// Details is the kind's own measurements, passed through as stored: price-valued entries
	// are already decimal strings. Always an object, empty for a crossover.
	Details json.RawMessage `json:"details"`
}

// ListResponse is the shape of GET /v1/signals.
type ListResponse struct {
	Signals []Signal `json:"signals"`
	// NextBefore is passed back as `before` to read the next older page. Null when this page
	// reaches the oldest matching signal. A string so the cursor stays opaque to clients.
	NextBefore *string `json:"nextBefore"`
}

// List serves one page of the feed, newest first.
func (h *Handlers) List(c echo.Context) error {
	filter, err := parseFilter(c)
	if err != nil {
		return err
	}

	signals, nextBefore, err := h.store.ListSignals(c.Request().Context(), filter)
	if err != nil {
		return httpx.Internal(err)
	}

	out := make([]Signal, len(signals))
	for i, s := range signals {
		out[i] = Signal{
			EventID:        s.EventID,
			Kind:           s.Kind,
			Symbol:         s.Symbol,
			Timeframe:      s.Timeframe,
			Direction:      s.Direction,
			Price:          s.Price.String(),
			EmaFast:        nullableDecimal(s.EmaFast),
			EmaSlow:        nullableDecimal(s.EmaSlow),
			CandleOpenTime: s.CandleOpenTime.UTC(),
			CrossOpenTime:  utc(s.CrossOpenTime),
			DetectedAt:     s.DetectedAt.UTC(),
			CatchUp:        s.CatchUp,
			Details:        detailsObject(s.Details),
		}
	}

	resp := ListResponse{Signals: out}
	if nextBefore > 0 {
		cursor := strconv.FormatInt(nextBefore, 10)
		resp.NextBefore = &cursor
	}
	return c.JSON(http.StatusOK, resp)
}

func nullableDecimal(d decimal.NullDecimal) *string {
	if !d.Valid {
		return nil
	}
	v := d.Decimal.String()
	return &v
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

// detailsObject makes sure a signal always serves an object, never null or nothing, so a
// client can read a key without first checking its type.
func detailsObject(raw json.RawMessage) json.RawMessage {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage("{}")
	}
	return raw
}

// parseFilter validates the query string. Each refusal names the offending field, so a
// client can point at the control that produced it.
func parseFilter(c echo.Context) (store.SignalFilter, error) {
	filter := store.SignalFilter{Limit: DefaultLimit}

	if raw := c.QueryParam("kind"); raw != "" {
		kind := strings.ToUpper(raw)
		if !supportedKinds[kind] {
			return filter, httpx.BadRequest("kind must be one of "+strings.Join(store.SignalKinds, ", ")).
				WithDetail("field", "kind")
		}
		filter.Kind = kind
	}

	if raw := c.QueryParam("timeframe"); raw != "" {
		if !supportedTimeframes[raw] {
			return filter, httpx.BadRequest("timeframe must be one of 5m, 15m, 1h, 4h, 1d").
				WithDetail("field", "timeframe")
		}
		filter.Timeframe = raw
	}

	if raw := c.QueryParam("direction"); raw != "" {
		direction := strings.ToUpper(raw)
		if !supportedDirections[direction] {
			return filter, httpx.BadRequest("direction must be UP or DOWN").
				WithDetail("field", "direction")
		}
		filter.Direction = direction
	}

	if raw := c.QueryParam("symbol"); raw != "" {
		symbols, err := parseSymbols(raw)
		if err != nil {
			return filter, err
		}
		filter.Symbols = symbols
	}

	if raw := c.QueryParam("before"); raw != "" {
		before, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			return filter, httpx.BadRequest("before must be a positive integer").
				WithDetail("field", "before")
		}
		filter.Before = before
	}

	if raw := c.QueryParam("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > MaxLimit {
			return filter, httpx.BadRequest("limit must be an integer from 1 to 100").
				WithDetail("field", "limit")
		}
		filter.Limit = limit
	}

	return filter, nil
}

// parseSymbols splits, normalises and de-duplicates the symbol list. The cap matches the
// watchlist size, which is the largest list the page ever sends.
func parseSymbols(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	symbols := make([]string, 0, len(parts))
	for _, part := range parts {
		symbol := strings.ToUpper(strings.TrimSpace(part))
		if symbol == "" || seen[symbol] {
			continue
		}
		if !validSymbol(symbol) {
			return nil, httpx.BadRequest("symbol must be a list of USDT spot symbols such as BTCUSDT").
				WithDetail("field", "symbol")
		}
		seen[symbol] = true
		symbols = append(symbols, symbol)
	}
	if len(symbols) > account.WatchlistMaxSymbols {
		return nil, httpx.BadRequest("symbol accepts at most 50 symbols").
			WithDetail("field", "symbol").WithDetail("max", account.WatchlistMaxSymbols)
	}
	return symbols, nil
}

// validSymbol accepts an uppercase alphanumeric USDT pair with a non-empty base asset.
func validSymbol(symbol string) bool {
	if len(symbol) > maxSymbolLength || len(symbol) <= len("USDT") || !strings.HasSuffix(symbol, "USDT") {
		return false
	}
	for _, r := range symbol {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}
