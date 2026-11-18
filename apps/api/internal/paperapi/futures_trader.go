package paperapi

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperbus"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// FuturesTrader is the futures order path the HTTP handlers and the signal bot share: symbol
// rules, validation, fresh prices, the store call and the matcher announcement. It holds no
// HTTP; it returns engine and store errors as they are, and an HTTP caller maps them.
//
// The owner is always the caller's verified identity: the handlers pass the Clerk subject and
// the bot passes the owner of its own configuration row.
type FuturesTrader struct {
	store     FuturesStore
	prices    FuturesPrices
	publisher FuturesPublisher
	cfg       FuturesConfig
	logger    *slog.Logger
	now       func() time.Time
}

// NewFuturesTrader builds the trader from the same options as the handlers.
func NewFuturesTrader(opts FuturesOptions) *FuturesTrader {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &FuturesTrader{store: opts.Store, prices: opts.Prices, publisher: opts.Publisher,
		cfg: opts.Config, logger: opts.Logger, now: opts.Now}
}

// Rules resolves a symbol to its normalised name and trading rules. A malformed, unknown or
// non-tradable symbol is the ErrSymbolUnavailable rejection.
func (t *FuturesTrader) Rules(ctx context.Context, raw string) (string, store.FuturesSymbolRules, error) {
	symbol := normalizeSymbol(raw)
	unavailable := reject(paperfutures.ErrSymbolUnavailable, "symbol %q is not available for paper futures", symbol)
	if !binance.IsSafeSymbol(symbol) {
		return "", store.FuturesSymbolRules{}, unavailable
	}
	rules, err := t.store.SymbolRules(ctx, symbol)
	if errors.Is(err, store.ErrFuturesSymbolNotFound) {
		return "", store.FuturesSymbolRules{}, unavailable
	}
	if err != nil {
		return "", store.FuturesSymbolRules{}, err
	}
	if !rules.Filters.Tradable {
		return "", store.FuturesSymbolRules{}, unavailable
	}
	return symbol, rules, nil
}

// FreshLast is the symbol's futures last price, or false when it is missing or stale.
func (t *FuturesTrader) FreshLast(ctx context.Context, symbol string) (paperfutures.PriceSample, bool, error) {
	s, ok, err := t.prices.GetLast(ctx, symbol)
	if err != nil {
		return paperfutures.PriceSample{}, false, err
	}
	if !ok || t.now().UnixMilli()-s.EventTime > t.cfg.PriceStaleAfter.Milliseconds() {
		return paperfutures.PriceSample{}, false, nil
	}
	return paperfutures.PriceSample{Price: s.Price, EventTime: s.EventTime}, true, nil
}

// FreshMark is the symbol's mark price, or false when it is missing or stale.
func (t *FuturesTrader) FreshMark(ctx context.Context, symbol string) (paperfutures.PriceSample, bool, error) {
	m, ok, err := t.prices.GetMark(ctx, symbol)
	if err != nil {
		return paperfutures.PriceSample{}, false, err
	}
	if !ok || t.now().UnixMilli()-m.EventTime > t.cfg.PriceStaleAfter.Milliseconds() {
		return paperfutures.PriceSample{}, false, nil
	}
	return paperfutures.PriceSample{Price: m.MarkPrice, EventTime: m.EventTime}, true, nil
}

// Place places one futures order and announces what it changed to the matcher. A
// clientOrderId already used in the current epoch is answered with the original order before
// any price check, so a replay succeeds even while the feed is stale.
func (t *FuturesTrader) Place(
	ctx context.Context, owner string, req paperfutures.OrderRequest, clientOrderID string,
) (store.FuturesOrderResult, error) {
	if clientOrderID != "" {
		prior, found, err := t.store.FindOrder(ctx, owner, clientOrderID)
		if err != nil {
			return store.FuturesOrderResult{}, err
		}
		if found {
			return prior, nil
		}
	}

	_, rules, err := t.Rules(ctx, req.Symbol)
	if err != nil {
		return store.FuturesOrderResult{}, err
	}
	if err := paperfutures.ValidateOrder(req, rules.Filters); err != nil {
		return store.FuturesOrderResult{}, err
	}
	last, ok, err := t.FreshLast(ctx, req.Symbol)
	if err != nil {
		return store.FuturesOrderResult{}, err
	}
	if !ok {
		return store.FuturesOrderResult{}, paperfutures.ErrPriceUnavailable
	}
	mark, ok, err := t.FreshMark(ctx, req.Symbol)
	if err != nil {
		return store.FuturesOrderResult{}, err
	}
	if !ok {
		return store.FuturesOrderResult{}, paperfutures.ErrPriceUnavailable
	}

	res, err := t.store.PlaceOrder(ctx, owner, store.FuturesPlaceParams{
		Request: req, ClientOrderID: clientOrderID, Fees: t.cfg.Fees, Last: last, Mark: mark,
		DefaultLeverage: t.cfg.DefaultLeverage, MaxOpenOrders: t.cfg.MaxOpenOrders,
	})
	if err != nil {
		return store.FuturesOrderResult{}, err
	}
	if res.Created {
		t.announce(ctx, res)
	}
	return res, nil
}

// Find returns the order already placed under clientOrderID in the current epoch, if any.
func (t *FuturesTrader) Find(ctx context.Context, owner, clientOrderID string) (store.FuturesOrderResult, bool, error) {
	return t.store.FindOrder(ctx, owner, clientOrderID)
}

// Cancel cancels the owner's open order and tells the matcher to drop it.
func (t *FuturesTrader) Cancel(ctx context.Context, owner string, orderID uuid.UUID) (store.FuturesOrder, error) {
	order, err := t.store.CancelOrder(ctx, owner, orderID)
	if err != nil {
		return store.FuturesOrder{}, err
	}
	ref := order.Ref()
	t.publish(ctx, paperbus.FuturesMessage{Op: paperbus.FuturesOpRemoveOrder, Order: &ref})
	return order, nil
}

// AmendStop moves an open STOP_MARKET order's trigger price, checked against a fresh sample
// of its working price, and re-announces the order so the matcher triggers on the new price.
func (t *FuturesTrader) AmendStop(ctx context.Context, owner string, order store.FuturesOrder, stop decimal.Decimal) (store.FuturesOrder, error) {
	fresh := t.FreshLast
	if order.WorkingType == paperfutures.MarkPrice {
		fresh = t.FreshMark
	}
	working, ok, err := fresh(ctx, order.Symbol)
	if err != nil {
		return store.FuturesOrder{}, err
	}
	if !ok {
		return store.FuturesOrder{}, paperfutures.ErrPriceUnavailable
	}
	amended, err := t.store.AmendStopPrice(ctx, owner, order.ID, stop, working)
	if err != nil {
		return store.FuturesOrder{}, err
	}
	ref := amended.Ref()
	t.publish(ctx, paperbus.FuturesMessage{Op: paperbus.FuturesOpAddOrder, Order: &ref})
	return amended, nil
}

// SetLeverage sets the owner's leverage for a symbol within its bracket maximum, which it
// returns.
func (t *FuturesTrader) SetLeverage(ctx context.Context, owner, raw string, leverage int) (string, int, error) {
	symbol, rules, err := t.Rules(ctx, raw)
	if err != nil {
		return "", 0, err
	}
	maxLeverage := rules.Brackets.MaxLeverage()
	if err := t.store.SetLeverage(ctx, owner, symbol, leverage, maxLeverage); err != nil {
		return "", 0, err
	}
	return symbol, maxLeverage, nil
}

// announce tells the matcher what a placement changed: a newly resting order, and every
// position its fill legs touched (a closed one with zero quantity, so the sweep drops it).
func (t *FuturesTrader) announce(ctx context.Context, res store.FuturesOrderResult) {
	if res.Order.Status == store.FuturesStatusNew {
		ref := res.Order.Ref()
		t.publish(ctx, paperbus.FuturesMessage{Op: paperbus.FuturesOpAddOrder, Order: &ref})
	}
	if res.Position != nil {
		ref := res.Position.Ref()
		if res.Position.ClosedAt != nil {
			ref.Quantity = decimal.Zero
		}
		t.publishPosition(ctx, ref)
	}
	for _, f := range res.Fills {
		if res.Position == nil || f.PositionID != res.Position.ID {
			t.publishPosition(ctx, store.FuturesPositionRef{PositionID: f.PositionID, Symbol: f.Symbol})
		}
	}
}

func (t *FuturesTrader) publishPosition(ctx context.Context, ref store.FuturesPositionRef) {
	t.publish(ctx, paperbus.FuturesMessage{Op: paperbus.FuturesOpPosition, Position: &ref})
}

// publish announces a committed change. A failure is a warning, not an error: the matcher's
// periodic reload picks the change up.
func (t *FuturesTrader) publish(ctx context.Context, msg paperbus.FuturesMessage) {
	if t.publisher == nil {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()
	if err := t.publisher.PublishFutures(pubCtx, msg); err != nil {
		t.logger.Warn("paper futures change not announced to the matcher; the periodic reload will catch it",
			slog.String("request_id", httpx.RequestIDFromContext(ctx)),
			slog.String("op", string(msg.Op)), slog.String("error", err.Error()))
	}
}
