// Package signalbotapi serves the signal bot's configuration and decision log under
// /v1/paper/bot. The owner is always the verified Clerk subject.
package signalbotapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// maxBody bounds the configuration body.
const maxBody = 4 << 10

// Store is the bot persistence the handlers use.
type Store interface {
	GetConfig(ctx context.Context, owner string) (store.SignalBotConfig, bool, error)
	PutConfig(ctx context.Context, c store.SignalBotConfig) (store.SignalBotConfig, error)
	ListDecisions(ctx context.Context, owner, cursor string, limit int) ([]store.SignalBotDecision, string, error)
	Trades(ctx context.Context, owner string) ([]store.SignalBotClose, error)
}

// Accounts makes sure the owner's user_settings row exists before the first write.
type Accounts interface {
	EnsureUserSettings(ctx context.Context, owner string) error
}

// Options configures the handlers.
type Options struct {
	Store    Store
	Accounts Accounts
	// Backtest is optional; nil leaves POST /paper/bot/backtest unmounted.
	Backtest *BacktestOptions
	Logger   *slog.Logger
}

// Handlers serves the bot endpoints.
type Handlers struct {
	store    Store
	accounts Accounts
	backtest *backtester
	logger   *slog.Logger
}

// New builds the handlers.
func New(opts Options) *Handlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	h := &Handlers{store: opts.Store, accounts: opts.Accounts, logger: opts.Logger}
	if opts.Backtest != nil {
		bt := *opts.Backtest
		if bt.Now == nil {
			bt.Now = time.Now
		}
		h.backtest = &backtester{BacktestOptions: bt}
	}
	return h
}

// Register mounts the routes on an authenticated group.
func (h *Handlers) Register(g *echo.Group) {
	g.GET("/paper/bot", h.GetConfig)
	g.PUT("/paper/bot", h.PutConfig)
	g.GET("/paper/bot/decisions", h.ListDecisions)
	g.GET("/paper/bot/trades", h.ListTrades)
	if h.backtest != nil {
		g.POST("/paper/bot/backtest", h.Backtest)
	}
}

type configDTO struct {
	Enabled       bool   `json:"enabled"`
	Timeframe     string `json:"timeframe"`
	MarginUSDT    string `json:"marginUsdt"`
	Leverage      int    `json:"leverage"`
	MaxPositions  int    `json:"maxPositions"`
	StopLossPct   string `json:"stopLossPct"`
	TakeProfitPct string `json:"takeProfitPct"`
	Direction     string `json:"direction"`
	SymbolScope   string `json:"symbolScope"`
	OnOpposite    string `json:"onOpposite"`
	// EntryBollinger, MinVolumeRatio ("0" is off) and TrailingStop (OFF or EMA7).
	EntryBollinger bool       `json:"entryBollinger"`
	MinVolumeRatio string     `json:"minVolumeRatio"`
	TrailingStop   string     `json:"trailingStop"`
	UpdatedAt      *time.Time `json:"updatedAt"`
}

// configBody is the PUT body: the whole configuration. Every field is required except the
// options added later, which default to the behaviour from before they existed, so a web
// build older than the API keeps saving.
type configBody struct {
	Enabled        *bool   `json:"enabled"`
	Timeframe      *string `json:"timeframe"`
	MarginUSDT     *string `json:"marginUsdt"`
	Leverage       *int    `json:"leverage"`
	MaxPositions   *int    `json:"maxPositions"`
	StopLossPct    *string `json:"stopLossPct"`
	TakeProfitPct  *string `json:"takeProfitPct"`
	Direction      *string `json:"direction"`
	SymbolScope    *string `json:"symbolScope"`
	OnOpposite     *string `json:"onOpposite"`
	EntryBollinger *bool   `json:"entryBollinger"`
	MinVolumeRatio *string `json:"minVolumeRatio"`
	TrailingStop   *string `json:"trailingStop"`
}

type decisionDTO struct {
	ID              string    `json:"id"`
	EventID         string    `json:"eventId"`
	Symbol          string    `json:"symbol"`
	Timeframe       string    `json:"timeframe"`
	Direction       string    `json:"direction"`
	Status          string    `json:"status"`
	Reason          *string   `json:"reason"`
	Message         *string   `json:"message"`
	PositionID      *string   `json:"positionId"`
	EntryPrice      *string   `json:"entryPrice"`
	StopPrice       *string   `json:"stopPrice"`
	TakeProfitPrice *string   `json:"takeProfitPrice"`
	CreatedAt       time.Time `json:"createdAt"`
}

type decisionsResponse struct {
	Decisions  []decisionDTO `json:"decisions"`
	NextBefore *string       `json:"nextBefore"`
}

// GetConfig returns the stored configuration, or the defaults with enabled false.
func (h *Handlers) GetConfig(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	cfg, found, err := h.store.GetConfig(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	if !found {
		return c.JSON(http.StatusOK, toConfigDTO(signalbot.DefaultConfig(), nil))
	}
	return c.JSON(http.StatusOK, toConfigDTO(signalbot.ConfigFromStore(cfg), &cfg.UpdatedAt))
}

// PutConfig replaces the configuration after validation.
func (h *Handlers) PutConfig(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	cfg, err := decodeConfig(c)
	if err != nil {
		return err
	}
	if err := signalbot.ValidateConfig(cfg); err != nil {
		return rejection(err)
	}
	if err := h.accounts.EnsureUserSettings(ctx, owner); err != nil {
		return httpx.Internal(err)
	}
	saved, err := h.store.PutConfig(ctx, cfg.Store(owner))
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, toConfigDTO(signalbot.ConfigFromStore(saved), &saved.UpdatedAt))
}

// ListDecisions returns one page of the caller's decisions, newest first.
func (h *Handlers) ListDecisions(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	limit := 50
	if raw := c.QueryParam("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			return httpx.BadRequest("limit must be an integer between 1 and 100")
		}
		limit = n
	}
	rows, next, err := h.store.ListDecisions(c.Request().Context(), owner, c.QueryParam("before"), limit)
	if errors.Is(err, store.ErrInvalidPaperCursor) {
		return httpx.BadRequest("before is not a valid cursor")
	}
	if err != nil {
		return httpx.Internal(err)
	}
	out := decisionsResponse{Decisions: make([]decisionDTO, 0, len(rows))}
	for _, d := range rows {
		out.Decisions = append(out.Decisions, toDecisionDTO(d))
	}
	if next != "" {
		out.NextBefore = &next
	}
	return c.JSON(http.StatusOK, out)
}

// tradesShown caps the trades listed; the summary counts every stored one.
const tradesShown = 50

type tradeDTO struct {
	Symbol     string    `json:"symbol"`
	Timeframe  string    `json:"timeframe"`
	Direction  string    `json:"direction"`
	Leverage   int       `json:"leverage"`
	EntryPrice string    `json:"entryPrice"`
	ExitPrice  string    `json:"exitPrice"`
	CloseKind  string    `json:"closeKind"`
	NetPnl     string    `json:"netPnl"`
	Fees       string    `json:"fees"`
	OpenedAt   time.Time `json:"openedAt"`
	ClosedAt   time.Time `json:"closedAt"`
}

type tradesSummaryDTO struct {
	Trades int    `json:"trades"`
	Wins   int    `json:"wins"`
	NetPnl string `json:"netPnl"`
	Fees   string `json:"fees"`
}

type tradesResponse struct {
	Summary tradesSummaryDTO `json:"summary"`
	Trades  []tradeDTO       `json:"trades"`
}

// ListTrades returns the caller's closed bot positions, newest first, with a summary over all
// of them. Net PnL is realized PnL minus fees, without funding, as in the close notice.
func (h *Handlers) ListTrades(c echo.Context) error {
	owner, err := auth.Owner(c)
	if err != nil {
		return err
	}
	rows, err := h.store.Trades(c.Request().Context(), owner)
	if err != nil {
		return httpx.Internal(err)
	}
	return c.JSON(http.StatusOK, summarizeTrades(rows))
}

func summarizeTrades(rows []store.SignalBotClose) tradesResponse {
	out := tradesResponse{Trades: make([]tradeDTO, 0, min(len(rows), tradesShown))}
	net, fees := decimal.Zero, decimal.Zero
	for i, r := range rows {
		pnl := r.RealizedPnL.Sub(r.Fees)
		net, fees = net.Add(pnl), fees.Add(r.Fees)
		if pnl.IsPositive() {
			out.Summary.Wins++
		}
		if i < tradesShown {
			out.Trades = append(out.Trades, tradeDTO{
				Symbol: r.Symbol, Timeframe: r.Timeframe, Direction: r.Direction, Leverage: r.Leverage,
				EntryPrice: r.EntryPrice.String(), ExitPrice: r.ExitPrice.String(), CloseKind: signalbot.CloseKind(r),
				NetPnl: pnl.String(), Fees: r.Fees.String(), OpenedAt: r.OpenedAt.UTC(), ClosedAt: r.ClosedAt.UTC(),
			})
		}
	}
	out.Summary.Trades, out.Summary.NetPnl, out.Summary.Fees = len(rows), net.String(), fees.String()
	return out
}

func decodeConfig(c echo.Context) (signalbot.Config, error) {
	var body configBody
	if err := decodeBody(c, &body); err != nil {
		return signalbot.Config{}, err
	}
	return configFrom(body)
}

// decodeBody reads a bounded JSON object with no unknown fields into dst.
func decodeBody(c echo.Context, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return httpx.PayloadTooLarge("request body is too large")
		}
		return invalid("request body must be a JSON object with string decimal fields")
	}
	return nil
}

// configFrom checks every configuration field is present and parses the decimals.
func configFrom(body configBody) (signalbot.Config, error) {
	if body.Enabled == nil || body.Timeframe == nil || body.Leverage == nil || body.MaxPositions == nil {
		return signalbot.Config{}, invalid("enabled, timeframe, marginUsdt, leverage, maxPositions, stopLossPct and takeProfitPct are all required")
	}
	def := signalbot.DefaultConfig()
	cfg := signalbot.Config{
		Enabled: *body.Enabled, Timeframe: *body.Timeframe, Leverage: *body.Leverage, MaxPositions: *body.MaxPositions,
		Direction: orDefault(body.Direction, def.Direction), SymbolScope: orDefault(body.SymbolScope, def.SymbolScope),
		OnOpposite: orDefault(body.OnOpposite, def.OnOpposite), TrailingStop: orDefault(body.TrailingStop, def.TrailingStop),
		EntryBollinger: body.EntryBollinger != nil && *body.EntryBollinger,
	}
	if body.MinVolumeRatio != nil {
		v, err := decimal.NewFromString(*body.MinVolumeRatio)
		if err != nil {
			return signalbot.Config{}, invalid("minVolumeRatio must be a decimal string")
		}
		cfg.MinVolumeRatio = v
	}
	for _, f := range []struct {
		name string
		raw  *string
		dst  *decimal.Decimal
	}{
		{"marginUsdt", body.MarginUSDT, &cfg.MarginUSDT},
		{"stopLossPct", body.StopLossPct, &cfg.StopLossPct},
		{"takeProfitPct", body.TakeProfitPct, &cfg.TakeProfitPct},
	} {
		if f.raw == nil {
			return signalbot.Config{}, invalid(f.name + " is required")
		}
		v, err := decimal.NewFromString(*f.raw)
		if err != nil {
			return signalbot.Config{}, invalid(f.name + " must be a decimal string")
		}
		*f.dst = v
	}
	return cfg, nil
}

func orDefault(v *string, def string) string {
	if v == nil {
		return def
	}
	return *v
}

func invalid(msg string) error {
	return httpx.NewError(http.StatusBadRequest, papertrade.ErrInvalidBotConfig.Code, msg)
}

// rejection turns a validation error into its 400.
func rejection(err error) error {
	var r *papertrade.Error
	if errors.As(err, &r) {
		return httpx.NewError(http.StatusBadRequest, r.Code, r.Message)
	}
	return httpx.Internal(err)
}

func toConfigDTO(c signalbot.Config, updated *time.Time) configDTO {
	return configDTO{
		Enabled: c.Enabled, Timeframe: c.Timeframe, MarginUSDT: c.MarginUSDT.String(), Leverage: c.Leverage,
		MaxPositions: c.MaxPositions, StopLossPct: c.StopLossPct.String(), TakeProfitPct: c.TakeProfitPct.String(),
		Direction: c.Direction, SymbolScope: c.SymbolScope, OnOpposite: c.OnOpposite,
		EntryBollinger: c.EntryBollinger, MinVolumeRatio: c.MinVolumeRatio.String(), TrailingStop: c.TrailingStop,
		UpdatedAt: updated,
	}
}

func toDecisionDTO(d store.SignalBotDecision) decisionDTO {
	out := decisionDTO{
		ID: d.ID.String(), EventID: d.EventID, Symbol: d.Symbol, Timeframe: d.Timeframe, Direction: d.Direction, Status: d.Status,
		Reason: optional(d.Reason), Message: optional(d.Message), CreatedAt: d.CreatedAt,
		EntryPrice: nullDecimal(d.EntryPrice), StopPrice: nullDecimal(d.StopPrice), TakeProfitPrice: nullDecimal(d.TakeProfitPrice),
	}
	if d.PositionID != nil {
		id := d.PositionID.String()
		out.PositionID = &id
	}
	return out
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullDecimal(v decimal.NullDecimal) *string {
	if !v.Valid {
		return nil
	}
	s := v.Decimal.String()
	return &s
}
