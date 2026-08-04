package indicators

import (
	"fmt"
	"math"
)

// EmaResult is one exponential moving average over a close series.
type EmaResult struct {
	// Values is index-aligned with the input. Entries before period-1 are undefined.
	Values Series
	// InsufficientData is true when the input was shorter than the period; Values is
	// then empty.
	InsufficientData bool
}

// ErrInvalidPeriod is returned for a non-positive EMA period.
type ErrInvalidPeriod struct{ Period int }

func (e *ErrInvalidPeriod) Error() string {
	return fmt.Sprintf("EMA period must be a positive integer, received %d", e.Period)
}

// Ema computes the exponential moving average, seeded with the simple moving average of
// the first `period` values and advanced with the multiplier 2/(period+1).
//
// Seeding with an SMA rather than zero avoids the strong downward bias a zero-seeded
// series carries through its first several periods.
func Ema(values []float64, period int) (EmaResult, error) {
	if period < 1 {
		return EmaResult{}, &ErrInvalidPeriod{Period: period}
	}
	if len(values) < period {
		return EmaResult{Values: Series{}, InsufficientData: true}, nil
	}

	out := make([]float64, len(values))

	sum := 0.0
	for i := 0; i < period; i++ {
		sum += values[i]
	}
	prev := sum / float64(period)
	out[period-1] = prev

	k := 2 / (float64(period) + 1)
	for i := period; i < len(values); i++ {
		prev = (values[i]-prev)*k + prev
		out[i] = prev
	}

	return EmaResult{Values: NewSeries(out, period-1), InsufficientData: false}, nil
}

// EmaDistance is the relative gap between the two EMA lines, used for touch detection.
//
// A zero signal line yields +Inf rather than a division result, so an undefined distance
// can never read as "touching".
func EmaDistance(fast, slow float64) float64 {
	if slow == 0 {
		return math.Inf(1)
	}
	return math.Abs(fast-slow) / math.Abs(slow)
}

// RibbonResult is every EMA of the ribbon.
type RibbonResult struct {
	// Series holds one line per configured period, in the same order as the periods.
	Series []Series
	// InsufficientData is true when any period was longer than the input; Series is
	// then empty.
	InsufficientData bool
}

// EmaRibbon computes every EMA of the ribbon.
//
// The result is all-or-nothing: if the longest period cannot be computed, the ribbon has
// no alignment to read, so a partially populated result would only invite callers to
// classify on an incomplete ribbon.
func EmaRibbon(values []float64, periods []int) (RibbonResult, error) {
	series := make([]Series, 0, len(periods))

	for _, period := range periods {
		result, err := Ema(values, period)
		if err != nil {
			return RibbonResult{}, err
		}
		if result.InsufficientData {
			return RibbonResult{Series: nil, InsufficientData: true}, nil
		}
		series = append(series, result.Values)
	}

	return RibbonResult{Series: series, InsufficientData: false}, nil
}

// AlignmentDirectionAt reads the ribbon ordering at one index, returning "" when the
// ribbon is tangled or any line is undefined there.
//
// Strict inequality throughout is deliberate: two lines sitting exactly on top of each
// other is the ambiguous case a trend claim should not be built on.
func AlignmentDirectionAt(series []Series, index int) TrendDirection {
	if len(series) < 2 {
		return ""
	}

	values := make([]float64, 0, len(series))
	for _, line := range series {
		value, ok := line.At(index)
		if !ok {
			return ""
		}
		values = append(values, value)
	}

	ascending, descending := true, true
	for i := 1; i < len(values); i++ {
		if !(values[i-1] > values[i]) {
			ascending = false
		}
		if !(values[i-1] < values[i]) {
			descending = false
		}
	}

	if ascending {
		return DirectionUp
	}
	if descending {
		return DirectionDown
	}
	return ""
}
