package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
)

// Trade kinds. Each maps to the leg suffix of the client order id it places.
const (
	TradeClose      = "close"
	TradeStopLoss   = "sl"
	TradeTakeProfit = "tp"
	TradeOpen       = "open"
)

// PendingTTL is how long a preview's Confirm button stays valid.
const PendingTTL = 2 * time.Minute

// TradeAction is what a confirmed preview does. The owner is the chat's linked user at
// preview time; the press re-resolves it and must get the same one.
type TradeAction struct {
	ChatID int64  `json:"chat"`
	Owner  string `json:"owner"`
	Kind   string `json:"kind"`
	Symbol string `json:"symbol"`
	// PositionID is the open position the preview showed (close, sl, tp), set by PreviewTrade.
	PositionID string `json:"position,omitempty"`
	// Percent of the position to close, 1–100.
	Percent int `json:"pct,omitempty"`
	// Price is the new trigger of an sl/tp; Off cancels it instead.
	Price string `json:"price,omitempty"`
	Off   bool   `json:"off,omitempty"`
	// Side LONG|SHORT, Margin in USDT and Leverage (0 = the symbol's current) of an open.
	Side     string `json:"side,omitempty"`
	Margin   string `json:"margin,omitempty"`
	Leverage int    `json:"lev,omitempty"`
}

// TradePreview is what the user is asked to confirm. Amounts are decimal strings; quantities
// are estimates, recomputed when Confirm is pressed.
type TradePreview struct {
	Side     string // position side, LONG|SHORT
	Leverage int
	Bot      bool // the signal bot owns the position
	// Close: quantity to close of PositionQty, and whether the whole position closes.
	Quantity, PositionQty string
	ClosesAll             bool
	Mark, UnrealizedPnl   string
	// SL/TP: the current trigger, "" when the position has none.
	Current string
	// Open: last price, notional and the wallet's free balance.
	Last, Notional, Available string
}

// TradeResult is what a confirmed action did.
type TradeResult struct {
	// Order side and fill of a close or open.
	Side, Quantity, Price, NetPnl string
	// Remaining is the position size left after a partial close, "" when closed.
	Remaining string
	// SL/TP: the trigger now set, or Canceled.
	Trigger  string
	Canceled bool
	// Leverage of an opened position.
	Leverage int
	// ExitsLeft: a full close could not cancel the position's old stop or take-profit.
	ExitsLeft bool
}

// Refusal is a rejection the user can act on; its text is shown as it is.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// PendingStore keeps previews awaiting Confirm in Redis, each under a random token that is
// the only thing the button carries.
type PendingStore struct{ rdb *redis.Client }

// NewPendingStore builds the store.
func NewPendingStore(rdb *redis.Client) *PendingStore { return &PendingStore{rdb: rdb} }

func pendingKey(token string) string { return "tfl:tg:pending:" + token }

// Put stores the action for PendingTTL and returns its token: 12 random bytes in hex, so a
// client order id built from it stays within Binance's 36 characters.
func (p *PendingStore) Put(ctx context.Context, a TradeAction) (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	raw, err := json.Marshal(a)
	if err != nil {
		return "", fmt.Errorf("encode pending action: %w", err)
	}
	if err := p.rdb.Set(ctx, pendingKey(token), raw, PendingTTL).Err(); err != nil {
		return "", fmt.Errorf("store pending action: %w", err)
	}
	return token, nil
}

// Take returns the action and deletes it in one step, so only one press can act on it. A
// missing, used or expired token is (nil, nil).
func (p *PendingStore) Take(ctx context.Context, token string) (*TradeAction, error) {
	raw, err := p.rdb.GetDel(ctx, pendingKey(token)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("take pending action: %w", err)
	}
	var a TradeAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("decode pending action: %w", err)
	}
	return &a, nil
}

// ClientOrderID is the id of the order a confirmed action places: tg-<token>-<leg>.
func ClientOrderID(token, kind string) string {
	leg := map[string]string{TradeClose: "c", TradeStopLoss: "s", TradeTakeProfit: "t", TradeOpen: "o"}[kind]
	return "tg-" + token + "-" + leg
}

const (
	msgExpired = "Đã xử lý hoặc hết hạn. Gửi lại lệnh nếu cần."
	msgCancel  = "✖️ Đã huỷ. Không có gì thay đổi."
)

var tradeUsage = map[string]string{
	"close": "Dùng /close SYMBOL hoặc /close SYMBOL 50 (phần trăm).",
	"sl":    "Dùng /sl SYMBOL GIÁ hoặc /sl SYMBOL off.",
	"tp":    "Dùng /tp SYMBOL GIÁ hoặc /tp SYMBOL off.",
	"long":  "Dùng /long SYMBOL KÝ_QUỸ [ĐÒN_BẨY], ví dụ /long BTCUSDT 100 5.",
	"short": "Dùng /short SYMBOL KÝ_QUỸ [ĐÒN_BẨY], ví dụ /short BTCUSDT 100 5.",
}

// parseTrade turns a trading command into an action, or false when its arguments are wrong.
func parseTrade(name string, args []string) (TradeAction, bool) {
	if len(args) == 0 {
		return TradeAction{}, false
	}
	a := TradeAction{Symbol: strings.ToUpper(args[0])}
	rest := args[1:]
	switch name {
	case "close":
		a.Kind, a.Percent = TradeClose, 100
		if len(rest) > 1 {
			return a, false
		}
		if len(rest) == 1 {
			pct, err := strconv.Atoi(strings.TrimSuffix(rest[0], "%"))
			if err != nil || pct < 1 || pct > 100 {
				return a, false
			}
			a.Percent = pct
		}
	case "sl", "tp":
		a.Kind = TradeStopLoss
		if name == "tp" {
			a.Kind = TradeTakeProfit
		}
		if len(rest) != 1 {
			return a, false
		}
		if strings.EqualFold(rest[0], "off") {
			a.Off = true
		} else if !positiveDecimal(rest[0]) {
			return a, false
		} else {
			a.Price = rest[0]
		}
	case "long", "short":
		a.Kind, a.Side = TradeOpen, strings.ToUpper(name)
		if len(rest) < 1 || len(rest) > 2 || !positiveDecimal(rest[0]) {
			return a, false
		}
		a.Margin = rest[0]
		if len(rest) == 2 {
			lev, err := strconv.Atoi(strings.TrimSuffix(strings.ToLower(rest[1]), "x"))
			if err != nil || lev < 1 || lev > 125 {
				return a, false
			}
			a.Leverage = lev
		}
	default:
		return a, false
	}
	return a, true
}

func positiveDecimal(s string) bool {
	d, err := decimal.NewFromString(s)
	return err == nil && d.IsPositive()
}

// handleTrade answers a trading command with a preview and Confirm/Cancel buttons. It never
// changes the account itself.
func (b *Bot) handleTrade(ctx context.Context, chatID int64, private bool, name string, args []string) bool {
	if b.commands == nil || b.pending == nil {
		return false
	}
	a, ok := parseTrade(name, args)
	if !ok {
		b.reply(ctx, chatID, tradeUsage[name])
		return true
	}
	b.preview(ctx, chatID, private, a)
	return true
}

// preview resolves the owner, asks the source for the preview and stores the pending action.
func (b *Bot) preview(ctx context.Context, chatID int64, private bool, a TradeAction) {
	owner, ok := b.owner(ctx, chatID, private, a.Kind)
	if !ok {
		return
	}
	a.ChatID, a.Owner = chatID, owner
	p, err := b.commands.PreviewTrade(ctx, owner, &a)
	if err != nil {
		b.reply(ctx, chatID, b.tradeError(err, a, owner))
		return
	}
	token, err := b.pending.Put(ctx, a)
	if err != nil {
		b.logger.Warn("telegram.trade.pending_failed", "user_id", owner, "error", err.Error())
		b.reply(ctx, chatID, msgFailed)
		return
	}
	rows := [][]Button{{{Text: "✅ Xác nhận", Data: "c:" + token}, {Text: "✖️ Huỷ", Data: "x:" + token}}}
	if err := b.client.SendMessageWithButtons(ctx, chatID, FormatTradePreview(a, p), rows); err != nil {
		b.logger.Warn("telegram.bot.send_failed", "reason", "trade_preview", "error", err.Error())
	}
}

// handleCallback answers a button press: c:<token> confirms, x:<token> cancels and
// k:<percent>:<symbol> (under /positions) previews a close.
func (b *Bot) handleCallback(ctx context.Context, q *CallbackQuery) {
	answer := func(text string) {
		if err := b.client.AnswerCallbackQuery(ctx, q.ID, text); err != nil {
			b.logger.Warn("telegram.bot.send_failed", "reason", "callback_answer", "error", err.Error())
		}
	}
	if q.Message == nil || b.commands == nil || b.pending == nil {
		answer(msgExpired)
		return
	}
	chatID, msgID := q.Message.Chat.ID, q.Message.MessageID
	private := q.Message.Chat.Type == "private"
	kind, rest, _ := strings.Cut(q.Data, ":")

	if kind == "k" {
		answer("")
		pct, symbol, _ := strings.Cut(rest, ":")
		a, ok := parseTrade("close", []string{symbol, pct})
		if !ok {
			return
		}
		b.preview(ctx, chatID, private, a)
		return
	}
	if kind != "c" && kind != "x" {
		answer("")
		return
	}
	a, err := b.pending.Take(ctx, rest)
	if err != nil {
		b.logger.Warn("telegram.trade.pending_failed", "error", err.Error())
		answer(msgFailed)
		return
	}
	if a == nil || a.ChatID != chatID {
		answer(msgExpired)
		return
	}
	answer("")
	edit := func(text string) {
		if err := b.client.EditMessageText(ctx, chatID, msgID, text); err != nil {
			b.logger.Warn("telegram.bot.send_failed", "reason", "trade_result", "error", err.Error())
		}
	}
	if kind == "x" {
		edit(msgCancel)
		return
	}
	owner, ok := b.owner(ctx, chatID, private, a.Kind)
	if !ok {
		edit("✖️ Chưa thực hiện.")
		return
	}
	if owner != a.Owner {
		b.reply(ctx, chatID, msgNotLinked)
		edit("✖️ Chưa thực hiện.")
		return
	}
	coid := ClientOrderID(rest, a.Kind)
	res, err := b.commands.ExecuteTrade(ctx, owner, *a, coid)
	if err != nil {
		edit("✖️ " + b.tradeError(err, *a, owner))
		return
	}
	b.logger.Info("telegram.trade.executed", "user_id", owner, "kind", a.Kind, "symbol", a.Symbol,
		"client_order_id", coid, "result", "ok")
	edit(FormatTradeResult(*a, res))
}

// tradeError is the reply for a failed preview or execution; only an unexpected error is
// logged as a failure.
func (b *Bot) tradeError(err error, a TradeAction, owner string) string {
	var r Refusal
	switch {
	case errors.As(err, &r):
		b.logger.Info("telegram.trade.refused", "user_id", owner, "kind", a.Kind, "symbol", a.Symbol, "reason", r.Error())
		return r.Error()
	case errors.Is(err, ErrFeatureOff):
		return msgFuturesOff
	default:
		b.logger.Warn("telegram.trade.failed", "user_id", owner, "kind", a.Kind, "symbol", a.Symbol, "error", err.Error())
		return msgFailed
	}
}

var (
	tradeNames  = map[string]string{TradeStopLoss: "CẮT LỖ", TradeTakeProfit: "CHỐT LỜI"}
	tradeLabels = map[string]string{TradeStopLoss: "Cắt lỗ", TradeTakeProfit: "Chốt lời"}
)

// FormatTradePreview renders the confirmation question.
//
//	⚠️ XÁC NHẬN ĐÓNG 50% BTCUSDT LONG 10x
//
//	KL đóng ~0.001 / 0.002 · Mark 64,000
//	PnL hiện tại +1.23 USDT
//
//	Lệnh market reduce-only. Hết hạn sau 2 phút.
func FormatTradePreview(a TradeAction, p TradePreview) string {
	var b strings.Builder
	bot := ""
	if p.Bot {
		bot = "\n🤖 Vị thế của bot: bot vẫn quản lý vị thế này."
	}
	switch a.Kind {
	case TradeClose:
		pct := fmt.Sprintf("%d%%", a.Percent)
		if p.ClosesAll {
			pct = "TOÀN BỘ"
		}
		fmt.Fprintf(&b, "⚠️ XÁC NHẬN ĐÓNG %s %s %s %dx\n\n", pct, a.Symbol, p.Side, p.Leverage)
		fmt.Fprintf(&b, "KL đóng ~%s / %s · Mark %s\n", plainAmount(p.Quantity), plainAmount(p.PositionQty), displayOrNA(p.Mark, plainAmount))
		fmt.Fprintf(&b, "PnL hiện tại %s", displayOrNA(p.UnrealizedPnl, func(s string) string { return signedAmount(s) + " USDT" }))
		if p.ClosesAll && a.Percent < 100 {
			b.WriteString("\n(đóng toàn bộ vì phần còn lại dưới khối lượng tối thiểu)")
		}
		b.WriteString(bot)
		b.WriteString("\n\nLệnh market reduce-only.")
	case TradeStopLoss, TradeTakeProfit:
		fmt.Fprintf(&b, "⚠️ XÁC NHẬN %s %s %s %dx\n\n", tradeNames[a.Kind], a.Symbol, p.Side, p.Leverage)
		switch {
		case a.Off:
			fmt.Fprintf(&b, "Huỷ lệnh ở %s", plainAmount(p.Current))
		case p.Current != "":
			fmt.Fprintf(&b, "Dời %s → %s", plainAmount(p.Current), plainAmount(a.Price))
		default:
			fmt.Fprintf(&b, "Đặt mới %s", plainAmount(a.Price))
		}
		fmt.Fprintf(&b, " · Mark %s", displayOrNA(p.Mark, plainAmount))
		b.WriteString(bot)
		if !a.Off {
			b.WriteString("\n\nĐóng toàn bộ vị thế theo giá mark khi chạm.")
		}
	case TradeOpen:
		fmt.Fprintf(&b, "⚠️ XÁC NHẬN MỞ %s %s %dx\n\n", a.Side, a.Symbol, p.Leverage)
		fmt.Fprintf(&b, "Ký quỹ %s USDT · KL ~%s · Giá trị ~%s USDT\n", plainAmount(a.Margin), plainAmount(p.Quantity), plainAmount(p.Notional))
		fmt.Fprintf(&b, "Giá %s · Ví khả dụng %s USDT\n\nLệnh market.", plainAmount(p.Last), plainAmount(p.Available))
	}
	b.WriteString(" Hết hạn sau 2 phút.")
	return b.String()
}

// FormatTradeResult renders what a confirmed action did.
func FormatTradeResult(a TradeAction, r TradeResult) string {
	switch a.Kind {
	case TradeClose:
		s := fmt.Sprintf("✅ Đã đóng %s %s @ %s · PnL %s USDT (sau phí)", plainAmount(r.Quantity), a.Symbol,
			plainAmount(r.Price), signedAmount(r.NetPnl))
		if r.Remaining != "" {
			s += "\nCòn lại " + plainAmount(r.Remaining)
		}
		if r.ExitsLeft {
			s += "\nChưa huỷ được lệnh cắt lỗ/chốt lời cũ; kiểm tra trên Trade-for-Life."
		}
		return s
	case TradeStopLoss, TradeTakeProfit:
		if r.Canceled {
			return fmt.Sprintf("✅ Đã huỷ lệnh %s %s.", tradeLabels[a.Kind], a.Symbol)
		}
		return fmt.Sprintf("✅ %s %s: %s (giá mark).", tradeLabels[a.Kind], a.Symbol, plainAmount(r.Trigger))
	case TradeOpen:
		return fmt.Sprintf("✅ Đã mở %s %s %s @ %s · %dx", a.Side, plainAmount(r.Quantity), a.Symbol, plainAmount(r.Price), r.Leverage)
	}
	return "✅ Xong."
}
