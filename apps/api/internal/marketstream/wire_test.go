package marketstream_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/marketstream"
)

func TestFocusDegraded(t *testing.T) {
	now := time.UnixMilli(1_700_000_100_000)
	tests := []struct {
		name string
		last string // "" leaves the key unset
		want bool
	}{
		{"fresh heartbeat", strconv.FormatInt(now.Add(-2*time.Second).UnixMilli(), 10), false},
		{"stale heartbeat", strconv.FormatInt(now.Add(-time.Minute).UnixMilli(), 10), true},
		{"never written", "", true},
		{"unreadable", "soon", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, mr := testRedis(t)
			if tt.last != "" {
				_ = mr.Set(marketstream.LastKey, tt.last)
			}
			if got := marketstream.FocusDegraded(context.Background(), client, now, marketstream.StaleAfter); got != tt.want {
				t.Errorf("FocusDegraded = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestChannelNamesRoundTrip(t *testing.T) {
	if got := marketstream.Channel("BTCUSDT"); got != "tfl.md.BTCUSDT" {
		t.Errorf("Channel = %q", got)
	}
	if symbol, ok := marketstream.SymbolFromChannel("tfl.md.BTCUSDT"); !ok || symbol != "BTCUSDT" {
		t.Errorf("SymbolFromChannel = %q, %v", symbol, ok)
	}
	for _, bad := range []string{"tfl.md.", "tfl.alerts.cross", ""} {
		if _, ok := marketstream.SymbolFromChannel(bad); ok {
			t.Errorf("SymbolFromChannel(%q) accepted a foreign channel", bad)
		}
	}
	if got := marketstream.KlineKey("ETHUSDT", "1h"); got != "tfl:md:kline:ETHUSDT:1h" {
		t.Errorf("KlineKey = %q", got)
	}
}
