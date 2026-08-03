// Package alertapi serves an account's persisted alert history and read state, and keeps
// that history bounded.
//
// Like accountapi, every handler derives its owner from the verified token and passes it
// into a statement that filters on it. No handler accepts an account identifier, and no
// store method reaches an alert by identifier alone — an alert is always addressed as "this
// id, belonging to me", so there is no shape a handler could take that reads somebody
// else's feed.
package alertapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// Page sizes.
//
// The default is one screen's worth of scrolling on a phone plus room to keep scrolling
// while the next page loads. The maximum exists because the page is what a single response
// has to hold in memory and serialize; a client wanting the whole history pages for it,
// which is what the cursor is for.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// MaxBulkMarkRead bounds one bulk mark-read. It is far above any real selection — the
// realistic bulk action is "all", which has its own flag — and exists so a malformed body
// cannot turn one request into an unbounded array of identifiers to parse.
const MaxBulkMarkRead = 1_000

// Store is the alert surface these endpoints need.
type Store interface {
	AlertHistory(ctx context.Context, owner string, query store.AlertQuery) (store.AlertPage, error)
	UnreadAlertCount(ctx context.Context, owner string) (int, error)
	MarkAlertRead(ctx context.Context, owner, id string) (bool, error)
	MarkAlertsRead(ctx context.Context, owner string, ids []string) (int, error)
	MarkAllAlertsRead(ctx context.Context, owner string) (int, error)
}

// Options configures the handlers.
type Options struct {
	Store  Store
	Logger *slog.Logger
}

// Handlers serves the alert endpoints.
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
	g.GET("/alerts", h.History)
	g.GET("/alerts/unread", h.UnreadCount)
	g.POST("/alerts/read", h.MarkRead)
	g.POST("/alerts/:id/read", h.MarkOneRead)
}

// Alert is one persisted alert as it is served.
type Alert struct {
	ID     string               `json:"id"`
	Type   alerts.Type          `json:"type"`
	Symbol string               `json:"symbol"`
	// Timeframe is absent for multi-timeframe alerts, which are not scoped to one.
	Timeframe      indicators.Timeframe      `json:"timeframe,omitempty"`
	Timeframes     []indicators.Timeframe    `json:"timeframes"`
	Direction      indicators.TrendDirection `json:"direction"`
	CandleOpenTime int64                     `json:"candleOpenTime"`
	EmaDistance    float64                   `json:"emaDistance"`
	Price          float64                   `json:"price"`
	WithStructure  *bool                     `json:"withStructure,omitempty"`
	FiredAt        time.Time                 `json:"firedAt"`
	Read           bool                      `json:"read"`
	ReadAt         *time.Time                `json:"readAt,omitempty"`
	// Suppressed and SuppressedReason are only ever set on rows the caller asked to see:
	// they describe an alert that fired and was held back rather than one that was shown.
	Suppressed       bool   `json:"suppressed,omitempty"`
	SuppressedReason string `json:"suppressedReason,omitempty"`
	// CycleID identifies the scan cycle that raised the alert, so "why did this fire"
	// resolves to that cycle's log lines.
	CycleID string `json:"cycleId,omitempty"`
}

// HistoryResponse is the shape of GET /v1/alerts.
type HistoryResponse struct {
	Alerts []Alert `json:"alerts"`
	Count  int     `json:"count"`
	// NextCursor is absent at the end of the history. It is present only when there is
	// genuinely another page, so a client can stop on its absence rather than by fetching an
	// empty one.
	NextCursor string `json:"nextCursor,omitempty"`
	// UnreadCount rides along so a badge stays correct without a second request, which is
	// what makes a mark-read on another device show up on the next fetch.
	UnreadCount int       `json:"unreadCount"`
	ServerAt    time.Time `json:"serverAt"`
}

// UnreadResponse is the shape of the unread count and of every mark-read reply, so a client
// updates its badge from the same response that changed it.
type UnreadResponse struct {
	UnreadCount int `json:"unreadCount"`
	// MarkedRead is how many rows this request changed. Absent on a plain read.
	MarkedRead *int `json:"markedRead,omitempty"`
}

// History serves one page of the caller's own alerts, newest first.
func (h *Handlers) History(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	query, err := historyQuery(c)
	if err != nil {
		return err
	}

	ctx := c.Request().Context()
	page, err := h.store.AlertHistory(ctx, owner, query)
	if err != nil {
		if errors.Is(err, store.ErrInvalidAlertID) {
			return httpx.BadRequest("cursor is not valid").WithDetail("field", "cursor")
		}
		return httpx.Internal(err)
	}

	unread, err := h.store.UnreadAlertCount(ctx, owner)
	if err != nil {
		return httpx.Internal(err)
	}

	response := HistoryResponse{
		Alerts:      make([]Alert, 0, len(page.Alerts)),
		Count:       len(page.Alerts),
		UnreadCount: unread,
		ServerAt:    time.Now().UTC(),
	}
	for _, alert := range page.Alerts {
		response.Alerts = append(response.Alerts, alertResponse(alert))
	}
	if page.HasMore {
		response.NextCursor = encodeCursor(page.Next)
	}

	return c.JSON(http.StatusOK, response)
}

// UnreadCount serves the caller's badge number on its own, for a client that wants it
// without pulling a page of history to get it.
func (h *Handlers) UnreadCount(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	unread, err := h.store.UnreadAlertCount(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, UnreadResponse{UnreadCount: unread})
}

// MarkOneRead marks a single alert read.
//
// Marking an already-read alert succeeds and keeps the original read time: the caller's
// intent is "this is read", which is already true, and a 404 on a retry would make the
// action non-idempotent for no gain.
func (h *Handlers) MarkOneRead(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	ctx := c.Request().Context()
	found, err := h.store.MarkAlertRead(ctx, owner, c.Param("id"))
	if err != nil {
		if errors.Is(err, store.ErrInvalidAlertID) {
			return httpx.BadRequest("alert id is malformed").WithDetail("field", "id")
		}
		return httpx.Internal(err)
	}
	if !found {
		// The same answer whether the alert belongs to another account or does not exist:
		// telling them apart would confirm another account's alert to anyone guessing.
		return httpx.NotFound("no such alert")
	}

	return h.unreadReply(c, ctx, owner, 1)
}

type markReadRequest struct {
	IDs []string `json:"ids"`
	// All has to be asked for explicitly. Treating an absent or empty `ids` as "everything"
	// would let a client bug that sent no identifiers clear the whole account's unread
	// state, which is not recoverable.
	All bool `json:"all"`
}

// MarkRead marks a named set of alerts read, or all of them.
func (h *Handlers) MarkRead(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}

	var body markReadRequest
	if err := c.Bind(&body); err != nil {
		return httpx.BadRequest("request body is not valid JSON").WithCause(err)
	}

	switch {
	case body.All && len(body.IDs) > 0:
		return httpx.BadRequest(`"all" and "ids" cannot both be given`).
			WithDetail("field", "all")
	case !body.All && len(body.IDs) == 0:
		return httpx.BadRequest(`one of "ids" or "all" is required`).
			WithDetail("field", "ids")
	case len(body.IDs) > MaxBulkMarkRead:
		return httpx.BadRequest("too many alert ids in one request").
			WithDetail("field", "ids").
			WithDetail("max", MaxBulkMarkRead)
	}

	ctx := c.Request().Context()

	var changed int
	if body.All {
		changed, err = h.store.MarkAllAlertsRead(ctx, owner)
	} else {
		changed, err = h.store.MarkAlertsRead(ctx, owner, body.IDs)
	}
	if err != nil {
		if errors.Is(err, store.ErrInvalidAlertID) {
			return httpx.BadRequest("an alert id is malformed").WithDetail("field", "ids")
		}
		return httpx.Internal(err)
	}

	return h.unreadReply(c, ctx, owner, changed)
}

// unreadReply answers a mark-read with the count it produced, so a client's badge comes from
// the same response that changed it rather than from a follow-up request that could race
// another device.
func (h *Handlers) unreadReply(
	c echo.Context, ctx context.Context, owner string, changed int,
) error {
	unread, err := h.store.UnreadAlertCount(ctx, owner)
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, UnreadResponse{UnreadCount: unread, MarkedRead: &changed})
}

func alertResponse(alert store.Alert) Alert {
	timeframes := alert.Timeframes
	if timeframes == nil {
		timeframes = []indicators.Timeframe{}
	}
	return Alert{
		ID:               alert.ID,
		Type:             alert.Type,
		Symbol:           alert.Symbol,
		Timeframe:        alert.Timeframe,
		Timeframes:       timeframes,
		Direction:        alert.Direction,
		CandleOpenTime:   alert.CandleOpenTime,
		EmaDistance:      alert.EmaDistance,
		Price:            alert.Price,
		WithStructure:    alert.WithStructure,
		FiredAt:          alert.FiredAt,
		Read:             alert.ReadAt != nil,
		ReadAt:           alert.ReadAt,
		Suppressed:       alert.Suppressed,
		SuppressedReason: alert.SuppressedReason,
		CycleID:          alert.CycleID,
	}
}

func historyQuery(c echo.Context) (store.AlertQuery, error) {
	query := store.AlertQuery{Limit: DefaultPageSize}

	if raw := c.QueryParam("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > MaxPageSize {
			return store.AlertQuery{}, httpx.BadRequest("limit is out of range").
				WithDetail("field", "limit").
				WithDetail("max", MaxPageSize)
		}
		query.Limit = limit
	}

	if raw := c.QueryParam("cursor"); raw != "" {
		cursor, ok := decodeCursor(raw)
		if !ok {
			// Rejected rather than treated as the start of the history: silently serving page
			// one for an unreadable cursor would look to a client like the feed had reset.
			return store.AlertQuery{}, httpx.BadRequest("cursor is not valid").
				WithDetail("field", "cursor")
		}
		query.Cursor = cursor
	}

	query.IncludeSuppressed = c.QueryParam("includeSuppressed") == "true"

	return query, nil
}
