package scanner

import (
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Settings is the subset of a user's scanner settings the pipeline reads.
type Settings struct {
	EmaPeriods           []int
	FormationWindow      int
	TouchThreshold       float64
	EnabledTimeframes    []indicators.Timeframe
	MinAlignedTimeframes int
	AnchorTimeframe      indicators.Timeframe
}

// TrendConfig projects the settings onto the classifier's input.
//
// alignmentLookback of zero means "walk the whole series".
func (s Settings) TrendConfig(alignmentLookback int) indicators.TrendConfig {
	return indicators.TrendConfig{
		EmaPeriods:        s.EmaPeriods,
		FormationWindow:   s.FormationWindow,
		TouchThreshold:    s.TouchThreshold,
		AlignmentLookback: alignmentLookback,
	}
}

// BudgetAlignmentLookback is how far back a cycle may walk when measuring alignment age
// under budget pressure.
//
// The classifier only needs FormationWindow+1 candles to tell a forming trend from an
// established one; everything beyond that is precision on a number the UI shows but does
// not act on. When a cycle runs long, that precision is the first thing to drop — the
// result is a saturated count rather than a wrong state.
func BudgetAlignmentLookback(settings Settings) int {
	return settings.FormationWindow + 1
}

// Analysis is one symbol's full evaluation across its enabled timeframes.
type Analysis struct {
	Analyses map[indicators.Timeframe]indicators.TimeframeAnalysis
	Mtf      *indicators.MtfConfirmation
}

// AnalyzeSymbol classifies a symbol on every enabled timeframe and evaluates its
// multi-timeframe confirmation.
//
// A timeframe with no candles is omitted entirely rather than recorded as insufficient
// history: "we have not fetched this yet" and "this pair is too new to classify" are
// different states, and collapsing them would let a symbol mid-fetch look permanently
// unclassifiable. A timeframe whose candles are present but too short is classified and
// carries InsufficientHistory, which the confirmation rules skip.
func AnalyzeSymbol(
	candlesByTimeframe map[indicators.Timeframe][]indicators.Candle,
	settings Settings,
	alignmentLookback int,
) (Analysis, error) {
	analyses := make(map[indicators.Timeframe]indicators.TimeframeAnalysis, len(settings.EnabledTimeframes))

	config := settings.TrendConfig(alignmentLookback)

	for _, timeframe := range settings.EnabledTimeframes {
		candles, ok := candlesByTimeframe[timeframe]
		if !ok || len(candles) == 0 {
			continue
		}

		analysis, err := indicators.ClassifyTrend(candles, timeframe, config)
		if err != nil {
			return Analysis{}, err
		}
		analyses[timeframe] = analysis
	}

	mtf := indicators.EvaluateMtf(analyses, indicators.MtfSettings{
		EnabledTimeframes:    settings.EnabledTimeframes,
		MinAlignedTimeframes: settings.MinAlignedTimeframes,
		AnchorTimeframe:      settings.AnchorTimeframe,
	})

	return Analysis{Analyses: analyses, Mtf: mtf}, nil
}
