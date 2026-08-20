package telegram

import (
	"strings"
	"testing"
)

// TestFormatMessage_UpCross: the rendered text matches the spec's example
// shape — every required line is present, direction is "TĂNG", and the
// marker line is exact.
func TestFormatMessage_UpCross(t *testing.T) {
	got := FormatMessage("BTCUSDT", 67432.10, 2.34, "UP", "4h")
	for _, want := range []string{
		"🔔 CẢNH BÁO EMA 7×25 — KHUNG 4H",
		"Cặp: BTCUSDT",
		"Giá (nến xác nhận): 67,432.10",
		"24h: +2.3%", // rounded to one decimal by formatChange
		"Xu hướng: TĂNG",
		"Đã có nến xác nhận ở khung 4H",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing line %q in:\n%s", want, got)
		}
	}
}

func TestFormatMessage_DownCross(t *testing.T) {
	got := FormatMessage("ETHUSDT", 3245.00, -1.20, "DOWN", "1h")
	for _, want := range []string{
		"Cặp: ETHUSDT",
		"24h: -1.2%",
		"Xu hướng: GIẢM",
		"Đã có nến xác nhận ở khung 1H",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing line %q in:\n%s", want, got)
		}
	}
}

// TestFormatMessage_NoMarkdown asserts the contract that the message is
// plain text: no MarkdownV2 special characters are escaped and no HTML
// is present.
func TestFormatMessage_NoMarkdown(t *testing.T) {
	got := FormatMessage("BTCUSDT", 67432.10, 2.34, "UP", "4h")
	for _, banned := range []string{"*", "_", "[", "]", "`"} {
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
	got := FormatMessage("BTCUSDT", 67432.10, 2.34, "UP", "4h")
	for _, leaked := range []string{"GENERAL", "WATCHLIST", "CROSSOVER"} {
		if strings.Contains(got, leaked) {
			t.Errorf("message must not contain %q (internal kind):\n%s", leaked, got)
		}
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
