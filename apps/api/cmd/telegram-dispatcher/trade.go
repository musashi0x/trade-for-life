package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/signalbot"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/telegram"
)

// tradeState is what a trading command acts on: the symbol's rules and the owner's account,
// with the open position on the symbol if there is one.
type tradeState struct {
	rules    store.FuturesSymbolRules
	state    store.FuturesAccountState
	noWallet bool
	pos      *marked
	bot      bool // the signal bot opened pos
}

// load resolves the symbol and reads the account. It normalises a.Symbol.
func (s *commandSource) load(ctx context.Context, owner string, a *telegram.TradeAction) (tradeState, error) {
	if s.trader == nil {
		return tradeState{}, telegram.ErrFeatureOff
	}
	symbol, rules, err := s.trader.Rules(ctx, a.Symbol)
	if err != nil {
		return tradeState{}, refusal(err)
	}
	a.Symbol = symbol
	t := tradeState{rules: rules}
	state, open, _, _, err := s.account(ctx, owner)
	if errors.Is(err, store.ErrPaperAccountNotFound) {
		t.noWallet = true
		return t, nil
	}
	if err != nil {
		return t, err
	}
	t.state = state
	for i := range open {
		if open[i].pos.Symbol == symbol {
			t.pos = &open[i]
		}
	}
	if t.pos != nil {
		mine, err := s.botPositions(ctx, owner, []marked{*t.pos})
		if err != nil {
			return t, err
		}
		t.bot = mine[t.pos.pos.ID]
	}
	return t, nil
}

// refusal shows an engine rejection to the user; any other error stays an error.
func refusal(err error) error {
	var pe *papertrade.Error
	if errors.As(err, &pe) {
		return telegram.Refusal("Bị từ chối: " + pe.Message)
	}
	return err
}

func (s *commandSource) PreviewTrade(ctx context.Context, owner string, a *telegram.TradeAction) (telegram.TradePreview, error) {
	t, err := s.load(ctx, owner, a)
	if err != nil {
		return telegram.TradePreview{}, err
	}
	if a.Kind == telegram.TradeOpen {
		lev, qty, last, err := s.planOpen(ctx, *a, t)
		if err != nil {
			return telegram.TradePreview{}, err
		}
		return telegram.TradePreview{
			Side: a.Side, Leverage: lev, Quantity: qty.String(), Last: last.String(),
			Notional: qty.Mul(last).Round(2).String(), Available: t.state.Wallet.Balance.Round(2).String(),
		}, nil
	}

	if t.pos == nil {
		return telegram.TradePreview{}, telegram.Refusal(fmt.Sprintf("Không có vị thế %s nào đang mở.", a.Symbol))
	}
	pos := t.pos.pos
	a.PositionID = pos.ID.String()
	p := telegram.TradePreview{Side: string(pos.Side), Leverage: pos.Leverage, Bot: t.bot, PositionQty: pos.Quantity.String()}
	if t.pos.mark != nil {
		p.Mark = t.pos.mark.String()
		p.UnrealizedPnl = paperfutures.Unrealized(pos.Engine(), *t.pos.mark).Round(paperfutures.Scale).String()
	}
	if a.Kind == telegram.TradeClose {
		qty, all, ok := closeQuantity(pos.Quantity, a.Percent, t.rules.Filters)
		if !ok {
			return p, telegram.Refusal(fmt.Sprintf("%d%% vị thế %s nhỏ hơn khối lượng tối thiểu.", a.Percent, a.Symbol))
		}
		p.Quantity, p.ClosesAll = qty.String(), all
		return p, nil
	}

	exit := findExit(t.state.OpenOrders, a.Symbol, exitType(a.Kind))
	if exit != nil {
		p.Current = exit.StopPrice.Decimal.String()
	}
	if _, err := s.exitRequest(ctx, *a, t, exit); err != nil {
		return p, err
	}
	return p, nil
}

func (s *commandSource) ExecuteTrade(ctx context.Context, owner string, a telegram.TradeAction, clientOrderID string) (telegram.TradeResult, error) {
	t, err := s.load(ctx, owner, &a)
	if err != nil {
		return telegram.TradeResult{}, err
	}
	if a.Kind == telegram.TradeOpen {
		lev, qty, _, err := s.planOpen(ctx, a, t)
		if err != nil {
			return telegram.TradeResult{}, err
		}
		if lev != s.leverage(t, a.Symbol) {
			if _, _, err := s.trader.SetLeverage(ctx, owner, a.Symbol, lev); err != nil {
				return telegram.TradeResult{}, refusal(err)
			}
		}
		side := paperfutures.SideBuy
		if a.Side == string(paperfutures.Short) {
			side = paperfutures.SideSell
		}
		res, err := s.trader.Place(ctx, owner, paperfutures.OrderRequest{
			Symbol: a.Symbol, Side: side, Type: paperfutures.TypeMarket, Quantity: qty,
		}, clientOrderID)
		if err != nil {
			return telegram.TradeResult{}, refusal(err)
		}
		r, err := fillResult(res)
		r.Leverage = lev
		return r, err
	}

	if t.pos == nil || t.pos.pos.ID.String() != a.PositionID {
		return telegram.TradeResult{}, telegram.Refusal(fmt.Sprintf("Vị thế %s đã thay đổi. Gửi lại lệnh để xem số liệu mới.", a.Symbol))
	}
	pos := t.pos.pos
	if a.Kind == telegram.TradeClose {
		qty, _, ok := closeQuantity(pos.Quantity, a.Percent, t.rules.Filters)
		if !ok {
			return telegram.TradeResult{}, telegram.Refusal(fmt.Sprintf("%d%% vị thế %s nhỏ hơn khối lượng tối thiểu.", a.Percent, a.Symbol))
		}
		res, err := s.trader.Place(ctx, owner, paperfutures.OrderRequest{
			Symbol: a.Symbol, Side: paperfutures.ClosePositionSide(pos.Engine()), Type: paperfutures.TypeMarket,
			Quantity: qty, ReduceOnly: true,
		}, clientOrderID)
		if err != nil {
			return telegram.TradeResult{}, refusal(err)
		}
		r, err := fillResult(res)
		if err == nil && r.Remaining == "" {
			r.ExitsLeft = s.cancelExits(ctx, owner, t.state.OpenOrders, a.Symbol)
		}
		return r, err
	}

	exit := findExit(t.state.OpenOrders, a.Symbol, exitType(a.Kind))
	req, err := s.exitRequest(ctx, a, t, exit)
	if err != nil {
		return telegram.TradeResult{}, err
	}
	switch {
	case a.Off:
		if _, err := s.trader.Cancel(ctx, owner, exit.ID); err != nil {
			return telegram.TradeResult{}, refusal(err)
		}
		return telegram.TradeResult{Canceled: true}, nil
	case exit != nil:
		// Amending keeps the order's id, so a bot exit stays the bot's.
		amended, err := s.trader.AmendStop(ctx, owner, *exit, req.StopPrice)
		if err != nil {
			return telegram.TradeResult{}, refusal(err)
		}
		return telegram.TradeResult{Trigger: amended.StopPrice.Decimal.String()}, nil
	default:
		res, err := s.trader.Place(ctx, owner, req, clientOrderID)
		if err != nil {
			return telegram.TradeResult{}, refusal(err)
		}
		return telegram.TradeResult{Trigger: res.Order.StopPrice.Decimal.String()}, nil
	}
}

// cancelExits cancels the symbol's closePosition orders left by a closed position, which
// would otherwise stop chat opens and make the signal bot skip the symbol. Bot exits are the
// bot's reconcile to clean up. It reports whether any could not be cancelled.
func (s *commandSource) cancelExits(ctx context.Context, owner string, orders []store.FuturesOrder, symbol string) bool {
	left := false
	for _, o := range orders {
		if o.Symbol != symbol || !o.ClosePosition || signalbot.IsBotOrder(o.ClientOrderID) {
			continue
		}
		if _, err := s.trader.Cancel(ctx, owner, o.ID); err != nil && !errors.Is(err, paperfutures.ErrOrderNotOpen) {
			left = true
		}
	}
	return left
}

// exitRequest checks an sl/tp action against the position and a fresh mark, and returns the
// closePosition order it stands for. Nothing is placed.
func (s *commandSource) exitRequest(
	ctx context.Context, a telegram.TradeAction, t tradeState, exit *store.FuturesOrder,
) (paperfutures.OrderRequest, error) {
	label := map[string]string{telegram.TradeStopLoss: "cắt lỗ", telegram.TradeTakeProfit: "chốt lời"}[a.Kind]
	if a.Off {
		if exit == nil {
			return paperfutures.OrderRequest{}, telegram.Refusal(fmt.Sprintf("Vị thế %s chưa có lệnh %s.", a.Symbol, label))
		}
		return paperfutures.OrderRequest{}, nil
	}
	// A non-bot order on a bot symbol would make the bot treat the symbol as manual.
	if exit == nil && t.bot {
		return paperfutures.OrderRequest{}, telegram.Refusal(fmt.Sprintf(
			"Vị thế %s của bot không còn lệnh %s để dời. Đặt lại trên web nếu cần.", a.Symbol, label))
	}
	stop, err := decimal.NewFromString(a.Price)
	if err != nil {
		return paperfutures.OrderRequest{}, telegram.Refusal("Giá không hợp lệ.")
	}
	req := paperfutures.OrderRequest{
		Symbol: a.Symbol, Side: paperfutures.ClosePositionSide(t.pos.pos.Engine()), Type: exitType(a.Kind),
		StopPrice: stop, WorkingType: paperfutures.MarkPrice, ClosePosition: true,
	}
	if err := paperfutures.ValidateOrder(req, t.rules.Filters); err != nil {
		return req, refusal(err)
	}
	mark, ok, err := s.trader.FreshMark(ctx, a.Symbol)
	if err != nil {
		return req, err
	}
	if !ok {
		return req, refusal(paperfutures.ErrPriceUnavailable)
	}
	if paperfutures.StopConditionMet(req.Type, req.Side, stop, mark.Price) {
		return req, telegram.Refusal(fmt.Sprintf("Giá %s sẽ kích hoạt ngay (mark %s).", stop, mark.Price))
	}
	return req, nil
}

// planOpen checks an open against the account and sizes it at the fresh last price.
func (s *commandSource) planOpen(ctx context.Context, a telegram.TradeAction, t tradeState) (int, decimal.Decimal, decimal.Decimal, error) {
	none := decimal.Zero
	if t.noWallet {
		return 0, none, none, telegram.Refusal("Bạn chưa có ví futures. Chuyển USDT sang futures trên Trade-for-Life trước.")
	}
	if t.pos != nil {
		return 0, none, none, telegram.Refusal(fmt.Sprintf("Đang có vị thế %s. Dùng /close %s trước.", a.Symbol, a.Symbol))
	}
	for _, o := range t.state.OpenOrders {
		if o.Symbol == a.Symbol {
			return 0, none, none, telegram.Refusal(fmt.Sprintf("Đang có lệnh chờ trên %s. Huỷ trên web trước.", a.Symbol))
		}
	}
	lev := a.Leverage
	if lev == 0 {
		lev = s.leverage(t, a.Symbol)
	}
	if maxLev := t.rules.Brackets.MaxLeverage(); lev > maxLev {
		return 0, none, none, telegram.Refusal(fmt.Sprintf("Đòn bẩy tối đa của %s là %dx.", a.Symbol, maxLev))
	}
	margin, err := decimal.NewFromString(a.Margin)
	if err != nil || !margin.IsPositive() {
		return 0, none, none, telegram.Refusal("Ký quỹ không hợp lệ.")
	}
	if margin.GreaterThan(t.state.Wallet.Balance) {
		return 0, none, none, telegram.Refusal(fmt.Sprintf(
			"Ví futures không đủ: khả dụng %s USDT, cần %s USDT. Chuyển thêm USDT trên Trade-for-Life.",
			t.state.Wallet.Balance.Round(2), margin))
	}
	last, ok, err := s.trader.FreshLast(ctx, a.Symbol)
	if err != nil {
		return 0, none, none, err
	}
	if !ok {
		return 0, none, none, refusal(paperfutures.ErrPriceUnavailable)
	}
	qty, ok := signalbot.Quantity(margin, lev, last.Price, t.rules.Filters)
	if !ok {
		return 0, none, none, telegram.Refusal(fmt.Sprintf("Khối lượng dưới mức tối thiểu của %s. Tăng ký quỹ hoặc đòn bẩy.", a.Symbol))
	}
	return lev, qty, last.Price, nil
}

// leverage is the symbol's stored leverage, or the default.
func (s *commandSource) leverage(t tradeState, symbol string) int {
	if lev := t.state.Leverage[symbol]; lev > 0 {
		return lev
	}
	return s.defaultLeverage
}

// closeQuantity is pct of the position floored to the market step. ok is false when that is
// below the minimum quantity; all is true when the whole position closes, which it does when
// the remainder would be below the minimum.
func closeQuantity(pos decimal.Decimal, pct int, f paperfutures.Filters) (qty decimal.Decimal, all, ok bool) {
	if pct >= 100 {
		return pos, true, true
	}
	qty = pos.Mul(decimal.NewFromInt(int64(pct))).Div(decimal.NewFromInt(100))
	if f.MarketStepSize.IsPositive() {
		qty = qty.Div(f.MarketStepSize).Floor().Mul(f.MarketStepSize)
	}
	if !qty.IsPositive() || qty.LessThan(f.MarketMinQty) {
		return decimal.Zero, false, false
	}
	if pos.Sub(qty).LessThan(f.MarketMinQty) {
		return pos, true, true
	}
	return qty, false, true
}

func exitType(kind string) paperfutures.OrderType {
	if kind == telegram.TradeTakeProfit {
		return paperfutures.TypeTakeProfitMarket
	}
	return paperfutures.TypeStopMarket
}

// findExit is the symbol's open closePosition order of the type, if any.
func findExit(orders []store.FuturesOrder, symbol string, typ paperfutures.OrderType) *store.FuturesOrder {
	for i := range orders {
		if o := &orders[i]; o.Symbol == symbol && o.Type == typ && o.ClosePosition {
			return o
		}
	}
	return nil
}

// fillResult sums a market order's fills: average price and realized PnL net of fees.
func fillResult(res store.FuturesOrderResult) (telegram.TradeResult, error) {
	qty, value, net := decimal.Zero, decimal.Zero, decimal.Zero
	for _, f := range res.Fills {
		qty = qty.Add(f.Quantity)
		value = value.Add(f.Price.Mul(f.Quantity))
		net = net.Add(f.RealizedPnL).Sub(f.Fee)
	}
	if !qty.IsPositive() {
		return telegram.TradeResult{}, telegram.Refusal("Lệnh không khớp. Kiểm tra lại trên Trade-for-Life.")
	}
	r := telegram.TradeResult{
		Side: string(res.Order.Side), Quantity: qty.String(),
		Price: value.DivRound(qty, paperfutures.Scale).String(), NetPnl: net.Round(paperfutures.Scale).String(),
	}
	if res.Position != nil && res.Position.Quantity.IsPositive() {
		r.Remaining = res.Position.Quantity.String()
	}
	return r, nil
}
