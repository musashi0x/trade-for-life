// Package adminapi serves /v1/admin: the admin dashboard's user list, per-user views and
// write actions.
//
// Admin status is the verified Clerk subject being on ADMIN_USER_IDS, and nothing else. A
// route under /users/:userId runs an existing user handler with the path's user as owner,
// so admin reads and writes get exactly the user's DTOs and validation. Those handlers are
// mounted one by one from an explicit table; nothing that places orders or moves money is
// on it.
package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"golang.org/x/sync/errgroup"

	"github.com/musashi0x/trade-for-life/apps/api/internal/accountapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbotapi"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegramapi"
)

// Error codes the admin API adds to the envelope.
const (
	CodeUserNotFound   = "ADMIN_USER_NOT_FOUND"
	CodeCannotBanAdmin = "ADMIN_CANNOT_BAN_ADMIN"
	CodeUpstreamFailed = "ADMIN_UPSTREAM_FAILED"
	CodeNoPaperAccount = "ADMIN_NO_PAPER_ACCOUNT"
	defaultListLimit   = 50
	maxListLimit       = 100
	maxQueryLength     = 200
	defaultAuditLimit  = 50
	maxAuditLimit      = 100
	// FilterBanned is the one user filter Clerk applies; the others are store.Filter*.
	FilterBanned = "banned"
)

// Store is the admin store's surface.
type Store interface {
	RecordAudit(ctx context.Context, e store.AdminAuditEntry) (int64, error)
	ListAudit(ctx context.Context, target string, before int64, limit int) ([]store.AdminAuditEntry, error)
	UserSummaries(ctx context.Context, ids []string) (map[string]store.AdminUserSummary, error)
	FilteredUserIDs(ctx context.Context, filter string, offset, limit int) ([]string, int, error)
	OverviewTotals(ctx context.Context) (store.AdminOverviewTotals, error)
	DisableSignalBot(ctx context.Context, owner string) (bool, error)
	PaperPresence(ctx context.Context, owner string) (spot, futures bool, err error)
}

// Reused are the user handlers the admin routes mount under a swapped owner. A nil entry
// is a feature that is off, and its admin routes are not mounted.
type Reused struct {
	Account  *accountapi.Handlers
	Telegram *telegramapi.Handlers
	Paper    *paperapi.Handlers
	Futures  *paperapi.FuturesHandlers
	Bot      *signalbotapi.Handlers
}

// Options configures the handlers.
type Options struct {
	AdminIDs []string
	Store    Store
	Clerk    Directory
	Reused   Reused
	Logger   *slog.Logger
}

// Handlers serves /v1/admin.
type Handlers struct {
	admins map[string]struct{}
	store  Store
	clerk  Directory
	reused Reused
	logger *slog.Logger
}

// New builds the handlers.
func New(opts Options) *Handlers {
	admins := make(map[string]struct{}, len(opts.AdminIDs))
	for _, id := range opts.AdminIDs {
		admins[id] = struct{}{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Handlers{admins: admins, store: opts.Store, clerk: opts.Clerk, reused: opts.Reused, logger: opts.Logger}
}

// Register mounts the admin routes on g, which must already require a verified session.
// Every route below is listed explicitly; adding one is a deliberate edit to this table.
func (h *Handlers) Register(g *echo.Group) {
	a := g.Group("/admin", h.requireAdmin)
	a.GET("/me", h.Me)
	a.GET("/overview", h.Overview)
	a.GET("/users", h.ListUsers)
	a.GET("/audit", h.ListAudit)

	u := a.Group("/users/:userId", h.targetUser)
	u.GET("", h.GetUser)
	u.POST("/ban", h.Ban, h.write("user.ban"))
	u.POST("/unban", h.Unban, h.write("user.unban"))

	r := h.reused
	if r.Account != nil {
		u.GET("/settings", r.Account.GetSettings)
		u.PUT("/settings", r.Account.SaveSettings, h.write("settings.replace"))
		u.GET("/watchlist", r.Account.GetWatchlist)
		u.PUT("/watchlist", r.Account.ReplaceWatchlist, h.write("watchlist.replace"))
	}
	if r.Telegram != nil {
		u.GET("/telegram/status", r.Telegram.Status)
		u.DELETE("/telegram/link", r.Telegram.RevokeLink, h.write("telegram.unlink"))
	}
	if r.Paper != nil {
		// The paper handlers create the account on first use, so a read for a user who never
		// opened one is refused instead of quietly funding them.
		u.GET("/paper/account", r.Paper.GetAccount, h.paperExists(false))
		u.GET("/paper/orders", r.Paper.ListOrders, h.paperExists(false))
		u.GET("/paper/fills", r.Paper.ListFills, h.paperExists(false))
		u.POST("/paper/account/reset", r.Paper.ResetAccount, h.write("paper.reset"))
	}
	if r.Futures != nil {
		u.GET("/paper/futures/account", r.Futures.GetAccount, h.paperExists(true))
		u.GET("/paper/futures/positions", r.Futures.ListPositions, h.paperExists(true))
		u.GET("/paper/futures/orders", r.Futures.ListOrders, h.paperExists(true))
	}
	if r.Bot != nil {
		u.GET("/paper/bot", r.Bot.GetConfig)
		u.PUT("/paper/bot", r.Bot.PutConfig, h.write("bot.replace"))
		u.GET("/paper/bot/decisions", r.Bot.ListDecisions)
		u.GET("/paper/bot/trades", r.Bot.ListTrades)
	}
}

// Me answers 200 to an admin; requireAdmin already answered 404 to everyone else.
func (h *Handlers) Me(c echo.Context) error {
	actor, _ := ActorFromContext(c.Request().Context())
	return c.JSON(http.StatusOK, map[string]string{"id": actor})
}

// UserRow is one entry of the user list: the Clerk profile plus what Postgres holds.
// ClerkMissing marks a user a Postgres filter matched whom Clerk no longer has.
type UserRow struct {
	Profile
	ClerkMissing         bool    `json:"clerkMissing,omitempty"`
	HasSettings          bool    `json:"hasSettings"`
	WatchlistCount       int     `json:"watchlistCount"`
	HasPaperAccount      bool    `json:"hasPaperAccount"`
	FuturesBalance       *string `json:"futuresBalance"`
	OpenFuturesPositions int     `json:"openFuturesPositions"`
	BotEnabled           bool    `json:"botEnabled"`
	BotTimeframe         *string `json:"botTimeframe"`
	TelegramLinked       bool    `json:"telegramLinked"`
	OpenBotPositions     int     `json:"openBotPositions"`
	BotTradeCount        int     `json:"botTradeCount"`
	BotNetPnl            *string `json:"botNetPnl"`
	IsAdmin              bool    `json:"isAdmin"`
}

// ListUsers pages users newest first and joins each to its stored data. With no filter or
// filter=banned, Clerk pages and counts. With a Postgres filter, Postgres pages and counts the
// matching ids and Clerk is asked only for that page's profiles; search cannot combine with it.
func (h *Handlers) ListUsers(c echo.Context) error {
	offset, err := intParam(c, "offset", 0, 0, 1<<30)
	if err != nil {
		return err
	}
	limit, err := intParam(c, "limit", defaultListLimit, 1, maxListLimit)
	if err != nil {
		return err
	}
	query := c.QueryParam("query")
	if len(query) > maxQueryLength {
		return httpx.BadRequest("query is too long")
	}
	filter := c.QueryParam("filter")
	switch filter {
	case "", FilterBanned:
	case store.FilterBotOn, store.FilterBotOpen, store.FilterTelegram:
		if query != "" {
			return httpx.BadRequest("search cannot be combined with the " + filter + " filter")
		}
	default:
		return httpx.BadRequest("filter must be one of bot_on, bot_open, telegram, banned")
	}

	ctx := c.Request().Context()
	var profiles []Profile
	var total int
	missing := map[string]bool{}
	if filter == "" || filter == FilterBanned {
		profiles, total, err = h.clerk.List(ctx, query, filter == FilterBanned, offset, limit)
		if err != nil {
			return upstreamFailed(err)
		}
	} else {
		var ids []string
		ids, total, err = h.store.FilteredUserIDs(ctx, filter, offset, limit)
		if err != nil {
			return httpx.Internal(err)
		}
		found, err := h.clerk.ListByIDs(ctx, ids)
		if err != nil {
			return upstreamFailed(err)
		}
		byID := make(map[string]Profile, len(found))
		for _, p := range found {
			byID[p.ID] = p
		}
		profiles = make([]Profile, 0, len(ids))
		for _, id := range ids {
			p, ok := byID[id]
			if !ok {
				p, missing[id] = Profile{ID: id}, true
			}
			profiles = append(profiles, p)
		}
	}

	ids := make([]string, 0, len(profiles))
	for _, p := range profiles {
		ids = append(ids, p.ID)
	}
	sums, err := h.store.UserSummaries(ctx, ids)
	if err != nil {
		return httpx.Internal(err)
	}

	rows := make([]UserRow, 0, len(profiles))
	for _, p := range profiles {
		row := UserRow{Profile: p, ClerkMissing: missing[p.ID], IsAdmin: h.isAdmin(p.ID)}
		if s, ok := sums[p.ID]; ok {
			row.HasSettings = true
			row.WatchlistCount = s.WatchlistCount
			row.HasPaperAccount = s.HasPaperAccount
			if s.FuturesBalance.Valid {
				v := s.FuturesBalance.Decimal.String()
				row.FuturesBalance = &v
			}
			row.OpenFuturesPositions = s.OpenFuturesPositions
			row.BotEnabled = s.BotEnabled
			if s.BotTimeframe != "" {
				tf := s.BotTimeframe
				row.BotTimeframe = &tf
			}
			row.TelegramLinked = s.TelegramLinked
			row.OpenBotPositions = s.OpenBotPositions
			row.BotTradeCount = s.BotTradeCount
			if s.BotTradeCount > 0 {
				v := s.BotNetPnl.String()
				row.BotNetPnl = &v
			}
		}
		rows = append(rows, row)
	}
	var applied *string
	if filter != "" {
		applied = &filter
	}
	return c.JSON(http.StatusOK, map[string]any{"users": rows, "totalCount": total, "filter": applied})
}

// OverviewResponse is the overview strip. Users and Banned come from Clerk and are null when
// Clerk could not be reached; the rest come from Postgres.
type OverviewResponse struct {
	Users            *int   `json:"users"`
	Banned           *int   `json:"banned"`
	WithSettings     int    `json:"withSettings"`
	BotsEnabled      int    `json:"botsEnabled"`
	OpenBotPositions int    `json:"openBotPositions"`
	TelegramLinked   int    `json:"telegramLinked"`
	BotTrades        int    `json:"botTrades"`
	BotNetPnl        string `json:"botNetPnl"`
}

// Overview returns the totals across all users. A Clerk failure blanks only the two Clerk
// counts, so an outage there does not hide the Postgres figures.
func (h *Handlers) Overview(c echo.Context) error {
	ctx := c.Request().Context()
	var (
		totals          store.AdminOverviewTotals
		users, banned   int
		usersE, bannedE error
		g               errgroup.Group
	)
	g.Go(func() (err error) { totals, err = h.store.OverviewTotals(ctx); return err })
	g.Go(func() error { users, usersE = h.clerk.Count(ctx, false); return nil })
	g.Go(func() error { banned, bannedE = h.clerk.Count(ctx, true); return nil })
	if err := g.Wait(); err != nil {
		return httpx.Internal(err)
	}
	out := OverviewResponse{
		WithSettings: totals.WithSettings, BotsEnabled: totals.BotsEnabled, OpenBotPositions: totals.OpenBotPositions,
		TelegramLinked: totals.TelegramLinked, BotTrades: totals.BotTrades, BotNetPnl: totals.BotNetPnl.String(),
	}
	if err := errors.Join(usersE, bannedE); err != nil {
		logging.FromContext(ctx).Warn("admin overview: clerk counts unavailable", slog.Any("error", err))
	} else {
		out.Users, out.Banned = &users, &banned
	}
	return c.JSON(http.StatusOK, out)
}

// UserResponse is the per-user profile.
type UserResponse struct {
	Profile
	IsAdmin bool `json:"isAdmin"`
}

// GetUser returns the target's Clerk profile.
func (h *Handlers) GetUser(c echo.Context) error {
	target, _ := auth.OwnerFromContext(c.Request().Context())
	p, err := h.clerk.Get(c.Request().Context(), target)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return httpx.NewError(http.StatusNotFound, CodeUserNotFound, "no such user")
		}
		return upstreamFailed(err)
	}
	return c.JSON(http.StatusOK, UserResponse{Profile: p, IsAdmin: h.isAdmin(p.ID)})
}

// Ban turns the target's signal bot off and unlinks their Telegram chat, then bans them in
// Clerk. Those go first because neither the worker nor the Telegram dispatcher asks Clerk: a
// banned user's bot would keep trading, and a linked chat could still place orders. If Clerk
// fails both stay off, and repeating the request is safe.
func (h *Handlers) Ban(c echo.Context) error {
	ctx := c.Request().Context()
	target, _ := auth.OwnerFromContext(ctx)
	if h.isAdmin(target) {
		return httpx.NewError(http.StatusBadRequest, CodeCannotBanAdmin, "an admin cannot be banned here")
	}
	stopped, err := h.store.DisableSignalBot(ctx, target)
	if err != nil {
		return httpx.Internal(err)
	}
	if h.reused.Telegram != nil {
		if err := h.reused.Telegram.Revoke(ctx, target); err != nil {
			return httpx.Internal(err)
		}
	}
	p, err := h.clerk.Ban(ctx, target)
	if err != nil {
		logging.FromContext(ctx).Error("clerk ban failed after the bot was turned off",
			slog.Bool("bot_stopped", stopped), slog.Any("error", err))
		return upstreamFailed(err)
	}
	logging.FromContext(ctx).Info("user banned", slog.Bool("bot_stopped", stopped))
	return c.JSON(http.StatusOK, map[string]any{"user": UserResponse{Profile: p}, "botStopped": stopped})
}

// Unban lifts the Clerk ban. It leaves the bot off; the user or an admin turns it on.
func (h *Handlers) Unban(c echo.Context) error {
	ctx := c.Request().Context()
	target, _ := auth.OwnerFromContext(ctx)
	p, err := h.clerk.Unban(ctx, target)
	if err != nil {
		return upstreamFailed(err)
	}
	return c.JSON(http.StatusOK, map[string]any{"user": UserResponse{Profile: p, IsAdmin: h.isAdmin(p.ID)}})
}

// AuditEntry is one audit row as served.
type AuditEntry struct {
	ID        int64           `json:"id"`
	Actor     string          `json:"actor"`
	Target    string          `json:"target"`
	Action    string          `json:"action"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Request   json.RawMessage `json:"request"`
	CreatedAt time.Time       `json:"createdAt"`
}

// ListAudit pages the audit log newest first, optionally for one target.
func (h *Handlers) ListAudit(c echo.Context) error {
	target := c.QueryParam("target")
	if target != "" && !userIDPattern.MatchString(target) {
		return httpx.BadRequest("target must be a Clerk user id")
	}
	var before int64
	if raw := c.QueryParam("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			return httpx.BadRequest("before must be a positive integer")
		}
		before = v
	}
	limit, err := intParam(c, "limit", defaultAuditLimit, 1, maxAuditLimit)
	if err != nil {
		return err
	}
	rows, err := h.store.ListAudit(c.Request().Context(), target, before, limit)
	if err != nil {
		return httpx.Internal(err)
	}
	out := make([]AuditEntry, 0, len(rows))
	for _, r := range rows {
		req := r.Request
		if len(req) == 0 {
			req = json.RawMessage("null")
		}
		out = append(out, AuditEntry{ID: r.ID, Actor: r.Actor, Target: r.Target, Action: r.Action,
			Method: r.Method, Path: r.Path, Request: req, CreatedAt: r.CreatedAt})
	}
	var next *int64
	if len(rows) == limit {
		id := rows[len(rows)-1].ID
		next = &id
	}
	return c.JSON(http.StatusOK, map[string]any{"entries": out, "nextBefore": next})
}

func intParam(c echo.Context, name string, def, lo, hi int) (int, error) {
	raw := c.QueryParam(name)
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < lo || v > hi {
		return 0, httpx.BadRequest(name + " must be an integer between " + strconv.Itoa(lo) + " and " + strconv.Itoa(hi))
	}
	return v, nil
}
