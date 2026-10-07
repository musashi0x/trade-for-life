package signaldetect

import "github.com/musashi0x/trade-for-life/apps/api/internal/indicators"

// DonchianBreakout fires when the newest closed candle closes above the highest high, or
// below the lowest low, of the DonchianPeriod candles before it.
//
// Only a close counts: a wick through the level that closes back inside is not a breakout,
// and a close exactly at the level is not beyond it. The channel excludes the evaluated
// candle, and a breakout candle raises the next channel, so a continuing move does not fire
// again unless it clears the new extreme. Volume is recorded in the details and never
// decides whether the signal is emitted.
func DonchianBreakout(
	symbol string, timeframe indicators.Timeframe, candles []indicators.Candle,
) (Signal, bool) {
	if len(candles) < MinCandlesDonchian {
		return Signal{}, false
	}
	last := candles[len(candles)-1]
	channel := candles[len(candles)-1-DonchianPeriod : len(candles)-1]
	if !finite(channel) || !finite(candles[len(candles)-1:]) {
		return Signal{}, false
	}

	highest, lowest := channel[0].High, channel[0].Low
	for _, c := range channel[1:] {
		if c.High > highest {
			highest = c.High
		}
		if c.Low < lowest {
			lowest = c.Low
		}
	}

	var direction string
	var level float64
	switch {
	case last.Close > highest:
		direction, level = DirectionUp, highest
	case last.Close < lowest:
		direction, level = DirectionDown, lowest
	default:
		return Signal{}, false
	}

	multiple := rvol(last.Volume, meanVolume(channel))
	return Signal{
		Kind:           KindDonchianBreakout,
		Symbol:         symbol,
		Timeframe:      string(timeframe),
		Direction:      direction,
		Price:          last.Close,
		CandleOpenTime: last.OpenTime,
		Details: map[string]any{
			detailLevel:           price(level),
			detailPeriod:          DonchianPeriod,
			detailRVOL:            multiple,
			detailVolumeConfirmed: multiple >= VolumeConfirmRVOL,
		},
	}, true
}
