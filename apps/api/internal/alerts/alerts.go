// Package alerts decides which alerts a symbol update raises.
//
// This is the server-side port of the browser's alert engine. The rules are unchanged and
// deliberately so: the two must agree about what fires, or a user moving between the
// signed-out and signed-in paths would see a different feed for the same market.
//
// Every rule is transition-based rather than state-based. A symbol that stays confirmed for
// ten candles, or whose EMAs sit inside the touch band for an hour, alerts once — not on
// every close. That distinction is the whole reason this engine exists.
package alerts

import (
	"fmt"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// Type is the kind of alert.
type Type string

const (
	MtfTrend Type = "MTF_TREND"
	EmaCross Type = "EMA_CROSS"
	EmaTouch Type = "EMA_TOUCH"
)

// TimeframeScope is the timeframe slot a dedupe key occupies.
//
// Multi-timeframe alerts are not scoped to one timeframe, so they take a single reserved
// slot per symbol rather than one per confirming timeframe — otherwise one confirmation
// would dedupe as several independent alerts.
const MultiTimeframeScope = "*"

// Settings is the subset of a user's settings the evaluator reads.
type Settings struct {
	EnabledTimeframes    []indicators.Timeframe
	CrossAlertTimeframes []indicators.Timeframe
	TouchThreshold       float64
	AlertsWatchlistOnly  bool
}

// Candidate is an alert the rules produced, before dedupe, persistence, or delivery.
type Candidate struct {
	Type   Type   `json:"type"`
	Symbol string `json:"symbol"`
	// Timeframe is empty for multi-timeframe alerts, which are not scoped to one.
	Timeframe  indicators.Timeframe      `json:"timeframe,omitempty"`
	Timeframes []indicators.Timeframe    `json:"timeframes"`
	Direction  indicators.TrendDirection `json:"direction"`
	// CandleOpenTime is the open time of the triggering candle, part of the dedupe key.
	CandleOpenTime int64   `json:"candleOpenTime"`
	EmaDistance    float64 `json:"emaDistance"`
	Price          float64 `json:"price"`
	// WithStructure is recorded on crossovers and never enforced.
	WithStructure *bool `json:"withStructure,omitempty"`
}

// Scope is the dedupe slot this candidate occupies.
func (c Candidate) Scope() string {
	if c.Timeframe == "" {
		return MultiTimeframeScope
	}
	return string(c.Timeframe)
}

// DedupeKey identifies one alert occurrence.
//
// Keyed on the candle rather than on wall-clock time: the same confirmation re-evaluated
// twice within one candle — by a sweep and then by a candle close on another timeframe — is
// one alert, and a genuinely new candle is a new one.
func (c Candidate) DedupeKey() string {
	return fmt.Sprintf("%s|%s|%s|%d", c.Symbol, c.Scope(), c.Type, c.CandleOpenTime)
}

// Context is one symbol's before-and-after, which is what the transition rules read.
type Context struct {
	Symbol string
	// Previous holds the analyses from the last evaluation. An empty map is a symbol the
	// worker has not seen yet — every transition rule reads as "no prior state", which is
	// why a restart seeds this before it is allowed to emit anything.
	Previous    map[indicators.Timeframe]indicators.TimeframeAnalysis
	Current     map[indicators.Timeframe]indicators.TimeframeAnalysis
	PreviousMtf *indicators.MtfConfirmation
	CurrentMtf  *indicators.MtfConfirmation
	IsWatched   bool
	Settings    Settings
}

// Evaluate returns the alerts one symbol update raises.
//
// The scope split is deliberate. The main screener only ever raises MTF_TREND, so a single
// timeframe forming a trend on its own is silent — that lone crossover is exactly the noise
// this engine exists to stop reporting. Watchlist symbols are hand-picked and few, so they
// additionally get crossover and convergence alerts as an early signal ahead of
// confirmation.
func Evaluate(ctx Context) []Candidate {
	var raised []Candidate

	raised = appendMtfTrend(ctx, raised)
	if ctx.IsWatched {
		raised = appendCrossovers(ctx, raised)
		raised = appendTouches(ctx, raised)
	}

	return raised
}

func appendMtfTrend(ctx Context, raised []Candidate) []Candidate {
	transition := indicators.EvaluateTransition(ctx.PreviousMtf, ctx.CurrentMtf)
	if !indicators.IsAlertingTransition(transition) || ctx.CurrentMtf == nil {
		return raised
	}
	if ctx.Settings.AlertsWatchlistOnly && !ctx.IsWatched {
		return raised
	}

	confirming := make([]indicators.TimeframeAnalysis, 0, len(ctx.CurrentMtf.Timeframes))
	for _, timeframe := range ctx.CurrentMtf.Timeframes {
		if analysis, ok := ctx.Current[timeframe]; ok {
			confirming = append(confirming, analysis)
		}
	}
	if len(confirming) == 0 {
		return raised
	}

	// The shortest confirming timeframe carries the most current price. The newest candle
	// among all of them is what the dedupe key uses, so one alert covers the whole set
	// rather than re-firing as each timeframe closes.
	freshest := confirming[0]
	candleOpenTime := confirming[0].LastCandleOpenTime
	for _, analysis := range confirming[1:] {
		if analysis.LastCandleOpenTime > candleOpenTime {
			candleOpenTime = analysis.LastCandleOpenTime
		}
	}

	return append(raised, Candidate{
		Type:           MtfTrend,
		Symbol:         ctx.Symbol,
		Timeframes:     ctx.CurrentMtf.Timeframes,
		Direction:      ctx.CurrentMtf.Direction,
		CandleOpenTime: candleOpenTime,
		EmaDistance:    freshest.EmaDistance,
		Price:          freshest.LastClose,
	})
}

func appendCrossovers(ctx Context, raised []Candidate) []Candidate {
	for _, timeframe := range ctx.Settings.EnabledTimeframes {
		if !containsTimeframe(ctx.Settings.CrossAlertTimeframes, timeframe) {
			continue
		}

		analysis, ok := ctx.Current[timeframe]
		if !ok || analysis.InsufficientHistory {
			continue
		}
		if !analysis.CrossedOnLastCandle || analysis.Cross == nil {
			continue
		}

		direction := analysis.Cross.Direction
		// Recorded, never enforced: a cross against the long ordering is the earliest
		// reversal signal the ribbon gives, and suppressing it would make this alert a
		// slower duplicate of MTF_TREND.
		withStructure := indicators.CrossAgreesWithStructure(analysis.EmaValues, direction)

		raised = append(raised, Candidate{
			Type:           EmaCross,
			Symbol:         ctx.Symbol,
			Timeframe:      timeframe,
			Timeframes:     []indicators.Timeframe{timeframe},
			Direction:      direction,
			CandleOpenTime: analysis.LastCandleOpenTime,
			EmaDistance:    analysis.EmaDistance,
			Price:          analysis.LastClose,
			WithStructure:  &withStructure,
		})
	}
	return raised
}

func appendTouches(ctx Context, raised []Candidate) []Candidate {
	for _, timeframe := range ctx.Settings.EnabledTimeframes {
		analysis, ok := ctx.Current[timeframe]
		if !ok || analysis.InsufficientHistory {
			continue
		}

		var previousDistance *float64
		if previous, ok := ctx.Previous[timeframe]; ok {
			distance := previous.EmaDistance
			previousDistance = &distance
		}

		touch := indicators.DetectTouch(previousDistance, analysis.EmaDistance, ctx.Settings.TouchThreshold)
		if !touch.Entered {
			continue
		}

		raised = append(raised, Candidate{
			Type:           EmaTouch,
			Symbol:         ctx.Symbol,
			Timeframe:      timeframe,
			Timeframes:     []indicators.Timeframe{timeframe},
			Direction:      touchDirection(analysis),
			CandleOpenTime: analysis.LastCandleOpenTime,
			EmaDistance:    analysis.EmaDistance,
			Price:          analysis.LastClose,
		})
	}
	return raised
}

// touchDirection reads the trigger against the signal line. A ribbon with fewer than two
// defined values cannot express a direction, and reporting one would be inventing it.
func touchDirection(analysis indicators.TimeframeAnalysis) indicators.TrendDirection {
	if len(analysis.EmaValues) < 2 || analysis.EmaValues[0] >= analysis.EmaValues[1] {
		return indicators.DirectionUp
	}
	return indicators.DirectionDown
}

func containsTimeframe(values []indicators.Timeframe, want indicators.Timeframe) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
