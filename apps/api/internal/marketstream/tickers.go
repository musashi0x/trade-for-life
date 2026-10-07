package marketstream

import (
	"context"
	"net/http"
	"sort"
	"strconv"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

// Bounds for the tickers endpoint's limit.
const (
	DefaultTickersLimit = 20
	MaxTickersLimit     = 50
)

// peggedSymbols are USD stablecoins and euro pegs. They top the volume ranking while barely
// moving, so the strip leaves them out, as an exchange's own ticker does. Curated, not
// detected: a coin that merely trades near 1 (ATM) is not a peg. Extend it deliberately.
var peggedSymbols = map[string]bool{
	"USDCUSDT": true, "FDUSDUSDT": true, "TUSDUSDT": true, "USDPUSDT": true, "DAIUSDT": true,
	"USDSUSDT": true, "USDEUSDT": true, "USD1USDT": true, "PYUSDUSDT": true, "RLUSDUSDT": true,
	"BFUSDUSDT": true, "XUSDUSDT": true, "UUSDT": true,
	"EURUSDT": true, "EURIUSDT": true, "AEURUSDT": true,
}

// TickerSource is the read the tickers endpoint needs: every recorded 24h window.
type TickerSource interface {
	AllTickers(ctx context.Context) (map[string]prices.Ticker, error)
}

// TickersResponse is the shape of GET /v1/market/tickers.
type TickersResponse struct {
	Tickers []Ticker `json:"tickers"`
}

// TickersHandler serves the busiest pairs' 24h windows, for the header strip. It reads the
// same hash the stream's ticker event does, so the two never disagree.
type TickersHandler struct {
	source TickerSource
}

// NewTickersHandler builds the handler.
func NewTickersHandler(source TickerSource) *TickersHandler {
	return &TickersHandler{source: source}
}

// Register mounts the endpoint.
func (h *TickersHandler) Register(g *echo.Group) {
	g.GET("/market/tickers", h.List)
}

// List serves the top pairs by 24h quote volume (?limit=, 1–50, default 20).
func (h *TickersHandler) List(c echo.Context) error {
	limit := DefaultTickersLimit
	if raw := c.QueryParam("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > MaxTickersLimit {
			return httpx.BadRequest("limit must be an integer from 1 to 50").
				WithDetail("field", "limit")
		}
		limit = parsed
	}

	all, err := h.source.AllTickers(c.Request().Context())
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, TickersResponse{Tickers: topTickers(all, limit)})
}

// topTickers renders the limit busiest windows, pegged pairs excluded, highest quote volume
// first, ties broken by symbol so the order is stable between polls. Never nil, so an empty
// hash serves `[]`.
func topTickers(all map[string]prices.Ticker, limit int) []Ticker {
	symbols := make([]string, 0, len(all))
	for symbol := range all {
		if !peggedSymbols[symbol] {
			symbols = append(symbols, symbol)
		}
	}
	sort.Slice(symbols, func(a, b int) bool {
		qa, qb := all[symbols[a]].QuoteVolume, all[symbols[b]].QuoteVolume
		if !qa.Equal(qb) {
			return qa.GreaterThan(qb)
		}
		return symbols[a] < symbols[b]
	})
	if len(symbols) > limit {
		symbols = symbols[:limit]
	}
	out := make([]Ticker, 0, len(symbols))
	for _, symbol := range symbols {
		out = append(out, RenderTicker(symbol, all[symbol]))
	}
	return out
}
