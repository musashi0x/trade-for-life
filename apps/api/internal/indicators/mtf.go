package indicators

import (
	"math"
	"sort"
)

// MtfSettings is the subset of user settings the confirmation rules read.
type MtfSettings struct {
	EnabledTimeframes    []Timeframe
	MinAlignedTimeframes int
	AnchorTimeframe      Timeframe
}

type directionGroup struct {
	timeframes []Timeframe
	hasForming bool
	freshest   int
}

// EffectiveAnchor resolves the timeframe the anchor rule actually compares against.
//
// A user can set the anchor above everything they have enabled — anchor 4h with only
// 5m/15m/1h on. Falling back to the longest enabled timeframe keeps the rule meaningful
// (still "the top of what you watch must agree") instead of making confirmation
// unreachable and the screener permanently silent.
//
// The second return is false when nothing is enabled at all.
func EffectiveAnchor(settings MtfSettings) (Timeframe, bool) {
	reachable := false
	for _, tf := range settings.EnabledTimeframes {
		if CompareTimeframes(tf, settings.AnchorTimeframe) >= 0 {
			reachable = true
			break
		}
	}
	if reachable {
		return settings.AnchorTimeframe, true
	}
	return LongestTimeframe(settings.EnabledTimeframes)
}

// EvaluateMtf decides whether a symbol's timeframes agree strongly enough to be worth
// notifying about, returning nil when they do not.
//
// Three conditions, each removing a different false positive:
//   - a count floor, so one timeframe alone is never a trend;
//   - at least one FORMING_* member, which makes confirmation an event rather than a
//     standing state — a pair aligned for three weeks must not keep re-announcing itself;
//   - an anchor member, because 5m and 15m align on the same one-hour impulse and counting
//     them as two independent agreements is exactly the noise this replaces.
func EvaluateMtf(analyses map[Timeframe]TimeframeAnalysis, settings MtfSettings) *MtfConfirmation {
	anchor, ok := EffectiveAnchor(settings)
	if !ok {
		return nil
	}

	// Groups are kept in first-seen order rather than in a map, so the tie-break below is
	// deterministic. Go map iteration is randomised, and the TypeScript implementation
	// relies on a stable sort over Map insertion order for the both-directions-qualify
	// case — without this the two implementations would disagree at random.
	var order []TrendDirection
	groups := map[TrendDirection]*directionGroup{}

	for _, timeframe := range settings.EnabledTimeframes {
		analysis, present := analyses[timeframe]
		if !present || analysis.InsufficientHistory {
			continue
		}

		direction := analysis.Alignment.Direction
		if direction == "" {
			continue
		}

		group, seen := groups[direction]
		if !seen {
			group = &directionGroup{freshest: math.MaxInt32}
			groups[direction] = group
			order = append(order, direction)
		}
		group.timeframes = append(group.timeframes, timeframe)
		group.hasForming = group.hasForming || IsForming(analysis.State)
		if analysis.Alignment.CandlesSinceAlignment < group.freshest {
			group.freshest = analysis.Alignment.CandlesSinceAlignment
		}
	}

	type qualifiedGroup struct {
		direction TrendDirection
		group     *directionGroup
	}
	var qualified []qualifiedGroup

	for _, direction := range order {
		group := groups[direction]
		if len(group.timeframes) < settings.MinAlignedTimeframes {
			continue
		}
		if !group.hasForming {
			continue
		}
		anchored := false
		for _, tf := range group.timeframes {
			if CompareTimeframes(tf, anchor) >= 0 {
				anchored = true
				break
			}
		}
		if !anchored {
			continue
		}
		qualified = append(qualified, qualifiedGroup{direction: direction, group: group})
	}

	if len(qualified) == 0 {
		return nil
	}

	// Both directions qualifying is possible with enough timeframes. Breadth wins, then
	// freshness. The sort is stable so a full tie falls back to first-seen order, matching
	// the TypeScript implementation.
	sort.SliceStable(qualified, func(a, b int) bool {
		ga, gb := qualified[a].group, qualified[b].group
		if len(ga.timeframes) != len(gb.timeframes) {
			return len(ga.timeframes) > len(gb.timeframes)
		}
		return ga.freshest < gb.freshest
	})

	winner := qualified[0]

	timeframes := make([]Timeframe, len(winner.group.timeframes))
	copy(timeframes, winner.group.timeframes)
	sort.SliceStable(timeframes, func(a, b int) bool {
		return CompareTimeframes(timeframes[a], timeframes[b]) < 0
	})

	return &MtfConfirmation{
		Direction:                     winner.direction,
		Timeframes:                    timeframes,
		FreshestCandlesSinceAlignment: winner.group.freshest,
	}
}

// MtfTransition classifies the change between two confirmations.
type MtfTransition string

const (
	TransitionEntered    MtfTransition = "entered"
	TransitionContinuing MtfTransition = "continuing"
	TransitionFlipped    MtfTransition = "flipped"
	TransitionLost       MtfTransition = "lost"
	TransitionNone       MtfTransition = "none"
)

// EvaluateTransition classifies the change between two confirmations.
//
// `entered` and `flipped` are the alerting transitions; `continuing` is what stops a
// confirmation from re-announcing itself on every candle close, even as its confirming
// timeframe set grows.
func EvaluateTransition(previous, current *MtfConfirmation) MtfTransition {
	if current == nil {
		if previous != nil {
			return TransitionLost
		}
		return TransitionNone
	}
	if previous == nil {
		return TransitionEntered
	}
	if previous.Direction == current.Direction {
		return TransitionContinuing
	}
	return TransitionFlipped
}

// IsAlertingTransition reports whether a transition should raise an alert.
func IsAlertingTransition(transition MtfTransition) bool {
	return transition == TransitionEntered || transition == TransitionFlipped
}

// ClampMinAlignedTimeframes clamps the setting to a value the enabled set can satisfy.
func ClampMinAlignedTimeframes(value, enabledCount int) int {
	upper := max(1, enabledCount)
	return min(max(value, 1), upper)
}
