package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"
)

// BotChannelName carries one BotPositionEvent per position the signal bot opens. The worker
// publishes, the dispatcher sends; a message published while the dispatcher is down is lost,
// which costs a notification and never a trade.
const BotChannelName = "tfl.alerts.bot"

// Bot event kinds. An event without a kind is an open: the first worker build published none.
const (
	BotKindOpen  = "OPEN"
	BotKindClose = "CLOSE"
)

// How a bot position closed (BotPositionEvent.CloseKind).
const (
	BotCloseStopLoss   = "STOP_LOSS"
	BotCloseTakeProfit = "TAKE_PROFIT"
	BotCloseReversed   = "REVERSED"
	// BotCloseSignal is an opposite signal that closed the position and opened nothing.
	BotCloseSignal = "SIGNAL_CLOSE"
	BotCloseManual = "MANUAL"
	// BotCloseTrailing is a candle that closed beyond the bot's EMA7 trailing stop.
	BotCloseTrailing   = "TRAILING_STOP"
	BotCloseLiquidated = "LIQUIDATED"
	BotCloseDelisted   = "DELISTED"
)

// BotPositionEvent is a position the signal bot opened, or one of its positions that closed,
// for one user. Prices, quantity and PnL are decimal strings, as elsewhere in the paper
// engine.
type BotPositionEvent struct {
	Kind       string `json:"kind,omitempty"`
	UserID     string `json:"user_id"`
	EventID    string `json:"event_id"`
	Symbol     string `json:"symbol"`
	Timeframe  string `json:"timeframe"`
	Direction  string `json:"direction"`
	Reversed   bool   `json:"reversed,omitempty"`
	Leverage   int    `json:"leverage"`
	Quantity   string `json:"quantity,omitempty"`
	Entry      string `json:"entry"`
	Stop       string `json:"stop,omitempty"`
	TakeProfit string `json:"take_profit,omitempty"`

	// Close only. NetPnL is realized PnL minus trading fees; funding is not in it.
	CloseKind   string `json:"close_kind,omitempty"`
	Exit        string `json:"exit,omitempty"`
	NetPnL      string `json:"net_pnl,omitempty"`
	Fees        string `json:"fees,omitempty"`
	HeldSeconds int64  `json:"held_seconds,omitempty"`
}

// IsClose reports whether ev announces a close.
func (ev *BotPositionEvent) IsClose() bool { return ev.Kind == BotKindClose }

// BotPublisher publishes BotPositionEvents for the dispatcher.
type BotPublisher struct{ rdb *redis.Client }

// NewBotPublisher returns a publisher on rdb.
func NewBotPublisher(rdb *redis.Client) *BotPublisher { return &BotPublisher{rdb: rdb} }

// PublishBotPosition publishes ev on BotChannelName.
func (p *BotPublisher) PublishBotPosition(ctx context.Context, ev BotPositionEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode bot event: %w", err)
	}
	if err := p.rdb.Publish(ctx, BotChannelName, b).Err(); err != nil {
		return fmt.Errorf("publish bot event: %w", err)
	}
	return nil
}

func decodeBotEvent(raw []byte) (*BotPositionEvent, error) {
	var ev BotPositionEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, fmt.Errorf("decode bot event: %w", err)
	}
	if ev.UserID == "" || ev.EventID == "" || ev.Symbol == "" {
		return nil, errors.New("bot event missing required fields")
	}
	return &ev, nil
}

// FormatBotMessage renders the Vietnamese text for a bot position. Plain text, like
// FormatMessage.
//
//	🤖 BOT ĐÃ MỞ VỊ THẾ LONG — KHUNG 4H
//
//	Cặp: BTCUSDT (Perpetual, giả lập)
//	Đòn bẩy: 3x
//	Khối lượng: 0.004
//	Giá vào: 75,887.80
//	Cắt lỗ: 74,370.00
//	Chốt lời: 78,923.30
func FormatBotMessage(ev *BotPositionEvent) string {
	if ev.IsClose() {
		return formatBotClose(ev)
	}
	side := botSide(ev.Direction)
	var b strings.Builder
	verb := "MỞ"
	if ev.Reversed {
		verb = "ĐẢO CHIỀU SANG"
	}
	fmt.Fprintf(&b, "🤖 BOT ĐÃ %s VỊ THẾ %s — KHUNG %s\n\n", verb, side, strings.ToUpper(ev.Timeframe))
	fmt.Fprintf(&b, "Cặp: %s (Perpetual, giả lập)\n", strings.ToUpper(ev.Symbol))
	fmt.Fprintf(&b, "Đòn bẩy: %dx\n", ev.Leverage)
	fmt.Fprintf(&b, "Khối lượng: %s\n", ev.Quantity)
	fmt.Fprintf(&b, "Giá vào: %s\n", displayPrice(ev.Entry))
	fmt.Fprintf(&b, "Cắt lỗ: %s\n", displayPrice(ev.Stop))
	fmt.Fprintf(&b, "Chốt lời: %s", displayPrice(ev.TakeProfit))
	return b.String()
}

// closeLabels names each close kind in the message header.
var closeLabels = map[string]string{
	BotCloseStopLoss:   "🛑 CẮT LỖ",
	BotCloseTakeProfit: "🎯 CHỐT LỜI",
	BotCloseReversed:   "🔁 ĐẢO CHIỀU",
	BotCloseSignal:     "🔚 TÍN HIỆU NGƯỢC",
	BotCloseManual:     "✋ ĐÓNG THỦ CÔNG",
	BotCloseTrailing:   "📈 TRAILING STOP (EMA7)",
	BotCloseLiquidated: "💥 BỊ THANH LÝ",
	BotCloseDelisted:   "⛔ CẶP BỊ HỦY NIÊM YẾT",
}

// formatBotClose renders a closed bot position.
//
//	🎯 CHỐT LỜI — BOT ĐÃ ĐÓNG LONG (KHUNG 4H)
//
//	Cặp: BTCUSDT (Perpetual, giả lập)
//	Đòn bẩy: 3x
//	Giá vào: 75,887.80
//	Giá ra: 78,923.30
//	PnL ròng: +11.92 USDT (phí 0.30, chưa gồm funding)
//	Thời gian giữ: 3 giờ 12 phút
func formatBotClose(ev *BotPositionEvent) string {
	label, ok := closeLabels[ev.CloseKind]
	if !ok {
		label = "BOT ĐÃ ĐÓNG VỊ THẾ"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s — BOT ĐÃ ĐÓNG %s (KHUNG %s)\n\n", label, botSide(ev.Direction), strings.ToUpper(ev.Timeframe))
	fmt.Fprintf(&b, "Cặp: %s (Perpetual, giả lập)\n", strings.ToUpper(ev.Symbol))
	fmt.Fprintf(&b, "Đòn bẩy: %dx\n", ev.Leverage)
	fmt.Fprintf(&b, "Giá vào: %s\n", displayPrice(ev.Entry))
	fmt.Fprintf(&b, "Giá ra: %s\n", displayPrice(ev.Exit))
	fmt.Fprintf(&b, "PnL ròng: %s USDT (phí %s, chưa gồm funding)\n", signedAmount(ev.NetPnL), displayAmount(ev.Fees))
	fmt.Fprintf(&b, "Thời gian giữ: %s", heldFor(ev.HeldSeconds))
	return b.String()
}

func botSide(direction string) string {
	if direction == "DOWN" {
		return "SHORT"
	}
	return "LONG"
}

// signedAmount renders a USDT amount with an explicit sign and two decimals.
func signedAmount(s string) string {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	if f >= 0 {
		return "+" + groupThousands(roundTo(f, 2))
	}
	return "-" + groupThousands(roundTo(-f, 2))
}

func displayAmount(s string) string {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	return groupThousands(roundTo(f, 2))
}

// heldFor renders a duration as days, hours and minutes, dropping leading zero units.
func heldFor(sec int64) string {
	d, h, m := sec/86400, sec%86400/3600, sec%3600/60
	switch {
	case d > 0:
		return fmt.Sprintf("%d ngày %d giờ", d, h)
	case h > 0:
		return fmt.Sprintf("%d giờ %d phút", h, m)
	default:
		return fmt.Sprintf("%d phút", m)
	}
}

// displayPrice groups a decimal string for reading; the float is display-only. An empty or
// unparsable value is shown as "n/a" or as given.
func displayPrice(s string) string {
	if s == "" {
		return "n/a"
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	return formatPrice(f)
}
