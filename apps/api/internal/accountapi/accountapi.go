// Package accountapi serves the authenticated per-account endpoints.
//
// Every handler here derives its owner from the verified token and passes it into a
// statement that filters on it. No handler accepts an account identifier from the request:
// that is the difference between "my watchlist" and "any watchlist I can name".
package accountapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// Store is the per-account surface these endpoints need.
type Store interface {
	Watchlist(ctx context.Context, owner string) ([]string, error)
	AddWatchlistSymbol(ctx context.Context, owner, symbol string, max int) (added bool, atCap bool, err error)
	RemoveWatchlistSymbol(ctx context.Context, owner, symbol string) error
	ReplaceWatchlist(ctx context.Context, owner string, symbols []string) error
	Settings(ctx context.Context, owner string) (account.Settings, bool, error)
	SaveSettings(ctx context.Context, owner string, settings account.Settings) (account.Settings, error)
	// WatchlistWithDirection returns the watchlist joined with the
	// per-symbol Telegram direction preference. The web app's settings
	// page renders the direction control without a second request.
	WatchlistWithDirection(ctx context.Context, owner string) ([]dbgen.ListWatchlistRow, error)
}

// Options configures the handlers.
type Options struct {
	Store  Store
	Logger *slog.Logger
}

// Handlers serves the authenticated endpoints.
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

// Register mounts the endpoints. The group is expected to already carry the auth
// middleware; every handler re-derives the owner rather than trusting that it does.
func (h *Handlers) Register(g *echo.Group) {
	g.GET("/watchlist", h.GetWatchlist)
	g.PUT("/watchlist", h.ReplaceWatchlist)
	g.PUT("/watchlist/:symbol", h.AddWatchlistSymbol)
	g.DELETE("/watchlist/:symbol", h.RemoveWatchlistSymbol)

	g.GET("/settings", h.GetSettings)
	g.PUT("/settings", h.SaveSettings)
}

// WatchlistResponse is the shape of the watchlist endpoints.
//
// Symbols is kept for backward compatibility with the web app's existing
// list renderer. Rows is the new shape: every symbol with its Telegram
// direction preference, ready for the settings page's per-row direction
// control without a second request.
type WatchlistResponse struct {
	Symbols []string                `json:"symbols"`
	Rows    []WatchlistResponseRow  `json:"rows"`
	Count   int                     `json:"count"`
	Max     int                     `json:"max"`
}

// WatchlistResponseRow is one symbol on the watchlist plus its Telegram
// direction. The web app's watchlist table renders an inline direction
// select; the settings page also uses this shape for its direction table.
type WatchlistResponseRow struct {
	Symbol             string `json:"symbol"`
	TelegramDirection  string `json:"telegramDirection"`
}

// SettingsResponse is the shape of the settings endpoints.
type SettingsResponse struct {
	Settings account.Settings `json:"settings"`
	// Saved is false when the account has never written settings and is being served the
	// defaults. The first-sign-in migration prompt depends on that distinction.
	Saved bool `json:"saved"`
}

func (h *Handlers) GetWatchlist(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	rows, err := h.store.WatchlistWithDirection(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	symbols := make([]string, 0, len(rows))
	respRows := make([]WatchlistResponseRow, 0, len(rows))
	for _, r := range rows {
		symbols = append(symbols, r.Symbol)
		respRows = append(respRows, WatchlistResponseRow{
			Symbol:            r.Symbol,
			TelegramDirection: r.TelegramDirection,
		})
	}
	return c.JSON(http.StatusOK, watchlistResponseFull(symbols, respRows))
}

type replaceWatchlistRequest struct {
	Symbols []string `json:"symbols"`
}

// ReplaceWatchlist sets the whole watchlist, which is what the first-sign-in migration and
// an import both do.
func (h *Handlers) ReplaceWatchlist(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	var body replaceWatchlistRequest
	if err := c.Bind(&body); err != nil {
		return httpx.BadRequest("request body is not valid JSON").WithCause(err)
	}

	symbols, err := account.NormalizeWatchlist(body.Symbols)
	if err != nil {
		return validationError(err)
	}
	for _, symbol := range symbols {
		if !binance.IsSafeSymbol(symbol) {
			return httpx.BadRequest("symbol is malformed").
				WithDetail("field", "symbols").
				WithDetail("symbol", symbol)
		}
	}

	if err := h.store.ReplaceWatchlist(c.Request().Context(), owner, symbols); err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, watchlistResponse(symbols))
}

func (h *Handlers) AddWatchlistSymbol(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	symbol, err := symbolParam(c)
	if err != nil {
		return err
	}

	_, atCap, err := h.store.AddWatchlistSymbol(
		c.Request().Context(), owner, symbol, account.WatchlistMaxSymbols)
	if err != nil {
		return httpx.Internal(err)
	}
	if atCap {
		// 409 rather than 400: the request is well-formed, the account's state is what
		// makes it impossible.
		return httpx.NewError(http.StatusConflict, httpx.CodeConflict,
			"the watchlist is full").
			WithDetail("max", account.WatchlistMaxSymbols)
	}

	symbols, err := h.store.Watchlist(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, watchlistResponse(symbols))
}

// RemoveWatchlistSymbol deletes a symbol from the caller's own watchlist.
//
// Removing something not on the list succeeds: the caller's intent is "this is not on my
// list", and that is already true. A 404 here would leak nothing but would make an
// idempotent retry fail.
func (h *Handlers) RemoveWatchlistSymbol(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	symbol, err := symbolParam(c)
	if err != nil {
		return err
	}

	if err := h.store.RemoveWatchlistSymbol(c.Request().Context(), owner, symbol); err != nil {
		return httpx.Internal(err)
	}

	symbols, err := h.store.Watchlist(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, watchlistResponse(symbols))
}

func (h *Handlers) GetSettings(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	settings, saved, err := h.store.Settings(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	if !saved {
		settings = account.DefaultSettings()
	}

	return c.JSON(http.StatusOK, SettingsResponse{Settings: settings, Saved: saved})
}

// SaveSettings writes the whole settings document.
//
// It is a replace rather than a merge: the fields constrain each other — the anchor has to
// be one of the enabled timeframes, the aligned count cannot exceed them — so validating a
// partial update would mean reading, merging, and validating anyway, with the extra failure
// mode of two concurrent partial writes producing a combination neither client asked for.
func (h *Handlers) SaveSettings(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	var settings account.Settings
	if err := c.Bind(&settings); err != nil {
		return httpx.BadRequest("request body is not valid JSON").WithCause(err)
	}
	if err := settings.Validate(); err != nil {
		return validationError(err)
	}

	saved, err := h.store.SaveSettings(c.Request().Context(), owner, settings)
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, SettingsResponse{Settings: saved, Saved: true})
}

func watchlistResponse(symbols []string) WatchlistResponse {
	if symbols == nil {
		symbols = []string{}
	}
	return WatchlistResponse{
		Symbols: symbols,
		Rows:    []WatchlistResponseRow{},
		Count:   len(symbols),
		Max:     account.WatchlistMaxSymbols,
	}
}

// watchlistResponseFull is the GetWatchlist response shape: the legacy
// Symbols slice for the list renderer plus the per-symbol Rows with
// Telegram direction for the settings page. The two are kept in sync so
// a UI that only reads Symbols keeps working.
func watchlistResponseFull(symbols []string, rows []WatchlistResponseRow) WatchlistResponse {
	if symbols == nil {
		symbols = []string{}
	}
	if rows == nil {
		rows = []WatchlistResponseRow{}
	}
	return WatchlistResponse{
		Symbols: symbols,
		Rows:    rows,
		Count:   len(symbols),
		Max:     account.WatchlistMaxSymbols,
	}
}

// validationError renders a field-level rejection through the envelope, naming the field so
// a client can point at it rather than re-deriving which value was wrong.
func validationError(err error) error {
	var validation *account.ValidationError
	if errors.As(err, &validation) {
		return httpx.BadRequest(validation.Message).WithDetail("field", validation.Field)
	}
	return httpx.BadRequest("the request is invalid").WithCause(err)
}

func symbolParam(c echo.Context) (string, error) {
	symbol := account.NormalizeSymbol(c.Param("symbol"))
	if symbol == "" {
		return "", httpx.BadRequest("symbol is required").WithDetail("field", "symbol")
	}
	if !binance.IsSafeSymbol(symbol) {
		return "", httpx.BadRequest("symbol is malformed").WithDetail("field", "symbol")
	}
	return symbol, nil
}
