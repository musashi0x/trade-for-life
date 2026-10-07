package signaldetect

import (
	"math"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
)

// bands is one candle's Bollinger Bands.
type bands struct {
	upper, middle, lower float64
}

// width is the band width relative to the middle band.
func (b bands) width() float64 { return (b.upper - b.lower) / b.middle }

// bandsAt computes the bands ending at index i, over the BollingerPeriod closes up to and
// including i. The standard deviation is the population one, as in the usual (20, 2) bands.
// ok is false when the middle band is not positive, where a relative width is meaningless.
func bandsAt(candles []indicators.Candle, i int) (bands, bool) {
	window := candles[i-BollingerPeriod+1 : i+1]
	var sum float64
	for _, c := range window {
		sum += c.Close
	}
	mean := sum / BollingerPeriod
	var squares float64
	for _, c := range window {
		d := c.Close - mean
		squares += d * d
	}
	std := math.Sqrt(squares / BollingerPeriod)
	if mean <= 0 {
		return bands{}, false
	}
	return bands{upper: mean + BollingerStdDevs*std, middle: mean, lower: mean - BollingerStdDevs*std}, true
}

// percentileRank is the fraction of widths that are less than or equal to ref. The narrowest
// width of the set scores 1/len(widths), never zero.
func percentileRank(widths []float64, ref float64) float64 {
	var atOrBelow int
	for _, w := range widths {
		if w <= ref {
			atOrBelow++
		}
	}
	return float64(atOrBelow) / float64(len(widths))
}

// SqueezeBreakout fires on the candle that breaks out of a squeeze: the previous candle's
// band width ranks in the narrowest SqueezePercentile of the SqueezeLookback widths ending at
// it, and the newest close is outside the newest candle's bands.
//
// Judging the squeeze on the previous candle and the break on the newest means the signal is
// only ever emitted on the breaking candle, never for a squeeze that has not resolved.
func SqueezeBreakout(
	symbol string, timeframe indicators.Timeframe, candles []indicators.Candle,
) (Signal, bool) {
	n := len(candles)
	if n < MinCandlesSqueeze {
		return Signal{}, false
	}
	if !finite(candles[n-MinCandlesSqueeze:]) {
		return Signal{}, false
	}
	last := candles[n-1]
	current := n - 1
	previous := n - 2

	widths := make([]float64, 0, SqueezeLookback)
	for i := previous - SqueezeLookback + 1; i <= previous; i++ {
		b, ok := bandsAt(candles, i)
		if !ok {
			return Signal{}, false
		}
		widths = append(widths, b.width())
	}
	prevWidth := widths[len(widths)-1]
	percentile := percentileRank(widths, prevWidth)
	if percentile > SqueezePercentile {
		return Signal{}, false
	}

	now, ok := bandsAt(candles, current)
	if !ok {
		return Signal{}, false
	}

	details := map[string]any{
		detailBandwidth:       prevWidth,
		detailBandwidthPctile: percentile,
		detailRVOL:            rvol(last.Volume, meanVolume(candles[n-1-VolumePeriod:n-1])),
	}
	var direction string
	switch {
	case last.Close > now.upper:
		direction = DirectionUp
		details[detailUpperBand] = price(now.upper)
	case last.Close < now.lower:
		direction = DirectionDown
		details[detailLowerBand] = price(now.lower)
	default:
		return Signal{}, false
	}

	return Signal{
		Kind:           KindSqueezeBreakout,
		Symbol:         symbol,
		Timeframe:      string(timeframe),
		Direction:      direction,
		Price:          last.Close,
		CandleOpenTime: last.OpenTime,
		Details:        details,
	}, true
}
