// Package scanner assembles screener rows from per-timeframe analyses.
//
// This is the pure half of the scan pipeline: given a symbol's candles, produce its
// analyses, confirmation, and screener row. The orchestration around it — fetching,
// caching, scheduling, and the rate budget — lives in the worker, because the Go service
// drives ingestion from a WebSocket and a shared Redis budget rather than from the browser
// timers the TypeScript ScanEngine is built on.
package scanner

import (
	"sort"
	"strings"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// SymbolInfo is a tradable pair that survived the universe filters.
type SymbolInfo struct {
	Symbol     string `json:"symbol"`
	BaseAsset  string `json:"baseAsset"`
	QuoteAsset string `json:"quoteAsset"`
	// QuoteVolume24h is in USDT, used for the volume floor and for sorting.
	QuoteVolume24h        float64 `json:"quoteVolume24h"`
	LastPrice             float64 `json:"lastPrice"`
	PriceChangePercent24h float64 `json:"priceChangePercent24h"`
}

// ScanResult is one row of the screener.
type ScanResult struct {
	Symbol                string  `json:"symbol"`
	BaseAsset             string  `json:"baseAsset"`
	QuoteAsset            string  `json:"quoteAsset"`
	LastPrice             float64 `json:"lastPrice"`
	PriceChangePercent24h float64 `json:"priceChangePercent24h"`
	QuoteVolume24h        float64 `json:"quoteVolume24h"`
	// Analyses is keyed by timeframe; only enabled timeframes are present.
	Analyses map[indicators.Timeframe]indicators.TimeframeAnalysis `json:"analyses"`
	// FormingTimeframes are the timeframes currently in a FORMING_* state, freshest
	// alignment first.
	FormingTimeframes []indicators.Timeframe `json:"formingTimeframes"`
	// FreshestCandlesSinceAlignment is the alignment age of the freshest forming
	// timeframe, and the default sort key. Nil when nothing is forming.
	FreshestCandlesSinceAlignment *int `json:"freshestCandlesSinceAlignment"`
	// Mtf is non-nil only while the symbol satisfies multi-timeframe confirmation.
	Mtf       *indicators.MtfConfirmation `json:"mtf"`
	UpdatedAt int64                       `json:"updatedAt"`
}

// BuildScanResult assembles a screener row.
//
// FormingTimeframes is ordered freshest-alignment-first so a caller can badge the most
// recent formation without re-sorting.
func BuildScanResult(
	info SymbolInfo,
	analyses map[indicators.Timeframe]indicators.TimeframeAnalysis,
	updatedAt int64,
	mtf *indicators.MtfConfirmation,
) ScanResult {
	forming := make([]indicators.TimeframeAnalysis, 0, len(analyses))
	// Iterating the canonical timeframe order rather than the map keeps the pre-sort
	// sequence deterministic; Go map iteration is randomised and the sort below has ties.
	for _, tf := range indicators.TimeframeOrder {
		analysis, ok := analyses[tf]
		if ok && indicators.IsForming(analysis.State) {
			forming = append(forming, analysis)
		}
	}

	sort.SliceStable(forming, func(a, b int) bool {
		aSince := forming[a].Alignment.CandlesSinceAlignment
		bSince := forming[b].Alignment.CandlesSinceAlignment
		if aSince != bSince {
			return aSince < bSince
		}
		// Tie-break on the longer timeframe, which carries more weight for a trader.
		return forming[a].Timeframe.DurationMs() > forming[b].Timeframe.DurationMs()
	})

	timeframes := make([]indicators.Timeframe, len(forming))
	for i, analysis := range forming {
		timeframes[i] = analysis.Timeframe
	}

	var freshest *int
	if len(forming) > 0 {
		value := forming[0].Alignment.CandlesSinceAlignment
		freshest = &value
	}

	return ScanResult{
		Symbol:                        info.Symbol,
		BaseAsset:                     info.BaseAsset,
		QuoteAsset:                    info.QuoteAsset,
		LastPrice:                     info.LastPrice,
		PriceChangePercent24h:         info.PriceChangePercent24h,
		QuoteVolume24h:                info.QuoteVolume24h,
		Analyses:                      analyses,
		FormingTimeframes:             timeframes,
		FreshestCandlesSinceAlignment: freshest,
		Mtf:                           mtf,
		UpdatedAt:                     updatedAt,
	}
}

// HasFormingTimeframe reports whether the row has anything forming.
func HasFormingTimeframe(result ScanResult) bool {
	return len(result.FormingTimeframes) > 0
}

// IsAllInsufficientHistory reports whether every enabled timeframe lacked the history to
// be classified. An empty map is not "all insufficient" — there is nothing to judge.
func IsAllInsufficientHistory(analyses map[indicators.Timeframe]indicators.TimeframeAnalysis) bool {
	if len(analyses) == 0 {
		return false
	}
	for _, analysis := range analyses {
		if !analysis.InsufficientHistory {
			return false
		}
	}
	return true
}

// SortKey selects the screener ordering.
type SortKey string

const (
	SortByRecency SortKey = "recency"
	SortByVolume  SortKey = "volume"
	SortByChange  SortKey = "change"
)

// ResultFilter narrows the screener.
type ResultFilter struct {
	// Timeframe, when set, keeps only rows forming on that timeframe.
	Timeframe indicators.Timeframe
	// Direction, when set, keeps only rows forming in that direction.
	Direction indicators.TrendDirection
	// MtfOnly keeps only symbols holding a multi-timeframe confirmation.
	MtfOnly bool
	Search  string
}

// FilterResults applies the filter, returning a new slice.
func FilterResults(results []ScanResult, filter ResultFilter) []ScanResult {
	search := strings.ToUpper(strings.TrimSpace(filter.Search))

	out := make([]ScanResult, 0, len(results))
	for _, result := range results {
		if search != "" && !strings.Contains(result.Symbol, search) {
			continue
		}
		if filter.MtfOnly && result.Mtf == nil {
			continue
		}

		candidates := result.FormingTimeframes

		if filter.Timeframe != "" {
			kept := candidates[:0:0]
			for _, tf := range candidates {
				if tf == filter.Timeframe {
					kept = append(kept, tf)
				}
			}
			candidates = kept
		}

		if filter.Direction != "" {
			wanted := indicators.FormingDown
			if filter.Direction == indicators.DirectionUp {
				wanted = indicators.FormingUp
			}
			kept := candidates[:0:0]
			for _, tf := range candidates {
				if analysis, ok := result.Analyses[tf]; ok && analysis.State == wanted {
					kept = append(kept, tf)
				}
			}
			candidates = kept
		}

		if len(candidates) == 0 {
			continue
		}
		out = append(out, result)
	}
	return out
}

// maxSafeInteger mirrors the JavaScript sentinel the TypeScript implementation uses for a
// row with nothing forming, so both sort identically.
const maxSafeInteger = 9007199254740991

// SortResults returns a sorted copy.
func SortResults(results []ScanResult, key SortKey) []ScanResult {
	sorted := make([]ScanResult, len(results))
	copy(sorted, results)

	switch key {
	case SortByVolume:
		sort.SliceStable(sorted, func(a, b int) bool {
			return sorted[a].QuoteVolume24h > sorted[b].QuoteVolume24h
		})
	case SortByChange:
		sort.SliceStable(sorted, func(a, b int) bool {
			return sorted[a].PriceChangePercent24h > sorted[b].PriceChangePercent24h
		})
	default:
		sort.SliceStable(sorted, func(a, b int) bool {
			aSince, bSince := maxSafeInteger, maxSafeInteger
			if sorted[a].FreshestCandlesSinceAlignment != nil {
				aSince = *sorted[a].FreshestCandlesSinceAlignment
			}
			if sorted[b].FreshestCandlesSinceAlignment != nil {
				bSince = *sorted[b].FreshestCandlesSinceAlignment
			}
			if aSince != bSince {
				return aSince < bSince
			}
			// Equal freshness: the more liquid pair is the more actionable one.
			return sorted[a].QuoteVolume24h > sorted[b].QuoteVolume24h
		})
	}

	return sorted
}
