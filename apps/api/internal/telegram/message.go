package telegram

import (
	"fmt"
	"strings"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
)

// ict is Vietnam time. Alert copy is Vietnamese; wall-clock in the message
// is ICT so the user does not have to convert from UTC on a phone.
var ict = time.FixedZone("ICT", 7*3600)

// MessageInput is the data FormatMessage needs. Times may be zero: the
// time lines are omitted rather than printing the zero date.
type MessageInput struct {
	Symbol      string
	Price       float64
	Change24h   float64
	Direction   string
	Timeframe   string
	CrossOpen   time.Time
	ConfirmOpen time.Time
	CatchUp     bool
}

// MessageFromEvent builds MessageInput from a CROSSOVER_CONFIRMED payload.
func MessageFromEvent(ev *crossover.Event, change24h float64) MessageInput {
	in := MessageInput{
		Symbol:    ev.Symbol,
		Price:     ev.ConfirmClose,
		Change24h: change24h,
		Direction: ev.Direction,
		Timeframe: ev.Timeframe,
		CatchUp:   ev.CatchUp,
	}
	in.CrossOpen = parseEventTime(ev.CrossCandleOpenTime)
	in.ConfirmOpen = parseEventTime(ev.ConfirmCandleOpenTime)
	return in
}

func parseEventTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// FormatMessage renders the user-facing Vietnamese text of a crossover
// alert. Plain text only, no Markdown, no HTML — Telegram auto-links the
// https URL. Underscores in the Binance pair path are part of the URL,
// not markdown emphasis.
//
// Live example (4H, up cross, BTCUSDT):
//
//	🔔 CẢNH BÁO EMA 7×25 — KHUNG 4H
//
//	Cặp: BTCUSDT
//	Giá (nến xác nhận): 67,432.10
//	24h: +2.34%
//	Xu hướng: TĂNG
//	Đã có nến xác nhận ở khung 4H
//
//	Nến cross: 20/08/2026 12:00 ICT
//	Nến xác nhận: 20/08/2026 16:00 ICT
//	Chart Binance: https://www.binance.com/vi/trade/BTC_USDT?type=spot&interval=4h
//
// A catch-up event (confirm already closed before this evaluation) adds a
// banner so the user can tell a recovered older signal from a live one.
func FormatMessage(in MessageInput) string {
	var b strings.Builder
	if in.CatchUp {
		b.WriteString("⚠️ DẤU HIỆU CŨ — bot bắt lại tín hiệu đã xác nhận trước đó\n\n")
	}
	b.WriteString("🔔 CẢNH BÁO EMA 7×25 — KHUNG ")
	b.WriteString(strings.ToUpper(in.Timeframe))
	b.WriteString("\n\n")
	b.WriteString("Cặp: ")
	b.WriteString(strings.ToUpper(in.Symbol))
	b.WriteString("\n")
	fmt.Fprintf(&b, "Giá (nến xác nhận): %s\n", formatPrice(in.Price))
	fmt.Fprintf(&b, "24h: %s\n", formatChange(in.Change24h))
	if in.Direction == "UP" {
		b.WriteString("Xu hướng: TĂNG\n")
	} else {
		b.WriteString("Xu hướng: GIẢM\n")
	}
	fmt.Fprintf(&b, "Đã có nến xác nhận ở khung %s\n", strings.ToUpper(in.Timeframe))
	if !in.CrossOpen.IsZero() {
		fmt.Fprintf(&b, "\nNến cross: %s\n", formatICT(in.CrossOpen))
	}
	if !in.ConfirmOpen.IsZero() {
		if in.CrossOpen.IsZero() {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "Nến xác nhận: %s\n", formatICT(in.ConfirmOpen))
	}
	if url := BinanceChartURL(in.Symbol, in.Timeframe); url != "" {
		if in.CrossOpen.IsZero() && in.ConfirmOpen.IsZero() {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "Chart Binance: %s", url)
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatICT(t time.Time) string {
	return t.In(ict).Format("02/01/2006 15:04 ICT")
}

// BinanceChartURL is the spot trade page for a USDT pair, with the alert
// timeframe as the interval query so the chart opens on the same frame.
func BinanceChartURL(symbol, timeframe string) string {
	pair := binanceSpotPath(symbol)
	if pair == "" {
		return ""
	}
	interval := strings.ToLower(strings.TrimSpace(timeframe))
	if interval == "" {
		return "https://www.binance.com/vi/trade/" + pair + "?type=spot"
	}
	return "https://www.binance.com/vi/trade/" + pair + "?type=spot&interval=" + interval
}

func binanceSpotPath(symbol string) string {
	s := strings.ToUpper(strings.TrimSpace(symbol))
	if !strings.HasSuffix(s, "USDT") || len(s) <= 4 {
		return ""
	}
	return s[:len(s)-4] + "_USDT"
}

// formatPrice renders a number with thousand separators and 2–4 decimal
// places depending on magnitude, matching how Binance prices look. 0.05
// precision is the smallest a price ever reports; a coin priced at
// 0.00012 BTCUSDT would still be readable.
func formatPrice(p float64) string {
	abs := p
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= 1000:
		return fmt.Sprintf("%s", groupThousands(roundTo(p, 2)))
	case abs >= 1:
		return fmt.Sprintf("%s", groupThousands(roundTo(p, 4)))
	case abs >= 0.01:
		return fmt.Sprintf("%s", groupThousands(roundTo(p, 4)))
	default:
		return fmt.Sprintf("%s", groupThousands(roundTo(p, 6)))
	}
}

// formatChange renders the 24h change as a signed percent with one
// decimal place. Sign is always explicit ("+2.3%" / "-1.2%") so the user
// can read it on a phone in motion.
func formatChange(c float64) string {
	sign := "+"
	if c < 0 {
		sign = "-"
		c = -c
	}
	return fmt.Sprintf("%s%.1f%%", sign, c)
}

// groupThousands inserts commas every three digits to the left of the
// decimal point. The implementation walks from the right, which keeps
// the decimal point and trailing digits in their natural position.
func groupThousands(s string) string {
	dot := strings.Index(s, ".")
	if dot < 0 {
		dot = len(s)
	}
	head := s[:dot]
	tail := s[dot:]

	var b strings.Builder
	// Walk head from the right in groups of three.
	first := len(head) % 3
	if first > 0 {
		b.WriteString(head[:first])
	}
	for i := first; i < len(head); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(head[i : i+3])
	}
	b.WriteString(tail)
	return b.String()
}

// roundTo rounds a float to the given number of decimal places using
// banker's rounding-free truncation via fmt.Sprintf. It is only used to
// pin the displayed precision; the numeric value passed to Telegram is
// the same one the alert evaluator computed.
func roundTo(v float64, decimals int) string {
	return fmt.Sprintf("%.*f", decimals, v)
}
