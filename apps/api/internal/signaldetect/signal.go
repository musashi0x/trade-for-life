// Package signaldetect derives market signals from a closed-candle series: abnormal volume,
// range breakouts and volatility expansion out of a squeeze.
//
// Every detector is a pure function of the series. None reads or writes Redis, and each
// evaluates only the newest closed candle against the candles before it, so evaluating the
// same candle again gives the same answer and the same event id. That is what lets the sink
// hand a series over on every sweep without remembering what it has seen.
package signaldetect

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// The kinds this package detects. The strings are the values stored in market_signals.kind.
const (
	KindRVOLSpike         = store.SignalKindRVOLSpike
	KindDonchianBreakout  = store.SignalKindDonchianBreakout
	KindSqueezeBreakout   = store.SignalKindSqueezeBreakout
	DirectionUp           = "UP"
	DirectionDown         = "DOWN"
	detailRVOL            = "rvol"
	detailAvgVolume       = "avgVolume"
	detailVolume          = "volume"
	detailLevel           = "level"
	detailPeriod          = "period"
	detailVolumeConfirmed = "volumeConfirmed"
	detailBandwidth       = "bandwidth"
	detailBandwidthPctile = "bandwidthPercentile"
	detailUpperBand       = "upperBand"
	detailLowerBand       = "lowerBand"
)

// Parameters. They are constants rather than settings on purpose: a threshold that differs
// per deployment changes what the feed means, and the page has nowhere to show one. To tune
// one, change it here and in openspec/specs/market-signal-kinds together.
// Timeframes are the timeframes the detectors evaluate. The crossover producer also covers
// 5m and 15m; these detectors stay on the slower ones, where their thresholds were tuned.
var Timeframes = []string{"1h", "4h", "1d"}

const (
	// VolumePeriod is how many candles before the evaluated one form the volume baseline.
	// Twenty is a month of trading days on 1d and about a day on 1h, long enough that one
	// outlier does not set the baseline and short enough to follow a change in activity.
	VolumePeriod = 20

	// RVOLThreshold is the volume multiple that makes a candle a spike. Three times the
	// recent average is rare enough on liquid pairs to stay a signal and not furniture.
	RVOLThreshold = 3.0

	// MinAvgQuoteVolume is the liquidity floor, in USDT: the baseline's average volume times
	// the close. Below it a pair's volume is a few trades, and a 3x multiple of a few trades
	// would flood the feed with noise from thin pairs.
	MinAvgQuoteVolume = 50_000.0

	// DonchianPeriod is how many candles before the evaluated one set the channel.
	DonchianPeriod = 20

	// VolumeConfirmRVOL is the volume multiple at which a Donchian breakout counts as
	// volume-confirmed. It is recorded, never required: one candle's volume is noisy on 1d,
	// and a hard gate would drop real breakouts.
	VolumeConfirmRVOL = 1.5

	// BollingerPeriod and BollingerStdDevs are the textbook (20, 2) bands.
	BollingerPeriod  = 20
	BollingerStdDevs = 2.0

	// SqueezeLookback is how many band widths, ending at the previous candle, the squeeze
	// percentile ranks against.
	SqueezeLookback = 120

	// SqueezePercentile is the largest percentile at which the previous candle's band width
	// counts as a squeeze: its width is among the narrowest tenth of the lookback.
	SqueezePercentile = 0.10
)

// Minimum closed candles each detector needs. Fewer emits nothing.
const (
	// MinCandlesRVOL covers the baseline plus the evaluated candle.
	MinCandlesRVOL = VolumePeriod + 1
	// MinCandlesDonchian covers the channel plus the evaluated candle.
	MinCandlesDonchian = DonchianPeriod + 1
	// MinCandlesSqueeze covers one band width per lookback step (each needing a full band
	// period) plus the evaluated candle: 120 widths of a 20-candle band is 139 candles
	// ending at the previous candle, and the evaluated candle makes 140.
	MinCandlesSqueeze = BollingerPeriod + SqueezeLookback
)

// Signal is one detection on the newest closed candle of a series.
type Signal struct {
	Kind      string
	Symbol    string
	Timeframe string
	Direction string
	// Price is the close of the evaluated candle.
	Price float64
	// CandleOpenTime is the open time of the evaluated candle, in epoch milliseconds.
	CandleOpenTime int64
	// Details holds the kind's measurements. Price-valued entries are decimal strings, like
	// every other price the API serves; the rest are JSON numbers or booleans.
	Details map[string]any
}

// EventID is the signal's idempotency key: a hash of what makes it the same signal, so
// evaluating the same candle again yields the same id and the unique constraint on
// market_signals absorbs the repeat.
func (s Signal) EventID() string {
	return EventID(s.Kind, s.Symbol, s.Timeframe, s.CandleOpenTime)
}

// EventID hashes kind, symbol, timeframe and candle open time (epoch ms).
func EventID(kind, symbol, timeframe string, candleOpenTimeMs int64) string {
	sum := sha256.Sum256([]byte(kind + ":" + symbol + ":" + timeframe + ":" + strconv.FormatInt(candleOpenTimeMs, 10)))
	return hex.EncodeToString(sum[:])
}

// Detector evaluates the newest closed candle of one series.
type Detector func(symbol string, timeframe indicators.Timeframe, candles []indicators.Candle) (Signal, bool)

// Detectors maps each kind to its detector.
var Detectors = map[string]Detector{
	KindRVOLSpike:        RVOLSpike,
	KindDonchianBreakout: DonchianBreakout,
	KindSqueezeBreakout:  SqueezeBreakout,
}

// price formats a price as a decimal string, as every price in the API is. Callers have
// already refused non-finite candles, which decimal.NewFromFloat would panic on.
func price(v float64) string { return decimal.NewFromFloat(v).String() }

// finite reports whether every price and volume in the candles is a real number. A series
// with a NaN or infinity in the window is a data fault, and a detector treats it as no signal
// rather than comparing against NaN or panicking on a decimal conversion.
func finite(candles []indicators.Candle) bool {
	for _, c := range candles {
		for _, v := range [...]float64{c.Open, c.High, c.Low, c.Close, c.Volume} {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return false
			}
		}
	}
	return true
}

// meanVolume is the average volume of the candles.
func meanVolume(candles []indicators.Candle) float64 {
	var sum float64
	for _, c := range candles {
		sum += c.Volume
	}
	return sum / float64(len(candles))
}

// rvol is the evaluated candle's volume as a multiple of the baseline mean. A zero baseline
// has no meaningful multiple and reads as zero.
func rvol(volume, avgVolume float64) float64 {
	if avgVolume <= 0 {
		return 0
	}
	return volume / avgVolume
}
