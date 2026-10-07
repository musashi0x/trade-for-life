package signaldetect

import "github.com/musashi0x/trade-for-life/apps/api/internal/indicators"

// RVOLSpike fires when the newest closed candle's volume is at least RVOLThreshold times the
// mean volume of the VolumePeriod candles before it, on a pair liquid enough to matter.
//
// The baseline excludes the evaluated candle: including it would let a spike inflate the
// average it is compared against. Direction is the candle's colour, and a candle that closed
// at its open has none, so it emits nothing.
func RVOLSpike(
	symbol string, timeframe indicators.Timeframe, candles []indicators.Candle,
) (Signal, bool) {
	if len(candles) < MinCandlesRVOL {
		return Signal{}, false
	}
	last := candles[len(candles)-1]
	baseline := candles[len(candles)-1-VolumePeriod : len(candles)-1]
	if !finite(baseline) || !finite(candles[len(candles)-1:]) {
		return Signal{}, false
	}

	avg := meanVolume(baseline)
	if avg*last.Close < MinAvgQuoteVolume {
		return Signal{}, false
	}
	multiple := rvol(last.Volume, avg)
	if multiple < RVOLThreshold {
		return Signal{}, false
	}

	var direction string
	switch {
	case last.Close > last.Open:
		direction = DirectionUp
	case last.Close < last.Open:
		direction = DirectionDown
	default:
		return Signal{}, false
	}

	return Signal{
		Kind:           KindRVOLSpike,
		Symbol:         symbol,
		Timeframe:      string(timeframe),
		Direction:      direction,
		Price:          last.Close,
		CandleOpenTime: last.OpenTime,
		Details: map[string]any{
			detailRVOL:      multiple,
			detailAvgVolume: avg,
			detailVolume:    last.Volume,
		},
	}, true
}
