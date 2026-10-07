package paperapi

// Paper futures endpoints, authenticated, under /v1/paper/futures:
//
//	GET    /account          the futures wallet, positions marked to mark price (creates it)
//	POST   /transfer         move USDT between the spot account and the futures wallet
//	POST   /leverage         set a symbol's leverage (no open position or orders on it)
//	POST   /positionMargin   add margin to, or remove margin from, an isolated position
//	POST   /orders           place MARKET, LIMIT, STOP_MARKET or TAKE_PROFIT_MARKET
//	GET    /orders           list the current epoch's futures orders (?status=open|all&symbol=&cursor=)
//	DELETE /orders/:id       cancel an open futures order
//	GET    /positions        open and closed positions (?cursor=)
//	GET    /fills            fill legs (?symbol=&cursor=)
//	GET    /income           income history (?type=&cursor=)
//	GET    /activity         the futures change feed (?after=&limit=)
//	GET    /equity           hourly futures equity (?from=&to=)
//	GET    /rules/:symbol    filters, fees and leverage brackets
//
// and public: GET /v1/futures/premiumIndex?symbol=. Like the spot handlers they are thin: the
// arithmetic is internal/paperfutures', the transactions internal/store's.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/config"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// FuturesStore is the slice of *store.PaperFuturesStore the handlers use.
type FuturesStore interface {
	EnsureWallet(ctx context.Context, owner string, startingBalance decimal.Decimal) error
	State(ctx context.Context, owner string) (store.FuturesAccountState, error)
	SymbolRules(ctx context.Context, symbol string) (store.FuturesSymbolRules, error)
	Transfer(ctx context.Context, owner string, p store.TransferParams) (store.TransferResult, error)
	SetLeverage(ctx context.Context, owner, symbol string, leverage, maxLeverage int) error
	AdjustMargin(ctx context.Context, owner string, p store.AdjustMarginParams) (store.FuturesPosition, error)
	FindOrder(ctx context.Context, owner, clientOrderID string) (store.FuturesOrderResult, bool, error)
	PlaceOrder(ctx context.Context, owner string, p store.FuturesPlaceParams) (store.FuturesOrderResult, error)
	CancelOrder(ctx context.Context, owner string, orderID uuid.UUID) (store.FuturesOrder, error)
	ListOrders(ctx context.Context, owner string, f store.FuturesListFilter, cursor string, limit int) ([]store.FuturesOrder, string, error)
	ListFills(ctx context.Context, owner string, f store.FuturesListFilter, cursor string, limit int) ([]store.FuturesFill, string, error)
	ListPositions(ctx context.Context, owner string, cursor string, limit int) ([]store.FuturesPosition, string, error)
	ListIncome(ctx context.Context, owner string, f store.FuturesListFilter, cursor string, limit int) ([]store.FuturesIncome, string, error)
	ListActivity(ctx context.Context, owner string, after int64, limit int) ([]store.FuturesActivity, int64, error)
	EquityRange(ctx context.Context, owner string, from, to time.Time) ([]store.FuturesEquityPoint, error)
}

// FuturesPrices reads the futures mark and last-price hashes. The production binding is
// *prices.FuturesStore.
type FuturesPrices interface {
	GetMark(ctx context.Context, symbol string) (prices.Mark, bool, error)
	GetMarks(ctx context.Context, symbols []string) (map[string]prices.Mark, error)
	GetLast(ctx context.Context, symbol string) (prices.Sample, bool, error)
}

// FuturesPublisher tells the worker's futures matcher about index changes.
type FuturesPublisher interface {
	PublishFutures(ctx context.Context, msg paperbus.FuturesMessage) error
}

// FuturesConfig is the server policy for futures.
type FuturesConfig struct {
	StartingBalance decimal.Decimal
	Fees            paperfutures.FeeSchedule
	DefaultLeverage int
	PriceStaleAfter time.Duration
	MaxOpenOrders   int
}

// FuturesConfigFrom extracts the futures settings.
func FuturesConfigFrom(c *config.Config) FuturesConfig {
	return FuturesConfig{
		StartingBalance: c.PaperStartingBalance,
		Fees: paperfutures.FeeSchedule{
			Maker: c.PaperFuturesMakerFee, Taker: c.PaperFuturesTakerFee, SlippageBps: c.PaperSlippageBps,
		},
		DefaultLeverage: c.PaperFuturesDefaultLeverage,
		PriceStaleAfter: c.PaperPriceStaleAfter,
		MaxOpenOrders:   c.PaperMaxOpenOrders,
	}
}

// FuturesOptions configures FuturesHandlers.
type FuturesOptions struct {
	Store     FuturesStore
	Prices    FuturesPrices
	Publisher FuturesPublisher
	Config    FuturesConfig
	Logger    *slog.Logger
	Now       func() time.Time
}

// FuturesHandlers serves the paper futures endpoints.
type FuturesHandlers struct {
	store     FuturesStore
	prices    FuturesPrices
	publisher FuturesPublisher
	cfg       FuturesConfig
	logger    *slog.Logger
	now       func() time.Time
}

// NewFutures builds FuturesHandlers.
func NewFutures(opts FuturesOptions) *FuturesHandlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &FuturesHandlers{store: opts.Store, prices: opts.Prices, publisher: opts.Publisher,
		cfg: opts.Config, logger: opts.Logger, now: opts.Now}
}

// Register mounts the authenticated futures routes.
func (h *FuturesHandlers) Register(g *echo.Group) {
	g.GET("/paper/futures/account", h.GetAccount)
	g.POST("/paper/futures/transfer", h.Transfer)
	g.POST("/paper/futures/leverage", h.SetLeverage)
	g.POST("/paper/futures/positionMargin", h.AdjustMargin)
	g.POST("/paper/futures/orders", h.PlaceOrder)
	g.GET("/paper/futures/orders", h.ListOrders)
	g.DELETE("/paper/futures/orders/:id", h.CancelOrder)
	g.GET("/paper/futures/positions", h.ListPositions)
	g.GET("/paper/futures/fills", h.ListFills)
	g.GET("/paper/futures/income", h.ListIncome)
	g.GET("/paper/futures/activity", h.GetActivity)
	g.GET("/paper/futures/equity", h.GetEquity)
	g.GET("/paper/futures/rules/:symbol", h.GetRules)
}

// RegisterPublic mounts the public premium-index route.
func (h *FuturesHandlers) RegisterPublic(g *echo.Group) {
	g.GET("/futures/premiumIndex", h.GetPremiumIndex)
}

func (h *FuturesHandlers) begin(c echo.Context) (string, error) {
	owner, err := auth.Owner(c)
	if err != nil {
		return "", err
	}
	if err := h.store.EnsureWallet(c.Request().Context(), owner, h.cfg.StartingBalance); err != nil {
		return "", mapError(err)
	}
	return owner, nil
}

// GetAccount returns the futures wallet with its positions marked to mark price.
func (h *FuturesHandlers) GetAccount(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	state, err := h.store.State(c.Request().Context(), owner)
	if err != nil {
		return mapError(err)
	}
	return c.JSON(http.StatusOK, h.accountView(c, state))
}

func (h *FuturesHandlers) accountView(c echo.Context, state store.FuturesAccountState) futuresAccountDTO {
	ctx := c.Request().Context()
	symbols := make([]string, 0, len(state.Positions))
	for _, p := range state.Positions {
		symbols = append(symbols, p.Symbol)
	}
	marks, err := h.prices.GetMarks(ctx, symbols)
	if err != nil {
		h.log(c).Warn("futures account marked without prices", slog.String("error", err.Error()))
		marks = nil
	}

	positionMargin, unrealized := decimal.Zero, decimal.Zero
	positions := make([]paperfutures.Position, len(state.Positions))
	values := make([]decimal.Decimal, len(state.Positions))
	stale := false
	out := futuresAccountDTO{
		Simulated: true, Epoch: state.Account.Epoch, Positions: []futuresPositionDTO{},
		OpenOrderCount: len(state.OpenOrders), Leverage: state.Leverage, DefaultLeverage: h.cfg.DefaultLeverage,
	}
	for i, p := range state.Positions {
		positionMargin = positionMargin.Add(p.IsolatedMargin)
		positions[i] = p.Engine()
		var mark *decimal.Decimal
		if m, ok := marks[p.Symbol]; ok && h.now().Sub(time.UnixMilli(m.EventTime)) <= h.cfg.PriceStaleAfter {
			mark = &m.MarkPrice
			values[i] = m.MarkPrice
			unrealized = unrealized.Add(paperfutures.Unrealized(positions[i], m.MarkPrice))
		} else {
			stale = true
		}
		rules, err := h.store.SymbolRules(ctx, p.Symbol)
		if err != nil {
			rules = store.FuturesSymbolRules{Brackets: paperfutures.ResolveBrackets(p.Symbol, nil, time.Time{})}
		}
		out.Positions = append(out.Positions, toFuturesPositionDTO(p, mark, rules.Brackets))
	}
	equity := paperfutures.Equity(state.Wallet.Balance, state.Locked, positions, values)
	wallet := state.Wallet.Balance.Add(positionMargin).Add(state.Locked)

	out.AvailableBalance = decStr(state.Wallet.Balance)
	out.WalletBalance = decStr(wallet)
	out.PositionMargin = decStr(positionMargin)
	out.OrderMargin = decStr(state.Locked)
	out.UnrealizedPnl = decStr(unrealized.Round(paperfutures.Scale))
	out.Equity = decStr(equity)
	out.EquityStale = stale
	out.NetTransfers = decStr(state.Wallet.NetTransfers)
	out.TotalPnl = decStr(paperfutures.TotalPnL(equity, state.Wallet.NetTransfers))
	out.SpotAvailable = decStr(state.SpotFree)
	return out
}

type transferRequest struct {
	Type      string  `json:"type"`
	Amount    *string `json:"amount"`
	ClientRef *string `json:"clientRef"`
}

// Transfer moves USDT between the wallets. 201 for a new transfer, 200 for a replay.
func (h *FuturesHandlers) Transfer(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	var body transferRequest
	if err := decodeStrict(c, &body); err != nil {
		return mapError(err)
	}
	amount, err := parseDecimal("amount", body.Amount)
	if err != nil {
		return mapError(err)
	}
	ref, err := optionalClientID("clientRef", body.ClientRef)
	if err != nil {
		return mapError(err)
	}
	res, err := h.store.Transfer(c.Request().Context(), owner, store.TransferParams{Direction: body.Type, Amount: amount, ClientRef: ref})
	if err != nil {
		return mapError(err)
	}
	status := http.StatusCreated
	if !res.Created {
		status = http.StatusOK
	}
	return c.JSON(status, transferResponse{
		Simulated: true, Transfer: toTransferDTO(res.Transfer),
		SpotAvailable: decStr(res.SpotFree), FuturesBalance: decStr(res.FuturesBalance),
	})
}

type leverageRequest struct {
	Symbol   string `json:"symbol"`
	Leverage int    `json:"leverage"`
}

// SetLeverage sets a symbol's leverage, bounded by its brackets.
func (h *FuturesHandlers) SetLeverage(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	var body leverageRequest
	if err := decodeStrict(c, &body); err != nil {
		return mapError(err)
	}
	symbol, rules, err := h.rules(c, body.Symbol)
	if err != nil {
		return err
	}
	if err := h.store.SetLeverage(c.Request().Context(), owner, symbol, body.Leverage, rules.Brackets.MaxLeverage()); err != nil {
		return mapError(err)
	}
	return c.JSON(http.StatusOK, map[string]any{"symbol": symbol, "leverage": body.Leverage, "maxLeverage": rules.Brackets.MaxLeverage()})
}

type positionMarginRequest struct {
	Symbol string  `json:"symbol"`
	Amount *string `json:"amount"`
	Type   string  `json:"type"`
}

// AdjustMargin adds margin to or removes it from an isolated position.
func (h *FuturesHandlers) AdjustMargin(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	var body positionMarginRequest
	if err := decodeStrict(c, &body); err != nil {
		return mapError(err)
	}
	amount, err := parseDecimal("amount", body.Amount)
	if err != nil {
		return mapError(err)
	}
	if body.Type != "ADD" && body.Type != "REDUCE" {
		return mapError(reject(papertrade.ErrInvalidOrder, "type must be ADD or REDUCE"))
	}
	symbol, rules, err := h.rules(c, body.Symbol)
	if err != nil {
		return err
	}
	params := store.AdjustMarginParams{Symbol: symbol, Amount: amount, Add: body.Type == "ADD"}
	var mark *decimal.Decimal
	if m, ok, err := h.freshMark(c, symbol); err != nil {
		return err
	} else if ok {
		params.Mark = m.Price
		mark = &m.Price
	} else if !params.Add {
		// Removing margin is checked against the mark; without a fresh one it is refused.
		return mapError(papertrade.ErrPriceUnavailable)
	}
	pos, err := h.store.AdjustMargin(c.Request().Context(), owner, params)
	if err != nil {
		return mapError(err)
	}
	h.publishPosition(c, pos.Ref())
	return c.JSON(http.StatusOK, toFuturesPositionDTO(pos, mark, rules.Brackets))
}

type futuresPlaceRequest struct {
	Symbol        string  `json:"symbol"`
	Side          string  `json:"side"`
	Type          string  `json:"type"`
	Quantity      *string `json:"quantity"`
	Price         *string `json:"price"`
	StopPrice     *string `json:"stopPrice"`
	WorkingType   *string `json:"workingType"`
	ReduceOnly    *bool   `json:"reduceOnly"`
	ClosePosition *bool   `json:"closePosition"`
	ClientOrderID *string `json:"clientOrderId"`
}

// PlaceOrder places a futures order. 201 for a new order, 200 for a clientOrderId replay,
// which is answered before the price checks like spot's.
func (h *FuturesHandlers) PlaceOrder(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	var body futuresPlaceRequest
	if err := decodeStrict(c, &body); err != nil {
		return mapError(err)
	}
	req, clientOrderID, err := toFuturesRequest(body)
	if err != nil {
		return mapError(err)
	}
	if clientOrderID != "" {
		prior, found, err := h.store.FindOrder(ctx, owner, clientOrderID)
		if err != nil {
			return mapError(err)
		}
		if found {
			return c.JSON(http.StatusOK, h.placeResponse(c, prior))
		}
	}

	_, rules, err := h.rules(c, req.Symbol)
	if err != nil {
		return err
	}
	if err := paperfutures.ValidateOrder(req, rules.Filters); err != nil {
		return mapError(err)
	}
	last, ok, err := h.freshLast(c, req.Symbol)
	if err != nil {
		return err
	}
	if !ok {
		return mapError(papertrade.ErrPriceUnavailable)
	}
	mark, ok, err := h.freshMark(c, req.Symbol)
	if err != nil {
		return err
	}
	if !ok {
		return mapError(papertrade.ErrPriceUnavailable)
	}

	res, err := h.store.PlaceOrder(ctx, owner, store.FuturesPlaceParams{
		Request: req, ClientOrderID: clientOrderID, Fees: h.cfg.Fees, Last: last, Mark: mark,
		DefaultLeverage: h.cfg.DefaultLeverage, MaxOpenOrders: h.cfg.MaxOpenOrders,
	})
	if err != nil {
		return mapError(err)
	}
	if res.Created {
		h.announce(c, res)
	}
	status := http.StatusCreated
	if !res.Created {
		status = http.StatusOK
	}
	return c.JSON(status, h.placeResponse(c, res))
}

// announce tells the matcher what a placement changed: a newly resting order, and every
// position its fill legs touched (a closed one with zero quantity, so the sweep drops it).
func (h *FuturesHandlers) announce(c echo.Context, res store.FuturesOrderResult) {
	if res.Order.Status == store.FuturesStatusNew {
		ref := res.Order.Ref()
		h.publish(c, paperbus.FuturesMessage{Op: paperbus.FuturesOpAddOrder, Order: &ref})
	}
	if res.Position != nil {
		ref := res.Position.Ref()
		if res.Position.ClosedAt != nil {
			ref.Quantity = decimal.Zero
		}
		h.publishPosition(c, ref)
	}
	for _, f := range res.Fills {
		if res.Position == nil || f.PositionID != res.Position.ID {
			h.publishPosition(c, store.FuturesPositionRef{PositionID: f.PositionID, Symbol: f.Symbol})
		}
	}
}

func (h *FuturesHandlers) placeResponse(c echo.Context, res store.FuturesOrderResult) futuresPlaceResponse {
	out := futuresPlaceResponse{Order: toFuturesOrderDTO(res.Order), Fills: []futuresFillDTO{}}
	for _, f := range res.Fills {
		out.Fills = append(out.Fills, toFuturesFillDTO(f))
	}
	if res.Position != nil {
		var mark *decimal.Decimal
		if m, ok, err := h.freshMark(c, res.Position.Symbol); err == nil && ok {
			mark = &m.Price
		}
		rules, err := h.store.SymbolRules(c.Request().Context(), res.Position.Symbol)
		if err != nil {
			rules.Brackets = paperfutures.ResolveBrackets(res.Position.Symbol, nil, time.Time{})
		}
		dto := toFuturesPositionDTO(*res.Position, mark, rules.Brackets)
		out.Position = &dto
	}
	return out
}

func toFuturesRequest(body futuresPlaceRequest) (paperfutures.OrderRequest, string, error) {
	symbol := normalizeSymbol(body.Symbol)
	if !binance.IsSafeSymbol(symbol) {
		return paperfutures.OrderRequest{}, "", reject(paperfutures.ErrSymbolUnavailable, "symbol is not valid")
	}
	quantity, err := parseDecimal("quantity", body.Quantity)
	if err != nil {
		return paperfutures.OrderRequest{}, "", err
	}
	price, err := parseDecimal("price", body.Price)
	if err != nil {
		return paperfutures.OrderRequest{}, "", err
	}
	stop, err := parseDecimal("stopPrice", body.StopPrice)
	if err != nil {
		return paperfutures.OrderRequest{}, "", err
	}
	if body.StopPrice != nil && !stop.IsPositive() {
		return paperfutures.OrderRequest{}, "", reject(paperfutures.ErrInvalidStopPrice, "stop price %s must be greater than zero", stop)
	}
	clientOrderID, err := optionalClientID("clientOrderId", body.ClientOrderID)
	if err != nil {
		return paperfutures.OrderRequest{}, "", err
	}
	req := paperfutures.OrderRequest{
		Symbol: symbol, Side: paperfutures.Side(body.Side), Type: paperfutures.OrderType(body.Type),
		Quantity: quantity, Price: price, StopPrice: stop,
		ReduceOnly: body.ReduceOnly != nil && *body.ReduceOnly, ClosePosition: body.ClosePosition != nil && *body.ClosePosition,
	}
	if body.WorkingType != nil {
		req.WorkingType = paperfutures.WorkingType(*body.WorkingType)
	}
	return req, clientOrderID, nil
}

// CancelOrder cancels one of the caller's open futures orders.
func (h *FuturesHandlers) CancelOrder(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		return httpx.NotFound("order not found")
	}
	order, err := h.store.CancelOrder(c.Request().Context(), owner, id)
	if err != nil {
		return mapError(err)
	}
	ref := order.Ref()
	h.publish(c, paperbus.FuturesMessage{Op: paperbus.FuturesOpRemoveOrder, Order: &ref})
	return c.JSON(http.StatusOK, toFuturesOrderDTO(order))
}

// ListOrders returns one page of futures orders, newest first.
func (h *FuturesHandlers) ListOrders(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	f := store.FuturesListFilter{Symbol: normalizeSymbol(c.QueryParam("symbol"))}
	switch c.QueryParam("status") {
	case "", "all":
	case "open":
		f.OpenOnly = true
	default:
		return httpx.BadRequest("status must be open or all").WithDetail("field", "status")
	}
	limit, err := intParam(c, "limit")
	if err != nil {
		return err
	}
	orders, next, err := h.store.ListOrders(c.Request().Context(), owner, f, c.QueryParam("cursor"), limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]futuresOrderDTO, len(orders))
	for i, o := range orders {
		out[i] = toFuturesOrderDTO(o)
	}
	return c.JSON(http.StatusOK, map[string]any{"orders": out, "nextCursor": cursorPtr(next)})
}

// ListPositions returns one page of positions, open and closed, newest first. Open ones are
// marked; closed ones show their realized result.
func (h *FuturesHandlers) ListPositions(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	limit, err := intParam(c, "limit")
	if err != nil {
		return err
	}
	positions, next, err := h.store.ListPositions(c.Request().Context(), owner, c.QueryParam("cursor"), limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]futuresPositionDTO, len(positions))
	for i, p := range positions {
		var mark *decimal.Decimal
		if p.ClosedAt == nil {
			if m, ok, err := h.freshMark(c, p.Symbol); err == nil && ok {
				mark = &m.Price
			}
		}
		rules, err := h.store.SymbolRules(c.Request().Context(), p.Symbol)
		if err != nil {
			rules.Brackets = paperfutures.ResolveBrackets(p.Symbol, nil, time.Time{})
		}
		out[i] = toFuturesPositionDTO(p, mark, rules.Brackets)
	}
	return c.JSON(http.StatusOK, map[string]any{"positions": out, "nextCursor": cursorPtr(next)})
}

// ListFills returns one page of fill legs, newest first.
func (h *FuturesHandlers) ListFills(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	limit, err := intParam(c, "limit")
	if err != nil {
		return err
	}
	fills, next, err := h.store.ListFills(c.Request().Context(), owner,
		store.FuturesListFilter{Symbol: normalizeSymbol(c.QueryParam("symbol"))}, c.QueryParam("cursor"), limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]futuresFillDTO, len(fills))
	for i, f := range fills {
		out[i] = toFuturesFillDTO(f)
	}
	return c.JSON(http.StatusOK, map[string]any{"fills": out, "nextCursor": cursorPtr(next)})
}

var incomeTypes = map[string]bool{
	store.FuturesIncomeTransfer: true, store.FuturesIncomeRealizedPnL: true, store.FuturesIncomeCommission: true,
	store.FuturesIncomeFundingFee: true, store.FuturesIncomeLiquidation: true,
}

// ListIncome returns one page of income history, newest first.
func (h *FuturesHandlers) ListIncome(c echo.Context) error {
	owner, err := h.begin(c)
	if err != nil {
		return err
	}
	kind := c.QueryParam("type")
	if kind != "" && !incomeTypes[kind] {
		return httpx.BadRequest("type is not an income type").WithDetail("field", "type")
	}
	limit, err := intParam(c, "limit")
	if err != nil {
		return err
	}
	income, next, err := h.store.ListIncome(c.Request().Context(), owner,
		store.FuturesListFilter{IncomeType: kind}, c.QueryParam("cursor"), limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]futuresIncomeDTO, len(income))
	for i, e := range income {
		out[i] = toFuturesIncomeDTO(e)
	}
	return c.JSON(http.StatusOK, map[string]any{"income": out, "nextCursor": cursorPtr(next)})
}

// GetActivity serves the futures change feed: futures entries plus the TRANSFER and
// ACCOUNT_RESET entries both markets share, on the spot feed's seq.
func (h *FuturesHandlers) GetActivity(c echo.Context) error {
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
	entries, next, err := h.store.ListActivity(c.Request().Context(), owner, after, limit)
	if err != nil {
		return mapError(err)
	}
	out := make([]futuresActivityDTO, len(entries))
	for i, e := range entries {
		dto := futuresActivityDTO{Seq: e.Seq, Type: e.Type, Market: e.Market, CreatedAt: e.CreatedAt.UTC()}
		if e.Order != nil {
			o := toFuturesOrderDTO(*e.Order)
			dto.Order = &o
		}
		if e.Fill != nil {
			f := toFuturesFillDTO(*e.Fill)
			dto.Fill = &f
		}
		if e.Position != nil {
			p := toFuturesPositionDTO(*e.Position, nil, paperfutures.Brackets{})
			dto.Position = &p
		}
		if e.Income != nil {
			in := toFuturesIncomeDTO(*e.Income)
			dto.Income = &in
		}
		if e.Transfer != nil {
			t := toTransferDTO(*e.Transfer)
			dto.Transfer = &t
		}
		out[i] = dto
	}
	return c.JSON(http.StatusOK, map[string]any{"entries": out, "nextCursor": next})
}

// GetEquity serves futures equity snapshots in [from, to], with the spot endpoint's bounds.
func (h *FuturesHandlers) GetEquity(c echo.Context) error {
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
	out := make([]futuresEquityPointDTO, len(points))
	for i, p := range points {
		out[i] = futuresEquityPointDTO{TakenAt: p.TakenAt.UTC(), Equity: decStr(p.Equity), NetTransfers: decStr(p.NetTransfers), Pnl: decStr(p.PnL)}
	}
	return c.JSON(http.StatusOK, map[string]any{"points": out})
}

// GetRules serves a symbol's filters, the server's futures fees and its leverage brackets.
func (h *FuturesHandlers) GetRules(c echo.Context) error {
	if _, err := h.begin(c); err != nil {
		return err
	}
	_, rules, err := h.rules(c, c.Param("symbol"))
	if err != nil {
		return err
	}
	c.Response().Header().Set(echo.HeaderCacheControl, rulesCacheControl)
	return c.JSON(http.StatusOK, toFuturesRulesDTO(rules, h.cfg.Fees))
}

// GetPremiumIndex serves a symbol's mark, index, funding rate and next funding time from Redis.
// It issues no upstream request. A symbol outside the futures universe is 400.
func (h *FuturesHandlers) GetPremiumIndex(c echo.Context) error {
	symbol := normalizeSymbol(c.QueryParam("symbol"))
	if !binance.IsSafeSymbol(symbol) {
		return httpx.BadRequest("symbol is not valid").WithDetail("field", "symbol")
	}
	rules, err := h.store.SymbolRules(c.Request().Context(), symbol)
	if errors.Is(err, store.ErrFuturesSymbolNotFound) || (err == nil && !rules.Eligible) {
		return httpx.BadRequest("symbol is not a listed USDT perpetual").WithDetail("field", "symbol")
	}
	if err != nil {
		return mapError(err)
	}
	mark, ok, err := h.prices.GetMark(c.Request().Context(), symbol)
	if err != nil {
		return mapError(err)
	}
	if !ok {
		return mapError(papertrade.ErrPriceUnavailable)
	}
	var last *prices.Sample
	if s, ok, err := h.prices.GetLast(c.Request().Context(), symbol); err == nil && ok {
		last = &s
	}
	c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
	return c.JSON(http.StatusOK, toPremiumIndexDTO(symbol, mark, last))
}

// rules resolves a symbol for a request: safe, listed, eligible and tradable, or the
// PAPER_FUTURES_SYMBOL_UNAVAILABLE rejection.
func (h *FuturesHandlers) rules(c echo.Context, raw string) (string, store.FuturesSymbolRules, error) {
	symbol := normalizeSymbol(raw)
	unavailable := mapError(reject(paperfutures.ErrSymbolUnavailable, "symbol %q is not available for paper futures", symbol))
	if !binance.IsSafeSymbol(symbol) {
		return "", store.FuturesSymbolRules{}, unavailable
	}
	rules, err := h.store.SymbolRules(c.Request().Context(), symbol)
	if errors.Is(err, store.ErrFuturesSymbolNotFound) {
		return "", store.FuturesSymbolRules{}, unavailable
	}
	if err != nil {
		return "", store.FuturesSymbolRules{}, mapError(err)
	}
	if !rules.Filters.Tradable {
		return "", store.FuturesSymbolRules{}, unavailable
	}
	return symbol, rules, nil
}

func (h *FuturesHandlers) freshLast(c echo.Context, symbol string) (paperfutures.PriceSample, bool, error) {
	s, ok, err := h.prices.GetLast(c.Request().Context(), symbol)
	if err != nil {
		return paperfutures.PriceSample{}, false, mapError(err)
	}
	if !ok || h.now().UnixMilli()-s.EventTime > h.cfg.PriceStaleAfter.Milliseconds() {
		return paperfutures.PriceSample{}, false, nil
	}
	return paperfutures.PriceSample{Price: s.Price, EventTime: s.EventTime}, true, nil
}

func (h *FuturesHandlers) freshMark(c echo.Context, symbol string) (paperfutures.PriceSample, bool, error) {
	m, ok, err := h.prices.GetMark(c.Request().Context(), symbol)
	if err != nil {
		return paperfutures.PriceSample{}, false, mapError(err)
	}
	if !ok || h.now().UnixMilli()-m.EventTime > h.cfg.PriceStaleAfter.Milliseconds() {
		return paperfutures.PriceSample{}, false, nil
	}
	return paperfutures.PriceSample{Price: m.MarkPrice, EventTime: m.EventTime}, true, nil
}

func (h *FuturesHandlers) publishPosition(c echo.Context, ref store.FuturesPositionRef) {
	h.publish(c, paperbus.FuturesMessage{Op: paperbus.FuturesOpPosition, Position: &ref})
}

// publish announces a committed change, detached from the request's cancellation, and never
// fails the request: the matcher's reload is the backstop.
func (h *FuturesHandlers) publish(c echo.Context, msg paperbus.FuturesMessage) {
	if h.publisher == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request().Context()), publishTimeout)
	defer cancel()
	if err := h.publisher.PublishFutures(ctx, msg); err != nil {
		h.log(c).Warn("paper futures change not announced to the matcher; the periodic reload will catch it",
			slog.String("op", string(msg.Op)), slog.String("error", err.Error()))
	}
}

func (h *FuturesHandlers) log(c echo.Context) *slog.Logger {
	return h.logger.With(slog.String("request_id", httpx.RequestIDFromContext(c.Request().Context())))
}

// decodeStrict decodes a single JSON object, refusing unknown fields, as the spot order body is.
func decodeStrict(c echo.Context, out any) error {
	dec := json.NewDecoder(c.Request().Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return httpx.PayloadTooLarge("request body is too large")
		}
		return reject(papertrade.ErrInvalidOrder, "request body must be a JSON object with string decimal fields")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return reject(papertrade.ErrInvalidOrder, "request body must be a single JSON object")
	}
	return nil
}

func optionalClientID(field string, raw *string) (string, error) {
	if raw == nil {
		return "", nil
	}
	if !clientOrderIDPattern.MatchString(*raw) {
		return "", reject(papertrade.ErrInvalidOrder, "%s must be 1 to 64 characters of letters, digits and . _ : / -", field)
	}
	return *raw, nil
}

// FuturesBusPublisher is the production FuturesPublisher.
type FuturesBusPublisher struct {
	rdb *redis.Client
}

// NewFuturesBusPublisher wraps a Redis client.
func NewFuturesBusPublisher(rdb *redis.Client) *FuturesBusPublisher {
	return &FuturesBusPublisher{rdb: rdb}
}

// PublishFutures implements FuturesPublisher.
func (p *FuturesBusPublisher) PublishFutures(ctx context.Context, msg paperbus.FuturesMessage) error {
	return paperbus.PublishFutures(ctx, p.rdb, msg)
}
