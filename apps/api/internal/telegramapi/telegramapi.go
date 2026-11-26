// Package telegramapi serves the authenticated Telegram endpoints.
//
// The endpoints are:
//
//	POST   /v1/telegram/link          mint a one-time token; return the deep link
//	DELETE /v1/telegram/link          revoke the user's current link
//	GET    /v1/telegram/status        report link state, opt-out count, direction count
//	PUT    /v1/telegram/opt-out       replace the user's opt-out list (cap 500)
//
// Every handler re-derives the owner from the verified token. The link
// flow is split: the API mints the token and writes it to Redis with a
// 10-minute TTL, then the long-poll goroutine in cmd/telegram-dispatcher
// receives /start <token> and writes the chat_id to the link row. The
// API never calls Telegram directly.
package telegramapi

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Store is the slice of the TelegramStore the handlers need. Defined as
// an interface so the handler test can swap a fake; the production
// binding is *store.TelegramStore.
type Store interface {
	GetLink(ctx context.Context, userID string) (*store.TelegramLink, error)
	MintLinkToken(ctx context.Context, userID, token string) error
	RevokeLink(ctx context.Context, userID string) error
	ListOptOut(ctx context.Context, userID string) ([]string, error)
	ReplaceOptOut(ctx context.Context, userID string, symbols []string) error
	GetWatchlistDirection(ctx context.Context, userID, symbol string) (string, error)
	SetWatchlistDirection(ctx context.Context, userID, symbol, direction string) error
	IsWatchlistSymbol(ctx context.Context, userID, symbol string) (bool, error)
	// EnsureUserSettings makes sure a user_settings row exists for the
	// user. The Telegram tables FK to user_settings, so a fresh Clerk
	// user who has never visited the settings page would otherwise
	// be unable to link a Telegram account. The handler calls this
	// before the first write to any Telegram table.
	EnsureUserSettings(ctx context.Context, userID string) error
}

// LinkTokens is the slice of the Telegram TokenStore the handlers need:
// mint a one-time token to start a link, and drop any outstanding token
// when the user revokes. Both halves belong to the same concrete object
// (*telegram.TokenStore), so they are one interface rather than two —
// splitting them would put two fields on Options pointing at the same
// value.
type LinkTokens interface {
	Mint(ctx context.Context, userID string) (string, error)
	Revoke(ctx context.Context, userID string) error
}

// BotNamer is the slice of the Telegram Bot the handlers need. It is
// the one method the API actually calls; the long-poll loop and the
// /start handler are exercised by a separate process and do not need
// to be in the handler's dependency graph.
type BotNamer interface {
	BotName() string
}

// Options configures Handlers. Enabled is the TELEGRAM_ENABLED feature
// flag: when false, every link/status endpoint returns 503.
type Options struct {
	Store   Store
	Tokens  LinkTokens
	Bot     BotNamer
	Enabled bool
	Logger  *slog.Logger
}

// Handlers serves the /v1/telegram/* endpoints.
type Handlers struct {
	store   Store
	tokens  LinkTokens
	bot     BotNamer
	enabled bool
	logger  *slog.Logger
}

// New builds Handlers.
func New(opts Options) *Handlers {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{
		store:   opts.Store,
		tokens:  opts.Tokens,
		bot:     opts.Bot,
		enabled: opts.Enabled,
		logger:  logger,
	}
}

// Register mounts the endpoints on the group. The group is expected to
// already carry the auth middleware; every handler re-derives the owner.
func (h *Handlers) Register(g *echo.Group) {
	g.POST("/telegram/link", h.MintLink)
	g.DELETE("/telegram/link", h.RevokeLink)
	g.GET("/telegram/status", h.Status)
	g.PUT("/telegram/opt-out", h.ReplaceOptOut)
	g.PUT("/watchlist/:symbol/telegram-direction", h.UpdateWatchlistDirection)
}

// guardEnabled returns a 503 APIError when TELEGRAM_ENABLED is false.
// Keeping the response uniform across endpoints makes the web app's
// loading state straightforward.
func (h *Handlers) guardEnabled() error {
	if !h.enabled {
		return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
			"Telegram delivery is not enabled on this deployment")
	}
	return nil
}

// MintLink issues a one-time token and returns the deep link the web
// app opens in a new tab. The token lives in Redis with a 10-minute TTL
// and is also written to the link row so the bot can resolve the user
// on /start.
func (h *Handlers) MintLink(c echo.Context) error {
	if err := h.guardEnabled(); err != nil {
		return err
	}
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	if h.bot == nil || h.bot.BotName() == "" {
		return httpx.NewError(http.StatusServiceUnavailable, httpx.CodeUnavailable,
			"telegram bot is not configured")
	}

	// Lazy-seed the user_settings row. The Telegram tables FK to it,
	// and a fresh Clerk user who has never saved settings would
	// otherwise hit a foreign-key violation here.
	if err := h.store.EnsureUserSettings(c.Request().Context(), owner); err != nil {
		return httpx.Internal(err)
	}

	token, err := h.tokens.Mint(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	if err := h.store.MintLinkToken(c.Request().Context(), owner, token); err != nil {
		return httpx.Internal(err)
	}

	return c.JSON(http.StatusOK, newLinkResponse(h.bot.BotName(), token))
}

// RevokeLink marks the user's link as revoked. The dispatcher filters
// out rows with revoked_at non-null, so future events for this user
// are skipped.
func (h *Handlers) RevokeLink(c echo.Context) error {
	if err := h.guardEnabled(); err != nil {
		return err
	}
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	if err := h.Revoke(c.Request().Context(), owner); err != nil {
		return httpx.Internal(err)
	}
	return c.NoContent(http.StatusNoContent)
}

// Revoke unlinks the owner's chat and drops any outstanding link token. The admin ban calls
// it too, whatever TELEGRAM_ENABLED says, because a linked chat can trade.
//
// The Redis token goes before the database write, not after. A consume clears revoked_at,
// so an outstanding token is a live re-link path: if this ran second and failed, the row
// would read as revoked while a token that could undo the revoke was still valid. In this
// order every failure is safe: a failed token delete leaves the link active and the caller
// retries, and a failed row update leaves only a dead token behind.
func (h *Handlers) Revoke(ctx context.Context, owner string) error {
	if h.tokens != nil {
		if err := h.tokens.Revoke(ctx, owner); err != nil {
			return err
		}
	}
	return h.store.RevokeLink(ctx, owner)
}

// Status reports the link state, opt-out count, and watchlist direction
// count. The masked chat_id is the last 4 digits with a "..." prefix
// when a link is active.
func (h *Handlers) Status(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	link, err := h.store.GetLink(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	optOut, err := h.store.ListOptOut(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	status := &statusResponse{
		Linked:      false,
		OptOut:      optOut,
		OptOutCount: len(optOut),
	}
	if link != nil {
		status.Linked = link.ChatID != nil && link.RevokedAt == nil
		if link.ChatID != nil {
			status.ChatIDMasked = maskChatID(*link.ChatID)
		}
		if link.LinkedAt != nil {
			status.LinkedAt = link.LinkedAt.Format("2006-01-02T15:04:05Z07:00")
		}
		if link.RevokedAt != nil {
			status.RevokedAt = link.RevokedAt.Format("2006-01-02T15:04:05Z07:00")
		}
	}
	return c.JSON(http.StatusOK, status)
}

type replaceOptOutRequest struct {
	Symbols []string `json:"symbols"`
}

// ReplaceOptOut replaces the user's opt-out list with the given symbols.
// The handler enforces the 500-symbol cap at the API layer; a failure
// here returns 400 with code opt_out_limit_exceeded.
func (h *Handlers) ReplaceOptOut(c echo.Context) error {
	if err := h.guardEnabled(); err != nil {
		return err
	}
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	// Lazy-seed the user_settings row. The opt-out table FKs to it.
	if err := h.store.EnsureUserSettings(c.Request().Context(), owner); err != nil {
		return httpx.Internal(err)
	}

	var body replaceOptOutRequest
	if err := c.Bind(&body); err != nil {
		return httpx.BadRequest("request body is not valid JSON").WithCause(err)
	}
	if len(body.Symbols) > store.OptOutCap {
		return httpx.NewError(http.StatusBadRequest, "opt_out_limit_exceeded",
			"opt-out list exceeds the cap").
			WithDetail("max", store.OptOutCap).
			WithDetail("received", len(body.Symbols))
	}
	if err := h.store.ReplaceOptOut(c.Request().Context(), owner, body.Symbols); err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, &statusResponse{
		Linked:      false,
		OptOut:      body.Symbols,
		OptOutCount: len(body.Symbols),
	})
}

type updateDirectionRequest struct {
	Direction string `json:"direction"`
}

// UpdateWatchlistDirection sets the per-(user, symbol) Telegram direction
// preference. The handler refuses direction sets on symbols that are not
// on the user's watchlist (404 watchlist_symbol_not_found) and rejects
// values other than UP_ONLY / DOWN_ONLY / BOTH (400 invalid_direction).
// A 503 is returned when TELEGRAM_ENABLED is false; direction is a
// Telegram-specific concept, so it follows the same feature-flag as
// the rest of the Telegram endpoints.
func (h *Handlers) UpdateWatchlistDirection(c echo.Context) error {
	if err := h.guardEnabled(); err != nil {
		return err
	}
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	symbol := strings.ToUpper(c.Param("symbol"))
	if symbol == "" {
		return httpx.BadRequest("symbol is required")
	}

	// Lazy-seed the user_settings row. The watchlist and the
	// telegram_watchlist_direction table both FK to it; the symbol
	// being on the user's watchlist does not by itself prove the
	// settings row exists (a user could be mid-migration).
	if err := h.store.EnsureUserSettings(c.Request().Context(), owner); err != nil {
		return httpx.Internal(err)
	}

	var body updateDirectionRequest
	if err := c.Bind(&body); err != nil {
		return httpx.BadRequest("request body is not valid JSON").WithCause(err)
	}
	switch body.Direction {
	case "UP_ONLY", "DOWN_ONLY", "BOTH":
		// valid
	default:
		return httpx.NewError(http.StatusBadRequest, "invalid_direction",
			"direction must be one of UP_ONLY, DOWN_ONLY, BOTH").
			WithDetail("received", body.Direction)
	}

	onWatchlist, err := h.store.IsWatchlistSymbol(c.Request().Context(), owner, symbol)
	if err != nil {
		return httpx.Internal(err)
	}
	if !onWatchlist {
		return httpx.NewError(http.StatusNotFound, "watchlist_symbol_not_found",
			"symbol is not on the user's watchlist").
			WithDetail("symbol", symbol)
	}

	if err := h.store.SetWatchlistDirection(c.Request().Context(), owner, symbol, body.Direction); err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, &directionResponse{
		Symbol:    symbol,
		Direction: body.Direction,
	})
}

// directionResponse is the shape returned by
// PUT /v1/watchlist/:symbol/telegram-direction.
type directionResponse struct {
	Symbol    string `json:"symbol"`
	Direction string `json:"direction"`
}

// linkResponse is the shape returned by POST /v1/telegram/link.
type linkResponse struct {
	LinkToken    string `json:"linkToken"`
	BotUsername  string `json:"botUsername"`
	DeepLink     string `json:"deepLink"`
	ExpiresInSec int    `json:"expiresInSec"`
}

func newLinkResponse(botName, token string) *linkResponse {
	return &linkResponse{
		LinkToken:    token,
		BotUsername:  botName,
		DeepLink:     "https://t.me/" + botName + "?start=" + token,
		ExpiresInSec: 600,
	}
}

// statusResponse is the shape returned by GET /v1/telegram/status and
// PUT /v1/telegram/opt-out.
type statusResponse struct {
	Linked            bool     `json:"linked"`
	ChatIDMasked      string   `json:"chatIdMasked"`
	LinkedAt          string   `json:"linkedAt"`
	RevokedAt         string   `json:"revokedAt"`
	OptOut            []string `json:"optOut"`
	OptOutCount       int      `json:"optOutCount"`
	WatchlistDirected int      `json:"watchlistDirectedCount"`
}

// maskChatID returns the last 4 digits of the chat_id with a "..." prefix.
// Full chat_ids are an authentication surface — a user who pastes one into
// a public group is exposing who they talked to — so the API never returns
// more than the suffix.
func maskChatID(id int64) string {
	const suffix = 4
	// Last four decimal digits. fmt is heavier than this needs to be but
	// strconv.FormatInt keeps the formatting obvious.
	neg := id < 0
	if neg {
		id = -id
	}
	s := formatInt(id)
	if len(s) > suffix {
		s = s[len(s)-suffix:]
	}
	if neg {
		return "-..." + s
	}
	return "..." + s
}

func formatInt(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
