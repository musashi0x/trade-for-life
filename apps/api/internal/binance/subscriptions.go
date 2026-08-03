package binance

import (
	"sort"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// SubscriptionSources are the two independent reasons a symbol needs a live stream.
type SubscriptionSources struct {
	// ScanSymbols is the shared scan universe. Every account benefits from these, so they
	// are subscribed on the system-wide enabled timeframes.
	ScanSymbols []string
	// ScanTimeframes are the timeframes the scan loop evaluates.
	ScanTimeframes []indicators.Timeframe

	// Watchlists maps an account to the symbols it watches. Watched symbols get live
	// updates on that account's enabled timeframes, which may exceed the scan set's.
	Watchlists []AccountWatchlist
}

// AccountWatchlist is one account's watched symbols and the timeframes it has enabled.
type AccountWatchlist struct {
	ClerkUserID       string
	Symbols           []string
	EnabledTimeframes []indicators.Timeframe
}

// DesiredSubscriptions computes the union of everything that needs a live stream.
//
// The union is the point: a symbol is subscribed once no matter how many accounts watch it,
// and stays subscribed while any account still does. Deriving the set from scratch on every
// reconciliation, rather than incrementally adding and removing, is what keeps an account
// deleting a watchlist entry from unsubscribing a symbol the scan set still needs.
func DesiredSubscriptions(sources SubscriptionSources) []Subscription {
	seen := make(map[Subscription]struct{})

	add := func(symbol string, timeframes []indicators.Timeframe) {
		if symbol == "" {
			return
		}
		for _, timeframe := range timeframes {
			if !indicators.IsTimeframe(string(timeframe)) {
				continue
			}
			seen[Subscription{Symbol: symbol, Timeframe: timeframe}] = struct{}{}
		}
	}

	for _, symbol := range sources.ScanSymbols {
		add(symbol, sources.ScanTimeframes)
	}
	for _, watchlist := range sources.Watchlists {
		for _, symbol := range watchlist.Symbols {
			add(symbol, watchlist.EnabledTimeframes)
		}
	}

	out := make([]Subscription, 0, len(seen))
	for sub := range seen {
		out = append(out, sub)
	}

	// Sorted so a reconciliation is deterministic and its control frames are assertable.
	sort.Slice(out, func(a, b int) bool {
		if out[a].Symbol != out[b].Symbol {
			return out[a].Symbol < out[b].Symbol
		}
		return timeframeRank(out[a].Timeframe) < timeframeRank(out[b].Timeframe)
	})
	return out
}

// timeframeRank orders timeframes shortest-first, matching the canonical ordering.
func timeframeRank(timeframe indicators.Timeframe) int {
	for i, tf := range indicators.TimeframeOrder {
		if tf == timeframe {
			return i
		}
	}
	return len(indicators.TimeframeOrder)
}
