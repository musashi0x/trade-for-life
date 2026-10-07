package marketstream_test

import (
	"context"
	"strconv"
	"strings"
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

// SpotKeys must stay byte-for-byte what the stream shipped with, and FuturesKeys must share
// none of it.
func TestKeysNamespaces(t *testing.T) {
	tests := []struct {
		name string
		keys marketstream.Keys
		want []string
	}{
		{"spot", marketstream.SpotKeys, []string{
			"tfl:md:interest", "tfl:md:last", "tfl.md.BTCUSDT", "tfl:md:depth:BTCUSDT",
			"tfl:md:trades:BTCUSDT", "tfl:md:kline:BTCUSDT:1h", "tfl:t24", "market_stream",
		}},
		{"futures", marketstream.FuturesKeys, []string{
			"tfl:fmd:interest", "tfl:fmd:last", "tfl.fmd.BTCUSDT", "tfl:fmd:depth:BTCUSDT",
			"tfl:fmd:trades:BTCUSDT", "tfl:fmd:kline:BTCUSDT:1h", "tfl:ft24", "futures_market_stream",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := tt.keys
			got := []string{
				k.InterestKey, k.LastKey, k.Channel("BTCUSDT"), k.DepthKey("BTCUSDT"),
				k.TradesKey("BTCUSDT"), k.KlineKey("BTCUSDT", "1h"), k.TickerHashKey, k.DegradationName,
			}
			if strings.Join(got, " ") != strings.Join(tt.want, " ") {
				t.Errorf("keys = %v, want %v", got, tt.want)
			}
			if symbol, ok := k.SymbolFromChannel(k.Channel("ETHUSDT")); !ok || symbol != "ETHUSDT" {
				t.Errorf("SymbolFromChannel = %q, %v", symbol, ok)
			}
		})
	}

	// The package-level helpers are the spot namespace.
	if marketstream.Channel("X") != marketstream.SpotKeys.Channel("X") ||
		marketstream.InterestKey != marketstream.SpotKeys.InterestKey ||
		marketstream.LastKey != marketstream.SpotKeys.LastKey ||
		marketstream.DegradationName != marketstream.SpotKeys.DegradationName {
		t.Error("package-level spot helpers drifted from SpotKeys")
	}
	// Neither market accepts the other's channels.
	if _, ok := marketstream.FuturesKeys.SymbolFromChannel("tfl.md.BTCUSDT"); ok {
		t.Error("futures accepted a spot channel")
	}
	if _, ok := marketstream.SpotKeys.SymbolFromChannel("tfl.fmd.BTCUSDT"); ok {
		t.Error("spot accepted a futures channel")
	}
}
