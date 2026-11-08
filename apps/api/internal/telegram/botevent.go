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

// BotPositionEvent is a position the signal bot opened for one user. Prices and quantity are
// decimal strings, as elsewhere in the paper engine.
type BotPositionEvent struct {
	UserID     string `json:"user_id"`
	EventID    string `json:"event_id"`
	Symbol     string `json:"symbol"`
	Timeframe  string `json:"timeframe"`
	Direction  string `json:"direction"`
	Reversed   bool   `json:"reversed"`
	Leverage   int    `json:"leverage"`
	Quantity   string `json:"quantity"`
	Entry      string `json:"entry"`
	Stop       string `json:"stop"`
	TakeProfit string `json:"take_profit"`
}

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
	side := "LONG"
	if ev.Direction == "DOWN" {
		side = "SHORT"
	}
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
