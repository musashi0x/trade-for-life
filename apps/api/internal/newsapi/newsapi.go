// Package newsapi serves the public news feed.
//
// Headlines are collected by the worker (internal/news) and read here by everyone. Like the
// signals feed, every filter is plain market data: a "watchlist only" view is the client
// sending its watchlist symbols, so the endpoint never needs to know who is asking.
//
//	GET /news   newest first (?source=&category=&symbol=&before=&limit=)
package newsapi

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/news"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Page bounds for limit.
const (
	DefaultLimit = 50
	MaxLimit     = 100
)

const maxSymbolLength = 20

var categories = map[string]bool{
	string(news.CategoryNews): true, string(news.CategoryListing): true, string(news.CategoryDelisting): true,
}

// Store is the read surface the endpoint needs.
type Store interface {
	ListNews(ctx context.Context, filter store.NewsFilter) ([]store.NewsItem, store.NewsCursor, error)
}

// Options configures the handlers.
type Options struct {
	Store  Store
	Logger *slog.Logger
}

// Handlers serves the news endpoint.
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
	g.GET("/news", h.List)
}

// Item is one headline as served.
type Item struct {
	ID          string    `json:"id"`
	Source      string    `json:"source"`
	SourceName  string    `json:"sourceName"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Category    string    `json:"category"`
	Symbols     []string  `json:"symbols"`
	PublishedAt time.Time `json:"publishedAt"`
}

// ListResponse is the shape of GET /v1/news.
type ListResponse struct {
	Items []Item `json:"items"`
	// NextBefore is passed back as `before` for the next older page; null on the last page.
	NextBefore *string `json:"nextBefore"`
}

// List serves one page of the feed.
func (h *Handlers) List(c echo.Context) error {
	filter, err := parseFilter(c)
	if err != nil {
		return err
	}

	items, next, err := h.store.ListNews(c.Request().Context(), filter)
	if err != nil {
		return httpx.Internal(err)
	}

	out := make([]Item, len(items))
	for i, item := range items {
		symbols := item.Symbols
		if symbols == nil {
			symbols = []string{}
		}
		out[i] = Item{
			ID:          strconv.FormatInt(item.ID, 10),
			Source:      item.Source,
			SourceName:  news.SourceName(item.Source),
			Title:       item.Title,
			URL:         item.URL,
			Category:    item.Category,
			Symbols:     symbols,
			PublishedAt: item.PublishedAt.UTC(),
		}
	}

	resp := ListResponse{Items: out}
	if !next.IsZero() {
		cursor := encodeCursor(next)
		resp.NextBefore = &cursor
	}
	return c.JSON(http.StatusOK, resp)
}

// encodeCursor renders a feed position as "<publishedAtMillis>_<id>". Clients treat it as
// opaque and only ever pass it back.
func encodeCursor(c store.NewsCursor) string {
	return strconv.FormatInt(c.PublishedAt.UnixMilli(), 10) + "_" + strconv.FormatInt(c.ID, 10)
}

func decodeCursor(raw string) (store.NewsCursor, bool) {
	millisRaw, idRaw, ok := strings.Cut(raw, "_")
	if !ok {
		return store.NewsCursor{}, false
	}
	millis, err := strconv.ParseInt(millisRaw, 10, 64)
	if err != nil || millis <= 0 {
		return store.NewsCursor{}, false
	}
	id, err := strconv.ParseInt(idRaw, 10, 64)
	if err != nil || id <= 0 {
		return store.NewsCursor{}, false
	}
	return store.NewsCursor{PublishedAt: time.UnixMilli(millis).UTC(), ID: id}, true
}

func parseFilter(c echo.Context) (store.NewsFilter, error) {
	filter := store.NewsFilter{Limit: DefaultLimit}

	if raw := c.QueryParam("source"); raw != "" {
		seen := map[string]bool{}
		for _, part := range strings.Split(raw, ",") {
			id := strings.ToLower(strings.TrimSpace(part))
			if id == "" || seen[id] {
				continue
			}
			if !news.IsKnownSource(id) {
				return filter, httpx.BadRequest("source must be a list of known news sources").
					WithDetail("field", "source").WithDetail("known", news.SourceIDs)
			}
			seen[id] = true
			filter.Sources = append(filter.Sources, id)
		}
	}

	if raw := c.QueryParam("category"); raw != "" {
		if !categories[raw] {
			return filter, httpx.BadRequest("category must be one of news, listing, delisting").
				WithDetail("field", "category")
		}
		filter.Category = raw
	}

	if raw := c.QueryParam("symbol"); raw != "" {
		symbols, err := parseSymbols(raw)
		if err != nil {
			return filter, err
		}
		filter.Symbols = symbols
	}

	if raw := c.QueryParam("before"); raw != "" {
		cursor, ok := decodeCursor(raw)
		if !ok {
			return filter, httpx.BadRequest("before must be a cursor returned as nextBefore").
				WithDetail("field", "before")
		}
		filter.Before = cursor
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

// parseSymbols applies the same rules as the signals endpoint: uppercase USDT pairs, at
// most the watchlist size.
func parseSymbols(raw string) ([]string, error) {
	seen := map[string]bool{}
	var symbols []string
	for _, part := range strings.Split(raw, ",") {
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
