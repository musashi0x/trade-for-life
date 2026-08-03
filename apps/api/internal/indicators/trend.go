package indicators

import (
	"fmt"
	"math"
)

// TrendConfig is the classifier's tunable input.
type TrendConfig struct {
	// EmaPeriods must ascend strictly. Index 0 is the trigger line, index 1 the signal.
	EmaPeriods []int
	// FormationWindow is how many closed candles old an alignment may be and still count
	// as forming.
	FormationWindow int
	TouchThreshold  float64
	// AlignmentLookback bounds how far back the alignment search walks. Zero means the
	// whole series; the scan engine lowers it when a cycle is over budget, at the cost of
	// saturating the count.
	AlignmentLookback int
}

// EmaPeriodsValidation is the outcome of checking a candidate period set.
type EmaPeriodsValidation struct {
	OK      bool
	Message string
}

// ValidateEmaPeriods checks a candidate period set before it reaches the classifier.
//
// It returns rather than fails hard: the settings panel needs to show the problem inline
// and keep the last valid set running.
func ValidateEmaPeriods(periods []int) EmaPeriodsValidation {
	if len(periods) < 2 {
		return EmaPeriodsValidation{Message: "At least two EMA periods are required."}
	}

	for _, period := range periods {
		if period < 1 {
			return EmaPeriodsValidation{
				Message: fmt.Sprintf("EMA periods must be positive integers; got %d.", period),
			}
		}
	}

	for i := 1; i < len(periods); i++ {
		if periods[i-1] >= periods[i] {
			return EmaPeriodsValidation{
				Message: fmt.Sprintf("EMA periods must ascend strictly; %d is not below %d.",
					periods[i-1], periods[i]),
			}
		}
	}

	return EmaPeriodsValidation{OK: true}
}

// FindLastCross finds the most recent point where the trigger EMA crossed the signal EMA,
// returning nil when the two lines never swap order anywhere in the series.
func FindLastCross(fast, slow Series, candles []Candle) *CrossInfo {
	lastIndex := min(min(fast.Len(), slow.Len()), len(candles)) - 1
	if lastIndex < 1 {
		return nil
	}

	for i := lastIndex; i >= 1; i-- {
		f, fOK := fast.At(i)
		s, sOK := slow.At(i)
		pf, pfOK := fast.At(i - 1)
		ps, psOK := slow.At(i - 1)
		if !fOK || !sOK || !pfOK || !psOK {
			break
		}

		wasAbove := pf > ps
		isAbove := f > s
		if wasAbove != isAbove {
			direction := DirectionDown
			if isAbove {
				direction = DirectionUp
			}
			return &CrossInfo{
				Index:             i,
				Direction:         direction,
				CandlesSinceCross: lastIndex - i,
				CrossCloseTime:    candles[i].CloseTime,
			}
		}
	}

	return nil
}

// FindAlignment measures how long the ribbon has held its current ordering.
//
// Walking back until the ordering breaks is what separates a trend that just formed from
// one that formed weeks ago — the distinction the whole screener sorts by. When the walk
// runs out of lookback, or of defined EMA values, without ever seeing the ordering break,
// the count is reported as saturated: a lower bound rather than an exact age.
func FindAlignment(series []Series, candles []Candle, maxLookback int) RibbonAlignment {
	shortest := len(candles)
	for _, s := range series {
		if s.Len() < shortest {
			shortest = s.Len()
		}
	}
	lastIndex := shortest - 1
	if lastIndex < 0 {
		return NoAlignment
	}

	direction := AlignmentDirectionAt(series, lastIndex)
	if direction == "" {
		return NoAlignment
	}

	floor := lastIndex - max(0, maxLookback)
	if floor < 0 {
		floor = 0
	}

	alignedSince := lastIndex
	saturated := true

	for i := lastIndex - 1; i >= floor; i-- {
		// Running out of defined EMA values is not the ordering breaking — the longest
		// line simply does not exist that far back. Reporting that as an exact age would
		// date every long-standing trend to the candle its 200 EMA was seeded on.
		defined := true
		for _, line := range series {
			if _, ok := line.At(i); !ok {
				defined = false
				break
			}
		}
		if !defined {
			break
		}

		if AlignmentDirectionAt(series, i) != direction {
			// The ordering broke here, so the candle after it is where this alignment began.
			saturated = false
			break
		}
		alignedSince = i
	}

	var alignedSinceCloseTime *int64
	if alignedSince >= 0 && alignedSince < len(candles) {
		t := candles[alignedSince].CloseTime
		alignedSinceCloseTime = &t
	}

	return RibbonAlignment{
		Direction:             direction,
		CandlesSinceAlignment: lastIndex - alignedSince,
		AlignedSinceCloseTime: alignedSinceCloseTime,
		Saturated:             saturated,
	}
}

// insufficientAnalysis is the result for a series too short to classify.
func insufficientAnalysis(timeframe Timeframe, candles []Candle) TimeframeAnalysis {
	lastClose := math.NaN()
	var lastOpenTime int64
	if len(candles) > 0 {
		last := candles[len(candles)-1]
		lastClose = last.Close
		lastOpenTime = last.OpenTime
	}

	return TimeframeAnalysis{
		Timeframe:           timeframe,
		State:               Neutral,
		EmaValues:           []float64{},
		Alignment:           NoAlignment,
		CrossedOnLastCandle: false,
		// +Inf rather than zero: an undefined distance must never read as "touching".
		EmaDistance:         infinity,
		InTouchBand:         false,
		LastClose:           lastClose,
		LastCandleOpenTime:  lastOpenTime,
		InsufficientHistory: true,
	}
}

// ClassifyTrend classifies one symbol/timeframe from its closed candles.
//
// A trend is the whole ribbon agreeing, not one crossover: the state is FORMING_* only
// when every EMA is in strict order, that order is recent (within FormationWindow closed
// candles), and the last close confirms on the same side of the trigger line. A tangled
// ribbon is NEUTRAL however fresh its trigger-pair cross is, which is what keeps chop out
// of the screener.
func ClassifyTrend(candles []Candle, timeframe Timeframe, config TrendConfig) (TimeframeAnalysis, error) {
	if len(candles) == 0 || len(candles) < RequiredCandles(config.EmaPeriods) {
		return insufficientAnalysis(timeframe, candles), nil
	}
	lastCandle := candles[len(candles)-1]

	closes := make([]float64, len(candles))
	for i, c := range candles {
		closes[i] = c.Close
	}

	ribbon, err := EmaRibbon(closes, config.EmaPeriods)
	if err != nil {
		return TimeframeAnalysis{}, err
	}
	if ribbon.InsufficientData {
		return insufficientAnalysis(timeframe, candles), nil
	}

	i := len(candles) - 1
	emaValues := make([]float64, 0, len(ribbon.Series))
	for _, line := range ribbon.Series {
		value, ok := line.At(i)
		if !ok {
			return insufficientAnalysis(timeframe, candles), nil
		}
		emaValues = append(emaValues, value)
	}

	trigger := emaValues[0]
	signal := emaValues[1]
	distance := EmaDistance(trigger, signal)

	lookback := config.AlignmentLookback
	if lookback == 0 {
		lookback = len(candles)
	}
	alignment := FindAlignment(ribbon.Series, candles, lookback)
	cross := FindLastCross(ribbon.Series[0], ribbon.Series[1], candles)
	lastClose := lastCandle.Close

	var state TrendState
	switch {
	case alignment.Direction == "":
		// Tangled ribbon: no trend claim, regardless of any recent trigger-pair cross.
		state = Neutral
	case alignment.CandlesSinceAlignment > config.FormationWindow:
		if alignment.Direction == DirectionUp {
			state = EstablishedUp
		} else {
			state = EstablishedDown
		}
	case alignment.Direction == DirectionUp:
		// Price must confirm the fresh alignment, otherwise it is chop rather than a
		// formation.
		if lastClose > trigger {
			state = FormingUp
		} else {
			state = Neutral
		}
	default:
		if lastClose < trigger {
			state = FormingDown
		} else {
			state = Neutral
		}
	}

	return TimeframeAnalysis{
		Timeframe:           timeframe,
		State:               state,
		EmaValues:           emaValues,
		Alignment:           alignment,
		Cross:               cross,
		CrossedOnLastCandle: cross != nil && cross.CandlesSinceCross == 0,
		EmaDistance:         distance,
		InTouchBand:         distance <= config.TouchThreshold,
		LastClose:           lastClose,
		LastCandleOpenTime:  lastCandle.OpenTime,
		InsufficientHistory: false,
	}, nil
}

// TouchTransition reports both the current in-band state and whether this candle is the
// moment of entry.
type TouchTransition struct {
	InBand bool
	// Entered is true only on the candle where the EMAs move from outside the band to
	// inside it. Alerting on entry only stops a pair that hugs the band from re-firing on
	// every close.
	Entered bool
}

// DetectTouch compares the previous and current EMA distances against the threshold.
// A nil previous means there is no prior candle to compare against.
func DetectTouch(previous *float64, current float64, threshold float64) TouchTransition {
	inBand := current <= threshold
	wasInBand := previous != nil && *previous <= threshold
	return TouchTransition{InBand: inBand, Entered: inBand && !wasInBand}
}

// IsForming reports whether the state is one of the FORMING_* states.
func IsForming(state TrendState) bool {
	return state == FormingUp || state == FormingDown
}

// StateDirection returns the direction implied by a state, or "" for NEUTRAL.
func StateDirection(state TrendState) TrendDirection {
	switch state {
	case FormingUp, EstablishedUp:
		return DirectionUp
	case FormingDown, EstablishedDown:
		return DirectionDown
	default:
		return ""
	}
}

// CrossAgreesWithStructure reports whether a crossover agrees with the ordering of the two
// longest ribbon EMAs.
//
// Recorded rather than enforced: a cross against the long ordering is the earliest
// reversal signal the ribbon produces, so it is flagged for display, never suppressed.
func CrossAgreesWithStructure(emaValues []float64, direction TrendDirection) bool {
	if len(emaValues) < 2 {
		return false
	}
	longest := emaValues[len(emaValues)-1]
	secondLongest := emaValues[len(emaValues)-2]
	if direction == DirectionUp {
		return secondLongest > longest
	}
	return secondLongest < longest
}
