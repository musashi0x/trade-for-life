package telegram

import (
	"strings"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/crossover"
)

func liveBTC() MessageInput {
	return MessageInput{
		Symbol:      "BTCUSDT",
		Price:       67432.10,
		Change24h:   2.34,
		Direction:   "UP",
		Timeframe:   "4h",
		CrossOpen:   time.Date(2026, 8, 20, 5, 0, 0, 0, time.UTC),
		ConfirmOpen: time.Date(2026, 8, 20, 9, 0, 0, 0, time.UTC),
	}
}

// TestFormatMessage_UpCross: the rendered text matches the spec's example
// shape — every required line is present, direction is "TĂNG", and the
// marker line is exact.
func TestFormatMessage_UpCross(t *testing.T) {
	got := FormatMessage(liveBTC())
	for _, want := range []string{
		"🔔 CẢNH BÁO EMA 7×25 — KHUNG 4H",
		"Cặp: BTCUSDT",
		"Giá (nến xác nhận): 67,432.10",
		"24h: +2.3%", // rounded to one decimal by formatChange
		"Xu hướng: TĂNG",
		"Đã có nến xác nhận ở khung 4H",
		"Nến cross: 20/08/2026 12:00 ICT",
		"Nến xác nhận: 20/08/2026 16:00 ICT",
		"Chart Binance: https://www.binance.com/vi/trade/BTC_USDT?type=spot&interval=4h",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing line %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "DẤU HIỆU CŨ") {
		t.Errorf("live confirm must not carry the catch-up banner:\n%s", got)
	}
}

func TestFormatMessage_DownCross(t *testing.T) {
	got := FormatMessage(MessageInput{
		Symbol:    "ETHUSDT",
		Price:     3245.00,
		Change24h: -1.20,
		Direction: "DOWN",
		Timeframe: "1h",
	})
	for _, want := range []string{
		"Cặp: ETHUSDT",
		"24h: -1.2%",
		"Xu hướng: GIẢM",
		"Đã có nến xác nhận ở khung 1H",
		"Chart Binance: https://www.binance.com/vi/trade/ETH_USDT?type=spot&interval=1h",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing line %q in:\n%s", want, got)
		}
	}
}

func TestFormatMessage_CatchUpBanner(t *testing.T) {
	in := liveBTC()
	in.CatchUp = true
	got := FormatMessage(in)
	want := "⚠️ DẤU HIỆU CŨ — bot bắt lại tín hiệu đã xác nhận trước đó"
	if !strings.Contains(got, want) {
		t.Errorf("missing catch-up banner %q in:\n%s", want, got)
	}
	if !strings.Contains(got, "🔔 CẢNH BÁO EMA 7×25") {
		t.Errorf("catch-up message lost the live body:\n%s", got)
	}
}

func TestFormatMessage_FromCatchUpEvent(t *testing.T) {
	ev := &crossover.Event{
		Symbol:                "COMPUSDT",
		Timeframe:             "1h",
		Direction:             "DOWN",
		ConfirmClose:          19.65,
		ConfirmCandleOpenTime: "2026-08-23T02:00:00Z",
		CrossCandleOpenTime:   "2026-08-23T01:00:00Z",
		CatchUp:               true,
	}
	got := FormatMessage(MessageFromEvent(ev, -1.2))
	for _, want := range []string{
		"⚠️ DẤU HIỆU CŨ",
		"Cặp: COMPUSDT",
		"Xu hướng: GIẢM",
		"Nến cross: 23/08/2026 08:00 ICT",
		"Nến xác nhận: 23/08/2026 09:00 ICT",
		"Chart Binance: https://www.binance.com/vi/trade/COMP_USDT?type=spot&interval=1h",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// TestFormatMessage_NoMarkdown asserts the contract that the message is
// plain text: no MarkdownV2 special characters are used as formatting
// and no HTML is present. Underscores in the Binance pair path are part
// of the URL, not emphasis.
func TestFormatMessage_NoMarkdown(t *testing.T) {
	got := FormatMessage(liveBTC())
	for _, banned := range []string{"*", "[", "]", "`"} {
		if strings.Contains(got, banned) {
			t.Errorf("message must not contain %q (Markdown special):\n%s", banned, got)
		}
	}
	if strings.Contains(got, "<") || strings.Contains(got, ">") {
		t.Errorf("message must not contain HTML markup:\n%s", got)
	}
}

// TestFormatMessage_DoesNotLeakAlertKind: the spec requires the user-facing
// message to not distinguish between GENERAL_CROSSOVER and
// WATCHLIST_CROSSOVER.
func TestFormatMessage_DoesNotLeakAlertKind(t *testing.T) {
	got := FormatMessage(liveBTC())
	for _, leaked := range []string{"GENERAL", "WATCHLIST", "CROSSOVER"} {
		if strings.Contains(got, leaked) {
			t.Errorf("message must not contain %q (internal kind):\n%s", leaked, got)
		}
	}
}

func TestBinanceChartURL(t *testing.T) {
	got := BinanceChartURL("compusdt", "1h")
	want := "https://www.binance.com/vi/trade/COMP_USDT?type=spot&interval=1h"
	if got != want {
		t.Errorf("BinanceChartURL = %q, want %q", got, want)
	}
	if BinanceChartURL("BTC", "1h") != "" {
		t.Error("non-USDT symbols must not produce a chart URL")
	}
}

// TestFormatPrice_Grouping asserts the comma-separator behaviour.
func TestFormatPrice_Grouping(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{67432.10, "67,432.10"},
		{3245.00, "3,245.00"},
		{100, "100.0000"},
		{0.5, "0.5000"},
	}
	for _, c := range cases {
		got := formatPrice(c.in)
		if got != c.want {
			t.Errorf("formatPrice(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestFormatChange_Sign: positive gets "+", negative gets "-", zero gets "+".
func TestFormatChange_Sign(t *testing.T) {
	if got := formatChange(2.34); got != "+2.3%" {
		t.Errorf("formatChange(2.34) = %q, want +2.3%%", got)
	}
	if got := formatChange(-1.20); got != "-1.2%" {
		t.Errorf("formatChange(-1.20) = %q, want -1.2%%", got)
	}
	if got := formatChange(0); got != "+0.0%" {
		t.Errorf("formatChange(0) = %q, want +0.0%%", got)
	}
}

func TestFormatBotMessage(t *testing.T) {
	ev := &BotPositionEvent{
		Symbol: "btcusdt", Timeframe: "4h", Direction: "DOWN", Leverage: 3, Quantity: "0.004",
		Entry: "75887.8", Stop: "77405.6", TakeProfit: "72852.3",
	}
	got := FormatBotMessage(ev)
	for _, want := range []string{
		"🤖 BOT ĐÃ MỞ VỊ THẾ SHORT — KHUNG 4H",
		"Cặp: BTCUSDT (Perpetual, giả lập)",
		"Đòn bẩy: 3x",
		"Khối lượng: 0.004",
		"Giá vào: 75,887.80",
		"Cắt lỗ: 77,405.60",
		"Chốt lời: 72,852.30",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	ev.Reversed, ev.Direction = true, "UP"
	if got := FormatBotMessage(ev); !strings.HasPrefix(got, "🤖 BOT ĐÃ ĐẢO CHIỀU SANG VỊ THẾ LONG") {
		t.Errorf("reversal header: %q", strings.SplitN(got, "\n", 2)[0])
	}
}

func TestFormatBotMessage_Close(t *testing.T) {
	ev := &BotPositionEvent{
		Kind: BotKindClose, Symbol: "BTCUSDT", Timeframe: "4h", Direction: "UP", Leverage: 3,
		Entry: "75887.8", Exit: "78923.3", CloseKind: BotCloseTakeProfit, NetPnL: "11.92",
		Fees: "0.3", HeldSeconds: 3*3600 + 12*60,
	}
	got := FormatBotMessage(ev)
	for _, want := range []string{
		"🎯 CHỐT LỜI — BOT ĐÃ ĐÓNG LONG (KHUNG 4H)",
		"Giá vào: 75,887.80",
		"Giá ra: 78,923.30",
		"PnL ròng: +11.92 USDT (phí 0.30, chưa gồm funding)",
		"Thời gian giữ: 3 giờ 12 phút",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	ev.CloseKind, ev.Direction, ev.NetPnL, ev.HeldSeconds = BotCloseStopLoss, "DOWN", "-1234.5", 2*86400+5*3600
	got = FormatBotMessage(ev)
	for _, want := range []string{"🛑 CẮT LỖ — BOT ĐÃ ĐÓNG SHORT", "PnL ròng: -1,234.50 USDT", "Thời gian giữ: 2 ngày 5 giờ"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
