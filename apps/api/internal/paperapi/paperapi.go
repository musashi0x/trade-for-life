// Package paperapi serves the authenticated paper-trading endpoints under /v1/paper:
//
//	GET    /account          balances, positions with PnL, equity (creates the account)
//	POST   /account/reset    back to the starting balance under a new epoch
//	POST   /account/deposit  add capped virtual USDT; never counted as profit
//	POST   /orders           place a MARKET, LIMIT, LIMIT_MAKER or stop-limit order
//	GET    /orders           list the current epoch's orders (?status=open|all&cursor=)
//	DELETE /orders/:id       cancel an open order (an OCO leg cancels its whole list)
//	POST   /orderList/oco    place an OCO list (a LIMIT_MAKER leg and a STOP_LOSS_LIMIT leg)
//	DELETE /orderList/:id    cancel an open OCO list
//	GET    /fills            fill history (?cursor=)
//	GET    /activity         change feed (?after=<seq>&limit=)
//	GET    /equity           hourly equity snapshots (?from=&to=, RFC 3339)
//	GET    /rules/:symbol    a symbol's trading rules and the server's fee rates
//
// Everything here is simulated: no handler talks to Binance, and every account, order and
// fill carries `simulated: true`. The wire shapes are the Paper* types in
// packages/contracts, which the web app is already built against.
//
// Handlers are thin. The arithmetic lives in internal/papertrade, the transactions and the
// per-account lock in internal/store.PaperStore; this package decodes and validates the
// request, reads the live price, calls the store, tells the worker about resting orders, and
// maps results to JSON. The owner comes only from auth.Owner(c), never from the request.
package paperapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// cancelReasonUser is recorded on an order the owner cancelled, so a later audit can tell it
// from a reset or a delisting cancel.
const cancelReasonUser = "USER"

// Equity range policy: the default window and the longest one a request may ask for. The cap
// matches how long snapshots are retained, so a wider window could only ever return less.
const (
	defaultEquityWindow = 7 * 24 * time.Hour
	maxEquityWindow     = 90 * 24 * time.Hour
)

// rulesCacheControl lets the browser reuse a symbol's rules for an hour. Binance changes
// filters rarely and every order is re-validated against the stored rules, so a stale copy can
// only make a display hint wrong, never let a bad order through. private because the response
// sits behind auth.
const rulesCacheControl = "private, max-age=3600"

// publishTimeout bounds the Redis publish that follows a committed change. It is deliberately
// short: the order is already durable, and the matcher's periodic reload is the backstop.
const publishTimeout = 2 * time.Second

// Store is the slice of *store.PaperStore the handlers use, as an interface so tests can use
// a fake. The production binding is *store.PaperStore.
type Store interface {
	EnsureAccount(ctx context.Context, owner string, startingBalance decimal.Decimal) (store.PaperAccount, error)
	AccountState(ctx context.Context, owner string) (store.PaperAccountState, error)
	FindPlacedOrder(ctx context.Context, owner, clientOrderID string) (store.PlaceResult, bool, error)
	PlaceOrder(ctx context.Context, owner string, p store.PlaceParams) (store.PlaceResult, error)
	CancelOrderAndList(ctx context.Context, owner string, orderID uuid.UUID, reason string) (store.CancelResult, error)
	FindPlacedOrderList(ctx context.Context, owner, listClientOrderID string) (store.OrderListResult, bool, error)
	PlaceOCO(ctx context.Context, owner string, p store.OCOParams) (store.OrderListResult, error)
	CancelOrderList(ctx context.Context, owner string, listID uuid.UUID, reason string) (store.OrderListResult, error)
	ResetAccount(ctx context.Context, owner string, startingBalance decimal.Decimal) (store.PaperAccountState, error)
	Deposit(ctx context.Context, owner string, p store.DepositParams) (store.DepositResult, error)
	ListOrders(ctx context.Context, owner string, openOnly bool, cursor string, limit int) ([]store.PaperOrder, string, error)
	ListFills(ctx context.Context, owner string, cursor string, limit int) ([]store.PaperFill, string, error)
	ListActivity(ctx context.Context, owner string, after int64, limit int) ([]store.PaperActivity, int64, error)
	EquityRange(ctx context.Context, owner string, from, to time.Time) ([]store.EquityPoint, error)
}

// Symbols resolves a symbol to its stored universe row. The production binding is
// *dbgen.Queries. A symbol that is not stored returns pgx.ErrNoRows.
type Symbols interface {
	GetTradableSymbol(ctx context.Context, symbol string) (dbgen.GetTradableSymbolRow, error)
}

// Prices reads the live last-trade price hash. The production binding is *prices.Store.
type Prices interface {
	Get(ctx context.Context, symbol string) (prices.Sample, bool, error)
	GetMany(ctx context.Context, symbols []string) (map[string]prices.Sample, error)
}

// Publisher tells the worker's matcher about a change to the resting-order set. A failure
// never fails the request that caused it; see publish.
type Publisher interface {
	Publish(ctx context.Context, msg paperbus.Message) error
}

// Config is the server policy the handlers apply: fees, slippage and caps come from
// deployment configuration, never from the client.
type Config struct {
	StartingBalance decimal.Decimal
	MakerFee        decimal.Decimal
	TakerFee        decimal.Decimal
	SlippageBps     int
	// PriceStaleAfter is how old a price sample may be before an order is refused. It also
	// decides when the account view flags a mark as stale.
	PriceStaleAfter time.Duration
	// MaxOpenOrders caps NEW orders per account; zero or negative disables the cap.
	MaxOpenOrders int
	// Deposit holds the virtual top-up limits. Both must be positive: the engine treats
	// anything else as a deployment fault, and config.Load refuses such values.
	Deposit papertrade.DepositLimits
}

// ConfigFrom extracts the paper settings from the process configuration.
func ConfigFrom(c *config.Config) Config {
	return Config{
		StartingBalance: c.PaperStartingBalance,
		MakerFee:        c.PaperMakerFee,
		TakerFee:        c.PaperTakerFee,
		SlippageBps:     c.PaperSlippageBps,
		PriceStaleAfter: c.PaperPriceStaleAfter,
		MaxOpenOrders:   c.PaperMaxOpenOrders,
		Deposit:         papertrade.DepositLimits{TopupMax: c.PaperTopupMax, BalanceCap: c.PaperBalanceCap},
	}
}

// Options configures Handlers. Publisher may be nil (nothing is announced; the matcher then
// relies on its periodic reload). Logger and Now default to slog.Default and time.Now.
type Options struct {
	Store     Store
	Symbols   Symbols
	Prices    Prices
	Publisher Publisher
	Config    Config
	Logger    *slog.Logger
	Now       func() time.Time
}

// Handlers serves the /v1/paper endpoints.
type Handlers struct {
	store     Store
	symbols   Symbols
	prices    Prices
	publisher Publisher
	cfg       Config
	logger    *slog.Logger
	now       func() time.Time
}

// New builds Handlers.
func New(opts Options) *Handlers {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Handlers{
		store:     opts.Store,
		symbols:   opts.Symbols,
		prices:    opts.Prices,
		publisher: opts.Publisher,
		cfg:       opts.Config,
		logger:    logger,
		now:       now,
	}
}

// Register mounts the endpoints on the group, which must already carry the auth middleware.
// Routes are registered with full paths rather than through a sub-group: a middleware-bearing
// sub-group also registers catch-all routes, which would change how an unmatched path under
// /paper answers.
func (h *Handlers) Register(g *echo.Group) {
	g.GET("/paper/account", h.GetAccount)
	g.POST("/paper/account/reset", h.ResetAccount)
	g.POST("/paper/account/deposit", h.Deposit)
	g.POST("/paper/orders", h.PlaceOrder)
	g.GET("/paper/orders", h.ListOrders)
	g.DELETE("/paper/orders/:id", h.CancelOrder)
	g.GET("/paper/fills", h.ListFills)
	g.GET("/paper/activity", h.GetActivity)
	g.GET("/paper/equity", h.GetEquity)
	g.GET("/paper/rules/:symbol", h.GetSymbolRules)
	g.POST("/paper/orderList/oco", h.PlaceOCO)
	g.DELETE("/paper/orderList/:id", h.CancelOrderList)
}

// begin resolves the owner and makes sure their account exists, so that any route can be the
// first one a user calls. EnsureAccount is idempotent and a single indexed lookup on the
// steady-state path, which is why every handler pays it rather than only GET /account.
func (h *Handlers) begin(c echo.Context) (string, error) {
	owner, err := auth.Owner(c)
	if err != nil {
		return "", err
	}
	if _, err := h.store.EnsureAccount(c.Request().Context(), owner, h.cfg.StartingBalance); err != nil {
		return "", mapError(err)
	}
	return owner, nil
}

// GetAccount returns the account marked to the latest prices.
func (h *Handlers) GetAccount(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()

	state, err := h.store.AccountState(ctx, owner)
	if err != nil {
		return mapError(err)
	}
	return c.JSON(http.StatusOK, h.accountView(c, state))
}

// ResetAccount returns the account to the starting balance and answers with the fresh state.
//
// Open orders are cancelled by the store without a per-order announcement, so the matcher may
// hold them in its index until its next reload. That is harmless: FillOrder re-checks status
// under the account lock and a CANCELED order is never filled.
func (h *Handlers) ResetAccount(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}

	state, err := h.store.ResetAccount(c.Request().Context(), owner, h.cfg.StartingBalance)
	if err != nil {
		return mapError(err)
	}
	return c.JSON(http.StatusOK, h.accountView(c, state))
}

// accountView marks the state to current prices. A price-store failure degrades the view
// (no marks, equity flagged stale) instead of failing it: balances are authoritative and
// readable without Redis, and a dashboard that goes blank whenever the price cache hiccups
// is worse than one that says it cannot value the holdings.
func (h *Handlers) accountView(c echo.Context, state store.PaperAccountState) accountDTO {
	ctx := c.Request().Context()
	px, err := h.prices.GetMany(ctx, heldSymbols(state.Balances))
	if err != nil {
		h.log(c).Warn("paper account marked without prices", slog.String("error", err.Error()))
		px = nil
	}
	dto := toAccountDTO(state, px, h.now(), h.cfg.PriceStaleAfter)
	dto.setDepositAllowance(state.Account, h.cfg.Deposit)
	return dto
}

// ListOrders returns one page of the current epoch's orders, newest first.
func (h *Handlers) ListOrders(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}

	var openOnly bool
	switch status := c.QueryParam("status"); status {
	case "", "all":
	case "open":
		openOnly = true
	default:
		return httpx.BadRequest("status must be open or all").WithDetail("field", "status")
	}
	limit, err := intParam(c, "limit")
	if err != nil {
		return err
	}

	orders, next, err := h.store.ListOrders(c.Request().Context(), owner, openOnly, c.QueryParam("cursor"), limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]orderDTO, len(orders))
	for i, o := range orders {
		out[i] = toOrderDTO(o)
	}
	return c.JSON(http.StatusOK, ordersResponse{Orders: out, NextCursor: cursorPtr(next)})
}

// ListFills returns one page of the current epoch's fills, newest first.
func (h *Handlers) ListFills(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	limit, err := intParam(c, "limit")
	if err != nil {
		return err
	}

	fills, next, err := h.store.ListFills(c.Request().Context(), owner, c.QueryParam("cursor"), limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]fillDTO, len(fills))
	for i, f := range fills {
		out[i] = toFillDTO(f)
	}
	return c.JSON(http.StatusOK, fillsResponse{Fills: out, NextCursor: cursorPtr(next)})
}

// GetActivity serves the change feed: entries with seq greater than `after`, ascending. The
// cursor in the response can be passed straight back as `after`.
func (h *Handlers) GetActivity(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}

	var after int64
	if raw := c.QueryParam("after"); raw != "" {
		after, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || after < 0 {
			return httpx.BadRequest("after must be a non-negative integer").WithDetail("field", "after")
		}
	}
	limit, err := intParam(c, "limit")
	if err != nil {
		return err
	}

	// The store clamps limit into its page bounds; 0 means "default".
	entries, next, err := h.store.ListActivity(c.Request().Context(), owner, after, limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]activityEntryDTO, len(entries))
	for i, e := range entries {
		out[i] = toActivityDTO(e)
	}
	return c.JSON(http.StatusOK, activityResponse{Entries: out, NextCursor: next})
}

// GetEquity serves equity snapshots in [from, to], oldest first. Both bounds are RFC 3339;
// to defaults to now and from to seven days before to. A window longer than the retention
// period is refused rather than silently truncated, so a chart never claims history that was
// pruned.
func (h *Handlers) GetEquity(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}

	to := h.now().UTC()
	if raw := c.QueryParam("to"); raw != "" {
		if to, err = parseTimeParam("to", raw); err != nil {
			return err
		}
	}
	from := to.Add(-defaultEquityWindow)
	if raw := c.QueryParam("from"); raw != "" {
		if from, err = parseTimeParam("from", raw); err != nil {
			return err
		}
	}
	switch {
	case from.After(to):
		return httpx.BadRequest("from must not be after to").WithDetail("field", "from")
	case to.Sub(from) > maxEquityWindow:
		return httpx.BadRequest("the requested range is longer than 90 days").WithDetail("field", "from")
	}

	points, err := h.store.EquityRange(c.Request().Context(), owner, from, to)
	if err != nil {
		return mapError(err)
	}
	out := make([]equityPointDTO, len(points))
	for i, p := range points {
		out[i] = toEquityPointDTO(p)
	}
	return c.JSON(http.StatusOK, equityResponse{Points: out})
}

// GetSymbolRules serves the rules an order on the symbol is validated against: the stored
// Binance filters, the trailing-delta bounds, the symbol's trailing and OCO permissions, and
// the server's fee rates. A symbol PlaceOrder would refuse as unavailable (unknown, delisted,
// not a USDT pair, or missing a required filter) is refused here the same way, so the web
// never shows rules for a pair it cannot trade.
func (h *Handlers) GetSymbolRules(c echo.Context) error {
	if _, err := h.begin(c); err != nil {
		return err
	}

	symbol := normalizeSymbol(c.Param("symbol"))
	if !binance.IsSafeSymbol(symbol) {
		return mapError(reject(papertrade.ErrSymbolUnavailable, "symbol is not valid"))
	}
	row, err := h.symbols.GetTradableSymbol(c.Request().Context(), symbol)
	if errors.Is(err, pgx.ErrNoRows) {
		return mapError(reject(papertrade.ErrSymbolUnavailable, "symbol %q is not available for paper trading", symbol))
	}
	if err != nil {
		return mapError(err)
	}
	filters, ok := filtersFor(row)
	if !ok {
		return mapError(reject(papertrade.ErrSymbolUnavailable, "symbol %q is not available for paper trading", symbol))
	}

	c.Response().Header().Set(echo.HeaderCacheControl, rulesCacheControl)
	return c.JSON(http.StatusOK, toSymbolRulesDTO(row, filters, trailingBoundsFor(row), h.cfg))
}

// CancelOrder cancels one of the caller's open orders and answers with the cancelled order.
// An id that is not a UUID, another user's order, and a pre-reset order are all the same 404.
// Cancelling an OCO leg cancels its whole list, as on Binance; the matcher hears about every
// leg that closed.
func (h *Handlers) CancelOrder(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return httpx.NotFound("order not found")
	}

	res, err := h.store.CancelOrderAndList(c.Request().Context(), owner, id, cancelReasonUser)
	if err != nil {
		return mapError(err)
	}

	h.publishRemove(c, res.Order)
	for _, sibling := range res.Siblings {
		h.publishRemove(c, sibling)
	}
	return c.JSON(http.StatusOK, toOrderDTO(res.Order))
}

// publish announces a committed change to the matcher.
//
// It runs on a context detached from the request's cancellation: by now the change is
// committed, and a client that hangs up right after the commit must not turn "announced" into
// "silently not announced" for the next 60 seconds. The timeout keeps a slow Redis from
// holding the response. Failure is logged and swallowed, because the matcher reloads every
// open order periodically and its fill is conditional on the order still being open.
func (h *Handlers) publish(c echo.Context, msg paperbus.Message) {
	if h.publisher == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request().Context()), publishTimeout)
	defer cancel()
	if err := h.publisher.Publish(ctx, msg); err != nil {
		h.log(c).Warn("paper order change not announced to the matcher; the periodic reload will catch it",
			slog.String("op", string(msg.Op)),
			slog.String("order_id", msg.Order.OrderID.String()),
			slog.String("error", err.Error()),
		)
	}
}

func (h *Handlers) log(c echo.Context) *slog.Logger {
	return h.logger.With(slog.String("request_id", httpx.RequestIDFromContext(c.Request().Context())))
}

// intParam reads an optional non-negative integer query parameter; absent is 0.
func intParam(c echo.Context, name string) (int, error) {
	raw := c.QueryParam(name)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, httpx.BadRequest(name+" must be a non-negative integer").WithDetail("field", name)
	}
	return n, nil
}

func parseTimeParam(name, raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, httpx.BadRequest(name+" must be an RFC 3339 timestamp").WithDetail("field", name)
	}
	return t.UTC(), nil
}
