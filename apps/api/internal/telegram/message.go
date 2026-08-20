package telegram

import (
	"fmt"
	"strings"
)

// FormatMessage renders the user-facing Vietnamese text of a crossover
// alert. The contract is the one in
// openspec/changes/telegram-alerts-ema-ribbon/specs/telegram-alerts/spec.md
// (Requirement: Alert message format). Plain text only, no Markdown, no
// HTML — both renderers introduce escaping pitfalls for prices and
// percentages, and the text is short enough that the lack of styling is
// not a loss.
//
// Example output (4H, up cross, BTCUSDT, 24h +2.34%):
//
//	🔔 CẢNH BÁO EMA 7×25 — KHUNG 4H
//
//	Cặp: BTCUSDT
//	Giá (nến xác nhận): 67,432.10
//	24h: +2.34%
//	Xu hướng: TĂNG
//	Đã có nến xác nhận ở khung 4H
func FormatMessage(symbol string, price, change24h float64, direction, timeframe string) string {
	var b strings.Builder
	b.WriteString("🔔 CẢNH BÁO EMA 7×25 — KHUNG ")
	b.WriteString(strings.ToUpper(timeframe))
	b.WriteString("\n\n")
	b.WriteString("Cặp: ")
	b.WriteString(strings.ToUpper(symbol))
	b.WriteString("\n")
	fmt.Fprintf(&b, "Giá (nến xác nhận): %s\n", formatPrice(price))
	fmt.Fprintf(&b, "24h: %s\n", formatChange(change24h))
	if direction == "UP" {
		b.WriteString("Xu hướng: TĂNG\n")
	} else {
		b.WriteString("Xu hướng: GIẢM\n")
	}
	fmt.Fprintf(&b, "Đã có nến xác nhận ở khung %s", strings.ToUpper(timeframe))
	return b.String()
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
