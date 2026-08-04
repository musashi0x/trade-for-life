package scanner_test

import (
	"testing"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
)

func analysis(tf indicators.Timeframe, state indicators.TrendState, since int) indicators.TimeframeAnalysis {
	direction := indicators.StateDirection(state)
	return indicators.TimeframeAnalysis{
		Timeframe: tf,
		State:     state,
		EmaValues: []float64{5, 4, 3, 2, 1},
		Alignment: indicators.RibbonAlignment{
			Direction:             direction,
			CandlesSinceAlignment: since,
		},
		EmaDistance: 0.01,
		LastClose:   100,
	}
}

func byTimeframe(entries ...indicators.TimeframeAnalysis) map[indicators.Timeframe]indicators.TimeframeAnalysis {
	out := make(map[indicators.Timeframe]indicators.TimeframeAnalysis, len(entries))
	for _, a := range entries {
		out[a.Timeframe] = a
	}
	return out
}

var info = scanner.SymbolInfo{
	Symbol: "BTCUSDT", BaseAsset: "BTC", QuoteAsset: "USDT",
	QuoteVolume24h: 1_000_000, LastPrice: 63_000, PriceChangePercent24h: 1.5,
}

func TestFormingTimeframesAreFreshestFirst(t *testing.T) {
	result := scanner.BuildScanResult(info, byTimeframe(
		analysis(indicators.TF5m, indicators.FormingUp, 4),
		analysis(indicators.TF1h, indicators.FormingUp, 1),
		analysis(indicators.TF4h, indicators.FormingUp, 9),
	), 1_000, nil)

	want := []indicators.Timeframe{indicators.TF1h, indicators.TF5m, indicators.TF4h}
	assertTimeframes(t, result.FormingTimeframes, want)

	if result.FreshestCandlesSinceAlignment == nil || *result.FreshestCandlesSinceAlignment != 1 {
		t.Errorf("FreshestCandlesSinceAlignment = %v, want 1", result.FreshestCandlesSinceAlignment)
	}
}

// Equal freshness resolves to the longer timeframe, which carries more weight for a
// trader. Without an explicit tie-break this would follow Go's randomised map order and
// the row would reshuffle between identical scans.
func TestEqualFreshnessPrefersTheLongerTimeframe(t *testing.T) {
	analyses := byTimeframe(
		analysis(indicators.TF5m, indicators.FormingUp, 2),
		analysis(indicators.TF15m, indicators.FormingUp, 2),
		analysis(indicators.TF1d, indicators.FormingUp, 2),
	)
	want := []indicators.Timeframe{indicators.TF1d, indicators.TF15m, indicators.TF5m}

	// Repeated so a randomised map iteration cannot pass by luck.
	for i := 0; i < 50; i++ {
		assertTimeframes(t, scanner.BuildScanResult(info, analyses, 1_000, nil).FormingTimeframes, want)
	}
}

func TestNonFormingStatesAreExcluded(t *testing.T) {
	result := scanner.BuildScanResult(info, byTimeframe(
		analysis(indicators.TF5m, indicators.EstablishedUp, 40),
		analysis(indicators.TF1h, indicators.Neutral, 0),
		analysis(indicators.TF4h, indicators.FormingDown, 3),
	), 1_000, nil)

	assertTimeframes(t, result.FormingTimeframes, []indicators.Timeframe{indicators.TF4h})
}

func TestNothingFormingLeavesFreshestNil(t *testing.T) {
	result := scanner.BuildScanResult(info, byTimeframe(
		analysis(indicators.TF1h, indicators.EstablishedUp, 40),
	), 1_000, nil)

	if len(result.FormingTimeframes) != 0 {
		t.Errorf("FormingTimeframes = %v, want empty", result.FormingTimeframes)
	}
	if result.FreshestCandlesSinceAlignment != nil {
		t.Errorf("FreshestCandlesSinceAlignment = %d, want nil", *result.FreshestCandlesSinceAlignment)
	}
	if scanner.HasFormingTimeframe(result) {
		t.Error("HasFormingTimeframe = true, want false")
	}
}

func TestIsAllInsufficientHistory(t *testing.T) {
	insufficient := analysis(indicators.TF1h, indicators.Neutral, 0)
	insufficient.InsufficientHistory = true
	other := analysis(indicators.TF4h, indicators.Neutral, 0)
	other.InsufficientHistory = true

	if !scanner.IsAllInsufficientHistory(byTimeframe(insufficient, other)) {
		t.Error("all-insufficient map reported as classifiable")
	}

	mixed := analysis(indicators.TF4h, indicators.FormingUp, 2)
	if scanner.IsAllInsufficientHistory(byTimeframe(insufficient, mixed)) {
		t.Error("mixed map reported as all-insufficient")
	}

	// An empty map has nothing to judge, and reporting it as all-insufficient would let a
	// symbol that has simply not been fetched yet look permanently unclassifiable.
	if scanner.IsAllInsufficientHistory(map[indicators.Timeframe]indicators.TimeframeAnalysis{}) {
		t.Error("empty map reported as all-insufficient")
	}
}

func rowWith(symbol string, volume, change float64, freshest *int, mtf *indicators.MtfConfirmation) scanner.ScanResult {
	analyses := byTimeframe(analysis(indicators.TF1h, indicators.FormingUp, 3))
	result := scanner.BuildScanResult(scanner.SymbolInfo{
		Symbol: symbol, BaseAsset: symbol, QuoteAsset: "USDT",
		QuoteVolume24h: volume, PriceChangePercent24h: change,
	}, analyses, 1_000, mtf)
	result.FreshestCandlesSinceAlignment = freshest
	return result
}

func ptr(v int) *int { return &v }

func TestSortByRecencyPutsNothingFormingLast(t *testing.T) {
	rows := []scanner.ScanResult{
		rowWith("C", 10, 0, nil, nil),
		rowWith("A", 10, 0, ptr(5), nil),
		rowWith("B", 10, 0, ptr(1), nil),
	}

	sorted := scanner.SortResults(rows, scanner.SortByRecency)
	assertOrder(t, sorted, []string{"B", "A", "C"})
}

func TestSortByRecencyBreaksTiesOnVolume(t *testing.T) {
	rows := []scanner.ScanResult{
		rowWith("LOW", 1, 0, ptr(2), nil),
		rowWith("HIGH", 999, 0, ptr(2), nil),
	}

	assertOrder(t, scanner.SortResults(rows, scanner.SortByRecency), []string{"HIGH", "LOW"})
}

func TestSortDoesNotMutateInput(t *testing.T) {
	rows := []scanner.ScanResult{rowWith("B", 1, 0, ptr(9), nil), rowWith("A", 1, 0, ptr(1), nil)}
	scanner.SortResults(rows, scanner.SortByRecency)

	if rows[0].Symbol != "B" {
		t.Errorf("input was reordered: %s", rows[0].Symbol)
	}
}

func TestFilterBySearchIsCaseInsensitive(t *testing.T) {
	rows := []scanner.ScanResult{rowWith("BTCUSDT", 1, 0, ptr(1), nil), rowWith("ETHUSDT", 1, 0, ptr(1), nil)}

	got := scanner.FilterResults(rows, scanner.ResultFilter{Search: " btc "})
	assertOrder(t, got, []string{"BTCUSDT"})
}

func TestFilterByMtfOnly(t *testing.T) {
	confirmed := &indicators.MtfConfirmation{
		Direction:  indicators.DirectionUp,
		Timeframes: []indicators.Timeframe{indicators.TF1h, indicators.TF4h},
	}
	rows := []scanner.ScanResult{rowWith("WITH", 1, 0, ptr(1), confirmed), rowWith("WITHOUT", 1, 0, ptr(1), nil)}

	assertOrder(t, scanner.FilterResults(rows, scanner.ResultFilter{MtfOnly: true}), []string{"WITH"})
}

func TestFilterByTimeframeAndDirection(t *testing.T) {
	up := scanner.BuildScanResult(
		scanner.SymbolInfo{Symbol: "UP", QuoteAsset: "USDT"},
		byTimeframe(analysis(indicators.TF1h, indicators.FormingUp, 2)), 1_000, nil)
	down := scanner.BuildScanResult(
		scanner.SymbolInfo{Symbol: "DOWN", QuoteAsset: "USDT"},
		byTimeframe(analysis(indicators.TF1h, indicators.FormingDown, 2)), 1_000, nil)
	other := scanner.BuildScanResult(
		scanner.SymbolInfo{Symbol: "OTHERTF", QuoteAsset: "USDT"},
		byTimeframe(analysis(indicators.TF4h, indicators.FormingUp, 2)), 1_000, nil)

	rows := []scanner.ScanResult{up, down, other}

	assertOrder(t, scanner.FilterResults(rows, scanner.ResultFilter{Direction: indicators.DirectionUp}),
		[]string{"UP", "OTHERTF"})
	assertOrder(t, scanner.FilterResults(rows, scanner.ResultFilter{Timeframe: indicators.TF1h}),
		[]string{"UP", "DOWN"})
	assertOrder(t, scanner.FilterResults(rows, scanner.ResultFilter{
		Timeframe: indicators.TF1h, Direction: indicators.DirectionUp,
	}), []string{"UP"})
}

// The filter narrows a slice that is shared with the caller's row, so an in-place filter
// would corrupt FormingTimeframes on the original result.
func TestFilterDoesNotMutateTheRowsItInspects(t *testing.T) {
	row := scanner.BuildScanResult(
		scanner.SymbolInfo{Symbol: "MULTI", QuoteAsset: "USDT"},
		byTimeframe(
			analysis(indicators.TF1h, indicators.FormingUp, 2),
			analysis(indicators.TF4h, indicators.FormingUp, 3),
		), 1_000, nil)
	rows := []scanner.ScanResult{row}

	scanner.FilterResults(rows, scanner.ResultFilter{Timeframe: indicators.TF1h})

	if len(rows[0].FormingTimeframes) != 2 {
		t.Fatalf("FormingTimeframes was mutated by filtering: %v", rows[0].FormingTimeframes)
	}
}

func assertTimeframes(t *testing.T, got, want []indicators.Timeframe) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("timeframes = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("timeframes = %v, want %v", got, want)
		}
	}
}

func assertOrder(t *testing.T, got []scanner.ScanResult, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %v", len(got), want)
	}
	for i := range want {
		if got[i].Symbol != want[i] {
			symbols := make([]string, len(got))
			for j, r := range got {
				symbols[j] = r.Symbol
			}
			t.Fatalf("order = %v, want %v", symbols, want)
		}
	}
}
