package binance_test

import (
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

func subs(pairs ...string) []string { return pairs }

func names(list []binance.Subscription) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.String()
	}
	return out
}

func assertSubscriptions(t *testing.T, got []binance.Subscription, want []string) {
	t.Helper()
	gotNames := names(got)
	if len(gotNames) != len(want) {
		t.Fatalf("subscriptions = %v, want %v", gotNames, want)
	}
	for i := range want {
		if gotNames[i] != want[i] {
			t.Fatalf("subscriptions = %v, want %v", gotNames, want)
		}
	}
}

// A symbol wanted by both the scan set and a watchlist must be subscribed once.
func TestScanSetAndWatchlistsAreUnioned(t *testing.T) {
	got := binance.DesiredSubscriptions(binance.SubscriptionSources{
		ScanSymbols:    subs("BTCUSDT"),
		ScanTimeframes: []indicators.Timeframe{indicators.TF1h},
		Watchlists: []binance.AccountWatchlist{
			{
				ClerkUserID:       "user_a",
				Symbols:           subs("BTCUSDT"),
				EnabledTimeframes: []indicators.Timeframe{indicators.TF1h},
			},
		},
	})

	assertSubscriptions(t, got, []string{"BTCUSDT@1h"})
}

// Two accounts watching the same symbol produce one subscription, not two.
func TestOverlappingWatchlistsDeduplicate(t *testing.T) {
	got := binance.DesiredSubscriptions(binance.SubscriptionSources{
		Watchlists: []binance.AccountWatchlist{
			{ClerkUserID: "a", Symbols: subs("ETHUSDT"), EnabledTimeframes: []indicators.Timeframe{indicators.TF4h}},
			{ClerkUserID: "b", Symbols: subs("ETHUSDT"), EnabledTimeframes: []indicators.Timeframe{indicators.TF4h}},
			{ClerkUserID: "c", Symbols: subs("ETHUSDT"), EnabledTimeframes: []indicators.Timeframe{indicators.TF4h}},
		},
	})

	assertSubscriptions(t, got, []string{"ETHUSDT@4h"})
}

// A watchlist may enable timeframes the scan set does not evaluate, and those still need a
// live stream for that account's alerts.
func TestWatchlistTimeframesBeyondTheScanSetAreIncluded(t *testing.T) {
	got := binance.DesiredSubscriptions(binance.SubscriptionSources{
		ScanSymbols:    subs("BTCUSDT"),
		ScanTimeframes: []indicators.Timeframe{indicators.TF1h},
		Watchlists: []binance.AccountWatchlist{
			{
				ClerkUserID:       "a",
				Symbols:           subs("BTCUSDT"),
				EnabledTimeframes: []indicators.Timeframe{indicators.TF5m, indicators.TF1d},
			},
		},
	})

	assertSubscriptions(t, got, []string{"BTCUSDT@5m", "BTCUSDT@1h", "BTCUSDT@1d"})
}

// The set is derived from scratch each time. Removing one account's watchlist entry must
// not unsubscribe a symbol the scan set still needs — the failure mode an incremental
// add/remove implementation walks straight into.
func TestRemovingOneWatchlistKeepsScanSetCoverage(t *testing.T) {
	sources := binance.SubscriptionSources{
		ScanSymbols:    subs("BTCUSDT"),
		ScanTimeframes: []indicators.Timeframe{indicators.TF1h},
		Watchlists: []binance.AccountWatchlist{
			{ClerkUserID: "a", Symbols: subs("BTCUSDT"), EnabledTimeframes: []indicators.Timeframe{indicators.TF1h}},
		},
	}
	assertSubscriptions(t, binance.DesiredSubscriptions(sources), []string{"BTCUSDT@1h"})

	sources.Watchlists = nil
	assertSubscriptions(t, binance.DesiredSubscriptions(sources), []string{"BTCUSDT@1h"})
}

// A symbol only one account watched drops out once that account stops watching it.
func TestWatchOnlySymbolIsDroppedWhenNoAccountWatchesIt(t *testing.T) {
	sources := binance.SubscriptionSources{
		ScanSymbols:    subs("BTCUSDT"),
		ScanTimeframes: []indicators.Timeframe{indicators.TF1h},
		Watchlists: []binance.AccountWatchlist{
			{ClerkUserID: "a", Symbols: subs("DOGEUSDT"), EnabledTimeframes: []indicators.Timeframe{indicators.TF1h}},
		},
	}
	assertSubscriptions(t, binance.DesiredSubscriptions(sources), []string{"BTCUSDT@1h", "DOGEUSDT@1h"})

	sources.Watchlists = nil
	assertSubscriptions(t, binance.DesiredSubscriptions(sources), []string{"BTCUSDT@1h"})
}

func TestUnsupportedTimeframesAndEmptySymbolsAreSkipped(t *testing.T) {
	got := binance.DesiredSubscriptions(binance.SubscriptionSources{
		ScanSymbols:    subs("BTCUSDT", ""),
		ScanTimeframes: []indicators.Timeframe{indicators.TF1h, indicators.Timeframe("3m")},
	})

	assertSubscriptions(t, got, []string{"BTCUSDT@1h"})
}

// Ordering must be deterministic, or the diff between two reconciliations is unreadable.
func TestOrderingIsDeterministic(t *testing.T) {
	sources := binance.SubscriptionSources{
		ScanSymbols:    subs("ETHUSDT", "BTCUSDT"),
		ScanTimeframes: []indicators.Timeframe{indicators.TF1d, indicators.TF5m, indicators.TF1h},
	}

	want := []string{
		"BTCUSDT@5m", "BTCUSDT@1h", "BTCUSDT@1d",
		"ETHUSDT@5m", "ETHUSDT@1h", "ETHUSDT@1d",
	}
	for i := 0; i < 50; i++ {
		assertSubscriptions(t, binance.DesiredSubscriptions(sources), want)
	}
}

func TestEmptySourcesProduceNoSubscriptions(t *testing.T) {
	if got := binance.DesiredSubscriptions(binance.SubscriptionSources{}); len(got) != 0 {
		t.Errorf("subscriptions = %v, want none", names(got))
	}
}
