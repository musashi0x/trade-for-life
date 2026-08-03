package indicators

import "fmt"

// Timeframe is one of the supported candle intervals.
type Timeframe string

const (
	TF5m  Timeframe = "5m"
	TF15m Timeframe = "15m"
	TF1h  Timeframe = "1h"
	TF4h  Timeframe = "4h"
	TF1d  Timeframe = "1d"
)

const (
	minuteMs = int64(60_000)
	hourMs   = 60 * minuteMs
)

// TimeframeMeta describes one timeframe.
type TimeframeMeta struct {
	// Interval is the Binance kline interval string.
	Interval string
	// DurationMs is the candle duration in milliseconds.
	DurationMs int64
	// TradingViewInterval is the chart interval code.
	TradingViewInterval string
	Label               string
}

// TimeframeOrder lists the supported timeframes shortest-first.
//
// This ordering is the single source of truth for "is this timeframe at or above that
// one", which the multi-timeframe anchor rule depends on.
var TimeframeOrder = []Timeframe{TF5m, TF15m, TF1h, TF4h, TF1d}

var timeframeMeta = map[Timeframe]TimeframeMeta{
	TF5m:  {Interval: "5m", DurationMs: 5 * minuteMs, TradingViewInterval: "5", Label: "5m"},
	TF15m: {Interval: "15m", DurationMs: 15 * minuteMs, TradingViewInterval: "15", Label: "15m"},
	TF1h:  {Interval: "1h", DurationMs: hourMs, TradingViewInterval: "60", Label: "1h"},
	TF4h:  {Interval: "4h", DurationMs: 4 * hourMs, TradingViewInterval: "240", Label: "4h"},
	TF1d:  {Interval: "1d", DurationMs: 24 * hourMs, TradingViewInterval: "1D", Label: "1D"},
}

// UnsupportedTimeframeError is returned rather than panicking so an unsupported value from
// a request never reaches the Binance client.
type UnsupportedTimeframeError struct{ Value string }

func (e *UnsupportedTimeframeError) Error() string {
	return fmt.Sprintf("unsupported timeframe: %s; supported: 5m, 15m, 1h, 4h, 1d", e.Value)
}

// IsTimeframe reports whether the value is a supported timeframe.
func IsTimeframe(value string) bool {
	_, ok := timeframeMeta[Timeframe(value)]
	return ok
}

// Meta resolves timeframe metadata.
func Meta(value string) (TimeframeMeta, error) {
	meta, ok := timeframeMeta[Timeframe(value)]
	if !ok {
		return TimeframeMeta{}, &UnsupportedTimeframeError{Value: value}
	}
	return meta, nil
}

// DurationMs is the candle duration, or 0 for an unsupported timeframe.
func (t Timeframe) DurationMs() int64 {
	return timeframeMeta[t].DurationMs
}

// CompareTimeframes orders timeframes shortest-first. It is negative when a is shorter
// than b, so `CompareTimeframes(tf, anchor) >= 0` reads as "tf is at or above the anchor".
func CompareTimeframes(a, b Timeframe) int {
	da, db := a.DurationMs(), b.DurationMs()
	switch {
	case da < db:
		return -1
	case da > db:
		return 1
	default:
		return 0
	}
}

// LongestTimeframe returns the longest of the given timeframes, and false when none were
// given.
func LongestTimeframe(values []Timeframe) (Timeframe, bool) {
	if len(values) == 0 {
		return "", false
	}
	longest := values[0]
	for _, tf := range values[1:] {
		if CompareTimeframes(tf, longest) > 0 {
			longest = tf
		}
	}
	return longest, true
}
